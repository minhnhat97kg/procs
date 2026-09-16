package proc

import (
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"
)

// logQueue bounds the file writer's backlog. Each entry is one line already
// read off the pty, so this is ~1024 lines of slack between a process that
// bursts output and a disk that is slow to take it. Past that, push() drops
// the line rather than making the pty reader wait: the reader is the only
// thing draining the pty, so blocking it eventually blocks the process
// itself, which is a worse failure than a gap in a log file. The gap is
// reported, once, when the file closes.
const logQueue = 1024

// logSink appends lines to a file on its own goroutine.
//
// Ownership follows the same rule as the pty reader and the prober (see
// docs/architecture.md): the sink is created by run() and closed by the same
// run() before it returns, with the same bounded wait the pty drain uses —
// a write parked on a dead NFS mount must not keep run() (and therefore
// Stop) from returning.
//
// `lines` is deliberately never closed. The pty reader may outlive its run
// (an escaped descendant holding the slave open — see run()'s drainTimeout
// comment), so it can still call push() after close(); a send to a channel
// nobody is receiving from just hits the default case and is counted as a
// drop, whereas a send on a closed channel would panic.
type logSink struct {
	lines   chan string
	stop    chan struct{}
	done    chan struct{}
	dropped atomic.Uint64
}

// openLogSink opens path for appending, creating parent directories as
// needed. Directories are 0700 and the file 0600: a log holds whatever the
// process printed, which routinely includes secrets.
//
// The file gets the process's raw pty bytes, exactly as the ring does — no
// ANSI stripping, no timestamps, no prefixes. A pty makes a process emit
// colour precisely because it believes it is on a terminal; rewriting that
// on the way to disk would make the file disagree with what the TUI shows,
// and `cat`/`less -R` render it fine.
func openLogSink(path string) (*logSink, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	s := &logSink{
		lines: make(chan string, logQueue),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go s.run(f)
	return s, nil
}

// push hands a line to the writer without ever blocking; see logQueue.
func (s *logSink) push(line string) {
	select {
	case s.lines <- line:
	default:
		s.dropped.Add(1)
	}
}

// close stops the writer and waits (bounded, like the pty drain) for it to
// flush what is queued and close the file. It returns how many lines were
// dropped, so the caller can say so in the process's own log stream.
func (s *logSink) close() uint64 {
	close(s.stop)
	select {
	case <-s.done:
	case <-time.After(drainTimeout):
	}
	return s.dropped.Load()
}

func (s *logSink) run(f *os.File) {
	defer close(s.done)
	defer f.Close()
	// One write per line, no bufio: the buffering that matters is already
	// the channel above, and an unflushed bufio is exactly how a shutdown
	// leaves a truncated last line.
	raw := func(line string) {
		_, _ = f.WriteString(line + "\n")
	}
	// A gap is marked where it happened rather than summarised at close: a
	// procs that runs for hours would otherwise have to be stopped before
	// the user could learn it lost an hour-old line, and a count at the end
	// of the file says nothing about which lines are missing.
	var reported uint64
	noteDrops := func() {
		if n := s.dropped.Load(); n > reported {
			raw("procs: dropped " + strconv.FormatUint(n-reported, 10) + " log lines (writer could not keep up)")
			reported = n
		}
	}
	write := func(line string) {
		noteDrops()
		raw(line)
	}
	for {
		select {
		case line := <-s.lines:
			write(line)
		case <-s.stop:
			for {
				select {
				case line := <-s.lines:
					write(line)
				default:
					noteDrops()
					return
				}
			}
		}
	}
}
