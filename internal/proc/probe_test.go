package proc

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// freeAddr picks a free TCP port by binding then immediately releasing it —
// good enough for a test that reopens the same address shortly after (a
// small, accepted race with anything else on the machine grabbing it first).
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// TestProbeTCPBecomesReady: the process itself is running immediately, but
// nothing is listening on its probed port until ~300ms in. The snapshot
// must show Running-not-ready, then flip to ready once the port answers.
func TestProbeTCPBecomesReady(t *testing.T) {
	skipOnWindows(t)
	addr := freeAddr(t)

	bound := make(chan struct{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		close(bound)
		defer l.Close()
		time.Sleep(2 * time.Second)
	}()

	p := newProcess(Config{
		Name: "svc", Cmd: "sleep 100",
		Probe: &Probe{Kind: ProbeTCP, Addr: addr, Period: 30 * time.Millisecond, Timeout: 200 * time.Millisecond, Failures: 3},
	}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	waitState(t, p, Running, 2*time.Second)
	if snap := p.Snapshot(); !snap.HasProbe || snap.Ready {
		t.Fatalf("snapshot = %+v, want HasProbe and not yet Ready", snap)
	}

	select {
	case <-bound:
	case <-time.After(2 * time.Second):
		t.Fatal("listener never bound")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.Snapshot().Ready {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("process never became ready")
}

// TestProbeExecAndHTTP: one process of each kind, both reaching ready.
func TestProbeExecAndHTTP(t *testing.T) {
	skipOnWindows(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	execP := newProcess(Config{
		Name: "execproc", Cmd: "sleep 100",
		Probe: &Probe{Kind: ProbeExec, Exec: "true", Period: 30 * time.Millisecond, Timeout: time.Second, Failures: 3},
	}, func(Event) {})
	httpP := newProcess(Config{
		Name: "httpproc", Cmd: "sleep 100",
		Probe: &Probe{Kind: ProbeHTTP, URL: srv.URL, Period: 30 * time.Millisecond, Timeout: time.Second, Failures: 3},
	}, func(Event) {})

	for _, p := range []*Process{execP, httpP} {
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		defer p.Stop()
	}

	for _, p := range []*Process{execP, httpP} {
		waitState(t, p, Running, 2*time.Second)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !p.Snapshot().Ready {
			time.Sleep(20 * time.Millisecond)
		}
		if !p.Snapshot().Ready {
			t.Fatalf("%s never became ready", p.cfg.Name)
		}
	}
}

// TestProbeFailuresFlipBackToNotReady: ready, then the endpoint stops
// answering; after Failures consecutive failures it flips back to not ready
// and the process's own log names why.
func TestProbeFailuresFlipBackToNotReady(t *testing.T) {
	skipOnWindows(t)
	addr := freeAddr(t)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	p := newProcess(Config{
		Name: "svc", Cmd: "sleep 100",
		Probe: &Probe{Kind: ProbeTCP, Addr: addr, Period: 30 * time.Millisecond, Timeout: 200 * time.Millisecond, Failures: 3},
	}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	waitState(t, p, Running, 2*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !p.Snapshot().Ready {
		time.Sleep(20 * time.Millisecond)
	}
	if !p.Snapshot().Ready {
		t.Fatal("never became ready")
	}

	l.Close() // stop answering

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !p.Snapshot().Ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if p.Snapshot().Ready {
		t.Fatal("still ready after the listener went away")
	}
	found := false
	for _, line := range p.Logs() {
		if strings.Contains(line, "not ready") {
			found = true
		}
	}
	if !found {
		t.Fatalf("log does not explain the flip back to not ready: %v", p.Logs())
	}
}

// TestProberDiesWithItsRun: once the process exits, Ready is false and no
// prober goroutine is left running — checked via a connection counter that
// must stop growing once the run ends, not by counting goroutines.
func TestProberDiesWithItsRun(t *testing.T) {
	skipOnWindows(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var count int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			atomic.AddInt32(&count, 1)
			c.Close()
		}
	}()

	p := newProcess(Config{
		Name: "short", Cmd: "sleep 0.2",
		Probe: &Probe{Kind: ProbeTCP, Addr: l.Addr().String(), Period: 20 * time.Millisecond, Timeout: 200 * time.Millisecond, Failures: 3},
	}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}

	waitState(t, p, Stopped, 3*time.Second)
	<-p.Wait() // run() has fully returned, including joining the prober

	if p.Snapshot().Ready {
		t.Fatal("ready should be false once the run has ended")
	}
	c1 := atomic.LoadInt32(&count)
	time.Sleep(300 * time.Millisecond)
	c2 := atomic.LoadInt32(&count)
	if c2 != c1 {
		t.Fatalf("prober still probing after its run ended: count %d -> %d", c1, c2)
	}
}

// TestNoProbeMeansReady: a process with no ready block is Ready=true the
// moment it's Running, so existing `condition: running` dependents are
// unaffected — healthy is a load-time error for a probe-less process (see
// internal/config), not something this checks.
func TestNoProbeMeansReady(t *testing.T) {
	skipOnWindows(t)
	p := newProcess(Config{Name: "plain", Cmd: "sleep 100"}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	waitState(t, p, Running, 2*time.Second)
	snap := p.Snapshot()
	if snap.HasProbe {
		t.Fatal("HasProbe should be false with no ready block")
	}
	if !snap.Ready {
		t.Fatal("a probe-less process should be Ready the moment it's Running")
	}
}

// TestDependsOnHealthyWaits: a dependent with condition: healthy must not
// start while the dependency is Running-but-not-ready, and must start once
// it becomes ready.
func TestDependsOnHealthyWaits(t *testing.T) {
	skipOnWindows(t)
	addr := freeAddr(t)
	go func() {
		time.Sleep(300 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		defer l.Close()
		time.Sleep(3 * time.Second)
	}()

	m, err := New([]Config{
		{Name: "db", Cmd: "sleep 100", Probe: &Probe{Kind: ProbeTCP, Addr: addr, Period: 30 * time.Millisecond, Timeout: 200 * time.Millisecond, Failures: 3}},
		{Name: "app", Cmd: "sleep 100", DependsOn: []Dependency{{Name: "db", Condition: DepHealthy}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.StopAll(ctx)
	}()

	if err := m.Start("app"); err != nil {
		t.Fatal(err)
	}

	waitManagerState(t, m, "db", Running, 2*time.Second)
	time.Sleep(150 * time.Millisecond) // well before the 300ms bind
	if got := snapshotOf(t, m, "app").State; got != Pending {
		t.Fatalf("app state = %s, want pending while db is running-but-not-ready", got)
	}

	waitManagerState(t, m, "app", Running, 3*time.Second)
}
