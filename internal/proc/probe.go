package proc

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"time"
)

// ProbeKind is which readiness check a Probe runs. Exactly one is set on any
// given Probe — internal/config rejects a `ready:` block naming zero or more
// than one at load.
type ProbeKind string

const (
	ProbeTCP  ProbeKind = "tcp"
	ProbeHTTP ProbeKind = "http"
	ProbeExec ProbeKind = "exec"
)

// Probe is a process's readiness check, run repeatedly while it is Running
// (see Process.runProbe). It only ever reports what it observes — success or
// failure — into Process.ready/Process.probeErr; it never starts, stops, or
// restarts anything. Constructing code (internal/config) is expected to have
// already validated exactly one of Addr/URL/Exec is set.
type Probe struct {
	Kind ProbeKind
	Addr string // ProbeTCP: "host:port" to dial
	URL  string // ProbeHTTP: URL to GET
	Exec string // ProbeExec: shell command, run via $SHELL -c like the process itself

	InitialDelay time.Duration // wait this long after Running before the first check
	Period       time.Duration // how often to check; default 1s
	Timeout      time.Duration // per-check timeout; default 2s
	// Failures is how many consecutive failures, once ready, are tolerated
	// before flipping back to not-ready; default 3.
	Failures int
}

// applyDefaults fills in the zero-value fields the same way newProcess fills
// in Config.StopGrace/Restart: called once, when a Process for this Probe is
// constructed.
func (p *Probe) applyDefaults() {
	if p.Period <= 0 {
		p.Period = time.Second
	}
	if p.Timeout <= 0 {
		p.Timeout = 2 * time.Second
	}
	if p.Failures <= 0 {
		p.Failures = 3
	}
}

// check runs one probe attempt, returning nil on success. shellPath is used
// only for ProbeExec, so it runs through the same shell the probed process
// itself does (see Process.run).
func (p *Probe) check(shellPath string) error {
	switch p.Kind {
	case ProbeTCP:
		conn, err := net.DialTimeout("tcp", p.Addr, p.Timeout)
		if err != nil {
			return err
		}
		return conn.Close()
	case ProbeHTTP:
		ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 && resp.StatusCode/100 != 3 {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		return nil
	case ProbeExec:
		ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
		defer cancel()
		// exec.CommandContext gives this its own pipes (Stdout/Stderr left
		// nil connect to /dev/null) — it must not inherit the probed
		// process's pty, and its output is never needed, only its exit code.
		cmd := exec.CommandContext(ctx, shellPath, "-c", p.Exec)
		return cmd.Run()
	default:
		return fmt.Errorf("probe: unknown kind %q", p.Kind)
	}
}

// runProbe drives cfg.Probe's readiness checks for one run of p. It is
// started by run() only once that run reaches Running, and is owned by that
// run: run() closes stop and joins this goroutine before returning, exactly
// like the pty reader (see run()'s doc comment and docs/architecture.md).
//
// This only reports what it observes — it never restarts or stops p. That is
// deliberate: a flapping health check is exactly the kind of thing an
// automated "helpfully" restart on would make worse, and stop/restart is the
// user's (or the restart policy's) call, not the prober's.
func (p *Process) runProbe(probe *Probe, stop <-chan struct{}) {
	select {
	case <-time.After(probe.InitialDelay):
	case <-stop:
		return
	}
	consecFail := 0
	for {
		err := probe.check(shell())
		p.mu.Lock()
		wasReady := p.ready
		p.mu.Unlock()
		if err == nil {
			consecFail = 0
			if !wasReady {
				p.mu.Lock()
				p.ready = true
				p.probeErr = ""
				p.mu.Unlock()
				p.logf("procs: probe succeeded, marked ready")
			}
		} else {
			p.mu.Lock()
			p.probeErr = err.Error()
			p.mu.Unlock()
			if wasReady {
				consecFail++
				if consecFail >= probe.Failures {
					p.mu.Lock()
					p.ready = false
					p.mu.Unlock()
					p.logf("procs: probe failed %d consecutive times, marked not ready: %v", consecFail, err)
					consecFail = 0
				}
			}
		}
		select {
		case <-time.After(probe.Period):
		case <-stop:
			return
		}
	}
}
