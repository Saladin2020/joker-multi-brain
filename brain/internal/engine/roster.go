package engine

import (
	"joker/brain/internal/ml"
	"joker/brain/internal/shadowlab"
)

// StrategiesRoster describes enabled methods + ML families for the dashboard.
func (e *Engine) StrategiesRoster() map[string]any {
	st := e.GetSettings()
	info := map[string]any{}
	if e.model != nil {
		info = e.model.Info()
	}
	methods := []map[string]any{
		{
			"id": "news_fade", "name": "News fade", "family": ml.FamilyDirectional,
			"enabled": st.EnableNewsFade, "conf": st.ConfNewsFade,
			"desc_th": "เข้าหลังข่าว high-impact ตาม surprise (actual−forecast)",
			"priority": 1,
		},
		{
			"id": "triangular_arb", "name": "Triangle arb", "family": ml.FamilyMRArb,
			"enabled": st.EnableTriangle, "conf": st.ConfTriangle,
			"desc_th": "สามเหลี่ยมอาบิทราจ 3 ขา · ออกตาม edge",
			"priority": 2,
		},
		{
			"id": "stat_arb", "name": "Pairs mean-revert", "family": ml.FamilyMRArb,
			"enabled": st.EnableStatArb, "conf": st.ConfStatArb,
			"desc_th": "จับคู่เงิน z/corr · มี momentum gate + carry filter",
			"priority": 3,
		},
		{
			"id": "session_breakout", "name": "Session breakout", "family": ml.FamilyDirectional,
			"enabled": st.EnableBreakout, "conf": st.ConfBreakout,
			"desc_th": "ทะลุแรงช่วง London · มี TP/SL",
			"priority": 4,
		},
		{
			"id": "momentum_gate", "name": "Momentum gate", "family": ml.FamilyMRArb,
			"enabled": st.EnableMomentumGate, "conf": st.MomentumMax,
			"desc_th": "ตัวกรอง — บล็อก pairs ถ้าราคายังสวน mean-revert",
			"priority": 0, "filter": true,
		},
		{
			"id": "carry_filter", "name": "Carry / swap filter", "family": "",
			"enabled": st.EnableCarryFilter, "conf": st.CarryMaxSwap,
			"desc_th": "ตัวกรอง — กันเข้าถ้า swap ติดลบแรง",
			"priority": 0, "filter": true,
		},
		{
			"id": "shadow_lab", "name": "Indicator Shadow Lab", "family": "indicator_*",
			"enabled": st.EnableShadowLab, "conf": st.ConfIndicator,
			"desc_th": "20 ระบบ · ML แยก mr/trend/break · max live + auto-demote",
			"priority": 5,
		},
	}
	for _, id := range shadowlab.AllIndicators() {
		status := "lab"
		if e.database != nil {
			status = e.database.GetShadowStatus(id)
		}
		methods = append(methods, map[string]any{
			"id": id, "name": shadowlab.IndicatorLabelTH(id), "family": shadowlab.MLFamily(id),
			"style": shadowlab.StyleOf(id),
			"enabled": st.EnableShadowLab && status == shadowlab.StatusLive,
			"status": status, "desc_th": "shadow · " + shadowlab.StyleOf(id) + " · " + status,
			"priority": 5, "lab": true,
		})
	}
	families := []map[string]any{}
	if fams, ok := info["families"].(map[string]any); ok {
		for name, raw := range fams {
			row := map[string]any{"id": name}
			if m, ok := raw.(map[string]any); ok {
				row["model"] = m["model"]
				row["samples"] = m["samples"]
				row["bias"] = m["bias"]
			}
			switch name {
			case ml.FamilyMRArb:
				row["label_th"] = "mr_arb — กรอง pairs + triangle"
				row["uses"] = []string{"stat_arb", "triangular_arb"}
			case ml.FamilyDirectional:
				row["label_th"] = "directional — กรอง breakout + news fade"
				row["uses"] = []string{"session_breakout", "news_fade"}
			case ml.FamilyIndicatorMR:
				row["label_th"] = "indicator_mr — mean-revert shadows"
			case ml.FamilyIndicatorTrend:
				row["label_th"] = "indicator_trend — trend/hybrid shadows"
			case ml.FamilyIndicatorBreak:
				row["label_th"] = "indicator_break — breakout shadows"
			case ml.FamilyIndicator:
				row["label_th"] = "indicator_lab — legacy umbrella"
			default:
				row["label_th"] = name
			}
			families = append(families, row)
		}
	}
	return map[string]any{
		"methods": methods,
		"ml_families": families,
		"ml": info,
		"priority_th": "news fade → triangle → pairs → breakout",
		"glossary": GlossaryTH(),
	}
}

// GlossaryTH returns abbreviation meanings for the UI.
func GlossaryTH() []map[string]string {
	return []map[string]string{
		{"abbr": "z / Z-score", "th": "คะแนนว่าสเปรดคู่นี้ห่างจากค่าเฉลี่ยกี่เท่าของความผันผวน · |z|≥2 = ห่างผิดปกติ"},
		{"abbr": "corr", "th": "Correlation = ความสัมพันธ์ของคู่เงิน · ต่ำผิดปกติ = corr break"},
		{"abbr": "arb / bps", "th": "ช่องว่างอาบิทราจ เป็นจุดต่อหมื่น (basis points)"},
		{"abbr": "conf", "th": "ความมั่นใจของโมเดล ML (0–1) แยกเกณฑ์ได้ต่อแนว"},
		{"abbr": "basket", "th": "เปิดหลายขาพร้อมกัน ไม่ใช่ไม้เดียว"},
		{"abbr": "label long/short/flat", "th": "โมเดลเอนขึ้น / ลง / ยังไม่ชัด"},
		{"abbr": "momentum", "th": "แรงราคาช่วงสั้นที่สวนทาง mean-revert · สูง = ยิ่งไม่ควรเข้า pairs"},
		{"abbr": "momentum_max", "th": "เกณฑ์สูงสุดของ momentum ที่ยังยอมให้เข้า"},
		{"abbr": "range_pos", "th": "แรงทะลุเทียบ ATR proxy สำหรับ breakout"},
		{"abbr": "BO ATR mult", "th": "ต้องทะลุแรงอย่างน้อยกี่เท่าของ ATR ถึงเข้า breakout"},
		{"abbr": "surprise", "th": "ข่าว actual − forecast (มีทิศ) สำหรับ news fade"},
		{"abbr": "hold_cost", "th": "ต้นทุนถือโดยประมาณจากสเปรด/สวอป (0–1)"},
		{"abbr": "carry / swap", "th": "ค่าดอกข้ามคืน · ติดลบแรงจะถูก filter กันเข้า"},
		{"abbr": "mr_arb", "th": "ตระกูล ML ของ pairs + triangle"},
		{"abbr": "directional", "th": "ตระกูล ML ของ breakout + news fade"},
		{"abbr": "stat_arb", "th": "กลยุทธ์ pairs mean-revert / corr-break"},
		{"abbr": "triangular_arb", "th": "กลยุทธ์สามเหลี่ยมอาบิทราจ"},
		{"abbr": "session_breakout", "th": "ทะลุแรงช่วง London พร้อม TP/SL"},
		{"abbr": "news_fade", "th": "เข้าหลังข่าว high-impact ฝั่งตรงข้าม surprise"},
		{"abbr": "TP / SL", "th": "Take Profit / Stop Loss (จุด) · pairs/triangle มัก TP=0 ออกตาม z/edge"},
	}
}
