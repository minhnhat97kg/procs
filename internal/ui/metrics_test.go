package ui

import (
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// blockChars is every glyph sparkline can emit, for detecting "at least one
// block character was drawn".
const blockChars = "▁▂▃▄▅▆▇█"

func containsBlock(s string) bool {
	return strings.ContainsAny(s, blockChars)
}

// TestMetricsViewRendersCharts: a fake backend with a known history renders
// a view containing CPU, RSS, the cur/avg/peak figures, and at least one
// block character.
func TestMetricsViewRendersCharts(t *testing.T) {
	m, f := newModel("api")
	hist := make([]proc.Sample, 40)
	for i := range hist {
		hist[i] = proc.Sample{CPU: float64(i) * 3, RSS: uint64(i) * 10 * 1024 * 1024}
	}
	f.histories["api"] = hist
	m.procs[0].CPU, m.procs[0].RSS = hist[len(hist)-1].CPU, hist[len(hist)-1].RSS
	m.mainView = viewMetrics
	m.focus = panelLogs
	m.refresh()

	m.mainView = viewMetrics
	out := m.mainPanel(80, 20)
	for _, want := range []string{"CPU", "RSS", "cur", "avg", "peak"} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics view missing %q:\n%s", want, out)
		}
	}
	if !containsBlock(out) {
		t.Fatalf("expected at least one block character in:\n%s", out)
	}
}

// TestMetricsViewHandlesEmptyAndFlatHistory: no history, and an all-zero
// history, both render without panicking and without a NaN or +Inf in the
// output.
func TestMetricsViewHandlesEmptyAndFlatHistory(t *testing.T) {
	m, f := newModel("api")
	m.mainView = viewMetrics
	m.focus = panelLogs

	// No history at all.
	f.histories["api"] = nil
	m.refresh()
	m.mainView = viewMetrics
	out := m.mainPanel(80, 20)
	if strings.Contains(out, "NaN") || strings.Contains(out, "+Inf") || strings.Contains(out, "-Inf") {
		t.Fatalf("empty history produced NaN/Inf:\n%s", out)
	}

	// All-zero history.
	flat := make([]proc.Sample, 30)
	f.histories["api"] = flat
	m.refresh()
	m.mainView = viewMetrics
	out = m.mainPanel(80, 20)
	if strings.Contains(out, "NaN") || strings.Contains(out, "+Inf") || strings.Contains(out, "-Inf") {
		t.Fatalf("flat history produced NaN/Inf:\n%s", out)
	}
}

// TestMetricsRowsFitWidth: at w in {40, 60, 120} every rendered line is
// lipgloss.Width(line) <= w, including a history with a 4-digit CPU peak and
// a multi-gigabyte RSS.
func TestMetricsRowsFitWidth(t *testing.T) {
	m, f := newModel("api")
	hist := make([]proc.Sample, 120)
	for i := range hist {
		hist[i] = proc.Sample{CPU: float64(i) * 10, RSS: uint64(i) * 100 * 1024 * 1024}
	}
	hist[len(hist)-1] = proc.Sample{CPU: 1234, RSS: 5 * 1024 * 1024 * 1024} // 4-digit CPU, multi-GB RSS
	f.histories["api"] = hist
	m.procs[0].CPU, m.procs[0].RSS = hist[len(hist)-1].CPU, hist[len(hist)-1].RSS
	m.mainView = viewMetrics
	m.focus = panelLogs
	m.refresh()

	for _, w := range []int{40, 60, 120} {
		m.mainView = viewMetrics
		out := m.mainPanel(w, 20)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Fatalf("w=%d line %d is %d cells wide: %q", w, i, lw, line)
			}
		}
	}
}

// TestSparklineNoNaNOrInf directly exercises the scaling edge case: a
// division by a zero scale must not slip a NaN/Inf into the output.
func TestSparklineNoDivideByZero(t *testing.T) {
	out := sparkline([]float64{0, 0, 0}, 10, 0)
	if strings.ContainsAny(out, "NaN") {
		t.Fatalf("sparkline with zero scale produced NaN: %q", out)
	}
	for _, r := range out {
		if math.IsNaN(float64(r)) {
			t.Fatalf("unexpected NaN rune")
		}
	}
}
