package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// statusFixture: 2 running, 1 failed, 2 parked on a dependency.
func statusFixture() []proc.Snapshot {
	return []proc.Snapshot{
		{Name: "db", State: proc.Running},
		{Name: "api", State: proc.Running},
		{Name: "broken", State: proc.Failed, Exit: 1},
		{Name: "web", State: proc.Pending, WaitingOn: "api"},
		{Name: "worker", State: proc.Pending, WaitingOn: "api"},
	}
}

// TestStatusPanelCountsWaiting: the waiting count sits alongside running and
// failed, and it counts processes actually parked on a dependency — not
// every Pending one.
func TestStatusPanelCountsWaiting(t *testing.T) {
	m, _ := newModel("db", "api", "broken", "web", "worker")
	m.procs = statusFixture()
	out := stripANSI(m.statusPanel(listWidth(120), 4))
	for _, want := range []string{"2 running", "1 failed", "2 waiting"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status panel missing %q:\n%s", want, out)
		}
	}

	// A Pending process nobody is blocking (not started yet) is not waiting.
	m.procs = append(statusFixture(), proc.Snapshot{Name: "idle", State: proc.Pending})
	out = stripANSI(m.statusPanel(listWidth(120), 4))
	if !strings.Contains(out, "2 waiting") {
		t.Fatalf("a Pending process with no blocker was counted as waiting:\n%s", out)
	}
}

// TestStatusPanelFitsNarrowPane: the counts line degrades to short labels
// rather than being truncated away at the 28-column list floor.
func TestStatusPanelFitsNarrowPane(t *testing.T) {
	m, _ := newModel("db", "api", "broken", "web", "worker")
	m.procs = statusFixture()
	for _, w := range []int{28, 34, 40, 80} {
		out := m.statusPanel(w, 4)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Fatalf("w=%d: line %d is %d cells: %q", w, i, lw, line)
			}
		}
		plain := stripANSI(out)
		// Every count must survive, in one form or the other.
		for _, want := range [][2]string{{"2 running", "2 run"}, {"1 failed", "1 fail"}, {"2 waiting", "2 wait"}} {
			if !strings.Contains(plain, want[0]) && !strings.Contains(plain, want[1]) {
				t.Fatalf("w=%d: neither %q nor %q survived:\n%s", w, want[0], want[1], out)
			}
		}
	}
}

// TestStatusCountsAreColouredByMeaning: the three counts must not all render
// the same. Compared as lipgloss foregrounds, not escapes, so this holds
// under NO_COLOR and off a TTY.
func TestStatusCountsAreColouredByMeaning(t *testing.T) {
	run, fail, wait := stateStyle("running"), stateStyle("failed"), stateStyle("waiting")
	if run.GetForeground() == fail.GetForeground() {
		t.Error("running and failed counts share a colour")
	}
	if run.GetForeground() == wait.GetForeground() {
		t.Error("running and waiting counts share a colour")
	}
	if fail.GetForeground() == wait.GetForeground() {
		t.Error("failed and waiting counts share a colour")
	}
}
