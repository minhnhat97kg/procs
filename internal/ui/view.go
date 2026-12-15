package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// ansiSGR matches the SGR escape sequences lipgloss styles emit (color,
// bold, reverse, reset — everything used in this package). stripANSI lets
// the selected row be built from the exact same styled string as every
// other row (see listPanel): strip its color, then apply the highlight —
// one row-building path instead of two format strings that can drift.
var ansiSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiSGR.ReplaceAllString(s, "") }

// minTwoColWidth is the narrowest total width that can fit the two-column
// layout: listWidth pins the left column at a 28-column floor regardless of
// m.w, so below this threshold m.w-lw leaves the log pane 0 or negative
// columns and the side-by-side layout tears (frame()'s clamps stop it from
// panicking, but not from rendering a border narrower than its content).
// 60 = 28 (list floor) + a usable log pane.
const minTwoColWidth = 60

// minFrameH is the least a frame() can render: two border rows plus one
// content row. Below that it clamps rather than shrinking, which is why
// every height budget has to be checked against it before being handed out.
const minFrameH = 3

// statusPanelH is the Status panel's height: two content lines plus its
// border. It is the first thing dropped when the pane cannot hold both it
// and a list — a Status panel over a clipped list says less than a list.
const statusPanelH = 4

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
		left := m.listPanel(lw, bodyH)
		if statusFits(bodyH) {
			left = lipgloss.JoinVertical(lipgloss.Left,
				m.statusPanel(lw, statusPanelH),
				m.listPanel(lw, bodyH-statusPanelH),
			)
		}
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, m.mainPanel(m.w-lw, bodyH))
	}
	// Clamp, unconditionally and in one place. Every branch above delegates
	// its height to frame(), which refuses to render shorter than minFrameH
	// — so at m.h below 8 the panels together were 8 rows tall whatever was
	// asked of them, and bubbletea wrote five rows more than the terminal
	// had. A pane that small can only show a fragment; writing past its
	// bottom edge corrupts the screen around it.
	return clampHeight(lipgloss.JoinVertical(lipgloss.Left, body, footer), m.h)
}

// statusFits reports whether a body of bodyH rows can hold the Status panel
// and still leave the list a renderable frame.
func statusFits(bodyH int) bool { return bodyH-statusPanelH >= minFrameH }

// clampHeight truncates s to at most n lines.
func clampHeight(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:max(0, n)], "\n")
}

// mainPanel renders whichever view the main panel currently holds (see
// paneView): Logs, Info, or Metrics. All three share the exact w×h the
// two-column/maximize/narrow branches above compute, so layout() (which only
// sizes the Logs viewport) does not need to know about Info or Metrics at all.
// mainPanel frames the right-hand pane. The frame title carries the process
// name and the first content line is a tab strip: without it the Info and
// Metrics views are invisible — nothing on screen says they exist, and a user
// has to read the footer to discover the key.
func (m model) mainPanel(w, h int) string {
	title := "—"
	if sel, ok := m.selected(); ok {
		title = sel.Name
	}
	suffix, content := "", ""
	switch m.mainView {
	case viewInfo:
		content = m.infoContentFor(w - 2)
	case viewMetrics:
		content = m.metricsContentFor(w-2, h-3)
	default:
		suffix, content = m.logsTitleSuffix(), m.logsContentFor()
	}
	return frame(title+suffix, m.tabStrip(w-2)+"\n"+content, w, h, m.focus == panelLogs)
}

// tabStrip renders the three view names, the active one highlighted. It shrinks
// to three-letter labels before it would overflow a narrow pane.
func (m model) tabStrip(innerW int) string {
	long := []string{"Logs", "Info", "Metrics"}
	short := []string{"Log", "Inf", "Met"}
	names := long
	if innerW < 34 {
		names = short
	}
	var b strings.Builder
	for i, n := range names {
		if paneView(i) == m.mainView {
			b.WriteString(selStyle.Render("▏" + n + "▕"))
		} else {
			b.WriteString(dimStyle.Render(" " + n + " "))
		}
		b.WriteString(" ")
	}
	return padCells(strings.TrimRight(b.String(), " "), innerW)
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

// statusPanel is exactly two content lines (View reserves statusH=4 — two
// lines plus the border), so the counts all share the second one and a new
// count must fit there rather than add a row.
func (m model) statusPanel(w, h int) string {
	var running, failed, waiting int
	for _, p := range m.procs {
		switch {
		// "waiting" is checked first and by WaitingOn, not by State: it is
		// the UI's name for "parked on a dependency", which a Pending
		// process that simply hasn't been started yet is not.
		case p.WaitingOn != "":
			waiting++
		case p.State == proc.Running:
			running++
		case p.State == proc.Failed:
			failed++
		}
	}
	counts := func(long bool) string {
		labels := [3]string{"run", "fail", "wait"}
		if long {
			labels = [3]string{"running", "failed", "waiting"}
		}
		parts := []string{
			stateStyle("running").Render(fmt.Sprintf("%d %s", running, labels[0])),
			stateStyle("failed").Render(fmt.Sprintf("%d %s", failed, labels[1])),
			stateStyle("waiting").Render(fmt.Sprintf("%d %s", waiting, labels[2])),
		}
		return strings.Join(parts, dimStyle.Render(" · "))
	}
	// Prefer the spelled-out labels; fall back to the short ones rather than
	// letting frame() truncate the waiting count off the end of the line.
	line := counts(true)
	if lipgloss.Width(line) > max(1, w-2) {
		line = counts(false)
	}
	return frame("Status", fmt.Sprintf("%s · %d procs\n%s", m.configPath, len(m.procs), line), w, h, false)
}

// metricsFixedWidth is every column the metrics row spends besides the name:
// icon(1) + " "(1) + " "(1) + state(4) + " "(1) + age(5) + " "(1) + cpu(5) +
// " "(1) + mem(6).
const metricsFixedWidth = 26

// ageWidth is the AGE column: how long the process has been in its current
// state. Five cells is the widest formatAge can produce before it clamps.
const ageWidth = 5

// tailWidth is the cpu+" "+mem tail of the row, which the non-running
// variants (exit code, restart countdown) reuse wholesale.
const tailWidth = 12

// minNameWidth is the flexible name column's floor: below this, truncation
// makes it unreadable, and a "no room" table degrades by dropping metrics
// entirely (see showMetrics) rather than shrinking the name further.
const minNameWidth = 6

// metricsSlack is the extra room (beyond the deepest row's fixed budget)
// required before the whole table turns metrics on — see showMetrics.
const metricsSlack = metricsFixedWidth + minNameWidth

// stateAbbrev is the 4-column form shown once metrics are on; "running"
// abbreviates to "run" (3 chars, %-4s pads it) rather than "runn" so it
// reads at a glance.
var stateAbbrev = map[string]string{
	"pending":  "pend",
	"starting": "strt",
	"running":  "run",
	"stopping": "stpg",
	"stopped":  "stop",
	"failed":   "fail",
}

// formatCPUCompact is the list view's fixed 5-column CPU field, clamped
// rather than widened for a pathological >=100% reading.
// formatCPUCompact renders CPU in exactly five cells. Above 100% — a process
// group spanning several cores, which is a real and useful reading — it drops
// the decimal rather than clamping, so "250%" stays true and still fits.
// The threshold is 99.95 because %4.1f rounds anything above it up to "100.0",
// which is six cells and would shove the memory column off the row.
func formatCPUCompact(cpu float64) string {
	if cpu < 0 {
		cpu = 0
	}
	if cpu >= 99.95 {
		if cpu > 9999 {
			cpu = 9999
		}
		return fmt.Sprintf("%4.0f%%", cpu)
	}
	return fmt.Sprintf("%4.1f%%", cpu)
}

// formatMBCompact is the list view's fixed 6-column memory field, sharing
// mbValue (info.go) with formatMB so the two never drift on the GB cutoff.
func formatMBCompact(rss uint64) string {
	v, u := mbValue(rss)
	return fmt.Sprintf("%5.1f%s", v, u)
}

// formatAge renders how long a process has been in its current state
// (Snapshot.Since, which proc rewrites on every state change) in at most
// ageWidth cells: seconds, then minutes, hours, days. A zero Since means the
// process has never changed state at all, which renders blank rather than
// "56 years".
func formatAge(since, now time.Time) string {
	if since.IsZero() {
		return ""
	}
	d := now.Sub(since)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// formatBackoff is the time left on an armed automatic restart (see
// proc.Snapshot.RestartAt), or "" when none is pending. Rounded up, so a
// 3.0s window counts 3s, 2s, 1s rather than starting at 2s.
func formatBackoff(p proc.Snapshot, now time.Time) string {
	if p.RestartAt.IsZero() {
		return ""
	}
	d := p.RestartAt.Sub(now)
	if d <= 0 {
		return ""
	}
	return fmt.Sprintf("%ds", int((d+time.Second-1)/time.Second))
}

// exited reports whether p has an exit code worth showing: only the two
// terminal states carry a real one (mirrors formatExit in info.go).
func exited(p proc.Snapshot) bool {
	return p.State == proc.Stopped || p.State == proc.Failed
}

// maxPrefixWidth is the widest tree-connector prefix among rows, i.e. how
// deep the tree currently visible actually goes.
func maxPrefixWidth(prefixes []string) int {
	widest := 0
	for _, p := range prefixes {
		if w := lipgloss.Width(p); w > widest {
			widest = w
		}
	}
	return widest
}

// showMetrics decides, once per render, whether the whole table shows the
// CPU/memory columns — on for every row or none: a ragged column (some rows
// with metrics, some without, because only they had room) is worse than no
// column at all. Based on the deepest visible row, since every row's fixed
// budget is measured from the pane edge inward regardless of its own depth.
func showMetrics(innerW int, prefixes []string) bool {
	return innerW >= maxPrefixWidth(prefixes)+metricsSlack
}

// rowText renders one process row, prefix included, fully styled (state
// colour on the icon and state text, as today). It is the single place a
// row's layout is built — listPanel derives the selected row's highlight
// from this same string (see stripANSI) instead of building it a second
// time, so the two can never drift apart in width or field order.
// padCells pads or truncates s to exactly n terminal cells. A %-*.*s verb
// counts runes, not display width, so a double-width rune (CJK) would render
// two cells and push every column after it out of alignment.
func padCells(s string, n int) string {
	if lipgloss.Width(s) > n {
		r := []rune(s)
		for len(r) > 0 && lipgloss.Width(string(r)) > n {
			r = r[:len(r)-1]
		}
		s = string(r)
	}
	if pad := n - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// rowIcon is stateIcon, except a Running process that has a probe and isn't
// ready yet renders the half-filled ◐ instead of ● — ready and probe-less
// both stay ●, since a probe-less process is trivially ready (Ready is
// always true then; see proc.Snapshot).
func rowIcon(p proc.Snapshot, full string) string {
	if p.State == proc.Running && p.HasProbe && !p.Ready {
		return "◐"
	}
	return stateIcon(full)
}

func rowText(p proc.Snapshot, prefix string, innerW int, metrics bool, now time.Time) string {
	full := p.State.String()
	icon := stateStyle(full).Render(rowIcon(p, full))
	// Dimmed from here on: every width calculation below uses
	// lipgloss.Width, which ignores escape sequences, so styling the prefix
	// once up front costs the layout nothing.
	if prefix != "" {
		prefix = treeStyle.Render(prefix)
	}

	if !metrics {
		// Narrow pane: the state word is the row's most useful field, so it is
		// reserved first and the optional parts are dropped in order of least
		// value (deps, then the restart count) before the name is truncated.
		// A fixed-width name column would push the state off the row instead.
		avail := innerW - lipgloss.Width(prefix) - 2 - 1 - lipgloss.Width(full)
		if p.State == proc.Pending && p.WaitingOn != "" {
			// What it is blocked on beats every other optional field here,
			// for the same reason as the metrics branch below.
			blocker := " →" + p.WaitingOn
			if avail-lipgloss.Width(blocker) < minNameWidth {
				blocker = ""
			}
			n := max(minNameWidth, avail-lipgloss.Width(blocker))
			return prefix + fmt.Sprintf("%s %s %s%s", icon, padCells(p.Name, n),
				stateStyle(full).Render("waiting"), dimStyle.Render(blocker))
		}
		// A row that is counting down to its own restart says that instead
		// of the optional fields: it is the only one that changes every
		// second, and it is what the user is waiting to see.
		if b := formatBackoff(p, now); b != "" {
			// Spelled out if it fits, abbreviated if not, dropped only when
			// even that would eat into the name — same degradation order as
			// the optional fields below.
			for _, msg := range []string{" restarting in " + b, " ↻" + b} {
				if avail-lipgloss.Width(msg) < minNameWidth {
					continue
				}
				n := max(minNameWidth, avail-lipgloss.Width(msg))
				return prefix + fmt.Sprintf("%s %s %s%s", icon, padCells(p.Name, n),
					stateStyle(full).Render(full), stateStyle("waiting").Render(msg))
			}
		}
		extra := ""
		if exited(p) {
			if e := fmt.Sprintf(" (%d)", p.Exit); avail-lipgloss.Width(e) >= minNameWidth {
				n := max(minNameWidth, avail-lipgloss.Width(e))
				return prefix + fmt.Sprintf("%s %s %s%s", icon, padCells(p.Name, n),
					stateStyle(full).Render(full), exitStyle(p.Exit).Render(e))
			}
		}
		if deps := len(p.DependsOn) - 1; deps > 0 {
			if e := fmt.Sprintf(" +%d deps", deps); avail-lipgloss.Width(e) >= minNameWidth {
				extra = e
			}
		}
		if p.Restarts > 0 {
			if e := fmt.Sprintf(" ↻%d", p.Restarts); avail-lipgloss.Width(extra+e) >= minNameWidth {
				extra = e + extra
			}
		}
		n := max(minNameWidth, avail-lipgloss.Width(extra))
		return prefix + fmt.Sprintf("%s %s %s%s", icon, padCells(p.Name, n), stateStyle(full).Render(full), dimStyle.Render(extra))
	}

	// Metrics on: no room left for "+N deps" (Info already lists the full
	// dependency set), but ↻n is short enough to keep — folded into the name
	// field so it shares the same truncation as the name itself.
	name := p.Name
	if p.Restarts > 0 {
		name += fmt.Sprintf(" ↻%d", p.Restarts)
	}
	n := max(minNameWidth, innerW-lipgloss.Width(prefix)-metricsFixedWidth)
	nameField := padCells(name, n)
	ageField := dimStyle.Render(padCells(formatAge(p.Since, now), ageWidth))
	// A process parked on a dependency has no meaningful CPU or memory, so the
	// two metric columns carry what it is actually waiting for instead —
	// otherwise the row reads "pend 0.0% 0.0M" with no hint of the blocker.
	// The tree nests it under that same blocker (see buildTree); the row
	// still spells it out, since the parent row can be scrolled off.
	if p.State == proc.Pending && p.WaitingOn != "" {
		stateField := stateStyle("waiting").Render("wait")
		blocker := padCells("→"+p.WaitingOn, tailWidth)
		return prefix + fmt.Sprintf("%s %s %s %s %s", icon, nameField, stateField, ageField, stateStyle("waiting").Render(blocker))
	}
	stateField := stateStyle(full).Render(fmt.Sprintf("%-4s", stateAbbrev[full]))
	// A process that is not running has no CPU or memory worth a column, so
	// the tail carries what actually matters about it instead: the countdown
	// to its own restart if one is armed, else the code it exited with.
	if b := formatBackoff(p, now); b != "" {
		return prefix + fmt.Sprintf("%s %s %s %s %s", icon, nameField, stateField, ageField,
			stateStyle("waiting").Render(padCells("↻ in "+b, tailWidth)))
	}
	if exited(p) {
		return prefix + fmt.Sprintf("%s %s %s %s %s", icon, nameField, stateField, ageField,
			exitStyle(p.Exit).Render(padCells(fmt.Sprintf("exit %d", p.Exit), tailWidth)))
	}
	cpu := cpuStyle(p.CPU).Render(formatCPUCompact(p.CPU))
	mem := memStyle(p.RSS).Render(formatMBCompact(p.RSS))
	return prefix + fmt.Sprintf("%s %s %s %s %s %s", icon, nameField, stateField, ageField, cpu, mem)
}

// listPanel renders the process list as a scrolling window, not a clip: it
// shows exactly the rows that fit ([offset, offset+maxRows)), scrolled to
// keep the cursor inside that window (see clampListOffset), and marks the
// title with ↑N/↓N when rows are hidden above/below — a list that looks
// complete but silently isn't was the whole bug (rows past maxRows used to
// just never render, with no indication anything was missing).
func (m model) listPanel(w, h int) string {
	showFilter := m.filtering || m.filter.Value() != ""
	// Reserve the blank line + filter row (mirrors frame()'s own innerH so
	// the process rows we emit plus the filter row never exceed it — otherwise
	// frame()'s lines[:innerH] truncation drops the filter row, which
	// showFilter added to be seen, rather than a process row).
	maxRows := m.listMaxRowsFor(h)
	innerW := max(1, w-2) // mirrors frame()'s own innerW (see frame()) so the fit check matches what actually gets rendered into
	metrics := showMetrics(innerW, m.prefixes)

	now := time.Now()
	total := len(m.visible)
	offset := clampInt(m.listOffset, 0, max(0, total-maxRows))
	end := min(total, offset+maxRows)

	var b strings.Builder
	for i := offset; i < end; i++ {
		idx := m.visible[i]
		p := m.procs[idx]
		prefix := m.prefixes[i]
		line := rowText(p, prefix, innerW, metrics, now)
		if i == m.cursor && m.focus == panelList {
			line = selRowStyle.Render(stripANSI(line))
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
	if offset > 0 {
		title += fmt.Sprintf(" ↑%d", offset)
	}
	if end < total {
		title += fmt.Sprintf(" ↓%d", total-end)
	}
	return frame(title, strings.TrimRight(b.String(), "\n"), w, h, m.focus == panelList)
}

// logsTitleSuffix adds the search position and follow state to the pane title.
// Plain suffix first: dimStyle.Render emits its own reset code, which would
// otherwise cancel frame()'s outer titleStyle for anything appended after it.
func (m model) logsTitleSuffix() string {
	s := ""
	if len(m.matches) > 0 {
		s += fmt.Sprintf(" [%d/%d]", m.matchIdx+1, len(m.matches))
	}
	if !m.follow {
		s += dimStyle.Render(" (paused)")
	}
	return s
}

func (m model) logsContentFor() string {
	content := m.logs.View()
	if m.searching {
		content = strings.TrimRight(content, "\n") + "\n" + m.search.View()
	}
	return content
}

func (m model) footer() string {
	k := func(key, desc string) string { return keyStyle.Render(key) + " " + desc }
	var parts []string
	switch {
	case m.focus == panelList:
		parts = []string{k("⏎", "logs"), k("s", "start"), k("d", "stop"), k("r", "restart"), k("/", "filter")}
	case m.mainView == viewInfo:
		parts = []string{k("esc", "back"), k("i", "metrics")}
	case m.mainView == viewMetrics:
		zoom := "zoom"
		if m.zoom {
			zoom = "full scale"
		}
		parts = []string{k("esc", "back"), k("i", "logs"), k("z", zoom)}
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
		"i            (main panel) cycle Logs/Info/Metrics view",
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
