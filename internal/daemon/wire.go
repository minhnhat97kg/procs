// Package daemon exposes a *proc.Manager over a unix socket. Client
// satisfies proc.Backend by talking to a Serve on the other end, so
// internal/ui and headless mode run unchanged against either an in-process
// Manager or a background daemon.
//
// Wire format — newline-delimited JSON, both directions, one connection:
//
//	client -> server   {"id":7,"method":"Start","name":"api"}
//	server -> client   {"id":7}                                 // ok, no value
//	server -> client   {"id":7,"err":"unknown process: api"}     // failed
//	server -> client   {"id":7,"result":[{"Name":"api",...}]}    // List/Logs/History
//	server -> client   {"id":0,"event":{"Kind":1,"Name":"api","Line":"..."}}
//
// id is a per-connection counter; id 0 is reserved for unsolicited event
// pushes, which start after the first "Subscribe" request on that
// connection. result is the method's return value, JSON-encoded as-is
// (proc.Snapshot, []string, []proc.Sample). That is the whole protocol:
// no versioning, no framing beyond the newline, no auth beyond the socket's
// 0600 mode.
package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/minhnhat97kg/procs/internal/proc"
)

type request struct {
	ID     uint64 `json:"id"`
	Method string `json:"method"`
	Name   string `json:"name,omitempty"`
}

type response struct {
	ID     uint64          `json:"id"`
	Err    string          `json:"err,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Event  *proc.Event     `json:"event,omitempty"`
}

// Method names are the Backend method names verbatim, plus Subscribe (turns
// on event pushes for this connection) and Down (stop everything, then shut
// the daemon down).
const (
	mList        = "List"
	mLogs        = "Logs"
	mHistory     = "History"
	mCoreCPU     = "CoreCPU"
	mStart       = "Start"
	mStop        = "Stop"
	mRestart     = "Restart"
	mStartOnly   = "StartOnly"
	mStopOnly    = "StopOnly"
	mRestartOnly = "RestartOnly"
	mStartAll    = "StartAll"
	mStopAll     = "StopAll"
	mSubscribe   = "Subscribe"
	mUnsubscribe = "Unsubscribe"
	mHost        = "Host"
	mDown        = "Down"
)

// EnsureDir creates the 0700 directory that holds a daemon's socket and its
// log, refusing one this uid does not own. Exported because the parent of a
// detached daemon has to open the log file before the child has run Listen —
// doing it only in Listen made the very first `procs up -d` on a machine fail
// to open a log in a directory that did not exist yet.
func EnsureDir(sock string) error {
	dir := filepath.Dir(sock)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("refusing to use %s: not owned by uid %d", dir, os.Getuid())
	}
	return os.Chmod(dir, 0o700)
}

// LogPath is the daemon's own log, beside its socket: the same name with a
// .log suffix. Not the processes' output (that is log_location) — this is
// procs itself, the one thing that had nowhere to speak once it detached.
func LogPath(sock string) string {
	return strings.TrimSuffix(sock, ".sock") + ".log"
}

// ErrRunning is Listen's answer to "a daemon already holds this socket".
var ErrRunning = errors.New("daemon already running")

// ErrGone is what every client call returns once the daemon has gone away.
var ErrGone = errors.New("daemon is gone")

// SocketPath derives the socket for one config file: $XDG_RUNTIME_DIR/procs/
// (falling back to /tmp/procs-$UID/), named after the *absolute* path of the
// config, so two projects can run daemons at once and each `procs attach`
// finds its own. The name keeps the project directory's basename for a human
// reading `ls`, plus a hash of the full path for uniqueness — a plain
// encoding of the path would blow past the ~104-byte sun_path limit.
func SocketPath(configFile string) (string, error) {
	abs, err := filepath.Abs(configFile)
	if err != nil {
		return "", err
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/tmp/procs-%d", os.Getuid())
	} else {
		dir = filepath.Join(dir, "procs")
	}
	sum := sha256.Sum256([]byte(abs))
	base := filepath.Base(filepath.Dir(abs))
	base = strings.Map(func(r rune) rune {
		if r == '.' || r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return '_'
	}, base)
	if len(base) > 32 {
		base = base[:32]
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%x.sock", base, sum[:6])), nil
}

// Listen prepares and listens on path: the directory is created 0700 and
// refused if it is not owned by this uid, a socket left behind by a crashed
// daemon is taken over, and a live one is refused with ErrRunning. The
// socket ends up 0600 — whoever can connect to it can run arbitrary
// commands.
func Listen(path string) (net.Listener, error) {
	if err := EnsureDir(path); err != nil {
		return nil, err
	}
	if err := takeOver(path); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Narrow the window between bind and chmod by also clamping via the
	// listener's own file: net.Listen honours the umask, which is usually
	// 022 (so 0755) — chmod immediately, before anything is served.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// takeOver decides what an existing socket file means: a successful dial is
// a live daemon (ErrRunning), a refused one is the corpse a crashed daemon
// left behind and is removed.
func takeOver(path string) error {
	c, err := net.Dial("unix", path)
	if err == nil {
		c.Close()
		return ErrRunning
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return os.Remove(path)
}
