package engine

import (
	"fmt"
	"math"
	"strings"
	"time"

	"joker/brain/internal/arb"
	"joker/brain/internal/corr"
	"joker/brain/internal/ml"
	"joker/brain/internal/news"
	"joker/brain/internal/session"
	"joker/brain/internal/shadowlab"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

func (e *Engine) decide(
	cfg Config,
	market store.MarketSnapshot,
	returns map[string][]float64,
	matrix map[string]map[string]float64,
	tri []arb.TriangleResult,
	bo news.Blackout,
	symIndex map[string]string,
) (store.Signal, store.Decision) {
	settings := e.GetSettings()
	explain := []string{}
	newsStr := ""
	if bo.Active {
		newsStr = bo.Event.Title
		explain = append(explain, bo.Explain)
	}

	sess := session.Allowed(session.Filter{
		Asia: settings.SessionAsia, London: settings.SessionLondon, NY: settings.SessionNY,
	}, time.Now())
	if !sess.Allowed {
		explain = append(explain, sess.Explain)
		sig := skipSignal("session", "", 0.5, strings.Join(explain, "; "), newsStr, 0, 0, 0)
		sig.Explain = explain
		return sig, toDecision(sig, "skip", explain)
	}
	explain = append(explain, sess.Explain)

	riskScale := 1.0
	newsBlocks := false
	if bo.Active {
		if settings.NewsMode == "reduce" {
			riskScale = settings.NewsLotScale
			if riskScale <= 0 || riskScale > 1 {
				riskScale = 0.35
			}
			explain = append(explain, fmt.Sprintf("news_reduce_lot scale=%.2f", riskScale))
		} else {
			newsBlocks = true
		}
	}
	utcHour := float64(time.Now().UTC().Hour()) / 24.0
	paper := settings.PaperMode

	if blocked, why := e.brainEntryBlocked(settings, market); blocked {
		explain = append(explain, why)
		sig := skipSignal("risk_halt", "", 0.5, strings.Join(explain, "; "), newsStr, 0, 0, 0)
		sig.Explain = explain
		return sig, toDecision(sig, "skip", explain)
	}

	reg := DetectRegime(returns, settings.RegimeLookback, settings.RegimeTrendT, settings.RegimeMRACF, settings.RegimeHighVol)
	if settings.EnableRegimeGate {
		explain = append(explain, "regime="+reg.Label)
	}

	tryShadow := func() (store.Signal, store.Decision, bool) {
		if !settings.EnableShadowLab || newsBlocks {
			return store.Signal{}, store.Decision{}, false
		}
		if okB, why := e.strategyBudgetOK(settings, "shadow"); !okB {
			explain = append(explain, why)
			return store.Signal{}, store.Decision{}, false
		}
		if !paper {
			if okWF, why := e.walkForwardGateOK(settings, ml.FamilyIndicator); !okWF {
				explain = append(explain, why)
				return store.Signal{}, store.Decision{}, false
			}
		}
		return e.tryShadowPromoted(cfg, settings, market, returns, newsStr, riskScale, utcHour, paper)
	}

	// Priority: news → triangle → (promoted lab first) → pairs → breakout → lab fallback
	if settings.EnableNewsFade {
		if okB, _ := e.strategyBudgetOK(settings, "news_fade"); okB {
			if settings.EnableRegimeGate {
				if okR, whyR := regimeAllowsStrategy(reg.Label, "news_fade"); !okR {
					explain = append(explain, whyR)
				} else if !paper {
					if okWF, why := e.walkForwardGateOK(settings, ml.FamilyDirectional); !okWF {
						explain = append(explain, why)
					} else if sig, dec, ok := e.tryNewsFade(cfg, settings, market, returns, symIndex, newsStr, riskScale, utcHour, paper); ok {
						return sig, dec
					}
				} else if sig, dec, ok := e.tryNewsFade(cfg, settings, market, returns, symIndex, newsStr, riskScale, utcHour, paper); ok {
					return sig, dec
				}
			} else if sig, dec, ok := e.tryNewsFade(cfg, settings, market, returns, symIndex, newsStr, riskScale, utcHour, paper); ok {
				return sig, dec
			}
		}
	}
	if settings.EnableTriangle && !newsBlocks {
		if okB, _ := e.strategyBudgetOK(settings, "triangular_arb"); okB {
			allow := true
			if settings.EnableRegimeGate {
				if okR, whyR := regimeAllowsStrategy(reg.Label, "triangular_arb"); !okR {
					explain = append(explain, whyR)
					allow = false
				}
			}
			if allow && !paper {
				if okWF, why := e.walkForwardGateOK(settings, ml.FamilyMRArb); !okWF {
					explain = append(explain, why)
					allow = false
				}
			}
			if allow {
				if sig, dec, ok := e.tryTriangle(cfg, settings, market, tri, bo, symIndex, newsStr, riskScale, paper); ok {
					return sig, dec
				}
			}
		}
	}
	if settings.ShadowPriorityFirst {
		if sig, dec, ok := tryShadow(); ok {
			return sig, dec
		}
	}
	if settings.EnableStatArb {
		if okB, why := e.strategyBudgetOK(settings, "stat_arb"); !okB {
			explain = append(explain, why)
		} else {
			allow := true
			if settings.EnableRegimeGate {
				if okR, whyR := regimeAllowsStrategy(reg.Label, "stat_arb"); !okR {
					explain = append(explain, whyR)
					allow = false
				}
			}
			if allow && !paper {
				if okWF, why := e.walkForwardGateOK(settings, ml.FamilyMRArb); !okWF {
					explain = append(explain, why)
					allow = false
				}
			}
			if allow {
				rs := riskScale
				if settings.StatArbRiskScale > 0 && settings.StatArbRiskScale < 1 {
					rs *= settings.StatArbRiskScale
				}
				if sig, dec, ok := e.tryStatArb(cfg, settings, market, returns, matrix, bo, symIndex, newsStr, newsBlocks, rs, utcHour, paper); ok {
					return sig, dec
				}
			}
		}
	}
	if settings.EnableBreakout && !newsBlocks {
		if okB, _ := e.strategyBudgetOK(settings, "session_breakout"); okB {
			allow := true
			if settings.EnableRegimeGate {
				if okR, whyR := regimeAllowsStrategy(reg.Label, "session_breakout"); !okR {
					explain = append(explain, whyR)
					allow = false
				}
			}
			if allow && !paper {
				if okWF, why := e.walkForwardGateOK(settings, ml.FamilyDirectional); !okWF {
					explain = append(explain, why)
					allow = false
				}
			}
			if allow {
				if sig, dec, ok := e.tryBreakout(cfg, settings, market, returns, symIndex, newsStr, riskScale, utcHour, paper); ok {
					return sig, dec
				}
			}
		}
	}
	if !settings.ShadowPriorityFirst {
		if sig, dec, ok := tryShadow(); ok {
			return sig, dec
		}
	}

	explain = append(explain, "no_setup_across_families")
	if bo.Active {
		explain = append(explain, bo.Explain)
	}
	sig := skipSignal("idle", "", 0.5, strings.Join(explain, "; "), newsStr, 0, 0, 0)
	sig.Explain = explain
	return sig, toDecision(sig, "skip", explain)
}

func (e *Engine) tryNewsFade(
	cfg Config, st Settings, market store.MarketSnapshot, returns map[string][]float64,
	symIndex map[string]string, newsStr string, riskScale, utcHour float64, paper bool,
) (store.Signal, store.Decision, bool) {
	ok, surprise, ev, why := newsFadeSetup(e.cal, time.Now(), st.NewsFadeAfterMin, st.NewsFadeWithinMin)
	if !ok || math.Abs(surprise) < 0.05 {
		return store.Signal{}, store.Decision{}, false
	}
	bases := currencyToSymbols(ev.Currency)
	for _, base := range bases {
		broker := symbols.Resolve(symIndex, base)
		if broker == "" || broker == base {
			// resolve may return base if missing — still try market
			found := false
			for _, s := range market.Symbols {
				if symbols.Base(s.Symbol) == base {
					broker = s.Symbol
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		rets := returns[base]
		mid := midOf(market, base)
		ret := lastRetN(rets, 2)
		// fade: surprise up on USD-positive news → sell USD pairs (depends on quote)
		side := "sell"
		if surprise < 0 {
			side = "buy"
		}
		// For XXXUSD, positive USD surprise → sell pair (USD up). For USDXXX inverted.
		if strings.HasPrefix(base, "USD") {
			if surprise > 0 {
				side = "buy" // USD strong → buy USDXXX
			} else {
				side = "sell"
			}
		} else if strings.HasSuffix(base, "USD") {
			if surprise > 0 {
				side = "sell" // USD strong → sell XXXUSD
			} else {
				side = "buy"
			}
		}
		legs := broker + ":" + side
		feat := ml.Features{
			Ret: ret, Surprise: surprise, NewsNear: 1,
			Spread: avgSpread(market) / 50, HoldCost: holdCost01(market, legs),
			SessionH: utcHour, Momentum: math.Min(1, math.Abs(ret)*400),
		}
		pred := e.model.PredictFor(ml.FamilyDirectional, feat)
		explain := []string{why, pred.Explain[0]}
		conf := math.Max(pred.Confidence, math.Min(0.9, 0.45+math.Abs(surprise)*0.25))
		if !cfg.AllowTrade || conf < st.ConfNewsFade {
			continue
		}
		if st.EnableCarryFilter {
			if bad, w := swapHostile(market, broker, side, st.CarryMaxSwap); bad {
				explain = append(explain, w)
				continue
			}
		}
		if okCost, whyCost := entryCostOK(market, legs, 0, st.MaxEntrySpreadPts, st.EntryCostBufferBps); !okCost {
			explain = append(explain, whyCost)
			continue
		}
		key := basketKey("news_fade", legs, broker)
		if blocked, w := e.entryBlocked(key, cfg.EntryCooldownSec); blocked {
			explain = append(explain, w)
			continue
		}
		_ = mid
		sig := store.Signal{
			Action: side, Symbol: broker, Legs: legs, Strategy: "news_fade",
			Confidence: safeF(conf), Reasons: strings.Join(explain, "; "), News: ev.Title,
			SLPoints: st.NewsFadeSLPoints, TPPoints: st.NewsFadeTPPoints,
			RiskScale: riskScale, Explain: explain,
			MLFamily: ml.FamilyDirectional, MLFeatures: ml.ToMap(feat),
		}
		if newsStr == "" {
			sig.News = ev.Title
		}
		sig = applyPaper(sig, paper)
		return sig, toDecision(sig, sig.Action, explain), true
	}
	return store.Signal{}, store.Decision{}, false
}

func (e *Engine) tryTriangle(
	cfg Config, st Settings, market store.MarketSnapshot, tri []arb.TriangleResult,
	bo news.Blackout, symIndex map[string]string, newsStr string, riskScale float64, paper bool,
) (store.Signal, store.Decision, bool) {
	for _, t := range tri {
		if t.Direction == "none" {
			continue
		}
		feat := ml.Features{
			ArbBps: math.Abs(t.EdgeBps), NewsNear: boolToF(bo.Active),
			Spread: avgSpread(market) / 50.0,
		}
		pred := e.model.PredictFor(ml.FamilyMRArb, feat)
		explain := []string{t.Explain}
		explain = append(explain, pred.Explain...)
		conf := math.Min(0.95, 0.50+math.Abs(t.EdgeBps)/40.0)
		if pred.Confidence > conf {
			conf = pred.Confidence
		}
		a := symbols.Resolve(symIndex, t.LegA)
		b := symbols.Resolve(symIndex, t.LegB)
		cSym := symbols.Resolve(symIndex, t.LegC)
		var legs string
		if t.Direction == "buy_cross" {
			legs = fmt.Sprintf("%s:buy,%s:sell,%s:sell", cSym, a, b)
			explain = append(explain, "basket triangle: buy cross + sell both legs")
		} else {
			legs = fmt.Sprintf("%s:sell,%s:buy,%s:buy", cSym, a, b)
			explain = append(explain, "basket triangle: sell cross + buy both legs")
		}
		if !cfg.AllowTrade || conf < st.ConfTriangle {
			continue
		}
		if st.EnableCarryFilter {
			if bad, w := legsSwapHostile(market, legs, st.CarryMaxSwap); bad {
				explain = append(explain, w)
				continue
			}
		}
		if okCost, whyCost := entryCostOK(market, legs, math.Abs(t.EdgeBps), st.MaxEntrySpreadPts, st.EntryCostBufferBps); !okCost {
			explain = append(explain, whyCost)
			continue
		} else if whyCost != "" {
			explain = append(explain, whyCost)
		}
		key := basketKey("triangular_arb", legs, cSym)
		if blocked, why := e.entryBlocked(key, cfg.EntryCooldownSec); blocked {
			explain = append(explain, why)
			continue
		}
		sig := store.Signal{
			Action: "basket", Symbol: cSym, Legs: legs,
			Symbols: a + "," + b + "," + cSym,
			Strategy: "triangular_arb", Confidence: safeF(conf),
			Reasons: strings.Join(explain, "; "), ArbBps: safeF(t.EdgeBps), News: newsStr,
			SLPoints: 500, TPPoints: 0, RiskScale: riskScale, Explain: explain,
			MLFamily: ml.FamilyMRArb, MLFeatures: ml.ToMap(feat),
		}
		sig = applyPaper(sig, paper)
		return sig, toDecision(sig, sig.Action, explain), true
	}
	return store.Signal{}, store.Decision{}, false
}

func (e *Engine) tryStatArb(
	cfg Config, st Settings, market store.MarketSnapshot,
	returns map[string][]float64, matrix map[string]map[string]float64,
	bo news.Blackout, symIndex map[string]string, newsStr string, newsBlocks bool,
	riskScale, utcHour float64, paper bool,
) (store.Signal, store.Decision, bool) {
	for _, p := range e.StatPairs() {
		a, b := p[0], p[1]
		if !e.pairsLabAllowed(a, b, st) {
			continue
		}
		pkey := pairKey(a, b)
		if !paper && st.PairsLiveRequireEV {
			if okEV, _, _ := e.pairsLiveEVOK(pkey, st); !okEV {
				continue
			}
		}
		ra, okA := returns[a]
		rb, okB := returns[b]
		if !okA || !okB {
			continue
		}
		minN := cfg.CorrLookback / 2
		if minN < 15 {
			minN = 15
		}
		if len(ra) < minN || len(rb) < minN {
			continue
		}
		c := 0.0
		if row, ok := matrix[a]; ok {
			c = row[b]
		}
		z := corr.SpreadZScore(ra, rb, cfg.CorrLookback)
		corrBreak := 0.0
		if c < cfg.CorrBaseline-cfg.CorrBreakDelta {
			corrBreak = 1
		}
		if math.Abs(z) < cfg.ZEnter && corrBreak == 0 {
			continue
		}
		brokerA := symbols.Resolve(symIndex, a)
		brokerB := symbols.Resolve(symIndex, b)
		c, z = safeF(c), safeF(z)

		legs := ""
		explainP := []string{
			fmt.Sprintf("pair %s/%s corr=%.3f z=%.2f", a, b, c, z),
		}
		if z >= cfg.ZEnter {
			legs = fmt.Sprintf("%s:sell,%s:buy", brokerA, brokerB)
			explainP = append(explainP, "pairs mean-reversion: sell "+brokerA+" + buy "+brokerB)
		} else if z <= -cfg.ZEnter {
			legs = fmt.Sprintf("%s:buy,%s:sell", brokerA, brokerB)
			explainP = append(explainP, "pairs mean-reversion: buy "+brokerA+" + sell "+brokerB)
		}

		mom := momentumAgainstMeanRevert(ra, z, 3)
		feat := ml.Features{
			ZScore: z, CorrBreak: corrBreak, NewsNear: boolToF(bo.Active),
			Ret: lastRet(ra), Spread: avgSpread(market) / 50.0,
			Momentum: mom, HoldCost: holdCost01(market, legs), SessionH: utcHour,
		}
		pred := e.model.PredictFor(ml.FamilyMRArb, feat)
		explainP = append(explainP, pred.Explain...)

		if legs == "" && corrBreak == 1 && pred.Label != "flat" {
			if pred.Label == "long" {
				legs = fmt.Sprintf("%s:buy,%s:sell", brokerA, brokerB)
			} else {
				legs = fmt.Sprintf("%s:sell,%s:buy", brokerA, brokerB)
			}
			explainP = append(explainP, "pairs corr-break via ML label="+pred.Label)
			feat.HoldCost = holdCost01(market, legs)
		}
		if legs == "" {
			continue
		}

		if st.EnableMomentumGate && mom >= st.MomentumMax {
			explainP = append(explainP, fmt.Sprintf("momentum_gate: against=%.2f >= %.2f", mom, st.MomentumMax))
			continue
		}
		if newsBlocks {
			sig := skipSignal("stat_arb", brokerA, pred.Confidence, strings.Join(explainP, "; "), newsStr, 0, c, z)
			sig.Symbols = brokerA + "," + brokerB
			sig.Legs = legs
			sig.Explain = explainP
			return sig, toDecision(sig, "skip", explainP), true
		}
		conf := safeF(pred.Confidence)
		if math.Abs(z) >= cfg.ZEnter {
			conf = math.Max(conf, math.Min(0.9, 0.5+math.Abs(z)/6.0))
		}
		if !cfg.AllowTrade || conf < st.ConfStatArb {
			continue
		}
		if st.EnableCarryFilter {
			if bad, w := legsSwapHostile(market, legs, st.CarryMaxSwap); bad {
				explainP = append(explainP, w)
				continue
			}
		}
		if okCost, whyCost := entryCostOK(market, legs, 0, st.MaxEntrySpreadPts, st.EntryCostBufferBps); !okCost {
			explainP = append(explainP, whyCost)
			continue
		} else if whyCost != "" {
			explainP = append(explainP, whyCost)
		}
		key := basketKey("stat_arb", legs, brokerA)
		if blocked, why := e.entryBlocked(key, cfg.EntryCooldownSec); blocked {
			explainP = append(explainP, why)
			continue
		}
		sig := store.Signal{
			Action: "basket", Symbol: brokerA, Legs: legs,
			Symbols: brokerA + "," + brokerB,
			Strategy: "stat_arb", Confidence: conf,
			Reasons: strings.Join(explainP, "; "), Corr: c, ZScore: z, News: newsStr,
			SLPoints: 400, TPPoints: 0, RiskScale: riskScale, Explain: explainP,
			MLFamily: ml.FamilyMRArb, MLFeatures: ml.ToMap(feat),
		}
		sig = applyPaper(sig, paper)
		return sig, toDecision(sig, sig.Action, explainP), true
	}
	return store.Signal{}, store.Decision{}, false
}

func (e *Engine) tryBreakout(
	cfg Config, st Settings, market store.MarketSnapshot, returns map[string][]float64,
	symIndex map[string]string, newsStr string, riskScale, utcHour float64, paper bool,
) (store.Signal, store.Decision, bool) {
	// London open window UTC 7–10 preferred
	hour := time.Now().UTC().Hour()
	if hour < 7 || hour > 16 {
		return store.Signal{}, store.Decision{}, false
	}
	for _, base := range breakoutSymbols() {
		rets, ok := returns[base]
		if !ok || len(rets) < 20 {
			continue
		}
		broker := symbols.Resolve(symIndex, base)
		found := false
		for _, s := range market.Symbols {
			if symbols.Base(s.Symbol) == base {
				broker = s.Symbol
				found = true
				break
			}
		}
		if !found && broker == base {
			continue
		}
		mid := midOf(market, base)
		if mid <= 0 {
			continue
		}
		impulse := lastRetN(rets, 3)
		atr := atrProxy(rets, mid, 20)
		if atr <= 0 {
			continue
		}
		// range_pos ≈ impulse / (atr/mid) normalized
		rangePos := impulse / (atr/mid + 1e-9)
		rangePos = math.Max(-2, math.Min(2, rangePos))
		thresh := st.BreakoutATRMult
		if math.Abs(rangePos) < thresh {
			continue
		}
		side := "buy"
		if rangePos < 0 {
			side = "sell"
		}
		legs := broker + ":" + side
		feat := ml.Features{
			Ret: impulse, RangePos: rangePos, Momentum: math.Min(1, math.Abs(rangePos)/3),
			Spread: avgSpread(market) / 50, HoldCost: holdCost01(market, legs),
			SessionH: utcHour,
		}
		pred := e.model.PredictFor(ml.FamilyDirectional, feat)
		// direction must agree
		if side == "buy" && pred.Label == "short" {
			continue
		}
		if side == "sell" && pred.Label == "long" {
			continue
		}
		conf := math.Max(pred.Confidence, math.Min(0.92, 0.48+math.Abs(rangePos)*0.12))
		explain := []string{
			fmt.Sprintf("session_breakout %s range_pos=%.2f atr_proxy≈%.5f", base, rangePos, atr),
			pred.Explain[0],
		}
		if !cfg.AllowTrade || conf < st.ConfBreakout {
			continue
		}
		if st.EnableCarryFilter {
			if bad, w := swapHostile(market, broker, side, st.CarryMaxSwap); bad {
				explain = append(explain, w)
				continue
			}
		}
		if okCost, whyCost := entryCostOK(market, legs, 0, st.MaxEntrySpreadPts, st.EntryCostBufferBps); !okCost {
			explain = append(explain, whyCost)
			continue
		}
		key := basketKey("session_breakout", legs, broker)
		if blocked, w := e.entryBlocked(key, cfg.EntryCooldownSec); blocked {
			explain = append(explain, w)
			continue
		}
		sig := store.Signal{
			Action: side, Symbol: broker, Legs: legs, Strategy: "session_breakout",
			Confidence: safeF(conf), Reasons: strings.Join(explain, "; "), News: newsStr,
			SLPoints: st.BreakoutSLPoints, TPPoints: st.BreakoutTPPoints,
			RiskScale: riskScale, Explain: explain,
			MLFamily: ml.FamilyDirectional, MLFeatures: ml.ToMap(feat),
		}
		sig = applyPaper(sig, paper)
		return sig, toDecision(sig, sig.Action, explain), true
	}
	return store.Signal{}, store.Decision{}, false
}

func (e *Engine) tryShadowPromoted(
	cfg Config, st Settings, market store.MarketSnapshot, returns map[string][]float64,
	newsStr string, riskScale, utcHour float64, paper bool,
) (store.Signal, store.Decision, bool) {
	if e.database == nil {
		return store.Signal{}, store.Decision{}, false
	}
	live := e.rankedLiveIndicators(st.ShadowMaxLive)
	if len(live) == 0 {
		return store.Signal{}, store.Decision{}, false
	}
	liveRank := map[string]int{}
	for i, id := range live {
		liveRank[id] = i
	}
	confMin := st.ConfIndicator
	if confMin <= 0 {
		confMin = st.MinMLConfidence
	}
	cool := st.ShadowEntryCooldown
	if cool <= 0 {
		cool = cfg.EntryCooldownSec
	}
	rs := riskScale
	if st.ShadowRiskScale > 0 {
		rs = riskScale * st.ShadowRiskScale
	}
	spreadNorm := avgSpread(market) / 50.0

	type cand struct {
		sig  store.Signal
		dec  store.Decision
		rank int
		conf float64
		pair float64 // symbol expect score
	}
	var best *cand

	for _, s := range market.Symbols {
		base := symbols.Base(s.Symbol)
		rets := returns[base]
		if len(rets) < 30 {
			continue
		}
		mid := (s.Bid + s.Ask) / 2
		if mid <= 0 {
			continue
		}
		series := shadowlab.SeriesFromReturns(rets, mid)
		events := shadowlab.DetectSignals(series, s.Symbol, spreadNorm, utcHour, 0)
		for _, ev := range events {
			rank, ok := liveRank[ev.Indicator]
			if !ok {
				continue
			}
			symScore, symOK := e.shadowSymbolAllowed(ev.Indicator, s.Symbol, st)
			// always enforce pair gate for live entries (filter flag only relaxes allow-all)
			if !symOK {
				continue
			}
			bias := strings.ToLower(ev.Side)
			fam := shadowlab.MLFamily(ev.Indicator)
			pred := e.model.PredictFor(fam, ev.Feat)
			side := ""
			switch pred.Label {
			case "long":
				side = "buy"
			case "short":
				side = "sell"
			default:
				continue
			}
			// optional: force ML to match tech bias (default off — dual-side teaches real winner)
			if st.ShadowRequireBiasAlign && bias != "" && side != bias {
				continue
			}
			conf := pred.Confidence
			if conf < confMin {
				continue
			}
			legs := s.Symbol + ":" + side
			key := basketKey("shadow_"+ev.Indicator, legs, s.Symbol)
			if blocked, _ := e.entryBlocked(key, cool); blocked {
				continue
			}
			slPts, tpPts, exitNote := e.shadowLiveSLTP(ev.Indicator, s, st)
			biasNote := "ml picks " + side
			if bias != "" && side != bias {
				biasNote = fmt.Sprintf("tech=%s but ML→%s (dual-side learn)", bias, side)
			} else if bias != "" {
				biasNote = "ML agrees tech " + bias
			}
			explain := []string{
				"promoted " + ev.Indicator + " [" + shadowlab.StyleOf(ev.Indicator) + "/" + fam + "]: " + ev.Reason,
				pred.Explain[0],
				biasNote,
				fmt.Sprintf("rank#%d · pairScore=%.1f · risk×%.2f · %s", rank+1, symScore, st.ShadowRiskScale, exitNote),
			}
			sig := store.Signal{
				Action: side, Symbol: s.Symbol, Legs: legs,
				Strategy: "shadow_" + ev.Indicator, Confidence: safeF(conf),
				Reasons: strings.Join(explain, "; "), News: newsStr,
				SLPoints: slPts, TPPoints: tpPts,
				RiskScale: rs, Explain: explain,
				MLFamily: fam, MLFeatures: ml.ToMap(ev.Feat),
			}
			sig = applyPaper(sig, paper)
			c := cand{sig: sig, dec: toDecision(sig, sig.Action, explain), rank: rank, conf: conf, pair: symScore}
			if best == nil || c.rank < best.rank ||
				(c.rank == best.rank && c.pair > best.pair) ||
				(c.rank == best.rank && c.pair == best.pair && c.conf > best.conf) {
				cp := c
				best = &cp
			}
		}
	}
	if best == nil {
		return store.Signal{}, store.Decision{}, false
	}
	return best.sig, best.dec, true
}

// shadowLiveSLTP maps frozen lab TP/SL (bps) → broker points for the EA.
func (e *Engine) shadowLiveSLTP(indicator string, tick store.SymbolTick, st Settings) (slPts, tpPts int, note string) {
	slPts, tpPts = st.BreakoutSLPoints, st.BreakoutTPPoints
	note = "fallback breakout SL/TP points"
	if e.database == nil {
		return slPts, tpPts, note
	}
	ex := e.database.GetShadowLiveExit(indicator)
	if !ex.OK {
		best, _ := e.database.BestShadowExit(indicator, 8)
		if best.OK {
			ex = best
		}
	}
	if !ex.OK {
		return slPts, tpPts, note
	}
	mid := (tick.Bid + tick.Ask) / 2
	if mid <= 0 {
		mid = tick.Bid
	}
	sl := bpsToPoints(mid, tick.Point, ex.SLBps)
	tp := bpsToPoints(mid, tick.Point, ex.TPBps)
	if sl < 50 {
		sl = 50
	}
	if tp < 50 {
		tp = 50
	}
	return sl, tp, fmt.Sprintf("lab profile=%s tp=%.1fbps→%dpts sl=%.1fbps→%dpts",
		ex.Profile, ex.TPBps, tp, ex.SLBps, sl)
}

func bpsToPoints(mid, point, bps float64) int {
	if bps <= 0 {
		return 0
	}
	if point <= 0 || mid <= 0 {
		// rough: 1 bps ≈ 10 points on 5-digit FX
		return int(bps*10 + 0.5)
	}
	dist := mid * bps / 10000.0
	return int(dist/point + 0.5)
}
