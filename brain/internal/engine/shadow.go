package engine

import (
	"fmt"
	"log"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/session"
	"joker/brain/internal/shadowlab"
	"joker/brain/internal/store"
	"joker/brain/internal/symbols"
)

func (e *Engine) shadowCfg(st Settings) shadowlab.Config {
	cfg := shadowlab.DefaultConfig()
	cfg.Enabled = st.EnableShadowLab
	if st.ShadowCostBps > 0 {
		cfg.CostBps = st.ShadowCostBps
	}
	if st.ShadowTPBps > 0 {
		cfg.TPBps = st.ShadowTPBps
	}
	if st.ShadowSLBps > 0 {
		cfg.SLBps = st.ShadowSLBps
	}
	if st.ShadowMaxHoldMin > 0 {
		cfg.MaxHoldMin = st.ShadowMaxHoldMin
	}
	if st.ShadowCooldownSec > 0 {
		cfg.CooldownSec = st.ShadowCooldownSec
	}
	if st.ShadowPromoteMinN > 0 {
		cfg.PromoteMinN = st.ShadowPromoteMinN
	}
	if st.ShadowPromoteHit > 0 {
		cfg.PromoteHit = st.ShadowPromoteHit
	}
	cfg.PromoteExpect = st.ShadowPromoteExpect
	return cfg
}

func (e *Engine) runShadowLab(market store.MarketSnapshot, returns map[string][]float64) {
	st := e.GetSettings()
	cfg := e.shadowCfg(st)
	if !cfg.Enabled || e.shadow == nil {
		return
	}
	if e.database != nil {
		for _, id := range shadowlab.AllIndicators() {
			_ = e.database.EnsureShadowIndicator(id, shadowlab.StatusLab)
		}
	}
	now := time.Now()
	sess := session.Label(now)
	sessionH := float64(now.UTC().Hour()) / 24.0
	newsNear := 0.0
	spreadNorm := avgSpread(market) / 50.0

	closedN := 0
	var batch []shadowlab.ClosedTrade
	var openedBatch []shadowlab.OpenPos
	for _, s := range market.Symbols {
		base := symbols.Base(s.Symbol)
		rets := returns[base]
		if len(rets) < 30 {
			continue
		}
		mid := (s.Bid + s.Ask) / 2
		if mid <= 0 {
			mid = s.Bid
		}
		opened, closed := e.shadow.Tick(cfg, s.Symbol, rets, mid, spreadNorm, sessionH, newsNear, now)
		openedBatch = append(openedBatch, opened...)
		batch = append(batch, closed...)
	}
	e.noteShadowActivity(openedBatch, batch)
	e.consoleShadowPerSystem("เปิด", "info", openedBatch, nil)
	e.markPolicyPicks(batch)
	for _, tr := range batch {
		closedN++
		fj := ml.MarshalFeatures(tr.Features)
		if e.database != nil {
			reason := tr.Reason + " · " + sess
			if tr.Profile != "" {
				reason = "[" + tr.Profile + " tp/sl " +
					formatBps(tr.TPBps) + "/" + formatBps(tr.SLBps) + "] " + reason
			}
			if tr.PolicyPick {
				reason = reason + " · policy"
			}
			_ = e.database.InsertShadowTrade(tr.ID, tr.Indicator, tr.Symbol, tr.Side, tr.Profile,
				tr.Entry, tr.Exit, tr.ProfitBps, tr.TPBps, tr.SLBps, tr.EntryTS, tr.ExitTS, tr.HoldMin,
				tr.ExitReason, reason, fj, tr.PolicyPick)
		}
		e.maybeLearnShadowTrade(st, tr, fj)
	}
	if closedN > 0 {
		if e.modelPath != "" {
			_ = e.model.Save(e.modelPath)
		}
		log.Printf("shadow lab closed %d dual-side trades", closedN)
		e.consoleShadowPerSystem("ปิด/เรียน", "ok", nil, batch)
		e.maybeAutoPromoteShadow(cfg)
		e.maybeAutoDemoteShadow(st, cfg)
		e.maybeAutoRefreshLiveExits(cfg)
	}
}

type shadowSysAgg struct {
	n, buy, sell int
	syms         map[string]int
}

func (e *Engine) consoleShadowPerSystem(verb, level string, opened []shadowlab.OpenPos, closed []shadowlab.ClosedTrade) {
	by := map[string]*shadowSysAgg{}
	order := []string{}
	touch := func(id, side, sym string) {
		if id == "" {
			return
		}
		a := by[id]
		if a == nil {
			a = &shadowSysAgg{syms: map[string]int{}}
			by[id] = a
			order = append(order, id)
		}
		a.n++
		if strings.EqualFold(side, "buy") {
			a.buy++
		} else if strings.EqualFold(side, "sell") {
			a.sell++
		}
		if sym != "" {
			a.syms[sym]++
		}
	}
	for _, o := range opened {
		touch(o.Indicator, o.Side, o.Symbol)
	}
	for _, c := range closed {
		touch(c.Indicator, c.Side, c.Symbol)
	}
	for _, id := range order {
		a := by[id]
		label := shadowlab.IndicatorLabelTH(id)
		if label == "" {
			label = id
		}
		topSym, topN := "", 0
		for s, n := range a.syms {
			if n > topN {
				topSym, topN = s, n
			}
		}
		symNote := ""
		if topSym != "" {
			symNote = " · " + topSym
			if len(a.syms) > 1 {
				symNote += fmt.Sprintf(" +%dคู่", len(a.syms)-1)
			}
		}
		e.consolef(level, "lab", "%s %s · %d ไม้ (buy %d / sell %d)%s",
			verb, label, a.n, a.buy, a.sell, symNote)
	}
}

// maybeLearnShadowTrade updates style ML family with reduced noise filters.
func (e *Engine) maybeLearnShadowTrade(st Settings, tr shadowlab.ClosedTrade, fj string) {
	if e.model == nil || tr.ProfitBps == 0 {
		return
	}
	if st.ShadowLearnBiasOnly && tr.BiasSide != "" && !strings.EqualFold(tr.Side, tr.BiasSide) {
		return // counter-bias dual opens are for stats only
	}
	if st.ShadowLearnBestProf {
		bestProf := "mid"
		if e.database != nil {
			if be, _ := e.database.BestShadowExit(tr.Indicator, 12); be.OK && be.Profile != "" {
				bestProf = be.Profile
			}
		}
		if tr.Profile != bestProf && tr.Profile != "mid" {
			return
		}
	}
	label := 0.0
	if tr.ProfitBps > 0 {
		if tr.Side == "buy" {
			label = 1
		} else {
			label = -1
		}
	} else {
		if tr.Side == "buy" {
			label = -1
		} else {
			label = 1
		}
	}
	fam := shadowlab.MLFamily(tr.Indicator)
	lr := st.ShadowLearnLR
	if lr <= 0 {
		lr = 0.015
	}
	maxAge := float64(st.ShadowLearnMaxAgeDays)
	if maxAge <= 0 {
		maxAge = 28
	}
	if t, err := time.Parse(time.RFC3339, tr.ExitTS); err == nil {
		ageDays := time.Since(t).Hours() / 24.0
		if !ml.RecencyLearnOK(ageDays, maxAge) {
			return // keep trade in DB; do not re-poison weights with ancient rows
		}
		lr = ml.AgeScaledLR(lr, ageDays)
	}
	e.model.OnlineUpdateFor(fam, tr.Features, label, lr)
	if e.database != nil {
		_ = e.database.InsertMLSample(label, tr.Features.ZScore, tr.Features.CorrBreak, tr.Features.ArbBps,
			tr.Features.Ret, tr.Features.NewsNear, tr.Features.Spread, tr.ProfitBps,
			"shadow_"+tr.Indicator, fam, fj)
	}
}

// shadowGateStats uses a recent window for promote/live rank.
// Full history remains in SQLite for audit — never purged to look better.
func (e *Engine) shadowGateStats(st Settings, cfg shadowlab.Config, promoteExpect float64) []db.ShadowIndStat {
	days := st.ShadowScoreRecentDays
	if days <= 0 {
		days = 14
	}
	return e.database.ShadowStatsRecent(days, cfg.PromoteMinN, cfg.PromoteHit, promoteExpect)
}

func (e *Engine) shadowDemoteStats(st Settings, cfg shadowlab.Config) []db.ShadowIndStat {
	days := st.ShadowDemoteRecentDays
	if days <= 0 {
		days = st.ShadowScoreRecentDays
	}
	if days <= 0 {
		days = 21
	}
	return e.database.ShadowStatsRecent(days, cfg.PromoteMinN, cfg.PromoteHit, cfg.PromoteExpect)
}

func (e *Engine) noteDemoteStrike(id string, bad bool, need int) int {
	e.demoteStrikeMu.Lock()
	defer e.demoteStrikeMu.Unlock()
	if e.demoteStrikes == nil {
		e.demoteStrikes = map[string]int{}
	}
	if !bad {
		e.demoteStrikes[id] = 0
		return 0
	}
	e.demoteStrikes[id]++
	n := e.demoteStrikes[id]
	if need <= 0 {
		need = 3
	}
	if n >= need {
		e.demoteStrikes[id] = 0
	}
	return n
}

func (e *Engine) maybeAutoPromoteShadow(cfg shadowlab.Config) {
	if e.database == nil {
		return
	}
	st := e.GetSettings()
	netFloor := e.promoteNetFloor(st)
	promoteExpect := cfg.PromoteExpect
	if netFloor > promoteExpect {
		promoteExpect = netFloor
	}
	stats := e.shadowGateStats(st, cfg, promoteExpect)
	for _, s := range stats {
		if s.Status != shadowlab.StatusLab || !s.Promotable {
			continue
		}
		if s.ExpectBps <= netFloor {
			continue
		}
		scoreN := s.PolicyN
		if scoreN == 0 {
			scoreN = s.Closed
		}
		if okSig, _ := e.shadowPromoteSigOK(st, scoreN, s.Wins, s.ExpectBps, s.HitRate, netFloor); !okSig {
			continue
		}
		if e.database.RecentlyDemoted(s.Indicator, st.ShadowDemoteCooldownH) {
			continue
		}
		note := fmt.Sprintf("auto→candidate net_floor=%.1f fdr=%v", netFloor, st.PromoteFDR)
		_ = e.database.SetShadowStatus(s.Indicator, shadowlab.StatusCandidate, note)
		log.Printf("shadow promote %s → candidate policy hit=%.1f%% n=%d expect=%.1f bps (dual=%d floor=%.1f)",
			s.Indicator, s.HitRate*100, s.PolicyN, s.ExpectBps, s.Closed, netFloor)
		e.consolef("ok", "lab", "%s → candidate (policy hit=%.0f%% exp=%.1f n=%d)",
			s.Indicator, s.HitRate*100, s.ExpectBps, s.PolicyN)
		e.alert("lab", "Shadow candidate: "+s.Indicator,
			"ML policy score passed — review Lab tab to promote to live")
	}
}

func (e *Engine) maybeAutoDemoteShadow(st Settings, cfg shadowlab.Config) {
	if e.database == nil || !st.ShadowAutoDemote {
		return
	}
	minN := st.ShadowDemoteMinN
	if minN <= 0 {
		minN = cfg.PromoteMinN
	}
	if cfg.PromoteMinN > 0 && minN < cfg.PromoteMinN {
		minN = cfg.PromoteMinN
	}
	graceH := st.ShadowDemoteGraceH
	if graceH <= 0 {
		graceH = 24
	}
	needStrikes := st.ShadowDemoteStrikes
	if needStrikes <= 0 {
		needStrikes = 3
	}
	// Demote uses a longer recent window than promote — must stay bad longer.
	stats := e.shadowDemoteStats(st, cfg)
	for _, s := range stats {
		if s.Status != shadowlab.StatusLive && s.Status != shadowlab.StatusCandidate {
			continue
		}
		if e.database.RecentlyPromoted(s.Indicator, graceH) {
			e.noteDemoteStrike(s.Indicator, false, needStrikes)
			continue
		}
		scoreN := s.PolicyN
		if scoreN == 0 {
			scoreN = s.Closed
		}
		if scoreN < minN {
			e.noteDemoteStrike(s.Indicator, false, needStrikes)
			continue
		}
		// Stricter than promote: need clearly negative / weak recent book.
		floor := st.ShadowDemoteExpect
		expectBad := s.ExpectBps < floor
		hitBad := s.HitRate < st.ShadowDemoteHit && s.ExpectBps < 0.5
		bad := expectBad || hitBad
		strikes := e.noteDemoteStrike(s.Indicator, bad, needStrikes)
		if !bad || strikes < needStrikes {
			continue
		}
		to := shadowlab.StatusCandidate
		if s.Status == shadowlab.StatusCandidate {
			to = shadowlab.StatusLab
		}
		note := fmt.Sprintf("auto-demote sustained bad hit=%.1f%% expect=%.1f n=%d strikes=%d → %s",
			s.HitRate*100, s.ExpectBps, scoreN, needStrikes, to)
		_ = e.database.MarkShadowDemoted(s.Indicator, to, note)
		log.Printf("shadow demote %s: %s", s.Indicator, note)
		e.alert("lab", "Auto-demoted "+s.Indicator, note)
		e.consolef("warn", "lab", "demote %s (exp=%.1f hit=%.0f%% ×%d) → %s — กลับไป lab หาใหม่",
			s.Indicator, s.ExpectBps, s.HitRate*100, needStrikes, to)
	}
	for _, id := range e.database.ListLiveShadowIndicators() {
		e.freezeBestSymbols(id)
	}
}

// rankedLiveIndicators returns live systems sorted by expect (best first), capped.
func (e *Engine) rankedLiveIndicators(maxN int) []string {
	if e.database == nil {
		return nil
	}
	live := e.database.ListLiveShadowIndicators()
	if len(live) == 0 {
		return nil
	}
	st := e.GetSettings()
	cfg := e.shadowCfg(st)
	stats := e.shadowGateStats(st, cfg, cfg.PromoteExpect)
	type row struct {
		id  string
		exp float64
	}
	by := map[string]float64{}
	for _, s := range stats {
		by[s.Indicator] = s.ExpectBps
	}
	rows := make([]row, 0, len(live))
	for _, id := range live {
		rows = append(rows, row{id: id, exp: by[id]})
	}
	for i := 0; i < len(rows); i++ {
		for j := i + 1; j < len(rows); j++ {
			if rows[j].exp > rows[i].exp {
				rows[i], rows[j] = rows[j], rows[i]
			}
		}
	}
	if maxN <= 0 {
		maxN = 3
	}
	minLive := st.ShadowLiveMinExpect
	out := make([]string, 0, maxN)
	for _, r := range rows {
		if r.exp <= minLive {
			continue
		}
		if len(out) >= maxN {
			break
		}
		out = append(out, r.id)
	}
	return out
}

// LabSnapshot returns dashboard payload for Indicator Shadow Lab.
func (e *Engine) LabSnapshot() map[string]any {
	st := e.GetSettings()
	cfg := e.shadowCfg(st)
	openN := 0
	opens := []shadowlab.OpenPos{}
	if e.shadow != nil {
		openN = e.shadow.OpenCount()
		opens = e.shadow.SnapshotOpen()
	}
	openByInd := map[string]int{}
	for _, o := range opens {
		if o.Indicator != "" {
			openByInd[o.Indicator]++
		}
	}
	stats := []map[string]any{}
	if e.database != nil {
		for _, id := range shadowlab.AllIndicators() {
			_ = e.database.EnsureShadowIndicator(id, shadowlab.StatusLab)
		}
		raw := e.database.ShadowStats(cfg.PromoteMinN, cfg.PromoteHit, cfg.PromoteExpect)
		for _, s := range raw {
			updatable, demoteSug := false, false
			if s.Status == shadowlab.StatusLive {
				if s.BestExpect > 0 && s.LiveTPBps > 0 {
					// suggest update if best lab expect beats frozen profile expect
					profs := e.database.ShadowProfileStats(s.Indicator)
					curExp, ok := profileExpect(profs, s.LiveProfile)
					if !ok || s.BestExpect > curExp+0.5 {
						updatable = true
					}
				} else if s.BestProfile != "" {
					updatable = true
				}
				scoreN := s.PolicyN
				if scoreN == 0 {
					scoreN = s.Closed
				}
				if s.ExpectBps < 0 || (scoreN >= cfg.PromoteMinN/2 && s.HitRate < cfg.PromoteHit*0.9) {
					demoteSug = true
				}
			} else if s.Status == shadowlab.StatusCandidate {
				demoteSug = true // can demote candidate → lab
			}
			bestSyms := e.database.BestShadowSymbols(s.Indicator, st.ShadowSymbolMinN, st.ShadowSymbolTopK)
			bestSymRows := make([]map[string]any, 0, len(bestSyms))
			for _, bs := range bestSyms {
				bestSymRows = append(bestSymRows, map[string]any{
					"symbol": bs.Symbol, "n": bs.N, "expect_bps": bs.ExpectBps,
					"hit_rate": bs.HitRate, "best_side": bs.BestSide,
					"buy_expect_bps": bs.BuyExpect, "sell_expect_bps": bs.SellExpect,
				})
			}
			liveSyms := e.database.GetShadowLiveSymbols(s.Indicator)
			openNInd := openByInd[s.Indicator]
			recent := e.shadowRecentlyActive(s.Indicator, 20*time.Second)
			backfilling := e.jobs != nil && e.jobs.isRunning(jobLabBackfill)
			coolLeft := e.database.DemoteCooldownLeftH(s.Indicator, st.ShadowDemoteCooldownH)
			rowLight, rowLightTH := labRowLight(s.Status, s.Promotable, demoteSug, openNInd, recent, backfilling)
			if coolLeft > 0 && (s.Status == shadowlab.StatusLab || s.Status == shadowlab.StatusCandidate) {
				rowLightTH = fmt.Sprintf("รอ demote cool %.1fh", coolLeft)
			}
			stats = append(stats, map[string]any{
				"indicator": s.Indicator, "label_th": shadowlab.IndicatorLabelTH(s.Indicator),
				"style": shadowlab.StyleOf(s.Indicator), "ml_family": shadowlab.MLFamily(s.Indicator),
				"status": s.Status, "closed": s.Closed, "wins": s.Wins, "losses": s.Losses,
				"hit_rate": s.HitRate, "expect_bps": s.ExpectBps, "sum_bps": s.SumBps,
				"dual_hit_rate": s.DualHit, "dual_expect_bps": s.DualExpect,
				"policy_n": s.PolicyN, "policy_wins": s.PolicyWins,
				"side_pick_n": s.SidePickN, "side_pick_hit": s.SidePickHit, "side_pick_acc": s.SidePickAcc,
				"buy_wins": s.BuyWins, "sell_wins": s.SellWins, "buy_n": s.BuyN, "sell_n": s.SellN,
				"promotable": s.Promotable, "note": s.Note,
				"best_profile": s.BestProfile, "best_tp_bps": s.BestTPBps, "best_sl_bps": s.BestSLBps,
				"best_hold_min": s.BestHoldMin, "best_expect_bps": s.BestExpect,
				"live_profile": s.LiveProfile, "live_tp_bps": s.LiveTPBps, "live_sl_bps": s.LiveSLBps,
				"best_symbols": bestSymRows, "live_symbols": liveSyms,
				"updatable": updatable, "demote_suggested": demoteSug,
				"open_n": openNInd,
				"row_light": rowLight, "row_light_th": rowLightTH,
				"demote_cool_left_h": coolLeft,
				"promote_blocked": coolLeft > 0,
			})
		}
	}
	recent, _ := []any{}, error(nil)
	items := []any{}
	if e.database != nil {
		rows, err := e.database.ListShadowTrades(40)
		if err == nil {
			for _, r := range rows {
				items = append(items, r)
			}
		}
	}
	_ = recent
	netFloor := e.promoteNetFloor(st)
	return map[string]any{
		"ok": true, "enabled": cfg.Enabled, "open": openN, "open_positions": opens,
		"indicators": stats, "recent": items,
		"rules": map[string]any{
			"tp_bps_scale": cfg.TPBps, "sl_bps_scale": cfg.SLBps, "cost_bps": cfg.CostBps,
			"max_hold_min_scale": cfg.MaxHoldMin, "cooldown_sec": cfg.CooldownSec,
			"promote_min_n": cfg.PromoteMinN, "promote_hit": cfg.PromoteHit,
			"promote_expect_bps": cfg.PromoteExpect,
			"promote_net_floor_bps": netFloor,
			"profiles": []string{"scalp", "mid", "swing"},
			"note_th": "TP/SL หลากหลายต่อระบบ (mean-revert/trend/breakout) × 3 โปรไฟล์ · ปรับตาม ATR · ค่า Settings เป็นตัว scale",
		},
		"promote_gates": map[string]any{
			"score":           "policy",
			"min_n":           cfg.PromoteMinN,
			"min_hit":         cfg.PromoteHit,
			"min_expect_bps":  cfg.PromoteExpect,
			"net_floor_bps":   netFloor,
			"live_min_expect": st.ShadowLiveMinExpect,
			"recent_days":      st.ShadowScoreRecentDays,
			"demote_recent_days": st.ShadowDemoteRecentDays,
			"demote_grace_h":   st.ShadowDemoteGraceH,
			"demote_strikes":   st.ShadowDemoteStrikes,
			"demote_min_n":     st.ShadowDemoteMinN,
			"learn_max_age_d":  st.ShadowLearnMaxAgeDays,
			"summary_th": fmt.Sprintf(
				"Promote ใช้ %d วัน · Demote ช้ากว่า (%d วัน, N≥%d, strikes×%d, grace %.0fh) · ไม้เก่ากว่า %d วันไม่ขยับ weight · ประวัติไม่ลบ",
				st.ShadowScoreRecentDays, st.ShadowDemoteRecentDays, st.ShadowDemoteMinN,
				st.ShadowDemoteStrikes, st.ShadowDemoteGraceH, st.ShadowLearnMaxAgeDays),
		},
		"systems": shadowlab.AllIndicators(),
		"systems_n": len(shadowlab.AllIndicators()),
		"max_live": st.ShadowMaxLive, "risk_scale": st.ShadowRiskScale,
		"conf_indicator": st.ConfIndicator, "auto_demote": st.ShadowAutoDemote,
		"filter_symbols": st.ShadowFilterSymbols, "learn_bias_only": st.ShadowLearnBiasOnly,
		"require_bias_align": st.ShadowRequireBiasAlign,
		"ranked_live": e.rankedLiveIndicators(st.ShadowMaxLive),
		"backfill": st.ShadowBackfill, "backfill_bars": st.ShadowBackfillBars,
		"score_recent_days": st.ShadowScoreRecentDays,
		"note_th": "Lab โชว์สถิติทั้งประวัติ · เกณฑ์ promote/live ใช้หน้าต่างล่าสุด · ไม่ลบข้อมูลหลอกให้ดูดี",
	}
}

func formatBps(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", v), "0"), ".")
}

// maybeAutoRefreshLiveExits updates frozen TP/SL when lab best profile clearly improves.
func (e *Engine) maybeAutoRefreshLiveExits(cfg shadowlab.Config) {
	if e.database == nil {
		return
	}
	for _, id := range e.database.ListLiveShadowIndicators() {
		updated, note, err := e.refreshLiveExitIfBetter(id, true)
		if err != nil || !updated {
			continue
		}
		log.Printf("shadow live exit auto-updated %s: %s", id, note)
		e.alert("lab", "Lab improved: "+id, note)
	}
}

func profileExpect(profiles []db.ShadowProfileStat, name string) (float64, bool) {
	for _, p := range profiles {
		if p.Profile == name {
			return p.ExpectBps, true
		}
	}
	return 0, false
}

// refreshLiveExitIfBetter freezes best lab exit when better than current (or force).
func (e *Engine) refreshLiveExitIfBetter(indicator string, auto bool) (updated bool, note string, err error) {
	indicator = shadowlabNormalize(indicator)
	if indicator == "" {
		return false, "", errBadIndicator
	}
	if e.database == nil {
		return false, "", errDBNotReady
	}
	if e.database.GetShadowStatus(indicator) != shadowlab.StatusLive {
		return false, "", fmt.Errorf("not live")
	}
	best, pst := e.database.BestShadowExit(indicator, 12)
	if !best.OK {
		return false, "", fmt.Errorf("no lab profile yet")
	}
	cur := e.database.GetShadowLiveExit(indicator)
	profiles := e.database.ShadowProfileStats(indicator)
	curExpect, hasCur := profileExpect(profiles, cur.Profile)
	if !hasCur && cur.OK {
		curExpect = 0
		hasCur = true
	}
	better := false
	if !auto {
		better = true // manual update always applies current best
	} else if !cur.OK {
		better = true
	} else if pst.ExpectBps > curExpect+0.8 {
		better = true
	}
	if !better {
		return false, fmt.Sprintf("lab best=%s expect=%.1f not better than frozen %s expect=%.1f",
			best.Profile, pst.ExpectBps, cur.Profile, curExpect), nil
	}
	_ = e.database.SetShadowLiveExit(indicator, best)
	syms := e.freezeBestSymbols(indicator)
	note = fmt.Sprintf("update TP/SL %s→%s tp=%.1f/%.1f sl=%.1f/%.1f expect=%.1f (n=%d) · pairs=%s",
		cur.Profile, best.Profile, cur.TPBps, best.TPBps, cur.SLBps, best.SLBps, pst.ExpectBps, pst.N,
		strings.Join(syms, ","))
	_ = e.database.SetShadowStatus(indicator, shadowlab.StatusLive, note)
	return true, note, nil
}

// UpdateShadowLiveExit forces refresh of frozen TP/SL from current best lab profile.
func (e *Engine) UpdateShadowLiveExit(indicator string) (map[string]any, error) {
	updated, note, err := e.refreshLiveExitIfBetter(indicator, false)
	if err != nil && note == "" {
		return nil, err
	}
	syms := e.freezeBestSymbols(indicator)
	ex := e.database.GetShadowLiveExit(indicator)
	out := map[string]any{
		"ok": true, "updated": updated, "indicator": indicator, "note": note,
		"label_th": shadowlab.IndicatorLabelTH(indicator), "live_exit": ex,
		"live_symbols": syms,
	}
	if updated {
		e.alert("lab", "Updated live TP/SL: "+indicator, note)
	}
	return out, nil
}

// freezeBestSymbols stores top +EV pairs for live filtering; returns names.
func (e *Engine) freezeBestSymbols(indicator string) []string {
	if e.database == nil {
		return nil
	}
	st := e.GetSettings()
	best := e.database.BestShadowSymbolsMinExpect(
		indicator, st.ShadowSymbolMinN, st.ShadowSymbolTopK, st.ShadowSymbolMinExpect)
	names := db.SymbolNames(best)
	_ = e.database.SetShadowLiveSymbols(indicator, names)
	return names
}

// shadowSymbolAllowed returns (expectScore, ok).
// When ShadowFilterSymbols is on: must be in freeze (or dynamic best) AND pair expect > min.
func (e *Engine) shadowSymbolAllowed(indicator, symbol string, st Settings) (float64, bool) {
	if e.database == nil {
		return 0, true
	}
	symStats := e.database.ShadowSymbolStats(indicator)
	scoreOf := func(sym string) float64 {
		for _, s := range symStats {
			if strings.EqualFold(s.Symbol, sym) {
				return s.ExpectBps
			}
		}
		return 0
	}
	score := scoreOf(symbol)
	if !st.ShadowFilterSymbols {
		return score, true
	}
	// hard edge: never allow non-+EV pairs when filter on
	if score <= st.ShadowSymbolMinExpect {
		return score, false
	}
	frozen := e.database.GetShadowLiveSymbols(indicator)
	if len(frozen) == 0 {
		// rebuild allow-list on the fly — never "allow all" when filter on
		best := e.database.BestShadowSymbolsMinExpect(
			indicator, st.ShadowSymbolMinN, st.ShadowSymbolTopK, st.ShadowSymbolMinExpect)
		frozen = db.SymbolNames(best)
		if len(frozen) > 0 {
			_ = e.database.SetShadowLiveSymbols(indicator, frozen)
		}
	}
	for _, f := range frozen {
		if strings.EqualFold(f, symbol) {
			return score, true
		}
		if strings.HasPrefix(strings.ToUpper(symbol), strings.ToUpper(f)) ||
			strings.HasPrefix(strings.ToUpper(f), strings.ToUpper(symbol)) {
			return score, true
		}
	}
	return score, false
}

// DemoteShadowIndicator removes live/candidate back toward lab.
func (e *Engine) DemoteShadowIndicator(indicator, to string) (map[string]any, error) {
	if e.database == nil {
		return nil, errDBNotReady
	}
	indicator = shadowlabNormalize(indicator)
	if indicator == "" {
		return nil, errBadIndicator
	}
	_ = e.database.EnsureShadowIndicator(indicator, shadowlab.StatusLab)
	cur := e.database.GetShadowStatus(indicator)
	if to == "" {
		switch cur {
		case shadowlab.StatusLive:
			to = shadowlab.StatusCandidate
		case shadowlab.StatusCandidate:
			to = shadowlab.StatusLab
		default:
			to = shadowlab.StatusLab
		}
	}
	if to != shadowlab.StatusLab && to != shadowlab.StatusCandidate {
		return nil, errShadow("demote target must be lab|candidate")
	}
	if cur == shadowlab.StatusLab && to == shadowlab.StatusLab {
		return map[string]any{"ok": true, "indicator": indicator, "status": to, "note": "already lab"}, nil
	}
	note := "demoted from " + cur + " → " + to
	if to == shadowlab.StatusLab {
		note += " · cleared live TP/SL freeze"
		if err := e.database.MarkShadowDemoted(indicator, to, note); err != nil {
			return nil, err
		}
	} else {
		if err := e.database.MarkShadowDemoted(indicator, to, note); err != nil {
			return nil, err
		}
	}
	e.alert("lab", "Demoted "+indicator+" → "+to, note)
	return map[string]any{
		"ok": true, "indicator": indicator, "from": cur, "status": to,
		"label_th": shadowlab.IndicatorLabelTH(indicator), "note": note,
	}, nil
}

// PromoteShadowIndicator moves lab/candidate → next stage (or force live).
func (e *Engine) PromoteShadowIndicator(indicator, to string) (map[string]any, error) {
	return e.PromoteShadowIndicatorForce(indicator, to, false)
}

// PromoteShadowIndicatorForce same as promote; force=true bypasses demote cooldown.
func (e *Engine) PromoteShadowIndicatorForce(indicator, to string, force bool) (map[string]any, error) {
	if e.database == nil {
		return nil, errDBNotReady
	}
	indicator = shadowlabNormalize(indicator)
	if indicator == "" {
		return nil, errBadIndicator
	}
	_ = e.database.EnsureShadowIndicator(indicator, shadowlab.StatusLab)
	cur := e.database.GetShadowStatus(indicator)
	st := e.GetSettings()
	if to == "" {
		switch cur {
		case shadowlab.StatusLab:
			to = shadowlab.StatusCandidate
		case shadowlab.StatusCandidate:
			to = shadowlab.StatusLive
		default:
			to = shadowlab.StatusLive
		}
	}
	if to != shadowlab.StatusLab && to != shadowlab.StatusCandidate && to != shadowlab.StatusLive {
		return nil, errBadStatus
	}
	if to == shadowlab.StatusLive || to == shadowlab.StatusCandidate {
		left := e.database.DemoteCooldownLeftH(indicator, st.ShadowDemoteCooldownH)
		if left > 0 {
			if !force {
				return nil, errShadow(fmt.Sprintf("เพิ่ง demote — รออีก %.1f ชม. (หรือ force=1 เพื่อบังคับ)", left))
			}
			_ = e.database.ClearShadowDemotedAt(indicator)
			e.consolef("warn", "lab", "force promote %s (ข้าม demote cool)", indicator)
		}
	}
	if to == shadowlab.StatusLive {
		liveN := len(e.database.ListLiveShadowIndicators())
		maxLive := st.ShadowMaxLive
		if maxLive <= 0 {
			maxLive = 3
		}
		already := cur == shadowlab.StatusLive
		if !already && liveN >= maxLive {
			return nil, errShadow(fmt.Sprintf("max live systems reached (%d) — demote one first", maxLive))
		}
		if !force {
			if okWF, why := e.walkForwardGateOK(st, ml.FamilyIndicator); !okWF {
				return nil, errShadow("walk-forward gate: " + why + " — train ก่อน หรือ force=1")
			}
		}
		// cost-aware / +EV + FDR gate (force still allowed for manual override)
		netFloor := e.promoteNetFloor(st)
		cfg := e.shadowCfg(st)
		stats := e.shadowGateStats(st, cfg, netFloor)
		var polExp, polHit float64
		var polN, polWins int
		found := false
		for _, s := range stats {
			if s.Indicator == indicator {
				polExp, polHit, polN, polWins, found = s.ExpectBps, s.HitRate, s.PolicyN, s.Wins, true
				if polN == 0 {
					polN, polWins = s.Closed, s.Wins
				}
				break
			}
		}
		if found && polExp <= netFloor && !force {
			return nil, errShadow(fmt.Sprintf(
				"recent policy expect=%.1f ≤ net floor=%.1f (n=%d, window=%dd) — ยังไม่ promote live (หรือ force=1)",
				polExp, netFloor, polN, st.ShadowScoreRecentDays))
		}
		if found && !force {
			if okSig, whySig := e.shadowPromoteSigOK(st, polN, polWins, polExp, polHit, netFloor); !okSig {
				return nil, errShadow(fmt.Sprintf(
					"promote FDR/trial gate: %s (exp=%.1f hit=%.0f%% n=%d) — หรือ force=1",
					whySig, polExp, polHit*100, polN))
			}
		}
	}
	note := "promoted from " + cur
	liveExit, pst := e.database.BestShadowExit(indicator, 12)
	if liveExit.OK {
		_ = e.database.SetShadowLiveExit(indicator, liveExit)
		note = fmt.Sprintf("%s · freeze TP/SL from lab profile=%s tp=%.1f sl=%.1f bps (expect=%.1f n=%d)",
			note, liveExit.Profile, liveExit.TPBps, liveExit.SLBps, pst.ExpectBps, pst.N)
	} else {
		// fallback mid profile for system style
		cfg := e.shadowCfg(e.GetSettings())
		profs := shadowlab.ProfilesFor(indicator, 12, cfg)
		for _, p := range profs {
			if p.Name == "mid" {
				liveExit = db.ShadowLiveExit{Profile: p.Name, TPBps: p.TPBps, SLBps: p.SLBps, HoldMin: p.MaxHoldMin, OK: true}
				_ = e.database.SetShadowLiveExit(indicator, liveExit)
				note += " · freeze fallback mid profile tp/sl"
				break
			}
		}
	}
	liveSyms := []string{}
	if to == shadowlab.StatusLive || to == shadowlab.StatusCandidate {
		liveSyms = e.freezeBestSymbols(indicator)
		if len(liveSyms) > 0 {
			note += " · best pairs: " + strings.Join(liveSyms, ", ")
		}
	}
	if err := e.database.SetShadowStatus(indicator, to, note); err != nil {
		return nil, err
	}
	e.alert("lab", "Promoted "+indicator+" → "+to, note)
	e.consolef("ok", "lab", "promote %s → %s", indicator, to)
	out := map[string]any{
		"ok": true, "indicator": indicator, "from": cur, "status": to,
		"label_th": shadowlab.IndicatorLabelTH(indicator), "note": note,
		"live_symbols": liveSyms,
	}
	if liveExit.OK {
		out["live_exit"] = liveExit
	}
	return out, nil
}

func shadowlabNormalize(id string) string {
	for _, x := range shadowlab.AllIndicators() {
		if x == id {
			return x
		}
	}
	return ""
}

func (e *Engine) noteShadowActivity(opened []shadowlab.OpenPos, closed []shadowlab.ClosedTrade) {
	if len(opened) == 0 && len(closed) == 0 {
		return
	}
	now := time.Now()
	e.shadowActMu.Lock()
	defer e.shadowActMu.Unlock()
	if e.shadowActAt == nil {
		e.shadowActAt = map[string]time.Time{}
	}
	for _, o := range opened {
		if o.Indicator != "" {
			e.shadowActAt[o.Indicator] = now
		}
	}
	for _, c := range closed {
		if c.Indicator != "" {
			e.shadowActAt[c.Indicator] = now
		}
	}
}

func (e *Engine) shadowRecentlyActive(indicator string, within time.Duration) bool {
	if indicator == "" || within <= 0 {
		return false
	}
	e.shadowActMu.Lock()
	defer e.shadowActMu.Unlock()
	at, ok := e.shadowActAt[indicator]
	if !ok {
		return false
	}
	return time.Since(at) <= within
}

func labRowLight(status string, promotable, demoteSug bool, openN int, recent, backfilling bool) (light, labelTH string) {
	openNote := ""
	if openN > 0 {
		openNote = fmt.Sprintf(" · open %d", openN)
	}
	// bright busy: real open/close burst or backfill
	if recent {
		return "busy", "เพิ่งเปิด/ปิดไม้" + openNote
	}
	if backfilling {
		return "busy", "backfill กำลังรัน" + openNote
	}
	switch status {
	case shadowlab.StatusLive:
		if demoteSug {
			return "warn", "live · อ่อน ควร demote" + openNote
		}
		return "live", "live · ใช้งานจริง" + openNote
	case shadowlab.StatusCandidate:
		return "candidate", "candidate · รอ promote" + openNote
	default:
		if promotable {
			return "ready", "lab · พร้อม promote" + openNote
		}
		// soft pulse while shadow legs are sitting — alive, not "กำลังจำลอง"
		if openN > 0 {
			return "active", "lab · เก็บสถิติ" + openNote
		}
		return "lab", "lab · เก็บสถิติ"
	}
}

var (
	errDBNotReady   = errShadow("db not ready")
	errBadIndicator = errShadow("unknown indicator")
	errBadStatus    = errShadow("status must be lab|candidate|live")
)

type shadowErr string

func (e shadowErr) Error() string { return string(e) }
func errShadow(s string) error    { return shadowErr(s) }
