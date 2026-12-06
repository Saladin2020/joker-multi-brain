package backtest

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/ml"
)

type Config struct {
	ZEnter   float64
	ZExit    float64
	Lookback int
	CostBps  float64 // round-trip cost proxy per entry+exit (spread+comm)
	PairA    string
	PairB    string
}

type Report struct {
	OK           bool      `json:"ok"`
	TS           string    `json:"ts"`
	Pair         string    `json:"pair"`
	Bars         int       `json:"bars"`
	Trades       int       `json:"trades"`
	Wins         int       `json:"wins"`
	WinRatePct   float64   `json:"win_rate_pct"`
	NetScore     float64   `json:"net_score"`
	MaxDD        float64   `json:"max_dd"`
	AvgHoldBars  float64   `json:"avg_hold_bars"`
	CostBps      float64   `json:"cost_bps"`
	Note         string    `json:"note"`
	EquityCurve  []float64 `json:"equity_curve"`
	Pairs        []Report  `json:"pairs,omitempty"`
	MLAfterTrain string    `json:"ml_after_train,omitempty"`
}

// ProgressFunc reports completed pair units (1 each).
type ProgressFunc func(doneDelta int, pair string)

// RunPairsMeanReversion simulates z-score mean reversion on two return series.
func RunPairsMeanReversion(retA, retB []float64, cfg Config, model *ml.StubModel) Report {
	if cfg.ZEnter <= 0 {
		cfg.ZEnter = 2
	}
	if cfg.ZExit <= 0 {
		cfg.ZExit = 0.5
	}
	if cfg.Lookback <= 0 {
		cfg.Lookback = 40
	}
	if cfg.CostBps <= 0 {
		cfg.CostBps = 2.0
	}
	n := len(retA)
	if len(retB) < n {
		n = len(retB)
	}
	rep := Report{
		OK: true, TS: time.Now().Format(time.RFC3339),
		Pair: cfg.PairA + "/" + cfg.PairB, Bars: n, CostBps: cfg.CostBps,
		Note:        fmt.Sprintf("pairs MR; cost=%.1f bps RT", cfg.CostBps),
		EquityCurve: []float64{0},
	}
	if n < cfg.Lookback+5 {
		rep.OK = false
		rep.Note = "not enough return history for backtest"
		return rep
	}

	pos := 0
	entryZ := 0.0
	hold := 0
	var holdSum float64
	equity := 0.0
	peak := 0.0
	maxDD := 0.0
	cost := cfg.CostBps / 10000.0

	for i := cfg.Lookback; i < n; i++ {
		a := retA[i-cfg.Lookback : i+1]
		b := retB[i-cfg.Lookback : i+1]
		z := corr.SpreadZScore(a, b, cfg.Lookback)
		spreadRet := retA[i] - retB[i]

		if model != nil && pos == 0 {
			_ = model.Predict(ml.Features{ZScore: z, Ret: retA[i]})
		}

		if pos == 0 {
			if z >= cfg.ZEnter {
				pos = -1
				entryZ = z
				hold = 0
				equity -= cost
			} else if z <= -cfg.ZEnter {
				pos = 1
				entryZ = z
				hold = 0
				equity -= cost
			}
		} else {
			hold++
			pnl := float64(pos) * (-spreadRet)
			equity += pnl
			exit := math.Abs(z) <= cfg.ZExit || (entryZ != 0 && z*entryZ < 0)
			if exit {
				equity -= cost
				rep.Trades++
				if pnl > 0 {
					rep.Wins++
				}
				holdSum += float64(hold)
				pos = 0
			}
		}
		if equity > peak {
			peak = equity
		}
		dd := peak - equity
		if dd > maxDD {
			maxDD = dd
		}
		if i%5 == 0 || i == n-1 {
			rep.EquityCurve = append(rep.EquityCurve, equity)
		}
	}
	rep.NetScore = equity
	rep.MaxDD = maxDD
	if rep.Trades > 0 {
		rep.WinRatePct = float64(rep.Wins) / float64(rep.Trades) * 100
		rep.AvgHoldBars = holdSum / float64(rep.Trades)
	}
	return rep
}

var defaultPairs = [][2]string{
	{"EURUSD", "GBPUSD"},
	{"AUDUSD", "NZDUSD"},
	{"USDCHF", "USDJPY"},
	{"EURJPY", "GBPJPY"},
	{"USDCAD", "USDCHF"},
	{"EURUSD", "EURJPY"},
}

// RunMultiPairs runs mean-reversion on several pairs in parallel and aggregates.
func RunMultiPairs(returns map[string][]float64, cfg Config, model *ml.StubModel) Report {
	return RunMultiPairsProgress(returns, cfg, model, nil)
}

func RunMultiPairsProgress(returns map[string][]float64, cfg Config, model *ml.StubModel, onProg ProgressFunc) Report {
	agg := Report{
		OK: true, TS: time.Now().Format(time.RFC3339),
		Pair: "multi", CostBps: cfg.CostBps,
		Note: "multi-pair MR with realistic RT cost", EquityCurve: []float64{0},
	}
	type work struct {
		a, b string
	}
	works := make([]work, 0, len(defaultPairs))
	for _, p := range defaultPairs {
		ra, okA := returns[p[0]]
		rb, okB := returns[p[1]]
		if !okA || !okB || len(ra) < 20 || len(rb) < 20 {
			continue
		}
		works = append(works, work{a: p[0], b: p[1]})
	}

	subs := []Report{}
	var mu sync.Mutex
	var wg sync.WaitGroup

	if len(works) == 0 {
		keys := make([]string, 0, len(returns))
		for k := range returns {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) < 2 {
			agg.OK = false
			agg.Note = "need ≥2 symbols with return history"
			return agg
		}
		c := cfg
		c.PairA, c.PairB = keys[0], keys[1]
		r := RunPairsMeanReversion(returns[keys[0]], returns[keys[1]], c, model)
		if onProg != nil {
			onProg(1, r.Pair)
		}
		return r
	}

	for _, w := range works {
		wg.Add(1)
		go func(a, b string) {
			defer wg.Done()
			c := cfg
			c.PairA, c.PairB = a, b
			r := RunPairsMeanReversion(returns[a], returns[b], c, model)
			if onProg != nil {
				onProg(1, r.Pair)
			}
			if !r.OK {
				return
			}
			mu.Lock()
			subs = append(subs, r)
			mu.Unlock()
		}(w.a, w.b)
	}
	wg.Wait()

	if len(subs) == 0 {
		agg.OK = false
		agg.Note = "no pair produced a report"
		return agg
	}

	eqLen := 0
	for _, r := range subs {
		agg.Trades += r.Trades
		agg.Wins += r.Wins
		agg.NetScore += r.NetScore
		if r.MaxDD > agg.MaxDD {
			agg.MaxDD = r.MaxDD
		}
		if len(r.EquityCurve) > eqLen {
			eqLen = len(r.EquityCurve)
		}
		if r.Bars > agg.Bars {
			agg.Bars = r.Bars
		}
	}
	combined := make([]float64, eqLen)
	for _, r := range subs {
		for i := 0; i < eqLen; i++ {
			v := 0.0
			if i < len(r.EquityCurve) {
				v = r.EquityCurve[i]
			} else if len(r.EquityCurve) > 0 {
				v = r.EquityCurve[len(r.EquityCurve)-1]
			}
			combined[i] += v
		}
	}
	agg.EquityCurve = combined
	agg.Pairs = subs
	names := make([]string, 0, len(subs))
	for _, s := range subs {
		names = append(names, s.Pair)
	}
	agg.Pair = fmt.Sprintf("%d pairs", len(subs))
	agg.Note = fmt.Sprintf("multi parallel: %v · cost=%.1f bps RT", names, cfg.CostBps)
	if agg.Trades > 0 {
		agg.WinRatePct = float64(agg.Wins) / float64(agg.Trades) * 100
	}
	return agg
}
