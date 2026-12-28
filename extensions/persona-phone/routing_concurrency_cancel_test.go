package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// testBarrier is a deterministic rendezvous: wait blocks until open (or ctx is
// cancelled), open releases it. t.Cleanup always calls open so a failing test
// never leaves a blocked goroutine behind.
type testBarrier struct {
	entered     chan struct{}
	release     chan struct{}
	once        sync.Once
	releaseOnce sync.Once
}

func newTestBarrier(t *testing.T) *testBarrier {
	t.Helper()
	b := &testBarrier{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(b.open)
	return b
}

func (b *testBarrier) wait(ctx context.Context) bool {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
		return true
	case <-ctx.Done():
		return false
	}
}

func (b *testBarrier) open() {
	b.releaseOnce.Do(func() { close(b.release) })
}

func awaitClosedSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func awaitTaskStatus(t *testing.T, r *hubRunner, devID, taskID, want string, timeout time.Duration) remoteTask {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		cur, ok := r.get(devID, taskID)
		if !ok {
			t.Fatalf("task %s disappeared while waiting for status %q", taskID, want)
		}
		if cur.Status == want {
			return cur
		}
		if isTerminalStatus(cur.Status) && cur.Status != want {
			t.Fatalf("task %s reached terminal status %q, want %q (reason=%q)", taskID, cur.Status, want, cur.Reason)
		}
		if _, _, err := r.wait(ctx, devID, taskID, 2); err != nil {
			t.Fatalf("wait for task %s status %q failed: %v", taskID, want, err)
		}
	}
}

func awaitSemaphoreFree(t *testing.T, r *hubRunner, devID string) {
	t.Helper()
	sem := r.deviceSem(devID)
	select {
	case sem <- struct{}{}:
		<-sem
	case <-time.After(5 * time.Second):
		t.Fatalf("device %s semaphore was not released", devID)
	}
}

func testFinishModel() func(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	return func(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		v := true
		return wire.ModelCompleteResult{
			Model: "test-model",
			JSON:  mustJSON(hubPlannedAction{Action: "finish", Answer: "finished", Verified: &v}),
		}, nil
	}
}

func testScreenObserveResult(p wire.DeviceRelayCallParams) wire.DeviceRelayCallResult {
	return okCallResult(p, screenObserveResponse{
		SnapshotID: "snap-1",
		TopPackage: "com.example.app",
		Width:      1080,
		Height:     2400,
		UIHash:     1,
		Elements:   []screenElement{{Ref: "@e1", Name: "OK", Clickable: true}},
	})
}

func testPayloadOp(payload phoneControlRelayPayload) string {
	return payload.Op
}

func testPayloadTaskID(payload phoneControlRelayPayload) string {
	var args struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal(payload.Args, &args)
	return args.TaskID
}

func TestConcurrentDeviceRoutingQueuesPerDeviceAndCancelsQueuedTask(t *testing.T) {
	devA := sampleDevice("dev_route_a", "Route A", "EX-A", true, true)
	devB := sampleDevice("dev_route_b", "Route B", "EX-B", false, true)
	hub := newFakeDeviceRelayHub(devA, devB)
	hub.onModel = testFinishModel()
	blockA := newTestBarrier(t)
	var aSessionEntered sync.Once
	enteredA := make(chan struct{})

	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch testPayloadOp(payload) {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if string(p.DeviceID) == "dev_route_a" && req.ClearFlags {
				aSessionEntered.Do(func() { close(enteredA) })
				if !blockA.wait(ctx) {
					return wire.DeviceRelayCallResult{}, ctx.Err()
				}
			}
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return testScreenObserveResult(p), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	r := newHubRunner()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	t.Cleanup(cancelBase)
	r.setBaseContext(baseCtx)
	bridge := newPhoneControlBridge(hub)
	devEntryA := deviceEntry{id: "dev_route_a", name: "Route A", online: true, enabled: true, ready: true}
	devEntryB := deviceEntry{id: "dev_route_b", name: "Route B", online: true, enabled: true, ready: true}

	const reqA1 = "aaaaaaaa-1111-4111-8111-111111111111"
	const reqA2 = "aaaaaaaa-2222-4222-8222-222222222222"
	const reqB1 = "bbbbbbbb-1111-4111-8111-111111111111"

	if _, err := r.start(devEntryA, hub, bridge, "task A1", "", reqA1, nil); err != nil {
		t.Fatalf("start A1: %v", err)
	}
	awaitClosedSignal(t, enteredA, "device A first session call")
	if _, err := r.start(devEntryA, hub, bridge, "task A2", "", reqA2, nil); err != nil {
		t.Fatalf("start A2: %v", err)
	}
	awaitTaskStatus(t, r, devEntryA.id, reqA2, "queued", 5*time.Second)

	if _, err := r.start(devEntryB, hub, bridge, "task B1", "", reqB1, nil); err != nil {
		t.Fatalf("start B1: %v", err)
	}
	awaitTaskStatus(t, r, devEntryB.id, reqB1, "done", 5*time.Second)

	// Cancel the queued second task on device A while its first task is blocked.
	res, ok, err := r.cancel(devEntryA.id, reqA2)
	if err != nil || !ok || !res.Accepted {
		t.Fatalf("cancel queued A2 = (%+v, %t, %v), want accepted", res, ok, err)
	}
	awaitTaskStatus(t, r, devEntryA.id, reqA2, "cancelled", 5*time.Second)

	hub.mu.Lock()
	calls := append([]wire.DeviceRelayCallParams(nil), hub.calls...)
	hub.mu.Unlock()

	sawA1Session := false
	sawB1Session := false
	for _, p := range calls {
		payload, perr := decodeRelayPayload(json.RawMessage(p.Payload))
		if perr != nil {
			t.Fatalf("decode relay payload: %v", perr)
		}
		taskID := testPayloadTaskID(payload)
		if taskID == reqA2 || bytes.Contains([]byte(p.Payload), []byte(reqA2)) {
			t.Fatalf("queued cancelled task A2 reached the phone: device=%s op=%s", p.DeviceID, payload.Op)
		}
		switch taskID {
		case reqA1:
			if string(p.DeviceID) != devEntryA.id {
				t.Fatalf("A1 call routed to device %s, want %s", p.DeviceID, devEntryA.id)
			}
			if payload.Op == phoneControlOpSession {
				sawA1Session = true
			}
		case reqB1:
			if string(p.DeviceID) != devEntryB.id {
				t.Fatalf("B1 call routed to device %s, want %s", p.DeviceID, devEntryB.id)
			}
			if payload.Op == phoneControlOpSession {
				sawB1Session = true
			}
		}
	}
	if !sawA1Session || !sawB1Session {
		t.Fatalf("missing session calls: A1=%t B1=%t", sawA1Session, sawB1Session)
	}

	// Releasing device A lets A1 finish on its own; the semaphore is released.
	blockA.open()
	awaitTaskStatus(t, r, devEntryA.id, reqA1, "done", 5*time.Second)
	awaitSemaphoreFree(t, r, devEntryA.id)
	awaitSemaphoreFree(t, r, devEntryB.id)
}

func TestBridgeCancellationPropagationAndTimeoutMapping(t *testing.T) {
	t.Run("caller cancel propagates to relay cancel", func(t *testing.T) {
		hub := newFakeDeviceRelayHub(sampleDevice("dev_cancel", "Cancel Phone", "EX-C", true, true))
		entered := make(chan struct{})
		var enteredOnce sync.Once
		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			enteredOnce.Do(func() { close(entered) })
			<-ctx.Done()
			return wire.DeviceRelayCallResult{}, ctx.Err()
		}
		bridge := newPhoneControlBridge(hub)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() {
			_, err := bridge.Observe(ctx, "dev_cancel", "pc_caller_cancel", screenObserveRequest{})
			done <- err
		}()
		awaitClosedSignal(t, entered, "observe call start")
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, errCancelled) {
				t.Fatalf("cancelled observe error = %v, want errCancelled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled observe did not return")
		}
		hub.mu.Lock()
		cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
		hub.mu.Unlock()
		found := false
		for _, c := range cancels {
			if string(c.DeviceID) == "dev_cancel" && string(c.CallID) == "pc_caller_cancel" && c.Channel == phoneControlChannel && c.Reason == "caller_cancelled" {
				found = true
			}
		}
		if !found {
			t.Fatalf("relay cancel for caller cancel not recorded: %+v", cancels)
		}
	})

	t.Run("pre-cancelled context never touches hub", func(t *testing.T) {
		hub := newFakeDeviceRelayHub(sampleDevice("dev_pre", "Pre Phone", "EX-P", true, true))
		bridge := newPhoneControlBridge(hub)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := bridge.Observe(ctx, "dev_pre", "pc_pre_cancel", screenObserveRequest{}); !errors.Is(err, errCancelled) {
			t.Fatalf("pre-cancelled observe error = %v, want errCancelled", err)
		}
		hub.mu.Lock()
		defer hub.mu.Unlock()
		if len(hub.calls) != 0 || len(hub.cancels) != 0 {
			t.Fatalf("pre-cancelled call reached hub: calls=%d cancels=%d", len(hub.calls), len(hub.cancels))
		}
	})

	t.Run("hub deadline exceeded maps to timeout and cancels", func(t *testing.T) {
		hub := newFakeDeviceRelayHub(sampleDevice("dev_deadline", "Deadline Phone", "EX-D", true, true))
		hub.onCall = func(context.Context, wire.DeviceRelayCallParams, phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			return wire.DeviceRelayCallResult{}, context.DeadlineExceeded
		}
		bridge := newPhoneControlBridge(hub)
		if _, err := bridge.Observe(context.Background(), "dev_deadline", "pc_deadline", screenObserveRequest{}); !errors.Is(err, errTimeout) {
			t.Fatalf("deadline observe error = %v, want errTimeout", err)
		}
		hub.mu.Lock()
		cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
		hub.mu.Unlock()
		if len(cancels) != 1 || string(cancels[0].CallID) != "pc_deadline" || cancels[0].Reason != "timeout" {
			t.Fatalf("deadline cancel = %+v, want timeout cancel for pc_deadline", cancels)
		}
	})

	t.Run("rpc deadline cancels active call with timeout reason", func(t *testing.T) {
		hub := newFakeDeviceRelayHub(sampleDevice("dev_rpc", "RPC Phone", "EX-R", true, true))
		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			select {
			case <-ctx.Done():
				return wire.DeviceRelayCallResult{}, ctx.Err()
			case <-time.After(2 * time.Second):
				return wire.DeviceRelayCallResult{}, errors.New("rpc deadline did not cancel the callback context")
			}
		}
		bridge := newPhoneControlBridge(hub)
		var out screenObserveResponse
		err := bridge.callOp(
			context.Background(),
			"dev_rpc", phoneControlOpObserve, "pc_rpc_deadline", "",
			1000, 5*time.Millisecond,
			screenObserveRequest{}, &out,
		)
		if !errors.Is(err, errTimeout) {
			t.Fatalf("rpc deadline callOp error = %v, want errTimeout", err)
		}
		hub.mu.Lock()
		cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
		hub.mu.Unlock()
		if len(cancels) != 1 || string(cancels[0].CallID) != "pc_rpc_deadline" || cancels[0].Reason != "timeout" {
			t.Fatalf("rpc deadline cancel = %+v, want timeout cancel for pc_rpc_deadline", cancels)
		}
	})
}

func TestCancelActiveCallPropagatesToHubAndSession(t *testing.T) {
	dev := sampleDevice("dev_active", "Active Phone", "EX-ACT", true, true)
	hub := newFakeDeviceRelayHub(dev)
	observeCall := make(chan string, 1)
	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			select {
			case observeCall <- string(p.CallID):
			default:
			}
			<-ctx.Done()
			return wire.DeviceRelayCallResult{}, ctx.Err()
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}
	r := newHubRunner()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	t.Cleanup(cancelBase)
	r.setBaseContext(baseCtx)
	bridge := newPhoneControlBridge(hub)
	devEntry := deviceEntry{id: "dev_active", name: "Active Phone", online: true, enabled: true, ready: true}
	const taskID = "cccccccc-1111-4111-8111-111111111111"

	if _, err := r.start(devEntry, hub, bridge, "cancel active call", "", taskID, nil); err != nil {
		t.Fatalf("start: %v", err)
	}
	var activeCallID string
	select {
	case activeCallID = <-observeCall:
	case <-time.After(5 * time.Second):
		t.Fatal("observe call never started")
	}

	res, ok, err := r.cancel(devEntry.id, taskID)
	if err != nil || !ok || !res.Accepted {
		t.Fatalf("cancel = (%+v, %t, %v), want accepted", res, ok, err)
	}

	hub.mu.Lock()
	cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
	calls := append([]wire.DeviceRelayCallParams(nil), hub.calls...)
	hub.mu.Unlock()

	foundCancel := false
	for _, c := range cancels {
		if string(c.DeviceID) == devEntry.id && string(c.CallID) == activeCallID && c.Reason == "caller_cancelled" && c.Channel == phoneControlChannel {
			foundCancel = true
		}
	}
	if !foundCancel {
		t.Fatalf("active observe call %s not cancelled on hub: %+v", activeCallID, cancels)
	}
	foundSessionCancel := false
	for _, p := range calls {
		payload, perr := decodeRelayPayload(json.RawMessage(p.Payload))
		if perr != nil || payload.Op != phoneControlOpSession || string(p.DeviceID) != devEntry.id {
			continue
		}
		var req screenSessionRequest
		_ = json.Unmarshal(payload.Args, &req)
		if req.TaskID == taskID && req.Status == "cancelled" {
			foundSessionCancel = true
		}
	}
	if !foundSessionCancel {
		t.Fatal("cancelled session status was not sent to the phone")
	}

	awaitTaskStatus(t, r, devEntry.id, taskID, "cancelled", 5*time.Second)
	awaitSemaphoreFree(t, r, devEntry.id)
}

type countingRelayHub struct {
	*fakeDeviceRelayHub
	deviceLists atomic.Int32
	onList      func(ctx context.Context)
}

func (c *countingRelayHub) DeviceRelayDevices(ctx context.Context, p wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	c.deviceLists.Add(1)
	if c.onList != nil {
		c.onList(ctx)
	}
	return c.fakeDeviceRelayHub.DeviceRelayDevices(ctx, p)
}

func TestDisconnectDuringObserveFastFailsAndInvalidatesDeviceCache(t *testing.T) {
	dev := sampleDevice("dev_disc", "Disconnect Phone", "EX-DISC", true, true)
	fake := newFakeDeviceRelayHub(dev)
	hub := &countingRelayHub{fakeDeviceRelayHub: fake}
	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return wire.DeviceRelayCallResult{
				CallID:   p.CallID,
				DeviceID: p.DeviceID,
				Channel:  p.Channel,
				Ok:       false,
				Error:    &wire.DeviceRelayError{Code: relayErrorDeviceDisconnected, Message: "phone link dropped"},
			}, nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}
	devs, err := a.discoverDevices(ctx, true)
	if err != nil || len(devs) != 1 {
		t.Fatalf("initial discover = (%d devices, %v), want 1 device", len(devs), err)
	}
	if got := hub.deviceLists.Load(); got != 1 {
		t.Fatalf("device list calls after first discover = %d, want 1", got)
	}
	// Second discover inside the TTL must be served from cache.
	if _, err := a.discoverDevices(ctx, false); err != nil {
		t.Fatalf("cached discover: %v", err)
	}
	if got := hub.deviceLists.Load(); got != 1 {
		t.Fatalf("cached discover hit the hub: list calls = %d, want 1", got)
	}

	r := a.runner
	bridge := newPhoneControlBridge(hub)
	const taskID = "dddddddd-1111-4111-8111-111111111111"
	if _, err := r.start(devs[0], hub, bridge, "observe then disconnect", "", taskID, a.recordDevice); err != nil {
		t.Fatalf("start: %v", err)
	}
	final := awaitTaskStatus(t, r, devs[0].id, taskID, "failed", 5*time.Second)
	if final.FailureKind != "device_unavailable" {
		t.Fatalf("failure kind = %q, want device_unavailable", final.FailureKind)
	}
	if final.Reason == "" {
		t.Fatal("failed task has empty reason")
	}

	a.mu.Lock()
	health := a.health[devs[0].id]
	cachedAt := a.cachedAt
	a.mu.Unlock()
	if !errors.Is(health.lastErr, errDeviceDisconnected) {
		t.Fatalf("health last error = %v, want errDeviceDisconnected", health.lastErr)
	}
	if !cachedAt.IsZero() {
		t.Fatalf("disconnect did not invalidate cached device list (cachedAt=%v)", cachedAt)
	}
	if _, err := a.discoverDevices(ctx, false); err != nil {
		t.Fatalf("discover after disconnect: %v", err)
	}
	if got := hub.deviceLists.Load(); got != 2 {
		t.Fatalf("discover after invalidation did not re-list: list calls = %d, want 2", got)
	}
	awaitSemaphoreFree(t, r, devs[0].id)
}

func TestConcurrentDiscoverRecordAndInvalidateRace(t *testing.T) {
	dev := sampleDevice("dev_race", "Race Phone", "EX-RACE", true, true)
	fake := newFakeDeviceRelayHub(dev)
	hub := &countingRelayHub{fakeDeviceRelayHub: fake}
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	const workers = 8
	const iterations = 25
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				switch (worker + i) % 3 {
				case 0:
					devs, err := a.discoverDevices(ctx, false)
					if err != nil {
						select {
						case errCh <- err:
						default:
						}
						return
					}
					if len(devs) != 1 || devs[0].id != "dev_race" {
						select {
						case errCh <- errors.New("discover returned unexpected devices"):
						default:
						}
						return
					}
				case 1:
					if i%2 == 0 {
						a.recordDevice("dev_race", errDeviceDisconnected)
					} else {
						a.recordDevice("dev_race", nil)
					}
				case 2:
					a.invalidateDeviceCache()
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent device cache access failed: %v", err)
	}
	if got := hub.deviceLists.Load(); got == 0 {
		t.Fatal("concurrent discover never queried the hub")
	}
	devs, err := a.discoverDevices(ctx, true)
	if err != nil || len(devs) != 1 || devs[0].id != "dev_race" {
		t.Fatalf("final discover = (%+v, %v), want dev_race", devs, err)
	}
}

func TestDiscoverDoesNotCacheStaleResultAfterInvalidation(t *testing.T) {
	dev := sampleDevice("dev_stale", "Stale Phone", "EX-STALE", true, true)
	fake := newFakeDeviceRelayHub(dev)
	hub := &countingRelayHub{fakeDeviceRelayHub: fake}
	block := newTestBarrier(t)
	hub.onList = func(ctx context.Context) {
		block.wait(ctx)
	}
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		devs, err := a.discoverDevices(ctx, false)
		if err == nil && (len(devs) != 1 || devs[0].id != "dev_stale") {
			err = errors.New("discover returned unexpected devices")
		}
		done <- err
	}()
	awaitClosedSignal(t, block.entered, "device list request")
	// Invalidate the cache while the hub list request is still in flight.
	a.recordDevice("dev_stale", errDeviceDisconnected)
	block.open()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("in-flight discover failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight discover did not finish")
	}
	a.mu.RLock()
	cachedAt := a.cachedAt
	a.mu.RUnlock()
	if !cachedAt.IsZero() {
		t.Fatal("stale device list populated the cache after invalidation")
	}
	if got := hub.deviceLists.Load(); got != 1 {
		t.Fatalf("device list calls after stale discover = %d, want 1", got)
	}
	// The next discover must query the hub again and then populate the cache.
	devs, err := a.discoverDevices(ctx, false)
	if err != nil || len(devs) != 1 || devs[0].id != "dev_stale" {
		t.Fatalf("fresh discover = (%+v, %v), want dev_stale", devs, err)
	}
	if got := hub.deviceLists.Load(); got != 2 {
		t.Fatalf("device list calls after fresh discover = %d, want 2", got)
	}
	a.mu.RLock()
	cachedAt = a.cachedAt
	a.mu.RUnlock()
	if cachedAt.IsZero() {
		t.Fatal("fresh device list was not cached")
	}
}
