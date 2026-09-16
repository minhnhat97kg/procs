package proc

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDependsOnCompletedSuccessfully: app depends on build with
// completed_successfully. app must stay Pending while build runs, and only
// reach Running once build has Stopped (exit 0).
func TestDependsOnCompletedSuccessfully(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "sleep 0.3; exit 0"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}

	// build should be running (or about to be), app must still be Pending.
	time.Sleep(100 * time.Millisecond)
	if got := snapshotOf(t, m, "app").State; got != Pending {
		t.Fatalf("app state = %s, want pending while build still runs", got)
	}

	waitManagerState(t, m, "build", Stopped, 3*time.Second)
	waitManagerState(t, m, "app", Running, 2*time.Second)
}

// TestDependsOnCompletedSuccessfullyBlocksOnFailure: build exits 1. app must
// never reach Running, and app's own log must name build and the unmet
// condition — the "never silently fail to start" invariant.
func TestDependsOnCompletedSuccessfullyBlocksOnFailure(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "exit 1"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}

	waitManagerState(t, m, "build", Failed, 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snapshotOf(t, m, "app").State == Running {
			t.Fatal("app reached Running despite build failing completed_successfully")
		}
		time.Sleep(20 * time.Millisecond)
	}

	found := false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range m.Logs("app") {
			if strings.Contains(line, "build") && strings.Contains(line, "completed_successfully") {
				found = true
			}
		}
		if found {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !found {
		t.Fatalf("app's log does not name build/completed_successfully: %v", m.Logs("app"))
	}
}

// TestDependsOnCompletedAcceptsFailure: same shape as the blocking test but
// with condition "completed" instead — a Failed dependency still satisfies
// "it ran and exited, whatever the status".
func TestDependsOnCompletedAcceptsFailure(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "exit 1"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompleted}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}

	waitManagerState(t, m, "build", Failed, 3*time.Second)
	waitManagerState(t, m, "app", Running, 2*time.Second)
}

// TestDependsOnRunningUnchanged: the list form (all DepRunning) behaves
// exactly as before this feature — a dependent waits until its dependency is
// Running, nothing more.
func TestDependsOnRunningUnchanged(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100"},
		{Name: "api", Cmd: "sleep 100", DependsOn: RunningDeps("db")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("api"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "db", Running, 2*time.Second)
	waitManagerState(t, m, "api", Running, 2*time.Second)
}

// TestSatisfiedOneShotIsNotRerun: build finishes completed_successfully.
// Starting a second dependent (app2) must not re-run it — its Restarts
// count and PID must stay exactly what they were right after its one run.
func TestSatisfiedOneShotIsNotRerun(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "exit 0"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
		{Name: "app2", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "build", Stopped, 3*time.Second)
	waitManagerState(t, m, "app", Running, 2*time.Second)

	before := snapshotOf(t, m, "build")

	if err := m.Start("app2"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "app2", Running, 2*time.Second)

	// Give a would-be re-run plenty of time to have happened.
	time.Sleep(200 * time.Millisecond)
	after := snapshotOf(t, m, "build")
	if after.Restarts != before.Restarts {
		t.Fatalf("build.Restarts changed: %d -> %d, want unchanged (not re-run)", before.Restarts, after.Restarts)
	}
	if after.PID != before.PID {
		t.Fatalf("build.PID changed: %d -> %d, want unchanged (not re-run)", before.PID, after.PID)
	}
	if after.State != Stopped {
		t.Fatalf("build.State = %s, want still Stopped", after.State)
	}
}

// TestDependsOnSpawnFailureDoesNotStrandDependent: a dependency whose spawn
// itself fails (bad cwd) never reaches Running, so runningGen stays 0 for
// it — the exact gap that used to strand a completed_successfully dependent
// silently forever. It must instead give up and say why, in app's own log.
func TestDependsOnSpawnFailureDoesNotStrandDependent(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "true", Cwd: "/definitely/not/a/real/dir"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "build", Failed, 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snapshotOf(t, m, "app").State == Running {
			t.Fatal("app reached Running despite build's spawn failing")
		}
		time.Sleep(20 * time.Millisecond)
	}

	found := false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !found {
		for _, line := range m.Logs("app") {
			if strings.Contains(line, "build") && strings.Contains(line, "completed_successfully") {
				found = true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !found {
		t.Fatalf("app's log does not name build/completed_successfully: %v", m.Logs("app"))
	}
}

// TestDependsOnCompletedAcceptsSpawnFailure: same setup, but condition
// "completed" — a spawn failure still terminated the dependency (Failed),
// which is all "completed" ever asked about.
func TestDependsOnCompletedAcceptsSpawnFailure(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "build", Cmd: "true", Cwd: "/definitely/not/a/real/dir"},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompleted}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "build", Failed, 3*time.Second)
	waitManagerState(t, m, "app", Running, 2*time.Second)
}

// TestDependsOnWaitsAcrossRestart: build is restart:on-failure and fails
// twice before succeeding (a counter file drives the exit codes). A
// completed_successfully dependent must not give up on build's first (or
// second) Failed run — only a *final* terminal state (one restart:on-failure
// will not retry) may resolve the wait, one way or the other.
func TestDependsOnWaitsAcrossRestart(t *testing.T) {
	skipOnWindows(t)
	old := restartBase
	// Deliberately larger than waitFor's 20ms poll interval: a failing run
	// must sit in Failed for long enough that at least one poll is
	// guaranteed to observe it (rather than skipping straight past it to
	// the next run), or this test would only catch the old "gen>0 && Failed
	// -> give up immediately" bug by luck instead of reliably.
	restartBase = 150 * time.Millisecond
	t.Cleanup(func() { restartBase = old })

	counter := filepath.Join(t.TempDir(), "count")
	cmd := fmt.Sprintf(`n=$(cat %s 2>/dev/null || echo 0); n=$((n+1)); echo $n > %s; [ "$n" -ge 3 ] && exit 0; exit 1`, counter, counter)

	m, err := New([]Config{
		{Name: "build", Cmd: cmd, Restart: RestartOnFailure},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "build", Condition: DepCompletedSuccessfully}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}
	waitManagerState(t, m, "app", Running, 5*time.Second)
}

func snapshotOf(t *testing.T, m *Manager, name string) Snapshot {
	t.Helper()
	for _, s := range m.List() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no such process %q", name)
	return Snapshot{}
}

func waitManagerState(t *testing.T, m *Manager, name string, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if snapshotOf(t, m, name).State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: want %s, got %s", name, want, snapshotOf(t, m, name).State)
}
