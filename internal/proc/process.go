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
	"github.com/nhathuynh/procs/internal/ring"
)

type Process struct {
	cfg Config

	mu          sync.Mutex
	state       State
	since       time.Time
	pid         int
	exit        int
	restarts    int
	userStopped bool
	cmd         *exec.Cmd
	pty         *os.File
	done        chan struct{} // closed when the current run's Wait returned
	ready       chan struct{} // closed the first time we reach Running
	readyOnce   sync.Once

	logs *ring.Buffer
	emit func(Event)
}

func newProcess(cfg Config, emit func(Event)) *Process {
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultStopGrace
	}
	if cfg.Restart == "" {
		cfg.Restart = RestartNo
	}
	done := make(chan struct{})
	close(done) // nothing running yet
	return &Process{
		cfg:   cfg,
		state: Pending,
		since: time.Now(),
		done:  done,
		ready: make(chan struct{}),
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

// setState is the only writer of p.state and the only emitter of StateChanged.
// Callers must NOT hold p.mu.
func (p *Process) setState(s State) {
	p.mu.Lock()
	p.state = s
	p.since = time.Now()
	name := p.cfg.Name
	p.mu.Unlock()
	if s == Running {
		p.readyOnce.Do(func() { close(p.ready) })
	}
	p.emit(Event{Kind: StateChanged, Name: name, State: s})
}

func (p *Process) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	p.logs.Push(line)
	p.emit(Event{Kind: LogLine, Name: p.cfg.Name, Line: line})
}

// Start spawns the process asynchronously. Error only if it is already live.
func (p *Process) Start() error {
	p.mu.Lock()
	switch p.state {
	case Starting, Running, Stopping:
		p.mu.Unlock()
		return fmt.Errorf("%s: already %s", p.cfg.Name, p.state)
	}
	p.userStopped = false
	p.done = make(chan struct{})
	done := p.done
	p.mu.Unlock()

	p.setState(Starting)
	go p.run(done)
	return nil
}

func (p *Process) run(done chan struct{}) {
	defer close(done)

	cmd := exec.Command(shell(), "-c", p.cfg.Cmd)
	cmd.Dir = p.cfg.Cwd
	cmd.Env = os.Environ()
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
		return
	}
	p.mu.Lock()
	p.cmd, p.pty, p.pid = cmd, f, cmd.Process.Pid
	p.mu.Unlock()
	p.setState(Running)

	copied := make(chan struct{})
	go func() {
		defer close(copied)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			p.logs.Push(line)
			p.emit(Event{Kind: LogLine, Name: p.cfg.Name, Line: line})
		}
		// EIO on EOF is normal for a pty; nothing to log.
	}()

	werr := cmd.Wait()
	<-copied
	_ = f.Close()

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
	stopped := p.userStopped
	p.mu.Unlock()

	switch {
	case stopped:
		p.setState(Stopped)
	case code == 0:
		p.setState(Stopped)
	default:
		p.setState(Failed)
	}
}

func (p *Process) pgid() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pid == 0 {
		return 0
	}
	pgid, err := syscall.Getpgid(p.pid)
	if err != nil {
		return p.pid // group == pid after setsid
	}
	return pgid
}

// Stop signals the whole process group with SIGTERM, waits StopGrace, then
// SIGKILLs. It always returns once the process is gone.
func (p *Process) Stop() error {
	p.mu.Lock()
	if p.state != Running && p.state != Starting {
		p.mu.Unlock()
		return nil
	}
	p.userStopped = true
	done := p.done
	p.mu.Unlock()

	p.setState(Stopping)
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

func (p *Process) Ready() <-chan struct{} { return p.ready }

func (p *Process) Wait() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.done
}

func (p *Process) Logs() []string { return p.logs.Lines() }

func (p *Process) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Snapshot{Name: p.cfg.Name, State: p.state, PID: p.pid, Exit: p.exit, Restarts: p.restarts, Since: p.since}
}
