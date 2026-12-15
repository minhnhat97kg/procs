package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// A double-width rune renders two cells but counts as one rune, so a %-*.*s
// name field would overflow the row and shift every column after it.
func TestListRowsFitWidthWithWideNames(t *testing.T) {
	for _, name := range []string{"サービス", "数据库服务", "dịch-vụ-thanh-toán", "api"} {
		snap := proc.Snapshot{Name: name, State: proc.Running, PID: 1, CPU: 11.7, RSS: 128 << 20}
		for _, w := range []int{60, 90, 120} {
			row := rowText(snap, "   ├─ ", w-2, true, time.Now())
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
		row := rowText(snap, deep, inner, false, time.Now())
		if got := lipgloss.Width(row); got > inner {
			t.Errorf("w=%d: row is %d cells, want <= %d: %q", w, got, inner, stripANSI(row))
		}
		if !strings.Contains(stripANSI(row), "running") {
			t.Errorf("w=%d: state word missing from %q", w, stripANSI(row))
		}
	}
}

// The CPU column is exactly five cells wide. %4.1f rounds 99.95 up to "100.0",
// which is six — and a multi-core group legitimately reads above 100%.
func TestFormatCPUCompactAlwaysFitsFiveCells(t *testing.T) {
	for _, cpu := range []float64{-1, 0, 0.04, 9.9, 99.9, 99.94, 99.95, 100, 100.04, 250, 1599.9, 99999} {
		got := formatCPUCompact(cpu)
		if w := lipgloss.Width(got); w != 5 {
			t.Errorf("formatCPUCompact(%v) = %q (%d cells), want exactly 5", cpu, got, w)
		}
	}
	if got := formatCPUCompact(250); !strings.Contains(got, "250") {
		t.Errorf("a multi-core reading must not be clamped: got %q", got)
	}
}

// A Pending row used to read "pend 0.0% 0.0M" with no hint of its blocker —
// and since the tree nests under the FIRST dependency, the visible parent can
// be one that is already running. Show the blocker in place of the dead
// metrics.
func TestPendingRowNamesItsBlocker(t *testing.T) {
	waiting := proc.Snapshot{Name: "api", State: proc.Pending, WaitingOn: "deps"}
	row := stripANSI(rowText(waiting, "   ├─ ", 44, true, time.Now()))
	if !strings.Contains(row, "wait") || !strings.Contains(row, "deps") {
		t.Fatalf("row does not name the blocker: %q", row)
	}
	if strings.Contains(row, "0.0%") {
		t.Fatalf("a waiting row should not show dead metrics: %q", row)
	}
	// still fits, and a running row is unaffected
	if w := lipgloss.Width(rowText(waiting, "   ├─ ", 44, true, time.Now())); w > 44 {
		t.Fatalf("row is %d cells, want <= 44", w)
	}
	running := proc.Snapshot{Name: "api", State: proc.Running, CPU: 2.5, RSS: 128 << 20}
	if r := stripANSI(rowText(running, "", 44, true, time.Now())); !strings.Contains(r, "2.5%") {
		t.Fatalf("running row lost its metrics: %q", r)
	}
	// Pending with nothing recorded falls back to the plain state word
	idle := proc.Snapshot{Name: "api", State: proc.Pending}
	if r := stripANSI(rowText(idle, "", 44, true, time.Now())); !strings.Contains(r, "pend") {
		t.Fatalf("pending-without-blocker should still read pend: %q", r)
	}
}
