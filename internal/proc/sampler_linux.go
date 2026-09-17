//go:build linux

package proc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// readProcSnapshot takes one pass over every /proc/[pid]/stat and aggregates
// utime+stime (jiffies) and RSS (bytes) per process group id, while also
// recording per-pid totals and a parent->children index off the same reads.
// One glob plus one read per live pid on the whole machine, regardless of
// how many processes are tracked or how deep their trees are — the opposite
// of gopsutil's Children(), which repeats a full /proc scan per tracked
// process, per tick.
//
// The only extra I/O is one /proc/[pid]/cmdline read per process whose comm
// is exactly "conmon" (a handful on any machine), which is how a container
// name is mapped back to the process tree doing the container's work.
func readProcSnapshot() (procSnapshot, error) {
	matches, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return procSnapshot{}, err
	}
	pageSize := uint64(os.Getpagesize())
	snap := procSnapshot{
		groups:    make(map[int]groupStats, len(matches)),
		groupPids: make(map[int][]int, len(matches)),
		byPid:     make(map[int]groupStats, len(matches)),
		children:  make(map[int][]int, len(matches)),
		conmon:    map[string]int{},
	}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // process exited between the glob and the read; skip it
		}
		line := string(data)
		st, ok := parseProcStat(line)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		if err != nil {
			continue
		}
		cur := groupStats{jiffies: st.utime + st.stime, rss: st.rssPages * pageSize}

		g := snap.groups[st.pgid]
		g.jiffies += cur.jiffies
		g.rss += cur.rss
		snap.groups[st.pgid] = g
		snap.groupPids[st.pgid] = append(snap.groupPids[st.pgid], pid)

		snap.byPid[pid] = cur
		snap.children[st.ppid] = append(snap.children[st.ppid], pid)

		if comm(line) == "conmon" {
			cmdline, err := os.ReadFile(filepath.Join(filepath.Dir(path), "cmdline"))
			if err != nil {
				continue // exited mid-pass; skip it silently, as everywhere else
			}
			recordConmon(snap.conmon, cmdline, pid)
		}
	}
	return snap, nil
}

// comm returns field 2 of a /proc/[pid]/stat line, unparenthesised. Same
// last-')' rule as parseProcStat: comm may contain spaces and parentheses.
func comm(line string) string {
	lp := strings.IndexByte(line, '(')
	rp := strings.LastIndexByte(line, ')')
	if lp < 0 || rp < lp {
		return ""
	}
	return line[lp+1 : rp]
}

// readTaskStats reads /proc/<pid>/task/<tid>/stat for every thread of every
// pid, for Backend.CoreCPU. Measured cost: 1.6ms for a 31-thread JVM — paid
// per *selected* process while the Metrics view is open, never per tracked
// process per tick.
//
// Threads of a containerised process are visible here too: the container's
// tasks live in the host /proc like anything else.
func readTaskStats(pids []int) map[int]tidStat {
	out := make(map[int]tidStat, 8*len(pids))
	for _, pid := range pids {
		dir := filepath.Join("/proc", strconv.Itoa(pid), "task")
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue // exited between the tick that listed it and now
		}
		for _, e := range ents {
			tid, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name(), "stat"))
			if err != nil {
				continue
			}
			st, ok := parseProcStat(string(data))
			if !ok {
				continue
			}
			out[tid] = tidStat{jiffies: st.utime + st.stime, core: st.core}
		}
	}
	return out
}
