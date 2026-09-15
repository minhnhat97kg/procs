// Package ring is a fixed-size line buffer for process logs.
package ring

import (
	"strings"
	"sync"
)

const ansiReset = "\x1b[0m"

// Buffer keeps the last n lines pushed. Lines containing ANSI escapes get a
// trailing reset so a color never bleeds into the next line when rendered.
type Buffer struct {
	mu    sync.Mutex
	lines []string
	head  int // index of the oldest line when full
	full  bool
}

func New(n int) *Buffer {
	if n < 1 {
		n = 1
	}
	return &Buffer{lines: make([]string, 0, n)}
}

func (b *Buffer) Push(line string) {
	if strings.Contains(line, "\x1b[") && !strings.HasSuffix(line, ansiReset) {
		line += ansiReset
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.full {
		b.lines = append(b.lines, line)
		if len(b.lines) == cap(b.lines) {
			b.full = true
		}
		return
	}
	b.lines[b.head] = line
	b.head = (b.head + 1) % len(b.lines)
}

// Lines returns a copy, oldest first.
func (b *Buffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.lines))
	if !b.full {
		return append(out, b.lines...)
	}
	out = append(out, b.lines[b.head:]...)
	return append(out, b.lines[:b.head]...)
}

func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.lines)
}
