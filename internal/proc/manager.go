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
}

type Manager struct {
	mu    sync.RWMutex
	procs map[string]*Process
	order []string

	subMu   sync.Mutex
	subs    map[int]chan Event
	nextSub int
}

var _ Backend = (*Manager)(nil)

const subscriberBuffer = 256

func New(cfgs []Config) (*Manager, error) {
	m := &Manager{procs: map[string]*Process{}, subs: map[int]chan Event{}}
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
// dependencies, spawning happens in the background once every dependency has
// signaled Ready; a racing Stop() wins over that deferred spawn.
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
	// ponytail: waiter parks on dp.Ready() forever if the dependency is
	// never started — one goroutine per never-started dep, acceptable
	// while manager lifetime == program lifetime; give StopAll a
	// manager-wide closed channel if that changes.
	go func() {
		for _, d := range deps {
			dp, _ := m.get(d)
			<-dp.Ready()
		}
		p.startIfNotStopped()
	}()
	return nil
}

func (m *Manager) Stop(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	return p.Stop()
}

func (m *Manager) Restart(name string) error {
	p, err := m.get(name)
	if err != nil {
		return err
	}
	if err := p.Stop(); err != nil {
		return err
	}
	// Deliberately bypasses the dependency wait: this is a manual restart
	// the user asked for explicitly, and deps are already up (or the user
	// accepts that risk) — unlike Start, it does not re-wait on Ready.
	p.mu.Lock()
	p.restarts++
	p.mu.Unlock()
	return p.Start()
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
	// m.procs is written only in New and never mutated afterwards, so these
	// lock-free reads (here and in the depth closure below) are safe.
	depth := map[string]int{}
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
	maxDepth := 0
	for _, n := range m.order {
		if x := d(n); x > maxDepth {
			maxDepth = x
		}
	}
	for lvl := maxDepth; lvl >= 0; lvl-- {
		var wg sync.WaitGroup
		for _, n := range m.order {
			if depth[n] != lvl {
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
