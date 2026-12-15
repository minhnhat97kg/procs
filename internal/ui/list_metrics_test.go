package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// metricsTree is a 3-deep fixture (db -> api -> web/worker) with known
// CPU/RSS on every row, matching the feature spec's example table.
func metricsTree() []proc.Snapshot {
	procs := diamond() // db; api(db); web(api); worker(api); cache
	procs[0].CPU, procs[0].RSS = 0.1, mb(3.2)
	procs[1].CPU, procs[1].RSS = 2.3, mb(128.4)
	procs[2].CPU, procs[2].RSS = 11.7, mb(512.0)
	procs[3].State, procs[3].CPU, procs[3].RSS = proc.Failed, 0.0, 0
	return procs
}

// mb converts a decimal megabyte value to RSS bytes for test fixtures.
func mb(v float64) uint64 { return uint64(v * 1024 * 1024) }

func findLine(out, contains string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, contains) {
			return l
		}
	}
	return ""
}

// TestListShowsMetricsColumns: at w=120 (listWidth=40) with a 3-deep tree
// and known CPU/RSS, every row shows its formatted CPU/memory and the
// 4-char abbreviated state.
func TestListShowsMetricsColumns(t *testing.T) {
	m, _ := newModel("db", "api", "web", "worker", "cache")
	m.procs = metricsTree()
	m.rebuildRows()

	out := m.listPanel(listWidth(120), 30)

	for _, want := range []string{"0.1%", "3.2M", "2.3%", "128.4M", "11.7%", "512.0M", "0.0%", "0.0M", "fail"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "running") || strings.Contains(out, "failed") {
		t.Fatalf("expected abbreviated state, found a full word:\n%s", out)
	}
}

// TestListDropsMetricsWhenNarrow: at a width where the deepest row cannot
// fit metrics, no row shows a CPU/memory column and the full-word state is
// back.
func TestListDropsMetricsWhenNarrow(t *testing.T) {
	m, _ := newModel("db", "api", "web", "worker", "cache")
	m.procs = metricsTree()
	m.rebuildRows()

	out := m.listPanel(30, 30)
	if strings.Contains(out, "%") {
		t.Fatalf("expected no metrics at narrow width, found a %% column:\n%s", out)
	}
	if !strings.Contains(out, "running") {
		t.Fatalf("expected full-word state back at narrow width:\n%s", out)
	}
}

// TestListMetricsAllOrNothing: a deep chain (n0..n9) at a width where the
// shallow (root) row alone would fit metrics but the deepest would not —
// metrics must be all-or-nothing, never a mix.
func TestListMetricsAllOrNothing(t *testing.T) {
	names := []string{"n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9"}
	chain := make([]proc.Snapshot, len(names))
	chain[0] = snap(names[0])
	for i := 1; i < len(names); i++ {
		chain[i] = snap(names[i], names[i-1])
	}
	m, _ := newModel(names...)
	m.procs = chain
	m.rebuildRows()

	out := m.listPanel(40, 30)
	if strings.Contains(out, "%") {
		t.Fatalf("expected metrics off for the whole table (deepest row can't fit), found a %% column:\n%s", out)
	}
}

// TestListRowsFitWidthWithMetrics: every rendered line stays within
// listWidth(w) at a range of outer widths, even with a very long name,
// ↻99, CPU 99.9%, and RSS 999GB on the deepest row.
func TestListRowsFitWidthWithMetrics(t *testing.T) {
	names := []string{"a", "b", "reallyquiteextraordinarilylongprocessname"}
	m, _ := newModel(names...)
	procs := []proc.Snapshot{
		snap(names[0]),
		snap(names[1], names[0]),
		snap(names[2], names[1]),
	}
	procs[2].Restarts = 99
	procs[2].CPU = 99.9
	procs[2].RSS = 999 * 1024 * 1024 * 1024 // 999 GB
	m.procs = procs
	m.rebuildRows()

	for _, w := range []int{60, 90, 120, 200} {
		pw := listWidth(w)
		out := m.listPanel(pw, 30)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > pw {
				t.Fatalf("w=%d listWidth=%d: line %d is %d cells wide: %q", w, pw, i, lw, line)
			}
		}
	}
}

// TestSelectedRowMatchesUnselectedLayout: the selected row must have the
// same width, and the same text once styling is stripped, as the same row
// unselected — only the highlight may differ.
func TestSelectedRowMatchesUnselectedLayout(t *testing.T) {
	m, _ := newModel("db", "api", "web")
	procs := []proc.Snapshot{snap("db"), snap("api", "db"), snap("web", "api")}
	procs[2].CPU, procs[2].RSS = 11.7, uint64(512*1024*1024)
	m.procs = procs
	m.rebuildRows()
	m.focus = panelList

	m.cursor = 2 // web
	selOut := m.listPanel(listWidth(120), 30)
	m.cursor = 0
	unselOut := m.listPanel(listWidth(120), 30)

	selLine := findLine(selOut, "web")
	unselLine := findLine(unselOut, "web")
	if selLine == "" || unselLine == "" {
		t.Fatalf("web row not found:\nselected:\n%s\nunselected:\n%s", selOut, unselOut)
	}

	if got, want := lipgloss.Width(selLine), lipgloss.Width(unselLine); got != want {
		t.Fatalf("width differs: selected=%d unselected=%d\nselected:   %q\nunselected: %q", got, want, selLine, unselLine)
	}
	if got, want := stripANSI(selLine), stripANSI(unselLine); got != want {
		t.Fatalf("text differs once styling is stripped:\nselected:   %q\nunselected: %q", got, want)
	}
}
