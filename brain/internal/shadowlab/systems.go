package shadowlab

import (
	"fmt"
	"math"

	"joker/brain/internal/ml"
)

// Popular shadow systems (single + combo) — dual-side lab.
const (
	IndRSI           = "rsi_ob_os"
	IndEMA           = "ema_cross"
	IndSTO           = "sto_ob_os"
	IndMACD          = "macd_cross"
	IndMACDRSI       = "macd_rsi"
	IndBollBounce    = "boll_bounce"
	IndBollBreak     = "boll_break"
	IndEMARSI        = "ema_rsi"
	IndStoRSI        = "sto_rsi"
	IndRSIIchimoku   = "rsi_ichimoku"
	IndIchiTK        = "ichi_tk_cross"
	IndIchiCloud     = "ichi_cloud_break"
	IndMARibbon      = "ma_ribbon"
	IndDonchian      = "donchian_break"
	IndCCI           = "cci_ob_os"
	IndWilliams      = "williams_r"
	IndEMAMACD       = "ema_macd"
	IndRSIBoll       = "rsi_boll"
	IndTripleEMA     = "triple_ema"
	IndMomentumROC   = "momentum_roc"
)

type systemMeta struct {
	ID      string
	LabelTH string
}

var systemCatalog = []systemMeta{
	{IndRSI, "RSI oversold/overbought"},
	{IndEMA, "EMA9×EMA21 cross"},
	{IndSTO, "Stochastic extreme"},
	{IndMACD, "MACD line×signal cross"},
	{IndMACDRSI, "MACD cross + RSI confirm"},
	{IndBollBounce, "Bollinger band bounce"},
	{IndBollBreak, "Bollinger breakout"},
	{IndEMARSI, "EMA50 trend + RSI pullback"},
	{IndStoRSI, "Stochastic RSI"},
	{IndRSIIchimoku, "RSI + Ichimoku cloud"},
	{IndIchiTK, "Ichimoku Tenkan×Kijun"},
	{IndIchiCloud, "Ichimoku cloud break"},
	{IndMARibbon, "MA ribbon EMA8/21/55"},
	{IndDonchian, "Donchian channel break"},
	{IndCCI, "CCI overbought/oversold"},
	{IndWilliams, "Williams %R"},
	{IndEMAMACD, "EMA200 bias + MACD"},
	{IndRSIBoll, "RSI + Bollinger"},
	{IndTripleEMA, "Triple EMA 12/26/50"},
	{IndMomentumROC, "Momentum / ROC"},
}

// AllIndicators lists every shadow system id.
func AllIndicators() []string {
	out := make([]string, len(systemCatalog))
	for i, s := range systemCatalog {
		out[i] = s.ID
	}
	return out
}

func IndicatorLabelTH(id string) string {
	for _, s := range systemCatalog {
		if s.ID == id {
			return s.LabelTH
		}
	}
	return id
}

type snap struct {
	closes                          []float64
	last, prev                      float64
	rsi, sto, stochRSI              float64
	ema9, ema21, ema50, ema200      []float64
	ema8, ema55                     []float64
	ema12, ema26, ema50s            []float64
	macd, macdSig, macdHist         float64
	macdLine, macdSignal            []float64
	bbMid, bbUp, bbLo               float64
	ichi                            Ichimoku
	cci, willR, roc                 float64
	donHi, donLo                    float64
	ret, mom, rangePos              float64
	base                            ml.Features
}

func buildSnap(closes []float64, spreadNorm, sessionH, newsNear float64) snap {
	s := snap{closes: closes}
	n := len(closes)
	s.last = closes[n-1]
	if n >= 2 {
		s.prev = closes[n-2]
	}
	s.rsi = RSI(closes, 14)
	s.sto = Stochastic(closes, 14)
	s.stochRSI = StochRSI(closes, 14)
	s.ema9 = EMASeries(closes, 9)
	s.ema21 = EMASeries(closes, 21)
	s.ema50 = EMASeries(closes, 50)
	s.ema200 = EMASeries(closes, 200)
	s.ema8 = EMASeries(closes, 8)
	s.ema55 = EMASeries(closes, 55)
	s.ema12 = EMASeries(closes, 12)
	s.ema26 = EMASeries(closes, 26)
	s.ema50s = s.ema50
	s.macdLine, s.macdSignal = MACDSeries(closes, 12, 26, 9)
	if len(s.macdLine) > 0 {
		s.macd = s.macdLine[n-1]
		s.macdSig = s.macdSignal[n-1]
		s.macdHist = s.macd - s.macdSig
	}
	s.bbMid, s.bbUp, s.bbLo = Bollinger(closes, 20, 2)
	s.ichi = CalcIchimoku(closes)
	s.cci = CCI(closes, 20)
	s.willR = WilliamsR(closes, 14)
	s.roc = ROC(closes, 12)
	s.donHi, s.donLo, _ = highestLowest(closes[:n-1], 20) // prior window break
	atr := ATRProxy(closes, 14)
	if s.prev > 0 {
		s.ret = (s.last - s.prev) / s.prev
	}
	s.mom = clamp(math.Abs(s.ret)*400, 0, 1)
	if atr > 0 && s.last > 0 {
		s.rangePos = clamp(s.ret/(atr/s.last+1e-9), -2, 2)
	}
	atrBps := 0.0
	if s.last > 0 && atr > 0 {
		atrBps = (atr / s.last) * 10000
	}
	macdH := clamp(s.macdHist/(s.last*0.0005+1e-12), -2, 2)
	s.base = ml.Features{
		Ret: s.ret, Spread: spreadNorm, SessionH: sessionH, NewsNear: newsNear,
		Momentum: s.mom, RangePos: s.rangePos, HoldCost: spreadNorm * 0.5,
		RSI: (s.rsi - 50) / 50, Sto: (s.sto - 50) / 50, MacdH: macdH, AtrBps: atrBps / 20,
	}
	return s
}

func (s snap) feat(surprise, momBoost, rangeBoost float64) ml.Features {
	f := s.base
	f.Surprise = surprise
	if momBoost != 0 {
		f.Momentum = clamp(f.Momentum+momBoost, 0, 1)
	}
	if rangeBoost != 0 {
		f.RangePos = clamp(f.RangePos+rangeBoost, -2, 2)
	}
	return f
}

func add(out *[]SignalEvent, id, symbol, side, reason string, f ml.Features) {
	*out = append(*out, SignalEvent{Indicator: id, Symbol: symbol, Side: side, Reason: reason, Feat: f})
}

// DetectSignals evaluates all catalog systems on the latest bar.
func DetectSignals(closes []float64, symbol string, spreadNorm, sessionH, newsNear float64) []SignalEvent {
	if len(closes) < 80 {
		return nil
	}
	s := buildSnap(closes, spreadNorm, sessionH, newsNear)
	var out []SignalEvent
	n := len(closes)

	// 1) RSI
	if s.rsi <= 30 {
		add(&out, IndRSI, symbol, "buy", fmt.Sprintf("RSI=%.1f oversold", s.rsi), s.feat((30-s.rsi)/30, 0, 0))
	} else if s.rsi >= 70 {
		add(&out, IndRSI, symbol, "sell", fmt.Sprintf("RSI=%.1f overbought", s.rsi), s.feat((s.rsi-70)/30, 0, 0))
	}

	// 2) EMA 9/21 cross
	if len(s.ema9) >= 2 && len(s.ema21) >= 2 {
		pd := s.ema9[n-2] - s.ema21[n-2]
		cd := s.ema9[n-1] - s.ema21[n-1]
		if crossedUp(pd, cd) {
			add(&out, IndEMA, symbol, "buy", "EMA9 crossed above EMA21", s.feat(0.2, 0.2, 0))
		} else if crossedDown(pd, cd) {
			add(&out, IndEMA, symbol, "sell", "EMA9 crossed below EMA21", s.feat(0.2, 0.2, 0))
		}
	}

	// 3) Stochastic
	if s.sto <= 20 {
		add(&out, IndSTO, symbol, "buy", fmt.Sprintf("Sto%%K=%.1f OS", s.sto), s.feat(0.15, 0, -0.3))
	} else if s.sto >= 80 {
		add(&out, IndSTO, symbol, "sell", fmt.Sprintf("Sto%%K=%.1f OB", s.sto), s.feat(0.15, 0, 0.3))
	}

	// 4) MACD cross
	if len(s.macdLine) >= 2 {
		pd := s.macdLine[n-2] - s.macdSignal[n-2]
		cd := s.macdLine[n-1] - s.macdSignal[n-1]
		if crossedUp(pd, cd) {
			add(&out, IndMACD, symbol, "buy", "MACD crossed above signal", s.feat(0.25, 0.25, 0))
		} else if crossedDown(pd, cd) {
			add(&out, IndMACD, symbol, "sell", "MACD crossed below signal", s.feat(0.25, 0.25, 0))
		}
		// 5) MACD + RSI confirm
		if crossedUp(pd, cd) && s.rsi < 60 {
			add(&out, IndMACDRSI, symbol, "buy", fmt.Sprintf("MACD↑ + RSI=%.0f confirm", s.rsi), s.feat(0.35, 0.2, 0))
		} else if crossedDown(pd, cd) && s.rsi > 40 {
			add(&out, IndMACDRSI, symbol, "sell", fmt.Sprintf("MACD↓ + RSI=%.0f confirm", s.rsi), s.feat(0.35, 0.2, 0))
		}
	}

	// 6) Bollinger bounce
	if s.bbUp > 0 && s.bbLo > 0 && n >= 2 {
		if s.prev <= s.bbLo && s.last > s.bbLo {
			add(&out, IndBollBounce, symbol, "buy", "bounce off lower Bollinger", s.feat(0.3, 0, -0.4))
		} else if s.prev >= s.bbUp && s.last < s.bbUp {
			add(&out, IndBollBounce, symbol, "sell", "bounce off upper Bollinger", s.feat(0.3, 0, 0.4))
		}
		// 7) Bollinger break
		if s.prev < s.bbUp && s.last > s.bbUp {
			add(&out, IndBollBreak, symbol, "buy", "break above upper Bollinger", s.feat(0.4, 0.3, 0.5))
		} else if s.prev > s.bbLo && s.last < s.bbLo {
			add(&out, IndBollBreak, symbol, "sell", "break below lower Bollinger", s.feat(0.4, 0.3, -0.5))
		}
	}

	// 8) EMA50 trend + RSI pullback
	if len(s.ema50) > 0 {
		e50 := s.ema50[n-1]
		if s.last > e50 && s.rsi <= 40 {
			add(&out, IndEMARSI, symbol, "buy", fmt.Sprintf("above EMA50 + RSI=%.0f pullback", s.rsi), s.feat(0.25, 0.1, -0.2))
		} else if s.last < e50 && s.rsi >= 60 {
			add(&out, IndEMARSI, symbol, "sell", fmt.Sprintf("below EMA50 + RSI=%.0f pullback", s.rsi), s.feat(0.25, 0.1, 0.2))
		}
	}

	// 9) Stoch RSI
	if s.stochRSI <= 20 {
		add(&out, IndStoRSI, symbol, "buy", fmt.Sprintf("StochRSI=%.1f OS", s.stochRSI), s.feat(0.2, 0, -0.3))
	} else if s.stochRSI >= 80 {
		add(&out, IndStoRSI, symbol, "sell", fmt.Sprintf("StochRSI=%.1f OB", s.stochRSI), s.feat(0.2, 0, 0.3))
	}

	// 10) RSI + Ichimoku cloud
	ic := s.ichi
	if ic.CloudTop > 0 {
		aboveCloud := s.last > ic.CloudTop
		belowCloud := s.last < ic.CloudBot
		if s.rsi <= 35 && aboveCloud {
			add(&out, IndRSIIchimoku, symbol, "buy", fmt.Sprintf("RSI=%.0f OS + above cloud", s.rsi), s.feat(0.4, 0.15, -0.2))
		} else if s.rsi >= 65 && belowCloud {
			add(&out, IndRSIIchimoku, symbol, "sell", fmt.Sprintf("RSI=%.0f OB + below cloud", s.rsi), s.feat(0.4, 0.15, 0.2))
		} else if s.rsi <= 30 && belowCloud {
			add(&out, IndRSIIchimoku, symbol, "buy", fmt.Sprintf("RSI=%.0f OS + below cloud (counter)", s.rsi), s.feat(0.35, 0.1, -0.3))
		} else if s.rsi >= 70 && aboveCloud {
			add(&out, IndRSIIchimoku, symbol, "sell", fmt.Sprintf("RSI=%.0f OB + above cloud (counter)", s.rsi), s.feat(0.35, 0.1, 0.3))
		}
	}

	// 11) Ichimoku TK cross
	if ic.Tenkan > 0 && ic.Kijun > 0 {
		pd := ic.PrevTenkan - ic.PrevKijun
		cd := ic.Tenkan - ic.Kijun
		if crossedUp(pd, cd) {
			add(&out, IndIchiTK, symbol, "buy", "Tenkan crossed above Kijun", s.feat(0.3, 0.2, 0))
		} else if crossedDown(pd, cd) {
			add(&out, IndIchiTK, symbol, "sell", "Tenkan crossed below Kijun", s.feat(0.3, 0.2, 0))
		}
	}

	// 12) Ichimoku cloud break
	if ic.CloudTop > 0 && n >= 2 {
		prevAbove := s.prev > ic.CloudTop
		prevBelow := s.prev < ic.CloudBot
		if !prevAbove && s.last > ic.CloudTop {
			add(&out, IndIchiCloud, symbol, "buy", "price broke above cloud", s.feat(0.45, 0.3, 0.4))
		} else if !prevBelow && s.last < ic.CloudBot {
			add(&out, IndIchiCloud, symbol, "sell", "price broke below cloud", s.feat(0.45, 0.3, -0.4))
		}
	}

	// 13) MA ribbon
	if len(s.ema8) >= 2 && len(s.ema21) >= 2 && len(s.ema55) >= 2 {
		bull := s.ema8[n-1] > s.ema21[n-1] && s.ema21[n-1] > s.ema55[n-1]
		bear := s.ema8[n-1] < s.ema21[n-1] && s.ema21[n-1] < s.ema55[n-1]
		pbull := s.ema8[n-2] > s.ema21[n-2] && s.ema21[n-2] > s.ema55[n-2]
		pbear := s.ema8[n-2] < s.ema21[n-2] && s.ema21[n-2] < s.ema55[n-2]
		if bull && !pbull {
			add(&out, IndMARibbon, symbol, "buy", "MA ribbon flipped bullish 8>21>55", s.feat(0.35, 0.25, 0))
		} else if bear && !pbear {
			add(&out, IndMARibbon, symbol, "sell", "MA ribbon flipped bearish 8<21<55", s.feat(0.35, 0.25, 0))
		}
	}

	// 14) Donchian break (20)
	if s.donHi > 0 && s.donLo > 0 {
		if s.last > s.donHi {
			add(&out, IndDonchian, symbol, "buy", "Donchian 20 high break", s.feat(0.4, 0.35, 0.5))
		} else if s.last < s.donLo {
			add(&out, IndDonchian, symbol, "sell", "Donchian 20 low break", s.feat(0.4, 0.35, -0.5))
		}
	}

	// 15) CCI
	if s.cci <= -100 {
		add(&out, IndCCI, symbol, "buy", fmt.Sprintf("CCI=%.0f OS", s.cci), s.feat(0.25, 0, -0.3))
	} else if s.cci >= 100 {
		add(&out, IndCCI, symbol, "sell", fmt.Sprintf("CCI=%.0f OB", s.cci), s.feat(0.25, 0, 0.3))
	}

	// 16) Williams %R
	if s.willR <= -80 {
		add(&out, IndWilliams, symbol, "buy", fmt.Sprintf("Williams%%R=%.0f OS", s.willR), s.feat(0.2, 0, -0.25))
	} else if s.willR >= -20 {
		add(&out, IndWilliams, symbol, "sell", fmt.Sprintf("Williams%%R=%.0f OB", s.willR), s.feat(0.2, 0, 0.25))
	}

	// 17) EMA200 bias + MACD cross
	if len(s.ema200) > 0 && len(s.macdLine) >= 2 {
		e200 := s.ema200[n-1]
		pd := s.macdLine[n-2] - s.macdSignal[n-2]
		cd := s.macdLine[n-1] - s.macdSignal[n-1]
		if s.last > e200 && crossedUp(pd, cd) {
			add(&out, IndEMAMACD, symbol, "buy", "above EMA200 + MACD↑", s.feat(0.4, 0.3, 0.2))
		} else if s.last < e200 && crossedDown(pd, cd) {
			add(&out, IndEMAMACD, symbol, "sell", "below EMA200 + MACD↓", s.feat(0.4, 0.3, -0.2))
		}
	}

	// 18) RSI + Bollinger
	if s.bbLo > 0 {
		if s.rsi <= 35 && s.last <= s.bbLo*1.002 {
			add(&out, IndRSIBoll, symbol, "buy", fmt.Sprintf("RSI=%.0f + lower band", s.rsi), s.feat(0.35, 0.1, -0.4))
		} else if s.rsi >= 65 && s.last >= s.bbUp*0.998 {
			add(&out, IndRSIBoll, symbol, "sell", fmt.Sprintf("RSI=%.0f + upper band", s.rsi), s.feat(0.35, 0.1, 0.4))
		}
	}

	// 19) Triple EMA 12/26/50 stack flip
	if len(s.ema12) >= 2 && len(s.ema26) >= 2 && len(s.ema50s) >= 2 {
		bull := s.ema12[n-1] > s.ema26[n-1] && s.ema26[n-1] > s.ema50s[n-1]
		bear := s.ema12[n-1] < s.ema26[n-1] && s.ema26[n-1] < s.ema50s[n-1]
		pbull := s.ema12[n-2] > s.ema26[n-2] && s.ema26[n-2] > s.ema50s[n-2]
		pbear := s.ema12[n-2] < s.ema26[n-2] && s.ema26[n-2] < s.ema50s[n-2]
		if bull && !pbull {
			add(&out, IndTripleEMA, symbol, "buy", "triple EMA bullish 12>26>50", s.feat(0.3, 0.25, 0))
		} else if bear && !pbear {
			add(&out, IndTripleEMA, symbol, "sell", "triple EMA bearish 12<26<50", s.feat(0.3, 0.25, 0))
		}
	}

	// 20) Momentum ROC
	if s.roc >= 0.15 {
		add(&out, IndMomentumROC, symbol, "buy", fmt.Sprintf("ROC=%.2f%% thrust up", s.roc), s.feat(0.3, 0.4, 0.3))
	} else if s.roc <= -0.15 {
		add(&out, IndMomentumROC, symbol, "sell", fmt.Sprintf("ROC=%.2f%% thrust down", s.roc), s.feat(0.3, 0.4, -0.3))
	}

	return out
}
