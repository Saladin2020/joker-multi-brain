package engine

import (
	"fmt"
	"math"
	"sort"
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

type FeatureRow struct {
	Name   string  `json:"name"`
	Value  float64 `json:"value"`
	Weight float64 `json:"weight"`
	Contrib float64 `json:"contrib"`
}

type MLCandidate struct {
	ID            string       `json:"id"`
	Strategy      string       `json:"strategy"`
	Setup         string       `json:"setup"`
	Family        string       `json:"family,omitempty"`
	FamilyModel   string       `json:"family_model,omitempty"`
	FamilySamples int          `json:"family_samples"`
	Features      []FeatureRow `json:"features"`
	PLong         float64      `json:"p_long"`
	PFlat         float64      `json:"p_flat"`
	PShort        float64      `json:"p_short"`
	Confidence    float64      `json:"confidence"`
	ConfThreshold float64      `json:"conf_threshold"`
	ConfGap       float64      `json:"conf_gap"`
	ConfOK        bool         `json:"conf_ok"`
	ConfPending   bool         `json:"conf_pending,omitempty"` // no prediction yet — not a real 0.00 fail
	Label         string       `json:"label"`
	Intent        string       `json:"intent"` // enter|skip|watch|blocked
	WouldDo       string       `json:"would_do"`
	ReasonKey     string       `json:"reason_key,omitempty"`
	Reasons       []string     `json:"reasons"`
	PlainTH       string       `json:"plain_th"` // อธิบายภาษาคนทั่วไป
	ZScore        float64      `json:"zscore,omitempty"`
	ArbBps        float64      `json:"arb_bps,omitempty"`
	Corr          float64      `json:"corr,omitempty"`
}

type IntentCounts struct {
	Enter   int `json:"enter"`
	Skip    int `json:"skip"`
	Watch   int `json:"watch"`
	Blocked int `json:"blocked"`
}

type ReasonCount struct {
	Key     string `json:"key"`
	LabelTH string `json:"label_th"`
	Count   int    `json:"count"`
}

type FamilyStatus struct {
	ID      string  `json:"id"`
	LabelTH string  `json:"label_th"`
	Model   string  `json:"model"`
	Samples int     `json:"samples"`
	Bias    float64 `json:"bias"`
	Uses    []string `json:"uses"`
}

type MLDecisionView struct {
	OK           bool             `json:"ok"`
	TS           string           `json:"ts"`
	Model        string           `json:"model"`
	Samples      int              `json:"samples"`
	SamplesTotal int              `json:"samples_total,omitempty"`
	Threshold    float64          `json:"threshold"`
	Thresholds   map[string]float64 `json:"thresholds"`
	Session      string           `json:"session"`
	NewsNear     bool             `json:"news_near"`
	NewsTitle    string           `json:"news_title,omitempty"`
	AllowTrade   bool             `json:"allow_trade"`
	Candidates   []MLCandidate    `json:"candidates"`
	TopIntent    string           `json:"top_intent"`
	TopWouldDo   string           `json:"top_would_do"`
	SummaryTH    string           `json:"summary_th"` // สรุปภาพรวมภาษาคนทั่วไป
	IntentCounts IntentCounts     `json:"intent_counts"`
	BlockReasons []ReasonCount    `json:"block_reasons"`
	Families     []FamilyStatus   `json:"families"`
	LastSignal   store.Signal     `json:"last_signal"`
	Weights      map[string]float64 `json:"weights"`
	Bias         float64          `json:"bias"`
	Note         string           `json:"note,omitempty"`
}

// MLDecisionSnapshot builds a live explain view of what ML thinks right now.
func (e *Engine) MLDecisionSnapshot() MLDecisionView {
	cfg := e.SnapshotConfig()
	st := e.GetSettings()
	info := e.model.Info()
	view := MLDecisionView{
		OK: true, TS: time.Now().Format(time.RFC3339),
		Threshold: st.MinMLConfidence, AllowTrade: st.AllowTrade,
		Weights: map[string]float64{},
		Thresholds: map[string]float64{
			"stat_arb": st.ConfStatArb, "triangular_arb": st.ConfTriangle,
			"session_breakout": st.ConfBreakout, "news_fade": st.ConfNewsFade,
			"shadow_lab": st.ConfIndicator,
		},
		Families: familyStatuses(info),
	}
	if m, ok := info["model"].(string); ok {
		view.Model = m
	}
	if n, ok := info["samples"].(int); ok {
		view.Samples = n
	}
	if n, ok := info["samples_total"].(int); ok {
		view.SamplesTotal = n
	}
	if w, ok := info["weights"].(map[string]float64); ok {
		for k, v := range w {
			view.Weights[k] = v
		}
	}
	if b, ok := info["bias"].(float64); ok {
		view.Bias = b
	}
	utcHour := float64(time.Now().UTC().Hour()) / 24.0

	_, _, lastSig, _, _, _, _ := e.mem.Snapshot()
	view.LastSignal = lastSig

	market, _, _, _, matrix, _, _ := e.mem.Snapshot()
	if len(market.Symbols) == 0 {
		_ = store.ReadJSONFile(cfg.Paths.MarketFile(), &market)
	}
	returns := e.mem.GetReturns()
	if matrix == nil {
		matrix = corr.SanitizeMatrix(corr.Matrix(returns))
	}

	sess := session.Allowed(session.Filter{
		Asia: st.SessionAsia, London: st.SessionLondon, NY: st.SessionNY,
	}, time.Now())
	view.Session = sess.Name
	if !sess.Allowed {
		view.Session = "blocked:" + sess.Explain
	}

	brokerOf := make([]string, 0, len(market.Symbols))
	quotes := map[string]arb.Quote{}
	curList := []string{}
	seenCur := map[string]bool{}
	for _, s := range market.Symbols {
		brokerOf = append(brokerOf, s.Symbol)
		base := symbols.Base(s.Symbol)
		quotes[base] = arb.Quote{Symbol: base, Bid: s.Bid, Ask: s.Ask}
		for _, c := range symbols.Currencies(s.Symbol) {
			if !seenCur[c] {
				seenCur[c] = true
				curList = append(curList, c)
			}
		}
	}
	symIndex := symbols.Index(brokerOf)
	bo := news.CheckBlackout(e.cal, time.Now(), cfg.NewsWindowMin, curList)
	view.NewsNear = bo.Active
	if bo.Active {
		view.NewsTitle = bo.Event.Title
	}
	spreadN := avgSpread(market) / 50.0

	famW, famBias, famModel, famSamples := familyMaps(info)

	// triangle candidates
	if st.EnableTriangle {
		tri := arb.EvaluateTriangles(quotes, cfg.MinArbBps)
		for _, t := range tri {
			if t.Direction == "none" {
				continue
			}
			feat := ml.Features{
				ArbBps: math.Abs(t.EdgeBps), NewsNear: boolToF(bo.Active), Spread: spreadN,
				HoldCost: 0.2, SessionH: utcHour,
			}
			fam := ml.FamilyMRArb
			pred := e.model.PredictFor(fam, feat)
			cSym := symbols.Resolve(symIndex, t.LegC)
			cand := buildCandidate("tri:"+t.LegC, "triangular_arb",
				fmt.Sprintf("%s %s edge=%.2f bps", t.Direction, cSym, t.EdgeBps),
				feat, pred, famW[fam], famBias[fam], t.EdgeBps, 0, 0)
			cand.Reasons = append([]string{t.Explain}, pred.Explain...)
			th := confThresholdFor("triangular_arb", st)
			cand.Intent, cand.WouldDo, cand.ReasonKey = intentFor(st, sess.Allowed, bo.Active, st.NewsMode, true, math.Abs(t.EdgeBps) >= cfg.MinArbBps, pred, th, "basket "+cSym)
			decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
			cand.PlainTH = plainTHCandidate(cand, st, bo.Active)
			view.Candidates = append(view.Candidates, cand)
		}
	}

	// pairs candidates
	if st.EnableStatArb {
		pairs := e.StatPairs()
		for _, p := range pairs {
			ra, okA := returns[p[0]]
			rb, okB := returns[p[1]]
			if !okA || !okB {
				continue
			}
			minN := cfg.CorrLookback / 2
			if minN < 15 {
				minN = 15
			}
			fam := ml.FamilyMRArb
			th := confThresholdFor("stat_arb", st)
			if len(ra) < minN || len(rb) < minN {
				have := min(len(ra), len(rb))
				wc := MLCandidate{
					ID: "pair:" + p[0] + "/" + p[1], Strategy: "stat_arb",
					Setup: p[0] + "/" + p[1], Intent: "watch", ReasonKey: "wait_history",
					WouldDo: fmt.Sprintf("รอ history (%d/%d bars)", have, minN),
					Reasons: []string{"insufficient return history"},
				}
				decorateCandidate(&wc, fam, famModel[fam], famSamples[fam], th)
				wc.PlainTH = fmt.Sprintf(
					"คู่ %s ยังดูไม่พอ — มีข้อมูลราคาย้อนหลังแค่ %d จากที่ต้องการอย่างน้อย %d ช่วง ระบบจึงยังไม่ตัดสินใจเข้าไม้",
					p[0]+"/"+p[1], have, minN,
				)
				view.Candidates = append(view.Candidates, wc)
				continue
			}
			c := 0.0
			if row, ok := matrix[p[0]]; ok {
				c = row[p[1]]
			}
			z := corr.SpreadZScore(ra, rb, cfg.CorrLookback)
			corrBreak := 0.0
			if c < cfg.CorrBaseline-cfg.CorrBreakDelta {
				corrBreak = 1
			}
			mom := momentumAgainstMeanRevert(ra, z, 3)
			feat := ml.Features{
				ZScore: z, CorrBreak: corrBreak, NewsNear: boolToF(bo.Active),
				Ret: lastRet(ra), Spread: spreadN, Momentum: mom, SessionH: utcHour,
			}
			pred := e.model.PredictFor(fam, feat)
			setupReady := math.Abs(z) >= cfg.ZEnter || corrBreak == 1
			if st.EnableMomentumGate && mom >= st.MomentumMax {
				setupReady = false
			}
			cand := buildCandidate("pair:"+p[0]+"/"+p[1], "stat_arb",
				fmt.Sprintf("%s/%s z=%.2f corr=%.2f", p[0], p[1], z, c),
				feat, pred, famW[fam], famBias[fam], 0, z, c)
			cand.Reasons = append([]string{
				fmt.Sprintf("z_enter=%.2f corr_break=%.0f mom=%.2f", cfg.ZEnter, corrBreak, mom),
			}, pred.Explain...)
			would := "basket " + p[0] + "/" + p[1]
			if pred.Label == "long" {
				would += " (ML long bias)"
			} else if pred.Label == "short" {
				would += " (ML short bias)"
			}
			cand.Intent, cand.WouldDo, cand.ReasonKey = intentFor(st, sess.Allowed, bo.Active, st.NewsMode, setupReady, setupReady, pred, th, would)
			if st.EnableMomentumGate && mom >= st.MomentumMax && cand.Intent == "watch" {
				cand.WouldDo = fmt.Sprintf("momentum_gate against=%.2f", mom)
				cand.ReasonKey = "momentum_gate"
			} else if !setupReady && cand.Intent == "watch" {
				cand.WouldDo = fmt.Sprintf("รอ |z|≥%.1f หรือ corr break", cfg.ZEnter)
				cand.ReasonKey = "no_setup"
			}
			decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
			cand.PlainTH = plainTHCandidate(cand, st, bo.Active)
			view.Candidates = append(view.Candidates, cand)
		}
	}

	// breakout candidates (directional family)
	if st.EnableBreakout {
		hour := time.Now().UTC().Hour()
		for _, base := range breakoutSymbols() {
			rets, ok := returns[base]
			if !ok || len(rets) < 20 {
				continue
			}
			broker := symbols.Resolve(symIndex, base)
			for _, s := range market.Symbols {
				if symbols.Base(s.Symbol) == base {
					broker = s.Symbol
					break
				}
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
			rangePos := impulse / (atr/mid + 1e-9)
			rangePos = math.Max(-2, math.Min(2, rangePos))
			fam := ml.FamilyDirectional
			th := confThresholdFor("session_breakout", st)
			feat := ml.Features{
				Ret: impulse, RangePos: rangePos, Momentum: math.Min(1, math.Abs(rangePos)/3),
				Spread: spreadN, SessionH: utcHour, NewsNear: boolToF(bo.Active),
			}
			pred := e.model.PredictFor(fam, feat)
			edgeOK := math.Abs(rangePos) >= st.BreakoutATRMult && hour >= 7 && hour <= 16
			side := "buy"
			if rangePos < 0 {
				side = "sell"
			}
			if side == "buy" && pred.Label == "short" {
				edgeOK = false
			}
			if side == "sell" && pred.Label == "long" {
				edgeOK = false
			}
			cand := buildCandidate("bo:"+base, "session_breakout",
				fmt.Sprintf("%s %s range=%.2f", side, broker, rangePos),
				feat, pred, famW[fam], famBias[fam], 0, 0, 0)
			cand.Reasons = append([]string{
				fmt.Sprintf("range_pos=%.2f need≥%.2f hour=%d", rangePos, st.BreakoutATRMult, hour),
			}, pred.Explain...)
			cand.Intent, cand.WouldDo, cand.ReasonKey = intentFor(st, sess.Allowed, bo.Active, st.NewsMode, edgeOK, edgeOK, pred, th, side+" "+broker)
			if !edgeOK && cand.Intent == "watch" {
				cand.ReasonKey = "no_setup"
				cand.WouldDo = fmt.Sprintf("รอ range≥%.1f หรือทิศ ML ไม่ตรง", st.BreakoutATRMult)
			}
			decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
			cand.PlainTH = plainTHCandidate(cand, st, bo.Active)
			view.Candidates = append(view.Candidates, cand)
		}
	}

	// news fade candidate (directional)
	if st.EnableNewsFade {
		okNF, surprise, ev, whyNF := newsFadeSetup(e.cal, time.Now(), st.NewsFadeAfterMin, st.NewsFadeWithinMin)
		fam := ml.FamilyDirectional
		th := confThresholdFor("news_fade", st)
		if okNF {
			bases := currencyToSymbols(ev.Currency)
			base := ""
			broker := ""
			if len(bases) > 0 {
				base = bases[0]
				broker = symbols.Resolve(symIndex, base)
				for _, s := range market.Symbols {
					if symbols.Base(s.Symbol) == base {
						broker = s.Symbol
						break
					}
				}
			}
			rets := returns[base]
			ret := lastRetN(rets, 2)
			feat := ml.Features{
				Ret: ret, Surprise: surprise, NewsNear: 1,
				Spread: spreadN, SessionH: utcHour, Momentum: math.Min(1, math.Abs(ret)*400),
			}
			pred := e.model.PredictFor(fam, feat)
			cand := buildCandidate("news:"+ev.Currency, "news_fade",
				fmt.Sprintf("%s %s surprise=%.2f", ev.Currency, broker, surprise),
				feat, pred, famW[fam], famBias[fam], 0, 0, 0)
			cand.Reasons = append([]string{whyNF}, pred.Explain...)
			cand.Intent, cand.WouldDo, cand.ReasonKey = intentFor(st, sess.Allowed, bo.Active, st.NewsMode, true, math.Abs(surprise) >= 0.05, pred, th, "fade "+broker)
			decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
			cand.PlainTH = plainTHCandidate(cand, st, bo.Active)
			view.Candidates = append(view.Candidates, cand)
		} else {
			wc := MLCandidate{
				ID: "news:idle", Strategy: "news_fade", Setup: "news fade",
				Intent: "watch", ReasonKey: "no_setup", ConfPending: true,
				WouldDo: "รอข่าว high-impact + actual/forecast",
				Reasons: []string{"no recent surprise event"},
			}
			decorateCandidate(&wc, fam, famModel[fam], famSamples[fam], th)
			wc.PlainTH = "ยังไม่มีข่าว high-impact ที่เพิ่งออกพร้อม actual/forecast — เกณฑ์ conf ใช้ตอนมีข่าว ไม่ใช่ตอน idle"
			view.Candidates = append(view.Candidates, wc)
		}
	}

	// promoted Lab systems (shadow_* live)
	if st.EnableShadowLab {
		th := st.ConfIndicator
		if th <= 0 {
			th = st.MinMLConfidence
		}
		live := e.rankedLiveIndicators(st.ShadowMaxLive)
		if len(live) == 0 {
			wc := MLCandidate{
				ID: "shadow:none", Strategy: "shadow_lab", Setup: "Lab promoted",
				Intent: "watch", ReasonKey: "no_setup", ConfPending: true,
				WouldDo: "ยังไม่มีระบบ Lab ที่ promote → live",
				Reasons: []string{"no live shadow indicators"},
			}
			decorateCandidate(&wc, ml.FamilyIndicatorMR, famModel[ml.FamilyIndicatorMR], famSamples[ml.FamilyIndicatorMR], th)
			wc.PlainTH = "หน้านี้จะโชว์ระบบ Lab ที่ promote แล้ว — ตอนนี้ยังไม่มีตัวไหนเป็น live"
			view.Candidates = append(view.Candidates, wc)
		} else {
			liveRank := map[string]int{}
			for i, id := range live {
				liveRank[id] = i
			}
			livePairs := map[string][]string{}
			for _, id := range live {
				if e.database != nil {
					livePairs[id] = e.database.GetShadowLiveSymbols(id)
				}
			}
			seen := map[string]bool{}
			nReady := 0 // eligible for enter path (symbol ok)
			nShown := 0
			for _, s := range market.Symbols {
				if nShown >= 12 {
					break
				}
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
				events := shadowlab.DetectSignals(series, s.Symbol, spreadN, utcHour, 0)
				for _, ev := range events {
					rank, ok := liveRank[ev.Indicator]
					if !ok {
						continue
					}
					key := ev.Indicator + "|" + s.Symbol
					if seen[key] {
						continue
					}
					seen[key] = true
					symScore, symOK := e.shadowSymbolAllowed(ev.Indicator, s.Symbol, st)
					fam := shadowlab.MLFamily(ev.Indicator)
					pred := e.model.PredictFor(fam, ev.Feat)
					labelTH := shadowlab.IndicatorLabelTH(ev.Indicator)
					if labelTH == "" {
						labelTH = ev.Indicator
					}
					bias := strings.ToLower(ev.Side)
					side := ""
					switch pred.Label {
					case "long":
						side = "buy"
					case "short":
						side = "sell"
					}
					strat := "shadow_" + ev.Indicator
					cand := buildCandidate("shadow:"+key, strat,
						fmt.Sprintf("%s · %s tech=%s", labelTH, s.Symbol, bias),
						ev.Feat, pred, famW[fam], famBias[fam], 0, 0, 0)
					cand.Reasons = append([]string{
						fmt.Sprintf("live rank#%d · style=%s · fam=%s · pairScore=%.1f", rank+1, shadowlab.StyleOf(ev.Indicator), fam, symScore),
						ev.Reason,
					}, pred.Explain...)

					// symbol filter: still show with real conf so UI isn't stuck at 0.00
					if st.ShadowFilterSymbols && !symOK {
						allow := livePairs[ev.Indicator]
						allowTxt := strings.Join(allow, ",")
						if allowTxt == "" {
							allowTxt = "—"
						}
						cand.Intent = "watch"
						cand.ReasonKey = "symbol_filter"
						cand.WouldDo = fmt.Sprintf("สัญญาณบน %s แต่ live คู่=%s", s.Symbol, allowTxt)
						decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
						cand.PlainTH = fmt.Sprintf(
							"มีสัญญาณ %s บน %s (conf %.0f%%) แต่ระบบกรองคู่ — เข้าได้เฉพาะ %s · เกณฑ์ conf≥%.0f%% ใช้กับคู่ที่อนุญาตเท่านั้น",
							labelTH, s.Symbol, pred.Confidence*100, allowTxt, th*100)
						view.Candidates = append(view.Candidates, cand)
						nShown++
						if nShown >= 12 {
							break
						}
						continue
					}

					setupReady := side != ""
					if st.ShadowRequireBiasAlign && bias != "" && side != "" && side != bias {
						setupReady = false
					}
					would := "promoted " + labelTH
					if side != "" {
						would = side + " " + s.Symbol + " · " + labelTH
					}
					cand.Intent, cand.WouldDo, cand.ReasonKey = intentFor(st, sess.Allowed, bo.Active, st.NewsMode, setupReady, setupReady, pred, th, would)
					if !setupReady && cand.Intent == "watch" {
						if side == "" {
							cand.WouldDo = "ML flat — ยังไม่เลือกทิศ"
							cand.ReasonKey = "ml_flat"
						} else {
							cand.WouldDo = fmt.Sprintf("tech=%s แต่ ML→%s (require align)", bias, side)
							cand.ReasonKey = "bias_mismatch"
						}
					}
					decorateCandidate(&cand, fam, famModel[fam], famSamples[fam], th)
					cand.PlainTH = plainTHCandidate(cand, st, bo.Active)
					view.Candidates = append(view.Candidates, cand)
					nReady++
					nShown++
					if nShown >= 12 {
						break
					}
				}
			}
			if nShown == 0 {
				names := make([]string, 0, len(live))
				pairBits := make([]string, 0, len(live))
				idleFam := ml.FamilyIndicatorMR
				for _, id := range live {
					if lb := shadowlab.IndicatorLabelTH(id); lb != "" {
						names = append(names, lb)
					} else {
						names = append(names, id)
					}
					idleFam = shadowlab.MLFamily(id)
					if ps := livePairs[id]; len(ps) > 0 {
						pairBits = append(pairBits, strings.Join(ps, ","))
					}
				}
				pairTxt := strings.Join(pairBits, " · ")
				if pairTxt == "" {
					pairTxt = "ทุกคู่"
				}
				wc := MLCandidate{
					ID: "shadow:idle", Strategy: "shadow_lab",
					Setup: "live: " + strings.Join(names, ", "),
					Intent: "watch", ReasonKey: "no_setup", ConfPending: true,
					WouldDo: fmt.Sprintf("รอสัญญาณเทคนิคบนคู่ live (%s) · conf≥%.0f%% ใช้ตอนมีสัญญาณ", pairTxt, th*100),
					Reasons: []string{
						"no tech signal on allowed pairs right now",
						fmt.Sprintf("conf gate %.2f only applies after DetectSignals fires", th),
					},
				}
				decorateCandidate(&wc, idleFam, famModel[idleFam], famSamples[idleFam], th)
				wc.PlainTH = fmt.Sprintf(
					"Lab live: %s บนคู่ %s — ตอนนี้ยังไม่มีสัญญาณเทคนิค จึงยังไม่มี conf ให้เทียบ (แถว 0.00 เดิมทำให้เข้าใจผิด) · พอมีสัญญาณจะโชว์ conf จริงแล้วกรองด้วยเกณฑ์ %.0f%%",
					strings.Join(names, ", "), pairTxt, th*100)
				view.Candidates = append(view.Candidates, wc)
			}
			_ = nReady
		}
	}

	sort.SliceStable(view.Candidates, func(i, j int) bool {
		rank := map[string]int{"enter": 0, "skip": 1, "watch": 2, "blocked": 3}
		ri, rj := rank[view.Candidates[i].Intent], rank[view.Candidates[j].Intent]
		if ri != rj {
			return ri < rj
		}
		return view.Candidates[i].Confidence > view.Candidates[j].Confidence
	})
	view.IntentCounts, view.BlockReasons = summarizeIntents(view.Candidates)
	if len(view.Candidates) > 0 {
		view.TopIntent = view.Candidates[0].Intent
		view.TopWouldDo = view.Candidates[0].WouldDo
		view.SummaryTH = plainTHSummary(view, st)
	} else {
		view.OK = false
		view.Note = "no market/returns yet — รอ EA"
		view.SummaryTH = "ยังไม่มีข้อมูลตลาดจาก EA ระบบจึงยังวิเคราะห์อะไรไม่ได้ — รอให้ MetaTrader ส่งราคาเข้ามาก่อน"
	}
	return view
}

func buildCandidate(id, strategy, setup string, feat ml.Features, pred ml.Prediction, weights map[string]float64, bias, arb, z, c float64) MLCandidate {
	rows := []FeatureRow{
		featRow("zscore", feat.ZScore, weights["zscore"]),
		featRow("corr_break", feat.CorrBreak, weights["corr_break"]),
		featRow("arb_bps", feat.ArbBps/10.0, weights["arb_bps"]),
		featRow("ret", feat.Ret*100, weights["ret"]),
		featRow("news_near", feat.NewsNear, weights["news_near"]),
		featRow("spread", feat.Spread, weights["spread"]),
		featRow("momentum", feat.Momentum, weights["momentum"]),
		featRow("range_pos", feat.RangePos, weights["range_pos"]),
		featRow("surprise", feat.Surprise, weights["surprise"]),
		featRow("hold_cost", feat.HoldCost, weights["hold_cost"]),
		{Name: "bias", Value: 1, Weight: bias, Contrib: bias},
	}
	return MLCandidate{
		ID: id, Strategy: strategy, Setup: setup, Features: rows,
		PLong: pred.PLong, PFlat: pred.PFlat, PShort: pred.PShort,
		Confidence: pred.Confidence, Label: pred.Label,
		ArbBps: arb, ZScore: z, Corr: c,
	}
}

func featRow(name string, value, weight float64) FeatureRow {
	return FeatureRow{Name: name, Value: value, Weight: weight, Contrib: weight * value}
}

func intentFor(st Settings, sessionOK, newsNear bool, newsMode string, hasSetup, edgeOK bool, pred ml.Prediction, confMin float64, enterDesc string) (intent, would, reasonKey string) {
	if confMin <= 0 {
		confMin = st.MinMLConfidence
	}
	if !sessionOK {
		return "blocked", "session filter บล็อก", "session"
	}
	if !st.AllowTrade {
		return "blocked", "allow_trade=false", "allow_trade"
	}
	if newsNear && newsMode != "reduce" {
		return "blocked", "news blackout", "news_blackout"
	}
	if !hasSetup || !edgeOK {
		return "watch", "ยังไม่มี setup ชัด", "no_setup"
	}
	if pred.Confidence < confMin {
		return "skip", fmt.Sprintf("conf %.2f < %.2f → ไม่เข้า", pred.Confidence, confMin), "conf_low"
	}
	if newsNear && newsMode == "reduce" {
		return "enter", enterDesc + fmt.Sprintf(" (lot×%.2f)", st.NewsLotScale), "enter"
	}
	return "enter", enterDesc, "enter"
}

func confThresholdFor(strategy string, st Settings) float64 {
	switch strategy {
	case "stat_arb":
		return st.ConfStatArb
	case "triangular_arb":
		return st.ConfTriangle
	case "session_breakout":
		return st.ConfBreakout
	case "news_fade":
		return st.ConfNewsFade
	case "shadow_lab":
		if st.ConfIndicator > 0 {
			return st.ConfIndicator
		}
		return st.MinMLConfidence
	default:
		if strings.HasPrefix(strategy, "shadow_") {
			if st.ConfIndicator > 0 {
				return st.ConfIndicator
			}
		}
		return st.MinMLConfidence
	}
}

func decorateCandidate(c *MLCandidate, fam, model string, samples int, th float64) {
	c.Family = fam
	c.FamilyModel = model
	c.FamilySamples = samples
	c.ConfThreshold = th
	if c.ConfPending {
		c.ConfGap = 0
		c.ConfOK = false
	} else {
		c.ConfGap = c.Confidence - th
		c.ConfOK = c.Confidence >= th && th > 0
	}
	if c.ReasonKey == "" {
		switch c.Intent {
		case "enter":
			c.ReasonKey = "enter"
		case "skip":
			c.ReasonKey = "conf_low"
		case "blocked":
			c.ReasonKey = "blocked"
		default:
			c.ReasonKey = "no_setup"
		}
	}
}

func familyMaps(info map[string]any) (weights map[string]map[string]float64, bias map[string]float64, model map[string]string, samples map[string]int) {
	weights = map[string]map[string]float64{}
	bias = map[string]float64{}
	model = map[string]string{}
	samples = map[string]int{}
	fams, _ := info["families"].(map[string]any)
	for name, raw := range fams {
		row, _ := raw.(map[string]any)
		w := map[string]float64{}
		if ww, ok := row["weights"].(map[string]float64); ok {
			for k, v := range ww {
				w[k] = v
			}
		} else if ww, ok := row["weights"].(map[string]any); ok {
			for k, v := range ww {
				if f, ok := v.(float64); ok {
					w[k] = f
				}
			}
		}
		weights[name] = w
		if b, ok := row["bias"].(float64); ok {
			bias[name] = b
		}
		if m, ok := row["model"].(string); ok {
			model[name] = m
		}
		switch s := row["samples"].(type) {
		case int:
			samples[name] = s
		case float64:
			samples[name] = int(s)
		}
	}
	return
}

func familyStatuses(info map[string]any) []FamilyStatus {
	out := []FamilyStatus{}
	fams, _ := info["families"].(map[string]any)
	order := []string{ml.FamilyMRArb, ml.FamilyDirectional}
	seen := map[string]bool{}
	for _, name := range order {
		raw, ok := fams[name]
		if !ok {
			continue
		}
		seen[name] = true
		out = append(out, familyStatusRow(name, raw))
	}
	for name, raw := range fams {
		if seen[name] {
			continue
		}
		out = append(out, familyStatusRow(name, raw))
	}
	return out
}

func familyStatusRow(name string, raw any) FamilyStatus {
	row, _ := raw.(map[string]any)
	fs := FamilyStatus{ID: name}
	if m, ok := row["model"].(string); ok {
		fs.Model = m
	}
	if b, ok := row["bias"].(float64); ok {
		fs.Bias = b
	}
	switch s := row["samples"].(type) {
	case int:
		fs.Samples = s
	case float64:
		fs.Samples = int(s)
	}
	switch name {
	case ml.FamilyMRArb:
		fs.LabelTH = "mr_arb — pairs + triangle"
		fs.Uses = []string{"stat_arb", "triangular_arb"}
	case ml.FamilyDirectional:
		fs.LabelTH = "directional — breakout + news fade"
		fs.Uses = []string{"session_breakout", "news_fade"}
	default:
		fs.LabelTH = name
	}
	return fs
}

func summarizeIntents(cands []MLCandidate) (IntentCounts, []ReasonCount) {
	ic := IntentCounts{}
	counts := map[string]int{}
	order := []string{}
	for _, c := range cands {
		switch c.Intent {
		case "enter":
			ic.Enter++
		case "skip":
			ic.Skip++
		case "blocked":
			ic.Blocked++
		default:
			ic.Watch++
		}
		if c.Intent == "enter" {
			continue
		}
		key := c.ReasonKey
		if key == "" || key == "enter" {
			key = c.Intent
		}
		if _, ok := counts[key]; !ok {
			order = append(order, key)
		}
		counts[key]++
	}
	out := make([]ReasonCount, 0, len(order))
	for _, k := range order {
		out = append(out, ReasonCount{Key: k, LabelTH: reasonLabelTH(k), Count: counts[k]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return ic, out
}

func reasonLabelTH(key string) string {
	switch key {
	case "session":
		return "บล็อกช่วงเวลา (session)"
	case "allow_trade":
		return "ปิดเทรดในตั้งค่า"
	case "news_blackout":
		return "ช่วงข่าว blackout"
	case "conf_low":
		return "conf ต่ำกว่าเกณฑ์"
	case "no_setup":
		return "ยังไม่มี setup ชัด"
	case "wait_history":
		return "รอ history bars"
	case "momentum_gate":
		return "โดน momentum gate"
	case "symbol_filter":
		return "คู่นอก allow-list ของ live"
	case "ml_flat":
		return "ML ยัง flat"
	case "bias_mismatch":
		return "ทิศ ML ไม่ตรง tech"
	case "blocked":
		return "ถูกบล็อก"
	case "skip":
		return "ข้าม"
	case "watch":
		return "รอดู"
	default:
		return key
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func plainTHCandidate(c MLCandidate, st Settings, newsNear bool) string {
	strat := "จับคู่เงิน"
	switch c.Strategy {
	case "triangular_arb":
		strat = "อาบิทราจสามขา (ซื้อ-ขายหลายคู่ให้ช่องว่างราคาหาย)"
	case "session_breakout":
		strat = "ทะลุแรงช่วง London"
	case "news_fade":
		strat = "fade หลังข่าว high-impact"
	}
	parts := []string{fmt.Sprintf("เคส %s — กลยุทธ์%s", pairName(c), strat)}
	if c.Family != "" {
		parts = append(parts, fmt.Sprintf("ตระกูล ML = %s (%d samples)", c.Family, c.FamilySamples))
	}
	if c.ConfThreshold > 0 {
		gapTxt := fmt.Sprintf("เกินเกณฑ์ %.3f", c.ConfGap)
		if !c.ConfOK {
			gapTxt = fmt.Sprintf("ขาดอีก %.3f", -c.ConfGap)
		}
		parts = append(parts, fmt.Sprintf("conf %.3f เทียบเกณฑ์ %.3f — %s", c.Confidence, c.ConfThreshold, gapTxt))
	}

	if c.Strategy == "stat_arb" {
		parts = append(parts, fmt.Sprintf(
			"z = %.2f (%s)",
			c.ZScore,
			"Z-score = คะแนนว่าสเปรดคู่นี้ห่างจากค่าเฉลี่ยกี่เท่าของความผันผวน โดยทั่วไป |z|≥2 ถือว่าห่างผิดปกติ",
		))
		parts = append(parts, fmt.Sprintf(
			"corr = %.2f (%s)",
			c.Corr,
			"Correlation = ความสัมพันธ์เคลื่อนไหวไปด้วยกัน ค่าใกล้ 1 = ไปด้วยกันมาก ใกล้ 0 = แยกทาง",
		))
		if math.Abs(c.ZScore) >= 2 {
			parts = append(parts, "ตอนนี้ราคาคู่เงินห่างกันผิดปกติ — มีโอกาสกลับเข้าหากัน")
		} else if math.Abs(c.ZScore) >= 1 {
			parts = append(parts, "ราคาคู่เงินเริ่มห่างเล็กน้อย แต่ยังไม่แรงมาก")
		} else if c.Corr > 0 && c.Corr < 0.7 {
			parts = append(parts, "ราคายังไม่ห่างมาก แต่ความสัมพันธ์ของคู่เงินอ่อนลงผิดปกติ")
		} else {
			parts = append(parts, "ราคาคู่เงินยังใกล้เคียงปกติ ยังไม่ใช่จังหวะชัด")
		}
	}
	if c.Strategy == "triangular_arb" && math.Abs(c.ArbBps) > 0 {
		parts = append(parts, fmt.Sprintf(
			"arb = %.2f bps (%s)",
			math.Abs(c.ArbBps),
			"bps = จุดต่อหนึ่งหมื่น (basis points) ช่องว่างราคาระหว่างสามคู่เงิน ยิ่งมากยิ่งมีโอกาสอาบิทราจ",
		))
	}

	switch c.Label {
	case "long":
		parts = append(parts, fmt.Sprintf(
			"label = long (%s) ความมั่นใจ conf = %.0f%% (%s)",
			"โมเดลเอนเอียงทิศขึ้น/ซื้อฝั่ง A",
			c.Confidence*100,
			"confidence = ความมั่นใจของโมเดล 0–100%",
		))
	case "short":
		parts = append(parts, fmt.Sprintf(
			"label = short (%s) ความมั่นใจ conf = %.0f%% (%s)",
			"โมเดลเอนเอียงทิศลง/ขายฝั่ง A",
			c.Confidence*100,
			"confidence = ความมั่นใจของโมเดล 0–100%",
		))
	case "flat":
		parts = append(parts, fmt.Sprintf(
			"label = flat (%s) ความมั่นใจ conf = %.0f%% (%s)",
			"โมเดลยังไม่ชัดว่าขึ้นหรือลง",
			c.Confidence*100,
			"confidence = ความมั่นใจของโมเดล 0–100%",
		))
	}

	drivers := topDrivers(c.Features, 2)
	if len(drivers) > 0 {
		parts = append(parts, "ปัจจัยหลัก: "+joinTH(drivers))
	}

	if newsNear {
		if st.NewsMode == "reduce" {
			parts = append(parts, fmt.Sprintf("ใกล้ข่าวสำคัญ — ถ้าเข้าจะลดขนาดไม้เหลือประมาณ %.0f%%", st.NewsLotScale*100))
		} else {
			parts = append(parts, "ใกล้ข่าวสำคัญ — ระบบปิดการเข้าไม้ช่วงนี้")
		}
	}

	switch c.Intent {
	case "enter":
		parts = append(parts, "สรุป: พร้อมเข้าไม้ — "+humanWouldDo(c.WouldDo))
	case "skip":
		parts = append(parts, fmt.Sprintf(
			"สรุป: ยังไม่เข้า เพราะ conf ต่ำกว่าเกณฑ์ min conf = %.0f%% (ค่าขั้นต่ำที่ตั้งไว้ก่อนอนุญาตให้เข้าไม้)",
			st.MinMLConfidence*100,
		))
	case "watch":
		parts = append(parts, "สรุป: รอดูต่อ ยังไม่ถึงจังหวะ")
	case "blocked":
		parts = append(parts, "สรุป: ถูกบล็อกชั่วคราว — "+humanWouldDo(c.WouldDo))
	}
	return joinSentences(parts)
}

func plainTHSummary(view MLDecisionView, st Settings) string {
	enterN, skipN, watchN, blockN := 0, 0, 0, 0
	for _, c := range view.Candidates {
		switch c.Intent {
		case "enter":
			enterN++
		case "skip":
			skipN++
		case "blocked":
			blockN++
		default:
			watchN++
		}
	}
	head := fmt.Sprintf("ตอนนี้ระบบดูอยู่ %d เคส", len(view.Candidates))
	var mood string
	switch {
	case !st.AllowTrade:
		mood = "การเทรดถูกปิดไว้ในตั้งค่า — จะไม่เปิดออเดอร์ใหม่"
	case enterN > 0:
		top := view.Candidates[0]
		extra := ""
		if top.Strategy == "stat_arb" {
			extra = fmt.Sprintf(
				" [z=%.2f คือคะแนนห่างราคา, corr=%.2f คือความสัมพันธ์คู่เงิน]",
				top.ZScore, top.Corr,
			)
		} else if math.Abs(top.ArbBps) > 0 {
			extra = fmt.Sprintf(" [arb=%.2f bps คือช่องว่างอาบิทราจ]", math.Abs(top.ArbBps))
		}
		mood = fmt.Sprintf("มี %d เคสที่พร้อมเข้า โดยเคสเด่นคือ %s — %s%s",
			enterN, pairName(top), humanWouldDo(top.WouldDo), extra)
	case blockN > 0 && enterN == 0:
		mood = "ยังไม่เข้าไม้ เพราะถูกบล็อก (ช่วงเวลา/ข่าว/ปิดเทรด)"
	case skipN > 0:
		thShow := st.MinMLConfidence
		for _, c := range view.Candidates {
			if c.Intent == "skip" && c.ConfThreshold > thShow {
				thShow = c.ConfThreshold
			}
		}
		mood = fmt.Sprintf("มีสัญญาณแต่ความมั่นใจ (conf) ยังไม่ถึงเกณฑ์ %.0f%% จึงยังไม่เข้า", thShow*100)
	default:
		mood = "ยังไม่มีจังหวะชัด ระบบรอดูตลาดต่อ"
	}
	learn := ""
	if view.Samples > 0 {
		learn = fmt.Sprintf(" โมเดลเรียนจากผลเทรดไปแล้ว %d ตัวอย่าง", view.Samples)
	}
	news := ""
	if view.NewsNear {
		if view.NewsTitle != "" {
			news = " ใกล้ข่าว: " + view.NewsTitle + "."
		} else {
			news = " ใกล้ช่วงข่าวสำคัญ."
		}
	}
	return head + " — " + mood + "." + news + learn
}

func pairName(c MLCandidate) string {
	// strip "z=.." from setup for cleaner Thai
	s := c.Setup
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			return s[:i]
		}
	}
	if s != "" {
		return s
	}
	return c.ID
}

func humanWouldDo(s string) string {
	low := strings.ToLower(s)
	switch {
	case s == "":
		return s
	case strings.Contains(low, "basket"):
		return s + " (basket = เปิดหลายขาพร้อมกัน ไม่ใช่ไม้เดียว)"
	case strings.Contains(low, "session"):
		return s + " (นอกช่วงเวลาเทรดที่ตั้งไว้)"
	default:
		return s
	}
}

func topDrivers(feats []FeatureRow, n int) []string {
	type pair struct {
		name string
		abs  float64
		raw  float64
	}
	var ps []pair
	for _, f := range feats {
		if f.Name == "bias" {
			continue
		}
		ps = append(ps, pair{f.Name, math.Abs(f.Contrib), f.Contrib})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].abs > ps[j].abs })
	out := []string{}
	for i := 0; i < len(ps) && i < n; i++ {
		if ps[i].abs < 0.01 {
			continue
		}
		out = append(out, featureTH(ps[i].name, ps[i].raw))
	}
	return out
}

func featureTH(name string, contrib float64) string {
	dir := "หนุนการเข้า"
	if contrib < 0 {
		dir = "ฉุดไม่ให้เข้า"
	}
	switch name {
	case "zscore":
		return "ความห่างราคาคู่เงิน / Z-score (" + dir + ")"
	case "corr_break":
		return "ความสัมพันธ์คู่เงินแตก (" + dir + ")"
	case "arb_bps":
		return "ช่องว่างอาบิทราจ (" + dir + ")"
	case "ret":
		return "โมเมนตัมราคาล่าสุด (" + dir + ")"
	case "news_near":
		return "ช่วงใกล้ข่าว (" + dir + ")"
	case "spread":
		return "ค่าสเปรดโบรกเกอร์ (" + dir + ")"
	case "momentum":
		return "แรงสวน mean-revert (" + dir + ")"
	case "range_pos":
		return "แรงทะลุเทียบ ATR (" + dir + ")"
	case "surprise":
		return "surprise ข่าว actual−forecast (" + dir + ")"
	case "hold_cost":
		return "ต้นทุนถือสเปรด/สวอป (" + dir + ")"
	case "session_h":
		return "ชั่วโมงเซสชัน UTC (" + dir + ")"
	default:
		return name + " (" + dir + ")"
	}
}

func joinTH(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	if len(xs) == 1 {
		return xs[0]
	}
	return xs[0] + " และ " + xs[1]
}

func joinSentences(parts []string) string {
	out := ""
	for i, p := range parts {
		p = trimDot(p)
		if i > 0 {
			out += " "
		}
		out += p + "."
	}
	return out
}

func trimDot(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '.' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}
