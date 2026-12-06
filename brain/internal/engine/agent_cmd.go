package engine

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/store"
)

// AgentCommand is a structured request from Cursor/chat (phase-1: analyze + paper + playbook).
type AgentCommand struct {
	Cmd          string         `json:"cmd"` // analyze|status|paper|set_paper|playbook.save|playbook.list|help
	Text         string         `json:"text"`
	Title        string         `json:"title"`
	Symbol       string         `json:"symbol"`
	Side         string         `json:"side"` // buy|sell
	Legs         string         `json:"legs"`
	Strategy     string         `json:"strategy"`
	Confidence   float64        `json:"confidence"`
	Method       map[string]any `json:"method"`
	Tags         []string       `json:"tags"`
	SavePlaybook bool           `json:"save_playbook"`
	PaperMode    *bool          `json:"paper_mode"` // for set_paper
	Limit        int            `json:"limit"`
	ConfirmLive  bool           `json:"confirm_live"` // phase-1: live rejected unless false path
}

// RunAgentCommand dispatches agent cmds. Live trading is refused in phase-1.
func (e *Engine) RunAgentCommand(cmd AgentCommand) map[string]any {
	cmd.Cmd = strings.ToLower(strings.TrimSpace(cmd.Cmd))
	if cmd.Cmd == "" {
		cmd.Cmd = "help"
	}
	switch cmd.Cmd {
	case "help":
		return agentHelp()
	case "analyze", "status":
		out := e.AgentAnalyze()
		out["cmd"] = cmd.Cmd
		if cmd.SavePlaybook || (cmd.Cmd == "analyze" && cmd.Text != "") {
			pb := e.saveAgentPlaybook(cmd, "analyze", out, "ok")
			out["playbook_id"] = pb
		}
		return out
	case "set_paper":
		return e.agentSetPaper(cmd)
	case "paper":
		return e.agentPaper(cmd)
	case "playbook.save", "playbook_save":
		mode := "analyze"
		if cmd.Method != nil {
			if v, ok := cmd.Method["mode"].(string); ok && v != "" {
				mode = v
			}
		}
		id := e.saveAgentPlaybook(cmd, mode, map[string]any{"note": cmd.Text}, "ok")
		return map[string]any{"ok": true, "cmd": "playbook.save", "playbook_id": id}
	case "playbook.list", "playbook_list", "playbooks":
		return e.agentListPlaybooks(cmd.Limit)
	case "live", "trade":
		return map[string]any{
			"ok": false, "cmd": cmd.Cmd,
			"error": "phase1_no_live",
			"hint_th": "เฟส 1 ยังไม่เปิด live จากแชท — ใช้ analyze / paper / playbook ก่อน หรือ confirm ผ่านเกตเดิมใน Lab",
		}
	default:
		return map[string]any{
			"ok": false, "error": "unknown_cmd", "cmd": cmd.Cmd,
			"help": agentHelp(),
		}
	}
}

func agentHelp() map[string]any {
	return map[string]any{
		"ok": true, "cmd": "help",
		"phase": 1,
		"summary_th": "เชื่อมแชท↔Brain: วิเคราะห์ / สั่ง paper / บันทึกวิธี — ยังไม่ยิง live จากแชท",
		"commands": []map[string]any{
			{"cmd": "analyze", "do_th": "สรุป regime, gates, WF, pairs EV, shadow live, signal"},
			{"cmd": "status", "do_th": "เหมือน analyze (สั้นๆ)"},
			{"cmd": "set_paper", "do_th": "เปิด/ปิด paper_mode", "body": `{"cmd":"set_paper","paper_mode":true}`},
			{"cmd": "paper", "do_th": "ส่งสัญญาณ paper (ไม่เปิดออเดอร์จริง) + บันทึก playbook", "body": `{"cmd":"paper","symbol":"EURUSDm","side":"buy","text":"เหตุผล...","save_playbook":true}`},
			{"cmd": "playbook.save", "do_th": "บันทึกวิธีเอง", "body": `{"cmd":"playbook.save","title":"...","text":"...","method":{}}`},
			{"cmd": "playbook.list", "do_th": "รายการ playbook ล่าสุด"},
		},
		"endpoint": "POST /api/agent/command",
	}
}

// AgentAnalyze snapshots production gates + book quality for chat.
func (e *Engine) AgentAnalyze() map[string]any {
	st := e.GetSettings()
	h := e.Health()
	wf := e.LastWalkForward()
	market, status, sig, _, _, note, last := e.mem.Snapshot()
	reg := e.CurrentRegime(st)

	topPairs := []map[string]any{}
	livePairs := []string{}
	shadowLive := []string{}
	if e.database != nil {
		days := st.PairsScoreRecentDays
		if days <= 0 {
			days = 14
		}
		stats := e.database.PairsLabPaperStatsRecent(days, 1, 0, -1e9)
		sort.Slice(stats, func(i, j int) bool { return stats[i].ExpectBps > stats[j].ExpectBps })
		for i, s := range stats {
			if i >= 8 {
				break
			}
			topPairs = append(topPairs, map[string]any{
				"key": s.Key, "n": s.N, "expect_bps": s.ExpectBps, "hit": s.HitRate, "status": s.Status,
			})
		}
		livePairs = e.database.ListPairsLabByStatus("live")
		shadowLive = e.database.ListLiveShadowIndicators()
	}

	wfPassed, _ := wf["passed"].(bool)
	whyNoTrade := []string{}
	if !st.AllowTrade {
		whyNoTrade = append(whyNoTrade, "allow_trade=false")
	}
	if st.PaperMode {
		whyNoTrade = append(whyNoTrade, "paper_mode=on (shadow only)")
	}
	if st.RequireWalkForward && !wfPassed {
		whyNoTrade = append(whyNoTrade, "walk_forward_not_passed")
	}
	if len(shadowLive) == 0 && (st.PairsLabFilter && len(livePairs) == 0) {
		whyNoTrade = append(whyNoTrade, "no_live_shadow_or_pairs")
	}
	if len(topPairs) > 0 {
		if exp, ok := topPairs[0]["expect_bps"].(float64); ok && exp <= 0 && st.PairsLiveRequireEV {
			whyNoTrade = append(whyNoTrade, "pairs_recent_ev_negative")
		}
	}
	if sig.Action == "skip" || sig.Action == "" || sig.Strategy == "idle" {
		whyNoTrade = append(whyNoTrade, "last_signal_idle:"+sig.Reasons)
	}

	verdict := "wait"
	verdictTH := "รอ setup / ยังไม่มีของผ่านเกต"
	if st.PaperMode {
		verdict, verdictTH = "paper", "โหมด paper — เรียนได้โดยไม่เปิดเงินจริง"
	}
	if !st.PaperMode && wfPassed && (len(shadowLive) > 0 || len(livePairs) > 0) {
		verdict, verdictTH = "armed", "พร้อมยิงถ้ามี setup (มี live + WF ผ่าน)"
	}

	return map[string]any{
		"ok": true,
		"ts": time.Now().Format(time.RFC3339),
		"verdict": verdict, "verdict_th": verdictTH,
		"why_no_trade": whyNoTrade,
		"regime":       reg,
		"gates":        h["gates"],
		"health": map[string]any{
			"ea_online": h["ea_online"], "market_age_sec": h["market_age_sec"], "activity": h["activity"],
		},
		"settings": map[string]any{
			"paper_mode": st.PaperMode, "allow_trade": st.AllowTrade,
			"pairs_live_require_ev": st.PairsLiveRequireEV,
			"require_walk_forward":  st.RequireWalkForward,
			"enable_regime_gate":    st.EnableRegimeGate,
			"promote_fdr":           st.PromoteFDR,
		},
		"walk_forward": map[string]any{
			"passed": wfPassed, "hit_rate": wf["hit_rate"], "at": wf["at"],
			"family_passed": wf["family_passed"],
		},
		"book": map[string]any{
			"shadow_live": shadowLive, "pairs_live": livePairs,
			"top_pairs_recent": topPairs,
		},
		"market": map[string]any{
			"equity": safeF64(market.Equity), "balance": safeF64(market.Balance),
			"open_trades": market.OpenTrades, "heat_pct": safeF64(market.HeatPct),
			"halted": market.HaltedDaily, "ea_status": status.State,
		},
		"last_signal": map[string]any{
			"action": sig.Action, "strategy": sig.Strategy, "symbol": sig.Symbol,
			"confidence": safeF64(sig.Confidence), "reasons": sig.Reasons,
		},
		"brain_note": note, "last_eval": last,
		"ml_families": []string{ml.FamilyMRArb, ml.FamilyDirectional, ml.FamilyIndicatorMR, ml.FamilyIndicatorTrend, ml.FamilyIndicatorBreak},
	}
}

func (e *Engine) agentSetPaper(cmd AgentCommand) map[string]any {
	st := e.GetSettings()
	if cmd.PaperMode == nil {
		return map[string]any{"ok": false, "error": "need paper_mode true|false"}
	}
	st.PaperMode = *cmd.PaperMode
	if err := e.ApplySettings(st); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := map[string]any{
		"ok": true, "cmd": "set_paper", "paper_mode": st.PaperMode,
		"note_th": "บันทึก settings แล้ว — paper=true จะไม่เปิดออเดอร์จริง",
	}
	if cmd.SavePlaybook {
		out["playbook_id"] = e.saveAgentPlaybook(cmd, "status", out, "ok")
	}
	e.consolef("ok", "agent", "set_paper=%v", st.PaperMode)
	return out
}

func (e *Engine) agentPaper(cmd AgentCommand) map[string]any {
	side := strings.ToLower(cmd.Side)
	if side != "buy" && side != "sell" {
		side = "buy"
	}
	symbol := strings.TrimSpace(cmd.Symbol)
	market, _, _, _, _, _, _ := e.mem.Snapshot()
	if symbol == "" {
		if len(market.Symbols) > 0 {
			symbol = market.Symbols[0].Symbol
		} else {
			symbol = "EURUSDm"
		}
	}
	strategy := cmd.Strategy
	if strategy == "" {
		strategy = "agent_paper"
	}
	conf := cmd.Confidence
	if conf <= 0 {
		conf = 0.7
	}
	reasons := cmd.Text
	if reasons == "" {
		reasons = "agent_paper_command"
	}
	legs := cmd.Legs
	if legs == "" {
		legs = symbol + ":" + side
	}
	sig, err := e.WritePaperSignal(strategy, symbol, legs, side, reasons, conf, cmd.Method)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := map[string]any{
		"ok": true, "cmd": "paper", "signal": sig,
		"note_th": "ส่ง paper แล้ว — EA ไม่เปิดออเดอร์จริง (action=paper)",
	}
	// always save playbook for paper so methods accumulate
	pbID := e.saveAgentPlaybook(cmd, "paper", out, "ok")
	out["playbook_id"] = pbID
	e.consolef("ok", "agent", "paper %s %s seq=%d pb=%s", side, symbol, sig.Seq, pbID)
	return out
}

// WritePaperSignal publishes a non-executing paper signal for audit / agent trail.
func (e *Engine) WritePaperSignal(strategy, symbol, legs, side, reasons string, conf float64, method map[string]any) (store.Signal, error) {
	explain := []string{"agent_paper: ไม่เปิดออเดอร์จริง", reasons}
	if method != nil {
		if s, ok := method["summary"].(string); ok && s != "" {
			explain = append(explain, s)
		}
	}
	sig := store.Signal{
		Seq: e.mem.NextSeq(), TS: time.Now().Format(time.RFC3339),
		Action: "paper", Symbol: symbol, Symbols: symbol, Legs: legs,
		Strategy: strategy, Confidence: conf, Reasons: reasons,
		Explain: explain, SLPoints: 300, TPPoints: 450, RiskScale: 0,
	}
	_ = side
	if err := store.WriteJSONFile(e.cfg.Paths.SignalFile(), sig); err != nil {
		return sig, err
	}
	e.mem.SetSignal(sig)
	e.holdSignalUntil = time.Now().Add(5 * time.Second)
	e.mem.SetNote(fmt.Sprintf("agent paper %s seq=%d — no real order", symbol, sig.Seq))
	return sig, nil
}

func (e *Engine) saveAgentPlaybook(cmd AgentCommand, mode string, result map[string]any, outcome string) string {
	if e.database == nil {
		return ""
	}
	title := cmd.Title
	if title == "" {
		title = firstNonEmpty(cmd.Text, cmd.Cmd+" "+mode)
		if len(title) > 80 {
			title = title[:80]
		}
	}
	method := cmd.Method
	if method == nil {
		method = map[string]any{}
	}
	method["text"] = cmd.Text
	method["symbol"] = cmd.Symbol
	method["side"] = cmd.Side
	method["strategy"] = cmd.Strategy
	tags := cmd.Tags
	if len(tags) == 0 {
		tags = []string{"agent", mode}
	}
	id := fmt.Sprintf("pb-%d", time.Now().UnixNano())
	p := db.Playbook{
		ID: id, Title: title, Mode: mode, Command: cmd.Cmd,
		Method: method, Result: result, Outcome: outcome, Tags: tags,
	}
	if err := e.database.InsertPlaybook(p); err != nil {
		e.consolef("error", "agent", "playbook save: %v", err)
		return ""
	}
	return id
}

func (e *Engine) agentListPlaybooks(limit int) map[string]any {
	if e.database == nil {
		return map[string]any{"ok": false, "error": "db not ready"}
	}
	items, err := e.database.ListPlaybooks(limit)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "cmd": "playbook.list", "items": items, "n": len(items)}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func safeF64(v float64) float64 {
	if v != v { // NaN
		return 0
	}
	return v
}
