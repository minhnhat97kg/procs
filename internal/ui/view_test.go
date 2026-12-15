package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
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

// TestViewNeverExceedsTheTerminal: every panel delegates its height to
// frame(), which refuses to render shorter than minFrameH — so below h=8 the
// panels together came to 8 rows whatever was asked of them, and bubbletea
// wrote up to five rows more than the terminal had. A pane that small can
// only show a fragment; writing past its bottom edge corrupts the screen
// around it.
func TestViewNeverExceedsTheTerminal(t *testing.T) {
	for _, v := range []paneView{viewLogs, viewInfo, viewMetrics} {
		for h := 1; h <= 14; h++ {
			for _, w := range []int{40, 120, 210} {
				m, _ := newModel("api", "db")
				m2, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				m = m2.(model)
				m.mainView = v
				if got := lipgloss.Height(m.View()); got != h {
					t.Errorf("view=%d %dx%d: View() is %d rows, want exactly %d", v, w, h, got, h)
				}
			}
		}
	}
}

// TestShortPaneDropsStatusForTheList: when the body cannot hold both, the
// Status panel goes — two summary lines over a list clipped to nothing says
// less than the list does. listPaneHeight has to agree, or the scroll offset
// that keeps the cursor visible is computed against a pane that isn't there.
func TestShortPaneDropsStatusForTheList(t *testing.T) {
	names := []string{"api", "db", "cache", "web"}
	for h := 5; h <= 12; h++ {
		m, _ := newModel(names...)
		m2, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: h})
		m = m2.(model)
		// The consequence, not the predicate: whatever the pane height, the
		// process list has to show a process. Only the LEFT column counts —
		// the right-hand panel carries the selected name in its frame title,
		// so searching the whole screen would find "api" either way.
		out := stripANSI(m.View())
		lw := listWidth(120)
		var left string
		for _, l := range strings.Split(out, "\n") {
			head, _ := splitCells(l, lw)
			left += head + "\n"
		}
		if !strings.Contains(left, "api") {
			t.Errorf("h=%d: no process row in the list column:\n%s", h, out)
		}
		bodyH := h - 1
		if got, want := m.listPaneHeight(), bodyH; !statusFits(bodyH) && got != want {
			t.Errorf("h=%d: listPaneHeight is %d, want the whole body %d once status is dropped", h, got, want)
		}
	}
}
