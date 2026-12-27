package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Each progress card's answer has a key of its own: a held run answers every turn under a new card.
func TestAnswerKey(t *testing.T) {
	a, b := answerKey("run1", "om_1"), answerKey("run1", "om_2")
	if a == b || a != answerKey("run1", "om_1") || len(a) > 50 || !strings.HasPrefix(a, "ans-") {
		t.Fatalf("keys %q %q", a, b)
	}
}

func TestFeishuEndCardLocales(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, end := range []channel.End{channel.EndDone, channel.EndStopped, channel.EndError, channel.EndGaveUp,
			channel.EndGone, channel.EndOffline, channel.EndRecalled, channel.EndUnrelated} {
			name := string(end)
			if end == channel.EndDone {
				name = "done"
			}
			t.Run(string(lang)+"/"+name, func(t *testing.T) {
				want := i18n.T(lang, "assistant-feishu.end_"+name)
				foot := endFoot(lang, "Persona", time.Second, 1, true, end)
				c := botcard.NewCard("", "", foot).Note(foot)
				endHeader(lang, c, end)
				if strings.Contains(c.JSON(), "assistant-feishu.") || !strings.HasPrefix(foot, want+" · ") {
					t.Fatalf("unlocalized ending: %s", c.JSON())
				}
				if end == channel.EndDone {
					if c.Header != nil {
						t.Fatalf("normal completion gained a header: %s", c.JSON())
					}
				} else if c.Header == nil || c.Header.Title.Content != want {
					t.Fatalf("ending header: %s", c.JSON())
				}
			})
		}
	}
}

// Each piece of a /read answer has a key of its own, and a held run's later turn other keys.
func TestReadAnswerKey(t *testing.T) {
	turn := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	a := readAnswerKey("run1", turn, 0)
	if a != readAnswerKey("run1", turn, 0) || len(a) > 46 || !strings.HasPrefix(a, "rd-") {
		t.Fatalf("key %q", a)
	}
	seen := map[string]bool{a: true}
	for _, k := range []string{readAnswerKey("run1", turn, 1), readAnswerKey("run1", turn.Add(time.Minute), 0), readAnswerKey("run2", turn, 0)} {
		if seen[k] {
			t.Fatalf("key %q repeats", k)
		}
		seen[k] = true
	}
}

// Topic progress cards and final answers record bot-sent message IDs as visible anchors and fall back to another
// visible anchor in the same topic on 230011/230110/230050 without ever leaking to the group main timeline.
func TestTopicTurnVisibleAnchorFallback(t *testing.T) {
	t.Run("progress_card_falls_back_on_230050_and_remembers_bot_message", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu card create: disabled in test")
		})
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p struct {
				ReplyTo string `json:"reply_to"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.ReplyTo == "om_root_invisible" {
				return nil, errors.New("feishu reply: 230050 The message is invisible to the operator")
			}
			return map[string]any{"message_id": "om_bot_prog"}, nil
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_visible")
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_root_invisible")

		r := &channel.Run{
			ID:      "run_topic_prog",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_root_invisible",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "cot_off": "1"},
		}
		s.chans.mu.Lock()
		s.chans.live[r.ID] = newLive()
		s.chans.mu.Unlock()

		s.sink().progress(ctx, r, 2*time.Second, []string{"Inspect logs"}, "Working")

		posts := f.appParams(AppFeishu, FeishuPost)
		if len(posts) != 2 {
			t.Fatalf("FeishuPost calls = %d, want 2 (%+v)", len(posts), posts)
		}
		if posts[0]["reply_to"] != "om_root_invisible" || posts[1]["reply_to"] != "om_visible" {
			t.Fatalf("reply targets = %v -> %v", posts[0]["reply_to"], posts[1]["reply_to"])
		}
		if posts[1]["chat_id"] != testChat || posts[1]["in_thread"] != true || posts[1]["no_detour"] != true {
			t.Fatalf("fallback progress card escaped topic: %+v", posts[1])
		}
		if got := s.chat().topicMessage(ctx, testChat, testThread); got != "om_bot_prog" {
			t.Fatalf("primary anchor = %q, want om_bot_prog", got)
		}
		if next := s.chat().nextTopicAnchor(ctx, testChat, testThread, "om_bot_prog"); next != "om_visible" {
			t.Fatalf("backup anchor = %q, want om_visible", next)
		}
	})

	t.Run("cardkit_progress_card_falls_back_on_230050_without_leaking_card_id", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
			return map[string]any{"card_id": "card_ent_1"}, nil
		})
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p struct {
				ReplyTo string `json:"reply_to"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.ReplyTo == "om_root_invisible" {
				return nil, errors.New("feishu reply: 230050 The message is invisible to the operator")
			}
			return map[string]any{"message_id": "om_bot_prog_fb"}, nil
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_visible")
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_root_invisible")

		r := &channel.Run{
			ID:      "run_topic_kit_fb",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_root_invisible",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "cot_off": "1"},
		}
		s.chans.mu.Lock()
		s.chans.live[r.ID] = newLive()
		s.chans.mu.Unlock()

		s.sink().progress(ctx, r, 2*time.Second, []string{"Inspect logs"}, "Working")

		posts := f.appParams(AppFeishu, FeishuPost)
		if len(posts) != 2 || posts[1]["reply_to"] != "om_visible" || posts[1]["in_thread"] != true || posts[1]["no_detour"] != true {
			t.Fatalf("unexpected posts = %+v", posts)
		}
		if r.Ext["card"] != "om_bot_prog_fb" || r.Ext["card_id"] != "" {
			t.Fatalf("run ext = %+v", r.Ext)
		}
		if got := s.chat().topicMessage(ctx, testChat, testThread); got != "om_bot_prog_fb" {
			t.Fatalf("primary anchor = %q, want om_bot_prog_fb", got)
		}
	})

	t.Run("final_answer_falls_back_on_230011_stays_in_thread_and_remembers_bot_message", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p struct {
				ReplyTo string `json:"reply_to"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.ReplyTo == "om_recalled" {
				return nil, errors.New("feishu reply: 230011 The message has been withdrawn")
			}
			return map[string]any{"message_id": "om_bot_ans"}, nil
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_bot_prev")
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_recalled")

		r := &channel.Run{
			ID:      "run_topic_ans",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_recalled",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "cot_off": "1"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(ctx, r, "All checks passed.", "", 3*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
			t.Fatalf("answer error: %v", err)
		}
		if !delivery.Complete {
			t.Fatal("delivery.Complete = false, want true")
		}
		posts := f.appParams(AppFeishu, FeishuPost)
		if len(posts) != 2 {
			t.Fatalf("FeishuPost calls = %d, want 2 (%+v)", len(posts), posts)
		}
		if posts[0]["reply_to"] != "om_recalled" || posts[1]["reply_to"] != "om_bot_prev" {
			t.Fatalf("reply targets = %v -> %v", posts[0]["reply_to"], posts[1]["reply_to"])
		}
		if posts[1]["chat_id"] != testChat || posts[1]["in_thread"] != true || posts[1]["no_detour"] != true {
			t.Fatalf("fallback answer escaped topic: %+v", posts[1])
		}
		if got := s.chat().topicMessage(ctx, testChat, testThread); got != "om_bot_ans" {
			t.Fatalf("primary anchor = %q, want om_bot_ans", got)
		}
	})

	t.Run("answer_new_card_fallback_derives_uuid_and_stays_in_thread", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
			return FeishuStatus{
				Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
				Features: FeishuFeatures{Main: true, Cards: true, AnswerNewCard: true},
			}, nil
		})
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p struct {
				ReplyTo string `json:"reply_to"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.ReplyTo == "om_recalled" {
				return nil, errors.New("feishu reply: 230110 The message was deleted")
			}
			return map[string]any{"message_id": "om_bot_newcard"}, nil
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_prog_1")
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_recalled")

		r := &channel.Run{
			ID:      "run_topic_newcard",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_recalled",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "card": "om_prog_1", "cot_off": "1"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(ctx, r, "Done.", "", 2*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
			t.Fatalf("answer error: %v", err)
		}
		if !delivery.Complete {
			t.Fatal("delivery.Complete = false, want true")
		}
		posts := f.appParams(AppFeishu, FeishuPost)
		if len(posts) != 2 {
			t.Fatalf("FeishuPost calls = %d, want 2 (%+v)", len(posts), posts)
		}
		firstUUID, _ := posts[0]["uuid"].(string)
		secondUUID, _ := posts[1]["uuid"].(string)
		if secondUUID != firstUUID+":fb" || len(secondUUID) > 50 {
			t.Fatalf("derived uuid = %q (base %q)", secondUUID, firstUUID)
		}
		if posts[1]["reply_to"] != "om_prog_1" || posts[1]["in_thread"] != true || posts[1]["no_detour"] != true {
			t.Fatalf("unexpected fallback post: %+v", posts[1])
		}
	})

	t.Run("non_anchor_error_230002_does_not_retry", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu reply: 230002 bot is not in chat")
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_visible")
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_latest")

		r := &channel.Run{
			ID:      "run_topic_230002",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_latest",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "cot_off": "1"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(ctx, r, "Answer.", "", 2*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
			t.Fatalf("answer error: %v", err)
		}
		if delivery.Complete {
			t.Fatal("delivery.Complete = true, want false")
		}
		if posts := f.appParams(AppFeishu, FeishuPost); len(posts) != 1 {
			t.Fatalf("FeishuPost calls = %d, want 1 on 230002", len(posts))
		}
	})

	t.Run("no_fallback_never_detours_to_main_timeline", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu reply: 230011 The message has been withdrawn")
		})
		s := newTestService(t, f)
		ctx := context.Background()
		s.chat().rememberTopicMessage(ctx, testChat, testThread, "om_only")

		r := &channel.Run{
			ID:      "run_topic_nofb",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_only",
			Ext:     map[string]string{"chat": testChat, "thread": testThread, "cot_off": "1"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(ctx, r, "Answer.", "", 2*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
			t.Fatalf("answer error: %v", err)
		}
		posts := f.appParams(AppFeishu, FeishuPost)
		if len(posts) != 1 || posts[0]["in_thread"] != true || posts[0]["no_detour"] != true {
			t.Fatalf("unexpected posts without fallback: %+v", posts)
		}
		if got := s.chat().topicMessage(ctx, testChat, testThread); got != "" {
			t.Fatalf("recalled sole anchor still stored: %q", got)
		}
	})
}
