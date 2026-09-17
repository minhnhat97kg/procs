# Configuration

`procs.yaml` is a map of process name to settings. There is no wrapper key.
(One top-level key is not a process: `log_location`, below.)

```yaml
api:
  cmd: go run ./cmd/api
  cwd: backend
  env:
    PORT: "8080"
  depends_on: [db]
  restart: on-failure
  stop_grace: 5s
db:
  cmd: postgres -D ./data
```

## Where the file is found

`procs` searches upward from the current directory for `procs.yaml`, returning
the first one found. The search stops at `$HOME` (inclusive) or the
filesystem root, whichever comes first — a config in a parent directory of
your own tree is yours to use; `$HOME` just stops it wandering into `/` or
another user's tree. This covers several git repos living side by side
inside one non-git parent that holds a shared `procs.yaml`: running from
inside any one of them still finds it. `-f path` skips the search.

Any error mentions the file: `procs.yaml: api: restart must be one of no,
on-failure, always`. A bad config exits 2 without opening the TUI.

## Fields

| Field | Default | Meaning |
|---|---|---|
| `cmd` | *(required)* | Run via `$SHELL -c` (falls back to `/bin/sh`). |
| `cwd` | the config file's directory | Relative paths resolve against the config file, not your shell's cwd. |
| `env` | none | Added to the process's environment on top of `procs`' own. |
| `depends_on` | none | Names (or name: condition map) that gate starting this one. See below. |
| `restart` | `no` | `no`, `on-failure`, or `always`. |
| `stop_grace` | `10s` | How long SIGTERM gets before SIGKILL. Any Go duration. |
| `max_restarts` | `0` (unlimited) | Caps *automatic* restarts under `on-failure`/`always`. |
| `ready` | none | A readiness probe. See below. |
| `log_location` | none | A **file** to append this process's output to. Also a top-level key, where it is a **directory**. See below. |

## `log_location`

Logs are in memory by default: a bounded ring per process, gone when `procs`
exits. `log_location` also writes them to disk.

```yaml
log_location: ./logs            # top level: a DIRECTORY, one <name>.log per process
api:
  cmd: go run ./cmd/api
  log_location: /var/log/api.log   # per process: a FILE, wins over the directory
web:
  cmd: pnpm dev                    # -> ./logs/web.log
```

- The **top-level** key is a directory; each process gets `<dir>/<name>.log`.
- A **per-process** key is a file path and overrides the directory for that
  process. It works with or without a top-level default.
- Omit both and nothing changes: in-memory ring only, no files, no
  directories created.
- Relative paths resolve against the **config file's directory**, exactly
  like `cwd` — not your shell's cwd, and not the process's `cwd`.
- `${VAR}` is expanded, `$VAR` is not — the same rule as everywhere else in
  the file (see above).
- Directories are created as needed with mode `0700`, files with `0600`. A
  log holds whatever the process printed, which routinely includes secrets.
- Getting the two kinds the wrong way round fails at load, not at first
  write: a top-level `log_location` pointing at an existing file, or a
  per-process one pointing at an existing directory, is a config error.

What lands in the file:

- **Appended, always.** A restart adds to the file, it never truncates it —
  otherwise the restart would erase the crash you opened the file to read.
  Delete or rotate it yourself when you want it gone.
- **Raw pty bytes**, exactly what the ring and the TUI show: ANSI escapes
  included, no timestamps, no `[name]` prefixes, no reformatting. `less -R`
  renders it as the TUI does; pipe through `sed -r 's/\x1b\[[0-9;]*m//g'` if
  you want it plain.
- **The process's own output only.** `procs`' own status lines ("restarting
  in 1s", "max_restarts reached") stay in the TUI.

If the file cannot be opened — permissions, a full disk, a path that isn't
one — the process still starts and runs normally with the in-memory ring, and
one line saying why appears in its log. It is not retried per line and not
repeated.

Writing never blocks the process: lines go to a bounded 1024-line queue
drained by a separate writer. If output outruns the disk past that, lines are
dropped rather than stalling the process, and the number dropped is reported
once, in both the file and the TUI.

**Not provided, deliberately:** rotation by size or age, compression,
`log_level`, structured/JSON output, timestamp prefixes, and a single merged
file for every process. A log file here is a plain append-only copy of what
the process printed; `logrotate`, `multitail` and friends already do the
rest, and `procs --no-tui > everything.log` is the merged file.

## Sharing a block

A top-level key beginning with `x-` is not a process — it exists to hold a YAML
anchor that real entries merge in, the same convention docker-compose uses:

```yaml
x-service: &svc
  restart: on-failure
  stop_grace: 5s

api: { cmd: go run ./cmd/api, <<: *svc }
web: { cmd: pnpm dev, <<: *svc, depends_on: [api] }
```

Anchors, aliases and `<<` merge keys all work anywhere in the file.

Unknown keys are rejected: `procs.yaml: api: unknown field "command"`.

## Anchors and aliases

YAML anchors/aliases work across the whole file, not just within one entry:

```yaml
a:
  cmd: echo a
  restart: &r on-failure
b:
  cmd: echo b
  restart: *r          # resolves to on-failure
```

A merge key (`<<`) also works, since it rides on the same alias resolution —
own keys still win over merged ones:

```yaml
a: &a
  cmd: echo a
  restart: on-failure
  stop_grace: 5s
b:
  cmd: echo b   # kept — own keys beat a merged one for the same field
  <<: *a        # brings in restart and stop_grace
```

An alias to an anchor that was never defined anywhere in the file is a load
error naming the missing anchor.

## `${VAR}` and `$VAR` are not the same

`${VAR}` is substituted **by procs, when the file loads**, from procs' own
environment. Everything else — `$VAR`, `$1`, `$$`, `$(date)` — is left alone for
the shell to expand **when the process runs**.

That distinction bites in one specific place:

```yaml
api:
  cmd: echo "${PORT}"    # empty — PORT is not in procs' environment at load time
  env: { PORT: "8080" }

api:
  cmd: echo "$PORT"      # 8080 — the shell expands it, and env: reached the child
```

Use `$VAR` for anything you set in `env:`. Use `${VAR}` to pull a value out of
the environment you launched `procs` from. An unset `${VAR}` becomes empty;
`${1}` and other non-identifier forms are left verbatim.

This also means ordinary shell syntax survives intact:

```yaml
loop:  { cmd: 'for i in 1 2 3; do echo $i; done' }
awk:   { cmd: "awk '{print $1}' access.log" }
```

## `.env`

If `<config dir>/.env` exists, `procs` loads it: one `KEY=value` per line,
`#` comments and blank lines ignored, an optional `export ` prefix tolerated,
and surrounding single or double quotes stripped from the value. It is a
dotenv file, not a script — no shell evaluation, and no interpolation
between its own entries.

It feeds two things: `${VAR}` expansion at load time (above), and every
process's environment directly, so commands no longer need `set -a; . ./.env;
set +a` themselves. Precedence, low to high:

```
.env  <  procs' real environment  <  this process's own env:
```

A missing `.env` is not an error. `--env-file path` points at a different
file; `--env-file ""` disables loading entirely.

## Dependencies

`depends_on` gates *starting*. It is a DAG, not a tree — a process may depend
on several — and a cycle is rejected at load (`procs.yaml: dependency cycle: a
-> b -> a`).

The plain list form waits for each dependency to be running, same as always:

```yaml
depends_on: [db, cache]
```

The map form names a per-dependency **condition** instead:

```yaml
depends_on:
  db: { condition: running }               # default — same as the list form
  migrate: { condition: completed }        # exited, any status (success or failure)
  build: { condition: completed_successfully }   # exited 0
  cache: { condition: healthy }            # Running AND cache's own `ready:` probe passes
```

| Condition | Satisfied when |
|---|---|
| `running` (default) | The dependency's state is Running. |
| `completed` | The dependency has run and exited — `Stopped` or `Failed` — whatever the status. A process that has never started does not count; it gets started first. |
| `completed_successfully` | The dependency has run and exited 0 (`Stopped`). A `Failed` run never satisfies this, no matter how long you wait — the dependent stays down, and a line naming the dependency and the unmet condition is written to the dependent's own log so this is never a silent hang. |
| `healthy` | The dependency is Running **and** its `ready:` probe currently reports ready. See Readiness probes below. |

`healthy` needs the dependency to have a `ready:` probe: naming it on a
probe-less dependency would otherwise silently mean "running", and the user
would believe they have a guarantee they do not. It's rejected at load
instead, naming both processes. If the dependency reaches a state it can
never come back from (e.g. `restart: no` and it exited), the dependent's log
says why, the same as `completed_successfully`.

## Readiness probes

Running isn't the same as ready: an `ssh -N` tunnel is Running long before its
forward accepts connections, and a JVM is Running minutes before its port
answers. A `ready:` block adds a background check so `depends_on: {
condition: healthy }` and the UI can tell the difference. A process with no
`ready:` block is considered ready the moment it's Running — every config
written before this existed keeps working unchanged.

Exactly one of three checks, picked by which key is present:

```yaml
tunnel:
  cmd: ssh -N ... mem-staging
  ready: { tcp: 127.0.0.1:27016 }

api:
  cmd: mvn ...
  ready: { http: "http://127.0.0.1:8081/health", period: 5s, initial_delay: 30s }

weird:
  cmd: ./thing
  ready: { exec: "pgrep -f thing >/dev/null", timeout: 3s }
```

| Kind | Ready when |
|---|---|
| `tcp` | Dialing `host:port` succeeds (the connection is closed right away). |
| `http` | A GET to the URL returns any 2xx or 3xx status. |
| `exec` | The command (run through `$SHELL -c`, same as `cmd`, but with its own pipes — it never touches the process's pty) exits 0. |

All other fields are optional and are Go durations, same as `stop_grace`:

| Field | Default | Meaning |
|---|---|---|
| `initial_delay` | `0` | Wait this long after the process reaches Running before the first check. |
| `period` | `1s` | How often to check. |
| `timeout` | `2s` | Per-check timeout. |
| `failures` | `3` | Consecutive failures tolerated, once ready, before flipping back to not ready. |

The first successful check flips the process to ready and logs one line; once
ready, `failures` consecutive failed checks flip it back and log why. The
probe never restarts or stops anything — it only reports what it observes,
in the process's own state (`◐`/`●` in the list, the Info view's Health row)
and to anything depending on it via `condition: healthy`.

An already-satisfied one-shot is not re-run just because something depends on
it: if `build` finished `completed_successfully` earlier in the session,
starting a second process that also depends on it leaves `build` alone. Only
`r` restart on `build` itself re-runs it — that is the user asking directly.

The tree in the process list draws each process under its **first** dependency
(in file order, for the map form too); the rest show as `+N deps` on the row,
and `i` lists them all.

What the three action keys do:

| Key | Effect |
|---|---|
| `s` start | Starts the process **and everything it depends on**, dependencies first. |
| `d` stop | Stops the process **and everything that depends on it**, dependents first. |
| `r` restart | Cascade-stops that set, then starts it again in dependency order. |

A process stopped this way stays stopped: its restart policy will not bring it
back. That is deliberate — otherwise stopping a dependency would fight with the
`restart: always` dependents you just took down with it.

An automatic restart (a crash under `on-failure`/`always`) affects only the
process that crashed. It does not cascade in either direction.

The CLI verbs (`procs start|stop|restart NAME...`) do exactly what the keys
do. `--only` is the opt-out: it acts on precisely the names you gave, no
dependents stopped and no dependencies started. It also skips the
`depends_on` *wait* — `procs restart --only web` while `db` is down means
"just this one, now", so `web` spawns immediately rather than parking on a
dependency you declined to bring up.

## Restart policy

`on-failure` restarts on a non-zero exit, `always` on any exit, `no` never.
Backoff doubles from 1s and is capped at 30s; a run that lasts 10 seconds is
considered stable and resets it. The `↻n` on a row is the restart count.

`max_restarts: N` caps how many times a process is restarted *automatically*
in a row before procs gives up and leaves it in its terminal state (`Failed`,
typically) rather than retrying forever; a line naming the limit is written
to the process's own log when it's reached. `0` (the default) is unlimited,
matching the behaviour before this existed. The same stability rule that
resets backoff also resets this budget: a run that lasts 10 seconds starts a
fresh count. A manual `r` restart does not consume the budget and re-arms
it — the user is explicitly asking for another try.

## Stopping

Every stop sends SIGTERM to the process **group**, waits `stop_grace`, then
sends SIGKILL. There is no path that skips the SIGKILL.

A descendant that escapes the process group (`setsid`) and holds the terminal
open cannot be signalled by `procs`; it stops waiting for such a process after
one second rather than hanging. `procs` still exits, and the escapee survives.

## Containerised processes (CPU/RSS)

CPU and memory are normally summed over the process group `procs` spawned,
which covers anything the command forks. A container breaks that: with

```yaml
api:
  cmd: exec podman run --rm --name mem-api --network host img mvn ...
```

the tracked process is the `podman` *client*, which sits idle at ~0% CPU and
a few MB while the real work runs in the container — a different process
group and cgroup, and not even a descendant of the tracked pid.

`procs` handles this by name. Each sampling pass, it notes every `conmon`
process (the per-container monitor podman leaves running) and the container
name in its argv, and looks for `--name X` (or `--name=X`) in the configured
`cmd` — but only when that `cmd` is itself a `podman run`. When the two
match, CPU and RSS are the sum over that container's process tree instead of
the process group — and so is the Metrics view's per-core breakdown, which
reads the threads of that same set of pids.

What this means in practice:

- **`--name` is required.** A container started without it is sampled exactly
  as before: the idle client's own numbers. No error, no warning.
- The name must be a literal in `cmd`. A name produced by shell expansion
  (`--name $SERVICE`) is not resolved — `procs` never runs the shell to find
  out what it becomes.
- **Podman only.** Docker and plain containerd have a different supervisor
  argv shape and are not detected; they fall back to the process group too.
- **Only `podman run` commands are matched.** `--name` is a common flag, so a
  command that is not a podman run never consults the container map at all —
  tracking `myctl --name mem-api watch` alongside the container above reports
  `myctl`'s own numbers, not the container's.
- **`podman exec` is ignored.** An exec gets its own `conmon` carrying the
  same container name, but supervising only the exec'd command. Podman
  implements healthchecks as execs, so counting one would make a
  health-checked container's row collapse to a few MB once per interval;
  `procs` skips any `conmon` started with `--exec`. Where two real containers
  somehow claim one name (a recreate overlapping its predecessor), the
  higher pid — the newer container — wins.
- **RSS is a sum of per-process RSS**, so pages shared between the
  container's processes are counted once per process. The figure is an
  over-estimate rather than a cgroup-accurate number. This is the same
  accounting the process-group path has always used, not something specific
  to containers.
- Non-container commands are entirely unaffected.

## Running in the background {#daemon}

`procs up` is normally the whole stack: manager, children and TUI in one
process, all of it gone when you close the TUI. `procs up -d` (or
`--detach`) instead leaves the manager and children running and returns once
they are reachable, printing where:

```
$ procs up -d
procs: daemon running for /home/me/api/procs.yaml
  socket: /run/user/1000/procs/api-6184a33a3b0c.sock
  attach: procs attach
```

| Command | Needs a daemon | Does |
|---|---|---|
| `procs up [NAME...]` | no | Today's foreground stack; with names, just those and what they need. With a daemon running, `procs up NAME...` starts those on it instead. |
| `procs up -d [NAME...]` | must **not** be one | Starts the daemon detached. A second one for the same config is refused. |
| `procs attach` | yes | The normal TUI over the socket. Quitting it leaves everything running. |
| `procs start\|stop\|restart NAME...` | yes | Same as the `s`/`d`/`r` keys, cascades included; `--only` opts out. |
| `procs down` | yes | Stops everything, shuts the daemon down, removes the socket. |

`--no-tui` works with `up` and `attach` alike.

The socket lives in `$XDG_RUNTIME_DIR/procs/` (or `/tmp/procs-$UID/` when
that is unset), named after the **absolute path** of the config file: one
daemon per project, so several can run at once and `procs attach` in a
project directory finds its own. There is no setting for this path.

The directory is created 0700 and the socket 0600, and `procs` refuses a
socket directory owned by another user — anyone who can connect to that
socket can run arbitrary commands as you. There is no other authentication,
so do not relax those modes.

A socket left behind by a daemon that crashed is detected (nothing accepts
on it) and taken over by the next `procs up -d`. If the daemon dies while
you are attached, the TUI exits with a message rather than hanging.

### The daemon's own log

Separate from `log_location`, which is the *processes'* output: the daemon
writes anything **procs itself** has to say — a panic, a Manager error, a
shutdown it could not finish — next to its socket, as `<socket>.log`, 0600.
`procs up -d` prints the path, and so does a start that times out. A daemon
that shut down cleanly with nothing to report removes it again, so an
existing file always means something happened.

## Secrets in the Info view

`procs` shows a process's environment in the Info tab, and masks the value of
any variable whose name looks like a secret — `*PASSWORD*`, `*SECRET*`,
`*TOKEN*`, `*API_KEY*`, `*CREDENTIAL*`, `*AUTH*`, case-insensitively. The
variable and its length still show (`MA_MASTER_PASSWORD=•••••••• (13 chars,
hidden)`), because "is it set at all" is what that pane is usually asked;
only the value is withheld. This is a display guard for a terminal that gets
screen-shared and screenshotted — it is not a secrets manager, and the values
are still in your `.env` and in the child's environment.

## Settings file (chart setting) {#chart-setting}

Separate from `procs.yaml` (which describes *what to run*), `procs` reads one
small settings file for *how the TUI looks*:
`$XDG_CONFIG_HOME/procs/config.yaml`, or `~/.config/procs/config.yaml` if
`$XDG_CONFIG_HOME` is unset. Today it has exactly one key:

```yaml
chart: blocks   # braille (default) | blocks
```

`chart` picks the Metrics view's CPU/MEM chart renderer:

| Value | Renders as |
|---|---|
| `braille` (default) | An area chart of braille dot cells — 4x the vertical resolution of a plain block row, 2 samples per terminal column. |
| `blocks` | A single row of block glyphs (`▁▂▃▄▅▆▇█`), for a terminal/font without braille coverage. |

A missing file, a missing `chart:` key, or a file that fails to parse all
fall back to `braille` silently — this is never a reason `procs` refuses to
start. `procs --chart braille|blocks` overrides the file for one run; any
other value is a usage error naming both options.
