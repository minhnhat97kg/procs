# procs

An open-source terminal process manager for local development. Describe your
stack in `procs.yaml`, then start, monitor, restart, and inspect its services
from one place.

![procs running a local application stack](examples/demo.gif)

## Install

Requires Go 1.26.4 or newer.

```bash
go install github.com/minhnhat97kg/procs/cmd/procs@latest
```

Or build from a clone:

```bash
go build -o procs ./cmd/procs
```

## Quick start

Run the included local-stack example:

```bash
procs -f examples/workflow.yaml
```

Or create `procs.yaml` in your project:

```yaml
database:
  cmd: postgres -D ./data

api:
  cmd: go run ./cmd/api
  depends_on: [database]

web:
  cmd: pnpm dev
  depends_on: [api]
```

Then run `procs`. Press `?` in the UI to see all keyboard shortcuts.

## Features

- Dependency-aware startup and readiness checks.
- Live logs, process state, restart policies, and resource metrics.
- Interactive terminal UI or detached daemon mode.
- Per-process environment, working directory, graceful shutdown, and log files.

## Common commands

```bash
procs                 # start the stack and open the UI
procs up -d           # start it in the background
procs logs api --follow # follow one service's logs
procs restart api     # restart a service and its dependents
procs down            # stop the stack
```

## Documentation

- [Configuration reference](docs/configuration.md)
- [Architecture](docs/architecture.md)
- [Full demo configuration](examples/demo.yaml)
- [Small workflow example](examples/workflow.yaml)

## Development

```bash
go test -race ./...
```
