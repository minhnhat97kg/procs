//go:build !linux

package proc

// readProcSnapshot is a no-op on non-Linux: group-aware /proc sampling is
// Linux-only for now (see sampler_linux.go — it depends on /proc's layout,
// which has no equivalent this package uses elsewhere). Every tracked
// process's pgid simply comes back absent from the (empty) result, so
// sampler.tick zeroes CPU/RSS for everyone instead of reading garbage.
func readProcSnapshot() (procSnapshot, error) {
	return procSnapshot{}, nil
}

// readTaskStats is a no-op off Linux, for the same reason readProcSnapshot
// is: there is no /proc/<pid>/task to read. Backend.CoreCPU then has no
// threads to difference and reports no cores, which is what the Metrics
// view renders as "no per-core data".
func readTaskStats(pids []int) map[int]tidStat {
	return nil
}
