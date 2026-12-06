package engine

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/news"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

// DefaultStatPairs — fallback when market has no symbols yet.
func DefaultStatPairs() [][2]string {
	return [][2]string{
		{"EURUSD", "GBPUSD"},
		{"USDCHF", "USDJPY"},
		{"USDCAD", "USDCHF"},
		{"EURUSD", "EURJPY"},
		{"EURUSD", "EURGBP"},
		{"EURJPY", "EURGBP"},
	}
}

// AllStatPairs keeps the old name for callers without engine context.
func AllStatPairs() [][2]string { return DefaultStatPairs() }

// BuildStatPairs maps tradable pairs from live bases (InpSymbols → market).
// Includes every unordered combo that shares a currency leg (e.g. EURUSD+GBPUSD).
func BuildStatPairs(bases []string) [][2]string {
	uniq := map[string]bool{}
	list := make([]string, 0, len(bases))
	for _, b := range bases {
		b = strings.ToUpper(symbols.Base(b))
		if len(b) < 6 || uniq[b] {
			continue
		}
		uniq[b] = true
		list = append(list, b)
	}
	sort.Strings(list)
	if len(list) < 2 {
		return DefaultStatPairs()
	}
	out := make([][2]string, 0, len(list))
	for i := 0; i < len(list); i++ {
		for j := i + 1; j < len(list); j++ {
			a, b := list[i], list[j]
			if shareCurrency(a, b) {
				out = append(out, [2]string{a, b})
			}
		}
	}
	if len(out) == 0 {
		return DefaultStatPairs()
	}
	return out
}

func shareCurrency(a, b string) bool {
	if len(a) < 6 || len(b) < 6 {
		return false
	}
	ca, cb := a[:3], a[3:6]
	da, db := b[:3], b[3:6]
	return ca == da || ca == db || cb == da || cb == db
}

// LiveBases returns FX bases currently in the market snapshot.
func (e *Engine) LiveBases() []string {
	if e == nil || e.mem == nil {
		return nil
	}
	market, _, _, _, _, _, _ := e.mem.Snapshot()
	out := make([]string, 0, len(market.Symbols))
	seen := map[string]bool{}
	for _, s := range market.Symbols {
		b := strings.ToUpper(symbols.Base(s.Symbol))
		if len(b) < 6 || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// StatPairs is the live catalog for pairs trading / Pairs Lab.
func (e *Engine) StatPairs() [][2]string {
	return BuildStatPairs(e.LiveBases())
}

func breakoutSymbols() []string {
	return []string{"EURUSD", "GBPUSD", "USDJPY", "XAUUSD"}
}

func sumAbsRet(xs []float64, n int) float64 {
	if n <= 0 || len(xs) == 0 {
		return 0
	}
	if n > len(xs) {
		n = len(xs)
	}
	s := 0.0
	for i := len(xs) - n; i < len(xs); i++ {
		s += math.Abs(xs[i])
	}
	return s
}

func stdRet(xs []float64, n int) float64 {
	if n < 2 || len(xs) < 2 {
		return 0
	}
	if n > len(xs) {
		n = len(xs)
	}
	slice := xs[len(xs)-n:]
	mean := 0.0
	for _, v := range slice {
		mean += v
	}
	mean /= float64(len(slice))
	v := 0.0
	for _, x := range slice {
		d := x - mean
		v += d * d
	}
	return math.Sqrt(v / float64(len(slice)))
}

// momentumAgainstMeanRevert: positive when short-term move fights the intended fade.
func momentumAgainstMeanRevert(rets []float64, z float64, bars int) float64 {
	if len(rets) == 0 {
		return 0
	}
	if bars <= 0 {
		bars = 3
	}
	if bars > len(rets) {
		bars = len(rets)
	}
	sum := 0.0
	for i := len(rets) - bars; i < len(rets); i++ {
		sum += rets[i]
	}
	// z>0 → want sell A (expect down). Against = still rising.
	if z > 0 && sum > 0 {
		return math.Min(1, sum*500)
	}
	if z < 0 && sum < 0 {
		return math.Min(1, -sum*500)
	}
	return 0
}

func holdCost01(market store.MarketSnapshot, legs string) float64 {
	_, _, detail := estimateEntryCostBps(market, legs)
	// reuse swap portion roughly from cost estimate total / 10 capped
	cost, _, _ := estimateEntryCostBps(market, legs)
	_ = detail
	return math.Min(1, cost/8.0)
}

func swapHostile(market store.MarketSnapshot, symbol, side string, maxAbsSwap float64) (bool, string) {
	if maxAbsSwap <= 0 {
		return false, ""
	}
	for _, s := range market.Symbols {
		if symbols.Base(s.Symbol) != symbols.Base(symbol) && s.Symbol != symbol {
			continue
		}
		sw := s.SwapLong
		if strings.EqualFold(side, "sell") {
			sw = s.SwapShort
		}
		if sw < -maxAbsSwap {
			return true, fmt.Sprintf("carry_block: swap=%.2f < -%.2f (%s %s)", sw, maxAbsSwap, symbol, side)
		}
		return false, ""
	}
	return false, ""
}

func legsSwapHostile(market store.MarketSnapshot, legs string, maxAbsSwap float64) (bool, string) {
	if maxAbsSwap <= 0 {
		return false, ""
	}
	for _, part := range strings.Split(legs, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		sym, side := part, "buy"
		if i := strings.Index(part, ":"); i >= 0 {
			sym = part[:i]
			side = part[i+1:]
		}
		if bad, why := swapHostile(market, sym, side, maxAbsSwap); bad {
			return true, why
		}
	}
	return false, ""
}

func parseFloatLoose(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, ",", "")
	s = strings.TrimSuffix(s, "%")
	s = strings.TrimSuffix(s, "K")
	s = strings.TrimSuffix(s, "M")
	s = strings.TrimSuffix(s, "B")
	if s == "" || s == "-" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// newsFadeSetup: high-impact event released recently with actual vs forecast surprise.
func newsFadeSetup(cal news.Calendar, now time.Time, afterMin, withinMin float64) (ok bool, surprise float64, ev news.Event, explain string) {
	bestAbs := withinMin + 1
	for _, e := range cal.Events {
		if !strings.EqualFold(e.Impact, "high") {
			continue
		}
		act, okA := parseFloatLoose(e.Actual)
		fc, okF := parseFloatLoose(e.Forecast)
		if !okA || !okF {
			continue
		}
		t, err := news.ParseEventTime(e.Time)
		if err != nil {
			continue
		}
		minsAgo := now.Sub(t).Minutes() // positive = past
		if minsAgo < afterMin || minsAgo > withinMin {
			continue
		}
		if minsAgo < bestAbs {
			bestAbs = minsAgo
			surp := act - fc
			// normalize small
			scale := math.Abs(fc)
			if scale < 1e-6 {
				scale = 1
			}
			surprise = math.Max(-2, math.Min(2, surp/scale))
			ev = e
			ok = true
			explain = fmt.Sprintf("news_fade: %s %s actual=%s forecast=%s surprise≈%.2f (%.0fm ago)",
				e.Currency, e.Title, e.Actual, e.Forecast, surprise, minsAgo)
		}
	}
	return
}

func currencyToSymbols(cur string) []string {
	c := strings.ToUpper(cur)
	switch c {
	case "USD":
		return []string{"EURUSD", "GBPUSD", "USDJPY", "USDCHF", "USDCAD", "AUDUSD"}
	case "EUR":
		return []string{"EURUSD", "EURJPY", "EURGBP"}
	case "GBP":
		return []string{"GBPUSD", "GBPJPY", "EURGBP"}
	case "JPY":
		return []string{"USDJPY", "EURJPY", "GBPJPY"}
	case "AUD":
		return []string{"AUDUSD", "AUDNZD"}
	case "NZD":
		return []string{"NZDUSD", "AUDNZD"}
	case "CAD":
		return []string{"USDCAD"}
	case "CHF":
		return []string{"USDCHF"}
	default:
		return nil
	}
}

// atrProxy: std of returns * mid as rough volatility.
func atrProxy(rets []float64, mid float64, n int) float64 {
	s := stdRet(rets, n)
	if mid <= 0 {
		mid = 1
	}
	return s * mid * math.Sqrt(float64(n))
}

func midOf(market store.MarketSnapshot, base string) float64 {
	for _, s := range market.Symbols {
		if symbols.Base(s.Symbol) == base || s.Symbol == base {
			return (s.Bid + s.Ask) / 2
		}
	}
	return 0
}

func lastRetN(xs []float64, n int) float64 {
	if len(xs) == 0 {
		return 0
	}
	if n <= 0 {
		n = 1
	}
	if n > len(xs) {
		n = len(xs)
	}
	s := 0.0
	for i := len(xs) - n; i < len(xs); i++ {
		s += xs[i]
	}
	return s
}

func pairZMap(returns map[string][]float64, lookback int) map[string]float64 {
	bases := make([]string, 0, len(returns))
	for b := range returns {
		bases = append(bases, b)
	}
	out := map[string]float64{}
	for _, p := range BuildStatPairs(bases) {
		ra, okA := returns[p[0]]
		rb, okB := returns[p[1]]
		if okA && okB {
			out[p[0]+"|"+p[1]] = corr.SpreadZScore(ra, rb, lookback)
		}
	}
	return out
}
