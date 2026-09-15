package proc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

var ErrUnknown = errors.New("unknown process")

// Backend is everything the UI (or a future remote client) needs.
type Backend interface {
	List() []Snapshot
	Logs(name string) []string
	Start(name string) error
	Stop(name string) error
	Restart(name string) error
	StartAll(ctx context.Context) error
	StopAll(ctx context.Context) error
	Subscribe() (<-chan Event, func())
	Close()
}

type Manager struct {
	mu      sync.RWMutex
	procs   map[string]*Process
	order   []string
	waiters map[string]bool // name -> a dependency waiter for it is already pending; see Start
	nlive   int             // count of currently-running waiter goroutines; test-only, guarded by mu

	subMu   sync.Mutex
	subs    map[int]chan Event
	nextSub int

	closed chan struct{}  // closed by Close, so parked waiters exit
	waitWG sync.WaitGroup // every waiter goroutine, drained by Close
}

var _ Backend = (*Manager)(nil)

const subscriberBuffer = 256

func New(cfgs []Config) (*Manager, error) {
	m := &Manager{
		procs:   map[string]*Process{},
		subs:    map[int]chan Event{},
		waiters: map[string]bool{},
		closed:  make(chan struct{}),
	}
	for _, c := range cfgs {
		if _, dup := m.procs[c.Name]; dup {
			return nil, fmt.Errorf("duplicate process %q", c.Name)
		}
		m.procs[c.Name] = newProcess(c, m.emit)
		m.order = append(m.order, c.Name)
	}
	for _, c := range cfgs {
		for _, d := range c.DependsOn {
			if _, ok := m.procs[d]; !ok {
				return nil, fmt.Errorf("%s: depends_on %q does not exist", c.Name, d)
			}
		}
	}
	if cyc := m.findCycle(); cyc != nil {
		return nil, fmt.Errorf("dependency cycle: %s", strings.Join(cyc, " -> "))
	}
	return m, nil
}

// findCycle: DFS with white/grey/black coloring; returns the cycle path or nil.
func (m *Manager) findCycle() []string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var path []string
	var visit func(n string) []string
	visit = func(n string) []string {
		color[n] = grey
		path = append(path, n)
		for _, d := range m.procs[n].cfg.DependsOn {
			switch color[d] {
			case grey:
				for i, p := range path {
					if p == d {
						return append(append([]string{}, path[i:]...), d)
					}
				}
			case white:
				if c := visit(d); c != nil {
					return c
				}
			}
		}
		path = path[:len(path)-1]
		color[n] = black
		return nil
	}
	for _, n := range m.order {
		if color[n] == white {
			if c := visit(n); c != nil {
				return c
			}
		}
	}
	return nil
}

// pendingWaiters returns how many dependency-waiter goroutines (see Start)
// are currently alive. Test-only accessor for the dedup guarantee: distinct
// from len(m.waiters), which counts names, not goroutines, and so could not
// by itself catch a regression that spawned N waiters for the same name.
func (m *Manager) pendingWaiters() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nlive
}

func (m *Manager) get(name string) (*Process, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.procs[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	return p, nil
}

func (m *Manager) List() []Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Snapshot, 0, len(m.order))
	for _, n := range m.order {
		out = append(out, m.procs[n].Snapshot())
	}
	return out
}

func (m *Manager) Logs(name string) []string {
	p, err := m.get(name)
	if err != nil {
		return nil
	}
	return p.Logs()
}

// Start clears any previous user-stop latch and spawns the process. If it has
// dependencies, spawning happens in the background once every dependency's
// current state reaches Running; a racing Stop() wins over that deferred
// spawn.
func (m *Manager) Start(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.userStopped = false
	p.mu.Unlock()
	deps := p.cfg.DependsOn
	if len(deps) == 0 {
		return p.Start()
	}
	m.mu.Lock()
	if m.waiters[name] {
		// A waiter for name is already parked waiting on the same deps (e.g.
		// the user pressed 's' repeatedly while a dependency stayed down):
		// spawning another would leak one goroutine per keypress for no
		// benefit, since they'd all do the same thing.
		m.mu.Unlock()
		return nil
	}
	m.waiters[name] = true
	m.nlive++
	m.mu.Unlock()
	m.waitWG.Add(1)
	// A waiter still parks in waitRunning forever if the dependency is never
	// started, but it is no longer unbounded: m.closed (closed by Close)
	// unparks it, and m.waitWG lets Close wait for that to actually happen.
	go func() {
		defer m.waitWG.Done()
		defer func() {
			m.mu.Lock()
			delete(m.waiters, name)
			m.nlive--
			m.mu.Unlock()
		}()
		for _, d := range deps {
			dp, err := m.get(d)
			if err != nil {
				return
			}
			if !dp.waitRunning(m.closed) {
				return // dependency was stopped by the user, or the manager closed
			}
		}
		p.startIfNotStopped()
	}()
	return nil
}

// Close shuts the Manager down: every dependency waiter parked in Start
// (see its comment) is released and Close blocks until they have all
// actually exited. It does not stop any process itself — call StopAll
// first. Close must be called at most once.
func (m *Manager) Close() {
	close(m.closed)
	m.waitWG.Wait()
}

// depths returns, for every process, the length of its longest chain of
// dependencies (a process with no depends_on is depth 0), plus the largest
// depth in the graph. A dependent is always at a strictly greater depth than
// everything it depends on, so walking depths from max down to 0 visits
// dependents before what they depend on — the ordering StopAll and the
// Stop/Restart cascade both need.
//
// m.procs is written only in New and never mutated afterwards, so this
// lock-free read is safe.
func (m *Manager) depths() (depth map[string]int, maxDepth int) {
	depth = map[string]int{}
	var d func(n string) int
	d = func(n string) int {
		if v, ok := depth[n]; ok {
			return v
		}
		best := 0
		for _, dep := range m.procs[n].cfg.DependsOn {
			if x := d(dep) + 1; x > best {
				best = x
			}
		}
		depth[n] = best
		return best
	}
	for _, n := range m.order {
		if x := d(n); x > maxDepth {
			maxDepth = x
		}
	}
	return depth, maxDepth
}

// stopLevels stops every process named in `set` (nil means everyone),
// deepest dependents first, each depth level in parallel, waiting for a
// whole level to finish before starting the next. Returns ctx.Err() if the
// deadline passes.
func (m *Manager) stopLevels(ctx context.Context, set map[string]bool) error {
	depth, maxDepth := m.depths()
	for lvl := maxDepth; lvl >= 0; lvl-- {
		var wg sync.WaitGroup
		for _, n := range m.order {
			if depth[n] != lvl || (set != nil && !set[n]) {
				continue
			}
			wg.Add(1)
			go func(p *Process) { defer wg.Done(); _ = p.Stop() }(m.procs[n])
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// dependents returns name plus every process that transitively depends on
// it — the set that a stop or restart of name must cascade to.
func (m *Manager) dependents(name string) map[string]bool {
	set := map[string]bool{name: true}
	for changed := true; changed; {
		changed = false
		for _, n := range m.order {
			if set[n] {
				continue
			}
			for _, dep := range m.procs[n].cfg.DependsOn {
				if set[dep] {
					set[n] = true
					changed = true
					break
				}
			}
		}
	}
	return set
}

// Stop stops name and every process that transitively depends on it,
// deepest dependents first, so nothing is left running against a dependency
// that just went away. A process nobody depends on behaves exactly as a
// plain stop. Returns only once every process it stopped is gone.
func (m *Manager) Stop(name string) error {
	if _, err := m.get(name); err != nil {
		return err
	}
	return m.stopLevels(context.Background(), m.dependents(name))
}

// Restart cascade-stops name and its dependents (see Stop), then starts them
// all back up through Manager.Start, whose dependency waiter puts them back
// in the right order for free. Only name's own restart counts as a manual
// restart; the cascaded dependents were stopped and started, not restarted,
// so their Restarts counters are untouched.
//
// If a dependent was already stopped by the user before this call, it comes
// back up anyway — simpler than tracking who stopped what, and acceptable
// per the spec.
func (m *Manager) Restart(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	set := m.dependents(name)
	if err := m.stopLevels(context.Background(), set); err != nil {
		return err
	}
	p.mu.Lock()
	p.restarts++
	p.mu.Unlock()

	// Every member of set still carries the userStopped latch stopLevels just
	// set on it above. m.Start(n) only clears n's own latch, but n's waiter
	// (when n has dependencies) reads its *dependency's* userStopped — so a
	// dependent whose waiter samples its dependency before the loop below
	// reaches that dependency would see waitRunning()==false and strand
	// itself Stopped forever. Clear the whole set up front so no member can
	// observe another member's stale latch.
	for n := range set {
		if pp, err := m.get(n); err == nil {
			pp.mu.Lock()
			pp.userStopped = false
			pp.mu.Unlock()
		}
	}

	// Start in ascending dependency depth, not m.order (config-file order):
	// a dependent started before its dependency just means its waiter parks
	// briefly in waitRunning, but starting in dependency order avoids that
	// wobble entirely and is free to do here since depths() already exists.
	depth, maxDepth := m.depths()
	for lvl := 0; lvl <= maxDepth; lvl++ {
		for _, n := range m.order {
			if depth[n] != lvl || !set[n] {
				continue
			}
			if err := m.Start(n); err != nil {
				return err
			}
		}
	}
	return nil
}

// StartAll starts every process; dependency waits happen inside Start.
func (m *Manager) StartAll(ctx context.Context) error {
	for _, n := range m.order {
		if err := m.Start(n); err != nil {
			return err
		}
	}
	return nil
}

// StopAll stops in reverse dependency depth: dependents first, each depth in
// parallel. Returns ctx.Err() if the deadline passes.
func (m *Manager) StopAll(ctx context.Context) error {
	return m.stopLevels(ctx, nil)
}

func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, subscriberBuffer)
	m.subMu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = ch
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		delete(m.subs, id)
		m.subMu.Unlock()
	}
}

// emit never blocks: a full subscriber drops the event.
func (m *Manager) emit(e Event) {
	m.subMu.Lock()
	defer m.subMu.Unlock()
	for _, ch := range m.subs {
		select {
		case ch <- e:
		default:
		}
	}
}
