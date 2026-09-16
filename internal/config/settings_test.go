package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSettings(t *testing.T, xdgHome, body string) {
	t.Helper()
	dir := filepath.Join(xdgHome, "procs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSettingsDefaultsToBraille(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no file written
	if got := LoadSettings().Chart; got != ChartBraille {
		t.Fatalf("got %q, want %q", got, ChartBraille)
	}
}

func TestLoadSettingsReadsChartFromXDGConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	writeSettings(t, dir, "chart: blocks\n")
	if got := LoadSettings().Chart; got != ChartBlocks {
		t.Fatalf("got %q, want %q", got, ChartBlocks)
	}
}

func TestLoadSettingsMissingKeyDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	writeSettings(t, dir, "unrelated: true\n")
	if got := LoadSettings().Chart; got != ChartBraille {
		t.Fatalf("got %q, want %q", got, ChartBraille)
	}
}

func TestLoadSettingsGarbledFileDefaultsWithoutError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	writeSettings(t, dir, "not: [valid: yaml")
	if got := LoadSettings().Chart; got != ChartBraille {
		t.Fatalf("garbled file should default silently, got %q", got)
	}
}

func TestLoadSettingsUnknownChartValueDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	writeSettings(t, dir, "chart: sparkles\n")
	if got := LoadSettings().Chart; got != ChartBraille {
		t.Fatalf("unknown chart value should default, got %q", got)
	}
}

func TestValidChart(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool
	}{{"braille", true}, {"blocks", true}, {"", false}, {"sparkles", false}} {
		if got := ValidChart(c.v); got != c.want {
			t.Errorf("ValidChart(%q) = %v, want %v", c.v, got, c.want)
		}
	}
}
