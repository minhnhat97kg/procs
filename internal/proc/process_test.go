package proc

import (
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh and process groups")
	}
}

// waitState polls until the process reaches want or the timeout passes.
func waitState(t *testing.T, p *Process, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if p.Snapshot().State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: want %s, got %s", p.cfg.Name, want, p.Snapshot().State)
}

func pgidAlive(pgid int) bool {
	// signal 0 = existence check on the whole group
	return syscall.Kill(-pgid, 0) == nil
}

func TestStartRunsAndCapturesOutput(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "echo", Cmd: "echo hello; echo world"}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Stopped, 3*time.Second)
	got := strings.Join(p.Logs(), "|")
	if !strings.Contains(got, "hello") || !strings.Contains(got, "world") {
		t.Fatalf("logs: %q", got)
	}
	if p.Snapshot().Exit != 0 {
		t.Fatalf("exit %d", p.Snapshot().Exit)
	}
}

func TestNonZeroExitIsFailed(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "fail", Cmd: "exit 3"}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Failed, 3*time.Second)
	if p.Snapshot().Exit != 3 {
		t.Fatalf("exit %d", p.Snapshot().Exit)
	}
}

func TestSpawnErrorIsFailedMinusOne(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "bad", Cmd: "true", Cwd: "/definitely/not/here"}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Failed, 3*time.Second)
	if p.Snapshot().Exit != -1 {
		t.Fatalf("exit %d", p.Snapshot().Exit)
	}
	if len(p.Logs()) == 0 {
		t.Fatal("spawn error not written to logs")
	}
}

func TestStopKillsProcessGroup(t *testing.T) {
	skipOnWindows(t)
	// a background child in the same group must die with the parent
	p := newProcess(Config{Name: "grp", Cmd: "sleep 100 & sleep 100"}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)
	pgid := p.pgid()
	if !pgidAlive(pgid) {
		t.Fatal("group not alive before stop")
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Stopped, 3*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for pgidAlive(pgid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if pgidAlive(pgid) {
		t.Fatalf("orphans left in pgid %d", pgid)
	}
}

func TestStopForceKillsAfterGrace(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "stubborn", Cmd: "trap '' TERM; sleep 100", StopGrace: 200 * time.Millisecond}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)
	start := time.Now()
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("stop took %v; SIGKILL fallback missing", d)
	}
	if s := p.Snapshot().State; s != Stopped {
		t.Fatalf("state after user stop: %s", s)
	}
}

func TestEmitsStateAndLogEvents(t *testing.T) {
	skipOnWindows(t)
	var mu sync.Mutex
	var got []Event
	p := newProcess(Config{Name: "ev", Cmd: "echo hi"}, func(e Event) {
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	})
	_ = p.Start()
	waitState(t, p, Stopped, 3*time.Second)
	mu.Lock()
	defer mu.Unlock()
	var states, lines int
	for _, e := range got {
		switch e.Kind {
		case StateChanged:
			states++
		case LogLine:
			lines++
		}
	}
	if states < 3 || lines < 1 { // Starting, Running, Stopped + "hi"
		t.Fatalf("states=%d lines=%d events=%v", states, lines, got)
	}
}

func TestStopDuringStartingReachesTerminalState(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "race", Cmd: "sleep 100"}, func(Event) {})
	_ = p.Start()
	// No waitState here: Stop is called while state may still be Starting,
	// to exercise the Starting/Stop race directly.
	done := make(chan error, 1)
	go func() { done <- p.Stop() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not return within 3s")
	}
	waitState(t, p, Stopped, 3*time.Second)
	if s := p.Snapshot().State; s == Stopping {
		t.Fatalf("state stranded in Stopping")
	}
}

func TestRestartOnFailureBackoff(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "flaky", Cmd: "exit 1", Restart: RestartOnFailure}, func(Event) {})
	_ = p.Start()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && p.Snapshot().Restarts < 3 {
		time.Sleep(10 * time.Millisecond)
	}
	if r := p.Snapshot().Restarts; r < 3 {
		t.Fatalf("restarts=%d, want >= 3", r)
	}
	// 3 restarts at 10,20,40ms base = 70ms minimum; 3s deadline proves it isn't stuck.
	_ = p.Stop()
}

func TestOnFailureDoesNotRestartCleanExit(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "ok", Cmd: "true", Restart: RestartOnFailure}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Stopped, 3*time.Second)
	time.Sleep(100 * time.Millisecond)
	if r := p.Snapshot().Restarts; r != 0 {
		t.Fatalf("restarted clean exit %d times", r)
	}
}

func TestAlwaysRestartsCleanExit(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })
	p := newProcess(Config{Name: "loop", Cmd: "true", Restart: RestartAlways}, func(Event) {})
	_ = p.Start()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && p.Snapshot().Restarts < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if p.Snapshot().Restarts < 2 {
		t.Fatal("always policy did not restart")
	}
	_ = p.Stop()
}

func TestUserStopDisablesRestart(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })
	p := newProcess(Config{Name: "svc", Cmd: "sleep 100", Restart: RestartAlways}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)
	_ = p.Stop()
	waitState(t, p, Stopped, 3*time.Second)
	time.Sleep(200 * time.Millisecond)
	if s := p.Snapshot(); s.State != Stopped || s.Restarts != 0 {
		t.Fatalf("restarted after user stop: %+v", s)
	}
}

func TestBackoffCurve(t *testing.T) {
	old := restartBase
	restartBase = time.Second
	t.Cleanup(func() { restartBase = old })
	p := newProcess(Config{Name: "b"}, func(Event) {})
	want := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, w := range want {
		p.mu.Lock()
		p.consecutive = i
		p.mu.Unlock()
		if got := p.backoff(); got != w {
			t.Fatalf("n=%d got %v want %v", i, got, w)
		}
	}
}

// TestMaxRestartsStopsAfterLimit: a permanently broken process with
// max_restarts: 2 must be automatically restarted exactly twice, then give
// up and stay Failed, with a line in its own log naming the limit.
func TestMaxRestartsStopsAfterLimit(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "broken", Cmd: "exit 1", Restart: RestartOnFailure, MaxRestarts: 2}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Failed, 3*time.Second)

	// Give any (wrongly) scheduled restarts well past 2 backoff windows to
	// prove the count really stops at 2, not just hasn't reached 3 yet.
	time.Sleep(500 * time.Millisecond)
	if r := p.Snapshot().Restarts; r != 2 {
		t.Fatalf("restarts=%d, want exactly 2", r)
	}
	if s := p.Snapshot().State; s != Failed {
		t.Fatalf("state=%s, want Failed", s)
	}
	found := false
	for _, l := range p.logs.Lines() {
		if strings.Contains(l, "max_restarts") && strings.Contains(l, "2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("log does not name the max_restarts limit: %v", p.logs.Lines())
	}
}

// TestMaxRestartsZeroIsUnlimited guards the default: max_restarts: 0 (or
// unset) must not cap restarts. Bounded by a deadline, not an infinite loop.
func TestMaxRestartsZeroIsUnlimited(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 5 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "loop", Cmd: "exit 1", Restart: RestartOnFailure, MaxRestarts: 0}, func(Event) {})
	_ = p.Start()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && p.Snapshot().Restarts <= 4 {
		time.Sleep(10 * time.Millisecond)
	}
	if r := p.Snapshot().Restarts; r <= 4 {
		t.Fatalf("restarts=%d, want > 4 (unlimited)", r)
	}
	_ = p.Stop()
}

// TestMaxRestartsBudgetResetsAfterStableRun drives scheduleRestart directly
// (same trick TestBackoffCurve uses for p.consecutive) to check the exact
// reset rule without waiting out a real stableAfter in wall-clock time: a
// run recorded as having lasted >= stableAfter must reset the budget, one
// that hasn't must not.
func TestMaxRestartsBudgetResetsAfterStableRun(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 5 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "x", Cmd: "true", Restart: RestartAlways, MaxRestarts: 2}, func(Event) {})

	// Budget already exhausted (consecutive == max) by an unstable run: no
	// restart must happen.
	p.mu.Lock()
	p.consecutive = 2
	p.runStarted = time.Now()
	p.mu.Unlock()
	p.scheduleRestart(1)
	time.Sleep(200 * time.Millisecond)
	if r := p.Snapshot().Restarts; r != 0 {
		t.Fatalf("restarted despite an exhausted, unreset budget: restarts=%d", r)
	}

	// Same exhausted count, but this run lasted >= stableAfter: the budget
	// must reset and a restart must happen.
	p.mu.Lock()
	p.consecutive = 2
	p.runStarted = time.Now().Add(-stableAfter - time.Millisecond)
	p.mu.Unlock()
	p.scheduleRestart(1)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && p.Snapshot().Restarts < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if r := p.Snapshot().Restarts; r < 1 {
		t.Fatal("stable run did not reset the max_restarts budget")
	}
	_ = p.Stop()
}

func TestAutomaticStartLosesToStop(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 10 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "race-restart", Cmd: "sleep 100", Restart: RestartAlways}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)
	_ = p.Stop()
	waitState(t, p, Stopped, 3*time.Second)
	// Give the pending restart timer(s) a chance to fire; startIfNotStopped
	// must see userStopped and refuse, so no restart should happen.
	time.Sleep(100 * time.Millisecond)
	if s := p.Snapshot(); s.State != Stopped || s.Restarts != 0 {
		t.Fatalf("automatic start won the race: %+v", s)
	}

	// A direct, user-initiated Start() must still work afterward.
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Running, 3*time.Second)
	_ = p.Stop()
}

func TestStopReturnsWhenDescendantHoldsPty(t *testing.T) {
	skipOnWindows(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not on PATH")
	}
	t.Cleanup(func() { _ = exec.Command("pkill", "-f", "sleep 987").Run() })

	p := newProcess(Config{Name: "escape", Cmd: "setsid sleep 987 & sleep 100", StopGrace: 200 * time.Millisecond}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)

	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- p.Stop() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(p.cfg.StopGrace + drainTimeout + time.Second):
		t.Fatalf("Stop did not return within grace+drain+1s (elapsed %v)", time.Since(start))
	}
}

// TestSnapshotCopiesDependsOn guards the read-only-view contract: Snapshot
// must hand back a copy of the config's DependsOn slice, not the slice
// itself, so a caller (the UI) can never mutate config state through it.
func TestSnapshotCopiesDependsOn(t *testing.T) {
	cfg := Config{Name: "web", DependsOn: RunningDeps("api", "cache")}
	p := newProcess(cfg, func(Event) {})

	got := p.Snapshot().DependsOn
	if len(got) != 2 || got[0] != "api" || got[1] != "cache" {
		t.Fatalf("DependsOn = %v, want [api cache]", got)
	}

	got[0] = "mutated"
	if p.cfg.DependsOn[0].Name != "api" {
		t.Fatalf("mutating the snapshot's slice mutated the config: %v", p.cfg.DependsOn)
	}
}

// TestSnapshotCarriesMetricsAndConfig guards the Info view's data contract: a
// running process reports a real PID plus its Cmd/Cwd/Env, and Env comes back
// as a copy (same aliasing contract as TestSnapshotCopiesDependsOn). A
// never-started process reports the zero values.
func TestSnapshotCarriesMetricsAndConfig(t *testing.T) {
	skipOnWindows(t)
	cfg := Config{Name: "meta", Cmd: "sleep 1", Cwd: ".", Env: map[string]string{"PORT": "8080"}}
	p := newProcess(cfg, func(Event) {})

	zero := p.Snapshot()
	if zero.PID != 0 || zero.CPU != 0 || zero.RSS != 0 {
		t.Fatalf("never-started snapshot not zero: %+v", zero)
	}

	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)
	got := p.Snapshot()
	if got.PID == 0 {
		t.Fatal("running process reports PID 0")
	}
	if got.Cmd != cfg.Cmd || got.Cwd != cfg.Cwd {
		t.Fatalf("Cmd/Cwd = %q/%q, want %q/%q", got.Cmd, got.Cwd, cfg.Cmd, cfg.Cwd)
	}
	if got.Env["PORT"] != "8080" {
		t.Fatalf("Env = %v", got.Env)
	}
	got.Env["PORT"] = "mutated"
	if p.cfg.Env["PORT"] != "8080" {
		t.Fatalf("mutating the snapshot's Env mutated the config: %v", p.cfg.Env)
	}
	_ = p.Stop()
	waitState(t, p, Stopped, 3*time.Second)
}

// TestWaitRunningSurvivesFlappingDependency guards against a level-vs-edge
// bug: waitRunning must not miss a dependency that reached Running just
// because no poll happened to land while it was still there. An earlier
// version of this test drove the flap through a real subprocess
// (restart:always on an "exit 1" command) via the Manager, but that only
// fails against the old level-only code 60-70% of the time — the real
// subprocess's exact timing isn't controllable, so it's genuinely possible
// for a poll to land on Running by luck. This version drives the flap
// directly on a bare Process with no subprocess at all: setState(Running)
// immediately followed by setState(Failed), with nothing between them for a
// 20ms poll to land on — the Running level is then provably unobservable,
// so the old level-only check fails this 100% of the time and the
// generation-edge check (runningGen, bumped by setState whenever it moves to
// Running) passes it 100% of the time.
func TestWaitRunningSurvivesFlappingDependency(t *testing.T) {
	p := newProcess(Config{Name: "flaky"}, func(Event) {})
	done := make(chan bool, 1)
	go func() { ok, _ := p.waitFor(DepRunning, nil); done <- ok }()

	// Let waitRunning take its first (Pending, not stopped) reading and
	// settle into its 20ms poll sleep before flapping through Running.
	time.Sleep(5 * time.Millisecond)
	p.setState(Running)
	p.setState(Failed)

	select {
	case ok := <-done:
		if !ok {
			t.Fatal("waitRunning returned false despite the dependency having reached Running")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitRunning never returned (missed the flap and is still polling)")
	}
}

// TestDotEnvReachesChildAndPrecedence asserts, from the child's own captured
// output (not from Config fields), the precedence documented in
// docs/configuration.md: this process's own env: beats the real
// environment, which beats DotEnv. Each of the three env vars used here
// exercises exactly one level of that ladder.
func TestDotEnvReachesChildAndPrecedence(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("PROCS_TEST_REAL_ONLY", "real")
	t.Setenv("PROCS_TEST_REAL_VS_DOTENV", "real-wins")

	p := newProcess(Config{
		Name: "envtest",
		Cmd:  "echo dotenv=$PROCS_TEST_DOTENV_ONLY; echo real=$PROCS_TEST_REAL_ONLY; echo override=$PROCS_TEST_REAL_VS_DOTENV; echo cfgenv=$PROCS_TEST_CFG_OVERRIDE",
		DotEnv: map[string]string{
			"PROCS_TEST_DOTENV_ONLY":    "from-dotenv",
			"PROCS_TEST_REAL_VS_DOTENV": "dotenv-loses",
			"PROCS_TEST_CFG_OVERRIDE":   "dotenv-loses-too",
		},
		Env: map[string]string{"PROCS_TEST_CFG_OVERRIDE": "cfg-wins"},
	}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Stopped, 3*time.Second)
	got := strings.Join(p.Logs(), "\n")
	for _, want := range []string{"dotenv=from-dotenv", "real=real", "override=real-wins", "cfgenv=cfg-wins"} {
		if !strings.Contains(got, want) {
			t.Fatalf("logs missing %q; got:\n%s", want, got)
		}
	}
}

// TestRestartAtReportsBackoffDeadline: while a failed process is parked in
// its restart backoff, Snapshot carries the deadline the restart is armed
// for, and a user Stop (which cancels that restart) clears it again.
func TestRestartAtReportsBackoffDeadline(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	restartBase = 500 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	p := newProcess(Config{Name: "flaky", Cmd: "exit 1", Restart: RestartOnFailure}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Failed, 3*time.Second)

	var at time.Time
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if at = p.Snapshot().RestartAt; !at.IsZero() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if at.IsZero() {
		t.Fatal("RestartAt still zero while a restart is armed")
	}
	if d := time.Until(at); d <= 0 || d > restartBase {
		t.Fatalf("RestartAt is %v away, want within (0, %v]", d, restartBase)
	}

	_ = p.Stop()
	if got := p.Snapshot().RestartAt; !got.IsZero() {
		t.Fatalf("RestartAt = %v after Stop, want zero (the restart was cancelled)", got)
	}
}
