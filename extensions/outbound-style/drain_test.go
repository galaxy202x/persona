package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/outbound-style/engine"
)

func TestDrainNegotiation(t *testing.T) {
	for _, init := range []*ext.Init{nil, {}} {
		program := Program()
		if _, err := program.Init(t.Context(), init, nil); err != nil {
			t.Fatal(err)
		}
		_, err := program.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("unnegotiated drain: %v", err)
		}
	}
}

func TestDrainDuringPreparation(t *testing.T) {
	program := Program()
	host := exttest.Start(t, manifest, exttest.Serve(t, program))
	var calls atomic.Int32
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		// Keep the model request in flight until the real gate has answered.
		if calls.Add(1) == 1 {
			active, err := program.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
			if err != nil || active.SafeToCutover || active.Drained {
				t.Errorf("active model call: %+v %v", active, err)
			}
		}
		return wire.ModelCompleteResult{Text: "Please confirm the rollout window before Friday.", Model: "fixture-model", StopReason: "end_turn", Usage: wire.ModelUsage{Requests: 1}}, nil
	})
	prepare := func() wire.OutboundPrepareResult {
		t.Helper()
		var result wire.OutboundPrepareResult
		if err := host.Call("outbound.prepare", wire.OutboundPrepareParams{Surface: surfaceMessage, Purpose: "review", Channel: "im", Origin: "main", Audience: "executive", PrivacyScope: "external_shared", Text: "Please   confirm the rollout window and review the release plan before Friday.", RecipientCount: 1, Lang: "en"}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	prepare()
	var status wire.DrainResult
	if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionStatus}, &status); err != nil || !status.SafeToCutover || !status.Drained {
		t.Fatalf("after first completion: %+v %v", status, err)
	}
	paused := prepare()
	if calls.Load() != 1 || paused.Model != "" || paused.Text != "Please confirm the rollout window and review the release plan before Friday." || !slices.Contains(paused.GuardCodes, "style.whitespace") {
		t.Fatalf("paused preparation: %+v calls=%d", paused, calls.Load())
	}
	var resumed wire.DrainResult
	if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionResume}, &resumed); err != nil || !resumed.Resumed {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	prepare()
	if calls.Load() != 2 {
		t.Fatalf("model calls after resume: %d", calls.Load())
	}
}

// TestConcurrentDrainCancelAndPrepareProperty drives concurrent Prepare calls
// interleaved with Drain, Status, Resume, and caller cancellation using
// deterministic seeded schedules and channel barriers (zero time.Sleep), with
// anti-vacuity assertions confirming every lifecycle state was exercised.
func TestConcurrentDrainCancelAndPrepareProperty(t *testing.T) {
	program := Program()
	host := exttest.Start(t, manifest, exttest.Serve(t, program))

	var (
		inFlight      atomic.Int32
		modelCalls    atomic.Int32
		gateCh        = make(chan struct{})
		gateMu        sync.Mutex
		blockNext     bool
		enteredNotify chan struct{}
	)

	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		modelCalls.Add(1)
		inFlight.Add(1)
		defer inFlight.Add(-1)

		gateMu.Lock()
		shouldBlock := blockNext
		entered := enteredNotify
		release := gateCh
		if shouldBlock {
			blockNext = false
			enteredNotify = nil
		}
		gateMu.Unlock()

		if shouldBlock {
			if entered != nil {
				close(entered)
			}
			<-release
		}
		return wire.ModelCompleteResult{
			Text:       "Please confirm the rollout window before Friday.",
			Model:      "fixture-model",
			StopReason: "end_turn",
			Usage:      wire.ModelUsage{Requests: 1},
		}, nil
	})

	callPrepare := func() wire.OutboundPrepareResult {
		var result wire.OutboundPrepareResult
		err := host.Call("outbound.prepare", wire.OutboundPrepareParams{
			Surface:        surfaceMessage,
			Purpose:        "review",
			Channel:        "im",
			Origin:         "main",
			Audience:       "executive",
			PrivacyScope:   "external_shared",
			Text:           "Please   confirm the rollout window before Friday.",
			RecipientCount: 1,
			Lang:           "en",
		}, &result)
		if err != nil {
			t.Errorf("outbound.prepare failed: %v", err)
		}
		return result
	}

	var (
		sawActiveNotDrained int
		sawPausedFallback   int
		sawDrainedCutover   int
		sawResumedCompose   int
	)

	rng := rand.New(rand.NewPCG(42, 9973))
	for round := 0; round < 12; round++ {
		// Arm a deterministic in-flight model call, then issue Drain while it is active.
		entered := make(chan struct{})
		release := make(chan struct{})
		gateMu.Lock()
		blockNext = true
		enteredNotify = entered
		gateCh = release
		gateMu.Unlock()

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := callPrepare()
			if res.Model != "fixture-model" {
				t.Errorf("round=%d: active call did not complete with model: %+v", round, res)
			}
		}()

		<-entered
		var draining wire.DrainResult
		if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionDrain}, &draining); err != nil {
			t.Fatalf("round=%d drain: %v", round, err)
		}
		if draining.SafeToCutover || draining.Drained {
			t.Fatalf("round=%d: active call must block SafeToCutover/Drained: %+v", round, draining)
		}
		sawActiveNotDrained++

		// Concurrent new Prepare calls during drain must fail open without invoking model.complete.
		pausedWorkers := 1 + rng.IntN(3)
		var pausedWG sync.WaitGroup
		for w := 0; w < pausedWorkers; w++ {
			pausedWG.Add(1)
			go func() {
				defer pausedWG.Done()
				res := callPrepare()
				if res.Model != "" || res.Text != "Please confirm the rollout window before Friday." {
					t.Errorf("round=%d: paused call did not fail open to baseline: %+v", round, res)
				}
			}()
		}
		pausedWG.Wait()
		sawPausedFallback += pausedWorkers

		// Release the in-flight model call and verify drain reaches SafeToCutover & Drained.
		close(release)
		wg.Wait()

		var status wire.DrainResult
		if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionStatus}, &status); err != nil {
			t.Fatalf("round=%d status: %v", round, err)
		}
		if !status.SafeToCutover || !status.Drained {
			t.Fatalf("round=%d: after in-flight finished, want drained & safe: %+v", round, status)
		}
		sawDrainedCutover++

		// Status must not alter admission; Resume re-enables model composition.
		var resumed wire.DrainResult
		if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionResume}, &resumed); err != nil || !resumed.Resumed {
			t.Fatalf("round=%d resume: %+v %v", round, resumed, err)
		}
		res := callPrepare()
		if res.Model != "fixture-model" {
			t.Fatalf("round=%d: resumed prepare did not compose: %+v", round, res)
		}
		sawResumedCompose++
	}

	// Verify canceled context with a non-nil hub fails fast before acquiring DrainGate or calling Hub.
	completer := &hubCompleter{}
	completer.drain.Enable(true)
	completer.setHub(&ext.Hub{})
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := completer.Complete(canceledCtx, engine.CompletionRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx with hub: got %v, want context.Canceled", err)
	}
	// DrainGate must remain idle (active == 0) after the short-circuited call.
	drainRes, err := completer.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
	if err != nil || !drainRes.Drained || !drainRes.SafeToCutover {
		t.Fatalf("drain after short-circuited cancel: %+v %v", drainRes, err)
	}

	if sawActiveNotDrained == 0 || sawPausedFallback == 0 || sawDrainedCutover == 0 || sawResumedCompose == 0 || modelCalls.Load() < 24 {
		t.Fatalf("anti-vacuity failure: active=%d paused=%d cutover=%d resumed=%d calls=%d",
			sawActiveNotDrained, sawPausedFallback, sawDrainedCutover, sawResumedCompose, modelCalls.Load())
	}
}
