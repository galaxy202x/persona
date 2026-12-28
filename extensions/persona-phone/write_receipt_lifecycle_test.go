package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestWriteStorePanicRecoversAndPreservesPendingReceipt(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}

	_, err = store.commit("dev1:req-panic", "k1", func() (string, error) {
		panic("boom inside remote action")
	})
	if err == nil {
		t.Fatal("commit after panic succeeded, want error")
	}
	if !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("panic error = %v, want unknown-outcome error", err)
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore after panic: %v", err)
	}
	_, retryErr := reloaded.commit("dev1:req-panic", "k1", func() (string, error) {
		t.Fatal("retry after panicked commit must not re-run fn")
		return "", nil
	})
	if retryErr == nil {
		t.Fatal("retry after panicked commit succeeded, want pending unknown-outcome error")
	}
}

func TestDoActionReplayDoesNotRepeatHubInvalidate(t *testing.T) {
	dev := sampleDevice("dev_replay", "Replay Phone", "EX-REP", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onModel = testFinishModel()
	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return testScreenObserveResult(p), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	args := json.RawMessage(`{"goal":"Check settings","device":"dev_replay","request_id":"11111111-1111-4111-8111-111111111111"}`)
	first, err := a.doAction(ctx, "req-replay-1", "personaphone_run_task", args)
	if err != nil {
		t.Fatalf("first doAction: %v", err)
	}
	hub.mu.Lock()
	afterFirst := len(hub.invalidated)
	hub.mu.Unlock()
	if afterFirst != 1 {
		t.Fatalf("invalidations after first doAction = %d, want 1", afterFirst)
	}

	second, err := a.doAction(ctx, "req-replay-1", "personaphone_run_task", args)
	if err != nil {
		t.Fatalf("replay doAction: %v", err)
	}
	if second["text"] != first["text"] {
		t.Fatalf("replay text mismatch: got %q, want %q", second["text"], first["text"])
	}
	hub.mu.Lock()
	afterReplay := len(hub.invalidated)
	hub.mu.Unlock()
	if afterReplay != 1 {
		t.Fatalf("invalidations after replay = %d, want 1 (replay must not repeat Invalidate)", afterReplay)
	}
}

func TestDoActionPreWriteUnavailableRunnerDoesNotPoisonReceipt(t *testing.T) {
	dev := sampleDevice("dev_pre", "Pre Phone", "EX-PRE", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onModel = testFinishModel()
	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return testScreenObserveResult(p), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	dir := t.TempDir()
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, dir, map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	// Temporarily clear runner so prepareWrite succeeds (discovering the online device)
	// while exec refuses before touching the phone.
	a.mu.Lock()
	savedRunner := a.runner
	a.runner = nil
	a.mu.Unlock()

	args := json.RawMessage(`{"goal":"Check settings","device":"dev_pre","request_id":"22222222-2222-4222-8222-222222222222"}`)
	if _, err := a.doAction(ctx, "req-pre-runner", "personaphone_run_task", args); err == nil {
		t.Fatal("doAction with nil runner succeeded, want error")
	}

	// Restore runner and retry with the same request_id: it must NOT be poisoned with pending.
	a.mu.Lock()
	a.runner = savedRunner
	a.mu.Unlock()
	if _, err := a.doAction(ctx, "req-pre-runner", "personaphone_run_task", args); err != nil {
		t.Fatalf("retry after pre-write runner unavailability failed (receipt poisoned): %v", err)
	}
}

func TestNilContextAndPaddedNullConnectorSafety(t *testing.T) {
	dev := sampleDevice("dev_nilctx", "NilCtx Phone", "EX-NIL", true, true)
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	st := a.status(nil)
	if st["state"] != wire.ConnectorStateOk {
		t.Fatalf("status(nil) = %#v, want state=ok", st)
	}
	if _, err := a.connector(nil, "status", json.RawMessage("   ")); err != nil {
		t.Fatalf("connector(nil, status, whitespace) failed: %v", err)
	}
	if _, err := a.connector(nil, "status", json.RawMessage(" null ")); err != nil {
		t.Fatalf("connector(nil, status, padded null) failed: %v", err)
	}
	if _, err := a.callWriteTool(nil, "personaphone_cancel_task", json.RawMessage(`{"task_id":"11111111-1111-4111-8111-111111111111"}`)); err == nil {
		t.Fatal("callWriteTool(nil) for missing task succeeded, want error")
	}
	if _, err := a.doAction(nil, "req-nilctx", "personaphone_cancel_task", json.RawMessage(`{"task_id":"11111111-1111-4111-8111-111111111111"}`)); err == nil {
		t.Fatal("doAction(nil) for missing task succeeded, want error")
	}
}

func TestWriteStorePreWriteCancelRollsBackCleanly(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	_, err = store.commit("dev1:req-cancel", "k1", func() (string, error) {
		return "", asPreWriteErr(context.Canceled)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-write cancel err = %v, want context.Canceled", err)
	}
	out, err := store.commit("dev1:req-cancel", "k1", func() (string, error) {
		return "ok-after-cancel", nil
	})
	if err != nil || out != "ok-after-cancel" {
		t.Fatalf("retry after pre-write cancel = (%q, %v), want (ok-after-cancel, nil)", out, err)
	}
}

func TestRapidWriteStoreStateMachineInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		store := newWriteStore("")
		type outcomeKind int
		const (
			outcomeSuccess outcomeKind = iota
			outcomePreWrite
			outcomeDefiniteRefusal
			outcomeAmbiguous
			outcomePanic
		)

		expected := map[string]string{}
		keys := map[string]string{}
		results := map[string]string{}

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			id := rapid.SampledFrom([]string{"dev1:r1", "dev1:r2", "dev2:r1"}).Draw(rt, "id")
			key := rapid.SampledFrom([]string{"kA", "kB"}).Draw(rt, "key")
			kind := outcomeKind(rapid.IntRange(0, 4).Draw(rt, "outcome"))

			ran := false
			text, replayed, err := store.commitWithReplay(id, key, func() (string, error) {
				ran = true
				switch kind {
				case outcomeSuccess:
					return "ok-" + id + "-" + key, nil
				case outcomePreWrite:
					return "", asPreWriteErr(context.Canceled)
				case outcomeDefiniteRefusal:
					return "", errInvalidArgument
				case outcomeAmbiguous:
					return "", errTimeout
				case outcomePanic:
					panic("synthetic panic")
				default:
					return "", nil
				}
			})

			prevState, exists := expected[id]
			if exists {
				if ran {
					rt.Fatalf("step %d: existing %s entry re-executed fn", step, prevState)
				}
				if keys[id] != key {
					if err == nil {
						rt.Fatalf("step %d: mismatched key on existing %s entry succeeded", step, prevState)
					}
					continue
				}
				if prevState == "done" {
					if err != nil || !replayed || text != results[id] {
						rt.Fatalf("step %d: done replay got (%q, %v, %v), want (%q, true, nil)", step, text, replayed, err, results[id])
					}
				} else if err == nil {
					rt.Fatalf("step %d: pending entry unexpectedly succeeded", step)
				}
				continue
			}

			if !ran {
				rt.Fatalf("step %d: fresh id %s did not execute fn", step, id)
			}
			switch kind {
			case outcomeSuccess:
				if err != nil || replayed || text != "ok-"+id+"-"+key {
					rt.Fatalf("step %d: fresh success got (%q, %v, %v)", step, text, replayed, err)
				}
				expected[id] = "done"
				keys[id] = key
				results[id] = text
			case outcomePreWrite, outcomeDefiniteRefusal:
				if err == nil {
					rt.Fatalf("step %d: rollback outcome %d succeeded", step, kind)
				}
			case outcomeAmbiguous, outcomePanic:
				if err == nil {
					rt.Fatalf("step %d: ambiguous/panic outcome %d succeeded", step, kind)
				}
				expected[id] = "pending"
				keys[id] = key
			}
		}
	})
}
