package engine

import (
	"fmt"
	"math"

	"joker/brain/internal/store"
)

// brainEntryBlocked returns why new entries should stop (daily halt / heat).
func (e *Engine) brainEntryBlocked(st Settings, market store.MarketSnapshot) (bool, string) {
	if market.HaltedDaily {
		return true, "EA halted_daily"
	}
	if !st.BrainEnforceDailyHalt {
		return false, ""
	}
	if e.database == nil || st.EAMaxDailyLoss <= 0 {
		return false, ""
	}
	today := e.database.TodayTotalPnL()
	eq := market.Equity
	if eq <= 0 {
		eq = market.Balance
	}
	if eq <= 0 {
		return false, ""
	}
	lim := -math.Abs(st.EAMaxDailyLoss) / 100.0 * eq
	if today <= lim {
		return true, fmt.Sprintf("brain daily loss halt: today=%.2f ≤ limit=%.2f (%.1f%% of equity)", today, lim, st.EAMaxDailyLoss)
	}
	if st.EAMaxHeatPct > 0 && market.HeatPct >= st.EAMaxHeatPct {
		return true, fmt.Sprintf("heat %.2f%% ≥ max %.2f%%", market.HeatPct, st.EAMaxHeatPct)
	}
	return false, ""
}

// strategyBudgetOK is false when this strategy already hit its daily loss budget.
func (e *Engine) strategyBudgetOK(st Settings, strategy string) (bool, string) {
	if e.database == nil || st.StratDailyLossUSD <= 0 || strategy == "" {
		return true, ""
	}
	pnl := e.database.TodayStrategyPnL(strategy)
	lim := -math.Abs(st.StratDailyLossUSD)
	if pnl <= lim {
		return false, fmt.Sprintf("strategy budget: %s today=%.2f ≤ %.2f", strategy, pnl, lim)
	}
	return true, ""
}

func (e *Engine) promoteNetFloor(st Settings) float64 {
	// Lab profit_bps already subtracts ShadowCostBps — only require +EV (+ tiny slip buffer).
	floor := st.ShadowPromoteExpect
	if st.ShadowPromoteNetCost {
		buf := 0.25
		if floor < buf {
			floor = buf
		}
	}
	return floor
}
