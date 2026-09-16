package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// TestFooterIsAlwaysOneLine guards against lipgloss.Width WRAPPING the
// footer instead of truncating it: View() computes bodyH := m.h - 1 assuming
// the footer renders as exactly one line, so at narrow widths a wrapped
// footer pushes the body off-screen.
func TestFooterIsAlwaysOneLine(t *testing.T) {
	m, _ := newModel("a", "b")
	for _, w := range []int{20, 40, 60, 120} {
		m.w = w
		f := m.footer()
		if strings.Contains(f, "\n") {
			t.Errorf("w=%d: footer contains a newline:\n%q", w, f)
		}
		if got := lipgloss.Width(f); got > w {
			t.Errorf("w=%d: footer width %d > %d", w, got, w)
		}
	}
}

// TestRowIconReflectsProbeReadiness: ◐ for a Running process with a probe
// that isn't ready yet; ● for ready and for probe-less, in every other state.
func TestRowIconReflectsProbeReadiness(t *testing.T) {
	cases := []struct {
		name string
		snap proc.Snapshot
		want string
	}{
		{"running, probe, not ready", proc.Snapshot{State: proc.Running, HasProbe: true, Ready: false}, "◐"},
		{"running, probe, ready", proc.Snapshot{State: proc.Running, HasProbe: true, Ready: true}, "●"},
		{"running, no probe", proc.Snapshot{State: proc.Running, HasProbe: false}, "●"},
		{"pending, probe, not ready", proc.Snapshot{State: proc.Pending, HasProbe: true, Ready: false}, "○"},
	}
	for _, c := range cases {
		full := c.snap.State.String()
		if got := rowIcon(c.snap, full); got != c.want {
			t.Errorf("%s: rowIcon = %q, want %q", c.name, got, c.want)
		}
	}
}
