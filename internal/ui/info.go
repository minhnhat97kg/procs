package ui

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// infoPanel renders the Info view: a fixed set of labeled rows describing
// the selected process plus its live CPU/memory. Row truncation to the pane
// width, and the "no rows fit" degenerate case, are both handled generically
// by frame() — infoContent only needs to produce plain "\n"-joined rows.
// infoContentFor returns the Info view's rows; mainPanel frames them and owns
// the title and tab strip.
func (m model) infoContentFor(innerW int) string {
	if sel, ok := m.selected(); ok {
		return infoContent(sel, innerW)
	}
	return ""
}

// infoRowWidth is the label column's fixed width (see the row examples in
// the feature spec: "State      running", "Depends on db", ...).
const infoRowWidth = 11

// infoRow pads the label to its column and dims it, so the eye runs down the
// values rather than the labels — the labels never change, and are there to
// be found, not read.
func infoRow(label, value string) string {
	return dimStyle.Render(padCells(label, infoRowWidth)) + value
}

// infoStyledRow is infoRow with the value styled. Kept separate so the plain
// path stays obviously plain.
func infoStyledRow(label string, st lipgloss.Style, value string) string {
	return dimStyle.Render(padCells(label, infoRowWidth)) + st.Render(value)
}

// infoWrapRows renders a value too long for one line across several, every
// continuation aligned under the value column. Used for the command, which
// is the field most worth reading in full and — at 300-odd characters of
// `podman run` — the one truncation destroys most completely.
func infoWrapRows(label, value string, innerW int) []string {
	width := max(8, innerW-infoRowWidth)
	var parts []string
	var line string
	flush := func() {
		if line != "" {
			parts = append(parts, line)
			line = ""
		}
	}
	for _, word := range strings.Fields(value) {
		switch {
		case line == "":
			line = word
		case lipgloss.Width(line)+1+lipgloss.Width(word) <= width:
			line += " " + word
		default:
			flush()
			line = word
		}
		// One unbroken token longer than the column (a 200-character
		// -Dspring-boot.run.jvmArguments=... is normal here): break it on
		// cell boundaries rather than let frame() clip the tail away.
		for lipgloss.Width(line) > width {
			head, rest := splitCells(line, width)
			parts = append(parts, head)
			line = rest
		}
	}
	flush()
	if len(parts) == 0 {
		parts = []string{""}
	}
	return infoListRows(label, parts)
}

// splitCells cuts s at the first point whose display width reaches n,
// counting cells rather than bytes or runes — a CJK character is two cells,
// and the column has to hold either way.
func splitCells(s string, n int) (head, rest string) {
	w := 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > n {
			return s[:i], s[i:]
		}
		w += rw
	}
	return s, ""
}

// infoListRows renders a label followed by one value per line, subsequent
// lines carrying no label (blank-padded to the same column) — used for both
// Depends on and Env so a multi-value row still reads as one field.
func infoListRows(label string, values []string) []string {
	rows := make([]string, len(values))
	for i, v := range values {
		l := label
		if i > 0 {
			l = ""
		}
		rows[i] = infoRow(l, v)
	}
	return rows
}

// infoContent lays the fields out in three groups — what it is doing now,
// what it is waiting for, and how it was configured — separated by blank
// lines, because seventeen equally-weighted rows is a wall to read. A group
// whose rows are all inapplicable contributes nothing, not an empty gap.
func infoContent(p proc.Snapshot, innerW int) string {
	live := []string{
		infoStyledRow("State", stateStyle(p.State.String()), p.State.String()),
		infoRow("PID", formatPID(p)),
		infoStyledRow("CPU", cpuStyle(p.CPU), fmt.Sprintf("%.1f%%", p.CPU)),
		infoStyledRow("Memory", memStyle(p.RSS), formatMB(p.RSS)),
		infoRow("Age", formatAgeRow(p)),
		infoRow("Restarts", strconv.Itoa(p.Restarts)),
		infoRow("Exit code", formatExit(p)),
	}
	if p.HasProbe {
		live = append(live, infoStyledRow("Health", healthStyle(p), formatHealth(p)))
	}

	var blocked []string
	if p.WaitingOn != "" {
		blocked = append(blocked, infoStyledRow("Waiting on", lipgloss.NewStyle().Foreground(colWarn), p.WaitingOn))
	}
	if len(p.DependsOn) > 0 {
		blocked = append(blocked, infoListRows("Depends on", p.DependsOn)...)
	}

	cfg := infoWrapRows("Command", p.Cmd, innerW)
	cfg = append(cfg, infoRow("Directory", p.Cwd))
	if p.LogFile != "" {
		cfg = append(cfg, infoRow("Log file", p.LogFile))
	}
	if len(p.Env) > 0 {
		cfg = append(cfg, infoListRows("Env", sortedEnv(p.Env))...)
	}

	var rows []string
	for _, g := range [][]string{live, blocked, cfg} {
		if len(g) == 0 {
			continue
		}
		if len(rows) > 0 {
			rows = append(rows, "")
		}
		rows = append(rows, g...)
	}
	return strings.Join(rows, "\n")
}

// healthStyle colours the Health row by what it says: a probe that is not
// passing is the reason a whole stack is stuck behind condition: healthy,
// and it should not read like a neutral fact.
func healthStyle(p proc.Snapshot) lipgloss.Style {
	if p.Ready {
		return lipgloss.NewStyle().Foreground(colAccent)
	}
	return lipgloss.NewStyle().Foreground(colWarn)
}

// formatAgeRow replaces the old Uptime row, which was blank for anything but
// a running process — so a crashed process showed nothing where "failed 3
// minutes ago" was exactly what you wanted. Since is the last state change,
// so this is the age of the current state whatever that state is.
func formatAgeRow(p proc.Snapshot) string {
	if p.Since.IsZero() {
		return "-"
	}
	return formatAge(p.Since, time.Now())
}

// sortedEnv renders a Env map as "K=V" strings sorted by key, so the render
// is deterministic despite Go's randomized map iteration order.
func sortedEnv(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + maskSecret(k, env[k])
	}
	return out
}

// secretKeyRe matches the env names whose values must not be put on screen.
// This stack's .env carries JWT_SECRET, MA_MASTER_PASSWORD and
// MA_ENCRYPTED_DATA_PASSWORD, and the Info pane was printing all three in
// full — in a terminal that is screen-shared, scrolled back and captured in
// screenshots.
var secretKeyRe = regexp.MustCompile(`(?i)(pass(wd|word)?|secret|token|api[_-]?key|credential|private[_-]?key|auth)`)

// maskSecret hides a secret's value but not its existence or its length:
// "is it set, and is it the right one" is usually answered by "is it set at
// all", and the length distinguishes an empty variable from a real one
// without leaking the value.
func maskSecret(key, value string) string {
	if !secretKeyRe.MatchString(key) {
		return value
	}
	if value == "" {
		return "(empty)"
	}
	return fmt.Sprintf("%s (%d chars, hidden)", strings.Repeat("•", min(8, len(value))), len(value))
}

// formatPID hides the pid once the process is not running: Snapshot keeps
// the raw last-known pid even after a stop (it's just never overwritten), so
// showing it verbatim next to "State stopped" would read as still live.
func formatPID(p proc.Snapshot) string {
	if p.State != proc.Running {
		return "-"
	}
	return strconv.Itoa(p.PID)
}

// mbValue converts RSS bytes to a display value and its unit letter,
// switching from M to G above 1024MB. Shared by formatMB (Info view) and
// formatMBCompact (list view) so the two never drift on the GB cutoff.
func mbValue(rss uint64) (float64, string) {
	mb := float64(rss) / (1024 * 1024)
	if mb >= 1024 {
		return mb / 1024, "G"
	}
	return mb, "M"
}

// formatMB renders RSS with one decimal place (an integer MB truncates
// anything under 1 MiB to a misleading "0 MB"), switching to GB above 1024MB.
func formatMB(rss uint64) string {
	v, u := mbValue(rss)
	return fmt.Sprintf("%.1f %sB", v, u)
}

// formatUptime is blank for anything but a currently-running process — a
// stopped/failed/pending process has no meaningful "time since it started
// and is still going".
func formatUptime(p proc.Snapshot) string {
	if p.State != proc.Running {
		return ""
	}
	return time.Since(p.Since).Round(time.Second).String()
}

// formatHealth renders the Health row; only called when p.HasProbe, so there
// is always something meaningful to say (unlike formatUptime/formatExit,
// which have a blank/"-" case for "not applicable").
func formatHealth(p proc.Snapshot) string {
	if p.Ready {
		return "ready"
	}
	if p.ProbeErr != "" {
		return "not ready: " + p.ProbeErr
	}
	return "not ready"
}

// formatExit shows "-" for anything short of a terminal state; only Stopped
// and Failed carry a real exit code.
func formatExit(p proc.Snapshot) string {
	if p.State == proc.Stopped || p.State == proc.Failed {
		return strconv.Itoa(p.Exit)
	}
	return "-"
}
