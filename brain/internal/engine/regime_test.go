package engine

import "testing"

func TestDetectRegimeMeanRevert(t *testing.T) {
	// alternating signs → negative lag1 acf
	r := make([]float64, 60)
	for i := range r {
		if i%2 == 0 {
			r[i] = 0.001
		} else {
			r[i] = -0.001
		}
	}
	returns := map[string][]float64{"EURUSD": r, "GBPUSD": append([]float64{}, r...)}
	snap := DetectRegime(returns, 48, 1.6, 0.05, 0.01)
	if snap.Label != RegimeMeanRevert && snap.Label != RegimeMixed {
		t.Fatalf("expected MR/mixed, got %s (%s)", snap.Label, snap.Explain)
	}
}

func TestDetectRegimeTrend(t *testing.T) {
	r := make([]float64, 60)
	for i := range r {
		r[i] = 0.0015 // persistent drift
	}
	returns := map[string][]float64{"EURUSD": r, "USDJPY": append([]float64{}, r...)}
	snap := DetectRegime(returns, 48, 1.2, 0.15, 0.01)
	if snap.Label != RegimeTrend && snap.Label != RegimeMixed {
		t.Fatalf("expected trend/mixed, got %s (%s)", snap.Label, snap.Explain)
	}
}

func TestRegimeAllowsStrategy(t *testing.T) {
	ok, _ := regimeAllowsStrategy(RegimeTrend, "stat_arb")
	if ok {
		t.Fatal("trend should block pairs")
	}
	ok, _ = regimeAllowsStrategy(RegimeMeanRevert, "session_breakout")
	if ok {
		t.Fatal("MR should block breakout")
	}
	ok, _ = regimeAllowsStrategy(RegimeMixed, "stat_arb")
	if !ok {
		t.Fatal("mixed should allow pairs")
	}
}
