package proc

import (
	"context"
	"errors"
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
	_, err := New([]Config{{Name: "web", Cmd: "true", DependsOn: RunningDeps("apy")}})
	if err == nil || !strings.Contains(err.Error(), `depends_on "apy"`) {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsCycle(t *testing.T) {
	_, err := New([]Config{
		{Name: "a", Cmd: "true", DependsOn: RunningDeps("b")},
		{Name: "b", Cmd: "true", DependsOn: RunningDeps("a")},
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

// TestDependsOnWaitsForReady used to assert that Start("web") alone left web
// Pending "indefinitely" until api was separately started — that was the
// old contract, before Start was changed to cascade up to dependencies (see
// TestStartCascadesToDependencies, which now owns this ground: it asserts
// the *ordering* depends_on still guarantees — db before api before web —
// under the new contract, where Start("web") brings api up too instead of
// leaving it to the caller). Deleted rather than kept around asserting a
// premise the current design deliberately contradicts.

func TestStopAllStopsEverything(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{
		{Name: "a", Cmd: "sleep 100"},
		{Name: "b", Cmd: "sleep 100", DependsOn: RunningDeps("a")},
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

// TestManagerRestartReArmsMaxRestartsBudget: once a process has exhausted
// its max_restarts budget and given up automatically, a user-initiated
// Manager.Restart must still work, and must give it a fresh budget rather
// than immediately re-exhausting.
func TestManagerRestartReArmsMaxRestartsBudget(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	m, _ := New([]Config{{Name: "broken", Cmd: "exit 1", Restart: RestartOnFailure, MaxRestarts: 1}})
	_ = m.Start("broken")
	waitFor(t, m, "broken", Failed, 3*time.Second)
	time.Sleep(200 * time.Millisecond) // let the budget really exhaust, not just not-yet-reached
	if r := snap(m, "broken").Restarts; r != 1 {
		t.Fatalf("restarts=%d, want exactly 1 before the manual restart", r)
	}

	if err := m.Restart("broken"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "broken", Failed, 3*time.Second)
	time.Sleep(200 * time.Millisecond)
	// The manual restart itself bumps Restarts by 1 (to 2); the budget
	// being re-armed means one more automatic restart follows it (to 3).
	if r := snap(m, "broken").Restarts; r != 3 {
		t.Fatalf("restarts=%d, want 3 (manual restart + one re-armed automatic restart)", r)
	}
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
		{Name: "api", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
		{Name: "web", Cmd: "sleep 100", DependsOn: RunningDeps("api")},
		{Name: "worker", Cmd: "sleep 100", DependsOn: RunningDeps("api")},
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
		{Name: "b", Cmd: "sleep 100", DependsOn: RunningDeps("a")},
		{Name: "c", Cmd: "sleep 100", DependsOn: RunningDeps("a")},
		{Name: "d", Cmd: "sleep 100", DependsOn: RunningDeps("b", "c")},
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
		{Name: "api", Cmd: "sleep 100", DependsOn: RunningDeps("db"), Restart: RestartAlways},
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
		{Name: "api", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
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

// TestStartCascadesToDependencies: Start now brings a process's whole
// dependency chain up too, not just the process itself — symmetric with
// Stop/Restart's downward cascade to dependents, and the same thing
// `docker compose up <service>` does (see Manager.Start's doc comment for
// the decision). Pressing 's' on "web" while "db" and "api" are both down
// must bring all three up, honoring depends_on's ordering the whole way:
// db before api, api before web.
func TestStartCascadesToDependencies(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "api", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
		{Name: "web", Cmd: "sleep 100", DependsOn: RunningDeps("api")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
	}()

	ch, unsub := m.Subscribe()
	defer unsub()

	if err := m.Start("web"); err != nil {
		t.Fatal(err)
	}

	var dbUp, apiUp, webUp bool
	deadline := time.After(5 * time.Second)
	for !dbUp || !apiUp || !webUp {
		select {
		case e := <-ch:
			if e.Kind != StateChanged || e.State != Running {
				continue
			}
			switch e.Name {
			case "db":
				dbUp = true
			case "api":
				if !dbUp {
					t.Fatal("api reached Running before db")
				}
				apiUp = true
			case "web":
				if !apiUp {
					t.Fatal("web reached Running before api")
				}
				webUp = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for the whole chain: db=%v api=%v web=%v", dbUp, apiUp, webUp)
		}
	}
}

// TestAutoRestartDoesNotCascade guards the one thing that must NOT change
// about Start's new cascade-up behavior: scheduleRestart's automatic
// restart path (time.AfterFunc -> Process.startIfNotStopped) is pure
// Process-level code that never goes through Manager.Start/startSet, so a
// crash-restart affects only the one process that crashed — it must not
// drag a user-stopped dependency back up as a side effect the way a
// user-driven Start now deliberately does.
func TestAutoRestartDoesNotCascade(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "dependent", Cmd: "exit 1", DependsOn: RunningDeps("db"), Restart: RestartOnFailure},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
	}()

	if err := m.Start("db"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "db", Running, 3*time.Second)
	if err := m.Start("dependent"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "dependent", Failed, 3*time.Second)

	// Stop just db (Process.Stop, not Manager.Stop — that cascades down to
	// dependent too and would stop it, leaving nothing to auto-restart and
	// defeating the point of this test). This is what "a dependency is
	// user-stopped" means here: db.userStopped=true, dependent untouched.
	dbProc, err := m.get("db")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbProc.Stop(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "db", Stopped, 3*time.Second)

	// Let several of dependent's own scheduled restarts actually fire (its
	// Cmd exits immediately, so each attempt fails again right away) while
	// asserting db never moves off Stopped throughout.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if s := snap(m, "db").State; s != Stopped {
			t.Fatalf("db: want Stopped throughout (dependent's auto-restart cascaded to it), got %s", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := snap(m, "dependent").Restarts; r == 0 {
		t.Fatal("setup: dependent's auto-restart never fired at all")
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
		cfgs = append(cfgs, Config{Name: fmt.Sprintf("w%02d", i), Cmd: "sleep 100", DependsOn: RunningDeps("db")})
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
// dependency never comes up must not spawn a fresh waiter every call. "down"
// has a bad Cwd so it fails to spawn (like TestSpawnErrorIsFailedMinusOne)
// and, with the default restart:no, stays Failed forever — since Start now
// cascades up to dependencies too (see TestStartCascadesToDependencies),
// simply never calling Start on "down" would no longer keep it down.
func TestStartDoesNotStackWaiters(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "down", Cmd: "true", Cwd: "/definitely/not/here"}, // spawn fails, stays Failed forever
		{Name: "dependent", Cmd: "sleep 100", DependsOn: RunningDeps("down")},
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
// that never reaches Running must still exit once the Manager is closed, so
// nothing outlives the Manager. See TestStartDoesNotStackWaiters on why
// "down" fails to spawn rather than simply never being started.
func TestManagerCloseReleasesWaiters(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "down", Cmd: "true", Cwd: "/definitely/not/here"},
		{Name: "dependent", Cmd: "sleep 100", DependsOn: RunningDeps("down")},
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

// TestStartRacingCloseIsRaceFree targets the WaitGroup misuse directly:
// Start's waitWG.Add(1) used to happen after releasing m.mu, while Close
// took no lock at all around close(m.closed)+Wait — so a Start in flight
// could Add after Wait had already observed a zero counter and returned,
// which is exactly the pattern sync.WaitGroup's own docs call out as
// unsafe. Add is now inside the same m.mu critical section Close's
// close(m.closed) uses, so the two can never interleave that way (see
// startOne's and Close's comments). A race here shows up as "WARNING: DATA
// RACE" or a WaitGroup panic under -race, not a normal assertion failure —
// this test's job is just to create the race window many times over and let
// -race do the catching.
func TestStartRacingCloseIsRaceFree(t *testing.T) {
	skipOnWindows(t)
	for i := 0; i < 300; i++ {
		m, err := New([]Config{
			{Name: "down", Cmd: "sleep 100"},
			{Name: "dependent", Cmd: "sleep 100", DependsOn: RunningDeps("down")},
		})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = m.Start("dependent") }()
		go func() { defer wg.Done(); m.Close() }()
		wg.Wait()

		// Close only releases parked waiters; a round whose Start won the
		// race before Close cut in can have actually spawned "down" as a
		// real long-lived subprocess (with its own CPU-sampling goroutine,
		// reading the package-level sampleInterval var). Leaving that
		// running would outlive this test and race a later test that
		// mutates sampleInterval (e.g. TestSamplerStopsAfterExit) — stop
		// everything before the next round.
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.StopAll(stopCtx)
		cancel()
	}
}

// TestRestartToleratesAlreadyStartingMember: a scheduled restart
// (scheduleRestart's time.AfterFunc) can fire in the gap between Restart's
// userStopped-clear and its own m.Start call for a depth-0 member, beating
// it to Starting — m.Start then returns "already Starting" for that member.
// Restart's start loop must tolerate that and continue on to the rest of
// the cascaded set, not abort and strand everything after it (the
// Critical-1 symptom by a third route). testBeforeSetStart lets the
// test win that race deterministically instead of chasing the same
// sub-microsecond window TestStartDuringWaiterExitIsNotSwallowed already
// needed a hook for.
func TestRestartToleratesAlreadyStartingMember(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "w", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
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

	// Right before startSet's own loop calls startOne("db"), win that race
	// first: by then db is Stopped (stopLevels already ran), so this direct
	// call synchronously transitions it to Starting. startSet's own
	// subsequent startOne("db") is guaranteed to see "already Starting".
	// (startOne, not Start: Start now cascades up through startSet itself —
	// see TestStartCascadesToDependencies — so calling Start here would
	// recurse right back into this hook.)
	m.testBeforeSetStart = func(name string) {
		if name != "db" {
			return
		}
		_ = m.startOne("db")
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
// before that exit's delete(m.waiters, name) runs, a fresh start request for
// the same dependent lands and finds m.waiters[name] still true — exactly
// what startSet does to every member of a cascaded set (stop the whole set,
// clear latches, then start everyone, including whoever's waiter is mid-exit
// because its own dependency was just among those stopped). A plain
// "already pending, do nothing" dedup silently drops that request, and
// nothing is left to ever retry starting the dependent.
//
// This drives startOne directly rather than the public, now cascading-up
// Start (see TestStartCascadesToDependencies): startOne is where the
// dedup/rearm mechanism actually lives, and driving it directly keeps this
// test about that mechanism specifically, independent of whatever Start's
// own cascade does above it (calling Start("w") here would, since w's own
// dependency is "db", also try to bring db up as a side effect — beside the
// point of what's being tested, and it would also recurse back into the
// testBeforeSetStart hook were this test using that one instead).
//
// The window this needs to land in — between the waiter deciding to give up
// and it deleting itself from m.waiters — is a couple of mutex operations
// wide (sub-microsecond) against a 20ms poll period: in practice, natural
// wall-clock races (plain sleeps, or even many concurrently racing
// dependents) essentially never land in it; empirically, thousands of
// attempts via both sequenced sleeps and racing goroutines reproduced it
// zero times. So this test uses Manager.testBeforeWaiterExit, a package-
// private hook that exists solely to pause a waiter goroutine right in that
// window so the test can deterministically land a start request inside it,
// rather than relying on chance.
func TestStartDuringWaiterExitIsNotSwallowed(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "w", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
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

	// db starts life stopped; startOne("w") parks a waiter on it.
	if err := m.startOne("w"); err != nil {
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
	// decide whether to rearm or exit — land a fresh startOne("w") exactly
	// here. Start db *before* releasing the waiter: releasing it first would
	// let the rearmed waiter re-enter waitRunning(db) racing this goroutine's
	// own clearing of db.userStopped — if the waiter's poll won that race it
	// would (correctly, per its own contract) give up and exit, and w would
	// never start, for a reason that has nothing to do with the dedup bug
	// this test exists to catch (measured: ~1/200 at GOMAXPROCS=2 under
	// -race). Starting db first, then releasing the waiter, removes that
	// race entirely — the waiter's rearmed retry finds db already on its way
	// up no matter how the two goroutines interleave — while still driving
	// the rearm via this startOne("w") landing inside the hook window,
	// exactly as before. This also mirrors startSet's own ordering: clear
	// latches for and start every member of the set (db included) *before*
	// any of it depends on a waiter noticing.
	if err := m.startOne("w"); err != nil {
		t.Fatal(err)
	}
	if err := m.startOne("db"); err != nil {
		t.Fatal(err)
	}
	close(resume)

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

// TestOnlyVerbsDoNotCascade: the --only family acts on exactly the named
// process — no dependents stopped, no dependencies started.
func TestOnlyVerbsDoNotCascade(t *testing.T) {
	m, err := New([]Config{
		{Name: "a", Cmd: "sleep 60"},
		{Name: "b", Cmd: "sleep 60", DependsOn: RunningDeps("a")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = m.StopAll(context.Background())
		m.Close()
	}()
	if err := m.StartAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "b", Running, 10*time.Second)

	if err := m.StopOnly("a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "a", Stopped, 10*time.Second)
	if got := snapshotOf(t, m, "b").State; got != Running {
		t.Fatalf("StopOnly cascaded to b: %s", got)
	}

	if err := m.RestartOnly("b"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "b", Running, 10*time.Second)
	if got := snapshotOf(t, m, "a").State; got != Stopped {
		t.Fatalf("RestartOnly started dependency a: %s", got)
	}
	if got := snapshotOf(t, m, "b").Restarts; got != 1 {
		t.Fatalf("RestartOnly did not count a restart: %d", got)
	}

	if err := m.StartOnly("nosuch"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("StartOnly of an unknown process: %v", err)
	}
}
