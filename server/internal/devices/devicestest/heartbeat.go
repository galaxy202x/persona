package devicestest

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// SilentNode answers node.info and then nothing: a connection whose other end went away without a word (a
// machine asleep or off the network: tailcat's userspace TCP has no keepalive).
func SilentNode(context.Context) (net.Conn, error) {
	hubSide, nodeSide := net.Pipe()
	p := rpc.New("n", nodeSide)
	p.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "node.info" {
			return map[string]any{}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	go func() { _ = p.Serve(context.Background(), nodeSide); nodeSide.Close() }()
	return hubSide, nil
}

// TailcatNode is a node reached over tailcat: in this process, answering every call with pid -1 (the ssh one is a
// subprocess with a real pid), so a test can tell which way a call went.
func TailcatNode(dials *atomic.Int32) func(context.Context) (net.Conn, error) {
	return func(context.Context) (net.Conn, error) {
		dials.Add(1)
		hubSide, nodeSide := net.Pipe()
		p := rpc.New("n", nodeSide)
		p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{"pid": -1}, nil
		}
		go func() { _ = p.Serve(context.Background(), nodeSide); nodeSide.Close() }()
		return hubSide, nil
	}
}

// Registration models an address-keyed client. A stale dial waits for its
// deadline. Evicting an already empty cache has no effect.
type Registration struct {
	registered atomic.Bool
	resets     atomic.Int32
	Delay      DelayedWrites
}

func (r *Registration) Reset() {
	if r.registered.Swap(false) {
		r.resets.Add(1)
	}
}

func (r *Registration) Resets() int32 { return r.resets.Load() }

func (r *Registration) Dial(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, error) {
	if r.registered.Swap(true) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	conn, err := dial(ctx)
	if err != nil || r.Resets() != 0 {
		return conn, err
	}
	return r.Delay.Wrap(conn), nil
}

// DelayedWrites models a nonzero scheduling delay after the heartbeat tick.
type DelayedWrites struct {
	enabled atomic.Bool
	count   atomic.Int32
}

func (d *DelayedWrites) Enable()      { d.enabled.Store(true) }
func (d *DelayedWrites) Count() int32 { return d.count.Load() }
func (d *DelayedWrites) Wrap(c net.Conn) net.Conn {
	ctx, cancel := context.WithCancel(context.Background())
	return delayedConn{Conn: c, delay: d, closed: ctx.Done(), cancel: cancel}
}

type delayedConn struct {
	net.Conn
	delay  *DelayedWrites
	closed <-chan struct{}
	cancel context.CancelFunc
}

func (c delayedConn) Close() error {
	c.cancel()
	return c.Conn.Close()
}

func (c delayedConn) Write(b []byte) (int, error) {
	if c.delay.enabled.Load() {
		select {
		case <-c.closed:
			return 0, net.ErrClosed
		case <-time.After(time.Millisecond):
			c.delay.count.Add(1)
		}
	}
	return c.Conn.Write(b)
}

// SSHDown is ssh failing the way it does to a machine behind NAT.
func SSHDown(ctx context.Context) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", "echo 'ssh: connect to host box port 22: Operation timed out' >&2; exit 255")
}

func SSHUp(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeNode$")
	cmd.Env = append(os.Environ(), "PERSONA_FAKE_NODE=1")
	return cmd
}
