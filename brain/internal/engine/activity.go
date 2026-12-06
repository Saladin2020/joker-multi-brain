package engine

import (
	"strings"
	"time"
)

func (e *Engine) setActivity(phase, detail string) {
	e.actMu.Lock()
	prev := e.actPhase
	e.actPhase = phase
	e.actDetail = detail
	e.actAt = time.Now()
	e.actMu.Unlock()
	// skip routine tick/shadow/pairs chatter — those log their own names
	if phase == "" || phase == "idle" || phase == prev || phase == "tick" || phase == "shadow" || phase == "pairs_lab" {
		return
	}
	msg := phaseLabelTH(phase)
	if detail != "" {
		msg = msg + " · " + detail
	}
	e.consoleLog("busy", "activity", msg)
}

func (e *Engine) clearActivityIf(phase string) {
	e.actMu.Lock()
	if e.actPhase == phase {
		e.actPhase = "idle"
		e.actDetail = ""
		e.actAt = time.Now()
	}
	e.actMu.Unlock()
}

func jobLabelTH(kind string) string {
	switch kind {
	case jobLabBackfill:
		return "Lab backfill"
	case jobLabLearn:
		return "Lab learn"
	case jobPairsBackfill:
		return "Pairs backfill"
	case jobPairsLearn:
		return "Pairs learn"
	case jobTrain:
		return "Train ML"
	case jobBacktest:
		return "Backtest"
	case jobTradeSync:
		return "Trade sync"
	default:
		return kind
	}
}

func phaseLabelTH(phase string) string {
	switch strings.ToLower(phase) {
	case "tick":
		return "Tick / decide"
	case "shadow":
		return "Shadow Lab"
	case "pairs_lab":
		return "Pairs Lab"
	case "policy_rescore":
		return "Rescore policy"
	case "learn":
		return "Learn"
	case "news":
		return "ดึงข่าว"
	default:
		if phase == "" {
			return "ทำงาน"
		}
		return phase
	}
}

// Activity returns the dashboard activity light payload.
func (e *Engine) Activity() map[string]any {
	h := e.Health()
	if a, ok := h["activity"].(map[string]any); ok {
		return a
	}
	return map[string]any{"light": "idle", "label": "—", "busy": false}
}
