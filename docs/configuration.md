# Configuration

`procs.yaml` is a map of process name to settings. There is no wrapper key.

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

`procs` searches upward from the current directory for `procs.yaml` and stops at
the first directory containing `.git` — a config above your repository root is
never picked up. `-f path` skips the search.

Any error mentions the file: `procs.yaml: api: restart must be one of no,
on-failure, always`. A bad config exits 2 without opening the TUI.

## Fields

| Field | Default | Meaning |
|---|---|---|
| `cmd` | *(required)* | Run via `$SHELL -c` (falls back to `/bin/sh`). |
| `cwd` | the config file's directory | Relative paths resolve against the config file, not your shell's cwd. |
| `env` | none | Added to the process's environment on top of `procs`' own. |
| `depends_on` | none | Names that must be running before this one starts. |
| `restart` | `no` | `no`, `on-failure`, or `always`. |
| `stop_grace` | `10s` | How long SIGTERM gets before SIGKILL. Any Go duration. |

Unknown keys are rejected: `procs.yaml: api: unknown field "command"`.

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

## Dependencies

`depends_on` gates *starting*: a process waits until each dependency is running.
It is a DAG, not a tree — a process may depend on several — and a cycle is
rejected at load (`procs.yaml: dependency cycle: a -> b -> a`).

The tree in the process list draws each process under its **first** dependency;
the rest show as `+N deps` on the row, and `i` lists them all.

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

## Restart policy

`on-failure` restarts on a non-zero exit, `always` on any exit, `no` never.
Backoff doubles from 1s and is capped at 30s; a run that lasts 10 seconds is
considered stable and resets it. The `↻n` on a row is the restart count.

## Stopping

Every stop sends SIGTERM to the process **group**, waits `stop_grace`, then
sends SIGKILL. There is no path that skips the SIGKILL.

A descendant that escapes the process group (`setsid`) and holds the terminal
open cannot be signalled by `procs`; it stops waiting for such a process after
one second rather than hanging. `procs` still exits, and the escapee survives.
