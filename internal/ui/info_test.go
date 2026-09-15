package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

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
}

// TestViewSwitchesBetweenLogsAndInfo pins the chosen key ("i", not Tab — see
// report) as the way the main pane's title flips between Logs and Info.
func TestViewSwitchesBetweenLogsAndInfo(t *testing.T) {
	m, _ := newModel("a")
	m = press(m, special(tea.KeyEnter)) // focus the main panel
	v := m.View()
	if !strings.Contains(v, "Logs:") {
		t.Fatalf("expected Logs title initially:\n%s", v)
	}
	m = press(m, key('i'))
	v = m.View()
	if !strings.Contains(v, "Info:") {
		t.Fatalf("expected Info title after switching:\n%s", v)
	}
	m = press(m, key('i'))
	v = m.View()
	if !strings.Contains(v, "Logs:") {
		t.Fatalf("expected Logs title after switching back:\n%s", v)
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
		out := m.infoPanel(w, 20)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Fatalf("w=%d line %d is %d cells wide: %q", w, i, lw, line)
			}
		}
	}
}
