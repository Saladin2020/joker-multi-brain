package store

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type SymbolTick struct {
	Symbol    string  `json:"symbol"`
	Bid       float64 `json:"bid"`
	Ask       float64 `json:"ask"`
	Spread    float64 `json:"spread"`
	Point     float64 `json:"point"`
	RetM5     float64 `json:"ret_m5"`
	Trades    int     `json:"trades"`
	SwapLong  float64 `json:"swap_long"`
	SwapShort float64 `json:"swap_short"`
}

type Position struct {
	Ticket    int     `json:"ticket"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"`
	Lots      float64 `json:"lots"`
	OpenPrice float64 `json:"open_price"`
	Profit    float64 `json:"profit"`
	OpenTime  int64   `json:"open_time"`
	Strategy  string  `json:"strategy"`
	Comment   string  `json:"comment"`
}

type MarketSnapshot struct {
	TS          string       `json:"ts"`
	ServerTime  int64        `json:"server_time"`
	Equity      float64      `json:"equity"`
	Balance     float64      `json:"balance"`
	HeatPct     float64      `json:"heat_pct"`
	OpenTrades  int          `json:"open_trades"`
	HaltedDaily bool         `json:"halted_daily"`
	Symbols     []SymbolTick `json:"symbols"`
	Positions   []Position   `json:"positions"`
}

type TradeResult struct {
	Ticket     int     `json:"ticket"`
	Symbol     string  `json:"symbol"`
	Side       string  `json:"side"`
	Lots       float64 `json:"lots"`
	OpenPrice  float64 `json:"open_price"`
	ClosePrice float64 `json:"close_price"`
	Profit     float64 `json:"profit"`
	OpenTime   string  `json:"open_time"`
	CloseTime  string  `json:"close_time"`
	Comment    string  `json:"comment"`
	Strategy   string  `json:"strategy"`
	ZScore     float64 `json:"zscore"`
	Corr       float64 `json:"corr"`
	ArbBps     float64 `json:"arb_bps"`
}

type EAStatus struct {
	TS          string  `json:"ts"`
	State       string  `json:"state"`
	Message     string  `json:"message"`
	Detail      string  `json:"detail"`
	Equity      float64 `json:"equity"`
	HeatPct     float64 `json:"heat_pct"`
	HaltedDaily bool    `json:"halted_daily"`
}

type Signal struct {
	Seq         int      `json:"seq"`
	TS          string   `json:"ts"`
	Action      string   `json:"action"` // buy|sell|basket|close|partial|modify|skip|flatten
	Symbol      string   `json:"symbol"`
	Symbols     string   `json:"symbols"`
	Legs        string   `json:"legs"` // "EURUSDm:sell,GBPUSDm:buy" or 3-leg triangle
	Ticket      int      `json:"ticket,omitempty"` // close/modify single ticket
	Strategy    string   `json:"strategy"`
	Confidence  float64  `json:"confidence"`
	Reasons     string   `json:"reasons"`
	Corr        float64  `json:"corr"`
	ZScore      float64  `json:"zscore"`
	ArbBps      float64  `json:"arb_bps"`
	News        string   `json:"news"`
	SLPoints    int      `json:"sl_points"`
	TPPoints    int      `json:"tp_points"`
	RiskScale   float64  `json:"risk_scale,omitempty"` // 0..1 lot multiplier (news reduce)
	ClosePct    float64  `json:"close_pct,omitempty"`  // partial close fraction
	ModifySL    float64            `json:"modify_sl,omitempty"` // absolute SL price
	Explain     []string           `json:"explain,omitempty"`
	MLFamily    string             `json:"ml_family,omitempty"`
	MLFeatures  map[string]float64 `json:"ml_features,omitempty"`
}

type Decision struct {
	TS         string          `json:"ts"`
	Event      string          `json:"event"`
	Strategy   string          `json:"strategy"`
	Symbol     string          `json:"symbol"`
	Symbols    string          `json:"symbols"`
	Confidence float64         `json:"confidence"`
	Decision   string          `json:"decision"`
	Reasons    string          `json:"reasons"`
	Corr       float64         `json:"corr"`
	ZScore     float64         `json:"zscore"`
	ArbBps     float64         `json:"arb_bps"`
	News       string          `json:"news"`
	Risk       json.RawMessage `json:"risk,omitempty"`
	Explain    []string        `json:"explain,omitempty"`
}

type Memory struct {
	mu            sync.RWMutex
	Market        MarketSnapshot
	Status        EAStatus
	LastSignal    Signal
	LastExit      Signal
	ExitWatches   []string
	Decisions     []Decision
	CorrMatrix    map[string]map[string]float64
	Returns       map[string][]float64
	LastBarKey    int64
	LastRetSeen   map[string]float64
	Seq           int
	BrainNote     string
	LastEvalAt    time.Time
}

func NewMemory() *Memory {
	return &Memory{
		CorrMatrix:  map[string]map[string]float64{},
		Returns:     map[string][]float64{},
		LastRetSeen: map[string]float64{},
		Decisions:   make([]Decision, 0, 256),
	}
}

func (m *Memory) SetMarket(s MarketSnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Market = s
}

func (m *Memory) SetStatus(s EAStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Status = s
}

func (m *Memory) SetCorr(matrix map[string]map[string]float64, returns map[string][]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CorrMatrix = matrix
	m.Returns = returns
}

func (m *Memory) NextSeq() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Seq++
	return m.Seq
}

// SeedSeq ensures seq keeps rising across Brain restarts (avoid EA ignoring signals).
func (m *Memory) SeedSeq(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n > m.Seq {
		m.Seq = n
	}
}

func (m *Memory) SetSignal(sig Signal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.LastSignal = sig
	m.LastEvalAt = time.Now()
	if sig.Action == "close" || sig.Action == "partial" || sig.Action == "flatten" || sig.Action == "modify" {
		m.LastExit = sig
	}
}

func (m *Memory) SetExitWatches(watches []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ExitWatches = append([]string{}, watches...)
}

func (m *Memory) ExitInfo() (Signal, []string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	w := append([]string{}, m.ExitWatches...)
	return m.LastExit, w
}

func (m *Memory) PushDecision(d Decision) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Decisions = append(m.Decisions, d)
	if len(m.Decisions) > 500 {
		m.Decisions = m.Decisions[len(m.Decisions)-500:]
	}
}

func (m *Memory) Snapshot() (MarketSnapshot, EAStatus, Signal, []Decision, map[string]map[string]float64, string, time.Time) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	dec := make([]Decision, len(m.Decisions))
	copy(dec, m.Decisions)
	corr := map[string]map[string]float64{}
	for a, row := range m.CorrMatrix {
		corr[a] = map[string]float64{}
		for b, v := range row {
			corr[a][b] = v
		}
	}
	return m.Market, m.Status, m.LastSignal, dec, corr, m.BrainNote, m.LastEvalAt
}

func (m *Memory) SetNote(note string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.BrainNote = note
}

// PushMarketReturns appends ret_m5 only on a new M5 bar (or first sample),
// keyed by base symbol (EURUSD) so broker suffixes like EURUSDm still match strategies.
func (m *Memory) PushMarketReturns(market MarketSnapshot, maxLen int, baseOf func(string) string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Returns == nil {
		m.Returns = map[string][]float64{}
	}
	if m.LastRetSeen == nil {
		m.LastRetSeen = map[string]float64{}
	}

	barKey := market.ServerTime / 300 // M5
	if barKey <= 0 {
		// fallback: only push when any ret changes
		barKey = m.LastBarKey
	}
	isNewBar := m.LastBarKey == 0 || barKey != m.LastBarKey
	if !isNewBar {
		return false
	}
	m.LastBarKey = barKey

	for _, s := range market.Symbols {
		key := s.Symbol
		if baseOf != nil {
			key = baseOf(s.Symbol)
		}
		h := append(m.Returns[key], s.RetM5)
		if maxLen > 0 && len(h) > maxLen {
			h = h[len(h)-maxLen:]
		}
		m.Returns[key] = h
		m.LastRetSeen[key] = s.RetM5
	}
	return true
}

func (m *Memory) GetReturns() map[string][]float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string][]float64{}
	for k, v := range m.Returns {
		cp := make([]float64, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

// HistoryPayload is written by EA (M5 closes/returns) for offline continuity.
type HistoryPayload struct {
	TS         string           `json:"ts"`
	ServerTime int64            `json:"server_time"`
	Timeframe  string           `json:"timeframe"`
	Bars       int              `json:"bars"`
	Reason     string           `json:"reason"`
	Series     []HistorySeries  `json:"series"`
}

type HistorySeries struct {
	Symbol  string    `json:"symbol"`
	Returns []float64 `json:"returns"` // oldest → newest
	Closes  []float64 `json:"closes"`  // M5 close prices
	Times   []int64   `json:"times"`   // bar open times unix
}

// SeedReturnsFromHistory replaces thin/stale return buffers with EA history dump.
func (m *Memory) SeedReturnsFromHistory(h HistoryPayload, maxLen int, baseOf func(string) string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Returns == nil {
		m.Returns = map[string][]float64{}
	}
	seeded := 0
	var lastT int64
	for _, s := range h.Series {
		if len(s.Returns) == 0 {
			continue
		}
		key := s.Symbol
		if baseOf != nil {
			key = baseOf(s.Symbol)
		}
		rets := append([]float64{}, s.Returns...)
		if maxLen > 0 && len(rets) > maxLen {
			rets = rets[len(rets)-maxLen:]
		}
		m.Returns[key] = rets
		if len(s.Times) > 0 {
			t := s.Times[len(s.Times)-1]
			if t > lastT {
				lastT = t
			}
		}
		seeded++
	}
	if lastT > 0 {
		m.LastBarKey = lastT / 300
	} else if h.ServerTime > 0 {
		m.LastBarKey = h.ServerTime / 300
	}
	return seeded
}

func (m *Memory) ReturnsCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, v := range m.Returns {
		if len(v) > n {
			n = len(v)
		}
	}
	return n
}

func (m *Memory) LastBarKeyValue() int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.LastBarKey
}

type Paths struct {
	DataDir string
}

func DefaultPaths(commonFiles, projectShared string) Paths {
	// Prefer MT4 Common\Files\joker if present, else project shared/
	candidates := []string{
		filepath.Join(commonFiles, "joker"),
		projectShared,
	}
	for _, c := range candidates {
		_ = os.MkdirAll(c, 0o755)
	}
	// Always use Common path when available as primary write target for signals
	primary := projectShared
	if commonFiles != "" {
		primary = filepath.Join(commonFiles, "joker")
		_ = os.MkdirAll(primary, 0o755)
	}
	return Paths{DataDir: primary}
}

func (p Paths) MarketFile() string   { return filepath.Join(p.DataDir, "market.json") }
func (p Paths) StatusFile() string   { return filepath.Join(p.DataDir, "status.json") }
func (p Paths) SignalFile() string   { return filepath.Join(p.DataDir, "signal.json") }
func (p Paths) DecisionsFile() string {
	return filepath.Join(p.DataDir, "decisions.jsonl")
}
func (p Paths) BrainDecisionsFile() string {
	return filepath.Join(p.DataDir, "brain_decisions.jsonl")
}

func ReadJSONFile[T any](path string, out *T) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func WriteJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func AppendJSONL(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func TailJSONLDecisions(path string, limit int) ([]Decision, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if limit > 0 && len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := make([]Decision, 0, len(lines))
	for _, line := range lines {
		var d Decision
		if json.Unmarshal([]byte(line), &d) == nil {
			out = append(out, d)
		}
	}
	return out, nil
}
