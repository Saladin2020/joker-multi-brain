package engine

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/session"
	"joker/brain/internal/shadowlab"
)

// LabDetail returns analytical breakdown for one shadow system (popup).
func (e *Engine) LabDetail(indicator string) (map[string]any, error) {
	indicator = shadowlabNormalize(indicator)
	if indicator == "" {
		return nil, errBadIndicator
	}
	if e.database == nil {
		return nil, errDBNotReady
	}
	_ = e.database.EnsureShadowIndicator(indicator, shadowlab.StatusLab)
	rows, err := e.database.ListShadowTradesByIndicator(indicator, 800)
	if err != nil {
		return nil, err
	}
	cfg := e.shadowCfg(e.GetSettings())
	status := e.database.GetShadowStatus(indicator)
	live := e.database.GetShadowLiveExit(indicator)
	bestExit, bestProf := e.database.BestShadowExit(indicator, 12)
	profiles := e.database.ShadowProfileStats(indicator)

	// sort for best/worst by profit
	byProfit := append([]db.ShadowTradeRow{}, rows...)
	sort.Slice(byProfit, func(i, j int) bool { return byProfit[i].ProfitBps > byProfit[j].ProfitBps })

	bestN, worstN := 5, 5
	if len(byProfit) < bestN {
		bestN = len(byProfit)
	}
	worstStart := len(byProfit) - worstN
	if worstStart < 0 {
		worstStart = 0
	}
	bestTrades := make([]map[string]any, 0, bestN)
	for i := 0; i < bestN; i++ {
		bestTrades = append(bestTrades, tradeInsight(byProfit[i]))
	}
	worstTrades := make([]map[string]any, 0, worstN)
	for i := len(byProfit) - 1; i >= worstStart; i-- {
		worstTrades = append(worstTrades, tradeInsight(byProfit[i]))
	}

	// condition buckets
	bySide := bucketAgg{}
	bySession := bucketAgg{}
	byExitWhy := bucketAgg{}
	bySymbol := bucketAgg{}
	winFeat := featAgg{}
	lossFeat := featAgg{}
	nWin, nLoss := 0, 0
	sum, wins := 0.0, 0
	polSum, polWins, polN := 0.0, 0, 0
	policyTrades := make([]db.ShadowTradeRow, 0, len(rows)/2+1)

	for _, t := range rows {
		sum += t.ProfitBps
		if t.ProfitBps > 0 {
			wins++
		}
		if t.PolicyPick {
			polN++
			polSum += t.ProfitBps
			policyTrades = append(policyTrades, t)
			if t.ProfitBps > 0 {
				polWins++
				nWin++
				winFeat.add(t.FeaturesJSON)
			} else if t.ProfitBps < 0 {
				nLoss++
				lossFeat.add(t.FeaturesJSON)
			}
		}
		bySide.add(strings.ToLower(t.Side), t.ProfitBps)
		bySession.add(sessionFromShadow(t), t.ProfitBps)
		why := t.ExitReason
		if why == "" {
			why = "unknown"
		}
		byExitWhy.add(why, t.ProfitBps)
		bySymbol.add(t.Symbol, t.ProfitBps)
	}

	closed := len(rows)
	dualHit, dualExp := 0.0, 0.0
	if closed > 0 {
		dualHit = float64(wins) / float64(closed)
		dualExp = sum / float64(closed)
	}
	hit, exp := dualHit, dualExp
	scoreN := closed
	if polN > 0 {
		scoreN = polN
		hit = float64(polWins) / float64(polN)
		exp = polSum / float64(polN)
	}

	// best/worst from policy legs when available
	if len(policyTrades) > 0 {
		byProfit = append([]db.ShadowTradeRow{}, policyTrades...)
		sort.Slice(byProfit, func(i, j int) bool { return byProfit[i].ProfitBps > byProfit[j].ProfitBps })
		bestN, worstN = 5, 5
		if len(byProfit) < bestN {
			bestN = len(byProfit)
		}
		worstStart = len(byProfit) - worstN
		if worstStart < 0 {
			worstStart = 0
		}
		bestTrades = bestTrades[:0]
		for i := 0; i < bestN; i++ {
			bestTrades = append(bestTrades, tradeInsight(byProfit[i]))
		}
		worstTrades = worstTrades[:0]
		for i := len(byProfit) - 1; i >= worstStart; i-- {
			worstTrades = append(worstTrades, tradeInsight(byProfit[i]))
		}
	}

	insights := []string{}
	if closed == 0 {
		insights = append(insights, "ยังไม่มีไม้ปิดในระบบนี้ — รอเงื่อนไขเข้าแล้ว dual-side จะจำลองให้")
	} else {
		insights = append(insights, fmt.Sprintf("คะแนนหลัก = ฝั่งที่ ML เลือก (policy N=%d · hit=%.0f%% · exp=%.1f) · dual รวม N=%d exp=%.1f แค่ reference",
			polN, hit*100, exp, closed, dualExp))
		if s := bySide.best(); s != "" {
			insights = append(insights, "ฝั่ง dual ที่ expect ดีสุด: "+s)
		}
		if s := bySide.worst(); s != "" && s != bySide.best() {
			insights = append(insights, "ฝั่งที่อ่อน: "+s)
		}
		if s := bySession.best(); s != "" {
			insights = append(insights, "เซสชันที่แม่นสุด: "+s)
		}
		if s := bySession.worst(); s != "" && s != bySession.best() {
			insights = append(insights, "เซสชันที่แย่: "+s)
		}
		if bestExit.OK {
			insights = append(insights, fmt.Sprintf("โปรไฟล์ TP/SL แนะนำ: %s (tp=%.0f sl=%.0f bps · expect=%.1f)",
				bestExit.Profile, bestExit.TPBps, bestExit.SLBps, bestProf.ExpectBps))
		}
		stSet := e.GetSettings()
		topSyms := e.database.BestShadowSymbols(indicator, stSet.ShadowSymbolMinN, stSet.ShadowSymbolTopK)
		if len(topSyms) > 0 {
			parts := make([]string, 0, len(topSyms))
			for _, s := range topSyms {
				side := s.BestSide
				if side == "" {
					side = "?"
				}
				parts = append(parts, fmt.Sprintf("%s(exp=%.1f·side=%s·n=%d)", s.Symbol, s.ExpectBps, side, s.N))
			}
			insights = append(insights, "คู่ที่ดีสุด: "+strings.Join(parts, ", "))
		}
		if frozen := e.database.GetShadowLiveSymbols(indicator); len(frozen) > 0 {
			insights = append(insights, "live freeze คู่: "+strings.Join(frozen, ", "))
		}
		if df := featDiffSummary(winFeat.avg(nWin), lossFeat.avg(nLoss)); df != "" {
			insights = append(insights, "สภาพที่ไม้ดีมักต่างจากไม้เสีย: "+df)
		}
	}

	profRows := []map[string]any{}
	for _, p := range profiles {
		profRows = append(profRows, map[string]any{
			"profile": p.Profile, "n": p.N, "hit_rate": p.HitRate, "expect_bps": p.ExpectBps,
			"avg_tp_bps": p.AvgTPBps, "avg_sl_bps": p.AvgSLBps, "avg_hold_min": p.AvgHold,
		})
	}
	sort.Slice(profRows, func(i, j int) bool {
		return asF(profRows[i]["expect_bps"]) > asF(profRows[j]["expect_bps"])
	})

	updatable, demoteSug := false, false
	if status == shadowlab.StatusLive {
		curExp, ok := profileExpect(profiles, live.Profile)
		if bestExit.OK && (!ok || bestExit.OK && bestProf.ExpectBps > curExp+0.5 || !live.OK) {
			updatable = true
		}
		if exp < 0 || (scoreN >= cfg.PromoteMinN/2 && hit < cfg.PromoteHit*0.9) {
			demoteSug = true
		}
	} else if status == shadowlab.StatusCandidate {
		demoteSug = true
	}

	return map[string]any{
		"ok": true, "indicator": indicator,
		"label_th": shadowlab.IndicatorLabelTH(indicator),
		"status":   status,
		"summary": map[string]any{
			"closed": closed, "wins": wins, "hit_rate": hit, "expect_bps": exp,
			"sum_bps": map[bool]float64{true: polSum, false: sum}[polN > 0],
			"policy_n": polN, "policy_wins": polWins,
			"dual_hit_rate": dualHit, "dual_expect_bps": dualExp,
			"promote_min_n": cfg.PromoteMinN, "promote_hit": cfg.PromoteHit,
		},
		"insights":         insights,
		"best_trades":      bestTrades,
		"worst_trades":     worstTrades,
		"by_side":          bySide.rows(),
		"by_session":       bySession.rows(),
		"by_exit":          byExitWhy.rows(),
		"by_symbol":        bySymbol.top(6),
		"best_symbols":     e.database.BestShadowSymbols(indicator, e.GetSettings().ShadowSymbolMinN, e.GetSettings().ShadowSymbolTopK),
		"live_symbols":     e.database.GetShadowLiveSymbols(indicator),
		"profiles":         profRows,
		"win_features":     winFeat.avg(nWin),
		"loss_features":    lossFeat.avg(nLoss),
		"live_exit":        live,
		"best_exit":        bestExit,
		"updatable":        updatable,
		"demote_suggested": demoteSug,
		"note_th":          "จำลอง 2 ฝั่ง · คะแนนจากฝั่งที่ ML เลือก · promote ดู policy ไม่ถัว dual",
	}, nil
}

func tradeInsight(t db.ShadowTradeRow) map[string]any {
	feat, _ := ml.UnmarshalFeatures(t.FeaturesJSON)
	cond := conditionLine(t, feat)
	return map[string]any{
		"id": t.ID, "symbol": t.Symbol, "side": t.Side, "profile": t.Profile,
		"profit_bps": t.ProfitBps, "exit_reason": t.ExitReason,
		"hold_min": t.HoldMin, "tp_bps": t.TPBps, "sl_bps": t.SLBps,
		"entry_ts": t.EntryTS, "exit_ts": t.ExitTS, "reason": t.Reason,
		"session": sessionFromShadow(t), "condition": cond,
		"features": ml.ToMap(feat),
	}
}

func conditionLine(t db.ShadowTradeRow, feat ml.Features) string {
	parts := []string{}
	if t.Profile != "" {
		parts = append(parts, "profile="+t.Profile)
	}
	parts = append(parts, "side="+t.Side, "session="+sessionFromShadow(t))
	if t.ExitReason != "" {
		parts = append(parts, "exit="+t.ExitReason)
	}
	if feat.SessionH > 0 || feat.Momentum != 0 || feat.RangePos != 0 || feat.Spread != 0 {
		parts = append(parts, fmt.Sprintf("mom=%.2f range=%.2f spread=%.2f hour≈%.0f",
			feat.Momentum, feat.RangePos, feat.Spread, feat.SessionH*24))
	}
	if t.Reason != "" {
		// keep short trigger text
		r := t.Reason
		if i := strings.Index(r, " · "); i > 0 {
			r = r[:i]
		}
		if len(r) > 80 {
			r = r[:80] + "…"
		}
		parts = append(parts, r)
	}
	return strings.Join(parts, " · ")
}

func sessionFromShadow(t db.ShadowTradeRow) string {
	low := strings.ToLower(t.Reason)
	for _, s := range []string{"asia", "london", "ny", "off"} {
		if strings.Contains(low, s) {
			return s
		}
	}
	if t.ExitTS != "" {
		if tm, err := time.Parse(time.RFC3339, t.ExitTS); err == nil {
			return session.Label(tm)
		}
	}
	if t.EntryTS != "" {
		if tm, err := time.Parse(time.RFC3339, t.EntryTS); err == nil {
			return session.Label(tm)
		}
	}
	return "unknown"
}

type bucketAgg map[string]*struct {
	n, wins int
	sum     float64
}

func (b *bucketAgg) ensure() {
	if *b == nil {
		*b = bucketAgg{}
	}
}

func (b *bucketAgg) add(key string, pnl float64) {
	b.ensure()
	if key == "" {
		key = "unknown"
	}
	a := (*b)[key]
	if a == nil {
		a = &struct {
			n, wins int
			sum     float64
		}{}
		(*b)[key] = a
	}
	a.n++
	a.sum += pnl
	if pnl > 0 {
		a.wins++
	}
}

func (b bucketAgg) rows() []map[string]any {
	out := []map[string]any{}
	for k, a := range b {
		hit, exp := 0.0, 0.0
		if a.n > 0 {
			hit = float64(a.wins) / float64(a.n)
			exp = a.sum / float64(a.n)
		}
		out = append(out, map[string]any{"key": k, "n": a.n, "hit_rate": hit, "expect_bps": exp, "sum_bps": a.sum})
	}
	sort.Slice(out, func(i, j int) bool { return asF(out[i]["expect_bps"]) > asF(out[j]["expect_bps"]) })
	return out
}

func (b bucketAgg) top(n int) []map[string]any {
	rows := b.rows()
	if len(rows) > n {
		rows = rows[:n]
	}
	return rows
}

func (b bucketAgg) best() string {
	rows := b.rows()
	if len(rows) == 0 {
		return ""
	}
	return fmt.Sprintf("%v (expect %.1f · n=%v)", rows[0]["key"], asF(rows[0]["expect_bps"]), rows[0]["n"])
}

func (b bucketAgg) worst() string {
	rows := b.rows()
	if len(rows) == 0 {
		return ""
	}
	last := rows[len(rows)-1]
	return fmt.Sprintf("%v (expect %.1f · n=%v)", last["key"], asF(last["expect_bps"]), last["n"])
}

type featAgg struct {
	sum map[string]float64
}

func (f *featAgg) add(raw string) {
	feat, ok := ml.UnmarshalFeatures(raw)
	if !ok {
		return
	}
	if f.sum == nil {
		f.sum = map[string]float64{}
	}
	for k, v := range ml.ToMap(feat) {
		f.sum[k] += v
	}
	f.sum["_n"]++
}

func (f featAgg) avg(n int) map[string]float64 {
	out := map[string]float64{}
	nn := f.sum["_n"]
	if n > 0 && nn == 0 {
		nn = float64(n)
	}
	if nn <= 0 {
		return out
	}
	for k, v := range f.sum {
		if k == "_n" {
			continue
		}
		out[k] = v / nn
	}
	return out
}

func featDiffSummary(win, loss map[string]float64) string {
	if len(win) == 0 || len(loss) == 0 {
		return ""
	}
	keys := []string{"momentum", "range_pos", "spread", "session_h", "surprise", "ret", "news_near"}
	parts := []string{}
	for _, k := range keys {
		dw := win[k] - loss[k]
		if absF(dw) < 0.05 {
			continue
		}
		dir := "สูงกว่า"
		if dw < 0 {
			dir = "ต่ำกว่า"
		}
		parts = append(parts, fmt.Sprintf("%s %s (Δ%.2f)", k, dir, dw))
	}
	if len(parts) > 3 {
		parts = parts[:3]
	}
	return strings.Join(parts, ", ")
}

func asF(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	default:
		return 0
	}
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
