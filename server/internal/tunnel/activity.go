package tunnel

import (
	"net"
	"sync/atomic"
	"time"
)

// Keep the raw stream private so callers cannot bypass activity tracking.
// Embedding preserves the transport's deadlines and address methods.
type transport = net.Conn

// ActivityConn is a connection that notes when bytes last moved: a read returning data, or a piece of a write going
// out (writes are split so a big one on a slow link shows progress while it lasts).
type ActivityConn struct {
	transport
	now   func() time.Time // nil: time.Now
	last  atomic.Int64     // unix nanoseconds
	reads atomic.Uint64
}

const ActivityChunk = 32 << 10

func (c *ActivityConn) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *ActivityConn) touch() { c.last.Store(c.clock().UnixNano()) }

// TrackActivity starts a new observation window on this transport.
func TrackActivity(conn net.Conn, now func() time.Time) *ActivityConn {
	c := &ActivityConn{transport: conn, now: now}
	c.touch()
	return c
}

// Reads reports how many reads returned data on this transport.
func (c *ActivityConn) Reads() uint64 { return c.reads.Load() }

// Idle measures the time since either direction last made progress.
func (c *ActivityConn) Idle() time.Duration { return c.clock().Sub(time.Unix(0, c.last.Load())) }

func (c *ActivityConn) Read(p []byte) (int, error) {
	n, err := c.transport.Read(p)
	if n > 0 {
		c.reads.Add(1)
		c.touch()
	}
	return n, err
}

func (c *ActivityConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n, err := c.transport.Write(p[:min(len(p), ActivityChunk)])
		written += n
		if n > 0 {
			c.touch()
		}
		if err != nil {
			return written, err
		}
		p = p[n:]
	}
	return written, nil
}
