package engine

import (
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/session"
	"joker/brain/internal/shadowlab"
	"joker/brain/internal/store"
)

const jobLabBackfill = "lab_backfill"

type shadowBackfillCursor struct {
	BySymbol map[string]int64 `json:"by_symbol"`
	Updated  string           `json:"updated"`
}

func (e *Engine) backfillCursorPath() string {
	return filepath.Join(e.cfg.Paths.DataDir, "shadow_backfill.json")
}

func (e *Engine) loadBackfillCursor() shadowBackfillCursor {
	var c shadowBackfillCursor
	_ = store.ReadJSONFile(e.backfillCursorPath(), &c)
	if c.BySymbol == nil {
		c.BySymbol = map[string]int64{}
	}
	return c
}

func (e *Engine) saveBackfillCursor(c shadowBackfillCursor) {
	c.Updated = time.Now().Format(time.RFC3339)
	if c.BySymbol == nil {
		c.BySymbol = map[string]int64{}
	}
	_ = store.WriteJSONFile(e.backfillCursorPath(), c)
}

// BackfillStatus returns live progress for lab backfill.
func (e *Engine) BackfillStatus() JobProgress {
	if e.jobs == nil {
		return JobProgress{Kind: jobLabBackfill, Message: "idle"}
	}
	return e.jobs.snapshot(jobLabBackfill)
}

// StartBackfillShadowLab starts async parallel backfill; returns immediately.
func (e *Engine) StartBackfillShadowLab(force bool) map[string]any {
	st := e.GetSettings()
	if !st.EnableShadowLab || !st.ShadowBackfill {
		return map[string]any{"ok": false, "skipped": true, "reason": "disabled", "status": e.BackfillStatus()}
	}
	if e.jobs != nil && e.jobs.isRunning(jobLabBackfill) {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.BackfillStatus()}
	}
	hist, jobs, barsTotal := e.prepareBackfillJobs(force)
	if len(jobs) == 0 {
		if len(hist.Series) == 0 {
			bars := st.ShadowBackfillBars
			if bars < 120 {
				bars = 240
			}
			_ = store.WriteJSONFile(filepath.Join(e.cfg.Paths.DataDir, "history_request.json"), map[string]any{
				"need": true, "bars": bars, "ts": time.Now().Format(time.RFC3339), "reason": "shadow_backfill",
			})
			return map[string]any{"ok": false, "skipped": true, "reason": "no history yet — requested EA dump", "status": e.BackfillStatus()}
		}
		return map[string]any{"ok": true, "started": false, "skipped": true, "reason": "nothing new to backfill", "status": e.BackfillStatus()}
	}
	if !e.jobs.begin(jobLabBackfill, len(jobs), barsTotal, force, "starting") {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.BackfillStatus()}
	}
	e.lastShadowBackfill = time.Now()
	e.consolef("busy", "backfill", "เริ่มขนาน %d สัญลักษณ์ · bars≈%d force=%v", len(jobs), barsTotal, force)
	go e.runBackfillParallel(force, jobs, barsTotal)
	return map[string]any{
		"ok": true, "started": true, "symbols": len(jobs), "bars_total": barsTotal,
		"status": e.BackfillStatus(), "note_th": "เริ่ม backfill ขนานแล้ว — ดู progress ที่ /api/lab/backfill",
	}
}

// BackfillShadowLab keeps sync API for callers that want to wait (uses Start + poll internally not needed).
// Prefer StartBackfillShadowLab for UI.
func (e *Engine) BackfillShadowLab(force bool) map[string]any {
	return e.StartBackfillShadowLab(force)
}

func (e *Engine) maybeBackfillShadowLab(force bool) map[string]any {
	return e.StartBackfillShadowLab(force)
}

type backfillJob struct {
	ser    store.HistorySeries
	cursor int64
	bars   int
}

func (e *Engine) prepareBackfillJobs(force bool) (store.HistoryPayload, []backfillJob, int) {
	hist := e.GetLastHistory()
	if len(hist.Series) == 0 {
		histPath := filepath.Join(e.cfg.Paths.DataDir, "history.json")
		_ = store.ReadJSONFile(histPath, &hist)
		if len(hist.Series) > 0 {
			e.SetLastHistory(hist)
		}
	}
	st := e.GetSettings()
	maxBars := st.ShadowBackfillBars
	if maxBars <= 0 {
		maxBars = 240
	}
	cursor := e.loadBackfillCursor()
	jobs := make([]backfillJob, 0, len(hist.Series))
	barsTotal := 0
	for _, ser := range hist.Series {
		if len(ser.Closes) < 80 {
			continue
		}
		cur := cursor.BySymbol[ser.Symbol]
		if !force && cur > 0 {
			var lastT int64
			if len(ser.Times) > 0 {
				lastT = ser.Times[len(ser.Times)-1]
			}
			if lastT > 0 && lastT <= cur {
				continue
			}
		}
		if force {
			cur = 0
		}
		n := len(ser.Closes)
		start := 80
		if maxBars > 0 && n-start > maxBars {
			start = n - maxBars
			if start < 80 {
				start = 80
			}
		}
		est := 0
		for i := start; i < n; i++ {
			unix := int64(0)
			if i < len(ser.Times) {
				unix = ser.Times[i]
			}
			if cur > 0 && unix > 0 && unix <= cur {
				continue
			}
			est++
		}
		if est == 0 && !force {
			continue
		}
		if est == 0 {
			est = n - start
		}
		jobs = append(jobs, backfillJob{ser: ser, cursor: cur, bars: est})
		barsTotal += est
	}
	return hist, jobs, barsTotal
}

func (e *Engine) runBackfillParallel(force bool, jobs []backfillJob, barsTotal int) {
	st := e.GetSettings()
	cfg := e.shadowCfg(st)
	maxBars := st.ShadowBackfillBars
	if maxBars <= 0 {
		maxBars = 240
	}
	workers := 6
	if len(jobs) < workers {
		workers = len(jobs)
	}
	if workers < 1 {
		workers = 1
	}

	type result struct {
		sym      string
		closed   []shadowlab.ClosedTrade
		lastUnix int64
		cursor   int64
		opens    []shadowlab.OpenPos
	}

	jobCh := make(chan backfillJob, len(jobs))
	resCh := make(chan result, len(jobs))
	var wg sync.WaitGroup
	var barsDone atomic.Int64
	var closedN atomic.Int64

	e.jobs.update(jobLabBackfill, func(j *JobProgress) {
		j.Phase = "replaying"
		j.Message = "parallel replay"
		j.Total = len(jobs)
		j.BarsTotal = barsTotal
	})

	active := sync.Map{}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lab := shadowlab.New()
			for job := range jobCh {
				sym := job.ser.Symbol
				active.Store(sym, true)
				e.jobs.update(jobLabBackfill, func(j *JobProgress) {
					j.Current = currentFromActive(&active)
					j.Phase = "replaying " + sym
					j.Message = j.Phase
				})
				closed, lastUnix, _ := lab.ReplayCloses(cfg, sym, job.ser.Closes, job.ser.Times, 0.3, job.cursor, maxBars, func(n int) {
					bd := int(barsDone.Add(int64(n)))
					e.jobs.update(jobLabBackfill, func(j *JobProgress) {
						j.BarsDone = bd
						j.Closed = int(closedN.Load())
					})
				})
				closedN.Add(int64(len(closed)))
				resCh <- result{sym: sym, closed: closed, lastUnix: lastUnix, cursor: job.cursor, opens: lab.SnapshotOpen()}
				active.Delete(sym)
				e.jobs.update(jobLabBackfill, func(j *JobProgress) {
					j.Done++
					j.Current = currentFromActive(&active)
					j.Closed = int(closedN.Load())
				})
			}
		}()
	}
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)
	go func() {
		wg.Wait()
		close(resCh)
	}()

	cursor := e.loadBackfillCursor()
	advanced := 0
	var allClosed []shadowlab.ClosedTrade
	var mergeOpens []shadowlab.OpenPos
	for r := range resCh {
		allClosed = append(allClosed, r.closed...)
		if r.lastUnix > r.cursor {
			cursor.BySymbol[r.sym] = r.lastUnix
			advanced++
		}
		mergeOpens = append(mergeOpens, r.opens...)
		e.jobs.update(jobLabBackfill, func(j *JobProgress) {
			j.Closed = len(allClosed)
			j.Phase = "collecting"
			j.Message = "collect " + r.sym
		})
	}
	totalClosed := len(allClosed)

	if advanced > 0 || force {
		e.saveBackfillCursor(cursor)
	}
	if e.shadow != nil && len(mergeOpens) > 0 {
		e.mergeShadowOpens(mergeOpens)
	}
	var learnFeats []string
	if totalClosed > 0 {
		e.jobs.update(jobLabBackfill, func(j *JobProgress) {
			j.Phase = "persisting"
			j.Message = "batch DB insert"
			j.Closed = totalClosed
			j.Pct = 92
		})
		learnFeats = e.persistBackfillTradesBatch(st, allClosed)
		e.jobs.update(jobLabBackfill, func(j *JobProgress) {
			j.Phase = "promote"
			j.Message = "auto promote / demote"
			j.Pct = 97
		})
		e.maybeAutoPromoteShadow(cfg)
		e.maybeAutoDemoteShadow(st, cfg)
		e.maybeAutoRefreshLiveExits(cfg)
	}
	openN := 0
	if e.shadow != nil {
		openN = e.shadow.OpenCount()
	}
	out := map[string]any{
		"ok": true, "closed": totalClosed, "symbols": len(jobs), "advanced": advanced,
		"force": force, "open": openN, "workers": workers,
		"note_th": "backfill ขนานเสร็จ · persist แล้ว · learn ไป background",
	}
	log.Printf("shadow backfill parallel: closed=%d symbols=%d advanced=%d workers=%d force=%v",
		totalClosed, len(jobs), advanced, workers, force)
	e.consolef("ok", "backfill", "เสร็จ closed=%d symbols=%d advanced=%d (learn background)", totalClosed, len(jobs), advanced)
	e.jobs.finish(jobLabBackfill, out, "")
	// Soft learn job — does NOT count as heavyLabJobsRunning (tick stays free).
	if totalClosed > 0 {
		e.enqueueShadowLearn(st, allClosed, learnFeats)
	}
}

func currentFromActive(m *sync.Map) []string {
	out := []string{}
	m.Range(func(k, _ any) bool {
		if s, ok := k.(string); ok {
			out = append(out, s)
		}
		return true
	})
	return out
}

func (e *Engine) mergeShadowOpens(opens []shadowlab.OpenPos) {
	if e.shadow == nil || len(opens) == 0 {
		return
	}
	// replace opens for symbols present in merge set
	e.shadow.ReplaceOpensForSymbols(opens)
}

func (e *Engine) persistBackfillTrade(st Settings, tr shadowlab.ClosedTrade) {
	feats := e.persistBackfillTradesBatch(st, []shadowlab.ClosedTrade{tr})
	e.enqueueShadowLearn(st, []shadowlab.ClosedTrade{tr}, feats)
}

// persistBackfillTradesBatch writes shadow trades only (no online learn).
// Returns feature JSON parallel to trades for the async learn queue.
func (e *Engine) persistBackfillTradesBatch(_ Settings, trades []shadowlab.ClosedTrade) []string {
	if len(trades) == 0 {
		return nil
	}
	e.backfillPersistMu.Lock()
	defer e.backfillPersistMu.Unlock()

	// Score ML pick with model-as-of-now BEFORE learning this batch (no train/test leak).
	e.markPolicyPicks(trades)

	rows := make([]db.ShadowTradeInsert, 0, len(trades))
	feats := make([]string, len(trades))
	for i, tr := range trades {
		fj := ml.MarshalFeatures(tr.Features)
		feats[i] = fj
		sess := ""
		if t, err := time.Parse(time.RFC3339, tr.ExitTS); err == nil {
			sess = session.Label(t)
		}
		reason := tr.Reason
		if sess != "" {
			reason = reason + " · " + sess
		}
		if tr.Profile != "" {
			reason = "[" + tr.Profile + " bf] " + reason
		}
		if tr.PolicyPick {
			reason = reason + " · policy"
		}
		rows = append(rows, db.ShadowTradeInsert{
			ID: tr.ID, Indicator: tr.Indicator, Symbol: tr.Symbol, Side: tr.Side, Profile: tr.Profile,
			Entry: tr.Entry, Exit: tr.Exit, ProfitBps: tr.ProfitBps, TPBps: tr.TPBps, SLBps: tr.SLBps,
			EntryTS: tr.EntryTS, ExitTS: tr.ExitTS, HoldMin: tr.HoldMin,
			ExitReason: tr.ExitReason, Reason: reason, FeaturesJSON: fj,
			PolicyPick: tr.PolicyPick,
		})
	}
	if e.database != nil {
		const chunk = 400
		for i := 0; i < len(rows); i += chunk {
			end := i + chunk
			if end > len(rows) {
				end = len(rows)
			}
			_ = e.database.InsertShadowTradesBatch(rows[i:end])
			// brief yield between chunks so tick can use SQLite
			if end < len(rows) {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	return feats
}
