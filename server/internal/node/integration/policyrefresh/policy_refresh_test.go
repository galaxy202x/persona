//go:build !windows

package policyrefresh_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

type hookPolicyHarness struct {
	tb       testing.TB
	home     string
	dir      string
	sockDir  string
	workCwd  string
	peer     *rpc.Peer
	serveErr chan error
	peerDone chan struct{}

	mu        sync.Mutex
	larkCalls int
	larkFn    func(context.Context, int) (proto.AssistantLark, error)
}

func gatePolicyConfig(rules ...proto.LarkRule) proto.AssistantLark {
	allRules := append([]proto.LarkRule(nil), rules...)
	allRules = append(allRules, proto.LarkRule{Method: "*", Path: "**", Action: "confirm"})
	return proto.AssistantLark{
		Gates: []proto.CommandGate{{
			Command: "ex",
			BaseEnv: "EX_BASE",
			Env:     map[string]string{"EX_BASE": "http://api.example.test"},
			Auth:    &proto.GateAuth{Header: "Authorization", Value: "Bearer tok"},
			Rules:   allRules,
		}},
	}
}

func newHookPolicyHarness(tb testing.TB, fn func(context.Context, int) (proto.AssistantLark, error)) *hookPolicyHarness {
	tb.Helper()
	home := tb.TempDir()
	workCwd := filepath.Join(home, "work")
	if err := os.MkdirAll(workCwd, 0o755); err != nil {
		tb.Fatal(err)
	}
	sockDir := testhome.ShortTempDir(tb)
	tb.Setenv("HOME", home)
	tb.Setenv("PERSONA_HOME", sockDir)
	tb.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	tb.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))
	tb.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	tb.Setenv(nodeclient.DispatchReadonlyEnv, "")

	n, err := node.New("0.15.0-test", func(_ *node.Methods, _, _ string, l *log.Logger) {
		l.SetOutput(io.Discard)
	})
	if err != nil {
		tb.Fatalf("node.New: %v", err)
	}

	h := &hookPolicyHarness{
		tb:       tb,
		home:     home,
		dir:      filepath.Join(home, ".persona"),
		sockDir:  sockDir,
		workCwd:  workCwd,
		serveErr: make(chan error, 1),
		peerDone: make(chan struct{}),
		larkFn:   fn,
	}

	cNode, cHub := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	cfg := node.LocalConfig{
		DataDir:     h.dir,
		AttachPath:  filepath.Join(sockDir, "a.sock"),
		HookPath:    filepath.Join(sockDir, "node.sock"),
		RuntimePath: filepath.Join(sockDir, "r.sock"),
	}
	go func() {
		h.serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode)
	}()

	const (
		asstBurstSID  = "11111111-1111-4111-8111-111111111111"
		asstCancelSID = "22222222-2222-4222-8222-222222222222"
		asstInvSID    = "33333333-3333-4333-8333-333333333333"
	)
	initialStates := map[string]json.RawMessage{
		asstBurstSID:  json.RawMessage(`{"runtime_assistant":true,"app_mode":"default"}`),
		asstCancelSID: json.RawMessage(`{"runtime_assistant":true,"app_mode":"default"}`),
		asstInvSID:    json.RawMessage(`{"runtime_assistant":true,"app_mode":"default"}`),
	}
	peer := rpc.New("hub", cHub)
	peer.OnRequest = func(reqCtx context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			return map[string]any{"sessions": initialStates}, nil
		case "assistant.lark":
			h.mu.Lock()
			h.larkCalls++
			callNum := h.larkCalls
			handler := h.larkFn
			h.mu.Unlock()
			if handler == nil {
				return proto.AssistantLark{}, nil
			}
			return handler(reqCtx, callNum)
		case "interaction.create":
			deny := false
			return proto.Resolution{Allow: &deny}, nil
		}
		return map[string]any{}, nil
	}
	go func() {
		defer close(h.peerDone)
		_ = peer.Serve(ctx, cHub)
	}()
	h.peer = peer

	tb.Cleanup(func() {
		cancel()
		peer.Close(nil)
		_ = cHub.Close()
		_ = cNode.Close()
		<-h.peerDone
		<-h.serveErr
	})

	h.barrier()
	return h
}

// barrier performs a synchronous round-trip on the hub-to-node RPC stream,
// ensuring every line written by the hub beforehand has been read and
// processed by the node's sequential RPC reader.
func (h *hookPolicyHarness) barrier() {
	h.tb.Helper()
	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	var info proto.NodeInfo
	if err := h.peer.Call(callCtx, "node.info", struct{}{}, &info); err != nil {
		h.tb.Fatalf("node.info: %v", err)
	}
}

func (h *hookPolicyHarness) setHandler(fn func(context.Context, int) (proto.AssistantLark, error)) {
	h.mu.Lock()
	h.larkFn = fn
	h.mu.Unlock()
}

func (h *hookPolicyHarness) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.larkCalls
}

func (h *hookPolicyHarness) invalidate() {
	h.tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.peer.Call(ctx, assistantwire.MethodAssistantLarkInvalidate, struct{}{}, nil); err != nil {
		h.tb.Fatalf("assistant.lark.invalidate: %v", err)
	}
}

func (h *hookPolicyHarness) preToolBash(ctx context.Context, sid, command string) (decision string, err error) {
	payload := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             h.workCwd,
		"permission_mode": "default",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
	}
	rawIn, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req := nodeclient.Request{Kind: "hook", Input: rawIn, Attempt: nodeclient.NewAttempt()}
	line, err := nodeclient.DialInterruptible(ctx, req)
	if err != nil {
		return "", err
	}
	var resp struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(resp.Output)) == 0 || string(bytes.TrimSpace(resp.Output)) == "null" {
		return "", nil
	}
	var out struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		return "", err
	}
	return out.HookSpecificOutput.PermissionDecision, nil
}

func TestNodeHooksCoalesceEightConcurrentPolicyRefreshes(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	const callers = 8

	baseTime := time.Now().UTC().Truncate(time.Second)
	var nowNano atomic.Int64
	nowNano.Store(baseTime.UnixNano())
	t.Cleanup(execpolicy.SetRefreshClockForTest(func() time.Time {
		return time.Unix(0, nowNano.Load())
	}))

	cfgInitial := gatePolicyConfig(
		proto.LarkRule{Method: "POST", Path: "/allowed", Action: "allow"},
		proto.LarkRule{Method: "POST", Path: "/newly-allowed", Action: "deny"},
	)
	cfgRefreshed := gatePolicyConfig(
		proto.LarkRule{Method: "POST", Path: "/allowed", Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/newly-allowed", Action: "allow"},
	)
	cfgRevoked := gatePolicyConfig(
		proto.LarkRule{Method: "POST", Path: "/allowed", Action: "deny"},
		proto.LarkRule{Method: "POST", Path: "/newly-allowed", Action: "deny"},
	)

	burstStarted := make(chan struct{})
	releaseBurst := make(chan struct{})
	var burstStartOnce sync.Once
	var releaseOnce sync.Once
	unblockBurst := func() { releaseOnce.Do(func() { close(releaseBurst) }) }
	defer unblockBurst()

	h := newHookPolicyHarness(t, func(ctx context.Context, callNum int) (proto.AssistantLark, error) {
		switch callNum {
		case 1:
			return cfgInitial, nil
		case 2:
			burstStartOnce.Do(func() { close(burstStarted) })
			select {
			case <-releaseBurst:
				return cfgRefreshed, nil
			case <-ctx.Done():
				return proto.AssistantLark{}, ctx.Err()
			}
		default:
			return cfgRevoked, nil
		}
	})

	// Phase 1: seed a verified snapshot at baseTime and confirm /allowed is allowed.
	seedCtx, seedCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer seedCancel()
	seedDecision, err := h.preToolBash(seedCtx, sid, `ex POST /allowed '{}'`)
	if err != nil || seedDecision != "allow" {
		t.Fatalf("initial verified hook = (%q, %v), want (\"allow\", nil)", seedDecision, err)
	}
	if got := h.calls(); got != 1 {
		t.Fatalf("calls after initial verified seed = %d, want 1", got)
	}

	// Phase 2: naturally expire the verified snapshot (no invalidation) and verify
	// all 8 concurrent hooks attach to the same node-side flight before release.
	nowNano.Store(baseTime.Add(2 * time.Minute).UnixNano())

	allAttached := make(chan struct{})
	var attachOnce sync.Once
	restoreObs := execpolicy.SetRefreshObserverForTest(func(waiters int) {
		if waiters == callers {
			attachOnce.Do(func() { close(allAttached) })
		}
	}, nil, nil)
	defer restoreObs()

	startGate := make(chan struct{})
	decisions := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		cmd := `ex POST /allowed '{}'`
		if i%2 == 1 {
			cmd = `ex POST /newly-allowed '{}'`
		}
		go func(idx int, command string) {
			defer wg.Done()
			<-startGate
			callCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			decisions[idx], errs[idx] = h.preToolBash(callCtx, sid, command)
		}(i, cmd)
	}

	close(startGate)
	select {
	case <-burstStarted:
	case <-time.After(5 * time.Second):
		unblockBurst()
		wg.Wait()
		t.Fatal("expired policy assistant.lark RPC did not start")
	}
	select {
	case <-allAttached:
	case <-time.After(5 * time.Second):
		unblockBurst()
		wg.Wait()
		t.Fatal("node did not observe all 8 hooks attached to the same in-flight pull")
	}
	if got := h.calls(); got != 2 {
		unblockBurst()
		wg.Wait()
		t.Fatalf("in-flight RPC count with 8 waiters attached = %d, want 2", got)
	}

	unblockBurst()
	wg.Wait()

	if got := h.calls(); got != 2 {
		t.Fatalf("assistant.lark RPC count after 8-way expired burst = %d, want 2 (1 seed + 1 coalesced)", got)
	}
	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("hook %d err: %v", i, errs[i])
		}
		// Previously allowed /allowed must now be denied (no allow-decision caching),
		// while /newly-allowed is allowed under the same refreshed snapshot.
		want := "deny"
		if i%2 == 1 {
			want = "allow"
		}
		if decisions[i] != want {
			t.Fatalf("hook %d decision = %q, want %q", i, decisions[i], want)
		}
	}

	// Phase 3: explicitly revoke /newly-allowed and confirm the exact same command is denied.
	h.invalidate()
	revCtx, revCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer revCancel()
	revDecision, err := h.preToolBash(revCtx, sid, `ex POST /newly-allowed '{}'`)
	if err != nil || revDecision != "deny" {
		t.Fatalf("post-revocation same command = (%q, %v), want (\"deny\", nil)", revDecision, err)
	}
	if got := h.calls(); got != 3 {
		t.Fatalf("assistant.lark RPC count after explicit revocation = %d, want 3", got)
	}
}

func TestNodeHookCancelDetachesFlightAndStaleReplyDoesNotOverwrite(t *testing.T) {
	const sid = "22222222-2222-4222-8222-222222222222"

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	staleReplyWritten := make(chan struct{})
	detached := make(chan struct{})

	type workerExitEvent struct {
		committed bool
		aborted   bool
	}
	workerExits := make(chan workerExitEvent, 8)

	var releaseOnce, detachOnce, writtenOnce sync.Once
	unblockFirst := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer unblockFirst()

	restoreObs := execpolicy.SetRefreshObserverForTest(
		nil,
		func() { detachOnce.Do(func() { close(detached) }) },
		func(committed, aborted bool) {
			workerExits <- workerExitEvent{committed: committed, aborted: aborted}
		},
	)
	defer restoreObs()

	h := newHookPolicyHarness(t, func(ctx context.Context, callNum int) (proto.AssistantLark, error) {
		if callNum == 1 {
			close(firstStarted)
			select {
			case <-releaseFirst:
				return gatePolicyConfig(
					proto.LarkRule{Method: "POST", Path: "/target", Action: "allow"},
					proto.LarkRule{Method: "GET", Path: "/stale-allow-marker", Action: "allow"},
				), nil
			case <-ctx.Done():
				return proto.AssistantLark{}, ctx.Err()
			}
		}
		if callNum == 2 {
			close(secondStarted)
		}
		return gatePolicyConfig(proto.LarkRule{Method: "POST", Path: "/target", Action: "deny"}), nil
	})
	h.peer.LineWritten = func(line []byte) {
		if bytes.Contains(line, []byte("/stale-allow-marker")) {
			writtenOnce.Do(func() { close(staleReplyWritten) })
		}
	}

	h.invalidate()

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		_, _ = h.preToolBash(ctx1, sid, `ex POST /target '{}'`)
	}()

	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		unblockFirst()
		<-done1
		t.Fatal("first assistant.lark RPC did not start")
	}

	cancel1()
	select {
	case <-done1:
	case <-time.After(5 * time.Second):
		unblockFirst()
		<-done1
		t.Fatal("cancelled hook caller did not return")
	}

	// Wait until the node actually reads EOF, detaches flight 1, and exits worker 1.
	select {
	case <-detached:
	case <-time.After(5 * time.Second):
		unblockFirst()
		t.Fatal("node did not detach cancelled flight")
	}
	select {
	case ev := <-workerExits:
		if !ev.aborted || ev.committed {
			unblockFirst()
			t.Fatalf("flight 1 worker exit = %+v, want aborted=true committed=false", ev)
		}
	case <-time.After(5 * time.Second):
		unblockFirst()
		t.Fatal("flight 1 worker did not exit after detach")
	}

	// Now a follow-up hook is guaranteed to launch flight 2 without racing flight 1.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	decision2, err := h.preToolBash(ctx2, sid, `ex POST /target '{}'`)
	if err != nil || decision2 != "deny" {
		unblockFirst()
		t.Fatalf("follow-up hook = (%q, %v), want (\"deny\", nil)", decision2, err)
	}
	select {
	case <-secondStarted:
	default:
		unblockFirst()
		t.Fatal("follow-up hook did not trigger a new assistant.lark RPC")
	}
	select {
	case ev := <-workerExits:
		if !ev.committed || ev.aborted {
			unblockFirst()
			t.Fatalf("flight 2 worker exit = %+v, want committed=true aborted=false", ev)
		}
	case <-time.After(5 * time.Second):
		unblockFirst()
		t.Fatal("flight 2 worker exit was not observed")
	}

	// Release the orphaned first RPC reply and wait until the hub writes it and
	// the node's sequential RPC reader consumes and drops it before hook 3 runs.
	unblockFirst()
	select {
	case <-staleReplyWritten:
	case <-time.After(5 * time.Second):
		t.Fatal("hub did not write stale reply for orphaned RPC")
	}
	h.barrier()

	ctx3, cancel3 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel3()
	decision3, err := h.preToolBash(ctx3, sid, `ex POST /target '{}'`)
	if err != nil || decision3 != "deny" {
		t.Fatalf("post-release hook = (%q, %v), want (\"deny\", nil)", decision3, err)
	}
	if got := h.calls(); got != 2 {
		t.Fatalf("assistant.lark RPC count = %d, want 2", got)
	}
	select {
	case ev := <-workerExits:
		t.Fatalf("unexpected extra worker exit after stale reply: %+v", ev)
	default:
	}
}

func TestNodeHookMidFlightInvalidationAndFailureRecovery(t *testing.T) {
	const sid = "33333333-3333-4333-8333-333333333333"
	const cmd = `ex POST /op '{}'`

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	unblockFirst := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer unblockFirst()

	var failRefresh atomic.Bool
	h := newHookPolicyHarness(t, func(ctx context.Context, callNum int) (proto.AssistantLark, error) {
		if callNum == 1 {
			close(firstStarted)
			select {
			case <-releaseFirst:
				return gatePolicyConfig(proto.LarkRule{Method: "POST", Path: "/op", Action: "allow"}), nil
			case <-ctx.Done():
				return proto.AssistantLark{}, ctx.Err()
			}
		}
		if failRefresh.Load() {
			return proto.AssistantLark{}, errors.New("temporary hub outage")
		}
		return gatePolicyConfig(proto.LarkRule{Method: "POST", Path: "/op", Action: "deny"}), nil
	})

	// Part 1: mid-flight invalidation discards stale allow and retries once for deny.
	h.invalidate()

	type hookResult struct {
		decision string
		err      error
	}
	resCh := make(chan hookResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d, err := h.preToolBash(ctx, sid, cmd)
		resCh <- hookResult{decision: d, err: err}
	}()

	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		unblockFirst()
		<-resCh
		t.Fatal("initial assistant.lark RPC did not start")
	}

	h.invalidate()
	unblockFirst()

	res := <-resCh
	if res.err != nil || res.decision != "deny" {
		t.Fatalf("invalidated hook = (%q, %v), want (\"deny\", nil)", res.decision, res.err)
	}
	if got := h.calls(); got != 2 {
		t.Fatalf("calls after mid-flight invalidation = %d, want 2 (stale + retry)", got)
	}

	// Part 2: establish that the exact same command is allowed first, then
	// invalidate + inject hub failure to prove the prior allow is blocked fail-closed.
	h.setHandler(func(context.Context, int) (proto.AssistantLark, error) {
		if failRefresh.Load() {
			return proto.AssistantLark{}, errors.New("temporary hub outage")
		}
		return gatePolicyConfig(proto.LarkRule{Method: "POST", Path: "/op", Action: "allow"}), nil
	})
	h.invalidate()
	ctxAllow, cancelAllow := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelAllow()
	decAllow, err := h.preToolBash(ctxAllow, sid, cmd)
	if err != nil || decAllow != "allow" {
		t.Fatalf("baseline allow hook = (%q, %v), want (\"allow\", nil)", decAllow, err)
	}
	callsBeforeFail := h.calls()
	if callsBeforeFail != 3 {
		t.Fatalf("calls after baseline allow = %d, want 3", callsBeforeFail)
	}

	failRefresh.Store(true)
	h.invalidate()
	ctxFail, cancelFail := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFail()
	decFail, err := h.preToolBash(ctxFail, sid, cmd)
	if err != nil || decFail != "deny" {
		t.Fatalf("failed refresh hook for previously allowed command = (%q, %v), want (\"deny\", nil)", decFail, err)
	}
	// larkGateWithEdit and larkCheckOutcomeCore each call policySnapshot; because failed
	// pulls are never cached, each attempts one RPC (2 total) while keeping deny-only state.
	callsAfterFail := h.calls()
	if callsAfterFail != callsBeforeFail+2 {
		t.Fatalf("calls after failed refresh = %d, want %d", callsAfterFail, callsBeforeFail+2)
	}

	// Part 3: recovery succeeds on the very next call with no failure poisoning.
	failRefresh.Store(false)
	ctxOK, cancelOK := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelOK()
	decOK, err := h.preToolBash(ctxOK, sid, cmd)
	if err != nil || decOK != "allow" {
		t.Fatalf("recovered hook = (%q, %v), want (\"allow\", nil)", decOK, err)
	}
	if got := h.calls(); got != callsAfterFail+1 {
		t.Fatalf("total assistant.lark RPC calls after recovery = %d, want %d", got, callsAfterFail+1)
	}
}
