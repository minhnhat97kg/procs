// Command procs runs and manages the processes declared in procs.yaml.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nhathuynh/procs/internal/config"
	"github.com/nhathuynh/procs/internal/proc"
	"github.com/nhathuynh/procs/internal/ui"
)

const usage = `usage:
  procs [up] [-f procs.yaml] [--no-tui]   start everything (TUI by default)
  procs ls  [-f procs.yaml]               list configured processes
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
	noTUI := fs.Bool("no-tui", false, "print merged logs to stdout instead of the TUI")
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	if err := fs.Parse(args); err != nil {
		return 2
	}

	switch sub {
	case "ls":
		return cmdLs(*file)
	case "up":
		return cmdUp(*file, *noTUI)
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}

func loadBackend(file string) (proc.Backend, string, error) {
	if file == "" {
		cwd, _ := os.Getwd()
		found, err := config.Find(cwd)
		if err != nil {
			return nil, "", err
		}
		file = found
	}
	cfgs, err := config.Load(file)
	if err != nil {
		return nil, "", err
	}
	m, err := proc.New(cfgs)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", file, err)
	}
	return m, file, nil
}

func cmdLs(file string) int {
	if file == "" {
		cwd, _ := os.Getwd()
		f, err := config.Find(cwd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		file = f
	}
	cfgs, err := config.Load(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("%-16s %-12s %-20s %s\n", "NAME", "RESTART", "DEPENDS_ON", "CMD")
	for _, c := range cfgs {
		fmt.Printf("%-16s %-12s %-20s %s\n", c.Name, c.Restart, strings.Join(c.DependsOn, ","), c.Cmd)
	}
	return 0
}

// signalContext is cancelled on SIGINT/SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

func cmdUp(file string, noTUI bool) int {
	be, path, err := loadBackend(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ctx, cancel := signalContext()
	defer cancel()

	// Whatever happens (including a UI panic), do not leave children behind.
	defer func() {
		stopCtx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		_ = be.StopAll(stopCtx)
	}()

	if err := be.StartAll(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if noTUI {
		return exitCode(runHeadless(ctx, be))
	}
	return exitCode(runTUI(ctx, be, path)) // Task 10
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
func runHeadless(ctx context.Context, be proc.Backend) error {
	ch, cancel := be.Subscribe()
	defer cancel()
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

func runTUI(ctx context.Context, be proc.Backend, path string) error {
	return ui.Run(ctx, be, path)
}
