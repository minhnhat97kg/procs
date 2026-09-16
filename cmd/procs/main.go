// Command procs runs and manages the processes declared in procs.yaml.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nhathuynh/procs/internal/config"
	"github.com/nhathuynh/procs/internal/proc"
	"github.com/nhathuynh/procs/internal/ui"
)

const usage = `usage:
  procs [up] [-f procs.yaml] [--env-file path] [--no-tui] [--chart braille|blocks]
                                                              start everything (TUI by default)
  procs ls  [-f procs.yaml] [--env-file path]                list configured processes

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
	chart := fs.String("chart", "", "chart renderer for the Metrics view: braille or blocks (default: from config file, else braille)")
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	if err := fs.Parse(args); err != nil {
		return 2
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

	switch sub {
	case "ls":
		return cmdLs(*file, *envFile, envFileSet)
	case "up":
		return cmdUp(*file, *envFile, envFileSet, *noTUI, resolveChart(*chart))
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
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

func loadBackend(file, envFileFlag string, envFileSet bool) (proc.Backend, string, error) {
	if file == "" {
		cwd, _ := os.Getwd()
		found, err := config.Find(cwd)
		if err != nil {
			return nil, "", err
		}
		file = found
	}
	cfgs, err := config.LoadWithEnvFile(file, resolveEnvFile(file, envFileFlag, envFileSet))
	if err != nil {
		return nil, "", err
	}
	m, err := proc.New(cfgs)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", file, err)
	}
	return m, file, nil
}

func cmdLs(file, envFileFlag string, envFileSet bool) int {
	if file == "" {
		cwd, _ := os.Getwd()
		f, err := config.Find(cwd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		file = f
	}
	cfgs, err := config.LoadWithEnvFile(file, resolveEnvFile(file, envFileFlag, envFileSet))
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

func cmdUp(file, envFileFlag string, envFileSet, noTUI bool, chart string) int {
	be, path, err := loadBackend(file, envFileFlag, envFileSet)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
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
		_ = be.StopAll(stopCtx)
		be.Close()
	}()

	if noTUI {
		// Subscribe before StartAll: processes that start immediately can
		// finish "starting" before a subscribe placed after StartAll would
		// ever see it, and headless has no periodic state poll (unlike the
		// TUI) to fall back on — stdout is the only feedback, so a missed
		// event there is gone for good.
		ch, unsub := be.Subscribe()
		defer unsub()
		if err := be.StartAll(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return exitCode(runHeadless(ctx, be, ch))
	}
	if err := be.StartAll(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return exitCode(runTUI(ctx, be, path, chart)) // Task 10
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
