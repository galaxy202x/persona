package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func waitForTaskPredicate(t *testing.T, r *hubRunner, devID, taskID string, timeout time.Duration, pred func(remoteTask) bool) remoteTask {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		cur, ok := r.get(devID, taskID)
		if !ok {
			t.Fatalf("task %s disappeared", taskID)
		}
		if pred(cur) {
			return cur
		}
		cur, ok, err := r.wait(ctx, devID, taskID, 2)
		if err != nil || !ok {
			t.Fatalf("wait for %s failed: ok=%t err=%v", taskID, ok, err)
		}
		if pred(cur) {
			return cur
		}
	}
}

func TestHubRunnerIdempotencyConcurrentAndCrossDevice(t *testing.T) {
	t.Run("concurrent duplicate request_id runs at most once", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		var sessionStarts atomic.Int32
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.ClearFlags {
					sessionStarts.Add(1)
				}
				return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400, UIHash: 1,
					Elements: []screenElement{{Ref: "@e1", Name: "OK", Clickable: true}},
				}), nil
			}
			return okCallResult(p, map[string]any{}), nil
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			v := true
			return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "done", Verified: &v})}, nil
		}

		r := newHubRunner()
		bridge := newPhoneControlBridge(hub)
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}
		reqID := "11111111-2222-4333-8444-555555555555"

		const workers = 16
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]remoteTask, workers)
		errs := make([]error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startGate
				results[idx], errs[idx] = r.startWithOriginAndMaxStepsWithProof(dev, hub, bridge, "same goal", "", reqID, "", 0, "", "", nil)
			}(i)
		}
		close(startGate)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("worker %d unexpected error: %v", i, err)
			}
			if results[i].TaskID != reqID {
				t.Fatalf("worker %d got taskID=%q, want %q", i, results[i].TaskID, reqID)
			}
		}

		waitForTaskPredicate(t, r, dev.id, reqID, 5*time.Second, func(cur remoteTask) bool {
			return isTerminalStatus(cur.Status)
		})

		r.mu.RLock()
		orderCount := 0
		for _, id := range r.order {
			if id == reqID {
				orderCount++
			}
		}
		r.mu.RUnlock()
		if orderCount != 1 {
			t.Fatalf("expected exactly 1 entry in r.order for %s, got %d", reqID, orderCount)
		}
		if got := sessionStarts.Load(); got != 1 {
			t.Fatalf("expected exactly 1 runLoop start for concurrent duplicate request_id, got %d", got)
		}
	})

	t.Run("cross-device duplicate request_id must not overwrite active task", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(
			sampleDevice("dev_a", "Phone A", "MA", true, true),
			sampleDevice("dev_b", "Phone B", "MB", false, true),
		)
		blockObserve := make(chan struct{})
		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpObserve {
				select {
				case <-blockObserve:
				case <-ctx.Done():
					return wire.DeviceRelayCallResult{}, ctx.Err()
				}
			}
			return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
		}
		r := newHubRunner()
		bridge := newPhoneControlBridge(hub)
		devA := deviceEntry{id: "dev_a", name: "Phone A", online: true, enabled: true, ready: true}
		devB := deviceEntry{id: "dev_b", name: "Phone B", online: true, enabled: true, ready: true}
		reqID := "22222222-2222-4333-8444-555555555555"

		if _, err := r.start(devA, hub, bridge, "goal A", "", reqID, nil); err != nil {
			t.Fatalf("start on devA failed: %v", err)
		}
		defer func() {
			close(blockObserve)
			_, _, _ = r.cancel(devA.id, reqID)
		}()

		if _, err := r.start(devB, hub, bridge, "goal B", "", reqID, nil); !errors.Is(err, errConflict) {
			t.Fatalf("expected errConflict when reusing request_id on another device, got %v", err)
		}
		if mt := r.find(devA.id, reqID); mt == nil {
			t.Fatal("devA's active task was overwritten or lost from runner")
		}
	})
}

func TestHubRunnerTerminalMonotonicityAndAnswerRace(t *testing.T) {
	t.Run("cancel during ModelComplete must not be overwritten by finish", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400, UIHash: 1,
					Elements: []screenElement{{Ref: "@e1", Name: "OK", Clickable: true}},
				}), nil
			default:
				return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
			}
		}

		r := newHubRunner()
		bridge := newPhoneControlBridge(hub)
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}
		modelEntered := make(chan struct{})
		releaseModel := make(chan struct{})

		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			close(modelEntered)
			<-releaseModel
			v := true
			return wire.ModelCompleteResult{
				Model: "m",
				JSON:  mustJSON(hubPlannedAction{Action: "finish", Answer: "late finish", Verified: &v}),
			}, nil
		}

		started, err := r.startWithOrigin(dev, hub, bridge, "test cancel vs finish", "", "", "conv-origin", nil)
		if err != nil {
			t.Fatalf("start: %v", err)
		}

		<-modelEntered
		res, ok, err := r.cancel(dev.id, started.TaskID)
		if err != nil || !ok || !res.Accepted {
			t.Fatalf("cancel failed: res=%+v ok=%t err=%v", res, ok, err)
		}
		close(releaseModel)

		sem := r.deviceSem(dev.id)
		select {
		case sem <- struct{}{}:
			<-sem
		case <-time.After(3 * time.Second):
			t.Fatal("runLoop did not exit after cancel")
		}

		cur, ok := r.get(dev.id, started.TaskID)
		if !ok {
			t.Fatal("task disappeared")
		}
		if cur.Status != "cancelled" {
			t.Fatalf("terminal state monotonicity violated: cancelled task was overwritten to %q", cur.Status)
		}
	})

	t.Run("duplicate answer before status flips to running must not leak into next ask_user", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		obs2Started := make(chan struct{})
		releaseObs2 := make(chan struct{})
		var obsCount atomic.Int32

		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				n := obsCount.Add(1)
				if n == 2 {
					close(obs2Started)
					select {
					case <-releaseObs2:
					case <-ctx.Done():
						return wire.DeviceRelayCallResult{}, ctx.Err()
					}
				}
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400, UIHash: int64(n),
					Elements: []screenElement{
						{Ref: "@e1", Name: "OK", Clickable: true, CenterY: 500},
						{Ref: "@e2", Name: "Title", CenterY: 600},
						{Ref: "@e3", Name: "Detail", CenterY: 700},
						{Ref: "@e4", Name: "Item A", Clickable: true, CenterY: 800},
						{Ref: "@e5", Name: "Item B", Clickable: true, CenterY: 900},
					},
				}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{Status: "ready", Ready: true}), nil
			default:
				return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
			}
		}

		var modelStep atomic.Int32
		var secondAnswerSeen atomic.Value
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			switch modelStep.Add(1) {
			case 1:
				return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "ask_user", Question: "Q1?"})}, nil
			case 2:
				return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "ask_user", Question: "Q2?"})}, nil
			default:
				last := p.Messages[len(p.Messages)-1].Content
				secondAnswerSeen.Store(last)
				v := true
				return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "done", Verified: &v})}, nil
			}
		}

		r := newHubRunner()
		r.overlayPollMs = 50 * time.Millisecond
		bridge := newPhoneControlBridge(hub)
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}

		task, err := r.start(dev, hub, bridge, "two questions", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _, _ = r.cancel(dev.id, task.TaskID)
		}()

		waitForTaskPredicate(t, r, dev.id, task.TaskID, 3*time.Second, func(cur remoteTask) bool {
			return cur.Status == "waiting_for_answer"
		})

		ans1, ok, err := r.answer(dev.id, task.TaskID, "A1")
		if err != nil || !ok || !ans1.Accepted {
			t.Fatalf("first answer failed: %+v ok=%t err=%v", ans1, ok, err)
		}

		if ans2, _, err2 := r.answer(dev.id, task.TaskID, "STALE_A2"); err2 == nil && ans2.Accepted {
			close(releaseObs2)
			t.Fatal("duplicate answer for Q1 was accepted and could poison Q2")
		}

		<-obs2Started
		close(releaseObs2)

		curQ2 := waitForTaskPredicate(t, r, dev.id, task.TaskID, 3*time.Second, func(cur remoteTask) bool {
			return (cur.Status == "waiting_for_answer" && cur.Question == "Q2?") || isTerminalStatus(cur.Status)
		})
		if isTerminalStatus(curQ2.Status) {
			t.Fatalf("task terminated early instead of waiting for Q2 (stale answer leaked): %+v", curQ2)
		}
		if _, _, err := r.answer(dev.id, task.TaskID, "REAL_A2"); err != nil {
			t.Fatalf("answering Q2 failed: %v", err)
		}
		waitForTaskPredicate(t, r, dev.id, task.TaskID, 3*time.Second, func(cur remoteTask) bool {
			return cur.Status == "done"
		})
		if got, _ := secondAnswerSeen.Load().(string); !strings.Contains(got, "REAL_A2") {
			t.Fatalf("expected Q2 to receive REAL_A2, got prompt: %s", got)
		}
	})
}

func TestHubRunnerExitsOnErrClosedAndInitCtxCancel(t *testing.T) {
	t.Run("paused waitPhoneResume exits promptly on ext.ErrClosed", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		var sessionCalls atomic.Int32
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID:     "s1",
					TopPackage:     "com.example.app",
					Width:          1080,
					Height:         2400,
					OverlayControl: overlayControlState{Paused: true},
				}), nil
			case phoneControlOpSession:
				if sessionCalls.Add(1) >= 3 {
					return wire.DeviceRelayCallResult{}, ext.ErrClosed
				}
				return okCallResult(p, screenSessionResponse{TaskID: "t", OverlayControl: overlayControlState{Paused: true}}), nil
			}
			return okCallResult(p, map[string]any{}), nil
		}

		r := newHubRunner()
		r.overlayPollMs = 5 * time.Millisecond
		bridge := newPhoneControlBridge(hub)
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}

		task, err := r.start(dev, hub, bridge, "paused then hub closed", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.cancel(dev.id, task.TaskID)

		cur := waitForTaskPredicate(t, r, dev.id, task.TaskID, 2*time.Second, func(st remoteTask) bool {
			return isTerminalStatus(st.Status)
		})
		if cur.Status != "failed" {
			t.Fatalf("expected failed on ext.ErrClosed, got %q", cur.Status)
		}
	})

	t.Run("init context cancellation terminates running task", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		inAskUser := make(chan struct{})
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400,
					Elements: []screenElement{{Ref: "@e1", Name: "OK", Clickable: true}},
				}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{Status: "ready", Ready: true}), nil
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.Status == "waiting_for_answer" {
					select {
					case <-inAskUser:
					default:
						close(inAskUser)
					}
				}
				return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
			}
			return okCallResult(p, map[string]any{}), nil
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "ask_user", Question: "waiting?"})}, nil
		}

		initCtx, cancelInit := context.WithCancel(context.Background())
		a := newApp()
		a.runner.overlayPollMs = 20 * time.Millisecond
		if _, err := a.initWithHub(initCtx, testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatal(err)
		}
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}
		task, err := a.runner.start(dev, hub, a.bridge, "wait until shutdown", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}

		<-inAskUser
		cancelInit()

		sem := a.runner.deviceSem(dev.id)
		select {
		case sem <- struct{}{}:
			<-sem
		case <-time.After(2 * time.Second):
			_, _, _ = a.runner.cancel(dev.id, task.TaskID)
			t.Fatal("task goroutine leaked after init context cancellation")
		}
	})
}

func TestPasteAmbiguityGuardSensitiveFieldsAndSecretScrub(t *testing.T) {
	t.Run("runLoop must not bypass paste multi-focus ambiguity via normalizeActionParams", func(t *testing.T) {
		setVisualTestDelays(t)
		hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_paste", "PastePhone", "PX1"))
		var pasteRPCs atomic.Int32
		var modelCalls atomic.Int32
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				ime := true
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "snap_ambig", TopPackage: "com.example.app", UIHash: 1,
					ImeVisible: &ime, Width: 1080, Height: 2400,
					Elements: []screenElement{
						{Ref: "@e1", Name: "Notes", Focused: true, Editable: true},
						{Ref: "@e2", Name: "Password", Focused: true, Editable: false, Secret: true},
					},
				}), nil
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
			case phoneControlOpAction:
				var req screenActionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.Action == "paste" {
					pasteRPCs.Add(1)
				}
				return okCallResult(p, screenActionResponse{OK: true}), nil
			}
			return okCallResult(p, map[string]any{}), nil
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			if modelCalls.Add(1) == 1 {
				return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "paste", Narration: "paste without ref"})}, nil
			}
			v := true
			return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "stopped", Verified: &v})}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 10 * time.Millisecond
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatal(err)
		}
		dev := deviceEntry{id: "dev_paste", name: "PastePhone", online: true, enabled: true, ready: true, capabilities: []string{"safe_paste", "action"}}
		proof := clipboardSHA256Hex("hello world")
		task, err := a.runner.startWithVerifiedClipboard(dev, hub, a.bridge, "paste test", "", "", "", 0, proof, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer a.runner.cancel(dev.id, task.TaskID)
		waitUntilContains(t, a, task.TaskID, "[done]")

		if pasteRPCs.Load() != 0 {
			t.Fatalf("paste bypassed multi-focus ambiguity check and dispatched %d RPC(s)", pasteRPCs.Load())
		}
	})

	t.Run("sensitive field detection covers standalone PIN, passcode, pwd, CVV without false positives", func(t *testing.T) {
		for _, el := range []screenElement{
			{Name: "Enter PIN"},
			{Placeholder: "Passcode"},
			{ResourceID: "input_pwd"},
			{ResourceID: "card_cvv"},
			{Name: "安全码"},
			{Role: "PasswordEditText"},
			{States: []string{"password"}},
		} {
			if !pasteElementSensitive(el) {
				t.Errorf("pasteElementSensitive missed sensitive element %+v", el)
			}
			if !targetElementIsSecret("@e1", []screenElement{{
				Ref: "@e1", Name: el.Name, Placeholder: el.Placeholder, ResourceID: el.ResourceID, Role: el.Role, States: el.States, Secret: el.Secret,
			}}) {
				t.Errorf("targetElementIsSecret missed sensitive element %+v", el)
			}
		}
		for _, safe := range []screenElement{
			{Name: "Shopping notes"},
			{Placeholder: "Share your opinion"},
			{ResourceID: "spin_selector"},
			{Name: "商品描述"},
		} {
			if pasteElementSensitive(safe) {
				t.Errorf("pasteElementSensitive falsely flagged safe element %+v", safe)
			}
		}
	})

	t.Run("ask_user options and redacted history scrub secrets", func(t *testing.T) {
		setVisualTestDelays(t)
		const secretOTP = "884422"
		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400,
					OtpAllowed: true,
					Otp:        &screenOtpInfo{Available: true, OtpID: "otp1", Code: secretOTP},
					Elements:   []screenElement{{Ref: "@e1", Name: "OK", Clickable: true}},
				}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{Status: "ready", Ready: true}), nil
			default:
				return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
			}
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{
				Model: "m",
				JSON: mustJSON(hubPlannedAction{
					Action:   "ask_user",
					Question: "Confirm " + secretOTP + "?",
					Options:  []string{"Use " + secretOTP, "Cancel"},
				}),
			}, nil
		}

		r := newHubRunner()
		r.overlayPollMs = 20 * time.Millisecond
		bridge := newPhoneControlBridge(hub)
		dev := deviceEntry{id: "dev_1", name: "Phone 1", online: true, enabled: true, ready: true}
		task, err := r.start(dev, hub, bridge, "otp check", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.cancel(dev.id, task.TaskID)

		cur := waitForTaskPredicate(t, r, dev.id, task.TaskID, 3*time.Second, func(st remoteTask) bool {
			return st.Status == "waiting_for_answer"
		})
		if strings.Contains(cur.Question, secretOTP) || strings.Contains(strings.Join(cur.Options, " "), secretOTP) {
			t.Fatalf("ask_user leaked secret in question/options: q=%q opts=%v", cur.Question, cur.Options)
		}

		hist := formatRedactedHistoryAction("read_verification_code", map[string]any{"app_hint": "code " + secretOTP}, "read", screenObserveResponse{}, func(s string) string {
			return scrubSecrets(s, []string{secretOTP})
		})
		if strings.Contains(hist, secretOTP) {
			t.Fatalf("formatRedactedHistoryAction leaked secret: %s", hist)
		}
	})
}

func TestHubRunnerTrimRetainsActiveTaskAndIdempotency(t *testing.T) {
	r := newHubRunner()
	activeID := "11111111-1111-4111-8111-111111111111"
	active := &hubManagedTask{
		deviceID: "dev_1",
		task:     remoteTask{TaskID: activeID, Status: "running", RunID: "hr_active"},
		notifyCh: make(chan struct{}),
	}
	r.mu.Lock()
	r.tasks[activeID] = active
	r.order = append([]string{activeID}, r.order...)
	for i := 0; i < hubMaxStoredTasks+5; i++ {
		id := fmt.Sprintf("22222222-2222-4222-8222-%012d", i)
		doneTask := &hubManagedTask{
			deviceID: "dev_1",
			task:     remoteTask{TaskID: id, Status: "done", Answer: "ok", RunID: fmt.Sprintf("hr_%d", i)},
			notifyCh: make(chan struct{}),
		}
		r.tasks[id] = doneTask
		r.order = append([]string{id}, r.order...)
		r.idempotency["dev_1:"+id] = hubIdemEntry{taskID: id, deviceID: "dev_1", signature: "sig"}
	}
	r.trimLocked()
	_, activeStillInMap := r.tasks[activeID]
	activeInOrder := false
	for _, id := range r.order {
		if id == activeID {
			activeInOrder = true
			break
		}
	}
	r.mu.Unlock()
	if !activeStillInMap || !activeInOrder {
		t.Fatalf("trimLocked dropped active non-terminal task: inMap=%t inOrder=%t", activeStillInMap, activeInOrder)
	}
}

// TestHubRunnerConcurrentStateMachineProperty is a bounded, deterministic-seed
// concurrent property test with anti-vacuity gates exercising the hubRunner
// task FSM, writeStore 3-phase commit, and app device-cache generation fencing
// under randomized concurrent interleavings.
func TestHubRunnerConcurrentStateMachineProperty(t *testing.T) {
	setVisualTestDelays(t)
	const (
		seed         = uint64(0x50686f6e6546534d)
		runnerRounds = 20
		storeOps     = 64
		cacheRounds  = 24
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

	var (
		idemDedupHits      atomic.Int32
		paramConflictHits  atomic.Int32
		crossDevHits       atomic.Int32
		answerAcceptedHits atomic.Int32
		answerRejectedHits atomic.Int32
		steerAcceptedHits  atomic.Int32
		steerRejectedHits  atomic.Int32
		cancelHits         atomic.Int32
		doneHits           atomic.Int32
	)

	devA := sampleDevice("dev_prop_a", "PropPhone A", "PA1", true, true)
	devB := sampleDevice("dev_prop_b", "PropPhone B", "PB1", false, true)
	entryA := deviceEntry{id: "dev_prop_a", name: "PropPhone A", online: true, enabled: true, ready: true}
	entryB := deviceEntry{id: "dev_prop_b", name: "PropPhone B", online: true, enabled: true, ready: true}

	for round := 0; round < runnerRounds; round++ {
		askFirst := round%2 == 0
		cancelRace := round%3 == 0

		hub := newFakeDeviceRelayHub(devA, devB)
		var sessionStarts atomic.Int32
		var modelStep atomic.Int32
		modelInFinish := make(chan struct{})
		releaseFinish := make(chan struct{})
		var closeModelInFinish sync.Once

		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.ClearFlags {
					sessionStarts.Add(1)
				}
				return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400, UIHash: int64(round + 1),
					Elements: []screenElement{
						{Ref: "@e1", Name: "OK", Clickable: true, CenterY: 500},
						{Ref: "@e2", Name: "Title", CenterY: 600},
						{Ref: "@e3", Name: "Detail", CenterY: 700},
						{Ref: "@e4", Name: "Item A", Clickable: true, CenterY: 800},
						{Ref: "@e5", Name: "Item B", Clickable: true, CenterY: 900},
					},
				}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{Status: "ready", Ready: true}), nil
			}
			return okCallResult(p, map[string]any{}), nil
		}

		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			step := modelStep.Add(1)
			if askFirst && step == 1 {
				return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "ask_user", Question: "Q?"})}, nil
			}
			if cancelRace {
				closeModelInFinish.Do(func() { close(modelInFinish) })
				<-releaseFinish
			}
			v := true
			return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "ok", Verified: &v})}, nil
		}

		initCtx, cancelInit := context.WithCancel(context.Background())
		r := newHubRunner()
		r.setBaseContext(initCtx)
		r.overlayPollMs = 5 * time.Millisecond
		bridge := newPhoneControlBridge(hub)

		reqID := fmt.Sprintf("33333333-3333-4333-8333-%012d", round)
		goal := fmt.Sprintf("prop-goal-%d", round)

		const startWorkers = 6
		startGate := make(chan struct{})
		var startWG sync.WaitGroup
		var okStarts atomic.Int32
		for w := 0; w < startWorkers; w++ {
			startWG.Add(1)
			kind := w
			go func() {
				defer startWG.Done()
				<-startGate
				switch {
				case kind < 4:
					if task, err := r.start(entryA, hub, bridge, goal, "", reqID, nil); err == nil {
						if task.TaskID != reqID {
							t.Errorf("round %d: got taskID=%q want %q", round, task.TaskID, reqID)
						}
						if okStarts.Add(1) > 1 {
							idemDedupHits.Add(1)
						}
					} else if errors.Is(err, errConflict) {
						paramConflictHits.Add(1)
					} else {
						t.Errorf("round %d: unexpected start err: %v", round, err)
					}
				case kind == 4:
					if _, err := r.start(entryA, hub, bridge, goal+"-conflict", "", reqID, nil); errors.Is(err, errConflict) {
						paramConflictHits.Add(1)
					}
				default:
					if _, err := r.start(entryB, hub, bridge, goal, "", reqID, nil); errors.Is(err, errConflict) {
						crossDevHits.Add(1)
					}
				}
			}()
		}
		close(startGate)
		startWG.Wait()

		owner := entryA
		if r.find(entryA.id, reqID) == nil {
			owner = entryB
		}

		if askFirst {
			st := waitForTaskPredicate(t, r, owner.id, reqID, 3*time.Second, func(cur remoteTask) bool {
				return cur.Status == "waiting_for_answer" || isTerminalStatus(cur.Status)
			})
			if st.Status == "waiting_for_answer" {
				ansGate := make(chan struct{})
				var ansWG sync.WaitGroup
				var acceptedInRound atomic.Int32
				for k := 0; k < 4; k++ {
					ansWG.Add(1)
					txt := fmt.Sprintf("ans-%d-%d", round, k)
					go func() {
						defer ansWG.Done()
						<-ansGate
						res, ok, err := r.answer(owner.id, reqID, txt)
						if err == nil && ok && res.Accepted {
							acceptedInRound.Add(1)
							answerAcceptedHits.Add(1)
						} else if err != nil {
							answerRejectedHits.Add(1)
						}
					}()
				}
				close(ansGate)
				ansWG.Wait()
				if got := acceptedInRound.Load(); got != 1 {
					t.Fatalf("round %d: expected exactly 1 accepted answer for single ask_user, got %d", round, got)
				}
			}
		}

		if res, ok, err := r.steer(owner.id, reqID, fmt.Sprintf("steer-%d", rng.IntN(100))); err == nil && ok && res.Accepted {
			steerAcceptedHits.Add(1)
		} else {
			steerRejectedHits.Add(1)
		}

		wantCancelled := false
		if cancelRace {
			select {
			case <-modelInFinish:
				res, ok, err := r.cancel(owner.id, reqID)
				if err == nil && ok && res.Accepted {
					wantCancelled = true
					cancelHits.Add(1)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("round %d: timed out waiting for modelInFinish", round)
			}
			close(releaseFinish)
		}

		sem := r.deviceSem(owner.id)
		select {
		case sem <- struct{}{}:
			<-sem
		case <-time.After(3 * time.Second):
			cancelInit()
			t.Fatalf("round %d: runLoop did not exit", round)
		}

		finalSnap, ok := r.get(owner.id, reqID)
		if !ok {
			t.Fatalf("round %d: task missing at end", round)
		}
		if !isTerminalStatus(finalSnap.Status) {
			t.Fatalf("round %d: task not terminal after runLoop exit: %q", round, finalSnap.Status)
		}
		if wantCancelled && finalSnap.Status != "cancelled" {
			t.Fatalf("round %d: terminal monotonicity broken: wanted cancelled, got %q", round, finalSnap.Status)
		}
		if finalSnap.Status == "done" {
			doneHits.Add(1)
		}

		if _, _, err := r.answer(owner.id, reqID, "late"); err == nil {
			t.Fatalf("round %d: terminal task accepted answer", round)
		} else {
			answerRejectedHits.Add(1)
		}
		if _, _, err := r.steer(owner.id, reqID, "late"); err == nil {
			t.Fatalf("round %d: terminal task accepted steer", round)
		} else {
			steerRejectedHits.Add(1)
		}
		afterSnap, _ := r.get(owner.id, reqID)
		if afterSnap.Status != finalSnap.Status {
			t.Fatalf("round %d: terminal state mutated from %q to %q", round, finalSnap.Status, afterSnap.Status)
		}
		if starts := sessionStarts.Load(); starts != 1 {
			t.Fatalf("round %d: expected exactly 1 runLoop start for %s, got %d", round, reqID, starts)
		}
		cancelInit()
	}

	// Deterministic running steer check.
	{
		hub := newFakeDeviceRelayHub(devA)
		inModel := make(chan struct{})
		releaseModel := make(chan struct{})
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			if payload.Op == phoneControlOpObserve {
				return okCallResult(p, screenObserveResponse{SnapshotID: "s1", TopPackage: "com.example.app", Width: 1080, Height: 2400}), nil
			}
			return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			close(inModel)
			<-releaseModel
			v := true
			return wire.ModelCompleteResult{Model: "m", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "ok", Verified: &v})}, nil
		}
		r := newHubRunner()
		bridge := newPhoneControlBridge(hub)
		task, err := r.start(entryA, hub, bridge, "steer-target", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		<-inModel
		if res, ok, err := r.steer(entryA.id, task.TaskID, "adjust"); err == nil && ok && res.Accepted {
			steerAcceptedHits.Add(1)
		}
		close(releaseModel)
		waitForTaskPredicate(t, r, entryA.id, task.TaskID, 3*time.Second, func(cur remoteTask) bool {
			return isTerminalStatus(cur.Status)
		})
	}

	// Part 2: writeStore concurrent 3-phase commit property test.
	storeDir := t.TempDir()
	store, err := openWriteStore(storeDir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	const numKeys = 16
	execCounts := make([]atomic.Int32, numKeys)
	var (
		storeDoneReplays  atomic.Int32
		storeKeyConflicts atomic.Int32
		storeRefusals     atomic.Int32
		storeUnknownErrs  atomic.Int32
	)
	var storeWG sync.WaitGroup
	storeGate := make(chan struct{})
	for op := 0; op < storeOps; op++ {
		keyIdx := rng.IntN(numKeys)
		opMode := op % 5
		storeWG.Add(1)
		go func(idx, mode int) {
			defer storeWG.Done()
			<-storeGate
			id := fmt.Sprintf("dev_%d:req_%d", idx%4, idx)
			paramKey := fmt.Sprintf("params-%d", idx)
			if mode == 3 {
				paramKey = fmt.Sprintf("params-conflict-%d", idx)
			}
			out, cerr := store.commit(id, paramKey, func() (string, error) {
				switch mode {
				case 2:
					return "", errInvalidArgument
				case 4:
					return "", errors.New("transient transport drop")
				default:
					execCounts[idx].Add(1)
					return fmt.Sprintf("res-%d", idx), nil
				}
			})
			if cerr == nil {
				if out != fmt.Sprintf("res-%d", idx) {
					t.Errorf("unexpected commit output for %s: %q", id, out)
				}
				if execCounts[idx].Load() == 1 && mode != 0 {
					storeDoneReplays.Add(1)
				}
			} else {
				switch {
				case strings.Contains(cerr.Error(), "different Persona Phone parameters"):
					storeKeyConflicts.Add(1)
				case errors.Is(cerr, errInvalidArgument):
					storeRefusals.Add(1)
				case strings.Contains(cerr.Error(), "unknown outcome"):
					storeUnknownErrs.Add(1)
				}
			}
		}(keyIdx, opMode)
	}
	close(storeGate)
	storeWG.Wait()

	for i := range execCounts {
		if c := execCounts[i].Load(); c > 1 {
			t.Fatalf("writeStore executed side-effect %d times for key %d (at-most-once violated)", c, i)
		}
	}
	if _, err := openWriteStore(storeDir); err != nil {
		t.Fatalf("persisted write-receipts.json corrupted under concurrent commits: %v", err)
	}

	if _, err := store.commit("dev_replay:req_replay", "k-replay", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("replay seed commit failed: %v", err)
	}
	if out, err := store.commit("dev_replay:req_replay", "k-replay", func() (string, error) {
		t.Error("replay must not re-run fn")
		return "", nil
	}); err != nil || out != "ok" {
		t.Fatalf("replay failed: out=%q err=%v", out, err)
	}
	storeDoneReplays.Add(1)

	// Part 3: app.discoverDevices generation-fenced cache invalidation.
	var staleSuppressed atomic.Int32
	for i := 0; i < cacheRounds; i++ {
		inList := make(chan struct{})
		releaseList := make(chan struct{})
		var calls atomic.Int32
		hub := &staleListHub{
			fakeDeviceRelayHub: newFakeDeviceRelayHub(devA),
			onList: func(_ context.Context) (wire.DeviceRelayDevicesResult, error) {
				if calls.Add(1) == 1 {
					close(inList)
					<-releaseList
					return wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{devA}}, nil
				}
				return wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{devB}}, nil
			},
		}
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, derr := a.discoverDevices(context.Background(), false)
			done <- derr
		}()
		<-inList
		if rng.IntN(2) == 0 {
			a.invalidateDeviceCache()
		} else {
			a.recordDevice(string(devA.DeviceID), errDeviceDisconnected)
		}
		close(releaseList)
		if derr := <-done; derr != nil {
			t.Fatalf("cache round %d first discoverDevices: %v", i, derr)
		}
		devs, derr := a.discoverDevices(context.Background(), false)
		if derr != nil {
			t.Fatalf("cache round %d second discoverDevices: %v", i, derr)
		}
		if calls.Load() < 2 || len(devs) != 1 || devs[0].id != string(devB.DeviceID) {
			t.Fatalf("cache round %d served stale pre-invalidation snapshot: calls=%d devs=%+v", i, calls.Load(), devs)
		}
		staleSuppressed.Add(1)
	}

	// Anti-vacuity assertions: every critical transition and guard path must have fired.
	for _, gate := range []struct {
		name string
		hits int32
	}{
		{"idemDedupHits", idemDedupHits.Load()},
		{"paramConflictHits", paramConflictHits.Load()},
		{"crossDevHits", crossDevHits.Load()},
		{"answerAcceptedHits", answerAcceptedHits.Load()},
		{"answerRejectedHits", answerRejectedHits.Load()},
		{"steerAcceptedHits", steerAcceptedHits.Load()},
		{"steerRejectedHits", steerRejectedHits.Load()},
		{"cancelHits", cancelHits.Load()},
		{"doneHits", doneHits.Load()},
		{"storeDoneReplays", storeDoneReplays.Load()},
		{"storeKeyConflicts", storeKeyConflicts.Load()},
		{"storeRefusals", storeRefusals.Load()},
		{"storeUnknownErrs", storeUnknownErrs.Load()},
		{"staleSuppressed", staleSuppressed.Load()},
	} {
		if gate.hits <= 0 {
			t.Fatalf("anti-vacuity gate failed: %s had 0 hits", gate.name)
		}
	}
}
