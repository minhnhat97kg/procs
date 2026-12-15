package proc

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/minhnhat97kg/procs/internal/ring"
)

// sampleInterval is how often the Manager's sampler refreshes CPU/RSS (see
// sampler.go); a package var (like restartBase) so a test can shrink it.
var sampleInterval = time.Second

// historyCap bounds Process.history: at the default sampleInterval (1s), 120
// samples is the last 2 minutes — enough for the Metrics view's trend,
// small enough to be free to carry per process.
const historyCap = 120

// drainTimeout bounds how long run() waits for the pty-reader goroutine to
// finish after cmd.Wait() returns. Normally the reader ends on its own once
// the last slave fd closes, but an escaped descendant (e.g. a double-forked
// grandchild that survived the process-group kill) can keep the slave open
// forever; after drainTimeout we close the master ourselves to unblock it.
const drainTimeout = time.Second

// restartBase is the initial restart backoff delay; a package var so tests
// can shrink it.
var restartBase = time.Second

const backoffCap = 30 * time.Second // ceiling for the exponential backoff

// stableAfter is how long a run must last to reset the backoff (and the
// max_restarts budget); a package var like restartBase so a test can shrink
// it instead of waiting out the real 10s.
var stableAfter = 10 * time.Second

type Process struct {
	cfg Config

	mu       sync.Mutex
	state    State
	since    time.Time
	pid      int
	exit     int
	restarts int
	cpu      float64 // percent; written by the Manager's sampler (sampler.go), read by Snapshot
	rss      uint64  // bytes; written by the Manager's sampler (sampler.go), read by Snapshot
	// history is every sampler tick's (cpu, rss) reading, oldest first,
	// capped at historyCap — including the zeros written while not running,
	// so a gap in the trend is visible rather than hidden. It survives both
	// process exit (kept for the Metrics view to show what it was doing
	// before it died) and a restart of the same Process (the downtime shows
	// as zeros). Only ever touched under p.mu, like every other field here.
	history     []Sample
	restartAt   time.Time // deadline of an armed automatic restart, zero when none; see scheduleRestart
	consecutive int       // restarts since the last run that lasted >= stableAfter
	runStarted  time.Time // set when a run (manual or automatic) begins Starting
	userStopped bool
	waitingOn   string        // dependency this process is parked on, for the UI; "" when not waiting
	runningGen  uint64        // incremented in setState whenever the new state is Running; see waitRunning.
	done        chan struct{} // closed when the current run's Wait returned

	// ready and probeErr are written only by runProbe (owned by the current
	// run — see run()) and reset by transitionToStartingLocked for the next
	// one. ready is always true when cfg.Probe is nil: a process without a
	// readiness probe is considered ready the moment it is Running. probeErr
	// is the last probe failure's text, kept around (even once ready again,
	// or after the run ends) so the UI's Health row can show why.
	ready    bool
	probeErr string

	logs *ring.Buffer
	// emit publishes an Event. It is called from run() and its pty-reader
	// goroutine, either of which may outlive a Stop() call or even the
	// Process's own logical lifetime (see run()'s drainTimeout comment on the
	// escaped-descendant case), so emit must be safe to call from a goroutine
	// that outlives its run and must never block. Manager.emit's non-blocking
	// send (a full subscriber's channel is skipped, not waited on) is what
	// guarantees that; do not replace it with anything that can block.
	emit func(Event)
}

func newProcess(cfg Config, emit func(Event)) *Process {
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultStopGrace
	}
	if cfg.Restart == "" {
		cfg.Restart = RestartNo
	}
	if cfg.Probe != nil {
		cfg.Probe.applyDefaults()
	}
	done := make(chan struct{})
	close(done) // nothing running yet
	return &Process{
		cfg:   cfg,
		state: Pending,
		since: time.Now(),
		done:  done,
		ready: cfg.Probe == nil, // trivially ready when there is no probe to run
		logs:  ring.New(DefaultLogLines),
		emit:  emit,
	}
}

func shell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "/bin/sh"
}

// setState is the writer of p.state and emitter of StateChanged for every
// transition except two, which are inlined under p.mu instead: Stop()'s
// eligibility-check-and-transition to Stopping, and
// transitionToStartingLocked's transition to Starting (used by both Start
// and startIfNotStopped). Callers must NOT hold p.mu.
func (p *Process) setState(s State) {
	p.mu.Lock()
	p.state = s
	p.since = time.Now()
	if s == Running {
		p.runningGen++
	}
	name := p.cfg.Name
	p.mu.Unlock()
	p.emit(Event{Kind: StateChanged, Name: name, State: s})
}

func (p *Process) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	p.logs.Push(line)
	p.emit(Event{Kind: LogLine, Name: p.cfg.Name, Line: line})
}

// transitionToStartingLocked moves the process to Starting. Caller holds p.mu.
func (p *Process) transitionToStartingLocked() {
	p.state = Starting
	p.since = time.Now()
	p.done = make(chan struct{})
	p.runStarted = time.Now() // measures the whole attempt, for the stability check
	// A new run starts not-ready (trivially true when there's no probe): the
	// previous run's readiness says nothing about this one.
	p.ready = p.cfg.Probe == nil
}

// Start spawns the process asynchronously. Error only if it is already live.
// Start is the user entry point: it clears userStopped, so a process the
// user previously stopped can be started again.
func (p *Process) Start() error {
	p.mu.Lock()
	switch s := p.state; s {
	case Starting, Running, Stopping:
		// s, not p.state: p.state can change the instant p.mu is released
		// below (another goroutine's run()/setState racing us), so the
		// error message must use the value read under the lock, not
		// re-read it afterward — the pre-existing form of this (reading
		// p.state again on the return line, after Unlock) was a real,
		// race-detector-confirmed bug, just one no test happened to call
		// Start() rapidly/concurrently enough on a live process to trigger
		// before Manager.Start began cascading (see
		// TestStartDoesNotStackWaiters, which now does exactly that).
		p.mu.Unlock()
		return fmt.Errorf("%s: already %s", p.cfg.Name, s)
	}
	p.userStopped = false
	p.transitionToStartingLocked()
	done := p.done
	p.mu.Unlock()
	p.emit(Event{Kind: StateChanged, Name: p.cfg.Name, State: Starting})
	go p.run(done)
	return nil
}

// startIfNotStopped atomically moves a non-live process to Starting unless the
// user has stopped it. It is the entry point for automatic starts (restart
// policy, dependency waiters), where a racing Stop() must win.
func (p *Process) startIfNotStopped() bool {
	p.mu.Lock()
	if p.userStopped || p.state == Starting || p.state == Running || p.state == Stopping {
		p.mu.Unlock()
		return false
	}
	p.transitionToStartingLocked()
	done := p.done
	p.mu.Unlock()
	p.emit(Event{Kind: StateChanged, Name: p.cfg.Name, State: Starting})
	go p.run(done)
	return true
}

func (p *Process) run(done chan struct{}) {
	defer close(done)

	// The log file (if configured) is opened once per run and appended to,
	// never truncated: a restart must not overwrite the crash you started
	// this run to read. It is owned by this run exactly like the pty reader
	// below — opened here, closed by the deferred close before run()
	// returns, so a shutdown never leaves a half-written last line.
	//
	// A file that cannot be opened is reported once, here, into the
	// process's own log stream (so it shows up in the TUI) and then dropped:
	// the process itself runs regardless, with the in-memory ring only.
	// There is no per-line retry.
	var sink *logSink
	if p.cfg.LogFile != "" {
		s, err := openLogSink(p.cfg.LogFile)
		if err != nil {
			p.logf("procs: cannot write %s: %v (keeping in-memory logs only)", p.cfg.LogFile, err)
		} else {
			sink = s
			defer func() {
				if n := sink.close(); n > 0 {
					p.logf("procs: dropped %d log lines writing %s", n, p.cfg.LogFile)
				}
			}()
		}
	}

	cmd := exec.Command(shell(), "-c", p.cfg.Cmd)
	cmd.Dir = p.cfg.Cwd
	// Precedence low to high (later entries win when a child looks up a
	// duplicated key): .env, then procs' own real environment, then this
	// process's own env: block — see docs/configuration.md.
	cmd.Env = make([]string, 0, len(p.cfg.DotEnv)+len(p.cfg.Env)+16)
	for k, v := range p.cfg.DotEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, os.Environ()...)
	for k, v := range p.cfg.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	// pty.Start sets Setsid+Setctty: the child becomes a session leader with
	// its own process group, which is what Stop() signals.
	f, err := pty.Start(cmd)
	if err != nil {
		p.mu.Lock()
		p.exit = -1
		p.mu.Unlock()
		p.logf("procs: spawn failed: %v", err)
		p.setState(Failed)
		p.scheduleRestart(-1)
		return
	}
	p.mu.Lock()
	p.pid = cmd.Process.Pid
	stopped := p.userStopped
	p.mu.Unlock()
	// A Stop() that arrived while we were still Starting must not be
	// overwritten by an announcement of Running: the user already asked for
	// this run to end.
	if !stopped {
		p.setState(Running)
	}

	// The prober is owned by this run, exactly like the pty reader below:
	// started only once we're actually Running, stopped and joined before
	// run() returns. proberDone stays nil (and is simply not joined below)
	// when there is no probe or this run never reached Running.
	var proberStop chan struct{}
	var proberDone chan struct{}
	if p.cfg.Probe != nil && !stopped {
		proberStop = make(chan struct{})
		proberDone = make(chan struct{})
		go func() {
			defer close(proberDone)
			p.runProbe(p.cfg.Probe, proberStop)
		}()
	}

	copied := make(chan struct{})
	go func() {
		defer close(copied)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if sink != nil {
				sink.push(line) // never blocks; see logSink
			}
			p.logs.Push(line)
			p.emit(Event{Kind: LogLine, Name: p.cfg.Name, Line: line})
		}
		// EIO on EOF is normal for a pty; nothing to log.
	}()

	werr := cmd.Wait()

	// Join the prober now, before anything else about the run's end is
	// decided: the run is ending, so its readiness says nothing more (see
	// the reset below), and — like the pty reader — it must not outlive
	// run(). Unlike the pty reader this is a clean stop, not a bounded
	// best-effort drain: nothing about the prober can block past its own
	// Timeout on a single in-flight check.
	if proberDone != nil {
		close(proberStop)
		<-proberDone
	}
	p.mu.Lock()
	p.ready = p.cfg.Probe == nil // this run is over; only "no probe" is trivially still ready
	p.mu.Unlock()

	// CPU/RSS are not zeroed synchronously here: the Manager's sampler (see
	// sampler.go) owns p.cpu/p.rss now, not this run, and zeroes them itself
	// — within one sampleInterval — once this process's pgid stops showing up
	// in /proc. run() no longer has a sampling goroutine of its own to join.
	//
	// Best-effort: give the reader goroutine a bounded window to drain
	// whatever output is already sitting in the pty. In the normal case
	// (no escaped descendants) it finishes almost immediately here, since
	// our process was the only slave holder and its exit delivers EOF.
	//
	// An escaped descendant (e.g. a double-forked/setsid grandchild that
	// survived the process-group kill) can keep the slave held open
	// indefinitely; closing our master fd does NOT interrupt an
	// already-blocked Read on it in that case (verified: neither Close nor
	// SetReadDeadline unblocks a read that is already parked waiting on an
	// escaped holder — this is a genuine kernel/runtime limitation, not
	// something we can paper over from here). So we must not wait for
	// <-copied unboundedly, or even after Close(): run() (and therefore
	// Stop()/Wait(), which key off `done`) has to return regardless. The
	// reader goroutine is left to exit on its own whenever the pty
	// actually closes (i.e. once the escaped descendant dies); it only
	// touches p.logs/p.emit, both safe for a stray goroutine to still call.
	select {
	case <-copied:
	case <-time.After(drainTimeout):
	}
	_ = f.Close() // release our reference; best-effort, not a synchronization point

	code := 0
	if werr != nil {
		if ee, ok := werr.(*exec.ExitError); ok {
			code = ee.ExitCode() // -1 when killed by signal
		} else {
			code = -1
		}
	}
	p.mu.Lock()
	p.exit = code
	stopped = p.userStopped
	p.mu.Unlock()

	switch {
	case stopped:
		p.setState(Stopped)
	case code == 0:
		p.setState(Stopped)
	default:
		p.setState(Failed)
	}
	p.scheduleRestart(code)
}

func (p *Process) backoff() time.Duration {
	p.mu.Lock()
	n := p.consecutive
	p.mu.Unlock()
	d := restartBase
	for i := 0; i < n; i++ {
		d *= 2
		if d >= backoffCap {
			return backoffCap
		}
	}
	return d
}

// scheduleRestart is called from run() after the final state is set.
func (p *Process) scheduleRestart(code int) {
	p.mu.Lock()
	policy, stopped := p.cfg.Restart, p.userStopped
	stable := time.Since(p.runStarted) >= stableAfter
	if stable {
		p.consecutive = 0
	}
	consecutive, maxRestarts := p.consecutive, p.cfg.MaxRestarts
	p.mu.Unlock()

	if stopped || policy == RestartNo || (policy == RestartOnFailure && code == 0) {
		return
	}
	// max_restarts (0 = unlimited) counts only automatic restarts, via the
	// same p.consecutive that backoff uses and that stableAfter resets
	// above — a manual Restart (Manager.Restart) resets it separately, as
	// the user explicitly asking for another try. The process is left in
	// whatever terminal state run() already set (Failed, typically); no new
	// state is invented for "gave up".
	if maxRestarts > 0 && consecutive >= maxRestarts {
		p.logf("procs: max_restarts (%d) reached, giving up", maxRestarts)
		return
	}
	delay := p.backoff()
	p.logf("procs: restarting in %s", delay)
	p.mu.Lock()
	p.restartAt = time.Now().Add(delay)
	p.mu.Unlock()
	time.AfterFunc(delay, func() {
		p.mu.Lock()
		p.restartAt = time.Time{}
		p.mu.Unlock()
		if p.startIfNotStopped() {
			p.mu.Lock()
			p.restarts++
			p.consecutive++
			p.mu.Unlock()
		}
	})
}

func (p *Process) pgid() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pid == 0 {
		return 0
	}
	pgid, err := syscall.Getpgid(p.pid)
	if err != nil {
		// Most likely already reaped: p.pid may since have been recycled by
		// the OS, so it must not be treated as a signalable group anymore.
		return 0
	}
	return pgid
}

// Stop signals the whole process group with SIGTERM, waits StopGrace, then
// SIGKILLs. It always returns once the process is gone.
func (p *Process) Stop() error {
	p.mu.Lock()
	// userStopped is set unconditionally, even when the process is not
	// currently live: this is also what cancels a restart already scheduled
	// by scheduleRestart's time.AfterFunc (startIfNotStopped checks it
	// before spawning). Without this, calling Stop() in the window between
	// a run ending and its pending backoff timer firing would be a silent
	// no-op and the restart loop would continue regardless.
	p.userStopped = true
	// ...which also means any armed restart will refuse to fire, so the
	// deadline the UI counts down is no longer real.
	p.restartAt = time.Time{}
	if p.state != Running && p.state != Starting {
		done := p.done
		p.mu.Unlock()
		// The run that got us here may still be mid-return (e.g. inside
		// scheduleRestart/backoff, having just armed a restart timer that
		// will see userStopped and refuse). Wait for it so Stop's caller
		// never observes a straggling goroutine from the last run once
		// Stop has returned; done is already closed in the common case
		// (process fully quiesced), so this does not block.
		<-done
		return nil
	}
	// The eligibility check and the Stopping transition happen under the
	// same lock acquisition (unlike every other transition, which goes
	// through setState after releasing p.mu): otherwise run() could race in
	// between the check and the write and land a terminal state (Failed)
	// that setState(Stopping) would then stomp, stranding state in
	// Stopping forever with no goroutine left to move it.
	p.state = Stopping
	p.since = time.Now()
	name := p.cfg.Name
	done := p.done
	p.mu.Unlock()
	p.emit(Event{Kind: StateChanged, Name: name, State: Stopping})

	// Stop may race Start: wait (briefly) until run() has recorded the pid,
	// otherwise there is nothing to signal and <-done would block forever.
	pgid := p.pgid()
	for pgid == 0 {
		select {
		case <-done: // spawn failed before we got a pid
			return nil
		case <-time.After(10 * time.Millisecond):
			pgid = p.pgid()
		}
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(p.cfg.StopGrace):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
	}
	return nil
}

// terminalIsFinal reports whether a Stopped/Failed state is the end of the
// road for a dependency in this state — no further run is coming — given its
// restart policy and the user-stop latch. It mirrors exactly the conditions
// Process.scheduleRestart itself uses to decide whether to arm a restart
// timer, so a waiter's idea of "final" can never disagree with what actually
// happens next: userStopped or RestartNo is always final; RestartOnFailure
// is final only at Stopped (which, given userStopped is false here, only
// happens at exit 0 — see run()); RestartAlways never is (another run is
// always coming) until userStopped catches up with it.
func terminalIsFinal(policy RestartPolicy, userStopped bool, state State) bool {
	if userStopped || policy == RestartNo {
		return true
	}
	return policy == RestartOnFailure && state == Stopped
}

// waitFor waits until p satisfies cond, or gives up, returning whether it was
// satisfied and — only when it was not satisfied *and* the reason is worth
// surfacing to a human — a message describing why. A one-shot Ready() latch
// cannot be used for DepRunning here: after a restart it is already closed,
// so a dependent waiting on it would spawn before this process actually came
// back up — depends_on would silently stop meaning anything after the first
// start.
//
// A level check alone (just comparing p.state to Running on each poll) is
// also insufficient for DepRunning: a flapping dependency (e.g.
// restart:always crashing faster than it can be observed) can run for less
// than the 20ms poll interval, so every single poll can land while it is
// Pending/Failed/back to Starting again and never once catch it mid-Running
// — parking the dependent forever even though the dependency did, repeatedly,
// reach Running. runningGen turns this from a level check into an edge
// check: it is bumped under p.mu inside setState every time the new state is
// Running, so comparing against the generation read at entry catches the
// edge even when the level itself was never observed. This edge check is
// DepRunning-only: the two completion conditions below deliberately do NOT
// use runningGen as a "has run" signal, because a spawn failure (bad cwd, a
// missing shell, …) goes straight to Failed without ever reaching Running —
// runningGen would then stay 0 forever, and a dependent waiting on
// completed/completed_successfully would park with no way to ever notice
// that its dependency is not coming back. Terminal state (Stopped/Failed) is
// the fact that actually answers "did it finish", regardless of whether it
// ever ran successfully enough to reach Running first.
//
// A terminal state is not necessarily the final word, though: a dependency
// with restart:on-failure/always due for another run (terminalIsFinal false)
// may yet reach Stopped/exit-0 on its next attempt, so this keeps polling
// through a Failed/Stopped state that is about to be superseded rather than
// resolving prematurely — otherwise a flapping restart:always build would
// either satisfy `completed` on its very first crash or perma-fail a
// `completed_successfully` dependent on the same crash, neither of which is
// what "wait for it to finish" means when it hasn't actually finished.
//
// There is no deadline for DepRunning, an as-yet-unfinished completion
// condition, or a terminal state that will be superseded by a scheduled
// restart: a dependency that is never started, never finishes, or keeps
// restarting forever leaves the caller's waiter goroutine parked here
// forever (see Manager.Start's comment on why that leak is bounded by
// Manager.Close). A DepCompletedSuccessfully dependency whose *final*
// terminal state (per terminalIsFinal) is Failed, or Stopped with a nonzero
// exit, is different: that is permanently unsatisfiable, so this returns
// immediately rather than polling for something that can never become true.
func (p *Process) waitFor(cond Condition, closed <-chan struct{}) (ok bool, unmet string) {
	p.mu.Lock()
	startGen := p.runningGen
	p.mu.Unlock()
	for {
		p.mu.Lock()
		state, stopped, gen, exit, name, policy, ready := p.state, p.userStopped, p.runningGen, p.exit, p.cfg.Name, p.cfg.Restart, p.ready
		p.mu.Unlock()

		terminal := state == Stopped || state == Failed
		final := terminal && terminalIsFinal(policy, stopped, state)

		switch cond {
		case DepCompleted:
			if final {
				return true, ""
			}
		case DepCompletedSuccessfully:
			if state == Stopped && exit == 0 {
				return true, ""
			}
			if final {
				return false, fmt.Sprintf("%s: %s (exit %d), depends_on requires completed_successfully", name, state, exit)
			}
		case DepHealthy:
			// A level check, not runningGen's edge check: unlike DepRunning,
			// a dependency that flapped through Running-and-ready faster than
			// the 20ms poll interval was never actually usable by the
			// dependent during that instant either, so there is nothing to
			// catch retroactively — the dependent needs it healthy *now*, not
			// "was healthy at some point".
			if state == Running && ready {
				return true, ""
			}
			if final {
				return false, fmt.Sprintf("%s: %s (exit %d), depends_on requires healthy", name, state, exit)
			}
		default: // DepRunning
			if state == Running || gen > startGen {
				return true, ""
			}
		}
		if stopped {
			// Only reachable here for a completion condition when state is
			// not yet terminal (Pending/Starting/Stopping): terminalIsFinal
			// is unconditionally true whenever userStopped is true, so a
			// terminal state with stopped==true was already resolved by the
			// switch above (either as satisfied or as the logged give-up).
			// This is the same silent give-up DepRunning always had.
			return false, ""
		}
		select {
		case <-closed:
			return false, ""
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (p *Process) Wait() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.done
}

func (p *Process) Logs() []string { return p.logs.Lines() }

// setWaitingOn records which dependency is holding this process back, so the
// UI can say why a row is Pending instead of showing a bare "pend". Cleared
// with "" once the wait ends, however it ended.
func (p *Process) setWaitingOn(s string) {
	p.mu.Lock()
	p.waitingOn = s
	p.mu.Unlock()
}

// recordSample is called by the Manager's sampler (sampler.go) every tick,
// with the same cpu/rss values it writes into p.cpu/p.rss — including the
// zeros it writes for a process that isn't running, so History shows a gap
// rather than hiding it. Appending is amortized O(1): the slice is trimmed
// from the front once it exceeds historyCap rather than copied wholesale.
func (p *Process) recordSample(cpu float64, rss uint64) {
	p.mu.Lock()
	p.cpu, p.rss = cpu, rss
	p.history = append(p.history, Sample{CPU: cpu, RSS: rss})
	if len(p.history) > historyCap {
		p.history = p.history[len(p.history)-historyCap:]
	}
	p.mu.Unlock()
}

// History returns a copy of every sampled (cpu, rss) reading kept for this
// process, oldest first. The caller's slice shares no backing array with
// p.history, so mutating it cannot corrupt what a later sample appends.
func (p *Process) History() []Sample {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Sample(nil), p.history...)
}

func (p *Process) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	var env map[string]string
	if p.cfg.Env != nil {
		env = make(map[string]string, len(p.cfg.Env))
		for k, v := range p.cfg.Env {
			env[k] = v
		}
	}
	return Snapshot{
		Name:      p.cfg.Name,
		State:     p.state,
		PID:       p.pid,
		Exit:      p.exit,
		Restarts:  p.restarts,
		Since:     p.since,
		DependsOn: DependencyNames(p.cfg.DependsOn),
		CPU:       p.cpu,
		RSS:       p.rss,
		Cmd:       p.cfg.Cmd,
		WaitingOn: p.waitingOn,
		RestartAt: p.restartAt,
		Cwd:       p.cfg.Cwd,
		LogFile:   p.cfg.LogFile,
		Env:       env,
		HasProbe:  p.cfg.Probe != nil,
		Ready:     p.ready,
		ProbeErr:  p.probeErr,
	}
}
