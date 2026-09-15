package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// minTwoColWidth is the narrowest total width that can fit the two-column
// layout: listWidth pins the left column at a 28-column floor regardless of
// m.w, so below this threshold m.w-lw leaves the log pane 0 or negative
// columns and the side-by-side layout tears (frame()'s clamps stop it from
// panicking, but not from rendering a border narrower than its content).
// 60 = 28 (list floor) + a usable log pane.
const minTwoColWidth = 60

func (m model) View() string {
	if m.w == 0 || m.h == 0 {
		return ""
	}
	if m.showHelp {
		return m.helpView()
	}
	if m.confirmQuit {
		return overlay(m.w, m.h, " Quit and stop all processes? (y/N) ")
	}
	footer := m.footer()
	bodyH := m.h - 1 // footer line

	var body string
	switch {
	case m.maximize && m.focus == panelLogs:
		body = m.mainPanel(m.w, bodyH)
	case m.maximize:
		body = m.listPanel(m.w, bodyH)
	case m.w < minTwoColWidth:
		// Too narrow for the two-column layout (see minTwoColWidth): show
		// only the focused panel full-width, same as maximize.
		if m.focus == panelLogs {
			body = m.mainPanel(m.w, bodyH)
		} else {
			body = m.listPanel(m.w, bodyH)
		}
	default:
		lw := listWidth(m.w)
		statusH := 4 // 2 lines + border
		left := lipgloss.JoinVertical(lipgloss.Left,
			m.statusPanel(lw, statusH),
			m.listPanel(lw, bodyH-statusH),
		)
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, m.mainPanel(m.w-lw, bodyH))
	}
	return lipgloss.JoinVertical(lipgloss.Left, body, footer)
}

// mainPanel renders whichever view the main panel currently holds (see
// paneView): Logs, or Info. Both share the exact w×h the two-column/maximize/
// narrow branches above compute, so layout() (which only sizes the Logs
// viewport) does not need to know about Info at all.
func (m model) mainPanel(w, h int) string {
	if m.mainView == viewInfo {
		return m.infoPanel(w, h)
	}
	return m.logsPanel(w, h)
}

// frame draws a bordered panel of exactly w×h with the title in the top border.
// Lines are truncated (never wrapped) to the inner width.
func frame(title, content string, w, h int, active bool) string {
	color := colDim
	if active {
		color = colAccent
	}
	bs := lipgloss.NewStyle().Foreground(color)
	innerW, innerH := max(1, w-2), max(1, h-2)

	t := " " + title + " "
	if lipgloss.Width(t) > innerW-1 {
		t = lipgloss.NewStyle().MaxWidth(innerW - 1).Render(t)
	}
	top := bs.Render("╭─") + titleStyle.Foreground(color).Render(t) +
		bs.Render(strings.Repeat("─", max(0, innerW-1-lipgloss.Width(t)))+"╮")

	lines := strings.Split(content, "\n")
	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	for len(lines) < innerH {
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = lipgloss.NewStyle().MaxWidth(innerW).Render(l)
	}
	body := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderTop(false).BorderForeground(color).
		Width(innerW).Height(innerH).
		Render(strings.Join(lines, "\n"))
	out := top + "\n" + body

	// Hard safety net: at w<=2 the border corners alone ("╭─"/"╮") already
	// exceed w, and lipgloss's own MaxWidth(0) is a no-op (0 means
	// "unconstrained"), so the arithmetic above cannot guarantee every line
	// fits when w is smaller than the border needs. Clamp each rendered line
	// to w directly; a no-op for every normal (w>=~4) size.
	if w > 0 {
		rows := strings.Split(out, "\n")
		for i, r := range rows {
			if lipgloss.Width(r) > w {
				rows[i] = lipgloss.NewStyle().MaxWidth(w).Render(r)
			}
		}
		out = strings.Join(rows, "\n")
	}
	return out
}

func (m model) statusPanel(w, h int) string {
	var running, failed int
	for _, p := range m.procs {
		switch p.State {
		case proc.Running:
			running++
		case proc.Failed:
			failed++
		}
	}
	c := fmt.Sprintf("%s · %d procs\n%s · %s",
		m.configPath, len(m.procs),
		stateStyle("running").Render(fmt.Sprintf("%d running", running)),
		stateStyle("failed").Render(fmt.Sprintf("%d failed", failed)))
	return frame("Status", c, w, h, false)
}

func (m model) listPanel(w, h int) string {
	showFilter := m.filtering || m.filter.Value() != ""
	// Reserve the blank line + filter row (mirrors frame()'s own innerH so
	// the process rows we emit plus the filter row never exceed it — otherwise
	// frame()'s lines[:innerH] truncation drops the filter row, which
	// showFilter added to be seen, rather than a process row).
	maxRows := max(1, h-2)
	if showFilter {
		maxRows -= 2
	}
	var b strings.Builder
	for i, idx := range m.visible {
		if i >= maxRows {
			break
		}
		p := m.procs[idx]
		s := p.State.String()
		prefix := m.prefixes[i]
		extra := ""
		if p.Restarts > 0 {
			extra = fmt.Sprintf(" ↻%d", p.Restarts)
		}
		if len(p.DependsOn) > 1 {
			extra += fmt.Sprintf(" +%d deps", len(p.DependsOn)-1)
		}
		line := prefix + fmt.Sprintf("%s %-14s %s%s", stateStyle(s).Render(stateIcon(s)), p.Name, stateStyle(s).Render(s), dimStyle.Render(extra))
		if i == m.cursor && m.focus == panelList {
			line = selStyle.Render(prefix + fmt.Sprintf("%s %-14s %s%s", stateIcon(s), p.Name, s, extra))
		}
		b.WriteString(line + "\n")
	}
	if showFilter {
		b.WriteString("\n" + m.filter.View())
	}
	title := "Processes"
	if m.filter.Value() != "" {
		title += " /" + m.filter.Value()
	}
	return frame(title, strings.TrimRight(b.String(), "\n"), w, h, m.focus == panelList)
}

func (m model) logsPanel(w, h int) string {
	title := "Logs"
	if sel, ok := m.selected(); ok {
		title = "Logs: " + sel.Name
	}
	// Plain suffix first: dimStyle.Render below emits its own reset code,
	// which would otherwise cancel frame()'s outer titleStyle for anything
	// appended after it inside the same title string.
	if len(m.matches) > 0 {
		title += fmt.Sprintf(" [%d/%d]", m.matchIdx+1, len(m.matches))
	}
	if !m.follow {
		title += dimStyle.Render(" (paused)")
	}
	content := m.logs.View()
	if m.searching {
		content = strings.TrimRight(content, "\n") + "\n" + m.search.View()
	}
	return frame(title, content, w, h, m.focus == panelLogs)
}

func (m model) footer() string {
	k := func(key, desc string) string { return keyStyle.Render(key) + " " + desc }
	var parts []string
	switch {
	case m.focus == panelList:
		parts = []string{k("⏎", "logs"), k("s", "start"), k("d", "stop"), k("r", "restart"), k("/", "filter")}
	case m.mainView == viewInfo:
		parts = []string{k("esc", "back"), k("i", "logs")}
	default:
		parts = []string{k("esc", "back"), k("i", "info"), k("f", "follow"), k("/", "search"), k("n/N", "next/prev")}
	}
	parts = append([]string{k("?", "help")}, parts...)
	parts = append(parts, k("+", "max"), k("q", "quit"))
	// MaxWidth truncates; lipgloss's Width alone would WRAP to multiple
	// lines instead, which breaks View()'s bodyH := m.h - 1 assumption that
	// the footer is exactly one line.
	return lipgloss.NewStyle().MaxWidth(m.w).Render(" " + strings.Join(parts, "  "))
}

func (m model) helpView() string {
	rows := []string{
		"j/k ↑/↓      move          Enter/Tab   focus logs",
		"Esc          back to list  +           maximize panel",
		"s / d / r    start/stop/restart selected",
		"i            (main panel) switch Logs/Info view",
		"f            toggle follow / (list) filter  / (logs) search",
		"n / N        next/prev match",
		"q / Ctrl+C   quit (asks if something is running)",
		"",
		dimStyle.Render("press any key to close"),
	}
	return overlay(m.w, m.h, strings.Join(rows, "\n"))
}

// overlay centers a bordered box on a w×h screen.
func overlay(w, h int, content string) string {
	box := activeStyle.Padding(0, 1).Render(content)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}
