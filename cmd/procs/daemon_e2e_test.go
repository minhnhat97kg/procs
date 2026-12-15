//go:build linux

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/minhnhat97kg/procs/internal/daemon"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// These tests drive the real binary, because the interesting half of `procs
// up -d` is the re-exec itself: a detached session, a socket that accepts
// before the parent claims success, and a daemon that outlives its launcher.

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

func procsBin(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "procs-bin")
		if err != nil {
			buildErr = err
			return
		}
		builtBin = filepath.Join(dir, "procs")
		out, err := exec.Command("go", "build", "-o", builtBin, "github.com/minhnhat97kg/procs/cmd/procs").CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("go build: %v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtBin
}

// env is a fresh XDG_RUNTIME_DIR per test, inherited by the daemon we spawn,
// so tests never collide with each other or with a real daemon.
type env struct {
	bin, cfg, sock, runtime string
}

func newEnv(t *testing.T, yaml string) env {
	t.Helper()
	e := env{bin: procsBin(t), runtime: t.TempDir()}
	dir := t.TempDir()
	e.cfg = filepath.Join(dir, "procs.yaml")
	if err := os.WriteFile(e.cfg, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", e.runtime)
	sock, err := daemon.SocketPath(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.sock = sock
	t.Cleanup(func() {
		// Never leave a daemon (or its children) behind, whatever failed.
		c, err := daemon.Dial(e.sock)
		if err != nil {
			return
		}
		_ = c.Down()
		c.Close()
	})
	return e
}

func (e env) run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(e.bin, append(args, "-f", e.cfg)...)
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+e.runtime)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return code, string(out)
}

func (e env) dial(t *testing.T) *daemon.Client {
	t.Helper()
	c, err := daemon.Dial(e.sock)
	if err != nil {
		t.Fatalf("dial %s: %v", e.sock, err)
	}
	t.Cleanup(c.Close)
	return c
}

func waitState(t *testing.T, c *daemon.Client, name string, want proc.State) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range c.List() {
			if s.Name == name && s.State == want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never reached %s: %v", name, want, c.List())
}

// daemonPID asks the kernel who is on the other end of the socket — the only
// way to identify the daemon without inventing a pidfile.
func daemonPID(t *testing.T, sock string) int {
	t.Helper()
	nc, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	raw, err := nc.(*net.UnixConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var cred *syscall.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		t.Fatal(err)
	}
	if serr != nil {
		t.Fatal(serr)
	}
	return int(cred.Pid)
}

// sessionOf reads the session id out of /proc/<pid>/stat (field 6, counting
// from the ")" that closes the comm field, which may itself contain spaces).
func sessionOf(t *testing.T, pid int) string {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	rest := string(b[strings.LastIndex(string(b), ")")+1:])
	f := strings.Fields(rest)
	if len(f) < 4 {
		t.Fatalf("unparsable /proc/%d/stat: %s", pid, b)
	}
	return f[3] // state, ppid, pgrp, session
}

const twoProcs = "a:\n  cmd: sleep 60\nb:\n  cmd: sleep 60\n  depends_on: [a]\n"

// TestDaemonLifecycle walks the whole feature: detach, the CLI verbs against
// the running daemon, and down.
func TestDaemonLifecycle(t *testing.T) {
	e := newEnv(t, twoProcs)

	if code, out := e.run(t, "up", "-d"); code != 0 || !strings.Contains(out, e.sock) {
		t.Fatalf("up -d: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(e.sock); err != nil {
		t.Fatalf("socket missing after up -d: %v", err)
	}

	// The parent must not return before the daemon is reachable: this dial
	// is immediate, with no retry of its own.
	c := e.dial(t)
	waitState(t, c, "b", proc.Running)

	// A second daemon for the same config is refused, not silently started.
	if code, out := e.run(t, "up", "-d"); code == 0 || !strings.Contains(out, "already running") {
		t.Fatalf("second up -d: code=%d out=%q", code, out)
	}

	// Detached from the launching shell: its own session, so closing that
	// terminal cannot signal it.
	pid := daemonPID(t, e.sock)
	if sid, mine := sessionOf(t, pid), sessionOf(t, os.Getpid()); sid == mine {
		t.Fatalf("daemon shares our session (%s): it was not detached", sid)
	}

	// Verbs.
	if code, out := e.run(t, "stop", "a"); code != 0 {
		t.Fatalf("stop a: code=%d out=%q", code, out)
	}
	waitState(t, c, "a", proc.Stopped)
	waitState(t, c, "b", proc.Stopped) // cascaded to the dependent

	if code, out := e.run(t, "start", "b"); code != 0 {
		t.Fatalf("start b: code=%d out=%q", code, out)
	}
	waitState(t, c, "a", proc.Running) // cascaded up to the dependency
	waitState(t, c, "b", proc.Running)

	if code, out := e.run(t, "stop", "a", "--only"); code != 0 {
		t.Fatalf("stop --only: code=%d out=%q", code, out)
	}
	waitState(t, c, "a", proc.Stopped)
	for _, s := range c.List() {
		if s.Name == "b" && s.State != proc.Running {
			t.Fatalf("--only cascaded to b: %s", s.State)
		}
	}

	if code, out := e.run(t, "restart", "b", "--only"); code != 0 {
		t.Fatalf("restart --only: code=%d out=%q", code, out)
	}
	waitState(t, c, "b", proc.Running)

	// An unknown name is a usage error naming the config file, not a panic.
	code, out := e.run(t, "start", "nosuch")
	if code != 2 || !strings.Contains(out, "no such process") || !strings.Contains(out, e.cfg) {
		t.Fatalf("start nosuch: code=%d out=%q", code, out)
	}

	// down stops everything, removes the socket and exits the daemon.
	var kids []int
	for _, s := range c.List() {
		if s.PID != 0 {
			kids = append(kids, s.PID)
		}
	}
	if len(kids) == 0 {
		t.Fatal("no running children to check down against")
	}
	if code, out := e.run(t, "down"); code != 0 {
		t.Fatalf("down: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(e.sock); !os.IsNotExist(err) {
		t.Fatalf("socket still there after down: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); err != nil {
			break // daemon gone
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon %d still alive after down", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, kid := range kids {
		if err := syscall.Kill(kid, 0); err == nil {
			t.Errorf("child %d left running after down", kid)
		}
	}
}

// TestUpNamesOnRunningDaemon: `procs up b` on a running daemon
// starts b and the dependency it needs, and nothing else.
func TestUpNamesOnRunningDaemon(t *testing.T) {
	e := newEnv(t, twoProcs+"c:\n  cmd: sleep 60\n")
	// up -d starts everything, so stop it all first, then ask for b alone.
	if code, out := e.run(t, "up", "-d"); code != 0 {
		t.Fatalf("up -d: %d %s", code, out)
	}
	c := e.dial(t)
	waitState(t, c, "c", proc.Running)
	if err := c.StopAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "c", proc.Stopped)

	if code, out := e.run(t, "up", "b"); code != 0 {
		t.Fatalf("up b: %d %s", code, out)
	}
	waitState(t, c, "a", proc.Running)
	waitState(t, c, "b", proc.Running)
	for _, s := range c.List() {
		if s.Name == "c" && s.State == proc.Running {
			t.Fatal("up b started c")
		}
	}
	if code, out := e.run(t, "down"); code != 0 {
		t.Fatalf("down: %d %s", code, out)
	}
}

// TestNoDaemonErrors: every verb that needs a daemon says which config file
// it looked for.
func TestNoDaemonErrors(t *testing.T) {
	e := newEnv(t, twoProcs)
	for _, args := range [][]string{{"attach"}, {"start", "a"}, {"stop", "a"}, {"restart", "a"}, {"down"}} {
		code, out := e.run(t, args...)
		if code == 0 || !strings.Contains(out, "no daemon") || !strings.Contains(out, e.cfg) {
			t.Errorf("%v with no daemon: code=%d out=%q", args, code, out)
		}
	}
}

// TestStaleSocketTakenOver: a crashed daemon leaves its socket behind; the
// next up -d must take it over rather than refuse forever.
func TestStaleSocketTakenOver(t *testing.T) {
	e := newEnv(t, twoProcs)
	if code, out := e.run(t, "up", "-d"); code != 0 {
		t.Fatalf("up -d: %d %s", code, out)
	}
	pid := daemonPID(t, e.sock)
	pre := e.dial(t)
	if err := pre.StopAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitState(t, pre, "a", proc.Stopped)
	// SIGKILL: a crash, so the socket file is left behind with nobody on it.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatal("killed daemon never died")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(e.sock); err != nil {
		t.Skipf("socket already gone (%v); nothing stale to take over", err)
	}
	if code, out := e.run(t, "up", "-d"); code != 0 {
		t.Fatalf("up -d over a stale socket: %d %s", code, out)
	}
	c := e.dial(t)
	waitState(t, c, "a", proc.Running)
	if code, out := e.run(t, "down"); code != 0 {
		t.Fatalf("down: %d %s", code, out)
	}
}

// TestAttachExitsWhenDaemonDies: the client must notice and exit, not hang
// or spin. Headless attach stands in for the TUI here — both run off the
// same context, cancelled by the same Done().
func TestAttachExitsWhenDaemonDies(t *testing.T) {
	// A process that keeps talking: the attached client must have *some*
	// event to print, and one that only fires once would race the subscribe.
	e := newEnv(t, twoProcs+"noisy:\n  cmd: while :; do echo tick; sleep 0.2; done\n")
	if code, out := e.run(t, "up", "-d"); code != 0 {
		t.Fatalf("up -d: %d %s", code, out)
	}
	c := e.dial(t)
	waitState(t, c, "noisy", proc.Running)
	pid := daemonPID(t, e.sock)

	att := exec.Command(e.bin, "attach", "--no-tui", "-f", e.cfg)
	att.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+e.runtime)
	out, err := att.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := att.Start(); err != nil {
		t.Fatal(err)
	}
	// Wait() is called exactly once, by the goroutine at the end; killing is
	// the only cleanup needed if we bail out before then.
	defer func() { _ = att.Process.Kill() }()
	// Wait until it is really attached: it prints a line per event, and
	// noisy produces one every 200ms.
	buf := make([]byte, 1)
	if _, err := out.Read(buf); err != nil {
		t.Fatalf("attach printed nothing: %v", err)
	}

	// Stop the children first so a SIGKILLed daemon leaves nothing behind.
	if err := c.StopAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- att.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("attach exited 0 after the daemon was killed; want a failure")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("attach hung after the daemon died")
	}
}
