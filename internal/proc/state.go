// Package proc is the process-management domain: one Process per configured
// command, a Manager that owns them, and the Backend interface the UI uses.
package proc

import "time"

type State int

const (
	Pending State = iota // waiting for dependencies or never started
	Starting
	Running
	Stopping
	Stopped // exit 0, or stopped by the user
	Failed  // exit != 0, or spawn error (Exit == -1)
)

func (s State) String() string {
	return [...]string{"pending", "starting", "running", "stopping", "stopped", "failed"}[s]
}

type RestartPolicy string

const (
	RestartNo        RestartPolicy = "no"
	RestartOnFailure RestartPolicy = "on-failure"
	RestartAlways    RestartPolicy = "always"
)

// Condition is what a Dependency requires of the process it names before its
// dependent may start.
type Condition string

const (
	// DepRunning is the default: the dependency's state is Running, observed
	// edge-wise (see Process.waitFor) so a dependency that flaps faster than
	// the poll interval is still caught.
	DepRunning Condition = "running"
	// DepCompleted is satisfied once the dependency has run and exited, at
	// Stopped or Failed, whatever the exit status. A process that has never
	// started does not satisfy it.
	DepCompleted Condition = "completed"
	// DepCompletedSuccessfully is satisfied only by an exit-0 Stopped run; a
	// Failed dependency never satisfies it, no matter how long you wait.
	DepCompletedSuccessfully Condition = "completed_successfully"
	// DepHealthy is satisfied when the dependency is Running AND its
	// readiness probe reports ready (see Process.runProbe). A dependency
	// with no probe can never carry this condition: internal/config rejects
	// it at load, naming both processes, rather than silently treating it as
	// DepRunning.
	DepHealthy Condition = "healthy"
)

// Dependency is one depends_on edge: a name plus the condition that must
// hold before the dependent may start. DependsOn is an ordered slice, not a
// map, because internal/ui/tree.go nests a process under DependsOn[0] — the
// order must follow the config file (internal/config decodes the map form
// through yaml.Node to preserve it; a Go map iterated directly would
// randomise the tree between renders).
type Dependency struct {
	Name      string
	Condition Condition
}

const (
	DefaultStopGrace = 10 * time.Second
	DefaultLogLines  = 5000
)

type Config struct {
	Name      string
	Cmd       string // run via $SHELL -c
	Cwd       string
	Env       map[string]string
	DependsOn []Dependency
	Restart   RestartPolicy
	StopGrace time.Duration
	// MaxRestarts bounds automatic restarts (scheduleRestart), 0 = unlimited.
	// A user-initiated Restart does not consume this budget and resets it.
	// The budget itself also resets whenever a run lasts >= stableAfter,
	// same rule as the backoff reset (see Process.scheduleRestart).
	MaxRestarts int
	// DotEnv holds values loaded from the config's .env file (internal/config),
	// the lowest-precedence of the three environment sources a child process
	// sees: Env (this process's own env: block) beats the real environment,
	// which beats DotEnv. See Process.run.
	DotEnv map[string]string
	// LogFile is where this process's output is appended, in addition to the
	// in-memory ring, or "" for the ring only (the default). It is always an
	// absolute path by the time it gets here: internal/config resolves it
	// against the config file's directory, the same base cwd uses. See
	// Process.run / logfile.go.
	LogFile string
	// Probe is the readiness probe this process runs while Running, or nil
	// for a process considered ready the moment it is Running (every config
	// written before probes existed). See Probe and Process.runProbe.
	Probe *Probe
}

// Snapshot is the read-only view handed to the UI.
type Snapshot struct {
	Name      string
	State     State
	PID       int
	Exit      int
	Restarts  int
	Since     time.Time // last state change
	DependsOn []string  // copy of the config's list; UI must not alias config state

	// CPU and RSS are sampled by the Manager's sampler (see sampler.go),
	// which sums every process sharing the tracked process's group (Linux
	// only — see sampler_other.go), and read as-is here; both are 0 when not
	// running. CPU is a percentage of one core, as an interval rate — jiffies
	// consumed since the previous tick, not a since-start average.
	CPU float64
	RSS uint64 // bytes

	WaitingOn string // dependency currently blocking a Pending process, "" otherwise

	// RestartAt is when an automatic restart is armed to fire (see
	// Process.scheduleRestart), so the UI can count the backoff down instead
	// of showing a dead "failed" row for up to 30s. Zero when no restart is
	// pending — including after a user Stop, which cancels one.
	RestartAt time.Time
	Cmd       string
	Cwd       string
	// LogFile is where this process's output is also being appended, or ""
	// when only the in-memory ring holds it. The TUI is the only place a
	// user can find out; nothing else prints the resolved path.
	LogFile string
	Env     map[string]string // copy of the config's map; UI must not alias config state

	// HasProbe is true when this process has a configured Probe at all — the
	// UI needs this to distinguish "ready" from "no probe, so trivially
	// ready": a probe-less process is always Ready.
	HasProbe bool
	// Ready reports the last readiness probe result while Running, and is
	// always true when HasProbe is false. Reset to false whenever the
	// current run ends.
	Ready bool
	// ProbeErr is the most recent probe failure's error/status text, or ""
	// when the last probe succeeded (or none has failed yet). Shown in the
	// UI's Health row alongside Ready.
	ProbeErr string
}

// Sample is one sampler tick's CPU/RSS reading for a process, kept in its
// history for Backend.History (see Process.history). Deliberately not part
// of Snapshot: List() already deep-copies a map and a slice per process and
// is called up to 20x/sec by the UI, so adding historyCap samples to every
// Snapshot would multiply that cost for data only the (rarely visible)
// Metrics view needs.
type Sample struct {
	CPU float64
	RSS uint64
}

type EventKind int

const (
	StateChanged EventKind = iota
	LogLine
)

type Event struct {
	Kind  EventKind
	Name  string
	State State  // StateChanged
	Line  string // LogLine
}

// RunningDeps builds the list form's Dependency slice — every name defaulted
// to DepRunning, in the order given. internal/config uses it for the plain
// `depends_on: [a, b]` form; tests use it to avoid spelling out Condition on
// every literal.
func RunningDeps(names ...string) []Dependency {
	if names == nil {
		return nil
	}
	deps := make([]Dependency, len(names))
	for i, n := range names {
		deps[i] = Dependency{Name: n, Condition: DepRunning}
	}
	return deps
}

// DependencyNames extracts just the names, in order — used wherever only the
// graph shape (not the condition) matters: cycle detection, dependents(),
// depths().
func DependencyNames(deps []Dependency) []string {
	if deps == nil {
		return nil
	}
	out := make([]string, len(deps))
	for i, d := range deps {
		out[i] = d.Name
	}
	return out
}

// CoreLoad is one CPU core's share of a process's CPU over the last
// interval, from Backend.CoreCPU. Pct is in the same units as Snapshot.CPU
// (100 = one saturated core), so a core is at most ~100.
type CoreLoad struct {
	Core int
	Pct  float64
}
