// Package proc_test exercises the real seam nothing else in this repo
// covers: YAML on disk, through config.Load and proc.New, to an actual
// spawned child. It is a separate (black-box) package from proc so it can
// import internal/config without an import cycle (config already imports
// proc).
package proc_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minhnhat97kg/procs/internal/config"
	"github.com/minhnhat97kg/procs/internal/proc"
)

// TestConfigReachesSpawnedChild writes a procs.yaml whose cwd is a
// subdirectory relative to the config file and whose env sets a variable,
// loads it exactly the way cmd/procs does (config.Load -> proc.New ->
// StartAll), and asserts from the child's captured logs that it actually ran
// in that directory and saw that variable. Cwd resolution and Env merging
// were previously only asserted as struct fields on proc.Config — nothing
// confirmed the values actually reached a spawned process.
func TestConfigReachesSpawnedChild(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Resolve symlinks the same way the shell's `pwd` will: on some systems
	// TMPDIR itself is a symlink (e.g. macOS's /tmp -> /private/tmp), and
	// pwd prints the resolved path, not the one we joined above.
	wantDir, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}

	yaml := "worker:\n" +
		"  cmd: \"pwd && echo MYVAR=$MYVAR\"\n" +
		"  cwd: sub\n" +
		"  env:\n" +
		"    MYVAR: hello-integration\n"
	path := filepath.Join(dir, "procs.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgs, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	m, err := proc.New(cfgs)
	if err != nil {
		t.Fatalf("proc.New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
	}()

	// The command is a one-shot (no restart policy): wait for it to finish
	// (Stopped, exit 0) rather than sleeping a fixed amount.
	deadline := time.Now().Add(5 * time.Second)
	var state proc.State
	for time.Now().Before(deadline) {
		snaps := m.List()
		if len(snaps) != 1 {
			t.Fatalf("want 1 process, got %d", len(snaps))
		}
		state = snaps[0].State
		if state == proc.Stopped || state == proc.Failed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state != proc.Stopped {
		t.Fatalf("worker did not exit cleanly, state=%s, logs=%v", state, m.Logs("worker"))
	}

	logs := m.Logs("worker")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, wantDir) {
		t.Fatalf("child did not run in %q, logs:\n%s", wantDir, joined)
	}
	if !strings.Contains(joined, "MYVAR=hello-integration") {
		t.Fatalf("child did not see MYVAR, logs:\n%s", joined)
	}
}
