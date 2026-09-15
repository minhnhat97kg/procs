package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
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
