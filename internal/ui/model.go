// Package ui is the lazygit-style bubbletea front end over proc.Backend.
package ui

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/minhnhat97kg/procs/internal/proc"
)

type panel int

const (
	panelList panel = iota
	panelLogs
)

// paneView selects what the main panel shows while it holds focus.
type paneView int

const (
	viewLogs paneView = iota
	viewInfo
	viewMetrics
)

type (
	eventMsg proc.Event
	tickMsg  struct{}
)

const refreshEvery = 50 * time.Millisecond

// metricsRefresh is how often the view re-reads the backend even when no event
// arrived. CPU/memory are sampled once a second, so this only has to be fast
// enough not to lag that visibly.
const metricsRefresh = 500 * time.Millisecond

type model struct {
	be         proc.Backend
	configPath string
	// chart selects the Metrics view's chart renderer (config.ChartBraille
	// or config.ChartBlocks); empty behaves as ChartBraille, so zero-value
	// model (existing tests calling New directly) keeps working.
	chart string
	// zoom scales the Metrics charts to the selected process's own peak
	// instead of the machine's capacity; see metricsContent.
	zoom bool

	procs    []proc.Snapshot
	visible  []int    // indexes into procs, in tree row order (or filtered flat order)
	prefixes []string // tree-connector string per row, aligned with visible; "" while filtering
	cursor   int      // index into visible

	// listOffset is the index into visible of the first rendered row: the
	// process list scrolls, it does not just clip. Kept in sync with cursor
	// by clampListOffset, called wherever cursor or visible or the pane size
	// can change (navigate, rebuildRows, layout).
	listOffset int

	focus       panel
	mainView    paneView // Logs, Info, or Metrics, while the main panel holds focus
	maximize    bool
	follow      bool
	dirty       bool
	lastRefresh time.Time

	logs     viewport.Model
	logLines []string // current selection's lines, from the backend on refresh
	selName  string   // process whose logs are loaded

	// history is the current selection's sampled CPU/RSS history, refreshed
	// only while the Metrics view is visible (proc.Backend.History is one
	// more backend call per refresh, not worth paying for every tick when
	// nobody is looking at it).
	history []proc.Sample
	// cores is the current selection's per-core CPU breakdown, refreshed on
	// the same terms as history: one more backend call, only while the
	// Metrics view is visible, for the selected process only. On the
	// Manager side that is a read of one process's threads (see
	// sampler.coreCPU), which is why it must not be asked for per tick.
	cores []proc.CoreLoad

	filter    textinput.Model
	filtering bool
	search    textinput.Model
	searching bool
	matches   []int
	matchIdx  int

	showHelp    bool
	confirmQuit bool
	w, h        int

	events <-chan proc.Event
	unsub  func()
}

func New(be proc.Backend, configPath string) model {
	f := textinput.New()
	f.Prompt = "/"
	s := textinput.New()
	s.Prompt = "/"
	ch, unsub := be.Subscribe()
	return model{
		be: be, configPath: configPath,
		follow: true, dirty: true,
		logs:   viewport.New(0, 0),
		filter: f, search: s,
		events: ch, unsub: unsub,
	}
}

// Run blocks until the user quits or ctx is cancelled. chart is the Metrics
// view's chart renderer (config.ChartBraille or config.ChartBlocks).
func Run(ctx context.Context, be proc.Backend, configPath, chart string) error {
	// Both host scales come from the backend, not from this process: with
	// `procs attach` the TUI can be on a different machine from the daemon
	// that owns the processes. Set here rather than in New so a test
	// constructing a model keeps whatever it stubbed.
	useHostInfo(be.Host())
	m := New(be, configPath)
	m.chart = chart
	defer m.unsub()
	// WithoutSignals: bubbletea's own SIGINT/SIGTERM handler would otherwise
	// race procs' signalContext (main.go) for the same signal. If our
	// ctx-cancel path wins, eventLoop returns via ctx.Done() while
	// bubbletea's handler is still parked sending InterruptMsg/QuitMsg into
	// the unbuffered msgs channel, and Program.Run's shutdown() deadlocks
	// forever in sync.WaitGroup.Wait — Run never returns, cmdUp's deferred
	// StopAll never fires, and every child process (plus the terminal's
	// altscreen/raw mode) is left behind. procs' own signal handling
	// (cmd/procs/main.go's signalContext) is the single shutdown path.
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx), tea.WithoutSignals()).Run()
	return runErr(err)
}

// runErr maps bubbletea's Run error onto procs' convention: a shutdown
// driven by our own context (cmd/procs's signalContext, cancelled on
// SIGINT/SIGTERM) is a clean exit; everything else keeps its own error so
// cmd/procs's exitCode still exits non-zero for it.
//
// bubbletea (tea.go's Run, v1.3.10) wraps ErrProgramKilled around three
// different causes, and only one of them also wraps context.Canceled:
//   - external-context cancellation wraps the context's own Err(), which is
//     context.Canceled for a cancel func — what signal.NotifyContext uses;
//   - a recovered panic wraps ErrProgramPanic instead;
//   - a generic eventLoop error wraps that original error instead.
//
// So checking specifically for context.Canceled (not just "ctx is done",
// which stays true for the rest of the process's life once a signal lands,
// including throughout the whole stop_grace drain — long enough for an
// unrelated panic to race it) is what tells "our context caused this" apart
// from "something else killed the program and merely happened to wrap the
// same sentinel". A panic or other internal error must keep its real error,
// not be silently swallowed into exit 0.
func runErr(err error) error {
	if errors.Is(err, tea.ErrProgramKilled) && errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return err
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.waitEvent(), tick())
}

func (m model) waitEvent() tea.Cmd {
	ch := m.events
	return func() tea.Msg {
		e, ok := <-ch
		if !ok {
			return nil
		}
		return eventMsg(e)
	}
}

func tick() tea.Cmd { return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} }) }

func (m model) selected() (proc.Snapshot, bool) {
	if len(m.visible) == 0 || m.cursor >= len(m.visible) {
		return proc.Snapshot{}, false
	}
	return m.procs[m.visible[m.cursor]], true
}

func (m model) anyRunning() bool {
	for _, p := range m.procs {
		if p.State == proc.Running || p.State == proc.Starting {
			return true
		}
	}
	return false
}

// refresh pulls fresh state and logs from the backend (single source of truth).
func (m *model) refresh() {
	m.procs = m.be.List()
	m.rebuildRows()
	if sel, ok := m.selected(); ok {
		lines := m.be.Logs(sel.Name)
		if sel.Name != m.selName {
			m.selName = sel.Name
			m.matches, m.matchIdx = nil, 0
			m.follow = true
		}
		m.logLines = lines
		// logLines stays plain: computeMatches indexes into it, and a
		// search must not have to see past escape sequences. Only the
		// viewport gets the coloured copy.
		m.logs.SetContent(strings.Join(colorLogLines(lines), "\n"))
		if m.follow {
			m.logs.GotoBottom()
		}
	} else {
		m.selName, m.logLines = "", nil
		m.logs.SetContent("")
	}
	if m.mainView == viewMetrics {
		if sel, ok := m.selected(); ok {
			m.history = m.be.History(sel.Name)
			m.cores = m.be.CoreCPU(sel.Name)
		} else {
			m.history, m.cores = nil, nil
		}
	}
	if m.search.Value() != "" {
		// logLines shifted (ring buffer eviction, new lines) since the last
		// search: matches are indexes into the old logLines, so they must be
		// recomputed. This is a passive resync, not a user-driven jump: it
		// must NOT call jumpToMatch (which sets follow=false and moves the
		// viewport) — that would silently steal follow back on every dirty
		// tick while a search term merely lingers in the box. Keep the old
		// matchIdx when it is still a valid index into the new matches,
		// else fall back to 0.
		m.computeMatches()
		if m.matchIdx >= len(m.matches) {
			m.matchIdx = 0
		}
	}
	m.dirty = false
	m.lastRefresh = time.Now()
}

// rebuildRows recomputes visible and prefixes from procs and the current
// filter. With no filter, rows are the depends_on tree (buildTree); a
// process name is usually its own dependents' parent too, so filtering by
// name typically removes parents and leaves an incomplete tree — drawing
// half a tree reads worse than a flat list, so a filter falls back to one
// (matches only, config order, empty prefixes) and the tree returns once the
// filter clears.
func (m *model) rebuildRows() {
	q := strings.ToLower(m.filter.Value())
	if q == "" {
		m.visible, m.prefixes = buildTree(m.procs)
	} else {
		m.visible, m.prefixes = nil, nil
		for i, p := range m.procs {
			if strings.Contains(strings.ToLower(p.Name), q) {
				m.visible = append(m.visible, i)
				m.prefixes = append(m.prefixes, "")
			}
		}
	}
	if m.cursor >= len(m.visible) {
		m.cursor = max(0, len(m.visible)-1)
	}
	m.clampListOffset()
}

// listPaneHeight is the height View() actually hands listPanel, mirroring
// its three-way maximize/narrow/two-column branch (see layout()'s own
// comment on the same duplication) — needed here too so the scroll offset
// that keeps the cursor visible matches what listPanel will render.
func (m model) listPaneHeight() int {
	bodyH := m.h - 1 // footer line
	switch {
	case m.maximize, m.w < minTwoColWidth:
		return bodyH
	default:
		if !statusFits(bodyH) {
			return bodyH // the Status panel is dropped, see View()
		}
		return bodyH - statusPanelH
	}
}

// listMaxRowsFor is the process-row budget for a list pane of height h,
// after the frame border and (if the filter box is showing) its two lines.
// Floored at 1: even a one-row (or shorter) pane must still show the
// cursor's own row.
func (m model) listMaxRowsFor(h int) int {
	maxRows := max(1, h-2)
	if m.filtering || m.filter.Value() != "" {
		maxRows -= 2
	}
	return max(1, maxRows)
}

// listMaxRows is listMaxRowsFor at the pane height View() will actually use.
func (m model) listMaxRows() int { return m.listMaxRowsFor(m.listPaneHeight()) }

// clampListOffset keeps listOffset in bounds and keeps cursor inside the
// visible window, scrolling by the minimum amount needed to do so (not
// re-centering on every move) — the standard "scroll only when the cursor
// would leave the window" behaviour.
func (m *model) clampListOffset() {
	maxRows := m.listMaxRows()
	if m.cursor < m.listOffset {
		m.listOffset = m.cursor
	}
	if m.cursor >= m.listOffset+maxRows {
		m.listOffset = m.cursor - maxRows + 1
	}
	if maxOffset := len(m.visible) - maxRows; m.listOffset > maxOffset {
		m.listOffset = maxOffset
	}
	if m.listOffset < 0 {
		m.listOffset = 0
	}
}

// computeMatches recomputes m.matches against the current logLines for the
// active search term. Passive: it does not touch m.matchIdx, m.follow, or
// the viewport — callers decide whether and how to jump.
func (m *model) computeMatches() {
	q := strings.ToLower(m.search.Value())
	m.matches = nil
	if q == "" {
		return
	}
	for i, l := range m.logLines {
		if strings.Contains(strings.ToLower(l), q) {
			m.matches = append(m.matches, i)
		}
	}
}

// runSearch is the explicit, user-driven search (committing the search box,
// or landing on a fresh selection's logs): it resets to the first match and
// jumps the viewport there, detaching follow.
func (m *model) runSearch() {
	m.matchIdx = 0
	m.computeMatches()
	m.jumpToMatch()
}

func (m *model) jumpToMatch() {
	if len(m.matches) == 0 {
		return
	}
	m.follow = false
	m.logs.SetYOffset(max(0, m.matches[m.matchIdx]-m.logs.Height/2))
}

// layout sizes the log viewport to match the pane View() will actually
// render it into. It must mirror View()'s three-way branch (maximize /
// narrow single-panel / two-column) exactly, or the viewport is measured for
// a pane it never appears in.
func (m *model) layout() {
	// borders + footer + the main pane's tab strip, which mainPanel emits as
	// the first content line — without counting it the viewport is one line
	// too tall and frame()'s truncation drops the last row, which is the
	// search box exactly when it is open.
	logH := m.h - 4
	var logW int
	switch {
	case m.maximize, m.w < minTwoColWidth:
		// Single full-width panel, whichever is focused (see View).
		logW = m.w - 2
	default:
		lw := listWidth(m.w)
		logW = m.w - lw - 4
	}
	if m.searching {
		// Reserve the search box's line so frame()'s innerH truncation
		// doesn't drop it (see logsPanel in view.go).
		logH--
	}
	m.logs.Width, m.logs.Height = max(1, logW), max(1, logH)
	m.clampListOffset() // the list pane's height may also have changed
}

// listWidth is the left column width: a third of the screen, at least 28.
func listWidth(w int) int { return max(28, w/3) }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		return m, nil

	case eventMsg:
		m.dirty = true
		return m, m.waitEvent()

	case tickMsg:
		// Events only fire for log lines and state changes, but CPU/memory
		// change on their own — a quiet process (no output, no state change)
		// would otherwise show whatever it read the moment it started. Refresh
		// on a timer too, at the sampler's own cadence.
		if m.dirty || time.Since(m.lastRefresh) >= metricsRefresh {
			m.refresh()
		}
		return m, tick()

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	// confirmQuit takes priority even over ctrl+c: a second ctrl+c while the
	// prompt is up must cancel it like any other non-"y" key, not re-arm it
	// and swallow the keystroke.
	if m.confirmQuit {
		switch k.String() {
		case "y", "Y", "enter":
			return m, tea.Quit
		default:
			m.confirmQuit = false
		}
		return m, nil
	}

	// ctrl+c always quits (with confirmation if something is running),
	// overriding any other modal input state — it is never a character a
	// textinput needs, unlike "q" or "esc" which filtering/searching must
	// see first.
	if k.Type == tea.KeyCtrlC {
		wasSearching := m.searching
		m.filtering, m.searching, m.showHelp = false, false, false
		if wasSearching {
			m.layout()
		}
		if m.anyRunning() {
			m.confirmQuit = true
			return m, nil
		}
		return m, tea.Quit
	}

	// modal states next
	switch {
	case m.showHelp:
		m.showHelp = false
		return m, nil
	case m.filtering:
		return m.updateFilterInput(k)
	case m.searching:
		return m.updateSearchInput(k)
	}

	switch k.String() {
	case "q":
		if m.anyRunning() {
			m.confirmQuit = true
			return m, nil
		}
		return m, tea.Quit
	case "?":
		m.showHelp = true
	case "+":
		m.maximize = !m.maximize
		m.layout()
	case "tab":
		if m.focus == panelList {
			m.focus = panelLogs
		} else {
			m.focus = panelList
		}
	case "enter":
		m.focus = panelLogs
	case "esc":
		if m.focus == panelLogs {
			m.focus = panelList
		} else if m.filter.Value() != "" {
			m.filter.SetValue("")
			m.rebuildRows()
			m.dirty = true
		}
	case "s", "d", "r":
		if m.focus == panelLogs && m.mainView != viewLogs {
			break // navigate's fallthrough would scroll the invisible logs viewport; same guard as f/n/N
		}
		if m.focus != panelList {
			return m.navigate(k)
		}
		if sel, ok := m.selected(); ok {
			return m, m.dispatchAction(k.String(), sel.Name)
		}
	case "1", "2", "3":
		// Jump straight to a tab. Deliberately not gated on focus: the strip
		// is on screen whichever panel is focused, so a key that visibly does
		// nothing from the list is a trap. Neither digit is bound elsewhere.
		m.mainView = paneView(k.String()[0] - '1')
		m.dirty = true

	case "z":
		// Metrics only: swap the charts between the host's full capacity and
		// the selected process's own peak. Gated on the view (unlike the tab
		// keys) because it has no meaning outside it, and "z" is free in
		// every other context.
		if m.mainView == viewMetrics {
			m.zoom = !m.zoom
			m.dirty = true
		}

	case "i":
		// Cycles Logs -> Info -> Metrics -> Logs. Like the digits above this
		// is not gated on focus: the tab strip is visible from the list too,
		// and a visible control whose key silently does nothing is worse than
		// no control. Tab keeps meaning "toggle focus" everywhere.
		switch m.mainView {
		case viewLogs:
			m.mainView = viewInfo
		case viewInfo:
			m.mainView = viewMetrics
		default:
			m.mainView = viewLogs
		}
		m.dirty = true

	case "f":
		if m.focus == panelLogs && m.mainView != viewLogs {
			break // follow is a Logs-only concept
		}
		m.follow = !m.follow
		if m.follow {
			m.logs.GotoBottom()
		}
	case "/":
		if m.focus == panelList {
			m.filtering = true
			m.filter.Focus()
		} else if m.mainView == viewLogs {
			m.searching = true
			m.search.Focus()
			m.layout() // shrink the viewport by one line for the search box
		}
		// else: Info view has nothing to search.
	case "n", "N":
		if m.focus == panelLogs && m.mainView != viewLogs {
			break // match navigation is a Logs-only concept
		}
		if len(m.matches) > 0 {
			if k.String() == "n" {
				m.matchIdx = (m.matchIdx + 1) % len(m.matches)
			} else {
				m.matchIdx = (m.matchIdx - 1 + len(m.matches)) % len(m.matches)
			}
			m.jumpToMatch()
		}
	default:
		return m.navigate(k)
	}
	return m, nil
}

// dispatchAction runs a Start/Stop/Restart call on the backend as a tea.Cmd
// instead of inline: Stop's cascade now waits (with no deadline) on every
// dependency level, and Restart cascade-stops before it starts back up, so
// calling either synchronously inside Update would freeze the whole TUI —
// no repaint, no way to cancel — for as long as the cascade takes. Returning
// it as a tea.Cmd lets Update return immediately; bubbletea runs the call in
// its own goroutine and the result (state changes) still reaches the UI
// through the normal event stream + tick refresh, same as any other change.
func (m model) dispatchAction(key, name string) tea.Cmd {
	be := m.be
	return func() tea.Msg {
		var err error
		switch key {
		case "s":
			err = be.Start(name)
		case "d":
			err = be.Stop(name)
		case "r":
			err = be.Restart(name)
		}
		_ = err // surfaced via state change; nothing else to do in v1
		return nil
	}
}

func (m model) navigate(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.focus == panelList {
		switch k.String() {
		case "j", "down":
			if m.cursor < len(m.visible)-1 {
				m.cursor++
				m.dirty = true
			}
		case "k", "up":
			if m.cursor > 0 {
				m.cursor--
				m.dirty = true
			}
		case "g", "home":
			m.cursor = 0
			m.dirty = true
		case "G", "end":
			m.cursor = max(0, len(m.visible)-1)
			m.dirty = true
		}
		m.clampListOffset()
		return m, nil
	}
	// logs panel: scrolling detaches follow
	switch k.String() {
	case "j", "down", "k", "up", "pgup", "pgdown", "g", "G", "home", "end", "ctrl+u", "ctrl+d":
		m.follow = false
	}
	var cmd tea.Cmd
	m.logs, cmd = m.logs.Update(k)
	return m, cmd
}

func (m model) updateFilterInput(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.filter.SetValue("")
		m.filtering = false
		m.filter.Blur()
		m.rebuildRows()
		return m, nil
	case "enter":
		m.filtering = false
		m.filter.Blur()
		return m, nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(k)
	m.rebuildRows()
	return m, cmd
}

func (m model) updateSearchInput(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.search.SetValue("")
		m.searching = false
		m.search.Blur()
		m.matches = nil
		m.layout() // give the reserved line back to the viewport
		return m, nil
	case "enter":
		m.searching = false
		m.search.Blur()
		m.layout() // give the reserved line back to the viewport
		m.runSearch()
		return m, nil
	}
	var cmd tea.Cmd
	m.search, cmd = m.search.Update(k)
	return m, cmd
}
