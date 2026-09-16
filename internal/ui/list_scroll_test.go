package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	tea "github.com/charmbracelet/bubbletea"
)

func namesN(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("p%02d", i)
	}
	return names
}

func resize(m model, w, h int) model {
	m2, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m2.(model)
}

// TestListScrollsToKeepCursorVisible: 20 processes, a pane fitting 5 rows.
// After G the last process is rendered and the first is not; after g the
// reverse; moving down one row at a time scrolls by at most one row per step
// and never loses the cursor's own row from the output.
func TestListScrollsToKeepCursorVisible(t *testing.T) {
	m, _ := newModel(namesN(20)...)
	m = resize(m, 120, 12) // two-column layout; listMaxRows() = 12-1-4-2 = 5
	if got := m.listMaxRows(); got != 5 {
		t.Fatalf("test setup: listMaxRows() = %d, want 5", got)
	}
	m.focus = panelList

	m = press(m, special(tea.KeyEnd))
	out := stripANSI(m.listPanel(listWidth(m.w), m.listPaneHeight()))
	if !strings.Contains(out, "p19") {
		t.Fatalf("expected last process visible after G:\n%s", out)
	}
	if strings.Contains(out, "p00") {
		t.Fatalf("expected first process scrolled out of view after G:\n%s", out)
	}

	m = press(m, special(tea.KeyHome))
	out = stripANSI(m.listPanel(listWidth(m.w), m.listPaneHeight()))
	if !strings.Contains(out, "p00") {
		t.Fatalf("expected first process visible after g:\n%s", out)
	}
	if strings.Contains(out, "p19") {
		t.Fatalf("expected last process scrolled out of view after g:\n%s", out)
	}

	prevOffset := m.listOffset
	for i := 0; i < 10; i++ {
		m = press(m, key('j'))
		if d := m.listOffset - prevOffset; d < 0 || d > 1 {
			t.Fatalf("step %d: offset moved by %d, want 0 or 1", i, d)
		}
		prevOffset = m.listOffset
		row := fmt.Sprintf("p%02d", m.cursor)
		out := stripANSI(m.listPanel(listWidth(m.w), m.listPaneHeight()))
		if !strings.Contains(out, row) {
			t.Fatalf("step %d: cursor row %s missing from the rendered window:\n%s", i, row, out)
		}
	}
}

// TestListMarksHiddenRows: with more processes than fit, the rendered
// output indicates rows exist beyond the window; with everything fitting,
// it does not.
func TestListMarksHiddenRows(t *testing.T) {
	m, _ := newModel(namesN(20)...)
	m = resize(m, 120, 12) // fits 5 of 20
	m.focus = panelList
	out := stripANSI(m.listPanel(listWidth(m.w), m.listPaneHeight()))
	if !strings.Contains(out, "↓") {
		t.Fatalf("expected a hidden-rows marker when 20 processes don't fit:\n%s", out)
	}

	m2, _ := newModel(namesN(3)...)
	m2 = resize(m2, 120, 40) // plenty of room for 3
	m2.focus = panelList
	out2 := stripANSI(m2.listPanel(listWidth(m2.w), m2.listPaneHeight()))
	if strings.ContainsAny(out2, "↑↓") {
		t.Fatalf("did not expect a hidden-rows marker when everything fits:\n%s", out2)
	}
}

// TestListScrollHandlesShortPane: a pane with room for exactly 1 row, and
// one with room for 0, both render without panicking and still show the
// cursor's row.
func TestListScrollHandlesShortPane(t *testing.T) {
	for _, h := range []int{8, 5, 1, 0} {
		m, _ := newModel(namesN(20)...)
		m = resize(m, 120, h)
		m.focus = panelList
		m = press(m, special(tea.KeyEnd)) // cursor on the last process
		out := stripANSI(m.listPanel(listWidth(m.w), m.listPaneHeight()))
		row := fmt.Sprintf("p%02d", m.cursor)
		if !strings.Contains(out, row) {
			t.Fatalf("h=%d: expected the cursor's row %s in a floored-to-1-row pane:\n%s", h, row, out)
		}
	}
}

// TestShortPaneRendersExactlyItsHeight: the user's real pane is 210x9. Every
// panel must fit the rows layout() reserved for it — the tab strip once ate
// an unreserved line and silently truncated the search box away. Checked
// across the modal states that each add a line somewhere (filter box, search
// box, maximize) and with more processes than can possibly fit.
func TestShortPaneRendersExactlyItsHeight(t *testing.T) {
	// h=8 is the floor the two-column layout can honour at all: statusH=4 +
	// the list frame's own 3-line minimum + the footer. Below that View
	// already overflowed before any of this, so the range starts there.
	for _, dims := range [][2]int{{210, 9}, {210, 8}, {120, 9}, {120, 10}, {60, 8}, {59, 8}} {
		w, h := dims[0], dims[1]
		for _, mode := range []string{"plain", "filtering", "searching", "maximized"} {
			m, _ := newModel(namesN(20)...)
			m = resize(m, w, h)
			switch mode {
			case "filtering":
				m = press(m, key('/'), key('p'))
			case "searching":
				m = press(m, special(tea.KeyEnter), key('/'), key('l'))
			case "maximized":
				m = press(m, key('+'))
			}
			out := m.View()
			if got := len(strings.Split(out, "\n")); got != h {
				t.Errorf("%dx%d %s: View is %d lines, want %d:\n%s", w, h, mode, got, h, out)
			}
			for i, line := range strings.Split(out, "\n") {
				if lw := lipgloss.Width(line); lw > w {
					t.Errorf("%dx%d %s: line %d is %d cells wide", w, h, mode, i, lw)
				}
			}
			// The cursor's own row must survive every one of these.
			if !strings.Contains(stripANSI(out), fmt.Sprintf("p%02d", m.cursor)) {
				t.Errorf("%dx%d %s: cursor row p%02d is off-screen:\n%s", w, h, mode, m.cursor, out)
			}
			// And so must the box the mode just opened.
			if mode == "searching" && !strings.Contains(stripANSI(out), "/l") {
				t.Errorf("%dx%d: the search box was truncated away:\n%s", w, h, out)
			}
			if mode == "filtering" && !strings.Contains(stripANSI(out), "/p") {
				t.Errorf("%dx%d: the filter box was truncated away:\n%s", w, h, out)
			}
		}
	}
}
