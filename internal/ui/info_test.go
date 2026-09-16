package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

// TestInfoPIDHidesStaleValueWhenNotRunning: Snapshot keeps the process's raw
// last-known pid even after it stops (Stop() doesn't zero p.pid), so the
// Info view showing it verbatim next to "State stopped" reads as if that pid
// were still meaningful. Only a Running process's pid is real; everything
// else should read "-".
func TestInfoPIDHidesStaleValueWhenNotRunning(t *testing.T) {
	running := proc.Snapshot{State: proc.Running, PID: 4242}
	if got := formatPID(running); got != "4242" {
		t.Fatalf("running PID = %q, want 4242", got)
	}
	stopped := proc.Snapshot{State: proc.Stopped, PID: 4242} // stale pid from the last run
	if got := formatPID(stopped); got != "-" {
		t.Fatalf("stopped PID = %q, want \"-\"", got)
	}
}

// TestFormatMBUsesDecimalAndSwitchesToGB: an integer MB truncates anything
// under 1 MiB to "0 MB", and never shows GB for a large process.
func TestFormatMBUsesDecimalAndSwitchesToGB(t *testing.T) {
	cases := []struct {
		rss  uint64
		want string
	}{
		{512 * 1024, "0.5 MB"},
		{128 * 1024 * 1024, "128.0 MB"},
		{1536 * 1024 * 1024, "1.5 GB"},
	}
	for _, c := range cases {
		if got := formatMB(c.rss); got != c.want {
			t.Fatalf("formatMB(%d) = %q, want %q", c.rss, got, c.want)
		}
	}
}

func TestInfoViewShowsFields(t *testing.T) {
	full := proc.Snapshot{
		Name: "api", State: proc.Running, PID: 12043, CPU: 2.3, RSS: 128 * 1024 * 1024,
		Restarts: 2, Since: time.Now(), DependsOn: []string{"db"},
		Cmd: "go run ./cmd/api", Cwd: "backend", Env: map[string]string{"PORT": "8080"},
	}
	out := infoContent(full)
	for _, want := range []string{"running", "12043", "MB", "go run ./cmd/api", "PORT=8080"} {
		if !strings.Contains(out, want) {
			t.Fatalf("infoContent missing %q:\n%s", want, out)
		}
	}

	empty := proc.Snapshot{Name: "solo", State: proc.Stopped, Cmd: "true"}
	out = infoContent(empty)
	if strings.Contains(out, "Env") || strings.Contains(out, "Depends on") {
		t.Fatalf("empty Env/DependsOn rows should be omitted:\n%s", out)
	}
	if strings.Contains(out, "Health") {
		t.Fatalf("Health row should be absent with no probe:\n%s", out)
	}
}

// TestHealthRowOnlyWithProbe: the Health row appears only for a process that
// has a probe, and shows the last probe error alongside "not ready".
func TestHealthRowOnlyWithProbe(t *testing.T) {
	ready := proc.Snapshot{Name: "api", State: proc.Running, Cmd: "x", HasProbe: true, Ready: true}
	if out := infoContent(ready); !strings.Contains(out, "Health") || !strings.Contains(out, "ready") {
		t.Fatalf("ready probe: Health row missing or wrong:\n%s", out)
	}

	notReady := proc.Snapshot{Name: "api", State: proc.Running, Cmd: "x", HasProbe: true, Ready: false, ProbeErr: "status 503"}
	out := infoContent(notReady)
	if !strings.Contains(out, "not ready") || !strings.Contains(out, "status 503") {
		t.Fatalf("not-ready probe: Health row missing error:\n%s", out)
	}

	noProbe := proc.Snapshot{Name: "api", State: proc.Running, Cmd: "x", HasProbe: false, Ready: true}
	if out := infoContent(noProbe); strings.Contains(out, "Health") {
		t.Fatalf("probe-less process should have no Health row:\n%s", out)
	}
}

// TestIKeyCyclesThreeViews pins the chosen key ("i", not Tab — see report) as
// the way the main pane cycles Logs -> Info -> Metrics -> Logs, asserted on
// the pane title. Adapted from the old two-state
// TestViewSwitchesBetweenLogsAndInfo now that "i" cycles through a third view.
func TestIKeyCyclesThreeViews(t *testing.T) {
	m, _ := newModel("a")
	m = press(m, special(tea.KeyEnter)) // focus the main panel

	// All three names are always on the tab strip, so asserting the word is
	// present proves nothing — the active tab is the one in ▏ ▕ brackets.
	active := func(v, name string) bool { return strings.Contains(stripANSI(v), "▏"+name+"▕") }

	for _, want := range []string{"Logs", "Info", "Metrics", "Logs"} {
		v := m.View()
		if !active(v, want) {
			t.Fatalf("expected %s to be the active tab:\n%s", want, v)
		}
		for _, other := range []string{"Logs", "Info", "Metrics"} {
			if other != want && active(v, other) {
				t.Fatalf("%s is active at the same time as %s:\n%s", other, want, v)
			}
		}
		m = press(m, key('i'))
	}
}

// TestInfoRowsFitWidth: a deliberately over-long Command must truncate, never
// wrap or overflow, at a range of pane widths (mirrors TestTreeRowsFitWidth).
func TestInfoRowsFitWidth(t *testing.T) {
	long := proc.Snapshot{
		Name: "api", State: proc.Running, PID: 1, Cmd: strings.Repeat("x", 300),
		Cwd: "backend", Env: map[string]string{"PORT": "8080"},
	}
	m, _ := newModel("api")
	m.procs[0] = long
	m.mainView = viewInfo
	for _, w := range []int{30, 60, 120} {
		m.mainView = viewInfo
		out := m.mainPanel(w, 20)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Fatalf("w=%d line %d is %d cells wide: %q", w, i, lw, line)
			}
		}
	}
}

func TestNumberKeysJumpToTab(t *testing.T) {
	m, _ := newModel("a")
	m = press(m, special(tea.KeyEnter))
	active := func(v, name string) bool { return strings.Contains(stripANSI(v), "▏"+name+"▕") }
	for key, want := range map[rune]string{'3': "Metrics", '1': "Logs", '2': "Info"} {
		m = press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
		if v := m.View(); !active(v, want) {
			t.Fatalf("key %q should select %s:\n%s", key, want, v)
		}
	}
}

// The tab strip is on screen whichever panel is focused, so its keys must work
// from the list too — a visible control whose key silently does nothing is the
// trap this closes.
func TestTabKeysWorkFromTheList(t *testing.T) {
	m, _ := newModel("a")
	if m.focus != panelList {
		t.Fatal("expected the list to start focused")
	}
	active := func(v, name string) bool { return strings.Contains(stripANSI(v), "▏"+name+"▕") }

	m = press(m, key('i'))
	if v := m.View(); !active(v, "Info") {
		t.Fatalf("i did nothing from the list:\n%s", v)
	}
	m = press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if v := m.View(); !active(v, "Metrics") {
		t.Fatalf("3 did nothing from the list:\n%s", v)
	}
	if m.focus != panelList {
		t.Fatal("switching tabs must not steal focus from the list")
	}
}
