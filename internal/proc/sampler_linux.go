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
		groups:   make(map[int]groupStats, len(matches)),
		byPid:    make(map[int]groupStats, len(matches)),
		children: make(map[int][]int, len(matches)),
		conmon:   map[string]int{},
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

		snap.byPid[pid] = cur
		snap.children[st.ppid] = append(snap.children[st.ppid], pid)

		if comm(line) == "conmon" {
			cmdline, err := os.ReadFile(filepath.Join(filepath.Dir(path), "cmdline"))
			if err != nil {
				continue // exited mid-pass; skip it silently, as everywhere else
			}
			if name := conmonContainerName(cmdline); name != "" {
				snap.conmon[name] = pid
			}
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
