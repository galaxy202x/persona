package lark

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

func TestProgressTransientCardKitBacksOffWithoutRedundantPatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"rate_limit_429", feishuAPIError(429)},
		{"rate_limit_230429", feishuAPIError(230429)},
		{"server_503", errors.New("feishu stream card: HTTP 503")},
		{"transport_blip", feishuAPIError(feishuTransport)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := feishuHub("ou_a", time.Unix(100, 0))
			failStream := false
			f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
				return map[string]any{"card_id": "card_ent_1"}, nil
			})
			f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) {
				return map[string]any{}, nil
			})
			f.answerApp(AppFeishu, FeishuCardStream, func(json.RawMessage) (any, error) {
				if failStream {
					return nil, tc.err
				}
				return map[string]any{}, nil
			})
			s := newTestService(t, f)
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			s.chans.now = func() time.Time { return now }

			r := &channel.Run{
				ID:      "run_kit_transient",
				Channel: channel.Feishu,
				Label:   "Persona",
				ReplyTo: "om_user_1",
				Ext:     map[string]string{"cot_off": "1"},
			}
			s.chans.mu.Lock()
			s.chans.live[r.ID] = newLive()
			s.chans.st.Runs = []*channel.Run{r}
			s.chans.mu.Unlock()

			ctx := context.Background()
			sink := s.sink()
			steps := []string{"Read `main.go`"}

			// Tick 1: creates CardKit entity and posts progress card.
			sink.progress(ctx, r, time.Second, steps, "Step 1")
			prog := sink.s.live(r.ID)
			if prog == nil || prog.kit == nil || prog.kit.id != "card_ent_1" {
				t.Fatalf("expected active CardKit entity, got prog=%+v", prog)
			}
			sentAfterTick1 := prog.sentCard

			// Tick 2: transient failure on CardKit stream backs off without disabling CardKit or firing PATCH.
			failStream = true
			sink.progress(ctx, r, time.Second, steps, "Step 1, Step 2")
			if prog.kit.off {
				t.Fatal("transient CardKit failure permanently disabled CardKit")
			}
			if !prog.quietUntil.Equal(now.Add(cardBackoffFirst)) {
				t.Fatalf("quietUntil = %v, want %v", prog.quietUntil, now.Add(cardBackoffFirst))
			}
			if prog.sentCard != sentAfterTick1 {
				t.Fatal("failed transient update must not advance prog.sentCard")
			}
			if patches := f.appParams(AppFeishu, FeishuUpdateCard); len(patches) != 0 {
				t.Fatalf("expected 0 redundant FeishuUpdateCard PATCH calls, got %d", len(patches))
			}

			// Tick 3: inside quiet window, neither CardKit nor PATCH is called.
			now = now.Add(2 * time.Second)
			sink.progress(ctx, r, time.Second, steps, "Step 1, Step 2, Step 3")
			if streams := f.appParams(AppFeishu, FeishuCardStream); len(streams) != 1 {
				t.Fatalf("FeishuCardStream calls during quiet window = %d, want 1", len(streams))
			}
			if patches := f.appParams(AppFeishu, FeishuUpdateCard); len(patches) != 0 {
				t.Fatalf("FeishuUpdateCard calls during quiet window = %d, want 0", len(patches))
			}

			// Tick 4: after quiet window expires, CardKit resumes even if card text matches Tick 2.
			now = now.Add(cardBackoffFirst)
			failStream = false
			sink.progress(ctx, r, time.Second, steps, "Step 1, Step 2")
			if streams := f.appParams(AppFeishu, FeishuCardStream); len(streams) != 2 {
				t.Fatalf("FeishuCardStream calls after quiet window = %d, want 2", len(streams))
			}
			if prog.backoff != 0 {
				t.Fatalf("prog.backoff = %v after recovery, want 0", prog.backoff)
			}
			if prog.kit.streamed != "Step 1, Step 2" {
				t.Fatalf("prog.kit.streamed = %q, want %q", prog.kit.streamed, "Step 1, Step 2")
			}
			if patches := f.appParams(AppFeishu, FeishuUpdateCard); len(patches) != 0 {
				t.Fatalf("FeishuUpdateCard calls after recovery = %d, want 0", len(patches))
			}
		})
	}
}

func TestProgressForgetsUneditableAndNotCardMessages(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"not_a_card_230001", errors.New("feishu update card: 230001 This message is NOT a card")},
		{"only_interactive_230001", errors.New("feishu update card: 230001 Only interactive messages can be updated")},
		{"uneditable_230031_text", errors.New("feishu update card: 230031 message cannot be edited")},
		{"uneditable_230031_rpc", feishuAPIError(230031)},
		{"withdrawn_230011", errors.New("feishu update card: 230011 The message was withdrawn")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := feishuHub("ou_a", time.Unix(100, 0))
			f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
				return nil, feishuAPIError(99991672)
			})
			var updatedIDs []string
			f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
				var p struct {
					MessageID string `json:"message_id"`
				}
				_ = json.Unmarshal(raw, &p)
				updatedIDs = append(updatedIDs, p.MessageID)
				if p.MessageID == "om_stale" {
					return nil, tc.err
				}
				return map[string]any{}, nil
			})
			f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
				return map[string]any{"message_id": "om_fresh"}, nil
			})
			s := newTestService(t, f)
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			s.chans.now = func() time.Time { return now }

			r := &channel.Run{
				ID:      "run_uneditable",
				Channel: channel.Feishu,
				Label:   "Persona",
				ReplyTo: "om_user_1",
				Ext:     map[string]string{"card": "om_stale", "cot_off": "1"},
			}
			s.chans.mu.Lock()
			s.chans.live[r.ID] = newLive()
			s.chans.st.Runs = []*channel.Run{r}
			s.chans.mu.Unlock()

			ctx := context.Background()
			sink := s.sink()

			// Tick 1: PATCH against om_stale fails permanently and forgets the stale progress card.
			sink.progress(ctx, r, 2*time.Second, []string{"Inspect"}, "Working")
			if r.Ext["card"] != "" || r.Ext["card_id"] != "" {
				t.Fatalf("after uneditable PATCH, ext = %+v, want card and card_id cleared", r.Ext)
			}
			if len(updatedIDs) != 1 || updatedIDs[0] != "om_stale" {
				t.Fatalf("tick 1 updatedIDs = %v, want [om_stale]", updatedIDs)
			}
			if posts := f.appParams(AppFeishu, FeishuPost); len(posts) != 0 {
				t.Fatalf("tick 1 FeishuPost calls = %d, want 0", len(posts))
			}

			// Tick 2: posts a fresh progress card instead of looping PATCH against om_stale.
			sink.progress(ctx, r, 4*time.Second, []string{"Inspect"}, "Still working")
			if r.Ext["card"] != "om_fresh" {
				t.Fatalf("after tick 2, r.Ext[card] = %q, want om_fresh", r.Ext["card"])
			}
			if posts := f.appParams(AppFeishu, FeishuPost); len(posts) != 1 {
				t.Fatalf("tick 2 FeishuPost calls = %d, want 1", len(posts))
			}
			if len(updatedIDs) != 1 {
				t.Fatalf("tick 2 must not PATCH om_stale again, updatedIDs = %v", updatedIDs)
			}

			// Tick 3: updates target the fresh card cleanly.
			sink.progress(ctx, r, 6*time.Second, []string{"Inspect", "Verify"}, "Almost done")
			if len(updatedIDs) != 2 || updatedIDs[1] != "om_fresh" {
				t.Fatalf("tick 3 updatedIDs = %v, want [om_stale om_fresh]", updatedIDs)
			}
		})
	}
}
