package engine

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/ml"
	"joker/brain/internal/news"
	"joker/brain/internal/session"
	"joker/brain/internal/shadowlab"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

type forecastVote struct {
	Source   string  `json:"source"`
	LabelTH  string  `json:"label_th"`
	Side     string  `json:"side"`
	Weight   float64 `json:"weight"`
	Conf     float64 `json:"confidence"`
	Score    float64 `json:"score"`
	Status   string  `json:"status,omitempty"`
	Family   string  `json:"family,omitempty"`
	DetailTH string  `json:"detail_th"`
}

type forecastResult struct {
	Symbol      string
	Base        string
	Direction   string
	Confidence  float64
	ScoreLong   float64
	ScoreShort  float64
	VoteN       int
	Votes       []forecastVote
	SummaryTH   string
	Flags       []string
	Session     string
	NewsNear    bool
	NewsTitle   string
	Bars        int
	Bid, Ask    float64
	Spread      float64
	PairsOther  string
	PairsZ      float64
	PairsCorr   float64
	HasPairs    bool
}

// ForecastSnapshot builds a single-pair long/short outlook from Lab + ML + pairs context.
// Always includes board[] so pair cards can show signal colors.
func (e *Engine) ForecastSnapshot(want string) map[string]any {
	cfg := e.SnapshotConfig()
	st := e.GetSettings()
	market, _, _, _, matrix, _, _ := e.mem.Snapshot()
	if len(market.Symbols) == 0 {
		_ = store.ReadJSONFile(cfg.Paths.MarketFile(), &market)
	}
	returns := e.mem.GetReturns()
	if matrix == nil {
		matrix = corr.SanitizeMatrix(corr.Matrix(returns))
	}

	symList := make([]string, 0, len(market.Symbols))
	for _, s := range market.Symbols {
		if s.Symbol != "" {
			symList = append(symList, s.Symbol)
		}
	}
	sort.Strings(symList)

	board := make([]map[string]any, 0, len(market.Symbols))
	for _, s := range market.Symbols {
		if s.Symbol == "" {
			continue
		}
		r := e.computeForecast(s, returns, matrix, cfg, st, false)
		board = append(board, map[string]any{
			"symbol":     r.Symbol,
			"base":       r.Base,
			"direction":  r.Direction,
			"confidence": r.Confidence,
			"score_long": r.ScoreLong,
			"score_short": r.ScoreShort,
			"vote_n":     r.VoteN,
			"bars":       r.Bars,
		})
	}
	sort.SliceStable(board, func(i, j int) bool {
		si, _ := board[i]["symbol"].(string)
		sj, _ := board[j]["symbol"].(string)
		return si < sj
	})

	out := map[string]any{
		"ok": true, "ts": time.Now().Format(time.RFC3339),
		"symbols": symList,
		"board":   board,
		"note_th": "พยากรณ์จาก Lab + ML + pairs · ไม่ใช่คำสั่งเทรดอัตโนมัติ",
		"disclaimer_th": "ใช้ประกอบตัดสินใจ · ไม่ยิงออเดอร์จากหน้านี้",
	}

	want = strings.TrimSpace(want)
	if want == "" {
		out["direction"] = "flat"
		out["summary_th"] = "เลือกคู่เงินเพื่อดูทิศ long / short"
		return out
	}

	picked, ok := resolveMarketSymbol(market, want)
	if !ok {
		out["ok"] = false
		out["error"] = "ไม่พบคู่ใน market: " + want
		out["direction"] = "flat"
		out["summary_th"] = "ไม่พบคู่เงินนี้ใน snapshot ปัจจุบัน"
		return out
	}

	full := e.computeForecast(picked, returns, matrix, cfg, st, true)
	out["symbol"] = full.Symbol
	out["base"] = full.Base
	out["bid"] = full.Bid
	out["ask"] = full.Ask
	out["spread"] = full.Spread
	out["bars"] = full.Bars
	out["direction"] = full.Direction
	out["confidence"] = full.Confidence
	out["score_long"] = full.ScoreLong
	out["score_short"] = full.ScoreShort
	out["votes"] = full.Votes
	out["vote_n"] = full.VoteN
	out["flags"] = full.Flags
	out["session"] = full.Session
	out["news_near"] = full.NewsNear
	if full.NewsNear {
		out["news_title"] = full.NewsTitle
	}
	out["summary_th"] = full.SummaryTH
	if full.HasPairs {
		out["pairs_context"] = map[string]any{
			"other": full.PairsOther, "z": full.PairsZ, "corr": full.PairsCorr,
		}
	}
	return out
}

func (e *Engine) computeForecast(
	picked store.SymbolTick,
	returns map[string][]float64,
	matrix map[string]map[string]float64,
	cfg Config,
	st Settings,
	withVotes bool,
) forecastResult {
	base := symbols.Base(picked.Symbol)
	r := forecastResult{
		Symbol: picked.Symbol, Base: base,
		Direction: "flat",
		Bid: picked.Bid, Ask: picked.Ask, Spread: picked.Spread,
	}
	rets := returns[base]
	r.Bars = len(rets)
	if r.Bars < 80 {
		r.SummaryTH = fmt.Sprintf("ข้อมูลย้อนหลังไม่พอ (%d/80 bars) — รอ history", r.Bars)
		return r
	}

	mid := (picked.Bid + picked.Ask) / 2
	if mid <= 0 {
		mid = 1
	}
	spreadN := picked.Spread / 50.0
	if spreadN <= 0 {
		spreadN = 0.2
	}
	utcHour := float64(time.Now().UTC().Hour()) / 24.0

	curList := []string{}
	seenCur := map[string]bool{}
	for _, c := range symbols.Currencies(picked.Symbol) {
		if !seenCur[c] {
			seenCur[c] = true
			curList = append(curList, c)
		}
	}
	bo := news.CheckBlackout(e.cal, time.Now(), cfg.NewsWindowMin, curList)
	sess := session.Allowed(session.Filter{
		Asia: st.SessionAsia, London: st.SessionLondon, NY: st.SessionNY,
	}, time.Now())
	r.Session = sess.Name
	r.NewsNear = bo.Active
	if bo.Active {
		r.NewsTitle = bo.Event.Title
	}

	series := shadowlab.SeriesFromReturns(rets, mid)
	events := shadowlab.DetectSignals(series, picked.Symbol, spreadN, utcHour, boolToF(bo.Active))

	votes := make([]forecastVote, 0, 24)
	addVote := func(v forecastVote) {
		if v.Side != "long" && v.Side != "short" {
			v.Side = "flat"
			v.Score = 0
		} else {
			v.Score = v.Weight * math.Max(0.05, v.Conf)
		}
		votes = append(votes, v)
	}
	statusW := func(stName string) float64 {
		switch stName {
		case shadowlab.StatusLive:
			return 1.0
		case shadowlab.StatusCandidate:
			return 0.7
		default:
			return 0.4
		}
	}

	for _, ev := range events {
		stName := shadowlab.StatusLab
		if e.database != nil {
			stName = e.database.GetShadowStatus(ev.Indicator)
			if stName == "" {
				stName = shadowlab.StatusLab
			}
		}
		fam := shadowlab.MLFamily(ev.Indicator)
		pred := e.model.PredictFor(fam, ev.Feat)
		mlSide := "flat"
		switch pred.Label {
		case "long":
			mlSide = "long"
		case "short":
			mlSide = "short"
		}
		label := shadowlab.IndicatorLabelTH(ev.Indicator)
		if label == "" {
			label = ev.Indicator
		}
		w := statusW(stName)
		if stName == shadowlab.StatusLive {
			if score, okSym := e.shadowSymbolAllowed(ev.Indicator, picked.Symbol, st); okSym && score > 0 {
				w *= 1.0 + math.Min(0.35, score/40.0)
			}
		}
		detail := ev.Reason
		if mlSide == "flat" {
			detail += " · ML flat"
		} else if bias := strings.ToLower(ev.Side); bias != "" {
			tech := "long"
			if bias == "sell" {
				tech = "short"
			}
			if tech != mlSide {
				detail += fmt.Sprintf(" · tech=%s ML=%s", tech, mlSide)
			} else {
				detail += " · tech+ML ตรงกัน"
			}
		}
		addVote(forecastVote{
			Source: "indicator", LabelTH: label, Side: mlSide,
			Weight: w, Conf: pred.Confidence, Status: stName, Family: fam,
			DetailTH: detail,
		})
		if bias := strings.ToLower(ev.Side); bias == "buy" || bias == "sell" {
			techSide := "long"
			if bias == "sell" {
				techSide = "short"
			}
			addVote(forecastVote{
				Source: "tech_bias", LabelTH: label + " (tech)", Side: techSide,
				Weight: w * 0.35, Conf: 0.55, Status: stName,
				DetailTH: "ทิศจากอินดิเคเตอร์ดิบ",
			})
		}
	}

	impulse := lastRetN(rets, 3)
	atr := atrProxy(rets, mid, 20)
	rangePos := 0.0
	if atr > 0 && mid > 0 {
		rangePos = impulse / (atr/mid + 1e-9)
		rangePos = math.Max(-2, math.Min(2, rangePos))
	}
	dirFeat := ml.Features{
		Ret: impulse, RangePos: rangePos, Momentum: math.Min(1, math.Abs(rangePos)/3),
		Spread: spreadN, SessionH: utcHour, NewsNear: boolToF(bo.Active),
	}
	dirPred := e.model.PredictFor(ml.FamilyDirectional, dirFeat)
	dirSide := "flat"
	switch dirPred.Label {
	case "long":
		dirSide = "long"
	case "short":
		dirSide = "short"
	}
	addVote(forecastVote{
		Source: "momentum", LabelTH: "Momentum / breakout ML", Side: dirSide,
		Weight: 0.55, Conf: dirPred.Confidence, Family: ml.FamilyDirectional,
		DetailTH: fmt.Sprintf("range_pos=%.2f · impulse=%.5f", rangePos, impulse),
	})

	lb := cfg.CorrLookback
	if lb < 20 {
		lb = 40
	}
	type pairHit struct {
		other string
		z, c  float64
	}
	var bestPair *pairHit
	for other, ra := range returns {
		if other == base {
			continue
		}
		if len(ra) < lb/2 || len(rets) < lb/2 {
			continue
		}
		z := corr.SpreadZScore(rets, ra, lb)
		c := 0.0
		if row, ok := matrix[base]; ok {
			c = row[other]
		}
		if bestPair == nil || math.Abs(z) > math.Abs(bestPair.z) {
			bestPair = &pairHit{other: other, z: z, c: c}
		}
	}
	zGate := st.ZEnter
	if zGate <= 0 {
		zGate = cfg.ZEnter
	}
	if zGate <= 0 {
		zGate = 2
	}
	if bestPair != nil && math.Abs(bestPair.z) >= zGate*0.85 {
		pSide := "short"
		if bestPair.z < 0 {
			pSide = "long"
		}
		pairFeat := ml.Features{
			ZScore: bestPair.z, NewsNear: boolToF(bo.Active), Ret: lastRetN(rets, 1),
			Spread: spreadN, SessionH: utcHour,
		}
		if bestPair.c < cfg.CorrBaseline-cfg.CorrBreakDelta {
			pairFeat.CorrBreak = 1
		}
		pairPred := e.model.PredictFor(ml.FamilyMRArb, pairFeat)
		side := pSide
		if pairPred.Label == "long" {
			side = "long"
		} else if pairPred.Label == "short" {
			side = "short"
		}
		w := 0.5
		if e.database != nil {
			key := pairKey(base, bestPair.other)
			ps := e.database.GetPairsLabStatus(key)
			if ps == "live" {
				w = 0.85
			} else if ps == "candidate" {
				w = 0.65
			}
		}
		addVote(forecastVote{
			Source: "pairs", LabelTH: "Pairs " + base + "/" + bestPair.other, Side: side,
			Weight: w, Conf: math.Max(pairPred.Confidence, math.Min(0.9, math.Abs(bestPair.z)/4)),
			Family: ml.FamilyMRArb,
			DetailTH: fmt.Sprintf("z=%.2f corr=%.2f · mean-revert bias", bestPair.z, bestPair.c),
		})
		r.HasPairs = true
		r.PairsOther, r.PairsZ, r.PairsCorr = bestPair.other, bestPair.z, bestPair.c
	}

	var sumLong, sumShort float64
	for _, v := range votes {
		switch v.Side {
		case "long":
			sumLong += v.Score
		case "short":
			sumShort += v.Score
		}
	}
	r.ScoreLong, r.ScoreShort = sumLong, sumShort
	total := sumLong + sumShort
	direction := "flat"
	conf := 0.0
	margin := math.Abs(sumLong - sumShort)
	if total > 0 {
		if sumLong > sumShort && margin/total >= 0.12 {
			direction = "long"
			conf = sumLong / total
		} else if sumShort > sumLong && margin/total >= 0.12 {
			direction = "short"
			conf = sumShort / total
		} else {
			conf = 0.5 - margin/(2*total)
			if conf < 0 {
				conf = 0
			}
		}
	}

	flags := []string{}
	if bo.Active {
		flags = append(flags, "news_near")
		conf *= 0.75
	}
	if !sess.Allowed {
		flags = append(flags, "session_blocked")
		conf *= 0.85
	}
	r.Flags = flags
	r.Direction = direction
	r.Confidence = conf

	if withVotes {
		sort.SliceStable(votes, func(i, j int) bool {
			return votes[i].Score > votes[j].Score
		})
		if len(votes) > 16 {
			votes = votes[:16]
		}
		r.Votes = votes
	}
	r.VoteN = len(votes)

	switch direction {
	case "long":
		r.SummaryTH = fmt.Sprintf("%s · โน้ม LONG (มั่นใจ %.0f%%) จาก %d สัญญาณ", picked.Symbol, conf*100, len(votes))
	case "short":
		r.SummaryTH = fmt.Sprintf("%s · โน้ม SHORT (มั่นใจ %.0f%%) จาก %d สัญญาณ", picked.Symbol, conf*100, len(votes))
	default:
		if len(votes) == 0 {
			r.SummaryTH = fmt.Sprintf("%s · ยังไม่มีสัญญาณอินดิฯ ชัด — รอ setup", picked.Symbol)
		} else {
			r.SummaryTH = fmt.Sprintf("%s · ยังไม่ชัด (long %.1f vs short %.1f) — รอ margin", picked.Symbol, sumLong, sumShort)
		}
	}
	if bo.Active {
		r.SummaryTH += " · ใกล้ข่าว ลดน้ำหนัก"
	}
	return r
}

func resolveMarketSymbol(market store.MarketSnapshot, want string) (store.SymbolTick, bool) {
	wantU := strings.ToUpper(strings.TrimSpace(want))
	wantBase := strings.ToUpper(symbols.Base(want))
	var fallback store.SymbolTick
	foundFallback := false
	for _, s := range market.Symbols {
		su := strings.ToUpper(s.Symbol)
		if su == wantU {
			return s, true
		}
		if strings.ToUpper(symbols.Base(s.Symbol)) == wantBase {
			fallback = s
			foundFallback = true
		}
	}
	if foundFallback {
		return fallback, true
	}
	return store.SymbolTick{}, false
}
