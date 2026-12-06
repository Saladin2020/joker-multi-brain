package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"joker/brain/internal/corr"
	"joker/brain/internal/db"
	"joker/brain/internal/ml"
	"joker/brain/internal/pairslab"
	"joker/brain/internal/symbols"
)

// pairsLabState persists which catalog pairs are allowed for live entries.
type pairsLabState struct {
	LivePairs []string `json:"live_pairs"`
	UpdatedAt string   `json:"updated_at"`
}

func pairKey(a, b string) string {
	a, b = strings.ToUpper(symbols.Base(a)), strings.ToUpper(symbols.Base(b))
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

func (e *Engine) pairsLabPath() string {
	return filepath.Join(e.cfg.Paths.DataDir, "pairs_lab_state.json")
}

func (e *Engine) loadPairsLabState() pairsLabState {
	var st pairsLabState
	_ = storeReadJSON(e.pairsLabPath(), &st)
	if st.LivePairs == nil {
		st.LivePairs = []string{}
	}
	return st
}

func (e *Engine) savePairsLabState(st pairsLabState) error {
	st.UpdatedAt = time.Now().Format(time.RFC3339)
	return storeWriteJSON(e.pairsLabPath(), st)
}

func storeReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func storeWriteJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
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

func (e *Engine) pairsLabAllowed(a, b string, st Settings) bool {
	if !st.PairsLabFilter {
		return true
	}
	key := pairKey(a, b)
	if e.database != nil {
		// Production: live book only. Empty live list → no decide-path entries
		// (continuous pairs paper lab still learns separately).
		return e.database.GetPairsLabStatus(key) == pairslab.StatusLive
	}
	state := e.loadPairsLabState()
	if len(state.LivePairs) == 0 {
		return false
	}
	for _, k := range state.LivePairs {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

type pairsLabBasket struct {
	Key     string
	Profit  float64
	OpenTS  string
	Symbols string
}

// rebuildPairsBaskets matches two-leg stat_arb closes into catalog pairs.
func rebuildPairsBaskets(rows []db.TradeRow, catalogPairs [][2]string) []pairsLabBasket {
	if len(catalogPairs) == 0 {
		catalogPairs = DefaultStatPairs()
	}
	type leg struct {
		i      int
		base   string
		profit float64
		open   time.Time
		sym    string
		used   bool
	}
	legs := make([]leg, 0, len(rows))
	for i, r := range rows {
		if !strings.EqualFold(r.Strategy, "stat_arb") {
			continue
		}
		t := parseLooseTime(r.OpenTime)
		if t.IsZero() {
			t = parseLooseTime(r.CloseTime)
		}
		legs = append(legs, leg{
			i: i, base: strings.ToUpper(symbols.Base(r.Symbol)),
			profit: r.Profit, open: t, sym: r.Symbol,
		})
	}
	catalog := map[string][2]string{}
	for _, p := range catalogPairs {
		catalog[pairKey(p[0], p[1])] = p
	}
	out := []pairsLabBasket{}
	for i := 0; i < len(legs); i++ {
		if legs[i].used || legs[i].open.IsZero() {
			continue
		}
		bestJ := -1
		var bestKey string
		bestDt := time.Hour
		for j := i + 1; j < len(legs) && j < i+12; j++ {
			if legs[j].used {
				continue
			}
			dt := legs[j].open.Sub(legs[i].open)
			if dt < 0 {
				dt = -dt
			}
			if dt > 8*time.Second {
				continue
			}
			key := pairKey(legs[i].base, legs[j].base)
			if _, ok := catalog[key]; !ok {
				continue
			}
			if dt < bestDt {
				bestDt, bestJ, bestKey = dt, j, key
			}
		}
		if bestJ < 0 {
			continue
		}
		legs[i].used = true
		legs[bestJ].used = true
		out = append(out, pairsLabBasket{
			Key: bestKey,
			Profit: legs[i].profit + legs[bestJ].profit,
			OpenTS: legs[i].open.Format(time.RFC3339),
			Symbols: legs[i].sym + "+" + legs[bestJ].sym,
		})
	}
	return out
}

func parseLooseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339, "2006-01-02 15:04:05", "2006.01.02 15:04:05",
		"2006-01-02T15:04:05", "2006.01.02 15:04",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

// PairsLabSnapshot builds dashboard payload for the Pairs Lab tab.
func (e *Engine) PairsLabSnapshot() map[string]any {
	st := e.GetSettings()
	state := e.loadPairsLabState()
	e.syncPairsLabLiveAllowList()

	catalog := e.StatPairs()
	bases := e.LiveBases()
	var rows []db.TradeRow
	if e.database != nil {
		rows, _ = e.database.ListTrades(db.TradeFilter{Strategy: "stat_arb", Limit: 800})
	}
	baskets := rebuildPairsBaskets(rows, catalog)

	type agg struct {
		n, wins int
		sum     float64
		last    string
	}
	byReal := map[string]*agg{}
	for _, b := range baskets {
		a := byReal[b.Key]
		if a == nil {
			a = &agg{}
			byReal[b.Key] = a
		}
		a.n++
		a.sum += b.Profit
		if b.Profit > 0 {
			a.wins++
		}
		if b.OpenTS > a.last {
			a.last = b.OpenTS
		}
	}

	paperBy := map[string]db.PairsLabPaperStat{}
	pcfg := e.pairsPaperCfg(st)
	if e.database != nil {
		for _, s := range e.database.PairsLabPaperStats(1, 0, -1e9) {
			paperBy[strings.ToUpper(s.Key)] = s
		}
	}
	openKeys := map[string]int{}
	if e.pairsPaper != nil {
		openKeys = e.pairsPaper.OpenKeys()
	}

	returns := e.mem.GetReturns()
	matrix := corr.SanitizeMatrix(corr.Matrix(returns))
	corrGrid := map[string]map[string]float64{}
	for _, a := range bases {
		corrGrid[a] = map[string]float64{}
		for _, b := range bases {
			v := 0.0
			if row, ok := matrix[a]; ok {
				v = row[b]
			}
			if a == b {
				v = 1
			}
			corrGrid[a][b] = v
		}
	}
	lb := st.CorrLookback
	if lb < 20 {
		lb = 40
	}

	minN := st.PairsLabMinN
	if minN <= 0 {
		minN = pcfg.PromoteMinN
	}
	minExp := st.PairsLabMinExpect

	backfilling := e.jobs != nil && e.jobs.isRunning(jobPairsBackfill)

	type rowOut struct {
		Key         string  `json:"key"`
		A           string  `json:"a"`
		B           string  `json:"b"`
		Label       string  `json:"label"`
		Status      string  `json:"status"` // lab|candidate|live
		N           int     `json:"n"`
		Wins        int     `json:"wins"`
		HitRate     float64 `json:"hit_rate"`
		ExpectBps   float64 `json:"expect_bps"`
		SumBps      float64 `json:"sum_bps"`
		RealN       int     `json:"real_n"`
		AvgProfit   float64 `json:"avg_profit"`
		SumProfit   float64 `json:"sum_profit"`
		ExpectOK    bool    `json:"expect_ok"`
		Promotable  bool    `json:"promotable"`
		DemoteSug   bool    `json:"demote_suggested"`
		OpenPaper   int     `json:"open_paper"`
		LiveCorr    float64 `json:"live_corr"`
		LiveZ       float64 `json:"live_z"`
		LastTS      string  `json:"last_ts"`
		NoteTH      string  `json:"note_th"`
		RowLight    string  `json:"row_light"`
		RowLightTH  string  `json:"row_light_th"`
	}

	outRows := make([]rowOut, 0, len(catalog))
	for _, p := range catalog {
		key := pairKey(p[0], p[1])
		ps := paperBy[key]
		real := byReal[key]
		status := pairslab.StatusLab
		if e.database != nil {
			status = e.database.GetPairsLabStatus(key)
		} else if containsFold(state.LivePairs, key) {
			status = pairslab.StatusLive
		}
		r := rowOut{
			Key: key, A: p[0], B: p[1],
			Label: p[0] + " / " + p[1],
			Status: status,
			N: ps.N, Wins: ps.Wins, HitRate: ps.HitRate,
			ExpectBps: ps.ExpectBps, SumBps: ps.SumBps,
			OpenPaper: openKeys[key],
		}
		if real != nil {
			r.RealN, r.SumProfit, r.LastTS = real.n, real.sum, real.last
			if real.n > 0 {
				r.AvgProfit = real.sum / float64(real.n)
			}
		}
		if row, ok := matrix[p[0]]; ok {
			r.LiveCorr = row[p[1]]
		}
		if ra, okA := returns[p[0]]; okA {
			if rb, okB := returns[p[1]]; okB {
				r.LiveZ = corr.SpreadZScore(ra, rb, lb)
			}
		}
		r.ExpectOK = r.N >= minN && r.ExpectBps > minExp
		r.Promotable = r.ExpectOK && (r.Status == pairslab.StatusLab || r.Status == pairslab.StatusCandidate)
		if r.Status == pairslab.StatusLive && r.N >= minN && r.ExpectBps <= minExp {
			r.DemoteSug = true
		}
		switch {
		case r.Status == pairslab.StatusLive:
			r.NoteTH = "live — เข้าไม้ pairs ได้"
			if r.DemoteSug {
				r.NoteTH += " · paper อ่อน — พิจารณา Demote"
			}
		case r.Status == pairslab.StatusCandidate:
			if r.ExpectOK {
				r.NoteTH = "candidate · พร้อม promote → live"
			} else {
				r.NoteTH = "candidate · รอ paper สะสม"
			}
		case r.N < minN:
			r.NoteTH = fmt.Sprintf("lab · เรียน paper อยู่ (n=%d < %d)", r.N, minN)
		case r.ExpectOK:
			r.NoteTH = "lab · ผ่านเกณฑ์ — จะขึ้น candidate อัตโนมัติ"
		default:
			r.NoteTH = fmt.Sprintf("lab · paper exp=%.1f bps ยังไม่ผ่าน > %.1f", r.ExpectBps, minExp)
		}
		if r.OpenPaper > 0 {
			r.NoteTH += fmt.Sprintf(" · paper เปิด %d", r.OpenPaper)
		}
		recent := e.recentPairsActivity(key, 8*time.Second)
		r.RowLight, r.RowLightTH = pairsRowLight(r.Status, r.Promotable, r.DemoteSug, r.OpenPaper, recent, backfilling)
		outRows = append(outRows, r)
	}
	sort.SliceStable(outRows, func(i, j int) bool {
		rank := func(s string) int {
			switch s {
			case pairslab.StatusLive:
				return 0
			case pairslab.StatusCandidate:
				return 1
			default:
				return 2
			}
		}
		if rank(outRows[i].Status) != rank(outRows[j].Status) {
			return rank(outRows[i].Status) < rank(outRows[j].Status)
		}
		return outRows[i].ExpectBps > outRows[j].ExpectBps
	})

	liveN := 0
	candN := 0
	for _, r := range outRows {
		if r.Status == pairslab.StatusLive {
			liveN++
		}
		if r.Status == pairslab.StatusCandidate {
			candN++
		}
	}
	openN := 0
	if e.pairsPaper != nil {
		openN = e.pairsPaper.OpenCount()
	}

	minHit := pcfg.PromoteHit
	if minHit <= 0 {
		minHit = 0.50
	}
	return map[string]any{
		"ok": true, "ts": time.Now().Format(time.RFC3339),
		"filter": st.PairsLabFilter, "min_n": minN, "min_avg_profit": minExp,
		"top_k": st.PairsLabTopK, "live_pairs": state.LivePairs, "live_n": liveN,
		"candidate_n": candN, "paper_open": openN,
		"backfill_running": backfilling,
		"baskets_matched": len(baskets), "legs_scanned": len(rows),
		"bases": bases, "catalog_n": len(catalog),
		"corr_matrix": corrGrid,
		"pairs": outRows,
		"train_plan": pairsTrainPlan(),
		"promote_gates": map[string]any{
			"score":          "paper",
			"min_n":          minN,
			"min_hit":        minHit,
			"min_expect_bps": minExp,
			"summary_th": fmt.Sprintf(
				"Promote เมื่อ Paper Exp > %.2f bps · N ≥ %d · Hit ≥ %.0f%% (auto candidate)",
				minExp, minN, minHit*100),
		},
		"note_th": "เรียนแบบ Lab: paper ขนานทุกคู่ทุก tick + backfill history · OnlineUpdate mr_arb · lab→candidate→live",
	}
}

func pairsRowLight(status string, promotable, demoteSug bool, openN int, recent, backfilling bool) (light, labelTH string) {
	openNote := ""
	if openN > 0 {
		openNote = fmt.Sprintf(" · open %d", openN)
	}
	if recent {
		return "busy", "เพิ่งเปิด/ปิด paper" + openNote
	}
	if backfilling {
		return "busy", "backfill กำลังรัน" + openNote
	}
	switch status {
	case pairslab.StatusLive:
		if demoteSug {
			return "warn", "live · อ่อน ควร demote" + openNote
		}
		return "live", "live · เข้าไม้ได้" + openNote
	case pairslab.StatusCandidate:
		return "candidate", "candidate · รอ promote" + openNote
	default:
		if promotable {
			return "ready", "lab · พร้อม promote" + openNote
		}
		if openN > 0 {
			return "active", "lab · เก็บสถิติ" + openNote
		}
		return "lab", "lab · เก็บสถิติ"
	}
}

func containsFold(xs []string, want string) bool {
	for _, x := range xs {
		if strings.EqualFold(x, want) {
			return true
		}
	}
	return false
}

func pairsTrainPlan() map[string]any {
	return map[string]any{
		"summary_th": "Pairs เน้นสองขา (sell/buy vs buy/sell) + z/corr · paper เรียนต่อเนื่อง · walk-forward เป็นครั้งคราว",
		"layers": []map[string]any{
			{
				"id": "paper", "title_th": "1) Paper Lab ทุก tick (หลัก)",
				"do": "เปิด/ปิดตะกร้า paper ตาม z · OnlineUpdate mr_arb เมื่อปิด — ไม่ต้องรอไม้จริง",
				"retrain": false,
				"freq_th": "ทุก tick ตลาด (เหมือน Shadow Lab)",
			},
			{
				"id": "online", "title_th": "2) Online จากไม้จริง",
				"do": "ทุกไม้ stat_arb ที่ปิด → OnlineUpdate mr_arb ด้วย LR ตาม |profit|",
				"retrain": false,
				"freq_th": "ทันทีเมื่อปิดไม้ + auto journal ทุก ~3 นาที",
			},
			{
				"id": "adapt", "title_th": "3) Adapt gate",
				"do": "ดูผล 50 ไม้ล่าสุด แล้วขยับ conf / risk scale",
				"retrain": false,
				"freq_th": "ทุก ~5 นาที",
			},
			{
				"id": "promote", "title_th": "4) lab → candidate → live",
				"do": "paper +EV อัตโนมัติขึ้น candidate · กด promote (หรือ auto top-K) เป็น live",
				"retrain": false,
				"freq_th": "หลังปิด paper ชุด · auto demote เมื่ออ่อน",
			},
			{
				"id": "walkforward", "title_th": "5) Walk-forward (ปุ่ม Train)",
				"do": "เทรนแบ่งช่วงจาก ml_samples — ไม่ล้าง weights ทั้งก้อน",
				"retrain": true,
				"freq_th": "1–2 ครั้ง/วัน หรือหลัง regime เปลี่ยน",
			},
		},
		"dont_th": []string{
			"อย่า walk-forward ทุกนาที — overfit + กลืนสัญญาณออนไลน์/paper",
			"อย่า force live คู่ที่ paper −EV ถี่ๆ",
			"อย่าลบ ml model แล้วเทรนจากศูนย์ถ้ายังไม่มี regime ใหม่",
		},
		"do_th": []string{
			"ปล่อย paper lab วิ่งตลอดเวลา EnableStatArb เปิด",
			"promote เฉพาะ candidate ที่ paper expect > 0",
			"กด Train เมื่อ hit/exp แย่ต่อเนื่องหลายวัน",
		},
	}
}

// PromotePairsLabPair moves lab/candidate → next stage (or force live), like Indicator Lab.
func (e *Engine) PromotePairsLabPair(key string, force bool) (map[string]any, error) {
	key = normalizePairKey(key)
	if key == "" {
		return nil, fmt.Errorf("bad pair key")
	}
	st := e.GetSettings()
	cur := pairslab.StatusLab
	if e.database != nil {
		cur = e.database.GetPairsLabStatus(key)
	}
	if cur == pairslab.StatusLive {
		e.syncPairsLabLiveAllowList()
		return map[string]any{"ok": true, "key": key, "status": "live", "note": "already live",
			"live_pairs": e.loadPairsLabState().LivePairs}, nil
	}
	topK := st.PairsLabTopK
	if topK <= 0 {
		topK = 3
	}
	to := pairslab.StatusCandidate
	if cur == pairslab.StatusCandidate || force {
		to = pairslab.StatusLive
	}
	if to == pairslab.StatusLive && !force {
		if okWF, why := e.walkForwardGateOK(st, ml.FamilyMRArb); !okWF {
			return nil, fmt.Errorf("walk-forward gate: %s — train ก่อน หรือ force=1", why)
		}
		okEV, whyEV, ps := e.pairsLiveEVOK(key, st)
		if !okEV {
			return nil, fmt.Errorf("%s — หรือ force=1", whyEV)
		}
		minN := st.PairsLabMinN
		if minN <= 0 {
			minN = 8
		}
		if ps.N < minN || ps.ExpectBps <= st.PairsLabMinExpect {
			return nil, fmt.Errorf("ยังไม่ผ่านเกณฑ์ recent paper (n=%d exp=%.1f bps) — หรือ force=1", ps.N, ps.ExpectBps)
		}
		liveN := 0
		if e.database != nil {
			liveN = len(e.database.ListPairsLabByStatus(pairslab.StatusLive))
		}
		if liveN >= topK {
			return nil, fmt.Errorf("max live pairs (%d) — demote คู่หนึ่งก่อน หรือ force=1", topK)
		}
		if e.database != nil && e.database.PairsLabRecentlyDemoted(key, st.ShadowDemoteCooldownH) {
			return nil, fmt.Errorf("เพิ่ง demote — รอ cooldown หรือ force=1")
		}
	}
	if e.database != nil {
		note := fmt.Sprintf("promote %s → %s", cur, to)
		if err := e.database.SetPairsLabStatus(key, to, note); err != nil {
			return nil, err
		}
	}
	e.syncPairsLabLiveAllowList()
	e.consolef("ok", "pairs_lab", "promote %s → %s", key, to)
	return map[string]any{
		"ok": true, "key": key, "status": to, "from": cur,
		"live_pairs": e.loadPairsLabState().LivePairs,
		"note_th":    fmt.Sprintf("เลื่อน %s → %s", cur, to),
	}, nil
}

// DemotePairsLabPair steps live→candidate or candidate→lab.
func (e *Engine) DemotePairsLabPair(key string) (map[string]any, error) {
	key = normalizePairKey(key)
	if key == "" {
		return nil, fmt.Errorf("bad pair key")
	}
	cur := pairslab.StatusLab
	if e.database != nil {
		cur = e.database.GetPairsLabStatus(key)
	}
	to := pairslab.StatusLab
	if cur == pairslab.StatusLive {
		to = pairslab.StatusCandidate
	}
	if e.database != nil {
		if err := e.database.MarkPairsLabDemoted(key, to, "manual demote"); err != nil {
			return nil, err
		}
	}
	e.syncPairsLabLiveAllowList()
	e.consolef("warn", "pairs_lab", "demote %s → %s", key, to)
	return map[string]any{
		"ok": true, "key": key, "status": to, "from": cur,
		"live_pairs": e.loadPairsLabState().LivePairs,
	}, nil
}

func normalizePairKey(key string) string {
	key = strings.TrimSpace(strings.ToUpper(key))
	key = strings.ReplaceAll(key, "/", "|")
	key = strings.ReplaceAll(key, " ", "")
	parts := strings.Split(key, "|")
	if len(parts) != 2 {
		// try EURUSD-GBPUSD
		parts = strings.Split(key, "-")
	}
	if len(parts) != 2 {
		return ""
	}
	return pairKey(parts[0], parts[1])
}

// maybeAutoPairsLab promotes best candidate/paper +EV into live (top-K), like Shadow auto path.
func (e *Engine) maybeAutoPairsLab() {
	st := e.GetSettings()
	if !st.PairsLabFilter || !st.PairsLabAuto || e.database == nil {
		return
	}
	if !e.lastPairsLabAuto.IsZero() && time.Since(e.lastPairsLabAuto) < 10*time.Minute {
		return
	}
	e.lastPairsLabAuto = time.Now()
	topK := st.PairsLabTopK
	if topK <= 0 {
		topK = 3
	}
	minN := st.PairsLabMinN
	if minN <= 0 {
		minN = 8
	}
	days := st.PairsScoreRecentDays
	if days <= 0 {
		days = 14
	}
	hitMin := st.PairsPromoteHit
	if hitMin <= 0 {
		hitMin = 0.45
	}
	// Walk-forward required before any auto-live promote.
	if okWF, why := e.walkForwardGateOK(st, ml.FamilyMRArb); !okWF {
		e.consolef("warn", "pairs_lab", "auto promote blocked: %s", why)
		// still demote live that fail recent EV
		for _, k := range e.database.ListPairsLabByStatus(pairslab.StatusLive) {
			if okEV, whyEV, _ := e.pairsLiveEVOK(k, st); !okEV {
				_ = e.database.MarkPairsLabDemoted(k, pairslab.StatusCandidate, whyEV)
			}
		}
		e.syncPairsLabLiveAllowList()
		return
	}
	stats := e.database.PairsLabPaperStatsRecent(days, minN, hitMin, st.PairsLabMinExpect)
	type cand struct {
		key string
		exp float64
	}
	cands := []cand{}
	for _, s := range stats {
		if s.Status != pairslab.StatusCandidate && s.Status != pairslab.StatusLive && s.Status != pairslab.StatusLab {
			continue
		}
		okEV, whyEV, _ := e.pairsLiveEVOK(s.Key, st)
		if !okEV {
			if s.Status == pairslab.StatusLive {
				_ = e.database.MarkPairsLabDemoted(s.Key, pairslab.StatusCandidate, whyEV)
			}
			continue
		}
		if s.Status == pairslab.StatusLab && !s.Promotable && s.N < minN {
			continue
		}
		cands = append(cands, cand{key: s.Key, exp: s.ExpectBps})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].exp > cands[j].exp })
	if len(cands) > topK {
		cands = cands[:topK]
	}
	want := map[string]bool{}
	for _, c := range cands {
		want[strings.ToUpper(c.key)] = true
		cur := e.database.GetPairsLabStatus(c.key)
		if cur != pairslab.StatusLive {
			_ = e.database.SetPairsLabStatus(c.key, pairslab.StatusLive,
				fmt.Sprintf("auto live recent_exp=%.1f window=%dd", c.exp, days))
		}
	}
	// demote live not in top-K or failing EV (grace if just promoted)
	for _, k := range e.database.ListPairsLabByStatus(pairslab.StatusLive) {
		if want[strings.ToUpper(k)] {
			continue
		}
		if e.database.PairsLabRecentlyPromoted(k, 2) {
			continue
		}
		_ = e.database.MarkPairsLabDemoted(k, pairslab.StatusCandidate, "auto rotate out of top-K / EV")
	}
	e.syncPairsLabLiveAllowList()
	live := e.database.ListPairsLabByStatus(pairslab.StatusLive)
	if len(live) > 0 {
		e.consolef("ok", "pairs_lab", "auto live=%v", live)
	}
}
