package engine

import (
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/ml"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/store"
)

func (e *Engine) pairsPaperCfg(st Settings) pairslab.Config {
	cfg := pairslab.DefaultConfig()
	cfg.Enabled = st.EnableStatArb
	if st.ShadowCostBps > 0 {
		cfg.CostBps = st.ShadowCostBps + 0.5 // two legs
	}
	if st.ShadowTPBps > 0 {
		cfg.TPBps = st.ShadowTPBps
	}
	if st.ShadowSLBps > 0 {
		cfg.SLBps = st.ShadowSLBps
	}
	if st.ShadowMaxHoldMin > 0 {
		cfg.MaxHoldMin = st.ShadowMaxHoldMin * 1.2
	}
	// paper fires more often than live entries (live still uses st.ZEnter≈2)
	cfg.CooldownSec = 120
	if st.ShadowCooldownSec > 0 && st.ShadowCooldownSec < cfg.CooldownSec {
		cfg.CooldownSec = st.ShadowCooldownSec
	}
	liveZ := st.ZEnter
	if liveZ <= 0 {
		liveZ = 2
	}
	// softer paper gate so Lab console shows named opens like Indicator Lab
	cfg.ZEnter = liveZ * 0.55
	if cfg.ZEnter < 0.9 {
		cfg.ZEnter = 0.9
	}
	if cfg.ZEnter > 1.4 {
		cfg.ZEnter = 1.4
	}
	if st.ZExit > 0 {
		cfg.ZExit = st.ZExit
	} else {
		cfg.ZExit = 0.35
	}
	if st.PairsLabMinN > 0 {
		cfg.PromoteMinN = st.PairsLabMinN
	}
	cfg.PromoteExp = st.PairsLabMinExpect // reuse as min avg bps when paper-first
	return cfg
}

// runPairsPaperLab paper-trades every catalog pair and learns mr_arb on close — same loop as Indicator Lab.
func (e *Engine) runPairsPaperLab(market store.MarketSnapshot, returns map[string][]float64) {
	st := e.GetSettings()
	if !st.EnableStatArb || e.pairsPaper == nil {
		return
	}
	cfg := e.pairsPaperCfg(st)
	catalog := e.StatPairs()
	if len(catalog) == 0 {
		return
	}
	if e.database != nil {
		for _, p := range catalog {
			_ = e.database.EnsurePairsLabStatus(pairKey(p[0], p[1]), pairslab.StatusLab)
		}
	}

	now := time.Now()
	utcHour := float64(now.UTC().Hour()) / 24.0
	spreadN := avgSpread(market) / 50.0
	matrix := corr.SanitizeMatrix(corr.Matrix(returns))
	lb := st.CorrLookback
	if lb < 20 {
		lb = 40
	}

	var openedN, closedN int
	var openedBatch []pairslab.OpenPos
	var batch []pairslab.ClosedTrade
	type zRow struct {
		label string
		z     float64
	}
	scan := make([]zRow, 0, len(catalog))
	for _, p := range catalog {
		a, b := p[0], p[1]
		key := pairKey(a, b)
		ra, okA := returns[a]
		rb, okB := returns[b]
		if !okA || !okB || len(ra) < 20 || len(rb) < 20 {
			continue
		}
		midA := midOf(market, a)
		midB := midOf(market, b)
		if midA <= 0 || midB <= 0 {
			continue
		}
		c := 0.0
		if row, ok := matrix[a]; ok {
			c = row[b]
		}
		z := corr.SpreadZScore(ra, rb, lb)
		scan = append(scan, zRow{label: a + "/" + b, z: z})
		corrBreak := 0.0
		if c < st.CorrBaseline-st.CorrBreakDelta {
			corrBreak = 1
		}
		mom := momentumAgainstMeanRevert(ra, z, 3)
		feat := ml.Features{
			ZScore: z, CorrBreak: corrBreak, Ret: lastRet(ra),
			Spread: spreadN, Momentum: mom, SessionH: utcHour,
		}
		opened, closed := e.pairsPaper.TickOne(cfg, key, a, b, midA, midB, z, c, feat, now)
		openedN += len(opened)
		openedBatch = append(openedBatch, opened...)
		batch = append(batch, closed...)
		e.notePairsActivity(opened, closed)
	}

	e.consolePairsPerPair("เปิด", "info", openedBatch, nil)
	for _, tr := range batch {
		closedN++
		fj := ml.MarshalFeatures(tr.Features)
		if e.database != nil {
			_ = e.database.InsertPairsLabTrade(tr.ID, tr.Key, tr.A, tr.B, tr.Side,
				tr.EntryZ, tr.ExitZ, tr.ProfitBps, tr.EntryTS, tr.ExitTS, tr.HoldMin,
				tr.ExitReason, tr.Reason, fj)
		}
		e.maybeLearnPairsPaper(st, tr, fj)
	}
	if closedN > 0 {
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
		log.Printf("pairs lab paper closed %d baskets (opened %d)", closedN, openedN)
		e.consolePairsPerPair("ปิด/เรียน", "ok", nil, batch)
		e.maybeAutoPromotePairsLab(cfg)
		e.maybeAutoDemotePairsLab(st, cfg)
		e.syncPairsLabLiveAllowList()
	}

	// named heartbeat: one console row per pair (like Indicator Lab)
	if e.lastPairsScanLog.IsZero() || time.Since(e.lastPairsScanLog) >= 75*time.Second {
		e.lastPairsScanLog = now
		sort.Slice(scan, func(i, j int) bool {
			ai, aj := scan[i].z, scan[j].z
			if ai < 0 {
				ai = -ai
			}
			if aj < 0 {
				aj = -aj
			}
			return ai > aj
		})
		openKeys := map[string]int{}
		if e.pairsPaper != nil {
			openKeys = e.pairsPaper.OpenKeys()
		}
		n := 0
		for _, r := range scan {
			if n >= 8 {
				break
			}
			state := "เฝ้า"
			absZ := r.z
			if absZ < 0 {
				absZ = -absZ
			}
			key := strings.ReplaceAll(r.label, "/", "|")
			if openKeys[key] > 0 || openKeys[strings.ToUpper(key)] > 0 {
				state = "paper เปิด"
			} else if absZ >= cfg.ZEnter {
				state = "พร้อมเปิด"
			}
			e.consolef("info", "pairs_lab", "%s %s · z=%+.2f · เกณฑ์ |z|≥%.2f",
				state, r.label, r.z, cfg.ZEnter)
			n++
		}
	}
}

// consolePairsPerPair logs each pair by name (like Indicator Lab).
func (e *Engine) consolePairsPerPair(verb, level string, opened []pairslab.OpenPos, closed []pairslab.ClosedTrade) {
	type agg struct {
		n     int
		sides map[string]int
		label string
	}
	by := map[string]*agg{}
	order := []string{}
	touch := func(key, a, b, side string) {
		if key == "" {
			return
		}
		x := by[key]
		if x == nil {
			label := a + "/" + b
			if a == "" || b == "" {
				parts := strings.Split(key, "|")
				if len(parts) == 2 {
					label = parts[0] + "/" + parts[1]
				} else {
					label = key
				}
			}
			x = &agg{sides: map[string]int{}, label: label}
			by[key] = x
			order = append(order, key)
		}
		x.n++
		if side != "" {
			x.sides[side]++
		}
	}
	for _, o := range opened {
		touch(o.Key, o.A, o.B, o.Side)
	}
	for _, c := range closed {
		touch(c.Key, c.A, c.B, c.Side)
	}
	for _, key := range order {
		x := by[key]
		sideNote := ""
		for s, n := range x.sides {
			pretty := s
			if strings.EqualFold(s, "short_spread") {
				pretty = "short"
			} else if strings.EqualFold(s, "long_spread") {
				pretty = "long"
			}
			if sideNote != "" {
				sideNote += " "
			}
			sideNote += fmt.Sprintf("%s×%d", pretty, n)
		}
		if sideNote != "" {
			sideNote = " · " + sideNote
		}
		bpsNote := ""
		if verb == "ปิด/เรียน" {
			sum := 0.0
			for _, c := range closed {
				if c.Key == key {
					sum += c.ProfitBps
				}
			}
			bpsNote = fmt.Sprintf(" · Σ%.1f bps", sum)
		}
		e.consolef(level, "pairs_lab", "%s %s · %d ตะกร้า%s%s", verb, x.label, x.n, sideNote, bpsNote)
	}
}

func (e *Engine) notePairsActivity(opened []pairslab.OpenPos, closed []pairslab.ClosedTrade) {
	if len(opened) == 0 && len(closed) == 0 {
		return
	}
	now := time.Now()
	e.pairsActMu.Lock()
	defer e.pairsActMu.Unlock()
	if e.pairsActAt == nil {
		e.pairsActAt = map[string]time.Time{}
	}
	for _, o := range opened {
		if o.Key != "" {
			e.pairsActAt[o.Key] = now
		}
	}
	for _, c := range closed {
		if c.Key != "" {
			e.pairsActAt[c.Key] = now
		}
	}
}

func (e *Engine) recentPairsActivity(key string, within time.Duration) bool {
	e.pairsActMu.Lock()
	defer e.pairsActMu.Unlock()
	at, ok := e.pairsActAt[key]
	if !ok {
		return false
	}
	return time.Since(at) <= within
}

func (e *Engine) maybeLearnPairsPaper(st Settings, tr pairslab.ClosedTrade, fj string) {
	if e.model == nil || tr.ProfitBps == 0 {
		return
	}
	// label: mean-revert direction that worked
	label := 0.0
	longSpread := strings.EqualFold(tr.Side, "long_spread")
	if tr.ProfitBps > 0 {
		if longSpread {
			label = 1
		} else {
			label = -1
		}
	} else {
		if longSpread {
			label = -1
		} else {
			label = 1
		}
	}
	lr := st.StatArbLearnLR
	if lr <= 0 {
		lr = 0.045
	}
	// paper LR slightly softer than live journal (more samples)
	lr *= 0.85
	mag := math.Abs(tr.ProfitBps) / 12.0
	if mag < 0.6 {
		mag = 0.6
	}
	if mag > 2.2 {
		mag = 2.2
	}
	if tr.ProfitBps < 0 {
		mag *= 1.1
	}
	e.model.OnlineUpdateFor(ml.FamilyMRArb, tr.Features, label, lr*mag)
	if e.database != nil {
		_ = e.database.InsertMLSample(label, tr.Features.ZScore, tr.Features.CorrBreak, tr.Features.ArbBps,
			tr.Features.Ret, tr.Features.NewsNear, tr.Features.Spread, tr.ProfitBps,
			"pairs_lab_"+tr.Key, ml.FamilyMRArb, fj)
	}
}

func (e *Engine) maybeAutoPromotePairsLab(cfg pairslab.Config) {
	if e.database == nil {
		return
	}
	st := e.GetSettings()
	stats := e.database.PairsLabPaperStats(cfg.PromoteMinN, cfg.PromoteHit, cfg.PromoteExp)
	for _, s := range stats {
		if s.Status != pairslab.StatusLab || !s.Promotable {
			continue
		}
		if e.database.PairsLabRecentlyDemoted(s.Key, st.ShadowDemoteCooldownH) {
			continue
		}
		note := fmt.Sprintf("auto→candidate paper n=%d hit=%.0f%% exp=%.1f bps", s.N, s.HitRate*100, s.ExpectBps)
		_ = e.database.SetPairsLabStatus(s.Key, pairslab.StatusCandidate, note)
		e.consolef("ok", "pairs_lab", "%s → candidate (hit=%.0f%% exp=%.1f n=%d)",
			s.Key, s.HitRate*100, s.ExpectBps, s.N)
	}
}

func (e *Engine) maybeAutoDemotePairsLab(st Settings, cfg pairslab.Config) {
	if e.database == nil || !st.PairsLabAuto {
		return
	}
	minN := st.PairsLabMinN
	if minN <= 0 {
		minN = cfg.PromoteMinN / 2
	}
	stats := e.database.PairsLabPaperStats(1, 0, -1e9)
	for _, s := range stats {
		if s.Status != pairslab.StatusLive && s.Status != pairslab.StatusCandidate {
			continue
		}
		if e.database.PairsLabRecentlyPromoted(s.Key, 2) {
			continue
		}
		if s.N < minN {
			continue
		}
		expectBad := s.ExpectBps <= st.PairsLabMinExpect
		hitBad := s.HitRate < 0.42 && s.ExpectBps < 1.0
		if !expectBad && !hitBad {
			continue
		}
		// live → candidate; weak candidate → lab (don't leave rotten candidates parked)
		to := pairslab.StatusCandidate
		if s.Status == pairslab.StatusCandidate {
			to = pairslab.StatusLab
		}
		note := fmt.Sprintf("auto-demote paper hit=%.0f%% exp=%.1f n=%d → %s", s.HitRate*100, s.ExpectBps, s.N, to)
		_ = e.database.MarkPairsLabDemoted(s.Key, to, note)
		e.consolef("warn", "pairs_lab", "demote %s (exp=%.1f hit=%.0f%%) → %s", s.Key, s.ExpectBps, s.HitRate*100, to)
	}
}

// syncPairsLabLiveAllowList mirrors DB live status into pairs_lab_state.json allow-list.
func (e *Engine) syncPairsLabLiveAllowList() {
	if e.database == nil {
		return
	}
	live := e.database.ListPairsLabByStatus(pairslab.StatusLive)
	st := e.loadPairsLabState()
	same := len(st.LivePairs) == len(live)
	if same {
		for i := range live {
			if !strings.EqualFold(st.LivePairs[i], live[i]) {
				same = false
				break
			}
		}
	}
	if same {
		return
	}
	st.LivePairs = live
	_ = e.savePairsLabState(st)
}
