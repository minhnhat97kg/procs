# procs — design

Process manager cho dev: đọc `procs.yaml`, spawn/quản lý process, TUI kiểu lazygit. Go + bubbletea.
Không phải debugger. Không phải init system.

Repo: `~/project/procs`, module `github.com/minhnhat97kg/procs`.

## Quyết định đã chốt

| Câu hỏi | Chọn | Lý do |
|---|---|---|
| Vòng đời process vs UI | Single-process trước, ranh giới sẵn cho daemon (C) | Ship nhanh, không viết lại khi cần `attach` |
| Config | YAML riêng `procs.yaml` | Không bám schema debugger của launch.json |
| Bắt output | PTY cho mọi process, không forward stdin | Giữ màu/line-buffer; interactive để v2 |
| Core | Manager + mutex + event broadcast (không actor) | Đơn giản, đủ cho ~20 process |
| v1 scope | start/stop/restart/logs, restart policy, depends_on (started), follow/search log, filter | Health check, watch → v2 |

## Kiến trúc

```
cmd/procs            main: flag → config.Load → proc.New → ui.Run(backend) | headless
internal/config      parse + validate procs.yaml → []proc.Config
internal/proc        Process, Manager, Backend interface, events
internal/ring        ring buffer dòng log, giữ ANSI
internal/ui          bubbletea model/update/view
```

UI phụ thuộc duy nhất vào `proc.Backend`. Daemon (v2) = `Backend` khác qua unix socket; UI không đổi.

## Domain `Process` (`internal/proc`)

```go
type State int // Pending → Starting → Running → Stopping → Stopped | Failed
// Stopped: exit 0 hoặc user stop. Failed: exit ≠ 0 hoặc spawn lỗi (exit -1).

type RestartPolicy string // "no" (default) | "on-failure" | "always"

type Config struct {
    Name      string
    Cmd       string            // chạy qua $SHELL -c (fallback /bin/sh)
    Cwd       string
    Env       map[string]string
    DependsOn []string
    Restart   RestartPolicy
    StopGrace time.Duration     // default 10s
}

type Process struct {
    cfg         Config
    mu          sync.Mutex
    state       State
    pid, exit   int
    restarts    int
    userStopped bool            // chặn restart policy sau Stop()
    cmd         *exec.Cmd
    pty         *os.File
    logs        *ring.Buffer
    done        chan struct{}   // đóng khi Wait() trả về (tạo mới mỗi lần start)
    ready       chan struct{}   // đóng khi vào Running — cho depends_on
    emit        func(Event)
}

type Snapshot struct { Name string; State State; PID, Exit, Restarts int; Since time.Time }
```

Vòng đời — goroutine `run()` mỗi lần start:
1. `pty.Start(cmd)` (creack/pty đặt Setsid → session leader, pgid riêng). Lỗi → `Failed`, exit -1, ghi lỗi vào log.
2. Goroutine copy `pty → ring`; mỗi dòng `emit(LogLine)`. EOF → kết thúc im lặng.
3. `cmd.Wait()` → exit code, `setState(Stopped|Failed)`, đóng `done`.
4. Restart policy: `always` luôn; `on-failure` khi exit ≠ 0; không bao giờ khi `userStopped`. Backoff 1s·2ⁿ, cap 30s; reset khi Running ≥ 10s.

Stop — không nhánh nào thiếu SIGKILL:
```go
func (p *Process) Stop() error {
    p.setState(Stopping); p.userStopped = true
    syscall.Kill(-pgid, SIGTERM)                // cả process group
    select {
    case <-p.done:
    case <-time.After(p.cfg.StopGrace):
        syscall.Kill(-pgid, SIGKILL); <-p.done
    }
}
```
Restart = Stop, rồi Start với `userStopped=false`; `restarts++`.

Bất biến: `state` chỉ đổi qua `setState()`, nơi duy nhất gọi `emit`. Bên ngoài chỉ thấy `Snapshot`.

## `Manager` (`internal/proc`)

```go
type Manager struct {
    mu    sync.RWMutex
    procs map[string]*Process
    order []string              // thứ tự trong config
    subs  []chan Event
}

type EventKind int // StateChanged | LogLine
type Event struct { Kind EventKind; Name string; State State; Line string }

type Backend interface {
    List() []Snapshot
    Logs(name string) []string
    Start(name string) error
    Stop(name string) error
    Restart(name string) error
    StartAll(ctx context.Context) error
    StopAll(ctx context.Context) error
    Subscribe() (<-chan Event, func())
}

func New(cfgs []Config) (*Manager, error) // validate: tên trùng, dep không tồn tại, cycle (DFS)
```

- `Start(name)`: chờ `<-dep.ready` cho mọi dep trong goroutine (state `Pending` khi chờ), rồi spawn. Không block caller.
- `StopAll`: theo bậc dependency ngược, song song trong cùng bậc; ctx timeout tổng 30s.
- `emit`: non-blocking send, subscriber chậm bị drop. UI dùng event chỉ để trigger refresh; dữ liệu lấy từ `List()`/`Logs()`.
- `Subscribe` channel buffer 256.

## Config (`internal/config`)

`procs.yaml` — tìm ở cwd rồi đi lên tới thư mục chứa `.git`, hoặc `-f path`. Top-level là map tên → process:

```yaml
api:
  cmd: go run ./cmd/api
  cwd: backend          # tương đối với procs.yaml
  env: { PORT: "8080" }
  restart: on-failure
  stop_grace: 5s
web:
  cmd: pnpm dev
  depends_on: [api]
```

- `${VAR}` trong `cmd`/`env` expand bằng `os.ExpandEnv` lúc load.
- Validate: tên không rỗng, `cmd` bắt buộc, `restart` thuộc enum, `stop_grace` parse được, `depends_on` trỏ tên có thật, không cycle. Lỗi kèm tên process, exit 2, không mở TUI.
- Thứ tự process = thứ tự xuất hiện trong file: decode qua `yaml.Node` (yaml.v3 không giữ thứ tự khi decode thẳng vào map).

## CLI (`cmd/procs`) — `flag` stdlib

```
procs                 = procs up
procs up [-f file]    start tất cả, mở TUI; thoát TUI = StopAll
procs up --no-tui     log gộp ra stdout, prefix [name] có màu; Ctrl+C = StopAll
procs ls              in tên / cmd / depends_on từ config, không chạy gì
```
`signal.Notify(SIGINT, SIGTERM)` → `StopAll`. `main` có `defer StopAll` để panic UI không để lại process mồ côi.

## UI (`internal/ui`) — bubbletea + lipgloss + bubbles(viewport, textinput)

Layout lazygit: cột trái 1/3 (min 28), cột phải còn lại, footer 1 dòng.

```
╭ Status ──────────────╮╭ Logs: api ──────────────────────────╮
│ procs.yaml · 3 procs ││                                     │
│ 2 running · 1 failed ││                                     │
╰──────────────────────╯│                                     │
╭ Processes ───────────╮│                                     │
│ ● api      running   ││                                     │
│ ✘ web      failed  1 ││                                     │
│ ○ db       pending   ││                                     │
╰──────────────────────╯╰─────────────────────────────────────╯
 ? help  ⏎ logs  + max  s start  d stop  r restart  f follow  / filter  q quit
```

Panel focus: border màu accent. List chỉ có icon / tên / state / restarts.

```go
type model struct {
    be       proc.Backend
    procs    []proc.Snapshot
    cursor   int
    focus    panel            // list | logs
    maximize bool
    logs     viewport.Model
    follow   bool             // GotoBottom sau mỗi refresh
    filter   textinput.Model  // "/" ở list: substring trên tên
    search   textinput.Model  // "/" ở logs: highlight, n/N
    showHelp bool
    confirmQuit bool
    w, h     int
}
```

- `Init`: cmd đọc `be.Subscribe()` → mỗi event thành `tea.Msg`. LogLine dồn dập → coalesce bằng `tea.Tick(50ms)`; `Update` chỉ đánh dấu dirty, refresh gọi `be.List()`/`be.Logs(cur)`. Model không giữ log riêng.
- Keys: `j/k ↑↓` · `Enter/Tab` sang logs · `Esc` về list · `+` maximize panel đang focus · `s d r` · `f` follow · `/` filter hoặc search theo panel · `n/N` · `?` help overlay · `q`/`Ctrl+C` quit (xác nhận nếu còn Running).
- ANSI: viewport nhận string thô; ring buffer append `\x1b[0m` vào dòng có escape để màu không tràn. Không wrap trong v1 (cắt dòng).

## Error handling

| Tình huống | Xử lý |
|---|---|
| Config lỗi | in `procs.yaml: <name>: <lý do>`, exit 2 |
| Spawn fail | `Failed`, exit -1, lỗi vào log process; restart policy vẫn áp dụng |
| Stop quá grace | SIGKILL; `Stop` luôn kết thúc trong `StopGrace + ε` |
| Event drop | chấp nhận, UI poll lại |
| PTY EOF | kết thúc copy goroutine, không log |
| Panic UI | bubbletea restore terminal; `defer StopAll` trong main |

## Testing — `go test -race ./...`, spawn test dùng `sh`, skip Windows

| Package | Test | Kiểm gì |
|---|---|---|
| proc | TestStopKillsProcessGroup | `sh -c "sleep 100 & sleep 100"` → Stop → pgid trống |
| proc | TestStopForceKillsAfterGrace | `trap '' TERM; sleep 100`, grace 200ms → Stopped < 1s |
| proc | TestRestartOnFailureBackoff | `exit 1` → restart đúng số lần, backoff tăng |
| proc | TestUserStopDisablesRestart | `restart: always` + Stop → không restart |
| proc | TestDependsOnWaitsForReady | web spawn sau khi api Running |
| proc | TestManagerRejectsCycle | a→b→a → lỗi lúc New |
| ring | TestRingKeepsLastN, TestRingAnsiReset | wrap-around; `\x1b[0m` được thêm |
| config | TestLoadValidate | table-driven: thiếu cmd, restart sai, dep lạ, `${VAR}` |
| ui | TestUpdateKeys | `j/k` cursor, `Enter/Esc` focus, `+` maximize qua `Update(tea.KeyMsg)` |

Không test `View`. Smoke thủ công: tmux `send-keys` + `capture-pane`.

## Ngoài scope v1 (v2 candidates)

Daemon + `attach`; health check + `depends_on: healthy`; watch/reload; forward stdin (interactive); wrap log; import launch.json.
