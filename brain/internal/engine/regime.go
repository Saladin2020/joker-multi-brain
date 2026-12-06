package engine

import (
	"fmt"
	"math"
	"strings"
)

// Regime labels for strategy routing.
const (
	RegimeMeanRevert = "mean_revert"
	RegimeTrend      = "trend"
	RegimeHighVol    = "high_vol"
	RegimeMixed      = "mixed"
	RegimeUnknown    = "unknown"
)

// RegimeSnapshot is a lightweight cross-sectional market state.
type RegimeSnapshot struct {
	Label      string  `json:"label"`
	TrendScore float64 `json:"trend_score"` // avg |t-stat of drift|
	MRScore    float64 `json:"mr_score"`    // avg -lag1 autocorr (higher → more MR)
	VolScore   float64 `json:"vol_score"`   // avg realized vol
	Symbols    int     `json:"symbols"`
	Explain    string  `json:"explain"`
}

// DetectRegime classifies the book from return series (M5-ish bars).
// Production heuristic: drift t-stat vs lag-1 autocorrelation + vol spike.
func DetectRegime(returns map[string][]float64, lookback int, trendT, mrACF, highVol float64) RegimeSnapshot {
	if lookback <= 0 {
		lookback = 48
	}
	if trendT <= 0 {
		trendT = 1.6
	}
	if mrACF <= 0 {
		mrACF = 0.08 // lag1 acf ≤ -mrACF → MR lean
	}
	if highVol <= 0 {
		highVol = 0.0025 // ~25 bps per bar realized; tune per TF
	}
	var sumTrend, sumMR, sumVol float64
	nSym := 0
	for _, r := range returns {
		if len(r) < lookback/2+5 {
			continue
		}
		start := 0
		if len(r) > lookback {
			start = len(r) - lookback
		}
		w := r[start:]
		tStat := driftTStat(w)
		acf := lag1ACF(w)
		vol := realizedVol(w)
		sumTrend += math.Abs(tStat)
		sumMR += -acf // positive when mean-reverting
		sumVol += vol
		nSym++
	}
	out := RegimeSnapshot{Label: RegimeUnknown, Symbols: nSym}
	if nSym == 0 {
		out.Explain = "no_series"
		return out
	}
	out.TrendScore = sumTrend / float64(nSym)
	out.MRScore = sumMR / float64(nSym)
	out.VolScore = sumVol / float64(nSym)

	trendish := out.TrendScore >= trendT
	mrish := out.MRScore >= mrACF
	volish := out.VolScore >= highVol

	switch {
	case volish && !mrish:
		out.Label = RegimeHighVol
	case trendish && !mrish:
		out.Label = RegimeTrend
	case mrish && !trendish:
		out.Label = RegimeMeanRevert
	case trendish && mrish:
		// conflict → mixed; prefer stronger signal
		if out.TrendScore > out.MRScore*10 {
			out.Label = RegimeTrend
		} else if out.MRScore > out.TrendScore/5 {
			out.Label = RegimeMeanRevert
		} else {
			out.Label = RegimeMixed
		}
	default:
		out.Label = RegimeMixed
	}
	out.Explain = fmt.Sprintf("trend_t=%.2f mr=%.3f vol=%.5f n=%d → %s",
		out.TrendScore, out.MRScore, out.VolScore, nSym, out.Label)
	return out
}

func driftTStat(r []float64) float64 {
	n := len(r)
	if n < 5 {
		return 0
	}
	var sum, sumSq float64
	for _, x := range r {
		sum += x
		sumSq += x * x
	}
	mean := sum / float64(n)
	v := sumSq/float64(n) - mean*mean
	if v < 0 {
		v = 0
	}
	sd := math.Sqrt(v)
	if sd < 1e-12 {
		return 0
	}
	return mean / (sd / math.Sqrt(float64(n)))
}

func lag1ACF(r []float64) float64 {
	n := len(r)
	if n < 6 {
		return 0
	}
	var sum, sumSq float64
	for _, x := range r {
		sum += x
		sumSq += x * x
	}
	mean := sum / float64(n)
	var num, den float64
	for i := 1; i < n; i++ {
		a := r[i-1] - mean
		b := r[i] - mean
		num += a * b
	}
	den = sumSq - float64(n)*mean*mean
	if den < 1e-18 {
		return 0
	}
	return num / den
}

func realizedVol(r []float64) float64 {
	if len(r) < 2 {
		return 0
	}
	var sumSq float64
	for _, x := range r {
		sumSq += x * x
	}
	return math.Sqrt(sumSq / float64(len(r)))
}

// regimeAllowsStrategy: mean-revert families blocked in strong trend; breakout blocked in strong MR.
func regimeAllowsStrategy(label, strategy string) (bool, string) {
	s := strings.ToLower(strategy)
	switch label {
	case RegimeTrend:
		if s == "stat_arb" || s == "triangular_arb" {
			return false, "regime_trend_blocks_mean_revert"
		}
	case RegimeMeanRevert:
		if s == "session_breakout" {
			return false, "regime_mr_blocks_breakout"
		}
	case RegimeHighVol:
		if s == "stat_arb" {
			return false, "regime_high_vol_blocks_pairs"
		}
	}
	return true, ""
}
