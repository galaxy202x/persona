package netdiag

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// ManagerAway is what a computer answers when it has no manager connection to work through.
const ManagerAway = "the manager is not connected to this computer"

// An initiator stream id is unique in this process, not only on one connection, so both parts outlive every Tunnels.
var (
	netProcToken = sync.OnceValue(func() string {
		var b [6]byte
		_, _ = rand.Read(b[:])
		return hex.EncodeToString(b[:])
	})
	netStreamSeq atomic.Uint64
)

// netInitiatorStreamID allocates a process-unique initiator stream id (NetInitiatorPrefix + 6 random
// bytes as hex + "-" + sequence number) so streams.Mux never sees an id reused across calls.
func netInitiatorStreamID() nodeproto.NetStreamID {
	return nodeproto.NetStreamID(fmt.Sprintf("%s%s-%d", nodeproto.NetInitiatorPrefix, netProcToken(), netStreamSeq.Add(1)))
}

// Tunnels is one manager connection's side of the tunnels between computers (#18406, docs/protocol/protocol.md "Tunnels
// between computers (net.*)"): it answers net.accept (a loopback-only TCP dial for an exposed port) and net.exposed
// from the manager, and net.dial, net.list, net.audit and net.expose from `persona-node net` over node.sock. It owns the
// live accepted streams and the last exposed port list reported on that connection; nothing else writes them. The
// connection builds it once its streams are up and closes it when it ends.
type Tunnels struct {
	dir       string // the data directory holding net-expose.json; "" exposes nothing
	logf      func(format string, args ...any)
	streams   *streams.Mux // nil with no manager connection
	peer      *rpc.Peer    // nil with no manager connection
	supported func() bool  // whether the connected manager announced nodeproto.NetTunnel
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)

	mu          sync.Mutex
	accepted    map[string]int // live net.accept stream id -> target loopback port
	lastExposed []int
	hasExposed  bool
	exposeGen   uint64
}

// NewTunnels is the tunnels of the connection mux and peer belong to. dial only ever gets this computer's loopback
// addresses.
func NewTunnels(dir string, logf func(format string, args ...any), mux *streams.Mux, peer *rpc.Peer, supported func() bool,
	dial func(ctx context.Context, network, addr string) (net.Conn, error)) *Tunnels {
	return &Tunnels{dir: dir, logf: logf, streams: mux, peer: peer, supported: supported, dial: dial}
}

// Close forgets the connection's accepted streams and reported list. An accept still dialing sees the list as changed
// and checks it again. The streams themselves end with the connection's Mux.
func (t *Tunnels) Close() {
	t.mu.Lock()
	t.accepted = nil
	t.lastExposed = nil
	t.hasExposed = false
	t.exposeGen++
	t.mu.Unlock()
}

// dialLoopback dials port on this computer's loopback only (127.0.0.1, then ::1), each bounded by
// NetLoopbackDialSeconds. It accepts only a port so no host or address from a request can reach the dialer.
func (t *Tunnels) dialLoopback(ctx context.Context, port int) (streams.HalfCloseConn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("port %d is not a TCP port (1-65535)", port)
	}
	p := strconv.Itoa(port)
	addrs := [2]string{
		net.JoinHostPort("127.0.0.1", p),
		net.JoinHostPort("::1", p),
	}
	perAddr := time.Duration(nodeproto.NetLoopbackDialSeconds) * time.Second
	var lastErr error
	for _, addr := range addrs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dctx, cancel := context.WithTimeout(ctx, perAddr)
		c, err := t.dial(dctx, "tcp", addr)
		cancel()
		if err == nil {
			hc, ok := c.(streams.HalfCloseConn)
			if !ok {
				_ = c.Close()
				return nil, errors.New("loopback connection does not support half-close")
			}
			return hc, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (t *Tunnels) gen() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exposeGen
}

// track records id -> port and reports whether net.expose updated the list since gen was read.
func (t *Tunnels) track(id string, port int, gen uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.accepted == nil {
		t.accepted = map[string]int{}
	}
	t.accepted[id] = port
	return t.exposeGen != gen
}

func (t *Tunnels) untrack(id string) {
	t.mu.Lock()
	delete(t.accepted, id)
	t.mu.Unlock()
}

func (t *Tunnels) acceptedCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.accepted)
}

func (t *Tunnels) noteReported(ports []int) {
	t.mu.Lock()
	t.lastExposed = slices.Clone(ports)
	t.hasExposed = true
	t.mu.Unlock()
}

// syncExposed advances the expose generation, returns the live accepted stream ids whose ports are
// no longer in ports, and reports whether ports differs from the last list reported to the manager.
func (t *Tunnels) syncExposed(ports []int) (toAbort []string, changed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.exposeGen++
	for id, port := range t.accepted {
		if !slices.Contains(ports, port) {
			toAbort = append(toAbort, id)
		}
	}
	changed = !t.hasExposed || !slices.Equal(t.lastExposed, ports)
	return toAbort, changed
}

// netTrackedConn runs onClose once when streams.Mux closes the underlying half-close connection.
type netTrackedConn struct {
	streams.HalfCloseConn
	onClose func()
	once    sync.Once
}

func (c *netTrackedConn) Close() error {
	err := c.HalfCloseConn.Close()
	c.once.Do(c.onClose)
	return err
}

func netRPCError(code nodeproto.NetCode, message string) *rpc.Error {
	return &rpc.Error{Code: string(code), Message: message}
}

func (t *Tunnels) loadExposed() ([]int, error) {
	if t.dir == "" {
		return []int{}, nil
	}
	ports, err := LoadNetExpose(NetExposePath(t.dir))
	if err != nil {
		return nil, err
	}
	if ports == nil {
		return []int{}, nil
	}
	return ports, nil
}

func (t *Tunnels) managerConnected() bool {
	if t.peer == nil {
		return false
	}
	select {
	case <-t.peer.Done():
		return false
	default:
		return true
	}
}

// Accept handles manager -> node net.accept requests: validates parameters, re-checks
// net-expose.json, dials loopback only, opens the half-close stream, and logs one line per attempt.
func (t *Tunnels) Accept(ctx context.Context, raw json.RawMessage) (nodeproto.NetAcceptReply, error) {
	var p nodeproto.NetAccept
	refuse := func(code nodeproto.NetCode, msg string) (nodeproto.NetAcceptReply, error) {
		t.logf("net.accept: refused from=%q port=%d tunnel=%q stream=%q code=%s", p.From, p.Port, p.Tunnel, p.ID, code)
		return nodeproto.NetAcceptReply{}, netRPCError(code, msg)
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return refuse(nodeproto.NetCodeBadRequest, "invalid net.accept request")
	}
	id := string(p.ID)
	if !strings.HasPrefix(id, nodeproto.NetTargetPrefix) || len(id) <= len(nodeproto.NetTargetPrefix) {
		return refuse(nodeproto.NetCodeBadRequest, "invalid tunnel stream id")
	}
	if p.Port < 1 || p.Port > 65535 {
		return refuse(nodeproto.NetCodeBadRequest, "port must be between 1 and 65535")
	}
	if p.StreamVersion != nodeproto.NetStreamVersion {
		return refuse(nodeproto.NetCodeBadRequest, "unsupported tunnel stream version")
	}
	gen := t.gen()
	ports, err := t.loadExposed()
	if err != nil || !slices.Contains(ports, p.Port) {
		return refuse(nodeproto.NetCodeNotExposed, fmt.Sprintf("port %d is not exposed on this computer", p.Port))
	}
	if t.streams == nil {
		return refuse(nodeproto.NetCodeFailed, "tunnel streams are not available")
	}
	tcp, err := t.dialLoopback(ctx, p.Port)
	if err != nil {
		if ctx.Err() != nil {
			return refuse(nodeproto.NetCodeFailed, ctx.Err().Error())
		}
		return refuse(nodeproto.NetCodePortClosed, fmt.Sprintf("nothing listens on 127.0.0.1:%d or [::1]:%d", p.Port, p.Port))
	}
	if err := t.streams.Open(id); err != nil {
		_ = tcp.Close()
		return refuse(nodeproto.NetCodeFailed, err.Error())
	}
	if t.track(id, p.Port, gen) {
		// net.expose ran while we dialed: re-check so a removed port cannot survive the race.
		recheck, rerr := t.loadExposed()
		if rerr != nil || !slices.Contains(recheck, p.Port) {
			t.untrack(id)
			t.streams.Abort(id, errors.New(string(nodeproto.NetCodeNotExposed)))
			_ = tcp.Close()
			return refuse(nodeproto.NetCodeNotExposed, fmt.Sprintf("port %d is not exposed on this computer", p.Port))
		}
	}
	tracked := &netTrackedConn{
		HalfCloseConn: tcp,
		onClose:       func() { t.untrack(id) },
	}
	t.streams.StartHalfClose(id, tracked, true)
	t.logf("net.accept: accepted from=%q port=%d tunnel=%q stream=%q", p.From, p.Port, p.Tunnel, p.ID)
	return nodeproto.NetAcceptReply{StreamVersion: nodeproto.NetStreamVersion}, nil
}

// Exposed handles manager -> node net.exposed requests, returning the current list ([] not null).
func (t *Tunnels) Exposed(_ context.Context, _ json.RawMessage) (nodeproto.NetExposed, error) {
	ports, err := t.loadExposed()
	if err != nil {
		t.logf("net.exposed: expose list unreadable: %v", err)
		ports = []int{}
	}
	t.noteReported(ports)
	return nodeproto.NetExposed{Ports: ports}, nil
}

func netSockFailure(code nodeproto.NetCode, message string) nodeproto.NetSockReply {
	return nodeproto.NetSockReply{
		OK:    false,
		Error: &nodeproto.NetFailure{Code: code, Message: message},
	}
}

func netSockRPCErr(err error) nodeproto.NetSockReply {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		code := nodeproto.NetCode(rpcErr.Code)
		if code == "" {
			code = nodeproto.NetCodeFailed
		}
		return netSockFailure(code, rpcErr.Message)
	}
	if errors.Is(err, rpc.ErrClosed) {
		return netSockFailure(nodeproto.NetCodeOffline, ManagerAway)
	}
	return netSockFailure(nodeproto.NetCodeFailed, err.Error())
}

func writeNetSockReply(c net.Conn, reply nodeproto.NetSockReply) error {
	b, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, err = c.Write(append(b, '\n'))
	return err
}

func validNetMachineID(id nodeproto.NetMachineID) bool {
	s := string(id)
	if s == "" || len(s) > 256 || strings.TrimSpace(s) != s {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// RefuseNetSock answers a net.* request on node.sock whose caller may not use this computer's tunnels.
func RefuseNetSock(c net.Conn, message string) {
	_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeFailed, message))
}

// ServeSock handles a permitted net.* request on node.sock. The caller must not be reading from c or r: after net.dial's
// OK the bytes on them are the tunnel's.
func (t *Tunnels) ServeSock(ctx context.Context, c net.Conn, r *bufio.Reader, line []byte) {
	var req nodeproto.NetSockRequest
	if err := json.Unmarshal(line, &req); err != nil {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "invalid net socket request"))
		return
	}
	switch req.Kind {
	case nodeproto.SockNetDial:
		t.serveDial(ctx, c, r, req)
	case nodeproto.SockNetList:
		t.serveList(ctx, c)
	case nodeproto.SockNetAudit:
		t.serveAudit(ctx, c, req)
	case nodeproto.SockNetExpose:
		t.serveExpose(c)
	default:
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "unknown net socket request kind"))
	}
}

func (t *Tunnels) serveDial(ctx context.Context, c net.Conn, r *bufio.Reader, req nodeproto.NetSockRequest) {
	if r.Buffered() > 0 {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "tunnel bytes must not be sent before reading the net.dial reply"))
		return
	}
	if !t.managerConnected() || t.streams == nil {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOffline, ManagerAway))
		return
	}
	if !t.supported() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOutdated, "the connected manager does not support tunnels between computers"))
		return
	}
	if !validNetMachineID(req.Machine) {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "a target computer id is required"))
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "port must be between 1 and 65535"))
		return
	}
	if !req.Via.Valid() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeBadRequest, "via must be ssh-proxy, forward or socks"))
		return
	}
	hc, ok := c.(streams.HalfCloseConn)
	if !ok {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeFailed, "node socket connection does not support half-close"))
		return
	}
	id := netInitiatorStreamID()
	if err := t.streams.Open(string(id)); err != nil {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeFailed, err.Error()))
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(nodeproto.NetDialWaitSeconds)*time.Second)
	defer cancel()
	var reply nodeproto.NetDialReply
	err := t.peer.Call(callCtx, nodeproto.MethodNetDial, nodeproto.NetDial{
		ID:            id,
		Machine:       req.Machine,
		Port:          req.Port,
		Via:           req.Via,
		StreamVersion: nodeproto.NetStreamVersion,
	}, &reply)
	if err != nil {
		t.streams.Abort(string(id), err)
		_ = writeNetSockReply(c, netSockRPCErr(err))
		return
	}
	if reply.StreamVersion != nodeproto.NetStreamVersion {
		t.streams.Abort(string(id), errors.New("unsupported tunnel stream version"))
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeFailed, "the manager answered an unsupported tunnel stream version"))
		return
	}
	if err := writeNetSockReply(c, nodeproto.NetSockReply{OK: true}); err != nil {
		t.streams.Abort(string(id), err)
		return
	}
	done := make(chan struct{})
	tracked := &netTrackedConn{
		HalfCloseConn: hc,
		onClose:       func() { close(done) },
	}
	t.streams.StartHalfClose(string(id), tracked, false)
	select {
	case <-done:
	case <-ctx.Done():
		t.streams.Abort(string(id), ctx.Err())
		<-done
	}
}

func (t *Tunnels) serveList(ctx context.Context, c net.Conn) {
	if !t.managerConnected() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOffline, ManagerAway))
		return
	}
	if !t.supported() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOutdated, "the connected manager does not support tunnels between computers"))
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(nodeproto.NetDialWaitSeconds)*time.Second)
	defer cancel()
	var list nodeproto.NetList
	if err := t.peer.Call(callCtx, nodeproto.MethodNetList, nodeproto.NetListQuery{}, &list); err != nil {
		_ = writeNetSockReply(c, netSockRPCErr(err))
		return
	}
	if list.Computers == nil {
		list.Computers = []nodeproto.NetComputer{}
	}
	_ = writeNetSockReply(c, nodeproto.NetSockReply{OK: true, List: &list})
}

func (t *Tunnels) serveAudit(ctx context.Context, c net.Conn, req nodeproto.NetSockRequest) {
	if !t.managerConnected() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOffline, ManagerAway))
		return
	}
	if !t.supported() {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeOutdated, "the connected manager does not support tunnels between computers"))
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(nodeproto.NetDialWaitSeconds)*time.Second)
	defer cancel()
	var audit nodeproto.NetAudit
	if err := t.peer.Call(callCtx, nodeproto.MethodNetAudit, nodeproto.NetAuditQuery{Limit: req.Limit}, &audit); err != nil {
		_ = writeNetSockReply(c, netSockRPCErr(err))
		return
	}
	if audit.Rows == nil {
		audit.Rows = []nodeproto.NetAuditRow{}
	}
	_ = writeNetSockReply(c, nodeproto.NetSockReply{OK: true, Audit: &audit})
}

func (t *Tunnels) serveExpose(c net.Conn) {
	ports, loadErr := t.loadExposed()
	if loadErr != nil {
		t.logf("net.expose: expose list unreadable: %v", loadErr)
		ports = []int{}
	}
	toAbort, changed := t.syncExposed(ports)
	for _, id := range toAbort {
		if t.streams != nil {
			t.streams.Abort(id, errors.New(string(nodeproto.NetCodeNotExposed)))
		}
	}
	if changed && t.managerConnected() && t.supported() {
		if err := t.peer.Notify(nodeproto.MethodNetExposed, nodeproto.NetExposed{Ports: ports}); err != nil {
			t.logf("net.expose: notify failed: %v", err)
		} else {
			t.noteReported(ports)
		}
	}
	if loadErr != nil {
		_ = writeNetSockReply(c, netSockFailure(nodeproto.NetCodeFailed, loadErr.Error()))
		return
	}
	_ = writeNetSockReply(c, nodeproto.NetSockReply{
		OK:      true,
		Exposed: &nodeproto.NetExposed{Ports: ports},
	})
}

// StandbyNetAnswer replies to net.* requests when the resident node has no manager connection; dir is its data directory.
func StandbyNetAnswer(kind, dir string) nodeproto.NetSockReply {
	switch nodeproto.NetSockKind(kind) {
	case nodeproto.SockNetDial, nodeproto.SockNetList, nodeproto.SockNetAudit:
		return netSockFailure(nodeproto.NetCodeOffline, ManagerAway)
	case nodeproto.SockNetExpose:
		ports, err := LoadNetExpose(NetExposePath(dir))
		if err != nil {
			return netSockFailure(nodeproto.NetCodeFailed, err.Error())
		}
		if ports == nil {
			ports = []int{}
		}
		return nodeproto.NetSockReply{OK: true, Exposed: &nodeproto.NetExposed{Ports: ports}}
	default:
		return netSockFailure(nodeproto.NetCodeBadRequest, "unknown net socket request kind")
	}
}
