package engine

import (
	"fmt"
	"math"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/statsig"
)

// walkForwardGateOK requires a fresh passed walk-forward for family (or overall).
// Paper mode always passes. When RequireWalkForward is off, always passes.
func (e *Engine) walkForwardGateOK(st Settings, family string) (bool, string) {
	if !st.RequireWalkForward {
		return true, ""
	}
	wf := e.LastWalkForward()
	passed, _ := wf["passed"].(bool)
	atStr, _ := wf["at"].(string)
	if atStr == "" {
		return false, "walk_forward_missing"
	}
	at, err := time.Parse(time.RFC3339, atStr)
	if err != nil {
		return false, "walk_forward_bad_ts"
	}
	maxAgeH := st.WalkForwardMaxAgeH
	if maxAgeH <= 0 {
		maxAgeH = 168
	}
	if time.Since(at).Hours() > maxAgeH {
		return false, fmt.Sprintf("walk_forward_stale_%.0fh", time.Since(at).Hours())
	}
	famOK := func(name string) (found, ok bool) {
		if by, okM := wf["family_passed"].(map[string]bool); okM {
			v, ok2 := by[name]
			return ok2, v
		}
		if byAny, okM := wf["family_passed"].(map[string]any); okM {
			v, ok2 := byAny[name]
			okB, _ := v.(bool)
			return ok2, okB
		}
		return false, false
	}
	if family != "" {
		// Indicator lab umbrella → any style family pass is enough.
		if family == ml.FamilyIndicator {
			for _, fam := range []string{ml.FamilyIndicatorMR, ml.FamilyIndicatorTrend, ml.FamilyIndicatorBreak} {
				if found, ok := famOK(fam); found && ok {
					return true, ""
				}
			}
		}
		if found, ok := famOK(family); found {
			if !ok {
				return false, "walk_forward_family_fail:" + family
			}
			return true, ""
		}
	}
	if !passed {
		return false, "walk_forward_not_passed"
	}
	return true, ""
}

// enrichWalkForwardResult stamps passed / family_passed / at for live gates.
// Per-family pass uses minTest, but sparse families (test_n < minTest) use a
// softer floor of 5 so thin books are not permanently blocked.
func enrichWalkForwardResult(res ml.WalkForwardResult, minHit float64, minTest int) map[string]any {
	if minHit <= 0 {
		minHit = 0.52
	}
	if minTest <= 0 {
		minTest = 12
	}
	famPass := map[string]bool{}
	for fam, fr := range res.ByFamily {
		need := minTest
		if fr.TestN > 0 && fr.TestN < minTest {
			need = 5 // sparse family: still require a tiny OOS set
		}
		famPass[fam] = fr.OK && fr.HitRate >= minHit && fr.TestN >= need
	}
	// Aggregate pass is independent of any single thin family failing.
	passed := res.OK && res.HitRate >= minHit && res.TestN >= minTest
	return map[string]any{
		"ok": res.OK, "passed": passed, "train_n": res.TrainN, "test_n": res.TestN,
		"train_updates": res.TrainUpdates, "hit_rate": res.HitRate,
		"avg_conf": res.AvgConf, "folds": res.Folds, "note": res.Note,
		"by_family": res.ByFamily, "family_passed": famPass,
		"min_hit": minHit, "min_test": minTest,
		"at": time.Now().UTC().Format(time.RFC3339),
	}
}

// pairsRecentStat returns recent-window paper expectancy for a pair key.
func (e *Engine) pairsRecentStat(key string, st Settings) db.PairsLabPaperStat {
	if e.database == nil {
		return db.PairsLabPaperStat{Key: key}
	}
	days := st.PairsScoreRecentDays
	if days <= 0 {
		days = 14
	}
	return e.database.PairsLabPaperStatRecentFor(key, days)
}

// pairsLiveEVOK: live/real entries require recent paper EV above cost-aware floor.
func (e *Engine) pairsLiveEVOK(key string, st Settings) (bool, string, db.PairsLabPaperStat) {
	ps := e.pairsRecentStat(key, st)
	if !st.PairsLiveRequireEV {
		return true, "", ps
	}
	minN := st.PairsLabMinN
	if minN <= 0 {
		minN = 8
	}
	floor := st.PairsLiveMinExpectBps
	// profit_bps already net of lab CostBps — still require +buffer (conservative slip)
	if st.ShadowPromoteNetCost && floor < 0.25 {
		floor = 0.25
	}
	nTrials := 1
	if e.database != nil {
		all := e.database.PairsLabPaperStatsRecent(st.PairsScoreRecentDays, 1, 0, -1e9)
		if len(all) > nTrials {
			nTrials = len(all)
		}
	}
	hitMin := st.PairsPromoteHit
	if hitMin <= 0 {
		hitMin = 0.48
	}
	alpha := st.PromoteFDRAlpha
	if alpha <= 0 {
		alpha = 0.10
	}
	k := st.PromoteTrialFloorK
	if k <= 0 {
		k = 0.75
	}
	ok, why := statsig.PromoteOK(ps.N, ps.Wins, ps.ExpectBps, ps.HitRate,
		float64(minN), hitMin, floor, nTrials, st.PromoteFDR, alpha, k, 12)
	if !ok {
		return false, fmt.Sprintf("pairs_ev_gate %s: %s (recent n=%d exp=%.2f hit=%.0f%% floor≈%.2f trials=%d)",
			key, why, ps.N, ps.ExpectBps, ps.HitRate*100, statsig.TrialAwareExpectFloor(floor, nTrials, k), nTrials), ps
	}
	return true, "", ps
}

// shadowPromoteSigOK applies trial-aware FDR to a shadow indicator scoreboard.
func (e *Engine) shadowPromoteSigOK(st Settings, n, wins int, expect, hit float64, expectFloor float64) (bool, string) {
	minN := st.ShadowPromoteMinN
	if minN <= 0 {
		minN = 80
	}
	hitMin := st.ShadowPromoteHit
	if hitMin <= 0 {
		hitMin = 0.52
	}
	nTrials := 1
	if e.database != nil {
		nTrials = e.database.CountShadowIndicators()
		if nTrials < 1 {
			nTrials = 1
		}
	}
	alpha := st.PromoteFDRAlpha
	if alpha <= 0 {
		alpha = 0.10
	}
	k := st.PromoteTrialFloorK
	if k <= 0 {
		k = 1.0
	}
	sd := math.Max(st.ShadowTPBps, st.ShadowSLBps)
	if sd < 8 {
		sd = 12
	}
	return statsig.PromoteOK(n, wins, expect, hit, float64(minN), hitMin, expectFloor,
		nTrials, st.PromoteFDR, alpha, k, sd)
}

// CurrentRegime recomputes regime from in-memory returns (cheap).
func (e *Engine) CurrentRegime(st Settings) RegimeSnapshot {
	rets := e.mem.GetReturns()
	return DetectRegime(rets, st.RegimeLookback, st.RegimeTrendT, st.RegimeMRACF, st.RegimeHighVol)
}

func familyForStrategy(strategy string) string {
	switch strings.ToLower(strategy) {
	case "stat_arb", "triangular_arb":
		return ml.FamilyMRArb
	case "session_breakout", "news_fade":
		return ml.FamilyDirectional
	default:
		if strings.HasPrefix(strings.ToLower(strategy), "shadow_") {
			return ml.FamilyIndicator
		}
		return ""
	}
}
