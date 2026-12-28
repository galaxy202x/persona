package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func modelGoalText(messages []wire.ModelMessage) string {
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(m.Content)
		for _, part := range m.Parts {
			b.WriteString(part.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestTaskScopedToolsResolveOwnDeviceWhenDeviceOmitted(t *testing.T) {
	devAlpha := sampleDevice("dev_alpha_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
	devBeta := sampleDevice("dev_beta_2", "ExamplePhone Beta", "EX-BETA2", false, true)
	hub := newFakeDeviceRelayHub(devAlpha, devBeta)

	var blockFirstObserve atomic.Bool
	blockFirstObserve.Store(true)
	observeEntered := make(chan struct{}, 1)
	releaseObserve := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseObserve) }) }
	t.Cleanup(release)
	waitingAnswer := make(chan struct{}, 4)

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			if blockFirstObserve.Swap(false) {
				observeEntered <- struct{}{}
				<-releaseObserve
			}
			return okCallResult(p, screenObserveResponse{
				SnapshotID: "snap_1",
				TopPackage: "com.example.shop",
				Width:      1080,
				Height:     2400,
				Elements:   []screenElement{{Ref: "@e1", Role: "button", Name: "Continue", Clickable: true}},
			}), nil
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_for_answer" {
				select {
				case waitingAnswer <- struct{}{}:
				default:
				}
			}
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpDeviceState:
			return okCallResult(p, deviceResponse{Status: "ready", Ready: true, OverlayControl: &overlayControlState{}}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		text := modelGoalText(p.Messages)
		switch {
		case strings.Contains(text, "Goal: answer flow"):
			if strings.Contains(text, "User answered your question") {
				return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"finish","answer":"answered","verified":true}`)}, nil
			}
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"ask_user","question":"继续吗？"}`)}, nil
		case strings.Contains(text, "Goal: cancel flow"):
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"ask_user","question":"继续吗？"}`)}, nil
		default:
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"finish","answer":"done","verified":true}`)}, nil
		}
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}

	// Task 1 runs on the non-default phone; status, export, steer and wait
	// without a device selector must follow the task's own device.
	startOut, err := a.callWriteTool(context.Background(), "personaphone_run_task", mustJSON(map[string]any{
		"goal": "steer flow", "device": "ExamplePhone Beta",
	}))
	if err != nil {
		t.Fatalf("run_task on Beta: %v", err)
	}
	task1 := extractStartedTaskID(t, startOut)
	waitSignal(t, observeEntered, "first observe on Beta")

	statusOut, err := a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": task1}))
	if err != nil {
		t.Fatalf("task_status without device: %v", err)
	}
	if !strings.Contains(statusOut, "ID: dev_beta_2") || !strings.Contains(statusOut, "ExamplePhone Beta") {
		t.Fatalf("task_status did not resolve task device:\n%s", statusOut)
	}
	exportOut, err := a.callTool(context.Background(), "personaphone_export_task", mustJSON(map[string]any{"task_id": task1}))
	if err != nil || !strings.Contains(exportOut, task1) {
		t.Fatalf("export_task without device = (%q, %v)", exportOut, err)
	}
	steerOut, err := a.callWriteTool(context.Background(), "personaphone_steer_task", mustJSON(map[string]any{
		"task_id": task1, "text": "check top item",
	}))
	if err != nil || !strings.Contains(steerOut, "accepted: true") {
		t.Fatalf("steer_task without device = (%q, %v)", steerOut, err)
	}
	release()
	waitOut, err := a.callTool(context.Background(), "personaphone_wait_task", mustJSON(map[string]any{"task_id": task1, "timeout_s": 5}))
	if err != nil || !strings.Contains(waitOut, "[done]") {
		t.Fatalf("wait_task without device = (%q, %v)", waitOut, err)
	}

	// Task 2 waits for an answer on the non-default phone; answer and wait
	// without a device selector must reach that task.
	startOut, err = a.callWriteTool(context.Background(), "personaphone_run_task", mustJSON(map[string]any{
		"goal": "answer flow", "device": "ExamplePhone Beta",
	}))
	if err != nil {
		t.Fatalf("run_task answer flow: %v", err)
	}
	task2 := extractStartedTaskID(t, startOut)
	waitSignal(t, waitingAnswer, "waiting_for_answer on Beta")
	answerOut, err := a.callWriteTool(context.Background(), "personaphone_answer", mustJSON(map[string]any{
		"task_id": task2, "text": "是的",
	}))
	if err != nil || !strings.Contains(answerOut, "accepted: true") {
		t.Fatalf("answer without device = (%q, %v)", answerOut, err)
	}
	waitOut, err = a.callTool(context.Background(), "personaphone_wait_task", mustJSON(map[string]any{"task_id": task2, "timeout_s": 5}))
	if err != nil || !strings.Contains(waitOut, "[done]") {
		t.Fatalf("wait_task after answer = (%q, %v)", waitOut, err)
	}

	// Task 3 is cancelled without a device selector on the non-default phone.
	startOut, err = a.callWriteTool(context.Background(), "personaphone_run_task", mustJSON(map[string]any{
		"goal": "cancel flow", "device": "ExamplePhone Beta",
	}))
	if err != nil {
		t.Fatalf("run_task cancel flow: %v", err)
	}
	task3 := extractStartedTaskID(t, startOut)
	waitSignal(t, waitingAnswer, "waiting_for_answer for cancel")
	cancelOut, err := a.callWriteTool(context.Background(), "personaphone_cancel_task", mustJSON(map[string]any{"task_id": task3}))
	if err != nil || !strings.Contains(cancelOut, "accepted: true") {
		t.Fatalf("cancel_task without device = (%q, %v)", cancelOut, err)
	}
	statusOut, err = a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": task3}))
	if err != nil || !strings.Contains(statusOut, "[cancelled]") {
		t.Fatalf("task_status after cancel = (%q, %v)", statusOut, err)
	}
}

// Bounded property test for task-scoped device resolution: omitting device
// always follows the task's recorded phone regardless of default routing, an
// explicit selector stays authoritative, and offline tasks keep their phone id.
func TestPropertyTaskDeviceResolutionFollowsTaskOwner(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		count := 2 + r.IntN(4)
		devices := make([]wire.DeviceRelayDevice, 0, count)
		ids := make([]string, 0, count)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("dev_%d_%s", i, propString(r, propLowerAlnum, 3, 6))
			ids = append(ids, id)
			devices = append(devices, sampleDevice(id, fmt.Sprintf("Phone %d", i), fmt.Sprintf("MODEL-%d", i), i == 0, true))
		}
		hub := newFakeDeviceRelayHub(devices...)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatalf("seed %d: init: %v", seed, err)
		}
		owner := r.IntN(count)
		taskID := fmt.Sprintf("hp_prop_dev_%d", seed)
		mt := &hubManagedTask{
			deviceID:    ids[owner],
			deviceName:  fmt.Sprintf("Phone %d", owner),
			deviceModel: fmt.Sprintf("MODEL-%d", owner),
			notifyCh:    make(chan struct{}),
			task:        remoteTask{TaskID: taskID, Status: "running"},
		}
		a.runner.mu.Lock()
		a.runner.tasks[taskID] = mt
		a.runner.order = append([]string{taskID}, a.runner.order...)
		a.runner.mu.Unlock()

		st := a.snapshot()
		devID, header, err := a.resolveTaskDeviceHeader(context.Background(), st, "", taskID)
		if err != nil || devID != ids[owner] || !strings.Contains(header, "ID: "+ids[owner]) {
			t.Fatalf("seed %d: header = (%q, %q, %v), want device %s", seed, devID, header, err, ids[owner])
		}
		checked++
		dev, err := a.resolveActionTaskDevice(context.Background(), st, "", taskID)
		if err != nil || dev.id != ids[owner] || dev.name != mt.deviceName {
			t.Fatalf("seed %d: action device = (%+v, %v), want %s", seed, dev, err, ids[owner])
		}
		checked++

		other := (owner + 1) % count
		explicitID, explicitHeader, err := a.resolveTaskDeviceHeader(context.Background(), st, ids[other], taskID)
		if err != nil || explicitID != ids[other] || !strings.Contains(explicitHeader, "ID: "+ids[other]) {
			t.Fatalf("seed %d: explicit header = (%q, %q, %v), want %s", seed, explicitID, explicitHeader, err, ids[other])
		}
		checked++

		// Offline task owner: header and action device still resolve to the recorded phone.
		hub.mu.Lock()
		hub.devices = devices[:0]
		hub.mu.Unlock()
		a.invalidateDeviceCache()
		offlineID, offlineHeader, err := a.resolveTaskDeviceHeader(context.Background(), a.snapshot(), "", taskID)
		if err != nil || offlineID != ids[owner] || !strings.Contains(offlineHeader, "offline/disconnected") {
			t.Fatalf("seed %d: offline header = (%q, %q, %v)", seed, offlineID, offlineHeader, err)
		}
		offlineDev, err := a.resolveActionTaskDevice(context.Background(), a.snapshot(), "", taskID)
		if err != nil || offlineDev.id != ids[owner] {
			t.Fatalf("seed %d: offline action device = (%+v, %v)", seed, offlineDev, err)
		}
		checked += 2
	}
	if checked < propertySeeds*5 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*5)
	}
}
