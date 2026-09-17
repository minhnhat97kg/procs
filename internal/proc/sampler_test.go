package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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
// waitForLog blocks until name's log contains marker. Tests that need to know
// which phase a shell script has reached must ask the script, not the clock:
// a fixed deadline turns "the machine is loaded" into "the sampler is broken".
func waitForLog(t *testing.T, m *Manager, name, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, l := range m.Logs(name) {
			if strings.Contains(l, marker) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never logged %q within %v", name, marker, timeout)
}

func TestSamplerCountsTheProcessGroup(t *testing.T) {
	skipIfNotLinux(t)
	old := sampleInterval
	sampleInterval = 30 * time.Millisecond
	t.Cleanup(func() { sampleInterval = old })

	// The burn happens in a grandchild, which is the whole point: a per-pid
	// sampler would see an idle `sh`. It announces itself so the assertion
	// below can wait for real work rather than for a deadline to expire.
	const burn = `sh -c 'i=0; while [ $i -lt 3000000 ]; do i=$((i+1)); done; echo BURN_DONE' & sleep 30`
	m := newSamplerTestManager(t, []Config{{Name: "tree", Cmd: burn}})
	if err := m.Start("tree"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "tree", Running, 3*time.Second)

	// Poll until the grandchild announces it finished; any sample taken
	// before that had real work to measure.
	deadline := time.Now().Add(60 * time.Second)
	var sawCPU bool
	for time.Now().Before(deadline) && !sawCPU {
		if s := snap(m, "tree"); s.CPU > 0 {
			sawCPU = true
			break
		}
		for _, l := range m.Logs("tree") {
			if strings.Contains(l, "BURN_DONE") {
				deadline = time.Now() // burn over; one last look below
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawCPU {
		t.Fatalf("CPU stayed at zero while a grandchild burned: a per-pid sampler would read exactly this, since the tracked pid is an idle shell. last snapshot: %+v", snap(m, "tree"))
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

	const burnThenSleep = `i=0; while [ $i -lt 1500000 ]; do i=$((i+1)); done; echo BURN_DONE; sleep 30`
	m := newSamplerTestManager(t, []Config{{Name: "rate", Cmd: burnThenSleep}})
	if err := m.Start("rate"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "rate", Running, 3*time.Second)

	// No absolute CPU threshold: on a loaded machine a shell loop may only
	// win a few percent of a core, which says nothing about the sampler. The
	// property under test is that CPU is an interval rate — so it must FALL
	// once the work stops. A since-start average would stay elevated.
	done := make(chan struct{})
	var peakDuring float64
	go func() {
		defer close(done)
		for {
			for _, l := range m.Logs("rate") {
				if strings.Contains(l, "BURN_DONE") {
					return
				}
			}
			if c := snap(m, "rate").CPU; c > peakDuring {
				peakDuring = c
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the burn phase never finished within 60s")
	}
	if peakDuring <= 0 {
		t.Fatalf("no CPU at all was attributed while the process burned; peak=%v", peakDuring)
	}

	// Let the rate decay over a few sample periods, then look at the settled
	// value rather than the instant after the marker.
	time.Sleep(20 * sampleInterval)
	var peakAfter float64
	for i := 0; i < 20; i++ {
		if c := snap(m, "rate").CPU; c > peakAfter {
			peakAfter = c
		}
		time.Sleep(10 * time.Millisecond)
	}
	if peakAfter >= peakDuring {
		t.Fatalf("CPU did not fall once the work stopped: during=%.1f%% after=%.1f%% — reads like a since-start average, not an interval rate", peakDuring, peakAfter)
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
// The cap is pure logic: driving it through the sampler means waiting for
// historyCap full /proc scans, which is minutes on a loaded machine and was
// the reason this suite failed whenever the dev stack was running.
func TestHistoryCapIsEnforced(t *testing.T) {
	p := newProcess(Config{Name: "cap"}, func(Event) {})
	for i := 0; i < historyCap+50; i++ {
		p.recordSample(float64(i), uint64(i))
	}
	h := p.History()
	if len(h) != historyCap {
		t.Fatalf("len = %d, want %d", len(h), historyCap)
	}
	// the oldest were dropped, the newest kept
	if h[0].CPU != 50 || h[len(h)-1].CPU != float64(historyCap+49) {
		t.Fatalf("wrong window kept: first=%v last=%v", h[0], h[len(h)-1])
	}
}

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
	// A handful of samples proves the sampler records and that History copies;
	// the cap is covered by TestHistoryCapIsEnforced without any timing.
	deadline := time.Now().Add(20 * time.Second)
	var hist []Sample
	for time.Now().Before(deadline) {
		hist = p.History()
		if len(hist) >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(hist) < 3 {
		t.Fatalf("len(History()) = %d after 20s, want at least 3 samples", len(hist))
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

	// Long enough to be sampled at least once: `true` exits in about a
	// millisecond, so on a loaded machine the sampler never saw it alive and
	// the history this test is about never existed.
	m := newSamplerTestManager(t, []Config{{Name: "short", Cmd: "sleep 0.4"}})
	if err := m.Start("short"); err != nil {
		t.Fatal(err)
	}
	p, err := m.get("short")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "short", Running, 3*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(p.History()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if len(p.History()) == 0 {
		t.Fatal("sampler recorded nothing while the process was running")
	}

	waitFor(t, m, "short", Stopped, 5*time.Second)
	// Poll for the post-exit zero sample rather than assuming a tick landed.
	deadline = time.Now().Add(10 * time.Second)
	var last Sample
	for time.Now().Before(deadline) {
		h := p.History()
		if len(h) > 0 {
			last = h[len(h)-1]
			if last == (Sample{}) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(p.History()) == 0 {
		t.Fatal("history is empty after exit; expected it to be kept")
	}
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
	// Field 4 (ppid) is 1 here, so a parser that mis-indexes after the comm
	// shows up as a wrong ppid as well as a wrong pgid. The line stops at
	// field 24, well short of field 39 (processor), so core comes back -1 —
	// the "unknown" value that keeps a short line usable for everything the
	// per-tick pass needs. Field 39 has its own test (see corecpu_test.go).
	const fields = "S 1 1200 1200 0 -1 4194304 10 0 0 0 55 20 0 0 20 0 1 0 999 4096 42"
	want := procStat{ppid: 1, pgid: 1200, utime: 55, stime: 20, rssPages: 42, core: -1}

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

// TestConmonContainerName covers the argv shape conmon is actually started
// with: NUL-separated, with the container name as the argument after a
// standalone "-n".
func TestConmonContainerName(t *testing.T) {
	argv := func(args ...string) []byte {
		return []byte(strings.Join(args, "\x00") + "\x00")
	}
	tests := []struct {
		name    string
		cmdline []byte
		want    string
	}{
		{
			name:    "real conmon argv",
			cmdline: argv("/nix/store/x/bin/conmon", "--api-version", "1", "-c", "620064aac890", "-u", "620064aac890", "-n", "mem-api"),
			want:    "mem-api",
		},
		{"-n is the last arg", argv("conmon", "-c", "abc", "-n"), ""},
		{"no -n at all", argv("conmon", "-c", "abc", "--name-ish", "nope"), ""},
		{"value looks like a flag", argv("conmon", "-n", "--api-version", "1"), ""},
		{"empty cmdline", nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := conmonContainerName(tc.cmdline); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCommandContainerName covers pulling the container name out of a
// configured Cmd string.
func TestCommandContainerName(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want string
	}{
		{"space form", "exec podman run --rm --name mem-api --network host img mvn", "mem-api"},
		{"equals form", "podman run --name=mem-api img", "mem-api"},
		{"absent", "podman run --rm img mvn spring-boot:run", ""},
		{"--name is the last token", "podman run --rm --name", ""},
		{"--name= with no value", "podman run --name= img", ""},
		// A --name meant for some other program is not picked up at all:
		// the collision that used to be "harmless because it matches no
		// conmon" is now impossible, since a non-podman command never
		// consults the conmon map. This is the case that would otherwise
		// let `myctl --name mem-api watch` report the mem-api container's
		// CPU and RSS as its own.
		{"--name for a program that is not podman", `myctl --name mem-api watch`, ""},
		{"--name inside a quoted argument for something else", `sh -c "echo --name notacontainer"`, ""},
		{"podman, but not run", "podman logs --name mem-api", ""},
		{"podman by absolute path", "/usr/bin/podman run --name mem-api img", "mem-api"},
		{"exec-prefixed, as procs.yaml writes it", "exec podman run --name mem-api img", "mem-api"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := commandContainerName(tc.cmd); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSumSubtreeTerminatesOnACycle: /proc is sampled non-atomically, so a
// ppid can be stale or reparented and the parent->children index can contain
// a cycle. The walk must terminate and count each pid exactly once.
func TestSumSubtreeTerminatesOnACycle(t *testing.T) {
	// 1 -> 2 -> 3 -> 1 (cycle back to the root), plus 2 -> 4.
	children := map[int][]int{
		1: {2},
		2: {3, 4},
		3: {1},
	}
	byPid := map[int]groupStats{
		1: {jiffies: 1000, rss: 1000}, // the root (conmon) itself: excluded
		2: {jiffies: 10, rss: 100},
		3: {jiffies: 20, rss: 200},
		4: {jiffies: 30, rss: 300},
	}
	done := make(chan groupStats, 1)
	go func() {
		got, _, _ := sumSubtree(children, byPid, 1)
		done <- got
	}()
	select {
	case got := <-done:
		want := groupStats{jiffies: 60, rss: 600}
		if got != want {
			t.Fatalf("got %+v, want %+v (root excluded, each pid counted once)", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sumSubtree did not terminate on a cyclic parent->children index")
	}

	if _, _, ok := sumSubtree(children, byPid, 99); ok {
		t.Fatal("a root with no children reported ok; the caller must be able to fall back")
	}
}

// TestSamplerAttributesAContainerSubtree is the whole feature end to end,
// with no podman involved: readProcs — the one seam this change introduces,
// a package-level func value each sampler captures at construction — is
// swapped for a fake
// that returns a synthetic snapshot. The tracked process is a real, running,
// idle `sleep`, so everything from Manager.tick down (running/pid checks,
// prev bookkeeping, recordSample) is the production path; only the /proc
// read is faked.
//
// A second process whose --name matches no conmon must fall back to its own
// pgid sum, which is why the fake is told the real pid once it is known.
func TestSamplerAttributesAContainerSubtree(t *testing.T) {
	skipIfNotLinux(t)
	oldInterval := sampleInterval
	sampleInterval = 20 * time.Millisecond
	oldRead := readProcs
	t.Cleanup(func() { sampleInterval = oldInterval; readProcs = oldRead })

	const conmonPid = 900
	var ticks atomic.Int64
	var fallbackPid atomic.Int64 // the real pid of the "plain" process
	fake := procReader(func() (procSnapshot, error) {
		n := uint64(ticks.Add(1))
		snap := procSnapshot{
			groups: map[int]groupStats{},
			byPid: map[int]groupStats{
				conmonPid: {jiffies: 5 * n, rss: 1 << 20}, // conmon itself: excluded
				901:       {jiffies: 100 * n, rss: 500 << 20},
				902:       {jiffies: 20 * n, rss: 50 << 20},
			},
			children: map[int][]int{conmonPid: {901}, 901: {902}},
			conmon:   map[string]int{"mem-api": conmonPid},
		}
		if pid := int(fallbackPid.Load()); pid != 0 {
			snap.groups[pid] = groupStats{jiffies: 7 * n, rss: 3 << 20}
		}
		return snap, nil
	})
	readProcs = fake

	// commandContainerName only looks at commands that really are a podman
	// run, so a comment mentioning podman no longer suffices: these run a
	// stub named podman that just sleeps, which is both a genuine
	// `podman run ... --name X` as far as the parser is concerned and a
	// real, long-lived process for the Manager to track.
	env := stubPodmanPATH(t)
	m := newSamplerTestManager(t, []Config{
		{Name: "api", Cmd: "podman run --rm --name mem-api img", Env: env},
		{Name: "plain", Cmd: "podman run --name absent-container img", Env: env},
	})
	for _, n := range []string{"api", "plain"} {
		if err := m.Start(n); err != nil {
			t.Fatal(err)
		}
		waitFor(t, m, n, Running, 5*time.Second)
	}
	p, err := m.get("plain")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	fallbackPid.Store(int64(p.pid))
	p.mu.Unlock()

	// Poll rather than sleep a fixed number of intervals: the assertion is
	// about which pids were summed, not about how fast the machine ticks.
	const wantRSS = uint64(550) << 20 // 901 + 902, conmon excluded
	deadline := time.Now().Add(30 * time.Second)
	var got Snapshot
	for time.Now().Before(deadline) {
		got = snap(m, "api")
		if got.RSS == wantRSS && got.CPU > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.RSS != wantRSS {
		t.Fatalf("RSS = %d, want %d (conmon's descendants, conmon itself excluded); a pgid-only sampler reads the idle podman client instead", got.RSS, wantRSS)
	}
	if got.CPU <= 0 {
		t.Fatalf("CPU = %v, want > 0: jiffies rise across ticks in the container subtree", got.CPU)
	}

	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got = snap(m, "plain"); got.RSS == uint64(3)<<20 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.RSS != uint64(3)<<20 {
		t.Fatalf("plain RSS = %d, want %d: a --name matching no conmon must fall back to the pgid sum", got.RSS, uint64(3)<<20)
	}
}

// TestConmonExecIsIgnored: `podman exec` (and therefore every healthcheck,
// which podman implements as an exec) starts a SECOND conmon carrying the
// same `-n <name>` as the container's own. Attributing the container to the
// exec's conmon reads only the exec'd command's tree — RSS collapses to a
// few MB and CPU to 0 until the exec exits.
func TestConmonExecIsIgnored(t *testing.T) {
	argv := func(args ...string) []byte {
		return []byte(strings.Join(args, "\x00") + "\x00")
	}
	// Real argv shapes (podman 5.8.4), trimmed of the noisy paths.
	container := argv("/usr/bin/conmon", "--api-version", "1", "-c", "620064aac890",
		"-u", "620064aac890", "-r", "/usr/bin/crun", "-n", "procs-review-ct",
		"--full-attach", "-l", "journald", "--exit-command", "/usr/bin/podman",
		"--exit-command-arg", "--root", "--exit-command-arg", "/var/lib/containers/storage")
	exec := argv("/usr/bin/conmon", "--api-version", "1", "-c", "620064aac890",
		"-u", "a1b2c3d4e5f6", "-r", "/usr/bin/crun", "-n", "procs-review-ct",
		"--exec", "--exec-attach", "-l", "journald")

	if got := conmonContainerName(container); got != "procs-review-ct" {
		t.Fatalf("container conmon: got %q, want %q", got, "procs-review-ct")
	}
	if got := conmonContainerName(exec); got != "" {
		t.Fatalf("exec conmon: got %q, want \"\" — an exec's conmon must not claim the container's name", got)
	}
}

// TestRecordConmonPrefersTheNewestPid pins the duplicate-name decision.
// /proc is walked in filepath.Glob's lexicographic order, which is not pid
// order, so "last write wins" means "whichever pid sorts last as a string" —
// nondeterministic from the caller's point of view. Two non-exec conmons
// with the same name only happen while a container is being recreated, so
// the newest (highest) pid is the live one; either input order must give it.
func TestRecordConmonPrefersTheNewestPid(t *testing.T) {
	argv := func(args ...string) []byte {
		return []byte(strings.Join(args, "\x00") + "\x00")
	}
	old, new_ := argv("conmon", "-n", "dup", "--exit-command", "/usr/bin/podman"),
		argv("conmon", "-n", "dup", "--exit-command", "/usr/bin/podman")

	for _, tc := range []struct {
		name  string
		first []byte
		fpid  int
		secnd []byte
		spid  int
	}{
		{"ascending", old, 866965, new_, 999999},
		{"descending", new_, 999999, old, 866965},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := map[string]int{}
			recordConmon(m, tc.first, tc.fpid)
			recordConmon(m, tc.secnd, tc.spid)
			if m["dup"] != 999999 {
				t.Fatalf("conmon[dup] = %d, want 999999 (newest pid wins, whatever the walk order)", m["dup"])
			}
		})
	}
}

// stubPodmanPATH writes a `podman` on a throwaway PATH that just sleeps, so
// a test can configure a genuinely podman-shaped cmd (fields[0] == podman,
// "run" present — what commandContainerName now requires) and still have a
// real, long-lived, idle pid to stand in for the podman client.
func stubPodmanPATH(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// TestSamplerDoesNotSpikeWhenAttributionSwitches: while `podman run` is
// still pulling an image there is no conmon, so the tracked process is
// sampled from its own pgid — the idle client, a handful of jiffies. When
// conmon finally appears, cur.jiffies becomes the container subtree's
// cumulative-since-container-start total. Subtracting the client's tiny
// previous total from it reports the container's whole lifetime as one
// interval's work: a multi-thousand-percent reading that also poisons the
// Metrics chart for as long as the history ring holds it.
//
// CPU must instead be 0 for the tick the source changes, exactly like the
// first tick after a start.
func TestSamplerDoesNotSpikeWhenAttributionSwitches(t *testing.T) {
	skipIfNotLinux(t)
	oldInterval := sampleInterval
	sampleInterval = 20 * time.Millisecond
	t.Cleanup(func() { sampleInterval = oldInterval })

	const conmonPid, switchAt = 900, 6
	var ticks atomic.Int64
	var clientPid atomic.Int64
	fake := procReader(func() (procSnapshot, error) {
		n := ticks.Add(1)
		snap := procSnapshot{
			groups:   map[int]groupStats{},
			byPid:    map[int]groupStats{},
			children: map[int][]int{},
			conmon:   map[string]int{},
		}
		if pid := int(clientPid.Load()); pid != 0 {
			// The client burns a little while it pulls, then idles.
			snap.groups[pid] = groupStats{jiffies: 3, rss: 4 << 20}
		}
		if n >= switchAt {
			// The container has been running (elsewhere) for a while: 4000
			// cumulative jiffies by the time conmon shows up.
			snap.conmon["mem-api"] = conmonPid
			snap.children[conmonPid] = []int{901}
			snap.byPid[901] = groupStats{jiffies: uint64(4000 + (n - switchAt)), rss: 500 << 20}
		}
		return snap, nil
	})
	oldRead := readProcs
	readProcs = fake
	t.Cleanup(func() { readProcs = oldRead })

	m := newSamplerTestManager(t, []Config{
		{Name: "api", Cmd: "podman run --rm --name mem-api img", Env: stubPodmanPATH(t)},
	})
	if err := m.Start("api"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "api", Running, 5*time.Second)
	p, err := m.get("api")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	clientPid.Store(int64(p.pid))
	p.mu.Unlock()

	// Wait until the switch has happened and a few post-switch ticks landed.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && ticks.Load() < switchAt+5 {
		time.Sleep(10 * time.Millisecond)
	}
	var peak float64
	for _, s := range p.History() {
		if s.CPU > peak {
			peak = s.CPU
		}
	}
	// A bound, not a number: whatever the machine, no tracked process can
	// legitimately exceed a couple of times every core being pinned.
	limit := 200.0 * float64(runtime.NumCPU())
	if peak > limit {
		t.Fatalf("peak CPU %.0f%% exceeds %.0f%% (%d cores): the tick that switched attribution from the pgid to the conmon subtree reported the container's whole cumulative jiffies as one interval's work", peak, limit, runtime.NumCPU())
	}
	if snap(m, "api").RSS != 500<<20 {
		t.Fatalf("RSS = %d, want %d: RSS is a level, not a rate, and must switch immediately", snap(m, "api").RSS, uint64(500)<<20)
	}
}
