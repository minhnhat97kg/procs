package proc

import (
	"context"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func skipIfNotLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("group-aware /proc sampling is Linux-only")
	}
}

// newSamplerTestManager builds a Manager and registers cleanup that stops
// every process before closing the Manager — the same order
// cmd/procs/main.go uses; Manager.Close does not stop processes itself.
func newSamplerTestManager(t *testing.T, cfgs []Config) *Manager {
	t.Helper()
	m, err := New(cfgs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(stopCtx)
		m.Close()
	})
	return m
}

// TestSamplerCountsTheProcessGroup must fail against a per-pid sampler: the
// burn happens in a descendant of the pid procs itself spawned. run() always
// wraps Cmd as `$SHELL -c "<Cmd>"`; here Cmd backgrounds a second `sh -c`
// that does the actual busy-loop and only `wait`s on it, so the pid procs
// spawned stays an idle waiter while its child burns CPU — exactly the
// go-run/pnpm-dev shape described in the ticket. A sampler that reads only
// that one pid's own jiffies sees ~0%; group-aware sampling must sum the
// whole pgid (every descendant shares the session leader's pgid, since
// nothing here calls setsid again) and see the burn.
func TestSamplerCountsTheProcessGroup(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 30 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	const burn = `sh -c 'i=0; while [ $i -lt 3000000 ]; do i=$((i+1)); done' & wait`
	m := newSamplerTestManager(t, []Config{{Name: "tree", Cmd: burn}})
	if err := m.Start("tree"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "tree", Running, 3*time.Second)

	deadline := time.Now().Add(5 * time.Second)
	var sawCPU bool
	for time.Now().Before(deadline) {
		s := snap(m, "tree")
		if s.State != Running {
			break
		}
		if s.CPU > 20 {
			sawCPU = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawCPU {
		t.Fatalf("CPU never observed well above zero for the process-group burn; last snapshot: %+v", snap(m, "tree"))
	}
}

// TestSamplerCPUIsAnIntervalRate guards against a since-start average: a
// process that burns CPU and then sleeps must show CPU falling back toward 0
// once it starts sleeping. A since-process-start average (gopsutil's
// CPUPercent()) would instead converge slowly and stay elevated.
func TestSamplerCPUIsAnIntervalRate(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 30 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	const burnThenSleep = `i=0; while [ $i -lt 1500000 ]; do i=$((i+1)); done; sleep 2`
	m := newSamplerTestManager(t, []Config{{Name: "rate", Cmd: burnThenSleep}})
	if err := m.Start("rate"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "rate", Running, 3*time.Second)

	deadline := time.Now().Add(5 * time.Second)
	var sawHigh bool
	for time.Now().Before(deadline) {
		s := snap(m, "rate")
		if s.State != Running {
			t.Fatalf("process exited before the burn phase could be observed")
		}
		if s.CPU > 20 {
			sawHigh = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawHigh {
		t.Fatal("CPU never observed high during the burn phase")
	}

	deadline = time.Now().Add(5 * time.Second)
	var sawLow bool
	for time.Now().Before(deadline) {
		s := snap(m, "rate")
		if s.State != Running {
			break
		}
		if s.CPU < 5 {
			sawLow = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawLow {
		t.Fatalf("CPU never fell back toward 0 during the sleep phase; last snapshot: %+v", snap(m, "rate"))
	}
}

// TestSamplerZeroesAfterExit: once a process has exited, CPU and RSS must
// read 0 rather than the last live reading.
func TestSamplerZeroesAfterExit(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 20 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	const burn = `i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done`
	m := newSamplerTestManager(t, []Config{{Name: "burn", Cmd: burn}})
	if err := m.Start("burn"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "burn", Running, 3*time.Second)
	waitFor(t, m, "burn", Stopped, 6*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s := snap(m, "burn")
		if s.CPU == 0 && s.RSS == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("CPU/RSS not zeroed after exit: %+v", snap(m, "burn"))
}

// TestSamplerIgnoresOtherProcessGroups guards the pgid attribution: an
// unrelated busy process outside any tracked group (spawned directly, its
// own session/pgid, never touching the Manager) must not inflate a tracked,
// otherwise-idle process's numbers.
func TestSamplerIgnoresOtherProcessGroups(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 30 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	const busy = `i=0; while [ $i -lt 100000000 ]; do i=$((i+1)); done`
	other := exec.Command(shell(), "-c", busy)
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	otherPgid := other.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-otherPgid, syscall.SIGKILL)
		_ = other.Wait()
	})

	m := newSamplerTestManager(t, []Config{{Name: "idle", Cmd: "sleep 3"}})
	if err := m.Start("idle"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "idle", Running, 3*time.Second)

	// Let the unrelated process burn for a few sample intervals, then confirm
	// the tracked idle process was not inflated by it.
	time.Sleep(300 * time.Millisecond)
	s := snap(m, "idle")
	if s.CPU > 5 {
		t.Fatalf("tracked idle process's CPU inflated by an unrelated process group: %+v", s)
	}
}

// TestHistoryIsRecordedAndCopied: after several sampler ticks a running
// process's History has entries with non-zero RSS, is capped at historyCap,
// and mutating the returned slice does not affect the process (History must
// return a copy, not p.history itself).
func TestHistoryIsRecordedAndCopied(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 5 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	m := newSamplerTestManager(t, []Config{{Name: "hist", Cmd: "sleep 30"}})
	if err := m.Start("hist"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "hist", Running, 3*time.Second)

	p, err := m.get("hist")
	if err != nil {
		t.Fatal(err)
	}
	// Let more than historyCap ticks land, to prove the cap holds; poll
	// rather than a single sleep since actual tick timing under -race can
	// run slower than sampleInterval.
	deadline := time.Now().Add(20 * time.Second)
	var hist []Sample
	for time.Now().Before(deadline) {
		hist = p.History()
		if len(hist) >= historyCap {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(hist) != historyCap {
		t.Fatalf("len(History()) = %d, want %d (cap)", len(hist), historyCap)
	}
	var sawNonZeroRSS bool
	for _, s := range hist {
		if s.RSS > 0 {
			sawNonZeroRSS = true
			break
		}
	}
	if !sawNonZeroRSS {
		t.Fatalf("expected at least one non-zero RSS sample in history: %+v", hist)
	}

	// Mutate the returned slice; the process's own history must be unaffected.
	hist[0] = Sample{CPU: 999, RSS: 999}
	hist2 := p.History()
	if hist2[0] == (Sample{CPU: 999, RSS: 999}) {
		t.Fatalf("History() leaked its backing array: mutating the returned slice changed a later call")
	}
}

// TestHistorySurvivesExit: after the process exits, its history is still
// there and its last entries are zeros (the sampler keeps recording zero
// samples for a no-longer-running process rather than freezing history).
func TestHistorySurvivesExit(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 10 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	m := newSamplerTestManager(t, []Config{{Name: "short", Cmd: "true"}})
	if err := m.Start("short"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "short", Stopped, 3*time.Second)

	// Give the sampler a few more ticks to record post-exit zero samples.
	time.Sleep(10 * sampleInterval)

	p, err := m.get("short")
	if err != nil {
		t.Fatal(err)
	}
	hist := p.History()
	if len(hist) == 0 {
		t.Fatal("history is empty after exit; expected it to be kept")
	}
	last := hist[len(hist)-1]
	if last != (Sample{}) {
		t.Fatalf("last history entry after exit = %+v, want zeros", last)
	}
}

// TestParseProcStat is a pure table test: no /proc, no subprocess, runs on
// every platform. The key edge case is a comm (field 2) containing both a
// space and parentheses, e.g. from a process that renamed itself — parsing
// must split on the LAST ')' in the line, not the first space or first '('.
func TestParseProcStat(t *testing.T) {
	// Fields 3 (state) through 24 (rss), in order, for a made-up process
	// with pgid 1200, utime 55, stime 20, rss 42 pages.
	const fields = "S 1 1200 1200 0 -1 4194304 10 0 0 0 55 20 0 0 20 0 1 0 999 4096 42"
	want := procStat{pgid: 1200, utime: 55, stime: 20, rssPages: 42}

	tests := []struct {
		name string
		line string
		want procStat
		ok   bool
	}{
		{
			name: "simple comm",
			line: "1234 (sh) " + fields,
			want: want,
			ok:   true,
		},
		{
			name: "comm with a space and nested parentheses",
			line: "1234 (my (weird) proc) " + fields,
			want: want,
			ok:   true,
		},
		{
			name: "truncated before rss",
			line: "1234 (sh) S 1 1200",
			ok:   false,
		},
		{
			name: "no closing paren",
			line: "1234 (sh S 1 1200 1200",
			ok:   false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseProcStat(tc.line)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
