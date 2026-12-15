package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/minhnhat97kg/procs/internal/proc"
)

// The whole point of the package: the UI never learns whether it is talking
// to a Manager or a socket.
var _ proc.Backend = (*Client)(nil)

// serveTest brings up a real Manager-backed server on a temp socket and
// returns it plus a connected client. Everything is torn down by t.Cleanup:
// children stopped, goroutines joined, socket removed.
func serveTest(t *testing.T, cfgs []proc.Config) (*proc.Manager, *Client, string) {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	m, err := proc.New(cfgs)
	if err != nil {
		t.Fatal(err)
	}
	sock, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); Serve(ctx, ln, m) }()
	c, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		cancel()
		<-done
		stopCtx, cc := context.WithTimeout(context.Background(), 30*time.Second)
		defer cc()
		_ = m.StopAll(stopCtx)
		m.Close()
	})
	return m, c, sock
}

func waitState(t *testing.T, be proc.Backend, name string, want proc.State) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range be.List() {
			if s.Name == name && s.State == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never reached %s", name, want)
}

// TestRoundTrip: every Backend method over the socket behaves as it does on
// the Manager itself. Real long-lived children (sleep 60), never `true`.
func TestRoundTrip(t *testing.T) {
	m, c, _ := serveTest(t, []proc.Config{
		{Name: "a", Cmd: "echo hello-a; sleep 60"},
		{Name: "b", Cmd: "sleep 60", DependsOn: proc.RunningDeps("a")},
	})

	if got, want := len(c.List()), len(m.List()); got != want {
		t.Fatalf("List: %d entries over the wire, %d locally", got, want)
	}
	if c.List()[0].Name != "a" || c.List()[1].Name != "b" {
		t.Fatalf("List lost config order: %v", c.List())
	}

	ch, unsub := c.Subscribe()
	defer unsub()

	if err := c.Start("a"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "a", proc.Running)
	waitState(t, m, "a", proc.Running)

	// Logs: the ring the daemon already holds, not just lines since attach.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(strings.Join(c.Logs("a"), "\n"), "hello-a") {
		if time.Now().After(deadline) {
			t.Fatalf("log line never arrived over the wire: %v", c.Logs("a"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c.Logs("nosuch") != nil {
		t.Fatal("Logs of an unknown process should be nil")
	}

	// Events are pushed on the same connection.
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no event pushed to the subscriber")
	}

	if err := c.Restart("a"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "a", proc.Running)
	if got := c.List()[0].Restarts; got != 1 {
		t.Fatalf("Restarts=%d over the wire, want 1", got)
	}

	if err := c.Stop("a"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "a", proc.Stopped)

	if err := c.Start("nosuch"); err == nil || !strings.Contains(err.Error(), "unknown process") {
		t.Fatalf("Start of an unknown process: err=%v", err)
	}

	// StartAll cascades exactly as it does locally: b waits for a.
	if err := c.StartAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "b", proc.Running)

	if err := c.StopAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "b", proc.Stopped)

	if got := c.History("a"); got == nil && len(m.History("a")) != 0 {
		t.Fatal("History lost over the wire")
	}
}

// TestLogBackfill: a client that attaches long after the lines were written
// still sees them.
func TestLogBackfill(t *testing.T) {
	_, c, sock := serveTest(t, []proc.Config{{Name: "a", Cmd: "echo backfilled; sleep 60"}})
	if err := c.Start("a"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "a", proc.Running)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(strings.Join(c.Logs("a"), "\n"), "backfilled") {
		if time.Now().After(deadline) {
			t.Fatal("first client never saw the line")
		}
		time.Sleep(10 * time.Millisecond)
	}
	late, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	if !strings.Contains(strings.Join(late.Logs("a"), "\n"), "backfilled") {
		t.Fatalf("late client got no backfill: %v", late.Logs("a"))
	}
}

// TestUnsubscribeStopsDelivery: unsub must not leak a goroutine and must not
// panic when events keep arriving.
func TestUnsubscribeStopsDelivery(t *testing.T) {
	_, c, _ := serveTest(t, []proc.Config{{Name: "a", Cmd: "for i in 1 2 3 4 5; do echo $i; sleep 0.05; done; sleep 60"}})
	ch, unsub := c.Subscribe()
	if err := c.Start("a"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
	}
	unsub()
	unsub() // idempotent
	waitState(t, c, "a", proc.Running)
}

// TestRudeClientDoesNotWedgeServer: a client that subscribes and then stops
// reading (its socket buffer fills) must not block the Manager or another
// client.
func TestRudeClientDoesNotWedgeServer(t *testing.T) {
	_, good, sock := serveTest(t, []proc.Config{
		{Name: "noisy", Cmd: "i=0; while :; do i=$((i+1)); echo line-$i; done"},
	})
	rude, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rude.Write([]byte(`{"id":1,"method":"Subscribe"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := good.Start("noisy"); err != nil {
		t.Fatal(err)
	}
	waitState(t, good, "noisy", proc.Running)
	time.Sleep(200 * time.Millisecond) // let the rude client's buffers fill
	rude.Close()
	// The good client still gets served.
	waitState(t, good, "noisy", proc.Running)
	if err := good.Stop("noisy"); err != nil {
		t.Fatal(err)
	}
	waitState(t, good, "noisy", proc.Stopped)
}

// TestClientDoneWhenDaemonDies: the TUI's escape hatch. Done() must close,
// and in-flight calls must fail rather than hang.
func TestClientDoneWhenDaemonDies(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	m, err := proc.New([]proc.Config{{Name: "a", Cmd: "sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	sock, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); Serve(ctx, ln, m) }()
	c, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.List() // make sure the connection is established
	cancel()
	<-served
	select {
	case <-c.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Done() never closed after the daemon went away")
	}
	if err := c.Start("a"); err == nil {
		t.Fatal("Start against a dead daemon should fail")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket not removed on shutdown: %v", err)
	}
}

// TestSecondDaemonRefused / TestStaleSocketTakenOver: the two halves of "is
// there already one of me".
func TestSecondDaemonRefused(t *testing.T) {
	_, _, sock := serveTest(t, []proc.Config{{Name: "a", Cmd: "sleep 60"}})
	if _, err := Listen(sock); !errors.Is(err, ErrRunning) {
		t.Fatalf("second Listen: err=%v, want ErrRunning", err)
	}
}

func TestStaleSocketTakenOver(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	sock, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	// A socket file a crashed daemon left behind: nothing is listening.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ln2, err := Listen(sock)
	if err != nil {
		t.Fatalf("stale socket not taken over: %v", err)
	}
	defer ln2.Close()
	c, err := Dial(sock)
	if err != nil {
		t.Fatalf("dial after takeover: %v", err)
	}
	c.Close()
}

func TestDialNoDaemon(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	sock, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Dial(sock); err == nil {
		t.Fatal("Dial with no daemon should fail")
	}
}

// TestSocketPathPerConfig: two projects, two daemons, no collision — and the
// path does not depend on the cwd it was derived from.
func TestSocketPathPerConfig(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	a, err := SocketPath("/home/x/one/procs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	b, err := SocketPath("/home/x/two/procs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("two configs share a socket: %s", a)
	}
	if !strings.HasPrefix(a, "/run/user/1000/procs/") {
		t.Fatalf("socket outside XDG_RUNTIME_DIR: %s", a)
	}
	rel, err := SocketPath("/home/x/one/./procs.yaml")
	if err != nil || rel != a {
		t.Fatalf("path not normalised: %s vs %s (%v)", rel, a, err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	c, err := SocketPath("/home/x/one/procs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c, "/tmp/procs-") {
		t.Fatalf("no XDG_RUNTIME_DIR fallback: %s", c)
	}
}

// TestSocketPermissions: this socket runs arbitrary commands for whoever
// holds it.
func TestSocketPermissions(t *testing.T) {
	_, _, sock := serveTest(t, []proc.Config{{Name: "a", Cmd: "sleep 60"}})
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %o, want 600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(sock))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir mode %o, want 700", di.Mode().Perm())
	}
}

// TestOnlyDoesNotCascade: --only's wire path acts on exactly one process.
func TestOnlyDoesNotCascade(t *testing.T) {
	_, c, _ := serveTest(t, []proc.Config{
		{Name: "a", Cmd: "sleep 60"},
		{Name: "b", Cmd: "sleep 60", DependsOn: proc.RunningDeps("a")},
	})
	if err := c.StartAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "b", proc.Running)
	if err := c.StopOnly("a"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "a", proc.Stopped)
	for _, s := range c.List() {
		if s.Name == "b" && s.State != proc.Running {
			t.Fatalf("--only stop cascaded to b: %s", s.State)
		}
	}
}

// TestCoreCPURoundTrip: Backend gained a method, so the socket has to carry
// it. A genuinely spinning process is used because per-core CPU is a rate —
// the first call is empty by contract, so this polls the client until the
// daemon has two readings to difference, then asserts the decomposition came
// back over the wire intact.
func TestCoreCPURoundTrip(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("per-core CPU is Linux-only")
	}
	_, c, _ := serveTest(t, []proc.Config{{Name: "burn", Cmd: "nice -n 19 sh -c 'while :; do :; done'"}})
	if err := c.Start("burn"); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "burn", proc.Running)

	if got := c.CoreCPU("nope"); got != nil {
		t.Fatalf("CoreCPU of an unknown process = %v, want nil", got)
	}

	deadline := time.Now().Add(20 * time.Second)
	var cores []proc.CoreLoad
	for time.Now().Before(deadline) && len(cores) == 0 {
		cores = c.CoreCPU("burn")
		// The loop is the synchronisation; this only keeps the poll from
		// pinning a core alongside the fixture's own busy loop.
		time.Sleep(20 * time.Millisecond)
	}
	if len(cores) == 0 {
		t.Fatal("CoreCPU over the socket never reported a core for a spinning process")
	}
	var sum float64
	for i, cl := range cores {
		if cl.Core < 0 {
			t.Errorf("core %d is negative: %v", i, cores)
		}
		if i > 0 && cores[i-1].Pct < cl.Pct {
			t.Errorf("cores are not busiest-first over the wire: %v", cores)
		}
		sum += cl.Pct
	}
	if sum <= 1 {
		t.Fatalf("per-core total %.2f%% for a busy loop: %v", sum, cores)
	}
}

// TestHostComesFromTheDaemon: `procs attach` can run on a different machine
// from the daemon, so every "share of the box" figure has to be the
// daemon's. A client that answered from its own runtime would scale charts
// and size the per-core grid against the wrong machine.
func TestHostComesFromTheDaemon(t *testing.T) {
	_, c, _ := serveTest(t, []proc.Config{{Name: "a", Cmd: "sleep 60"}})
	got := c.Host()
	if got.Cores <= 0 {
		t.Errorf("Host().Cores = %d, want a positive core count", got.Cores)
	}
	if runtime.GOOS == "linux" && got.MemTotal == 0 {
		t.Error("Host().MemTotal = 0 on linux, want MemTotal from /proc/meminfo")
	}
}

// TestUnsubscribeStopsServerPushes: dropping the last subscriber used to
// leave the daemon serialising every event onto a connection nobody read
// from, until that connection closed.
//
// Read on the raw wire on purpose. Through Client the channel goes quiet
// either way — the client deletes its own subscriber — so a test at that
// level passes whether or not the server ever hears about it, which is
// exactly the bug.
func TestUnsubscribeStopsServerPushes(t *testing.T) {
	m, _, sock := serveTest(t, []proc.Config{{Name: "a", Cmd: "sleep 60"}})
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dec := json.NewDecoder(conn)

	send := func(id int, method string) {
		t.Helper()
		if _, err := fmt.Fprintf(conn, "{\"id\":%d,\"method\":%q}\n", id, method); err != nil {
			t.Fatal(err)
		}
	}
	// readUntil returns the first frame matching want, or fails on deadline.
	readUntil := func(want func(map[string]any) bool, d time.Duration) map[string]any {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(d))
		for {
			var f map[string]any
			if err := dec.Decode(&f); err != nil {
				t.Fatalf("read: %v", err)
			}
			if want(f) {
				return f
			}
		}
	}
	isEvent := func(f map[string]any) bool { _, ok := f["event"]; return ok }
	isReply := func(id float64) func(map[string]any) bool {
		return func(f map[string]any) bool { return f["id"] == id && !isEvent(f) }
	}

	send(1, "Subscribe")
	readUntil(isReply(1), 5*time.Second)
	if err := m.Start("a"); err != nil {
		t.Fatal(err)
	}
	readUntil(isEvent, 10*time.Second) // the subscription really works

	send(2, "Unsubscribe")
	readUntil(isReply(2), 5*time.Second)

	// Anything already queued may still arrive, so make the Manager emit
	// plenty and require that none of it reaches this connection.
	if err := m.Stop("a"); err != nil {
		t.Fatal(err)
	}
	send(3, "List")
	f := readUntil(func(f map[string]any) bool { return isEvent(f) || isReply(3)(f) }, 10*time.Second)
	if isEvent(f) {
		t.Fatalf("event pushed after Unsubscribe: %+v", f)
	}
}

// TestLogPathSitsBesideTheSocket: the daemon's own output has to land
// somewhere a user can find from what `procs up -d` printed, and a daemon
// per config means the path has to be per config too.
func TestLogPathSitsBesideTheSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	a, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := SocketPath(filepath.Join(t.TempDir(), "procs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	la, lb := LogPath(a), LogPath(b)
	if la == lb {
		t.Errorf("two configs share one log file: %s", la)
	}
	if filepath.Dir(la) != filepath.Dir(a) {
		t.Errorf("log %s is not beside socket %s", la, a)
	}
	if strings.HasSuffix(la, ".sock") || !strings.HasSuffix(la, ".log") {
		t.Errorf("log path %q should end in .log", la)
	}
}
