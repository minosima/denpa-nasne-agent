package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// ログの控え (GET /denpa/logs で返す。{"lines":[{"at":<epoch ms>,"text":"…"}]}、
// 新しいほうから 2000 行まで、古い順) と標準出力への出力を兼ねる。

type logLine struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
}

const logKeep = 2000

type logger struct {
	mu    sync.Mutex
	lines []logLine
}

func newLogger() *logger { return &logger{} }

func (l *logger) logf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	now := time.Now()
	l.mu.Lock()
	l.lines = append(l.lines, logLine{At: now.UnixMilli(), Text: text})
	if len(l.lines) > logKeep {
		l.lines = l.lines[len(l.lines)-logKeep:]
	}
	l.mu.Unlock()
	fmt.Fprintf(os.Stdout, "%s [nasne-agent] %s\n", now.Format("2006-01-02T15:04:05.000Z07:00"), text)
}

func (l *logger) snapshot() []logLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]logLine, len(l.lines))
	copy(out, l.lines)
	return out
}
