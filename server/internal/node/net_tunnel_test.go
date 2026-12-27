package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// netTunnelRig wires a Node to a fake manager rpc.Peer + streams.Mux and serves node.sock on a short temp Unix socket.
type netTunnelRig struct {
	n           *Node
	dir         string
	sockPath    string
	managerPeer *rpc.Peer
	managerMux  *streams.Mux

	mu     sync.Mutex
	answer func(ctx context.Context, method string, params json.RawMessage) (any, error)
}

func newNetTunnelRig(t *testing.T, managerAnnouncesNetTunnel bool) *netTunnelRig {
	t.Helper()
	n, home := testNode(t)
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("", "ns")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s")

	n.dir = dir
	n.logger = log.New(io.Discard, "", 0)
	n.runtimes = newRuntimeRegistry()
	n.codices = newCodexRegistry()
	n.hosts = herdrHosts(&herdr.Client{Bin: filepath.Join(dir, "no-herdr")})

	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	n.peer = rpc.New("n", n2mW)
	n.peer.OnRequest = n.handle
	n.streams = streams.New(n.peer.Notify)
	n.tunnels = n.newTunnels()
	n.peer.OnEvent = func(event string, params json.RawMessage) {
		n.streams.Event(event, params)
	}

	rig := &netTunnelRig{
		n:           n,
		dir:         dir,
		sockPath:    sockPath,
		managerPeer: rpc.New("m", m2nW),
	}
	rig.managerMux = streams.New(rig.managerPeer.Notify)
	rig.managerPeer.OnEvent = func(event string, params json.RawMessage) { rig.managerMux.Event(event, params) }
	rig.managerPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		rig.mu.Lock()
		fn := rig.answer
		rig.mu.Unlock()
		if fn != nil {
			return fn(ctx, method, params)
		}
		return nil, fmt.Errorf("unexpected manager call %s", method)
	}

	go func() { _ = n.peer.Serve(ctx, m2nR) }()
	go func() { _ = rig.managerPeer.Serve(ctx, n2mR) }()

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(ctx, c)
		}
	}()

	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		n.streams.CloseAll()
		rig.managerMux.CloseAll()
		_ = n2mW.Close()
		_ = m2nW.Close()
	})

	var q nodeproto.NodeInfoQuery
	if managerAnnouncesNetTunnel {
		q.ManagerFeatures = []string{nodeproto.NetTunnel}
	}
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	if err := rig.managerPeer.Call(callCtx, "node.info", q, nil); err != nil {
		t.Fatalf("node.info handshake: %v", err)
	}
	return rig
}

func (r *netTunnelRig) setAnswer(fn func(ctx context.Context, method string, params json.RawMessage) (any, error)) {
	r.mu.Lock()
	r.answer = fn
	r.mu.Unlock()
}

func TestNetTunnelCapabilityAnnouncedAndNegotiated(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.NetTunnel) {
		t.Fatalf("nodeproto.Announced missing %q", nodeproto.NetTunnel)
	}

	rig := newNetTunnelRig(t, true)
	if !rig.n.managerNetTunnel.Load() {
		t.Fatal("managerNetTunnel = false after manager announced net_tunnel_v1")
	}
	var info struct {
		Capabilities []string `json:"capabilities"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rig.managerPeer.Call(ctx, "node.info", nodeproto.NodeInfoQuery{}, &info); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(info.Capabilities, nodeproto.NetTunnel) {
		t.Fatalf("node.info capabilities missing %q: %v", nodeproto.NetTunnel, info.Capabilities)
	}

	oldRig := newNetTunnelRig(t, false)
	if oldRig.n.managerNetTunnel.Load() {
		t.Fatal("managerNetTunnel = true when manager did not announce net_tunnel_v1")
	}
}

// The tunnels a real connection serves: Serve builds them on its own peer, streams and data directory, both entries
// (the manager's calls and node.sock) reach them, and they end with it.
func TestServeOwnsConnectionTunnels(t *testing.T) {
	home := shortHome(t)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CODEX_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", os.Getenv("PATH")) // New puts ~/.local/bin and the like in front
	n, err := New("test")
	mustErr(t, err)
	t.Cleanup(n.starts.close)
	n.logger.SetOutput(io.Discard)
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	target, err := net.Listen("tcp", "127.0.0.1:0")
	mustErr(t, err)
	defer target.Close()
	port := target.Addr().(*net.TCPAddr).Port
	mustErr(t, netdiag.SaveNetExpose(netdiag.NetExposePath(n.dir), []int{port}))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()
	manager := rpc.New("m", m2nW)
	mux := streams.New(manager.Notify)
	defer mux.CloseAll()
	exposed := make(chan nodeproto.NetExposed, 4)
	manager.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	manager.OnEvent = func(event string, params json.RawMessage) {
		var e nodeproto.NetExposed
		if event == nodeproto.MethodNetExposed && json.Unmarshal(params, &e) == nil {
			exposed <- e
		}
		mux.Event(event, params)
	}
	served := make(chan error, 1)
	go func() { served <- n.Serve(ctx, m2nR, n2mW, nil) }()
	go func() { _ = manager.Serve(ctx, n2mR) }()
	mustErr(t, manager.Call(ctx, "node.info", nodeproto.NodeInfoQuery{ManagerFeatures: []string{nodeproto.NetTunnel}}, nil))
	sock := func(line string) (rep nodeproto.NetSockReply) {
		t.Helper()
		client, server := net.Pipe()
		defer client.Close()
		go n.serveSock(t.Context(), server)
		_, err := io.WriteString(client, line+"\n")
		mustErr(t, err)
		mustErr(t, json.NewDecoder(client).Decode(&rep))
		return rep
	}

	const id = nodeproto.NetTargetPrefix + "tok-1"
	mustErr(t, mux.Open(id))
	mustErr(t, manager.Call(ctx, nodeproto.MethodNetAccept, nodeproto.NetAccept{ID: id, Port: port, StreamVersion: nodeproto.NetStreamVersion}, nil))
	local, err := target.Accept()
	mustErr(t, err)
	defer local.Close()
	near, far := net.Pipe()
	mux.Start(id, far)
	_, err = io.WriteString(near, "hello")
	mustErr(t, err)
	got := make([]byte, 5)
	if _, err := io.ReadFull(local, got); err != nil || string(got) != "hello" {
		t.Fatalf("through the tunnel: %q, %v", got, err)
	}

	// Taking the port off the list ends its tunnel and tells the manager.
	mustErr(t, netdiag.SaveNetExpose(netdiag.NetExposePath(n.dir), nil))
	if rep := sock(`{"kind":"net.expose"}`); !rep.OK || rep.Exposed == nil || len(rep.Exposed.Ports) != 0 {
		t.Fatalf("net.expose = %+v, want OK with no ports", rep)
	}
	select {
	case e := <-exposed:
		if len(e.Ports) != 0 {
			t.Fatalf("net.exposed = %v, want none", e.Ports)
		}
	case <-ctx.Done():
		t.Fatal("the manager was not told of the new list")
	}
	if _, err := near.Read(got); err == nil {
		t.Fatal("the tunnel outlived its port")
	}

	_ = m2nW.Close()
	<-served
	if rep := sock(`{"kind":"net.list"}`); rep.OK || rep.Error == nil || rep.Error.Code != nodeproto.NetCodeOffline || rep.Error.Message != standbyAway {
		t.Fatalf("net.list once the connection ended = %+v, want %q %q", rep, nodeproto.NetCodeOffline, standbyAway)
	}
}

// Standby answers net_offline for what needs the manager and reads this computer's own list for net.expose.
func TestStandbyAnswersNetRequests(t *testing.T) {
	sb := newStandby(nil, func(string, ...any) {})
	for _, kind := range []nodeproto.NetSockKind{nodeproto.SockNetDial, nodeproto.SockNetList, nodeproto.SockNetAudit} {
		got, ok := sb.answer(sockRequest{Kind: string(kind)}).(nodeproto.NetSockReply)
		if !ok || got.OK || got.Error == nil || got.Error.Code != nodeproto.NetCodeOffline || got.Error.Message != standbyAway {
			t.Fatalf("standby %s = %+v, want %q", kind, got, nodeproto.NetCodeOffline)
		}
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	mustErr(t, netdiag.SaveNetExpose(netdiag.NetExposePath(os.Getenv("PERSONA_HOME")), []int{22}))
	got, ok := sb.answer(sockRequest{Kind: string(nodeproto.SockNetExpose)}).(nodeproto.NetSockReply)
	if !ok || !got.OK || got.Exposed == nil || !slices.Equal(got.Exposed.Ports, []int{22}) {
		t.Fatalf("standby net.expose = %+v, want OK with [22]", got)
	}
}
