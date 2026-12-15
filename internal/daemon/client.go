package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"

	"github.com/minhnhat97kg/procs/internal/proc"
)

// Client is a proc.Backend backed by a daemon on the other end of a unix
// socket. Everything internal/ui asks of a Manager, it asks of this instead;
// the UI cannot tell the difference.
type Client struct {
	nc  net.Conn
	enc *json.Encoder

	// mu guards everything below. It is a client-local lock and is never
	// held while waiting for the daemon, so it cannot interact with the
	// server's (or the Manager's) locking.
	mu      sync.Mutex
	nextID  uint64
	pending map[uint64]chan response
	subs    map[int]chan proc.Event
	nextSub int
	subOn   bool

	done      chan struct{}
	closeOnce sync.Once
}

var _ proc.Backend = (*Client)(nil)

// Dial connects to the daemon listening on path.
func Dial(path string) (*Client, error) {
	nc, err := net.Dial("unix", path)
	if err != nil {
		return nil, err
	}
	c := &Client{
		nc:      nc,
		enc:     json.NewEncoder(nc),
		pending: map[uint64]chan response{},
		subs:    map[int]chan proc.Event{},
		done:    make(chan struct{}),
	}
	go c.read()
	return c, nil
}

// Done is closed when the daemon goes away (or Close is called). The
// attaching command selects on it and exits with a message instead of
// leaving the TUI staring at a dead socket.
func (c *Client) Done() <-chan struct{} { return c.done }

// Close hangs up. The daemon keeps running — detaching a client is not
// shutting the stack down; that is `procs down` (Client.Down).
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.nc.Close()
	})
}

// read demultiplexes the single connection: id 0 frames are event pushes,
// everything else answers a pending call.
func (c *Client) read() {
	dec := json.NewDecoder(bufio.NewReader(c.nc))
	for {
		var r response
		if err := dec.Decode(&r); err != nil {
			break
		}
		if r.Event != nil {
			c.mu.Lock()
			for _, ch := range c.subs {
				// Non-blocking, exactly like Manager.emit: a full
				// subscriber drops the event, and the UI re-reads state on
				// its own tick.
				select {
				case ch <- *r.Event:
				default:
				}
			}
			c.mu.Unlock()
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[r.ID]
		delete(c.pending, r.ID)
		c.mu.Unlock()
		if ok {
			ch <- r // buffered 1, and only ever written once
		}
	}
	// Subscriber channels are deliberately *not* closed: a closed channel
	// would make every select in the UI spin. Done() is the death signal.
	c.Close()
}

// call sends one request and waits for its answer, or for the daemon to die.
func (c *Client) call(method, name string, out any) error {
	ch := make(chan response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return ErrGone
	default:
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	// Encoding under mu also serialises writes to the socket.
	err := c.enc.Encode(request{ID: id, Method: method, Name: name})
	c.mu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}
	select {
	case r := <-ch:
		if r.Err != "" {
			return errors.New(r.Err)
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-c.done:
		return ErrGone
	}
}

func (c *Client) List() []proc.Snapshot {
	var out []proc.Snapshot
	_ = c.call(mList, "", &out)
	return out
}

func (c *Client) Logs(name string) []string {
	var out []string
	_ = c.call(mLogs, name, &out)
	return out
}

func (c *Client) History(name string) []proc.Sample {
	var out []proc.Sample
	_ = c.call(mHistory, name, &out)
	return out
}

func (c *Client) CoreCPU(name string) []proc.CoreLoad {
	var out []proc.CoreLoad
	_ = c.call(mCoreCPU, name, &out)
	return out
}

func (c *Client) Start(name string) error       { return c.call(mStart, name, nil) }
func (c *Client) Stop(name string) error        { return c.call(mStop, name, nil) }
func (c *Client) Restart(name string) error     { return c.call(mRestart, name, nil) }
func (c *Client) StartOnly(name string) error   { return c.call(mStartOnly, name, nil) }
func (c *Client) StopOnly(name string) error    { return c.call(mStopOnly, name, nil) }
func (c *Client) RestartOnly(name string) error { return c.call(mRestartOnly, name, nil) }

func (c *Client) StartAll(ctx context.Context) error { return c.call(mStartAll, "", nil) }
func (c *Client) StopAll(ctx context.Context) error  { return c.call(mStopAll, "", nil) }

// Down stops every process and shuts the daemon down; the socket goes with
// it. The connection dies immediately afterwards, by design.
func (c *Client) Down() error { return c.call(mDown, "", nil) }

// Subscribe hands out a local fan-out channel. The first subscriber turns on
// event pushes for this connection; unsubscribing just drops the channel
// from the map — there is no per-subscriber goroutine to leak, and the
// daemon keeps pushing to the one connection whether or not anyone is
// listening (cheap: the UI subscribes once, for its whole life).
func (c *Client) Subscribe() (<-chan proc.Event, func()) {
	ch := make(chan proc.Event, 256)
	c.mu.Lock()
	id := c.nextSub
	c.nextSub++
	c.subs[id] = ch
	first := !c.subOn
	c.subOn = true
	c.mu.Unlock()
	if first {
		_ = c.call(mSubscribe, "", nil)
	}
	return ch, func() {
		c.mu.Lock()
		delete(c.subs, id)
		last := len(c.subs) == 0 && c.subOn
		if last {
			c.subOn = false
		}
		c.mu.Unlock()
		// Told after the lock is released: call() waits on the wire, and
		// holding c.mu across it would block every other method. A failure
		// here is not worth reporting — the daemon stops pushing when the
		// connection closes anyway, so the worst case is what we had before.
		if last {
			_ = c.call(mUnsubscribe, "", nil)
		}
	}
}

// Host reports the daemon's machine, not this one: `procs attach` can run
// somewhere else entirely, and every "share of the box" figure is drawn
// against whoever is actually running the processes.
func (c *Client) Host() proc.HostInfo {
	var h proc.HostInfo
	_ = c.call(mHost, "", &h)
	return h
}
