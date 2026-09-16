package proc

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitFileContains polls path until it contains want, like waitForLog does
// for the ring: the writer is a separate goroutine, so the only sound
// synchronisation is to look until a deadline, never to sleep once.
func waitFileContains(t *testing.T, path, want string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil {
			last = string(b)
			if strings.Contains(last, want) {
				return last
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never contained %q within %v; got %q", path, want, timeout, last)
	return ""
}

func countLines(s, substr string) int {
	n := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

func TestLogFileGetsOutputAndRingStillDoes(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	// A nested directory that does not exist yet: procs must create it.
	path := filepath.Join(dir, "nested", "api.log")
	p := newProcess(Config{Name: "api", Cmd: "echo hello; echo world; sleep 30", LogFile: path}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	waitState(t, p, Running, 3*time.Second)

	body := waitFileContains(t, path, "world", 3*time.Second)
	if !strings.Contains(body, "hello") {
		t.Fatalf("file missing first line: %q", body)
	}
	got := strings.Join(p.Logs(), "|")
	if !strings.Contains(got, "hello") || !strings.Contains(got, "world") {
		t.Fatalf("ring missing lines: %q", got)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("log file mode: got %v want 0600", st.Mode().Perm())
	}
	dst, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dst.Mode().Perm() != 0o700 {
		t.Fatalf("log dir mode: got %v want 0700", dst.Mode().Perm())
	}
}

func TestLogFileAppendsAcrossRestart(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "api.log")
	// The generation counter lives in a file, not in cfg.Env: mutating a
	// Config between runs would be a write to state a previous run's
	// goroutines may still be reading.
	if err := os.WriteFile(filepath.Join(dir, "gen"), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const cmd = `n=$(( $(cat gen) + 1 )); echo $n > gen; echo GEN-$n; sleep 30`
	p := newProcess(Config{Name: "api", Cmd: cmd, Cwd: dir, LogFile: path}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, Running, 3*time.Second)
	waitFileContains(t, path, "GEN-1", 3*time.Second)
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	waitState(t, p, Running, 3*time.Second)
	body := waitFileContains(t, path, "GEN-2", 3*time.Second)

	first, second := strings.Index(body, "GEN-1"), strings.Index(body, "GEN-2")
	if first < 0 || second < first {
		t.Fatalf("second run truncated or reordered the file: %q", body)
	}
}

func TestLogFileUnopenableDoesNotStopTheProcess(t *testing.T) {
	skipOnWindows(t)
	dir := t.TempDir()
	// The parent is a regular file, so neither MkdirAll nor OpenFile can win.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "api.log")
	p := newProcess(Config{Name: "api", Cmd: "echo alive; sleep 30", LogFile: path}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	waitState(t, p, Running, 3*time.Second)

	deadline := time.Now().Add(3 * time.Second)
	var logs string
	for time.Now().Before(deadline) {
		logs = strings.Join(p.Logs(), "\n")
		if strings.Contains(logs, "alive") && strings.Contains(logs, path) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logs, "alive") {
		t.Fatalf("process output missing, ring should still work: %q", logs)
	}
	if n := countLines(logs, path); n != 1 {
		t.Fatalf("want exactly one log-file error line, got %d: %q", n, logs)
	}
}

// A burst larger than logQueue must either all land or be accounted for: the
// queue is bounded, so the one thing that must never happen is a silent gap.
func TestLogFileBurstIsEitherWrittenOrReported(t *testing.T) {
	skipOnWindows(t)
	path := filepath.Join(t.TempDir(), "burst.log")
	const n = logQueue * 3
	p := newProcess(Config{
		Name:    "burst",
		Cmd:     "i=0; while [ $i -lt " + strconv.Itoa(n) + " ]; do echo line-$i; i=$((i+1)); done; echo BURST-DONE; sleep 30",
		LogFile: path,
	}, func(Event) {})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	waitState(t, p, Running, 3*time.Second)
	body := waitFileContains(t, path, "BURST-DONE", 15*time.Second)

	written := countLines(body, "line-")
	dropped := countLines(body, "dropped")
	if written != n && dropped == 0 {
		t.Fatalf("lost %d of %d lines with no report: %q", n-written, n, body[max(0, len(body)-200):])
	}
}
