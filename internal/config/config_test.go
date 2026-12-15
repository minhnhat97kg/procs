package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minhnhat97kg/procs/internal/proc"
)

func write(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "procs.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeEnvFile(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadOrderedAndDefaults(t *testing.T) {
	t.Setenv("PORT", "9000")
	p := write(t, t.TempDir(), `
zeta:
  cmd: go run ./cmd/api
  cwd: backend
  env: { PORT: "${PORT}" }
  restart: on-failure
  stop_grace: 5s
alpha:
  cmd: pnpm dev ${PORT}
  depends_on: [zeta]
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfgs) != 2 || cfgs[0].Name != "zeta" || cfgs[1].Name != "alpha" {
		t.Fatalf("order/len wrong: %+v", cfgs)
	}
	z := cfgs[0]
	if z.Cwd != filepath.Join(filepath.Dir(p), "backend") {
		t.Fatalf("cwd not resolved relative to file: %s", z.Cwd)
	}
	if z.Env["PORT"] != "9000" || !strings.HasSuffix(cfgs[1].Cmd, "9000") {
		t.Fatalf("env not expanded: %+v %+v", z.Env, cfgs[1].Cmd)
	}
	if z.Restart != proc.RestartOnFailure || z.StopGrace != 5*time.Second {
		t.Fatalf("fields: %+v", z)
	}
	a := cfgs[1]
	if a.Restart != proc.RestartNo || a.StopGrace != proc.DefaultStopGrace || a.Cwd != filepath.Dir(p) {
		t.Fatalf("defaults: %+v", a)
	}
}

func TestLoadValidation(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"missing cmd", "a:\n  cwd: .\n", "a: cmd is required"},
		{"bad restart", "a:\n  cmd: x\n  restart: sometimes\n", `a: restart must be one of no, on-failure, always`},
		{"bad grace", "a:\n  cmd: x\n  stop_grace: soon\n", "a: stop_grace"},
		{"unknown dep", "a:\n  cmd: x\n  depends_on: [b]\n", `a: depends_on "b" does not exist`},
		{"cycle", "a:\n  cmd: x\n  depends_on: [b]\nb:\n  cmd: y\n  depends_on: [a]\n", "cycle"},
		{"not a map", "- a\n- b\n", "top level must be a map"},
		{"unknown key", "a:\n  cmd: x\n  command: y\n", `a: unknown field "command"`},
		{"negative max_restarts", "a:\n  cmd: x\n  max_restarts: -1\n", "max_restarts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := write(t, t.TempDir(), c.body)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q in error, got %v", c.want, err)
			}
			if !strings.HasPrefix(err.Error(), p+": ") {
				t.Fatalf("error must be prefixed with path: %v", err)
			}
		})
	}
}

func TestMaxRestartsLoadsAndDefaults(t *testing.T) {
	p := write(t, t.TempDir(), "a:\n  cmd: x\n  max_restarts: 3\nb:\n  cmd: y\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].MaxRestarts != 3 {
		t.Fatalf("a.MaxRestarts = %d, want 3", cfgs[0].MaxRestarts)
	}
	if cfgs[1].MaxRestarts != 0 {
		t.Fatalf("b.MaxRestarts = %d, want 0 (default/unlimited)", cfgs[1].MaxRestarts)
	}
}

func TestDotEnvExpandsVarAtLoadTime(t *testing.T) {
	dir := t.TempDir()
	writeEnvFile(t, dir, "PORT=9000\n")
	p := write(t, dir, "a:\n  cmd: echo ${PORT}\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "echo 9000" {
		t.Fatalf("got %q", cfgs[0].Cmd)
	}
}

func TestDotEnvMissingIsSilent(t *testing.T) {
	dir := t.TempDir() // no .env written
	p := write(t, dir, "a:\n  cmd: echo ${PORT}\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "echo " {
		t.Fatalf("got %q", cfgs[0].Cmd)
	}
}

// TestRealEnvOverridesDotEnv: the real environment procs itself was
// launched with wins over a .env entry of the same name, both for ${VAR}
// expansion and for the child's environment (see internal/proc's
// TestDotEnvReachesChildAndPrecedence for the child-process half).
func TestRealEnvOverridesDotEnv(t *testing.T) {
	dir := t.TempDir()
	writeEnvFile(t, dir, "PORT=9000\n")
	t.Setenv("PORT", "9999")
	p := write(t, dir, "a:\n  cmd: echo ${PORT}\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "echo 9999" {
		t.Fatalf("real env should win: got %q", cfgs[0].Cmd)
	}
}

func TestDotEnvParsing(t *testing.T) {
	dir := t.TempDir()
	writeEnvFile(t, dir, `
# a full-line comment
export FOO=bar

BAZ="quoted double"
QUX='quoted single'
NOQUOTE=plain
`)
	p := write(t, dir, "a:\n  cmd: ${FOO} ${BAZ} ${QUX} ${NOQUOTE}\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "bar quoted double quoted single plain" {
		t.Fatalf("got %q", cfgs[0].Cmd)
	}
}

// TestEnvFileFlagOverride covers LoadWithEnvFile, the entry point cmd/procs'
// --env-file wires up: a path elsewhere, and "" disabling dotenv entirely.
func TestEnvFileFlagOverride(t *testing.T) {
	dir := t.TempDir()
	writeEnvFile(t, dir, "PORT=9000\n") // must be ignored below
	elsewhere := t.TempDir()
	writeEnvFile(t, elsewhere, "PORT=7777\n")
	p := write(t, dir, "a:\n  cmd: echo ${PORT}\n")

	cfgs, err := LoadWithEnvFile(p, filepath.Join(elsewhere, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "echo 7777" {
		t.Fatalf("--env-file override not honoured: got %q", cfgs[0].Cmd)
	}

	cfgs, err = LoadWithEnvFile(p, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Cmd != "echo " {
		t.Fatalf("--env-file \"\" must disable dotenv: got %q", cfgs[0].Cmd)
	}
}

func TestExpandOnlyBracedVars(t *testing.T) {
	t.Setenv("PROCS_TEST_VAR", "xyz")
	cases := []struct{ name, cmd, want string }{
		{"braced set", "echo ${PROCS_TEST_VAR}", "echo xyz"},
		{"braced unset", "echo ${PROCS_UNSET_VAR_ZZZ}", "echo "},
		{"bare loop var", "for i in 1 2 3; do echo $i; done", "for i in 1 2 3; do echo $i; done"},
		{"awk positional", "awk '{print $1}' f", "awk '{print $1}' f"},
		{"pid var", "echo $$", "echo $$"},
		{"command substitution", "echo $(date +%T)", "echo $(date +%T)"},
		{"bare var not expanded", "echo $PROCS_TEST_VAR", "echo $PROCS_TEST_VAR"},
		{"invalid braced name", "echo ${1}", "echo ${1}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := write(t, t.TempDir(), fmt.Sprintf("a:\n  cmd: %q\n", c.cmd))
			cfgs, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			if cfgs[0].Cmd != c.want {
				t.Fatalf("got %q, want %q", cfgs[0].Cmd, c.want)
			}
		})
	}
}

func TestLoadMissingFileIsPrefixed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "procs.yaml")
	_, err := Load(p)
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if !strings.HasPrefix(err.Error(), p+": ") {
		t.Fatalf("error must be prefixed with path: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error must wrap os.ErrNotExist: %v", err)
	}
}

// TestDependsOnRejectsHealthy: process-compose configs use `condition:
// healthy`, which needs a readiness probe procs does not have. Porting such
// a config must fail loudly at load, naming the three conditions procs
// actually supports, rather than silently treating healthy as one of them.
// TestDependsOnHealthyRequiresProbe: condition: healthy on a dependency with
// no `ready:` probe would silently mean "running" — rejected at load,
// naming both processes, instead.
func TestDependsOnHealthyRequiresProbe(t *testing.T) {
	p := write(t, t.TempDir(), "a:\n  cmd: x\nb:\n  cmd: y\n  depends_on:\n    a: { condition: healthy }\n")
	_, err := Load(p)
	if err == nil {
		t.Fatal("expected an error for condition: healthy on a probe-less dependency")
	}
	for _, want := range []string{"a", "b", "healthy"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
}

// TestDependsOnHealthyAcceptedWithProbe: the same condition works once the
// dependency has a ready probe.
func TestDependsOnHealthyAcceptedWithProbe(t *testing.T) {
	p := write(t, t.TempDir(), "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1 }\nb:\n  cmd: y\n  depends_on:\n    a: { condition: healthy }\n")
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	var b proc.Config
	for _, c := range cfgs {
		if c.Name == "b" {
			b = c
		}
	}
	if len(b.DependsOn) != 1 || b.DependsOn[0].Condition != proc.DepHealthy {
		t.Fatalf("b.DependsOn = %+v, want healthy on a", b.DependsOn)
	}
}

// TestReadyBlockParsesEachKind covers the three probe kinds plus their
// optional timing fields.
func TestReadyBlockParsesEachKind(t *testing.T) {
	p := write(t, t.TempDir(), `
tunnel:
  cmd: x
  ready: { tcp: 127.0.0.1:27016 }
api:
  cmd: x
  ready: { http: "http://127.0.0.1:8081/health", period: 5s, initial_delay: 30s }
weird:
  cmd: x
  ready: { exec: "pgrep -f thing", timeout: 3s, failures: 5 }
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]proc.Config{}
	for _, c := range cfgs {
		byName[c.Name] = c
	}
	tunnel := byName["tunnel"]
	if tunnel.Probe == nil || tunnel.Probe.Kind != proc.ProbeTCP || tunnel.Probe.Addr != "127.0.0.1:27016" {
		t.Fatalf("tunnel probe = %+v", tunnel.Probe)
	}
	api := byName["api"]
	if api.Probe == nil || api.Probe.Kind != proc.ProbeHTTP || api.Probe.URL != "http://127.0.0.1:8081/health" ||
		api.Probe.Period != 5*time.Second || api.Probe.InitialDelay != 30*time.Second {
		t.Fatalf("api probe = %+v", api.Probe)
	}
	weird := byName["weird"]
	if weird.Probe == nil || weird.Probe.Kind != proc.ProbeExec || weird.Probe.Exec != "pgrep -f thing" ||
		weird.Probe.Timeout != 3*time.Second || weird.Probe.Failures != 5 {
		t.Fatalf("weird probe = %+v", weird.Probe)
	}
}

// TestReadyBlockRejectsBadShapes: no kind, two kinds, and a bad duration each
// give a clear error naming the field.
func TestReadyBlockRejectsBadShapes(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"no kind", "a:\n  cmd: x\n  ready: {}\n", "ready"},
		{"two kinds", "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1, http: \"http://x\" }\n", "ready"},
		{"bad period", "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1, period: soon }\n", "ready.period"},
		{"bad timeout", "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1, timeout: soon }\n", "ready.timeout"},
		{"bad initial_delay", "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1, initial_delay: soon }\n", "ready.initial_delay"},
		{"negative failures", "a:\n  cmd: x\n  ready: { tcp: 127.0.0.1:1, failures: -1 }\n", "ready.failures"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := write(t, t.TempDir(), c.body)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q in error, got %v", c.want, err)
			}
		})
	}
}

// TestDependsOnMapPreservesFileOrder: the map form must decode to the same
// order the file wrote it in, not Go map iteration order — internal/ui/
// tree.go nests a process under DependsOn[0]. Run many times: a randomised
// map iteration would only be caught some of the time.
func TestDependsOnMapPreservesFileOrder(t *testing.T) {
	body := `
alpha:
  cmd: x
beta:
  cmd: x
gamma:
  cmd: x
app:
  cmd: x
  depends_on:
    gamma: { condition: completed }
    alpha: { condition: running }
    beta: { condition: completed_successfully }
`
	for i := 0; i < 50; i++ {
		p := write(t, t.TempDir(), body)
		cfgs, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		var app proc.Config
		for _, c := range cfgs {
			if c.Name == "app" {
				app = c
			}
		}
		want := []string{"gamma", "alpha", "beta"}
		if len(app.DependsOn) != len(want) {
			t.Fatalf("run %d: DependsOn = %+v, want %v", i, app.DependsOn, want)
		}
		for j, w := range want {
			if app.DependsOn[j].Name != w {
				t.Fatalf("run %d: DependsOn[%d].Name = %q, want %q (order not preserved)", i, j, app.DependsOn[j].Name, w)
			}
		}
		if app.DependsOn[0].Condition != proc.DepCompleted ||
			app.DependsOn[1].Condition != proc.DepRunning ||
			app.DependsOn[2].Condition != proc.DepCompletedSuccessfully {
			t.Fatalf("run %d: conditions = %+v", i, app.DependsOn)
		}
	}
}

func TestScalarAnchorReusedAcrossEntries(t *testing.T) {
	p := write(t, t.TempDir(), `
a:
  cmd: echo a
  restart: &r on-failure
b:
  cmd: echo b
  restart: *r
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfgs[0].Restart != proc.RestartOnFailure || cfgs[1].Restart != proc.RestartOnFailure {
		t.Fatalf("alias not resolved: %+v", cfgs)
	}
}

// TestMergeKeyFromAnchoredEntry: a process can anchor itself and have a
// sibling merge its fields in via "<<", overriding just what it wants to
// change. This is the "bonus" merge-key support riding on resolveAliases —
// not contorted for, just falls out of inlining aliases before decode.
func TestMergeKeyFromAnchoredEntry(t *testing.T) {
	p := write(t, t.TempDir(), `
a: &a
  cmd: echo a
  restart: on-failure
  stop_grace: 5s
b:
  cmd: echo b
  <<: *a
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	var b proc.Config
	for _, c := range cfgs {
		if c.Name == "b" {
			b = c
		}
	}
	if b.Cmd != "echo b" {
		t.Fatalf("own key must win over merged: %+v", b)
	}
	if b.Restart != proc.RestartOnFailure || b.StopGrace != 5*time.Second {
		t.Fatalf("merged fields not applied: %+v", b)
	}
}

func TestAliasToUndefinedAnchorErrorsClearly(t *testing.T) {
	p := write(t, t.TempDir(), "a:\n  cmd: x\n  restart: *nope\n")
	_, err := Load(p)
	if err == nil {
		t.Fatal("expected an error for an alias to an undefined anchor")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Fatalf("error should name the missing anchor: %v", err)
	}
}

// TestFindCrossesInterveningGitRepo is the layout that broke under the old
// .git-root rule: several git repos side by side inside one non-git parent
// holding the shared procs.yaml. Running from inside a repo module must
// still find it.
func TestFindCrossesInterveningGitRepo(t *testing.T) {
	parent := t.TempDir()
	want := write(t, parent, "a:\n  cmd: x\n")
	repo := filepath.Join(parent, "module-a")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(repo, "src")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Find(deep)
	if err != nil || got != want {
		t.Fatalf("got %q err %v, want %q", got, err, want)
	}
}

func TestFindStopsAtHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	outer := filepath.Dir(home) // above $HOME: must NOT be found
	write(t, outer, "a:\n  cmd: x\n")
	deep := filepath.Join(home, "x", "y")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(deep); err == nil {
		t.Fatal("found procs.yaml above $HOME")
	}
}

func TestFindPrefersCwdOverParent(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a:\n  cmd: x\n") // must lose to the closer one
	deep := filepath.Join(root, "x", "y")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	want := write(t, deep, "b:\n  cmd: y\n")
	got, err := Find(deep)
	if err != nil || got != want {
		t.Fatalf("got %q err %v, want %q", got, err, want)
	}
}

func TestFindNothingFoundIsClearError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	deep := filepath.Join(home, "x", "y")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Find(deep)
	if err == nil || !strings.Contains(err.Error(), FileName) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want a clear not-found error, got %v", err)
	}
}

// A shared block needs somewhere to live that is not itself a process. Without
// an extension key it has to hang off a real entry, so deleting that process
// silently breaks every entry that merged it.
func TestExtensionKeysAreNotProcesses(t *testing.T) {
	p := write(t, t.TempDir(), `
x-common: &base
  restart: on-failure
  stop_grace: 5s
api:
  cmd: echo api
  <<: *base
web:
  cmd: echo web
  <<: *base
`)
	cfgs, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfgs) != 2 {
		t.Fatalf("want 2 processes, got %d: %+v", len(cfgs), cfgs)
	}
	for _, c := range cfgs {
		if c.Name == "x-common" {
			t.Fatal("x- key became a process")
		}
		if c.Restart != proc.RestartOnFailure || c.StopGrace != 5*time.Second {
			t.Fatalf("%s did not inherit the merged block: %+v", c.Name, c)
		}
	}
}

// A self-referential anchor is something a user can write by accident. It must
// produce a message, not a stack overflow that kills the process.
func TestSelfReferentialAnchorIsAnError(t *testing.T) {
	for name, body := range map[string]string{
		"direct":   "x-a: &a\n  <<: *a\n  restart: no\napp: { cmd: echo hi, <<: *a }\n",
		"indirect": "x-a: &a\n  <<: *b\nx-b: &b\n  <<: *a\napp: { cmd: echo hi, <<: *a }\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := write(t, t.TempDir(), body)
			_, err := Load(p)
			if err == nil {
				t.Fatal("want an error, got none")
			}
			// The direct case is ours; the indirect one yaml.v3 rejects earlier
			// as a forward reference. Either is a diagnostic, which is the
			// point — the failure being fixed here was a stack overflow.
			if name == "direct" && !strings.Contains(err.Error(), "itself") {
				t.Fatalf("error should say the anchor refers to itself: %v", err)
			}
		})
	}
}
