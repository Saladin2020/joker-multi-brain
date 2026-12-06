package corr

import "math"

// Pearson correlation of two equal-length series.
func Pearson(a, b []float64) float64 {
	n := len(a)
	if n == 0 || n != len(b) {
		return 0
	}
	var sumA, sumB, sumAA, sumBB, sumAB float64
	for i := 0; i < n; i++ {
		sumA += a[i]
		sumB += b[i]
		sumAA += a[i] * a[i]
		sumBB += b[i] * b[i]
		sumAB += a[i] * b[i]
	}
	fn := float64(n)
	num := sumAB - (sumA * sumB / fn)
	den := math.Sqrt((sumAA - sumA*sumA/fn) * (sumBB - sumB*sumB/fn))
	if den == 0 {
		return 0
	}
	v := num / den
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// Matrix builds pairwise correlations from return history map.
func Matrix(returns map[string][]float64) map[string]map[string]float64 {
	syms := make([]string, 0, len(returns))
	for s := range returns {
		syms = append(syms, s)
	}
	out := map[string]map[string]float64{}
	for _, a := range syms {
		out[a] = map[string]float64{}
		for _, b := range syms {
			ra, rb := align(returns[a], returns[b])
			out[a][b] = Pearson(ra, rb)
		}
	}
	return out
}

func align(a, b []float64) ([]float64, []float64) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n <= 0 {
		return nil, nil
	}
	return a[len(a)-n:], b[len(b)-n:]
}

// SpreadZScore: z-score of log-ratio proxy using last returns difference series.
func SpreadZScore(a, b []float64, lookback int) float64 {
	ra, rb := align(a, b)
	if len(ra) < lookback+1 {
		lookback = len(ra) - 1
	}
	if lookback < 5 {
		return 0
	}
	spread := make([]float64, lookback)
	offset := len(ra) - lookback
	for i := 0; i < lookback; i++ {
		spread[i] = ra[offset+i] - rb[offset+i]
	}
	mean, std := meanStd(spread)
	if std == 0 {
		return 0
	}
	return (spread[len(spread)-1] - mean) / std
}

func meanStd(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	var s float64
	for _, v := range xs {
		s += v
	}
	m := s / float64(len(xs))
	var v float64
	for _, x := range xs {
		d := x - m
		v += d * d
	}
	std := math.Sqrt(v / float64(len(xs)))
	if math.IsNaN(std) || math.IsInf(std, 0) {
		return m, 0
	}
	return m, std
}

// SanitizeMatrix replaces NaN/Inf with 0 for JSON-safe responses.
func SanitizeMatrix(in map[string]map[string]float64) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	for a, row := range in {
		out[a] = map[string]float64{}
		for b, v := range row {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				out[a][b] = 0
			} else {
				out[a][b] = v
			}
		}
	}
	return out
}

// PushReturn appends and caps history.
func PushReturn(hist map[string][]float64, symbol string, ret float64, maxLen int) {
	h := append(hist[symbol], ret)
	if maxLen > 0 && len(h) > maxLen {
		h = h[len(h)-maxLen:]
	}
	hist[symbol] = h
}
