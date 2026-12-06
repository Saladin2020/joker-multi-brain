package engine

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const consoleCap = 250

type ConsoleLine struct {
	TS    string `json:"ts"`
	Level string `json:"level"` // info|ok|warn|error|busy
	Src   string `json:"src"`
	Msg   string `json:"msg"`
}

type consoleBuf struct {
	mu   sync.Mutex
	lines []ConsoleLine
	lastKey string
	lastAt  time.Time
}

func truncateConsoleMsg(msg string) string {
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.TrimSpace(msg)
	const max = 160
	if len(msg) > max {
		return msg[:max] + "…"
	}
	return msg
}

func (e *Engine) consoleLog(level, src, msg string) {
	if e == nil || msg == "" {
		return
	}
	if e.console == nil {
		e.console = &consoleBuf{}
	}
	msg = truncateConsoleMsg(msg)
	now := time.Now()
	key := level + "|" + src + "|" + msg
	e.console.mu.Lock()
	defer e.console.mu.Unlock()
	if key == e.console.lastKey && now.Sub(e.console.lastAt) < 2*time.Second {
		return
	}
	e.console.lastKey = key
	e.console.lastAt = now
	line := ConsoleLine{
		TS: now.Format("15:04:05"), Level: level, Src: src, Msg: msg,
	}
	e.console.lines = append(e.console.lines, line)
	if len(e.console.lines) > consoleCap {
		e.console.lines = append([]ConsoleLine{}, e.console.lines[len(e.console.lines)-consoleCap:]...)
	}
}

// ConsoleLines returns recent brain console output (oldest→newest).
func (e *Engine) ConsoleLines(limit int) []ConsoleLine {
	if e.console == nil {
		return nil
	}
	if limit <= 0 || limit > consoleCap {
		limit = 120
	}
	e.console.mu.Lock()
	defer e.console.mu.Unlock()
	n := len(e.console.lines)
	if n == 0 {
		return nil
	}
	start := 0
	if n > limit {
		start = n - limit
	}
	out := make([]ConsoleLine, n-start)
	copy(out, e.console.lines[start:])
	return out
}

func (e *Engine) consolef(level, src, format string, args ...any) {
	e.consoleLog(level, src, fmt.Sprintf(format, args...))
}
