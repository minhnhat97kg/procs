package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogLocationDefaultsToDirPerProcess(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, `
log_location: ./logs
api:
  cmd: sleep 1
web:
  cmd: sleep 1
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "logs", "api.log")
	if cfgs[0].LogFile != want {
		t.Fatalf("api log file: got %q want %q", cfgs[0].LogFile, want)
	}
	if cfgs[1].LogFile != filepath.Join(dir, "logs", "web.log") {
		t.Fatalf("web log file: %q", cfgs[1].LogFile)
	}
	// The directory is not created at load time.
	if _, err := os.Stat(filepath.Join(dir, "logs")); !os.IsNotExist(err) {
		t.Fatalf("load must not create the log directory: %v", err)
	}
}

func TestLogLocationAbsentMeansNoFile(t *testing.T) {
	cfgs, err := Load(write(t, t.TempDir(), "api:\n  cmd: sleep 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].LogFile != "" {
		t.Fatalf("want no log file, got %q", cfgs[0].LogFile)
	}
}

func TestLogLocationPerProcessOverridesDir(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, `
log_location: logs
api:
  cmd: sleep 1
  log_location: custom/api-out.log
web:
  cmd: sleep 1
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "custom", "api-out.log"); cfgs[0].LogFile != want {
		t.Fatalf("api: got %q want %q", cfgs[0].LogFile, want)
	}
	if want := filepath.Join(dir, "logs", "web.log"); cfgs[1].LogFile != want {
		t.Fatalf("web: got %q want %q", cfgs[1].LogFile, want)
	}
}

func TestLogLocationPerProcessWithoutTopLevel(t *testing.T) {
	dir := t.TempDir()
	cfgs, err := Load(write(t, dir, "api:\n  cmd: sleep 1\n  log_location: /var/log/api.log\nweb:\n  cmd: sleep 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].LogFile != "/var/log/api.log" {
		t.Fatalf("absolute path not kept: %q", cfgs[0].LogFile)
	}
	if cfgs[1].LogFile != "" {
		t.Fatalf("web should have no log file: %q", cfgs[1].LogFile)
	}
}

func TestLogLocationExpandsBracedVarsOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PROCS_TEST_LOGDIR", "fromenv")
	p := write(t, dir, `
log_location: ${PROCS_TEST_LOGDIR}/logs
api:
  cmd: sleep 1
  log_location: ${PROCS_TEST_LOGDIR}/api.log
web:
  cmd: sleep 1
  log_location: $NOT_EXPANDED.log
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "fromenv", "api.log"); cfgs[0].LogFile != want {
		t.Fatalf("api: got %q want %q", cfgs[0].LogFile, want)
	}
	if want := filepath.Join(dir, "$NOT_EXPANDED.log"); cfgs[1].LogFile != want {
		t.Fatalf("$VAR must be left verbatim: got %q want %q", cfgs[1].LogFile, want)
	}
}

func TestLogLocationTopLevelPointingAtFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "logs"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(write(t, dir, "log_location: ./logs\napi:\n  cmd: sleep 1\n"))
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("want a not-a-directory error, got %v", err)
	}
}

func TestLogLocationPerProcessPointingAtDirIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Load(write(t, dir, "api:\n  cmd: sleep 1\n  log_location: ./out\n"))
	if err == nil || !strings.Contains(err.Error(), "api: log_location") {
		t.Fatalf("want a per-process file error naming the process, got %v", err)
	}
}

func TestLogLocationTypoStillErrors(t *testing.T) {
	_, err := Load(write(t, t.TempDir(), "api:\n  cmd: sleep 1\n  log_locaton: ./x.log\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown field "log_locaton"`) {
		t.Fatalf("want unknown field error, got %v", err)
	}
	// A typo at the top level is not silently taken for a process name.
	_, err = Load(write(t, t.TempDir(), "log_locaton: ./logs\napi:\n  cmd: sleep 1\n"))
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("want a line-numbered top-level error, got %v", err)
	}
}
