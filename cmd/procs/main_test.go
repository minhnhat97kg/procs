package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeMinimalConfig(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "procs.yaml")
	if err := os.WriteFile(p, []byte("a:\n  cmd: 'true'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestInvalidChartFlagIsUsageError: --chart with anything but braille/blocks
// is rejected before a backend is even loaded, naming both valid options.
func TestInvalidChartFlagIsUsageError(t *testing.T) {
	dir := t.TempDir()
	p := writeMinimalConfig(t, dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	code := run([]string{"ls", "-f", p, "--chart", "sparkles"})
	if code != 2 {
		t.Fatalf("got exit code %d, want 2", code)
	}
}

func TestValidChartFlagsAccepted(t *testing.T) {
	dir := t.TempDir()
	p := writeMinimalConfig(t, dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, v := range []string{"braille", "blocks"} {
		if code := run([]string{"ls", "-f", p, "--chart", v}); code != 0 {
			t.Errorf("--chart %s: got exit code %d, want 0", v, code)
		}
	}
}

// TestResolveChart: an explicit flag wins over the config file, and an
// unset flag falls through to LoadSettings (defaulting to braille with no
// config file present).
func TestResolveChart(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got := resolveChart("blocks"); got != "blocks" {
		t.Fatalf("explicit flag should win: got %q", got)
	}
	if got := resolveChart(""); got != "braille" {
		t.Fatalf("no flag, no config file: got %q, want braille", got)
	}
}
