package devicestest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/tunnel"
)

// ProbeTarget connects the isolated probe to a manager's production calls.
type ProbeTarget struct {
	MachineID string
	Snapshot  func() proto.Machine
	Call      func(context.Context, devicewire.NodeCall) (json.RawMessage, error)
	Deploy    func(context.Context, string) error
	Hold      func(context.Context, string, string) error
	HeldCount func() int
}

// ProbeNode carries a synthetic update, with a single controlled transport.
type ProbeNode struct {
	Payload   []byte
	Committed chan struct{}
	Handle    func(context.Context, string, json.RawMessage) (any, error)
	Connected func(string)
	Dial      func(context.Context) (net.Conn, error)
	Key       *tunnel.NodeKey
	Dialer    *tunnel.Dialer
}

type probeConnection struct {
	*rpc.Peer
	transport net.Conn
}

// The fixture owns every endpoint, session and receipt. It accepts no target
// from the environment and never starts a launcher or installs a binary.
type updateProbe struct {
	node        ProbeNode
	session     string
	replacement atomic.Bool
	ready       chan struct{}
	first       chan probeConnection
	mu          sync.Mutex
	receipts    map[string][]time.Time
	refusals    atomic.Int32
}

func (p *updateProbe) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	peer := rpc.New("probe", conn)
	peer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	peer.EnableResume(time.Minute)
	version := "old-build"
	if p.replacement.Load() {
		select {
		case <-p.ready:
		case <-ctx.Done():
			return
		}
		version = "new-build"
	} else {
		select {
		case p.first <- probeConnection{peer, conn}:
		case <-ctx.Done():
			return
		}
	}
	zero := 0
	info := proto.NodeInfo{OS: "linux", Arch: "amd64", Version: version, NodeUpdate: true, Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion,
		Capabilities: append(slices.Clone(nodeproto.Required), nodeproto.NodeLanes, nodeproto.NodeResume, nodeproto.NodeUpdate, nodeproto.NodeHotUpdate, nodeproto.NodeInstance),
		Instance:     &proto.NodeInstance{ID: proto.NodeInstanceID(version), PID: 1, StartedAt: time.Now()}, RunnersBefore: &zero, RunnersReattached: &zero}
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "node.info":
			return info, nil
		case "session.send", "assistant.send":
			var msg struct {
				Session string `json:"session_id"`
				ID      string `json:"client_msg_id"`
				Text    string `json:"text"`
			}
			if err := json.Unmarshal(params, &msg); err != nil || msg.Session != p.session || msg.Text != msg.ID || !strings.HasPrefix(msg.ID, p.session+"-") {
				return nil, fmt.Errorf("unexpected probe payload")
			}
			// The last baseline send reaches the old node during handoff.
			if version == "old-build" && msg.ID == p.session+"-0005" {
				p.refusals.Add(1)
				return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: "restarting", Data: json.RawMessage(`{"delivered":"none"}`)}
			}
			p.mu.Lock()
			p.receipts[msg.ID] = append(p.receipts[msg.ID], time.Now())
			p.mu.Unlock()
		case "sessions.list":
			if version == "new-build" {
				return map[string]any{"sessions": []proto.Session{{SessionID: p.session, Status: proto.StatusIdle}}}, nil
			}
			return p.node.Handle(ctx, method, params)
		case "node.update.begin", "node.update.chunk", "node.update.commit", "node.update.confirm", "node.update.abort":
			return p.node.Handle(ctx, method, params)
		}
		return map[string]bool{"ok": true}, nil
	}
	stop := context.AfterFunc(ctx, func() {
		peer.Close(ctx.Err())
		conn.Close()
	})
	defer stop()
	_ = peer.Serve(ctx, conn)
}

func (p *updateProbe) run(t *testing.T, ctx context.Context, via string, m ProbeTarget, connected <-chan time.Time, replace func()) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(bin, p.node.Payload, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("initial connection failed")
	}
	old := <-p.first
	ctx, cancel := context.WithCancel(ctx)
	sent := map[string]time.Time{}
	var failures atomic.Int64
	var held atomic.Bool
	var sends sync.WaitGroup
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	send := func() {
		id := fmt.Sprintf("%s-%04d", p.session, len(sent)+1)
		method := "session.send"
		if len(sent)%2 == 1 {
			method = "assistant.send"
		}
		sent[id] = time.Now()
		sends.Go(func() {
			if id == p.session+"-0005" {
				err := m.Hold(ctx, id, p.session)
				re, _ := errors.AsType[*rpc.Error](err)
				var result devicewire.HeldAnswer
				if re == nil || re.Code != devicewire.CodeHeld || json.Unmarshal(re.Data, &result) != nil || result.Delivered != "later" || result.Undelivered == nil || result.Undelivered.ID != id || m.HeldCount() != 1 {
					failures.Add(1)
					t.Errorf("restart refusal did not retain %s: %v", id, err)
				} else {
					held.Store(true)
				}
				return
			}
			params, _ := json.Marshal(map[string]string{"session_id": p.session, "text": id, "client_msg_id": id})
			_, err := m.Call(ctx, devicewire.NodeCall{MachineID: m.MachineID, Method: method, Params: params})
			if err != nil {
				failures.Add(1)
				t.Errorf("%s: %v", id, err)
			}
		})
	}
	// The sender has its own clock. Even a blocked restart barrier or listener
	// replacement cannot pause probes or hide a missed tick.
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		send()
		previous := time.Now()
		var maxGap time.Duration
		defer func() { t.Logf("largest probe interval: %s", maxGap) }()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				maxGap = max(maxGap, time.Since(previous))
				previous = time.Now()
				send()
			}
		}
	}()
	stopSending := sync.OnceFunc(func() { close(stop); <-stopped })
	defer sends.Wait()
	defer cancel()
	defer stopSending()
	select {
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	done := make(chan error, 1)
	sends.Go(func() { done <- m.Deploy(ctx, bin) })
	var restarted, online, confirmed time.Time
	var launch, finish, followup <-chan time.Time
	committed := p.node.Committed
	for confirmed.IsZero() || online.IsZero() || followup != nil {
		select {
		case <-ctx.Done():
			t.Fatalf("update timed out: %v", ctx.Err())
		case <-followup:
			followup = nil
		case <-committed:
			committed = nil
			restarted = time.Now()
			if err := old.NotifyContext(ctx, nodeproto.EventRestarting, map[string]string{"id": "update-one"}); err != nil {
				t.Fatal(err)
			}
			if err := old.Call(ctx, "state.load", map[string]bool{"restart_barrier": true}, nil); err != nil {
				t.Fatal(err)
			}
			p.replacement.Store(true)
			old.Close(net.ErrClosed)
			// Closing an idle peer does not interrupt its transport reader.
			_ = old.transport.Close()
			replace()
			launch = time.After(2 * time.Second)
			finish = time.After(10 * time.Second)
		case <-launch:
			close(p.ready)
		case <-finish:
			snap := m.Snapshot()
			t.Fatalf("replacement did not reconnect within ten seconds (online=%v version=%q phase=%q error=%s)", snap.Online, snap.NodeVersion, snap.DeployPhase, snap.Error)
		case online = <-connected:
			if restarted.IsZero() || m.Snapshot().NodeVersion != "new-build" {
				t.Fatal("unexpected reconnect")
			}
			finish = nil
		case err := <-done:
			done = nil
			if err != nil {
				t.Fatal(err)
			}
			snap := m.Snapshot()
			if !snap.Online || snap.Transport != via || snap.Deploying || snap.NodeVersion != "new-build" || snap.DeployError != "" {
				t.Fatalf("unconfirmed replacement: %s", snap.DeployError)
			}
			confirmed = time.Now()
			followup = time.After(10 * time.Second)
		}
	}
	stopSending()
	sends.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	lost, dup, during := 0, 0, 0
	var waits []time.Duration
	for id, start := range sent {
		if start.After(restarted) && start.Before(online) {
			during++
		}
		times := p.receipts[id]
		if len(times) == 0 {
			lost++
			continue
		}
		dup += len(times) - 1
		waits = append(waits, times[0].Sub(start))
	}
	slices.Sort(waits)
	var longest, p95 time.Duration
	if len(waits) > 0 {
		longest = waits[len(waits)-1]
		p95 = waits[(95*len(waits)-1)/100]
	}
	reconnect := online.Sub(restarted)
	if !held.Load() || p.refusals.Load() != 1 || m.HeldCount() != 0 || len(sent) < 15 || failures.Load() != 0 || lost != 0 || dup != 0 || len(p.receipts) != len(sent) || during == 0 || reconnect >= 10*time.Second || longest >= 15*time.Second {
		t.Error("update delivery gate failed")
	}
	verdict := "PASS"
	if t.Failed() {
		verdict = "FAIL"
	}
	t.Logf("%s transport=%s held=%t refusals=%d sent=%d during=%d delivered=%d lost=%d dup=%d external_errors=%d reconnect_ms=%d max_wait_ms=%d p95_wait_ms=%d", verdict, via, held.Load(), p.refusals.Load(), len(sent), during, len(waits), lost, dup, failures.Load(), reconnect.Milliseconds(), longest.Milliseconds(), p95.Milliseconds())
}

// CheckHotUpdate runs the deployment RPCs and the production send
// path against two synthetic node instances, with five seconds of baseline
// traffic and ten seconds of follow-up traffic after deployment confirmation.
func CheckHotUpdate(t *testing.T, via string, open func(*ProbeNode) ProbeTarget) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	p := &updateProbe{
		session: fmt.Sprintf("probe-%d", time.Now().UnixNano()), receipts: make(map[string][]time.Time),
		ready: make(chan struct{}), first: make(chan probeConnection, 1),
	}
	p.node.Payload = []byte("synthetic update")
	p.node.Committed = make(chan struct{})
	connected := make(chan time.Time, 4)
	p.node.Connected = func(string) {
		select {
		case connected <- time.Now():
		case <-ctx.Done():
		}
	}
	if via == "link" {
		var peers sync.WaitGroup
		var accepting sync.Mutex
		defer func() {
			accepting.Lock()
			cancel()
			accepting.Unlock()
			peers.Wait()
		}()
		p.node.Dial = func(context.Context) (net.Conn, error) {
			accepting.Lock()
			defer accepting.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			a, b := net.Pipe()
			peers.Go(func() { p.serve(ctx, b) })
			return a, nil
		}
		p.run(t, ctx, via, open(&p.node), connected, func() {})
		return
	}
	k, dialer := localTailcat(t)
	p.node.Key, p.node.Dialer = k, dialer
	start := func() func() {
		server := k.Server(dialer.Logf)
		ln, err := server.Listen(ctx, "tcp", fmt.Sprintf(":%d", tunnel.NodePort))
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, err := ln.Accept()
			if err == nil {
				p.serve(ctx, conn)
			}
		}()
		stop := sync.OnceFunc(func() {
			ln.Close()
			drain, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = server.DrainTCP(drain)
			cancel()
			server.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("tailcat peer did not stop")
			}
		})
		t.Cleanup(stop)
		return stop
	}
	stop := start()

	p.run(t, ctx, via, open(&p.node), connected, func() { stop(); start() })
}

// CheckRestartEvidence covers legacy, explicit, contradictory and malformed restart replies.
func CheckRestartEvidence(t *testing.T, check func(error, bool)) {
	t.Helper()
	for _, tc := range []struct {
		data string
		safe bool
	}{
		{"", true}, {`{}`, true}, {`{"delivered":"none"}`, true},
		{`{"delivered":"yes"}`, false}, {`{"delivered":"unknown"}`, false},
		{`{"delivered":"later"}`, false}, {`{"queued":true}`, false},
		{`{"ok":true,"delivered":"none"}`, false}, {`{"delivered":1}`, false},
		{`{"delivered":null}`, false}, {`null`, false}, {`{`, false},
	} {
		re := &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(tc.data)}
		t.Logf("restart evidence %q", tc.data)
		check(fmt.Errorf("send: %w", re), tc.safe)
		check(errors.Join(rpc.ErrDropped, re), false)
	}
}
