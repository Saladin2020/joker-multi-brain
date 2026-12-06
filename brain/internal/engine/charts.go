package engine

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

type ChartSeries struct {
	Symbol string    `json:"symbol"`
	Labels []string  `json:"labels"`
	Closes []float64 `json:"closes"`
	Times  []int64   `json:"times"`
}

type ZScoreChart struct {
	Pair   string    `json:"pair"`
	Labels []string  `json:"labels"`
	Z      []float64 `json:"z"`
	ZEnter float64   `json:"z_enter"`
	ZExit  float64   `json:"z_exit"`
}

type ChartMarker struct {
	Time   string  `json:"time"`
	Label  string  `json:"label"`
	Kind   string  `json:"kind"` // entry|exit
	Symbol string  `json:"symbol,omitempty"`
	Index  int     `json:"index"` // aligned to price labels when possible
	Price  float64 `json:"price,omitempty"`
}

type NamedSeries struct {
	Labels []string  `json:"labels"`
	Values []float64 `json:"values"`
	Note   string    `json:"note,omitempty"`
}

type ChartsPayload struct {
	OK           bool          `json:"ok"`
	Note         string        `json:"note,omitempty"`
	Prices       []ChartSeries `json:"prices"`
	ZScore       ZScoreChart   `json:"zscore"`
	ZScores      []ZScoreChart `json:"zscores"`
	Equity       []float64     `json:"equity_curve"`
	EquityNote   string        `json:"equity_note,omitempty"`
	EquityPeak   []float64     `json:"equity_peak,omitempty"` // high-water mark for overlay
	Drawdown     []float64     `json:"drawdown"`              // depth ≥ 0 from peak
	DrawdownNote string        `json:"drawdown_note,omitempty"`
	DailyPnL     NamedSeries   `json:"daily_pnl"`
	StrategyPnL  NamedSeries   `json:"strategy_pnl"`
	SessionPnL   NamedSeries   `json:"session_pnl"`
	HoldScatter  []HoldScatterPoint `json:"hold_scatter"`
	LiveEquity   LiveEquityChart    `json:"live_equity"`
	HistoryBars  int           `json:"history_bars"`
	Markers      []ChartMarker `json:"markers"`
}

// LiveEquityChart tracks account equity vs balance over time.
type LiveEquityChart struct {
	Labels  []string  `json:"labels"`
	Equity  []float64 `json:"equity"`
	Balance []float64 `json:"balance"`
	Delta   []float64 `json:"delta"` // equity - balance
	CurrentEquity  float64 `json:"current_equity"`
	CurrentBalance float64 `json:"current_balance"`
	CurrentDelta   float64 `json:"current_delta"`
	Note    string    `json:"note,omitempty"`
}

// HoldScatterPoint is duration-held vs P/L for the scatter chart.
type HoldScatterPoint struct {
	Ticket   int     `json:"ticket"`
	Symbol   string  `json:"symbol"`
	Strategy string  `json:"strategy"`
	HoldMin  float64 `json:"hold_min"`
	Profit   float64 `json:"profit"`
	Win      bool    `json:"win"`
}

func (e *Engine) SetLastHistory(h store.HistoryPayload) {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	e.lastHistory = h
}

func (e *Engine) GetLastHistory() store.HistoryPayload {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	return e.lastHistory
}

func (e *Engine) ChartsOverview() ChartsPayload {
	cfg := e.SnapshotConfig()
	out := ChartsPayload{OK: true, HistoryBars: e.mem.ReturnsCount()}

	hist := e.GetLastHistory()
	if len(hist.Series) == 0 {
		_ = store.ReadJSONFile(filepath.Join(cfg.Paths.DataDir, "history.json"), &hist)
		if len(hist.Series) > 0 {
			e.SetLastHistory(hist)
		}
	}

	// Price pane: every symbol from EA InpSymbols / live market (not a fixed top-4).
	bases := e.LiveBases()
	byBase := map[string]store.HistorySeries{}
	for _, s := range hist.Series {
		if len(s.Closes) == 0 {
			continue
		}
		b := strings.ToUpper(symbols.Base(s.Symbol))
		if _, ok := byBase[b]; !ok {
			byBase[b] = s
		}
	}
	picked := map[string]bool{}
	for _, want := range bases {
		if s, ok := byBase[strings.ToUpper(want)]; ok {
			out.Prices = append(out.Prices, toChartSeries(s))
			picked[strings.ToUpper(want)] = true
		}
	}
	// history-only symbols (if market empty / lagging) — still show all available
	if len(out.Prices) == 0 {
		for _, s := range hist.Series {
			if len(s.Closes) == 0 {
				continue
			}
			b := strings.ToUpper(symbols.Base(s.Symbol))
			if picked[b] {
				continue
			}
			out.Prices = append(out.Prices, toChartSeries(s))
			picked[b] = true
		}
	} else {
		for _, s := range hist.Series {
			b := strings.ToUpper(symbols.Base(s.Symbol))
			if picked[b] || len(s.Closes) == 0 {
				continue
			}
			out.Prices = append(out.Prices, toChartSeries(s))
			picked[b] = true
		}
	}

	rets := e.mem.GetReturns()
	look := cfg.CorrLookback
	if look < 20 {
		look = 20
	}
	// Z pane: every stat-arb pair from live catalog (same bases as InpSymbols)
	out.ZScores = nil
	for _, p := range e.StatPairs() {
		z := buildZChart(rets, hist, p[0], p[1], cfg.ZEnter, cfg.ZExit, look)
		if len(z.Z) == 0 {
			continue
		}
		out.ZScores = append(out.ZScores, z)
	}
	if len(out.ZScores) == 0 {
		out.ZScore = buildZChart(rets, hist, "EURUSD", "GBPUSD", cfg.ZEnter, cfg.ZExit, look)
		if len(out.ZScore.Z) > 0 {
			out.ZScores = []ZScoreChart{out.ZScore}
		}
	} else {
		out.ZScore = out.ZScores[0]
	}

	if e.database != nil {
		live := e.database.EquityCurve(400)
		if len(live) > 1 {
			out.Equity = live
			out.EquityNote = "live closed trades"
		} else if rep, err := e.database.LatestBacktest(); err == nil {
			if curve, ok := rep["equity_curve"].([]any); ok {
				for _, v := range curve {
					if f, ok := v.(float64); ok {
						out.Equity = append(out.Equity, f)
					}
				}
			}
			if pair, ok := rep["pair"].(string); ok {
				out.EquityNote = "backtest " + pair
			}
		}
		dl, dv := e.database.DailyPnL(21)
		out.DailyPnL = NamedSeries{Labels: dl, Values: dv, Note: "กำไร/ขาดทุนรายวัน (ไม้ปิด)"}
		sl, sv := e.database.SessionPnL()
		out.SessionPnL = NamedSeries{Labels: sl, Values: sv, Note: "แยกตาม session เปิดไม้"}
		for _, row := range e.database.TradeStatsByStrategy() {
			strat, _ := row["strategy"].(string)
			if strat == "" || strat == "unknown" || strat == "test_trade" {
				continue
			}
			label, _ := row["label_th"].(string)
			if label == "" {
				label = strat
			}
			net, _ := row["net_profit"].(float64)
			out.StrategyPnL.Labels = append(out.StrategyPnL.Labels, label)
			out.StrategyPnL.Values = append(out.StrategyPnL.Values, net)
		}
		out.StrategyPnL.Note = "net ต่อวิธี (ไม่รวม test/unknown)"
		for _, p := range e.database.HoldScatter(400) {
			out.HoldScatter = append(out.HoldScatter, HoldScatterPoint{
				Ticket: p.Ticket, Symbol: p.Symbol, Strategy: p.Strategy,
				HoldMin: p.HoldMin, Profit: p.Profit, Win: p.Win,
			})
		}
		labs, eqLive, balLive, dlt := e.database.LiveEquitySeries(400)
		out.LiveEquity = LiveEquityChart{
			Labels: labs, Equity: eqLive, Balance: balLive, Delta: dlt,
			Note: "equity vs balance (สุทธิลอยตัว = equity−balance)",
		}
	}
	market, _, _, _, _, _, _ := e.mem.Snapshot()
	if market.Equity > 0 || market.Balance > 0 {
		out.LiveEquity.CurrentEquity = market.Equity
		out.LiveEquity.CurrentBalance = market.Balance
		out.LiveEquity.CurrentDelta = market.Equity - market.Balance
		if len(out.LiveEquity.Labels) == 0 {
			nowLab := time.Now().Format("01-02 15:04")
			out.LiveEquity.Labels = []string{nowLab}
			out.LiveEquity.Equity = []float64{market.Equity}
			out.LiveEquity.Balance = []float64{market.Balance}
			out.LiveEquity.Delta = []float64{market.Equity - market.Balance}
			out.LiveEquity.Note = "จุดแรก · กำลังสะสมประวัติทุก ~20 วินาที"
			if e.database != nil {
				e.maybeSnapEquity(market)
			}
		}
	}
	if len(out.Equity) == 0 {
		out.EquityNote = "journal empty · run backtest for paper curve"
	}
	balRef := market.Balance
	if balRef <= 0 {
		balRef = market.Equity
	}
	out.Drawdown = drawdownPctOfBalance(out.Equity, balRef)
	if len(out.Drawdown) > 0 {
		out.DrawdownNote = fmt.Sprintf("DD %% ของ balance (ฐาน %.0f)", balRef)
		out.EquityPeak = runningPeak(out.Equity)
	}
	out.Markers = e.collectMarkers(out.Prices)
	if len(out.Prices) == 0 && len(out.ZScore.Z) == 0 {
		out.OK = false
		out.Note = "waiting for history.json from EA (compile EA with closes)"
	}
	return out
}

func buildZChart(rets map[string][]float64, hist store.HistoryPayload, a, b string, zEnter, zExit float64, look int) ZScoreChart {
	out := ZScoreChart{Pair: a + "/" + b, ZEnter: zEnter, ZExit: zExit}
	ra, okA := rets[a]
	rb, okB := rets[b]
	if !okA || !okB {
		return out
	}
	n := len(ra)
	if len(rb) < n {
		n = len(rb)
	}
	labels := []string{}
	zs := []float64{}
	start := look
	if start >= n {
		start = n / 2
	}
	if start < 5 {
		start = 5
	}
	for i := start; i < n; i++ {
		z := corr.SpreadZScore(ra[:i+1], rb[:i+1], look)
		zs = append(zs, z)
		labels = append(labels, "")
	}
	for _, s := range hist.Series {
		if symbols.Base(s.Symbol) == a && len(s.Times) >= len(zs) {
			off := len(s.Times) - len(zs)
			for i := range zs {
				labels[i] = formatUnix(s.Times[off+i])
			}
			break
		}
	}
	out.Labels = labels
	out.Z = zs
	return out
}

// runningPeak is the high-water mark of cumulative equity at each step.
func runningPeak(eq []float64) []float64 {
	if len(eq) == 0 {
		return nil
	}
	out := make([]float64, len(eq))
	peak := eq[0]
	for i, v := range eq {
		if v > peak {
			peak = v
		}
		out[i] = peak
	}
	return out
}

// drawdownPctOfBalance: underwater depth from peak cumulative PnL, as % of account balance.
// eq is closed-trade cumulative PnL starting at 0. balanceRef is current (or best-known) balance.
func drawdownPctOfBalance(eq []float64, balanceRef float64) []float64 {
	if len(eq) == 0 {
		return nil
	}
	// Reconstruct approximate starting balance: bal0 + eq[last] ≈ current balance.
	bal0 := balanceRef
	if bal0 > 0 && len(eq) > 0 {
		bal0 = balanceRef - eq[len(eq)-1]
	}
	if bal0 < 100 {
		// fallback when balance unknown / tiny
		bal0 = balanceRef
	}
	if bal0 < 100 {
		bal0 = 100
	}
	peak := eq[0]
	out := make([]float64, len(eq))
	for i, v := range eq {
		if v > peak {
			peak = v
		}
		depth := peak - v
		if depth < 0 {
			depth = 0
		}
		// % of starting balance (stable scale); clamp absurd spikes
		pct := depth / bal0 * 100
		if math.IsNaN(pct) || math.IsInf(pct, 0) {
			pct = 0
		}
		out[i] = pct
	}
	return out
}

func (e *Engine) collectMarkers(prices []ChartSeries) []ChartMarker {
	_, _, _, decs, _, _, _ := e.mem.Snapshot()
	var labels []string
	var times []int64
	if len(prices) > 0 {
		labels = prices[0].Labels
		times = prices[0].Times
	}
	out := []ChartMarker{}
	for i := len(decs) - 1; i >= 0 && len(out) < 40; i-- {
		d := decs[i]
		dec := strings.ToLower(d.Decision)
		kind := ""
		switch dec {
		case "basket", "buy", "sell", "paper":
			kind = "entry"
		case "close", "flatten":
			kind = "exit"
		default:
			continue
		}
		idx := nearestLabelIndex(d.TS, labels, times)
		out = append(out, ChartMarker{
			Time: d.TS, Label: dec + " " + d.Symbol, Kind: kind,
			Symbol: d.Symbol, Index: idx,
		})
	}
	return out
}

func toChartSeries(s store.HistorySeries) ChartSeries {
	labels := make([]string, len(s.Closes))
	for i := range s.Closes {
		if i < len(s.Times) {
			labels[i] = formatUnix(s.Times[i])
		} else {
			labels[i] = strconv.Itoa(i)
		}
	}
	return ChartSeries{
		Symbol: s.Symbol,
		Labels: labels,
		Closes: append([]float64{}, s.Closes...),
		Times:  append([]int64{}, s.Times...),
	}
}

func formatUnix(t int64) string {
	if t <= 0 {
		return ""
	}
	return time.Unix(t, 0).Format("01-02 15:04")
}

func nearestLabelIndex(ts string, labels []string, unixTimes []int64) int {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t, err = time.Parse("2006-01-02 15:04:05", ts)
	}
	if err != nil || (len(labels) == 0 && len(unixTimes) == 0) {
		return -1
	}
	want := t.Unix()
	best, bestAbs := -1, math.MaxFloat64
	if len(unixTimes) > 0 {
		for i, u := range unixTimes {
			d := math.Abs(float64(u - want))
			if d < bestAbs {
				bestAbs, best = d, i
			}
		}
		return best
	}
	key := t.Format("01-02 15:04")
	for i, lab := range labels {
		if lab == key {
			return i
		}
	}
	return len(labels) - 1
}
