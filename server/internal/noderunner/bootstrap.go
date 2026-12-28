package noderunner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"golang.org/x/net/http/httpproxy"
)

var (
	bootstrapExchangeTimeout = 30 * time.Second
	preparedAbortGrace       = 500 * time.Millisecond
)

// Prepared owns one detached launch. Close aborts an incomplete launch; after
// Launch the caller owns the Client. The rendezvous carries no on-disk secrets.
type Prepared struct {
	conn       net.Conn
	dec        *json.Decoder
	cmd        *exec.Cmd
	endpoints  runnerproto.Endpoints
	done       chan struct{}
	abortFn    func()
	dialFn     func(context.Context, runnerproto.Metadata, uint64) (*Client, error)
	abortGrace time.Duration
	socket     string
	conv       string
	pid        int
	procID     osproc.ProcIdentity

	connCloseOnce sync.Once
	connCloseErr  error
	teardownOnce  sync.Once

	mu        sync.Mutex
	launching bool
	launched  bool
	closed    bool
	meta      runnerproto.Metadata
}

// Endpoints returns the local cache/gate addresses announced during bootstrap.
func (p *Prepared) Endpoints() runnerproto.Endpoints { return p.endpoints }

func Prepare(ctx context.Context, binary, dir, logs, conv string, resources runnerproto.Resources) (*Prepared, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	socket, _, err := paths(dir, conv)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(socket)
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	if err = privatePath(root, true); err != nil {
		return nil, err
	}
	// A launch id is unique; never remove a rendezvous owned by another launch.
	ln, err := osproc.Listen("unix", socket+".boot")
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	defer os.Remove(socket + ".boot")
	if err = os.Chmod(socket+".boot", 0600); err != nil {
		return nil, err
	}
	cmd := osproc.RunnerCommand(binary, []string{"runner", "--data-dir", dir, "--log-dir", logs, "--conv", conv, "--bootstrap", socket + ".boot"}, conv)
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	// Capture the child's process identity before starting Wait so a fast exit
	// cannot be reaped and have its PID reused before Identify runs.
	pid := cmd.Process.Pid
	procID := osproc.Identify(pid)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	abort := func() {
		select {
		case <-done:
			return
		default:
		}
		if procID.Start != "" {
			if procID.StillIs(pid) {
				if err := osproc.StopGroup(pid, true); err != nil {
					_ = cmd.Process.Kill()
				}
			}
		} else {
			_ = cmd.Process.Kill()
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}
	// Closing the listener wakes Accept on cancellation or early child exit;
	// no polling or fixed sleep.
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	acceptDone := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-done:
			_ = ln.Close()
		case <-acceptDone:
		}
	}()
	c, err := ln.Accept()
	close(acceptDone)
	<-watchDone
	if err != nil {
		select {
		case <-done:
			// The runner ended before it connected: say how, not only that the listener was closed under Accept.
			return nil, fmt.Errorf("runner bootstrap: the runner exited before connecting (%s): %w", cmd.ProcessState, err)
		default:
		}
		abort()
		return nil, fmt.Errorf("runner bootstrap: %w", err)
	}
	p := &Prepared{
		conn:    c,
		dec:     json.NewDecoder(io.LimitReader(c, maxFrame)),
		cmd:     cmd,
		done:    done,
		abortFn: abort,
		socket:  socket,
		conv:    conv,
		pid:     pid,
		procID:  procID,
	}
	if err = prepareAcceptedConn(ctx, p, resources); err != nil {
		_ = p.closeConn()
		abort()
		cleanupStaleRendezvous(socket, conv, pid, procID.Start)
		return nil, err
	}
	return p, nil
}

func prepareAcceptedConn(ctx context.Context, p *Prepared, resources runnerproto.Resources) error {
	stopConn := context.AfterFunc(ctx, func() { _ = p.closeConn() })
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(bootstrapExchangeTimeout)
	}
	_ = p.conn.SetDeadline(deadline)
	err := json.NewEncoder(p.conn).Encode(resources)
	if err == nil {
		err = p.dec.Decode(&p.endpoints)
	}
	if !stopConn() && err == nil {
		err = ctx.Err()
		if err == nil {
			err = context.Canceled
		}
	}
	if err != nil {
		return errors.New("runner resources unavailable")
	}
	// Clear Prepare's deadline so a subsequent Launch uses launchCtx's own lifetime.
	_ = p.conn.SetDeadline(time.Time{})
	return nil
}

func (p *Prepared) closeConn() error {
	if p == nil || p.conn == nil {
		return nil
	}
	p.connCloseOnce.Do(func() {
		p.connCloseErr = p.conn.Close()
	})
	return p.connCloseErr
}

func (p *Prepared) rendezvousIdentity(m runnerproto.Metadata) (socket, conv string, pid int, startTime string) {
	if m.PID >= 2 && m.StartTime != "" && m.Socket != "" && m.Conv != "" {
		return m.Socket, m.Conv, m.PID, m.StartTime
	}
	return cmp.Or(m.Socket, p.socket), cmp.Or(m.Conv, p.conv), cmp.Or(m.PID, p.pid), cmp.Or(m.StartTime, p.procID.Start)
}

func (p *Prepared) abortIncomplete() {
	if p == nil {
		return
	}
	p.teardownOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		m := p.meta
		p.mu.Unlock()
		_ = p.closeConn()
		if m.ChildPID > 1 && m.ChildStartTime != "" && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
			_ = osproc.StopSession(m.ChildPID, true)
		}
		if p.done != nil {
			grace := p.abortGrace
			if grace <= 0 {
				grace = preparedAbortGrace
			}
			timer := time.NewTimer(grace)
			select {
			case <-p.done:
				timer.Stop()
			case <-timer.C:
				if p.abortFn != nil {
					p.abortFn()
				}
			}
		} else if p.abortFn != nil {
			p.abortFn()
		}
		socket, conv, pid, startTime := p.rendezvousIdentity(m)
		cleanupStaleRendezvous(socket, conv, pid, startTime)
	})
}

func (p *Prepared) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.launched {
		p.mu.Unlock()
		return p.closeConn()
	}
	p.closed = true
	p.mu.Unlock()
	err := p.closeConn()
	p.abortIncomplete()
	return err
}

func (p *Prepared) Launch(ctx context.Context, child runnerproto.Child) (*Client, runnerproto.Metadata, error) {
	if p == nil {
		return nil, runnerproto.Metadata{}, errors.New("runner child launch failed")
	}
	p.mu.Lock()
	if p.launched || p.launching || p.closed {
		p.mu.Unlock()
		return nil, runnerproto.Metadata{}, errors.New("runner child launch failed")
	}
	p.launching = true
	p.mu.Unlock()

	committed := false
	defer func() {
		if committed {
			_ = p.closeConn()
			return
		}
		p.abortIncomplete()
	}()

	if err := ctx.Err(); err != nil {
		return nil, runnerproto.Metadata{}, errors.New("runner child launch failed")
	}
	stop := context.AfterFunc(ctx, func() { _ = p.closeConn() })
	defer stop()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(bootstrapExchangeTimeout)
	}
	_ = p.conn.SetDeadline(deadline)

	var m runnerproto.Metadata
	err := json.NewEncoder(p.conn).Encode(child)
	if err == nil {
		err = p.dec.Decode(&m)
	}
	if err != nil {
		return nil, m, errors.New("runner child launch failed")
	}
	if f := m.LaunchFailure; f != nil {
		return nil, m, fmt.Errorf("runner child launch failed: %s", cmp.Or(f.Message, string(f.Code)))
	}
	p.mu.Lock()
	p.meta = m
	aborted := p.closed
	p.mu.Unlock()
	if aborted || ctx.Err() != nil {
		return nil, m, errors.New("runner child launch failed")
	}
	// Commit startup before dialing the persistent control socket. If the caller
	// disappears before this acknowledgement, Run tears down its new child.
	err = json.NewEncoder(p.conn).Encode(true)
	if !stop() && err == nil {
		err = ctx.Err()
		if err == nil {
			err = context.Canceled
		}
	}
	if err != nil {
		return nil, m, errors.New("runner launch acknowledgement failed")
	}
	_ = p.closeConn()

	dial := p.dialFn
	if dial == nil {
		dial = Dial
	}
	c, err := dial(ctx, m, 0)
	if err != nil {
		return nil, m, err
	}
	p.mu.Lock()
	if p.closed || ctx.Err() != nil {
		p.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, m, ctxErr
		}
		return nil, m, errors.New("runner child launch failed")
	}
	p.launched = true
	p.mu.Unlock()
	committed = true
	return c, m, nil
}

func runBootstrap(ctx context.Context, socket, dir, conv, version string) error {
	c, err := net.DialTimeout("unix", socket, 10*time.Second)
	if err != nil {
		return errors.New("runner rendezvous unavailable")
	}
	defer c.Close()
	stopConn := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stopConn()
	_ = c.SetDeadline(time.Now().Add(bootstrapExchangeTimeout))
	dec := json.NewDecoder(io.LimitReader(c, maxFrame))
	var resources runnerproto.Resources
	if err = dec.Decode(&resources); err != nil {
		return errors.New("invalid runner resources")
	}
	endpoints := runnerproto.Endpoints{}
	var cache *cachewarm.Proxy
	if resources.CacheUpstream != "" {
		cache, err = cachewarm.NewWithProxy(conv, resources.CacheUpstream, resourceProxy(resources.ProxyEnv), log.Printf)
		if err != nil {
			return errors.New("runner cache setup failed")
		}
		defer cache.Close()
		endpoints.CacheBase = cache.BaseURL()
	}
	if resources.GateSocket != "" {
		gate, base, err := newGateForwarder(resources.GateSocket)
		if err != nil {
			return err
		}
		defer gate.Close()
		endpoints.GateBase = base
	}
	if err = json.NewEncoder(c).Encode(endpoints); err != nil {
		return err
	}
	// Clear Prepare's deadline while waiting for Launch; EOF on parent exit/Close or ctx
	// cancellation still unblocks Decode immediately.
	_ = c.SetDeadline(time.Time{})
	var child runnerproto.Child
	if err = dec.Decode(&child); err != nil {
		return errors.New("invalid runner child")
	}
	_ = c.SetDeadline(time.Now().Add(bootstrapExchangeTimeout))
	o := NewOptions(dir, conv, version, child.Argv)
	o.environment, o.cwd, o.runtime = child.Env, child.Cwd, child.Runtime
	if child.LocalTransfer {
		o.detachLimit = time.Minute
	}
	if cache != nil { // a nil *cachewarm.Proxy must stay a nil capability
		o.cache = cache
		o.cachePolicy = resources.CachePolicy
	}
	o.commandLine = child.CommandLine
	ready := false
	o.ready = func(m runnerproto.Metadata) error {
		ready = true
		if err := json.NewEncoder(c).Encode(m); err != nil {
			return err
		}
		var acknowledged bool
		if err := dec.Decode(&acknowledged); err != nil {
			return err
		}
		if !acknowledged {
			return errors.New("runner launch not acknowledged")
		}
		return nil
	}
	err = Run(ctx, o)
	if err != nil && !ready {
		// The node is waiting for the child's metadata: say why there is none, as a direct start's error does, rather
		// than only closing the connection on it.
		failure := runnerproto.LaunchFailure{Code: runnerproto.LaunchFailureRunnerSetup, Message: err.Error()}
		if _, ok := errors.AsType[*childStartError](err); ok {
			failure.Code = runnerproto.LaunchFailureChildStart
		}
		_ = json.NewEncoder(c).Encode(runnerproto.Metadata{LaunchFailure: &failure})
	}
	return err
}

func resourceProxy(env map[string]string) func(*http.Request) (*url.URL, error) {
	value := func(lower, upper string) string {
		if v := strings.TrimSpace(env[lower]); v != "" {
			return v
		}
		return strings.TrimSpace(env[upper])
	}
	all := value("all_proxy", "ALL_PROXY")
	h, s := value("http_proxy", "HTTP_PROXY"), value("https_proxy", "HTTPS_PROXY")
	noProxy := value("no_proxy", "NO_PROXY")
	base := (&httpproxy.Config{HTTPProxy: h, HTTPSProxy: s, NoProxy: noProxy}).ProxyFunc()
	var allBase func(*url.URL) (*url.URL, error)
	if all != "" {
		allBase = (&httpproxy.Config{HTTPProxy: all, HTTPSProxy: all, NoProxy: noProxy}).ProxyFunc()
	}
	return func(r *http.Request) (*url.URL, error) {
		if r == nil || r.URL == nil {
			return nil, nil
		}
		p, err := base(r.URL)
		if err != nil || p != nil {
			return p, err
		}
		if allBase != nil {
			return allBase(r.URL)
		}
		return nil, nil
	}
}

// A conversation's cache proxy is the host's optional cache capability.
var _ cacheCapability = (*cachewarm.Proxy)(nil)

func applyCache(p cacheCapability, data []byte) error {
	var control runnerproto.CacheControl
	if json.Unmarshal(data, &control) != nil {
		return errors.New("invalid cache control")
	}
	switch control.Action {
	case "input":
		p.Input()
	case "confirm":
		p.Confirm(control.Message)
	case "forget":
		p.Forget()
	case "tick":
		p.Tick(context.Background(), control.Now, control.Policy, control.Idle)
	case "close-listener":
		p.CloseListener()
	default:
		return errors.New("invalid cache action")
	}
	return nil
}

// Wait joins the launcher and removes only this launch's stale rendezvous after
// its exact runner identity is gone. A crashed runner must not block resume.
func (p *Prepared) Wait() {
	if p == nil {
		return
	}
	p.mu.Lock()
	m := p.meta
	p.mu.Unlock()
	// This is a newly launched process owned by this adapter, never an adopted
	// runner. A lost control stream must not leave a second writer after resume.
	if m.ChildPID > 1 && m.ChildStartTime != "" && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		_ = osproc.StopSession(m.ChildPID, true)
	}
	timer := time.NewTimer(10 * time.Second)
	select {
	case <-p.done:
		timer.Stop()
	case <-timer.C:
		return
	}
	socket, conv, pid, startTime := p.rendezvousIdentity(m)
	cleanupStaleRendezvous(socket, conv, pid, startTime)
}

type socketOwner struct {
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
}

func writeSocketOwner(path string, pid int, startTime string) error {
	raw, err := json.Marshal(socketOwner{PID: pid, StartTime: startTime})
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0600)
}

func readSocketOwner(path string) (socketOwner, error) {
	var owner socketOwner
	raw, err := os.ReadFile(path)
	if err != nil {
		return owner, err
	}
	if err := json.Unmarshal(raw, &owner); err != nil {
		return socketOwner{}, err
	}
	if owner.PID < 2 || owner.StartTime == "" {
		return socketOwner{}, errors.New("invalid runner socket owner")
	}
	return owner, nil
}

func cleanupStaleRendezvous(socket, conv string, pid int, startTime string) {
	if socket == "" || conv == "" || pid < 2 || startTime == "" {
		return
	}
	if (osproc.ProcIdentity{Start: startTime}).StillIs(pid) {
		return
	}
	// Names share the socket's directory (conventional run/runners root or the deterministic short mirror).
	root := filepath.Dir(socket)
	meta := filepath.Join(root, conv+".json")
	ownerPath := socket + ".owner"
	current, err := ReadMetadata(meta)
	if err == nil {
		if current.PID != pid || current.StartTime != startTime {
			return
		}
		if current.ChildPID > 1 && current.ChildStartTime != "" && (osproc.ProcIdentity{Start: current.ChildStartTime}).StillIs(current.ChildPID) {
			_ = osproc.StopSession(current.ChildPID, true)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		// Pre-metadata failure: only clean up if the socket owner stamp verifies this exact runner bound socket.
		owner, oerr := readSocketOwner(ownerPath)
		if oerr != nil || owner.PID != pid || owner.StartTime != startTime {
			return
		}
		// Recheck meta so a replacement runner that published metadata concurrently is never touched.
		if _, statErr := os.Lstat(meta); !errors.Is(statErr, os.ErrNotExist) {
			return
		}
	} else {
		return
	}
	// Keep the socket reserved until all sidecar files are removed so a
	// replacement runner cannot bind the name and lose its own files to this cleanup.
	_ = os.Remove(meta)
	_ = os.Remove(ownerPath)
	_ = os.RemoveAll(filepath.Join(root, conv+".events"))
	_ = os.Remove(filepath.Join(root, conv+".ended"))
	_ = os.Remove(filepath.Join(root, conv+".gate"))
	_ = os.Remove(socket + ".boot")
	_ = os.Remove(socket)
}
