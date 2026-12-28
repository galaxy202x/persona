package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// slowWriter paces raw writes on a net.Conn so BulkLane saturation backs up the writer queue
// while ControlLane frames jump ahead of queued bulk frames.
type slowWriter struct {
	net.Conn
	delay atomic.Int64
}

func (s *slowWriter) Write(p []byte) (int, error) {
	if d := time.Duration(s.delay.Load()); d > 0 {
		t := time.NewTimer(d)
		<-t.C
	}
	return s.Conn.Write(p)
}

func TestStopLossControlLanePreemptsSaturatedBulkLane(t *testing.T) {
	mgrRaw, nodeConn := net.Pipe()
	t.Cleanup(func() {
		_ = mgrRaw.Close()
		_ = nodeConn.Close()
	})
	mgrConn := &slowWriter{Conn: mgrRaw}

	mgrPeer := rpc.New("manager", mgrConn)
	nodePeer := rpc.New("node", nodeConn)
	mgrPeer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	nodePeer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)

	var bulkSeen atomic.Int64
	bulkStarted := make(chan struct{}, 1)
	syncArrived := make(chan time.Time, 1)
	eventArrived := make(chan time.Time, 1)
	nodePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == nodeproto.MethodStopLossSync {
			var p proto.StopLossSyncParams
			_ = json.Unmarshal(params, &p)
			select {
			case syncArrived <- time.Now():
			default:
			}
			return proto.StopLossSyncResult{AppliedRevision: p.Snapshot.Revision, Interrupted: 1}, nil
		}
		return map[string]any{}, nil
	}
	nodePeer.OnEvent = func(event string, _ json.RawMessage) {
		switch event {
		case "file.chunk":
			if bulkSeen.Add(1) == 1 {
				select {
				case bulkStarted <- struct{}{}:
				default:
				}
			}
		case nodeproto.EventStopLossSync:
			select {
			case eventArrived <- time.Now():
			default:
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = mgrPeer.Serve(ctx, mgrConn) })
	wg.Go(func() { _ = nodePeer.Serve(ctx, nodeConn) })
	t.Cleanup(func() {
		cancel()
		_ = mgrRaw.Close()
		_ = nodeConn.Close()
		wg.Wait()
	})

	// Negotiate binary RPC lanes (matching devices/conn.go) before saturating BulkLane.
	upCtx, upCancel := context.WithTimeout(ctx, 2*time.Second)
	if err := mgrPeer.UpgradeLanes(upCtx); err != nil {
		upCancel()
		t.Fatalf("UpgradeLanes: %v", err)
	}
	upCancel()

	// Pace raw wire writes and saturate BulkLane concurrently (~1.2s total wire backlog).
	mgrConn.delay.Store(int64(8 * time.Millisecond))
	payload := strings.Repeat("x", 8192)
	bulkDone := make(chan struct{})
	go func() {
		defer close(bulkDone)
		var bwg sync.WaitGroup
		for range 8 {
			bwg.Go(func() {
				for range 20 {
					if ctx.Err() != nil {
						return
					}
					_ = mgrPeer.Notify("file.chunk", map[string]any{"data": payload})
				}
			})
		}
		bwg.Wait()
	}()
	select {
	case <-bulkStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("bulk saturation never started")
	}

	// ControlLane MethodStopLossSync must preempt the saturated BulkLane in < 200ms.
	start := time.Now()
	callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
	defer callCancel()
	res, err := buswire.Call(callCtx, mgrPeer, stopLossSyncMethod, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  42,
			MachineID: wireids.MachineID("m-sat"),
			Directives: []proto.StopLossDirective{
				{ID: "sl-preempt", Scope: proto.StopLossScopeMachine, Target: "m-sat", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 42},
			},
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("MethodStopLossSync failed: %v", err)
	}
	if res.AppliedRevision != 42 || res.Interrupted != 1 {
		t.Fatalf("unexpected sync result: %+v", res)
	}
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("ControlLane MethodStopLossSync took %v, want < 200ms preemption", elapsed)
	}
	if gotBulk := bulkSeen.Load(); gotBulk >= 100 {
		t.Fatalf("expected ControlLane to preempt BulkLane before drain, bulkSeen=%d", gotBulk)
	}

	// ControlLane EventStopLossSync must also preempt BulkLane in < 200ms.
	evStart := time.Now()
	if err := mgrPeer.Notify(nodeproto.EventStopLossSync, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{Revision: 43, MachineID: wireids.MachineID("m-sat")},
	}); err != nil {
		t.Fatalf("EventStopLossSync notify: %v", err)
	}
	select {
	case at := <-eventArrived:
		if d := at.Sub(evStart); d >= 200*time.Millisecond {
			t.Fatalf("ControlLane EventStopLossSync took %v, want < 200ms", d)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for EventStopLossSync")
	}
	mgrConn.delay.Store(0)
	<-bulkDone
}

func TestStopLossDevicesStateLoadBroadcastAndHeldEnforcement(t *testing.T) {
	st := newHeldMem()
	ctrl := stoploss.NewController(nil)
	d, _ := heldDevices(t, st, 25*time.Millisecond)
	d.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) { return ctrl.Snapshot(), nil }
	d.opts.StopLossCheck = func(_ context.Context, target stoploss.Target) stoploss.Decision { return ctrl.Evaluate(target) }

	// Connect an N node announcing stoploss_sync_v1 and an N-1 legacy node without it.
	var syncMu sync.Mutex
	var syncedSnapshots []proto.StopLossSnapshot
	var loadStopLoss *proto.StopLossSnapshot
	var sends []string

	makeNode := func(caps []string, recordLoad bool) *Machine {
		t.Helper()
		m := newMachine(d, MachineConfig{ID: "mac-n", Name: "Mac N", Kind: "ssh"})
		if !recordLoad {
			m = newMachine(d, MachineConfig{ID: "mac-old", Name: "Mac Old", Kind: "ssh"})
		}
		m.dialNode = func(ctx context.Context) (net.Conn, error) {
			mgrSide, nodeSide := net.Pipe()
			p := rpc.New("node", nodeSide)
			p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
			p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
				switch method {
				case "node.info":
					return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test", Protocol: nodeproto.Version, Capabilities: caps}, nil
				case "sessions.list":
					return map[string]any{"sessions": []proto.Session{{SessionID: "s1", MachineID: m.cfg.ID, Launcher: "claude", Status: proto.StatusIdle}}}, nil
				case nodeproto.MethodStopLossSync:
					var req proto.StopLossSyncParams
					_ = json.Unmarshal(params, &req)
					syncMu.Lock()
					syncedSnapshots = append(syncedSnapshots, req.Snapshot)
					syncMu.Unlock()
					return proto.StopLossSyncResult{AppliedRevision: req.Snapshot.Revision}, nil
				case "session.send":
					var in map[string]any
					_ = json.Unmarshal(params, &in)
					id, _ := in["client_msg_id"].(string)
					syncMu.Lock()
					sends = append(sends, id)
					syncMu.Unlock()
					return map[string]any{"ok": true}, nil
				default:
					return map[string]any{}, nil
				}
			}
			go func() {
				_ = p.Serve(ctx, nodeSide)
				_ = nodeSide.Close()
			}()
			if recordLoad {
				go func() {
					var res struct {
						StopLoss *proto.StopLossSnapshot `json:"stop_loss"`
					}
					if err := p.Call(ctx, "state.load", map[string]any{}, &res); err == nil {
						syncMu.Lock()
						loadStopLoss = res.StopLoss
						syncMu.Unlock()
					}
				}()
			}
			return mgrSide, nil
		}
		d.addEntry(m)
		runMachine(t, m)
		return m
	}

	// Activate drain on mac-n before connecting so state.load carries it.
	dDrain, snap1, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-drain-mac", Scope: proto.StopLossScopeMachine, Target: "mac-n", Action: proto.StopLossActionDrain, Reason: "drain box",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	makeNode([]string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync}, true)
	makeNode([]string{nodeproto.Sessions, nodeproto.NodeLanes}, false)

	eventually(t, 5*time.Second, "nodes connected and state.load carries stop_loss", func() bool {
		syncMu.Lock()
		defer syncMu.Unlock()
		return len(d.ConnectedNodeIDs()) == 2 && loadStopLoss != nil && loadStopLoss.Revision == snap1.Revision && string(loadStopLoss.MachineID) == "mac-n"
	})

	// BroadcastStopLoss syncs ONLY the stoploss_sync_v1 node and cleanly skips the N-1 node.
	_, synced := d.BroadcastStopLoss(context.Background(), snap1)
	if synced != 1 {
		t.Fatalf("BroadcastStopLoss synced=%d, want 1 (skip N-1 node)", synced)
	}

	// Hold a message while drain is active: must stay HeldWaiting (deferred, never replayed or failed).
	ncDrain := heldSend("mac-n", "s1", "msg-drain", "hello")
	ncDrain.Hold, ncDrain.Ordered, ncDrain.TimeoutMS, ncDrain.Request = nil, false, 0, ""
	callDrain, _ := json.Marshal(ncDrain)
	if _, _, err := st.HoldOperation(context.Background(), db.HeldOperation{
		Kind:      db.HeldKindMessage,
		MachineID: "mac-n",
		SessionID: "s1",
		OpID:      "msg-drain",
		State:     db.HeldWaiting,
		Call:      callDrain,
		SentAt:    time.Now().UTC(),
		HeldAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	d.held.mu.Lock()
	d.held.loaded = false
	d.held.mu.Unlock()
	d.heldLoad(context.Background())
	d.heldWake("mac-n")
	heldIdle(t, d)

	rows := st.all()
	if len(rows) != 1 || rows[0].State != db.HeldWaiting {
		t.Fatalf("under drain, held message must stay waiting: %+v", rows)
	}
	syncMu.Lock()
	sentUnderDrain := len(sends)
	syncMu.Unlock()
	if sentUnderDrain != 0 {
		t.Fatalf("under drain, held message must not replay; sends=%v", sends)
	}

	// Clear drain and wake held -> message replays and completes.
	if _, snapClear, _, err := ctrl.Clear(context.Background(), dDrain.ID, "owner"); err != nil {
		t.Fatal(err)
	} else {
		_, _ = d.BroadcastStopLoss(context.Background(), snapClear)
		d.WakeHeldForStopLoss()
	}
	eventually(t, 5*time.Second, "held message replays after drain cleared", func() bool {
		syncMu.Lock()
		defer syncMu.Unlock()
		return len(sends) == 1 && sends[0] == "msg-drain"
	})

	// Under cancel, waiting held messages are settled as HeldFailed/HeldRefused.
	callCancel, _ := json.Marshal(heldSend("mac-n", "s1", "msg-cancel", "do not run"))
	if _, _, err := st.HoldOperation(context.Background(), db.HeldOperation{
		Kind:      db.HeldKindMessage,
		MachineID: "mac-n",
		SessionID: "s1",
		OpID:      "msg-cancel",
		State:     db.HeldWaiting,
		Call:      callCancel,
		SentAt:    time.Now().UTC(),
		HeldAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	d.held.mu.Lock()
	d.held.loaded = false
	d.held.mu.Unlock()
	d.heldLoad(context.Background())

	if _, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-cancel-mac", Scope: proto.StopLossScopeMachine, Target: "mac-n", Action: proto.StopLossActionCancel, Reason: "emergency stop",
	}, 0); err != nil {
		t.Fatal(err)
	}
	if n := d.CancelHeldForStopLoss(context.Background()); n != 1 {
		t.Fatalf("CancelHeldForStopLoss = %d, want 1", n)
	}
	var cancelledRow db.HeldOperation
	for _, r := range st.all() {
		if r.OpID == "msg-cancel" {
			cancelledRow = r
		}
	}
	if cancelledRow.State != db.HeldFailed || cancelledRow.Failure != db.HeldRefused || cancelledRow.Error != "emergency stop" {
		t.Fatalf("cancelled held row mismatch: %+v", cancelledRow)
	}
}

func TestStopLossSideEffectGateFailClosedStateLoadAndResumeResync(t *testing.T) {
	// 1. SideEffectGate fences BroadcastStopLoss and fail-closed state.load propagates snapshot DB errors.
	st := newHeldMem()
	ctrl := stoploss.NewController(nil)
	d, _ := heldDevices(t, st, 25*time.Millisecond)
	gate := rpc.NewSideEffectGateWithMode(rpc.GateModeEnforce)
	d.opts.SideEffectGate = gate

	var failSnap atomic.Bool
	failSnap.Store(true)
	d.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) {
		if failSnap.Load() {
			return proto.StopLossSnapshot{}, errors.New("db temporarily down")
		}
		return ctrl.Snapshot(), nil
	}

	var syncCount atomic.Int32
	stateLoadErrCh := make(chan error, 4)
	m := newMachine(d, MachineConfig{ID: "mac-gate", Name: "Mac Gate", Kind: "ssh"})
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		mgrSide, nodeSide := net.Pipe()
		p := rpc.New("node", nodeSide)
		p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync}}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{}}, nil
			case nodeproto.MethodStopLossSync:
				syncCount.Add(1)
				var req proto.StopLossSyncParams
				_ = json.Unmarshal(params, &req)
				return proto.StopLossSyncResult{AppliedRevision: req.Snapshot.Revision}, nil
			default:
				return map[string]any{}, nil
			}
		}
		go func() {
			_ = p.Serve(ctx, nodeSide)
			_ = nodeSide.Close()
		}()
		go func() {
			var res map[string]any
			stateLoadErrCh <- p.Call(ctx, "state.load", map[string]any{}, &res)
		}()
		return mgrSide, nil
	}
	d.addEntry(m)
	runMachine(t, m)

	select {
	case err := <-stateLoadErrCh:
		if err == nil {
			t.Fatal("state.load MUST fail closed when StopLossSnapshot returns an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for state.load response")
	}
	failSnap.Store(false)
	eventually(t, 5*time.Second, "mac-gate online", func() bool { return len(d.ConnectedNodeIDs()) == 1 })

	_, snap, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-gate-1", Scope: proto.StopLossScopeMachine, Target: "mac-gate", Action: proto.StopLossActionDrain,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Fence the gate -> BroadcastStopLoss MUST NOT push frames.
	gate.Fence("stale_writer_lease")
	_, synced := d.BroadcastStopLoss(context.Background(), snap)
	if synced != 0 || syncCount.Load() != 0 {
		t.Fatalf("fenced BroadcastStopLoss pushed frames: synced=%d calls=%d", synced, syncCount.Load())
	}

	// 2. Resumable resident node (rpc.resume) receives stop-loss resync over ControlLane after <60s drop.
	dRes := newTestDevices(t)
	ctrlRes := stoploss.NewController(nil)
	dRes.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) { return ctrlRes.Snapshot(), nil }
	logs := &benchLog{}
	quiet := dRes.logf
	dRes.logf = func(format string, args ...any) {
		logs.add(fmt.Sprintf(format, args...))
		quiet(format, args...)
	}
	resNode := &residentNode{release: make(chan struct{}), slowSeen: make(chan struct{})}
	var resumedRevsMu sync.Mutex
	var resumedRevs []int64
	mRes := newMachine(dRes, MachineConfig{ID: "box-res", Name: "box-res", Kind: "ssh"})
	mRes.dialNode = func(ctx context.Context) (net.Conn, error) {
		conn, err := resNode.dial(ctx)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
	// Wrap dial so the resident peer advertises StopLossSync and records MethodStopLossSync / EventStopLossSync.
	mRes.dialNode = func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		mgrSide, nodeConn := newDeadConn(a), newDeadConn(b)
		mgrSide.other, nodeConn.other = nodeConn, mgrSide
		resNode.mu.Lock()
		resNode.transport++
		resNode.manager = mgrSide
		resNode.mu.Unlock()
		go func() {
			line, rest, _ := rpc.ReadFirstLine(nodeConn, 64<<10)
			resNode.mu.Lock()
			p := resNode.peer
			resNode.mu.Unlock()
			if req, ok := rpc.ParseResume(line); ok {
				if p != nil && p.AcceptResume(req, rest, nodeConn) == nil {
					resNode.mu.Lock()
					old := resNode.conn
					resNode.conn = nodeConn
					resNode.mu.Unlock()
					old.Close()
					return
				}
				_ = rpc.RefuseResume(nodeConn, req)
				nodeConn.Close()
				return
			}
			p = rpc.New("n-res", nodeConn)
			p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
			p.EnableResume(resumeWindow)
			caps := append(append([]string{}, nodeproto.Required...), nodeproto.NodeLanes, nodeproto.NodeResume, nodeproto.StopLossSync)
			p.OnLost = func(error) { resNode.cut() }
			p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
				switch method {
				case "node.info":
					return proto.NodeInfo{Hostname: "box-res", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test",
						Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion, Capabilities: caps}, nil
				case "sessions.list":
					return map[string]any{"sessions": []proto.Session{}}, nil
				case nodeproto.MethodStopLossSync:
					var req proto.StopLossSyncParams
					_ = json.Unmarshal(params, &req)
					resumedRevsMu.Lock()
					resumedRevs = append(resumedRevs, req.Snapshot.Revision)
					resumedRevsMu.Unlock()
					return proto.StopLossSyncResult{AppliedRevision: req.Snapshot.Revision}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			resNode.mu.Lock()
			resNode.peer, resNode.conn = p, nodeConn
			resNode.fresh++
			resNode.mu.Unlock()
			go func() { _ = p.Serve(context.Background(), io.MultiReader(bytes.NewReader(line), rest)) }()
		}()
		return mgrSide, nil
	}
	dRes.addEntry(mRes)
	runMachine(t, mRes)
	eventually(t, 10*time.Second, "box-res connected resumable", func() bool { return logs.count("lanes=on resume=on") > 0 })

	// Activate stop-loss directive, cut transport, let rpc.resume succeed -> resumed peer MUST receive the snapshot!
	_, snapRes, err := ctrlRes.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-resume-1", Scope: proto.StopLossScopeMachine, Target: "box-res", Action: proto.StopLossActionDrain, Reason: "missed during blip",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	resNode.cut()
	eventually(t, 10*time.Second, "rpc.resume resynced stop-loss snapshot", func() bool {
		resumedRevsMu.Lock()
		defer resumedRevsMu.Unlock()
		for _, rev := range resumedRevs {
			if rev == snapRes.Revision {
				return true
			}
		}
		return false
	})
}

type failingSettleHeldStore struct {
	*heldMem
	failSettle atomic.Bool
	attempts   atomic.Int32
}

func (f *failingSettleHeldStore) SettleHeldOperation(ctx context.Context, id int64, from, to, failure, errText string) (bool, error) {
	f.attempts.Add(1)
	if f.failSettle.Load() {
		return false, errors.New("simulated settle db error")
	}
	return f.heldMem.SettleHeldOperation(ctx, id, from, to, failure, errText)
}

func TestStopLossHeldStartsScopedDrainNoHOLStarvationAndStoreErrorNoSpin(t *testing.T) {
	mem := newHeldMem()
	store := &failingSettleHeldStore{heldMem: mem}
	host := newHeldStartTestHost()
	ctrl := stoploss.NewController(nil)
	d, m := newHeldStartTestDevices(t, mem, host, nil)
	d.opts.Store = store
	d.opts.StopLossCheck = func(_ context.Context, target stoploss.Target) stoploss.Decision {
		return ctrl.Evaluate(target)
	}

	const opClaude = "aaaa1111-1111-4111-8111-111111111111"
	const opCodex = "bbbb2222-2222-4222-8222-222222222222"
	reqClaude := makeHoldReq(opClaude, "claude work", true)
	reqCodex := makeHoldReq(opCodex, "codex work", true)
	reqCodex.Call.Meta.Launcher = "codex"
	reqCodex.Call.Params, _ = json.Marshal(map[string]any{"machine_id": "mac", "cwd": "/work/app", "launcher": "codex", "prompt": "codex work"})

	if _, err := d.holdStart(context.Background(), reqClaude); err != nil {
		t.Fatal(err)
	}
	if _, err := d.holdStart(context.Background(), reqCodex); err != nil {
		t.Fatal(err)
	}

	// Activate scoped drain on launcher "claude" ONLY: codex start #2 must NOT be head-of-line starved!
	if _, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-drain-claude", Scope: proto.StopLossScopeLauncher, Target: "claude", Action: proto.StopLossActionDrain, Reason: "drain claude only",
	}, 0); err != nil {
		t.Fatal(err)
	}

	var replayedOps sync.Map
	host.onReplay = func(_ context.Context, req devicewire.ReplayHeldStartRequest) (devicewire.ReplayHeldStartReply, error) {
		replayedOps.Store(req.Call.OpID, true)
		return devicewire.ReplayHeldStartReply{Outcome: devicewire.ReplayOutcomeStarted, SessionID: "sess-" + req.Call.OpID[:4]}, nil
	}
	disconnect := attachFakeNode(t, m, nodeproto.Announced, nil)
	defer disconnect()
	d.heldStartWake("mac")

	// Start #2 (codex) completes immediately even though Start #1 (claude) is drained at the head of the queue!
	host.waitEvent(t, func(e proto.HeldStart) bool { return e.OpID == opCodex && e.State == proto.HeldStartStarted })
	if _, claudeRan := replayedOps.Load(opClaude); claudeRan {
		t.Fatal("drained claude held start must not have replayed")
	}

	// Escalate to cancel on claude while SettleHeldOperation returns an error -> must exit cleanly (NO infinite tight spin loop!).
	store.failSettle.Store(true)
	if _, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-cancel-claude", Scope: proto.StopLossScopeLauncher, Target: "claude", Action: proto.StopLossActionCancel, Reason: "cancel claude",
	}, 0); err != nil {
		t.Fatal(err)
	}
	beforeAttempts := store.attempts.Load()
	d.heldStartWake("mac")
	eventually(t, 3*time.Second, "held start cancel attempted once and stopped", func() bool {
		d.heldStarts.mu.Lock()
		running := d.heldStarts.running["mac"]
		d.heldStarts.mu.Unlock()
		return !running && store.attempts.Load() > beforeAttempts
	})
	if delta := store.attempts.Load() - beforeAttempts; delta > 2 {
		t.Fatalf("heldStartRun tight-spun on SettleHeldOperation error: attempts=%d", delta)
	}
}

func TestStopLossFallbackSeqCapabilityNegotiation(t *testing.T) {
	d := newTestDevices(t)
	var snapMu sync.Mutex
	currentSnap := proto.StopLossSnapshot{Revision: 6, FallbackSeq: 1}
	d.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) {
		snapMu.Lock()
		defer snapMu.Unlock()
		return currentSnap, nil
	}

	var mu sync.Mutex
	received := map[string][]proto.StopLossSnapshot{}
	peers := map[string]*rpc.Peer{}

	connectNode := func(id string, caps []string) {
		t.Helper()
		m := newMachine(d, MachineConfig{ID: id, Name: id, Kind: "ssh"})
		m.dialNode = func(ctx context.Context) (net.Conn, error) {
			mgrSide, nodeSide := net.Pipe()
			p := rpc.New("node", nodeSide)
			p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
			p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
				switch method {
				case "node.info":
					return proto.NodeInfo{Hostname: id, OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test", Protocol: nodeproto.Version, Capabilities: caps}, nil
				case nodeproto.MethodStopLossSync:
					var req proto.StopLossSyncParams
					_ = json.Unmarshal(params, &req)
					mu.Lock()
					received[id] = append(received[id], req.Snapshot)
					mu.Unlock()
					return proto.StopLossSyncResult{AppliedRevision: req.Snapshot.Revision}, nil
				default:
					return map[string]any{}, nil
				}
			}
			mu.Lock()
			peers[id] = p
			mu.Unlock()
			go func() {
				_ = p.Serve(ctx, nodeSide)
				_ = nodeSide.Close()
			}()
			return mgrSide, nil
		}
		d.addEntry(m)
		runMachine(t, m)
	}

	// Older stoploss_sync_v1-only node vs newer node announcing StopLossFallbackSeq.
	connectNode("node-v1", []string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync})
	connectNode("node-v2", []string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync, nodeproto.StopLossFallbackSeq})

	eventually(t, 5*time.Second, "both nodes connected", func() bool {
		return len(d.ConnectedNodeIDs()) == 2
	})

	mu.Lock()
	p1, p2 := peers["node-v1"], peers["node-v2"]
	mu.Unlock()
	var res1, res2 struct {
		StopLoss *proto.StopLossSnapshot `json:"stop_loss"`
	}
	if err := p1.Call(context.Background(), "state.load", map[string]any{}, &res1); err == nil {
		t.Fatal("older stoploss_sync_v1-only node must fail closed on state.load when only a partial fallback snapshot is available")
	}
	if err := p2.Call(context.Background(), "state.load", map[string]any{}, &res2); err != nil {
		t.Fatalf("node announcing StopLossFallbackSeq failed state.load on partial fallback: %v", err)
	}
	if res2.StopLoss == nil || res2.StopLoss.Revision != 6 || res2.StopLoss.FallbackSeq != 1 {
		t.Fatalf("node-v2 state.load stop_loss = %+v, want rev 6 seq 1", res2.StopLoss)
	}

	// Partial fallback broadcasts (FallbackSeq > 0) target ONLY nodes announcing StopLossFallbackSeq.
	_, synced := d.BroadcastStopLoss(context.Background(), proto.StopLossSnapshot{Revision: 6, FallbackSeq: 1})
	if synced != 1 {
		t.Fatalf("partial fallback BroadcastStopLoss synced=%d, want 1 (only node-v2)", synced)
	}
	_, synced = d.BroadcastStopLoss(context.Background(), proto.StopLossSnapshot{Revision: 6, FallbackSeq: 2})
	if synced != 1 {
		t.Fatalf("corrected partial fallback BroadcastStopLoss synced=%d, want 1 (only node-v2)", synced)
	}

	// Authoritative heal (FallbackSeq == 0) reaches BOTH older v1 and newer v2 nodes.
	_, synced = d.BroadcastStopLoss(context.Background(), proto.StopLossSnapshot{Revision: 6, FallbackSeq: 0})
	if synced != 2 {
		t.Fatalf("authoritative BroadcastStopLoss synced=%d, want 2 (both node-v1 and node-v2)", synced)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received["node-v1"]) != 1 || received["node-v1"][0].FallbackSeq != 0 || received["node-v1"][0].Revision != 6 {
		t.Fatalf("node-v1 received %+v, want only authoritative rev 6", received["node-v1"])
	}
	if len(received["node-v2"]) != 3 || received["node-v2"][0].FallbackSeq != 1 || received["node-v2"][1].FallbackSeq != 2 || received["node-v2"][2].FallbackSeq != 0 {
		t.Fatalf("node-v2 received %+v, want seq 1, seq 2, then authoritative 0", received["node-v2"])
	}
}

func TestStopLossStateLoadDowngradeDoesNotTrustStaleMachineInfo(t *testing.T) {
	d := newTestDevices(t)
	d.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) {
		return proto.StopLossSnapshot{Revision: 6, FallbackSeq: 1}, nil
	}

	// Simulate stale m.info left over from an earlier fallback-capable connection before downgrade.
	m := newMachine(d, MachineConfig{ID: "mac-downgrade", Name: "Downgrade", Kind: "ssh"})
	m.info = proto.NodeInfo{
		Hostname:     "mac-downgrade",
		Version:      "v2",
		Protocol:     nodeproto.Version,
		Capabilities: []string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync, nodeproto.StopLossFallbackSeq},
	}

	infoEntered := make(chan struct{})
	releaseInfo := make(chan struct{})
	preHandshakeErr := make(chan error, 1)
	var peerMu sync.Mutex
	var nodePeer *rpc.Peer
	var dialed atomic.Int32

	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		if dialed.Add(1) > 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		mgrSide, nodeSide := net.Pipe()
		p := rpc.New("node", nodeSide)
		p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
		p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "node.info" {
				close(infoEntered)
				<-releaseInfo
				// Downgraded peer announces only stoploss_sync_v1, NOT stoploss_fallback_seq_v1.
				return proto.NodeInfo{
					Hostname:     "mac-downgrade",
					OS:           "linux",
					Arch:         "amd64",
					Home:         "/home/me",
					Version:      "v1",
					Protocol:     nodeproto.Version,
					Capabilities: []string{nodeproto.Sessions, nodeproto.NodeLanes, nodeproto.StopLossSync},
				}, nil
			}
			return map[string]any{}, nil
		}
		peerMu.Lock()
		nodePeer = p
		peerMu.Unlock()
		go func() {
			_ = p.Serve(ctx, nodeSide)
			_ = nodeSide.Close()
		}()
		go func() {
			<-infoEntered
			var res struct {
				StopLoss *proto.StopLossSnapshot `json:"stop_loss"`
			}
			preHandshakeErr <- p.Call(ctx, "state.load", map[string]any{}, &res)
		}()
		return mgrSide, nil
	}
	d.addEntry(m)
	runMachine(t, m)

	// state.load arriving before node.info completes MUST fail closed despite stale m.info carrying StopLossFallbackSeq.
	if err := <-preHandshakeErr; err == nil {
		close(releaseInfo)
		t.Fatal("pre-handshake state.load trusted stale m.info and served partial fallback snapshot")
	}
	close(releaseInfo)

	eventually(t, 5*time.Second, "downgraded node connected", func() bool {
		return len(d.ConnectedNodeIDs()) == 1
	})
	peerMu.Lock()
	p := nodePeer
	peerMu.Unlock()
	var res struct {
		StopLoss *proto.StopLossSnapshot `json:"stop_loss"`
	}
	if err := p.Call(context.Background(), "state.load", map[string]any{}, &res); err == nil {
		t.Fatal("post-handshake downgraded v1 node still received partial fallback on state.load")
	}
}

func TestStopLossResumeSkipsPartialForV1AndDeliversToV2(t *testing.T) {
	for _, tc := range []struct {
		name        string
		caps        []string
		fallbackSeq int64
		wantSync    bool
	}{
		{"v1_skips_partial", []string{nodeproto.Sessions, nodeproto.StopLossSync}, 2, false},
		{"v1_accepts_authoritative", []string{nodeproto.Sessions, nodeproto.StopLossSync}, 0, true},
		{"v2_accepts_partial", []string{nodeproto.Sessions, nodeproto.StopLossSync, nodeproto.StopLossFallbackSeq}, 2, true},
		{"v2_accepts_authoritative", []string{nodeproto.Sessions, nodeproto.StopLossSync, nodeproto.StopLossFallbackSeq}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDevices(t)
			d.opts.StopLossSnapshot = func(_ context.Context) (proto.StopLossSnapshot, error) {
				return proto.StopLossSnapshot{Revision: 7, FallbackSeq: tc.fallbackSeq}, nil
			}
			var gotMu sync.Mutex
			var got []proto.StopLossSnapshot
			m := newMachine(d, MachineConfig{ID: "mac-res", Name: "Res", Kind: "ssh"})
			m.dialNode = func(ctx context.Context) (net.Conn, error) {
				mgrSide, nodeSide := net.Pipe()
				p := rpc.New("node", nodeSide)
				p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
				p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						return proto.NodeInfo{Hostname: "mac-res", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test", Protocol: nodeproto.Version, Capabilities: tc.caps}, nil
					case nodeproto.MethodStopLossSync:
						var req proto.StopLossSyncParams
						_ = json.Unmarshal(params, &req)
						gotMu.Lock()
						got = append(got, req.Snapshot)
						gotMu.Unlock()
						return proto.StopLossSyncResult{AppliedRevision: req.Snapshot.Revision}, nil
					default:
						return map[string]any{}, nil
					}
				}
				go func() {
					_ = p.Serve(ctx, nodeSide)
					_ = nodeSide.Close()
				}()
				return mgrSide, nil
			}
			d.addEntry(m)
			runMachine(t, m)
			eventually(t, 5*time.Second, "node connected", func() bool {
				return len(d.ConnectedNodeIDs()) == 1
			})

			m.mu.Lock()
			c := &nodeConn{ctx: context.Background(), peer: m.peer, info: m.info}
			infoCopy := m.info
			c.negotiatedInfo.Store(&infoCopy)
			m.mu.Unlock()
			m.syncStopLossOnResume(c)
			d.workers.Wait()

			gotMu.Lock()
			count := len(got)
			gotMu.Unlock()
			if tc.wantSync && count != 1 {
				t.Fatalf("syncStopLossOnResume delivered %d snapshots, want 1", count)
			}
			if !tc.wantSync && count != 0 {
				t.Fatalf("syncStopLossOnResume delivered %d partial snapshots to v1 node, want 0", count)
			}
		})
	}
}

func TestStopLossDeliveryGateRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasInfo := rapid.Bool().Draw(rt, "has_info")
		hasSync := rapid.Bool().Draw(rt, "has_sync")
		hasFallback := rapid.Bool().Draw(rt, "has_fallback")
		partial := rapid.Bool().Draw(rt, "partial")

		var info *proto.NodeInfo
		if hasInfo {
			var caps []string
			if hasSync {
				caps = append(caps, nodeproto.StopLossSync)
			}
			if hasFallback {
				caps = append(caps, nodeproto.StopLossFallbackSeq)
			}
			info = &proto.NodeInfo{Version: "test", Protocol: nodeproto.Version, Capabilities: caps}
		}

		push := shouldPushStopLossSnapshot(info, partial)
		load := allowStateLoadStopLossSnapshot(info, partial)

		// 1. Incomplete negotiation (info == nil) never receives any partial snapshot or push sync.
		if info == nil {
			if push || (partial && load) {
				rt.Fatalf("incomplete negotiation allowed delivery: push=%v load=%v partial=%v", push, load, partial)
			}
		}
		// 2. Older stoploss_sync_v1-only peers never receive partial fallback snapshots on ANY channel.
		if info != nil && hasSync && !hasFallback && partial {
			if push || load {
				rt.Fatalf("v1-only peer allowed partial delivery: push=%v load=%v", push, load)
			}
		}
		// 3. Legacy peers without stoploss_sync_v1 never receive broadcast/resume pushes and are never blocked on state.load.
		if info != nil && !hasSync {
			if push || !load {
				rt.Fatalf("legacy non-stoploss peer gate mismatch: push=%v load=%v", push, load)
			}
		}
		// 4. Fully capable peers (StopLossSync + StopLossFallbackSeq) accept both partial and authoritative snapshots everywhere.
		if info != nil && hasSync && hasFallback {
			if !push || !load {
				rt.Fatalf("v2 peer refused delivery: push=%v load=%v partial=%v", push, load, partial)
			}
		}
		// 6. Simulated end-to-end fence convergence: a v1 fence (which ignores FallbackSeq) fed only snapshots admitted
		// by the gate converges to the authoritative heal without ever being pinned by a partial same-revision snapshot.
		baseRev := rapid.Int64Range(1, 5).Draw(rt, "base_rev")
		nextRev := baseRev + rapid.Int64Range(1, 3).Draw(rt, "rev_delta")
		partial1 := proto.StopLossSnapshot{
			Revision:    nextRev,
			FallbackSeq: 1,
			Directives: []proto.StopLossDirective{{
				ID: "sl-2", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: nextRev,
			}},
		}
		partial2 := proto.StopLossSnapshot{
			Revision:    nextRev,
			FallbackSeq: 2,
			Directives: []proto.StopLossDirective{
				{ID: "sl-1", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: baseRev + 1},
				{ID: "sl-2", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: nextRev},
			},
		}
		authHeal := proto.StopLossSnapshot{
			Revision:    nextRev,
			FallbackSeq: 0,
			Directives:  partial2.Directives,
		}

		if info != nil && hasSync {
			f := stoploss.NewFence()
			f.ApplySnapshot(proto.StopLossSnapshot{Revision: baseRev})
			deliver := func(s proto.StopLossSnapshot) {
				if !shouldPushStopLossSnapshot(info, s.FallbackSeq > 0) {
					return
				}
				if !hasFallback {
					// Simulate an older v1 node stripping unknown fallback_seq field.
					s.FallbackSeq = 0
				}
				f.ApplySnapshot(s)
			}
			deliver(partial1)
			deliver(partial2)
			deliver(authHeal)
			if _, cancel := f.CancelsActive(stoploss.NewTarget().WithMachine("box")); !cancel {
				rt.Fatalf("node (hasFallback=%v) failed to converge to authoritative heal at rev %d: %+v", hasFallback, nextRev, f.Snapshot())
			}
		}
	})
}
