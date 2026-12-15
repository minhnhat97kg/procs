package ui

import (
	"runtime"

	"github.com/minhnhat97kg/procs/internal/proc"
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
// it saturated every core.
//
// It is a package var so the model can point it at the *backend's* host —
// `procs attach` can run on a different machine from the daemon, and a chart
// scaled to the viewer's 8 cores while the work runs on the daemon's 22 is a
// different claim, not a rounding error. The default is this machine, which
// is right for the in-process case and is what tests get.
var hostCPUPercent = func() float64 { return float64(runtime.NumCPU()) * 100 }

// hostMemBytes is the machine's total RAM, 0 when it cannot be read — the
// signal to fall back to peak scaling rather than divide by nothing. Same
// backend-provided story as hostCPUPercent; reading /proc/meminfo lives in
// internal/proc, which is the package that already owns /proc.
// The default is 0 — "unknown", so charts fall back to peak scaling — and
// not a read of this machine's /proc/meminfo: Run sets both from the
// backend before the first frame, and a local default would be silently
// wrong the one time it got used, in daemon mode against another machine.
var hostMemBytes = func() float64 { return 0 }

// useHostInfo points both scales at the machine the backend is sampling. A
// zero Cores means the backend could not say (an old daemon, a non-Linux
// host), and the defaults above stand.
func useHostInfo(h proc.HostInfo) {
	if h.Cores > 0 {
		hostCPUPercent = func() float64 { return float64(h.Cores) * 100 }
	}
	hostMemBytes = func() float64 { return float64(h.MemTotal) }
}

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
