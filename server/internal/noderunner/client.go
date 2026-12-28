package noderunner

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// Client serializes writes. The owner reads Events and persists its last applied
// sequence, then uses that cursor when dialing a replacement control connection.
type Client struct {
	conn   *controlConn // guarded by connMu: reattach replaces it
	scan   *bufio.Scanner
	mu     sync.Mutex // one write at a time, and none while reattach replaces the connection
	connMu sync.Mutex
	next   net.Conn          // guarded by connMu: the connection reattach waits on, for Close to end
	closed bool              // guarded by connMu
	ready  runnerproto.Event // the host's ready answer: its output and input watermarks

	runner *runnerproto.Metadata // the runner Next may attach to again; nil for dialControl's client, once the child ended and once reattach failed
	id     string                // this client's Handshake.Controller
	last   uint64                // the last output Next returned
	back   time.Time             // when Next last returned (at first, when the client attached)
	inSeq  uint64                // guarded by mu: the input watermark the host must report
	final  bool                  // guarded by mu: a stop or an unnumbered input was sent, so never attach again
}

func Dial(ctx context.Context, m runnerproto.Metadata, last uint64) (*Client, error) {
	hs := m.Handshake(last)
	hs.Controller = rand.Text()
	c, err := dialHandshake(ctx, m, hs)
	if err == nil {
		c.runner, c.id, c.last, c.inSeq, c.back = &m, hs.Controller, last, c.ready.InSeq, time.Now()
	}
	return c, err
}

// dialControl attaches without replaying journal history so shutdown commands are never blocked
// by evicted or large journals. If a pre-upgrade runner ignores NoReplay and rejects cursor 0
// with ErrReplayGap, it retries with a retained cursor from the events directory.
func dialControl(ctx context.Context, m runnerproto.Metadata) (*Client, error) {
	hs := m.Handshake(0)
	hs.NoReplay = true
	c, err := dialHandshake(ctx, m, hs)
	if err == nil || !strings.Contains(err.Error(), ErrReplayGap.Error()) {
		return c, err
	}
	eventsDir := filepath.Join(filepath.Dir(m.Socket), m.Conv+".events")
	seq, ok := latestJournalSeq(eventsDir)
	if !ok {
		return nil, err
	}
	return Dial(ctx, m, seq)
}

func dialHandshake(ctx context.Context, m runnerproto.Metadata, hs runnerproto.Handshake) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := connect(ctx, m)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		capAt := time.Now().Add(5 * time.Second)
		if capAt.Before(deadline) {
			deadline = capAt
		}
		_ = c.conn.SetDeadline(deadline)
	}
	if err = json.NewEncoder(c.conn).Encode(hs); err == nil {
		err = c.awaitReady()
	}
	if !stop() && err == nil {
		err = cmp.Or(ctx.Err(), context.Canceled)
	}
	if err != nil {
		_ = c.conn.Close()
		return nil, err
	}
	return c, nil
}

// connect opens a connection to m's host, which does nothing before it reads a handshake.
func connect(ctx context.Context, m runnerproto.Metadata) (*Client, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", m.Socket)
	if err != nil {
		return nil, err
	}
	conn := &controlConn{Conn: c}
	client := &Client{conn: conn, scan: bufio.NewScanner(conn)}
	client.scan.Buffer(make([]byte, 4096), maxFrame)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return client, nil
}

// awaitReady reads the host's answer to the handshake.
func (c *Client) awaitReady() error {
	e, err := c.read()
	if err == nil && e.Type != runnerproto.EventReady {
		err = errors.New(e.Message)
	}
	c.ready = e
	if err == nil {
		_ = c.conn.SetDeadline(time.Time{})
	}
	return err
}

// latestJournalSeq returns a retained sequence cursor from the newest segment in eventsDir
// for dialing a pre-upgrade runner that requires a non-evicted LastSeq.
func latestJournalSeq(eventsDir string) (uint64, bool) {
	entries, err := os.ReadDir(eventsDir)
	if err != nil {
		return 0, false
	}
	var latest string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".jsonl") && name > latest {
			latest = name
		}
	}
	if latest == "" {
		return 0, false
	}
	if f, err := os.Open(filepath.Join(eventsDir, latest)); err == nil {
		var lastSeq uint64
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 4096), maxFrame)
		for sc.Scan() {
			var ev runnerproto.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
		}
		_ = f.Close()
		if lastSeq > 0 {
			return lastSeq, true
		}
	}
	first, err := strconv.ParseUint(strings.TrimSuffix(latest, ".jsonl"), 10, 64)
	if err != nil || first == 0 {
		return 0, false
	}
	return first - 1, true
}
func (c *Client) Send(r runnerproto.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch r.Type {
	case runnerproto.RequestInput:
		c.final = c.final || r.Seq == 0
	case runnerproto.RequestSignal, runnerproto.RequestExitIdle:
		c.final = true
	case runnerproto.RequestCache:
		var control runnerproto.CacheControl
		c.final = c.final || json.Unmarshal(r.Data, &control) == nil && control.Action == "close"
	}
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := json.NewEncoder(conn).Encode(r)
	if err == nil && r.Type == runnerproto.RequestInput {
		c.inSeq = max(c.inSeq, r.Seq)
	}
	return err
}

// Next is the runner's next event. The host drops a controller that does not read for controlWriteWait, while the
// runner, its child and its journal go on: Next then attaches again and goes on after the last output it returned. It
// fails when that is not possible (reattach), so a caller may take an error for the end of the runner.
func (c *Client) Next() (runnerproto.Event, error) {
	c.conn.pause += time.Since(c.back)
	e, err := c.read()
	if err != nil && c.reattach() {
		e, err = c.read()
	}
	c.back = time.Now()
	if err == nil {
		switch e.Type {
		case runnerproto.EventOutput:
			c.last = e.Seq
		case runnerproto.EventExit:
			c.runner = nil
		}
	}
	return e, err
}

// reattach replaces a control connection the host dropped with a new one to the same runner. Its failure is final. It
// does not dial after Close or a stop. When another controller took this one's place the host refuses it. A host that
// does not (Event.Reattach) is dialed only when this client was behind for controlWriteWait (controlConn): one that kept
// up was not dropped for it but replaced. False too when the runner is gone, or when the host did not write exactly the
// inputs sent here: one may have been lost.
func (c *Client) reattach() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.runner
	c.runner = nil
	if m == nil || c.conn.behind() < controlWriteWait && !c.ready.Reattach || c.final || c.isClosed() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next, err := connect(ctx, *m)
	if err != nil {
		return false
	}
	hs := m.Handshake(c.last)
	hs.Controller, hs.Reattach = c.id, true
	// Under connMu: once Close returned, no handshake is sent.
	c.connMu.Lock()
	c.next = next.conn
	if err = net.ErrClosed; !c.closed {
		err = json.NewEncoder(next.conn).Encode(hs)
	}
	c.connMu.Unlock()
	if err == nil {
		err = next.awaitReady()
	}
	c.connMu.Lock()
	defer c.connMu.Unlock()
	c.next = nil
	if err != nil || c.closed || next.InSeq() != c.inSeq {
		_ = next.conn.Close()
		return false
	}
	_ = c.conn.Close()
	c.conn, c.scan, c.runner = next.conn, next.scan, m
	return true
}

func (c *Client) isClosed() bool {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.closed
}

// controlConn is a control connection that knows how long its client was behind: away from Next while the host may have
// been waiting for room to write. A Read that leaves space in its buffer emptied the socket, and when more comes after
// that the host had not dropped the client by then. One write can span the Read that emptied the socket, but not two:
// once its first bytes are here the client reads the rest without a pause, and a Read without one starts no new stretch.
// So the last two stretches count. The fields belong to Next.
type controlConn struct {
	net.Conn
	before  time.Duration // away between the last two Reads that emptied the socket, once more came after them
	since   time.Duration // away from then to the last Read
	pause   time.Duration // away since the last Read
	emptied bool          // the last Read emptied the socket
	partial bool          // the last Read ended within an output: the host was writing it
}

func (c *controlConn) behind() time.Duration { return c.before + c.since + c.pause }

func (c *controlConn) Read(b []byte) (int, error) {
	start := time.Now()
	n, err := c.Conn.Read(b)
	if n > 0 {
		if c.emptied && c.pause > 0 {
			c.before, c.since = c.since, 0
		}
		c.since, c.pause, c.emptied = c.since+c.pause, 0, n < len(b)
		c.partial = b[n-1] != '\n'
	} else if !c.partial && time.Since(start) >= time.Second {
		// The connection ended while this Read waited for a new output, but the host drops a client while it writes one,
		// or after 90 seconds without a request. A Read that was slow to return with output says nothing: this process
		// may have been stuck. A dropped client is still taken for replaced when this process was stuck for a second or
		// more right in this Read, or when the host was, past its limit, before the first byte of the output it was to
		// write.
		c.before, c.since, c.pause = 0, 0, 0
	}
	return n, err
}

func (c *Client) read() (runnerproto.Event, error) {
	var e runnerproto.Event
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return e, err
		}
		return e, errors.New("runner connection closed")
	}
	err := json.Unmarshal(c.scan.Bytes(), &e)
	return e, err
}
func (c *Client) Close() error {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	c.closed = true
	if c.next != nil {
		_ = c.next.Close()
	}
	return c.conn.Close()
}

// InSeq is the last numbered input the host had written to the child when this client attached (0 from a host that
// predates input sequences): a controller numbers its next input above it.
func (c *Client) InSeq() uint64 { return c.ready.InSeq }
