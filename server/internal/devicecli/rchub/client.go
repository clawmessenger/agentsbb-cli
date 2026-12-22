package rchub

import (
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Conn is the transport-side connection handle the hub reads and writes.
// net.Conn satisfies it; tests use net.Pipe.
type Conn interface {
	io.Reader
	io.Writer
	io.Closer
}

type deadlineConn interface {
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

type outFrame struct {
	data []byte
	ack  chan struct{}
}

// clientConn is one local IPC connection (authenticated or not).
type clientConn struct {
	hub  *Hub
	conn Conn

	responses chan outFrame // send queue (SendQueueMax)
	events    chan outFrame // event queue (EventQueueMax)

	closeOnce   sync.Once
	closeSignal chan struct{}
	closed      atomic.Bool

	// Guarded by hub.mu.
	authenticated bool
	name          string
	version       string
	pid           int64
	subscriptions []string
	subSet        map[string]bool

	inflightMu sync.Mutex
	inflight   map[int64]struct{}
}

func newClientConn(h *Hub, conn Conn) *clientConn {
	return &clientConn{
		hub:         h,
		conn:        conn,
		responses:   make(chan outFrame, SendQueueMax),
		events:      make(chan outFrame, EventQueueMax),
		closeSignal: make(chan struct{}),
		inflight:    make(map[int64]struct{}),
	}
}

func (c *clientConn) reserveID(id int64) bool {
	c.inflightMu.Lock()
	defer c.inflightMu.Unlock()
	if _, exists := c.inflight[id]; exists {
		return false
	}
	c.inflight[id] = struct{}{}
	return true
}

func (c *clientConn) releaseID(id int64) {
	c.inflightMu.Lock()
	delete(c.inflight, id)
	c.inflightMu.Unlock()
}

func (c *clientConn) enqueueResponse(data []byte, ack chan struct{}) bool {
	if c.closed.Load() {
		return false
	}
	select {
	case c.responses <- outFrame{data: data, ack: ack}:
		return true
	default:
		return false
	}
}

func (c *clientConn) enqueueEvent(data []byte) bool {
	if c.closed.Load() {
		return false
	}
	select {
	case c.events <- outFrame{data: data}:
		return true
	default:
		return false
	}
}

// closeWithError best-effort queues one error frame (id optional) and closes
// the connection after the writer flushes pending responses.
func (c *clientConn) closeWithError(id *int64, code string) {
	c.closeOnce.Do(func() {
		if data := encodeError(id, code, nil); len(data) > 0 {
			select {
			case c.responses <- outFrame{data: data}:
			default:
			}
		}
		c.closed.Store(true)
		close(c.closeSignal)
	})
}

// closeSilently closes the connection without sending anything.
func (c *clientConn) closeSilently() {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.closeSignal)
	})
}

func (c *clientConn) writeLoop() {
	defer func() { _ = c.conn.Close() }()

	write := func(f outFrame) bool {
		if len(f.data) > 0 {
			if d, ok := c.conn.(deadlineConn); ok {
				_ = d.SetWriteDeadline(time.Now().Add(c.hub.cfg.WriteTimeout))
			}
			line := make([]byte, len(f.data)+1)
			copy(line, f.data)
			line[len(f.data)] = '\n'
			if _, err := c.conn.Write(line); err != nil {
				return false
			}
		}
		if f.ack != nil {
			close(f.ack)
		}
		return true
	}

	for {
		// Responses take priority so hello response precedes its connection snapshot.
		select {
		case f := <-c.responses:
			if !write(f) {
				return
			}
			continue
		default:
		}
		select {
		case f := <-c.responses:
			if !write(f) {
				return
			}
		case f := <-c.events:
			if !write(f) {
				return
			}
		case <-c.closeSignal:
			// Best effort: flush queued responses (e.g. slow_client / shutdown
			// ack), drop pending events and close.
			for {
				select {
				case f := <-c.responses:
					if !write(f) {
						return
					}
				default:
					return
				}
			}
		}
	}
}
