package lark

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type hookHandoffHost struct {
	Host
	onRaise func(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (string, error)
}

func (h *hookHandoffHost) RaiseHandoffDecision(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (string, error) {
	if h.onRaise != nil {
		return h.onRaise(ctx, handoff, req)
	}
	return h.Host.RaiseHandoffDecision(ctx, handoff, req)
}

func handoffRaceReady(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f, _ := feishuHub("ou_owner", time.Unix(100, 0))
	f.answerApp(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
		return map[string]any{"message_id": "om_posted"}, nil
	})
	f.answerApp(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	s.ch().hello = assistantwire.Hello{Owner: "Ada", Locale: "en"}
	return s, f
}

func TestHandoffConcurrentToolCallsDirectPostsOnce(t *testing.T) {
	s, f := handoffRaceReady(t)
	ctx := context.Background()
	if err := s.chat().handoffPut(ctx, &handoffRecord{
		ID:         "bh_direct_race",
		ChatID:     "oc_group",
		SenderName: "Bo",
		Question:   "status?",
		State:      "accepted",
		ExpiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	var postCalls, endCalls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	f.answerAppBlocking(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
		n := postCalls.Add(1)
		entered <- struct{}{}
		if n == 1 {
			<-release
		}
		return map[string]any{"message_id": "om_posted"}, nil
	})
	f.answerAppBlocking(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
		endCalls.Add(1)
		return map[string]any{}, nil
	})

	results := make([]proto.ToolResult, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = s.layer.HandoffToolCall(ctx, "bh_direct_race", botGroupReplyTool, json.RawMessage(`{"text":"first answer"}`))
	}()
	<-entered
	results[1] = s.layer.HandoffToolCall(ctx, "bh_direct_race", botGroupReplyTool, json.RawMessage(`{"text":"second answer"}`))
	close(release)
	wg.Wait()

	if got := postCalls.Load(); got != 1 {
		t.Fatalf("FeishuText called %d times, want 1", got)
	}
	if got := endCalls.Load(); got != 0 {
		t.Fatalf("FeishuHandoffEnd called %d times, want 0", got)
	}
	var okCount, errCount int
	for _, r := range results {
		if r.IsError {
			errCount++
		} else {
			okCount++
		}
	}
	if okCount != 1 || errCount != 1 {
		t.Fatalf("want 1 success and 1 refusal, got ok=%d err=%d results=%+v", okCount, errCount, results)
	}
	if got := s.chat().handoffGet("bh_direct_race"); got.State != handoffStatePosted {
		t.Fatalf("final state = %q, want %q", got.State, handoffStatePosted)
	}
}

func TestHandoffConcurrentToolCallsConfirmRaisesSingleDecision(t *testing.T) {
	s, _ := handoffReady(t)
	ctx := context.Background()
	if err := s.chat().handoffPut(ctx, &handoffRecord{
		ID:         "bh_confirm_race",
		ChatID:     "oc_group",
		SenderName: "Bo",
		Question:   "deploy?",
		Confirm:    true,
		State:      "accepted",
		ExpiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	var raiseCalls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	baseHost := s.layer.turns.h.Host
	s.layer.turns.h.Host = &hookHandoffHost{
		Host: baseHost,
		onRaise: func(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (string, error) {
			n := raiseCalls.Add(1)
			entered <- struct{}{}
			if n == 1 {
				<-release
			}
			return baseHost.RaiseHandoffDecision(ctx, handoff, req)
		},
	}

	results := make([]proto.ToolResult, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = s.layer.HandoffToolCall(ctx, "bh_confirm_race", botGroupReplyTool, json.RawMessage(`{"text":"draft one"}`))
	}()
	<-entered
	results[1] = s.layer.HandoffToolCall(ctx, "bh_confirm_race", botGroupReplyTool, json.RawMessage(`{"text":"draft two"}`))
	close(release)
	wg.Wait()

	if got := raiseCalls.Load(); got != 1 {
		t.Fatalf("RaiseHandoffDecision called %d times, want 1", got)
	}
	var okCount, errCount int
	for _, r := range results {
		if r.IsError {
			errCount++
		} else {
			okCount++
		}
	}
	if okCount != 1 || errCount != 1 {
		t.Fatalf("want 1 held and 1 refusal, got ok=%d err=%d results=%+v", okCount, errCount, results)
	}
	held := s.chat().handoffGet("bh_confirm_race")
	if held.State != handoffStateWaiting || held.DecisionID == "" {
		t.Fatalf("held = %+v", held)
	}
}

func TestHandoffDecidedConcurrencyAndExpiry(t *testing.T) {
	t.Run("duplicate_approve_posts_once", func(t *testing.T) {
		s, f := handoffRaceReady(t)
		ctx := context.Background()
		if err := s.chat().handoffPut(ctx, &handoffRecord{
			ID:         "bh_dup_decide",
			ChatID:     "oc_group",
			Confirm:    true,
			State:      handoffStateWaiting,
			DecisionID: "odc_1",
			Draft:      "approved draft",
			PostLabel:  "Post the reply",
			ExpiresAt:  time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		var postCalls, endCalls atomic.Int32
		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		f.answerAppBlocking(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
			n := postCalls.Add(1)
			entered <- struct{}{}
			if n == 1 {
				<-release
			}
			return map[string]any{"message_id": "om_posted"}, nil
		})
		f.answerAppBlocking(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
			endCalls.Add(1)
			return map[string]any{}, nil
		})

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.layer.HandoffDecided(ctx, "bh_dup_decide", "Post the reply")
		}()
		<-entered
		s.layer.HandoffDecided(ctx, "bh_dup_decide", "Post the reply")
		close(release)
		wg.Wait()

		if postCalls.Load() != 1 || endCalls.Load() != 0 {
			t.Fatalf("postCalls=%d endCalls=%d, want 1 and 0", postCalls.Load(), endCalls.Load())
		}
		if got := s.chat().handoffGet("bh_dup_decide"); got.State != handoffStatePosted {
			t.Fatalf("final state = %q, want %q", got.State, handoffStatePosted)
		}
	})

	t.Run("tick_does_not_expire_inflight_approved_post", func(t *testing.T) {
		s, f := handoffRaceReady(t)
		ctx := context.Background()
		if err := s.chat().handoffPut(ctx, &handoffRecord{
			ID:         "bh_tick_race",
			ChatID:     "oc_group",
			Confirm:    true,
			State:      handoffStateWaiting,
			DecisionID: "odc_tick",
			Draft:      "approved draft",
			PostLabel:  "Post the reply",
			ExpiresAt:  time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		var postCalls, endCalls atomic.Int32
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		f.answerAppBlocking(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
			postCalls.Add(1)
			entered <- struct{}{}
			<-release
			return map[string]any{"message_id": "om_posted"}, nil
		})
		f.answerAppBlocking(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
			endCalls.Add(1)
			return map[string]any{}, nil
		})

		done := make(chan struct{})
		go func() {
			defer close(done)
			s.layer.HandoffDecided(ctx, "bh_tick_race", "Post the reply")
		}()
		<-entered

		// Simulate wall-clock passing ExpiresAt while FeishuText is in flight, then run HandoffTick.
		b := s.chat().t.handoffs()
		b.mu.Lock()
		b.records["bh_tick_race"].ExpiresAt = time.Now().Add(-time.Minute)
		b.mu.Unlock()
		s.layer.HandoffTick(ctx)

		close(release)
		<-done

		if postCalls.Load() != 1 {
			t.Fatalf("postCalls=%d, want 1", postCalls.Load())
		}
		if endCalls.Load() != 0 {
			t.Fatalf("HandoffTick fired FeishuHandoffEnd (%d) while approved post was in flight", endCalls.Load())
		}
		if len(s.handoffs().withdrawn) != 0 {
			t.Fatalf("HandoffTick withdrew decision while approved post was in flight: %v", s.handoffs().withdrawn)
		}
		if got := s.chat().handoffGet("bh_tick_race"); got.State != handoffStatePosted {
			t.Fatalf("final state = %q, want %q", got.State, handoffStatePosted)
		}
	})

	t.Run("approve_after_expiry_does_not_post", func(t *testing.T) {
		s, f := handoffRaceReady(t)
		ctx := context.Background()
		if err := s.chat().handoffPut(ctx, &handoffRecord{
			ID:         "bh_late_approve",
			ChatID:     "oc_group",
			Confirm:    true,
			State:      handoffStateWaiting,
			DecisionID: "odc_late",
			Draft:      "expired draft",
			PostLabel:  "Post the reply",
			ExpiresAt:  time.Now().Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		var postCalls, endCalls atomic.Int32
		f.answerApp(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
			postCalls.Add(1)
			return map[string]any{"message_id": "om_posted"}, nil
		})
		f.answerApp(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
			endCalls.Add(1)
			return map[string]any{}, nil
		})

		s.layer.HandoffDecided(ctx, "bh_late_approve", "Post the reply")

		if postCalls.Load() != 0 {
			t.Fatalf("expired handoff posted on late approval (postCalls=%d)", postCalls.Load())
		}
		if endCalls.Load() != 1 {
			t.Fatalf("expected 1 FeishuHandoffEnd(expired), got %d", endCalls.Load())
		}
		if got := s.chat().handoffGet("bh_late_approve"); got.State != handoffStateClosed {
			t.Fatalf("final state = %q, want %q", got.State, handoffStateClosed)
		}
	})
}

func TestHandoffHoldDoesNotResurrectClosedHandoff(t *testing.T) {
	s, _ := handoffReady(t)
	ctx := context.Background()
	if err := s.chat().handoffPut(ctx, &handoffRecord{
		ID:         "bh_closed_during_raise",
		ChatID:     "oc_group",
		SenderName: "Bo",
		Question:   "deploy?",
		Confirm:    true,
		State:      "accepted",
		ExpiresAt:  time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	baseHost := s.layer.turns.h.Host
	s.layer.turns.h.Host = &hookHandoffHost{
		Host: baseHost,
		onRaise: func(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (string, error) {
			// Expire/close the handoff while RaiseHandoffDecision is in flight.
			b := s.chat().t.handoffs()
			b.mu.Lock()
			b.records[handoff].ExpiresAt = time.Now().Add(-time.Minute)
			b.mu.Unlock()
			return baseHost.RaiseHandoffDecision(ctx, handoff, req)
		},
	}

	res := s.layer.HandoffToolCall(ctx, "bh_closed_during_raise", botGroupReplyTool, json.RawMessage(`{"text":"too late"}`))
	if !res.IsError {
		t.Fatalf("expected error result when handoff expired during RaiseHandoffDecision, got %+v", res)
	}
	got := s.chat().handoffGet("bh_closed_during_raise")
	if got.State != handoffStateClosed {
		t.Fatalf("state = %q, want %q (must not resurrect to waiting)", got.State, handoffStateClosed)
	}
	if len(s.handoffs().withdrawn) != 1 || s.handoffs().withdrawn[0] != "odc_1" {
		t.Fatalf("orphan decision odc_1 was not withdrawn: %v", s.handoffs().withdrawn)
	}
}

func TestRapidHandoffStateMachineConcurrencyInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, f := handoffRaceReady(t)
		ctx := context.Background()
		confirm := rapid.Bool().Draw(rt, "confirm")
		expired := rapid.Bool().Draw(rt, "expired")
		exp := time.Now().Add(time.Hour)
		if expired {
			exp = time.Now().Add(-time.Minute)
		}
		if err := s.chat().handoffPut(ctx, &handoffRecord{
			ID:         "bh_rapid",
			ChatID:     "oc_group",
			SenderName: "Bo",
			Question:   "q?",
			Confirm:    confirm,
			State:      "accepted",
			ExpiresAt:  exp,
		}); err != nil {
			rt.Fatal(err)
		}

		var postCalls, endCalls, raiseCalls atomic.Int32
		f.answerApp(AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) {
			postCalls.Add(1)
			return map[string]any{"message_id": "om_posted"}, nil
		})
		f.answerApp(AppFeishu, assistantwire.FeishuHandoffEnd, func(json.RawMessage) (any, error) {
			endCalls.Add(1)
			return map[string]any{}, nil
		})
		baseHost := s.layer.turns.h.Host
		s.layer.turns.h.Host = &hookHandoffHost{
			Host: baseHost,
			onRaise: func(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (string, error) {
				raiseCalls.Add(1)
				return baseHost.RaiseHandoffDecision(ctx, handoff, req)
			},
		}

		// Batch 1: concurrent tool calls + optional tick.
		toolWorkers := rapid.IntRange(2, 4).Draw(rt, "toolWorkers")
		runTick1 := rapid.Bool().Draw(rt, "runTick1")
		var wg sync.WaitGroup
		for i := 0; i < toolWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.layer.HandoffToolCall(ctx, "bh_rapid", botGroupReplyTool, json.RawMessage(`{"text":"hello"}`))
			}()
		}
		if runTick1 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.layer.HandoffTick(ctx)
			}()
		}
		wg.Wait()

		// Batch 2: concurrent decisions + tick if waiting (or even if already settled).
		cur := s.chat().handoffGet("bh_rapid")
		approve := rapid.Bool().Draw(rt, "approve")
		opt := "Don't post"
		if approve && cur.PostLabel != "" {
			opt = cur.PostLabel
		}
		decideWorkers := rapid.IntRange(1, 3).Draw(rt, "decideWorkers")
		for i := 0; i < decideWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.layer.HandoffDecided(ctx, "bh_rapid", opt)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.layer.HandoffTick(ctx)
		}()
		wg.Wait()

		posts := postCalls.Load()
		ends := endCalls.Load()
		raises := raiseCalls.Load()
		final := s.chat().handoffGet("bh_rapid")

		if posts > 1 {
			rt.Fatalf("posted %d times, want <= 1", posts)
		}
		if raises > 1 {
			rt.Fatalf("raised %d decisions, want <= 1", raises)
		}
		if ends > 1 {
			rt.Fatalf("ended %d times, want <= 1", ends)
		}
		if posts > 0 && ends > 0 {
			rt.Fatalf("both posted (%d) and ended (%d)", posts, ends)
		}
		if posts == 1 && final.State != handoffStatePosted {
			rt.Fatalf("posted=1 but state=%q", final.State)
		}
		if ends == 1 && final.State != handoffStateClosed {
			rt.Fatalf("ended=1 but state=%q", final.State)
		}
		if expired && posts > 0 {
			rt.Fatalf("expired handoff posted (%d)", posts)
		}
	})
}
