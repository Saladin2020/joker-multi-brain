package pairslab

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"joker/brain/internal/ml"
)

const (
	StatusLab       = "lab"
	StatusCandidate = "candidate"
	StatusLive      = "live"
)

// Config mirrors shadow lab exits for pairs paper baskets.
type Config struct {
	Enabled     bool
	CostBps     float64
	TPBps       float64
	SLBps       float64
	MaxHoldMin  float64
	CooldownSec  int
	ZEnter      float64
	ZExit       float64
	PromoteMinN int
	PromoteHit  float64
	PromoteExp  float64 // avg profit bps
}

func DefaultConfig() Config {
	return Config{
		Enabled: true, CostBps: 3.0, TPBps: 16, SLBps: 14,
		MaxHoldMin: 120, CooldownSec: 300,
		ZEnter: 2, ZExit: 0.5,
		PromoteMinN: 24, PromoteHit: 0.50, PromoteExp: 0,
	}
}

type OpenPos struct {
	ID      string
	Key     string // EURUSD|GBPUSD
	A, B    string
	Side    string // short_spread | long_spread
	EntryZA float64
	EntryZB float64 // unused; keep mid A/B
	EntryA  float64
	EntryB  float64
	EntryZ  float64
	EntryTS time.Time
	TPBps   float64
	SLBps   float64
	MaxHold float64
	Feat    ml.Features
	Reason  string
}

type ClosedTrade struct {
	ID         string
	Key        string
	A, B       string
	Side       string
	EntryA     float64
	EntryB     float64
	ExitA      float64
	ExitB      float64
	EntryZ     float64
	ExitZ      float64
	ProfitBps  float64
	EntryTS    string
	ExitTS     string
	HoldMin    float64
	ExitReason string
	Features   ml.Features
	Reason     string
}

// Lab runs continuous paper pairs like Indicator Shadow Lab.
type Lab struct {
	mu       sync.Mutex
	open     []OpenPos
	lastFire map[string]time.Time
	seq      int
}

func New() *Lab {
	return &Lab{lastFire: map[string]time.Time{}, open: make([]OpenPos, 0, 32)}
}

func (l *Lab) OpenCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.open)
}

func (l *Lab) OpenKeys() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for _, p := range l.open {
		out[p.Key]++
	}
	return out
}

// TickOne evaluates one catalog pair: manage exits then maybe open.
func (l *Lab) TickOne(cfg Config, key, a, b string, midA, midB, z, corrVal float64, feat ml.Features, now time.Time) (opened []OpenPos, closed []ClosedTrade) {
	if !cfg.Enabled || midA <= 0 || midB <= 0 {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	closed = l.closeLocked(cfg, key, midA, midB, z, now)

	zEnter := cfg.ZEnter
	if zEnter <= 0 {
		zEnter = 2
	}
	if abs(z) < zEnter {
		return nil, closed
	}
	cool := time.Duration(cfg.CooldownSec) * time.Second
	if cool <= 0 {
		cool = 5 * time.Minute
	}
	if t, ok := l.lastFire[key]; ok && now.Sub(t) < cool {
		return nil, closed
	}
	// one open basket per pair
	for _, p := range l.open {
		if p.Key == key {
			return nil, closed
		}
	}

	side := "short_spread" // z high → sell A buy B
	if z < 0 {
		side = "long_spread"
	}
	l.seq++
	pos := OpenPos{
		ID: fmt.Sprintf("pl-%s-%d", key, l.seq),
		Key: key, A: a, B: b, Side: side,
		EntryA: midA, EntryB: midB, EntryZ: z, EntryTS: now,
		TPBps: cfg.TPBps, SLBps: cfg.SLBps, MaxHold: cfg.MaxHoldMin,
		Feat: feat,
		Reason: fmt.Sprintf("pairs paper %s corr=%.2f z=%.2f", side, corrVal, z),
	}
	l.open = append(l.open, pos)
	l.lastFire[key] = now
	return []OpenPos{pos}, closed
}

func (l *Lab) closeLocked(cfg Config, key string, midA, midB, z float64, now time.Time) []ClosedTrade {
	remain := l.open[:0]
	var closed []ClosedTrade
	zExit := cfg.ZExit
	if zExit <= 0 {
		zExit = 0.5
	}
	for _, p := range l.open {
		if p.Key != key {
			remain = append(remain, p)
			continue
		}
		bps := basketPnL(p.Side, p.EntryA, p.EntryB, midA, midB) - cfg.CostBps
		holdMin := now.Sub(p.EntryTS).Minutes()
		reason := ""
		if abs(z) <= zExit {
			reason = "z_exit"
		} else if bps >= p.TPBps {
			reason = "tp"
		} else if bps <= -p.SLBps {
			reason = "sl"
		} else if p.MaxHold > 0 && holdMin >= p.MaxHold {
			reason = "time"
		}
		if reason == "" {
			remain = append(remain, p)
			continue
		}
		closed = append(closed, ClosedTrade{
			ID: p.ID, Key: p.Key, A: p.A, B: p.B, Side: p.Side,
			EntryA: p.EntryA, EntryB: p.EntryB, ExitA: midA, ExitB: midB,
			EntryZ: p.EntryZ, ExitZ: z, ProfitBps: bps,
			EntryTS: p.EntryTS.Format(time.RFC3339), ExitTS: now.Format(time.RFC3339),
			HoldMin: holdMin, ExitReason: reason, Features: p.Feat, Reason: p.Reason,
		})
	}
	l.open = remain
	return closed
}

func basketPnL(side string, entryA, entryB, exitA, exitB float64) float64 {
	// short_spread: sell A + buy B
	pa := pnlBps("sell", entryA, exitA)
	pb := pnlBps("buy", entryB, exitB)
	if strings.EqualFold(side, "long_spread") {
		pa = pnlBps("buy", entryA, exitA)
		pb = pnlBps("sell", entryB, exitB)
	}
	return (pa + pb) / 2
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

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// PairKey normalizes A|B order.
func PairKey(a, b string) string {
	a, b = strings.ToUpper(strings.TrimSpace(a)), strings.ToUpper(strings.TrimSpace(b))
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}
