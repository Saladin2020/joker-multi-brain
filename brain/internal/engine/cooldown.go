package engine

import (
	"strings"
	"time"
)

func basketKey(strategy, legs, symbol string) string {
	legs = strings.TrimSpace(legs)
	if legs != "" {
		return strategy + "|" + legs
	}
	return strategy + "|" + strings.TrimSpace(symbol)
}

func (e *Engine) entryBlocked(key string, cooldownSec int) (bool, string) {
	if cooldownSec <= 0 || key == "" || key == "|" {
		return false, ""
	}
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	if e.lastEntryAt == nil {
		e.lastEntryAt = map[string]time.Time{}
	}
	if t, ok := e.lastEntryAt[key]; ok {
		left := time.Duration(cooldownSec)*time.Second - time.Since(t)
		if left > 0 {
			return true, "entry_cooldown " + left.Round(time.Second).String() + " left for " + key
		}
	}
	return false, ""
}

func (e *Engine) markEntry(key string) {
	if key == "" || key == "|" {
		return
	}
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	if e.lastEntryAt == nil {
		e.lastEntryAt = map[string]time.Time{}
	}
	e.lastEntryAt[key] = time.Now()
	// prune old keys (>1h)
	for k, t := range e.lastEntryAt {
		if time.Since(t) > time.Hour {
			delete(e.lastEntryAt, k)
		}
	}
}
