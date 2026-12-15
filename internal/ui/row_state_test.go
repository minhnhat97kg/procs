package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// t0 is the fixed clock these tests render against: every age/countdown
// assertion is computed from an explicit `now`, so nothing here sleeps or
// depends on how long the test took to run.
var t0 = time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)

// TestRowShowsAgeInCurrentState: the AGE column reports time since the last
// state change, for every state (not just Running), and shrinks its unit as
// it grows.
func TestRowShowsAgeInCurrentState(t *testing.T) {
	cases := []struct {
		age   time.Duration
		state proc.State
		want  string
	}{
		{45 * time.Second, proc.Running, "45s"},
		{90 * time.Second, proc.Running, "1m"},
		{3 * time.Hour, proc.Stopped, "3h"},
		{50 * time.Hour, proc.Failed, "2d"},
	}
	for _, c := range cases {
		p := proc.Snapshot{Name: "api", State: c.state, Since: t0.Add(-c.age)}
		row := stripANSI(rowText(p, "", 60, true, t0))
		if !strings.Contains(row, c.want) {
			t.Errorf("age %v in state %v: row %q has no %q", c.age, c.state, row, c.want)
		}
	}
	// A process with no recorded state change must not render an age at all
	// rather than "the epoch was 56 years ago".
	p := proc.Snapshot{Name: "api", State: proc.Running}
	if row := stripANSI(rowText(p, "", 60, true, t0)); strings.Contains(row, "d") {
		t.Errorf("zero Since rendered an age: %q", row)
	}
}

// TestRowCountsDownRestartBackoff: a process parked in restart backoff shows
// the time remaining, and that number strictly decreases as the clock moves.
func TestRowCountsDownRestartBackoff(t *testing.T) {
	p := proc.Snapshot{Name: "api", State: proc.Failed, Exit: 1, Since: t0, RestartAt: t0.Add(5 * time.Second)}
	// Deliberately off the second boundary: a refresh tick lands wherever it
	// lands, and truncating 4.6s left to "4s" would show a countdown that
	// reaches 0 a whole second before the restart fires.
	var seen []string
	for _, elapsed := range []time.Duration{400 * time.Millisecond, 2400 * time.Millisecond, 4400 * time.Millisecond} {
		seen = append(seen, stripANSI(rowText(p, "", 60, true, t0.Add(elapsed))))
	}
	for i, want := range []string{"5s", "3s", "1s"} {
		if !strings.Contains(seen[i], want) {
			t.Errorf("step %d: row %q does not show %q remaining", i, seen[i], want)
		}
	}
	// Past the deadline (the restart has fired, or was cancelled) there is
	// nothing left to count down.
	after := stripANSI(rowText(p, "", 60, true, t0.Add(6*time.Second)))
	if strings.Contains(after, "restart") || strings.Contains(after, "↻ ") {
		t.Errorf("still counting down past the deadline: %q", after)
	}
	// And a process with no armed restart never shows a countdown.
	none := proc.Snapshot{Name: "api", State: proc.Failed, Exit: 1, Since: t0}
	if row := stripANSI(rowText(none, "", 60, true, t0)); strings.Contains(row, "restart") || strings.Contains(row, "↻ ") {
		t.Errorf("countdown shown with no restart armed: %q", row)
	}
}

// TestRowCountdownAlsoInNarrowMode: the countdown is the single most useful
// thing a backed-off row can say, so it survives the no-metrics layout too.
func TestRowCountdownAlsoInNarrowMode(t *testing.T) {
	p := proc.Snapshot{Name: "api", State: proc.Failed, Exit: 1, Since: t0, RestartAt: t0.Add(3 * time.Second)}
	row := stripANSI(rowText(p, "", 40, false, t0))
	if !strings.Contains(row, "restarting in 3s") {
		t.Fatalf("narrow row %q does not say how long until the restart", row)
	}
}

// TestRowShowsExitCode: an exited process carries its exit code on the row,
// and a non-zero code is styled differently from a clean one. The style
// check compares lipgloss foregrounds, not rendered escapes, so it holds
// under NO_COLOR and a non-TTY too.
func TestRowShowsExitCode(t *testing.T) {
	for _, c := range []struct {
		state proc.State
		code  int
	}{{proc.Stopped, 0}, {proc.Failed, 1}, {proc.Failed, 137}} {
		p := proc.Snapshot{Name: "api", State: c.state, Exit: c.code, Since: t0}
		row := stripANSI(rowText(p, "", 60, true, t0))
		if !strings.Contains(row, "exit") {
			t.Errorf("%v/%d: row %q has no exit field", c.state, c.code, row)
		}
		if !strings.Contains(row, itoa(c.code)) {
			t.Errorf("%v/%d: row %q does not carry the exit code", c.state, c.code, row)
		}
	}
	if exitStyle(0).GetForeground() == exitStyle(1).GetForeground() {
		t.Fatal("a non-zero exit code is not visually distinct from a clean one")
	}
	// A running process has no exit code to show.
	run := proc.Snapshot{Name: "api", State: proc.Running, Exit: 1, Since: t0}
	if row := stripANSI(rowText(run, "", 60, true, t0)); strings.Contains(row, "exit") {
		t.Errorf("running row shows an exit code: %q", row)
	}
}

// TestRowStaysWithinWidthWithNewFields guards the new columns against the
// padCells contract: every state, at a spread of widths, must render in
// exactly the cells it was given.
func TestRowStaysWithinWidthWithNewFields(t *testing.T) {
	states := []proc.State{proc.Pending, proc.Starting, proc.Running, proc.Stopping, proc.Stopped, proc.Failed}
	for _, st := range states {
		for _, w := range []int{26, 32, 38, 60, 120} {
			for _, metrics := range []bool{true, false} {
				prefix := "   ├─ "
				if metrics && !showMetrics(w, []string{prefix}) {
					continue // listPanel would have turned metrics off here
				}
				p := proc.Snapshot{
					Name: "名前のとても長いプロセス", State: st, Exit: -1,
					Since: t0.Add(-9999 * time.Hour), RestartAt: t0.Add(30 * time.Second),
					CPU: 1234.5, RSS: 999 << 30, Restarts: 99,
				}
				row := rowText(p, prefix, w, metrics, t0)
				if got := lipgloss.Width(row); got > w {
					t.Fatalf("state=%v w=%d metrics=%v: row is %d cells: %q", st, w, metrics, got, row)
				}
			}
		}
	}
}

func itoa(i int) string {
	if i < 0 {
		return "-" + itoa(-i)
	}
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + string(rune('0'+i%10))
}
