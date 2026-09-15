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
	matchStyle  = lipgloss.NewStyle().Reverse(true).Foreground(colWarn)
)

func stateStyle(s string) lipgloss.Style {
	switch s {
	case "running":
		return lipgloss.NewStyle().Foreground(colAccent)
	case "failed":
		return lipgloss.NewStyle().Foreground(colFail)
	case "stopping", "starting":
		return lipgloss.NewStyle().Foreground(colWarn)
	default:
		return dimStyle
	}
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
