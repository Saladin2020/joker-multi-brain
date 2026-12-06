package session

import (
	"fmt"
	"strings"
	"time"
)

// Windows in UTC (approximate FX cash sessions).
var windows = map[string][2]int{
	"asia":   {0, 9},   // 00:00–09:00 UTC
	"london": {7, 16},  // 07:00–16:00 UTC
	"ny":     {12, 21}, // 12:00–21:00 UTC
}

type Filter struct {
	Asia   bool `json:"session_asia"`
	London bool `json:"session_london"`
	NY     bool `json:"session_ny"`
}

type Result struct {
	Allowed bool
	Name    string
	Explain string
}

// Allowed returns true if any enabled session covers now, or if none enabled (allow all).
func Allowed(f Filter, now time.Time) Result {
	enabled := []string{}
	if f.Asia {
		enabled = append(enabled, "asia")
	}
	if f.London {
		enabled = append(enabled, "london")
	}
	if f.NY {
		enabled = append(enabled, "ny")
	}
	if len(enabled) == 0 {
		return Result{Allowed: true, Name: "all", Explain: "session_filter_off"}
	}
	utc := now.UTC()
	hour := utc.Hour()
	active := []string{}
	for _, name := range enabled {
		w := windows[name]
		if inWindow(hour, w[0], w[1]) {
			active = append(active, name)
		}
	}
	if len(active) > 0 {
		return Result{
			Allowed: true,
			Name:    strings.Join(active, "+"),
			Explain: fmt.Sprintf("session_ok: %s (UTC %02d:00)", strings.Join(active, "+"), hour),
		}
	}
	return Result{
		Allowed: false,
		Name:    "none",
		Explain: fmt.Sprintf("session_blocked: UTC %02d:00 not in %s", hour, strings.Join(enabled, "|")),
	}
}

func inWindow(hour, start, end int) bool {
	if start == end {
		return true
	}
	if start < end {
		return hour >= start && hour < end
	}
	// wraps midnight
	return hour >= start || hour < end
}

// Label returns session tag for a timestamp (for journal).
func Label(t time.Time) string {
	h := t.UTC().Hour()
	tags := []string{}
	for _, name := range []string{"asia", "london", "ny"} {
		w := windows[name]
		if inWindow(h, w[0], w[1]) {
			tags = append(tags, name)
		}
	}
	if len(tags) == 0 {
		return "off"
	}
	return strings.Join(tags, "+")
}
