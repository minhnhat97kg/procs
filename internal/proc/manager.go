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
	// History returns a copy of the named process's sampled CPU/RSS history,
	// oldest first, for the Metrics view; nil for an unknown process. Kept
	// off Snapshot deliberately — see Sample's doc comment.
	History(name string) []Sample
	// CoreCPU decomposes the named process's current CPU across the cores
	// its threads last ran on, busiest first, zero-CPU cores omitted; nil
	// for an unknown or not-running process, and nil on the first call for
	// a process (a rate needs two samples). Computed on demand for one
	// process — see sampler.coreCPU.
	CoreCPU(name string) []CoreLoad
	// Host describes the machine the processes run on — the denominator for
	// every "share of this box" figure the UI draws. See HostInfo.
	Host() HostInfo
	Start(name string) error
	Stop(name string) error
	Restart(name string) error
	StartAll(ctx context.Context) error
	StopAll(ctx context.Context) error
	Subscribe() (<-chan Event, func())
	Close()
}

type Manager struct {
	mu        sync.RWMutex
	procs     map[string]*Process
	order     []string
	waiters   map[string]bool   // name -> a dependency waiter for it is already pending; see startOne
	waiterGen map[string]uint64 // name -> rearm generation for its pending waiter; see startOne
	nlive     int               // count of currently-running waiter goroutines, guarded by mu; backs the
	// dedup invariant pendingWaiters() asserts (see TestStartDoesNotStackWaiters) — not read by any
	// production decision, but not disposable scaffolding either.

	subMu   sync.Mutex
	subs    map[int]chan Event
	nextSub int

	closed    chan struct{}  // closed by Close, so parked waiters (and the sampler) exit; also checked by startOne, under mu, to refuse spawning a new one after Close
	closeOnce sync.Once      // Close may be called more than once; close(closed) may not
	waitWG    sync.WaitGroup // every long-lived goroutine Manager owns — dependency waiters and the sampler — drained by Close

	// testBeforeWaiterExit, when set, is called by a waiter goroutine (see
	// startOne) right before it decides whether to rearm or actually exit —
	// i.e. exactly the otherwise sub-microsecond window
	// TestStartDuringWaiterExitIsNotSwallowed needs to land a concurrent
	// Start in deterministically. Nil in production; never touched outside
	// tests in this package.
	testBeforeWaiterExit func(name string)
	// testBeforeSetStart, when set, is called by startSet (Start's and
	// Restart's shared cascade-up-a-set helper) right before it starts each
	// member — the hook TestRestartToleratesAlreadyStartingMember uses to
	// deterministically win a race against that call for one member. Nil in
	// production.
	testBeforeSetStart func(name string)

	// sampler is the Manager-owned /proc scanner (see sampler.go), kept so
	// CoreCPU can ask it for the pid set the last tick attributed to a
	// process. Written once in New, never reassigned.
	sampler *sampler
}

var _ Backend = (*Manager)(nil)

const subscriberBuffer = 256

func New(cfgs []Config) (*Manager, error) {
	m := &Manager{
		procs:     map[string]*Process{},
		subs:      map[int]chan Event{},
		waiters:   map[string]bool{},
		waiterGen: map[string]uint64{},
		closed:    make(chan struct{}),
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
			target, ok := m.procs[d.Name]
			if !ok {
				return nil, fmt.Errorf("%s: depends_on %q does not exist", c.Name, d.Name)
			}
			// A "healthy" condition on a probe-less dependency would
			// silently mean "running" — the user would believe they have a
			// guarantee they do not. Reject it at load instead, naming both
			// processes.
			if d.Condition == DepHealthy && target.cfg.Probe == nil {
				return nil, fmt.Errorf("%s: depends_on %q with condition healthy, but %q has no ready probe", c.Name, d.Name, d.Name)
			}
		}
	}
	if cyc := m.findCycle(); cyc != nil {
		return nil, fmt.Errorf("dependency cycle: %s", strings.Join(cyc, " -> "))
	}
	// The sampler is owned by Manager, not by any one Process: it scans the
	// whole of /proc once per tick and attributes results to every tracked
	// process by pgid (see sampler.go). Started here, stopped in Close via
	// the same closed/waitWG pair every other Manager-owned goroutine uses.
	m.waitWG.Add(1)
	m.sampler = newSampler(m)
	go m.sampler.run()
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
		for _, dep := range m.procs[n].cfg.DependsOn {
			d := dep.Name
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

// pendingWaiters returns how many dependency-waiter goroutines (see startOne)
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

func (m *Manager) History(name string) []Sample {
	p, err := m.get(name)
	if err != nil {
		return nil
	}
	return p.History()
}

// CoreCPU decomposes name's CPU across cores. See Backend.CoreCPU and
// sampler.coreCPU; the sampler's lock is a leaf taken here with nothing
// else held, so this cannot invert against m.mu.
func (m *Manager) CoreCPU(name string) []CoreLoad {
	if _, err := m.get(name); err != nil {
		return nil
	}
	return m.sampler.coreCPU(name)
}

// Start brings name up along with every process it (transitively) depends on
// that isn't already up — symmetric with Stop/Restart's downward cascade to
// dependents, and the same thing `docker compose up <service>` does: press
// 's' on a leaf whose dependency is down, and the dependency comes up too,
// not just the leaf silently doing nothing. See startSet/dependencies.
//
// This does not apply to the automatic restart path: scheduleRestart's
// time.AfterFunc calls Process.startIfNotStopped directly, never through
// the Manager, so a crash-restart only ever affects the one process that
// crashed — it does not go through Start and does not cascade.
func (m *Manager) Start(name string) error {
	if _, err := m.get(name); err != nil {
		return err
	}
	// skipSatisfied: only Start's upward cascade may leave an
	// already-finished one-shot dependency alone (see skipStart). Restart's
	// downward cascade always re-runs every member — restarting a
	// dependency directly is the user asking, not something to second-guess.
	m.startSet(m.dependencies(name), true)
	return nil
}

// startSet clears userStopped for every member of set, then starts each one
// in ascending dependency depth (dependencies before dependents) via
// startOne. Shared by Start (set = name's upward dependency closure) and
// Restart (set = name's downward dependent closure, already stopped by the
// time this runs).
//
// skipSatisfied, when true, leaves a member alone instead of starting it if
// every one of its requesters within set imposes a completion condition
// (DepCompleted/DepCompletedSuccessfully) that the member already satisfies
// right now — an already-finished one-shot must not be re-run just because
// something that depends on it is starting (see skipStart). Restart passes
// false: it is an explicit ask to re-run everything in its cascade,
// including a one-shot dependency.
func (m *Manager) startSet(set map[string]bool, skipSatisfied bool) {
	// Every member of set may still carry a userStopped latch (Restart just
	// set one via stopLevels; a member could also have been independently
	// user-stopped earlier). Clear the whole set up front: a dependent's
	// waiter (spawned below) reads its *dependency's* userStopped, so
	// clearing member-by-member interleaved with starting could let a
	// dependent's waiter sample a not-yet-cleared dependency and strand
	// itself — the Critical-1 bug. See startOne.
	for n := range set {
		if p, err := m.get(n); err == nil {
			p.mu.Lock()
			p.userStopped = false
			p.mu.Unlock()
		}
	}
	depth, maxDepth := m.depths()
	for lvl := 0; lvl <= maxDepth; lvl++ {
		for _, n := range m.order {
			if depth[n] != lvl || !set[n] {
				continue
			}
			if skipSatisfied && m.skipStart(n, set) {
				continue
			}
			if m.testBeforeSetStart != nil {
				m.testBeforeSetStart(n)
			}
			// Errors here are tolerated, not fatal: a scheduled restart
			// (scheduleRestart's time.AfterFunc, for a restart:always/
			// on-failure member) can fire between the userStopped-clear
			// above and this call and beat it to Starting, in which case
			// startOne(n) (via p.Start()) returns "already Starting" —
			// that member is already coming back up on its own, which is
			// fine; aborting the whole loop over it would strand every
			// member after n in the set, the Critical-1 symptom by another
			// route.
			_ = m.startOne(n)
		}
	}
}

// dependencyConditions returns the condition every member of set that
// directly depends on name imposes on it — e.g. if two members in set each
// depend on "build" with completed_successfully, this returns
// [DepCompletedSuccessfully, DepCompletedSuccessfully]. Empty when nothing in
// set names it, which is always true of name's own Start target (a cycle
// would be required for anything in its own upward closure to depend back on
// it, and New rejects cycles).
func (m *Manager) dependencyConditions(name string, set map[string]bool) []Condition {
	var conds []Condition
	for n := range set {
		for _, d := range m.procs[n].cfg.DependsOn {
			if d.Name == name {
				conds = append(conds, d.Condition)
			}
		}
	}
	return conds
}

// skipStart reports whether n should be left alone rather than started, as
// part of starting set: every requester of n within set must want a
// completion condition (DepRunning always forces a start attempt — a
// Stopped/Failed process is not running, no matter how the graph got here),
// and n must already be in a state that satisfies every one of them. A
// requester-free n (nothing in set depends on it — true of the Start target
// itself, and of any member with no dependents in this cascade) is never
// skipped.
func (m *Manager) skipStart(n string, set map[string]bool) bool {
	conds := m.dependencyConditions(n, set)
	if len(conds) == 0 {
		return false
	}
	p, err := m.get(n)
	if err != nil {
		return false
	}
	p.mu.Lock()
	state, exit, stopped := p.state, p.exit, p.userStopped
	p.mu.Unlock()
	if !(state == Stopped || state == Failed) {
		return false // never run, or still live: cannot satisfy a completion condition yet
	}
	if !terminalIsFinal(p.cfg.Restart, stopped, state) {
		return false // a restart is already coming (restart:always/on-failure); this terminal state isn't the final word
	}
	for _, c := range conds {
		switch c {
		case DepCompleted:
			if !(state == Stopped || state == Failed) {
				return false
			}
		case DepCompletedSuccessfully:
			if !(state == Stopped && exit == 0) {
				return false
			}
		default: // DepRunning
			// Known simplification: if n has two requesters in set, one
			// wanting DepRunning and another a completion condition n
			// already satisfies, this still starts n to serve the
			// DepRunning requester — even though the completion requester
			// would have preferred it left alone. Not special-cased: no
			// real config sensibly depends on the same one-shot both ways,
			// and DepRunning must always win when it's in the mix at all.
			return false
		}
	}
	return true
}

// startOne spawns name's own process once its own (immediate) dependencies
// are Running, deduplicating a concurrent request for the same name. It
// clears name's own userStopped latch (redundant but harmless when called
// via startSet, which already cleared the whole set — startOne stays
// correct as a standalone entry point too, as the tests that call it
// directly rely on). It does not cascade to name's dependencies itself;
// startSet does that for the whole set being brought up.
func (m *Manager) startOne(name string) error {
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
	select {
	case <-m.closed:
		// The Manager is shutting down: refuse to spawn a new waiter that
		// Close's own Wait() may already be past waiting for (see Close).
		m.mu.Unlock()
		return nil
	default:
	}
	if m.waiters[name] {
		// A waiter for name is already pending. It may already be on its way
		// out — e.g. its dependency was just stopped, waitRunning has
		// already returned false, and it is about to delete itself from
		// m.waiters — in which case a plain "already pending, do nothing"
		// would silently swallow this Start (see
		// TestStartDuringWaiterExitIsNotSwallowed: this is exactly what
		// startSet does to a down dependency: clear latches, then start
		// every member, including the one whose waiter is mid-exit). Bumping
		// the generation instead means the exiting waiter (which re-checks
		// it right before deleting itself) rearms and retries instead of
		// exiting, so this request is never lost.
		m.waiterGen[name]++
		m.mu.Unlock()
		return nil
	}
	m.waiters[name] = true
	gen := m.waiterGen[name]
	m.nlive++
	// Add happens inside the same critical section as the closed-check
	// above and Close's close(m.closed): either this runs first (Close then
	// sees the pending Add before it Waits) or Close's close-and-unlock runs
	// first (this then sees m.closed and returns above, never reaching
	// Add) — never both racing Add against an already-returned Wait.
	m.waitWG.Add(1)
	m.mu.Unlock()
	// A waiter still parks in waitRunning forever if the dependency is never
	// started, but it is no longer unbounded: m.closed (closed by Close)
	// unparks it, and m.waitWG lets Close wait for that to actually happen.
	go func() {
		defer m.waitWG.Done()
		for {
			ok := true
			for _, d := range deps {
				dp, err := m.get(d.Name)
				if err != nil {
					ok = false
					break
				}
				p.setWaitingOn(d.Name)
				satisfied, unmet := dp.waitFor(d.Condition, m.closed)
				if !satisfied {
					ok = false // dependency was stopped by the user, the manager closed, or (unmet != "") permanently unsatisfiable
					if unmet != "" {
						// The single worst failure mode here is a process
						// that silently never starts: a completed_successfully
						// dependency that ended up Failed can never satisfy
						// that condition, so say so in the dependent's own
						// log rather than leaving it parked with no
						// explanation (the same channel a spawn failure
						// uses — see Process.logf).
						p.logf("procs: %s", unmet)
					}
					break
				}
			}
			p.setWaitingOn("")
			if ok {
				p.startIfNotStopped()
			}
			if m.testBeforeWaiterExit != nil {
				m.testBeforeWaiterExit(name)
			}
			m.mu.Lock()
			if m.waiterGen[name] != gen {
				// A Start for name arrived while we were finishing up (see
				// the dedup comment above) and bumped the generation instead
				// of being lost. Re-run rather than exiting.
				gen = m.waiterGen[name]
				m.mu.Unlock()
				continue
			}
			delete(m.waiters, name)
			delete(m.waiterGen, name)
			m.nlive--
			m.mu.Unlock()
			return
		}
	}()
	return nil
}

// Close shuts the Manager down: every dependency waiter parked in startOne
// (see its comment) is released and Close blocks until they have all
// actually exited. It does not stop any process itself — call StopAll
// first. Safe to call more than once (e.g. from more than one deferred
// shutdown path).
//
// close(m.closed) happens under m.mu, the same lock startOne holds across
// its own closed-check and waitWG.Add — see startOne's comment on why that
// ordering is what keeps Add from ever racing a Wait that has already
// returned (classic WaitGroup misuse otherwise: Add and Wait must not run
// concurrently when the counter could be observed at zero).
func (m *Manager) Close() {
	m.mu.Lock()
	m.closeOnce.Do(func() { close(m.closed) })
	m.mu.Unlock()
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
			if x := d(dep.Name) + 1; x > best {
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

// closure computes name plus every process reachable by repeatedly following
// children(n) from name — dependents and dependencies are the same shape of
// problem in opposite directions, so they share this one traversal.
func closure(name string, children func(n string) []string) map[string]bool {
	set := map[string]bool{name: true}
	var visit func(n string)
	visit = func(n string) {
		for _, c := range children(n) {
			if !set[c] {
				set[c] = true
				visit(c)
			}
		}
	}
	visit(name)
	return set
}

// reverseDeps returns, for every process, the processes that directly
// depend on it — the mirror of cfg.DependsOn, computed once per call since
// dependents() is called from user actions, not a hot loop.
func (m *Manager) reverseDeps() map[string][]string {
	rev := map[string][]string{}
	for _, n := range m.order {
		for _, d := range m.procs[n].cfg.DependsOn {
			rev[d.Name] = append(rev[d.Name], n)
		}
	}
	return rev
}

// dependents returns name plus every process that transitively depends on
// it — the set that a Stop or Restart of name must cascade down to.
func (m *Manager) dependents(name string) map[string]bool {
	rev := m.reverseDeps()
	return closure(name, func(n string) []string { return rev[n] })
}

// dependencies returns name plus every process it transitively depends on —
// the set a Start of name must cascade up to, mirroring dependents' downward
// direction. Cycle-free by construction: New rejects dependency cycles.
func (m *Manager) dependencies(name string) map[string]bool {
	return closure(name, func(n string) []string { return DependencyNames(m.procs[n].cfg.DependsOn) })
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
// all back up via startSet, in ascending dependency depth. Only name's own
// restart counts as a manual restart; the cascaded dependents were stopped
// and started, not restarted, so their Restarts counters are untouched.
//
// If a dependent was already stopped by the user before this call, it comes
// back up anyway — simpler than tracking who stopped what, and acceptable
// per the spec.
//
// This also re-arms name's max_restarts budget (p.consecutive): the user is
// explicitly asking for another try, so a process that had already given up
// automatically retrying gets a fresh count.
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
	p.consecutive = 0
	p.mu.Unlock()

	m.startSet(set, false)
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

// StartOnly, StopOnly and RestartOnly are the `--only` forms of Start/Stop/
// Restart: they act on exactly one process and cascade nowhere. Not part of
// Backend — the UI has no key for them; only the CLI (and the daemon
// protocol that carries it) asks for them.
//
// They also bypass the depends_on *gate*, not just the cascade: `procs
// restart --only web` while db is down means "just this one, now", so it
// spawns immediately rather than parking a waiter on a dependency the user
// explicitly declined to bring up.
func (m *Manager) StartOnly(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	return p.Start()
}

func (m *Manager) StopOnly(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	return p.Stop()
}

// RestartOnly counts a manual restart and re-arms the max_restarts budget,
// exactly as Restart does for its target — the difference is only the
// missing cascade.
func (m *Manager) RestartOnly(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	if err := p.Stop(); err != nil {
		return err
	}
	p.mu.Lock()
	p.restarts++
	p.consecutive = 0
	p.mu.Unlock()
	return p.Start()
}
