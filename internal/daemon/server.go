package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/minhnhat97kg/procs/internal/proc"
)

// sendQueue is how many pending frames one connection may hold. Events past
// that are dropped (see conn.push).
const sendQueue = 256

// stopAllGrace bounds the StopAll a `procs down` runs before the daemon
// exits, the same 30s cmd/procs uses on its own shutdown path.
const stopAllGrace = 30 * time.Second

// Serve accepts clients on ln and serves m until ctx is done or a client
// calls Down (`procs down`), whichever comes first. It closes ln (which
// removes the socket file) and returns once every connection is finished.
// It does not stop processes or close m — the caller owns those, exactly as
// it does in the in-process path.
func Serve(ctx context.Context, ln net.Listener, m *proc.Manager) {
	s := &server{m: m, conns: map[*conn]bool{}, down: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
		case <-s.down:
		}
		ln.Close()
		// Hang up on everyone still attached: an attached TUI holds its
		// connection open forever and would otherwise keep Serve in Wait.
		s.mu.Lock()
		for c := range s.conns {
			c.nc.Close()
		}
		s.mu.Unlock()
	}()
	for {
		nc, err := ln.Accept()
		if err != nil {
			break
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.serveConn(nc) }()
	}
	s.wg.Wait()
}

type server struct {
	m     *proc.Manager
	mu    sync.Mutex // guards conns only; never held across a Manager call, so it cannot invert against Manager.mu
	conns map[*conn]bool
	wg    sync.WaitGroup

	down     chan struct{}
	downOnce sync.Once
}

func (s *server) shutdown() { s.downOnce.Do(func() { close(s.down) }) }

// conn is one client. A single writer goroutine owns the socket, fed by a
// bounded queue, so request handlers (one goroutine each, so a slow Stop
// does not block the client's other calls) and event pushes never interleave
// mid-frame.
type conn struct {
	nc   net.Conn
	out  chan frame
	done chan struct{} // closed once the connection is finished, in either direction
	once sync.Once
}

// frame is one queued write plus an optional callback the writer runs once
// the bytes are out — how `procs down` replies before the daemon pulls the
// listener (and this connection) out from under itself.
type frame struct {
	r     response
	after func()
}

func (c *conn) close() { c.once.Do(func() { close(c.done); c.nc.Close() }) }

// reply delivers a method's answer. It blocks if the client is behind but
// gives up when the connection dies — a caller waiting on a response is
// still there, unlike an event nobody asked for.
func (c *conn) reply(r response, after func()) {
	select {
	case c.out <- frame{r: r, after: after}:
	case <-c.done:
		if after != nil {
			after()
		}
	}
}

// push delivers an event. Drop-and-carry-on when the queue is full: the
// Manager's emit is already non-blocking (blocking it deadlocks Stop), and
// blocking here would let one wedged client stall every other client's
// events too. What is lost is only the *hint* that something changed — the
// UI re-reads List()/Logs() on its own tick, so a drop costs at most one
// frame, never data. A client that is merely slow catches up; a dead one is
// reaped when its write fails.
func (c *conn) push(e proc.Event) {
	select {
	case c.out <- frame{r: response{Event: &e}}:
	default:
	}
}

func (s *server) serveConn(nc net.Conn) {
	c := &conn{nc: nc, out: make(chan frame, sendQueue), done: make(chan struct{})}
	s.mu.Lock()
	s.conns[c] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		c.close()
	}()

	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		enc := json.NewEncoder(nc)
		for {
			select {
			case f := <-c.out:
				if err := enc.Encode(f.r); err != nil {
					c.close() // dead or wedged client: stop feeding it
					return
				}
				if f.after != nil {
					f.after()
				}
			case <-c.done:
				return
			}
		}
	}()

	var unsub func()
	var subStop chan struct{}
	var handlers sync.WaitGroup
	dec := json.NewDecoder(bufio.NewReader(nc))
	for {
		var req request
		if err := dec.Decode(&req); err != nil {
			break
		}
		if req.Method == mSubscribe {
			if unsub == nil {
				ch, off := s.m.Subscribe()
				unsub = off
				subStop = make(chan struct{})
				stop := subStop
				handlers.Add(1)
				go func() {
					defer handlers.Done()
					for {
						select {
						case e := <-ch:
							c.push(e)
						case <-stop:
							return
						case <-c.done:
							return
						}
					}
				}()
			}
			c.reply(response{ID: req.ID}, nil)
			continue
		}
		// A client whose last subscriber went away says so, and the pump and
		// the Manager-side subscription both go with it. Without this the
		// daemon kept serialising every event onto a connection nobody was
		// reading from until that connection closed.
		if req.Method == mUnsubscribe {
			if unsub != nil {
				close(subStop)
				unsub()
				unsub, subStop = nil, nil
			}
			c.reply(response{ID: req.ID}, nil)
			continue
		}
		handlers.Add(1)
		go func(req request) {
			defer handlers.Done()
			res := s.handle(req)
			var after func()
			if req.Method == mDown && res.Err == "" {
				after = s.shutdown // only once the client has been told
			}
			c.reply(res, after)
		}(req)
	}
	c.close()
	if unsub != nil {
		unsub()
	}
	handlers.Wait()
	writer.Wait()
}

// handle runs one request against the Manager, which is safe to call
// concurrently — no lock of our own is taken around it, so nothing here can
// invert against Manager.mu.
func (s *server) handle(req request) response {
	res := response{ID: req.ID}
	var val any
	var err error
	switch req.Method {
	case mList:
		val = s.m.List()
	case mLogs:
		val = s.m.Logs(req.Name)
	case mHistory:
		val = s.m.History(req.Name)
	case mCoreCPU:
		val = s.m.CoreCPU(req.Name)
	case mHost:
		val = s.m.Host()
	case mStart:
		err = s.m.Start(req.Name)
	case mStop:
		err = s.m.Stop(req.Name)
	case mRestart:
		err = s.m.Restart(req.Name)
	case mStartOnly:
		err = s.m.StartOnly(req.Name)
	case mStopOnly:
		err = s.m.StopOnly(req.Name)
	case mRestartOnly:
		err = s.m.RestartOnly(req.Name)
	case mStartAll:
		err = s.m.StartAll(context.Background())
	case mStopAll:
		ctx, cancel := context.WithTimeout(context.Background(), stopAllGrace)
		defer cancel()
		err = s.m.StopAll(ctx)
	case mDown:
		ctx, cancel := context.WithTimeout(context.Background(), stopAllGrace)
		defer cancel()
		// The shutdown itself happens after this reply is on the wire —
		// see serveConn: closing the listener also kills this connection.
		err = s.m.StopAll(ctx)
	default:
		err = errors.New("unknown method " + req.Method)
	}
	if err != nil {
		res.Err = err.Error()
		return res
	}
	if val != nil {
		b, merr := json.Marshal(val)
		if merr != nil {
			res.Err = merr.Error()
			return res
		}
		res.Result = b
	}
	return res
}
