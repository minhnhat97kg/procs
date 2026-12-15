// Command procs runs and manages the processes declared in procs.yaml.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/minhnhat97kg/procs/internal/config"
	"github.com/minhnhat97kg/procs/internal/daemon"
	"github.com/minhnhat97kg/procs/internal/proc"
	"github.com/minhnhat97kg/procs/internal/ui"
)

const usage = `usage:
  procs [up] [NAME...] [-d] [--only] [--no-tui] [--chart braille|blocks]
                                start everything (or just NAME... and what they
                                need); -d runs it in the background instead
  procs attach [--no-tui]       open the TUI on the daemon for this config
  procs start   NAME... [--only]
  procs stop    NAME... [--only]
  procs restart NAME... [--only]
                                act on a running daemon; --only skips the
                                dependency/dependent cascade
  procs down                    stop everything and shut the daemon down
  procs ls                      list configured processes

Every command takes [-f procs.yaml] [--env-file path].
The daemon listens on a unix socket under $XDG_RUNTIME_DIR/procs (or
/tmp/procs-$UID), named after the config file, so one daemon per project.

--env-file defaults to "<config dir>/.env"; --env-file "" disables it.
--chart selects the Metrics view's chart renderer (braille or blocks);
  default comes from ~/.config/procs/config.yaml's "chart:" key, else braille.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	sub := "up"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("procs "+sub, flag.ContinueOnError)
	file := fs.String("f", "", "path to procs.yaml (default: search upward)")
	envFile := fs.String("env-file", "", `path to .env (default: "<config dir>/.env"; "" disables it)`)
	noTUI := fs.Bool("no-tui", false, "print merged logs to stdout instead of the TUI")
	detach := fs.Bool("d", false, "run the stack in the background and return")
	detachLong := fs.Bool("detach", false, "same as -d")
	only := fs.Bool("only", false, "act on exactly the named processes; no dependency/dependent cascade")
	serve := fs.Bool("daemon-serve", false, "internal: this process is the daemon (see procs up -d)")
	chart := fs.String("chart", "", "chart renderer for the Metrics view: braille or blocks (default: from config file, else braille)")
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	// Parse flags and process names in any order: `procs up api -d` is what
	// people type, and flag.Parse stops at the first non-flag argument.
	var names []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		names, rest = append(names, rest[0]), rest[1:]
	}
	envFileSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "env-file" {
			envFileSet = true
		}
	})
	if *chart != "" && !config.ValidChart(*chart) {
		fmt.Fprintf(os.Stderr, "procs: --chart must be one of braille, blocks (got %q)\n", *chart)
		return 2
	}

	path, err := resolveConfig(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	env := envOpts{file: path, envFile: *envFile, envFileSet: envFileSet}

	switch sub {
	case "ls":
		return cmdLs(env)
	case "up":
		if *serve {
			return cmdServe(env, names)
		}
		return cmdUp(env, names, *noTUI, *detach || *detachLong, *only, resolveChart(*chart))
	case "attach":
		return cmdAttach(env, *noTUI, resolveChart(*chart))
	case "start", "stop", "restart":
		return cmdVerb(sub, env, names, *only)
	case "down":
		return cmdDown(env)
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}

// envOpts is the config-file triple every subcommand needs: where the config
// is (already absolute — the daemon is named after it, and it is re-exec'd
// with a cwd it did not choose) and how to find its .env.
type envOpts struct {
	file       string
	envFile    string
	envFileSet bool
}

// resolveConfig returns the absolute path of the config file: -f if given,
// otherwise the upward search from the cwd.
func resolveConfig(file string) (string, error) {
	if file == "" {
		cwd, _ := os.Getwd()
		found, err := config.Find(cwd)
		if err != nil {
			return "", err
		}
		file = found
	}
	return filepath.Abs(file)
}

// resolveChart applies --chart's override over the config file's setting:
// an explicit flag value wins, otherwise ~/.config/procs/config.yaml (or its
// silent default, braille).
func resolveChart(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return config.LoadSettings().Chart
}

// resolveEnvFile applies --env-file's default: "<config dir>/.env" unless
// the flag was explicitly passed (including as "", which disables loading).
func resolveEnvFile(configPath, envFileFlag string, envFileSet bool) string {
	if envFileSet {
		return envFileFlag
	}
	return filepath.Join(filepath.Dir(configPath), ".env")
}

func loadManager(e envOpts) (*proc.Manager, error) {
	cfgs, err := config.LoadWithEnvFile(e.file, resolveEnvFile(e.file, e.envFile, e.envFileSet))
	if err != nil {
		return nil, err
	}
	m, err := proc.New(cfgs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.file, err)
	}
	return m, nil
}

func cmdLs(e envOpts) int {
	cfgs, err := config.LoadWithEnvFile(e.file, resolveEnvFile(e.file, e.envFile, e.envFileSet))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("%-16s %-12s %-20s %s\n", "NAME", "RESTART", "DEPENDS_ON", "CMD")
	for _, c := range cfgs {
		fmt.Printf("%-16s %-12s %-20s %s\n", c.Name, c.Restart, formatDependsOn(c.DependsOn), c.Cmd)
	}
	return 0
}

// formatDependsOn renders a process's dependencies for `procs ls`: a plain
// name for the default (running) condition, name:condition otherwise — e.g.
// "db,build:completed_successfully".
func formatDependsOn(deps []proc.Dependency) string {
	parts := make([]string, len(deps))
	for i, d := range deps {
		if d.Condition == "" || d.Condition == proc.DepRunning {
			parts[i] = d.Name
		} else {
			parts[i] = d.Name + ":" + string(d.Condition)
		}
	}
	return strings.Join(parts, ",")
}

// signalContext is cancelled on SIGINT/SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

// armForceExit gives the user an escape hatch from shutdown: StopAll's
// deferred drain can take up to stop_grace (10s default) per stubborn
// process, and signalContext's own registration only cancels ctx once — a
// second SIGINT/SIGTERM after that lands in a channel nobody reads. Once ctx
// is done (shutdown has begun), a second signal instead exits immediately.
// Registering only after <-ctx.Done() (rather than up front) matters: it
// guarantees this cannot fire on the *first* signal, since a signal that
// occurred before a channel is registered is never delivered to it.
func armForceExit(ctx context.Context) {
	go func() {
		<-ctx.Done()
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
		fmt.Fprintln(os.Stderr, "procs: second signal, exiting immediately")
		os.Exit(130)
	}()
}

// cmdUp is the front door. With a daemon already running for this config it
// speaks to it; otherwise it is exactly the in-process stack procs has
// always been (Manager + TUI, everything dies with it), optionally limited
// to NAME... and what they depend on.
func cmdUp(e envOpts, names []string, noTUI, detach, only bool, chart string) int {
	sock, err := daemon.SocketPath(e.file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if c, derr := daemon.Dial(sock); derr == nil {
		defer c.Close()
		if detach || len(names) == 0 {
			fmt.Fprintf(os.Stderr, "procs: a daemon is already running for %s (%s)\nrun `procs attach` to open its TUI, or `procs down` to stop it\n", e.file, sock)
			return 1
		}
		return startNames(c, e.file, names, only)
	}
	if detach {
		return startDaemon(e, names, sock)
	}

	m, err := loadManager(e)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if code := checkNames(m, e.file, names); code != 0 {
		m.Close()
		return code
	}
	ctx, cancel := signalContext()
	defer cancel()
	armForceExit(ctx)

	// Whatever happens (including a UI panic), do not leave children behind,
	// and release any parked dependency waiters (see Manager.Start/Close)
	// before the process exits.
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
		m.Close()
	}()

	if noTUI {
		// Subscribe before starting anything: processes that start
		// immediately can finish "starting" before a subscribe placed after
		// would ever see it, and headless has no periodic state poll (unlike
		// the TUI) to fall back on — stdout is the only feedback, so a
		// missed event there is gone for good.
		ch, unsub := m.Subscribe()
		defer unsub()
		if err := startSelection(m, ctx, names, only); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return exitCode(runHeadless(ctx, m, ch))
	}
	if err := startSelection(m, ctx, names, only); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return exitCode(runTUI(ctx, m, e.file, chart))
}

// cmdServe is the daemon itself: `procs up --daemon-serve`, which is what
// `procs up -d` re-execs. Same Manager, same shutdown, no UI — the TUI
// arrives later over the socket.
func cmdServe(e envOpts, names []string) int {
	m, err := loadManager(e)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	sock, err := daemon.SocketPath(e.file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ln, err := daemon.Listen(sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "procs: %v\n", err)
		m.Close()
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	// A daemon that had nothing to say leaves no log behind. Unlinking runs
	// last (deferred first), after StopAll has had its chance to complain,
	// and only when the file is still empty — a log with content is the
	// whole point and is never removed. Unlinking a file this process still
	// holds open is fine; nothing writes after this.
	defer removeIfEmpty(daemon.LogPath(sock))
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		_ = m.StopAll(stopCtx)
		m.Close()
	}()
	if err := startSelection(m, ctx, names, false); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	daemon.Serve(ctx, ln, m)
	return 0
}

// removeIfEmpty unlinks path when it exists and is zero bytes. Any error is
// ignored: this is tidying, and a daemon must not fail to shut down because
// its own log could not be cleaned up.
func removeIfEmpty(path string) {
	if fi, err := os.Stat(path); err == nil && fi.Size() == 0 {
		_ = os.Remove(path)
	}
}

// daemonStartTimeout bounds the wait for the re-exec'd daemon's socket to
// accept a connection. Returning before that would make every scripted
// `procs up -d && procs start x` racy.
const daemonStartTimeout = 10 * time.Second

// startDaemon re-execs this binary with --daemon-serve in its own session
// (so the terminal that launched it can close, and its process group is not
// the launching shell's), then waits for the socket to actually accept.
func startDaemon(e envOpts, names []string, sock string) int {
	// Validate the config here, in the foreground: the daemon's own output
	// goes to a log file it has not opened yet, so a config error there
	// would only show up as a timeout.
	m, err := loadManager(e)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	code := checkNames(m, e.file, names)
	m.Close()
	if code != 0 {
		return code
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	argv := []string{"up", "--daemon-serve", "-f", e.file}
	if e.envFileSet {
		argv = append(argv, "--env-file", e.envFile)
	}
	argv = append(argv, names...)
	cmd := exec.Command(exe, argv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer null.Close()
	// The daemon's own stdout/stderr go to a file, not /dev/null. Anything
	// procs itself has to say after it detaches — a panic, a Manager error,
	// a shutdown it could not complete — had nowhere to go, so a daemon that
	// died left no trace anywhere for the user to read.
	logPath := daemon.LogPath(sock)
	// The directory is the daemon's, but it is opened here first — the child
	// has not run Listen yet.
	if err := daemon.EnsureDir(sock); err != nil {
		fmt.Fprintf(os.Stderr, "procs: %v\n", err)
		return 1
	}
	dlog, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "procs: cannot open %s: %v\n", logPath, err)
		return 1
	}
	defer dlog.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, dlog, dlog
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = cmd.Process.Release() // we are about to exit; init adopts it

	deadline := time.Now().Add(daemonStartTimeout)
	for time.Now().Before(deadline) {
		if c, err := daemon.Dial(sock); err == nil {
			c.Close()
			fmt.Printf("procs: daemon running for %s\n  socket: %s\n  log:    %s\n  attach: procs attach\n", e.file, sock, logPath)
			return 0
		}
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "procs: daemon did not start within %s (no socket at %s)\n  its output, if any, is in %s\n",
		daemonStartTimeout, sock, logPath)
	return 1
}

// cmdAttach points the normal TUI (or headless printer) at a running daemon.
// The daemon keeps running when this exits — detaching is not shutting down.
func cmdAttach(e envOpts, noTUI bool, chart string) int {
	c, code := dialDaemon(e)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := signalContext()
	defer cancel()
	// A daemon that dies under us must end the UI, not leave it staring at a
	// dead socket. No polling: Done() is closed by the client's read loop.
	go func() {
		select {
		case <-c.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	var err error
	if noTUI {
		ch, unsub := c.Subscribe()
		defer unsub()
		err = runHeadless(ctx, c, ch)
	} else {
		err = runTUI(ctx, c, e.file, chart)
	}
	select {
	case <-c.Done():
		fmt.Fprintf(os.Stderr, "procs: daemon for %s is gone\n", e.file)
		return 1
	default:
	}
	return exitCode(err)
}

// cmdVerb is start/stop/restart against a running daemon.
func cmdVerb(verb string, e envOpts, names []string, only bool) int {
	if len(names) == 0 {
		fmt.Fprintf(os.Stderr, "procs: %s needs at least one process name\n", verb)
		return 2
	}
	c, code := dialDaemon(e)
	if c == nil {
		return code
	}
	defer c.Close()
	if code := checkNames(c, e.file, names); code != 0 {
		return code
	}
	for _, n := range names {
		var err error
		switch {
		case verb == "start" && only:
			err = c.StartOnly(n)
		case verb == "start":
			err = c.Start(n)
		case verb == "stop" && only:
			err = c.StopOnly(n)
		case verb == "stop":
			err = c.Stop(n)
		case verb == "restart" && only:
			err = c.RestartOnly(n)
		default:
			err = c.Restart(n)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "procs: %s %s: %v\n", verb, n, err)
			return 1
		}
	}
	return 0
}

func cmdDown(e envOpts) int {
	c, code := dialDaemon(e)
	if c == nil {
		return code
	}
	defer c.Close()
	if err := c.Down(); err != nil {
		fmt.Fprintf(os.Stderr, "procs: down: %v\n", err)
		return 1
	}
	fmt.Printf("procs: daemon for %s stopped\n", e.file)
	return 0
}

// dialDaemon connects or explains, naming the config file it is the daemon
// for — "connection refused" on its own tells the user nothing.
func dialDaemon(e envOpts) (*daemon.Client, int) {
	sock, err := daemon.SocketPath(e.file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil, 2
	}
	c, err := daemon.Dial(sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "procs: no daemon running for %s (no socket at %s)\nstart one with `procs up -d`\n", e.file, sock)
		return nil, 1
	}
	return c, 0
}

// startSelection starts everything, or just the named processes — which
// still brings up what they depend on, since that is Manager.Start's job
// (--only is the opt-out). The CLI never walks the dependency graph itself.
func startSelection(m *proc.Manager, ctx context.Context, names []string, only bool) error {
	if len(names) == 0 {
		return m.StartAll(ctx)
	}
	for _, n := range names {
		var err error
		if only {
			err = m.StartOnly(n)
		} else {
			err = m.Start(n)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// startNames is startSelection's over-the-wire twin, for a `procs up NAME...`
// that found a running daemon.
func startNames(c *daemon.Client, file string, names []string, only bool) int {
	if code := checkNames(c, file, names); code != 0 {
		return code
	}
	for _, n := range names {
		var err error
		if only {
			err = c.StartOnly(n)
		} else {
			err = c.Start(n)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "procs: start %s: %v\n", n, err)
			return 1
		}
	}
	return 0
}

// checkNames rejects a name that is not in the config before anything is
// started, so the message names the config file rather than surfacing the
// backend's bare "unknown process". Exit 2: that is a usage error.
func checkNames(be interface{ List() []proc.Snapshot }, file string, names []string) int {
	if len(names) == 0 {
		return 0
	}
	known := map[string]bool{}
	for _, s := range be.List() {
		known[s.Name] = true
	}
	for _, n := range names {
		if !known[n] {
			fmt.Fprintf(os.Stderr, "procs: no such process %q in %s\n", n, file)
			return 2
		}
	}
	return 0
}

func exitCode(err error) int {
	if err != nil && err != context.Canceled {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

var headlessColors = []string{"36", "32", "33", "35", "34", "31"} // cyan green yellow magenta blue red

// runHeadless prints every log line as "[name] line" until ctx is cancelled.
// ch must already be subscribed (see cmdUp: before StartAll, so no early
// events are missed).
func runHeadless(ctx context.Context, be proc.Backend, ch <-chan proc.Event) error {
	color := map[string]string{}
	for i, s := range be.List() {
		color[s.Name] = headlessColors[i%len(headlessColors)]
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-ch:
			switch e.Kind {
			case proc.LogLine:
				fmt.Printf("\x1b[%sm[%s]\x1b[0m %s\n", color[e.Name], e.Name, e.Line)
			case proc.StateChanged:
				fmt.Printf("\x1b[%sm[%s]\x1b[0m procs: %s\n", color[e.Name], e.Name, e.State)
			}
		}
	}
}

func runTUI(ctx context.Context, be proc.Backend, path, chart string) error {
	return ui.Run(ctx, be, path, chart)
}
