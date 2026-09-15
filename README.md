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

Keys: `j/k`/`↑/↓` move · `g/G` top/bottom · `Enter`/`Tab` logs · `Esc` back · `+` maximize · `s` start · `d` stop · `r` restart · `f` follow · `/` filter (list) or search (logs) · `n/N` next/prev match · `?` help · `q`/`Ctrl+C` quit.
