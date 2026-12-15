package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/config"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// blockLevels are the eight vertical block glyphs the "blocks" chart mode
// (config.ChartBlocks) draws, lowest to highest — the font-safe fallback for
// terminals without braille glyph coverage.
var blockLevels = []rune("▁▂▃▄▅▆▇█")

// meterWidth is the constant total width (including its ▕▏ brackets) of the
// cur-value gauge on each header line.
const meterWidth = 14

// metricsMinRows is the floor a chart shrinks to before the next
// degradation step (dropping the timeline caption and MEM's axis labels,
// then the charts entirely) kicks in. See metricsContent.
const metricsMinRows = 2

// metricsPanel renders the Metrics view: a CPU and a MEM area chart over the
// selected process's sampled history, each with a cur-value header and gauge.
// The backend call for History happens in refresh (model.go), only while
// this view is visible.
// metricsContentFor returns the Metrics view's body; mainPanel frames it and
// owns the title and tab strip. innerW/innerH are the space left after the
// frame border and the tab strip line.
func (m model) metricsContentFor(innerW, innerH int) string {
	sel, ok := m.selected()
	if !ok {
		return ""
	}
	mode := m.chart
	if mode == "" {
		mode = config.ChartBraille
	}
	content := metricsContent(sel, m.history, m.cores, max(1, innerW), max(1, innerH), mode, m.zoom)
	if sel.State != proc.Running && sel.State != proc.Starting {
		// A stopped/failed process still shows its history, dimmed — each
		// line individually, so the dim style's own reset code can't bleed
		// into (or get cut off by) the next line the way a single Render()
		// over the whole multi-line block risks.
		lines := strings.Split(content, "\n")
		for i, l := range lines {
			lines[i] = dimStyle.Render(l)
		}
		content = strings.Join(lines, "\n")
	}
	return content
}

// metricsContent builds the Metrics view's body: a CPU header+chart and a MEM
// header+chart, with the per-core CPU breakdown between the CPU header and
// the CPU chart. Degrades in a fixed order as innerH shrinks: the per-core
// block goes first (to its inline form in the CPU header's own gap, then
// away entirely — see corecpu.go), then both charts shrink to
// metricsMinRows rows, then the timeline caption and MEM's axis labels go,
// then the charts disappear leaving just the two header lines (which always
// carry their gauge). Below coreBlockMinHeight the layout is exactly what it
// was before the per-core block existed.
func metricsContent(sel proc.Snapshot, hist []proc.Sample, cores []proc.CoreLoad, innerW, innerH int, mode string, zoom bool) string {
	cpuVals, rssVals := make([]float64, len(hist)), make([]float64, len(hist))
	for i, s := range hist {
		cpuVals[i] = s.CPU
		rssVals[i] = float64(s.RSS)
	}
	// Both charts are scaled against the whole machine rather than the
	// series' own peak, so a chart's height means "share of this box" and
	// stays comparable between processes and over time. See hostscale.go.
	//
	// zoom gives back the series' own peak for the one job the host scale is
	// bad at: watching a shape rather than a share. A JVM creeping from
	// 400M to 2.6G is the reason to have charts at all, and against 30G of
	// RAM that climb is four pixels. Zoomed, it fills the pane — at the
	// cost of two processes' charts no longer meaning the same thing.
	host := hostCPUPercent()
	if zoom {
		host = 0
	}
	cpuScale := chartScale(host, maxOf(cpuVals))
	if cpuScale < 100 {
		// One fully busy core is the smallest scale worth drawing, even on
		// a single-core box with an idle process.
		cpuScale = 100
	}
	hostMem := hostMemBytes()
	if zoom {
		hostMem = 0
	}
	rssScale := chartScale(hostMem, maxOf(rssVals))

	// The per-core block claims its rows before the charts size themselves,
	// so the charts shrink around it rather than being pushed off the pane.
	// innerH-6 is exactly what is left once the two headers and two
	// metricsMinRows charts have theirs, which is what keeps the total at
	// or under innerH at every height (see the arithmetic below: with
	// avail >= 6 the body is always exactly avail + len(coreRows) lines).
	// The per-core grid takes columns, never rows: a pane split horizontally
	// is short and wide, which is exactly the shape that can spare width and
	// not height. The charts narrow around it.
	var side []string
	sideW, bodyW := 0, innerW
	if innerH > 0 {
		if side, sideW = coreGrid(cores, hostCores(), innerH, innerW-coreGridMinBody-1); len(side) > 0 {
			bodyW = innerW - sideW - 1
		}
	}
	// The summary rides in the CPU header's spare gap so it costs no row
	// either; where even one grid column will not fit, that gap carries the
	// busiest cores instead.
	inline := ""
	if hdr := metricHeaderRight(sel.CPU, cpuScale, formatCPUCompactTrim); len(side) > 0 {
		inline = dimStyle.Render(coreSummary(cores, hostCores()))
		if coreInlineBudget(hdr, bodyW) < lipgloss.Width(stripANSI(inline)) {
			inline = ""
		}
	} else {
		inline = coreInline(cores, hostCores(), coreInlineBudget(hdr, bodyW))
	}
	cpuHeader := metricHeader("CPU", inline, sel.CPU, cpuScale, formatCPUCompactTrim, bodyW)
	rssHeader := metricHeader("MEM", "", float64(sel.RSS), rssScale, formatMBCompactTrim, bodyW)

	if innerH < 2*metricsMinRows {
		return strings.Join(withSide([]string{cpuHeader, rssHeader}, side, bodyW, sideW), "\n")
	}

	avail := innerH
	showExtras := avail >= 2*metricsMinRows+3
	rows := metricsMinRows
	if showExtras {
		rows = metricsMinRows + (avail-(2*metricsMinRows+3))/2
	}

	cpuLines := chartLines(cpuVals, cpuScale, bodyW, rows, mode, true, formatCPUCompactTrim)
	rssLines := chartLines(rssVals, rssScale, bodyW, rows, mode, showExtras, formatMBCompactTrim)

	lines := make([]string, 0, 3+2*rows)
	lines = append(lines, cpuHeader)
	lines = append(lines, cpuLines...)
	if showExtras {
		lines = append(lines, timelineLine(len(hist), bodyW, chartGutter(cpuScale, formatCPUCompactTrim, true)))
	}
	lines = append(lines, rssHeader)
	lines = append(lines, rssLines...)
	return strings.Join(withSide(lines, side, bodyW, sideW), "\n")
}

// withSide pastes the per-core grid on, when there is one.
func withSide(lines, side []string, bodyW, sideW int) []string {
	if len(side) == 0 {
		return lines
	}
	return joinSideColumn(lines, side, bodyW, sideW)
}

// metricHeaderRight is the header's right-hand group: "cur <value>", the
// gauge, and the chart's scale maximum. Split out so the per-core inline
// form can measure the gap left over before the header is assembled.
func metricHeaderRight(cur, scale float64, curFmt func(float64) string) string {
	return fmt.Sprintf("cur %s   %s  %s", curFmt(cur), meter(cur, scale, meterWidth), curFmt(scale))
}

// metricHeader renders one chart's header line: the series name on the
// left, an optional middle segment (the per-core inline form; "" for MEM),
// then "cur <value>", the gauge, and the chart's scale maximum, right
// aligned to innerW. curFmt also formats the scale label, so the two never
// drift on units/precision.
//
// middle is dropped rather than allowed to squeeze the two ends together:
// it is the least important thing on the line.
func metricHeader(label, middle string, cur, scale float64, curFmt func(float64) string, innerW int) string {
	right := metricHeaderRight(cur, scale, curFmt)
	left := label
	if middle != "" && innerW-lipgloss.Width(label)-lipgloss.Width(middle)-lipgloss.Width(right)-4 >= 0 {
		left = label + "   " + middle
	}
	pad := innerW - lipgloss.Width(left) - lipgloss.Width(right)
	if pad < 1 {
		pad = 1
	}
	return padCells(left+strings.Repeat(" ", pad)+right, innerW)
}

// formatCPUCompactTrim/formatMBCompactTrim reuse the list view's fixed-width
// formatters (so a 4-digit CPU peak or multi-GB RSS format identically
// everywhere) but trim the padding those formatters add for column
// alignment — a header/axis label isn't a column.
func formatCPUCompactTrim(v float64) string { return strings.TrimSpace(formatCPUCompact(v)) }
func formatMBCompactTrim(v float64) string  { return strings.TrimSpace(formatMBCompact(uint64(v))) }

// meter renders a fixed-width ▕████░░░░▏ gauge, filled proportionally to
// value/scale (clamped to [0,1] — an above-scale value still shows full,
// never overflowing the constant width) and coloured by the same
// green/yellow/red thresholds as the chart (levelColor).
func meter(value, scale float64, width int) string {
	if width < 2 {
		width = 2
	}
	inner := width - 2
	ratio := 0.0
	if scale > 0 {
		ratio = value / scale
	}
	clamped := ratio
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 1 {
		clamped = 1
	}
	filled := int(math.Round(clamped * float64(inner)))
	bar := levelColor(ratio).Render(strings.Repeat("█", filled))
	return "▕" + bar + strings.Repeat("░", inner-filled) + "▏"
}

// levelColor is the shared green-below-50%, yellow-50-80%, red-above-80%
// scale used by both the chart columns and the header gauge.
func levelColor(ratio float64) lipgloss.Style {
	switch {
	case ratio > 0.8:
		return lipgloss.NewStyle().Foreground(colFail)
	case ratio >= 0.5:
		return lipgloss.NewStyle().Foreground(colWarn)
	default:
		return lipgloss.NewStyle().Foreground(colAccent)
	}
}

// timelineLine is the "<window> ago ... now" caption drawn once, under the
// CPU chart only — the same window applies to MEM's chart, so a second copy
// would only be noise.
// indent is the width of the chart's axis-label gutter plus its axis glyph,
// so "1m ago" lands under the oldest plotted column rather than under the
// scale labels — the caption describes the plot, not the whole line.
func timelineLine(nSamples, width, indent int) string {
	left := formatWindow(nSamples) + " ago"
	right := "now"
	indent = clampInt(indent, 0, max(0, width-lipgloss.Width(left)-lipgloss.Width(right)-1))
	plotW := width - indent
	pad := plotW - lipgloss.Width(left) - lipgloss.Width(right)
	if pad < 1 {
		pad = 1
	}
	line := strings.Repeat(" ", indent) + left + strings.Repeat(" ", pad) + right
	return dimStyle.Render(padCells(line, width))
}

// chartGutter is the width chartLines reserves for axis labels, plus the one
// column its axis glyph occupies. Kept next to chartLines so the caption and
// the plot cannot drift apart.
func chartGutter(scale float64, scaleFmt func(float64) string, showLabels bool) int {
	if !showLabels {
		return 0
	}
	return max(lipgloss.Width(scaleFmt(scale)), lipgloss.Width("0")) + 1
}

// chartLines renders one series' area chart as `rows` lines of exactly
// `width` cells each. mode selects config.ChartBraille (4x vertical
// resolution per row via braille dot cells, 2 samples per column) or
// config.ChartBlocks (the plain fallback: one row of block glyphs, one
// sample per column, the rest of the rows left blank). showLabels puts the
// scale maximum on the top row and "0" on the baseline row, right-aligned in
// a narrow gutter; without it the gutter is dropped entirely.
func chartLines(vals []float64, scale float64, width, rows int, mode string, showLabels bool, scaleFmt func(float64) string) []string {
	if rows < 1 {
		rows = 1
	}
	topLabel, botLabel := "", ""
	gutter := 0
	if showLabels {
		topLabel, botLabel = scaleFmt(scale), "0"
		gutter = chartGutter(scale, scaleFmt, true) - 1 // the axis glyph is added below
	}
	plotWidth := max(0, width-gutter-1)

	var plot [][]string // plot[row][col], pre-rendered styled runes
	switch mode {
	case config.ChartBlocks:
		plot = blockPlot(vals, scale, plotWidth, rows)
	default:
		plot = braillePlot(vals, scale, plotWidth, rows)
	}

	lines := make([]string, rows)
	for i := 0; i < rows; i++ {
		label := ""
		if i == 0 {
			label = topLabel
		} else if i == rows-1 {
			label = botLabel
		}
		tick := "┤"
		if i == rows-1 {
			tick = "┼"
		}
		g := ""
		if showLabels {
			g = fmt.Sprintf("%*s", gutter, label)
		}
		lines[i] = padCells(g+tick+strings.Join(plot[i], ""), width)
	}
	return lines
}

// braillePlot builds a rows x plotWidth grid of pre-styled braille cells, an
// area chart filled from the baseline (row rows-1) up. Each cell packs two
// samples (left dot-column = the earlier one), so plotWidth cells cover
// 2*plotWidth samples; the newest samples are rightmost, and with fewer
// samples than that the chart grows from the right (older/missing slots
// stay blank) rather than stretching. A history longer than 2*plotWidth
// takes only the newest slice.
func braillePlot(vals []float64, scale float64, plotWidth, rows int) [][]string {
	plot := make([][]string, rows)
	for i := range plot {
		plot[i] = make([]string, plotWidth)
	}
	if plotWidth <= 0 {
		return plot
	}
	totalDots := 4 * rows
	slots := plotWidth * 2
	n := len(vals)
	take := n
	if take > slots {
		take = slots
	}
	recent := vals[n-take:]
	missing := slots - take

	dotLevel := func(v float64) int {
		if scale <= 0 {
			return 0
		}
		l := int(math.Round(v / scale * float64(totalDots)))
		if l == 0 {
			// Every sample that exists sits on the baseline at worst; only a
			// column with no sample yet is left blank. Rounding a real
			// sample away breaks the trace into scattered dots that read as
			// a rendering fault, and it makes "idle" indistinguishable from
			// "no data" — which matters most under the host scale, where an
			// ordinary process is far below one dot's worth.
			l = 1
		}
		return clampInt(l, 0, totalDots)
	}

	for c := 0; c < plotWidth; c++ {
		li, ri := 2*c, 2*c+1
		leftHas, rightHas := li >= missing, ri >= missing
		var leftVal, rightVal float64
		if leftHas {
			leftVal = recent[li-missing]
		}
		if rightHas {
			rightVal = recent[ri-missing]
		}
		leftLevel, rightLevel := 0, 0
		if leftHas {
			leftLevel = dotLevel(leftVal)
		}
		if rightHas {
			rightLevel = dotLevel(rightVal)
		}
		hasData := leftHas || rightHas
		ratio := 0.0
		if hasData && scale > 0 {
			ratio = maxOf([]float64{leftVal, rightVal}) / scale
		}
		style := levelColor(ratio)

		for i := 0; i < rows; i++ {
			rowFromBottom := rows - 1 - i
			kLeft, kRight := 0, 0
			if leftHas {
				kLeft = clampInt(leftLevel-rowFromBottom*4, 0, 4)
			}
			if rightHas {
				kRight = clampInt(rightLevel-rowFromBottom*4, 0, 4)
			}
			mask := dotMask(kLeft, kRight)
			isBaseline := i == rows-1
			switch {
			case mask != 0:
				plot[i][c] = style.Render(string(rune(0x2800 + mask)))
			case isBaseline:
				plot[i][c] = dimStyle.Render("─")
			default:
				plot[i][c] = " "
			}
		}
	}
	return plot
}

// dotMask packs kLeft/kRight (each 0..4 dots filled from the bottom of the
// cell) into a single braille cell's dot bits. Braille dot numbering: left
// column top-to-bottom is 1,2,3,7 (bits 0x01,0x02,0x04,0x40); right column
// is 4,5,6,8 (bits 0x08,0x10,0x20,0x80).
func dotMask(kLeft, kRight int) int {
	mask := 0
	if kLeft >= 1 {
		mask |= 0x40
	}
	if kLeft >= 2 {
		mask |= 0x04
	}
	if kLeft >= 3 {
		mask |= 0x02
	}
	if kLeft >= 4 {
		mask |= 0x01
	}
	if kRight >= 1 {
		mask |= 0x80
	}
	if kRight >= 2 {
		mask |= 0x20
	}
	if kRight >= 3 {
		mask |= 0x10
	}
	if kRight >= 4 {
		mask |= 0x08
	}
	return mask
}

// blockPlot is the config.ChartBlocks fallback: a single row of block
// glyphs (one sample per column, newest at the right), coloured the same
// way as braille mode. Every row above the last is left blank so the
// layout math in chartLines does not need to know which mode is active.
func blockPlot(vals []float64, scale float64, plotWidth, rows int) [][]string {
	plot := make([][]string, rows)
	for i := range plot {
		plot[i] = make([]string, plotWidth)
		for c := range plot[i] {
			plot[i][c] = " "
		}
	}
	if plotWidth <= 0 || rows == 0 {
		return plot
	}
	line := plot[rows-1]
	v := vals
	if len(v) > plotWidth {
		v = v[len(v)-plotWidth:]
	}
	pad := plotWidth - len(v)
	for i := 0; i < pad; i++ {
		line[i] = " "
	}
	for i, val := range v {
		ratio := 0.0
		if scale > 0 {
			ratio = val / scale
		}
		idx := 0
		if scale > 0 {
			idx = clampInt(int(math.Round(ratio*float64(len(blockLevels)-1))), 0, len(blockLevels)-1)
			if idx == 0 {
				idx = 1 // see dotLevel: a sample that exists is never blank
			}
		}
		line[pad+i] = levelColor(ratio).Render(string(blockLevels[idx]))
	}
	return plot
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxOf(vals []float64) float64 {
	var m float64
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

// formatWindow renders the chart's "last Ns"/"last Nm" window length from
// the number of samples in history. Assumes one sample per second, the
// sampler's default sampleInterval — this is a display label, not a scaling
// input, so drift if sampleInterval were ever made user-configurable would
// only blur the label, not the chart's math.
func formatWindow(nSamples int) string {
	d := time.Duration(nSamples) * time.Second
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}
