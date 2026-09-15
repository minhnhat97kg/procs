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

const (
	DefaultStopGrace = 10 * time.Second
	DefaultLogLines  = 5000
)

type Config struct {
	Name      string
	Cmd       string // run via $SHELL -c
	Cwd       string
	Env       map[string]string
	DependsOn []string
	Restart   RestartPolicy
	StopGrace time.Duration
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

	Cmd string
	Cwd string
	Env map[string]string // copy of the config's map; UI must not alias config state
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
