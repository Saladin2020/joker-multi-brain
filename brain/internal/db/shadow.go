package db

import (
	"math"
	"sort"
	"strings"
	"time"
)

func (d *DB) InsertShadowTrade(id, indicator, symbol, side, profile string, entry, exit, profitBps, tpBps, slBps float64, entryTS, exitTS string, holdMin float64, exitReason, reason, featuresJSON string, policyPick bool) error {
	pp := 0
	if policyPick {
		pp = 1
	}
	_, err := d.sql.Exec(`INSERT OR REPLACE INTO shadow_trades(
id,indicator,symbol,side,entry,exit,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,features_json,profile,tp_bps,sl_bps,policy_pick)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, indicator, symbol, side, entry, exit, profitBps, entryTS, exitTS, holdMin, exitReason, reason, featuresJSON, profile, tpBps, slBps, pp)
	return err
}

// ShadowTradeInsert is one row for batched backfill inserts.
type ShadowTradeInsert struct {
	ID, Indicator, Symbol, Side, Profile string
	Entry, Exit, ProfitBps, TPBps, SLBps float64
	EntryTS, ExitTS                      string
	HoldMin                              float64
	ExitReason, Reason, FeaturesJSON     string
	PolicyPick                           bool
}

// InsertShadowTradesBatch writes many shadow trades in one transaction.
func (d *DB) InsertShadowTradesBatch(rows []ShadowTradeInsert) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO shadow_trades(
id,indicator,symbol,side,entry,exit,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,features_json,profile,tp_bps,sl_bps,policy_pick)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		pp := 0
		if r.PolicyPick {
			pp = 1
		}
		if _, err := stmt.Exec(r.ID, r.Indicator, r.Symbol, r.Side, r.Entry, r.Exit, r.ProfitBps,
			r.EntryTS, r.ExitTS, r.HoldMin, r.ExitReason, r.Reason, r.FeaturesJSON, r.Profile, r.TPBps, r.SLBps, pp); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// SetShadowPolicyPick marks whether a closed dual-side leg is the ML policy pick.
func (d *DB) SetShadowPolicyPick(id string, pick bool) error {
	pp := 0
	if pick {
		pp = 1
	}
	_, err := d.sql.Exec(`UPDATE shadow_trades SET policy_pick=? WHERE id=?`, pp, id)
	return err
}

func (d *DB) EnsureShadowIndicator(indicator, status string) error {
	if status == "" {
		status = "lab"
	}
	_, err := d.sql.Exec(`INSERT INTO shadow_indicators(indicator,status) VALUES(?,?)
ON CONFLICT(indicator) DO NOTHING`, indicator, status)
	return err
}

func (d *DB) ListLiveShadowIndicators() []string {
	rows, err := d.sql.Query(`SELECT indicator FROM shadow_indicators WHERE status='live'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			out = append(out, id)
		}
	}
	return out
}

// MarkShadowDemoted sets status + demoted_at timestamp (hysteresis).
func (d *DB) MarkShadowDemoted(indicator, status, note string) error {
	if status == "" {
		status = "candidate"
	}
	now := time.Now().Format(time.RFC3339)
	_, _ = d.sql.Exec(`INSERT INTO shadow_indicators(indicator,status,note) VALUES(?,?,?)
ON CONFLICT(indicator) DO NOTHING`, indicator, "lab", "")
	if status == "lab" {
		_, err := d.sql.Exec(`UPDATE shadow_indicators SET status=?, note=?, demoted_at=?, live_profile='', live_tp_bps=0, live_sl_bps=0, live_hold_min=0, live_symbols='' WHERE indicator=?`,
			status, note, now, indicator)
		return err
	}
	_, err := d.sql.Exec(`UPDATE shadow_indicators SET status=?, note=?, demoted_at=? WHERE indicator=?`,
		status, note, now, indicator)
	return err
}

// ShadowDemotedAt returns demoted_at or empty.
func (d *DB) ShadowDemotedAt(indicator string) string {
	var at string
	_ = d.sql.QueryRow(`SELECT COALESCE(demoted_at,'') FROM shadow_indicators WHERE indicator=?`, indicator).Scan(&at)
	return at
}

// RecentlyDemoted is true if demoted within cooldownHours.
func (d *DB) RecentlyDemoted(indicator string, cooldownHours float64) bool {
	return d.DemoteCooldownLeftH(indicator, cooldownHours) > 0
}

// DemoteCooldownLeftH returns hours remaining before re-promote is allowed (0 = ok).
func (d *DB) DemoteCooldownLeftH(indicator string, cooldownHours float64) float64 {
	if cooldownHours <= 0 {
		return 0
	}
	at := d.ShadowDemotedAt(indicator)
	if at == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return 0
	}
	left := cooldownHours - time.Since(t).Hours()
	if left < 0 {
		return 0
	}
	return left
}

// ClearShadowDemotedAt clears demote hysteresis (manual force promote).
func (d *DB) ClearShadowDemotedAt(indicator string) error {
	_, err := d.sql.Exec(`UPDATE shadow_indicators SET demoted_at='' WHERE indicator=?`, indicator)
	return err
}

// ShadowPromotedAt returns promoted_at or empty.
func (d *DB) ShadowPromotedAt(indicator string) string {
	var at string
	_ = d.sql.QueryRow(`SELECT COALESCE(promoted_at,'') FROM shadow_indicators WHERE indicator=?`, indicator).Scan(&at)
	return at
}

// RecentlyPromoted is true if promoted within graceHours (skip auto-demote).
func (d *DB) RecentlyPromoted(indicator string, graceHours float64) bool {
	if graceHours <= 0 {
		return false
	}
	at := d.ShadowPromotedAt(indicator)
	if at == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return false
	}
	return time.Since(t).Hours() < graceHours
}

func (d *DB) GetShadowStatus(indicator string) string {
	var st string
	err := d.sql.QueryRow(`SELECT status FROM shadow_indicators WHERE indicator=?`, indicator).Scan(&st)
	if err != nil || st == "" {
		return "lab"
	}
	return st
}

func (d *DB) SetShadowStatus(indicator, status, note string) error {
	_, _ = d.sql.Exec(`INSERT INTO shadow_indicators(indicator,status,note) VALUES(?,?,?)
ON CONFLICT(indicator) DO NOTHING`, indicator, "lab", "")
	promoted := ""
	if status == "live" || status == "candidate" {
		promoted = time.Now().Format(time.RFC3339)
	}
	_, err := d.sql.Exec(`UPDATE shadow_indicators SET status=?, note=?, promoted_at=CASE WHEN ?!='' THEN ? ELSE promoted_at END WHERE indicator=?`,
		status, note, promoted, promoted, indicator)
	return err
}

// ShadowLiveExit is the TP/SL frozen at promote time (from best lab profile).
type ShadowLiveExit struct {
	Profile string  `json:"profile"`
	TPBps   float64 `json:"tp_bps"`
	SLBps   float64 `json:"sl_bps"`
	HoldMin float64 `json:"hold_min"`
	OK      bool    `json:"ok"`
}

func (d *DB) SetShadowLiveExit(indicator string, ex ShadowLiveExit) error {
	_, _ = d.sql.Exec(`INSERT INTO shadow_indicators(indicator,status) VALUES(?,?)
ON CONFLICT(indicator) DO NOTHING`, indicator, "lab")
	_, err := d.sql.Exec(`UPDATE shadow_indicators SET live_profile=?, live_tp_bps=?, live_sl_bps=?, live_hold_min=? WHERE indicator=?`,
		ex.Profile, ex.TPBps, ex.SLBps, ex.HoldMin, indicator)
	return err
}

func (d *DB) GetShadowLiveExit(indicator string) ShadowLiveExit {
	var ex ShadowLiveExit
	err := d.sql.QueryRow(`SELECT COALESCE(live_profile,''), COALESCE(live_tp_bps,0), COALESCE(live_sl_bps,0), COALESCE(live_hold_min,0)
FROM shadow_indicators WHERE indicator=?`, indicator).Scan(&ex.Profile, &ex.TPBps, &ex.SLBps, &ex.HoldMin)
	if err != nil || ex.TPBps <= 0 || ex.SLBps <= 0 {
		return ShadowLiveExit{}
	}
	ex.OK = true
	return ex
}

// SetShadowLiveSymbols freezes allowed pairs (comma-separated) at promote/update.
func (d *DB) SetShadowLiveSymbols(indicator string, symbols []string) error {
	_, _ = d.sql.Exec(`INSERT INTO shadow_indicators(indicator,status) VALUES(?,?)
ON CONFLICT(indicator) DO NOTHING`, indicator, "lab")
	joined := strings.Join(symbols, ",")
	_, err := d.sql.Exec(`UPDATE shadow_indicators SET live_symbols=? WHERE indicator=?`, joined, indicator)
	return err
}

// GetShadowLiveSymbols returns frozen pair allow-list (may be empty).
func (d *DB) GetShadowLiveSymbols(indicator string) []string {
	var raw string
	_ = d.sql.QueryRow(`SELECT COALESCE(live_symbols,'') FROM shadow_indicators WHERE indicator=?`, indicator).Scan(&raw)
	return splitCSV(raw)
}

func splitCSV(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ShadowSymbolStats aggregates dual-side lab results per symbol for one indicator.
// Prefer policy_pick legs for N/Expect/Hit (what ML would trade); buy/sell expect still dual.
func (d *DB) ShadowSymbolStats(indicator string) []ShadowSymbolStat {
	rows, err := d.sql.Query(`SELECT symbol, side, profit_bps, COALESCE(policy_pick,0) FROM shadow_trades WHERE indicator=?`, indicator)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type agg struct {
		dualN, dualWins, buyN, sellN, polN, polWins int
		dualSum, buySum, sellSum, polSum            float64
	}
	by := map[string]*agg{}
	for rows.Next() {
		var sym, side string
		var bps float64
		var pp int
		if rows.Scan(&sym, &side, &bps, &pp) != nil || sym == "" {
			continue
		}
		a := by[sym]
		if a == nil {
			a = &agg{}
			by[sym] = a
		}
		a.dualN++
		a.dualSum += bps
		if bps > 0 {
			a.dualWins++
		}
		if strings.EqualFold(side, "buy") {
			a.buyN++
			a.buySum += bps
		} else {
			a.sellN++
			a.sellSum += bps
		}
		if pp == 1 {
			a.polN++
			a.polSum += bps
			if bps > 0 {
				a.polWins++
			}
		}
	}
	for _, a := range by {
		if a.polN == 0 {
			a.polN, a.polSum, a.polWins = a.dualN, a.dualSum, a.dualWins
		}
	}
	out := make([]ShadowSymbolStat, 0, len(by))
	for sym, a := range by {
		st := ShadowSymbolStat{Symbol: sym, N: a.polN, Wins: a.polWins, BuyN: a.buyN, SellN: a.sellN}
		if a.polN > 0 {
			st.HitRate = float64(a.polWins) / float64(a.polN)
			st.ExpectBps = a.polSum / float64(a.polN)
		}
		if a.buyN > 0 {
			st.BuyExpect = a.buySum / float64(a.buyN)
		}
		if a.sellN > 0 {
			st.SellExpect = a.sellSum / float64(a.sellN)
		}
		if a.buyN > 0 && a.sellN > 0 {
			if st.BuyExpect >= st.SellExpect {
				st.BestSide = "buy"
			} else {
				st.BestSide = "sell"
			}
		} else if a.buyN > 0 {
			st.BestSide = "buy"
		} else if a.sellN > 0 {
			st.BestSide = "sell"
		}
		out = append(out, st)
	}
	// sort by expect desc
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].ExpectBps > out[i].ExpectBps || (out[j].ExpectBps == out[i].ExpectBps && out[j].N > out[i].N) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// BestShadowSymbols returns top-K pairs with enough samples.
// minExpect: require ExpectBps > minExpect (use 0 to keep only +EV pairs).
func (d *DB) BestShadowSymbols(indicator string, minN, topK int) []ShadowSymbolStat {
	return d.BestShadowSymbolsMinExpect(indicator, minN, topK, math.Inf(-1))
}

// BestShadowSymbolsMinExpect like BestShadowSymbols but drops pairs with ExpectBps <= minExpect.
func (d *DB) BestShadowSymbolsMinExpect(indicator string, minN, topK int, minExpect float64) []ShadowSymbolStat {
	if minN <= 0 {
		minN = 20
	}
	if topK <= 0 {
		topK = 3
	}
	all := d.ShadowSymbolStats(indicator)
	out := make([]ShadowSymbolStat, 0, topK)
	for _, s := range all {
		if s.N < minN {
			continue
		}
		if s.ExpectBps <= minExpect {
			continue
		}
		out = append(out, s)
		if len(out) >= topK {
			break
		}
	}
	// fallback: if nothing +EV with minN, take best +EV regardless of N
	if len(out) == 0 && len(all) > 0 && !math.IsInf(minExpect, -1) {
		for _, s := range all {
			if s.ExpectBps <= minExpect {
				continue
			}
			out = append(out, s)
			if len(out) >= topK {
				break
			}
		}
	}
	// last resort only when minExpect is unrestricted
	if len(out) == 0 && len(all) > 0 && math.IsInf(minExpect, -1) {
		tmp := append([]ShadowSymbolStat{}, all...)
		for i := 0; i < len(tmp); i++ {
			for j := i + 1; j < len(tmp); j++ {
				if tmp[j].N > tmp[i].N || (tmp[j].N == tmp[i].N && tmp[j].ExpectBps > tmp[i].ExpectBps) {
					tmp[i], tmp[j] = tmp[j], tmp[i]
				}
			}
		}
		for i := 0; i < len(tmp) && i < topK; i++ {
			out = append(out, tmp[i])
		}
	}
	return out
}

// SymbolNames extracts symbol strings.
func SymbolNames(stats []ShadowSymbolStat) []string {
	out := make([]string, 0, len(stats))
	for _, s := range stats {
		out = append(out, s.Symbol)
	}
	return out
}

type ShadowTradeRow struct {
	ID           string  `json:"id"`
	Indicator    string  `json:"indicator"`
	Symbol       string  `json:"symbol"`
	Side         string  `json:"side"`
	Profile      string  `json:"profile,omitempty"`
	Entry        float64 `json:"entry"`
	Exit         float64 `json:"exit"`
	ProfitBps    float64 `json:"profit_bps"`
	TPBps        float64 `json:"tp_bps,omitempty"`
	SLBps        float64 `json:"sl_bps,omitempty"`
	EntryTS      string  `json:"entry_ts"`
	ExitTS       string  `json:"exit_ts"`
	HoldMin      float64 `json:"hold_min"`
	ExitReason   string  `json:"exit_reason"`
	Reason       string  `json:"reason"`
	FeaturesJSON string  `json:"features_json,omitempty"`
	PolicyPick   bool    `json:"policy_pick,omitempty"`
}

func (d *DB) ListShadowTrades(limit int) ([]ShadowTradeRow, error) {
	return d.listShadowTradesQuery(`SELECT id,indicator,symbol,side,entry,exit,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,
COALESCE(profile,''),COALESCE(tp_bps,0),COALESCE(sl_bps,0),COALESCE(features_json,''),COALESCE(policy_pick,0)
FROM shadow_trades ORDER BY exit_ts DESC LIMIT ?`, limit)
}

func (d *DB) ListShadowTradesByIndicator(indicator string, limit int) ([]ShadowTradeRow, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.sql.Query(`SELECT id,indicator,symbol,side,entry,exit,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,
COALESCE(profile,''),COALESCE(tp_bps,0),COALESCE(sl_bps,0),COALESCE(features_json,''),COALESCE(policy_pick,0)
FROM shadow_trades WHERE indicator=? ORDER BY exit_ts DESC LIMIT ?`, indicator, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanShadowTradeRows(rows)
}

// ListShadowTradesForPolicyRescore returns all trades needed to retag ML policy picks.
func (d *DB) ListShadowTradesForPolicyRescore() ([]ShadowTradeRow, error) {
	rows, err := d.sql.Query(`SELECT id,indicator,symbol,side,entry,exit,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,
COALESCE(profile,''),COALESCE(tp_bps,0),COALESCE(sl_bps,0),COALESCE(features_json,''),COALESCE(policy_pick,0)
FROM shadow_trades`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanShadowTradeRows(rows)
}

// CountShadowPolicyPicks returns how many legs are tagged as ML policy.
func (d *DB) CountShadowPolicyPicks() int {
	var n int
	_ = d.sql.QueryRow(`SELECT COUNT(1) FROM shadow_trades WHERE COALESCE(policy_pick,0)=1`).Scan(&n)
	return n
}

// CountShadowIndicators is the trial count for multiple-testing promote gates.
func (d *DB) CountShadowIndicators() int {
	var n int
	_ = d.sql.QueryRow(`SELECT COUNT(1) FROM shadow_indicators`).Scan(&n)
	return n
}

func (d *DB) listShadowTradesQuery(q string, limit int) ([]ShadowTradeRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanShadowTradeRows(rows)
}

func scanShadowTradeRows(rows interface {
	Next() bool
	Scan(dest ...any) error
}) ([]ShadowTradeRow, error) {
	out := []ShadowTradeRow{}
	for rows.Next() {
		var t ShadowTradeRow
		var pp int
		if err := rows.Scan(&t.ID, &t.Indicator, &t.Symbol, &t.Side, &t.Entry, &t.Exit, &t.ProfitBps, &t.EntryTS, &t.ExitTS, &t.HoldMin, &t.ExitReason, &t.Reason,
			&t.Profile, &t.TPBps, &t.SLBps, &t.FeaturesJSON, &pp); err != nil {
			return nil, err
		}
		t.PolicyPick = pp == 1
		out = append(out, t)
	}
	return out, nil
}

type ShadowIndStat struct {
	Indicator   string  `json:"indicator"`
	LabelTH     string  `json:"label_th,omitempty"`
	Status      string  `json:"status"`
	Closed      int     `json:"closed"` // dual-side legs total
	Wins        int     `json:"wins"`
	Losses      int     `json:"losses"`
	HitRate     float64 `json:"hit_rate"`   // POLICY hit (primary score)
	ExpectBps   float64 `json:"expect_bps"` // POLICY expect (primary score)
	SumBps      float64 `json:"sum_bps"`
	DualHit     float64 `json:"dual_hit_rate"`
	DualExpect  float64 `json:"dual_expect_bps"`
	PolicyN     int     `json:"policy_n"`
	PolicyWins  int     `json:"policy_wins"`
	SidePickN   int     `json:"side_pick_n"`   // dual pairs where both sides closed
	SidePickHit int     `json:"side_pick_hit"` // ML picked the better side
	SidePickAcc float64 `json:"side_pick_acc"`
	BuyWins     int     `json:"buy_wins"`
	SellWins    int     `json:"sell_wins"`
	BuyN        int     `json:"buy_n"`
	SellN       int     `json:"sell_n"`
	Promotable  bool    `json:"promotable"`
	Note        string  `json:"note,omitempty"`
	BestProfile string  `json:"best_profile,omitempty"`
	BestTPBps   float64 `json:"best_tp_bps,omitempty"`
	BestSLBps   float64 `json:"best_sl_bps,omitempty"`
	BestHoldMin float64 `json:"best_hold_min,omitempty"`
	BestExpect  float64 `json:"best_expect_bps,omitempty"`
	LiveProfile string  `json:"live_profile,omitempty"`
	LiveTPBps   float64 `json:"live_tp_bps,omitempty"`
	LiveSLBps   float64 `json:"live_sl_bps,omitempty"`
}

type ShadowProfileStat struct {
	Profile   string  `json:"profile"`
	N         int     `json:"n"`
	Wins      int     `json:"wins"`
	HitRate   float64 `json:"hit_rate"`
	ExpectBps float64 `json:"expect_bps"`
	AvgTPBps  float64 `json:"avg_tp_bps"`
	AvgSLBps  float64 `json:"avg_sl_bps"`
	AvgHold   float64 `json:"avg_hold_min"`
}

// ShadowSymbolStat is per-pair performance inside one indicator system.
type ShadowSymbolStat struct {
	Symbol     string  `json:"symbol"`
	N          int     `json:"n"`
	Wins       int     `json:"wins"`
	HitRate    float64 `json:"hit_rate"`
	ExpectBps  float64 `json:"expect_bps"`
	BuyN       int     `json:"buy_n"`
	SellN      int     `json:"sell_n"`
	BuyExpect  float64 `json:"buy_expect_bps"`
	SellExpect float64 `json:"sell_expect_bps"`
	BestSide   string  `json:"best_side,omitempty"` // buy|sell from dual-side expect
}

// BestShadowExit picks the lab profile with highest expectancy (minN samples).
func (d *DB) BestShadowExit(indicator string, minN int) (ShadowLiveExit, ShadowProfileStat) {
	if minN <= 0 {
		minN = 12
	}
	profiles := d.ShadowProfileStats(indicator)
	best := ShadowProfileStat{}
	found := false
	for _, p := range profiles {
		if p.N < minN {
			continue
		}
		if !found || p.ExpectBps > best.ExpectBps {
			best = p
			found = true
		}
	}
	// fallback: any profile with most N
	if !found {
		for _, p := range profiles {
			if !found || p.N > best.N || (p.N == best.N && p.ExpectBps > best.ExpectBps) {
				best = p
				found = true
			}
		}
	}
	if !found || best.AvgTPBps <= 0 || best.AvgSLBps <= 0 {
		return ShadowLiveExit{}, best
	}
	hold := best.AvgHold
	if hold < 15 {
		hold = 60
	}
	return ShadowLiveExit{
		Profile: best.Profile, TPBps: best.AvgTPBps, SLBps: best.AvgSLBps, HoldMin: hold, OK: true,
	}, best
}

func (d *DB) ShadowProfileStats(indicator string) []ShadowProfileStat {
	rows, err := d.sql.Query(`SELECT COALESCE(NULLIF(profile,''),'unknown'), profit_bps, COALESCE(tp_bps,0), COALESCE(sl_bps,0), COALESCE(hold_min,0)
FROM shadow_trades WHERE indicator=?`, indicator)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type agg struct {
		n, wins           int
		sum, tp, sl, hold float64
	}
	by := map[string]*agg{}
	for rows.Next() {
		var prof string
		var bps, tp, sl, hold float64
		if rows.Scan(&prof, &bps, &tp, &sl, &hold) != nil {
			continue
		}
		a := by[prof]
		if a == nil {
			a = &agg{}
			by[prof] = a
		}
		a.n++
		a.sum += bps
		if bps > 0 {
			a.wins++
		}
		if tp > 0 {
			a.tp += tp
		}
		if sl > 0 {
			a.sl += sl
		}
		a.hold += hold
	}
	out := []ShadowProfileStat{}
	for prof, a := range by {
		exp, hit := 0.0, 0.0
		if a.n > 0 {
			exp = a.sum / float64(a.n)
			hit = float64(a.wins) / float64(a.n)
		}
		avgTP, avgSL, avgHold := 0.0, 0.0, 0.0
		if a.n > 0 {
			avgTP = a.tp / float64(a.n)
			avgSL = a.sl / float64(a.n)
			avgHold = a.hold / float64(a.n)
		}
		// parse from id style if columns empty — skip
		out = append(out, ShadowProfileStat{
			Profile: prof, N: a.n, Wins: a.wins, HitRate: hit, ExpectBps: exp,
			AvgTPBps: avgTP, AvgSLBps: avgSL, AvgHold: avgHold,
		})
	}
	return out
}

func (d *DB) ShadowStats(promoteMinN int, promoteHit, promoteExpect float64) []ShadowIndStat {
	return d.ShadowStatsRecent(0, promoteMinN, promoteHit, promoteExpect)
}

// ShadowStatsRecent scores indicators using trades with exit_ts within recentDays.
// recentDays<=0 means all history (audit/UI). Gates should pass 7–21 days — never delete rows.
func (d *DB) ShadowStatsRecent(recentDays, promoteMinN int, promoteHit, promoteExpect float64) []ShadowIndStat {
	rows, err := d.sql.Query(`SELECT indicator, symbol, side, profit_bps, COALESCE(policy_pick,0), COALESCE(profile,''), COALESCE(entry_ts,''), COALESCE(exit_ts,'')
FROM shadow_trades`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	cutoff := time.Time{}
	if recentDays > 0 {
		cutoff = time.Now().Add(-time.Duration(recentDays) * 24 * time.Hour)
	}

	type agg struct {
		dualN, dualWins, dualLosses, buyN, sellN, buyW, sellW int
		dualSum                                                 float64
		polN, polWins, polLosses                                int
		polSum                                                  float64
		sidePickN, sidePickHit                                  int
	}
	type leg struct {
		side string
		bps  float64
		pp   bool
	}
	by := map[string]*agg{}
	pairs := map[string][]leg{} // ind|sym|prof|entry → legs
	for rows.Next() {
		var ind, sym, side, prof, entryTS, exitTS string
		var bps float64
		var pp int
		if rows.Scan(&ind, &sym, &side, &bps, &pp, &prof, &entryTS, &exitTS) != nil || ind == "" {
			continue
		}
		if !cutoff.IsZero() {
			ts := exitTS
			if ts == "" {
				ts = entryTS
			}
			t, err := time.Parse(time.RFC3339, ts)
			if err != nil || t.Before(cutoff) {
				continue
			}
		}
		a := by[ind]
		if a == nil {
			a = &agg{}
			by[ind] = a
		}
		a.dualN++
		a.dualSum += bps
		if bps > 0 {
			a.dualWins++
		} else if bps < 0 {
			a.dualLosses++
		}
		if strings.EqualFold(side, "buy") {
			a.buyN++
			if bps > 0 {
				a.buyW++
			}
		} else {
			a.sellN++
			if bps > 0 {
				a.sellW++
			}
		}
		if pp == 1 {
			a.polN++
			a.polSum += bps
			if bps > 0 {
				a.polWins++
			} else if bps < 0 {
				a.polLosses++
			}
		}
		pk := ind + "|" + sym + "|" + prof + "|" + entryTS
		pairs[pk] = append(pairs[pk], leg{side: side, bps: bps, pp: pp == 1})
	}
	for pk, legs := range pairs {
		ind := strings.SplitN(pk, "|", 2)[0]
		a := by[ind]
		if a == nil || len(legs) < 2 {
			continue
		}
		var buyB, sellB float64
		var hasBuy, hasSell, hasPol bool
		var polSide string
		var polBps float64
		for _, L := range legs {
			if strings.EqualFold(L.side, "buy") {
				hasBuy, buyB = true, L.bps
			} else {
				hasSell, sellB = true, L.bps
			}
			if L.pp {
				hasPol, polSide, polBps = true, L.side, L.bps
			}
		}
		if !hasBuy || !hasSell || !hasPol {
			continue
		}
		a.sidePickN++
		better := "buy"
		if sellB > buyB {
			better = "sell"
		} else if sellB == buyB && polBps < 0 {
			// tie — count hit only if policy not losing uniquely; treat equal as hit if pick either
			better = polSide
		}
		if strings.EqualFold(polSide, better) {
			a.sidePickHit++
		}
	}

	statusRows, _ := d.sql.Query(`SELECT indicator, status, COALESCE(note,''), COALESCE(live_profile,''), COALESCE(live_tp_bps,0), COALESCE(live_sl_bps,0)
FROM shadow_indicators`)
	statusMap := map[string]string{}
	noteMap := map[string]string{}
	liveProf := map[string]string{}
	liveTP := map[string]float64{}
	liveSL := map[string]float64{}
	if statusRows != nil {
		defer statusRows.Close()
		for statusRows.Next() {
			var ind, st, note, lp string
			var ltp, lsl float64
			if statusRows.Scan(&ind, &st, &note, &lp, &ltp, &lsl) == nil {
				statusMap[ind] = st
				noteMap[ind] = note
				liveProf[ind] = lp
				liveTP[ind] = ltp
				liveSL[ind] = lsl
			}
		}
	}

	out := []ShadowIndStat{}
	for ind, a := range by {
		dualHit, dualExp := 0.0, 0.0
		if a.dualN > 0 {
			dualHit = float64(a.dualWins) / float64(a.dualN)
			dualExp = a.dualSum / float64(a.dualN)
		}
		// primary scoreboard = ML policy pick (fallback dual if never rescored)
		scoreN, scoreWins, scoreLosses, scoreSum := a.polN, a.polWins, a.polLosses, a.polSum
		if scoreN == 0 {
			scoreN, scoreWins, scoreLosses, scoreSum = a.dualN, a.dualWins, a.dualLosses, a.dualSum
		}
		hit, exp := 0.0, 0.0
		if scoreN > 0 {
			hit = float64(scoreWins) / float64(scoreN)
			exp = scoreSum / float64(scoreN)
		}
		sideAcc := 0.0
		if a.sidePickN > 0 {
			sideAcc = float64(a.sidePickHit) / float64(a.sidePickN)
		}
		st := statusMap[ind]
		if st == "" {
			st = "lab"
		}
		promotable := scoreN >= promoteMinN && hit >= promoteHit && exp > promoteExpect && st == "lab"
		if st == "candidate" && scoreN >= promoteMinN && hit >= promoteHit && exp > promoteExpect {
			promotable = true
		}
		if st == "live" {
			promotable = false
		}
		best, pst := d.BestShadowExit(ind, 12)
		row := ShadowIndStat{
			Indicator: ind, Status: st, Closed: a.dualN, Wins: scoreWins, Losses: scoreLosses,
			HitRate: hit, ExpectBps: exp, SumBps: scoreSum,
			DualHit: dualHit, DualExpect: dualExp,
			PolicyN: a.polN, PolicyWins: a.polWins,
			SidePickN: a.sidePickN, SidePickHit: a.sidePickHit, SidePickAcc: sideAcc,
			BuyWins: a.buyW, SellWins: a.sellW, BuyN: a.buyN, SellN: a.sellN,
			Promotable: promotable, Note: noteMap[ind],
			LiveProfile: liveProf[ind], LiveTPBps: liveTP[ind], LiveSLBps: liveSL[ind],
		}
		if best.OK {
			row.BestProfile = best.Profile
			row.BestTPBps = best.TPBps
			row.BestSLBps = best.SLBps
			row.BestHoldMin = best.HoldMin
			row.BestExpect = pst.ExpectBps
		}
		out = append(out, row)
	}
	for ind, st := range statusMap {
		if _, ok := by[ind]; ok {
			continue
		}
		out = append(out, ShadowIndStat{
			Indicator: ind, Status: st, Note: noteMap[ind],
			LiveProfile: liveProf[ind], LiveTPBps: liveTP[ind], LiveSLBps: liveSL[ind],
		})
	}
	// Stable Lab order — Go map range otherwise reshuffles every refresh.
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := statusRank(out[i].Status), statusRank(out[j].Status)
		if ri != rj {
			return ri < rj
		}
		if out[i].ExpectBps != out[j].ExpectBps {
			return out[i].ExpectBps > out[j].ExpectBps
		}
		if out[i].PolicyN != out[j].PolicyN {
			return out[i].PolicyN > out[j].PolicyN
		}
		return out[i].Indicator < out[j].Indicator
	})
	return out
}

func statusRank(st string) int {
	switch st {
	case "live":
		return 0
	case "candidate":
		return 1
	default:
		return 2
	}
}
