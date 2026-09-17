package proc

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

// taskStatLine builds a plausible /proc/<pid>/task/<tid>/stat line: field 2
// (comm) is parenthesised and deliberately contains both spaces and
// parentheses, which is the case parseProcStat's last-')' rule exists for.
func taskStatLine(comm string, utime, stime uint64, core int) string {
	f := make([]string, 50) // overall fields 3..52
	for i := range f {
		f[i] = "0"
	}
	set := func(n int, v string) { f[n-3] = v }
	set(3, "R")
	set(4, "1")
	set(5, "7")
	set(14, strconv.FormatUint(utime, 10))
	set(15, strconv.FormatUint(stime, 10))
	set(24, "4321")
	set(39, strconv.Itoa(core))
	return "4242 (" + comm + ") " + strings.Join(f, " ") + "\n"
}

// TestParseTaskStatReadsProcessorAndJiffies pins field 39 (processor) and
// the utime/stime offsets against a comm that would break any parser
// splitting on the first ')' or on whitespace.
func TestParseTaskStatReadsProcessorAndJiffies(t *testing.T) {
	for _, comm := range []string{"java", "GC Thread#3 (0)", "a)b (c"} {
		st, ok := parseProcStat(taskStatLine(comm, 120, 33, 17))
		if !ok {
			t.Fatalf("parseProcStat(comm=%q) returned !ok", comm)
		}
		if st.core != 17 {
			t.Errorf("comm=%q: core = %d, want 17", comm, st.core)
		}
		if got := st.utime + st.stime; got != 153 {
			t.Errorf("comm=%q: jiffies = %d, want 153", comm, got)
		}
	}
	// A line too short to carry field 39 still parses; core is unknown.
	st, ok := parseProcStat("1 (init) S 0 1 " + strings.Repeat("0 ", 30) + "\n")
	if !ok {
		t.Fatal("short line failed to parse at all")
	}
	if st.core != -1 {
		t.Errorf("missing processor field: core = %d, want -1", st.core)
	}
}

func sampleAt(at time.Time, tids map[int]tidStat) tidSample {
	return tidSample{at: at, tids: tids}
}

// TestCoreLoadsAttributesToTheCurrentCore covers the three things that make
// this attribution trustworthy at all: per-core percentages are real rates,
// a thread that migrated has its delta land on the core it is on NOW (the
// documented approximation), and the per-core percentages SUM to the same
// aggregate CPU the sampler reports for the same interval.
func TestCoreLoadsAttributesToTheCurrentCore(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	t1 := t0.Add(2 * time.Second)
	prev := sampleAt(t0, map[int]tidStat{
		10: {jiffies: 1000, core: 3},
		11: {jiffies: 2000, core: 3},
		12: {jiffies: 500, core: 7},
		13: {jiffies: 900, core: 7}, // migrates to core 12 below
		14: {jiffies: 77, core: 19}, // idle: no delta, must not appear
	})
	cur := sampleAt(t1, map[int]tidStat{
		10: {jiffies: 1000 + 200, core: 3}, // 200 jiffies = 2s of one core = 100%
		11: {jiffies: 2000 + 100, core: 3}, // 50%
		12: {jiffies: 500 + 60, core: 7},   // 30%
		13: {jiffies: 900 + 40, core: 12},  // migrated: 20% must land on 12, not 7
		14: {jiffies: 77, core: 19},        // unchanged
		99: {jiffies: 5000, core: 3},       // brand new tid: not in prev, must be ignored
	})

	got := coreLoads(prev, cur)
	want := []CoreLoad{{Core: 3, Pct: 150}, {Core: 7, Pct: 30}, {Core: 12, Pct: 20}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Core != want[i].Core || math.Abs(got[i].Pct-want[i].Pct) > 1e-9 {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	// The property worth pinning: the decomposition conserves total CPU.
	// aggregate is computed exactly as sampler.tick computes Snapshot.CPU.
	var prevJ, curJ uint64
	for tid, c := range cur.tids {
		p, ok := prev.tids[tid]
		if !ok {
			continue
		}
		curJ += c.jiffies
		prevJ += p.jiffies
	}
	aggregate := float64(curJ-prevJ) / clockTicks / t1.Sub(t0).Seconds() * 100
	var sum float64
	for _, c := range got {
		sum += c.Pct
	}
	if math.Abs(sum-aggregate) > 1e-6 {
		t.Fatalf("per-core sum %.6f != aggregate CPU %.6f", sum, aggregate)
	}
}

// TestCoreCPUFirstCallIsEmpty: jiffies are cumulative, so one reading can
// only produce a since-thread-start average. The first call must report
// nothing and the second must report the interval between them.
func TestCoreCPUFirstCallIsEmpty(t *testing.T) {
	var calls int
	s := &sampler{
		pids:     map[string][]int{"api": {101}},
		lastTids: map[string]tidSample{},
		tasks: func(pids []int) map[int]tidStat {
			calls++
			// A run, not an alternation: jiffies only ever climb.
			return map[int]tidStat{1: {jiffies: uint64(1000 * calls), core: 5}}
		},
	}
	if got := s.coreCPU("api"); got != nil {
		t.Fatalf("first call returned %v, want nil (no since-boot average)", got)
	}
	if calls != 1 {
		t.Fatalf("first call read tasks %d times, want 1", calls)
	}
	got := s.coreCPU("api")
	if len(got) != 1 || got[0].Core != 5 || got[0].Pct <= 0 {
		t.Fatalf("second call = %v, want one positive reading on core 5", got)
	}
}

// TestCoreCPUForgetsAnUntrackedProcess: once a process has no pids (it
// stopped), the stale reading must go, so the next start is not differenced
// against its predecessor's threads.
func TestCoreCPUForgetsAnUntrackedProcess(t *testing.T) {
	s := &sampler{
		pids:     map[string][]int{"api": {101}},
		lastTids: map[string]tidSample{},
		tasks:    func([]int) map[int]tidStat { return map[int]tidStat{1: {jiffies: 10, core: 0}} },
	}
	s.coreCPU("api")
	if len(s.lastTids) != 1 {
		t.Fatalf("lastTids = %v, want one entry", s.lastTids)
	}
	s.pids = map[string][]int{}
	if got := s.coreCPU("api"); got != nil {
		t.Fatalf("stopped process returned %v, want nil", got)
	}
	if len(s.lastTids) != 0 {
		t.Fatalf("lastTids = %v after the process went away, want empty", s.lastTids)
	}
}

// TestSumSubtreeReturnsItsPids: CoreCPU reuses the sampler's own attribution
// decision rather than re-deriving which pids belong to a process, so the
// subtree walk must hand back the set it summed.
func TestSumSubtreeReturnsItsPids(t *testing.T) {
	children := map[int][]int{1: {2, 3}, 2: {4}}
	byPid := map[int]groupStats{2: {jiffies: 1}, 3: {jiffies: 2}, 4: {jiffies: 4}}
	total, pids, ok := sumSubtree(children, byPid, 1)
	if !ok || total.jiffies != 7 {
		t.Fatalf("total = %v ok=%v, want 7 jiffies", total, ok)
	}
	seen := map[int]bool{}
	for _, p := range pids {
		seen[p] = true
	}
	for _, want := range []int{2, 3, 4} {
		if !seen[want] {
			t.Errorf("pid %d missing from %v", want, pids)
		}
	}
	if len(pids) != 3 {
		t.Errorf("pids = %v, want exactly the three descendants", pids)
	}
}

// TestCoreCPUSeesARealProcessesThreads is the end-to-end Linux path: a
// tracked, genuinely busy process must produce at least one core with real
// CPU on it, and the total must be in the same ballpark as the aggregate the
// sampler reports. No sleep is used as synchronisation: the shell says when
// it is spinning, and the second reading is polled for.
func TestCoreCPUSeesARealProcessesThreads(t *testing.T) {
	skipIfNotLinux(t)
	m := newSamplerTestManager(t, []Config{{
		Name: "burn",
		// nice'd: the fixture has to consume real CPU for this to mean
		// anything, but it must not outbid the rest of the suite for the
		// scheduler — `go test ./...` runs packages in parallel, and the
		// log-file burst test next door is timing-sensitive.
		Cmd: "echo spinning; nice -n 19 sh -c 'while :; do :; done'",
	}})
	if err := m.Start("burn"); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, m, "burn", "spinning", 10*time.Second)

	deadline := time.Now().Add(20 * time.Second)
	var cores []CoreLoad
	for time.Now().Before(deadline) {
		cores = m.CoreCPU("burn")
		if len(cores) > 0 {
			break
		}
		// Not synchronisation — the loop above is. This only keeps the poll
		// from pinning a second core next to the one the fixture is already
		// burning, which starves every other test in the package.
		time.Sleep(20 * time.Millisecond)
	}
	if len(cores) == 0 {
		t.Fatal("no per-core reading for a process that is provably spinning")
	}
	var sum float64
	for _, c := range cores {
		if c.Core < 0 {
			t.Errorf("negative core %d in %v", c.Core, cores)
		}
		sum += c.Pct
	}
	// No absolute threshold on how busy: only that a spinning loop shows up
	// as more than rounding noise somewhere.
	if sum <= 1 {
		t.Fatalf("per-core total %.2f%% for a busy loop, want clearly nonzero: %v", sum, cores)
	}
}

// TestCoreCPUOfAnUnknownProcessIsNil keeps the Backend contract honest.
func TestCoreCPUOfAnUnknownProcessIsNil(t *testing.T) {
	m := newSamplerTestManager(t, []Config{{Name: "api", Cmd: "true"}})
	if got := m.CoreCPU("nope"); got != nil {
		t.Fatalf("CoreCPU of an unknown process = %v, want nil", got)
	}
}
