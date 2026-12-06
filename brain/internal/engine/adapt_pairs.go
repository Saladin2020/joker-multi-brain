package engine

import (
	"fmt"
	"math"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
)

// learnLRForTrade scales base LR by |profit| so costly mistakes teach harder.
func learnLRForTrade(st Settings, fam string, profit float64) float64 {
	base := 0.035
	if fam == ml.FamilyMRArb {
		if st.StatArbLearnLR > 0 {
			base = st.StatArbLearnLR
		} else {
			base = 0.045
		}
	}
	mag := math.Abs(profit) / 12.0 // ~$12 → 1×
	if mag < 0.6 {
		mag = 0.6
	}
	if mag > 2.5 {
		mag = 2.5
	}
	// losing trades push a bit harder (primary book must unlearn bad setups)
	if profit < 0 {
		mag *= 1.15
	}
	return base * mag
}

// maybeAdaptStatArb soft-tunes conf + risk from recent closed pairs performance.
func (e *Engine) maybeAdaptStatArb() {
	if e.database == nil {
		return
	}
	st := e.GetSettings()
	if !st.EnableStatArb || !st.StatArbAdaptGate {
		return
	}
	if !e.lastAdaptPairs.IsZero() && time.Since(e.lastAdaptPairs) < 5*time.Minute {
		return
	}
	e.lastAdaptPairs = time.Now()

	rows, err := e.database.ListTrades(db.TradeFilter{Strategy: "stat_arb", Limit: 50})
	if err != nil || len(rows) < 12 {
		return
	}
	n, wins := 0, 0
	sum := 0.0
	for _, r := range rows {
		if !strings.EqualFold(r.Strategy, "stat_arb") && !strings.Contains(strings.ToLower(r.Comment), "stat_arb") {
			continue
		}
		n++
		sum += r.Profit
		if r.Profit > 0 {
			wins++
		}
	}
	if n < 12 {
		return
	}
	hit := float64(wins) / float64(n)
	avg := sum / float64(n)

	// targets: stay selective when bleeding; open up when edge returns
	newConf := st.ConfStatArb
	newRisk := st.StatArbRiskScale
	note := ""
	switch {
	case avg < -1.5 || (avg < 0 && hit < 0.42):
		newConf = clampF(math.Max(st.ConfStatArb, 0.58), 0.50, 0.72)
		newRisk = clampF(math.Min(st.StatArbRiskScale, 0.75), 0.35, 1.0)
		note = fmt.Sprintf("tighten conf→%.2f risk→%.2f (avg=%.2f hit=%.0f%% n=%d)", newConf, newRisk, avg, hit*100, n)
	case avg > 0.8 && hit >= 0.52:
		newConf = clampF(math.Min(st.ConfStatArb, 0.52), 0.48, 0.62)
		newRisk = clampF(math.Max(st.StatArbRiskScale, 0.9), 0.5, 1.0)
		note = fmt.Sprintf("ease conf→%.2f risk→%.2f (avg=%.2f hit=%.0f%% n=%d)", newConf, newRisk, avg, hit*100, n)
	default:
		return
	}
	if math.Abs(newConf-st.ConfStatArb) < 0.005 && math.Abs(newRisk-st.StatArbRiskScale) < 0.02 {
		return
	}
	st.ConfStatArb = newConf
	st.StatArbRiskScale = newRisk
	if err := e.ApplySettings(st); err != nil {
		return
	}
	e.consolef("ok", "pairs", "adapt %s", note)
}

// maybeReplayPairsLosses re-drills recent losing pairs setups so mr_arb keeps adapting.
func (e *Engine) maybeReplayPairsLosses() {
	if e.database == nil || e.model == nil {
		return
	}
	st := e.GetSettings()
	if !st.EnableStatArb {
		return
	}
	if !e.lastPairsReplay.IsZero() && time.Since(e.lastPairsReplay) < 45*time.Minute {
		return
	}
	e.lastPairsReplay = time.Now()

	rows, err := e.database.ListTrades(db.TradeFilter{Strategy: "stat_arb", Limit: 40})
	if err != nil {
		return
	}
	n := 0
	for _, r := range rows {
		if r.Profit >= 0 {
			continue
		}
		if r.FeaturesJSON == "" {
			continue
		}
		feat := e.lookupEntryFeatures(r.Ticket, ml.Features{}, r.FeaturesJSON)
		label := tradeLabelFromProfitSide(r.Side, r.Profit)
		if label == 0 {
			continue
		}
		lr := learnLRForTrade(st, ml.FamilyMRArb, r.Profit) * 0.7 // softer on replay
		e.model.OnlineUpdateFor(ml.FamilyMRArb, feat, label, lr)
		n++
		if n >= 15 {
			break
		}
	}
	if n > 0 {
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
		e.consolef("ok", "pairs", "replay %d losing setups → mr_arb", n)
	}
}

func tradeLabelFromProfitSide(side string, profit float64) float64 {
	buy := strings.Contains(strings.ToLower(side), "buy")
	if profit > 0 {
		if buy {
			return 1
		}
		return -1
	}
	if profit < 0 {
		if buy {
			return -1
		}
		return 1
	}
	return 0
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
