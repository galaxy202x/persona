package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

const patience = 20 * time.Second

// testNode is a node in a home of its own, with the manager's side of its connection.
type testNode struct {
	t         *testing.T
	ctx       context.Context
	hub       *rpc.Peer
	codexHome string
	socket    string              // where a runtime connects
	drivers   *agentexec.Registry // a resident node's capability registry; nil on a standalone node

	mu      sync.Mutex
	asked   func(method string) // called when the node asks the manager something, before the answer; nil does nothing
	changed chan struct{}       // closed at each list the node pushes, then replaced
	rows    map[string]proto.Session
}

// eachMode runs test on a standalone node, which has no capability registry, and on a resident one, which registers a
// plugin's driver there.
func eachMode(t *testing.T, test func(*testing.T, *testNode)) {
	run := func(t *testing.T, drivers *agentexec.Registry) {
		n := startNode(t, drivers)
		n.configure()
		test(t, n)
	}
	t.Run("standalone", func(t *testing.T) { run(t, nil) })
	t.Run("resident", func(t *testing.T) {
		drivers := &agentexec.Registry{}
		if err := agentexec.RegisterBuiltins(drivers); err != nil {
			t.Fatal(err)
		}
		run(t, drivers)
	})
}

// startNode starts a node, a resident one when it is given a capability registry. It waits for configure.
func startNode(t *testing.T, drivers *agentexec.Registry) *testNode {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake plugin dials a Unix socket")
	}
	home := testhome.ShortTempDir(t)
	testhome.ClearPersonaHome(t)
	data := filepath.Join(home, ".persona")
	n := &testNode{t: t, codexHome: filepath.Join(home, ".codex"), socket: filepath.Join(data, "runtime.sock"),
		drivers: drivers, changed: make(chan struct{})}
	for _, dir := range []string{data, n.codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"HOME": home, "PATH": t.TempDir(), "CODEX_HOME": n.codexHome, "CLAUDE_CONFIG_DIR": "",
		"HERDR_SOCKET_PATH": filepath.Join(home, "herdr.sock"), "TMUX": "", "TMUX_PANE": "",
		"PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES": "1",
	} {
		t.Setenv(name, value)
	}

	ctx, cancel := context.WithCancel(context.Background())
	n.ctx = ctx
	nodeEnd, hubEnd := net.Pipe()
	n.hub = rpc.New("hub", hubEnd)
	n.hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		n.mu.Lock()
		asked := n.asked
		n.mu.Unlock()
		if asked != nil {
			asked(method)
		}
		return map[string]any{}, nil
	}
	n.hub.OnEvent = n.event
	var done sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		done.Wait()
	})
	n.serve(&done, data, nodeEnd)
	done.Go(func() { _ = n.hub.Serve(ctx, hubEnd) })
	return n
}

func (n *testNode) serve(done *sync.WaitGroup, data string, conn net.Conn) {
	n.t.Helper()
	config := node.LocalConfig{DataDir: data, AttachPath: filepath.Join(data, "attach.sock"),
		HookPath: filepath.Join(data, "hook.sock"), RuntimePath: n.socket}
	if n.drivers == nil {
		standalone, err := node.New("test")
		if err != nil {
			n.t.Fatal(err)
		}
		done.Go(func() { _ = node.ServeStandalone(n.ctx, standalone, config, conn, conn) })
		return
	}
	transport, err := node.OpenResidentTransport(n.ctx, config)
	if err != nil {
		n.t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", config.DataDir, config.RuntimePath)
	runtimes.SetDriverRegistry(n.drivers)
	conns := make(chan net.Conn, 1)
	conns <- conn
	done.Go(func() {
		defer transport.Close()
		_ = node.AttachWithTransport(n.ctx, func() (*node.Node, error) {
			resident, err := node.New("test")
			if err == nil {
				resident.SetDriverRegistry(n.drivers)
			}
			return resident, err
		}, conns, runtimes, transport)
	})
}

// configure is the manager's handoff, with the app-servers that run the node's Codex threads, and its first list.
func (n *testNode) configure(servers ...proto.CodexServer) {
	n.t.Helper()
	n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{
		"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false, "servers": servers}})
	n.must("sessions.list", map[string]any{})
}

func (n *testNode) event(name string, params json.RawMessage) {
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if name != "sessions.changed" || json.Unmarshal(params, &list) != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rows = map[string]proto.Session{}
	for _, s := range list.Sessions {
		n.rows[s.SessionID] = s
	}
	close(n.changed)
	n.changed = make(chan struct{})
}

// until waits for done, looked at again at each list the node pushes and every few milliseconds.
func (n *testNode) until(what string, done func() bool) {
	n.t.Helper()
	tick, late := time.NewTicker(20*time.Millisecond), time.NewTimer(patience)
	defer tick.Stop()
	defer late.Stop()
	for !done() {
		n.mu.Lock()
		changed, rows := n.changed, n.rows
		n.mu.Unlock()
		select {
		case <-changed:
		case <-tick.C:
		case <-late.C:
			n.t.Fatalf("timed out waiting for %s; rows: %+v", what, rows)
		}
	}
}

// untilRow waits until the manager sees session id as want describes; a session not listed is the zero row.
func (n *testNode) untilRow(what, id string, want func(proto.Session) bool) {
	n.t.Helper()
	n.until(what, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return want(n.rows[id])
	})
}

// reply is what the manager reads back from one request: the result as it was encoded, or the error's fields.
type reply struct{ result, code, message, data string }

func (n *testNode) call(method string, params any) reply {
	ctx, cancel := context.WithTimeout(n.ctx, patience)
	defer cancel()
	var result json.RawMessage
	err := n.hub.Call(ctx, method, params, &result)
	if err == nil {
		return reply{result: string(result)}
	}
	if refused, ok := errors.AsType[*rpc.Error](err); ok {
		return reply{code: refused.Code, message: refused.Message, data: string(refused.Data)}
	}
	return reply{message: err.Error()}
}

func (n *testNode) must(method string, params any) {
	n.t.Helper()
	if got := n.call(method, params); got.result == "" {
		n.t.Fatalf("%s: %+v", method, got)
	}
}

// ask sends a request about session id, with more's parameters beside it.
func (n *testNode) ask(method, id string, more map[string]any) reply {
	params := map[string]any{"session_id": id}
	maps.Copy(params, more)
	return n.call(method, params)
}

// leased is the parameter of a request the manager sends along one route of a session.
func leased(kind proto.SessionRouteKind, id string) map[string]any {
	return map[string]any{"route": proto.SessionRouteRef{Kind: kind, ID: proto.SessionRouteID(id)}}
}

// notSent is a refusal that tells the manager nothing reached the session.
func notSent(code, message string) reply {
	return reply{code: code, message: message, data: `{"delivered":"none"}`}
}

func unavailable(kind proto.SessionRouteKind, id string) reply {
	return notSent("route_unavailable", "leased route "+string(kind)+":"+id+" is unavailable")
}
