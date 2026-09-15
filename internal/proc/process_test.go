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
	cfg := Config{Name: "web", DependsOn: []string{"api", "cache"}}
	p := newProcess(cfg, func(Event) {})

	got := p.Snapshot().DependsOn
	if len(got) != 2 || got[0] != "api" || got[1] != "cache" {
		t.Fatalf("DependsOn = %v, want [api cache]", got)
	}

	got[0] = "mutated"
	if p.cfg.DependsOn[0] != "api" {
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

// TestSamplerStopsAfterExit is the only end-to-end coverage the gopsutil
// integration gets: it guards both that a running process's CPU/RSS actually
// get sampled (not just left at their zero value) and that a dead process
// never shows a stale reading afterward. The old version used "true", which
// exits before sample()'s 1s tick ever fires — CPU/RSS were merely never
// written, not proven zeroed, so the test could not fail even if the zeroing
// on exit were removed entirely. sampleInterval is shrunk so a real sample
// tick fires while the (short-lived, on purpose) process is still running.
func TestSamplerStopsAfterExit(t *testing.T) {
	skipOnWindows(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	old := sampleInterval
	sampleInterval = 20 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	// A tight, CPU-bound busy-wait for ~300ms. Written as a wall-clock check
	// (not an iteration count) so it burns roughly the same real time
	// regardless of machine speed. Shells optimize a single trailing command
	// with no pipeline/backgrounding into an exec, not a fork, so this
	// process keeps run()'s original pid — gopsutil samples the real
	// workload, not an idle parent shell (see sample()'s pid caveat).
	burn := `python3 -c "import time
t = time.time()
while time.time() - t < 0.3:
    pass"`
	p := newProcess(Config{Name: "burn", Cmd: burn}, func(Event) {})
	_ = p.Start()
	waitState(t, p, Running, 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	var sawNonZero bool
	for time.Now().Before(deadline) {
		s := p.Snapshot()
		if s.State != Running {
			break
		}
		if s.CPU != 0 || s.RSS != 0 {
			sawNonZero = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawNonZero {
		t.Fatal("CPU/RSS never observed non-zero while the process was running")
	}

	waitState(t, p, Stopped, 3*time.Second)
	got := p.Snapshot()
	if got.CPU != 0 || got.RSS != 0 {
		t.Fatalf("CPU/RSS not zeroed after exit: %+v", got)
	}
}
