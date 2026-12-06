package statsig

import "testing"

func TestTrialAwareExpectFloor(t *testing.T) {
	base := 0.5
	f1 := TrialAwareExpectFloor(base, 1, 1)
	if f1 != base {
		t.Fatalf("n=1 should keep base, got %v", f1)
	}
	f10 := TrialAwareExpectFloor(base, 10, 1)
	f100 := TrialAwareExpectFloor(base, 100, 1)
	if !(f10 > base && f100 > f10) {
		t.Fatalf("floor should rise with trials: base=%v f10=%v f100=%v", base, f10, f100)
	}
}

func TestBonferroniPass(t *testing.T) {
	if !BonferroniPass(0.01, 1, 0.05) {
		t.Fatal("single trial p=0.01 should pass alpha=0.05")
	}
	if BonferroniPass(0.01, 10, 0.05) {
		t.Fatal("p=0.01 should fail Bonferroni with 10 trials at 0.05")
	}
}

func TestBHPass(t *testing.T) {
	ps := []float64{0.001, 0.01, 0.04, 0.20}
	ok := BHPass(ps, 0.10)
	if !ok[0] || !ok[1] {
		t.Fatalf("strong signals should pass BH: %v", ok)
	}
	if ok[3] {
		t.Fatalf("weak p=0.20 should not pass: %v", ok)
	}
}

func TestPromoteOK(t *testing.T) {
	ok, why := PromoteOK(100, 60, 2.0, 0.60, 80, 0.52, 0.25, 3, true, 0.10, 1.0, 12)
	if !ok {
		t.Fatalf("strong book should promote: %s", why)
	}
	ok, why = PromoteOK(20, 11, 0.1, 0.55, 80, 0.52, 0.25, 20, true, 0.05, 1.0, 12)
	if ok {
		t.Fatalf("weak/small n should fail, got ok why=%s", why)
	}
	// many trials raise EV floor
	ok, why = PromoteOK(100, 55, 0.6, 0.55, 80, 0.52, 0.25, 50, true, 0.10, 1.0, 12)
	if ok {
		t.Fatalf("marginal edge with many trials should fail floor: %s", why)
	}
}
