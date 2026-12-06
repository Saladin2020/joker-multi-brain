package engine

import (
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"joker/brain/internal/alert"
	"joker/brain/internal/arb"
	"joker/brain/internal/corr"
	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/news"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/shadowlab"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

type Config struct {
	Paths            store.Paths
	NewsPath         string
	EvalEvery        time.Duration
	MinArbBps        float64
	CorrLookback     int
	CorrBaseline     float64
	CorrBreakDelta   float64
	ZEnter           float64
	ZExit            float64
	ArbExitBps       float64
	NewsWindowMin    float64
	MinMLConfidence  float64
	AllowTrade       bool
	MaxHoldMinutes   float64
	EntryCooldownSec int
	StaleMarketSec   int
}

type Engine struct {
	cfg             Config
	cfgMu           sync.Mutex
	settings        Settings
	settingsPath    string
	mem             *store.Memory
	model           *ml.StubModel
	cal             news.Calendar
	stopCh          chan struct{}
	holdSignalUntil time.Time
	database        *db.DB
	modelPath       string
	newsFeedURL     string
	lastNewsFetch   time.Time
	newsFailStreak  int
	lastMarketTime  int64
	lastHistorySeed time.Time
	returnsCache    string
	lastHistory     store.HistoryPayload
	alerter         *alert.Sender
	lastEntryAt     map[string]time.Time
	lastMarketSeen  time.Time
	eaOfflineAlerted bool
	haltAlerted     bool
	lastWF          map[string]any
	lastEquitySnap  time.Time
	equityPeak      float64
	lastEODAlertDay string
	ddAlertedLevel  float64
	learnedTickets  map[int]bool
	lastAutoLearn   time.Time
	lastAdaptPairs  time.Time
	lastPairsReplay time.Time
	lastPairsLabAuto time.Time
	pendingFeats    []pendingEntryFeat
	ticketFeats          map[int]ml.Features
	shadow               *shadowlab.Lab
	pairsPaper           *pairslab.Lab
	shadowBackfillPending bool
	lastShadowBackfill    time.Time
	jobs                  *jobTracker
	backfillPersistMu     sync.Mutex
	learnCh               chan learnBatch
	newsFetching          atomic.Bool
	tradeSyncRunning      atomic.Bool
	actMu                 sync.Mutex
	actPhase              string
	actDetail             string
	actAt                 time.Time
	shadowActMu           sync.Mutex
	shadowActAt           map[string]time.Time // indicator → last open/close activity
	pairsActMu            sync.Mutex
	pairsActAt            map[string]time.Time // pair key → last paper open/close
	demoteStrikeMu        sync.Mutex
	demoteStrikes         map[string]int // indicator → consecutive bad gate checks
	lastPairsBackfill     time.Time
	lastPairsScanLog      time.Time
	console               *consoleBuf
}

func New(cfg Config, mem *store.Memory, model *ml.StubModel) *Engine {
	if cfg.ZExit <= 0 {
		cfg.ZExit = 0.5
	}
	if cfg.ArbExitBps <= 0 {
		cfg.ArbExitBps = 1
	}
	if cfg.MaxHoldMinutes <= 0 {
		cfg.MaxHoldMinutes = 240
	}
	if cfg.EntryCooldownSec <= 0 {
		cfg.EntryCooldownSec = 180
	}
	if cfg.StaleMarketSec <= 0 {
		cfg.StaleMarketSec = 30
	}
	e := &Engine{
		cfg: cfg, mem: mem, model: model, stopCh: make(chan struct{}),
		settings: DefaultSettings(), alerter: alert.New(alert.Config{}),
		lastEntryAt: map[string]time.Time{}, learnedTickets: map[int]bool{},
		ticketFeats: map[int]ml.Features{}, shadow: shadowlab.New(), pairsPaper: pairslab.New(),
		jobs: newJobTracker(), shadowActAt: map[string]time.Time{}, pairsActAt: map[string]time.Time{},
		demoteStrikes: map[string]int{},
		console: &consoleBuf{}, learnCh: make(chan learnBatch, 4),
	}
	e.consoleLog("ok", "brain", "Joker Brain started")
	e.loadLearnedTickets()
	e.loadTicketFeatures()
	if cal, err := news.Load(cfg.NewsPath); err == nil {
		e.cal = cal
		log.Printf("news calendar loaded: %d events from %s", len(cal.Events), cfg.NewsPath)
	} else {
		log.Printf("news calendar not loaded (%v) — continuing without", err)
	}
	// seed seq from clock + existing signal so restarts don't reuse low seq
	seed := int(time.Now().Unix() % 1000000000)
	var old store.Signal
	if err := store.ReadJSONFile(cfg.Paths.SignalFile(), &old); err == nil && old.Seq > seed {
		seed = old.Seq
	}
	mem.SeedSeq(seed)
	log.Printf("signal seq seeded at %d", seed)
	return e
}

// WritePingSignal publishes an IPC ping for EA to acknowledge (no trade).
func (e *Engine) WritePingSignal() (store.Signal, error) {
	sig := store.Signal{
		Seq:        e.mem.NextSeq(),
		TS:         time.Now().Format(time.RFC3339),
		Action:     "skip",
		Strategy:   "ipc_ping",
		Confidence: 1,
		Reasons:    "ipc_ping",
		Explain:    []string{"manual IPC ping from dashboard/API"},
		SLPoints:   300,
		TPPoints:   450,
	}
	if err := store.WriteJSONFile(e.cfg.Paths.SignalFile(), sig); err != nil {
		return sig, err
	}
	e.mem.SetSignal(sig)
	e.holdSignalUntil = time.Now().Add(6 * time.Second)
	e.mem.SetNote(fmt.Sprintf("ipc_ping sent seq=%d — wait EA status=pong", sig.Seq))
	return sig, nil
}

// WriteCloseSignal asks EA to close a ticket or symbol.
func (e *Engine) WriteCloseSignal(ticket int, symbol string) (store.Signal, error) {
	sig := store.Signal{
		Seq: e.mem.NextSeq(), TS: time.Now().Format(time.RFC3339),
		Action: "close", Symbol: symbol, Ticket: ticket,
		Strategy: "manual_close", Confidence: 1,
		Reasons: "dashboard_close",
		Explain: []string{"manual close from dashboard"},
		SLPoints: 300, TPPoints: 450,
	}
	if err := store.WriteJSONFile(e.cfg.Paths.SignalFile(), sig); err != nil {
		return sig, err
	}
	e.mem.SetSignal(sig)
	e.holdSignalUntil = time.Now().Add(5 * time.Second)
	e.mem.SetNote(fmt.Sprintf("manual close ticket=%d symbol=%s seq=%d", ticket, symbol, sig.Seq))
	e.alert("exit", "Manual close", fmt.Sprintf("ticket=%d symbol=%s", ticket, symbol))
	return sig, nil
}

// WriteFlattenSignal asks EA to close all magic positions.
func (e *Engine) WriteFlattenSignal() (store.Signal, error) {
	sig := store.Signal{
		Seq: e.mem.NextSeq(), TS: time.Now().Format(time.RFC3339),
		Action: "flatten", Strategy: "manual_flatten", Confidence: 1,
		Reasons: "dashboard_flatten",
		Explain: []string{"manual flatten from dashboard"},
		SLPoints: 300, TPPoints: 450,
	}
	if err := store.WriteJSONFile(e.cfg.Paths.SignalFile(), sig); err != nil {
		return sig, err
	}
	e.mem.SetSignal(sig)
	e.holdSignalUntil = time.Now().Add(6 * time.Second)
	e.mem.SetNote(fmt.Sprintf("manual flatten seq=%d", sig.Seq))
	e.alert("exit", "Manual flatten", "close all magic positions")
	return sig, nil
}

// WriteTestTradeSignal forces a real single-leg buy/sell for IPC verification (min lot on EA).
func (e *Engine) WriteTestTradeSignal(side, symbol string) (store.Signal, error) {
	if side != "buy" && side != "sell" {
		side = "buy"
	}
	market, _, _, _, _, _, _ := e.mem.Snapshot()
	if symbol == "" {
		if len(market.Symbols) > 0 {
			symbol = market.Symbols[0].Symbol
		} else {
			symbol = "EURUSDm"
		}
	}
	sig := store.Signal{
		Seq:        e.mem.NextSeq(),
		TS:         time.Now().Format(time.RFC3339),
		Action:     side,
		Symbol:     symbol,
		Symbols:    symbol,
		Strategy:   "test_trade",
		Confidence: 0.99,
		Reasons:    "manual_test_trade_from_dashboard",
		Explain:    []string{"FORCED test order via /api/test-trade — EA should OrderSend min lot"},
		SLPoints:   300,
		TPPoints:   450,
	}
	if err := store.WriteJSONFile(e.cfg.Paths.SignalFile(), sig); err != nil {
		return sig, err
	}
	e.mem.SetSignal(sig)
	e.holdSignalUntil = time.Now().Add(8 * time.Second)
	e.mem.SetNote(fmt.Sprintf("TEST TRADE sent %s %s seq=%d — watch EA state=test_traded", side, symbol, sig.Seq))
	e.alert("entry", "Test trade "+side+" "+symbol, fmt.Sprintf("seq=%d", sig.Seq))
	return sig, nil
}

func (e *Engine) Memory() *store.Memory   { return e.mem }
func (e *Engine) Model() *ml.StubModel    { return e.model }
func (e *Engine) Calendar() news.Calendar { return e.cal }
func (e *Engine) Alerter() *alert.Sender  { return e.alerter }
func (e *Engine) Paths() store.Paths {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	return e.cfg.Paths
}

// marketFreshness prefers tick-seen time, but falls back to market.json mtime
// so EA stays "online" when a long SQLite job (lab backfill learn) blocks tick().
func (e *Engine) marketFreshness() (seen time.Time, age float64) {
	e.cfgMu.Lock()
	seen = e.lastMarketSeen
	e.cfgMu.Unlock()
	path := e.cfg.Paths.MarketFile()
	if path != "" {
		if fi, err := os.Stat(path); err == nil {
			mt := fi.ModTime()
			if seen.IsZero() || mt.After(seen) {
				seen = mt
			}
		}
	}
	if seen.IsZero() {
		return seen, -1
	}
	return seen, time.Since(seen).Seconds()
}

// heavyLabJobsRunning is true while a job holds SQLite long enough that paper-lab
// DB writes would stall tick. Includes soft learn/rescore — decide still runs;
// only paper labs are skipped.
func (e *Engine) heavyLabJobsRunning() bool {
	if e.jobs == nil {
		return false
	}
	return e.jobs.isRunning(jobLabBackfill) ||
		e.jobs.isRunning(jobPairsBackfill) ||
		e.jobs.isRunning(jobLabLearn) ||
		e.jobs.isRunning(jobPairsLearn)
}

// marketHeartbeat refreshes lastMarketSeen from market.json without waiting on tick().
func (e *Engine) marketHeartbeat() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case <-ticker.C:
			path := e.cfg.Paths.MarketFile()
			if path == "" {
				continue
			}
			fi, err := os.Stat(path)
			if err != nil {
				continue
			}
			mt := fi.ModTime()
			e.cfgMu.Lock()
			if e.lastMarketSeen.IsZero() || mt.After(e.lastMarketSeen) {
				e.lastMarketSeen = mt
			}
			e.cfgMu.Unlock()
		}
	}
}

// Health reports EA/market freshness for the dashboard watchdog.
func (e *Engine) Health() map[string]any {
	cfg := e.SnapshotConfig()
	staleSec := cfg.StaleMarketSec
	if staleSec <= 0 {
		staleSec = 30
	}
	_, age := e.marketFreshness()
	stale := age < 0 || age > float64(staleSec)
	st := e.GetSettings()
	reg := e.CurrentRegime(st)
	wf := e.LastWalkForward()
	wfPassed, _ := wf["passed"].(bool)
	out := map[string]any{
		"ok":               !stale,
		"market_age_sec":   age,
		"stale_market_sec": staleSec,
		"ea_online":        !stale,
		"ts":               time.Now().Format(time.RFC3339),
		"regime":           reg,
		"gates": map[string]any{
			"regime_gate":        st.EnableRegimeGate,
			"pairs_live_require_ev": st.PairsLiveRequireEV,
			"promote_fdr":        st.PromoteFDR,
			"require_walk_forward": st.RequireWalkForward,
			"walk_forward_passed": wfPassed,
			"walk_forward_at":    wf["at"],
		},
	}
	// activity light without re-entering Health (avoid recursion)
	act := e.activityWithoutHealth(!stale, age)
	out["activity"] = act
	return out
}

func (e *Engine) activityWithoutHealth(eaOnline bool, age float64) map[string]any {
	e.actMu.Lock()
	phase, detail, at := e.actPhase, e.actDetail, e.actAt
	e.actMu.Unlock()
	phaseAge := -1.0
	if !at.IsZero() {
		phaseAge = time.Since(at).Seconds()
	}
	running := []map[string]any{}
	busy := false
	primary, primaryDetail := "", ""
	pct := 0.0
	if e.jobs != nil {
		for _, j := range e.jobs.listRunning() {
			busy = true
			msg := j.Message
			if msg == "" {
				msg = j.Phase
			}
			running = append(running, map[string]any{
				"kind": j.Kind, "label_th": jobLabelTH(j.Kind),
				"phase": j.Phase, "message": msg, "pct": j.Pct,
				"done": j.Done, "total": j.Total, "closed": j.Closed,
			})
			if primary == "" {
				primary, primaryDetail, pct = jobLabelTH(j.Kind), msg, j.Pct
			}
		}
	}
	if e.newsFetching.Load() {
		busy = true
		running = append(running, map[string]any{"kind": "news", "label_th": "ดึงข่าว", "message": "fetch calendar"})
		if primary == "" {
			primary, primaryDetail = "ดึงข่าว", "fetch calendar"
		}
	}
	if e.tradeSyncRunning.Load() && primary == "" {
		busy = true
		primary = "Trade sync"
	}
	if phase != "" && phase != "idle" && phaseAge >= 0 && phaseAge < 8 {
		busy = true
		if primary == "" {
			primary, primaryDetail = phaseLabelTH(phase), detail
		}
	}
	light, label := "ok", "พร้อม · รอ tick"
	if !eaOnline {
		light, label = "offline", "EA offline"
		if age >= 0 {
			primaryDetail = fmt.Sprintf("market %.0fs ago", age)
		}
	} else if busy {
		light = "busy"
		if primary != "" {
			label = primary
		} else {
			label = "กำลังทำงาน"
		}
	} else if age >= 0 && age < 5 {
		label = "พร้อม · รับ market แล้ว"
	}
	return map[string]any{
		"light": light, "busy": busy, "label": label, "label_th": label,
		"detail": primaryDetail, "pct": pct, "phase": phase, "phase_age_sec": phaseAge,
		"jobs": running, "ea_online": eaOnline, "market_age_sec": age,
		"ts": time.Now().Format(time.RFC3339),
	}
}

func (e *Engine) ReloadNews() error {
	cal, err := news.Load(e.cfg.NewsPath)
	if err != nil {
		return err
	}
	e.cal = cal
	return nil
}

func (e *Engine) Start() {
	go func() {
		e.setActivity("policy_rescore", "retag historical ML picks")
		defer e.clearActivityIf("policy_rescore")
		e.consoleLog("busy", "policy", "rescore ข้อมูลย้อนหลัง…")
		n, err := e.RescoreShadowPolicyPicks()
		if err != nil {
			log.Printf("shadow policy rescore: %v", err)
			e.consolef("error", "policy", "rescore failed: %v", err)
			return
		}
		if n > 0 {
			log.Printf("shadow policy rescore: retagged %d historical legs", n)
			e.consolef("ok", "policy", "retag แล้ว %d ขา", n)
		} else {
			e.consoleLog("info", "policy", "ไม่มีขาให้ retag")
		}
	}()
	e.startLearnWorker()
	// Kick walk-forward so RequireWalkForward live gates can pass after restart.
	if e.GetSettings().RequireWalkForward {
		go func() {
			time.Sleep(3 * time.Second)
			out := e.StartWalkForwardTrain()
			e.consolef("info", "walk_forward", "boot train started=%v", out["started"])
		}()
	}
	go e.marketHeartbeat()
	go e.loop()
}

func (e *Engine) Stop() { close(e.stopCh) }

func (e *Engine) loop() {
	for {
		cfg := e.SnapshotConfig()
		wait := cfg.EvalEvery
		if wait < 500*time.Millisecond {
			wait = 2 * time.Second
		}
		select {
		case <-e.stopCh:
			return
		case <-time.After(wait):
			e.tick()
		}
	}
}

func (e *Engine) tick() {
	e.setActivity("tick", "อ่าน market / decide")
	defer e.clearActivityIf("tick")
	if time.Now().Before(e.holdSignalUntil) {
		e.setActivity("tick", "hold signal สำหรับ EA")
		e.mem.SetNote("holding signal for EA (ping/test window)")
		return
	}
	cfg := e.SnapshotConfig()
	var market store.MarketSnapshot
	if err := store.ReadJSONFile(cfg.Paths.MarketFile(), &market); err != nil {
		e.setActivity("tick", "รอ market.json จาก EA")
		e.mem.SetNote("waiting for EA market.json: " + err.Error())
		e.watchdogOffline(true, err.Error())
		return
	}
	e.cfgMu.Lock()
	e.lastMarketSeen = time.Now()
	e.cfgMu.Unlock()
	e.watchdogOffline(false, "")
	e.mem.SetMarket(market)
	if !e.heavyLabJobsRunning() {
		e.maybeSnapEquity(market)
	}

	var status store.EAStatus
	if err := store.ReadJSONFile(cfg.Paths.StatusFile(), &status); err == nil {
		e.mem.SetStatus(status)
	}

	if market.HaltedDaily {
		if !e.haltAlerted {
			e.haltAlerted = true
			e.alert("halt", "Daily loss halt", fmt.Sprintf("equity=%.2f heat=%.3f%%", market.Equity, market.HeatPct))
		}
	} else {
		e.haltAlerted = false
	}

	e.ensureHistoryContinuity(cfg, market)
	e.mem.PushMarketReturns(market, cfg.CorrLookback*3, symbols.Base)
	returns := e.mem.GetReturns()
	matrix := corr.SanitizeMatrix(corr.Matrix(returns))
	e.mem.SetCorr(matrix, returns)
	e.persistReturnsCache(cfg)

	brokerOf := make([]string, 0, len(market.Symbols))
	quotes := map[string]arb.Quote{}
	currencies := map[string]bool{}
	for _, s := range market.Symbols {
		brokerOf = append(brokerOf, s.Symbol)
		base := symbols.Base(s.Symbol)
		quotes[base] = arb.Quote{Symbol: base, Bid: s.Bid, Ask: s.Ask}
		for _, c := range symbols.Currencies(s.Symbol) {
			currencies[c] = true
		}
	}
	symIndex := symbols.Index(brokerOf)
	curList := make([]string, 0, len(currencies))
	for c := range currencies {
		curList = append(curList, c)
	}

	// news fetch off tick (network must not block decide)
	e.maybeFetchNewsAsync()

	e.bindOpenPositionFeatures(market)
	e.ingestTradeResults()
	e.ingestTradeSyncAsync()
	e.maybeRequestHistorySync()
	e.maybeAutoLearnJournal()
	e.maybeAdaptStatArb()
	e.maybeReplayPairsLosses()
	e.maybeAutoPairsLab()
	if e.shadowBackfillPending || e.lastShadowBackfill.IsZero() {
		e.shadowBackfillPending = false
		e.maybeBackfillShadowLab(false)
		e.lastShadowBackfill = time.Now()
	}
	// Skip paper-lab DB work while backfill is learning — MaxOpenConns(1) would
	// stall this tick for minutes and falsely mark EA offline / STALE.
	if e.heavyLabJobsRunning() {
		e.setActivity("tick", "skip labs — backfill learning (yield SQLite)")
	} else {
		e.setActivity("pairs_lab", "paper tick")
		e.runPairsPaperLab(market, returns)
		if e.lastPairsBackfill.IsZero() && e.GetSettings().ShadowBackfill {
			e.lastPairsBackfill = time.Now()
			_ = e.StartBackfillPairsLab(false)
		}
		e.setActivity("shadow", "Shadow Lab tick")
		e.runShadowLab(market, returns)
	}
	e.setActivity("tick", "decide / risk")
	e.maybeRiskAlerts(market)

	bo := news.CheckBlackout(e.cal, time.Now(), cfg.NewsWindowMin, curList)
	tri := arb.EvaluateTriangles(quotes, cfg.MinArbBps)

	zByPair := pairZMap(returns, cfg.CorrLookback)
	arbByCross := map[string]float64{}
	for _, t := range tri {
		arbByCross[t.LegC] = t.EdgeBps
	}

	// exits have priority over new entries
	if exitSig := e.maybeExit(market, zByPair, arbByCross); exitSig != nil {
		if err := store.WriteJSONFile(cfg.Paths.SignalFile(), *exitSig); err != nil {
			log.Printf("write exit signal: %v", err)
		}
		e.mem.SetSignal(*exitSig)
		dec := toDecision(*exitSig, exitSig.Action, exitSig.Explain)
		e.mem.PushDecision(dec)
		_ = store.AppendJSONL(cfg.Paths.BrainDecisionsFile(), dec)
		e.persistDecision(dec)
		e.mem.SetNote(fmt.Sprintf("EXIT seq=%d %s %s — %s", exitSig.Seq, exitSig.Action, exitSig.Symbol, exitSig.Reasons))
		e.alert("exit", strings.ToUpper(exitSig.Action)+" "+exitSig.Symbol, exitSig.Reasons)
		return
	}

	sig, decision := e.decide(cfg, market, returns, matrix, tri, bo, symIndex)
	sig.Seq = e.mem.NextSeq()
	sig.TS = time.Now().Format(time.RFC3339)

	if err := store.WriteJSONFile(cfg.Paths.SignalFile(), sig); err != nil {
		log.Printf("write signal: %v", err)
	}
	e.mem.SetSignal(sig)
	e.mem.PushDecision(decision)
	_ = store.AppendJSONL(cfg.Paths.BrainDecisionsFile(), decision)
	e.persistDecision(decision)

	if sig.Action == "basket" || sig.Action == "buy" || sig.Action == "sell" || sig.Action == "paper" {
		e.queueEntryFeatures(sig)
		e.markEntry(basketKey(sig.Strategy, sig.Legs, sig.Symbol))
		kind := "entry"
		if sig.Action == "paper" {
			kind = "paper"
		}
		e.alert(kind, strings.ToUpper(sig.Action)+" "+sig.Symbol,
			fmt.Sprintf("strategy=%s conf=%.2f\n%s\n%s", sig.Strategy, sig.Confidence, sig.Legs, sig.Reasons))
	}

	projLog := filepath.Join(filepath.Dir(filepath.Dir(cfg.NewsPath)), "logs", "brain_decisions.jsonl")
	_ = store.AppendJSONL(projLog, decision)

	e.mem.SetNote(fmt.Sprintf("eval ok seq=%d action=%s symbol=%s conf=%.2f",
		sig.Seq, sig.Action, sig.Symbol, sig.Confidence))
}

func (e *Engine) alert(kind, title, body string) {
	e.alertCool(kind, title, body, 60*time.Second)
}

func (e *Engine) alertCool(kind, title, body string, cool time.Duration) {
	if e.alerter == nil {
		return
	}
	go e.alerter.SendCooldown(kind, title, body, cool)
}

func (e *Engine) maybeRiskAlerts(market store.MarketSnapshot) {
	st := e.GetSettings()
	if !st.AlertEnabled {
		return
	}
	eq, bal := market.Equity, market.Balance
	if eq <= 0 {
		return
	}
	if eq > e.equityPeak {
		e.equityPeak = eq
		e.ddAlertedLevel = 0
	}
	peak := e.equityPeak
	if bal > peak {
		peak = bal
		e.equityPeak = peak
	}
	if peak > 0 && st.AlertDrawdownPct > 0 {
		dd := (peak - eq) / peak * 100
		if dd >= st.AlertDrawdownPct && dd > e.ddAlertedLevel+0.4 {
			e.ddAlertedLevel = dd
			e.alertCool("drawdown", "Equity drawdown",
				fmt.Sprintf("DD %.2f%% from peak %.2f · equity=%.2f balance=%.2f open=%d",
					dd, peak, eq, bal, market.OpenTrades),
				30*time.Minute)
		}
	}
	hour := st.AlertEODHourLocal
	now := time.Now()
	if now.Hour() < hour {
		return
	}
	dayKey := now.Format("2006-01-02")
	if e.lastEODAlertDay == dayKey {
		return
	}
	e.lastEODAlertDay = dayKey
	body := fmt.Sprintf("equity=%.2f balance=%.2f delta=%.2f open=%d heat=%.3f%%",
		eq, bal, eq-bal, market.OpenTrades, market.HeatPct)
	if e.database != nil {
		cal := e.database.ProfitCalendar(now.Year(), int(now.Month()))
		if tp, ok := cal["today_profit"].(float64); ok {
			tt, _ := cal["today_trades"].(int)
			body += fmt.Sprintf("\ntoday P/L=%.2f · %d JMB trades", tp, tt)
		}
	}
	e.alertCool("eod", "End of day summary", body, 20*time.Hour)
}

func (e *Engine) maybeRequestHistorySync() {
	cfg := e.SnapshotConfig()
	marker := filepath.Join(cfg.Paths.DataDir, "trade_sync.json")
	req := filepath.Join(cfg.Paths.DataDir, "sync_request.json")
	if _, err := os.Stat(req); err == nil {
		return // EA still processing
	}
	info, err := os.Stat(marker)
	need := err != nil
	if !need && time.Since(info.ModTime()) > 10*time.Minute {
		need = true
	}
	if !need {
		return
	}
	_ = store.WriteJSONFile(req, map[string]any{
		"ts": time.Now().Format(time.RFC3339), "days": 2, "reason": "periodic",
	})
}

func (e *Engine) watchdogOffline(offline bool, detail string) {
	if offline {
		if !e.eaOfflineAlerted {
			e.eaOfflineAlerted = true
			e.alert("offline", "EA / market.json stale", detail)
		}
		return
	}
	if e.eaOfflineAlerted {
		e.eaOfflineAlerted = false
		e.alert("online", "EA market.json back", "feed resumed")
	}
}

func skipSignal(strategy, symbol string, conf float64, reasons, newsStr string, arbBps, c, z float64) store.Signal {
	return store.Signal{
		Action: "skip", Symbol: symbol, Strategy: strategy, Confidence: safeF(conf),
		Reasons: reasons, News: newsStr, ArbBps: safeF(arbBps), Corr: safeF(c), ZScore: safeF(z),
		SLPoints: 300, TPPoints: 450,
	}
}

func safeF(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func toDecision(sig store.Signal, decision string, explain []string) store.Decision {
	return store.Decision{
		TS: time.Now().Format(time.RFC3339), Event: "brain_eval",
		Strategy: sig.Strategy, Symbol: sig.Symbol, Symbols: sig.Symbols,
		Confidence: sig.Confidence, Decision: decision, Reasons: sig.Reasons,
		Corr: sig.Corr, ZScore: sig.ZScore, ArbBps: sig.ArbBps, News: sig.News,
		Explain: explain,
	}
}

func boolToF(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func avgSpread(m store.MarketSnapshot) float64 {
	if len(m.Symbols) == 0 {
		return 0
	}
	var s float64
	for _, x := range m.Symbols {
		s += x.Spread
	}
	return s / float64(len(m.Symbols))
}

func lastRet(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	return xs[len(xs)-1]
}

func applyPaper(sig store.Signal, paper bool) store.Signal {
	if !paper {
		return sig
	}
	if sig.Action != "basket" && sig.Action != "buy" && sig.Action != "sell" {
		return sig
	}
	sig.Explain = append([]string{"paper_mode: shadow only — ไม่เปิดออเดอร์จริง"}, sig.Explain...)
	sig.Reasons = "PAPER: " + sig.Reasons
	sig.Action = "paper"
	return sig
}

// entryCostOK checks broker spread (+ overnight swap estimate). If edgeBps>0 also require edge ≥ cost+buffer.
func entryCostOK(market store.MarketSnapshot, legs string, edgeBps, maxSpreadPts, bufferBps float64) (bool, string) {
	cost, maxSpr, detail := estimateEntryCostBps(market, legs)
	if maxSpreadPts > 0 && maxSpr > maxSpreadPts {
		return false, fmt.Sprintf("spread_too_wide: max=%.1f > %.1f pts · %s", maxSpr, maxSpreadPts, detail)
	}
	if edgeBps > 0 {
		need := cost + bufferBps
		if edgeBps < need {
			return false, fmt.Sprintf("edge_lt_cost: edge=%.2f < cost+buf=%.2f · %s", edgeBps, need, detail)
		}
		return true, fmt.Sprintf("cost_ok: edge=%.2f ≥ %.2f (%s)", edgeBps, need, detail)
	}
	return true, fmt.Sprintf("cost_est: %s", detail)
}

func estimateEntryCostBps(market store.MarketSnapshot, legs string) (costBps, maxSpread float64, detail string) {
	idx := map[string]store.SymbolTick{}
	for _, s := range market.Symbols {
		idx[s.Symbol] = s
		idx[symbols.Base(s.Symbol)] = s
	}
	parts := strings.Split(legs, ",")
	var sum float64
	var bits []string
	n := 0
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		sym := part
		side := "buy"
		if i := strings.Index(part, ":"); i >= 0 {
			sym = part[:i]
			side = strings.ToLower(part[i+1:])
		}
		s, ok := idx[sym]
		if !ok {
			s, ok = idx[symbols.Base(sym)]
		}
		if !ok {
			continue
		}
		n++
		if s.Spread > maxSpread {
			maxSpread = s.Spread
		}
		mid := (s.Bid + s.Ask) / 2
		if mid <= 0 {
			mid = s.Bid
		}
		point := s.Point
		if point <= 0 {
			point = 0.0001
		}
		// open cost ≈ 1× spread in price → bps
		sprBps := 0.0
		if mid > 0 {
			sprBps = s.Spread * point / mid * 10000
		}
		swap := s.SwapLong
		if side == "sell" {
			swap = s.SwapShort
		}
		swapBps := 0.0
		if mid > 0 && swap != 0 {
			// rough 1-day swap in price terms (broker quote units) → bps
			swapBps = math.Abs(swap) / mid * 10000
			if swapBps > 5 { // clamp absurd swap units
				swapBps = 5
			}
		}
		leg := sprBps + swapBps
		sum += leg
		bits = append(bits, fmt.Sprintf("%s spr=%.1f≈%.2fbps swap≈%.2fbps", sym, s.Spread, sprBps, swapBps))
	}
	if n == 0 {
		return 0, 0, "no_leg_quotes"
	}
	return sum, maxSpread, fmt.Sprintf("legs=%d cost≈%.2fbps maxSpr=%.1f [%s]", n, sum, maxSpread, strings.Join(bits, "; "))
}

// maybeSnapEquity records live equity/balance ~every 20s when values are present.
func (e *Engine) maybeSnapEquity(market store.MarketSnapshot) {
	if e.database == nil {
		return
	}
	if market.Equity <= 0 && market.Balance <= 0 {
		return
	}
	now := time.Now()
	if !e.lastEquitySnap.IsZero() && now.Sub(e.lastEquitySnap) < 20*time.Second {
		return
	}
	e.lastEquitySnap = now
	_ = e.database.InsertEquitySnapshot(
		now.Format(time.RFC3339),
		market.Equity, market.Balance,
		market.OpenTrades, market.HeatPct,
	)
}

