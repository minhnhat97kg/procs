package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// fakeBackend records calls; no real processes.
type fakeBackend struct {
	procs     []proc.Snapshot
	logs      map[string][]string
	histories map[string][]proc.Sample
	cores     map[string][]proc.CoreLoad
	host      proc.HostInfo
	calls     []string
	ch        chan proc.Event

	stopSleep time.Duration // Stop blocks this long before returning; simulates a slow cascade.
}

func newFake(names ...string) *fakeBackend {
	f := &fakeBackend{logs: map[string][]string{}, histories: map[string][]proc.Sample{}, cores: map[string][]proc.CoreLoad{}, ch: make(chan proc.Event, 16)}
	for _, n := range names {
		f.procs = append(f.procs, proc.Snapshot{Name: n, State: proc.Running})
		f.logs[n] = []string{n + " line 1", n + " line 2"}
	}
	return f
}

// List and Logs return copies, matching proc.Manager's real contract
// (Manager.List builds a fresh slice; ring.Buffer.Lines returns a copy) —
// callers must not observe a later mutation of f.procs/f.logs through a
// slice handed out earlier.
func (f *fakeBackend) List() []proc.Snapshot {
	return append([]proc.Snapshot(nil), f.procs...)
}
func (f *fakeBackend) Logs(n string) []string {
	return append([]string(nil), f.logs[n]...)
}
func (f *fakeBackend) History(n string) []proc.Sample {
	return append([]proc.Sample(nil), f.histories[n]...)
}
func (f *fakeBackend) CoreCPU(n string) []proc.CoreLoad {
	return append([]proc.CoreLoad(nil), f.cores[n]...)
}
func (f *fakeBackend) Host() proc.HostInfo  { return f.host }
func (f *fakeBackend) Start(n string) error { f.calls = append(f.calls, "start:"+n); return nil }
func (f *fakeBackend) Stop(n string) error {
	if f.stopSleep > 0 {
		time.Sleep(f.stopSleep)
	}
	f.calls = append(f.calls, "stop:"+n)
	return nil
}
func (f *fakeBackend) Restart(n string) error                 { f.calls = append(f.calls, "restart:"+n); return nil }
func (f *fakeBackend) StartAll(context.Context) error         { return nil }
func (f *fakeBackend) StopAll(context.Context) error          { return nil }
func (f *fakeBackend) Subscribe() (<-chan proc.Event, func()) { return f.ch, func() {} }
func (f *fakeBackend) Close()                                 {}

func key(r rune) tea.KeyMsg            { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }
func special(t tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: t} }

func newModel(names ...string) (model, *fakeBackend) {
	f := newFake(names...)
	m := New(f, "procs.yaml")
	m2, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = m2.(model)
	m2, _ = m.Update(tickMsg{}) // first refresh
	return m2.(model), f
}

func press(m model, msgs ...tea.Msg) model {
	for _, msg := range msgs {
		m2, _ := m.Update(msg)
		m = m2.(model)
	}
	return m
}

func TestCursorMovesWithJKAndClamps(t *testing.T) {
	m, _ := newModel("a", "b", "c")
	m = press(m, key('j'), key('j'), key('j'), key('j'))
	if m.cursor != 2 {
		t.Fatalf("cursor %d", m.cursor)
	}
	m = press(m, key('k'), special(tea.KeyUp), key('k'), key('k'))
	if m.cursor != 0 {
		t.Fatalf("cursor %d", m.cursor)
	}
}

func TestEnterTabEscSwitchFocus(t *testing.T) {
	m, _ := newModel("a")
	if m.focus != panelList {
		t.Fatal("initial focus")
	}
	m = press(m, special(tea.KeyEnter))
	if m.focus != panelLogs {
		t.Fatal("enter -> logs")
	}
	m = press(m, special(tea.KeyEsc))
	if m.focus != panelList {
		t.Fatal("esc -> list")
	}
	m = press(m, special(tea.KeyTab))
	if m.focus != panelLogs {
		t.Fatal("tab -> logs")
	}
	m = press(m, special(tea.KeyTab))
	if m.focus != panelList {
		t.Fatal("tab -> list")
	}
}

func TestPlusTogglesMaximize(t *testing.T) {
	m, _ := newModel("a")
	m = press(m, key('+'))
	if !m.maximize {
		t.Fatal("not maximized")
	}
	m = press(m, key('+'))
	if m.maximize {
		t.Fatal("not restored")
	}
}

func TestActionsTargetSelectedProcess(t *testing.T) {
	m, f := newModel("a", "b")
	m = press(m, key('j'))
	for _, r := range []rune{'s', 'd', 'r'} {
		m2, cmd := m.Update(key(r))
		m = m2.(model)
		if cmd == nil {
			t.Fatalf("expected a cmd for key %q", string(r))
		}
		cmd() // dispatched asynchronously by the real program; run it inline here
	}
	want := []string{"start:b", "stop:b", "restart:b"}
	if len(f.calls) != 3 || f.calls[0] != want[0] || f.calls[1] != want[1] || f.calls[2] != want[2] {
		t.Fatalf("calls %v", f.calls)
	}
}

// TestActionKeysDoNotBlockUpdate guards against the UI freezing while a
// backend call (Stop's cascade in particular, which now waits on every
// dependency level with no deadline) is in flight: Update must dispatch the
// call in the background and return immediately, not block until it's done.
func TestActionKeysDoNotBlockUpdate(t *testing.T) {
	m, f := newModel("a")
	f.stopSleep = 200 * time.Millisecond

	start := time.Now()
	m2, cmd := m.Update(key('d'))
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("Update blocked for %v, want well under stopSleep", elapsed)
	}
	if cmd == nil {
		t.Fatal("expected a non-nil tea.Cmd to dispatch Stop in the background")
	}
	_ = m2
}

func TestFilterNarrowsListAndEscClears(t *testing.T) {
	m, _ := newModel("api", "web", "apidoc")
	m = press(m, key('/'))
	if !m.filtering {
		t.Fatal("not filtering")
	}
	m = press(m, key('a'), key('p'))
	if len(m.visible) != 2 {
		t.Fatalf("visible %v", m.visible)
	}
	m = press(m, special(tea.KeyEnter)) // keep filter, leave input
	if m.filtering || len(m.visible) != 2 {
		t.Fatalf("enter should keep filter: filtering=%v visible=%v", m.filtering, m.visible)
	}
	m = press(m, special(tea.KeyEsc))
	if len(m.visible) != 3 {
		t.Fatalf("esc should clear filter: %v", m.visible)
	}
}

func TestSearchInLogsFindsMatches(t *testing.T) {
	m, f := newModel("a")
	f.logs["a"] = []string{"foo", "bar", "foo again"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{}, special(tea.KeyEnter), key('/'), key('f'), key('o'), key('o'), special(tea.KeyEnter))
	if len(m.matches) != 2 || m.matches[0] != 0 || m.matches[1] != 2 {
		t.Fatalf("matches %v", m.matches)
	}
	m = press(m, key('n'))
	if m.matchIdx != 1 {
		t.Fatalf("n -> %d", m.matchIdx)
	}
	m = press(m, key('N'))
	if m.matchIdx != 0 {
		t.Fatalf("N -> %d", m.matchIdx)
	}
}

func TestQuitAsksWhenRunningThenQuits(t *testing.T) {
	m, _ := newModel("a") // Running
	m2, cmd := m.Update(key('q'))
	m = m2.(model)
	if !m.confirmQuit || cmd != nil {
		t.Fatal("should ask for confirmation")
	}
	m2, cmd = m.Update(key('y'))
	if cmd == nil {
		t.Fatal("y should quit")
	}
	msg := cmd()
	if msg == nil {
		t.Fatal("expected tea.Quit")
	}
	if _, ok := msg.(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %#v", msg)
	}
	_ = m2
}

func TestQuitImmediateWhenNothingRunning(t *testing.T) {
	f := newFake("a")
	f.procs[0].State = proc.Stopped
	m := New(f, "procs.yaml")
	m = press(m, tea.WindowSizeMsg{Width: 80, Height: 24}, tickMsg{})
	m2, cmd := m.Update(key('q'))
	if cmd == nil {
		t.Fatal("should quit without confirmation")
	}
	if mm := m2.(model); mm.confirmQuit {
		t.Fatal("confirmQuit should stay false when nothing is running")
	}
	if msg := cmd(); msg == nil {
		t.Fatal("expected tea.Quit")
	} else if _, ok := msg.(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %#v", msg)
	}
}

func TestHelpToggle(t *testing.T) {
	m, _ := newModel("a")
	m = press(m, key('?'))
	if !m.showHelp {
		t.Fatal("help not shown")
	}
	m = press(m, key('?'))
	if m.showHelp {
		t.Fatal("help not hidden")
	}
}

func TestEventDoesNotRefreshUntilTick(t *testing.T) {
	m, f := newModel("a") // Running
	f.procs[0].State = proc.Failed
	m2, _ := m.Update(eventMsg(proc.Event{Kind: proc.StateChanged, Name: "a"}))
	m = m2.(model)
	if !m.dirty {
		t.Fatal("event should mark dirty")
	}
	if m.procs[0].State != proc.Running {
		t.Fatalf("event alone should not refresh: state %v", m.procs[0].State)
	}
	m = press(m, tickMsg{})
	if m.dirty {
		t.Fatal("tick should clear dirty")
	}
	if m.procs[0].State != proc.Failed {
		t.Fatalf("tick should refresh: state %v", m.procs[0].State)
	}
}

func TestCtrlCQuitsFromEveryMode(t *testing.T) {
	ctrlC := special(tea.KeyCtrlC)

	stoppedModel := func() model {
		f := newFake("a")
		f.procs[0].State = proc.Stopped
		m := New(f, "procs.yaml")
		return press(m, tea.WindowSizeMsg{Width: 80, Height: 24}, tickMsg{})
	}
	quits := func(t *testing.T, m model) {
		t.Helper()
		m2, cmd := m.Update(ctrlC)
		if cmd == nil {
			t.Fatal("ctrl+c should quit")
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatal("expected tea.QuitMsg")
		}
		_ = m2
	}

	t.Run("filtering", func(t *testing.T) {
		m := press(stoppedModel(), key('/'))
		if !m.filtering {
			t.Fatal("setup: not filtering")
		}
		quits(t, m)
	})

	t.Run("searching", func(t *testing.T) {
		m := press(stoppedModel(), special(tea.KeyEnter), key('/'))
		if !m.searching {
			t.Fatal("setup: not searching")
		}
		quits(t, m)
	})

	t.Run("help", func(t *testing.T) {
		m := press(stoppedModel(), key('?'))
		if !m.showHelp {
			t.Fatal("setup: help not shown")
		}
		quits(t, m)
	})

	t.Run("running asks for confirmation", func(t *testing.T) {
		m, _ := newModel("a") // Running
		m = press(m, key('?'))
		m2, cmd := m.Update(ctrlC)
		if cmd != nil {
			t.Fatal("should ask for confirmation, not quit immediately")
		}
		mm := m2.(model)
		if !mm.confirmQuit {
			t.Fatal("confirmQuit should be set")
		}
		if mm.showHelp {
			t.Fatal("help should be cleared when asking to confirm")
		}
	})
}

func TestFollowToggle(t *testing.T) {
	m, _ := newModel("a")
	initial := m.follow
	m = press(m, key('f'))
	if m.follow == initial {
		t.Fatalf("follow did not flip: still %v", m.follow)
	}
	m = press(m, key('f'))
	if m.follow != initial {
		t.Fatalf("follow did not flip back: %v", m.follow)
	}
}

func TestActionKeysIgnoredWhenLogsFocused(t *testing.T) {
	m, f := newModel("a")
	m = press(m, special(tea.KeyEnter)) // focus logs
	if m.focus != panelLogs {
		t.Fatal("setup: not focused on logs")
	}
	m = press(m, key('d'))
	for _, c := range f.calls {
		if c == "stop:a" {
			t.Fatalf("stop should not fire while logs panel is focused: calls %v", f.calls)
		}
	}
}

// TestActionKeysDoNotScrollInfoView guards against the same invisible-
// mutation class f/n/N were already guarded against: with the Info view
// showing, "d" (bound to half-page-down in the logs viewport) must not
// silently scroll the invisible logs viewport, and none of s/d/r should
// dispatch a backend call while there's no process list focus to act on
// behalf of.
func TestActionKeysDoNotScrollInfoView(t *testing.T) {
	m, f := newModel("a")
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("log line %d", i)
	}
	f.logs["a"] = lines
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{})
	m = press(m, special(tea.KeyEnter), key('i')) // focus main panel, switch to Info
	if m.mainView != viewInfo {
		t.Fatal("setup: not in Info view")
	}
	m.follow = false // otherwise refresh() would re-pin YOffset to the bottom regardless
	m.logs.SetYOffset(0)
	before := m.logs.YOffset
	for _, r := range []rune{'s', 'd', 'r'} {
		m2, cmd := m.Update(key(r))
		m = m2.(model)
		if cmd != nil {
			t.Fatalf("key %q dispatched a cmd while Info view held focus", string(r))
		}
	}
	if m.logs.YOffset != before {
		t.Fatalf("logs viewport scrolled while invisible: before=%d after=%d", before, m.logs.YOffset)
	}
	if len(f.calls) != 0 {
		t.Fatalf("backend calls made while Info view held focus: %v", f.calls)
	}
}

func TestSearchMatchesResyncOnRefresh(t *testing.T) {
	m, f := newModel("a")
	f.logs["a"] = []string{"foo", "bar", "foo again"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{}, special(tea.KeyEnter), key('/'), key('f'), key('o'), key('o'), special(tea.KeyEnter))
	if len(m.matches) != 2 || m.matches[0] != 0 || m.matches[1] != 2 {
		t.Fatalf("setup matches %v", m.matches)
	}
	// Simulate the ring buffer evicting the oldest line ("foo" at index 0):
	// every remaining index shifts down by one, and "foo" itself is gone.
	f.logs["a"] = []string{"bar", "foo again", "baz"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{})
	if len(m.matches) != 1 || m.matches[0] != 1 {
		t.Fatalf("matches not resynced to new logLines: %v", m.matches)
	}
}

func TestFollowSurvivesSearchResync(t *testing.T) {
	m, f := newModel("a")
	f.logs["a"] = []string{"foo", "bar"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{}, special(tea.KeyEnter), key('/'), key('f'), key('o'), key('o'), special(tea.KeyEnter))
	if len(m.matches) != 1 || m.follow {
		t.Fatalf("setup: matches=%v follow=%v (committing a matching search should detach follow)", m.matches, m.follow)
	}
	m = press(m, key('f'))
	if !m.follow {
		t.Fatal("setup: f should re-enable follow")
	}
	// A new matching line arrives (LogLine event); the passive resync inside
	// refresh() must recompute matches without touching follow or the
	// viewport (that is jumpToMatch's job, reserved for explicit actions).
	f.logs["a"] = []string{"foo", "bar", "foo again"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{})
	if !m.follow {
		t.Fatal("follow should survive a passive search resync")
	}
	if !m.logs.AtBottom() {
		t.Fatal("viewport should stay at the bottom while follow is on")
	}
	if len(m.matches) != 2 {
		t.Fatalf("matches should still be recomputed by the resync: %v", m.matches)
	}
}

func TestFollowPreservedOnSelectionChangeWithLingeringSearch(t *testing.T) {
	m, f := newModel("a", "b")
	f.logs["a"] = []string{"foo", "bar"}
	// "b" must also have a line matching the lingering search term ("foo"):
	// otherwise computeMatches() finds nothing for "b" regardless of whether
	// the implementation wrongly calls jumpToMatch here, since jumpToMatch's
	// own empty-matches guard silently no-ops either way — masking a
	// regression where the passive resync improperly steals follow.
	f.logs["b"] = []string{"unrelated", "foo in b too"}
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{}, special(tea.KeyEnter), key('/'), key('f'), key('o'), key('o'), special(tea.KeyEnter))
	if m.follow {
		t.Fatal("setup: follow should be false after committing a matching search")
	}
	// Back to the list, select "b": refresh's selection-change branch sets
	// follow=true — the lingering "foo" search term must not undo that.
	m = press(m, special(tea.KeyEsc), key('j'), tickMsg{})
	if !m.follow {
		t.Fatal("follow should be true again after selecting a different process")
	}
}

func TestViewDoesNotPanic(t *testing.T) {
	m, _ := newModel("a", "b")
	for _, msg := range []tea.Msg{key('?'), key('?'), key('+'), special(tea.KeyEnter), key('q')} {
		if v := m.View(); v == "" {
			t.Fatal("empty view")
		}
		m = press(m, msg)
	}
	_ = m.View()
}

func TestViewRendersPanelsAndFooter(t *testing.T) {
	m, _ := newModel("api", "web", "worker")
	v := m.View()
	for _, want := range []string{"api", "web", "worker", "Status", "Processes", "Logs", "help", "quit"} {
		if !strings.Contains(v, want) {
			t.Fatalf("View() missing %q\n---\n%s", want, v)
		}
	}

	m.maximize = true
	m.focus = panelLogs
	v = m.View()
	if strings.Contains(v, "Processes") {
		t.Fatalf("maximized logs view should not contain Processes title\n---\n%s", v)
	}
}

func TestViewNarrowTerminalRendersSinglePanel(t *testing.T) {
	m, _ := newModel("api", "web")
	m = press(m, tea.WindowSizeMsg{Width: 40, Height: 20})
	v := m.View()
	if strings.Contains(v, "Status") {
		t.Fatalf("narrow view should drop the status panel\n---\n%s", v)
	}
	hasList, hasLogs := strings.Contains(v, "Processes"), strings.Contains(v, "Logs:")
	if hasList == hasLogs {
		t.Fatalf("narrow view should show exactly one panel title, got list=%v logs=%v\n---\n%s", hasList, hasLogs, v)
	}
	for i, l := range strings.Split(v, "\n") {
		if w := lipgloss.Width(l); w > 40 {
			t.Fatalf("line %d is %d cells wide, want <= 40: %q", i, w, l)
		}
	}
}

func TestViewSurvivesTinySizes(t *testing.T) {
	m, _ := newModel("a", "b")
	for _, w := range []int{1, 2, 3, 5} {
		for _, h := range []int{1, 2, 3, 5} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic at w=%d h=%d: %v", w, h, r)
					}
				}()
				m2 := press(m, tea.WindowSizeMsg{Width: w, Height: h})
				v := m2.View()
				for i, l := range strings.Split(v, "\n") {
					if lw := lipgloss.Width(l); lw > w {
						t.Fatalf("w=%d h=%d line %d is %d cells wide: %q", w, h, i, lw, l)
					}
				}
			}()
		}
	}
}

// TestLayoutViewportWidthMatchesPane guards layout() against sizing the log
// viewport for the wrong branch of View() (e.g. always the two-column
// formula, even when the narrow single-panel layout is what actually
// renders): the two must agree on which pane the viewport lives in.
func TestLayoutViewportWidthMatchesPane(t *testing.T) {
	for _, w := range []int{30, 40, 50, 59, 60, 120} {
		m, _ := newModel("a")
		m.focus = panelLogs
		m = press(m, tea.WindowSizeMsg{Width: w, Height: 24})

		paneW := w
		if w >= minTwoColWidth {
			paneW -= listWidth(w)
		}
		innerW := paneW - 2 // frame()'s border overhead
		if diff := m.logs.Width - innerW; diff > 2 || diff < -2 {
			t.Errorf("w=%d: viewport width %d, want within 2 of pane inner width %d", w, m.logs.Width, innerW)
		}
	}
}

// TestSearchBoxVisibleWhenLogsFull guards against frame()'s lines[:innerH]
// truncation silently dropping the search input row once the log viewport
// itself already fills the pane (the normal case while follow is on).
func TestSearchBoxVisibleWhenLogsFull(t *testing.T) {
	m, f := newModel("a")
	m = press(m, special(tea.KeyEnter)) // focus logs
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("log line %d", i)
	}
	f.logs["a"] = lines
	m = press(m, eventMsg(proc.Event{Kind: proc.LogLine, Name: "a"}), tickMsg{})
	m = press(m, key('/'), key('h'), key('i'))
	if !m.searching {
		t.Fatal("setup: not searching")
	}
	v := m.View()
	if !strings.Contains(v, m.search.View()) {
		t.Fatalf("search input not visible in View():\n%s", v)
	}
}

// TestFilterBoxVisibleWhenListFull is the listPanel equivalent: once the
// process list itself fills the pane, the filter row must still appear
// without pushing the first process row out of view. Checked structurally
// (which line is the filter row, not a text search over the whole render):
// the title already echoes the typed filter text ("Processes /wor"), so a
// plain strings.Contains(view, filterText) check would pass even when the
// dedicated filter row itself is truncated away.
func TestFilterBoxVisibleWhenListFull(t *testing.T) {
	names := make([]string, 60)
	for i := range names {
		names[i] = fmt.Sprintf("worker-%02d", i)
	}
	m, _ := newModel(names...)
	m = press(m, key('/'), key('w'), key('o'), key('r'))
	if !m.filtering {
		t.Fatal("setup: not filtering")
	}
	if len(m.visible) != len(names) {
		t.Fatalf("setup: filter should still match every name, got %d visible", len(m.visible))
	}
	const h = 20 // innerH=18: less than len(names), forces truncation
	out := m.listPanel(40, h)
	lines := strings.Split(out, "\n")
	if len(lines) != h {
		t.Fatalf("frame() should render exactly h=%d lines, got %d", h, len(lines))
	}
	lastContent := lines[len(lines)-2] // content row just above the bottom border
	if strings.Contains(lastContent, "●") {
		t.Fatalf("last content line is a process row, not the filter box:\n%s", out)
	}
	if !strings.Contains(lastContent, "wor") {
		t.Fatalf("filter row not on the last content line:\n%s", out)
	}
	if !strings.Contains(out, names[0]) {
		t.Fatalf("first process %q not visible:\n%s", names[0], out)
	}
}

func TestCtrlCCancelsConfirmQuit(t *testing.T) {
	m, _ := newModel("a") // Running
	m2, cmd := m.Update(key('q'))
	m = m2.(model)
	if !m.confirmQuit || cmd != nil {
		t.Fatal("q should ask for confirmation")
	}
	m2, cmd = m.Update(special(tea.KeyCtrlC))
	if mm := m2.(model); mm.confirmQuit {
		t.Fatal("ctrl+c should cancel confirmQuit, not re-arm it")
	}
	if cmd != nil {
		t.Fatal("ctrl+c cancelling confirmQuit should not quit")
	}
}

// TestRunErrMapping covers the three shapes bubbletea's Run() actually
// produces around ErrProgramKilled (see runErr's doc comment): only the
// external-context-cancellation wrap (which carries context.Canceled)
// collapses to a clean exit. A recovered panic and a generic eventLoop error
// both keep ErrProgramKilled in their chain too, but must NOT be swallowed.
func TestRunErrMapping(t *testing.T) {
	cases := []struct {
		name string
		in   error
		want error
	}{
		{
			name: "external ctx cancellation",
			in:   fmt.Errorf("%w: %w", tea.ErrProgramKilled, context.Canceled),
			want: context.Canceled,
		},
		{
			name: "recovered panic",
			in:   fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrProgramPanic),
		},
		{
			name: "generic error, unrelated to ErrProgramKilled",
			in:   errors.New("boom"),
		},
		{
			name: "nil",
			in:   nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.want
			if want == nil {
				want = c.in // "returned unchanged" cases carry their own input as the expectation
			}
			if got := runErr(c.in); got != want {
				t.Fatalf("runErr(%v) = %v, want %v", c.in, got, want)
			}
		})
	}
}

// CPU/memory change without any event being emitted, so a quiet process would
// keep whatever the view read when it started. The tick must refresh on a timer
// as well as on a dirty flag.
func TestMetricsRefreshWithoutEvents(t *testing.T) {
	m, f := newModel("a")
	m = press(m, tickMsg{}) // settle the first refresh
	if got := m.procs[0].RSS; got != 0 {
		t.Fatalf("fixture should start at RSS 0, got %d", got)
	}

	// The backend's numbers move, but nothing emits an event.
	f.procs[0].RSS = 128 << 20
	f.procs[0].CPU = 42.5

	m = press(m, tickMsg{}) // too soon: still inside metricsRefresh
	if m.procs[0].RSS != 0 {
		t.Fatalf("refreshed before metricsRefresh elapsed")
	}

	m.lastRefresh = time.Now().Add(-metricsRefresh - time.Millisecond)
	m = press(m, tickMsg{})
	if m.procs[0].RSS != 128<<20 || m.procs[0].CPU != 42.5 {
		t.Fatalf("metrics did not refresh on the timer: rss=%d cpu=%.1f", m.procs[0].RSS, m.procs[0].CPU)
	}
}
