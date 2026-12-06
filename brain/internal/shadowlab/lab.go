package shadowlab

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"joker/brain/internal/ml"
)

// Status progression: lab → candidate → live
const (
	StatusLab       = "lab"
	StatusCandidate = "candidate"
	StatusLive      = "live"
)

type Config struct {
	Enabled       bool
	CostBps       float64
	TPBps         float64
	SLBps         float64
	MaxHoldMin    float64
	CooldownSec   int
	PromoteMinN   int
	PromoteHit    float64 // 0..1
	PromoteExpect float64 // avg profit bps
}

func DefaultConfig() Config {
	return Config{
		Enabled: true, CostBps: 2.5, TPBps: 18, SLBps: 14,
		MaxHoldMin: 90, CooldownSec: 300,
		PromoteMinN: 80, PromoteHit: 0.55, PromoteExpect: 0,
	}
}

type OpenPos struct {
	ID         string      `json:"id"`
	Indicator  string      `json:"indicator"`
	Symbol     string      `json:"symbol"`
	Side       string      `json:"side"`
	BiasSide   string      `json:"bias_side,omitempty"` // setup direction; ML learn prefers this side
	Profile    string      `json:"profile,omitempty"`   // scalp|mid|swing
	Entry      float64     `json:"entry"`
	EntryTS    time.Time   `json:"entry_ts"`
	TPBps      float64     `json:"tp_bps"`
	SLBps      float64     `json:"sl_bps"`
	MaxHoldMin float64     `json:"max_hold_min"`
	Feat       ml.Features `json:"-"`
	Reason     string      `json:"reason,omitempty"`
}

type ClosedTrade struct {
	ID         string
	Indicator  string
	Symbol     string
	Side       string
	BiasSide   string
	Profile    string
	Entry      float64
	Exit       float64
	ProfitBps  float64
	Profit     float64
	EntryTS    string
	ExitTS     string
	HoldMin    float64
	ExitReason string
	Features   ml.Features
	Reason     string
	TPBps      float64
	SLBps      float64
	// PolicyPick: this dual-side leg is the one ML would take (scored track).
	PolicyPick bool
}

type SignalEvent struct {
	Indicator string
	Symbol    string
	Side      string // preferred buy|sell from setup (lab still dual-opens)
	Reason    string
	Feat      ml.Features
}

type Lab struct {
	mu       sync.Mutex
	open     []OpenPos
	lastFire map[string]time.Time // indicator|symbol
	seq      int
}

func New() *Lab {
	return &Lab{lastFire: map[string]time.Time{}, open: make([]OpenPos, 0, 64)}
}

func (l *Lab) OpenCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.open)
}

func (l *Lab) SnapshotOpen() []OpenPos {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]OpenPos, len(l.open))
	copy(out, l.open)
	return out
}

// ReplaceOpensForSymbols drops existing opens on the same symbols then appends news.
func (l *Lab) ReplaceOpensForSymbols(opens []OpenPos) {
	if len(opens) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	drop := map[string]bool{}
	for _, o := range opens {
		drop[o.Symbol] = true
	}
	remain := l.open[:0]
	for _, o := range l.open {
		if !drop[o.Symbol] {
			remain = append(remain, o)
		}
	}
	l.open = append(remain, opens...)
}

// Tick evaluates all catalog systems for one symbol; dual-side shadow opens.
func (l *Lab) Tick(cfg Config, symbol string, rets []float64, mid float64, spreadNorm, sessionH, newsNear float64, now time.Time) (opened []OpenPos, closed []ClosedTrade) {
	if !cfg.Enabled || mid <= 0 || len(rets) < 90 {
		return nil, nil
	}
	series := SeriesFromReturns(rets, mid)
	return l.TickCloses(cfg, symbol, series, spreadNorm, sessionH, newsNear, now, false)
}

// TickCloses runs one bar on an explicit close series (oldest→newest, last = current mid).
// stableIDs=true uses deterministic trade ids (for historical backfill / restart replay).
func (l *Lab) TickCloses(cfg Config, symbol string, closes []float64, spreadNorm, sessionH, newsNear float64, now time.Time, stableIDs bool) (opened []OpenPos, closed []ClosedTrade) {
	if !cfg.Enabled || len(closes) < 80 {
		return nil, nil
	}
	mid := closes[len(closes)-1]
	if mid <= 0 {
		return nil, nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	closed = l.closeLocked(cfg, symbol, mid, now)
	events := DetectSignals(closes, symbol, spreadNorm, sessionH, newsNear)
	atr := ATRProxy(closes, 14)
	atrBps := ATRBps(atr, mid)
	for _, ev := range events {
		key := ev.Indicator + "|" + symbol
		cool := time.Duration(cfg.CooldownSec) * time.Second
		if cool <= 0 {
			cool = 5 * time.Minute
		}
		if t, ok := l.lastFire[key]; ok && now.Sub(t) < cool {
			continue
		}
		profiles := ProfilesFor(ev.Indicator, atrBps, cfg)
		bias := strings.ToLower(ev.Side)
		barUnix := now.Unix()
		for _, prof := range profiles {
			for _, side := range []string{"buy", "sell"} {
				l.seq++
				id := fmt.Sprintf("sh-%s-%s-%d", ev.Indicator, prof.Name, l.seq)
				if stableIDs {
					id = fmt.Sprintf("bf-%s-%s-%s-%s-%d", ev.Indicator, symbol, prof.Name, side, barUnix)
				}
				pos := OpenPos{
					ID: id, Indicator: ev.Indicator, Symbol: symbol, Side: side,
					BiasSide: bias, Profile: prof.Name, Entry: mid, EntryTS: now,
					TPBps: prof.TPBps, SLBps: prof.SLBps, MaxHoldMin: prof.MaxHoldMin,
					Feat: ev.Feat,
					Reason: fmt.Sprintf("%s · %s tp=%.0f/sl=%.0f hold=%.0fm atr≈%.0fbps bias=%s",
						ev.Reason, prof.Name, prof.TPBps, prof.SLBps, prof.MaxHoldMin, atrBps, bias),
				}
				l.open = append(l.open, pos)
				opened = append(opened, pos)
			}
		}
		l.lastFire[key] = now
	}
	return opened, closed
}

// ReplayProgress reports bar steps during ReplayCloses (optional).
type ReplayProgress func(barsDone int)

// ReplayCloses walks M5 (or any) close history bar-by-bar from after cursorUnix.
// Returns closed trades and the last processed bar unix (0 if none).
func (l *Lab) ReplayCloses(cfg Config, symbol string, closes []float64, times []int64, spreadNorm float64, cursorUnix int64, maxBars int, onBar ReplayProgress) (closed []ClosedTrade, lastUnix int64, barsWalked int) {
	if !cfg.Enabled || len(closes) < 80 {
		return nil, cursorUnix, 0
	}
	n := len(closes)
	start := 80
	if maxBars > 0 && n-start > maxBars {
		start = n - maxBars
		if start < 80 {
			start = 80
		}
	}
	for i := start; i < n; i++ {
		var barTime time.Time
		var unix int64
		if i < len(times) && times[i] > 0 {
			unix = times[i]
			barTime = time.Unix(unix, 0).UTC()
		} else {
			unix = time.Now().UTC().Unix() - int64(n-1-i)*300
			barTime = time.Unix(unix, 0).UTC()
		}
		if cursorUnix > 0 && unix <= cursorUnix {
			continue
		}
		sessionH := float64(barTime.Hour()) / 24.0
		series := closes[:i+1]
		_, c := l.TickCloses(cfg, symbol, series, spreadNorm, sessionH, 0, barTime, true)
		closed = append(closed, c...)
		lastUnix = unix
		barsWalked++
		if onBar != nil {
			onBar(1)
		}
	}
	return closed, lastUnix, barsWalked
}

func (l *Lab) closeLocked(cfg Config, symbol string, mid float64, now time.Time) []ClosedTrade {
	remain := l.open[:0]
	var closed []ClosedTrade
	for _, p := range l.open {
		if p.Symbol != symbol {
			remain = append(remain, p)
			continue
		}
		bps := pnlBps(p.Side, p.Entry, mid) - cfg.CostBps
		holdMin := now.Sub(p.EntryTS).Minutes()
		reason := ""
		if bps >= p.TPBps {
			reason = "tp"
		} else if bps <= -p.SLBps {
			reason = "sl"
		} else if p.MaxHoldMin > 0 && holdMin >= p.MaxHoldMin {
			reason = "time"
		}
		if reason == "" {
			remain = append(remain, p)
			continue
		}
		closed = append(closed, ClosedTrade{
			ID: p.ID, Indicator: p.Indicator, Symbol: p.Symbol, Side: p.Side,
			BiasSide: p.BiasSide, Profile: p.Profile, Entry: p.Entry, Exit: mid, ProfitBps: bps, Profit: bps,
			EntryTS: p.EntryTS.Format(time.RFC3339), ExitTS: now.Format(time.RFC3339),
			HoldMin: holdMin, ExitReason: reason, Features: p.Feat, Reason: p.Reason,
			TPBps: p.TPBps, SLBps: p.SLBps,
		})
	}
	l.open = remain
	return closed
}

func pnlBps(side string, entry, exit float64) float64 {
	if entry <= 0 {
		return 0
	}
	chg := (exit - entry) / entry * 10000
	if strings.EqualFold(side, "sell") {
		return -chg
	}
	return chg
}
