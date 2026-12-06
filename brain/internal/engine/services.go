package engine

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"joker/brain/internal/backtest"
	"joker/brain/internal/db"
	"joker/brain/internal/exitx"
	"joker/brain/internal/ml"
	"joker/brain/internal/news"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

func (e *Engine) SetDB(d *db.DB)          { e.database = d }
func (e *Engine) SetModelPath(p string)    { e.modelPath = p }
func (e *Engine) SetNewsFeed(url string)   { e.newsFeedURL = url }
func (e *Engine) SetReturnsCache(path string) { e.returnsCache = path }
func (e *Engine) DB() *db.DB               { return e.database }
func (e *Engine) ModelPath() string        { return e.modelPath }

func (e *Engine) ensureHistoryContinuity(cfg Config, market store.MarketSnapshot) {
	needBars := cfg.CorrLookback
	if needBars < 40 {
		needBars = 40
	}
	have := e.mem.ReturnsCount()
	gap := false
	if e.lastMarketTime > 0 && market.ServerTime > 0 {
		if market.ServerTime-e.lastMarketTime >= 600 {
			gap = true
		}
	}
	thin := have < needBars/2
	freshHistory := false

	histPath := filepath.Join(cfg.Paths.DataDir, "history.json")
	var hist store.HistoryPayload
	if err := store.ReadJSONFile(histPath, &hist); err == nil && len(hist.Series) > 0 {
		// reseed if thin, reconnect gap, or history file newer than last seed
		histTime := hist.ServerTime
		if histTime == 0 {
			if t, err := time.Parse("2006.01.02 15:04:05", hist.TS); err == nil {
				histTime = t.Unix()
			}
		}
		if thin || gap || e.lastHistorySeed.IsZero() || histTime > e.lastHistorySeed.Unix() {
			n := e.mem.SeedReturnsFromHistory(hist, cfg.CorrLookback*3, symbols.Base)
			e.SetLastHistory(hist)
			e.lastHistorySeed = time.Now()
			freshHistory = n > 0
			if freshHistory || gap {
				e.shadowBackfillPending = true
			}
			log.Printf("history seed: %d series reason=%s bars≈%d thin=%v gap=%v", n, hist.Reason, hist.Bars, thin, gap)
			e.mem.SetNote(fmt.Sprintf("seeded history series=%d reason=%s", n, hist.Reason))
		}
	} else if thin || gap {
		reqBars := needBars * 2
		st := e.GetSettings()
		if st.ShadowBackfill && st.ShadowBackfillBars > reqBars {
			reqBars = st.ShadowBackfillBars
		}
		_ = store.WriteJSONFile(filepath.Join(cfg.Paths.DataDir, "history_request.json"), map[string]any{
			"need": true, "bars": reqBars, "ts": time.Now().Format(time.RFC3339),
		})
	}

	// brain-only cache fallback (when EA history not ready yet)
	if !freshHistory && thin && e.returnsCache != "" {
		_ = e.loadReturnsCache(cfg)
	}

	if market.ServerTime > 0 {
		e.lastMarketTime = market.ServerTime
	}
}

func (e *Engine) persistReturnsCache(cfg Config) {
	if e.returnsCache == "" {
		return
	}
	rets := e.mem.GetReturns()
	if len(rets) == 0 {
		return
	}
	payload := map[string]any{
		"ts":          time.Now().Format(time.RFC3339),
		"server_time": e.lastMarketTime,
		"returns":     rets,
		"last_bar":    e.mem.LastBarKeyValue(),
	}
	_ = store.WriteJSONFile(e.returnsCache, payload)
}

func (e *Engine) loadReturnsCache(cfg Config) error {
	if e.returnsCache == "" {
		return fmt.Errorf("no cache path")
	}
	var raw struct {
		Returns  map[string][]float64 `json:"returns"`
		LastBar  int64                `json:"last_bar"`
		ServerTime int64              `json:"server_time"`
	}
	if err := store.ReadJSONFile(e.returnsCache, &raw); err != nil {
		return err
	}
	if len(raw.Returns) == 0 {
		return fmt.Errorf("empty cache")
	}
	series := make([]store.HistorySeries, 0, len(raw.Returns))
	for sym, rets := range raw.Returns {
		series = append(series, store.HistorySeries{Symbol: sym, Returns: rets})
	}
	n := e.mem.SeedReturnsFromHistory(store.HistoryPayload{
		ServerTime: raw.ServerTime, Bars: len(series), Reason: "returns_cache", Series: series,
	}, cfg.CorrLookback*3, nil) // already base keys in cache
	if raw.LastBar > 0 {
		// SeedReturnsFromHistory may overwrite LastBarKey; ok
		_ = raw.LastBar
	}
	log.Printf("returns cache loaded: %d series", n)
	return nil
}

func (e *Engine) FetchNews() (news.Calendar, error) {
	cal, err := news.FetchAndSave(e.newsFeedURL, e.cfg.NewsPath)
	if err != nil {
		return cal, err
	}
	e.cal = cal
	return cal, nil
}

func (e *Engine) TrainFromDB() (int, error) {
	wf, err := e.WalkForwardTrain()
	if err != nil {
		return 0, err
	}
	n, _ := wf["train_updates"].(int)
	if n == 0 {
		if f, ok := wf["train_updates"].(float64); ok {
			n = int(f)
		}
	}
	return n, nil
}

func (e *Engine) WalkForwardTrain() (map[string]any, error) {
	if e.database == nil {
		return nil, fmt.Errorf("db not ready")
	}
	samples, err := e.database.ListMLSamples(2000)
	if err != nil {
		return nil, err
	}
	if len(samples) < 8 {
		return nil, fmt.Errorf("need at least 8 ml_samples (have %d)", len(samples))
	}
	train := make([]ml.TrainSample, 0, len(samples))
	for _, s := range samples {
		feat := ml.Features{
			ZScore: s.ZScore, CorrBreak: s.CorrBreak, ArbBps: s.ArbBps,
			Ret: s.Ret, NewsNear: s.NewsNear, Spread: s.Spread,
		}
		if f, ok := ml.UnmarshalFeatures(s.FeaturesJSON); ok {
			feat = f
		}
		fam := s.Family
		if fam == "" {
			fam = familyFromSource(s.Source)
		}
		train = append(train, ml.TrainSample{Features: feat, Label: s.Label, Family: fam})
	}
	// ListMLSamples is newest-first — train per family
	res := e.model.WalkForwardTrain(train, 3, 0.75, 20, 0.04, true)
	if e.modelPath != "" {
		_ = e.model.Save(e.modelPath)
	}
	st := e.GetSettings()
	out := enrichWalkForwardResult(res, st.WalkForwardMinHit, 12)
	out["model"] = e.model.Info()
	e.cfgMu.Lock()
	e.lastWF = out
	e.cfgMu.Unlock()
	return out, nil
}

func (e *Engine) LastWalkForward() map[string]any {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	if e.lastWF == nil {
		return map[string]any{"ok": false, "note": "no walk-forward yet"}
	}
	out := map[string]any{}
	for k, v := range e.lastWF {
		out[k] = v
	}
	return out
}

func (e *Engine) RunBacktest() (backtest.Report, error) {
	returns := e.mem.GetReturns()
	s := e.GetSettings()
	cost := s.BacktestCostBps
	if cost <= 0 {
		cost = 2.5
	}
	rep := backtest.RunMultiPairs(returns, backtest.Config{
		ZEnter: s.ZEnter, ZExit: s.ZExit, Lookback: s.CorrLookback, CostBps: cost,
	}, e.model)
	if e.database != nil {
		_ = e.database.SaveBacktest(rep)
	}
	if !rep.OK {
		return rep, fmt.Errorf("%s", rep.Note)
	}
	return rep, nil
}

func tradeLabel(tr store.TradeResult) float64 {
	buy := strings.Contains(strings.ToLower(tr.Side), "buy")
	if tr.Profit > 0 {
		if buy {
			return 1
		}
		return -1
	}
	if tr.Profit < 0 {
		if buy {
			return -1
		}
		return 1
	}
	return 0
}

func tradeFeatures(tr store.TradeResult) ml.Features {
	feat := ml.Features{ZScore: tr.ZScore, ArbBps: tr.ArbBps, CorrBreak: 0, Spread: 0.2}
	if tr.Corr < 0.65 {
		feat.CorrBreak = 1
	}
	return feat
}

func familyFromSource(source string) string {
	s := strings.ToLower(source)
	if strings.Contains(s, ml.FamilyDirectional) || strings.Contains(s, "breakout") || strings.Contains(s, "news_fade") {
		return ml.FamilyDirectional
	}
	return ml.FamilyMRArb
}

func resolveTradeFamily(strategy, comment string) string {
	fam := ml.FamilyForStrategy(strategy)
	if strategy == "" && comment != "" {
		return ml.FamilyForStrategy(comment)
	}
	if fam == ml.FamilyMRArb && comment != "" {
		if alt := ml.FamilyForStrategy(comment); alt == ml.FamilyDirectional {
			return alt
		}
	}
	return fam
}

func (e *Engine) learnedPath() string {
	return filepath.Join(e.cfg.Paths.DataDir, "ml_learned_tickets.json")
}

func (e *Engine) loadLearnedTickets() {
	if e.learnedTickets == nil {
		e.learnedTickets = map[int]bool{}
	}
	var tickets []int
	if err := store.ReadJSONFile(e.learnedPath(), &tickets); err != nil {
		return
	}
	for _, t := range tickets {
		if t > 0 {
			e.learnedTickets[t] = true
		}
	}
}

func (e *Engine) saveLearnedTickets() {
	if e.learnedTickets == nil {
		return
	}
	out := make([]int, 0, len(e.learnedTickets))
	for t := range e.learnedTickets {
		out = append(out, t)
	}
	_ = store.WriteJSONFile(e.learnedPath(), out)
}

func (e *Engine) alreadyLearned(ticket int) bool {
	if ticket <= 0 {
		return false
	}
	if e.learnedTickets == nil {
		e.learnedTickets = map[int]bool{}
	}
	return e.learnedTickets[ticket]
}

func (e *Engine) markLearned(ticket int) {
	if ticket <= 0 {
		return
	}
	if e.learnedTickets == nil {
		e.learnedTickets = map[int]bool{}
	}
	e.learnedTickets[ticket] = true
}

func (e *Engine) applyTradeLearn(tr store.TradeResult, source string) {
	if e.alreadyLearned(tr.Ticket) {
		if e.database != nil {
			_ = e.database.UpsertTrade(tr.Ticket, tr.Symbol, tr.Side, tr.Lots, tr.OpenPrice, tr.ClosePrice, tr.Profit, tr.OpenTime, tr.CloseTime, tr.Strategy, tr.Comment, "")
		}
		return
	}
	label := tradeLabel(tr)
	feat := e.lookupEntryFeatures(tr.Ticket, tradeFeatures(tr), "")
	fam := resolveTradeFamily(tr.Strategy, tr.Comment)
	fj := ml.MarshalFeatures(feat)
	if label != 0 {
		st := e.GetSettings()
		lr := learnLRForTrade(st, fam, tr.Profit)
		e.model.OnlineUpdateFor(fam, feat, label, lr)
	}
	if e.database != nil {
		_ = e.database.UpsertTrade(tr.Ticket, tr.Symbol, tr.Side, tr.Lots, tr.OpenPrice, tr.ClosePrice, tr.Profit, tr.OpenTime, tr.CloseTime, tr.Strategy, tr.Comment, fj)
		if label != 0 {
			_ = e.database.InsertMLSample(label, feat.ZScore, feat.CorrBreak, feat.ArbBps, feat.Ret, feat.NewsNear, feat.Spread, tr.Profit, source, fam, fj)
		}
	}
	e.markLearned(tr.Ticket)
}

func (e *Engine) ingestTradeResults() {
	path := filepath.Join(e.cfg.Paths.DataDir, "trade_results.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	statePath := filepath.Join(e.cfg.Paths.DataDir, "trade_results.offset")
	var offset int64
	if b, err := os.ReadFile(statePath); err == nil {
		fmt.Sscanf(string(b), "%d", &offset)
	}
	if offset > 0 {
		_, _ = f.Seek(offset, 0)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		line := sc.Bytes()
		var tr store.TradeResult
		if json.Unmarshal(line, &tr) != nil {
			continue
		}
		before := e.alreadyLearned(tr.Ticket)
		e.applyTradeLearn(tr, "trade_result")
		if !before && e.alreadyLearned(tr.Ticket) {
			n++
			log.Printf("learned from trade ticket=%d profit=%.2f label=%.0f", tr.Ticket, tr.Profit, tradeLabel(tr))
		}
	}
	if off, err := f.Seek(0, 1); err == nil {
		_ = os.WriteFile(statePath, []byte(fmt.Sprintf("%d", off)), 0o644)
	}
	if n > 0 {
		e.saveLearnedTickets()
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
	}
}

const jobTradeSync = "trade_sync"

// ingestTradeSyncAsync kicks background ingest so tick never blocks on large dumps.
func (e *Engine) ingestTradeSyncAsync() {
	path := filepath.Join(e.cfg.Paths.DataDir, "trade_sync.json")
	var payload struct {
		TS     string              `json:"ts"`
		Trades []store.TradeResult `json:"trades"`
	}
	if err := store.ReadJSONFile(path, &payload); err != nil || len(payload.Trades) == 0 {
		return
	}
	stampPath := filepath.Join(e.cfg.Paths.DataDir, "trade_sync.ingested")
	if b, err := os.ReadFile(stampPath); err == nil && strings.TrimSpace(string(b)) == payload.TS && payload.TS != "" {
		return
	}
	if !e.tradeSyncRunning.CompareAndSwap(false, true) {
		return
	}
	total := len(payload.Trades)
	if e.jobs != nil {
		_ = e.jobs.begin(jobTradeSync, total, 0, false, "starting")
	}
	go func() {
		defer e.tradeSyncRunning.Store(false)
		n, learned := e.runTradeSync(payload.Trades, payload.TS, stampPath)
		out := map[string]any{"ok": true, "ingested": n, "learned": learned}
		if e.jobs != nil {
			e.jobs.finish(jobTradeSync, out, "")
		}
	}()
}

func (e *Engine) runTradeSync(trades []store.TradeResult, ts, stampPath string) (n, learned int) {
	total := len(trades)
	for i, tr := range trades {
		if tr.Ticket <= 0 {
			continue
		}
		before := e.alreadyLearned(tr.Ticket)
		e.applyTradeLearn(tr, "trade_sync")
		if !before && e.alreadyLearned(tr.Ticket) {
			learned++
		}
		n++
		if e.jobs != nil && (i%20 == 0 || i+1 == total) {
			e.jobs.update(jobTradeSync, func(j *JobProgress) {
				j.Done = i + 1
				j.Total = total
				j.Phase = "ingesting"
				j.Message = fmt.Sprintf("trade_sync %d/%d", i+1, total)
			})
		}
	}
	if ts != "" {
		_ = os.WriteFile(stampPath, []byte(ts), 0o644)
	}
	if learned > 0 {
		e.saveLearnedTickets()
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
	}
	if n > 0 {
		log.Printf("trade_sync ingested %d closed · learned %d new", n, learned)
		e.consolef("ok", "trade_sync", "ingest %d · learned %d", n, learned)
	}
	return n, learned
}

// ingestTradeSync kept for tests / manual sync (sync path).
func (e *Engine) ingestTradeSync() {
	path := filepath.Join(e.cfg.Paths.DataDir, "trade_sync.json")
	var payload struct {
		TS     string              `json:"ts"`
		Trades []store.TradeResult `json:"trades"`
	}
	if err := store.ReadJSONFile(path, &payload); err != nil || len(payload.Trades) == 0 {
		return
	}
	stampPath := filepath.Join(e.cfg.Paths.DataDir, "trade_sync.ingested")
	if b, err := os.ReadFile(stampPath); err == nil && strings.TrimSpace(string(b)) == payload.TS && payload.TS != "" {
		return
	}
	e.runTradeSync(payload.Trades, payload.TS, stampPath)
}

func (e *Engine) maybeFetchNewsAsync() {
	cooldown := 6 * time.Hour
	if e.newsFailStreak > 0 {
		// backoff: 5m → 15m → 45m → … cap 2h (429 must not retry every tick)
		mins := 5 << (e.newsFailStreak - 1) // 5,10,20,40…
		if mins > 120 {
			mins = 120
		}
		cooldown = time.Duration(mins) * time.Minute
	}
	if !e.lastNewsFetch.IsZero() && time.Since(e.lastNewsFetch) <= cooldown {
		return
	}
	if !e.newsFetching.CompareAndSwap(false, true) {
		return
	}
	// mark attempt time so tick doesn't re-spam while in flight
	e.lastNewsFetch = time.Now()
	go func() {
		defer e.newsFetching.Store(false)
		e.consoleLog("busy", "news", "ดึงปฏิทินข่าว…")
		if _, err := e.FetchNews(); err != nil {
			e.newsFailStreak++
			if e.newsFailStreak > 8 {
				e.newsFailStreak = 8
			}
			wait := 5 << (e.newsFailStreak - 1)
			if wait > 120 {
				wait = 120
			}
			log.Printf("news fetch: %v (backoff %dm)", err, wait)
			msg := err.Error()
			if len(msg) > 80 {
				msg = msg[:80] + "…"
			}
			if strings.Contains(msg, "429") {
				e.consolef("warn", "news", "rate-limit 429 — รอ %d นาทีแล้วค่อยลองใหม่", wait)
			} else {
				e.consolef("warn", "news", "fetch failed — รอ %d นาที · %s", wait, msg)
			}
			return
		}
		e.newsFailStreak = 0
		log.Printf("news refreshed: %d events", len(e.cal.Events))
		e.consolef("ok", "news", "โหลด %d events", len(e.cal.Events))
	}()
}

// LearnFromJournal online-updates mr_arb + directional from closed journal trades (new tickets only).
func (e *Engine) LearnFromJournal(limit int) (map[string]any, error) {
	if e.database == nil {
		return nil, fmt.Errorf("db not ready")
	}
	if limit <= 0 {
		limit = 500
	}
	rows, err := e.database.ListTrades(db.TradeFilter{Limit: limit})
	if err != nil {
		return nil, err
	}
	byFam := map[string]int{}
	updated := 0
	skipped := 0
	for _, row := range rows {
		tr := store.TradeResult{
			Ticket: row.Ticket, Symbol: row.Symbol, Side: row.Side, Lots: row.Lots,
			OpenPrice: row.OpenPrice, ClosePrice: row.ClosePrice, Profit: row.Profit,
			OpenTime: row.OpenTime, CloseTime: row.CloseTime,
			Strategy: row.Strategy, Comment: row.Comment,
		}
		if e.alreadyLearned(tr.Ticket) {
			skipped++
			continue
		}
		label := tradeLabel(tr)
		if label == 0 {
			e.markLearned(tr.Ticket) // flat P/L — don't retry forever
			continue
		}
		feat := e.lookupEntryFeatures(tr.Ticket, tradeFeatures(tr), row.FeaturesJSON)
		fam := resolveTradeFamily(tr.Strategy, tr.Comment)
		fj := ml.MarshalFeatures(feat)
		st := e.GetSettings()
		lr := learnLRForTrade(st, fam, tr.Profit)
		e.model.OnlineUpdateFor(fam, feat, label, lr)
		_ = e.database.InsertMLSample(label, feat.ZScore, feat.CorrBreak, feat.ArbBps, feat.Ret, feat.NewsNear, feat.Spread, tr.Profit, "journal_"+fam, fam, fj)
		if fj != "" {
			_ = e.database.UpsertTrade(tr.Ticket, tr.Symbol, tr.Side, tr.Lots, tr.OpenPrice, tr.ClosePrice, tr.Profit, tr.OpenTime, tr.CloseTime, tr.Strategy, tr.Comment, fj)
		}
		e.markLearned(tr.Ticket)
		byFam[fam]++
		updated++
	}
	if updated > 0 {
		e.saveLearnedTickets()
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
	}
	return map[string]any{
		"ok": updated > 0 || skipped > 0, "updated": updated, "skipped": skipped,
		"by_family": byFam, "scanned": len(rows), "model": e.model.Info(),
		"auto": false, "note": "online learn from journal · new tickets only · mr_arb + directional",
	}, nil
}

// maybeAutoLearnJournal periodically learns any new journal tickets (no button needed).
func (e *Engine) maybeAutoLearnJournal() {
	if e.database == nil {
		return
	}
	if !e.lastAutoLearn.IsZero() && time.Since(e.lastAutoLearn) < 3*time.Minute {
		return
	}
	e.lastAutoLearn = time.Now()
	out, err := e.LearnFromJournal(400)
	if err != nil {
		return
	}
	n, _ := out["updated"].(int)
	if n > 0 {
		log.Printf("auto journal-learn: %d tickets %v", n, out["by_family"])
	}
}

func (e *Engine) maybeExit(market store.MarketSnapshot, zByPair map[string]float64, arbByCross map[string]float64) *store.Signal {
	if len(market.Positions) == 0 {
		e.mem.SetExitWatches(nil)
		return nil
	}
	pos := make([]exitx.Position, 0, len(market.Positions))
	for _, p := range market.Positions {
		pos = append(pos, exitx.Position{
			Ticket: p.Ticket, Symbol: p.Symbol, Side: p.Side, Lots: p.Lots,
			OpenPrice: p.OpenPrice, Profit: p.Profit, OpenTime: p.OpenTime,
			Strategy: p.Strategy, Comment: p.Comment,
		})
	}
	quotes := map[string]exitx.Quote{}
	for _, s := range market.Symbols {
		quotes[s.Symbol] = exitx.Quote{Bid: s.Bid, Ask: s.Ask, Point: s.Point}
		quotes[symbols.Base(s.Symbol)] = exitx.Quote{Bid: s.Bid, Ask: s.Ask, Point: s.Point}
	}
	cfg := e.SnapshotConfig()
	st := e.GetSettings()
	decs := exitx.Evaluate(pos, zByPair, arbByCross, quotes, time.Now(), exitx.Config{
		ZExit: cfg.ZExit, ArbExitBps: cfg.ArbExitBps, MaxHoldMinutes: cfg.MaxHoldMinutes,
		ExitMinProfit: st.ExitMinProfit, BasketMaxLoss: st.BasketMaxLoss,
		BreakoutHoldMin: st.BreakoutHoldMin, NewsFadeHoldMin: st.NewsFadeHoldMin,
		BEProfit: st.BEProfit, PartialProfit: st.PartialProfit, PartialPct: st.PartialPct,
		TrailStart: st.TrailStart, TrailPoints: st.TrailPoints,
	})

	watches := []string{}
	var act *exitx.Decision
	for i := range decs {
		d := &decs[i]
		if d.Action == "watch" {
			watches = append(watches, strings.Join(d.Reasons, "; "))
			continue
		}
		if act == nil && (d.Action == "close" || d.Action == "partial" || d.Action == "modify") {
			act = d
		}
	}
	e.mem.SetExitWatches(watches)
	if act == nil {
		return nil
	}
	action := act.Action
	if action == "" {
		action = "close"
	}
	sig := store.Signal{
		Seq: e.mem.NextSeq(), TS: time.Now().Format(time.RFC3339),
		Action: action, Symbol: act.Symbol, Ticket: act.Ticket, Legs: act.Legs,
		Strategy: act.Strategy, Confidence: 0.95,
		Reasons: strings.Join(act.Reasons, "; "),
		ClosePct: act.ClosePct, ModifySL: act.ModifySL,
		Explain: act.Reasons, SLPoints: 300, TPPoints: 450,
	}
	return &sig
}

func (e *Engine) persistDecision(d store.Decision) {
	if e.database == nil {
		return
	}
	_ = e.database.InsertDecision(d.TS, d.Event, d.Strategy, d.Symbol, d.Symbols, d.Confidence, d.Decision, d.Reasons, d.Corr, d.ZScore, d.ArbBps, d.News, d.Explain)
}
