package exitx

import (
	"fmt"
	"math"
	"strings"
	"time"
)

type Position struct {
	Ticket    int     `json:"ticket"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"` // buy|sell
	Lots      float64 `json:"lots"`
	OpenPrice float64 `json:"open_price"`
	Profit    float64 `json:"profit"`
	OpenTime  int64   `json:"open_time"` // unix
	Strategy  string  `json:"strategy"`
	Comment   string  `json:"comment"`
	ZScore    float64 `json:"zscore"`
	Corr      float64 `json:"corr"`
	ArbBps    float64 `json:"arb_bps"`
}

type Quote struct {
	Bid, Ask, Point float64
}

type Decision struct {
	Action   string  // close|partial|modify|watch|hold
	Symbol   string
	Ticket   int
	Legs     string // when set with Ticket=0 → EA closes all legs together
	ClosePct float64
	ModifySL float64
	Reasons  []string
	Strategy string
	NetPL    float64
}

type Config struct {
	ZExit          float64
	ArbExitBps     float64
	MaxHoldMinutes float64
	// Soft exit (z / arb edge) only when basket net floating P/L >= this.
	ExitMinProfit float64
	// Hard exit when basket net P/L <= -BasketMaxLoss (0 = disabled).
	BasketMaxLoss float64
	BreakoutHoldMin float64
	NewsFadeHoldMin float64
	// Management
	BEProfit      float64
	PartialProfit float64
	PartialPct    float64
	TrailStart    float64
	TrailPoints   float64
}

func DefaultConfig() Config {
	return Config{
		ZExit: 0.5, ArbExitBps: 1.0, MaxHoldMinutes: 240,
		ExitMinProfit: 0, BasketMaxLoss: 25,
		BreakoutHoldMin: 120, NewsFadeHoldMin: 60,
		BEProfit: 5, PartialProfit: 12, PartialPct: 0.5,
		TrailStart: 8, TrailPoints: 150,
	}
}

// Evaluate decides basket-level exits (all legs together) and per-leg management.
func Evaluate(positions []Position, zByPair map[string]float64, arbByCross map[string]float64, quotes map[string]Quote, now time.Time, cfg Config) []Decision {
	if cfg.ZExit <= 0 {
		cfg.ZExit = 0.5
	}
	if cfg.ArbExitBps <= 0 {
		cfg.ArbExitBps = 1
	}
	if cfg.MaxHoldMinutes <= 0 {
		cfg.MaxHoldMinutes = 240
	}
	if cfg.PartialPct <= 0 || cfg.PartialPct > 1 {
		cfg.PartialPct = 0.5
	}

	positions = enrichStrategies(positions)

	groups := map[string][]Position{}
	order := []string{}
	for _, p := range positions {
		sk := stratKey(p)
		if _, ok := groups[sk]; !ok {
			order = append(order, sk)
		}
		groups[sk] = append(groups[sk], p)
	}

	out := []Decision{}
	for _, sk := range order {
		group := groups[sk]
		if len(group) == 0 {
			continue
		}
		strat := resolveStrategy(group[0].Strategy, group[0].Comment)
		netPL := 0.0
		oldestHold := 0.0
		for _, p := range group {
			netPL += p.Profit
			if p.OpenTime > 0 {
				hm := now.Sub(time.Unix(p.OpenTime, 0)).Minutes()
				if hm > oldestHold {
					oldestHold = hm
				}
			}
		}

		maxHold := cfg.MaxHoldMinutes
		isTri := strings.Contains(strat, "triangular") || strings.Contains(strat, "tri")
		isStat := strings.Contains(strat, "stat_arb") || strings.Contains(strat, "stat")
		isBreakout := strings.Contains(strat, "breakout")
		isNewsFade := strings.Contains(strat, "news_fade")
		if isTri {
			if maxHold > 60 || maxHold <= 0 {
				maxHold = 60
			}
		}
		if isBreakout && cfg.BreakoutHoldMin > 0 {
			maxHold = cfg.BreakoutHoldMin
		}
		if isNewsFade && cfg.NewsFadeHoldMin > 0 {
			maxHold = cfg.NewsFadeHoldMin
		}

		reasons := []string{}
		wantClose := false

		// Hard: basket max loss
		if cfg.BasketMaxLoss > 0 && netPL <= -cfg.BasketMaxLoss {
			wantClose = true
			reasons = append(reasons, fmt.Sprintf("basket_max_loss: net=%.2f <= -%.2f", netPL, cfg.BasketMaxLoss))
		}

		// Hard: time stop (oldest leg)
		if oldestHold >= maxHold {
			wantClose = true
			reasons = append(reasons, fmt.Sprintf("time_stop: held %.0fm >= %.0fm", oldestHold, maxHold))
		}

		// Soft: mean-revert / edge gone — only if net green enough
		softReason := ""
		if !wantClose && isStat {
			for _, p := range group {
				base := baseSymbol(p.Symbol)
				for key, z := range zByPair {
					if strings.Contains(key, base) && math.Abs(z) <= cfg.ZExit {
						softReason = fmt.Sprintf("z_mean_revert: |z|=%.2f <= %.2f (%s)", z, cfg.ZExit, key)
						break
					}
				}
				if softReason != "" {
					break
				}
				if math.Abs(p.ZScore) > 0 && math.Abs(p.ZScore) <= cfg.ZExit {
					softReason = fmt.Sprintf("z_mean_revert_pos: |z|=%.2f", p.ZScore)
					break
				}
			}
		}
		if !wantClose && isTri {
			for _, p := range group {
				base := baseSymbol(p.Symbol)
				if edge, ok := arbByCross[base]; ok && math.Abs(edge) <= cfg.ArbExitBps {
					softReason = fmt.Sprintf("arb_edge_gone: |bps|=%.2f <= %.2f", edge, cfg.ArbExitBps)
					break
				}
				if math.Abs(p.ArbBps) > 0 && math.Abs(p.ArbBps) <= cfg.ArbExitBps {
					softReason = fmt.Sprintf("arb_edge_gone_pos: |bps|=%.2f", p.ArbBps)
					break
				}
			}
		}
		if softReason != "" {
			if netPL >= cfg.ExitMinProfit {
				wantClose = true
				reasons = append(reasons, softReason)
				reasons = append(reasons, fmt.Sprintf("net_pl=%.2f >= min=%.2f", netPL, cfg.ExitMinProfit))
			} else {
				out = append(out, Decision{
					Action: "watch", Symbol: group[0].Symbol, Strategy: "exit_" + strat,
					NetPL: netPL, Legs: buildLegs(group),
					Reasons: []string{softReason, fmt.Sprintf("hold_for_profit: net_pl=%.2f < min=%.2f", netPL, cfg.ExitMinProfit)},
				})
			}
		}

		if wantClose {
			reasons = append(reasons, fmt.Sprintf("basket_close n=%d net=%.2f", len(group), netPL))
			out = append(out, Decision{
				Action: "close", Symbol: group[0].Symbol, Ticket: 0,
				Legs: buildLegs(group), Strategy: "exit_" + strat,
				Reasons: reasons, NetPL: netPL,
			})
			continue // skip per-leg manage when flattening basket
		}

		// Per-leg profit management
		for _, p := range group {
			action := "hold"
			closePct := 0.0
			modifySL := 0.0
			mReasons := []string{}
			if p.Profit <= 0 {
				continue
			}
			base := baseSymbol(p.Symbol)
			q, hasQ := quotes[p.Symbol]
			if !hasQ {
				q, hasQ = quotes[base]
			}
			point := q.Point
			if point <= 0 {
				point = 0.0001
			}

			if cfg.PartialProfit > 0 && p.Profit >= cfg.PartialProfit && p.Lots > 0 {
				action = "partial"
				closePct = cfg.PartialPct
				mReasons = append(mReasons, fmt.Sprintf("partial: profit=%.2f >= %.2f pct=%.0f%%", p.Profit, cfg.PartialProfit, closePct*100))
			} else if cfg.BEProfit > 0 && p.Profit >= cfg.BEProfit && p.OpenPrice > 0 {
				be := p.OpenPrice
				side := strings.ToLower(p.Side)
				if side == "buy" || side == "0" {
					be = p.OpenPrice + 2*point
				} else {
					be = p.OpenPrice - 2*point
				}
				action = "modify"
				modifySL = be
				mReasons = append(mReasons, fmt.Sprintf("breakeven: profit=%.2f >= %.2f sl→%.5f", p.Profit, cfg.BEProfit, be))
			}

			if action != "partial" && cfg.TrailStart > 0 && cfg.TrailPoints > 0 && p.Profit >= cfg.TrailStart && hasQ {
				trail := cfg.TrailPoints * point
				side := strings.ToLower(p.Side)
				var newSL float64
				if side == "buy" || side == "0" {
					newSL = q.Bid - trail
					if newSL > p.OpenPrice && (modifySL == 0 || newSL > modifySL) {
						modifySL = newSL
						if action == "hold" {
							action = "modify"
						}
						mReasons = append(mReasons, fmt.Sprintf("trail: sl→%.5f (%.0f pts)", newSL, cfg.TrailPoints))
					}
				} else {
					newSL = q.Ask + trail
					if newSL < p.OpenPrice && (modifySL == 0 || newSL < modifySL) {
						modifySL = newSL
						if action == "hold" {
							action = "modify"
						}
						mReasons = append(mReasons, fmt.Sprintf("trail: sl→%.5f (%.0f pts)", newSL, cfg.TrailPoints))
					}
				}
			}

			if action == "partial" || action == "modify" {
				out = append(out, Decision{
					Action: action, Symbol: p.Symbol, Ticket: p.Ticket,
					ClosePct: closePct, ModifySL: modifySL,
					Strategy: "exit_" + strat, Reasons: mReasons, NetPL: netPL,
				})
			}
		}
	}
	return out
}

func buildLegs(group []Position) string {
	parts := make([]string, 0, len(group))
	seen := map[string]bool{}
	for _, p := range group {
		side := strings.ToLower(strings.TrimSpace(p.Side))
		if side == "" {
			side = "buy"
		}
		key := p.Symbol + ":" + side
		if seen[key] {
			continue
		}
		seen[key] = true
		parts = append(parts, key)
	}
	return strings.Join(parts, ",")
}

func enrichStrategies(positions []Position) []Position {
	byTicket := map[int]string{}
	for _, p := range positions {
		if s := resolveStrategy(p.Strategy, p.Comment); s != "unknown" {
			byTicket[p.Ticket] = s
		}
	}
	out := make([]Position, len(positions))
	copy(out, positions)
	for i := range out {
		if resolveStrategy(out[i].Strategy, out[i].Comment) != "unknown" {
			continue
		}
		if linked := linkedTicket(out[i].Strategy, out[i].Comment); linked > 0 {
			if s, ok := byTicket[linked]; ok {
				out[i].Strategy = s
				continue
			}
		}
		// fallback: same-symbol open with known JMB strategy (partial remnant)
		for _, o := range positions {
			if o.Ticket == out[i].Ticket || o.Symbol != out[i].Symbol {
				continue
			}
			if s := resolveStrategy(o.Strategy, o.Comment); s != "unknown" {
				out[i].Strategy = s
				break
			}
		}
	}
	return out
}

func linkedTicket(strategy, comment string) int {
	for _, s := range []string{strategy, comment} {
		idx := strings.Index(s, "#")
		if idx < 0 {
			continue
		}
		n := 0
		for _, c := range s[idx+1:] {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			return n
		}
	}
	return 0
}

func stratKey(p Position) string {
	s := resolveStrategy(p.Strategy, p.Comment)
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || strings.Contains(s, "#") || strings.HasPrefix(s, "from ") || strings.HasPrefix(s, "to ") {
		return "unknown"
	}
	return s
}

func resolveStrategy(strategy, comment string) string {
	if s := parseStrategy(strategy); s != "" && !isTicketNoise(s) {
		return s
	}
	if s := parseStrategy(comment); s != "" && !isTicketNoise(s) {
		return s
	}
	return "unknown"
}

func parseStrategy(comment string) string {
	comment = strings.TrimSpace(comment)
	if comment == "" {
		return ""
	}
	parts := strings.Split(comment, "|")
	if len(parts) >= 2 {
		return strings.TrimSpace(parts[1])
	}
	if isTicketNoise(comment) {
		return ""
	}
	return comment
}

func isTicketNoise(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return true
	}
	if strings.Contains(low, "#") {
		return true
	}
	return strings.HasPrefix(low, "from ") || strings.HasPrefix(low, "to ")
}

func baseSymbol(sym string) string {
	s := strings.ToUpper(sym)
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, "#", "")
	for _, suf := range []string{"MINI", "MICRO", "PRO", "M"} {
		if strings.HasSuffix(s, suf) && len(s) > len(suf)+5 {
			s = strings.TrimSuffix(s, suf)
			break
		}
	}
	if len(s) >= 6 {
		return s[:6]
	}
	return s
}
