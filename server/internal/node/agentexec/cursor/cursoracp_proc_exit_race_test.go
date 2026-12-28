package cursor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type controlledACPTransport struct {
	t    *testing.T
	home string
	uuid string

	mu                   sync.Mutex
	spawns               int
	activePrompts        int
	maxConcurrentPrompts int
	promptTexts          []string
	onPrompt             func(spawnIdx int, text string, abort func(), stopCh <-chan struct{}) (reply bool)
	onLoad               func(spawnIdx int) error
	onWait               func(spawnIdx int, stopCh <-chan struct{})

	nextPID atomic.Int64
	wg      sync.WaitGroup
}

func newControlledACPTransport(t *testing.T, home, uuid string) *controlledACPTransport {
	t.Helper()
	ct := &controlledACPTransport{
		t:    t,
		home: home,
		uuid: uuid,
	}
	ct.nextPID.Store(910000)
	prev := openCursorACPTransport
	openCursorACPTransport = ct.open
	t.Cleanup(func() {
		openCursorACPTransport = prev
		ct.wg.Wait()
	})
	return ct
}

func (ct *controlledACPTransport) open(ctx context.Context, cwd, _ string, _ map[string]string) (cursorACPTransport, error) {
	ct.mu.Lock()
	ct.spawns++
	spawnIdx := ct.spawns
	ct.mu.Unlock()

	pid := int(ct.nextPID.Add(1))
	srvInR, cliInW := io.Pipe()
	cliOutR, srvOutW := io.Pipe()
	done := make(chan struct{})
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopPipes := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = srvInR.Close()
			_ = cliInW.Close()
			_ = srvOutW.Close()
		})
	}

	ct.wg.Add(1)
	go func() {
		defer ct.wg.Done()
		defer close(done)
		defer stopPipes()
		ct.serve(ctx, stopCh, spawnIdx, cwd, srvInR, srvOutW, stopPipes)
	}()

	return cursorACPTransport{
		stdin:  cliInW,
		stdout: cliOutR,
		stderr: bytes.NewReader(nil),
		pid:    pid,
		wait: func() error {
			<-done
			if ct.onWait != nil {
				ct.onWait(spawnIdx, stopCh)
			}
			return nil
		},
		stop: func(_ bool) {
			stopPipes()
		},
	}, nil
}

func (ct *controlledACPTransport) serve(_ context.Context, stopCh <-chan struct{}, spawnIdx int, _ string, in io.Reader, out io.Writer, abort func()) {
	enc := json.NewEncoder(out)
	var writeMu sync.Mutex
	send := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = enc.Encode(v)
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var msg acpRPCMessage
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			continue
		}
		replyOK := func(res any) {
			raw, _ := json.Marshal(res)
			send(acpRPCMessage{JSONRPC: "2.0", ID: msg.ID, Result: raw})
		}
		switch msg.Method {
		case "initialize":
			replyOK(map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "cursor-agent", "version": "test"},
			})
		case "session/new":
			_ = os.MkdirAll(filepath.Join(cursorACPSessionsRoot(ct.home), ct.uuid), 0o755)
			replyOK(map[string]any{
				"sessionId": ct.uuid,
				"modes":     map[string]any{"currentModeId": "agent"},
			})
		case "session/load":
			if ct.onLoad != nil {
				if err := ct.onLoad(spawnIdx); err != nil {
					send(acpRPCMessage{
						JSONRPC: "2.0",
						ID:      msg.ID,
						Error:   &acpRPCError{Code: -32000, Message: err.Error()},
					})
					continue
				}
			}
			replyOK(map[string]any{
				"modes": map[string]any{"currentModeId": "agent"},
			})
		case "session/set_mode":
			replyOK(map[string]any{})
		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			var text string
			for _, b := range p.Prompt {
				if b.Type == "text" {
					text += b.Text
				}
			}
			ct.mu.Lock()
			ct.activePrompts++
			if ct.activePrompts > ct.maxConcurrentPrompts {
				ct.maxConcurrentPrompts = ct.activePrompts
			}
			ct.promptTexts = append(ct.promptTexts, text)
			ct.mu.Unlock()

			shouldReply := true
			if ct.onPrompt != nil {
				shouldReply = ct.onPrompt(spawnIdx, text, abort, stopCh)
			}

			ct.mu.Lock()
			ct.activePrompts--
			ct.mu.Unlock()

			if !shouldReply {
				return
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "reply:" + text},
					},
				},
			})
			replyOK(map[string]any{"stopReason": "end_turn"})
		}
	}
}

// Regression test: if the cursor-agent acp worker exits unexpectedly during a
// turn while follow-up prompts are queued, onProcExit must not clear s.busy
// before runTurnLoop drains s.queued; otherwise subsequent sends start a
// concurrent runTurnLoop and idle reclaim can kill the active respawned worker.
func TestCursorACPProcExitPreservesBusyWhileDrainingQueue(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(home, ".cursor"))

	turn1Entered := make(chan struct{})
	crashTurn1 := make(chan struct{})
	turn2Entered := make(chan struct{})
	releaseTurn2 := make(chan struct{})
	var releaseTurn2Once sync.Once
	unlockTurn2 := func() { releaseTurn2Once.Do(func() { close(releaseTurn2) }) }
	var crashTurn1Once sync.Once
	triggerCrash := func() { crashTurn1Once.Do(func() { close(crashTurn1) }) }

	ct := newControlledACPTransport(t, home, "11111111-2222-4333-8444-555555555581")
	ct.onPrompt = func(spawnIdx int, text string, abort func(), stopCh <-chan struct{}) bool {
		switch {
		case spawnIdx == 1 && strings.Contains(text, "turn-1"):
			close(turn1Entered)
			select {
			case <-crashTurn1:
			case <-stopCh:
				return false
			}
			abort()
			return false
		case strings.Contains(text, "turn-2"):
			close(turn2Entered)
			select {
			case <-releaseTurn2:
				return true
			case <-stopCh:
				return false
			}
		default:
			return true
		}
	}

	h := startACPBridgeHarness(t, home, nil, nil)
	t.Cleanup(unlockTurn2)
	t.Cleanup(triggerCrash)
	sid := startFakeCursorACPSession(t, h, workDir, proto.ModeBypass)

	// Start turn-1.
	raw1, err := h.call("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-1",
	})
	if err != nil {
		t.Fatalf("session.send(turn-1): %v", err)
	}
	var res1 struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(raw1, &res1); err != nil || res1.Queued {
		t.Fatalf("turn-1 send reply = %s, want queued=false", string(raw1))
	}

	select {
	case <-turn1Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn-1 to reach worker")
	}

	// Queue turn-2 while turn-1 is running.
	raw2, err := h.call("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-2",
	})
	if err != nil {
		t.Fatalf("session.send(turn-2): %v", err)
	}
	var res2 struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(raw2, &res2); err != nil || !res2.Queued {
		t.Fatalf("turn-2 send reply = %s, want queued=true", string(raw2))
	}

	// Crash worker 1 mid-turn-1; runTurnLoop should respawn worker 2 for turn-2.
	triggerCrash()

	select {
	case <-turn2Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for respawned worker to start turn-2")
	}

	// While turn-2 is actively running, turn-3 must be queued (not start a second
	// concurrent runTurnLoop) and reclaimIfIdle must not tear down worker 2.
	raw3, err := h.call("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-3",
	})
	if err != nil {
		t.Fatalf("session.send(turn-3): %v", err)
	}
	var res3 struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(raw3, &res3); err != nil || !res3.Queued {
		t.Fatalf("turn-3 during queued turn-2 after crash: reply = %s, want queued=true", string(raw3))
	}

	h.bridge.mu.Lock()
	sess := h.bridge.sessions[sid]
	h.bridge.mu.Unlock()
	if sess == nil {
		t.Fatalf("session %s missing from bridge", sid)
	}
	h.bridge.reclaimIfIdle(sess)
	sess.mu.Lock()
	procDuringTurn2 := sess.proc
	busyDuringTurn2 := sess.busy
	sess.mu.Unlock()
	if !busyDuringTurn2 {
		t.Fatal("expected sess.busy == true while turn-2 is running")
	}
	if procDuringTurn2 == nil || !procDuringTurn2.Alive() {
		t.Fatal("reclaimIfIdle killed active worker while turn-2 was running")
	}

	unlockTurn2()

	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		ct.mu.Lock()
		defer ct.mu.Unlock()
		return slices.Equal(ct.promptTexts, []string{"turn-1", "turn-2", "turn-3"}) && ct.activePrompts == 0
	})
	waitBridgeSessionIdle(t, h, sid)

	ct.mu.Lock()
	maxConc := ct.maxConcurrentPrompts
	ct.mu.Unlock()
	if maxConc != 1 {
		t.Fatalf("max concurrent session/prompt calls = %d, want 1", maxConc)
	}
}

// Regression test: when ensureLoaded fails session/load on a respawned worker
// and closes that detached proc while runTurnLoop still has queued prompts,
// the detached proc's onProcExit must not clear s.busy before the remaining
// queued prompt runs.
func TestCursorACPDetachedLoadFailureProcExitDoesNotClearBusy(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(home, ".cursor"))

	turn1Entered := make(chan struct{})
	crashTurn1 := make(chan struct{})
	var crashTurn1Once sync.Once
	triggerCrash := func() { crashTurn1Once.Do(func() { close(crashTurn1) }) }

	turn3Entered := make(chan struct{})
	releaseTurn3 := make(chan struct{})
	var releaseTurn3Once sync.Once
	unlockTurn3 := func() { releaseTurn3Once.Do(func() { close(releaseTurn3) }) }

	ct := newControlledACPTransport(t, home, "11111111-2222-4333-8444-555555555582")
	ct.onLoad = func(spawnIdx int) error {
		if spawnIdx == 2 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	ct.onPrompt = func(spawnIdx int, text string, abort func(), stopCh <-chan struct{}) bool {
		switch {
		case spawnIdx == 1 && strings.Contains(text, "turn-1"):
			close(turn1Entered)
			select {
			case <-crashTurn1:
			case <-stopCh:
				return false
			}
			abort()
			return false
		case strings.Contains(text, "turn-3"):
			close(turn3Entered)
			select {
			case <-releaseTurn3:
				return true
			case <-stopCh:
				return false
			}
		default:
			return true
		}
	}

	h := startACPBridgeHarness(t, home, nil, nil)
	t.Cleanup(unlockTurn3)
	t.Cleanup(triggerCrash)

	sid := startFakeCursorACPSession(t, h, workDir, proto.ModeBypass)

	// Start turn-1 on worker 1.
	if _, err := h.call("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-1",
	}); err != nil {
		t.Fatalf("session.send(turn-1): %v", err)
	}
	select {
	case <-turn1Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn-1")
	}

	// Queue turn-2 (whose worker-2 session/load will fail) and turn-3.
	for _, txt := range []string{"turn-2", "turn-3"} {
		raw, err := h.call("session.send", map[string]any{
			"session_id": sid,
			"text":       txt,
		})
		if err != nil {
			t.Fatalf("session.send(%s): %v", txt, err)
		}
		var res struct {
			Queued bool `json:"queued"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || !res.Queued {
			t.Fatalf("session.send(%s) reply = %s, want queued=true", txt, string(raw))
		}
	}

	// Crash worker 1: turn-2 attempts worker 2 (session/load fails -> detached proc.Close()),
	// then runTurnLoop drains turn-3 on worker 3.
	triggerCrash()

	select {
	case <-turn3Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn-3 on worker 3")
	}

	// turn-4 arriving during turn-3 must be queued, not start a second concurrent runTurnLoop.
	raw4, err := h.call("session.send", map[string]any{
		"session_id": sid,
		"text":       "turn-4",
	})
	if err != nil {
		t.Fatalf("session.send(turn-4): %v", err)
	}
	var res4 struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(raw4, &res4); err != nil || !res4.Queued {
		t.Fatalf("turn-4 during turn-3 after failed session/load: reply = %s, want queued=true", string(raw4))
	}

	unlockTurn3()

	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		ct.mu.Lock()
		defer ct.mu.Unlock()
		return slices.Equal(ct.promptTexts, []string{"turn-1", "turn-3", "turn-4"}) && ct.activePrompts == 0
	})
	waitBridgeSessionIdle(t, h, sid)

	ct.mu.Lock()
	maxConc := ct.maxConcurrentPrompts
	ct.mu.Unlock()
	if maxConc != 1 {
		t.Fatalf("max concurrent session/prompt calls = %d, want 1", maxConc)
	}
}

// Regression test: a delayed onProcExit callback from a replaced subprocess must
// not clear the active replacement worker's proc handle, root PID, or busy state.
func TestCursorACPStaleProcExitIgnoresReplacedWorker(t *testing.T) {
	b := newCursorBridgeForTest(t.TempDir(), nil)
	oldProc := &cursorACPProc{pid: 1001, done: make(chan struct{})}
	liveProc := &cursorACPProc{pid: 1002, done: make(chan struct{})}
	s := newCursorSessionForTest("cursor-cli-stale-proc-test", "stale-proc-test", proto.StatusWorking, false, liveProc)
	s.assistantRootPID = liveProc.pid
	s.acpMode = "agent"
	s.busy = true

	b.onProcExit(s, oldProc, io.EOF)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != liveProc {
		t.Fatalf("s.proc = %p, want liveProc %p", s.proc, liveProc)
	}
	if s.assistantRootPID != liveProc.pid {
		t.Fatalf("s.assistantRootPID = %d, want %d", s.assistantRootPID, liveProc.pid)
	}
	if s.acpMode != "agent" {
		t.Fatalf("s.acpMode = %q, want %q", s.acpMode, "agent")
	}
	if !s.busy || s.status != proto.StatusWorking {
		t.Fatalf("s.busy=%v s.status=%q, want busy=true status=working", s.busy, s.status)
	}
}
