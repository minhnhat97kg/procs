package config

import (
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Chart mode values for the Metrics view's charts (internal/ui). Braille is
// the default; blocks is the fallback for terminals/fonts without braille
// glyph coverage.
const (
	ChartBraille = "braille"
	ChartBlocks  = "blocks"
)

// Settings is the one-key `~/.config/procs/config.yaml` file. Deliberately
// not a general settings framework — add fields here only when a second one
// is actually needed.
type Settings struct {
	Chart string
}

// settingsFile is the on-disk shape; yaml decoded separately from Settings
// so a garbled/partial file can't leave Settings in a half-valid state.
type settingsFile struct {
	Chart string `yaml:"chart"`
}

// LoadSettings reads "$XDG_CONFIG_HOME/procs/config.yaml" (or
// "~/.config/procs/config.yaml" when $XDG_CONFIG_HOME is unset) and returns
// its Chart setting. A missing file, a missing/unrecognised key, or a file
// that fails to parse all fall back to ChartBraille silently — this must
// never be the reason startup fails.
func LoadSettings() Settings {
	s := Settings{Chart: ChartBraille}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return s
		}
		dir = filepath.Join(home, ".config")
	}
	data, err := os.ReadFile(filepath.Join(dir, "procs", "config.yaml"))
	if err != nil {
		return s
	}
	var raw settingsFile
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return s
	}
	if ValidChart(raw.Chart) {
		s.Chart = raw.Chart
	}
	return s
}

// ValidChart reports whether s is a supported chart setting, for both the
// config file (silently ignored if not) and the --chart flag (rejected if
// not).
func ValidChart(s string) bool {
	return s == ChartBraille || s == ChartBlocks
}
