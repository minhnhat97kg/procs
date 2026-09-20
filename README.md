# procs

An open-source terminal process manager for local development. Define your
application stack in `procs.yaml`, then start, monitor, restart, and inspect
its processes from one place.

## What it does

- Starts services in dependency order and supports readiness checks.
- Streams logs, tracks process state, and applies restart policies.
- Runs in an interactive terminal UI or a detached daemon mode.
- Keeps local development configuration simple and version-controlled.

![procs running a local application stack](docs/assets/workflow-demo.svg)

```yaml
api:
  cmd: go run ./cmd/api
  cwd: backend
  env: { PORT: "8080" }
  restart: on-failure     # no | on-failure | always
  stop_grace: 5s          # SIGTERM → wait → SIGKILL (default 10s)
web:
  cmd: pnpm dev
  depends_on: [api]       # waits until api is running; see docs/configuration.md for one-shot conditions
```

## Example workflow

```bash
procs -f examples/workflow.yaml
```

```
procs            # find procs.yaml upward (stops at $HOME), start all, open the TUI
procs --no-tui   # merged logs on stdout, Ctrl+C stops everything
procs ls         # show what would run
```

Or leave it running in the background and come and go:

```
procs up -d          # start the stack detached; prints its socket
procs attach         # open the TUI on it (closing the TUI leaves it running)
procs start web      # start web and what it depends on
procs stop db        # stop db and everything that depends on it
procs restart api --only   # exactly api, no cascade either way
procs up web         # bring up just web (and its dependencies)
procs down           # stop everything and shut the daemon down
```

One daemon per config file, so several projects can run at once; `procs
attach` in a project directory finds its own. See
[docs/architecture.md](docs/architecture.md#the-daemon) for the socket and
the wire protocol.

The process list nests each waiting process under the dependency actually
blocking it right now, and carries its age in the current state, its exit code,
and a live countdown while it sits in restart backoff. CPU and memory are
coloured by magnitude, log lines by level — ERROR/FATAL take the whole line red and WARN yellow,
while INFO/DEBUG only dim their timestamp column and mark the level word, so
the message is what you read; stack frames recede and `Caused by:` stands
out. A line that already carries its own escape sequences is left exactly as
the process wrote it. And
all of it drops back to plain text under `NO_COLOR` or off a TTY.

The Metrics charts are drawn against the **whole machine** — every core and
all of RAM — so a chart's height means "share of this box" and two processes
can be compared at a glance. `z` swaps to the selected process's own peak,
which is what you want to watch a JVM's heap creep rather than its share.

The CPU number is also broken down across the cores the process's threads
actually ran on. Every core is drawn, idle ones included — an empty bar is the
answer to "is this JVM spread across the box or pinned to three cores?". They
sit in a grid down the right-hand side and cost no rows; a pane too narrow to
show all of them falls back to a compact `3:96% 7:88%` segment in the CPU
header rather than drawing a partial grid.

Above the CPU chart, that one aggregate number is broken down per core, for
the selected process only:

```
CPU                                   cur 385%   ▕██░░░░░░░░░░▏  2200%
3.9 of 22 cores
 core  3 ▕██████████▏  96%
 core  7 ▕█████████░▏  88%
 core 12 ▕█████████░▏  94%
 core 18 ▕███████░░░▏  72%
 (18 other cores: 0%)
```

385% tells you it is using about four cores' worth; this tells you which
four, and how evenly. Cores at zero collapse into one line rather than
printing eighteen empty bars, and the list is busiest first. In a short pane
the block shrinks to a compact `3:96% 7:88% …` segment on the CPU header
line itself, and in a short *and* narrow one it is the first thing to go.

It is read on demand, from the selected process's threads only, and it is
approximate in one specific way — see
[docs/architecture.md](docs/architecture.md) ("where a thread last ran").
Linux only; elsewhere the block simply does not appear.

## Try it

```bash
go build -o procs ./cmd/procs
./procs -f examples/demo.yaml
```

`examples/demo.yaml` exercises everything visible in one screen (captured at a
120-column terminal; CPU/memory columns appear once the pane is wide enough
for the deepest row, and drop back to the plain state word below that — see
`worker`'s tree row for the width the columns need):

```
● db                 run   0.0%   3.1M  # roots have no depends_on
└─ ● api             run   0.0%   3.1M  # nests under its first dependency
   ├─ ● web          run   0.0%   3.1M  # colours survive: every process gets a PTY
   └─ ● worker       run   0.0%   3.1M  # 2nd dependency (db) doesn't get its own edge; see Info (i) for the full list
● cache              run   0.0%   3.0M
✘ flaky ↻1           fail  0.0%   0.0M  # restart: on-failure, backoff 1s 2s 4s… capped at 30s
● stubborn           run   0.0%   3.2M  # press d: it ignores SIGTERM, SIGKILL lands after stop_grace
○ once               stop  0.0%   0.0M  # ran once, exited 0
```

(CPU/RSS count the whole process group `procs` spawned — a real `go run
./cmd/api` or `pnpm dev` command's actual work, running in a child of the
shell wrapper, is included, not just the idle wrapper. These demo rows read
near zero because the commands themselves are genuinely idle — each is a
loop that mostly sleeps — not because of what's being sampled.

A command that runs a rootless **podman** container is matched by
`--name <container>` and sampled as that container's process tree instead,
since the tracked `podman` client is itself idle. `--name` is required for
this, and docker is not covered — see
[docs/configuration.md](docs/configuration.md#containerised-processes-cpurss).)

Things worth trying: `d` on `stubborn` (watch it take 3s, then die), `r` on `flaky`, `Enter` then `/` to search a log, `/` on the list to filter, `+` to maximize, `q` to quit — every child dies with it.

Headless, for CI or a tmux pane:

```bash
./procs --no-tui -f examples/demo.yaml    # merged [name]-prefixed logs, Ctrl+C stops everything
```

Run the test suite with `go test -race ./...`.

## Log files

Logs live in an in-memory ring by default and go away with `procs`. Point
`log_location` at a directory to keep them:

```yaml
log_location: ./logs      # top level: a directory, one <name>.log per process
api:
  cmd: go run ./cmd/api
  log_location: /var/log/api.log   # per process: an explicit file, wins over the above
```

Appended (never truncated, so a restart doesn't erase the crash you're
reading), raw pty bytes including colour, `0600` files in `0700` directories.
No rotation, no compression, no timestamps, no JSON, no merged file — see
[docs/configuration.md](docs/configuration.md#log_location).

## Settings

The Metrics view's CPU/MEM charts are braille area charts by default (4x
the vertical resolution of a plain block sparkline, coloured green/yellow/
red by how close each column is to the chart's scale). If your terminal
font is missing braille glyphs, fall back to the old block-glyph renderer:

```yaml
# ~/.config/procs/config.yaml ($XDG_CONFIG_HOME/procs/config.yaml if set)
chart: blocks   # braille (default) | blocks
```

or override it for one run with `procs --chart blocks`. See
[docs/configuration.md](docs/configuration.md#chart-setting) for details.

## Documentation

- [docs/configuration.md](docs/configuration.md) — every `procs.yaml` field, what `s`/`d`/`r` cascade to, and why `${VAR}` and `$VAR` behave differently.
- [docs/architecture.md](docs/architecture.md) — package layout, the `Backend` seam, and the concurrency invariants (each one was a shipped bug).

Keys: `j/k`/`↑/↓` move · `g/G` top/bottom · `Enter`/`Tab` logs · `Esc` back · `+` maximize · `s` start · `d` stop (cascades to dependents) · `r` restart (cascades both ways) · `i` cycle the main panel between Logs, Info (state, PID, CPU/memory, command, env…), and Metrics (CPU/RSS trend charts) · `f` follow · `/` filter (list) or search (logs, Logs view only) · `n/N` next/prev match (Logs view only) · `?` help · `q`/`Ctrl+C` quit.
