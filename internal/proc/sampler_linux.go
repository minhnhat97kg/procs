//go:build linux

package proc

import (
	"os"
	"path/filepath"
)

// readProcGroups takes one pass over every /proc/[pid]/stat and aggregates
// utime+stime (jiffies) and RSS (bytes) per process group id. One glob plus
// one read per live pid on the whole machine, regardless of how many
// processes are tracked or how deep their trees are — the opposite of
// gopsutil's Children(), which repeats a full /proc scan per tracked
// process, per tick.
func readProcGroups() (map[int]groupStats, error) {
	matches, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return nil, err
	}
	pageSize := uint64(os.Getpagesize())
	groups := make(map[int]groupStats, len(matches))
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // process exited between the glob and the read; skip it
		}
		st, ok := parseProcStat(string(data))
		if !ok {
			continue
		}
		g := groups[st.pgid]
		g.jiffies += st.utime + st.stime
		g.rss += st.rssPages * pageSize
		groups[st.pgid] = g
	}
	return groups, nil
}
