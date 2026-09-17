package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// One aggregate CPU number says a process is using about four cores' worth;
// it does not say which cores, or how evenly. proc.Backend.CoreCPU
// decomposes it, and this renders that decomposition in the Metrics view,
// under the CPU header and above the CPU chart.
//
// Two forms, because the pane this runs in is often 9 rows tall:
//
//	full     a bar per busy core, one "N of M cores" line above them and one
//	         collapse line below ("(17 other cores: 0%)") instead of 17 empty
//	         bars. Needs coreBlockMinHeight rows of pane.
//	side     the same bars in a column down the right-hand side, with the
//	         charts narrowed to make room. Costs no rows, so it is preferred
//	         whenever the pane is wide enough — which is the common case: a
//	         terminal split horizontally is short and wide, and a 210x9 pane
//	         has no rows to spare but 26 columns it will never miss.
//	inline   one compact "3:96% 7:88% …" segment tucked into the horizontal
//	         gap the CPU header already has between its label and its gauge.
//	         Costs no rows either, and fits where even a column will not.
//
// Below all three — a short AND narrow pane — nothing is drawn, and the
// Metrics layout is byte-identical to what it was before this existed.

// coreBlockMinHeight is the pane height (in content rows) below which the
// per-core bars are not drawn at all. The block is capped at innerH-6 rows
// (what is left once the two headers and two minimum-height charts have
// theirs) and three rows is the least that says anything — a total line, one
// bar and the collapse line — so 9 is the first height that can hold it.
const coreBlockMinHeight = 9

// coreColWidth is the side column's width in cells: exactly one rendered
// bar line, " core NN ▕············▏ 100%". coreSideMinWidth is the pane
// width below which taking that column would squeeze the charts more than
// the bars are worth.
const (
	coreColWidth     = 26
	coreSideMinWidth = 100
)

// coreBarWidth is the width, in cells, of one core's gauge including its
// ▕▏ brackets. Narrower than the header's meterWidth: these are per-core, so
// there are several of them and they read as a group.
const coreBarWidth = 12

// coreBlock renders the full form: "N of M cores", a bar per busy core
// (busiest first — CoreCPU already sorts), and one collapse line for the
// cores at zero. maxRows bounds the whole block; cores past it are folded
// into the collapse line rather than pushing the charts off-screen. Returns
// nil when there is not enough room, which is the caller's signal to fall
// back to the inline form.
func coreBlock(cores []proc.CoreLoad, totalCores, width, maxRows int) []string {
	if len(cores) == 0 || maxRows < 3 || width < 24 {
		return nil
	}
	shown := min(len(cores), maxRows-2)
	// Right-align the core number against the widest one actually drawn, so
	// the bars line up into a column.
	numW := 1
	for _, c := range cores[:shown] {
		numW = max(numW, len(fmt.Sprint(c.Core)))
	}
	lines := make([]string, 0, shown+2)
	lines = append(lines, dimStyle.Render(padCells(coreTotalLabel(cores, totalCores), width)))
	for _, c := range cores[:shown] {
		// meter's ratio is value/scale, and one core's ceiling is 100% — so
		// the same green/yellow/red bands (levelColor) that colour the
		// header gauge and the charts colour these, with no second scale.
		line := fmt.Sprintf(" core %*d %s %3.0f%%", numW, c.Core, meter(c.Pct, 100, coreBarWidth), c.Pct)
		lines = append(lines, padCells(line, width))
	}
	lines = append(lines, dimStyle.Render(padCells(" "+coreRestLabel(len(cores), shown, totalCores), width)))
	return lines
}

// coreTotalLabel is the "4.2 of 22 cores" summary: how many cores' worth of
// CPU, out of how many the machine has.
func coreTotalLabel(cores []proc.CoreLoad, totalCores int) string {
	var sum float64
	for _, c := range cores {
		sum += c.Pct
	}
	return fmt.Sprintf("%.1f of %d cores", sum/100, totalCores)
}

// coreRestLabel is the collapse line: 17 cores at zero are one line, not 17
// empty bars. When maxRows also cut some *busy* cores off, it says so rather
// than pretending they were idle.
func coreRestLabel(nonZero, shown, totalCores int) string {
	idle := max(0, totalCores-nonZero)
	if cut := nonZero - shown; cut > 0 {
		return fmt.Sprintf("(+%d more, %d at 0%%)", cut, idle)
	}
	return fmt.Sprintf("(%d other cores: 0%%)", idle)
}

// coreInline is the compact form: "3:96% 7:88% 12:94% +17 idle", emitting
// only as many cores as fit in budget cells. Returns "" when even one core
// will not fit, so a narrow pane silently keeps its old header.
func coreInline(cores []proc.CoreLoad, totalCores, budget int) string {
	if len(cores) == 0 || budget < 8 {
		return ""
	}
	var b strings.Builder
	shown := 0
	for _, c := range cores {
		seg := fmt.Sprintf("%d:%.0f%%", c.Core, c.Pct)
		if shown > 0 {
			seg = " " + seg
		}
		if b.Len()+len(seg) > budget {
			break
		}
		b.WriteString(seg)
		shown++
	}
	if shown == 0 {
		return ""
	}
	if rest := totalCores - shown; rest > 0 {
		// "+N" covers both the idle cores and any busy ones that did not
		// fit; at this width the exact split is not worth the cells.
		if tail := fmt.Sprintf(" +%d", rest); b.Len()+len(tail) <= budget {
			b.WriteString(tail)
		}
	}
	return dimStyle.Render(b.String())
}

// hostCores is the machine's core count, the denominator of "4.2 of 22
// cores" and the source of the collapse line's count. Derived from
// hostCPUPercent so there is one definition of "the whole machine" (see
// hostscale.go), not two that can drift.
func hostCores() int {
	return max(1, int(math.Round(hostCPUPercent()/100)))
}

// coreInlineBudget is how many cells the CPU header can lend the inline form
// without moving anything: the gap it already leaves between "CPU" and the
// right-hand "cur …" group, minus the separators.
func coreInlineBudget(headerRight string, innerW int) int {
	return innerW - lipgloss.Width("CPU") - lipgloss.Width(headerRight) - 4
}

// coreSideColumn renders the bars for the right-hand column: the same block,
// sized to the column rather than the pane. rows is the full pane height,
// since the column costs no rows to anything else.
func coreSideColumn(cores []proc.CoreLoad, totalCores, rows int) []string {
	return coreBlock(cores, totalCores, coreColWidth, min(rows, len(cores)+2))
}

// joinSideColumn pastes col down the right of body, one line each, padding
// whichever runs out first. body's lines are already exactly bodyW cells.
func joinSideColumn(body []string, col []string, bodyW int) []string {
	out := make([]string, len(body))
	for i, l := range body {
		right := ""
		if i < len(col) {
			right = col[i]
		}
		out[i] = padCells(l, bodyW) + " " + padCells(right, coreColWidth)
	}
	return out
}
