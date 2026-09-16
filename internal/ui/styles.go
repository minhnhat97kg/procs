package ui

import "github.com/charmbracelet/lipgloss"

var (
	colAccent = lipgloss.Color("2") // green: focused border, running
	colDim    = lipgloss.Color("8")
	colFail   = lipgloss.Color("1")
	colWarn   = lipgloss.Color("3")
	colKey    = lipgloss.Color("6")

	panelStyle  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colDim)
	activeStyle = panelStyle.BorderForeground(colAccent)
	titleStyle  = lipgloss.NewStyle().Bold(true)
	dimStyle    = lipgloss.NewStyle().Foreground(colDim)
	keyStyle    = lipgloss.NewStyle().Foreground(colKey).Bold(true)
	selStyle    = lipgloss.NewStyle().Reverse(true)
	// treeStyle is the ├─/└─ connectors: structure, not content. Dimming
	// them is what lets the process names read as the foreground of the
	// list instead of competing with a wall of box-drawing glyphs.
	treeStyle = dimStyle
	// selRowStyle is the cursor's row. Reverse video alone (selStyle, still
	// used for the tab strip) is easy to lose on a busy list, so the row
	// also goes bold and reversed-accent — which paints the accent as the
	// row's background. Bold and reverse are not colours, so under NO_COLOR
	// or off a TTY (lipgloss drops to its Ascii profile and discards the
	// foreground) the row is still unmistakably the selected one.
	selRowStyle = lipgloss.NewStyle().Reverse(true).Bold(true).Foreground(colAccent)
)

// CPU and memory colour bands. Tuned for the machine this runs on — a dev
// box running JVM services — where painting everything red would make the
// colour mean nothing:
//
//	CPU:  under one full core is unremarkable (a service under load, a
//	      compiler); 1-4 cores is worth a glance; past 4 cores something is
//	      spinning rather than working.
//	RAM:  a JVM service legitimately sits anywhere from 400MB to 2.6GB, so
//	      the warning band has to start at a gigabyte and the red band well
//	      above the top of that range — 3GiB, which on a dev box is where a
//	      single process starts crowding everything else out.
//
// Both are absolute rather than a fraction of the machine: a process pinning
// four cores is interesting whether the box has 8 or 64.
const (
	cpuWarnPercent = 100.0
	cpuHighPercent = 400.0
	memWarnBytes   = uint64(1) << 30
	memHighBytes   = uint64(3) << 30
)

// cpuStyle and memStyle colour a metrics column by magnitude. The low band
// is deliberately unstyled rather than green: most rows live there, and a
// list where every number is coloured highlights nothing.
func cpuStyle(pct float64) lipgloss.Style {
	switch {
	case pct >= cpuHighPercent:
		return lipgloss.NewStyle().Foreground(colFail)
	case pct >= cpuWarnPercent:
		return lipgloss.NewStyle().Foreground(colWarn)
	}
	return lipgloss.NewStyle()
}

func memStyle(rss uint64) lipgloss.Style {
	switch {
	case rss >= memHighBytes:
		return lipgloss.NewStyle().Foreground(colFail)
	case rss >= memWarnBytes:
		return lipgloss.NewStyle().Foreground(colWarn)
	}
	return lipgloss.NewStyle()
}

func stateStyle(s string) lipgloss.Style {
	switch s {
	case "running":
		return lipgloss.NewStyle().Foreground(colAccent)
	case "failed":
		return lipgloss.NewStyle().Foreground(colFail)
	case "stopping", "starting", "waiting":
		// "waiting" is not a proc.State: it is the UI's own name for a
		// Pending process parked on a dependency, and for one counting down
		// to a restart — both "something will happen, keep looking".
		return lipgloss.NewStyle().Foreground(colWarn)
	default:
		return dimStyle
	}
}

// exitStyle colours an exit code by what it means: a clean 0 is unremarkable
// and stays dim, anything else is a failure and reads red. Kept separate
// from stateStyle because a process can be Stopped (a dim state) with a
// non-zero code, and that combination is exactly the one worth noticing.
func exitStyle(code int) lipgloss.Style {
	if code == 0 {
		return dimStyle
	}
	return lipgloss.NewStyle().Foreground(colFail)
}

func stateIcon(s string) string {
	switch s {
	case "running":
		return "●"
	case "failed":
		return "✘"
	case "stopping", "starting":
		return "◌"
	default:
		return "○"
	}
}
