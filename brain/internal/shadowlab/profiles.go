package shadowlab

import (
	"math"

	"joker/brain/internal/ml"
)

// ExitProfile is one TP/SL/hold variant used in dual-side shadow opens.
type ExitProfile struct {
	Name       string  // scalp | mid | swing
	TPBps      float64
	SLBps      float64
	MaxHoldMin float64
}

// style: mean-revert → tighter TP, breakout → wider TP / trail-like hold
func styleProfiles(style string) []ExitProfile {
	switch style {
	case "mean_revert":
		return []ExitProfile{
			{Name: "scalp", TPBps: 8, SLBps: 10, MaxHoldMin: 25},
			{Name: "mid", TPBps: 14, SLBps: 12, MaxHoldMin: 60},
			{Name: "swing", TPBps: 22, SLBps: 16, MaxHoldMin: 120},
		}
	case "breakout":
		return []ExitProfile{
			{Name: "scalp", TPBps: 12, SLBps: 10, MaxHoldMin: 30},
			{Name: "mid", TPBps: 24, SLBps: 14, MaxHoldMin: 90},
			{Name: "swing", TPBps: 40, SLBps: 20, MaxHoldMin: 180},
		}
	case "trend":
		return []ExitProfile{
			{Name: "scalp", TPBps: 10, SLBps: 12, MaxHoldMin: 35},
			{Name: "mid", TPBps: 20, SLBps: 14, MaxHoldMin: 100},
			{Name: "swing", TPBps: 35, SLBps: 22, MaxHoldMin: 210},
		}
	default: // hybrid / combo
		return []ExitProfile{
			{Name: "scalp", TPBps: 10, SLBps: 11, MaxHoldMin: 30},
			{Name: "mid", TPBps: 18, SLBps: 14, MaxHoldMin: 90},
			{Name: "swing", TPBps: 30, SLBps: 18, MaxHoldMin: 150},
		}
	}
}

func systemStyle(id string) string {
	switch id {
	case IndRSI, IndSTO, IndStoRSI, IndCCI, IndWilliams, IndBollBounce, IndRSIBoll:
		return "mean_revert"
	case IndBollBreak, IndDonchian, IndIchiCloud, IndMomentumROC:
		return "breakout"
	case IndEMA, IndMACD, IndMARibbon, IndTripleEMA, IndEMAMACD, IndIchiTK:
		return "trend"
	default:
		return "hybrid" // macd_rsi, ema_rsi, rsi_ichimoku, …
	}
}

// StyleOf returns mean_revert | trend | breakout | hybrid for an indicator id.
func StyleOf(id string) string { return systemStyle(id) }

// MLFamily maps indicator → dedicated logistic family.
func MLFamily(id string) string {
	return ml.FamilyForIndicator(id)
}

// ProfilesFor returns 3 diversified TP/SL sets, scaled by ATR and optional settings base.
func ProfilesFor(indicator string, atrBps float64, cfg Config) []ExitProfile {
	base := styleProfiles(systemStyle(indicator))
	// settings act as global scale vs built-in mid profile (~18 TP)
	tpScale := 1.0
	slScale := 1.0
	holdScale := 1.0
	if cfg.TPBps > 0 {
		tpScale = cfg.TPBps / 18.0
	}
	if cfg.SLBps > 0 {
		slScale = cfg.SLBps / 14.0
	}
	if cfg.MaxHoldMin > 0 {
		holdScale = cfg.MaxHoldMin / 90.0
	}
	// ATR soft-scale: quiet market → tighter; volatile → wider (clamp 0.7..1.8)
	atrMul := 1.0
	if atrBps > 0 {
		atrMul = clamp(atrBps/12.0, 0.7, 1.8)
	}
	out := make([]ExitProfile, 0, len(base))
	for _, p := range base {
		tp := math.Max(5, p.TPBps*tpScale*atrMul)
		sl := math.Max(5, p.SLBps*slScale*atrMul)
		hold := math.Max(10, p.MaxHoldMin*holdScale)
		// slight asymmetry per style after scale
		switch systemStyle(indicator) {
		case "mean_revert":
			if tp > sl*1.4 {
				tp = sl * 1.25
			}
		case "breakout":
			if tp < sl*1.2 {
				tp = sl * 1.5
			}
		}
		out = append(out, ExitProfile{
			Name: p.Name, TPBps: round1(tp), SLBps: round1(sl), MaxHoldMin: round1(hold),
		})
	}
	return out
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// ATRBps converts ATR price distance to basis points of mid.
func ATRBps(atr, mid float64) float64 {
	if mid <= 0 || atr <= 0 {
		return 0
	}
	return atr / mid * 10000
}
