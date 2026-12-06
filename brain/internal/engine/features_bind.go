package engine

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/store"
)

type pendingEntryFeat struct {
	At       time.Time
	Seq      int
	Strategy string
	Symbol   string
	Legs     string
	Family   string
	Feat     ml.Features
	Bound    int
}

func (e *Engine) ticketFeatPath() string {
	return filepath.Join(e.cfg.Paths.DataDir, "ticket_features.json")
}

func (e *Engine) loadTicketFeatures() {
	if e.ticketFeats == nil {
		e.ticketFeats = map[int]ml.Features{}
	}
	var raw map[string]map[string]float64
	if err := store.ReadJSONFile(e.ticketFeatPath(), &raw); err != nil {
		return
	}
	for k, m := range raw {
		var ticket int
		if _, err := fmt.Sscanf(k, "%d", &ticket); err != nil || ticket <= 0 {
			continue
		}
		e.ticketFeats[ticket] = ml.FromMap(m)
	}
}

func (e *Engine) saveTicketFeatures() {
	if e.ticketFeats == nil {
		return
	}
	out := map[string]map[string]float64{}
	for ticket, feat := range e.ticketFeats {
		out[fmt.Sprintf("%d", ticket)] = ml.ToMap(feat)
	}
	_ = store.WriteJSONFile(e.ticketFeatPath(), out)
}

// queueEntryFeatures remembers ML features from an entry signal until tickets appear.
func (e *Engine) queueEntryFeatures(sig store.Signal) {
	if len(sig.MLFeatures) == 0 {
		return
	}
	if sig.Action != "buy" && sig.Action != "sell" && sig.Action != "basket" && sig.Action != "paper" {
		return
	}
	fam := sig.MLFamily
	if fam == "" {
		fam = ml.FamilyForStrategy(sig.Strategy)
	}
	e.pendingFeats = append(e.pendingFeats, pendingEntryFeat{
		At: time.Now(), Seq: sig.Seq, Strategy: sig.Strategy,
		Symbol: sig.Symbol, Legs: sig.Legs, Family: fam,
		Feat: ml.FromMap(sig.MLFeatures),
	})
	// keep recent only
	if len(e.pendingFeats) > 40 {
		e.pendingFeats = e.pendingFeats[len(e.pendingFeats)-40:]
	}
}

// bindOpenPositionFeatures attaches queued entry features to new open tickets.
func (e *Engine) bindOpenPositionFeatures(market store.MarketSnapshot) {
	if len(e.pendingFeats) == 0 || len(market.Positions) == 0 {
		e.expirePendingFeatures()
		return
	}
	if e.ticketFeats == nil {
		e.ticketFeats = map[int]ml.Features{}
	}
	changed := false
	for _, pos := range market.Positions {
		if pos.Ticket <= 0 {
			continue
		}
		if _, ok := e.ticketFeats[pos.Ticket]; ok {
			continue
		}
		strat := db.ResolveStrategy(pos.Strategy, pos.Comment)
		idx := e.matchPending(pos.Symbol, strat, pos.Side)
		if idx < 0 {
			continue
		}
		p := &e.pendingFeats[idx]
		e.ticketFeats[pos.Ticket] = p.Feat
		fj := ml.MarshalFeatures(p.Feat)
		if e.database != nil {
			ot := ""
			if pos.OpenTime > 0 {
				ot = time.Unix(pos.OpenTime, 0).Format("2006.01.02 15:04:05")
			}
			_ = e.database.UpsertTrade(pos.Ticket, pos.Symbol, pos.Side, pos.Lots, pos.OpenPrice, 0, pos.Profit, ot, "", strat, pos.Comment, fj)
		}
		p.Bound++
		changed = true
		log.Printf("bound entry features ticket=%d strategy=%s family=%s seq=%d", pos.Ticket, strat, p.Family, p.Seq)
		// single-leg: drop after one bind; basket: drop after 3 binds or timeout
		need := 1
		if strings.Count(p.Legs, ",") >= 1 {
			need = strings.Count(p.Legs, ",") + 1
			if need > 3 {
				need = 3
			}
		}
		if p.Bound >= need {
			e.pendingFeats = append(e.pendingFeats[:idx], e.pendingFeats[idx+1:]...)
		}
	}
	e.expirePendingFeatures()
	if changed {
		e.saveTicketFeatures()
	}
}

func (e *Engine) matchPending(symbol, strategy, side string) int {
	symU := strings.ToUpper(symbol)
	stratU := strings.ToLower(strategy)
	best := -1
	for i := range e.pendingFeats {
		p := e.pendingFeats[i]
		if time.Since(p.At) > 20*time.Minute {
			continue
		}
		ps := strings.ToLower(p.Strategy)
		if stratU != "" && ps != "" && !strings.Contains(stratU, ps) && !strings.Contains(ps, stratU) {
			// comment may be short magic tag — allow symbol+legs match
			if !legHasSymbol(p.Legs, symbol) && !strings.EqualFold(p.Symbol, symbol) {
				continue
			}
		} else if stratU == "" || ps == "" {
			if !legHasSymbol(p.Legs, symbol) && !strings.EqualFold(p.Symbol, symbol) {
				continue
			}
		} else if !legHasSymbol(p.Legs, symbol) && !strings.EqualFold(p.Symbol, symbol) {
			continue
		}
		_ = side
		_ = symU
		best = i
		break // oldest first
	}
	return best
}

func legHasSymbol(legs, symbol string) bool {
	if legs == "" || symbol == "" {
		return false
	}
	u := strings.ToUpper(symbol)
	for _, part := range strings.Split(legs, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		sym := part
		if i := strings.IndexByte(part, ':'); i >= 0 {
			sym = part[:i]
		}
		if strings.EqualFold(sym, symbol) || strings.Contains(strings.ToUpper(sym), u) || strings.Contains(u, strings.ToUpper(sym)) {
			return true
		}
	}
	return false
}

func (e *Engine) expirePendingFeatures() {
	if len(e.pendingFeats) == 0 {
		return
	}
	alive := e.pendingFeats[:0]
	for _, p := range e.pendingFeats {
		if time.Since(p.At) <= 20*time.Minute {
			alive = append(alive, p)
		}
	}
	e.pendingFeats = alive
}

func (e *Engine) lookupEntryFeatures(ticket int, fallback ml.Features, featuresJSON string) ml.Features {
	if ticket > 0 && e.ticketFeats != nil {
		if f, ok := e.ticketFeats[ticket]; ok {
			return f
		}
	}
	if f, ok := ml.UnmarshalFeatures(featuresJSON); ok {
		return f
	}
	if e.database != nil && ticket > 0 {
		if raw, ok := e.database.GetTradeFeaturesJSON(ticket); ok {
			if f, ok2 := ml.UnmarshalFeatures(raw); ok2 {
				return f
			}
		}
	}
	return fallback
}
