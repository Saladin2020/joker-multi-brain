package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/db"
	"joker/brain/internal/engine"
	"joker/brain/internal/news"
	"joker/brain/internal/store"
)

type Server struct {
	Eng *engine.Engine
	Mux *http.ServeMux
	Web http.FileSystem
}

func New(eng *engine.Engine, webFS http.FileSystem) *Server {
	s := &Server{Eng: eng, Mux: http.NewServeMux(), Web: webFS}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.Mux.HandleFunc("/api/health", s.handleHealth)
	s.Mux.HandleFunc("/api/status", s.handleStatus)
	s.Mux.HandleFunc("/api/market", s.handleMarket)
	s.Mux.HandleFunc("/api/signal", s.handleSignal)
	s.Mux.HandleFunc("/api/decisions", s.handleDecisions)
	s.Mux.HandleFunc("/api/corr", s.handleCorr)
	s.Mux.HandleFunc("/api/news", s.handleNews)
	s.Mux.HandleFunc("/api/news/reload", s.handleNewsReload)
	s.Mux.HandleFunc("/api/ml", s.handleML)
	s.Mux.HandleFunc("/api/ml/decision", s.handleMLDecision)
	s.Mux.HandleFunc("/api/forecast", s.handleForecast)
	s.Mux.HandleFunc("/api/ml/train", s.handleMLTrain)
	s.Mux.HandleFunc("/api/ml/learn-journal", s.handleMLLearnJournal)
	s.Mux.HandleFunc("/api/backtest", s.handleBacktest)
	s.Mux.HandleFunc("/api/trades", s.handleTrades)
	s.Mux.HandleFunc("/api/journal", s.handleJournal)
	s.Mux.HandleFunc("/api/settings", s.handleSettings)
	s.Mux.HandleFunc("/api/charts", s.handleCharts)
	s.Mux.HandleFunc("/api/calendar", s.handleCalendar)
	s.Mux.HandleFunc("/api/lab", s.handleLab)
	s.Mux.HandleFunc("/api/lab/detail", s.handleLabDetail)
	s.Mux.HandleFunc("/api/lab/promote", s.handleLabPromote)
	s.Mux.HandleFunc("/api/lab/demote", s.handleLabDemote)
	s.Mux.HandleFunc("/api/lab/update-exit", s.handleLabUpdateExit)
	s.Mux.HandleFunc("/api/lab/backfill", s.handleLabBackfill)
	s.Mux.HandleFunc("/api/lab/rescore-policy", s.handleLabRescorePolicy)
	s.Mux.HandleFunc("/api/pairs-lab", s.handlePairsLab)
	s.Mux.HandleFunc("/api/pairs-lab/detail", s.handlePairsLabDetail)
	s.Mux.HandleFunc("/api/pairs-lab/promote", s.handlePairsLabPromote)
	s.Mux.HandleFunc("/api/pairs-lab/demote", s.handlePairsLabDemote)
	s.Mux.HandleFunc("/api/pairs-lab/backfill", s.handlePairsLabBackfill)
	s.Mux.HandleFunc("/api/console", s.handleConsole)
	s.Mux.HandleFunc("/api/jobs/", s.handleJobStatus)
	s.Mux.HandleFunc("/api/positions", s.handlePositions)
	s.Mux.HandleFunc("/api/close", s.handleClose)
	s.Mux.HandleFunc("/api/flatten", s.handleFlatten)
	s.Mux.HandleFunc("/api/ping-ea", s.handlePingEA)
	s.Mux.HandleFunc("/api/test-trade", s.handleTestTrade)
	// Agent bridge (Cursor chat ↔ brain): analyze / paper / playbooks
	s.Mux.HandleFunc("/api/agent", s.handleAgentHelp)
	s.Mux.HandleFunc("/api/agent/help", s.handleAgentHelp)
	s.Mux.HandleFunc("/api/agent/analyze", s.handleAgentAnalyze)
	s.Mux.HandleFunc("/api/agent/command", s.handleAgentCommand)
	s.Mux.HandleFunc("/api/agent/playbooks", s.handleAgentPlaybooks)
	if s.Web != nil {
		s.Mux.Handle("/", http.FileServer(s.Web))
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	b, err := json.Marshal(sanitize(v))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"encode_failed"}`))
		return
	}
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func sanitize(v any) any {
	switch t := v.(type) {
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0.0
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = sanitize(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = sanitize(val)
		}
		return out
	default:
		return v
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	h := s.Eng.Health()
	h["brain"] = true
	writeJSON(w, 200, h)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	market, status, sig, _, _, note, last := s.Eng.Memory().Snapshot()
	stats := map[string]any{}
	if s.Eng.DB() != nil {
		stats = s.Eng.DB().TradeStats()
	}
	lastExit, watches := s.Eng.Memory().ExitInfo()
	st := s.Eng.GetSettings()
	h := s.Eng.Health()
	writeJSON(w, 200, map[string]any{
		"ea": status, "equity": safe(market.Equity), "balance": safe(market.Balance),
		"heat_pct": safe(market.HeatPct), "open_trades": market.OpenTrades,
		"halted": market.HaltedDaily, "last_signal": sanitizeSignal(sig),
		"last_exit": sanitizeSignal(lastExit), "exit_watch": watches,
		"paper_mode": st.PaperMode,
		"brain_note": note, "last_eval": last, "positions": market.Positions,
		"trade_stats": stats,
		"strategies":   s.Eng.StrategiesRoster(),
		"history_bars": s.Eng.Memory().ReturnsCount(),
		"health":       h,
		"activity":     h["activity"],
		"console":      s.Eng.ConsoleLines(80),
	})
}

func (s *Server) handleMarket(w http.ResponseWriter, r *http.Request) {
	market, _, _, _, _, _, _ := s.Eng.Memory().Snapshot()
	writeJSON(w, 200, market)
}

func (s *Server) handleSignal(w http.ResponseWriter, r *http.Request) {
	_, _, sig, _, _, _, _ := s.Eng.Memory().Snapshot()
	writeJSON(w, 200, sanitizeSignal(sig))
}

func (s *Server) handleDecisions(w http.ResponseWriter, r *http.Request) {
	if s.Eng.DB() != nil {
		if items, err := s.Eng.DB().ListDecisions(80); err == nil && len(items) > 0 {
			writeJSON(w, 200, map[string]any{"items": items, "source": "sqlite"})
			return
		}
	}
	_, _, _, dec, _, _, _ := s.Eng.Memory().Snapshot()
	fileDec, _ := store.TailJSONLDecisions(s.Eng.Paths().BrainDecisionsFile(), 100)
	if len(fileDec) > len(dec) {
		dec = fileDec
	}
	writeJSON(w, 200, map[string]any{"items": dec, "source": "memory"})
}

func (s *Server) handleCorr(w http.ResponseWriter, r *http.Request) {
	_, _, _, _, matrix, _, _ := s.Eng.Memory().Snapshot()
	writeJSON(w, 200, map[string]any{"matrix": corr.SanitizeMatrix(matrix)})
}

func (s *Server) handleNews(w http.ResponseWriter, r *http.Request) {
	cal := s.Eng.Calendar()
	up := news.Upcoming(cal, time.Now(), 20)
	if up == nil {
		up = []news.Event{}
	}
	writeJSON(w, 200, map[string]any{"upcoming": up, "total": len(cal.Events)})
}

func (s *Server) handleNewsReload(w http.ResponseWriter, r *http.Request) {
	cal, err := s.Eng.FetchNews()
	if err != nil {
		// fallback: reload file only
		if err2 := s.Eng.ReloadNews(); err2 != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error(), "reload_error": err2.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "mode": "file_only", "total": len(s.Eng.Calendar().Events), "fetch_error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "mode": "fetched", "total": len(cal.Events)})
}

func (s *Server) handleML(w http.ResponseWriter, r *http.Request) {
	info := s.Eng.Model().Info()
	info["path"] = s.Eng.ModelPath()
	info["walk_forward"] = s.Eng.LastWalkForward()
	writeJSON(w, 200, info)
}

func (s *Server) handleMLDecision(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Eng.MLDecisionSnapshot())
}

func (s *Server) handleForecast(w http.ResponseWriter, r *http.Request) {
	sym := strings.TrimSpace(r.URL.Query().Get("symbol"))
	out := s.Eng.ForecastSnapshot(sym)
	if ok, _ := out["ok"].(bool); !ok {
		writeJSON(w, 400, out)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleMLTrain(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("status") == "1" {
		writeJSON(w, 200, s.Eng.JobStatus("train"))
		return
	}
	out := s.Eng.StartWalkForwardTrain()
	writeJSON(w, 200, out)
}

func (s *Server) handleMLLearnJournal(w http.ResponseWriter, r *http.Request) {
	limit := 500
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	out, err := s.Eng.LearnFromJournal(limit)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleBacktest(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("status") == "1" {
		writeJSON(w, 200, s.Eng.JobStatus("backtest"))
		return
	}
	if r.URL.Query().Get("run") == "1" {
		writeJSON(w, 200, s.Eng.StartBacktest())
		return
	}
	st := s.Eng.JobStatus("backtest")
	if st.Running {
		writeJSON(w, 200, map[string]any{"ok": true, "running": true, "status": st})
		return
	}
	if st.Result != nil {
		if rep, ok := st.Result["report"]; ok {
			writeJSON(w, 200, rep)
			return
		}
	}
	if s.Eng.DB() != nil {
		rep, err := s.Eng.DB().LatestBacktest()
		if err == nil {
			writeJSON(w, 200, rep)
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": false, "note": "no backtest yet — call ?run=1"})
}

func (s *Server) handleTrades(w http.ResponseWriter, r *http.Request) {
	if s.Eng.DB() == nil {
		writeJSON(w, 200, map[string]any{"stats": map[string]any{}, "note": "db unavailable"})
		return
	}
	writeJSON(w, 200, map[string]any{"stats": s.Eng.DB().TradeStats()})
}

func (s *Server) handleJournal(w http.ResponseWriter, r *http.Request) {
	if s.Eng.DB() == nil {
		writeJSON(w, 200, map[string]any{"items": []any{}, "equity_curve": []any{}, "note": "db unavailable"})
		return
	}
	q := r.URL.Query()
	items, err := s.Eng.DB().ListTrades(db.TradeFilter{
		Symbol: q.Get("symbol"), Strategy: q.Get("strategy"),
		Session: q.Get("session"), Side: q.Get("side"), Limit: 150,
	})
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if items == nil {
		items = []db.TradeRow{}
	}
	eq := s.Eng.DB().EquityCurve(500)
	writeJSON(w, 200, map[string]any{
		"items": items, "equity_curve": eq, "stats": s.Eng.DB().TradeStats(),
	})
}

func (s *Server) handleCharts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Eng.ChartsOverview())
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	if s.Eng.DB() == nil {
		writeJSON(w, 200, map[string]any{"ok": false, "note": "db unavailable"})
		return
	}
	now := time.Now()
	year, month := now.Year(), int(now.Month())
	if y := r.URL.Query().Get("year"); y != "" {
		if n, err := strconv.Atoi(y); err == nil {
			year = n
		}
	}
	if m := r.URL.Query().Get("month"); m != "" {
		if n, err := strconv.Atoi(m); err == nil {
			month = n
		}
	}
	cal := s.Eng.DB().ProfitCalendar(year, month)
	market, _, _, _, _, _, _ := s.Eng.Memory().Snapshot()
	openPL := 0.0
	for _, p := range market.Positions {
		openPL += p.Profit
	}
	cal["open_result"] = openPL
	cal["open_trades"] = market.OpenTrades
	cal["equity"] = safe(market.Equity)
	cal["balance"] = safe(market.Balance)
	writeJSON(w, 200, cal)
}

func (s *Server) handleLab(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Eng.LabSnapshot())
}

func (s *Server) handleLabDetail(w http.ResponseWriter, r *http.Request) {
	ind := r.URL.Query().Get("indicator")
	out, err := s.Eng.LabDetail(ind)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLabPromote(w http.ResponseWriter, r *http.Request) {
	ind := r.URL.Query().Get("indicator")
	to := r.URL.Query().Get("to")
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["indicator"].(string); ok && v != "" {
			ind = v
		}
		if v, ok := body["to"].(string); ok && v != "" {
			to = v
		}
		if v, ok := body["force"].(bool); ok && v {
			force = true
		}
	}
	out, err := s.Eng.PromoteShadowIndicatorForce(ind, to, force)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error(), "need_force": strings.Contains(err.Error(), "demote")})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLabDemote(w http.ResponseWriter, r *http.Request) {
	ind := r.URL.Query().Get("indicator")
	to := r.URL.Query().Get("to")
	if r.Method == http.MethodPost {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["indicator"] != "" {
			ind = body["indicator"]
		}
		if body["to"] != "" {
			to = body["to"]
		}
	}
	out, err := s.Eng.DemoteShadowIndicator(ind, to)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLabUpdateExit(w http.ResponseWriter, r *http.Request) {
	ind := r.URL.Query().Get("indicator")
	if r.Method == http.MethodPost {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["indicator"] != "" {
			ind = body["indicator"]
		}
	}
	out, err := s.Eng.UpdateShadowLiveExit(ind)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLabBackfill(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Query().Get("force") == "" && r.URL.Query().Get("run") == "" {
		writeJSON(w, 200, s.Eng.BackfillStatus())
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["force"].(bool); ok && v {
			force = true
		}
	}
	out := s.Eng.StartBackfillShadowLab(force)
	writeJSON(w, 200, out)
}

// POST/GET /api/lab/rescore-policy — retag ML policy picks on all historical shadow trades.
func (s *Server) handleLabRescorePolicy(w http.ResponseWriter, r *http.Request) {
	n, err := s.Eng.RescoreShadowPolicyPicks()
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok": true, "updated": n,
		"policy_legs": s.Eng.DB().CountShadowPolicyPicks(),
		"note_th":     "retag ฝั่งที่ ML เลือกบนข้อมูลย้อนหลังทั้งหมดแล้ว",
	})
}

func (s *Server) handlePairsLab(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Eng.PairsLabSnapshot())
}

func (s *Server) handlePairsLabDetail(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		key = r.URL.Query().Get("pair")
	}
	out, err := s.Eng.PairsLabDetail(key)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handlePairsLabPromote(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("key")
	if key == "" {
		key = q.Get("pair")
	}
	force := q.Get("force") == "1" || strings.EqualFold(q.Get("force"), "true")
	out, err := s.Eng.PromotePairsLabPair(key, force)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error(), "need_force": strings.Contains(err.Error(), "force")})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handlePairsLabDemote(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("key")
	if key == "" {
		key = q.Get("pair")
	}
	out, err := s.Eng.DemotePairsLabPair(key)
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handlePairsLabBackfill(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Query().Get("force") == "" && r.URL.Query().Get("run") == "" {
		writeJSON(w, 200, s.Eng.PairsBackfillStatus())
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["force"].(bool); ok && v {
			force = true
		}
	}
	writeJSON(w, 200, s.Eng.StartBackfillPairsLab(force))
}

func (s *Server) handleConsole(w http.ResponseWriter, r *http.Request) {
	limit := 120
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok": true, "lines": s.Eng.ConsoleLines(limit),
		"activity": s.Eng.Activity(),
	})
}

// GET /api/jobs/{kind} — lab_backfill | train | backtest | trade_sync
func (s *Server) handleJobStatus(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
	kind = strings.Trim(kind, "/")
	if kind == "" {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "missing job kind"})
		return
	}
	if kind == "lab_backfill" || kind == "backfill" {
		writeJSON(w, 200, s.Eng.BackfillStatus())
		return
	}
	if kind == "pairs_lab_backfill" || kind == "pairs_backfill" {
		writeJSON(w, 200, s.Eng.PairsBackfillStatus())
		return
	}
	writeJSON(w, 200, s.Eng.JobStatus(kind))
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, "":
		writeJSON(w, 200, s.Eng.GetSettings())
	case http.MethodPost, http.MethodPut:
		var body engine.Settings
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := s.Eng.ApplySettings(body); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "settings": s.Eng.GetSettings()})
	default:
		writeJSON(w, 405, map[string]any{"ok": false, "error": "use GET or POST"})
	}
}

func (s *Server) handlePositions(w http.ResponseWriter, r *http.Request) {
	market, _, _, _, _, _, _ := s.Eng.Memory().Snapshot()
	pos := market.Positions
	if pos == nil {
		pos = []store.Position{}
	}
	writeJSON(w, 200, map[string]any{"positions": pos, "open_trades": market.OpenTrades, "equity": safe(market.Equity)})
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]any{"ok": false, "error": "POST or GET"})
		return
	}
	q := r.URL.Query()
	ticket := 0
	if v := q.Get("ticket"); v != "" {
		fmt.Sscanf(v, "%d", &ticket)
	}
	symbol := q.Get("symbol")
	if r.Method == http.MethodPost && r.Body != nil {
		var body struct {
			Ticket int    `json:"ticket"`
			Symbol string `json:"symbol"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Ticket > 0 {
			ticket = body.Ticket
		}
		if body.Symbol != "" {
			symbol = body.Symbol
		}
	}
	if ticket <= 0 && symbol == "" {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "need ticket or symbol"})
		return
	}
	sig, err := s.Eng.WriteCloseSignal(ticket, symbol)
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "signal": sig})
}

func (s *Server) handleFlatten(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("confirm") != "1" {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "add ?confirm=1"})
		return
	}
	sig, err := s.Eng.WriteFlattenSignal()
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "signal": sig})
}

func (s *Server) handlePingEA(w http.ResponseWriter, r *http.Request) {
	sig, err := s.Eng.WritePingSignal()
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "signal": sig, "no_trade": true})
}

func (s *Server) handleTestTrade(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("confirm") != "1" {
		writeJSON(w, 400, map[string]any{
			"ok": false, "error": "add ?confirm=1",
			"example": "/api/test-trade?confirm=1&side=buy&symbol=EURUSDm",
		})
		return
	}
	side := q.Get("side")
	if side == "" {
		side = "buy"
	}
	sig, err := s.Eng.WriteTestTradeSignal(side, q.Get("symbol"))
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "warning": "REAL min-lot order", "signal": sig})
}

func safe(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func sanitizeSignal(sig store.Signal) store.Signal {
	sig.Confidence = safe(sig.Confidence)
	sig.Corr = safe(sig.Corr)
	sig.ZScore = safe(sig.ZScore)
	sig.ArbBps = safe(sig.ArbBps)
	return sig
}
