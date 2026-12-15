package ui

import (
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/config"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// blockChars is every glyph the "blocks" chart mode can emit, for detecting
// "at least one block character was drawn".
const blockChars = "▁▂▃▄▅▆▇█"

func containsBlock(s string) bool {
	return strings.ContainsAny(s, blockChars)
}

// containsBraille reports whether s has any braille pattern rune
// (U+2800-U+28FF), the signature of the default chart mode.
func containsBraille(s string) bool {
	for _, r := range s {
		if r >= 0x2800 && r <= 0x28FF {
			return true
		}
	}
	return false
}

// TestMetricsViewRendersCharts: a fake backend with a known history renders
// a view containing CPU, MEM, "cur", and braille dots by default.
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
	for _, want := range []string{"CPU", "MEM", "cur"} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics view missing %q:\n%s", want, out)
		}
	}
	if !containsBraille(out) {
		t.Fatalf("expected braille dots by default in:\n%s", out)
	}
}

// TestBrailleChartShape: a known ramp renders with braille runes present and
// the dot density increasing left to right (a rising ramp fills more dots
// toward the newer/right-hand samples).
func TestBrailleChartShape(t *testing.T) {
	vals := make([]float64, 60)
	for i := range vals {
		vals[i] = float64(i) // rising ramp, newest (highest) at the end
	}
	lines := chartLines(vals, 59, 40, 3, config.ChartBraille, true, formatCPUCompactTrim)
	joined := strings.Join(lines, "\n")
	if !containsBraille(joined) {
		t.Fatalf("expected braille runes:\n%s", joined)
	}
	// Count dots (popcount of mask) in the left third vs the right third of
	// the baseline row; the ramp must read denser on the right.
	last := stripANSI(lines[len(lines)-1])
	runes := []rune(last)
	dotsIn := func(rs []rune) int {
		n := 0
		for _, r := range rs {
			if r >= 0x2800 && r <= 0x28FF {
				n += popcount(int(r) - 0x2800)
			}
		}
		return n
	}
	third := len(runes) / 3
	left := dotsIn(runes[:third])
	right := dotsIn(runes[len(runes)-third:])
	if right <= left {
		t.Fatalf("expected more dots on the right (newer/higher) than the left: left=%d right=%d\n%s", left, right, last)
	}
}

func popcount(v int) int {
	n := 0
	for v > 0 {
		n += v & 1
		v >>= 1
	}
	return n
}

// TestChartFallbackToBlocks: with chart mode "blocks" the same data renders
// with block runes and no braille runes anywhere in the chart.
func TestChartFallbackToBlocks(t *testing.T) {
	vals := make([]float64, 40)
	for i := range vals {
		vals[i] = float64(i) * 2
	}
	lines := chartLines(vals, 80, 30, 3, config.ChartBlocks, true, formatCPUCompactTrim)
	joined := strings.Join(lines, "\n")
	if containsBraille(joined) {
		t.Fatalf("blocks mode must not emit braille runes:\n%s", joined)
	}
	if !containsBlock(joined) {
		t.Fatalf("expected block runes in blocks mode:\n%s", joined)
	}
}

// TestMetricsNoNaNOrInf: empty, all-zero, single-sample and over-long
// histories all render without a NaN/+Inf/-Inf in the output, for both
// chart modes.
func TestMetricsNoNaNOrInf(t *testing.T) {
	assertClean := func(t *testing.T, out string) {
		t.Helper()
		for _, bad := range []string{"NaN", "+Inf", "-Inf"} {
			if strings.Contains(out, bad) {
				t.Fatalf("output contains %q:\n%s", bad, out)
			}
		}
	}
	sel := proc.Snapshot{Name: "api", State: proc.Running}
	histories := map[string][]proc.Sample{
		"empty":  nil,
		"zero":   make([]proc.Sample, 30),
		"single": {{CPU: 12.5, RSS: 1024 * 1024}},
		"long":   make([]proc.Sample, 500),
	}
	for i := range histories["long"] {
		histories["long"][i] = proc.Sample{CPU: float64(i % 150), RSS: uint64(i) * 1024 * 1024}
	}
	for name, hist := range histories {
		for _, mode := range []string{config.ChartBraille, config.ChartBlocks} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				out := metricsContent(sel, hist, nil, 100, 20, mode, false)
				assertClean(t, out)
			})
		}
	}
}

// TestMetricsFitsWidth: at w in {40,60,120,200} every rendered line fits,
// including a 4-digit CPU peak and a multi-gigabyte RSS.
func TestMetricsFitsWidth(t *testing.T) {
	hist := make([]proc.Sample, 120)
	for i := range hist {
		hist[i] = proc.Sample{CPU: float64(i) * 10, RSS: uint64(i) * 100 * 1024 * 1024}
	}
	hist[len(hist)-1] = proc.Sample{CPU: 1234, RSS: 5 * 1024 * 1024 * 1024} // 4-digit CPU, multi-GB RSS
	sel := proc.Snapshot{Name: "api", State: proc.Running, CPU: 1234, RSS: 5 * 1024 * 1024 * 1024}

	for _, w := range []int{40, 60, 120, 200} {
		for _, mode := range []string{config.ChartBraille, config.ChartBlocks} {
			out := metricsContent(sel, hist, nil, w, 20, mode, false)
			for i, line := range strings.Split(out, "\n") {
				if lw := lipgloss.Width(line); lw > w {
					t.Fatalf("mode=%s w=%d line %d is %d cells wide: %q", mode, w, i, lw, line)
				}
			}
		}
	}
}

// TestMetricsRowsFitWidth exercises the full mainPanel path (frame + tab
// strip) at the same widths, matching the original test's coverage.
func TestMetricsRowsFitWidth(t *testing.T) {
	m, f := newModel("api")
	hist := make([]proc.Sample, 120)
	for i := range hist {
		hist[i] = proc.Sample{CPU: float64(i) * 10, RSS: uint64(i) * 100 * 1024 * 1024}
	}
	hist[len(hist)-1] = proc.Sample{CPU: 1234, RSS: 5 * 1024 * 1024 * 1024}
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

// TestMetricsShortPaneDegrades: as innerH shrinks, the documented order
// holds — both charts shrink to their 2-row minimum, then the timeline
// caption and MEM's axis labels go, then the charts disappear leaving just
// the two header lines (with their gauges) — and nothing panics at any
// height, including 0 and negative.
func TestMetricsShortPaneDegrades(t *testing.T) {
	hist := make([]proc.Sample, 30)
	for i := range hist {
		hist[i] = proc.Sample{CPU: float64(i), RSS: uint64(i) * 1024 * 1024}
	}
	sel := proc.Snapshot{Name: "api", State: proc.Running, CPU: 29, RSS: 29 * 1024 * 1024}

	for h := 20; h >= -1; h-- {
		out := metricsContent(sel, hist, nil, 80, h, config.ChartBraille, false)
		lines := strings.Split(out, "\n")
		switch {
		case h >= 2*metricsMinRows+3:
			if !strings.Contains(out, "ago") {
				t.Errorf("h=%d: expected the timeline caption", h)
			}
			if !containsBraille(out) {
				t.Errorf("h=%d: expected chart rows", h)
			}
		case h >= 2*metricsMinRows:
			if strings.Contains(out, "ago") {
				t.Errorf("h=%d: timeline caption should be gone", h)
			}
			if !containsBraille(out) {
				t.Errorf("h=%d: charts should still be shown at the minimum row count", h)
			}
		default:
			if len(lines) != 2 {
				t.Errorf("h=%d: expected exactly the 2 header lines, got %d: %q", h, len(lines), out)
			}
			if containsBraille(out) {
				t.Errorf("h=%d: charts should be gone", h)
			}
		}
	}
}

// TestMeterReflectsValue: 0%, 50%, 100% and above-scale values produce the
// expected filled proportion, and the meter's total width never changes.
func TestMeterReflectsValue(t *testing.T) {
	const width = 14
	cases := []struct {
		value, scale float64
		wantFilled   int
	}{
		{0, 100, 0},
		{50, 100, 6}, // (width-2)*0.5 rounded
		{100, 100, 12},
		{250, 100, 12}, // above scale: clamped to full, not overflowed
	}
	for _, c := range cases {
		got := meter(c.value, c.scale, width)
		if w := lipgloss.Width(got); w != width {
			t.Errorf("meter(%v,%v) width = %d, want %d: %q", c.value, c.scale, w, width, got)
		}
		filled := strings.Count(stripANSI(got), "█")
		if filled != c.wantFilled {
			t.Errorf("meter(%v,%v) filled = %d, want %d: %q", c.value, c.scale, filled, c.wantFilled, got)
		}
	}
}

// TestMetricsViewHandlesEmptyAndFlatHistory keeps the original regression:
// no history, and an all-zero history, both render without panicking.
func TestMetricsViewHandlesEmptyAndFlatHistory(t *testing.T) {
	m, f := newModel("api")
	m.mainView = viewMetrics
	m.focus = panelLogs

	f.histories["api"] = nil
	m.refresh()
	m.mainView = viewMetrics
	out := m.mainPanel(80, 20)
	if strings.Contains(out, "NaN") || strings.Contains(out, "+Inf") || strings.Contains(out, "-Inf") {
		t.Fatalf("empty history produced NaN/Inf:\n%s", out)
	}

	flat := make([]proc.Sample, 30)
	f.histories["api"] = flat
	m.refresh()
	m.mainView = viewMetrics
	out = m.mainPanel(80, 20)
	if strings.Contains(out, "NaN") || strings.Contains(out, "+Inf") || strings.Contains(out, "-Inf") {
		t.Fatalf("flat history produced NaN/Inf:\n%s", out)
	}
}

// TestChartDegenerateInputsDoNotPanic covers the remaining degenerate shapes
// the spec calls out directly: single sample, and history longer than the
// chart is wide.
func TestChartDegenerateInputsDoNotPanic(t *testing.T) {
	for _, mode := range []string{config.ChartBraille, config.ChartBlocks} {
		_ = chartLines(nil, 0, 40, 3, mode, true, formatCPUCompactTrim)
		_ = chartLines([]float64{5}, 10, 40, 3, mode, true, formatCPUCompactTrim)
		long := make([]float64, 1000)
		_ = chartLines(long, 100, 10, 3, mode, true, formatCPUCompactTrim)
	}
}

func TestDotMaskNoDivideByZero(t *testing.T) {
	plot := braillePlot([]float64{0, 0, 0}, 0, 10, 3)
	for _, row := range plot {
		for _, cell := range row {
			for _, r := range cell {
				if math.IsNaN(float64(r)) {
					t.Fatalf("unexpected NaN rune")
				}
			}
		}
	}
}

// TestChartScaleUsesTheHostNotThePeak pins the rule that makes two charts
// comparable: full scale is the machine's capacity, and the series' own peak
// only takes over when it would otherwise be clipped off the top.
func TestChartScaleUsesTheHostNotThePeak(t *testing.T) {
	tests := []struct {
		name       string
		host, peak float64
		want       float64
	}{
		{"idle process on a big box scales to the box", 3200, 40, 3200},
		{"busy process still scales to the box", 3200, 2900, 3200},
		{"a peak above the host is not clipped", 3200, 4000, 4000},
		{"no host figure falls back to the peak", 0, 512, 512},
		{"equal is not above", 3200, 3200, 3200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := chartScale(tc.host, tc.peak); got != tc.want {
				t.Fatalf("chartScale(%v, %v) = %v, want %v", tc.host, tc.peak, got, tc.want)
			}
		})
	}
}

// TestMetricsChartsAreHostScaled: under peak scaling every series was
// normalised to its own maximum, so a process pinning 16 cores and one
// pinning all 32 drew byte-identical charts — both full height. Against a
// host scale they must differ, and the 16-core one must sit at half height.
func TestMetricsChartsAreHostScaled(t *testing.T) {
	old := hostCPUPercent
	hostCPUPercent = func() float64 { return 3200 } // a 32-core box
	t.Cleanup(func() { hostCPUPercent = old })

	render := func(cpu float64) string {
		hist := make([]proc.Sample, 40)
		for i := range hist {
			hist[i] = proc.Sample{CPU: cpu, RSS: 1 << 20}
		}
		return metricsContent(proc.Snapshot{Name: "p", CPU: cpu}, hist, nil, 80, 20, "braille", false)
	}
	half, full := render(1600), render(3200)
	if half == full {
		t.Fatal("16 cores and 32 cores drew identical charts: each series is still normalised to its own peak")
	}
	// Both are flat lines, so "full height" is exactly the count of solid
	// cells: saturating the box must draw strictly more of them.
	if hf, ff := strings.Count(half, "⣿"), strings.Count(full, "⣿"); hf >= ff {
		t.Errorf("solid cells: half-box %d, full-box %d — want strictly fewer for half\nhalf:\n%s\nfull:\n%s", hf, ff, half, full)
	}
}

// TestZoomFallsBackToPeakScaling: the host scale is what makes two charts
// comparable, but it is bad at the one job charts are for — watching a JVM
// creep from 400M to 2.6G, which against 30G of RAM is a few pixels. z gives
// the series' own peak back.
func TestZoomFallsBackToPeakScaling(t *testing.T) {
	old := hostMemBytes
	hostMemBytes = func() float64 { return 32 << 30 }
	t.Cleanup(func() { hostMemBytes = old })

	// A leak: 400M climbing to 2.6G.
	hist := make([]proc.Sample, 60)
	for i := range hist {
		hist[i] = proc.Sample{RSS: uint64(400<<20) + uint64(i)*uint64(37<<20)}
	}
	sel := proc.Snapshot{Name: "api", RSS: hist[len(hist)-1].RSS}

	full := metricsContent(sel, hist, nil, 80, 20, "braille", false)
	zoomed := metricsContent(sel, hist, nil, 80, 20, "braille", true)
	if full == zoomed {
		t.Fatal("z changed nothing: the charts are still drawn at the same scale")
	}
	// Against the whole box the climb hugs the baseline; zoomed, the peak
	// has to reach the MEM chart's top row.
	memTop := func(out string) string {
		lines := strings.Split(out, "\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "MEM") && i+1 < len(lines) {
				return lines[i+1]
			}
		}
		t.Fatalf("no MEM chart in:\n%s", out)
		return ""
	}
	if containsBraille(memTop(full)) {
		t.Errorf("host-scaled: a 2.6G process should leave a 32G chart's top row empty, got %q", memTop(full))
	}
	if !containsBraille(memTop(zoomed)) {
		t.Errorf("zoomed: the peak should reach the top row, got %q", memTop(zoomed))
	}
}

// TestTimelineCaptionAlignsWithThePlot: "1m ago" describes the oldest
// plotted column, so it has to start where the plot starts — not at the
// frame edge, which put it under the axis labels instead, six columns left
// of the sample it names.
func TestTimelineCaptionAlignsWithThePlot(t *testing.T) {
	hist := make([]proc.Sample, 60)
	for i := range hist {
		hist[i] = proc.Sample{CPU: 45, RSS: 2648 << 20}
	}
	out := metricsContent(proc.Snapshot{Name: "s", CPU: 45, RSS: 2648 << 20}, hist, nil, 76, 14, "braille", false)
	lines := strings.Split(stripANSI(out), "\n")

	var baseline, caption string
	for i, l := range lines {
		if strings.Contains(l, "┼") && baseline == "" {
			baseline = l
			if i+1 < len(lines) {
				caption = lines[i+1]
			}
		}
	}
	if baseline == "" || !strings.Contains(caption, "ago") {
		t.Fatalf("no baseline/caption pair in:\n%s", stripANSI(out))
	}
	plotStart := strings.Index(baseline, "┼") + 1
	capStart := len(caption) - len(strings.TrimLeft(caption, " "))
	if capStart != plotStart {
		t.Errorf("caption starts at column %d, plot at %d\n%s\n%s", capStart, plotStart, baseline, caption)
	}
}

// TestTraceIsContinuousAcrossZeroSamples: a sample of exactly 0 is data —
// "idle" — and must sit on the baseline. Dropping it left holes in the
// trace, which reads as a rendering fault rather than as a quiet process.
func TestTraceIsContinuousAcrossZeroSamples(t *testing.T) {
	// A run of zeros, not an alternating one: a braille column packs two
	// samples, so a single zero beside a non-zero still lights the cell and
	// would hide the bug.
	hist := make([]proc.Sample, 60)
	for i := range hist {
		cpu := 45.0
		if i >= 20 && i < 34 {
			cpu = 0 // the process went idle for a stretch
		}
		hist[i] = proc.Sample{CPU: cpu, RSS: 2648 << 20}
	}
	out := stripANSI(metricsContent(proc.Snapshot{Name: "s"}, hist, nil, 76, 14, "braille", false))
	for _, l := range strings.Split(out, "\n") {
		i := strings.Index(l, "┼")
		if i < 0 {
			continue
		}
		plot := string([]rune(l)[i+1:])
		// Leading "─" is the part of the window with no samples yet. Past
		// the first plotted cell, a "─" or a blank means a real sample was
		// rounded away — the axis rule and an idle process must not look
		// the same.
		rest := strings.TrimLeft(plot, "─")
		if j := strings.IndexAny(rest, "─ "); j >= 0 {
			t.Fatalf("gap at column %d of the plotted trace: %q", j, rest)
		}
		return
	}
	t.Fatal("no baseline row found")
}
