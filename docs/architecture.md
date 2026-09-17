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
	CoreCPU(name string) []CoreLoad
	Start(name string) error
	Stop(name string) error
	Restart(name string) error
	StartAll(ctx context.Context) error
	StopAll(ctx context.Context) error
	Subscribe() (<-chan Event, func())
	Close()
}
```

There is no reference to `Manager` anywhere in `internal/ui`. That is what
made daemon mode (below) a second `Backend` speaking over a socket and no UI
changes at all. Keep it that way.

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

### Per-core CPU, and where a thread last ran

`Backend.CoreCPU(name)` decomposes one process's CPU across the cores its
threads ran on, for the Metrics view's per-core block. It is **on demand**,
plumbed exactly like `History`: computed for the *selected* process only,
only while that view is visible. The per-tick pass above already costs ~32ms
for 764 pids and must not grow, so nothing per-thread happens there.

Which pids belong to the process is not re-derived: the tick that already
visits every pid also records the pid set it attributed — the pgid group, or
the conmon subtree for a containerised command — and `CoreCPU` reads every
`/proc/<pid>/task/<tid>/stat` in that set. Measured: ~2.2ms for a
206-thread process, ~0.3ms for a 30-thread one, per call. Container threads
are visible in the host `/proc` like anything else, so this works for the
containerised case too.

**The approximation.** Field 39 of a task's `stat` is `processor`: the core
that thread **last ran on**, not where it spent its jiffies. A thread that
migrated between two readings has its whole delta attributed to its current
core, so over a short interval on a busy box the picture smears. It is still
far more informative than one aggregate number, and there is no cheaper
source: per-core-per-task accounting needs schedstat, or cgroup v2 per-cpu
`cpu.stat`, which rootless podman does not expose per container. The
decomposition does conserve total CPU — the per-core percentages sum to the
aggregate `Snapshot.CPU` for the same interval, which is the property the
tests pin.

Jiffies are cumulative, so a percentage needs two readings. The previous
per-thread reading is kept on the sampler, keyed by process name, with its
timestamp; the first call for a name records and returns nothing rather than
reporting a since-thread-start average, and a process that stops has its
reading dropped so a restart is never differenced against its predecessor's
threads. That state sits behind a mutex on the sampler which is a **leaf**:
nothing taken under it takes another lock, opens a channel or calls back
into `Manager`, and no holder ever acquires it while holding `Manager.mu` or
a `Process.mu`. It is held across the `/proc` reads, which at worst makes one
sampling tick wait ~2ms.

Linux-only in the same way as the rest: `sampler_other.go` reads no threads,
so `CoreCPU` reports no cores and the UI block simply does not appear.

## The daemon {#the-daemon}

`procs up -d` runs the same stack with nobody watching it, and `procs attach`
points the same TUI at it later. Nothing in `internal/ui` knows which it is
talking to: `internal/daemon` is one `Backend` implementation (`Client`, over
a socket) and one server that holds a real `*proc.Manager`. If a daemon
feature ever needs a change in `internal/ui`, the change is in the wrong
package.

```
procs attach ── ui.Run(Backend) ── daemon.Client ─┐
                                                  │ unix socket, NDJSON
procs up -d ──> procs up --daemon-serve ── daemon.Serve ── *proc.Manager ── children
```

Detaching is a re-exec of this binary with the hidden `--daemon-serve`, in a
new session (`Setsid`) with stdio on `/dev/null` — not a fork, so there is no
half-initialised runtime to reason about, and closing the launching terminal
cannot signal it. The parent polls the socket until it accepts (bounded,
10s) before printing success: a `-d` that returns before the daemon is
reachable makes every `procs up -d && procs start x` racy.

### Wire protocol

Newline-delimited JSON, both directions, over one connection:

```
client -> server   {"id":7,"method":"Start","name":"api"}
server -> client   {"id":7}                                 // ok, no value
server -> client   {"id":7,"err":"unknown process: api"}     // failed
server -> client   {"id":7,"result":[{"Name":"api",...}]}    // List/Logs/History/CoreCPU
server -> client   {"id":0,"event":{"Kind":1,"Name":"api","Line":"..."}}
```

`method` is the `Backend` method name verbatim, plus `Subscribe` (turns on
event pushes for that connection) and `Down` (stop everything, then exit).
`id` is a per-connection counter; `id` 0 is reserved for unsolicited event
pushes. That is the entire protocol — no version negotiation, no framing
beyond the newline, no auth beyond the socket's mode. The socket lives at
`$XDG_RUNTIME_DIR/procs/<project>-<hash of the config's absolute path>.sock`
(or `/tmp/procs-$UID/`), directory 0700 and socket 0600, and a directory not
owned by the current uid is refused: whoever can connect can run arbitrary
commands.

Log backfill needs no protocol support. The UI re-reads `Logs(name)` rather
than accumulating pushed lines (see *Data flow* above), so a client that
attaches to a week-old daemon gets the whole ring on its first read; events
remain a hint, never the data.

### Locking and slow clients

The server takes no lock of its own around a `Manager` call — every request
is handled in its own goroutine straight against the Manager, which locks
itself — so nothing here can invert against `Manager.mu`. Its only mutex
guards the connection set, and is never held across a Manager call.

Each connection has one writer goroutine behind a bounded queue (256
frames). A reply blocks until the connection dies, because someone is
waiting for it; an *event* is dropped when the queue is full, the same trade
`Manager.emit` already makes one layer down. What a drop costs is the hint
that something changed, not data — the UI re-reads `List()`/`Logs()` on its
own tick — and it is what keeps one wedged client from stalling the Manager
or anyone else's events. Subscriber channels are never closed on the client
side either: a closed channel would make the UI's `select` spin. `Done()` is
the death signal, and `procs attach` turns it into a clean exit.
