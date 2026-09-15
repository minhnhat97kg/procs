package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nhathuynh/procs/internal/proc"
)

// infoPanel renders the Info view: a fixed set of labeled rows describing
// the selected process plus its live CPU/memory. Row truncation to the pane
// width, and the "no rows fit" degenerate case, are both handled generically
// by frame() — infoContent only needs to produce plain "\n"-joined rows.
func (m model) infoPanel(w, h int) string {
	title := "Info"
	var content string
	if sel, ok := m.selected(); ok {
		title = "Info: " + sel.Name
		content = infoContent(sel)
	}
	return frame(title, content, w, h, m.focus == panelLogs)
}

// infoRowWidth is the label column's fixed width (see the row examples in
// the feature spec: "State      running", "Depends on db", ...).
const infoRowWidth = 11

func infoRow(label, value string) string {
	return fmt.Sprintf("%-*s%s", infoRowWidth, label, value)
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

func infoContent(p proc.Snapshot) string {
	rows := []string{
		infoRow("State", p.State.String()),
		infoRow("PID", strconv.Itoa(p.PID)),
		infoRow("CPU", fmt.Sprintf("%.1f%%", p.CPU)),
		infoRow("Memory", formatMB(p.RSS)),
		infoRow("Uptime", formatUptime(p)),
		infoRow("Restarts", strconv.Itoa(p.Restarts)),
		infoRow("Exit code", formatExit(p)),
	}
	if len(p.DependsOn) > 0 {
		rows = append(rows, infoListRows("Depends on", p.DependsOn)...)
	}
	rows = append(rows,
		infoRow("Command", p.Cmd),
		infoRow("Directory", p.Cwd),
	)
	if len(p.Env) > 0 {
		rows = append(rows, infoListRows("Env", sortedEnv(p.Env))...)
	}
	return strings.Join(rows, "\n")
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
		out[i] = k + "=" + env[k]
	}
	return out
}

func formatMB(rss uint64) string {
	return fmt.Sprintf("%d MB", rss/(1024*1024))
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

// formatExit shows "-" for anything short of a terminal state; only Stopped
// and Failed carry a real exit code.
func formatExit(p proc.Snapshot) string {
	if p.State == proc.Stopped || p.State == proc.Failed {
		return strconv.Itoa(p.Exit)
	}
	return "-"
}
