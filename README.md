# procs

Dev process manager with a lazygit-style TUI. Reads `procs.yaml`, runs each command in a PTY, and lets you start/stop/restart and read logs from one screen.

```yaml
api:
  cmd: go run ./cmd/api
  cwd: backend
  env: { PORT: "8080" }
  restart: on-failure     # no | on-failure | always
  stop_grace: 5s          # SIGTERM → wait → SIGKILL (default 10s)
web:
  cmd: pnpm dev
  depends_on: [api]       # waits until api is running
```

```
procs            # find procs.yaml upward (stops at the git root), start all, open the TUI
procs --no-tui   # merged logs on stdout, Ctrl+C stops everything
procs ls         # show what would run
```

## Try it

```bash
go build -o procs ./cmd/procs
./procs -f examples/demo.yaml
```

`examples/demo.yaml` exercises everything visible in one screen:

```
● db             running          # roots have no depends_on
└─ ● api            running       # nests under its first dependency
   ├─ ● web            running    # colours survive: every process gets a PTY
   └─ ● worker         running +1 # "+1" = one more dependency besides the visible parent
● cache          running
✘ flaky          failed ↻2        # restart: on-failure, backoff 1s 2s 4s… capped at 30s
● stubborn       running          # press d: it ignores SIGTERM, SIGKILL lands after stop_grace
○ once           stopped          # ran once, exited 0
```

Things worth trying: `d` on `stubborn` (watch it take 3s, then die), `r` on `flaky`, `Enter` then `/` to search a log, `/` on the list to filter, `+` to maximize, `q` to quit — every child dies with it.

Headless, for CI or a tmux pane:

```bash
./procs --no-tui -f examples/demo.yaml    # merged [name]-prefixed logs, Ctrl+C stops everything
```

Run the test suite with `go test -race ./...`.

Keys: `j/k`/`↑/↓` move · `g/G` top/bottom · `Enter`/`Tab` logs · `Esc` back · `+` maximize · `s` start · `d` stop (cascades to dependents) · `r` restart (cascades both ways) · `i` switch the main panel between Logs and Info (state, PID, CPU/memory, command, env…) · `f` follow · `/` filter (list) or search (logs, Logs view only) · `n/N` next/prev match (Logs view only) · `?` help · `q`/`Ctrl+C` quit.
