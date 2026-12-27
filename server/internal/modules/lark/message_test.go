package lark

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/compat"
)

// contextBlocks are the context blocks a message to a conversation carries (the core's stripContext takes them off).
var (
	contextBlock = regexp.MustCompile(`(?s)<` + compat.ContextPattern() + `\b[^>]*>.*?</` + compat.ContextPattern() + `>`)
	contextOpen  = regexp.MustCompile(`<` + compat.ContextPattern() + `\b`)
)

// stripContext is what the owner said, the context blocks taken off (the core's channels_plugin.go).
func stripContext(s string) string {
	s = contextBlock.ReplaceAllString(s, "")
	if loc := contextOpen.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	return strings.TrimSpace(s)
}

// A group reply cannot import another person's quote or a private to-do into this turn: in a topic the message goes as
// said, with the owner and the place named in the owner's language, nothing is read of the message it replies to, the
// reminder's to-do is not looked up, and the run answers into the topic. (The assistant's
// TestChannelOwnerAndAudienceAcrossLocales checks the private deliveries.)
func TestTopicDeliveryImportsNothingAcrossLocales(t *testing.T) {
	for _, tc := range []struct{ locale, owner, topic string }{
		{"en", "The user", "Lark group topic"},
		{"ja", "ユーザー", "Lark のグループトピック"},
		{"zh-Hans", "用户", "飞书群里的话题"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			f := newFakeHub()
			s := newTestService(t, f)
			s.ch().hello.Locale = tc.locale
			var ev botcard.MessageEvent
			ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType, ev.Message.ThreadID = "topic_42", testChat, "group", testThread
			ev.Message.RootID, ev.Message.ParentID = "om_root", "other_42"
			ev.Message.MessageType, ev.Message.Content = "text", `{"text":"Buenos días."}`
			target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1", TodoID: "private_42"}
			if err := s.chat().botSendIn(context.Background(), &ev, botcard.Content{Text: "Buenos días.", Forward: true}, target,
				&feishuTopic{Chat: testChat, Thread: testThread}); err != nil {
				t.Fatal(err)
			}
			runs := s.ch().started
			if len(runs) != 1 {
				t.Fatalf("runs %+v", runs)
			}
			text := runs[0].text
			if stripContext(text) != "Buenos días." || !strings.Contains(text, tc.owner) || !strings.Contains(text, tc.topic) ||
				len(f.appParams(AppFeishu, FeishuMessages)) != 0 || strings.Contains(text, "private_42") ||
				runs[0].ext["chat"] != testChat || runs[0].ext["thread"] != testThread {
				t.Fatalf("topic delivery: %q, %+v", text, runs[0])
			}
		})
	}
}

func TestQuotedInteractiveCardUsesUserCardContentAndFallsBack(t *testing.T) {
	t.Run("restores Card 2.0 user_dsl content and keeps Format A card_link", func(t *testing.T) {
		f := newFakeHub()
		formatA := `{"title":"Incident Alert","card_link":{"url":"https://alerts.example.com/inc/7"},"elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}` // i18n-ignore: Feishu third-party card upgrade fallback fixture
		formatB := `{"user_dsl":"{\"schema\":\"2.0\",\"header\":{\"title\":{\"tag\":\"plain_text\",\"content\":\"Incident Alert\"},\"subtitle\":{\"tag\":\"plain_text\",\"content\":\"Payments API\"}},\"body\":{\"elements\":[{\"tag\":\"markdown\",\"content\":\"Error rate reached 9.2%\"},{\"tag\":\"button\",\"text\":{\"tag\":\"plain_text\",\"content\":\"Dashboard\"},\"behaviors\":[{\"type\":\"open_url\",\"default_url\":\"https://metrics.example.com/pay\"}]}]}}"}`

		f.answerApp(AppFeishu, FeishuMessages, func(raw json.RawMessage) (any, error) {
			var req struct {
				MessageID       string `json:"message_id"`
				UserCardContent bool   `json:"user_card_content"`
			}
			_ = json.Unmarshal(raw, &req)
			body := formatA
			if req.UserCardContent {
				body = formatB
			}
			return map[string]any{
				"items": []botcard.Item{{
					MessageID: req.MessageID,
					MsgType:   "interactive",
					Body: struct {
						Content string `json:"content"`
					}{Content: body},
				}},
			}, nil
		})

		s := newTestService(t, f)
		s.ch().hello.Locale = "en"
		var ev botcard.MessageEvent
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_reply_1", testChat, "p2p"
		ev.Message.ParentID = "om_card_1"
		ev.Message.MessageType, ev.Message.Content = "text", `{"text":"What happened here?"}`
		target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
		if err := s.chat().botSend(context.Background(), &ev, botcard.Content{Text: "What happened here?"}, target); err != nil {
			t.Fatal(err)
		}

		reads := f.appParams(AppFeishu, FeishuMessages)
		if len(reads) != 2 || reads[0]["user_card_content"] != nil || reads[1]["user_card_content"] != true {
			t.Fatalf("expected Format A then user_card_content=true read, got %v", reads)
		}
		runs := s.ch().started
		if len(runs) != 1 {
			t.Fatalf("runs = %+v", runs)
		}
		for _, want := range []string{
			"Incident Alert",
			"Payments API",
			"Error rate reached 9.2%",
			"Dashboard (https://metrics.example.com/pay)",
			"https://alerts.example.com/inc/7",
		} {
			if !strings.Contains(runs[0].text, want) {
				t.Fatalf("quoted card missing %q in:\n%s", want, runs[0].text)
			}
		}
	})

	t.Run("falls back gracefully to Format A when user_card_content fails", func(t *testing.T) {
		f := newFakeHub()
		formatA := `{"title":"Deploy Notice","card_link":{"url":"https://deploy.example.com/99"},"elements":[[{"tag":"text","text":"Build 99 finished"}]]}`
		f.answerApp(AppFeishu, FeishuMessages, func(raw json.RawMessage) (any, error) {
			var req struct {
				MessageID       string `json:"message_id"`
				UserCardContent bool   `json:"user_card_content"`
			}
			_ = json.Unmarshal(raw, &req)
			if req.UserCardContent {
				return nil, errors.New("feishu read message: 500 upstream timeout")
			}
			return map[string]any{
				"items": []botcard.Item{{
					MessageID: req.MessageID,
					MsgType:   "interactive",
					Body: struct {
						Content string `json:"content"`
					}{Content: formatA},
				}},
			}, nil
		})

		s := newTestService(t, f)
		s.ch().hello.Locale = "en"
		var ev botcard.MessageEvent
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_reply_2", testChat, "p2p"
		ev.Message.ParentID = "om_card_2"
		ev.Message.MessageType, ev.Message.Content = "text", `{"text":"Summarize this"}`
		target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
		if err := s.chat().botSend(context.Background(), &ev, botcard.Content{Text: "Summarize this"}, target); err != nil {
			t.Fatal(err)
		}

		runs := s.ch().started
		if len(runs) != 1 {
			t.Fatalf("runs = %+v", runs)
		}
		for _, want := range []string{"Deploy Notice", "Build 99 finished", "https://deploy.example.com/99"} {
			if !strings.Contains(runs[0].text, want) {
				t.Fatalf("fallback quote missing %q in:\n%s", want, runs[0].text)
			}
		}
	})
}

func TestMergeForwardNestedTreeCardsAndAttachmentFallback(t *testing.T) {
	f := newFakeHub()
	const (
		rootID   = "om_fwd_root"
		nestedID = "om_fwd_nested"
		imgID    = "om_child_img"
		fileID   = "om_child_file"
		brokenID = "om_child_broken"
		cardID   = "om_child_card"
	)

	cardB := `{"user_dsl":"{\"schema\":\"2.0\",\"header\":{\"title\":{\"tag\":\"plain_text\",\"content\":\"Release Gate\"}},\"body\":{\"elements\":[{\"tag\":\"markdown\",\"content\":\"All checks green\"}]}}"}`
	cardA := `{"title":"Release Gate","card_link":{"url":"https://ci.example.com/run/55"}}`

	f.answerApp(AppFeishu, FeishuMessages, func(raw json.RawMessage) (any, error) {
		var req struct {
			MessageID       string `json:"message_id"`
			UserCardContent bool   `json:"user_card_content"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.MessageID != rootID {
			t.Errorf("unexpected per-child FeishuMessages read for %q", req.MessageID)
		}
		cardContent := cardA
		if req.UserCardContent {
			cardContent = cardB
		}
		return map[string]any{
			"items": []map[string]any{
				{"message_id": rootID, "msg_type": "merge_forward"},
				{"message_id": nestedID, "upper_message_id": rootID, "msg_type": "merge_forward", "create_time": "100000"},
				{"message_id": cardID, "upper_message_id": nestedID, "msg_type": "interactive", "create_time": "101000", "body": map[string]any{"content": cardContent}},
				{"message_id": imgID, "upper_message_id": nestedID, "msg_type": "image", "create_time": "102000", "body": map[string]any{"content": `{"image_key":"img_shot_1"}`}},
				{"message_id": fileID, "upper_message_id": nestedID, "msg_type": "file", "create_time": "103000", "body": map[string]any{"content": `{"file_key":"file_log_1","file_name":"trace.log"}`}},
				{"message_id": brokenID, "upper_message_id": nestedID, "msg_type": "image", "create_time": "104000", "body": map[string]any{"content": `{"image_key":"img_broken_2"}`}},
			},
		}, nil
	})

	var imgAttempts []string
	f.answerApp(AppFeishu, FeishuResource, func(raw json.RawMessage) (any, error) {
		var req struct {
			MessageID string `json:"message_id"`
			Key       string `json:"key"`
		}
		_ = json.Unmarshal(raw, &req)
		imgAttempts = append(imgAttempts, req.Key+"@"+req.MessageID)
		if req.Key == "img_broken_2" {
			return nil, errors.New("feishu download: 500 storage unavailable")
		}
		if req.MessageID == rootID {
			return nil, errors.New("feishu download: 234003 file not found in message")
		}
		return map[string]any{"data": []byte("png-bytes"), "mime": "image/png"}, nil
	})

	var fileAttempts []string
	f.answerApp(AppFeishu, FeishuSave, func(raw json.RawMessage) (any, error) {
		var req struct {
			MessageID string `json:"message_id"`
			Key       string `json:"key"`
			Name      string `json:"name"`
		}
		_ = json.Unmarshal(raw, &req)
		fileAttempts = append(fileAttempts, req.Key+"@"+req.MessageID)
		if req.MessageID == rootID {
			return nil, errors.New("feishu download: 404 Not Found")
		}
		return map[string]any{"path": "/tmp/uploads/" + req.Name}, nil
	})

	s := newTestService(t, f)
	s.ch().hello.Locale = "en"
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = rootID, testChat, "p2p"
	ev.Message.MessageType, ev.Message.Content = "merge_forward", `{"content":"Merged and Forwarded Message"}`
	target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
	if err := s.chat().botSend(context.Background(), &ev, botcard.Content{Forward: true}, target); err != nil {
		t.Fatal(err)
	}

	runs := s.ch().started
	if len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	for _, want := range []string{
		"[nested forward]",
		"  ",
		"Release Gate",
		"All checks green",
		"https://ci.example.com/run/55",
		"/tmp/uploads/trace.log",
	} {
		if !strings.Contains(runs[0].text, want) {
			t.Fatalf("forward run missing %q in:\n%s", want, runs[0].text)
		}
	}
	if len(runs[0].images) != 1 || runs[0].images[0].Data != base64.StdEncoding.EncodeToString([]byte("png-bytes")) {
		t.Fatalf("expected 1 recovered image, got %+v", runs[0].images)
	}
	wantImgAttempts := []string{
		"img_shot_1@" + rootID,
		"img_shot_1@" + imgID,
		"img_broken_2@" + rootID, // 500 is not a missing-resource code: no retry, and does not block run
	}
	if strings.Join(imgAttempts, ",") != strings.Join(wantImgAttempts, ",") {
		t.Fatalf("image attempts = %v, want %v", imgAttempts, wantImgAttempts)
	}
	wantFileAttempts := []string{
		"file_log_1@" + rootID,
		"file_log_1@" + fileID,
	}
	if strings.Join(fileAttempts, ",") != strings.Join(wantFileAttempts, ",") {
		t.Fatalf("file attempts = %v, want %v", fileAttempts, wantFileAttempts)
	}
}
