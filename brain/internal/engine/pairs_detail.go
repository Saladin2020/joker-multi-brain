package engine

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/session"
)

// PairsLabDetail returns pairs-trading analysis (legs / z / corr) — not Indicator Lab style.
func (e *Engine) PairsLabDetail(key string) (map[string]any, error) {
	key = normalizePairKey(key)
	if key == "" {
		return nil, fmt.Errorf("bad pair key")
	}
	if e.database == nil {
		return nil, errDBNotReady
	}
	_ = e.database.EnsurePairsLabStatus(key, pairslab.StatusLab)
	rows, err := e.database.ListPairsLabTradesByKey(key, 500)
	if err != nil {
		return nil, err
	}
	status := e.database.GetPairsLabStatus(key)
	st := e.GetSettings()
	pcfg := e.pairsPaperCfg(st)

	parts := strings.Split(key, "|")
	a, b := "", ""
	if len(parts) == 2 {
		a, b = parts[0], parts[1]
	}
	label := a + " / " + b
	if a == "" {
		label = key
	}

	// legs language: short_spread = sell A + buy B ; long_spread = buy A + sell B
	legSellBuy := fmt.Sprintf("sell %s / buy %s", a, b)
	legBuySell := fmt.Sprintf("buy %s / sell %s", a, b)

	type sideAgg struct {
		n, wins int
		sum     float64
	}
	sb, bs := sideAgg{}, sideAgg{} // sell/buy vs buy/sell
	bySession := bucketAgg{}
	byExitWhy := bucketAgg{}
	sum, wins := 0.0, 0
	holdSum := 0.0
	for _, t := range rows {
		sum += t.ProfitBps
		holdSum += t.HoldMin
		if t.ProfitBps > 0 {
			wins++
		}
		leg := pairsLegLabel(a, b, t.Side)
		if isSellBuy(t.Side) {
			sb.n++
			sb.sum += t.ProfitBps
			if t.ProfitBps > 0 {
				sb.wins++
			}
		} else {
			bs.n++
			bs.sum += t.ProfitBps
			if t.ProfitBps > 0 {
				bs.wins++
			}
		}
		_ = leg
		bySession.add(sessionFromPairsTrade(t), t.ProfitBps)
		why := t.ExitReason
		if why == "" {
			why = "unknown"
		}
		byExitWhy.add(why, t.ProfitBps)
	}
	closed := len(rows)
	hit, exp := 0.0, 0.0
	avgHold := 0.0
	if closed > 0 {
		hit = float64(wins) / float64(closed)
		exp = sum / float64(closed)
		avgHold = holdSum / float64(closed)
	}
	sbExp, bsExp := 0.0, 0.0
	sbHit, bsHit := 0.0, 0.0
	if sb.n > 0 {
		sbExp = sb.sum / float64(sb.n)
		sbHit = float64(sb.wins) / float64(sb.n)
	}
	if bs.n > 0 {
		bsExp = bs.sum / float64(bs.n)
		bsHit = float64(bs.wins) / float64(bs.n)
	}

	byProfit := append([]db.PairsLabTradeRow{}, rows...)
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
		bestTrades = append(bestTrades, pairsTradeInsight(byProfit[i], a, b))
	}
	worstTrades := make([]map[string]any, 0, worstN)
	for i := len(byProfit) - 1; i >= worstStart; i-- {
		worstTrades = append(worstTrades, pairsTradeInsight(byProfit[i], a, b))
	}

	openN := 0
	liveZ, liveCorr := 0.0, 0.0
	if e.pairsPaper != nil {
		openN = e.pairsPaper.OpenKeys()[key]
	}
	returns := e.mem.GetReturns()
	lb := st.CorrLookback
	if lb < 20 {
		lb = 40
	}
	if a != "" && b != "" {
		if ra, okA := returns[a]; okA {
			if rb, okB := returns[b]; okB {
				liveZ = corr.SpreadZScore(ra, rb, lb)
				if len(ra) >= lb && len(rb) >= lb {
					liveCorr = corr.Pearson(ra[len(ra)-lb:], rb[len(rb)-lb:])
				}
			}
		}
	}

	var realRows []db.TradeRow
	realRows, _ = e.database.ListTrades(db.TradeFilter{Strategy: "stat_arb", Limit: 800})
	baskets := rebuildPairsBaskets(realRows, [][2]string{{a, b}})
	realN, realWins := 0, 0
	realSum := 0.0
	for _, bk := range baskets {
		if !strings.EqualFold(bk.Key, key) {
			continue
		}
		realN++
		realSum += bk.Profit
		if bk.Profit > 0 {
			realWins++
		}
	}
	realHit, realAvg := 0.0, 0.0
	if realN > 0 {
		realHit = float64(realWins) / float64(realN)
		realAvg = realSum / float64(realN)
	}

	// —— pairs-native verdicts ——
	verdicts := []string{}
	preferred := ""
	if sb.n >= 2 && bs.n >= 2 {
		diff := sbExp - bsExp
		if math.Abs(diff) < 0.15 {
			verdicts = append(verdicts, fmt.Sprintf("สองขาใกล้เคียงกัน — %s exp=%.1f (n=%d) ≈ %s exp=%.1f (n=%d)",
				legSellBuy, sbExp, sb.n, legBuySell, bsExp, bs.n))
			preferred = "balanced"
		} else if diff > 0 {
			tag := "ดีกว่า"
			if math.Abs(diff) < 0.8 {
				tag = "ดีกว่าเล็กน้อย"
			}
			verdicts = append(verdicts, fmt.Sprintf("%s %s %s (exp %.1f vs %.1f · hit %.0f%% vs %.0f%%)",
				legSellBuy, tag, legBuySell, sbExp, bsExp, sbHit*100, bsHit*100))
			preferred = "sell_buy"
		} else {
			tag := "ดีกว่า"
			if math.Abs(diff) < 0.8 {
				tag = "ดีกว่าเล็กน้อย"
			}
			verdicts = append(verdicts, fmt.Sprintf("%s %s %s (exp %.1f vs %.1f · hit %.0f%% vs %.0f%%)",
				legBuySell, tag, legSellBuy, bsExp, sbExp, bsHit*100, sbHit*100))
			preferred = "buy_sell"
		}
	} else if sb.n+bs.n > 0 {
		if sb.n >= bs.n && sb.n > 0 {
			verdicts = append(verdicts, fmt.Sprintf("ข้อมูลยังเอนไปทาง %s (n=%d exp=%.1f) — อีกขาน้อย",
				legSellBuy, sb.n, sbExp))
			preferred = "sell_buy"
		} else if bs.n > 0 {
			verdicts = append(verdicts, fmt.Sprintf("ข้อมูลยังเอนไปทาง %s (n=%d exp=%.1f) — อีกขาน้อย",
				legBuySell, bs.n, bsExp))
			preferred = "buy_sell"
		}
	} else {
		verdicts = append(verdicts, "ยังไม่มี paper ของคู่นี้ — รอ |z| พอเกณฑ์แล้วจะจำลองสองขา")
	}

	if liveZ >= pcfg.ZEnter {
		verdicts = append(verdicts, fmt.Sprintf("ตอนนี้ z=%+.2f → ทางเข้าที่สอดคล้อง: %s (z สูง = short spread)", liveZ, legSellBuy))
	} else if liveZ <= -pcfg.ZEnter {
		verdicts = append(verdicts, fmt.Sprintf("ตอนนี้ z=%+.2f → ทางเข้าที่สอดคล้อง: %s (z ต่ำ = long spread)", liveZ, legBuySell))
	} else {
		verdicts = append(verdicts, fmt.Sprintf("ตอนนี้ |z|=%.2f ยังไม่ถึงเกณฑ์ paper %.2f — ยังไม่เปิดตะกร้าใหม่", math.Abs(liveZ), pcfg.ZEnter))
	}

	if liveCorr >= 0.7 {
		verdicts = append(verdicts, fmt.Sprintf("corr=%.2f สูง — mean-revert คู่เดียวกันยังสมเหตุสมผล", liveCorr))
	} else if liveCorr <= -0.2 {
		verdicts = append(verdicts, fmt.Sprintf("corr=%.2f ติดลบ/หลวม — คู่นี้แยกทิศ ระวังใช้ mean-revert", liveCorr))
	} else {
		verdicts = append(verdicts, fmt.Sprintf("corr=%.2f ปานกลาง — ใช้ z เป็นหลัก", liveCorr))
	}

	if s := bySession.best(); s != "" && closed >= 6 {
		verdicts = append(verdicts, "เซสชันที่คู่นี้ทำได้ดี: "+s)
	}
	if realN > 0 {
		verdicts = append(verdicts, fmt.Sprintf("ไม้จริง matched N=%d · hit=%.0f%% · avg $%.2f", realN, realHit*100, realAvg))
	} else {
		verdicts = append(verdicts, "ยังไม่มีตะกร้าจริงที่จับคู่กับคู่นี้")
	}

	legsRows := []map[string]any{
		{"key": legSellBuy, "side": "sell_buy", "n": sb.n, "hit_rate": sbHit, "expect_bps": sbExp, "sum_bps": sb.sum,
			"when_th": "เมื่อ z สูง (short spread)"},
		{"key": legBuySell, "side": "buy_sell", "n": bs.n, "hit_rate": bsHit, "expect_bps": bsExp, "sum_bps": bs.sum,
			"when_th": "เมื่อ z ต่ำ (long spread)"},
	}

	promotable := closed >= pcfg.PromoteMinN && exp > st.PairsLabMinExpect &&
		(status == pairslab.StatusLab || status == pairslab.StatusCandidate)
	demoteSug := status == pairslab.StatusLive && closed >= pcfg.PromoteMinN && exp <= st.PairsLabMinExpect

	return map[string]any{
		"ok": true, "key": key, "a": a, "b": b, "label": label,
		"status": status, "style": "pairs",
		"preferred_leg": preferred,
		"leg_sell_buy":  legSellBuy,
		"leg_buy_sell":  legBuySell,
		"summary": map[string]any{
			"closed": closed, "wins": wins, "hit_rate": hit, "expect_bps": exp, "sum_bps": sum,
			"avg_hold_min": avgHold, "paper_open": openN,
			"live_z": liveZ, "live_corr": liveCorr,
			"z_enter_paper": pcfg.ZEnter, "z_enter_live": st.ZEnter,
			"real_n": realN, "real_hit": realHit, "real_avg": realAvg, "real_sum": realSum,
			"promote_min_n": pcfg.PromoteMinN,
			"sell_buy_n": sb.n, "sell_buy_exp": sbExp, "sell_buy_hit": sbHit,
			"buy_sell_n": bs.n, "buy_sell_exp": bsExp, "buy_sell_hit": bsHit,
		},
		"verdicts":         verdicts,
		"insights":         verdicts, // alias for older UI
		"best_trades":      bestTrades,
		"worst_trades":     worstTrades,
		"by_legs":          legsRows,
		"by_session":       bySession.rows(),
		"by_exit":          byExitWhy.rows(),
		"promotable":       promotable,
		"demote_suggested": demoteSug,
		"note_th":          "วิเคราะห์แบบ pairs: เปรียบ sell/buy กับ buy/sell · ไม่ใช่ Indicator Lab",
	}, nil
}

func isSellBuy(side string) bool {
	return strings.EqualFold(side, "short_spread") || strings.EqualFold(side, "short")
}

func pairsLegLabel(a, b, side string) string {
	if isSellBuy(side) {
		return fmt.Sprintf("sell %s / buy %s", a, b)
	}
	return fmt.Sprintf("buy %s / sell %s", a, b)
}

func pairsTradeInsight(t db.PairsLabTradeRow, a, b string) map[string]any {
	feat, _ := ml.UnmarshalFeatures(t.FeaturesJSON)
	legs := pairsLegLabel(a, b, t.Side)
	sideCode := "buy_sell"
	if isSellBuy(t.Side) {
		sideCode = "sell_buy"
	}
	cond := fmt.Sprintf("%s · z %+.2f → %+.2f · hold %.0fm · ปิด=%s",
		legs, t.EntryZ, t.ExitZ, t.HoldMin, t.ExitReason)
	if feat.CorrBreak != 0 {
		cond += " · corr-break"
	}
	return map[string]any{
		"id": t.ID, "symbol": a + "/" + b, "side": sideCode, "legs": legs,
		"profit_bps": t.ProfitBps, "exit_reason": t.ExitReason,
		"hold_min": t.HoldMin, "entry_ts": t.EntryTS, "exit_ts": t.ExitTS,
		"reason": t.Reason, "condition": cond,
		"entry_z": t.EntryZ, "exit_z": t.ExitZ,
		"features": ml.ToMap(feat),
	}
}

func sessionFromPairsTrade(t db.PairsLabTradeRow) string {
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
