// Package config loads procs.yaml into proc.Config values.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nhathuynh/procs/internal/proc"
	"gopkg.in/yaml.v3"
)

const FileName = "procs.yaml"

type entry struct {
	Cmd       string            `yaml:"cmd"`
	Cwd       string            `yaml:"cwd"`
	Env       map[string]string `yaml:"env"`
	DependsOn []string          `yaml:"depends_on"`
	Restart   string            `yaml:"restart"`
	StopGrace string            `yaml:"stop_grace"`
}

// Find walks up from start until it finds procs.yaml. It does not look above
// the first directory that contains .git.
func Find(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, FileName)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("%s not found (searched from %s)", FileName, start)
}

// Load parses and validates the file. Process order matches the file.
func Load(path string) ([]proc.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// os.ReadFile returns a *PathError whose own Error() already embeds
		// path (e.g. "open /x: no such file or directory"); wrapping that
		// whole error under our "%s: " prefix duplicates it. Wrap just the
		// underlying error instead — still satisfies errors.Is(err,
		// os.ErrNotExist) since *fs.PathError.Err is the raw syscall error.
		if pe, ok := err.(*fs.PathError); ok {
			err = pe.Err
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: top level must be a map of process name to settings", path)
	}
	base := filepath.Dir(path)
	root := doc.Content[0]
	var cfgs []proc.Config
	for i := 0; i < len(root.Content); i += 2 {
		name := root.Content[i].Value
		var e entry
		dec := yaml.NewDecoder(nodeReader(root.Content[i+1]))
		dec.KnownFields(true)
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%s: %s: %s", path, name, unknownField(err))
		}
		c, err := toConfig(name, e, base)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", path, name, err)
		}
		cfgs = append(cfgs, c)
	}
	// dependency existence + cycle: reuse the Manager's validation.
	if _, err := proc.New(cfgs); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfgs, nil
}

func toConfig(name string, e entry, base string) (proc.Config, error) {
	if e.Cmd == "" {
		return proc.Config{}, errors.New("cmd is required")
	}
	c := proc.Config{
		Name:      name,
		Cmd:       expandBraced(e.Cmd),
		DependsOn: e.DependsOn,
		Restart:   proc.RestartNo,
		StopGrace: proc.DefaultStopGrace,
		Env:       map[string]string{},
	}
	for k, v := range e.Env {
		c.Env[k] = expandBraced(v)
	}
	c.Cwd = base
	if e.Cwd != "" {
		if filepath.IsAbs(e.Cwd) {
			c.Cwd = e.Cwd
		} else {
			c.Cwd = filepath.Join(base, e.Cwd)
		}
	}
	switch proc.RestartPolicy(e.Restart) {
	case "", proc.RestartNo:
	case proc.RestartOnFailure, proc.RestartAlways:
		c.Restart = proc.RestartPolicy(e.Restart)
	default:
		return proc.Config{}, errors.New("restart must be one of no, on-failure, always")
	}
	if e.StopGrace != "" {
		d, err := time.ParseDuration(e.StopGrace)
		if err != nil || d <= 0 {
			return proc.Config{}, fmt.Errorf("stop_grace: invalid duration %q", e.StopGrace)
		}
		c.StopGrace = d
	}
	return c, nil
}

// expandBraced substitutes ${VAR} from the environment and leaves every other
// dollar form ($VAR, $1, $$, $(cmd)) for the shell to handle at run time. A
// malformed ${...} that isn't a valid identifier (e.g. ${1}, ${}, ${A-B}) is
// left verbatim rather than treated as an expansion.
func expandBraced(s string) string {
	return bracedVar.ReplaceAllStringFunc(s, func(m string) string {
		return os.Getenv(m[2 : len(m)-1])
	})
}

var bracedVar = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// nodeReader re-encodes one mapping node so a strict (KnownFields) decoder can
// consume it; yaml.v3 has no strict Node.Decode.
func nodeReader(n *yaml.Node) io.Reader {
	b, _ := yaml.Marshal(n)
	return bytes.NewReader(b)
}

// unknownField turns yaml.v3's `field command not found in type config.entry`
// into `unknown field "command"`; other errors pass through unchanged.
func unknownField(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "field "); i >= 0 {
		rest := msg[i+len("field "):]
		if j := strings.Index(rest, " not found"); j > 0 {
			return fmt.Sprintf("unknown field %q", rest[:j])
		}
	}
	return msg
}
