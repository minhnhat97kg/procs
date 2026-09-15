package proc

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNewRejectsDuplicate(t *testing.T) {
	_, err := New([]Config{{Name: "a", Cmd: "true"}, {Name: "a", Cmd: "true"}})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsUnknownDependency(t *testing.T) {
	_, err := New([]Config{{Name: "web", Cmd: "true", DependsOn: []string{"apy"}}})
	if err == nil || !strings.Contains(err.Error(), `depends_on "apy"`) {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsCycle(t *testing.T) {
	_, err := New([]Config{
		{Name: "a", Cmd: "true", DependsOn: []string{"b"}},
		{Name: "b", Cmd: "true", DependsOn: []string{"a"}},
	})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("err=%v", err)
	}
}

func TestListKeepsConfigOrder(t *testing.T) {
	m, err := New([]Config{{Name: "z", Cmd: "true"}, {Name: "a", Cmd: "true"}, {Name: "m", Cmd: "true"}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range m.List() {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "z,a,m" {
		t.Fatalf("order %s", got)
	}
}

func TestUnknownNameErrors(t *testing.T) {
	m, _ := New([]Config{{Name: "a", Cmd: "true"}})
	if err := m.Start("nope"); err == nil {
		t.Fatal("Start unknown should error")
	}
	if m.Logs("nope") != nil {
		t.Fatal("Logs unknown should be nil")
	}
}

func TestDependsOnWaitsForReady(t *testing.T) {
	skipOnWindows(t)
	m, err := New([]Config{
		{Name: "api", Cmd: "sleep 0.3; sleep 100"},
		{Name: "web", Cmd: "sleep 100", DependsOn: []string{"api"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "api", Running, 3*time.Second)
	waitFor(t, m, "web", Running, 3*time.Second)
	// web's Starting transition must not precede api's Running transition:
	// the dependency wait (<-dp.Ready()) has to actually gate the spawn.
	// (Ready closes the instant the process spawns — Process has no
	// app-level health check — so a wall-clock "web must still be Pending
	// after N ms" assertion cannot distinguish correct behavior from a
	// missing dependency wait: both api and web reach Running within
	// single-digit milliseconds either way.)
	if apiSince, webSince := snap(m, "api").Since, snap(m, "web").Since; webSince.Before(apiSince) {
		t.Fatalf("web (since %v) started before api (since %v)", webSince, apiSince)
	}
	_ = m.StopAll(ctx)
}

func TestStopAllStopsEverything(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{
		{Name: "a", Cmd: "sleep 100"},
		{Name: "b", Cmd: "sleep 100", DependsOn: []string{"a"}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.StartAll(ctx)
	waitFor(t, m, "b", Running, 3*time.Second)
	start := time.Now()
	if err := m.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("StopAll too slow — not parallel or grace not honored")
	}
	for _, s := range m.List() {
		if s.State != Stopped {
			t.Fatalf("%s still %s", s.Name, s.State)
		}
	}
}

func TestRestartIncrementsAndRuns(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{{Name: "a", Cmd: "sleep 100"}})
	_ = m.Start("a")
	waitFor(t, m, "a", Running, 3*time.Second)
	pid1 := snap(m, "a").PID
	if err := m.Restart("a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "a", Running, 5*time.Second)
	if s := snap(m, "a"); s.PID == pid1 || s.Restarts != 1 {
		t.Fatalf("restart: %+v (old pid %d)", s, pid1)
	}
	_ = m.Stop("a")
}

func TestSubscribeReceivesAndDropsWhenSlow(t *testing.T) {
	skipOnWindows(t)
	m, _ := New([]Config{{Name: "a", Cmd: "echo x"}})
	ch, cancel := m.Subscribe()
	defer cancel()
	_ = m.Start("a")
	select {
	case e := <-ch:
		if e.Name != "a" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
	// a subscriber that never reads must not block emit: fill 300 lines quickly
	m2, _ := New([]Config{{Name: "spam", Cmd: "seq 1 300"}})
	_, cancel2 := m2.Subscribe() // never read
	defer cancel2()
	_ = m2.Start("spam")
	// if emit blocked on the unread subscriber, "spam" would never reach Stopped
	waitFor(t, m2, "spam", Stopped, 4*time.Second)
}

func snap(m *Manager, name string) Snapshot {
	for _, s := range m.List() {
		if s.Name == name {
			return s
		}
	}
	return Snapshot{}
}

func waitFor(t *testing.T, m *Manager, name string, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if snap(m, name).State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: want %s got %s", name, want, snap(m, name).State)
}
