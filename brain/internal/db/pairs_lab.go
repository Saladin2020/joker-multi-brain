package db

import (
	"strings"
	"time"
)

func (d *DB) InsertPairsLabTrade(id, key, a, b, side string, entryZ, exitZ, profitBps float64, entryTS, exitTS string, holdMin float64, exitReason, reason, featuresJSON string) error {
	_, err := d.sql.Exec(`INSERT OR REPLACE INTO pairs_lab_trades(
id,pair_key,a,b,side,entry_z,exit_z,profit_bps,entry_ts,exit_ts,hold_min,exit_reason,reason,features_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, key, a, b, side, entryZ, exitZ, profitBps, entryTS, exitTS, holdMin, exitReason, reason, featuresJSON)
	return err
}

func (d *DB) EnsurePairsLabStatus(key, status string) error {
	if status == "" {
		status = "lab"
	}
	_, err := d.sql.Exec(`INSERT INTO pairs_lab_status(pair_key,status) VALUES(?,?)
ON CONFLICT(pair_key) DO NOTHING`, key, status)
	return err
}

func (d *DB) SetPairsLabStatus(key, status, note string) error {
	_ = d.EnsurePairsLabStatus(key, "lab")
	now := time.Now().Format(time.RFC3339)
	if status == "live" || status == "candidate" {
		_, err := d.sql.Exec(`UPDATE pairs_lab_status SET status=?, note=?, promoted_at=? WHERE pair_key=?`,
			status, note, now, key)
		return err
	}
	_, err := d.sql.Exec(`UPDATE pairs_lab_status SET status=?, note=? WHERE pair_key=?`,
		status, note, key)
	return err
}

func (d *DB) MarkPairsLabDemoted(key, status, note string) error {
	if status == "" {
		status = "candidate"
	}
	_ = d.EnsurePairsLabStatus(key, "lab")
	now := time.Now().Format(time.RFC3339)
	_, err := d.sql.Exec(`UPDATE pairs_lab_status SET status=?, note=?, demoted_at=? WHERE pair_key=?`,
		status, note, now, key)
	return err
}

func (d *DB) GetPairsLabStatus(key string) string {
	var st string
	_ = d.sql.QueryRow(`SELECT status FROM pairs_lab_status WHERE pair_key=?`, key).Scan(&st)
	if st == "" {
		return "lab"
	}
	return st
}

func (d *DB) ListPairsLabByStatus(status string) []string {
	rows, err := d.sql.Query(`SELECT pair_key FROM pairs_lab_status WHERE status=?`, status)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil && k != "" {
			out = append(out, k)
		}
	}
	return out
}

func (d *DB) PairsLabRecentlyPromoted(key string, withinHours float64) bool {
	if withinHours <= 0 {
		return false
	}
	var at string
	_ = d.sql.QueryRow(`SELECT COALESCE(promoted_at,'') FROM pairs_lab_status WHERE pair_key=?`, key).Scan(&at)
	if at == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return false
	}
	return time.Since(t).Hours() < withinHours
}

func (d *DB) PairsLabRecentlyDemoted(key string, cooldownHours float64) bool {
	if cooldownHours <= 0 {
		return false
	}
	var at string
	_ = d.sql.QueryRow(`SELECT COALESCE(demoted_at,'') FROM pairs_lab_status WHERE pair_key=?`, key).Scan(&at)
	if at == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return false
	}
	return time.Since(t).Hours() < cooldownHours
}

// PairsLabPaperStat is expectancy from continuous paper baskets.
type PairsLabPaperStat struct {
	Key        string
	N          int
	Wins       int
	HitRate    float64
	SumBps     float64
	ExpectBps  float64
	Status     string
	Promotable bool
}

func (d *DB) PairsLabPaperStats(minN int, minHit, minExpect float64) []PairsLabPaperStat {
	return d.PairsLabPaperStatsRecent(0, minN, minHit, minExpect)
}

// PairsLabPaperStatsRecent scores pairs using exit_ts within recentDays (0 = all history).
func (d *DB) PairsLabPaperStatsRecent(recentDays, minN int, minHit, minExpect float64) []PairsLabPaperStat {
	rows, err := d.sql.Query(`SELECT pair_key, profit_bps, COALESCE(exit_ts,''), COALESCE(entry_ts,'') FROM pairs_lab_trades`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	cutoff := time.Time{}
	if recentDays > 0 {
		cutoff = time.Now().Add(-time.Duration(recentDays) * 24 * time.Hour)
	}
	type agg struct {
		n, wins int
		sum     float64
	}
	by := map[string]*agg{}
	for rows.Next() {
		var key, exitTS, entryTS string
		var bps float64
		if rows.Scan(&key, &bps, &exitTS, &entryTS) != nil || key == "" {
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
		a := by[key]
		if a == nil {
			a = &agg{}
			by[key] = a
		}
		a.n++
		a.sum += bps
		if bps > 0 {
			a.wins++
		}
	}
	statusRows, _ := d.sql.Query(`SELECT pair_key, status FROM pairs_lab_status`)
	stMap := map[string]string{}
	if statusRows != nil {
		defer statusRows.Close()
		for statusRows.Next() {
			var k, s string
			if statusRows.Scan(&k, &s) == nil {
				stMap[strings.ToUpper(k)] = s
			}
		}
	}
	out := make([]PairsLabPaperStat, 0, len(by))
	for k, a := range by {
		s := PairsLabPaperStat{Key: k, N: a.n, Wins: a.wins, SumBps: a.sum}
		if a.n > 0 {
			s.HitRate = float64(a.wins) / float64(a.n)
			s.ExpectBps = a.sum / float64(a.n)
		}
		s.Status = stMap[strings.ToUpper(k)]
		if s.Status == "" {
			s.Status = "lab"
		}
		s.Promotable = a.n >= minN && s.HitRate >= minHit && s.ExpectBps > minExpect && s.Status == "lab"
		out = append(out, s)
	}
	return out
}

func (d *DB) PairsLabPaperStatFor(key string) PairsLabPaperStat {
	return d.PairsLabPaperStatRecentFor(key, 0)
}

func (d *DB) PairsLabPaperStatRecentFor(key string, recentDays int) PairsLabPaperStat {
	key = strings.ToUpper(key)
	for _, s := range d.PairsLabPaperStatsRecent(recentDays, 1, 0, -1e9) {
		if strings.EqualFold(s.Key, key) {
			s.Status = d.GetPairsLabStatus(key)
			return s
		}
	}
	return PairsLabPaperStat{Key: key, Status: d.GetPairsLabStatus(key)}
}

// PairsLabTradeRow is one paper basket close.
type PairsLabTradeRow struct {
	ID           string
	Key          string
	A, B         string
	Side         string
	EntryZ       float64
	ExitZ        float64
	ProfitBps    float64
	EntryTS      string
	ExitTS       string
	HoldMin      float64
	ExitReason   string
	Reason       string
	FeaturesJSON string
}

func (d *DB) ListPairsLabTradesByKey(key string, limit int) ([]PairsLabTradeRow, error) {
	if limit <= 0 {
		limit = 400
	}
	rows, err := d.sql.Query(`SELECT id,pair_key,a,b,side,entry_z,exit_z,profit_bps,entry_ts,exit_ts,hold_min,
COALESCE(exit_reason,''),COALESCE(reason,''),COALESCE(features_json,'')
FROM pairs_lab_trades WHERE pair_key=? ORDER BY exit_ts DESC LIMIT ?`, key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PairsLabTradeRow{}
	for rows.Next() {
		var t PairsLabTradeRow
		if rows.Scan(&t.ID, &t.Key, &t.A, &t.B, &t.Side, &t.EntryZ, &t.ExitZ, &t.ProfitBps,
			&t.EntryTS, &t.ExitTS, &t.HoldMin, &t.ExitReason, &t.Reason, &t.FeaturesJSON) != nil {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (d *DB) GetPairsLabNote(key string) string {
	var note string
	_ = d.sql.QueryRow(`SELECT COALESCE(note,'') FROM pairs_lab_status WHERE pair_key=?`, key).Scan(&note)
	return note
}
