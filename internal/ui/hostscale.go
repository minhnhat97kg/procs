package ui

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// The Metrics charts are scaled against the whole machine — every core and
// all of RAM — not against the series' own peak. Peak-scaling makes every
// process look equally busy: a service idling at 0.4% and one pinning four
// cores draw the same full-height chart, and the shape changes meaning the
// moment a new peak arrives, so two charts side by side cannot be compared
// and one chart cannot be compared with itself a minute ago. Against a fixed
// host scale, height means "share of this machine" and stays comparable.
//
// The cost is deliberate: a 400 MB JVM on a 32 GB box draws near the
// baseline. The header line still carries the exact current value, so the
// number is never lost — only the chart trades resolution for meaning.

// hostCPUPercent is 100% per core: what a process would report in /proc if
// it saturated every core. Not a probe — Go already knows.
var hostCPUPercent = func() float64 { return float64(runtime.NumCPU()) * 100 }

// hostMemBytes is MemTotal from /proc/meminfo, read once. Returns 0 when it
// cannot be read (non-Linux, or a stripped /proc), which is the signal to
// fall back to peak scaling rather than divide by nothing.
var hostMemBytes = sync.OnceValue(func() float64 {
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
		return float64(kb * 1024)
	}
	return 0
})

// chartScale picks a chart's full-scale value: the host's capacity, except
// where the series has already exceeded it, in which case the peak wins so
// nothing is silently clipped off the top.
//
// RSS really can exceed MemTotal: it is summed per process, so pages shared
// across a container's processes are counted once each. CPU can exceed every
// core only transiently, across a sampling boundary.
func chartScale(host, peak float64) float64 {
	if host <= 0 || peak > host {
		return peak
	}
	return host
}
