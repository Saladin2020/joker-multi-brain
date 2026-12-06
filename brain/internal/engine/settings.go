package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"joker/brain/internal/alert"
	"joker/brain/internal/store"
)

func alertConfigFromSettings(s Settings) alert.Config {
	return alert.Config{
		Enabled:        s.AlertEnabled,
		DiscordWebhook: s.DiscordWebhook,
		TelegramToken:  s.TelegramToken,
		TelegramChatID: s.TelegramChatID,
	}
}

// Settings is the web-editable parameter set (JSON friendly).
type Settings struct {
	MinArbBps       float64 `json:"min_arb_bps"`
	CorrLookback    int     `json:"corr_lookback"`
	CorrBaseline    float64 `json:"corr_baseline"`
	CorrBreakDelta  float64 `json:"corr_break_delta"`
	ZEnter          float64 `json:"z_enter"`
	ZExit           float64 `json:"z_exit"`
	ArbExitBps      float64 `json:"arb_exit_bps"`
	ExitMinProfit   float64 `json:"exit_min_profit"` // soft exit (z/edge) needs basket net ≥ this
	BasketMaxLoss   float64 `json:"basket_max_loss"` // hard close when net ≤ -this (0=off)
	NewsWindowMin   float64 `json:"news_window_min"`
	MinMLConfidence float64 `json:"min_ml_confidence"`
	AllowTrade      bool    `json:"allow_trade"`
	PaperMode       bool    `json:"paper_mode"` // shadow: log would-trade, EA does not open
	MaxHoldMinutes  float64 `json:"max_hold_minutes"`
	EvalMs          int     `json:"eval_ms"`
	EntryCooldownSec int `json:"entry_cooldown_sec"`
	StaleMarketSec   int `json:"stale_market_sec"`

	// Entry cost gates
	MaxEntrySpreadPts   float64 `json:"max_entry_spread_pts"`    // skip if any leg spread > this
	EntryCostBufferBps  float64 `json:"entry_cost_buffer_bps"`   // require edge ≥ cost + buffer

	// Strategy family toggles (1–5)
	EnableTriangle     bool `json:"enable_triangle"`
	EnableStatArb      bool `json:"enable_stat_arb"`
	EnableBreakout     bool `json:"enable_breakout"`
	EnableNewsFade     bool `json:"enable_news_fade"`
	EnableMomentumGate bool `json:"enable_momentum_gate"`
	EnableCarryFilter  bool `json:"enable_carry_filter"`

	// Per-family ML confidence
	ConfStatArb   float64 `json:"conf_stat_arb"`
	ConfTriangle  float64 `json:"conf_triangle"`
	ConfBreakout  float64 `json:"conf_breakout"`
	ConfNewsFade  float64 `json:"conf_news_fade"`
	MomentumMax   float64 `json:"momentum_max"`    // block pairs if against-move ≥ this (0–1)
	CarryMaxSwap  float64 `json:"carry_max_swap"`   // block if swap < -this

	// Breakout
	BreakoutATRMult   float64 `json:"breakout_atr_mult"`
	BreakoutSLPoints  int     `json:"breakout_sl_points"`
	BreakoutTPPoints  int     `json:"breakout_tp_points"`
	BreakoutHoldMin   float64 `json:"breakout_hold_min"`

	// News fade
	NewsFadeAfterMin  float64 `json:"news_fade_after_min"`
	NewsFadeWithinMin float64 `json:"news_fade_within_min"`
	NewsFadeSLPoints  int     `json:"news_fade_sl_points"`
	NewsFadeTPPoints  int     `json:"news_fade_tp_points"`
	NewsFadeHoldMin   float64 `json:"news_fade_hold_min"`

	// Sessions (UTC) — none checked = allow all
	SessionAsia   bool `json:"session_asia"`
	SessionLondon bool `json:"session_london"`
	SessionNY     bool `json:"session_ny"`

	// News sizing: blackout | reduce
	NewsMode     string  `json:"news_mode"`
	NewsLotScale float64 `json:"news_lot_scale"`

	// Trade management
	BEProfit      float64 `json:"be_profit"`
	PartialProfit float64 `json:"partial_profit"`
	PartialPct    float64 `json:"partial_pct"`
	TrailStart    float64 `json:"trail_start"`
	TrailPoints   float64 `json:"trail_points"`

	// Backtest
	BacktestCostBps float64 `json:"backtest_cost_bps"`

	// Indicator Shadow Lab (RSI/EMA/Sto — dual-side, no real orders)
	EnableShadowLab     bool    `json:"enable_shadow_lab"`
	ShadowCostBps       float64 `json:"shadow_cost_bps"`
	ShadowTPBps         float64 `json:"shadow_tp_bps"`
	ShadowSLBps         float64 `json:"shadow_sl_bps"`
	ShadowMaxHoldMin    float64 `json:"shadow_max_hold_min"`
	ShadowCooldownSec  int     `json:"shadow_cooldown_sec"`
	ShadowPromoteMinN   int     `json:"shadow_promote_min_n"`
	ShadowPromoteHit    float64 `json:"shadow_promote_hit"`
	ShadowPromoteExpect float64 `json:"shadow_promote_expect_bps"`
	ShadowMaxLive       int     `json:"shadow_max_live"`            // max concurrent live systems
	ShadowRiskScale     float64 `json:"shadow_risk_scale"`          // lot scale for promoted entries
	ShadowEntryCooldown int     `json:"shadow_entry_cooldown_sec"`  // entry cooldown override
	ConfIndicator       float64 `json:"conf_indicator"`             // ML conf for live shadow
	ShadowAutoDemote    bool    `json:"shadow_auto_demote"`
	ShadowDemoteHit     float64 `json:"shadow_demote_hit"`          // demote if hit below this
	ShadowDemoteExpect  float64 `json:"shadow_demote_expect_bps"`   // or expect below this
	ShadowDemoteMinN    int     `json:"shadow_demote_min_n"`        // harder than promote (need more evidence)
	ShadowDemoteCooldownH float64 `json:"shadow_demote_cooldown_h"` // hysteresis before re-promote
	ShadowDemoteGraceH  float64 `json:"shadow_demote_grace_h"`      // after promote, no demote for this long
	ShadowDemoteStrikes int     `json:"shadow_demote_strikes"`      // consecutive bad gate checks before demote
	ShadowDemoteRecentDays int  `json:"shadow_demote_recent_days"`  // demote window (≥ promote window)
	ShadowLearnMaxAgeDays  int  `json:"shadow_learn_max_age_days"`  // older trades: keep in DB, skip weight update
	ShadowLearnBiasOnly bool    `json:"shadow_learn_bias_only"`     // if true: skip counter-bias (default false = learn both)
	ShadowLearnBestProf bool    `json:"shadow_learn_best_profile"`  // learn mid/best profile only
	ShadowLearnLR       float64 `json:"shadow_learn_lr"`
	ShadowRequireBiasAlign bool `json:"shadow_require_bias_align"` // if true: live side must match setup
	ShadowFilterSymbols bool    `json:"shadow_filter_symbols"`     // live only on frozen/best pairs
	ShadowSymbolMinN    int     `json:"shadow_symbol_min_n"`
	ShadowSymbolTopK    int     `json:"shadow_symbol_top_k"`
	ShadowBackfill      bool    `json:"shadow_backfill"`           // replay history.json on restart/gap
	ShadowBackfillBars  int     `json:"shadow_backfill_bars"`      // max M5 bars to walk per symbol
	ShadowPriorityFirst bool    `json:"shadow_priority_first"`     // try promoted lab before pairs
	ShadowLiveMinExpect float64 `json:"shadow_live_min_expect_bps"` // skip live systems at/under this policy expect
	ShadowSymbolMinExpect float64 `json:"shadow_symbol_min_expect_bps"` // freeze/allow pairs only if expect > this
	ShadowPromoteNetCost bool   `json:"shadow_promote_net_cost"`   // require expect > cost+buffer to promote
	// ShadowScoreRecentDays: promote/demote/live rank use this window only.
	// Full history stays in DB (no fake delete). 0 → default 14.
	ShadowScoreRecentDays int `json:"shadow_score_recent_days"`

	// Strategy risk throttles
	StatArbRiskScale      float64 `json:"stat_arb_risk_scale"`       // lot scale for pairs (1=full)
	StatArbAdaptGate      bool    `json:"stat_arb_adapt_gate"`       // auto-tune conf/risk from recent PnL
	StatArbLearnLR        float64 `json:"stat_arb_learn_lr"`         // base online LR for pairs closes
	PairsLabFilter        bool    `json:"pairs_lab_filter"`          // live entries only on promoted pairs
	PairsLabAuto          bool    `json:"pairs_lab_auto"`            // auto refresh live list from +EV
	PairsLabMinN          int     `json:"pairs_lab_min_n"`
	PairsLabMinExpect     float64 `json:"pairs_lab_min_avg_profit"`  // min avg $ per matched basket
	PairsLabTopK          int     `json:"pairs_lab_top_k"`
	// Production research gates (regime / costs / multiple-testing / walk-forward)
	PairsScoreRecentDays  int     `json:"pairs_score_recent_days"`   // recent window for pairs EV (0→14)
	PairsLiveMinExpectBps float64 `json:"pairs_live_min_expect_bps"` // recent net EV floor after lab costs
	PairsLiveRequireEV    bool    `json:"pairs_live_require_ev"`     // block live pairs without recent +EV
	PairsPromoteHit       float64 `json:"pairs_promote_hit"`
	EnableRegimeGate      bool    `json:"enable_regime_gate"`        // MR vs trend routing
	RegimeLookback        int     `json:"regime_lookback"`
	RegimeTrendT          float64 `json:"regime_trend_t"`
	RegimeMRACF           float64 `json:"regime_mr_acf"`
	RegimeHighVol         float64 `json:"regime_high_vol"`
	PromoteFDR            bool    `json:"promote_fdr"`               // trial-aware Bonferroni/FDR promote
	PromoteFDRAlpha       float64 `json:"promote_fdr_alpha"`
	PromoteTrialFloorK    float64 `json:"promote_trial_floor_k"`     // expect += k*sqrt(log n_trials)
	RequireWalkForward    bool    `json:"require_walk_forward"`      // live needs fresh WF pass
	WalkForwardMinHit     float64 `json:"walk_forward_min_hit"`
	WalkForwardMaxAgeH    float64 `json:"walk_forward_max_age_h"`
	BrainEnforceDailyHalt bool    `json:"brain_enforce_daily_halt"`  // block new entries on daily loss / heat
	StratDailyLossUSD     float64 `json:"strat_daily_loss_usd"`      // per-strategy daily loss budget (0=off)

	// Alerts
	AlertEnabled      bool    `json:"alert_enabled"`
	AlertDrawdownPct  float64 `json:"alert_drawdown_pct"`  // floating DD from peak equity
	AlertEODHourLocal int     `json:"alert_eod_hour_local"` // local hour 0–23 for daily summary
	DiscordWebhook    string  `json:"discord_webhook"`
	TelegramToken     string  `json:"telegram_token"`
	TelegramChatID    string  `json:"telegram_chat_id"`

	// Mirrored to EA via settings.json
	EAMinConfidence  float64 `json:"ea_min_confidence"`
	EAMaxSpreadPts   int     `json:"ea_max_spread_points"`
	EARiskPercent    float64 `json:"ea_risk_percent"`
	EAMaxDailyLoss   float64 `json:"ea_max_daily_loss_pct"`
	EAMaxHeatPct     float64 `json:"ea_max_heat_pct"`
	EAAllowTrading   bool    `json:"ea_allow_trading"`
	EAAllowBasket    bool    `json:"ea_allow_basket"`
	EAAllowTestTrade bool    `json:"ea_allow_test_trade"`
}

func DefaultSettings() Settings {
	return Settings{
		MinArbBps: 3, CorrLookback: 40, CorrBaseline: 0.85, CorrBreakDelta: 0.20,
		ZEnter: 2, ZExit: 0.5, ArbExitBps: 1.2, ExitMinProfit: 0, BasketMaxLoss: 25,
		NewsWindowMin: 30, MinMLConfidence: 0.55,
		AllowTrade: true, PaperMode: true, MaxHoldMinutes: 180, EvalMs: 2000,
		EntryCooldownSec: 180, StaleMarketSec: 30,
		MaxEntrySpreadPts: 40, EntryCostBufferBps: 1.5,
		EnableTriangle: true, EnableStatArb: true, EnableBreakout: true, // pairs = primary book
		EnableNewsFade: true, EnableMomentumGate: true, EnableCarryFilter: true,
		ConfStatArb: 0.55, ConfTriangle: 0.50, ConfBreakout: 0.58, ConfNewsFade: 0.52,
		MomentumMax: 0.35, CarryMaxSwap: 5,
		BreakoutATRMult: 1.2, BreakoutSLPoints: 350, BreakoutTPPoints: 500, BreakoutHoldMin: 120,
		NewsFadeAfterMin: 5, NewsFadeWithinMin: 90, NewsFadeSLPoints: 300, NewsFadeTPPoints: 400, NewsFadeHoldMin: 60,
		SessionAsia: true, SessionLondon: true, SessionNY: true,
		NewsMode: "reduce", NewsLotScale: 0.35,
		BEProfit: 5, PartialProfit: 12, PartialPct: 0.5,
		TrailStart: 8, TrailPoints: 150,
		BacktestCostBps: 2.5,
		EnableShadowLab: true, ShadowCostBps: 2.5, ShadowTPBps: 18, ShadowSLBps: 14,
		ShadowMaxHoldMin: 90, ShadowCooldownSec: 300,
		ShadowPromoteMinN: 80, ShadowPromoteHit: 0.52, ShadowPromoteExpect: 0,
		ShadowMaxLive: 2, ShadowRiskScale: 0.5, ShadowEntryCooldown: 240,
		ConfIndicator: 0.45, ShadowAutoDemote: true, // 0.60 was nearly unreachable for indicator softmax+flat floor
		ShadowDemoteHit: 0.45, ShadowDemoteExpect: -0.5, ShadowDemoteMinN: 120,
		ShadowDemoteCooldownH: 12, ShadowDemoteGraceH: 24, ShadowDemoteStrikes: 3,
		ShadowDemoteRecentDays: 21, ShadowLearnMaxAgeDays: 28,
		ShadowLearnBiasOnly: false, ShadowLearnBestProf: true,
		ShadowLearnLR: 0.015, ShadowRequireBiasAlign: false,
		ShadowFilterSymbols: true, ShadowSymbolMinN: 20, ShadowSymbolTopK: 3,
		ShadowBackfill: true, ShadowBackfillBars: 240,
		ShadowPriorityFirst: false, ShadowLiveMinExpect: 0, ShadowSymbolMinExpect: 0,
		ShadowPromoteNetCost: true, ShadowScoreRecentDays: 14,
		StatArbRiskScale: 1.0, StatArbAdaptGate: true, StatArbLearnLR: 0.045,
		PairsLabFilter: true, PairsLabAuto: true, PairsLabMinN: 8,
		PairsLabMinExpect: 0, PairsLabTopK: 3,
		PairsScoreRecentDays: 14, PairsLiveMinExpectBps: 0.5, PairsLiveRequireEV: true,
		PairsPromoteHit: 0.48,
		EnableRegimeGate: true, RegimeLookback: 48, RegimeTrendT: 1.6, RegimeMRACF: 0.08, RegimeHighVol: 0.0025,
		PromoteFDR: true, PromoteFDRAlpha: 0.10, PromoteTrialFloorK: 0.85,
		RequireWalkForward: true, WalkForwardMinHit: 0.52, WalkForwardMaxAgeH: 168,
		BrainEnforceDailyHalt: true, StratDailyLossUSD: 40,
		AlertEnabled: false, AlertDrawdownPct: 2.0, AlertEODHourLocal: 22,
		EAMinConfidence: 0.55, EAMaxSpreadPts: 40, EARiskPercent: 0.5,
		EAMaxDailyLoss: 2, EAMaxHeatPct: 5, EAAllowTrading: true,
		EAAllowBasket: true, EAAllowTestTrade: true,
	}
}

func (e *Engine) settingsMu() *sync.Mutex {
	return &e.cfgMu
}

func (e *Engine) GetSettings() Settings {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	return e.settings
}

func (e *Engine) ApplySettings(s Settings) error {
	s = sanitizeSettings(s)
	e.cfgMu.Lock()
	e.settings = s
	e.cfg.MinArbBps = s.MinArbBps
	e.cfg.CorrLookback = s.CorrLookback
	e.cfg.CorrBaseline = s.CorrBaseline
	e.cfg.CorrBreakDelta = s.CorrBreakDelta
	e.cfg.ZEnter = s.ZEnter
	e.cfg.ZExit = s.ZExit
	e.cfg.ArbExitBps = s.ArbExitBps
	e.cfg.NewsWindowMin = s.NewsWindowMin
	e.cfg.MinMLConfidence = s.MinMLConfidence
	e.cfg.AllowTrade = s.AllowTrade
	e.cfg.MaxHoldMinutes = s.MaxHoldMinutes
	e.cfg.EntryCooldownSec = s.EntryCooldownSec
	e.cfg.StaleMarketSec = s.StaleMarketSec
	if s.EvalMs > 0 {
		e.cfg.EvalEvery = time.Duration(s.EvalMs) * time.Millisecond
	}
	path := e.settingsPath
	ipc := e.cfg.Paths
	alerter := e.alerter
	e.cfgMu.Unlock()

	if alerter != nil {
		alerter.Update(alertConfigFromSettings(s))
	}

	if path != "" {
		if err := saveSettingsFile(path, s); err != nil {
			return err
		}
	}
	// EA-readable copy
	_ = saveSettingsFile(filepath.Join(ipc.DataDir, "settings.json"), s)
	return nil
}

func (e *Engine) LoadSettingsFile(path string) error {
	e.settingsPath = path
	b, err := os.ReadFile(path)
	if err != nil {
		s := DefaultSettings()
		e.settings = s
		_ = e.ApplySettings(s)
		return err
	}
	var s Settings
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	return e.ApplySettings(s)
}

func sanitizeSettings(s Settings) Settings {
	d := DefaultSettings()
	// Single source: confidence + allow_trade drive both Brain and EA gates
	if s.MinMLConfidence > 0 {
		s.EAMinConfidence = s.MinMLConfidence
	}
	s.EAAllowTrading = s.AllowTrade
	if s.MinArbBps <= 0 {
		s.MinArbBps = d.MinArbBps
	}
	if s.CorrLookback < 5 {
		s.CorrLookback = d.CorrLookback
	}
	if s.ZEnter <= 0 {
		s.ZEnter = d.ZEnter
	}
	if s.ZExit <= 0 {
		s.ZExit = d.ZExit
	}
	if s.ArbExitBps <= 0 {
		s.ArbExitBps = d.ArbExitBps
	}
	if s.NewsWindowMin < 0 {
		s.NewsWindowMin = 0
	}
	if s.MinMLConfidence <= 0 {
		s.MinMLConfidence = d.MinMLConfidence
	}
	if s.MaxHoldMinutes <= 0 {
		s.MaxHoldMinutes = d.MaxHoldMinutes
	}
	if s.EvalMs < 500 {
		s.EvalMs = 2000
	}
	// 0 = unset/legacy settings.json → default; use 1 for near-instant re-entry
	if s.EntryCooldownSec <= 0 {
		s.EntryCooldownSec = d.EntryCooldownSec
	}
	if s.StaleMarketSec <= 0 {
		s.StaleMarketSec = d.StaleMarketSec
	}
	if s.EAMinConfidence <= 0 {
		s.EAMinConfidence = s.MinMLConfidence
		if s.EAMinConfidence <= 0 {
			s.EAMinConfidence = d.EAMinConfidence
		}
	}
	if s.EAMaxSpreadPts <= 0 {
		s.EAMaxSpreadPts = 40
	}
	if s.EARiskPercent <= 0 {
		s.EARiskPercent = 0.5
	}
	if s.CorrBaseline <= 0 {
		s.CorrBaseline = d.CorrBaseline
	}
	if s.CorrBreakDelta <= 0 {
		s.CorrBreakDelta = d.CorrBreakDelta
	}
	if s.NewsMode != "blackout" && s.NewsMode != "reduce" {
		s.NewsMode = d.NewsMode
	}
	if s.NewsLotScale <= 0 || s.NewsLotScale > 1 {
		s.NewsLotScale = d.NewsLotScale
	}
	if s.PartialPct <= 0 || s.PartialPct > 1 {
		s.PartialPct = d.PartialPct
	}
	if s.BacktestCostBps <= 0 {
		s.BacktestCostBps = d.BacktestCostBps
	}
	// legacy settings.json without manage fields → enable sensible defaults
	if s.BEProfit == 0 && s.PartialProfit == 0 && s.TrailStart == 0 && s.TrailPoints == 0 {
		s.BEProfit = d.BEProfit
		s.PartialProfit = d.PartialProfit
		s.PartialPct = d.PartialPct
		s.TrailStart = d.TrailStart
		s.TrailPoints = d.TrailPoints
	}
	if s.BEProfit < 0 {
		s.BEProfit = 0
	}
	if s.PartialProfit < 0 {
		s.PartialProfit = 0
	}
	if s.TrailStart < 0 {
		s.TrailStart = 0
	}
	if s.TrailPoints < 0 {
		s.TrailPoints = 0
	}
	if s.BasketMaxLoss < 0 {
		s.BasketMaxLoss = 0
	}
	if s.MaxEntrySpreadPts <= 0 {
		s.MaxEntrySpreadPts = d.MaxEntrySpreadPts
	}
	if s.EntryCostBufferBps < 0 {
		s.EntryCostBufferBps = 0
	}
	// legacy settings without family toggles → enable all
	if !s.EnableTriangle && !s.EnableStatArb && !s.EnableBreakout && !s.EnableNewsFade {
		s.EnableTriangle = d.EnableTriangle
		s.EnableStatArb = d.EnableStatArb
		s.EnableBreakout = d.EnableBreakout
		s.EnableNewsFade = d.EnableNewsFade
		s.EnableMomentumGate = d.EnableMomentumGate
		s.EnableCarryFilter = d.EnableCarryFilter
	}
	if s.ConfStatArb <= 0 {
		s.ConfStatArb = s.MinMLConfidence
		if s.ConfStatArb <= 0 {
			s.ConfStatArb = d.ConfStatArb
		}
	}
	if s.ConfTriangle <= 0 {
		s.ConfTriangle = d.ConfTriangle
	}
	if s.ConfBreakout <= 0 {
		s.ConfBreakout = d.ConfBreakout
	}
	if s.ConfNewsFade <= 0 {
		s.ConfNewsFade = d.ConfNewsFade
	}
	if s.AlertDrawdownPct <= 0 {
		s.AlertDrawdownPct = d.AlertDrawdownPct
	}
	if s.AlertEODHourLocal < 0 || s.AlertEODHourLocal > 23 {
		s.AlertEODHourLocal = d.AlertEODHourLocal
	}
	legacyShadow := s.ShadowTPBps <= 0 && s.ShadowSLBps <= 0 && s.ShadowCostBps <= 0
	if s.ShadowCostBps <= 0 {
		s.ShadowCostBps = d.ShadowCostBps
	}
	if s.ShadowTPBps <= 0 {
		s.ShadowTPBps = d.ShadowTPBps
	}
	if s.ShadowSLBps <= 0 {
		s.ShadowSLBps = d.ShadowSLBps
	}
	if s.ShadowMaxHoldMin <= 0 {
		s.ShadowMaxHoldMin = d.ShadowMaxHoldMin
	}
	if s.ShadowCooldownSec <= 0 {
		s.ShadowCooldownSec = d.ShadowCooldownSec
	}
	if s.ShadowPromoteMinN <= 0 {
		s.ShadowPromoteMinN = d.ShadowPromoteMinN
	}
	if s.ShadowPromoteHit <= 0 {
		s.ShadowPromoteHit = d.ShadowPromoteHit
	}
	if legacyShadow {
		s.EnableShadowLab = true // existing settings.json without lab fields
	}
	newLiveFields := s.ShadowMaxLive <= 0 && s.ShadowRiskScale <= 0 && s.ConfIndicator <= 0
	if s.ShadowMaxLive <= 0 {
		s.ShadowMaxLive = d.ShadowMaxLive
	}
	if s.ShadowRiskScale <= 0 {
		s.ShadowRiskScale = d.ShadowRiskScale
	}
	if s.ShadowEntryCooldown <= 0 {
		s.ShadowEntryCooldown = d.ShadowEntryCooldown
	}
	if s.ConfIndicator <= 0 {
		s.ConfIndicator = d.ConfIndicator
	}
	if s.ShadowDemoteHit <= 0 {
		s.ShadowDemoteHit = d.ShadowDemoteHit
	}
	if s.ShadowDemoteMinN <= 0 {
		s.ShadowDemoteMinN = d.ShadowDemoteMinN
	}
	// Demote needs more evidence than promote — never easier than promote min N.
	if s.ShadowPromoteMinN > 0 && s.ShadowDemoteMinN < s.ShadowPromoteMinN {
		s.ShadowDemoteMinN = s.ShadowPromoteMinN
	}
	if s.ShadowDemoteCooldownH <= 0 {
		s.ShadowDemoteCooldownH = d.ShadowDemoteCooldownH
	}
	if s.ShadowDemoteGraceH <= 0 {
		s.ShadowDemoteGraceH = d.ShadowDemoteGraceH
		if s.ShadowDemoteGraceH <= 0 {
			s.ShadowDemoteGraceH = 24
		}
	}
	if s.ShadowDemoteStrikes <= 0 {
		s.ShadowDemoteStrikes = d.ShadowDemoteStrikes
		if s.ShadowDemoteStrikes <= 0 {
			s.ShadowDemoteStrikes = 3
		}
	}
	if s.ShadowDemoteRecentDays <= 0 {
		s.ShadowDemoteRecentDays = d.ShadowDemoteRecentDays
		if s.ShadowDemoteRecentDays <= 0 {
			s.ShadowDemoteRecentDays = 21
		}
	}
	if s.ShadowScoreRecentDays > 0 && s.ShadowDemoteRecentDays < s.ShadowScoreRecentDays {
		s.ShadowDemoteRecentDays = s.ShadowScoreRecentDays
	}
	if s.ShadowLearnMaxAgeDays <= 0 {
		s.ShadowLearnMaxAgeDays = d.ShadowLearnMaxAgeDays
		if s.ShadowLearnMaxAgeDays <= 0 {
			s.ShadowLearnMaxAgeDays = 28
		}
	}
	if s.ShadowLearnLR <= 0 {
		s.ShadowLearnLR = d.ShadowLearnLR
	}
	newSymbolFields := s.ShadowSymbolMinN <= 0 && s.ShadowSymbolTopK <= 0
	if s.ShadowSymbolMinN <= 0 {
		s.ShadowSymbolMinN = d.ShadowSymbolMinN
	}
	if s.ShadowSymbolTopK <= 0 {
		s.ShadowSymbolTopK = d.ShadowSymbolTopK
	}
	// first migrate of live/learn/symbol knobs → dual-side learn + best-pair filter
	backfillUnset := s.ShadowBackfillBars <= 0
	if backfillUnset {
		s.ShadowBackfillBars = d.ShadowBackfillBars
		s.ShadowBackfill = true // first migrate / missing field
	}
	if legacyShadow || newLiveFields || newSymbolFields {
		s.ShadowAutoDemote = true
		s.ShadowLearnBiasOnly = false // tech bias ≠ only teacher; both sides teach ML
		s.ShadowLearnBestProf = true
		s.ShadowRequireBiasAlign = false // ML may choose sell when tech said buy
		s.ShadowFilterSymbols = true
		s.ShadowBackfill = true
	}
	if s.MomentumMax <= 0 {
		s.MomentumMax = d.MomentumMax
	}
	if s.CarryMaxSwap <= 0 {
		s.CarryMaxSwap = d.CarryMaxSwap
	}
	if s.BreakoutATRMult <= 0 {
		s.BreakoutATRMult = d.BreakoutATRMult
	}
	if s.BreakoutSLPoints <= 0 {
		s.BreakoutSLPoints = d.BreakoutSLPoints
	}
	if s.BreakoutTPPoints <= 0 {
		s.BreakoutTPPoints = d.BreakoutTPPoints
	}
	if s.BreakoutHoldMin <= 0 {
		s.BreakoutHoldMin = d.BreakoutHoldMin
	}
	if s.NewsFadeAfterMin < 0 {
		s.NewsFadeAfterMin = d.NewsFadeAfterMin
	}
	if s.NewsFadeWithinMin <= 0 {
		s.NewsFadeWithinMin = d.NewsFadeWithinMin
	}
	if s.NewsFadeSLPoints <= 0 {
		s.NewsFadeSLPoints = d.NewsFadeSLPoints
	}
	if s.NewsFadeTPPoints <= 0 {
		s.NewsFadeTPPoints = d.NewsFadeTPPoints
	}
	if s.NewsFadeHoldMin <= 0 {
		s.NewsFadeHoldMin = d.NewsFadeHoldMin
	}
	// risk / edge pack (detect missing via unset risk scale)
	newEdgePack := s.StatArbRiskScale <= 0
	if newEdgePack {
		s.ShadowPriorityFirst = true
		s.ShadowPromoteNetCost = true
		s.BrainEnforceDailyHalt = true
		s.StatArbRiskScale = d.StatArbRiskScale
		s.StratDailyLossUSD = d.StratDailyLossUSD
		s.ShadowLiveMinExpect = d.ShadowLiveMinExpect
		s.ShadowSymbolMinExpect = d.ShadowSymbolMinExpect
		s.ShadowDemoteExpect = d.ShadowDemoteExpect
		if s.ConfStatArb < 0.60 {
			s.ConfStatArb = d.ConfStatArb
		}
	}
	if s.StatArbRiskScale <= 0 {
		s.StatArbRiskScale = d.StatArbRiskScale
	}
	if s.StatArbLearnLR <= 0 {
		s.StatArbLearnLR = d.StatArbLearnLR
	}
	if s.ShadowScoreRecentDays <= 0 {
		s.ShadowScoreRecentDays = d.ShadowScoreRecentDays
		if s.ShadowScoreRecentDays <= 0 {
			s.ShadowScoreRecentDays = 14
		}
	}
	if newEdgePack {
		s.StatArbAdaptGate = true
	}
	if s.PairsLabMinN <= 0 {
		s.PairsLabMinN = d.PairsLabMinN
	}
	if s.PairsLabTopK <= 0 {
		s.PairsLabTopK = d.PairsLabTopK
	}
	// first migrate of production research gates
	prodGatePack := s.PairsScoreRecentDays <= 0 && s.RegimeLookback <= 0
	if prodGatePack {
		s.PairsScoreRecentDays = d.PairsScoreRecentDays
		s.PairsLiveMinExpectBps = d.PairsLiveMinExpectBps
		s.PairsLiveRequireEV = true
		s.PairsPromoteHit = d.PairsPromoteHit
		s.EnableRegimeGate = true
		s.RegimeLookback = d.RegimeLookback
		s.RegimeTrendT = d.RegimeTrendT
		s.RegimeMRACF = d.RegimeMRACF
		s.RegimeHighVol = d.RegimeHighVol
		s.PromoteFDR = true
		s.PromoteFDRAlpha = d.PromoteFDRAlpha
		s.PromoteTrialFloorK = d.PromoteTrialFloorK
		s.RequireWalkForward = true
		s.WalkForwardMinHit = d.WalkForwardMinHit
		s.WalkForwardMaxAgeH = d.WalkForwardMaxAgeH
	}
	if s.PairsScoreRecentDays <= 0 {
		s.PairsScoreRecentDays = d.PairsScoreRecentDays
		if s.PairsScoreRecentDays <= 0 {
			s.PairsScoreRecentDays = 14
		}
	}
	if s.PairsPromoteHit <= 0 {
		s.PairsPromoteHit = d.PairsPromoteHit
		if s.PairsPromoteHit <= 0 {
			s.PairsPromoteHit = 0.48
		}
	}
	if s.RegimeLookback <= 0 {
		s.RegimeLookback = d.RegimeLookback
		if s.RegimeLookback <= 0 {
			s.RegimeLookback = 48
		}
	}
	if s.RegimeTrendT <= 0 {
		s.RegimeTrendT = d.RegimeTrendT
	}
	if s.RegimeMRACF <= 0 {
		s.RegimeMRACF = d.RegimeMRACF
	}
	if s.RegimeHighVol <= 0 {
		s.RegimeHighVol = d.RegimeHighVol
	}
	if s.PromoteFDRAlpha <= 0 {
		s.PromoteFDRAlpha = d.PromoteFDRAlpha
		if s.PromoteFDRAlpha <= 0 {
			s.PromoteFDRAlpha = 0.10
		}
	}
	if s.PromoteTrialFloorK <= 0 {
		s.PromoteTrialFloorK = d.PromoteTrialFloorK
		if s.PromoteTrialFloorK <= 0 {
			s.PromoteTrialFloorK = 0.85
		}
	}
	if s.WalkForwardMinHit <= 0 {
		s.WalkForwardMinHit = d.WalkForwardMinHit
		if s.WalkForwardMinHit <= 0 {
			s.WalkForwardMinHit = 0.52
		}
	}
	if s.WalkForwardMaxAgeH <= 0 {
		s.WalkForwardMaxAgeH = d.WalkForwardMaxAgeH
		if s.WalkForwardMaxAgeH <= 0 {
			s.WalkForwardMaxAgeH = 168
		}
	}
	// sessions all false = allow all (handled in session.Allowed)
	return s
}

func saveSettingsFile(path string, s Settings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SnapshotConfig returns current engine cfg fields used by tick (lock-safe copy).
func (e *Engine) SnapshotConfig() Config {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	return e.cfg
}

func WriteEASettings(paths store.Paths, s Settings) error {
	return saveSettingsFile(filepath.Join(paths.DataDir, "settings.json"), s)
}
