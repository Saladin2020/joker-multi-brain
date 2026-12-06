package shadowlab

import "math"

// SeriesFromReturns rebuilds a synthetic price path ending at lastMid.
func SeriesFromReturns(rets []float64, lastMid float64) []float64 {
	if lastMid <= 0 || len(rets) == 0 {
		return nil
	}
	n := len(rets)
	out := make([]float64, n+1)
	out[n] = lastMid
	for i := n - 1; i >= 0; i-- {
		r := rets[i]
		den := 1 + r
		if den <= 1e-12 {
			den = 1
		}
		out[i] = out[i+1] / den
	}
	return out
}

func RSI(closes []float64, period int) float64 {
	if period <= 0 {
		period = 14
	}
	if len(closes) < period+1 {
		return 50
	}
	var gain, loss float64
	for i := len(closes) - period; i < len(closes); i++ {
		d := closes[i] - closes[i-1]
		if d >= 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	if loss < 1e-12 {
		return 100
	}
	rs := gain / loss
	return 100 - (100 / (1 + rs))
}

func RSISeries(closes []float64, period int) []float64 {
	if period <= 0 {
		period = 14
	}
	out := make([]float64, len(closes))
	for i := range out {
		out[i] = 50
	}
	if len(closes) < period+1 {
		return out
	}
	for i := period; i < len(closes); i++ {
		out[i] = RSI(closes[:i+1], period)
	}
	return out
}

func EMA(closes []float64, period int) float64 {
	s := EMASeries(closes, period)
	if len(s) == 0 {
		return 0
	}
	return s[len(s)-1]
}

func EMASeries(closes []float64, period int) []float64 {
	if period <= 0 || len(closes) == 0 {
		return nil
	}
	k := 2.0 / (float64(period) + 1)
	out := make([]float64, len(closes))
	out[0] = closes[0]
	for i := 1; i < len(closes); i++ {
		out[i] = closes[i]*k + out[i-1]*(1-k)
	}
	return out
}

func SMA(closes []float64, period int) float64 {
	if period <= 0 || len(closes) < period {
		return 0
	}
	var sum float64
	for i := len(closes) - period; i < len(closes); i++ {
		sum += closes[i]
	}
	return sum / float64(period)
}

func Stochastic(closes []float64, period int) float64 {
	if period <= 0 {
		period = 14
	}
	hi, lo, ok := highestLowest(closes, period)
	if !ok {
		return 50
	}
	last := closes[len(closes)-1]
	if hi-lo < 1e-12 {
		return 50
	}
	return 100 * (last - lo) / (hi - lo)
}

func ATRProxy(closes []float64, period int) float64 {
	if period <= 0 {
		period = 14
	}
	if len(closes) < period+1 {
		return 0
	}
	var sum float64
	for i := len(closes) - period; i < len(closes); i++ {
		sum += math.Abs(closes[i] - closes[i-1])
	}
	return sum / float64(period)
}

func highestLowest(closes []float64, period int) (hi, lo float64, ok bool) {
	if period <= 0 || len(closes) < period {
		return 0, 0, false
	}
	slice := closes[len(closes)-period:]
	hi, lo = slice[0], slice[0]
	for _, v := range slice {
		if v > hi {
			hi = v
		}
		if v < lo {
			lo = v
		}
	}
	return hi, lo, true
}

// MACD returns macd line, signal line, histogram (last bar).
func MACD(closes []float64, fast, slow, signal int) (macd, sig, hist float64) {
	if fast <= 0 {
		fast = 12
	}
	if slow <= 0 {
		slow = 26
	}
	if signal <= 0 {
		signal = 9
	}
	if len(closes) < slow+signal {
		return 0, 0, 0
	}
	ef := EMASeries(closes, fast)
	es := EMASeries(closes, slow)
	line := make([]float64, len(closes))
	for i := range closes {
		line[i] = ef[i] - es[i]
	}
	sigSeries := EMASeries(line, signal)
	macd = line[len(line)-1]
	sig = sigSeries[len(sigSeries)-1]
	hist = macd - sig
	return macd, sig, hist
}

func MACDSeries(closes []float64, fast, slow, signal int) (macdLine, signalLine []float64) {
	if fast <= 0 {
		fast = 12
	}
	if slow <= 0 {
		slow = 26
	}
	if signal <= 0 {
		signal = 9
	}
	ef := EMASeries(closes, fast)
	es := EMASeries(closes, slow)
	macdLine = make([]float64, len(closes))
	for i := range closes {
		macdLine[i] = ef[i] - es[i]
	}
	signalLine = EMASeries(macdLine, signal)
	return macdLine, signalLine
}

// Bollinger returns mid, upper, lower for last bar.
func Bollinger(closes []float64, period int, mult float64) (mid, upper, lower float64) {
	if period <= 0 {
		period = 20
	}
	if mult <= 0 {
		mult = 2
	}
	if len(closes) < period {
		return 0, 0, 0
	}
	mid = SMA(closes, period)
	var sum float64
	for i := len(closes) - period; i < len(closes); i++ {
		d := closes[i] - mid
		sum += d * d
	}
	sd := math.Sqrt(sum / float64(period))
	return mid, mid + mult*sd, mid - mult*sd
}

// Ichimoku last-bar values (close-only approximation: high=low=close).
type Ichimoku struct {
	Tenkan, Kijun, SpanA, SpanB, CloudTop, CloudBot float64
	PrevTenkan, PrevKijun                          float64
}

func CalcIchimoku(closes []float64) Ichimoku {
	var ic Ichimoku
	n := len(closes)
	if n < 52 {
		return ic
	}
	midHL := func(period, end int) float64 {
		if end < period-1 || end >= n {
			return 0
		}
		hi, lo, ok := highestLowest(closes[:end+1], period)
		if !ok {
			return 0
		}
		return (hi + lo) / 2
	}
	ic.Tenkan = midHL(9, n-1)
	ic.Kijun = midHL(26, n-1)
	ic.PrevTenkan = midHL(9, n-2)
	ic.PrevKijun = midHL(26, n-2)
	// Senkou Span A/B plotted ahead — for "cloud now" use values from 26 bars ago
	spanANow := (midHL(9, n-1-26) + midHL(26, n-1-26)) / 2
	spanBNow := midHL(52, n-1-26)
	ic.SpanA = spanANow
	ic.SpanB = spanBNow
	ic.CloudTop = math.Max(spanANow, spanBNow)
	ic.CloudBot = math.Min(spanANow, spanBNow)
	return ic
}

func CCI(closes []float64, period int) float64 {
	if period <= 0 {
		period = 20
	}
	if len(closes) < period {
		return 0
	}
	tp := closes // typical price ≈ close
	sma := SMA(tp, period)
	var md float64
	for i := len(tp) - period; i < len(tp); i++ {
		md += math.Abs(tp[i] - sma)
	}
	md /= float64(period)
	if md < 1e-12 {
		return 0
	}
	return (tp[len(tp)-1] - sma) / (0.015 * md)
}

func WilliamsR(closes []float64, period int) float64 {
	if period <= 0 {
		period = 14
	}
	hi, lo, ok := highestLowest(closes, period)
	if !ok {
		return -50
	}
	if hi-lo < 1e-12 {
		return -50
	}
	return -100 * (hi - closes[len(closes)-1]) / (hi - lo)
}

func ROC(closes []float64, period int) float64 {
	if period <= 0 {
		period = 12
	}
	if len(closes) <= period || closes[len(closes)-1-period] <= 0 {
		return 0
	}
	return (closes[len(closes)-1]/closes[len(closes)-1-period] - 1) * 100
}

func StochRSI(closes []float64, period int) float64 {
	rs := RSISeries(closes, period)
	return Stochastic(rs, period)
}

func crossedUp(prev, cur float64) bool   { return prev <= 0 && cur > 0 }
func crossedDown(prev, cur float64) bool { return prev >= 0 && cur < 0 }

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
