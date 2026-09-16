# Architecture

```
cmd/procs        flags, config discovery, signal handling, headless mode
  └─ internal/config    procs.yaml -> []proc.Config   (validation delegated to proc.New)
  └─ internal/proc      Process (one per command) + Manager (owns them all)
  └─ internal/ui        bubbletea model + view, talks only to proc.Backend
       └─ internal/ring fixed-size log line buffer
```

## The Backend seam

`internal/ui` imports `internal/proc` for exactly one interface:

```go
type Backend interface {
	List() []Snapshot
	Logs(name string) []string
	History(name string) []Sample
	Start(name string) error
	Stop(name string) error
	Restart(name string) error
	StartAll(ctx context.Context) error
	StopAll(ctx context.Context) error
	Subscribe() (<-chan Event, func())
	Close() error
}
```

There is no reference to `Manager` anywhere in `internal/ui`. A daemon mode — a
background `procs` plus an `attach` client — needs a second `Backend` speaking
over a socket and no UI changes at all. Keep it that way.

## Data flow

Core events are a *hint*, never the data:

```
Process.setState / log line  ->  Manager.emit  ->  subscriber channel (buffer 256)
                                                        |
UI: eventMsg sets dirty  ->  50ms tick  ->  be.List() / be.Logs()  ->  render
```

`emit` sends non-blockingly and **drops** on a full subscriber. That is safe
because the UI never reads an event's payload: it only sets a dirty flag and
re-reads everything from `List()`/`Logs()`. A drop costs at most one frame.

Never make `emit` blocking. `Process.Stop` transitively waits on it, so a
blocking `emit` deadlocks any consumer that also calls `Stop`.

## Invariants

Each of these was a shipped bug at least once. Breaking one does not fail a
build — it produces a process that silently never starts, or a hang.

**`state` is written in exactly three places.** `setState` plus two documented
inlined transitions (`Stop`'s move to `Stopping`, `transitionToStartingLocked`).
`setState` is the only emitter of `StateChanged`. Callers must not hold `p.mu`
when calling it.

**Every stop path ends in SIGKILL,** and signals go to the process group
(`syscall.Kill(-pgid, sig)`), never a bare pid. `pgid()` returns 0 rather than a
reaped pid — signalling `-pid` after the kernel recycles it hits a stranger.

**`userStopped` is the latch that says "the user asked for this to be down".**
It is set before the liveness check, so it also cancels an armed restart timer.
Anything that starts a process automatically must go through
`startIfNotStopped`, which re-checks it under `p.mu`. `Manager.Start` clears it,
because that path *is* the user asking.

**Waiting on a dependency is edge-based, not level-based.** `waitRunning` polls,
so it also compares a `runningGen` counter bumped on every entry to `Running`. A
dependency that flaps faster than the poll interval would otherwise never be
observed running, and its dependents would park forever. The predecessor of this
— a one-shot `Ready()` latch — had the mirror bug: it stayed closed after the
first run, so nothing waited on a *restarted* dependency.

**Cascades clear the whole set's latch before starting any of it.** Clearing one
process at a time races: a dependent's waiter reads its dependency's latch, sees
it still set, and gives up permanently. Three separate bugs came from this one
shape.

**A waiter must never be silently dropped.** `Manager.Start` dedupes waiters by
name; a `Start` that arrives while a waiter is exiting bumps a generation the
waiter re-checks before it deletes itself, so the request is never lost.

**Goroutines are owned by the run that spawned them.** `run()` joins its pty
reader before returning; the pty drain is bounded at one second because closing
the master does not unblock a read parked on an escaped descendant — verified,
not assumed. The readiness prober (`internal/proc/probe.go`) is the same
shape: started only once a run reaches Running, stopped and joined by that
same `run()` before it returns — unlike the pty drain this is a clean
stop-and-wait, not a bounded best-effort one, since nothing in a single probe
check can block past its own `timeout`. `ready` is reset every time a run
ends, whether that run ever had a probe or not. The log-file writer
(`internal/proc/logfile.go`, present only when `log_location` is set) is the
third goroutine of this shape: opened by `run()`, closed by the same `run()`
before it returns, with the pty drain's bounded wait rather than the prober's
clean join — a write parked on a dead mount must not keep `Stop` from
returning. Its input channel is deliberately never closed, because the pty
reader that feeds it is the one goroutine that *can* outlive its run; a send
to a channel nobody reads is a counted drop, a send on a closed one is a
panic. CPU/RSS sampling is not owned
by any one run: it is a single goroutine belonging to `Manager` (see below),
started in `New` and stopped in `Close` the same way every other
Manager-owned goroutine is.

## Testing notes

`restartBase` and `sampleInterval` are package `var`s so tests can shrink them.
`Manager` carries two `nil`-by-default hooks (`testBeforeWaiterExit`,
`testBeforeRestartStart`) that let a test land a sub-microsecond race
deterministically; natural timing reproduced it 0 times in ~600 attempts. They
are called with no lock held.

Process-spawning tests use `sh` and skip on Windows. Run everything with
`-race`; several of the invariants above only fail under it.

CPU/RSS are sampled by one goroutine owned by `Manager` (`internal/proc/sampler.go`),
not per-process: every process `procs` spawns is a session leader (`pty.Start`
sets `Setsid`), so its pid is also its process group id, and every descendant
that hasn't escaped that group carries the same pgid. Each tick, the sampler
takes one pass over `/proc/[0-9]*/stat`, sums jiffies and RSS per pgid, and
attributes the total to whichever tracked process owns that pgid — so `cmd: go
run ./x`'s real work, running in a child of the `sh` wrapper, is counted
without walking any process tree. This is why a naive fix (gopsutil's
`Children()`) was rejected: it globs and re-reads every `/proc/*/stat` on the
machine per call, per tracked process, per tick. CPU is an interval rate
(jiffies consumed since the previous tick), not a since-process-start average.
One exception to the pgid rule: a containerised command (`podman run --name
X ...`) is *not* in the tracked process's group, cgroup or ancestry — the
tracked pid is the idle podman client. The same pass therefore also builds a
parent->children index and a container-name -> conmon-pid map (one extra
`cmdline` read per `conmon` process, a handful per machine), and a tracked
process whose `cmd` names a live container is summed over conmon's
descendants instead. The subtree walk carries a visited set: `/proc` is read
non-atomically, so a stale or reparented ppid can leave a cycle in the index
and a naive walk would spin the Manager's sampling goroutine forever. The
`/proc` read sits behind `readProcs`, an atomic func-value seam so tests can
feed a synthetic snapshot without podman; it is atomic rather than a plain
var because several tests leave a Manager (and its sampler) running past
their own end. This is Linux-only: `sampler_linux.go` does the `/proc` read (`//go:build
linux`), and `sampler_other.go` (`//go:build !linux`) is a no-op that leaves
CPU/RSS at 0 on every other platform.
