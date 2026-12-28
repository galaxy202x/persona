package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func int64PtrCap(v int64) *int64 { return &v }

type memAdditiveUsageStore struct{ *memStore }

func (m *memAdditiveUsageStore) PutUsage(context.Context, string, []proto.UsageBucket, time.Time) error {
	return nil
}
func (m *memAdditiveUsageStore) AddUsage(context.Context, string, []proto.UsageBucket) error {
	return nil
}
func (m *memAdditiveUsageStore) RollupUsage(context.Context, time.Time) (int64, error) { return 0, nil }
func (m *memAdditiveUsageStore) PruneUsage(context.Context, time.Time) (int64, error)  { return 0, nil }
func (m *memAdditiveUsageStore) UsageSeries(context.Context, string, time.Time, time.Time, int) ([]db.UsageRow, error) {
	return nil, nil
}

func TestDevicesSpendingCapEnforcesAgentRunsAndAccountsUsageWithoutDoubleCounting(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 10, 15, 0, 0, 0, time.UTC)
	var notifyCount atomic.Int32
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithPricer(func(string) *proto.ModelPrice {
			return &proto.ModelPrice{Input: 10.0, Output: 30.0}
		}),
		spendcap.WithNotify(func(_ context.Context, _ assistantwire.SpendingCapNotice) {
			notifyCount.Add(1)
		}),
		spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  assistantwire.SpendingCapActionStop,
			Daily: assistantwire.SpendingCapWindowConfig{
				MaxCalls:  int64PtrCap(2),
				MaxTokens: int64PtrCap(5000),
			},
		}),
	)

	d := newTestDevices(t)
	d.opts.Store = &memAdditiveUsageStore{memStore: newMemStore()}
	d.opts.SpendCap = lim

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	var nodeCalls atomic.Int32
	var interruptCalls atomic.Int32
	cSide, nSide := net.Pipe()
	t.Cleanup(func() { _ = cSide.Close(); _ = nSide.Close() })

	nodePeer := rpc.New("node", nSide)
	nodePeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.interrupt" || method == "sessions.list" {
			interruptCalls.Add(1)
			return map[string]any{"ok": true}, nil
		}
		nodeCalls.Add(1)
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = nodePeer.Serve(ctx, nSide) }()

	clientPeer := rpc.New("client", cSide)
	go func() { _ = clientPeer.Serve(ctx, cSide) }()
	t.Cleanup(func() {
		clientPeer.Close(nil)
		nodePeer.Close(nil)
	})

	m := newMachine(d, MachineConfig{ID: "mac-1", Name: "Mac"})
	m.mu.Lock()
	m.online = true
	m.peer = clientPeer
	m.info = proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: nodeproto.Required}
	m.mu.Unlock()
	d.addEntry(m)

	// 1. Call (hub-relayed) for session.start succeeds (call #1).
	if _, err := d.Call(ctx, devicewire.NodeCall{
		MachineID: "mac-1",
		Method:    "session.start",
		Params:    json.RawMessage(`{"cwd":"/tmp"}`),
	}); err != nil {
		t.Fatalf("1st session.start via Call failed: %v", err)
	}

	// 2. CallNode (manager-initiated) for session.send succeeds (call #2 -> reaches MaxCalls=2).
	if _, err := d.CallNode(ctx, "mac-1", "session.send", json.RawMessage(`{"id":"s1","text":"hi"}`)); err != nil {
		t.Fatalf("2nd session.send via CallNode failed: %v", err)
	}

	if nodeCalls.Load() != 2 {
		t.Fatalf("nodeCalls = %d, want 2", nodeCalls.Load())
	}

	// 3. 3rd Agent turn via BOTH Call and CallNode must be blocked with CodeSpendingCapExceeded.
	_, err := d.Call(ctx, devicewire.NodeCall{
		MachineID: "mac-1",
		Method:    "session.send",
		Params:    json.RawMessage(`{"id":"s1","text":"again"}`),
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSpendingCapExceeded {
		t.Fatalf("Call 3rd turn err = %v, want rpc code %q", err, assistantwire.CodeSpendingCapExceeded)
	}

	_, err = d.CallNode(ctx, "mac-1", "session.start", json.RawMessage(`{"cwd":"/tmp"}`))
	if !spendcap.IsExceeded(err) {
		t.Fatalf("CallNode 3rd start err = %v, want spending cap exceeded", err)
	}
	if nodeCalls.Load() != 2 {
		t.Fatalf("blocked Agent calls leaked to node: nodeCalls=%d, want 2", nodeCalls.Load())
	}

	// 4. Control and read-only methods (session.interrupt, sessions.list) stay unblocked even after cap breach.
	if _, err := d.CallNode(ctx, "mac-1", "session.interrupt", json.RawMessage(`{"id":"s1"}`)); err != nil {
		t.Fatalf("session.interrupt must never be blocked by spending cap: %v", err)
	}
	if _, err := d.Call(ctx, devicewire.NodeCall{MachineID: "mac-1", Method: "sessions.list"}); err != nil {
		t.Fatalf("sessions.list must never be blocked by spending cap: %v", err)
	}
	if interruptCalls.Load() != 2 {
		t.Fatalf("control/read calls = %d, want 2", interruptCalls.Load())
	}

	// 5. onUsage accounts positive token deltas without double-counting replayed full snapshots.
	minute := now.Truncate(time.Minute).Unix()
	payload := func(full, add bool, in, out int64) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"full": full,
			"add":  add,
			"buckets": []proto.UsageReportBucket{{
				UsageBucket: proto.UsageBucket{
					Minute:   minute,
					Model:    "claude-sonnet-4-6",
					Agent:    "claude",
					Input:    in,
					Output:   out,
					Requests: 1,
				},
			}},
		})
		return raw
	}

	// Initial report: 1000 in + 500 out = 1500 tokens.
	d.onUsage("mac-1", payload(false, false, 1000, 500), now)
	if snap := lim.Snapshot(); snap.Daily.TotalTokens != 1500 {
		t.Fatalf("after initial usage: TotalTokens=%d, want 1500", snap.Daily.TotalTokens)
	}

	// Reconnect full replay of exact same minute: must add 0 tokens!
	d.onUsage("mac-1", payload(true, false, 1000, 500), now)
	if snap := lim.Snapshot(); snap.Daily.TotalTokens != 1500 {
		t.Fatalf("after full replay: TotalTokens=%d, want 1500 (no double-count)", snap.Daily.TotalTokens)
	}

	// Updated minute snapshot (1600 in, 800 out): delta = +600 in, +300 out = +900 -> total 2400.
	d.onUsage("mac-1", payload(false, false, 1600, 800), now)
	if snap := lim.Snapshot(); snap.Daily.TotalTokens != 2400 {
		t.Fatalf("after snapshot growth: TotalTokens=%d, want 2400", snap.Daily.TotalTokens)
	}

	// Runtime additive delta (+300 in, +100 out): total 2800.
	d.onUsage("mac-1", payload(false, true, 300, 100), now)
	if snap := lim.Snapshot(); snap.Daily.TotalTokens != 2800 {
		t.Fatalf("after additive delta: TotalTokens=%d, want 2800", snap.Daily.TotalTokens)
	}

	// Owner was notified exactly once for this window.
	if notifyCount.Load() != 1 {
		t.Fatalf("owner notifyCount = %d, want 1", notifyCount.Load())
	}
}

func TestDevicesOnSessionUsageRollingAndAdditive(t *testing.T) {
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	min1 := now.Truncate(time.Minute).Unix()
	min2 := now.Truncate(time.Minute).Add(time.Minute).Unix()

	var events []sessionUsage
	d := New(Options{
		Store: &memAdditiveUsageStore{memStore: newMemStore()},
		OnSessionUsage: func(_ context.Context, machine wireids.MachineID, sessionID wireids.SessionID, agent string, byModel map[string]proto.UsageCounts, incremental bool) {
			events = append(events, sessionUsage{
				machine:     machine,
				sessionID:   sessionID,
				agent:       agent,
				byModel:     byModel,
				incremental: incremental,
			})
		},
	})

	emit := func(full, add bool, buckets []proto.UsageReportBucket) {
		raw, _ := json.Marshal(map[string]any{"full": full, "add": add, "buckets": buckets})
		d.onUsage("mac-1", raw, now.Add(time.Minute))
	}

	// Minute 1 file-metered snapshot for s1 (Haiku): 1,000,000 in, 100 out.
	emit(false, false, []proto.UsageReportBucket{{
		UsageBucket: proto.UsageBucket{Minute: min1, Model: "claude-haiku-4-5", Agent: "claude", Input: 1_000_000, Output: 100, Requests: 1},
		Sessions:    map[string]proto.UsageCounts{"s1": {Input: 1_000_000, Output: 100, Requests: 1}},
	}})
	if len(events) != 1 || events[0].sessionID != "s1" || events[0].byModel["claude-haiku-4-5"].Input != 1_000_000 || events[0].incremental {
		t.Fatalf("after minute 1: events=%+v", events)
	}

	// Minute 2 switches model to Opus inside the same session s1 (10,000 in, 50 out):
	// byModel must preserve BOTH models separately rather than collapsing Haiku into Opus!
	emit(false, false, []proto.UsageReportBucket{{
		UsageBucket: proto.UsageBucket{Minute: min2, Model: "claude-opus-4-6", Agent: "claude", Input: 10_000, Output: 50, Requests: 1},
		Sessions:    map[string]proto.UsageCounts{"s1": {Input: 10_000, Output: 50, Requests: 1}},
	}})
	if len(events) != 2 || len(events[1].byModel) != 2 ||
		events[1].byModel["claude-haiku-4-5"].Input != 1_000_000 ||
		events[1].byModel["claude-opus-4-6"].Input != 10_000 ||
		events[1].incremental {
		t.Fatalf("multi-model session must keep models separate: events=%+v", events)
	}

	// Unchanged non-full replay emits 0 new events.
	emit(false, false, []proto.UsageReportBucket{{
		UsageBucket: proto.UsageBucket{Minute: min2, Model: "claude-opus-4-6", Agent: "claude", Input: 10_000, Output: 50, Requests: 1},
		Sessions:    map[string]proto.UsageCounts{"s1": {Input: 10_000, Output: 50, Requests: 1}},
	}})
	if len(events) != 2 {
		t.Fatalf("unchanged replay should emit 0 events, got %+v", events)
	}

	// Reconnect full replay emits the same cumulative per-model totals (incremental=false -> watermark dedup adds 0).
	emit(true, false, []proto.UsageReportBucket{
		{
			UsageBucket: proto.UsageBucket{Minute: min1, Model: "claude-haiku-4-5", Agent: "claude", Input: 1_000_000, Output: 100, Requests: 1},
			Sessions:    map[string]proto.UsageCounts{"s1": {Input: 1_000_000, Output: 100, Requests: 1}},
		},
		{
			UsageBucket: proto.UsageBucket{Minute: min2, Model: "claude-opus-4-6", Agent: "claude", Input: 10_000, Output: 50, Requests: 1},
			Sessions:    map[string]proto.UsageCounts{"s1": {Input: 10_000, Output: 50, Requests: 1}},
		},
	})
	if len(events) != 3 || events[2].byModel["claude-haiku-4-5"].Input != 1_000_000 || events[2].byModel["claude-opus-4-6"].Input != 10_000 || events[2].incremental {
		t.Fatalf("after full replay: events=%+v", events)
	}

	// Runtime additive delta (Add=true) emits incremental=true.
	emit(false, true, []proto.UsageReportBucket{{
		UsageBucket: proto.UsageBucket{Minute: min2, Model: "gpt-5", Agent: "codex", Input: 200, Output: 80, Requests: 1},
		Sessions:    map[string]proto.UsageCounts{"s2": {Input: 200, Output: 80, Requests: 1}},
	}})
	if len(events) != 4 || events[3].sessionID != "s2" || events[3].byModel["gpt-5"].Input != 200 || events[3].byModel["gpt-5"].Output != 80 || !events[3].incremental {
		t.Fatalf("after additive delta: events=%+v", events)
	}

	// propagateNodeTrace must preserve an explicit outbound workflow lineage on ctx.
	cConn, sConn := net.Pipe()
	pctx, pcancel := context.WithCancel(context.Background())
	defer pcancel()
	var seenLineage rpc.LineageID
	srv := rpc.New("srv", sConn)
	srv.AcceptTrace = true
	srv.OnRequest = func(hctx context.Context, _ string, _ json.RawMessage) (any, error) {
		seenLineage = rpc.CallerLineage(hctx)
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = srv.Serve(pctx, sConn) }()
	cli := rpc.New("cli", cConn)
	go func() { _ = cli.Serve(pctx, cConn) }()
	defer cli.Close(nil)
	defer srv.Close(nil)

	explicitCtx := rpc.WithLineage(pctx, rpc.LineageID("todo:explicit-1"))
	outCtx, _ := propagateNodeTrace(explicitCtx)
	var out map[string]bool
	if err := cli.Call(outCtx, "ping", map[string]any{}, &out); err != nil {
		t.Fatalf("rpc.Call after propagateNodeTrace: %v", err)
	}
	if seenLineage != rpc.LineageID("todo:explicit-1") {
		t.Fatalf("propagateNodeTrace clobbered explicit lineage: got=%q want=%q", seenLineage, "todo:explicit-1")
	}
}

func TestDevicesSpendingCapEnforcesWakeResumeCompactAndPaneAgent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 10, 16, 0, 0, 0, time.UTC)
	bypassed := []struct {
		method     string
		wantSource string
		viaCall    bool
	}{
		{method: "session.a2a.wake", wantSource: "agent_start", viaCall: false},
		{method: "panes.agent", wantSource: "agent_start", viaCall: true},
		{method: assistantwire.DeviceAssistantResumeTurn, wantSource: "agent_turn", viaCall: false},
		{method: assistantwire.DeviceAssistantCompact, wantSource: "agent_turn", viaCall: true},
	}

	for _, tc := range bypassed {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()

			source, ok := isAgentRunMethod(tc.method)
			if !ok || source != tc.wantSource {
				t.Fatalf("isAgentRunMethod(%q) = (%q, %v), want (%q, true)", tc.method, source, ok, tc.wantSource)
			}

			lim := spendcap.New(
				spendcap.WithClock(func() time.Time { return now }),
				spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
					Enabled: true,
					Action:  assistantwire.SpendingCapActionStop,
					Daily: assistantwire.SpendingCapWindowConfig{
						MaxCalls: int64PtrCap(1),
					},
				}),
			)

			d := newTestDevices(t)
			d.opts.Store = &memAdditiveUsageStore{memStore: newMemStore()}
			d.opts.SpendCap = lim

			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)

			var nodeCalls atomic.Int32
			cSide, nSide := net.Pipe()
			t.Cleanup(func() { _ = cSide.Close(); _ = nSide.Close() })

			nodePeer := rpc.New("node", nSide)
			nodePeer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				nodeCalls.Add(1)
				return map[string]any{"ok": true}, nil
			}
			go func() { _ = nodePeer.Serve(ctx, nSide) }()

			clientPeer := rpc.New("client", cSide)
			go func() { _ = clientPeer.Serve(ctx, cSide) }()
			t.Cleanup(func() {
				clientPeer.Close(nil)
				nodePeer.Close(nil)
			})

			m := newMachine(d, MachineConfig{ID: "mac-cap", Name: "Mac"})
			m.mu.Lock()
			m.online = true
			m.peer = clientPeer
			m.info = proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: nodeproto.Required}
			m.mu.Unlock()
			d.addEntry(m)

			dispatch := func() error {
				if tc.viaCall {
					_, err := d.Call(ctx, devicewire.NodeCall{
						MachineID: "mac-cap",
						Method:    tc.method,
						Params:    json.RawMessage(`{"session_id":"s1"}`),
					})
					return err
				}
				_, err := d.CallNode(ctx, "mac-cap", tc.method, json.RawMessage(`{"session_id":"s1"}`))
				return err
			}

			// First dispatch consumes the single allowed call.
			if err := dispatch(); err != nil {
				t.Fatalf("1st %s failed: %v", tc.method, err)
			}
			if snap := lim.Snapshot(); snap.Daily.Calls != 1 {
				t.Fatalf("after 1st %s: Daily.Calls=%d, want 1", tc.method, snap.Daily.Calls)
			}

			// Second dispatch must be blocked by the spending cap without reaching the node.
			err := dispatch()
			if tc.viaCall {
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != assistantwire.CodeSpendingCapExceeded {
					t.Fatalf("2nd %s via Call err = %v, want rpc code %q", tc.method, err, assistantwire.CodeSpendingCapExceeded)
				}
			} else if !spendcap.IsExceeded(err) {
				t.Fatalf("2nd %s via CallNode err = %v, want spending cap exceeded", tc.method, err)
			}
			if got := nodeCalls.Load(); got != 1 {
				t.Fatalf("blocked %s leaked to node: nodeCalls=%d, want 1", tc.method, got)
			}
		})
	}
}

func TestRapidSpendingCapAgentMethodPartition(t *testing.T) {
	t.Parallel()

	startMethods := []string{
		"session.start",
		devicewire.MethodStartWorkSession,
		devicewire.MethodStartBackendSession,
		devicewire.MethodResumeSessionOnce,
		"session.a2a.wake",
		"panes.agent",
	}
	turnMethods := []string{
		"session.send",
		proto.MethodSessionSendUnseen,
		assistantwire.DeviceSessionSendOnce,
		"session.a2a.send",
		"session.send.a2a_idle",
		"assistant.send",
		assistantwire.DeviceAssistantAnswerAgain,
		assistantwire.DeviceAssistantResumeTurn,
		"assistant.warm",
		assistantwire.DeviceAssistantCompact,
		proto.MethodStartContinue,
		proto.MethodStartAnswer,
	}
	controlMethods := []string{
		"session.interrupt",
		"sessions.list",
		"session.items",
		"session.fork",
		"ping",
		"node.info",
	}

	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 7, 10, 17, 0, 0, 0, time.UTC)
		maxCalls := rapid.Int64Range(1, 8).Draw(rt, "maxCalls")
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily: assistantwire.SpendingCapWindowConfig{
					MaxCalls: &maxCalls,
				},
			}),
		)
		d := &Devices{opts: Options{SpendCap: lim}}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		var admitted int64
		for i := 0; i < steps; i++ {
			kind := rapid.IntRange(0, 2).Draw(rt, "kind")
			interactive := rapid.Bool().Draw(rt, "interactive")
			var method string
			switch kind {
			case 0:
				method = rapid.SampledFrom(startMethods).Draw(rt, "startMethod")
				src, ok := isAgentRunMethod(method)
				if !ok || src != "agent_start" {
					rt.Fatalf("start method %q classified as (%q, %v), want (agent_start, true)", method, src, ok)
				}
			case 1:
				method = rapid.SampledFrom(turnMethods).Draw(rt, "turnMethod")
				src, ok := isAgentRunMethod(method)
				if !ok || src != "agent_turn" {
					rt.Fatalf("turn method %q classified as (%q, %v), want (agent_turn, true)", method, src, ok)
				}
			default:
				method = rapid.SampledFrom(controlMethods).Draw(rt, "controlMethod")
				if src, ok := isAgentRunMethod(method); ok {
					rt.Fatalf("control method %q unexpectedly gated as %q", method, src)
				}
			}

			err := d.admitAgentRun(context.Background(), "mac-1", method, interactive)
			if kind == 2 {
				if err != nil {
					rt.Fatalf("control method %q blocked by cap: %v", method, err)
				}
			} else if admitted < maxCalls {
				if err != nil {
					rt.Fatalf("agent method %q rejected below cap (%d/%d): %v", method, admitted, maxCalls, err)
				}
				admitted++
			} else {
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != assistantwire.CodeSpendingCapExceeded {
					rt.Fatalf("agent method %q bypassed cap (%d/%d): err=%v", method, admitted, maxCalls, err)
				}
			}
			if got := lim.Snapshot().Daily.Calls; got != admitted {
				rt.Fatalf("Daily.Calls = %d, want %d after %s", got, admitted, method)
			}
		}
	})
}
