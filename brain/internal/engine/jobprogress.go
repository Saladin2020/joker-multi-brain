package engine

import (
	"strings"
	"sync"
	"time"
)

// JobProgress is shared status for long-running background jobs (lab/backtest/train).
type JobProgress struct {
	Kind       string         `json:"kind"`
	Running    bool           `json:"running"`
	StartedAt  string         `json:"started_at,omitempty"`
	FinishedAt string         `json:"finished_at,omitempty"`
	Force      bool           `json:"force,omitempty"`
	Done       int            `json:"done"`
	Total      int            `json:"total"`
	BarsDone   int            `json:"bars_done"`
	BarsTotal  int            `json:"bars_total"`
	Closed     int            `json:"closed"`
	Pct        float64        `json:"pct"`
	Phase      string         `json:"phase,omitempty"`
	Current    []string       `json:"current,omitempty"`
	Message    string         `json:"message,omitempty"`
	Error      string         `json:"error,omitempty"`
	Result     map[string]any `json:"result,omitempty"`
}

type jobTracker struct {
	mu   sync.Mutex
	jobs map[string]*JobProgress
}

func newJobTracker() *jobTracker {
	return &jobTracker{jobs: map[string]*JobProgress{}}
}

func (t *jobTracker) snapshot(kind string) JobProgress {
	t.mu.Lock()
	defer t.mu.Unlock()
	j := t.jobs[kind]
	if j == nil {
		return JobProgress{Kind: kind, Running: false, Message: "idle"}
	}
	cp := *j
	if j.Current != nil {
		cp.Current = append([]string{}, j.Current...)
	}
	if j.Result != nil {
		cp.Result = j.Result
	}
	return cp
}

func (t *jobTracker) begin(kind string, total, barsTotal int, force bool, phase string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if j := t.jobs[kind]; j != nil && j.Running {
		return false
	}
	t.jobs[kind] = &JobProgress{
		Kind: kind, Running: true, Force: force,
		Total: total, BarsTotal: barsTotal,
		StartedAt: time.Now().Format(time.RFC3339),
		Phase: phase, Message: phase, Pct: 0,
	}
	return true
}

func (t *jobTracker) update(kind string, fn func(*JobProgress)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	j := t.jobs[kind]
	if j == nil {
		return
	}
	fn(j)
	if j.BarsTotal > 0 {
		barPct := float64(j.BarsDone) / float64(j.BarsTotal) * 90
		symPct := 0.0
		if j.Total > 0 {
			symPct = float64(j.Done) / float64(j.Total) * 5
		}
		j.Pct = barPct + symPct
		if strings.Contains(j.Phase, "persist") || strings.Contains(j.Phase, "promote") {
			j.Pct = 95
		}
	} else if j.Total > 0 {
		j.Pct = float64(j.Done) / float64(j.Total) * 100
	}
	if j.Pct > 99 && j.Running {
		j.Pct = 99
	}
	if j.Pct > 100 {
		j.Pct = 100
	}
}

func (t *jobTracker) finish(kind string, result map[string]any, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	j := t.jobs[kind]
	if j == nil {
		j = &JobProgress{Kind: kind}
		t.jobs[kind] = j
	}
	j.Running = false
	j.FinishedAt = time.Now().Format(time.RFC3339)
	j.Current = nil
	j.Pct = 100
	if errMsg != "" {
		j.Error = errMsg
		j.Phase = "error"
		j.Message = errMsg
	} else {
		j.Phase = "done"
		j.Message = "done"
		j.Error = ""
	}
	j.Result = result
}

func (t *jobTracker) isRunning(kind string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	j := t.jobs[kind]
	return j != nil && j.Running
}

func (t *jobTracker) listRunning() []JobProgress {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]JobProgress, 0, len(t.jobs))
	for _, j := range t.jobs {
		if j == nil || !j.Running {
			continue
		}
		cp := *j
		if j.Current != nil {
			cp.Current = append([]string{}, j.Current...)
		}
		out = append(out, cp)
	}
	return out
}
