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
)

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
