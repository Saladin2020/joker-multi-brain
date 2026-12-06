package ml

import (
	"encoding/json"
	"math"
)

// ToMap exports features for signal / DB JSON.
func ToMap(f Features) map[string]float64 {
	return map[string]float64{
		"zscore": f.ZScore, "corr_break": f.CorrBreak, "arb_bps": f.ArbBps,
		"ret": f.Ret, "news_near": f.NewsNear, "spread": f.Spread,
		"momentum": f.Momentum, "range_pos": f.RangePos, "surprise": f.Surprise,
		"hold_cost": f.HoldCost, "session_h": f.SessionH,
		"rsi": f.RSI, "sto": f.Sto, "macd_h": f.MacdH, "atr_bps": f.AtrBps,
	}
}

// FromMap rebuilds Features (missing keys stay 0).
func FromMap(m map[string]float64) Features {
	if m == nil {
		return Features{}
	}
	return Features{
		ZScore: m["zscore"], CorrBreak: m["corr_break"], ArbBps: m["arb_bps"],
		Ret: m["ret"], NewsNear: m["news_near"], Spread: m["spread"],
		Momentum: m["momentum"], RangePos: m["range_pos"], Surprise: m["surprise"],
		HoldCost: m["hold_cost"], SessionH: m["session_h"],
		RSI: m["rsi"], Sto: m["sto"], MacdH: m["macd_h"], AtrBps: m["atr_bps"],
	}
}

func MarshalFeatures(f Features) string {
	b, err := json.Marshal(ToMap(f))
	if err != nil {
		return ""
	}
	return string(b)
}

func UnmarshalFeatures(raw string) (Features, bool) {
	raw = trimSpace(raw)
	if raw == "" || raw == "{}" {
		return Features{}, false
	}
	var m map[string]float64
	if json.Unmarshal([]byte(raw), &m) != nil || len(m) == 0 {
		return Features{}, false
	}
	return FromMap(m), true
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\n' || s[0] == '\t' || s[0] == '\r') {
		s = s[1:]
	}
	for len(s) > 0 {
		c := s[len(s)-1]
		if c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// EffectiveLR shrinks learning rate as sample count grows, but keeps a higher
// floor so fresh (good) evidence can still overwrite accumulated bad weights.
func EffectiveLR(base float64, samples int) float64 {
	if base <= 0 {
		base = 0.03
	}
	eff := base / (1.0 + float64(samples)/800.0)
	floor := base * 0.28
	if eff < floor {
		eff = floor
	}
	return eff
}

// AgeScaledLR softens learning from older trades (half-life ~10d).
// History is never deleted — old rows just move weights less.
// Beyond maxAgeDays the caller should skip the update entirely.
func AgeScaledLR(base float64, ageDays float64) float64 {
	if base <= 0 {
		base = 0.03
	}
	if ageDays <= 1 {
		return base
	}
	scale := math.Exp(-math.Ln2 * ageDays / 10.0)
	if scale < 0.12 {
		scale = 0.12
	}
	return base * scale
}

// RecencyLearnOK is false when a trade is too old to move weights.
// Keeps DB history; stops old bad from re-poisoning the model on replay.
func RecencyLearnOK(ageDays float64, maxAgeDays float64) bool {
	if maxAgeDays <= 0 {
		maxAgeDays = 28
	}
	return ageDays <= maxAgeDays
}

const weightClamp = 2.5

func clampWeight(v float64) float64 {
	if v > weightClamp {
		return weightClamp
	}
	if v < -weightClamp {
		return -weightClamp
	}
	return v
}
