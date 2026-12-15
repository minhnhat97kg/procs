package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// One aggregate CPU number says a process is using about four cores' worth;
// it does not say which cores, or how evenly. proc.Backend.CoreCPU
// decomposes it, and this renders that decomposition in the Metrics view.
//
// Every core is drawn, including the idle ones, because an empty bar is the
// answer to "is this JVM spread across the box or pinned to three cores?" —
// collapsing the zeros into "(17 other cores: 0%)" threw away exactly the
// comparison the panel exists to make, and made the block's height jump
// around as cores went quiet.
//
// Two forms:
//
//	grid     every core, ordered by core number, column-major down the
//	         right-hand side with the charts narrowed to make room. Costs no
//	         rows, which is what matters: a terminal split horizontally is
//	         short and wide, and a 210x9 pane has no rows to spare but plenty
//	         of columns it will never miss.
//	inline   one compact "3:96% 7:88% …" segment tucked into the gap the CPU
//	         header already leaves between its label and its gauge, for panes
//	         too narrow for even one grid column.
//
// Below both, nothing is drawn and the Metrics layout is byte-identical to
// what it was before this existed.

const (
	// coreCellBar is the bar's inner width; one grid cell is
	// "<num> ▕████░░░░▏  96%" — numW + a space + the bar and its two
	// brackets + a space + "100%".
	coreCellBar = 8
	// coreGridMinBody is the width the charts must keep for the grid to be
	// worth taking columns at all.
	coreGridMinBody = 62
)

// hostCores is the machine's core count, the denominator of "3.9 of 22
// cores" and the number of cells the grid draws. Derived from
// hostCPUPercent so there is one definition of "the whole machine" (see
// hostscale.go), not two that can drift.
func hostCores() int {
	return max(1, int(math.Round(hostCPUPercent()/100)))
}

// allCores expands CoreCPU's busy-cores-only result to every core on the
// box, ordered by core number. CoreCPU reports a core only if some thread
// accrued jiffies on it, so the zeros have to be filled in here rather than
// shipped over the daemon socket for nothing.
func allCores(cores []proc.CoreLoad, totalCores int) []proc.CoreLoad {
	out := make([]proc.CoreLoad, totalCores)
	for i := range out {
		out[i] = proc.CoreLoad{Core: i}
	}
	for _, c := range cores {
		if c.Core >= 0 && c.Core < totalCores {
			out[c.Core].Pct = c.Pct
		}
	}
	return out
}

// coreCell renders one core: number, bar, percent. meter's ratio is
// value/scale and one core's ceiling is 100%, so the same levelColor bands
// that colour the header gauge and the charts colour these — no second
// scale. numW keeps the numbers in a column.
func coreCell(c proc.CoreLoad, numW int) string {
	return fmt.Sprintf("%*d %s %3.0f%%", numW, c.Core, meter(c.Pct, 100, coreCellBar+2), c.Pct)
}

// coreGrid lays every core out column-major over rows lines — core 0 at the
// top of the first column, reading down then across, the way a CPU meter is
// read. Returns the lines (each exactly the grid's width) and that width, or
// nil when it will not fit in maxWidth without squeezing the charts below
// coreGridMinBody.
func coreGrid(cores []proc.CoreLoad, totalCores, rows, maxWidth int) ([]string, int) {
	if rows < 1 || totalCores < 1 {
		return nil, 0
	}
	all := allCores(cores, totalCores)
	numW := len(fmt.Sprint(totalCores - 1))
	cellW := numW + coreCellBar + 8

	cols := (totalCores + rows - 1) / rows
	// Drop columns until the grid fits; fewer columns means cores past the
	// last visible cell are not drawn at all, so prefer narrowing over
	// hiding and only give up entirely when even one column will not fit.
	for cols > 0 && cols*cellW+(cols-1) > maxWidth {
		cols--
	}
	// All or nothing: a grid that fits four of twenty-two cores is worse
	// than the inline form, because the cores it drops are invisible rather
	// than merely small. The caller falls back when this returns nil.
	if cols < 1 || cols*rows < totalCores {
		return nil, 0
	}
	width := cols*cellW + (cols - 1)

	lines := make([]string, rows)
	for r := 0; r < rows; r++ {
		var b strings.Builder
		for c := 0; c < cols; c++ {
			i := c*rows + r
			if c > 0 {
				b.WriteString(" ")
			}
			if i < len(all) {
				b.WriteString(padCells(coreCell(all[i], numW), cellW))
			} else {
				b.WriteString(strings.Repeat(" ", cellW))
			}
		}
		lines[r] = padCells(b.String(), width)
	}
	return lines, width
}

// coreSummary is the "3.9 of 22 cores" line: how many cores' worth of CPU,
// out of how many the machine has. It lives in the CPU header's spare gap
// rather than on a line of its own, so it costs no rows either.
func coreSummary(cores []proc.CoreLoad, totalCores int) string {
	var sum float64
	for _, c := range cores {
		sum += c.Pct
	}
	return fmt.Sprintf("%.1f of %d cores", sum/100, totalCores)
}

// coreInline is the fallback for a pane too narrow for a grid column:
// "3:96% 7:88% 12:94% +17", emitting only as many cores as fit in budget
// cells. Busy cores first, since at this width there is no room to show all
// of them and the idle ones are the ones worth dropping. Returns "" when
// even one core will not fit, so a narrow pane silently keeps its old header.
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

// coreInlineBudget is how many cells the CPU header can lend without moving
// anything: the gap it already leaves between "CPU" and the right-hand
// "cur …" group, minus the separators.
func coreInlineBudget(headerRight string, innerW int) int {
	return innerW - lipgloss.Width("CPU") - lipgloss.Width(headerRight) - 4
}

// joinSideColumn pastes col down the right of body, one line each, padding
// whichever runs out first. body's lines are already exactly bodyW cells.
func joinSideColumn(body, col []string, bodyW, colW int) []string {
	out := make([]string, len(body))
	for i, l := range body {
		right := ""
		if i < len(col) {
			right = col[i]
		}
		out[i] = padCells(l, bodyW) + " " + padCells(right, colW)
	}
	return out
}
