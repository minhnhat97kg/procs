package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/nhathuynh/procs/internal/proc"
)

// blockLevels are the eight vertical block glyphs a sparkline cell can be,
// lowest to highest. Not braille: better resolution isn't worth the font
// coverage risk, and the rest of the UI stays inside safe box-drawing/block
// characters.
var blockLevels = []rune("▁▂▃▄▅▆▇█")

// metricsShortPane is the innerH floor below which metricsPanel shows only
// the two header lines and skips the plots — there isn't room to draw
// anything useful under it.
const metricsShortPane = 6

// metricsPanel renders the Metrics view: a CPU and an RSS sparkline over the
// selected process's sampled history, each with a cur/avg/peak header. The
// backend call for History happens in refresh (model.go), only while this
// view is visible — Backend.History is one more call per refresh, not one
// worth paying every tick for a view nobody may be looking at.
// metricsContentFor returns the Metrics view's body; mainPanel frames it and
// owns the title and tab strip. innerW/innerH are the space left after the
// frame border and the tab strip line.
func (m model) metricsContentFor(innerW, innerH int) string {
	sel, ok := m.selected()
	if !ok {
		return ""
	}
	content := metricsContent(sel, m.history, max(1, innerW), max(1, innerH))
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

// metricsContent builds the Metrics view's body: two header lines plus
// (space permitting) a sparkline under each.
func metricsContent(sel proc.Snapshot, hist []proc.Sample, innerW, innerH int) string {
	cpuVals, rssVals := make([]float64, len(hist)), make([]float64, len(hist))
	for i, s := range hist {
		cpuVals[i] = s.CPU
		rssVals[i] = float64(s.RSS)
	}
	cpuCur, cpuAvg, cpuPeak := sel.CPU, mean(cpuVals), maxOf(cpuVals)
	rssCur, rssAvg, rssPeak := float64(sel.RSS), mean(rssVals), maxOf(rssVals)

	cpuHeader := fmt.Sprintf("CPU  cur %s  avg %s  peak %s  last %s",
		formatCPUCompact(cpuCur), formatCPUCompact(cpuAvg), formatCPUCompact(cpuPeak), formatWindow(len(hist)))
	rssHeader := fmt.Sprintf("RSS  cur %s  avg %s  peak %s",
		formatMBCompact(uint64(rssCur)), formatMBCompact(uint64(rssAvg)), formatMBCompact(uint64(rssPeak)))

	if innerH < metricsShortPane {
		return cpuHeader + "\n" + rssHeader
	}

	// CPU's scale is max(100, peak): a multi-core process legitimately
	// exceeds 100% and must not be clipped. RSS has no such floor; a flat-
	// zero series (peak 0) draws an empty axis via sparkline's own
	// scale<=0 guard, not a division by zero.
	cpuScale := cpuPeak
	if cpuScale < 100 {
		cpuScale = 100
	}
	cpuPlot := sparkline(cpuVals, innerW, cpuScale)
	rssPlot := sparkline(rssVals, innerW, rssPeak)

	return strings.Join([]string{cpuHeader, cpuPlot, "", rssHeader, rssPlot}, "\n")
}

// sparkline draws one row of block characters, one cell per sample, newest
// at the right, scaled to [0, scale]. Fewer samples than width: what exists
// is drawn left-padded with blanks, so the chart grows rightward as data
// arrives. scale<=0 (a flat-zero series) draws blanks instead of dividing by
// zero.
func sparkline(vals []float64, width int, scale float64) string {
	if width <= 0 {
		return ""
	}
	if len(vals) > width {
		vals = vals[len(vals)-width:]
	}
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", width-len(vals)))
	for _, v := range vals {
		if scale <= 0 {
			b.WriteRune(' ')
			continue
		}
		idx := int(v / scale * float64(len(blockLevels)-1))
		if idx < 0 {
			idx = 0
		}
		if idx > len(blockLevels)-1 {
			idx = len(blockLevels) - 1
		}
		b.WriteRune(blockLevels[idx])
	}
	return b.String()
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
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

// formatWindow renders the CPU chart's "last Ns"/"last Nm" window length
// from the number of samples in history. Assumes one sample per second, the
// sampler's default sampleInterval — this is a display label, not a
// scaling input, so drift if sampleInterval were ever made user-configurable
// would only blur the label, not the chart's math.
func formatWindow(nSamples int) string {
	d := time.Duration(nSamples) * time.Second
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}
