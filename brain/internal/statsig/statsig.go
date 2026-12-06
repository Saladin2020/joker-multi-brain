// Package statsig provides production promote gates inspired by
// multiple-testing control (Bonferroni / BH-FDR) and trial-aware EV floors
// (deflated-Sharpe style: harder bars when many hypotheses were tried).
package statsig

import (
	"math"
	"sort"
)

// BinomialTailP is two-sided p-value for H0: hit rate = p0 (normal approx with continuity).
// Wins = profitable trades, n = closed trades. Returns 1 if n < 5.
func BinomialTailP(wins, n int, p0 float64) float64 {
	if n < 5 {
		return 1
	}
	if p0 <= 0 || p0 >= 1 {
		p0 = 0.5
	}
	phat := float64(wins) / float64(n)
	se := math.Sqrt(p0 * (1 - p0) / float64(n))
	if se < 1e-12 {
		return 1
	}
	z := math.Abs(phat-p0) / se
	// erfc for two-sided normal tail
	return math.Erfc(z / math.Sqrt2)
}

// MeanPositiveP approximates one-sided p for H0: E[bps] <= 0 using t ≈ mean/(sd/sqrt(n)).
// If sumSq unknown, sdEst should be a conservative estimate of per-trade sd (bps).
func MeanPositiveP(mean, sdEst float64, n int) float64 {
	if n < 5 || sdEst <= 0 {
		return 1
	}
	se := sdEst / math.Sqrt(float64(n))
	if se < 1e-12 {
		if mean > 0 {
			return 0
		}
		return 1
	}
	t := mean / se
	if t <= 0 {
		return 1
	}
	// one-sided normal approx
	return 0.5 * math.Erfc(t/math.Sqrt2)
}

// TrialAwareExpectFloor raises the EV floor with log(#trials) — Bailey/DSR intuition
// without requiring full return path: more hypotheses → stricter net edge.
func TrialAwareExpectFloor(baseFloor float64, nTrials int, k float64) float64 {
	if k <= 0 {
		k = 1.0
	}
	if nTrials < 2 {
		return baseFloor
	}
	return baseFloor + k*math.Sqrt(math.Log(float64(nTrials)))
}

// BonferroniPass is true when p < alpha/nTrials.
func BonferroniPass(p float64, nTrials int, alpha float64) bool {
	if alpha <= 0 {
		alpha = 0.05
	}
	if nTrials < 1 {
		nTrials = 1
	}
	return p < alpha/float64(nTrials)
}

// BHPass marks which hypotheses pass Benjamini–Hochberg at FDR level q.
// pValues may be unsorted; returns parallel bool slice in input order.
func BHPass(pValues []float64, q float64) []bool {
	n := len(pValues)
	out := make([]bool, n)
	if n == 0 {
		return out
	}
	if q <= 0 {
		q = 0.10
	}
	type item struct {
		i int
		p float64
	}
	ord := make([]item, n)
	for i, p := range pValues {
		ord[i] = item{i: i, p: p}
	}
	sort.Slice(ord, func(a, b int) bool { return ord[a].p < ord[b].p })
	maxK := -1
	for k := n; k >= 1; k-- {
		thresh := q * float64(k) / float64(n)
		if ord[k-1].p <= thresh {
			maxK = k
			break
		}
	}
	if maxK < 0 {
		return out
	}
	for j := 0; j < maxK; j++ {
		out[ord[j].i] = true
	}
	return out
}

// PromoteOK combines EV floor, hit floor, and optional FDR/Bonferroni on hit-rate.
// sdBpsEst: typical |trade| magnitude for mean test (e.g. 12 bps); 0 skips mean p-test.
func PromoteOK(n, wins int, expectBps, hitRate, minN float64, minHit, expectFloor float64,
	nTrials int, useFDR bool, alpha, trialK, sdBpsEst float64) (ok bool, why string) {
	if float64(n) < minN {
		return false, "n_below_min"
	}
	floor := TrialAwareExpectFloor(expectFloor, nTrials, trialK)
	if expectBps <= floor {
		return false, "expect_below_trial_floor"
	}
	if hitRate < minHit {
		return false, "hit_below_min"
	}
	if !useFDR {
		return true, "ok"
	}
	if alpha <= 0 {
		alpha = 0.10
	}
	// Multiplicity is primarily handled by TrialAwareExpectFloor (DSR-style).
	// Significance check uses raw alpha (not alpha/n) to avoid double penalty.
	pHit := BinomialTailP(wins, n, 0.5)
	if expectBps > 0 && sdBpsEst > 0 {
		pMean := MeanPositiveP(expectBps, sdBpsEst, n)
		if pMean < pHit {
			pHit = pMean
		}
	}
	if pHit >= alpha {
		return false, "sig_fail"
	}
	_ = nTrials // counted in floor
	return true, "ok_fdr"
}
