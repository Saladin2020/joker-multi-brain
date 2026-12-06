package engine

import (
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/ml"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

const jobPairsBackfill = "pairs_lab_backfill"

type pairsBackfillCursor struct {
	ByPair  map[string]int64 `json:"by_pair"`
	Updated string           `json:"updated"`
}

func (e *Engine) pairsBackfillCursorPath() string {
	return filepath.Join(e.cfg.Paths.DataDir, "pairs_lab_backfill.json")
}

func (e *Engine) loadPairsBackfillCursor() pairsBackfillCursor {
	var c pairsBackfillCursor
	_ = store.ReadJSONFile(e.pairsBackfillCursorPath(), &c)
	if c.ByPair == nil {
		c.ByPair = map[string]int64{}
	}
	return c
}

func (e *Engine) savePairsBackfillCursor(c pairsBackfillCursor) {
	c.Updated = time.Now().Format(time.RFC3339)
	if c.ByPair == nil {
		c.ByPair = map[string]int64{}
	}
	_ = store.WriteJSONFile(e.pairsBackfillCursorPath(), c)
}

// PairsBackfillStatus returns live progress for pairs lab backfill.
func (e *Engine) PairsBackfillStatus() JobProgress {
	if e.jobs == nil {
		return JobProgress{Kind: jobPairsBackfill, Message: "idle"}
	}
	return e.jobs.snapshot(jobPairsBackfill)
}

// StartBackfillPairsLab replays history paper baskets in parallel (one worker per pair).
func (e *Engine) StartBackfillPairsLab(force bool) map[string]any {
	st := e.GetSettings()
	if !st.EnableStatArb {
		return map[string]any{"ok": false, "skipped": true, "reason": "stat_arb disabled", "status": e.PairsBackfillStatus()}
	}
	if e.jobs != nil && e.jobs.isRunning(jobPairsBackfill) {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.PairsBackfillStatus()}
	}
	hist, byBase, catalog, barsEst := e.preparePairsBackfill(force)
	if len(catalog) == 0 || barsEst == 0 {
		if len(hist.Series) == 0 {
			bars := st.ShadowBackfillBars
			if bars < 120 {
				bars = 240
			}
			_ = store.WriteJSONFile(filepath.Join(e.cfg.Paths.DataDir, "history_request.json"), map[string]any{
				"need": true, "bars": bars, "ts": time.Now().Format(time.RFC3339), "reason": "pairs_lab_backfill",
			})
			return map[string]any{"ok": false, "skipped": true, "reason": "no history yet — requested EA dump", "status": e.PairsBackfillStatus()}
		}
		return map[string]any{"ok": true, "started": false, "skipped": true, "reason": "nothing new to backfill", "status": e.PairsBackfillStatus()}
	}
	if !e.jobs.begin(jobPairsBackfill, len(catalog), barsEst, force, "starting") {
		return map[string]any{"ok": true, "started": false, "already_running": true, "status": e.PairsBackfillStatus()}
	}
	e.lastPairsBackfill = time.Now()
	e.consolef("busy", "pairs_lab", "backfill ขนาน %d คู่ · bars≈%d force=%v", len(catalog), barsEst, force)
	go e.runPairsBackfillParallel(force, byBase, catalog, barsEst)
	return map[string]any{
		"ok": true, "started": true, "pairs": len(catalog), "bars_total": barsEst,
		"status": e.PairsBackfillStatus(), "note_th": "เริ่ม pairs backfill ขนานแล้ว",
	}
}

func (e *Engine) preparePairsBackfill(force bool) (store.HistoryPayload, map[string]store.HistorySeries, [][2]string, int) {
	hist := e.GetLastHistory()
	if len(hist.Series) == 0 {
		histPath := filepath.Join(e.cfg.Paths.DataDir, "history.json")
		_ = store.ReadJSONFile(histPath, &hist)
		if len(hist.Series) > 0 {
			e.SetLastHistory(hist)
		}
	}
	byBase := map[string]store.HistorySeries{}
	for _, ser := range hist.Series {
		base := symbols.Base(ser.Symbol)
		if len(ser.Returns) < 40 && len(ser.Closes) < 40 {
			continue
		}
		// prefer longer series if duplicate bases
		if prev, ok := byBase[base]; ok && len(prev.Returns) >= len(ser.Returns) {
			continue
		}
		byBase[base] = ser
	}
	catalog := e.StatPairs()
	if len(catalog) == 0 {
		catalog = BuildStatPairs(nil)
	}
	st := e.GetSettings()
	maxBars := st.ShadowBackfillBars
	if maxBars <= 0 {
		maxBars = 240
	}
	lb := st.CorrLookback
	if lb < 20 {
		lb = 40
	}
	cursor := e.loadPairsBackfillCursor()
	ready := make([][2]string, 0, len(catalog))
	barsEst := 0
	for _, p := range catalog {
		sa, okA := byBase[p[0]]
		sb, okB := byBase[p[1]]
		if !okA || !okB {
			continue
		}
		n := len(sa.Returns)
		if len(sb.Returns) < n {
			n = len(sb.Returns)
		}
		if n < lb+5 {
			continue
		}
		key := pairKey(p[0], p[1])
		cur := cursor.ByPair[key]
		if force {
			cur = 0
		}
		start := lb + 2
		if maxBars > 0 && n-start > maxBars {
			start = n - maxBars
			if start < lb+2 {
				start = lb + 2
			}
		}
		est := 0
		for i := start; i < n; i++ {
			unix := int64(0)
			if i < len(sa.Times) {
				unix = sa.Times[i]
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
		ready = append(ready, p)
		barsEst += est
	}
	return hist, byBase, ready, barsEst
}

func (e *Engine) runPairsBackfillParallel(force bool, byBase map[string]store.HistorySeries, catalog [][2]string, barsTotal int) {
	st := e.GetSettings()
	cfg := e.pairsPaperCfg(st)
	cfg.CooldownSec = 0 // denser historical samples
	maxBars := st.ShadowBackfillBars
	if maxBars <= 0 {
		maxBars = 240
	}
	lb := st.CorrLookback
	if lb < 20 {
		lb = 40
	}
	workers := 6
	if len(catalog) < workers {
		workers = len(catalog)
	}
	if workers < 1 {
		workers = 1
	}

	type result struct {
		key      string
		closed   []pairslab.ClosedTrade
		lastUnix int64
	}

	jobCh := make(chan [2]string, len(catalog))
	resCh := make(chan result, len(catalog))
	var wg sync.WaitGroup
	var barsDone atomic.Int64
	var closedN atomic.Int64
	cursor := e.loadPairsBackfillCursor()

	e.jobs.update(jobPairsBackfill, func(j *JobProgress) {
		j.Phase = "replaying"
		j.Message = "parallel pairs"
		j.Total = len(catalog)
		j.BarsTotal = barsTotal
	})

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobCh {
				a, b := p[0], p[1]
				key := pairKey(a, b)
				sa, okA := byBase[a]
				sb, okB := byBase[b]
				if !okA || !okB {
					resCh <- result{key: key}
					continue
				}
				n := len(sa.Returns)
				if len(sb.Returns) < n {
					n = len(sb.Returns)
				}
				cur := cursor.ByPair[key]
				if force {
					cur = 0
				}
				start := lb + 2
				if maxBars > 0 && n-start > maxBars {
					start = n - maxBars
					if start < lb+2 {
						start = lb + 2
					}
				}
				lab := pairslab.New()
				var closed []pairslab.ClosedTrade
				var lastUnix int64
				for i := start; i < n; i++ {
					unix := int64(0)
					if i < len(sa.Times) {
						unix = sa.Times[i]
					}
					if cur > 0 && unix > 0 && unix <= cur {
						continue
					}
					barTime := time.Now().UTC()
					if unix > 0 {
						barTime = time.Unix(unix, 0).UTC()
						lastUnix = unix
					} else {
						lastUnix = barTime.Unix()
					}
					ra := sa.Returns[:i+1]
					rb := sb.Returns[:i+1]
					midA, midB := 0.0, 0.0
					if i < len(sa.Closes) {
						midA = sa.Closes[i]
					}
					if i < len(sb.Closes) {
						midB = sb.Closes[i]
					}
					if midA <= 0 {
						midA = 1
					}
					if midB <= 0 {
						midB = 1
					}
					z := corr.SpreadZScore(ra, rb, lb)
					cVal := 0.0
					if len(ra) >= lb && len(rb) >= lb {
						cVal = corr.Pearson(ra[len(ra)-lb:], rb[len(rb)-lb:])
					}
					feat := ml.Features{
						ZScore: z, Ret: lastRet(ra), SessionH: float64(barTime.Hour()) / 24.0,
					}
					_, batch := lab.TickOne(cfg, key, a, b, midA, midB, z, cVal, feat, barTime)
					for bi := range batch {
						batch[bi].ID = "pbf-" + key + "-" + batch[bi].ExitTS
						batch[bi].Reason = "backfill · " + batch[bi].Reason
					}
					closed = append(closed, batch...)
					barsDone.Add(1)
					if barsDone.Load()%40 == 0 {
						e.jobs.update(jobPairsBackfill, func(j *JobProgress) {
							j.BarsDone = int(barsDone.Load())
							j.Current = []string{key}
							j.Message = "pair " + key
						})
					}
				}
				closedN.Add(int64(len(closed)))
				resCh <- result{key: key, closed: closed, lastUnix: lastUnix}
			}
		}()
	}
	for _, p := range catalog {
		jobCh <- p
	}
	close(jobCh)
	go func() {
		wg.Wait()
		close(resCh)
	}()

	newCursor := e.loadPairsBackfillCursor()
	allClosed := make([]pairslab.ClosedTrade, 0, int(closedN.Load()))
	for res := range resCh {
		e.jobs.update(jobPairsBackfill, func(j *JobProgress) {
			j.Done++
			j.BarsDone = int(barsDone.Load())
			if res.key != "" {
				j.Current = []string{res.key}
			}
		})
		if res.lastUnix > 0 {
			newCursor.ByPair[res.key] = res.lastUnix
		}
		allClosed = append(allClosed, res.closed...)
		if len(res.closed) > 0 {
			e.notePairsActivity(nil, res.closed)
		}
	}
	e.savePairsBackfillCursor(newCursor)

	totalClosed := len(allClosed)
	feats := make([]string, len(allClosed))
	if totalClosed > 0 {
		e.jobs.update(jobPairsBackfill, func(j *JobProgress) {
			j.Phase = "persisting"
			j.Message = "batch DB insert"
			j.Closed = totalClosed
			j.Pct = 92
		})
		for i, tr := range allClosed {
			fj := ml.MarshalFeatures(tr.Features)
			feats[i] = fj
			if e.database != nil {
				_ = e.database.EnsurePairsLabStatus(tr.Key, pairslab.StatusLab)
				_ = e.database.InsertPairsLabTrade(tr.ID, tr.Key, tr.A, tr.B, tr.Side,
					tr.EntryZ, tr.ExitZ, tr.ProfitBps, tr.EntryTS, tr.ExitTS, tr.HoldMin,
					tr.ExitReason, tr.Reason, fj)
			}
			if i > 0 && i%80 == 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	cfgP := e.pairsPaperCfg(st)
	e.maybeAutoPromotePairsLab(cfgP)
	e.syncPairsLabLiveAllowList()

	out := map[string]any{
		"ok": true, "closed": totalClosed, "pairs": len(catalog), "learned": totalClosed,
		"note_th": "pairs backfill ขนานเสร็จ · persist แล้ว · learn ไป background",
	}
	e.jobs.finish(jobPairsBackfill, out, "")
	log.Printf("pairs lab backfill parallel: closed=%d pairs=%d workers=%d force=%v", totalClosed, len(catalog), workers, force)
	e.consolef("ok", "pairs_lab", "backfill เสร็จ closed=%d pairs=%d (learn background)", totalClosed, len(catalog))
	if totalClosed > 0 {
		e.enqueuePairsLearn(st, allClosed, feats)
	}
}
