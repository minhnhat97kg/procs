package proc

import (
	"strconv"
	"strings"
	"sync/atomic"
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
}

// procSnapshot is everything one /proc pass yields. groups is the original
// pgid attribution; the other three exist only for containerised processes,
// where the tracked pid (a podman client) shares no group, cgroup or
// ancestry with the container's real processes — the only link back is
// conmon, which names its container in its own argv.
type procSnapshot struct {
	groups   map[int]groupStats // by pgid
	byPid    map[int]groupStats // by pid, for subtree sums
	children map[int][]int      // ppid -> child pids
	conmon   map[string]int     // container name -> that container's conmon pid
}

// procReader is the sampler's single seam, swapped by tests to feed
// synthetic /proc data. A func value rather than an interface: there is
// exactly one real implementation per platform and nothing else to vary.
//
// It is atomic because several tests in this package intentionally leave a
// Manager running past their own end, so a swap always races at least one
// live sampling goroutine; a plain package var trips -race.
type procReader func() (procSnapshot, error)

var readProcs atomic.Pointer[procReader]

func init() {
	r := procReader(readProcSnapshot)
	readProcs.Store(&r)
}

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
	return procStat{ppid: ppid, pgid: pgid, utime: utime, stime: stime, rssPages: rss}, true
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
	m *Manager

	// prev holds the previous tick's totals, keyed by pgid (== a tracked
	// process's pid). Absent means "no previous sample yet" — either the
	// sampler just started or the process (re)started since the last tick —
	// so the first tick after a process starts reports CPU 0 rather than
	// some since-boot average.
	prev map[int]groupStats
}

func newSampler(m *Manager) *sampler {
	return &sampler{m: m, prev: map[int]groupStats{}}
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
	snap, err := (*readProcs.Load())()
	if err != nil {
		// Best-effort: keep last tick's readings rather than zeroing every
		// tracked process over one transient /proc read error.
		return
	}

	next := make(map[int]groupStats, len(s.prev))
	for _, p := range s.m.procs {
		p.mu.Lock()
		pid, running := p.pid, p.state == Running
		p.mu.Unlock()

		var cur groupStats
		var live bool
		if running && pid != 0 {
			// p.cfg is written once in newProcess and never mutated.
			if name := commandContainerName(p.cfg.Cmd); name != "" {
				if cpid, ok := snap.conmon[name]; ok {
					cur, live = sumSubtree(snap.children, snap.byPid, cpid)
				}
			}
			if !live {
				cur, live = snap.groups[pid]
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
		next[pid] = cur

		var cpu float64
		if prev, ok := s.prev[pid]; ok && elapsed > 0 {
			djiffies := int64(cur.jiffies) - int64(prev.jiffies)
			if djiffies > 0 {
				cpu = float64(djiffies) / clockTicks / elapsed.Seconds() * 100
			}
		}
		p.recordSample(cpu, cur.rss)
	}
	s.prev = next
}

// conmonContainerName extracts the container name from a conmon process's
// /proc/[pid]/cmdline (NUL-separated argv): the argument right after a
// standalone "-n". A value starting with "-" is rejected as the next flag
// rather than a name — podman does not accept such container names, and
// taking one would attribute a whole container to the wrong process.
// Returns "" when there is no usable name.
func conmonContainerName(cmdline []byte) string {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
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

// commandContainerName extracts the container name from a configured Cmd:
// the token after "--name", or the value of "--name=X". The split is plain
// whitespace with no shell-quoting awareness, so a "--name" buried in a
// quoted argument for some other program is picked up too; that is harmless,
// since the name then matches no running conmon and sampling falls back to
// the pgid sum. Returns "" when there is no "--name" (containers started
// without one, and every non-container command, land here and keep today's
// behaviour exactly).
func commandContainerName(cmd string) string {
	fields := strings.Fields(cmd)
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

// sumSubtree sums byPid over every descendant of root, excluding root
// itself (for a container that means conmon's own few hundred KB are left
// out of the container's reading). ok is false when root has no descendants
// at all, so the caller can fall back rather than report a zero.
//
// The visited set is not optional: /proc is read non-atomically, so a pid
// can be reparented between two reads in the same pass and leave a cycle in
// the index. Without it this walk can loop forever inside the Manager's
// sampling goroutine.
func sumSubtree(children map[int][]int, byPid map[int]groupStats, root int) (groupStats, bool) {
	var total groupStats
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
		st := byPid[pid]
		total.jiffies += st.jiffies
		total.rss += st.rss
		stack = append(stack, children[pid]...)
	}
	return total, found
}
