package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

func flatHistory(n int, cpu float64) []proc.Sample {
	h := make([]proc.Sample, n)
	for i := range h {
		h[i] = proc.Sample{CPU: cpu, RSS: 1 << 30}
	}
	return h
}

// withHostCores pins the machine's core count for a test, so the collapse
// line's arithmetic does not depend on the box the suite runs on.
func withHostCores(t *testing.T, n int) {
	t.Helper()
	old := hostCPUPercent
	hostCPUPercent = func() float64 { return float64(n) * 100 }
	t.Cleanup(func() { hostCPUPercent = old })
}

// TestCoreBlockCollapsesIdleCores: a process on 3 of 22 cores must draw
// three bars and ONE summary line, not nineteen empty ones.
func TestCoreBlockCollapsesIdleCores(t *testing.T) {
	withHostCores(t, 22)
	cores := []proc.CoreLoad{{Core: 3, Pct: 96}, {Core: 7, Pct: 88}, {Core: 12, Pct: 40}}
	lines := coreBlock(cores, hostCores(), 80, 20)

	var bars []string
	for _, l := range lines {
		if strings.Contains(stripANSI(l), " core ") {
			bars = append(bars, l)
		}
	}
	if len(bars) != 3 {
		t.Fatalf("got %d core bars, want 3:\n%s", len(bars), strings.Join(lines, "\n"))
	}
	if len(lines) != 5 { // total line + 3 bars + collapse line
		t.Fatalf("block is %d lines, want 5 (total, 3 bars, one collapse line):\n%s",
			len(lines), strings.Join(lines, "\n"))
	}
	plain := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "(19 other cores: 0%)") {
		t.Errorf("missing the one-line collapse for the 19 idle cores:\n%s", plain)
	}
	if !strings.Contains(plain, "2.2 of 22 cores") {
		t.Errorf("missing the \"N of M cores\" summary:\n%s", plain)
	}
	for _, c := range []string{" core  3 ", " core  7 ", " core 12 "} {
		if !strings.Contains(plain, c) {
			t.Errorf("missing %q; core numbers must be right-aligned into a column:\n%s", c, plain)
		}
	}
}

// TestCoreBlockIsBusiestFirstAndReusesTheSharedGauge: the order comes from
// the backend and the block must not reorder it; the bar must be the very
// gauge the header and the charts already use (meter -> levelColor), so
// there is one colour scale in this view, not two. Compared against meter's
// own output rather than escape sequences, so this holds under NO_COLOR and
// off a TTY exactly as it does on one.
func TestCoreBlockIsBusiestFirstAndReusesTheSharedGauge(t *testing.T) {
	withHostCores(t, 8)
	cores := []proc.CoreLoad{{Core: 1, Pct: 95}, {Core: 4, Pct: 10}}
	lines := coreBlock(cores, hostCores(), 80, 20)
	hot, cold := lines[1], lines[2]
	if !strings.Contains(stripANSI(hot), "core 1") || !strings.Contains(stripANSI(cold), "core 4") {
		t.Fatalf("bars are not in the order the backend gave:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.Contains(hot, meter(95, 100, coreBarWidth)) {
		t.Errorf("the 95%% bar is not the shared gauge; a second colour scale has crept in:\n%q", hot)
	}
	if !strings.Contains(cold, meter(10, 100, coreBarWidth)) {
		t.Errorf("the 10%% bar is not the shared gauge:\n%q", cold)
	}
	// And the shared scale really does separate them by magnitude.
	if levelColor(0.95).GetForeground() == levelColor(0.10).GetForeground() {
		t.Error("levelColor no longer distinguishes a saturated core from an idle one")
	}
}

// TestCoreBlockCarriesNoColourOfItsOwn: every styled span in the block comes
// from an existing style (meter/dimStyle), so lipgloss's profile handling —
// NO_COLOR, a non-TTY — is the single thing that decides whether colour is
// emitted. Nothing here writes an escape directly.
func TestCoreBlockCarriesNoColourOfItsOwn(t *testing.T) {
	withHostCores(t, 8)
	lines := coreBlock([]proc.CoreLoad{{Core: 1, Pct: 95}}, hostCores(), 80, 20)
	for _, l := range lines {
		rest := strings.ReplaceAll(l, meter(95, 100, coreBarWidth), "")
		rest = strings.ReplaceAll(rest, dimStyle.Render(stripANSI(rest)), stripANSI(rest))
		if strings.Contains(rest, "\x1b[") {
			t.Errorf("line carries colour from outside meter/dimStyle: %q", l)
		}
	}
}

// TestPerCoreDegradesWithHeight pins the order of degradation:
// tall  -> the full bar block under the CPU header
// short -> one inline segment in the CPU header's own gap, costing no rows
// short AND narrow -> nothing, and the layout is what it was before this
// feature existed.
func TestPerCoreDegradesWithHeight(t *testing.T) {
	withHostCores(t, 22)
	cores := []proc.CoreLoad{{Core: 3, Pct: 96}, {Core: 7, Pct: 88}}
	sel := proc.Snapshot{Name: "sched", CPU: 184, RSS: 1 << 30}
	hist := flatHistory(60, 184)

	tall := stripANSI(metricsContent(sel, hist, cores, 90, 20, "braille", false))
	if !strings.Contains(tall, " core 3 ") || !strings.Contains(tall, "of 22 cores") {
		t.Fatalf("tall pane has no bar block:\n%s", tall)
	}

	short := stripANSI(metricsContent(sel, hist, cores, 90, 6, "braille", false))
	if strings.Contains(short, " core 3 ") {
		t.Fatalf("the bar block must be the first thing to go at h=6:\n%s", short)
	}
	if !strings.Contains(strings.SplitN(short, "\n", 2)[0], "3:96%") {
		t.Fatalf("no inline per-core segment in the CPU header at h=6:\n%s", short)
	}

	// Narrow enough that the CPU header has no gap to lend, and short.
	narrow := metricsContent(sel, hist, cores, 44, 6, "braille", false)
	if narrow != metricsContent(sel, hist, nil, 44, 6, "braille", false) {
		t.Fatalf("a short, narrow pane is not identical to the no-per-core layout:\n%s", stripANSI(narrow))
	}
}

// TestPerCoreNeverOverflowsThePane is the bug this repo has shipped twice: a
// panel that pushes content off-screen. The user runs a 210x9 pane, so every
// height down to 3 is checked, at four widths, through the real framing path.
func TestPerCoreNeverOverflowsThePane(t *testing.T) {
	withHostCores(t, 22)
	cores := make([]proc.CoreLoad, 12)
	for i := range cores {
		cores[i] = proc.CoreLoad{Core: i * 2, Pct: float64(100 - 3*i)}
	}
	m, f := newModel("api")
	f.histories["api"] = flatHistory(200, 900)
	f.cores["api"] = cores
	m.mainView = viewMetrics
	m.refresh()
	m.mainView = viewMetrics

	// h < 3 has no content rows at all: a frame is two border rows plus at
	// least one line, which is true with or without this feature. The range
	// runs well past 9 as well, because the per-core block only exists above
	// coreBlockMinHeight — a check that stopped at the short pane would
	// never execute the code that can overflow a tall one.
	sel := proc.Snapshot{Name: "api", CPU: 900, RSS: 1 << 30}
	for _, w := range []int{210, 80, 40, 24} {
		for h := 34; h >= 3; h-- {
			// frame() clips, so the panel is always exactly h rows — that
			// alone proves nothing. What must hold is that the body never
			// produces more lines than the pane can show, because
			// everything past innerH is silently thrown away, MEM's chart
			// first. The bound is max(innerH, what this view already
			// produced before per-core existed): at innerH 4 and 5 the
			// charts have always overflowed by a row, and this feature must
			// not make that worse.
			innerW, innerH := w-2, h-3
			if innerH >= 1 {
				body := metricsContent(sel, m.history, m.cores, max(1, innerW), innerH, "braille", false)
				lines := strings.Split(body, "\n")
				before := strings.Count(metricsContent(sel, m.history, nil, max(1, innerW), innerH, "braille", false), "\n") + 1
				if limit := max(innerH, before); len(lines) > limit {
					t.Errorf("w=%d h=%d: body is %d lines for %d rows of pane (%d before per-core); %d would be clipped:\n%s",
						w, h, len(lines), innerH, before, len(lines)-limit, stripANSI(body))
				}
				for i, line := range lines {
					if got := lipgloss.Width(line); got > max(1, innerW) {
						t.Errorf("w=%d h=%d body line %d: %d cells, want <= %d: %q",
							w, h, i, got, innerW, stripANSI(line))
					}
				}
			}
			out := m.mainPanel(w, h)
			if got := lipgloss.Height(out); got != h {
				t.Errorf("w=%d h=%d: panel is %d rows, want %d", w, h, got, h)
			}
			for i, line := range strings.Split(out, "\n") {
				if got := lipgloss.Width(line); got != w {
					t.Errorf("w=%d h=%d line %d: %d cells, want %d: %q",
						w, h, i, got, w, stripANSI(line))
				}
			}
		}
	}
}

// TestShortPaneKeepsTheRowsItHadBeforePerCore: below coreBlockMinHeight the
// body must be byte-identical with and without per-core data apart from the
// header's inline segment — the charts must not lose a row they had before.
func TestShortPaneKeepsTheRowsItHadBeforePerCore(t *testing.T) {
	withHostCores(t, 22)
	cores := []proc.CoreLoad{{Core: 3, Pct: 96}, {Core: 7, Pct: 88}}
	sel := proc.Snapshot{Name: "sched", CPU: 184, RSS: 1 << 30}
	hist := flatHistory(60, 184)
	for h := 1; h < coreBlockMinHeight; h++ {
		with := strings.Split(stripANSI(metricsContent(sel, hist, cores, 90, h, "braille", false)), "\n")
		without := strings.Split(stripANSI(metricsContent(sel, hist, nil, 90, h, "braille", false)), "\n")
		if len(with) != len(without) {
			t.Fatalf("h=%d: %d lines with per-core data, %d without", h, len(with), len(without))
		}
		for i := range with {
			if i == 0 {
				continue // the CPU header carries the inline segment, by design
			}
			if with[i] != without[i] {
				t.Errorf("h=%d line %d changed:\n  with:    %q\n  without: %q", h, i, with[i], without[i])
			}
		}
	}
}

// TestCoreCPUIsAskedForOnlyByTheMetricsView mirrors History's contract: the
// backend call is one per refresh and must not be paid when nobody is
// looking at it.
func TestCoreCPUIsAskedForOnlyByTheMetricsView(t *testing.T) {
	m, f := newModel("api")
	f.cores["api"] = []proc.CoreLoad{{Core: 1, Pct: 50}}

	m.mainView = viewLogs
	m.refresh()
	if m.cores != nil {
		t.Fatalf("the Logs view fetched per-core data: %v", m.cores)
	}
	m.mainView = viewMetrics
	m.refresh()
	if len(m.cores) != 1 {
		t.Fatalf("the Metrics view did not fetch per-core data: %v", m.cores)
	}
}

// TestSideColumnCostsNoRows: the user's pane is 210x9 — wide enough for the
// bars, far too short to give them rows. The column has to come out of the
// width, so the body must be exactly as many lines as it was with no
// per-core data at all.
func TestSideColumnCostsNoRows(t *testing.T) {
	old := hostCPUPercent
	hostCPUPercent = func() float64 { return 2200 }
	t.Cleanup(func() { hostCPUPercent = old })

	hist := make([]proc.Sample, 60)
	for i := range hist {
		hist[i] = proc.Sample{CPU: 385, RSS: 2648 << 20}
	}
	cores := []proc.CoreLoad{{Core: 3, Pct: 96}, {Core: 7, Pct: 88}, {Core: 12, Pct: 94}}
	sel := proc.Snapshot{Name: "s", CPU: 385, RSS: 2648 << 20}

	for _, h := range []int{5, 6, 9, 14, 20} {
		with := metricsContent(sel, hist, cores, 210, h, "braille", false)
		without := metricsContent(sel, hist, nil, 210, h, "braille", false)
		if a, b := len(strings.Split(with, "\n")), len(strings.Split(without, "\n")); a != b {
			t.Errorf("h=%d: %d lines with per-core, %d without — the column stole rows", h, a, b)
		}
		if !strings.Contains(stripANSI(with), "core  3") {
			t.Errorf("h=%d: no core bars at 210 columns:\n%s", h, stripANSI(with))
		}
	}
}

// TestSideColumnKeepsEveryLineExactlyInnerW: the column is pasted on the
// right, so it is the charts that narrow — never the panel. A line one cell
// too wide is what makes frame() clip, which is how this pane has broken
// before.
func TestSideColumnKeepsEveryLineExactlyInnerW(t *testing.T) {
	old := hostCPUPercent
	hostCPUPercent = func() float64 { return 2200 }
	t.Cleanup(func() { hostCPUPercent = old })

	hist := make([]proc.Sample, 60)
	for i := range hist {
		hist[i] = proc.Sample{CPU: 385, RSS: 2648 << 20}
	}
	cores := []proc.CoreLoad{{Core: 3, Pct: 96}, {Core: 21, Pct: 88}}
	// A CJK name is not in the body, but the core numbers vary in width and
	// padCells measures cells — check several widths and heights.
	for _, w := range []int{100, 120, 210} {
		for _, h := range []int{5, 9, 20} {
			out := metricsContent(proc.Snapshot{Name: "中文名", CPU: 385, RSS: 2648 << 20}, hist, cores, w, h, "braille", false)
			for i, l := range strings.Split(out, "\n") {
				if got := lipgloss.Width(stripANSI(l)); got != w {
					t.Fatalf("w=%d h=%d line %d is %d cells: %q", w, h, i, got, stripANSI(l))
				}
			}
		}
	}
}
