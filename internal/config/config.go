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

	"github.com/minhnhat97kg/procs/internal/proc"
	"gopkg.in/yaml.v3"
)

const FileName = "procs.yaml"

type entry struct {
	Cmd string            `yaml:"cmd"`
	Cwd string            `yaml:"cwd"`
	Env map[string]string `yaml:"env"`
	// DependsOn is decoded as a raw node, not []string or a map, because it
	// accepts two shapes: a plain list of names (`[db, cache]`, all
	// DepRunning) or a map of name to {condition}. Only the map form needs
	// order preserved through yaml.Node — same trick Load already uses for
	// the top-level process map — since a Go map decoded directly would
	// randomise the tree in internal/ui/tree.go between renders.
	DependsOn   yaml.Node   `yaml:"depends_on"`
	LogLocation string      `yaml:"log_location"`
	Restart     string      `yaml:"restart"`
	StopGrace   string      `yaml:"stop_grace"`
	MaxRestarts int         `yaml:"max_restarts"`
	Ready       *readyEntry `yaml:"ready"`
}

// readyEntry is the `ready:` block: exactly one of TCP/HTTP/Exec, plus the
// shared timing knobs. All durations are Go duration strings, same as
// stop_grace.
type readyEntry struct {
	TCP  string `yaml:"tcp"`
	HTTP string `yaml:"http"`
	Exec string `yaml:"exec"`

	InitialDelay string `yaml:"initial_delay"`
	Period       string `yaml:"period"`
	Timeout      string `yaml:"timeout"`
	Failures     int    `yaml:"failures"`
}

// Find walks upward from start and returns the first procs.yaml found,
// stopping at $HOME (inclusive) or the filesystem root, whichever comes
// first. A config in a parent directory of your own tree is yours to use;
// $HOME is only there to stop it wandering into / or another user's tree.
// There is deliberately no .git special case: it broke the common layout of
// several git repos side by side under one non-git parent holding a shared
// procs.yaml — running from inside a repo found nothing. If $HOME is unset
// or start is outside it, the walk simply stops at the filesystem root.
func Find(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		if abs, err := filepath.Abs(h); err == nil {
			home = abs
		}
	}
	for {
		p := filepath.Join(dir, FileName)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		if dir == home {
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

// Load parses and validates the file, also loading "<config dir>/.env" (if
// present) for ${VAR} expansion and for every process's environment. See
// LoadWithEnvFile to point elsewhere or disable it.
func Load(path string) ([]proc.Config, error) {
	return load(path, filepath.Join(filepath.Dir(path), ".env"))
}

// LoadWithEnvFile is Load but reads envFile as the dotenv source instead of
// the default "<config dir>/.env". An empty envFile disables dotenv loading
// entirely (cmd/procs's `--env-file ""`).
func LoadWithEnvFile(path, envFile string) ([]proc.Config, error) {
	return load(path, envFile)
}

func load(path, envFile string) ([]proc.Config, error) {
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
	var dotenv map[string]string
	if envFile != "" {
		dotenv, err = parseDotEnv(envFile)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envFile, err)
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: top level must be a map of process name to settings", path)
	}
	base := filepath.Dir(path)
	// Inline every alias before splitting the document into per-entry
	// pieces: nodeReader below re-marshals one entry's node in isolation,
	// and an alias whose anchor was defined in a sibling node has nothing
	// to resolve against once detached. yaml.v3 already resolved
	// Node.Alias during the initial parse above; this just bakes that
	// resolution into the tree instead of leaving it for the re-marshal to
	// rediscover (and fail to).
	root, err := resolveAliases(doc.Content[0])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// The top-level log_location is read in its own pass: it is a setting,
	// not a process, and it applies to every entry regardless of where in
	// the file it appears.
	logDir, err := topLevelLogDir(root, base, dotenv)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var cfgs []proc.Config
	for i := 0; i < len(root.Content); i += 2 {
		name := root.Content[i].Value
		if name == logLocationKey {
			continue
		}
		// An "x-" key is not a process: it exists to hold a YAML anchor that
		// real entries merge in, which is the only way to write a shared block
		// once. The same convention docker-compose uses for extension fields.
		// Without this a shared block has to hang off some real process, so
		// deleting that process would silently break every entry merging it.
		if strings.HasPrefix(name, "x-") {
			continue
		}
		// A scalar here is a top-level key that is not a process — almost
		// always a typo of log_location, whose value is a scalar too. Say so
		// with the file's own line number rather than letting yaml.v3 report
		// "cannot unmarshal !!str into config.entry".
		if n := root.Content[i+1]; n.Kind == yaml.ScalarNode {
			return nil, fmt.Errorf("%s: line %d: %s: expected a map of settings (unknown top-level key?)", path, root.Content[i].Line, name)
		}
		var e entry
		dec := yaml.NewDecoder(nodeReader(root.Content[i+1]))
		dec.KnownFields(true)
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%s: %s: %s", path, name, unknownField(err))
		}
		c, err := toConfig(name, e, base, logDir, dotenv)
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

const logLocationKey = "log_location"

// topLevelLogDir reads the top-level `log_location:` key — a *directory*,
// under which every process gets "<name>.log" — and returns it resolved
// against base (the config file's directory), or "" when the key is absent.
// It is validated but deliberately not created: a config that is loaded and
// then rejected (`procs ls`, a bad entry further down) must not leave
// directories behind. proc creates it on first write instead.
func topLevelLogDir(root *yaml.Node, base string, dotenv map[string]string) (string, error) {
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != logLocationKey {
			continue
		}
		n := root.Content[i+1]
		if n.Kind != yaml.ScalarNode || n.Value == "" {
			return "", fmt.Errorf("line %d: %s: must be a directory path", n.Line, logLocationKey)
		}
		dir := resolveUnder(n.Value, base, dotenv)
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			return "", fmt.Errorf("line %d: %s: %s is not a directory (the top-level %s is a directory; use a per-process %s for a file)", n.Line, logLocationKey, dir, logLocationKey, logLocationKey)
		}
		return dir, nil
	}
	return "", nil
}

// resolveUnder expands ${VAR} (same rule as everywhere else — see
// expandBraced) and resolves a relative result against base, the config
// file's directory, exactly as `cwd` is resolved.
func resolveUnder(p, base string, dotenv map[string]string) string {
	p = expandBraced(p, dotenv)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

func toConfig(name string, e entry, base, logDir string, dotenv map[string]string) (proc.Config, error) {
	if e.Cmd == "" {
		return proc.Config{}, errors.New("cmd is required")
	}
	deps, err := parseDependsOn(&e.DependsOn)
	if err != nil {
		return proc.Config{}, err
	}
	c := proc.Config{
		Name:      name,
		Cmd:       expandBraced(e.Cmd, dotenv),
		DependsOn: deps,
		Restart:   proc.RestartNo,
		StopGrace: proc.DefaultStopGrace,
		Env:       map[string]string{},
		DotEnv:    dotenv,
	}
	for k, v := range e.Env {
		c.Env[k] = expandBraced(v, dotenv)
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
	if e.MaxRestarts < 0 {
		return proc.Config{}, fmt.Errorf("max_restarts: must be >= 0, got %d", e.MaxRestarts)
	}
	c.MaxRestarts = e.MaxRestarts
	// Per-process log_location is a *file* and wins over the top-level
	// directory; without either, this process keeps the in-memory ring only.
	switch {
	case e.LogLocation != "":
		f := resolveUnder(e.LogLocation, base, dotenv)
		if st, err := os.Stat(f); err == nil && st.IsDir() {
			return proc.Config{}, fmt.Errorf("%s: %s is a directory, expected a file (only the top-level %s is a directory)", logLocationKey, f, logLocationKey)
		}
		c.LogFile = f
	case logDir != "":
		c.LogFile = filepath.Join(logDir, name+".log")
	}
	probe, err := parseReady(e.Ready)
	if err != nil {
		return proc.Config{}, err
	}
	c.Probe = probe
	return c, nil
}

// parseReady turns a `ready:` block into a *proc.Probe. e is nil when the
// field was omitted, which is fine — a process without one is considered
// ready the moment it is Running (see proc.Process). Exactly one of
// tcp/http/exec must be set; internal/config, not proc, owns this check
// since it is about the shape of the config file, not the domain type.
func parseReady(e *readyEntry) (*proc.Probe, error) {
	if e == nil {
		return nil, nil
	}
	var p proc.Probe
	kinds := 0
	if e.TCP != "" {
		kinds++
		p.Kind, p.Addr = proc.ProbeTCP, e.TCP
	}
	if e.HTTP != "" {
		kinds++
		p.Kind, p.URL = proc.ProbeHTTP, e.HTTP
	}
	if e.Exec != "" {
		kinds++
		p.Kind, p.Exec = proc.ProbeExec, e.Exec
	}
	if kinds != 1 {
		return nil, fmt.Errorf("ready: exactly one of tcp, http, exec is required, got %d", kinds)
	}
	if e.InitialDelay != "" {
		d, err := time.ParseDuration(e.InitialDelay)
		if err != nil {
			return nil, fmt.Errorf("ready.initial_delay: invalid duration %q", e.InitialDelay)
		}
		p.InitialDelay = d
	}
	if e.Period != "" {
		d, err := time.ParseDuration(e.Period)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("ready.period: invalid duration %q", e.Period)
		}
		p.Period = d
	}
	if e.Timeout != "" {
		d, err := time.ParseDuration(e.Timeout)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("ready.timeout: invalid duration %q", e.Timeout)
		}
		p.Timeout = d
	}
	if e.Failures < 0 {
		return nil, fmt.Errorf("ready.failures: must be >= 0, got %d", e.Failures)
	}
	p.Failures = e.Failures
	return &p, nil
}

// parseDependsOn accepts either shape of depends_on:
//
//	depends_on: [db, cache]                       # list: all DepRunning
//	depends_on:                                    # map: per-name condition
//	  db: { condition: running }
//	  migrate: { condition: completed }
//
// The map is walked via n.Content pairs (key node, value node, in file
// order) rather than decoded into a Go map, so the result keeps the file's
// order — internal/ui/tree.go nests a process under DependsOn[0], and a map
// decoded directly would randomise that between renders.
//
// healthy is accepted here (the readiness-probe condition), but whether it's
// actually usable depends on the *target* process having a `ready:` probe —
// that can't be checked until every entry in the file has been parsed, so
// it's validated by proc.New instead (reused by load, see toConfig's caller).
func parseDependsOn(n *yaml.Node) ([]proc.Dependency, error) {
	switch n.Kind {
	case 0: // depends_on omitted entirely
		return nil, nil
	case yaml.SequenceNode:
		var names []string
		if err := n.Decode(&names); err != nil {
			return nil, fmt.Errorf("depends_on: %w", err)
		}
		return proc.RunningDeps(names...), nil
	case yaml.MappingNode:
		deps := make([]proc.Dependency, 0, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			depName := n.Content[i].Value
			var v struct {
				Condition string `yaml:"condition"`
			}
			dec := yaml.NewDecoder(nodeReader(n.Content[i+1]))
			dec.KnownFields(true)
			if err := dec.Decode(&v); err != nil {
				return nil, fmt.Errorf("depends_on %s: %s", depName, unknownField(err))
			}
			cond := proc.DepRunning
			if v.Condition != "" {
				switch proc.Condition(v.Condition) {
				case proc.DepRunning, proc.DepCompleted, proc.DepCompletedSuccessfully, proc.DepHealthy:
					cond = proc.Condition(v.Condition)
				default:
					return nil, fmt.Errorf("depends_on %s: condition must be one of running, completed, completed_successfully, healthy", depName)
				}
			}
			deps = append(deps, proc.Dependency{Name: depName, Condition: cond})
		}
		return deps, nil
	default:
		return nil, errors.New("depends_on must be a list of names or a map of name to condition")
	}
}

// expandBraced substitutes ${VAR} from the real environment, falling back to
// dotenv (the parsed .env, may be nil) when the real environment doesn't
// have it, and leaves every other dollar form ($VAR, $1, $$, $(cmd)) for the
// shell to handle at run time. A malformed ${...} that isn't a valid
// identifier (e.g. ${1}, ${}, ${A-B}) is left verbatim rather than treated
// as an expansion.
func expandBraced(s string, dotenv map[string]string) string {
	return bracedVar.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return dotenv[name]
	})
}

var bracedVar = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// parseDotEnv reads a dotenv file: one KEY=value per line. Blank lines and
// lines starting with '#' are ignored, an optional "export " prefix is
// tolerated, and surrounding single or double quotes are stripped from the
// value. There is no shell evaluation and no interpolation between entries
// — this is a dotenv file, not a script. A missing file is not an error
// (nil, nil); anything else reading it is.
func parseDotEnv(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		if key != "" {
			out[key] = val
		}
	}
	return out, nil
}

// resolveAliases returns a copy of n with every AliasNode in the tree
// replaced by a (recursively resolved) copy of the node it points to.
// yaml.v3 sets Node.Alias to the target during parsing, so no anchor table
// needs to be built here — this just walks the tree once and substitutes.
// An alias to an anchor that was never defined anywhere in the document
// already fails during the initial yaml.Unmarshal into the Node tree, before
// this ever runs, so there is nothing for this function to reject.
func resolveAliases(n *yaml.Node) (*yaml.Node, error) {
	return resolveNode(n, map[*yaml.Node]bool{})
}

// resolveNode walks n, replacing alias nodes with a copy of what they point
// at. `active` holds the anchors currently being expanded on this path: an
// anchor that (directly or through another anchor) refers to itself would
// otherwise recurse until the goroutine stack overflows and the process dies
// — a crash, not a diagnostic, for a file the user wrote.
func resolveNode(n *yaml.Node, active map[*yaml.Node]bool) (*yaml.Node, error) {
	if n == nil {
		return nil, nil
	}
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return nil, fmt.Errorf("line %d: alias *%s has no anchor", n.Line, n.Value)
		}
		if active[n.Alias] {
			return nil, fmt.Errorf("line %d: anchor &%s refers to itself", n.Line, n.Value)
		}
		active[n.Alias] = true
		out, err := resolveNode(n.Alias, active)
		delete(active, n.Alias)
		return out, err
	}
	if len(n.Content) == 0 {
		return n, nil
	}
	clone := *n
	clone.Content = make([]*yaml.Node, len(n.Content))
	for i, c := range n.Content {
		r, err := resolveNode(c, active)
		if err != nil {
			return nil, err
		}
		clone.Content[i] = r
	}
	return &clone, nil
}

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
