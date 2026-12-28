package lark

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type cardActionTestCtxKey struct{}

type cardActionHookHost struct {
	Host
	onResolve func(ctx context.Context, id string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error)
	onClarify func(ctx context.Context, id, question, clientMsgID, action, chatID, messageID string, expected *time.Time) (bool, error)
	onBatch   func(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse
	onNote    func(ctx context.Context, to assistantwire.ChannelTarget, replyTo, text string)
}

func (h *cardActionHookHost) Note(ctx context.Context, to assistantwire.ChannelTarget, replyTo, text string) {
	if h.onNote != nil {
		h.onNote(ctx, to, replyTo, text)
	}
	h.Host.Note(ctx, to, replyTo, text)
}

func (h *cardActionHookHost) ResolveInteractionAt(ctx context.Context, id string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	if h.onResolve != nil {
		return h.onResolve(ctx, id, r, action, expected)
	}
	return h.Host.ResolveInteractionAt(ctx, id, r, action, expected)
}

func (h *cardActionHookHost) ClarifyInteractionAt(ctx context.Context, id, question, clientMsgID, action, chatID, messageID string, expected *time.Time) (bool, error) {
	if h.onClarify != nil {
		return h.onClarify(ctx, id, question, clientMsgID, action, chatID, messageID, expected)
	}
	return h.Host.ClarifyInteractionAt(ctx, id, question, clientMsgID, action, chatID, messageID, expected)
}

func (h *cardActionHookHost) BatchDecisionAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	if h.onBatch != nil {
		return h.onBatch(ctx, a)
	}
	return h.Host.BatchDecisionAction(ctx, a)
}

func newCardActionTestLayer(t *testing.T, ix proto.Interaction) (*Service, *cardActionHookHost, *Layer, *[]map[string]any, *sync.Mutex) {
	t.Helper()
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	var postMu sync.Mutex
	f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		m["op"] = "update_card"
		postMu.Lock()
		*posts = append(*posts, m)
		postMu.Unlock()
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		m["op"] = "post"
		postMu.Lock()
		*posts = append(*posts, m)
		postMu.Unlock()
		return map[string]any{"message_id": "om_note"}, nil
	})
	f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "interaction": ix}, nil
	})
	s := newTestService(t, f)
	s.lang = string(i18n.En)
	hook := &cardActionHookHost{Host: s}
	hook.onNote = func(_ context.Context, _ assistantwire.ChannelTarget, replyTo, text string) {
		postMu.Lock()
		*posts = append(*posts, map[string]any{"op": "note", "message_id": replyTo, "text": text})
		postMu.Unlock()
	}
	layer := New(hook, s.layer.turns.h.Start)
	return s, hook, layer, posts, &postMu
}

func TestAnswerFromCardPreservesContextTracksWorkersAndHandsOffOnCancel(t *testing.T) {
	t.Run("resolve_preserves_ctx_tracks_worker_and_updates_card_on_cancel", func(t *testing.T) {
		ix := proto.Interaction{ID: "ix-1", Kind: proto.IxPermission, ToolName: "bash"}
		s, hook, layer, posts, postMu := newCardActionTestLayer(t, ix)
		s.tmu.Lock()
		s.timings = map[string]time.Duration{"card_answer_wait": 5 * time.Second}
		s.tmu.Unlock()

		entered := make(chan struct{})
		release := make(chan struct{})
		var sawVal atomic.Value
		var finished atomic.Bool
		hook.onResolve = func(ctx context.Context, _ string, _ proto.Resolution, _ string, _ *time.Time) (assistantwire.InteractionResolveReceipt, error) {
			if v, ok := ctx.Value(cardActionTestCtxKey{}).(string); ok {
				sawVal.Store(v)
			}
			close(entered)
			<-release
			finished.Store(true)
			return assistantwire.InteractionResolveReceipt{OK: true}, nil
		}

		reqCtx, cancel := context.WithCancel(context.WithValue(context.Background(), cardActionTestCtxKey{}, "owner-proof"))
		var a botcard.CardAction
		a.Context.MessageID = "om_ix_1"
		a.Action.Value = map[string]any{"a": "ix", "id": "ix-1", "allow": "1"}

		doneResp := make(chan *botcard.CardResponse, 1)
		start := time.Now()
		go func() {
			doneResp <- layer.chat().botCardAction(reqCtx, &a, "act-1")
		}()
		<-entered
		cancel()

		var resp *botcard.CardResponse
		select {
		case resp = <-doneResp:
		case <-time.After(time.Second):
			t.Fatal("answerFromCard blocked past caller ctx cancellation instead of handing off")
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("handoff took %v, want immediate return on ctx cancel", elapsed)
		}
		if resp == nil || resp.Toast == nil || resp.Toast.Content != "Working on it…" {
			t.Fatalf("handoff resp = %+v, want Working on it…", resp)
		}
		if got, _ := sawVal.Load().(string); got != "owner-proof" {
			t.Fatalf("ResolveInteractionAt lost caller ctx value: got %q, want owner-proof", got)
		}

		// Layer.Wait must block until the resolve goroutine and its card update complete.
		waitDone := make(chan error, 1)
		go func() { waitDone <- layer.Wait(context.Background()) }()
		select {
		case err := <-waitDone:
			t.Fatalf("Layer.Wait returned early (%v) before resolve worker finished (finished=%v)", err, finished.Load())
		case <-time.After(30 * time.Millisecond):
		}

		close(release)
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("Layer.Wait: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Layer.Wait timed out")
		}
		if !finished.Load() {
			t.Fatal("resolve worker did not finish before Layer.Wait returned")
		}
		postMu.Lock()
		gotPosts := append([]map[string]any(nil), (*posts)...)
		postMu.Unlock()
		updated := false
		for _, p := range gotPosts {
			if p["op"] == "update_card" && p["message_id"] == "om_ix_1" {
				updated = true
			}
		}
		if !updated {
			t.Fatalf("pressed card was not updated asynchronously after ctx cancel: posts=%+v", gotPosts)
		}
	})

	t.Run("clarify_preserves_ctx_tracks_workers_and_hands_off_on_cancel", func(t *testing.T) {
		ix := proto.Interaction{ID: "ix-2", Kind: proto.IxPermission, CanClarify: true}
		s, hook, layer, posts, postMu := newCardActionTestLayer(t, ix)
		s.tmu.Lock()
		s.timings = map[string]time.Duration{"card_answer_wait": 5 * time.Second}
		s.tmu.Unlock()

		entered := make(chan struct{})
		release := make(chan struct{})
		var sawVal atomic.Value
		var finished atomic.Bool
		hook.onClarify = func(ctx context.Context, _, _, _, _, _, _ string, _ *time.Time) (bool, error) {
			if v, ok := ctx.Value(cardActionTestCtxKey{}).(string); ok {
				sawVal.Store(v)
			}
			close(entered)
			<-release
			finished.Store(true)
			return true, nil
		}

		reqCtx, cancel := context.WithCancel(context.WithValue(context.Background(), cardActionTestCtxKey{}, "clarify-proof"))
		var a botcard.CardAction
		a.Context.MessageID = "om_ix_2"
		a.Action.Value = map[string]any{"a": "ix", "id": "ix-2", "clarify": "1"}
		a.Action.FormValue = map[string]any{"question": "Why does it need this?"}

		doneResp := make(chan *botcard.CardResponse, 1)
		go func() {
			doneResp <- layer.chat().botCardAction(reqCtx, &a, "act-2")
		}()
		<-entered
		cancel()

		select {
		case resp := <-doneResp:
			if resp == nil || resp.Toast == nil || resp.Toast.Content != "Working on it…" {
				t.Fatalf("clarify handoff resp = %+v, want Working on it…", resp)
			}
		case <-time.After(time.Second):
			t.Fatal("clarify blocked past caller ctx cancellation")
		}
		if got, _ := sawVal.Load().(string); got != "clarify-proof" {
			t.Fatalf("ClarifyInteractionAt lost caller ctx value: got %q, want clarify-proof", got)
		}

		waitDone := make(chan error, 1)
		go func() { waitDone <- layer.Wait(context.Background()) }()
		select {
		case err := <-waitDone:
			t.Fatalf("Layer.Wait returned early (%v) while clarify worker was running", err)
		case <-time.After(30 * time.Millisecond):
		}
		close(release)
		if err := <-waitDone; err != nil {
			t.Fatalf("Layer.Wait: %v", err)
		}
		if !finished.Load() {
			t.Fatal("clarify worker did not finish before Layer.Wait returned")
		}
		postMu.Lock()
		gotPosts := append([]map[string]any(nil), (*posts)...)
		postMu.Unlock()
		if len(gotPosts) == 0 {
			t.Fatalf("clarify async note was not posted after handoff")
		}
	})
}

func TestBatchDecideSlowPathStampsWorkbenchAndHandsOffOnCancel(t *testing.T) {
	ix := proto.Interaction{ID: "ix-unused"}
	s, hook, layer, posts, postMu := newCardActionTestLayer(t, ix)
	layer.turns.wb.on.Store(true)
	s.tmu.Lock()
	s.timings = map[string]time.Duration{"card_answer_wait": 5 * time.Second}
	s.tmu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	hook.onBatch = func(context.Context, *botcard.CardAction) *botcard.CardResponse {
		close(entered)
		<-release
		c := botcard.NewCard("Decisions updated", botcard.Green, "Confirmed").Markdown("Async redrawn")
		return &botcard.CardResponse{
			Toast: &botcard.Toast{Type: "success", Content: "Confirmed"},
			Card:  c.Raw(),
		}
	}

	reqCtx, cancel := context.WithCancel(context.Background())
	var a botcard.CardAction
	a.Context.MessageID = "om_batch_cancel"
	a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}

	doneResp := make(chan *botcard.CardResponse, 1)
	go func() {
		doneResp <- layer.chat().botCardAction(reqCtx, &a, "")
	}()
	<-entered
	cancel()

	select {
	case resp := <-doneResp:
		if resp == nil || resp.Toast == nil || resp.Toast.Content != "Working on it…" {
			t.Fatalf("batch handoff resp = %+v, want Working on it…", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("batchDecideAction blocked past caller ctx cancellation")
	}

	close(release)
	if err := layer.Wait(context.Background()); err != nil {
		t.Fatalf("Layer.Wait: %v", err)
	}
	postMu.Lock()
	gotPosts := append([]map[string]any(nil), (*posts)...)
	postMu.Unlock()
	if len(gotPosts) != 1 || gotPosts[0]["op"] != "update_card" || gotPosts[0]["message_id"] != "om_batch_cancel" {
		t.Fatalf("expected 1 update_card on om_batch_cancel, got %+v", gotPosts)
	}
	cardJSON, _ := gotPosts[0]["card"].(string)
	if !strings.Contains(cardJSON, `"a":"nav"`) || !strings.Contains(cardJSON, `"to":"home"`) {
		t.Fatalf("slow async batch redraw lost workbench stamp: %s", cardJSON)
	}
}

func TestCardActionContextHandoffProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"resolve", "clarify", "batch"}).Draw(rt, "kind")
		cancelCaller := rapid.Bool().Draw(rt, "cancel_caller")
		ix := proto.Interaction{ID: "ix-prop", Kind: proto.IxPermission, CanClarify: true}
		s, hook, layer, posts, postMu := newCardActionTestLayer(t, ix)
		layer.turns.wb.on.Store(true)
		s.tmu.Lock()
		s.timings = map[string]time.Duration{"card_answer_wait": 2 * time.Second}
		s.tmu.Unlock()

		entered := make(chan struct{})
		release := make(chan struct{})
		var sawVal atomic.Value
		recordCtx := func(ctx context.Context) {
			if v, ok := ctx.Value(cardActionTestCtxKey{}).(string); ok {
				sawVal.Store(v)
			}
		}
		hook.onResolve = func(ctx context.Context, _ string, _ proto.Resolution, _ string, _ *time.Time) (assistantwire.InteractionResolveReceipt, error) {
			recordCtx(ctx)
			close(entered)
			<-release
			return assistantwire.InteractionResolveReceipt{OK: true}, nil
		}
		hook.onClarify = func(ctx context.Context, _, _, _, _, _, _ string, _ *time.Time) (bool, error) {
			recordCtx(ctx)
			close(entered)
			<-release
			return true, nil
		}
		hook.onBatch = func(ctx context.Context, _ *botcard.CardAction) *botcard.CardResponse {
			recordCtx(ctx)
			close(entered)
			<-release
			c := botcard.NewCard("Done", botcard.Green, "Done").Markdown("Body")
			return &botcard.CardResponse{Toast: &botcard.Toast{Type: "success", Content: "Done"}, Card: c.Raw()}
		}

		reqCtx, cancel := context.WithCancel(context.WithValue(context.Background(), cardActionTestCtxKey{}, "prop-proof"))
		defer cancel()

		var a botcard.CardAction
		a.Context.MessageID = "om_prop"
		switch kind {
		case "resolve":
			a.Action.Value = map[string]any{"a": "ix", "id": "ix-prop", "allow": "1"}
		case "clarify":
			a.Action.Value = map[string]any{"a": "ix", "id": "ix-prop", "clarify": "1"}
			a.Action.FormValue = map[string]any{"question": "Why?"}
		case "batch":
			a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}
		}

		doneResp := make(chan *botcard.CardResponse, 1)
		go func() { doneResp <- layer.chat().botCardAction(reqCtx, &a, "act-prop") }()
		<-entered
		if cancelCaller {
			cancel()
			select {
			case <-doneResp:
			case <-time.After(500 * time.Millisecond):
				rt.Fatalf("%s blocked past ctx cancel", kind)
			}
			close(release)
		} else {
			close(release)
			<-doneResp
		}

		if err := layer.Wait(context.Background()); err != nil {
			rt.Fatalf("Layer.Wait: %v", err)
		}
		if got, _ := sawVal.Load().(string); got != "prop-proof" {
			rt.Fatalf("%s lost ctx value: got %q", kind, got)
		}
		if cancelCaller {
			postMu.Lock()
			gotPosts := append([]map[string]any(nil), (*posts)...)
			postMu.Unlock()
			if len(gotPosts) == 0 {
				rt.Fatalf("%s did not deliver async follow-up after ctx cancel", kind)
			}
			if kind == "batch" {
				cardJSON, _ := gotPosts[0]["card"].(string)
				if !strings.Contains(cardJSON, `"a":"nav"`) {
					rt.Fatalf("batch async card missing workbench stamp: %s", cardJSON)
				}
			}
		}
	})
}
