package arb

import "fmt"

type Quote struct {
	Symbol string
	Bid    float64
	Ask    float64
}

type TriangleResult struct {
	Name       string
	LegA       string
	LegB       string
	LegC       string
	ImpliedMid float64
	MarketMid  float64
	EdgeBps    float64
	Direction  string // buy_cross|sell_cross|none
	Explain    string
}

// Classic triangles: cross ≈ A * B
var DefaultTriangles = []struct {
	Name, A, B, Cross string
}{
	{"EUR_TRI", "EURUSD", "USDJPY", "EURJPY"},
	{"GBP_TRI", "GBPUSD", "USDJPY", "GBPJPY"},
	{"AUD_TRI", "AUDUSD", "USDJPY", "AUDJPY"},
}

func mid(q Quote) float64 {
	if q.Bid <= 0 || q.Ask <= 0 {
		return 0
	}
	return (q.Bid + q.Ask) / 2
}

// EvaluateTriangles returns edges in basis points.
func EvaluateTriangles(quotes map[string]Quote, minEdgeBps float64) []TriangleResult {
	out := make([]TriangleResult, 0)
	for _, t := range DefaultTriangles {
		qa, okA := quotes[t.A]
		qb, okB := quotes[t.B]
		qc, okC := quotes[t.Cross]
		if !okA || !okB || !okC {
			continue
		}
		ma, mb, mc := mid(qa), mid(qb), mid(qc)
		if ma <= 0 || mb <= 0 || mc <= 0 {
			continue
		}
		implied := ma * mb
		edge := (implied - mc) / mc * 10000.0
		dir := "none"
		explain := fmt.Sprintf("%s: implied=%.5f market=%.5f edge_bps=%.2f", t.Name, implied, mc, edge)
		if edge >= minEdgeBps {
			dir = "buy_cross"
			explain += "; cross undervalued vs product of legs"
		} else if edge <= -minEdgeBps {
			dir = "sell_cross"
			explain += "; cross overvalued vs product of legs"
		}
		out = append(out, TriangleResult{
			Name: t.Name, LegA: t.A, LegB: t.B, LegC: t.Cross,
			ImpliedMid: implied, MarketMid: mc, EdgeBps: edge,
			Direction: dir, Explain: explain,
		})
	}
	return out
}
