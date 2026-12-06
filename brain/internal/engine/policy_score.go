package engine

import (
	"strings"

	"joker/brain/internal/ml"
	"joker/brain/internal/shadowlab"
)

// markPolicyPicks tags the dual-side leg ML would take for each entry event.
// Lab still stores buy+sell; only PolicyPick=true legs feed the scoreboard.
func (e *Engine) markPolicyPicks(trades []shadowlab.ClosedTrade) {
	if e.model == nil || len(trades) == 0 {
		return
	}
	type grp struct {
		idxs []int
		feat ml.Features
		ind  string
	}
	groups := map[string]*grp{}
	order := []string{}
	for i, tr := range trades {
		trades[i].PolicyPick = false
		key := tr.Indicator + "|" + tr.Symbol + "|" + tr.Profile + "|" + tr.EntryTS
		g := groups[key]
		if g == nil {
			g = &grp{feat: tr.Features, ind: tr.Indicator}
			groups[key] = g
			order = append(order, key)
		}
		g.idxs = append(g.idxs, i)
	}
	for _, key := range order {
		g := groups[key]
		fam := shadowlab.MLFamily(g.ind)
		pred := e.model.PredictFor(fam, g.feat)
		pick := ""
		switch pred.Label {
		case "long":
			pick = "buy"
		case "short":
			pick = "sell"
		default:
			// flat → no policy leg (honest: live would skip)
			continue
		}
		for _, i := range g.idxs {
			if strings.EqualFold(trades[i].Side, pick) {
				trades[i].PolicyPick = true
			}
		}
	}
}

// RescoreShadowPolicyPicks recomputes policy_pick for all stored shadow trades (once after upgrade).
func (e *Engine) RescoreShadowPolicyPicks() (updated int, err error) {
	if e.database == nil || e.model == nil {
		return 0, nil
	}
	rows, err := e.database.ListShadowTradesForPolicyRescore()
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	trades := make([]shadowlab.ClosedTrade, 0, len(rows))
	for _, r := range rows {
		feat, _ := ml.UnmarshalFeatures(r.FeaturesJSON)
		trades = append(trades, shadowlab.ClosedTrade{
			ID: r.ID, Indicator: r.Indicator, Symbol: r.Symbol, Side: r.Side,
			Profile: r.Profile, EntryTS: r.EntryTS, Features: feat,
		})
	}
	e.markPolicyPicks(trades)
	for _, tr := range trades {
		if e.database.SetShadowPolicyPick(tr.ID, tr.PolicyPick) == nil {
			updated++
		}
	}
	return updated, nil
}
