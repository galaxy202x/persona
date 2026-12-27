package proposalbrief

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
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
	host := exttest.Start(t, Manifest, exttest.Serve(t, program))
	var calls atomic.Int32
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		// Keep the model request in flight until the real gate has answered.
		if calls.Add(1) == 1 {
			active, err := program.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
			if err != nil || active.SafeToCutover || active.Drained {
				t.Errorf("active model call: %+v %v", active, err)
			}
		}
		return wire.ModelCompleteResult{Text: validTestBrief(), Model: "fixture-model", StopReason: "end_turn", Usage: wire.ModelUsage{Requests: 1}}, nil
	})
	prepare := func() wire.OutboundPrepareResult {
		t.Helper()
		var result wire.OutboundPrepareResult
		if err := host.Call("outbound.prepare", wire.OutboundPrepareParams{Surface: surfaceDocument, Purpose: "review", Channel: "doc", Audience: "executive", Text: testProposalBody(), Ask: "Approve the migration"}, &result); err != nil {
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
	if calls.Load() != 1 || paused.Model != "" || paused.Text != "" || !slices.Contains(paused.GuardCodes, "bare_id_in_background") {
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

type stubCompleter struct {
	calls atomic.Int32
	fn    func(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

func (s *stubCompleter) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	s.calls.Add(1)
	if s.fn != nil {
		return s.fn(ctx, p)
	}
	return wire.ModelCompleteResult{Text: validTestBrief(), Model: "stub-model"}, nil
}

func TestProgramInitNilHubFailsOpenWithoutPanic(t *testing.T) {
	program := Program()
	if _, err := program.Init(t.Context(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}
	rawParams, err := json.Marshal(wire.OutboundPrepareParams{
		Surface: surfaceDocument,
		Purpose: "review",
		Channel: "doc",
		Text:    testProposalBody(),
		Ask:     "Approve the migration",
	})
	if err != nil {
		t.Fatal(err)
	}
	resAny, err := program.Namespaces[ext.OutboundNamespace](t.Context(), "prepare", rawParams)
	if err != nil {
		t.Fatalf("prepare after nil-hub init must fail open without error: %v", err)
	}
	res, ok := resAny.(wire.OutboundPrepareResult)
	if !ok {
		t.Fatalf("unexpected result type %T", resAny)
	}
	if res.Text != "" || res.Model != "" {
		t.Fatalf("nil-hub prepare must not compose: %+v", res)
	}
	if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
		t.Fatalf("deterministic guard codes missing: %v", res.GuardCodes)
	}
}

func TestPrepareCanceledContextSkipsModelAndDrain(t *testing.T) {
	h := newBriefHandler()
	stub := &stubCompleter{}
	h.engine.setCompleter(stub)
	h.engine.drain.Enable(true)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	res, err := h.Prepare(ctx, wire.OutboundPrepareParams{
		Surface: surfaceDocument,
		Purpose: "review",
		Text:    testProposalBody(),
		Ask:     "Review proposal",
	})
	if err != nil {
		t.Fatalf("canceled prepare must fail open: %v", err)
	}
	if stub.calls.Load() != 0 {
		t.Fatalf("canceled context must skip ModelComplete, got %d calls", stub.calls.Load())
	}
	if res.Text != "" {
		t.Fatalf("canceled prepare must leave candidate empty, got %q", firstRunes(res.Text, 40))
	}
	if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
		t.Fatalf("deterministic guard codes must survive cancellation: %v", res.GuardCodes)
	}
	st, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil || !st.SafeToCutover {
		t.Fatalf("drain status after canceled prepare = %+v %v, want SafeToCutover", st, err)
	}

	// Nil context must also fail open cleanly without panicking inside context.WithTimeout.
	var nilCtx context.Context
	resNil, err := h.Prepare(nilCtx, wire.OutboundPrepareParams{
		Surface: surfaceDocument,
		Purpose: "review",
		Text:    testProposalBody(),
		Ask:     "Review proposal",
	})
	if err != nil {
		t.Fatalf("nil-ctx prepare failed: %v", err)
	}
	if stub.calls.Load() != 1 || !strings.HasPrefix(resNil.Text, docBriefMarker) {
		t.Fatalf("nil-ctx prepare should fall back to Background and compose: calls=%d textPrefix=%q", stub.calls.Load(), firstRunes(resNil.Text, 40))
	}
}

func TestPreparePropagatesTighterDeadlineToModelTimeoutSeconds(t *testing.T) {
	var gotTimeout atomic.Int32
	h := newBriefHandler()
	h.engine.setCompleter(&stubCompleter{
		fn: func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			gotTimeout.Store(int32(p.TimeoutSeconds))
			return wire.ModelCompleteResult{Text: validTestBrief(), Model: "stub-model"}, nil
		},
	})

	t.Run("shorter_caller_deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(3*time.Second))
		defer cancel()
		if _, err := h.Prepare(ctx, wire.OutboundPrepareParams{
			Surface: surfaceDocument, Purpose: "review", Text: testProposalBody(), Ask: "Review",
		}); err != nil {
			t.Fatal(err)
		}
		if got := gotTimeout.Load(); got < 1 || got > 3 {
			t.Fatalf("TimeoutSeconds = %d, want in [1, 3]", got)
		}
	})

	t.Run("sub_second_deadline_clamps_to_1_never_0", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(400*time.Millisecond))
		defer cancel()
		if _, err := h.Prepare(ctx, wire.OutboundPrepareParams{
			Surface: surfaceDocument, Purpose: "review", Text: testProposalBody(), Ask: "Review",
		}); err != nil {
			t.Fatal(err)
		}
		if got := gotTimeout.Load(); got != 1 {
			t.Fatalf("TimeoutSeconds = %d, want 1 (never 0)", got)
		}
	})

	t.Run("longer_caller_deadline_caps_at_docBriefTimeout", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(5*time.Minute))
		defer cancel()
		if _, err := h.Prepare(ctx, wire.OutboundPrepareParams{
			Surface: surfaceDocument, Purpose: "review", Text: testProposalBody(), Ask: "Review",
		}); err != nil {
			t.Fatal(err)
		}
		if got := gotTimeout.Load(); got != int32(docBriefTimeout/time.Second) {
			t.Fatalf("TimeoutSeconds = %d, want %d", got, int32(docBriefTimeout/time.Second))
		}
	})
}

func TestPrepareSkipsModelWhenBodyExceedsEnvelopeBudget(t *testing.T) {
	h := newBriefHandler()
	stub := &stubCompleter{}
	h.engine.setCompleter(stub)

	// 99,800 runes fits within the 100,000-rune wire input limit, but cannot fit
	// even the shortest valid enveloped brief (>= 300 runes + marker + separator).
	hugeBody := "# Oversized Proposal\n\n## Background\nTicket 1002317 needs review.\n\n" +
		strings.Repeat("a", 99800)
	res, err := h.Prepare(t.Context(), wire.OutboundPrepareParams{
		Surface: surfaceDocument,
		Purpose: "review",
		Text:    hugeBody,
		Ask:     "Approve",
	})
	if err != nil {
		t.Fatalf("oversized body must fail open: %v", err)
	}
	if stub.calls.Load() != 0 {
		t.Fatalf("unreturnable envelope must skip ModelComplete, got %d calls", stub.calls.Load())
	}
	if res.Text != "" {
		t.Fatalf("oversized body must leave out.Text empty")
	}
	if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
		t.Fatalf("deterministic prechecks must still run: %v", res.GuardCodes)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("OutboundPrepareResult", raw); err != nil {
		t.Fatalf("OutboundPrepareResult schema violation: %v", err)
	}
}
