package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// A double-width rune renders two cells but counts as one rune, so a %-*.*s
// name field would overflow the row and shift every column after it.
func TestListRowsFitWidthWithWideNames(t *testing.T) {
	for _, name := range []string{"サービス", "数据库服务", "dịch-vụ-thanh-toán", "api"} {
		snap := proc.Snapshot{Name: name, State: proc.Running, PID: 1, CPU: 11.7, RSS: 128 << 20}
		for _, w := range []int{60, 90, 120} {
			row := rowText(snap, "   ├─ ", w-2, true)
			if got := lipgloss.Width(row); got > w-2 {
				t.Errorf("name %q at w=%d: row is %d cells, want <= %d", name, w, got, w-2)
			}
		}
	}
}

func TestPadCellsIsCellAccurate(t *testing.T) {
	for _, c := range []struct {
		in string
		n  int
	}{{"api", 8}, {"サービス", 8}, {"サービス", 3}, {"dịch-vụ", 5}, {"", 4}} {
		got := padCells(c.in, c.n)
		if w := lipgloss.Width(got); w > c.n {
			t.Errorf("padCells(%q, %d) = %q (%d cells), want <= %d", c.in, c.n, got, w, c.n)
		}
		if !strings.HasPrefix(c.in, strings.TrimRight(got, " ")) && strings.TrimRight(got, " ") != "" {
			t.Errorf("padCells(%q, %d) = %q, not a prefix of the input", c.in, c.n, got)
		}
	}
}

// With metrics off (a narrow pane) the state word must survive: it is the row's
// most useful field, and a fixed-width name column used to push it off the row.
func TestNarrowRowKeepsStateWord(t *testing.T) {
	deep := "   ├─ " // depth 2
	for _, w := range []int{28, 34, 40, 50} {
		inner := w - 2
		snap := proc.Snapshot{
			Name: "a-rather-long-process-name", State: proc.Running,
			Restarts: 12, DependsOn: []string{"a", "b", "c"},
		}
		row := rowText(snap, deep, inner, false)
		if got := lipgloss.Width(row); got > inner {
			t.Errorf("w=%d: row is %d cells, want <= %d: %q", w, got, inner, stripANSI(row))
		}
		if !strings.Contains(stripANSI(row), "running") {
			t.Errorf("w=%d: state word missing from %q", w, stripANSI(row))
		}
	}
}
