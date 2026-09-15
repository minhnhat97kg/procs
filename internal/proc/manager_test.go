package proc

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewRejectsDuplicate(t *testing.T) {
	_, err := New([]Config{{Name: "a", Cmd: "true"}, {Name: "a", Cmd: "true"}})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsUnknownDependency(t *testing.T) {
	_, err := New([]Config{{Name: "web", Cmd: "true", DependsOn: []string{"apy"}}})
	if err == nil || !strings.Contains(err.Error(), `depends_on "apy"`) {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsCycle(t *testing.T) {
	_, err := New([]Config{
		{Name: "a", Cmd: "true", DependsOn: []string{"b"}},
		{Name: "b", Cmd: "true", DependsOn: []string{"a"}},
	})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("err=%v", err)
	}
}

func TestListKeepsConfigOrder(t *testing.T) {
	m, err := New([]Config{{Name: "z", Cmd: "true"}, {Name: "a", Cmd: "true"}, {Name: "m", Cmd: "true"}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range m.List() {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "z,a,m" {
		t.Fatalf("order %s", got)
	}
}

func TestUnknownNameErrors(t *testing.T) {
	m, _ := New([]Config{{Name: "a", Cmd: "true"}})
	if err := m.Start("nope"); err == nil {
		t.Fatal("Start unknown should error")
	}
	if m.Logs("nope") != nil {
		t.Fatal("Logs unknown should be nil")
	}
}

func TestDependsOnWaitsForReady(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "api", Cmd: "sleep 0.3; sleep 100"},
		{Name: "web", Cmd: "sleep 100", DependsOn: []string{"api"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Start only web (not api): a manager that ignores depends_on would
	// transition web to Starting synchronously inside m.Start, so even an
	// immediate check catches it — no wall clock needed in the pass
	// direction. (Ready closes the instant a process spawns — Process has
	// no app-level health check — so timing web's transition against api's
	// "sleep 0.3" cannot distinguish correct from broken behavior; a static
	// Pending assertion, sustained over time, can.)
	if err := m.Start("web"); err != nil {
		t.Fatal(err)
	}
	if s := snap(m, "web").State; s != Pending {
		t.Fatalf("web must be Pending until api starts, got %s", s)
	}
	time.Sleep(100 * time.Millisecond)
	if s := snap(m, "web").State; s != Pending {
		t.Fatalf("web must stay Pending indefinitely without api, got %s", s)
	}
	if err := m.Start("api"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "api", Running, 3*time.Second)
	waitFor(t, m, "web", Running, 3*time.Second)
	_ = m.StopAll(ctx)
}

func TestStopAllStopsEverything(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{
		{Name: "a", Cmd: "sleep 100"},
		{Name: "b", Cmd: "sleep 100", DependsOn: []string{"a"}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "b", Running, 3*time.Second)
	start := time.Now()
	if err := m.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("StopAll too slow — not parallel or grace not honored")
	}
	for _, s := range m.List() {
		if s.State != Stopped {
			t.Fatalf("%s still %s", s.Name, s.State)
		}
	}
}

func TestRestartIncrementsAndRuns(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{{Name: "a", Cmd: "sleep 100"}})
	_ = m.Start("a")
	waitFor(t, m, "a", Running, 3*time.Second)
	pid1 := snap(m, "a").PID
	if err := m.Restart("a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "a", Running, 5*time.Second)
	if s := snap(m, "a"); s.PID == pid1 || s.Restarts != 1 {
		t.Fatalf("restart: %+v (old pid %d)", s, pid1)
	}
	_ = m.Stop("a")
}

func TestSubscribeReceivesAndDropsWhenSlow(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{{Name: "a", Cmd: "echo x"}})
	ch, cancel := m.Subscribe()
	defer cancel()
	_ = m.Start("a")
	select {
	case e := <-ch:
		if e.Name != "a" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
	// a subscriber that never reads must not block emit: prove it directly
	// by emitting past the buffer and asserting emit itself never blocks.
	m2, _ := New([]Config{{Name: "b", Cmd: "true"}})
	ch2, cancel2 := m2.Subscribe() // never read
	defer cancel2()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < subscriberBuffer+50; i++ {
			m2.emit(Event{Kind: LogLine, Name: "b", Line: "x"})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("emit blocked on a full subscriber")
	}
	if n := len(ch2); n != subscriberBuffer {
		t.Fatalf("buffered events = %d, want %d (buffer full, extras dropped)", n, subscriberBuffer)
	}
}

// diamondDeps builds db <- api <- {web, worker}, plus an unrelated cache.
func dbApiWebWorker() []Config {
	return []Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "api", Cmd: "sleep 100", DependsOn: []string{"db"}},
		{Name: "web", Cmd: "sleep 100", DependsOn: []string{"api"}},
		{Name: "worker", Cmd: "sleep 100", DependsOn: []string{"api"}},
		{Name: "cache", Cmd: "sleep 100"},
	}
}

func TestStopCascadesToDependents(t *testing.T) {
	skipOnWindows(t)
	m, err := New(dbApiWebWorker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "web", Running, 3*time.Second)
	waitFor(t, m, "worker", Running, 3*time.Second)
	waitFor(t, m, "cache", Running, 3*time.Second)

	if err := m.Stop("db"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"db", "api", "web", "worker"} {
		if s := snap(m, n).State; s != Stopped {
			t.Fatalf("%s: want Stopped, got %s", n, s)
		}
	}
	if s := snap(m, "cache").State; s != Running {
		t.Fatalf("cache: want Running, got %s", s)
	}
}

func TestStopCascadeOrdersDependentsFirst(t *testing.T) {
	skipOnWindows(t)
	m, err := New(dbApiWebWorker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "web", Running, 3*time.Second)
	waitFor(t, m, "worker", Running, 3*time.Second)

	ch, unsub := m.Subscribe()
	defer unsub()
	var mu sync.Mutex
	var order []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		seen := map[string]bool{}
		for e := range ch {
			if e.Kind != StateChanged || e.State != Stopped {
				continue
			}
			mu.Lock()
			if !seen[e.Name] {
				seen[e.Name] = true
				order = append(order, e.Name)
			}
			complete := len(order) == 4
			mu.Unlock()
			if complete {
				return
			}
		}
	}()

	if err := m.Stop("db"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not observe all four stops")
	}

	pos := map[string]int{}
	mu.Lock()
	for i, n := range order {
		pos[n] = i
	}
	mu.Unlock()
	// dependent before dependency, for every edge in the graph.
	for _, edge := range [][2]string{{"api", "db"}, {"web", "api"}, {"worker", "api"}} {
		if pos[edge[0]] >= pos[edge[1]] {
			t.Fatalf("order %v: %s must stop before %s", order, edge[0], edge[1])
		}
	}
}

func TestStopCascadeDiamond(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "a", Cmd: "sleep 100"},
		{Name: "b", Cmd: "sleep 100", DependsOn: []string{"a"}},
		{Name: "c", Cmd: "sleep 100", DependsOn: []string{"a"}},
		{Name: "d", Cmd: "sleep 100", DependsOn: []string{"b", "c"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "d", Running, 3*time.Second)

	ch, unsub := m.Subscribe()
	defer unsub()
	var mu sync.Mutex
	var order []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		seen := map[string]bool{}
		for e := range ch {
			if e.Kind != StateChanged || e.State != Stopped {
				continue
			}
			mu.Lock()
			if !seen[e.Name] {
				seen[e.Name] = true
				order = append(order, e.Name)
			}
			complete := len(order) == 4
			mu.Unlock()
			if complete {
				return
			}
		}
	}()

	if err := m.Stop("a"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not observe all four stops")
	}

	for _, n := range []string{"a", "b", "c", "d"} {
		if s := snap(m, n).State; s != Stopped {
			t.Fatalf("%s: want Stopped, got %s", n, s)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	dPos := -1
	for i, n := range order {
		if n == "d" {
			dPos = i
		}
	}
	for i, n := range order {
		if (n == "b" || n == "c") && dPos >= i {
			t.Fatalf("order %v: d must stop before %s", order, n)
		}
	}
}

func TestStopCascadeDefeatsRestartAlways(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "api", Cmd: "sleep 100", DependsOn: []string{"db"}, Restart: RestartAlways},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "api", Running, 3*time.Second)

	if err := m.Stop("db"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "api", Stopped, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	if s := snap(m, "api").State; s != Stopped {
		t.Fatalf("api: restart:always dependent bounced back, got %s", s)
	}
}

func TestRestartCascadeBringsSubtreeBack(t *testing.T) {
	skipOnWindows(t)
	m, err := New(dbApiWebWorker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "web", Running, 3*time.Second)
	waitFor(t, m, "worker", Running, 3*time.Second)

	pidsBefore := map[string]int{}
	for _, n := range []string{"db", "api", "web", "worker"} {
		pidsBefore[n] = snap(m, n).PID
	}

	if err := m.Restart("db"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "db", Running, 5*time.Second)
	waitFor(t, m, "api", Running, 5*time.Second)
	waitFor(t, m, "web", Running, 5*time.Second)
	waitFor(t, m, "worker", Running, 5*time.Second)

	// A real cascade must have actually stopped and re-spawned every one of
	// them, not left the dependents' original process running untouched.
	for _, n := range []string{"db", "api", "web", "worker"} {
		if pid := snap(m, n).PID; pid == pidsBefore[n] {
			t.Fatalf("%s: PID unchanged (%d) — was not actually cascaded", n, pid)
		}
	}

	if r := snap(m, "db").Restarts; r != 1 {
		t.Fatalf("db.Restarts = %d, want 1", r)
	}
	for _, n := range []string{"api", "web", "worker"} {
		if r := snap(m, n).Restarts; r != 0 {
			t.Fatalf("%s.Restarts = %d, want 0", n, r)
		}
	}
}

func TestStopLeafDoesNotTouchDependencies(t *testing.T) {
	skipOnWindows(t)
	m, err := New(dbApiWebWorker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "worker", Running, 3*time.Second)

	if err := m.Stop("worker"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "worker", Stopped, 3*time.Second)
	for _, n := range []string{"db", "api", "web"} {
		if s := snap(m, n).State; s != Running {
			t.Fatalf("%s: want Running, got %s", n, s)
		}
	}
}

// TestDependsOnHonouredOnRestart guards against a one-shot Ready() latch:
// once db has been Running once, its Ready() channel is closed forever, so a
// dependent waiting on that stale channel would spawn immediately on every
// subsequent restart instead of waiting for db to actually come back up.
// Uses the event stream (not polling) so the observed order is exactly the
// order state transitions actually happened in, not an artifact of poll gaps.
func TestDependsOnHonouredOnRestart(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "api", Cmd: "sleep 100", DependsOn: []string{"db"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "db", Running, 3*time.Second)
	waitFor(t, m, "api", Running, 3*time.Second)

	ch, unsub := m.Subscribe()
	defer unsub()

	// Repeat the cycle: the race this guards against (a dependent racing
	// ahead of a dependency it has already seen Running once) doesn't
	// reproduce on every single restart on every machine, so one shot is not
	// a reliable falsifier. A handful of cycles reliably trips it against the
	// old Ready()-latch code while costing only a few restarts against a
	// fixed implementation, which passes every cycle by construction.
	for i := 0; i < 5; i++ {
		if err := m.Restart("db"); err != nil {
			t.Fatal(err)
		}

		var dbRunning, apiRunning bool
		deadline := time.After(5 * time.Second)
		for !dbRunning || !apiRunning {
			select {
			case e := <-ch:
				if e.Kind != StateChanged || e.State != Running {
					continue
				}
				switch e.Name {
				case "db":
					dbRunning = true
				case "api":
					if !dbRunning {
						t.Fatalf("cycle %d: api reached Running before db came back up", i)
					}
					apiRunning = true
				}
			case <-deadline:
				t.Fatalf("cycle %d: timed out waiting for db and api to reach Running again", i)
			}
		}
	}
}

// TestDependentNotStartedWhenDependencyStaysStopped: once db is stopped (and
// stays stopped), starting api alone must not bring it up — db's Ready()
// channel is already closed from its first run, so a waiter keyed off that
// stale channel would spawn api regardless.
func TestDependentNotStartedWhenDependencyStaysStopped(t *testing.T) {
	skipOnWindows(t)
	m, err := New(dbApiWebWorker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "api", Running, 3*time.Second)

	if err := m.Stop("db"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "db", Stopped, 3*time.Second)
	waitFor(t, m, "api", Stopped, 3*time.Second)

	if err := m.Start("api"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if s := snap(m, "api").State; s == Running {
			t.Fatal("api reached Running while db stayed stopped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := snap(m, "db").State; s != Stopped {
		t.Fatalf("db: want Stopped, got %s", s)
	}
}

// TestRestartCascadeWideFanOutConfigOrderLast reproduces the stranding bug:
// Restart cascade-stops the whole set, then starts it back up by walking
// m.order (config-file order, not dependency order). Every set member still
// carries the userStopped latch from the cascade stop; each dependent's
// waiter samples db's userStopped as soon as it is spawned, and with db
// listed last, most dependents' waiters run before m.Start ever reaches db
// and clears its latch — they see waitRunning()==false and strand
// themselves Stopped forever, silently.
func TestRestartCascadeWideFanOutConfigOrderLast(t *testing.T) {
	skipOnWindows(t)
	const n = 40
	var cfgs []Config
	for i := 0; i < n; i++ {
		cfgs = append(cfgs, Config{Name: fmt.Sprintf("w%02d", i), Cmd: "sleep 100", DependsOn: []string{"db"}})
	}
	cfgs = append(cfgs, Config{Name: "db", Cmd: "sleep 100"}) // declared last, on purpose
	m, err := New(cfgs)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
	}()

	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "db", Running, 5*time.Second)
	for i := 0; i < n; i++ {
		waitFor(t, m, fmt.Sprintf("w%02d", i), Running, 5*time.Second)
	}

	if err := m.Restart("db"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		stranded := []string{}
		if snap(m, "db").State != Running {
			stranded = append(stranded, "db="+snap(m, "db").State.String())
		}
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("w%02d", i)
			if snap(m, name).State != Running {
				stranded = append(stranded, name+"="+snap(m, name).State.String())
			}
		}
		if len(stranded) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not all 41 processes back to Running within 10s; stranded=%v", stranded)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestStartDoesNotStackWaiters guards against a leaked goroutine per
// keypress: holding 's' (or the UI re-dispatching Start) on a process whose
// dependency never comes up must not spawn a fresh waiter every call.
func TestStartDoesNotStackWaiters(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "down", Cmd: "sleep 100"}, // never started
		{Name: "dependent", Cmd: "sleep 100", DependsOn: []string{"down"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
		m.Close()
	})

	for i := 0; i < 20; i++ {
		if err := m.Start("dependent"); err != nil {
			t.Fatal(err)
		}
	}
	// Give any (wrongly) duplicate waiters a moment to actually spawn before
	// asserting there is only one.
	time.Sleep(50 * time.Millisecond)
	if n := m.pendingWaiters(); n != 1 {
		t.Fatalf("pendingWaiters = %d, want 1", n)
	}
}

// TestManagerCloseReleasesWaiters: a waiter parked forever on a dependency
// that never starts must still exit once the Manager is closed, so nothing
// outlives the Manager.
func TestManagerCloseReleasesWaiters(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "down", Cmd: "sleep 100"},
		{Name: "dependent", Cmd: "sleep 100", DependsOn: []string{"down"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start("dependent"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := m.pendingWaiters(); n != 1 {
		t.Fatalf("pendingWaiters = %d, want 1 before Close", n)
	}

	done := make(chan struct{})
	go func() {
		m.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("Close did not release the parked waiter within 1s")
	}
}

// TestManagerCloseIsIdempotent: Close is on the exported Backend interface,
// so more than one caller (e.g. two independent shutdown paths) may call it;
// a bare close(m.closed) would panic on the second call.
func TestManagerCloseIsIdempotent(t *testing.T) {
	m, err := New([]Config{{Name: "a", Cmd: "true"}})
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	m.Close() // must not panic
}

// TestRestartToleratesAlreadyStartingMember: a scheduled restart
// (scheduleRestart's time.AfterFunc) can fire in the gap between Restart's
// userStopped-clear and its own m.Start call for a depth-0 member, beating
// it to Starting — m.Start then returns "already Starting" for that member.
// Restart's start loop must tolerate that and continue on to the rest of
// the cascaded set, not abort and strand everything after it (the
// Critical-1 symptom by a third route). testBeforeRestartStart lets the
// test win that race deterministically instead of chasing the same
// sub-microsecond window TestStartDuringWaiterExitIsNotSwallowed already
// needed a hook for.
func TestRestartToleratesAlreadyStartingMember(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "w", Cmd: "sleep 100", DependsOn: []string{"db"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.Cleanup(func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
		m.Close()
	})
	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "w", Running, 3*time.Second)

	// Right before Restart's own start loop calls m.Start("db"), win that
	// race first: by then db is Stopped (stopLevels already ran), so this
	// direct Start synchronously transitions it to Starting. Restart's own
	// subsequent m.Start("db") is guaranteed to see "already Starting".
	m.testBeforeRestartStart = func(name string) {
		if name != "db" {
			return
		}
		_ = m.Start("db")
	}

	if err := m.Restart("db"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, m, "db", Running, 5*time.Second)
	waitFor(t, m, "w", Running, 5*time.Second)
}

// TestStartDuringWaiterExitIsNotSwallowed reproduces a second route to the
// same stranding symptom as Critical 1, this time through the waiter dedup
// map rather than the userStopped latch: a dependent's waiter is parked
// waiting on a down dependency; the dependency is stopped (waking the
// waiter, whose waitRunning now returns false and which starts exiting);
// before that exit's delete(m.waiters, name) runs, a fresh Start for the
// same dependent lands and finds m.waiters[name] still true — exactly what
// Restart does to every member of a cascaded set (Stop the whole set, clear
// latches, then Start everyone, including whoever's waiter is mid-exit
// because its own dependency was just among those stopped). A plain
// "already pending, do nothing" dedup silently drops that Start, and
// nothing is left to ever retry starting the dependent.
//
// The window this needs to land in — between the waiter deciding to give up
// and it deleting itself from m.waiters — is a couple of mutex operations
// wide (sub-microsecond) against a 20ms poll period: in practice, natural
// wall-clock races (plain sleeps, or even many concurrently racing
// dependents) essentially never land in it; empirically, thousands of
// attempts via both sequenced sleeps and racing goroutines reproduced it
// zero times. So this test uses Manager.testBeforeWaiterExit, a package-
// private hook that exists solely to pause a waiter goroutine right in that
// window so the test can deterministically land a Start call inside it,
// rather than relying on chance.
func TestStartDuringWaiterExitIsNotSwallowed(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "w", Cmd: "sleep 100", DependsOn: []string{"db"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
		m.Close()
	})

	// Pause w's waiter right before its exit check, the first time it gets
	// there (a rearmed retry hits the hook again on its own success path;
	// resume is already closed by then, so it's a no-op).
	atExit := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	m.testBeforeWaiterExit = func(name string) {
		if name != "w" {
			return
		}
		once.Do(func() { close(atExit) })
		<-resume
	}

	// db starts life stopped; Start("w") parks a waiter on it.
	if err := m.Start("w"); err != nil {
		t.Fatal(err)
	}
	// Stop db (a no-op process-wise, since it was never running, but it
	// still sets db.userStopped=true) — this is what the waiter's next poll
	// (within 20ms) observes, making it give up and reach the hook.
	if err := m.Stop("db"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-atExit:
	case <-time.After(3 * time.Second):
		t.Fatal("w's waiter never reached its exit check")
	}

	// The waiter is now blocked in the hook, holding no locks, about to
	// decide whether to rearm or exit — land a fresh Start("w") exactly
	// here, then let it (and db) proceed, mirroring Restart's own ordering
	// (Start every member of the cascaded set, db included, right after
	// this point).
	if err := m.Start("w"); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := m.Start("db"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, m, "w", Running, 5*time.Second)
}

func snap(m *Manager, name string) Snapshot {
	for _, s := range m.List() {
		if s.Name == name {
			return s
		}
	}
	return Snapshot{}
}

func waitFor(t *testing.T, m *Manager, name string, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if snap(m, name).State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: want %s got %s", name, want, snap(m, name).State)
}
