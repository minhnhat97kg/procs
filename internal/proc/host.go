package proc

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// HostInfo describes the machine the processes are actually running on.
//
// It has to come from the Manager, not from whoever is drawing: `procs
// attach` can run on a different machine from the daemon, and a chart scaled
// to the viewer's 8 cores while the work runs on the daemon's 22 is not
// merely imprecise, it is a different claim. The same goes for the per-core
// grid, which would draw the wrong number of cells.
type HostInfo struct {
	Cores    int
	MemTotal uint64 // bytes; 0 when it cannot be read (non-Linux, stripped /proc)
}

// Host reports the machine this Manager is sampling.
func (m *Manager) Host() HostInfo {
	return HostInfo{Cores: runtime.NumCPU(), MemTotal: memTotal()}
}

// memTotal is MemTotal from /proc/meminfo, read once. Returns 0 when it
// cannot be read, which callers take as "no host scale, fall back".
var memTotal = sync.OnceValue(func() uint64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		// "MemTotal:       32908500 kB" — the unit is always kB here, but
		// require it rather than assume it.
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			return 0
		}
		kb, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
})
