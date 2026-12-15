package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// TestLogLevelMatchesRealShapes: the three shapes these processes emit are
// recognised; a level word in the middle of a sentence is not.
func TestLogLevelMatchesRealShapes(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		// Spring Boot
		{"2026-09-16 10:00:00.000  INFO 1 --- [main] c.o.Foo  : started", "INFO"},
		{"2026-09-16 10:00:00.000  WARN 1 --- [main] c.o.Foo  : slow", "WARN"},
		{"2026-09-16 10:00:00.000 ERROR 1 --- [main] c.o.Foo  : boom", "ERROR"},
		// bracketed
		{"[ERROR] connection refused", "ERROR"},
		{"[2026-09-16 10:00:00] [FATAL] out of memory", "FATAL"},
		// bare leading word
		{"WARN: retrying in 2s", "WARN"},
		{"DEBUG loaded 12 beans", "DEBUG"},
		// Go's stdlib logger
		{"2026/09/16 10:00:00 ERROR upstream timeout", "ERROR"},
		// ISO-8601
		{"2026-09-16T10:00:00Z ERROR upstream timeout", "ERROR"},
		// not a level announcement
		{"the upstream returned an ERROR page", ""},
		{"       at com.example.Foo.warn(Foo.java:42)", ""},
		{"INFORMATION about the ERROR handler", ""},
		{"Serving on :8080", ""},
		{"", ""},
		{"error: lowercase prose about a warning", ""},
	}
	for _, c := range cases {
		if got := logLevel(c.line); got != c.want {
			t.Errorf("logLevel(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}

// TestLogLevelColours: ERROR/FATAL red, WARN yellow, INFO/DEBUG unstyled.
// Compared as lipgloss foregrounds rather than escapes, so the assertion
// holds under NO_COLOR and off a TTY.
func TestLogLevelColours(t *testing.T) {
	for _, lvl := range []string{"ERROR", "FATAL", "SEVERE", "CRITICAL"} {
		st, ok := logLevelStyle(lvl)
		if !ok || st.GetForeground() != lipgloss.TerminalColor(colFail) {
			t.Errorf("%s is not red (ok=%v fg=%v)", lvl, ok, st.GetForeground())
		}
	}
	for _, lvl := range []string{"WARN", "WARNING"} {
		st, ok := logLevelStyle(lvl)
		if !ok || st.GetForeground() != lipgloss.TerminalColor(colWarn) {
			t.Errorf("%s is not yellow (ok=%v fg=%v)", lvl, ok, st.GetForeground())
		}
	}
	for _, lvl := range []string{"INFO", "DEBUG", "TRACE", ""} {
		if _, ok := logLevelStyle(lvl); ok {
			t.Errorf("%q should keep the default colour", lvl)
		}
	}
}

// TestColorLogLinesKeepsTextAndLineCount: colouring must be purely visual —
// the viewport's line count and plain text drive scrolling and search.
func TestColorLogLinesKeepsTextAndLineCount(t *testing.T) {
	in := []string{"[ERROR] a", "INFO b", "plain c", ""}
	out := colorLogLines(in)
	if len(out) != len(in) {
		t.Fatalf("line count changed: %d -> %d", len(in), len(out))
	}
	for i := range in {
		if got := stripANSI(out[i]); got != in[i] {
			t.Errorf("line %d: %q -> %q", i, in[i], got)
		}
		if strings.Contains(out[i], "\n") {
			t.Errorf("line %d gained a newline: %q", i, out[i])
		}
	}
}

// TestLogViewportIsColoured wires the classifier to the pane: the viewport's
// content must carry the same plain text as the model's log lines (which the
// search indexes into) while being built through colorLogLines.
func TestLogViewportIsColoured(t *testing.T) {
	m, f := newModel("api")
	f.logs["api"] = []string{"[ERROR] boom", "INFO fine"}
	m.refresh()
	if got := strings.Join(m.logLines, "\n"); got != "[ERROR] boom\nINFO fine" {
		t.Fatalf("model.logLines must stay plain for the search matcher: %q", got)
	}
	want := strings.Join(colorLogLines(m.logLines), "\n")
	if got := m.logs.View(); !strings.Contains(got, strings.Split(want, "\n")[0]) {
		t.Fatalf("viewport content is not the coloured form:\n got %q\nwant %q", got, want)
	}
}

// TestCPUAndMemoryColourThresholds pins the actual bands, not just "they
// differ": the point of the thresholds is that a JVM dev box's normal
// 400MB-2.6GB working set does NOT come out red.
func TestCPUAndMemoryColourThresholds(t *testing.T) {
	gb := func(v float64) uint64 { return uint64(v * 1024 * 1024 * 1024) }
	normal, warn, high := lipgloss.NewStyle(), lipgloss.NewStyle().Foreground(colWarn), lipgloss.NewStyle().Foreground(colFail)

	cpu := []struct {
		v    float64
		want lipgloss.Style
	}{{0, normal}, {35.0, normal}, {99.9, normal}, {100, warn}, {250, warn}, {399, warn}, {400, high}, {1200, high}}
	for _, c := range cpu {
		if got := cpuStyle(c.v).GetForeground(); got != c.want.GetForeground() {
			t.Errorf("cpuStyle(%.1f) fg = %v, want %v", c.v, got, c.want.GetForeground())
		}
	}
	mem := []struct {
		v    uint64
		want lipgloss.Style
	}{{0, normal}, {gb(0.4), normal}, {gb(0.99), normal}, {gb(1), warn}, {gb(2.6), warn}, {gb(2.9), warn}, {gb(3), high}, {gb(12), high}}
	for _, c := range mem {
		if got := memStyle(c.v).GetForeground(); got != c.want.GetForeground() {
			t.Errorf("memStyle(%.2fGiB) fg = %v, want %v", float64(c.v)/(1<<30), got, c.want.GetForeground())
		}
	}
}

// TestSelectedRowStyleIsMoreThanReverse: plain reverse video is what the
// list used to have and is easy to lose on a busy screen. Whatever replaces
// it must still be visible with colour stripped (NO_COLOR / non-TTY), so it
// cannot rely on a background colour alone.
func TestSelectedRowStyleIsMoreThanReverse(t *testing.T) {
	if !selRowStyle.GetBold() {
		t.Error("selected row is not bold, so it degrades to nothing without colour")
	}
	if !selRowStyle.GetReverse() {
		t.Error("selected row leans on colour alone; it must survive NO_COLOR")
	}
	if selRowStyle.GetForeground() == lipgloss.NewStyle().GetForeground() {
		t.Error("selected row has no colour of its own — same as the old plain reverse")
	}
}

// TestTreeConnectorsAreDimmed: the ├─/└─ connectors must render through the
// dim style so names stand out. Asserted on the style the renderer picks,
// not on escapes, and on the plain text being untouched.
func TestTreeConnectorsAreDimmed(t *testing.T) {
	if treeStyle.GetForeground() != lipgloss.TerminalColor(colDim) {
		t.Fatalf("tree connectors are not dim: fg=%v", treeStyle.GetForeground())
	}
	p := proc.Snapshot{Name: "web", State: proc.Running, Since: t0}
	row := rowText(p, "   ├─ ", 60, true, t0)
	if !strings.HasPrefix(stripANSI(row), "   ├─ ") {
		t.Fatalf("styling the connectors changed the row's plain text: %q", stripANSI(row))
	}
}
