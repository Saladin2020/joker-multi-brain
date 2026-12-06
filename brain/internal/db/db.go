package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type DB struct {
	sql *sql.DB
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	// WAL + busy_timeout: writers still serialize (MaxOpenConns=1) but avoid long
	// SQLITE_BUSY failures when a soft learn job yields between chunks.
	if _, err := sqlDB.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite pragma: %w", err)
	}
	d := &DB{sql: sqlDB}
	if err := d.migrate(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return d, nil
}

func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) migrate() error {
	_, err := d.sql.Exec(`
CREATE TABLE IF NOT EXISTS decisions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT NOT NULL,
  event TEXT,
  strategy TEXT,
  symbol TEXT,
  symbols TEXT,
  confidence REAL,
  decision TEXT,
  reasons TEXT,
  corr REAL,
  zscore REAL,
  arb_bps REAL,
  news TEXT,
  explain_json TEXT,
  created_at TEXT DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS trades (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ticket INTEGER,
  symbol TEXT,
  side TEXT,
  lots REAL,
  open_price REAL,
  close_price REAL,
  profit REAL,
  open_time TEXT,
  close_time TEXT,
  strategy TEXT,
  comment TEXT,
  features_json TEXT,
  created_at TEXT DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS ml_samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT,
  label REAL,
  zscore REAL,
  corr_break REAL,
  arb_bps REAL,
  ret REAL,
  news_near REAL,
  spread REAL,
  profit REAL,
  source TEXT
);
CREATE TABLE IF NOT EXISTS backtest_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT,
  report_json TEXT
);
CREATE TABLE IF NOT EXISTS equity_snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts TEXT NOT NULL,
  equity REAL,
  balance REAL,
  delta REAL,
  open_trades INTEGER,
  heat_pct REAL
);
CREATE INDEX IF NOT EXISTS idx_decisions_ts ON decisions(ts);
CREATE INDEX IF NOT EXISTS idx_trades_close ON trades(close_time);
CREATE INDEX IF NOT EXISTS idx_equity_ts ON equity_snapshots(ts);
CREATE TABLE IF NOT EXISTS shadow_trades (
  id TEXT PRIMARY KEY,
  indicator TEXT,
  symbol TEXT,
  side TEXT,
  entry REAL,
  exit REAL,
  profit_bps REAL,
  entry_ts TEXT,
  exit_ts TEXT,
  hold_min REAL,
  exit_reason TEXT,
  reason TEXT,
  features_json TEXT,
  created_at TEXT DEFAULT (datetime('now'))
);
CREATE TABLE IF NOT EXISTS shadow_indicators (
  indicator TEXT PRIMARY KEY,
  status TEXT NOT NULL DEFAULT 'lab',
  promoted_at TEXT,
  note TEXT,
  live_profile TEXT,
  live_tp_bps REAL,
  live_sl_bps REAL,
  live_hold_min REAL
);
CREATE INDEX IF NOT EXISTS idx_shadow_ind ON shadow_trades(indicator);
CREATE INDEX IF NOT EXISTS idx_shadow_exit ON shadow_trades(exit_ts);
`)
	if err != nil {
		return err
	}
	_, _ = d.sql.Exec(`ALTER TABLE ml_samples ADD COLUMN family TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE ml_samples ADD COLUMN features_json TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_trades ADD COLUMN profile TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_trades ADD COLUMN tp_bps REAL`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_trades ADD COLUMN sl_bps REAL`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN live_profile TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN live_tp_bps REAL`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN live_sl_bps REAL`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN live_hold_min REAL`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN demoted_at TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_indicators ADD COLUMN live_symbols TEXT`)
	_, _ = d.sql.Exec(`ALTER TABLE shadow_trades ADD COLUMN policy_pick INTEGER DEFAULT 0`)
	_, _ = d.sql.Exec(`CREATE TABLE IF NOT EXISTS pairs_lab_trades (
  id TEXT PRIMARY KEY,
  pair_key TEXT,
  a TEXT,
  b TEXT,
  side TEXT,
  entry_z REAL,
  exit_z REAL,
  profit_bps REAL,
  entry_ts TEXT,
  exit_ts TEXT,
  hold_min REAL,
  exit_reason TEXT,
  reason TEXT,
  features_json TEXT,
  created_at TEXT DEFAULT (datetime('now'))
)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_pairs_lab_key ON pairs_lab_trades(pair_key)`)
	_, _ = d.sql.Exec(`CREATE TABLE IF NOT EXISTS pairs_lab_status (
  pair_key TEXT PRIMARY KEY,
  status TEXT NOT NULL DEFAULT 'lab',
  promoted_at TEXT,
  demoted_at TEXT,
  note TEXT
)`)
	_, _ = d.sql.Exec(`CREATE TABLE IF NOT EXISTS playbooks (
  id TEXT PRIMARY KEY,
  ts TEXT NOT NULL,
  title TEXT,
  mode TEXT,
  command TEXT,
  method_json TEXT,
  result_json TEXT,
  outcome TEXT,
  tags TEXT,
  created_at TEXT DEFAULT (datetime('now'))
)`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_playbooks_ts ON playbooks(ts DESC)`)
	return d.dedupeTradesAndUnique()
}

// dedupeTradesAndUnique keeps one row per ticket then enforces UNIQUE(ticket).
func (d *DB) dedupeTradesAndUnique() error {
	_, _ = d.sql.Exec(`
DELETE FROM trades WHERE id NOT IN (
  SELECT MAX(id) FROM trades GROUP BY ticket
)`)
	_, err := d.sql.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_trades_ticket ON trades(ticket)`)
	return err
}

func (d *DB) InsertDecision(ts, event, strategy, symbol, symbols string, conf float64, decision, reasons string, corr, z, arb float64, news string, explain []string) error {
	ej, _ := json.Marshal(explain)
	_, err := d.sql.Exec(`INSERT INTO decisions(ts,event,strategy,symbol,symbols,confidence,decision,reasons,corr,zscore,arb_bps,news,explain_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, ts, event, strategy, symbol, symbols, conf, decision, reasons, corr, z, arb, news, string(ej))
	return err
}

func (d *DB) ListDecisions(limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(`SELECT ts,event,strategy,symbol,symbols,confidence,decision,reasons,corr,zscore,arb_bps,news,explain_json
FROM decisions ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var ts, event, strategy, symbol, symbols, decision, reasons, news, ej string
		var conf, corr, z, arb float64
		if err := rows.Scan(&ts, &event, &strategy, &symbol, &symbols, &conf, &decision, &reasons, &corr, &z, &arb, &news, &ej); err != nil {
			return nil, err
		}
		var explain []string
		_ = json.Unmarshal([]byte(ej), &explain)
		out = append(out, map[string]any{
			"ts": ts, "event": event, "strategy": strategy, "symbol": symbol, "symbols": symbols,
			"confidence": conf, "decision": decision, "reasons": reasons,
			"corr": corr, "zscore": z, "arb_bps": arb, "news": news, "explain": explain,
		})
	}
	return out, nil
}

func (d *DB) UpsertTrade(ticket int, symbol, side string, lots, openPrice, closePrice, profit float64, openTime, closeTime, strategy, comment, featuresJSON string) error {
	strategy = ResolveStrategy(strategy, comment)
	_, err := d.sql.Exec(`INSERT INTO trades(ticket,symbol,side,lots,open_price,close_price,profit,open_time,close_time,strategy,comment,features_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(ticket) DO UPDATE SET
  symbol=excluded.symbol, side=excluded.side, lots=excluded.lots,
  open_price=excluded.open_price, close_price=excluded.close_price, profit=excluded.profit,
  open_time=excluded.open_time, close_time=excluded.close_time,
  strategy=excluded.strategy, comment=excluded.comment,
  features_json=CASE WHEN excluded.features_json!='' THEN excluded.features_json ELSE trades.features_json END`,
		ticket, symbol, side, lots, openPrice, closePrice, profit, openTime, closeTime, strategy, comment, featuresJSON)
	return err
}

func (d *DB) InsertMLSample(label, z, cb, arb, ret, news, spread, profit float64, source, family, featuresJSON string) error {
	_, err := d.sql.Exec(`INSERT INTO ml_samples(ts,label,zscore,corr_break,arb_bps,ret,news_near,spread,profit,source,family,features_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, time.Now().Format(time.RFC3339), label, z, cb, arb, ret, news, spread, profit, source, family, featuresJSON)
	return err
}

// MLSampleInsert is one row for InsertMLSamplesBatch.
type MLSampleInsert struct {
	Label, ZScore, CorrBreak, ArbBps, Ret, NewsNear, Spread, Profit float64
	Source, Family, FeaturesJSON                                    string
}

// InsertMLSamplesBatch writes many ml_samples in one transaction.
func (d *DB) InsertMLSamplesBatch(rows []MLSampleInsert) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO ml_samples(ts,label,zscore,corr_break,arb_bps,ret,news_near,spread,profit,source,family,features_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	ts := time.Now().Format(time.RFC3339)
	for _, r := range rows {
		if _, err := stmt.Exec(ts, r.Label, r.ZScore, r.CorrBreak, r.ArbBps, r.Ret, r.NewsNear, r.Spread, r.Profit,
			r.Source, r.Family, r.FeaturesJSON); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) GetTradeFeaturesJSON(ticket int) (string, bool) {
	if ticket <= 0 {
		return "", false
	}
	var raw string
	err := d.sql.QueryRow(`SELECT COALESCE(features_json,'') FROM trades WHERE ticket=? LIMIT 1`, ticket).Scan(&raw)
	if err != nil || raw == "" {
		return "", false
	}
	return raw, true
}

func (d *DB) ListMLSamples(limit int) ([]MLSample, error) {
	rows, err := d.sql.Query(`SELECT label,zscore,corr_break,arb_bps,ret,news_near,spread,profit,
COALESCE(source,''),COALESCE(family,''),COALESCE(features_json,'')
FROM ml_samples ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MLSample
	for rows.Next() {
		var s MLSample
		if err := rows.Scan(&s.Label, &s.ZScore, &s.CorrBreak, &s.ArbBps, &s.Ret, &s.NewsNear, &s.Spread, &s.Profit,
			&s.Source, &s.Family, &s.FeaturesJSON); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

type MLSample struct {
	Label, ZScore, CorrBreak, ArbBps, Ret, NewsNear, Spread, Profit float64
	Source, Family, FeaturesJSON                                    string
}

func (d *DB) SaveBacktest(report any) error {
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`INSERT INTO backtest_runs(ts,report_json) VALUES(?,?)`, time.Now().Format(time.RFC3339), string(b))
	return err
}

func (d *DB) LatestBacktest() (map[string]any, error) {
	var raw string
	err := d.sql.QueryRow(`SELECT report_json FROM backtest_runs ORDER BY id DESC LIMIT 1`).Scan(&raw)
	if err == sql.ErrNoRows {
		return map[string]any{"ok": false, "note": "no backtest yet"}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (d *DB) TradeStats() map[string]any {
	var n int
	var sum, wins float64
	_ = d.sql.QueryRow(`SELECT COUNT(*), COALESCE(SUM(profit),0), COALESCE(SUM(CASE WHEN profit>0 THEN 1 ELSE 0 END),0)
FROM (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u
JOIN trades t ON t.id = u.id`).Scan(&n, &sum, &wins)
	wr := 0.0
	losses := 0
	if n > 0 {
		wr = wins / float64(n) * 100
		losses = n - int(wins)
	}
	by := d.TradeStatsByStrategy()
	return map[string]any{
		"closed_trades": n, "wins": int(wins), "losses": losses,
		"net_profit": sum, "win_rate_pct": wr,
		"by_strategy": by, "ranking": by, // already sorted by net desc
	}
}

// ResolveStrategy maps MT4 comments (JMB|… or from/to #ticket) to a stable strategy id.
func ResolveStrategy(strategy, comment string) string {
	if key := normalizeStrategy(strategy); key != "unknown" && !isTicketNoise(key) {
		return key
	}
	if key := normalizeStrategy(parseJMBStrategy(comment)); key != "unknown" && !isTicketNoise(key) {
		return key
	}
	if key := normalizeStrategy(parseJMBStrategy(strategy)); key != "unknown" && !isTicketNoise(key) {
		return key
	}
	return "unknown"
}

func parseJMBStrategy(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "|")
	if len(parts) >= 2 {
		return strings.TrimSpace(parts[1])
	}
	return s
}

func isTicketNoise(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" || low == "unknown" {
		return true
	}
	if strings.Contains(low, "#") {
		return true
	}
	if strings.HasPrefix(low, "from ") || strings.HasPrefix(low, "to ") {
		return true
	}
	return false
}

func normalizeStrategy(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	low := strings.ToLower(s)
	if isTicketNoise(low) {
		return "unknown"
	}
	switch {
	case strings.Contains(low, "triangular"), strings.Contains(low, "tri") && strings.Contains(low, "arb"):
		return "triangular_arb"
	case strings.Contains(low, "stat_arb"), strings.Contains(low, "stat"):
		return "stat_arb"
	case strings.Contains(low, "breakout"):
		return "session_breakout"
	case strings.Contains(low, "news_fade"), strings.Contains(low, "news"):
		return "news_fade"
	case strings.Contains(low, "test_trade"), low == "test":
		return "test_trade"
	case low == "unknown":
		return "unknown"
	default:
		// keep short clean ids; drop long garbage
		if len(low) > 40 || strings.ContainsAny(low, " \t") {
			return "unknown"
		}
		return low
	}
}

type stratAgg struct {
	n, wins, losses int
	net, winSum, lossSum, holdSum float64
	holdN                         int
}

// TradeStatsByStrategy returns per-strategy stats ranked by net profit (best first).
func (d *DB) TradeStatsByStrategy() []map[string]any {
	rows, err := d.sql.Query(`SELECT t.ticket, COALESCE(t.strategy,''), COALESCE(t.comment,''), t.profit, t.open_time, t.close_time
FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id`)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()

	type rawRow struct {
		ticket           int
		strat, comment   string
		profit           float64
		openT, closeT    string
	}
	raws := []rawRow{}
	byTicket := map[int]string{}
	for rows.Next() {
		var r rawRow
		if rows.Scan(&r.ticket, &r.strat, &r.comment, &r.profit, &r.openT, &r.closeT) != nil {
			continue
		}
		raws = append(raws, r)
		if key := ResolveStrategy(r.strat, r.comment); key != "unknown" {
			byTicket[r.ticket] = key
		}
	}
	// second pass: resolve from/to #ticket via linked trade
	aggs := map[string]*stratAgg{}
	order := []string{}
	for _, r := range raws {
		key := ResolveStrategy(r.strat, r.comment)
		if key == "unknown" {
			if linked := linkedTicket(r.strat, r.comment); linked > 0 {
				if k, ok := byTicket[linked]; ok {
					key = k
				}
			}
		}
		a := aggs[key]
		if a == nil {
			a = &stratAgg{}
			aggs[key] = a
			order = append(order, key)
		}
		a.n++
		a.net += r.profit
		if r.profit > 0 {
			a.wins++
			a.winSum += r.profit
		} else {
			a.losses++
			a.lossSum += r.profit
		}
		if hold := holdMinutes(r.openT, r.closeT); hold > 0 {
			a.holdSum += hold
			a.holdN++
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		a := aggs[key]
		wr := 0.0
		if a.n > 0 {
			wr = float64(a.wins) / float64(a.n) * 100
		}
		avgP := 0.0
		if a.n > 0 {
			avgP = a.net / float64(a.n)
		}
		avgW, avgL := 0.0, 0.0
		if a.wins > 0 {
			avgW = a.winSum / float64(a.wins)
		}
		if a.losses > 0 {
			avgL = a.lossSum / float64(a.losses)
		}
		avgR := 0.0
		if avgL < 0 && avgW > 0 {
			avgR = avgW / math.Abs(avgL)
		}
		avgHold := 0.0
		if a.holdN > 0 {
			avgHold = a.holdSum / float64(a.holdN)
		}
		out = append(out, map[string]any{
			"strategy": key, "label_th": strategyLabelTH(key),
			"closed_trades": a.n, "wins": a.wins, "losses": a.losses,
			"net_profit": a.net, "win_rate_pct": wr,
			"avg_profit": avgP, "avg_win": avgW, "avg_loss": avgL, "avg_r": avgR,
			"avg_hold_min": avgHold,
		})
	}
	// rank by net profit desc, then WR
	sort.Slice(out, func(i, j int) bool {
		ni, _ := out[i]["net_profit"].(float64)
		nj, _ := out[j]["net_profit"].(float64)
		if ni != nj {
			return ni > nj
		}
		wi, _ := out[i]["win_rate_pct"].(float64)
		wj, _ := out[j]["win_rate_pct"].(float64)
		return wi > wj
	})
	for i := range out {
		out[i]["rank"] = i + 1
	}
	return out
}

func linkedTicket(strategy, comment string) int {
	for _, s := range []string{strategy, comment} {
		low := strings.ToLower(s)
		idx := strings.Index(low, "#")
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

func strategyLabelTH(key string) string {
	switch key {
	case "stat_arb":
		return "Pairs mean-revert"
	case "triangular_arb":
		return "Triangle arb"
	case "session_breakout":
		return "Session breakout"
	case "news_fade":
		return "News fade"
	case "test_trade":
		return "Test trade"
	case "unknown":
		return "ไม่ทราบวิธี (partial/อื่นๆ)"
	default:
		return key
	}
}

func holdMinutes(openT, closeT string) float64 {
	o := parseTradeTime(openT)
	c := parseTradeTime(closeT)
	if o.IsZero() || c.IsZero() || !c.After(o) {
		return 0
	}
	return c.Sub(o).Minutes()
}

func parseTradeTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339, "2006.01.02 15:04:05", "2006-01-02 15:04:05",
		"2006.01.02 15:04", "2006-01-02 15:04",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

type TradeFilter struct {
	Symbol   string
	Strategy string
	Session  string // asia|london|ny|off — matched via open_time hour UTC
	Side     string
	Limit    int
}

type TradeRow struct {
	Ticket       int     `json:"ticket"`
	Symbol       string  `json:"symbol"`
	Side         string  `json:"side"`
	Lots         float64 `json:"lots"`
	OpenPrice    float64 `json:"open_price"`
	ClosePrice   float64 `json:"close_price"`
	Profit       float64 `json:"profit"`
	OpenTime     string  `json:"open_time"`
	CloseTime    string  `json:"close_time"`
	Strategy     string  `json:"strategy"`
	Comment      string  `json:"comment"`
	Session      string  `json:"session"`
	FeaturesJSON string  `json:"features_json,omitempty"`
}

func (d *DB) ListTrades(f TradeFilter) ([]TradeRow, error) {
	if f.Limit <= 0 {
		f.Limit = 200
	}
	rows, err := d.sql.Query(`SELECT ticket,symbol,side,lots,open_price,close_price,profit,open_time,close_time,strategy,comment,COALESCE(features_json,'')
FROM trades WHERE close_time != '' ORDER BY id DESC LIMIT 2000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TradeRow{}
	for rows.Next() {
		var t TradeRow
		if err := rows.Scan(&t.Ticket, &t.Symbol, &t.Side, &t.Lots, &t.OpenPrice, &t.ClosePrice, &t.Profit, &t.OpenTime, &t.CloseTime, &t.Strategy, &t.Comment, &t.FeaturesJSON); err != nil {
			return nil, err
		}
		t.Session = sessionFromOpen(t.OpenTime)
		if f.Symbol != "" && !stringsContainsFold(t.Symbol, f.Symbol) {
			continue
		}
		if f.Strategy != "" && !stringsContainsFold(t.Strategy, f.Strategy) && !stringsContainsFold(t.Comment, f.Strategy) {
			continue
		}
		if f.Side != "" && !stringsContainsFold(t.Side, f.Side) {
			continue
		}
		if f.Session != "" && f.Session != "all" && !stringsContainsFold(t.Session, f.Session) {
			continue
		}
		out = append(out, t)
		if len(out) >= f.Limit {
			break
		}
	}
	return out, nil
}

// InsertEquitySnapshot stores a live equity/balance sample (caller throttles).
func (d *DB) InsertEquitySnapshot(ts string, equity, balance float64, openTrades int, heatPct float64) error {
	delta := equity - balance
	_, err := d.sql.Exec(
		`INSERT INTO equity_snapshots(ts,equity,balance,delta,open_trades,heat_pct) VALUES(?,?,?,?,?,?)`,
		ts, equity, balance, delta, openTrades, heatPct,
	)
	return err
}

// LiveEquitySeries returns recent account equity vs balance samples.
func (d *DB) LiveEquitySeries(limit int) (labels []string, equity, balance, delta []float64) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.sql.Query(
		`SELECT ts, equity, balance, delta FROM equity_snapshots ORDER BY id DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, nil, nil, nil
	}
	defer rows.Close()
	type row struct {
		ts               string
		eq, bal, dlt     float64
	}
	tmp := []row{}
	for rows.Next() {
		var r row
		if rows.Scan(&r.ts, &r.eq, &r.bal, &r.dlt) != nil {
			continue
		}
		tmp = append(tmp, r)
	}
	// reverse to chronological
	for i, j := 0, len(tmp)-1; i < j; i, j = i+1, j-1 {
		tmp[i], tmp[j] = tmp[j], tmp[i]
	}
	for _, r := range tmp {
		lab := r.ts
		if t := parseTradeTime(r.ts); !t.IsZero() {
			lab = t.Format("01-02 15:04")
		} else if len(r.ts) >= 16 {
			lab = r.ts[5:16] // MM-DD HH:MM-ish from RFC3339
			lab = strings.ReplaceAll(lab, "T", " ")
		}
		labels = append(labels, lab)
		equity = append(equity, r.eq)
		balance = append(balance, r.bal)
		delta = append(delta, r.dlt)
	}
	return
}

func (d *DB) EquityCurve(limit int) []float64 {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.sql.Query(`SELECT t.profit FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id
ORDER BY t.id ASC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	eq := []float64{0}
	sum := 0.0
	for rows.Next() {
		var p float64
		if rows.Scan(&p) != nil {
			continue
		}
		sum += p
		eq = append(eq, sum)
	}
	return eq
}

// TodayTotalPnL sums closed-trade profit for the local calendar day.
func (d *DB) TodayTotalPnL() float64 {
	today := time.Now().Format("2006-01-02")
	rows, err := d.sql.Query(`SELECT t.close_time, t.profit FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	sum := 0.0
	for rows.Next() {
		var ct string
		var p float64
		if rows.Scan(&ct, &p) != nil {
			continue
		}
		if dayKey(ct) == today {
			sum += p
		}
	}
	return sum
}

// TodayStrategyPnL sums closed profit today for one strategy (exact match).
func (d *DB) TodayStrategyPnL(strategy string) float64 {
	if strategy == "" {
		return 0
	}
	today := time.Now().Format("2006-01-02")
	rows, err := d.sql.Query(`SELECT t.close_time, t.profit, COALESCE(t.strategy,'') FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	sum := 0.0
	for rows.Next() {
		var ct, strat string
		var p float64
		if rows.Scan(&ct, &p, &strat) != nil {
			continue
		}
		if dayKey(ct) != today {
			continue
		}
		if strategy == "shadow" {
			if strings.HasPrefix(strings.ToLower(strat), "shadow_") {
				sum += p
			}
			continue
		}
		if strings.EqualFold(strat, strategy) {
			sum += p
		}
	}
	return sum
}

// DailyPnL aggregates closed-trade profit by calendar day (oldest→newest).
func (d *DB) DailyPnL(maxDays int) (labels []string, values []float64) {
	if maxDays <= 0 {
		maxDays = 30
	}
	rows, err := d.sql.Query(`SELECT t.close_time, t.profit FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id
ORDER BY t.id ASC`)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()
	order := []string{}
	agg := map[string]float64{}
	for rows.Next() {
		var ct string
		var p float64
		if rows.Scan(&ct, &p) != nil {
			continue
		}
		day := dayKey(ct)
		if day == "" {
			continue
		}
		if _, ok := agg[day]; !ok {
			order = append(order, day)
		}
		agg[day] += p
	}
	if len(order) > maxDays {
		order = order[len(order)-maxDays:]
	}
	for _, day := range order {
		labels = append(labels, day)
		values = append(values, agg[day])
	}
	return
}

// SessionPnL sums closed profit by session bucket.
func (d *DB) SessionPnL() (labels []string, values []float64) {
	rows, err := d.sql.Query(`SELECT t.open_time, t.profit FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id`)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()
	agg := map[string]float64{"asia": 0, "london": 0, "ny": 0, "off": 0}
	for rows.Next() {
		var ot string
		var p float64
		if rows.Scan(&ot, &p) != nil {
			continue
		}
		sess := sessionFromOpen(ot)
		if sess == "" {
			sess = "off"
		}
		agg[sess] += p
	}
	for _, k := range []string{"asia", "london", "ny", "off"} {
		if agg[k] == 0 && k == "off" {
			continue
		}
		labels = append(labels, k)
		values = append(values, agg[k])
	}
	return
}

func dayKey(closeTime string) string {
	t := parseTradeTime(closeTime)
	if t.IsZero() {
		return ""
	}
	return t.Format("01-02")
}

type HoldScatterPoint struct {
	Ticket   int     `json:"ticket"`
	Symbol   string  `json:"symbol"`
	Strategy string  `json:"strategy"`
	HoldMin  float64 `json:"hold_min"`
	Profit   float64 `json:"profit"`
	Win      bool    `json:"win"`
}

// ProfitCalendar aggregates closed P/L by day for a calendar month.
func (d *DB) ProfitCalendar(year, month int) map[string]any {
	if year < 2000 || month < 1 || month > 12 {
		now := time.Now()
		year, month = now.Year(), int(now.Month())
	}
	// one row per ticket (guards against legacy duplicates)
	rows, err := d.sql.Query(`SELECT ticket, close_time, profit FROM trades WHERE close_time != ''`)
	if err != nil {
		return map[string]any{"ok": false, "note": err.Error()}
	}
	defer rows.Close()

	type dayAgg struct {
		profit float64
		trades int
	}
	byDay := map[int]*dayAgg{}
	seenTicket := map[int]bool{}
	monthProfit := 0.0
	monthTrades := 0
	profitDays := 0
	best, worst := 0.0, 0.0
	bestSet, worstSet := false, false

	for rows.Next() {
		var ticket int
		var ct string
		var p float64
		if rows.Scan(&ticket, &ct, &p) != nil {
			continue
		}
		if ticket > 0 {
			if seenTicket[ticket] {
				continue
			}
			seenTicket[ticket] = true
		}
		t := parseTradeTime(ct)
		if t.IsZero() || t.Year() != year || int(t.Month()) != month {
			continue
		}
		day := t.Day()
		a := byDay[day]
		if a == nil {
			a = &dayAgg{}
			byDay[day] = a
		}
		a.profit += p
		a.trades++
		monthProfit += p
		monthTrades++
	}
	for _, a := range byDay {
		if a.profit > 0 {
			profitDays++
		}
		if !bestSet || a.profit > best {
			best, bestSet = a.profit, true
		}
		if !worstSet || a.profit < worst {
			worst, worstSet = a.profit, true
		}
	}

	first := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.Local)
	lastDay := first.AddDate(0, 1, -1).Day()
	// Monday=0 … Sunday=6
	startPad := (int(first.Weekday()) + 6) % 7
	today := time.Now()
	isThisMonth := today.Year() == year && int(today.Month()) == month

	cells := []map[string]any{}
	weeks := []map[string]any{}
	weekProfit, weekTrades, weekActive := 0.0, 0, 0
	flushWeek := func() {
		weeks = append(weeks, map[string]any{
			"profit": weekProfit, "trades": weekTrades, "active_days": weekActive,
		})
		weekProfit, weekTrades, weekActive = 0, 0, 0
	}

	col := 0
	for i := 0; i < startPad; i++ {
		cells = append(cells, map[string]any{"empty": true})
		col++
	}
	for day := 1; day <= lastDay; day++ {
		a := byDay[day]
		profit, trades := 0.0, 0
		if a != nil {
			profit, trades = a.profit, a.trades
			weekProfit += profit
			weekTrades += trades
			if trades > 0 {
				weekActive++
			}
		}
		cell := map[string]any{
			"day": day, "profit": profit, "trades": trades,
			"date": fmt.Sprintf("%04d-%02d-%02d", year, month, day),
			"today": isThisMonth && today.Day() == day,
		}
		cells = append(cells, cell)
		col++
		if col == 7 {
			flushWeek()
			col = 0
		}
	}
	if col > 0 {
		for col < 7 {
			cells = append(cells, map[string]any{"empty": true})
			col++
		}
		flushWeek()
	}

	todayProfit, todayTrades := 0.0, 0
	if isThisMonth {
		if a := byDay[today.Day()]; a != nil {
			todayProfit, todayTrades = a.profit, a.trades
		}
	}

	monthNames := []string{
		"", "มกราคม", "กุมภาพันธ์", "มีนาคม", "เมษายน", "พฤษภาคม", "มิถุนายน",
		"กรกฎาคม", "สิงหาคม", "กันยายน", "ตุลาคม", "พฤศจิกายน", "ธันวาคม",
	}
	return map[string]any{
		"ok": true, "year": year, "month": month,
		"label": fmt.Sprintf("%s %d", monthNames[month], year),
		"label_en": first.Format("January 2006"),
		"cells": cells, "weeks": weeks,
		"month_profit": monthProfit, "month_trades": monthTrades,
		"profit_days": profitDays, "active_days": len(byDay),
		"best_day": best, "worst_day": worst,
		"today_profit": todayProfit, "today_trades": todayTrades,
		"weekday_headers": []string{"จ", "อ", "พ", "พฤ", "ศ", "ส", "อา"},
		"scope_th": "นับเฉพาะไม้ magic Joker (JMB) ที่ EA ส่งเข้า brain · 1 ticket = 1 ไม้",
	}
}

// HoldScatter returns closed trades as hold-duration vs profit points.
func (d *DB) HoldScatter(limit int) []HoldScatterPoint {
	if limit <= 0 {
		limit = 400
	}
	rows, err := d.sql.Query(`SELECT t.ticket, t.symbol, COALESCE(t.strategy,''), COALESCE(t.comment,''), t.profit, t.open_time, t.close_time
FROM trades t
INNER JOIN (SELECT ticket, MAX(id) AS id FROM trades WHERE close_time != '' GROUP BY ticket) u ON t.id = u.id
ORDER BY t.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []HoldScatterPoint{}
	for rows.Next() {
		var ticket int
		var sym, strat, comment, openT, closeT string
		var profit float64
		if rows.Scan(&ticket, &sym, &strat, &comment, &profit, &openT, &closeT) != nil {
			continue
		}
		hold := holdMinutes(openT, closeT)
		if hold <= 0 {
			continue
		}
		key := ResolveStrategy(strat, comment)
		out = append(out, HoldScatterPoint{
			Ticket: ticket, Symbol: sym, Strategy: key,
			HoldMin: hold, Profit: profit, Win: profit > 0,
		})
	}
	return out
}

func sessionFromOpen(openTime string) string {
	layouts := []string{time.RFC3339, "2006.01.02 15:04:05", "2006-01-02 15:04:05", "2006.01.02 15:04"}
	var t time.Time
	var err error
	for _, l := range layouts {
		t, err = time.ParseInLocation(l, openTime, time.Local)
		if err == nil {
			break
		}
	}
	if err != nil {
		return "off"
	}
	h := t.UTC().Hour()
	tags := []string{}
	if h >= 0 && h < 9 {
		tags = append(tags, "asia")
	}
	if h >= 7 && h < 16 {
		tags = append(tags, "london")
	}
	if h >= 12 && h < 21 {
		tags = append(tags, "ny")
	}
	if len(tags) == 0 {
		return "off"
	}
	out := tags[0]
	for i := 1; i < len(tags); i++ {
		out += "+" + tags[i]
	}
	return out
}

func stringsContainsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func DefaultPath(projectRoot string) string {
	return filepath.Join(projectRoot, "data", "joker.db")
}

func (d *DB) Ping() error {
	if d == nil || d.sql == nil {
		return fmt.Errorf("db nil")
	}
	return d.sql.Ping()
}
