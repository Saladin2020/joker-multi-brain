package ml

import (
	"fmt"
	"math"
	"strings"
	"sync"
)

const (
	FamilyMRArb            = "mr_arb"             // pairs + triangular
	FamilyDirectional      = "directional"        // breakout + news fade
	FamilyIndicator        = "indicator_lab"      // legacy umbrella (maps → style families)
	FamilyIndicatorMR      = "indicator_mr"       // mean-revert shadows
	FamilyIndicatorTrend   = "indicator_trend"    // trend / hybrid shadows
	FamilyIndicatorBreak   = "indicator_break"    // breakout shadows
)

// StubModel holds per-family logistic filters.
type StubModel struct {
	mu       sync.RWMutex
	families map[string]*familyState
}

type familyState struct {
	weights   map[string]float64
	bias      float64
	trainedAt string
	samples   int
}

func newFamily(name string, weights map[string]float64, bias float64) *familyState {
	w := map[string]float64{}
	for k, v := range weights {
		w[k] = v
	}
	return &familyState{weights: w, bias: bias, trainedAt: "builtin-" + name}
}

func indicatorWeights() map[string]float64 {
	return map[string]float64{
		"ret": 0.20, "range_pos": 0.25, "surprise": 0.20,
		"momentum": 0.20, "session_h": 0.08, "spread": -0.28,
		"news_near": -0.12, "hold_cost": -0.10,
		"rsi": 0.35, "sto": 0.25, "macd_h": 0.30, "atr_bps": -0.15,
	}
}

func NewStub() *StubModel {
	iw := indicatorWeights()
	return &StubModel{
		families: map[string]*familyState{
			FamilyMRArb: newFamily(FamilyMRArb, map[string]float64{
				"zscore": 0.35, "corr_break": 0.25, "arb_bps": 0.15,
				"ret": 0.10, "news_near": -0.80, "spread": -0.20,
				"momentum": -0.25, "hold_cost": -0.15,
			}, -0.10),
			FamilyDirectional: newFamily(FamilyDirectional, map[string]float64{
				"ret": 0.35, "range_pos": 0.40, "surprise": 0.45,
				"news_near": 0.20, "spread": -0.25, "hold_cost": -0.10,
				"session_h": 0.05, "momentum": 0.20,
			}, -0.15),
			FamilyIndicator:      newFamily(FamilyIndicator, iw, -0.12),
			FamilyIndicatorMR:    newFamily(FamilyIndicatorMR, iw, -0.10),
			FamilyIndicatorTrend: newFamily(FamilyIndicatorTrend, iw, -0.12),
			FamilyIndicatorBreak: newFamily(FamilyIndicatorBreak, iw, -0.14),
		},
	}
}

type Features struct {
	ZScore    float64
	CorrBreak float64
	ArbBps    float64
	Ret       float64
	NewsNear  float64
	Spread    float64
	// Extended (family-specific; unused stay 0)
	Momentum  float64 // |ret| against mean-revert or breakout impulse
	RangePos  float64 // -1..+1 position vs session range / ATR proxy
	Surprise  float64 // news actual vs forecast signed surprise
	HoldCost  float64 // swap/carry cost proxy 0..1
	SessionH  float64 // UTC hour / 24
	// Indicator-specific (normalized)
	RSI    float64 // (rsi-50)/50 → -1..+1
	Sto    float64 // (sto-50)/50
	MacdH  float64 // macd hist scaled ≈ -1..+1
	AtrBps float64 // ATR in bps / 20 (soft 0..~2)
}

type Prediction struct {
	PLong      float64  `json:"p_long"`
	PFlat      float64  `json:"p_flat"`
	PShort     float64  `json:"p_short"`
	Confidence float64  `json:"confidence"`
	Label      string   `json:"label"`
	Explain    []string `json:"explain"`
	Model      string   `json:"model"`
	Family     string   `json:"family,omitempty"`
}

func sigmoid(x float64) float64 {
	return 1 / (1 + math.Exp(-x))
}

func (m *StubModel) ensureFamilyLocked(name string) *familyState {
	if name == "" {
		name = FamilyMRArb
	}
	// legacy umbrella → trend bucket for scoring if empty
	if name == FamilyIndicator {
		if f := m.families[FamilyIndicator]; f != nil {
			return f
		}
		name = FamilyIndicatorTrend
	}
	f := m.families[name]
	if f == nil {
		f = newFamily(name, indicatorWeights(), -0.12)
		m.families[name] = f
	}
	return f
}

func (m *StubModel) familyLocked(name string) *familyState {
	return m.ensureFamilyLocked(name)
}

func scoreFamily(f *familyState, feat Features) float64 {
	return f.bias +
		f.weights["zscore"]*feat.ZScore +
		f.weights["corr_break"]*feat.CorrBreak +
		f.weights["arb_bps"]*(feat.ArbBps/10.0) +
		f.weights["ret"]*feat.Ret*100 +
		f.weights["news_near"]*feat.NewsNear +
		f.weights["spread"]*feat.Spread +
		f.weights["momentum"]*feat.Momentum +
		f.weights["range_pos"]*feat.RangePos +
		f.weights["surprise"]*feat.Surprise +
		f.weights["hold_cost"]*feat.HoldCost +
		f.weights["session_h"]*feat.SessionH +
		f.weights["rsi"]*feat.RSI +
		f.weights["sto"]*feat.Sto +
		f.weights["macd_h"]*feat.MacdH +
		f.weights["atr_bps"]*feat.AtrBps
}

func (m *StubModel) Predict(feat Features) Prediction {
	return m.PredictFor(FamilyMRArb, feat)
}

func (m *StubModel) PredictFor(family string, feat Features) Prediction {
	m.mu.RLock()
	defer m.mu.RUnlock()
	fs := m.familyLocked(family)
	score := scoreFamily(fs, feat)

	pLong := sigmoid(score)
	pShort := sigmoid(-score)
	sum := pLong + pShort + 0.35
	pLong /= sum
	pShort /= sum
	pFlat := 1 - pLong - pShort
	if pFlat < 0 {
		pFlat = 0
	}

	label := "flat"
	conf := pFlat
	if pLong >= pShort && pLong >= pFlat {
		label = "long"
		conf = pLong
	} else if pShort > pLong && pShort >= pFlat {
		label = "short"
		conf = pShort
	}

	explain := []string{
		"model=" + fs.trainedAt + " family=" + family,
		"logit_score≈" + trim(score),
		fmt.Sprintf("features: rsi=%.2f sto=%.2f macd=%.2f atr=%.2f mom=%.2f",
			feat.RSI, feat.Sto, feat.MacdH, feat.AtrBps, feat.Momentum),
	}

	return Prediction{
		PLong: pLong, PFlat: pFlat, PShort: pShort,
		Confidence: conf, Label: label, Explain: explain,
		Model: fs.trainedAt, Family: family,
	}
}

func (m *StubModel) OnlineUpdate(feat Features, label float64, lr float64) {
	m.OnlineUpdateFor(FamilyMRArb, feat, label, lr)
}

func (m *StubModel) OnlineUpdateFor(family string, feat Features, label float64, lr float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fs := m.familyLocked(family)
	if fs == nil {
		return
	}
	lrEff := EffectiveLR(lr, fs.samples)
	pred := sigmoid(scoreFamily(fs, feat))
	target := (label + 1) / 2
	err := target - pred
	// Stronger decay as the book grows so bad mass cannot outrun new evidence.
	decayK := 0.035
	if fs.samples > 50000 {
		decayK = 0.05
	}
	l2 := 1.0 - lrEff*decayK
	if l2 < 0.92 {
		l2 = 0.92
	}
	upd := func(key string, x float64) {
		w := fs.weights[key]*l2 + lrEff*err*x
		fs.weights[key] = clampWeight(w)
	}
	upd("zscore", feat.ZScore)
	upd("corr_break", feat.CorrBreak)
	upd("arb_bps", feat.ArbBps/10.0)
	upd("ret", feat.Ret*100)
	upd("news_near", feat.NewsNear)
	upd("spread", feat.Spread)
	upd("momentum", feat.Momentum)
	upd("range_pos", feat.RangePos)
	upd("surprise", feat.Surprise)
	upd("hold_cost", feat.HoldCost)
	upd("session_h", feat.SessionH)
	upd("rsi", feat.RSI)
	upd("sto", feat.Sto)
	upd("macd_h", feat.MacdH)
	upd("atr_bps", feat.AtrBps)
	fs.bias = clampWeight(fs.bias*l2 + lrEff*err)
	fs.samples++
	fs.trainedAt = "online-" + family
}

// FamilyForIndicator maps shadow system id → style ML family.
func FamilyForIndicator(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.TrimPrefix(id, "shadow_")
	switch id {
	case "rsi_ob_os", "sto_ob_os", "sto_rsi", "cci_ob_os", "williams_r", "boll_bounce", "rsi_boll":
		return FamilyIndicatorMR
	case "boll_break", "donchian_break", "ichi_cloud_break", "momentum_roc":
		return FamilyIndicatorBreak
	case "ema_cross", "macd_cross", "ma_ribbon", "triple_ema", "ema_macd", "ichi_tk_cross",
		"macd_rsi", "ema_rsi", "rsi_ichimoku":
		return FamilyIndicatorTrend
	default:
		if strings.Contains(id, "boll_break") || strings.Contains(id, "donch") || strings.Contains(id, "break") {
			return FamilyIndicatorBreak
		}
		if strings.Contains(id, "rsi") || strings.Contains(id, "sto") || strings.Contains(id, "cci") || strings.Contains(id, "williams") {
			return FamilyIndicatorMR
		}
		return FamilyIndicatorTrend
	}
}

func FamilyForStrategy(strategy string) string {
	s := strings.ToLower(strategy)
	if strings.HasPrefix(s, "shadow_") || strings.Contains(s, "indicator") {
		return FamilyForIndicator(s)
	}
	if strings.Contains(s, "rsi") || strings.Contains(s, "ema") || strings.Contains(s, "sto") ||
		strings.Contains(s, "macd") || strings.Contains(s, "boll") || strings.Contains(s, "ichi") ||
		strings.Contains(s, "donchian") || strings.Contains(s, "cci") || strings.Contains(s, "williams") ||
		strings.Contains(s, "ribbon") || strings.Contains(s, "momentum") || strings.Contains(s, "triple") {
		return FamilyForIndicator(s)
	}
	if strings.Contains(s, "breakout") || strings.Contains(s, "news_fade") {
		return FamilyDirectional
	}
	return FamilyMRArb
}

func (m *StubModel) Info() map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]any{"families": map[string]any{}}
	fam := out["families"].(map[string]any)
	total := 0
	for name, fs := range m.families {
		w := map[string]float64{}
		for k, v := range fs.weights {
			w[k] = v
		}
		fam[name] = map[string]any{
			"model": fs.trainedAt, "samples": fs.samples, "weights": w, "bias": fs.bias,
		}
		total += fs.samples
		if name == FamilyMRArb {
			out["model"] = fs.trainedAt
			out["samples"] = fs.samples
			out["weights"] = w
			out["bias"] = fs.bias
		}
	}
	out["note"] = "multi-family logistic · mr_arb + directional + indicator_mr/trend/break"
	out["samples_total"] = total
	return out
}

func trim(v float64) string {
	return fmt.Sprintf("%.4f", v)
}
