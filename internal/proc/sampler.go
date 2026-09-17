package proc

import (
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clockTicks is CLOCKS_PER_SEC — the unit /proc/[pid]/stat's utime/stime
// fields are counted in. It has been 100 on every Linux architecture worth
// supporting since the early 2000s; hardcoded here rather than pulling in
// cgo for sysconf(_SC_CLK_TCK).
const clockTicks = 100

// groupStats is one process group's totals for a single /proc pass.
type groupStats struct {
	jiffies uint64 // utime+stime, summed across every live pid sharing the group
	rss     uint64 // bytes, summed across every live pid sharing the group
}

// procStat is the subset of one process's /proc/[pid]/stat fields the
// sampler needs.
type procStat struct {
	ppid         int
	pgid         int
	utime, stime uint64 // clock ticks
	rssPages     uint64
	core         int // field 39 (processor): the CPU this task last ran on; -1 when absent
}

// procSnapshot is everything one /proc pass yields. groups is the original
// pgid attribution; the other three exist only for containerised processes,
// where the tracked pid (a podman client) shares no group, cgroup or
// ancestry with the container's real processes — the only link back is
// conmon, which names its container in its own argv.
type procSnapshot struct {
	groups map[int]groupStats // by pgid
	// groupPids is groups' membership: pgid -> the pids summed into it.
	// Collected on the same pass that already visits every pid, so it costs
	// one append per live pid and no extra I/O. Backend.CoreCPU needs the
	// pid *set* of a tracked process, and re-deriving it would mean a
	// second /proc walk.
	groupPids map[int][]int
	byPid     map[int]groupStats // by pid, for subtree sums
	children  map[int][]int      // ppid -> child pids
	conmon    map[string]int     // container name -> that container's conmon pid
}

// procReader is the sampler's single seam, swapped by tests to feed
// synthetic /proc data. A func value rather than an interface: there is
// exactly one real implementation per platform and nothing else to vary.
//
// Each sampler captures it once in newSampler rather than reading this var
// per tick. Several tests in this package intentionally leave a Manager
// running past their own end, so a live sampling goroutine outlives the
// test that swapped this in; capturing at construction means such a
// goroutine keeps the reader it was built with and can never execute a
// later test's fake.
type procReader func() (procSnapshot, error)

var readProcs procReader = readProcSnapshot

// readProcSnapshot is implemented per-platform: sampler_linux.go reads /proc
// in one pass; sampler_other.go is a no-op (see its comment).

// parseProcStat parses the content of one /proc/[pid]/stat file. Field 2
// (comm) is parenthesized and, unlike every other field, may itself contain
// spaces and even parentheses (a process can rename itself via
// PR_SET_NAME/argv[0] to nearly anything), so this splits on the LAST ')' in
// the line rather than the first space or the first '(' — everything after
// it is space-separated fields starting at field 3 (state).
func parseProcStat(line string) (procStat, bool) {
	line = strings.TrimRight(line, "\n")
	paren := strings.LastIndexByte(line, ')')
	if paren < 0 || paren+2 > len(line) {
		return procStat{}, false
	}
	rest := strings.Fields(line[paren+2:])
	// field N (1-indexed, overall) lives at rest[N-3], since rest[0] is field 3.
	field := func(n int) (string, bool) {
		i := n - 3
		if i < 0 || i >= len(rest) {
			return "", false
		}
		return rest[i], true
	}
	ppidS, ok0 := field(4)
	pgidS, ok1 := field(5)
	utimeS, ok2 := field(14)
	stimeS, ok3 := field(15)
	rssS, ok4 := field(24)
	if !ok0 || !ok1 || !ok2 || !ok3 || !ok4 {
		return procStat{}, false
	}
	ppid, err0 := strconv.Atoi(ppidS)
	pgid, err1 := strconv.Atoi(pgidS)
	utime, err2 := strconv.ParseUint(utimeS, 10, 64)
	stime, err3 := strconv.ParseUint(stimeS, 10, 64)
	rss, err4 := strconv.ParseUint(rssS, 10, 64)
	if err0 != nil || err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return procStat{}, false
	}
	// field 39 is `processor`, the CPU this task last ran on. Optional
	// rather than required: it has been there since 2.6 but a short line
	// from a stripped or emulated /proc must not invalidate the fields the
	// per-tick pass actually needs. -1 means "unknown", which coreCPU skips.
	core := -1
	if coreS, ok := field(39); ok {
		if c, err := strconv.Atoi(coreS); err == nil {
			core = c
		}
	}
	return procStat{ppid: ppid, pgid: pgid, utime: utime, stime: stime, rssPages: rss, core: core}, true
}

// sampler is Manager's single per-tick /proc scanner. One pass over /proc
// attributes every process to its process group — which is a tracked
// process's own pid, since every process procs spawns is a session leader
// (pty.Start sets Setsid: setsid()'s own postcondition makes the caller both
// session leader and process-group leader of a brand new group) and nothing
// downstream calls setsid again, so every descendant that hasn't escaped
// stays in that group. This replaces walking each tracked process's tree
// with gopsutil's Children(), which globs and reads every /proc/*/stat per
// call, per tracked process, per tick (process_linux.go:341 in gopsutil
// v4.26.8) — O(all processes x depth x tracked) file reads a second on a
// busy box.
//
// Owned by Manager: started in New, stopped in Close via the closed/waitWG
// pair every other Manager-owned goroutine already uses (see
// docs/architecture.md's goroutine-ownership invariant). A Process no longer
// owns any sampling goroutine of its own.
type sampler struct {
	m     *Manager
	read  procReader
	tasks taskReader

	// prev holds the previous tick's totals. Absent means "no previous
	// sample yet" — the sampler just started, the process (re)started since
	// the last tick, or attribution moved between the pgid and a conmon
	// subtree — so that tick reports CPU 0 rather than some since-boot
	// average or, worse, a whole container lifetime as one interval's work.
	prev map[statsKey]groupStats

	// mu guards pids and lastTids, the only sampler state shared with a
	// caller outside the sampling goroutine (Backend.CoreCPU, on the UI's
	// or a daemon handler's goroutine).
	//
	// It is a leaf: nothing under it takes another lock, opens a channel or
	// calls back into Manager, and neither holder ever acquires it while
	// holding m.mu or a p.mu. coreCPU does hold it across its /proc/<pid>/
	// task reads (~1.6ms for a 31-thread JVM), which at worst makes one
	// tick of the sampling goroutine wait that long — cheaper than the
	// copy-out/copy-back dance, and it keeps two concurrent CoreCPU callers
	// from each clobbering the other's previous reading.
	mu   sync.Mutex
	pids map[string][]int // tracked process name -> the pids attributed to it last tick
	// lastTids is the previous per-thread reading per tracked process.
	// Jiffies are cumulative, so a percentage needs two samples: the first
	// CoreCPU for a name records and returns nothing rather than reporting
	// a since-thread-start average as if it were this interval's work.
	lastTids map[string]tidSample
}

// tidStat is one thread's cumulative CPU and the core it last ran on.
type tidStat struct {
	jiffies uint64
	core    int
}

// tidSample is one CoreCPU reading: every thread of a tracked process, and
// when it was taken.
type tidSample struct {
	at   time.Time
	tids map[int]tidStat
}

// taskReader reads /proc/<pid>/task/<tid>/stat for every thread of every
// pid. Implemented per-platform (sampler_linux.go / sampler_other.go) and
// held as a field so tests can substitute one without a package-level seam.
type taskReader func(pids []int) map[int]tidStat

// coreLoads turns two per-thread readings into per-core percentages, busiest
// core first (ties by core number, so the order is stable).
//
// The approximation: /proc/<pid>/task/<tid>/stat field 39 is `processor`,
// the core the thread *last ran on*, not where it spent its jiffies. A
// thread that migrated between the two readings has its whole delta
// attributed to its current core, which over a short interval on a busy box
// smears the picture. There is no cheaper source — per-core-per-task
// accounting needs schedstat or cgroup v2 per-cpu `cpu.stat`, which rootless
// podman does not expose per container — and one aggregate number tells you
// even less.
//
// A thread absent from prev (spawned since) is skipped rather than counted
// from zero: its whole lifetime is not this interval's work. So is a thread
// whose counter went backwards, which is how a recycled tid shows up.
func coreLoads(prev, cur tidSample) []CoreLoad {
	elapsed := cur.at.Sub(prev.at).Seconds()
	if elapsed <= 0 {
		return nil
	}
	per := map[int]float64{}
	for tid, c := range cur.tids {
		p, ok := prev.tids[tid]
		if !ok || c.core < 0 || c.jiffies <= p.jiffies {
			continue
		}
		per[c.core] += float64(c.jiffies-p.jiffies) / clockTicks / elapsed * 100
	}
	out := make([]CoreLoad, 0, len(per))
	for core, pct := range per {
		out = append(out, CoreLoad{Core: core, Pct: pct})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pct != out[j].Pct {
			return out[i].Pct > out[j].Pct
		}
		return out[i].Core < out[j].Core
	})
	return out
}

// coreCPU is Manager.CoreCPU's body: read every thread of every pid the last
// tick attributed to name, and difference it against the previous such
// reading. Deliberately on demand — the per-tick /proc pass costs ~32ms for
// 764 pids and must not grow, while this costs one directory listing plus
// one small read per thread of ONE process, only while the Metrics view is
// looking at it.
func (s *sampler) coreCPU(name string) []CoreLoad {
	s.mu.Lock()
	defer s.mu.Unlock()
	pids := s.pids[name]
	if len(pids) == 0 {
		// Not running, or no tick has attributed anything to it yet. Drop
		// the stale reading so a restart cannot be differenced against its
		// predecessor's threads.
		delete(s.lastTids, name)
		return nil
	}
	cur := tidSample{at: time.Now(), tids: s.tasks(pids)}
	prev, ok := s.lastTids[name]
	s.lastTids[name] = cur
	if !ok {
		return nil
	}
	return coreLoads(prev, cur)
}

// statsKey identifies a cumulative jiffies counter, which only means
// anything when differenced against the same counter. container says which
// source the numbers came from: the tracked pid's process group, or the
// subtree under its container's conmon. They count entirely different
// processes from entirely different start times, so a difference across a
// change of source is meaningless — the key changes and CPU restarts from 0.
// RSS is a level, not a rate, and is unaffected.
type statsKey struct {
	pid       int
	container bool
}

func newSampler(m *Manager) *sampler {
	return &sampler{
		m:        m,
		read:     readProcs,
		tasks:    readTaskStats,
		prev:     map[statsKey]groupStats{},
		pids:     map[string][]int{},
		lastTids: map[string]tidSample{},
	}
}

// run ticks on sampleInterval until m.closed is closed.
func (s *sampler) run() {
	defer s.m.waitWG.Done()
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-s.m.closed:
			return
		case now := <-ticker.C:
			s.tick(now.Sub(last))
			last = now
		}
	}
}

// tick takes one /proc pass and pushes CPU/RSS into every tracked process.
// m.procs is populated only in New and never mutated afterward (see
// Manager.depths' comment on the same fact), so ranging over it here needs
// no m.mu; each Process's own fields are still only ever touched under its
// own p.mu, held only across a couple of field reads/writes — never across
// emit or a channel wait.
func (s *sampler) tick(elapsed time.Duration) {
	snap, err := s.read()
	if err != nil {
		// Best-effort: keep last tick's readings rather than zeroing every
		// tracked process over one transient /proc read error.
		return
	}

	next := make(map[statsKey]groupStats, len(s.prev))
	nextPids := make(map[string][]int, len(s.m.procs))
	for _, p := range s.m.procs {
		p.mu.Lock()
		pid, running := p.pid, p.state == Running
		p.mu.Unlock()

		var cur groupStats
		var pids []int
		var live, container bool
		if running && pid != 0 {
			// p.cfg is written once in newProcess and never mutated.
			if name := commandContainerName(p.cfg.Cmd); name != "" {
				if cpid, ok := snap.conmon[name]; ok {
					cur, pids, live = sumSubtree(snap.children, snap.byPid, cpid)
					container = live
				}
			}
			if !live {
				cur, live = snap.groups[pid]
				pids = snap.groupPids[pid]
			}
		}
		if !live {
			// Not running, or its pgid has no live members this tick (just
			// exited, or raced the /proc read) — zero rather than show a
			// stale reading. Still recorded into history: a zero tick is
			// what makes a gap in the Metrics view's trend visible instead
			// of silently missing (see Process.history).
			p.recordSample(0, 0)
			continue
		}
		key := statsKey{pid: pid, container: container}
		next[key] = cur
		// The pid set CoreCPU works from is exactly the one this tick
		// attributed to p — the pgid group or the conmon subtree — so
		// nothing re-derives which pids belong to a tracked process.
		nextPids[p.cfg.Name] = pids

		var cpu float64
		if prev, ok := s.prev[key]; ok && elapsed > 0 {
			djiffies := int64(cur.jiffies) - int64(prev.jiffies)
			if djiffies > 0 {
				cpu = float64(djiffies) / clockTicks / elapsed.Seconds() * 100
			}
		}
		p.recordSample(cpu, cur.rss)
	}
	s.prev = next
	s.mu.Lock()
	s.pids = nextPids
	s.mu.Unlock()
}

// conmonContainerName extracts the container name from a conmon process's
// /proc/[pid]/cmdline (NUL-separated argv): the argument right after a
// standalone "-n". A value starting with "-" is rejected as the next flag
// rather than a name — podman does not accept such container names, and
// taking one would attribute a whole container to the wrong process.
// Returns "" when there is no usable name.
//
// A conmon started for a `podman exec` carries the SAME "-n <name>" as the
// container's own conmon but supervises only the exec'd command, so taking
// it would read a few MB and 0% CPU instead of the container. Podman
// implements healthchecks as execs, so on any container with one that is
// every interval. Such a conmon is rejected here, on "--exec": it is the
// flag that names the difference directly. The container's conmon is also
// the only one with "--exit-command" (podman's re-entry to clean up when
// the container dies), but that is a side effect of its job rather than a
// statement about execs, and a future podman that stops passing it would
// silently disable container attribution altogether; a missing "--exec"
// can at worst restore today's bug.
func conmonContainerName(cmdline []byte) string {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	for _, a := range args {
		if a == "--exec" {
			return ""
		}
	}
	for i, a := range args {
		if a != "-n" {
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && args[i+1] != "" {
			return args[i+1]
		}
		return ""
	}
	return ""
}

// commandContainerName extracts the container name from a configured Cmd,
// but only when the command is actually a `podman run`: the token after
// "--name", or the value of "--name=X".
//
// The podman check is what keeps the name from colliding with an unrelated
// flag. "--name" is a common option — `myctl --name mem-api watch` tracked
// alongside `podman run --name mem-api ...` would otherwise resolve to the
// same conmon and report the container's CPU and RSS for both, permanently.
// Matching only podman invocations makes that impossible rather than
// merely unlikely.
//
// The split is plain whitespace with no shell-quoting awareness, so a
// "--name" inside a quoted argument to podman itself is still picked up;
// that one is a genuine ambiguity no amount of parsing settles, and it at
// worst names no running container and falls back to the pgid sum.
// Returns "" for every non-podman command and for containers started
// without "--name", which keeps today's behaviour exactly.
func commandContainerName(cmd string) string {
	fields := strings.Fields(cmd)
	if !isPodmanRun(fields) {
		return ""
	}
	for i, tok := range fields {
		var v string
		switch {
		case tok == "--name" && i+1 < len(fields):
			v = fields[i+1]
		case strings.HasPrefix(tok, "--name="):
			v = strings.TrimPrefix(tok, "--name=")
		default:
			continue
		}
		// Surrounding quotes are stripped so `--name "mem-api"` works; no
		// further shell processing is done.
		if v = strings.Trim(v, "\"'"); v != "" {
			return v
		}
	}
	return ""
}

// recordConmon records pid as the conmon for the container named in its
// argv, if any.
//
// Two conmons can legitimately claim one name: podman enforces unique names
// only among existing containers, so a container being recreated can overlap
// its predecessor for an instant. The walk order is filepath.Glob's
// lexicographic order over /proc/<pid>/stat, which is neither pid nor start
// order, so "last one wins" picks an arbitrary one. The rule here is
// explicit: the highest pid wins, i.e. the most recently started conmon,
// which during a recreate is the live container rather than the dying one.
func recordConmon(m map[string]int, cmdline []byte, pid int) {
	name := conmonContainerName(cmdline)
	if name == "" {
		return
	}
	if old, ok := m[name]; ok && old > pid {
		return
	}
	m[name] = pid
}

// sumSubtree sums byPid over every descendant of root, excluding root
// itself (for a container that means conmon's own few hundred KB are left
// out of the container's reading), and returns those descendants' pids —
// the same set, so Backend.CoreCPU reuses the sampler's attribution decision
// instead of making its own. ok is false when root has no descendants at
// all, so the caller can fall back rather than report a zero.
//
// The visited set is not optional: /proc is read non-atomically, so a pid
// can be reparented between two reads in the same pass and leave a cycle in
// the index. Without it this walk can loop forever inside the Manager's
// sampling goroutine.
func sumSubtree(children map[int][]int, byPid map[int]groupStats, root int) (groupStats, []int, bool) {
	var total groupStats
	var pids []int
	visited := map[int]bool{root: true}
	stack := append([]int(nil), children[root]...)
	var found bool
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited[pid] {
			continue
		}
		visited[pid] = true
		found = true
		pids = append(pids, pid)
		st := byPid[pid]
		total.jiffies += st.jiffies
		total.rss += st.rss
		stack = append(stack, children[pid]...)
	}
	return total, pids, found
}

// isPodmanRun reports whether fields is a `podman run` invocation: an
// optional leading "exec" (the shape procs.yaml uses so the container
// replaces the shell rather than sitting under it), then podman — by
// basename, so an absolute path works — then "run" somewhere after it.
// Deliberately syntactic: env-var prefixes, wrappers and pipelines are not
// podman runs as far as this is concerned, and fall back to the pgid sum.
func isPodmanRun(fields []string) bool {
	if len(fields) > 0 && fields[0] == "exec" {
		fields = fields[1:]
	}
	if len(fields) < 2 || path.Base(fields[0]) != "podman" {
		return false
	}
	for _, tok := range fields[1:] {
		if tok == "run" {
			return true
		}
	}
	return false
}
