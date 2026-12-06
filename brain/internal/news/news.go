package news

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type Event struct {
	Time     string `json:"time"` // RFC3339 or "2006-01-02 15:04"
	Currency string `json:"currency"`
	Title    string `json:"title"`
	Impact   string `json:"impact"` // high|medium|low
	Forecast string `json:"forecast,omitempty"`
	Previous string `json:"previous,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

type Calendar struct {
	Events []Event `json:"events"`
}

type Blackout struct {
	Active  bool
	Event   Event
	Minutes float64
	Explain string
}

func Load(path string) (Calendar, error) {
	var c Calendar
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

func parseTime(s string) (time.Time, error) {
	return ParseEventTime(s)
}

// ParseEventTime parses calendar event timestamps.
func ParseEventTime(s string) (time.Time, error) {
	layouts := []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04"}
	var err error
	for _, l := range layouts {
		var t time.Time
		t, err = time.ParseInLocation(l, s, time.Local)
		if err == nil {
			return t, nil
		}
	}
	return time.Time{}, err
}

// CheckBlackout if a high-impact event is within windowMinutes before/after.
func CheckBlackout(cal Calendar, now time.Time, windowMinutes float64, currencies []string) Blackout {
	allow := map[string]bool{}
	for _, c := range currencies {
		allow[strings.ToUpper(c)] = true
	}
	best := Blackout{}
	bestAbs := windowMinutes + 1

	for _, e := range cal.Events {
		if strings.ToLower(e.Impact) != "high" {
			continue
		}
		cur := strings.ToUpper(e.Currency)
		if len(allow) > 0 && !allow[cur] {
			continue
		}
		t, err := parseTime(e.Time)
		if err != nil {
			continue
		}
		mins := t.Sub(now).Minutes()
		abs := mins
		if abs < 0 {
			abs = -abs
		}
		if abs <= windowMinutes && abs < bestAbs {
			bestAbs = abs
			best = Blackout{
				Active:  true,
				Event:   e,
				Minutes: mins,
				Explain: fmt.Sprintf("news_blackout: %s (%s) in %.0f min; impact=%s",
					e.Title, e.Currency, mins, e.Impact),
			}
		}
	}
	return best
}

func Upcoming(cal Calendar, now time.Time, n int) []Event {
	type pair struct {
		e Event
		t time.Time
	}
	var items []pair
	for _, e := range cal.Events {
		t, err := parseTime(e.Time)
		if err != nil || t.Before(now.Add(-2*time.Hour)) {
			continue
		}
		items = append(items, pair{e, t})
	}
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].t.Before(items[i].t) {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
	out := make([]Event, 0, n)
	for i := 0; i < len(items) && i < n; i++ {
		out = append(out, items[i].e)
	}
	return out
}
