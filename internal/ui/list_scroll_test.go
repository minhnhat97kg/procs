package ui

import (
	"fmt"
	"strings"
	"testing"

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
