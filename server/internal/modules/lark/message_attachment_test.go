package lark

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestClassifyAttachmentRefusal(t *testing.T) {
	cases := []struct {
		name           string
		err            error
		wantTooLarge   bool
		wantRestricted bool
	}{
		{"nil", nil, false, false},
		{"ErrTooLarge sentinel", botcard.ErrTooLarge, true, false},
		{"wrapped ErrTooLarge", fmt.Errorf("%w: %w", botcard.ErrTooLarge, &botcard.APIError{Op: "download", Code: 234037, Msg: "too large"}), true, false},
		{"structured 234037", &botcard.APIError{Op: "download", Code: 234037, Msg: "file exceeds size limit"}, true, false},
		{"bus text 234037", errors.New("feishu download: 234037 file exceeds size limit"), true, false},
		{"structured HTTP 413", &botcard.APIError{Op: "download", Code: http.StatusRequestEntityTooLarge, Msg: "Request Entity Too Large"}, true, false},
		{"bus text HTTP 413", errors.New("feishu download: 413 Request Entity Too Large"), true, false},
		{"structured 234009", &botcard.APIError{Op: "download", Code: 234009, Msg: "external group permission"}, false, true},
		{"bus text 234009", errors.New("feishu download: 234009 external group permission"), false, true},
		{"structured 234038", &botcard.APIError{Op: "download", Code: 234038, Msg: "file is restricted"}, false, true},
		{"bus text 234038", errors.New("feishu download: 234038 file is restricted"), false, true},
		{"503 server error", errors.New("feishu download: 503 Service Unavailable"), false, false},
		{"token expired 99991663", errors.New("feishu download: 99991663 token expired"), false, false},
		{"missing scope 99991672", errors.New("feishu download: 99991672 missing permission"), false, false},
		{"404 not found", errors.New("feishu download: 404 Not Found"), false, false},
		{"save rpc error", &rpc.Error{Code: assistantwire.CodeFeishuSave, Message: "disk full"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTooLarge, gotRestricted := classifyAttachmentRefusal(tc.err)
			if gotTooLarge != tc.wantTooLarge || gotRestricted != tc.wantRestricted {
				t.Fatalf("classifyAttachmentRefusal(%v) = (tooLarge=%v, restricted=%v), want (tooLarge=%v, restricted=%v)",
					tc.err, gotTooLarge, gotRestricted, tc.wantTooLarge, tc.wantRestricted)
			}
		})
	}
}

func TestAttachmentRefusalKeepsTextAndSendsNotice(t *testing.T) {
	cases := []struct {
		name      string
		locale    string
		media     botcard.Media
		appMethod string
		appErr    error
		wantKey   string
		wantFile  string
	}{
		{
			name:      "en text with 234009 restricted file",
			locale:    "en",
			media:     botcard.Media{Kind: "file", Key: "file_ext_1", Name: "roadmap.pdf"},
			appMethod: FeishuSave,
			appErr:    errors.New("feishu download: 234009 external group permission"),
			wantKey:   "assistant-feishu.file_restricted",
			wantFile:  "roadmap.pdf",
		},
		{
			name:      "zh-Hans text with 234038 restricted image",
			locale:    "zh-Hans",
			media:     botcard.Media{Kind: "image", Key: "img_sec_2"},
			appMethod: FeishuResource,
			appErr:    errors.New("feishu download: 234038 file is restricted"),
			wantKey:   "assistant-feishu.file_restricted",
			wantFile:  "img_sec_2",
		},
		{
			name:      "ja text with 234038 restricted file",
			locale:    "ja",
			media:     botcard.Media{Kind: "file", Key: "file_sec_3", Name: "spec.docx"},
			appMethod: FeishuSave,
			appErr:    errors.New("feishu download: 234038 file is restricted"),
			wantKey:   "assistant-feishu.file_restricted",
			wantFile:  "spec.docx",
		},
		{
			name:      "en text with 234037 too-large file from legacy hub error",
			locale:    "en",
			media:     botcard.Media{Kind: "file", Key: "file_big_4", Name: "archive.zip"},
			appMethod: FeishuSave,
			appErr:    errors.New("feishu download: 234037 file exceeds limit"),
			wantKey:   "assistant-feishu.file_too_large",
			wantFile:  "archive.zip",
		},
		{
			name:      "en text with HTTP 413 too-large image",
			locale:    "en",
			media:     botcard.Media{Kind: "image", Key: "img_big_5"},
			appMethod: FeishuResource,
			appErr:    errors.New("feishu download: 413 Request Entity Too Large"),
			wantKey:   "assistant-feishu.file_too_large",
			wantFile:  "img_big_5",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			f.answerApp(AppFeishu, tc.appMethod, func(json.RawMessage) (any, error) {
				return nil, tc.appErr
			})

			s := newTestService(t, f)
			s.ch().hello.Locale = tc.locale
			var ev botcard.MessageEvent
			ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_keep_1", testChat, "p2p"
			ev.Message.MessageType = "post"
			target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
			content := botcard.Content{
				Text:  "Please review the summary.",
				Media: []botcard.Media{tc.media},
			}
			if err := s.chat().botSend(context.Background(), &ev, content, target); err != nil {
				t.Fatalf("botSend returned unexpected error: %v", err)
			}

			runs := s.ch().started
			if len(runs) != 1 {
				t.Fatalf("started runs = %d, want 1", len(runs))
			}
			if stripContext(runs[0].text) != "Please review the summary." {
				t.Fatalf("run text = %q, want preserved body", stripContext(runs[0].text))
			}
			if len(runs[0].images) != 0 {
				t.Fatalf("unexpected images = %+v", runs[0].images)
			}

			notes := f.appParams(AppFeishu, FeishuText)
			if len(notes) != 1 {
				t.Fatalf("notes = %+v, want 1 notice", notes)
			}
			wantText := i18n.T(i18n.Lang(tc.locale), tc.wantKey, i18n.Args{"files": tc.wantFile})
			if notes[0]["reply_to"] != "om_keep_1" || notes[0]["text"] != wantText {
				t.Fatalf("note = %+v, want reply_to=om_keep_1 text=%q", notes[0], wantText)
			}
		})
	}
}

func TestAttachmentRefusalMixedAttachmentsDeliverValidOnes(t *testing.T) {
	f := newFakeHub()
	f.answerApp(AppFeishu, FeishuResource, func(raw json.RawMessage) (any, error) {
		var req struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(raw, &req)
		switch req.Key {
		case "img_ok":
			return map[string]any{"data": []byte("valid-png"), "mime": "image/png"}, nil
		case "img_restricted":
			return nil, errors.New("feishu download: 234009 external group permission")
		default:
			return nil, fmt.Errorf("unexpected image key %q", req.Key)
		}
	})
	f.answerApp(AppFeishu, FeishuSave, func(raw json.RawMessage) (any, error) {
		var req struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &req)
		switch req.Key {
		case "file_ok":
			return map[string]any{"path": "/tmp/uploads/" + req.Name}, nil
		case "file_big":
			return map[string]any{"too_large": true}, nil
		case "file_restricted":
			return nil, errors.New("feishu download: 234038 restricted file")
		default:
			return nil, fmt.Errorf("unexpected file key %q", req.Key)
		}
	})

	s := newTestService(t, f)
	s.ch().hello.Locale = "en"
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_mix_1", testChat, "p2p"
	ev.Message.MessageType = "post"
	target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
	content := botcard.Content{
		Text: "Check the valid attachments.",
		Media: []botcard.Media{
			{Kind: "image", Key: "img_ok"},
			{Kind: "image", Key: "img_restricted"},
			{Kind: "file", Key: "file_ok", Name: "notes.txt"},
			{Kind: "file", Key: "file_big", Name: "dump.tar.gz"},
			{Kind: "file", Key: "file_restricted", Name: "locked.pdf"},
		},
	}
	if err := s.chat().botSend(context.Background(), &ev, content, target); err != nil {
		t.Fatalf("botSend returned unexpected error: %v", err)
	}

	runs := s.ch().started
	if len(runs) != 1 {
		t.Fatalf("started runs = %d, want 1", len(runs))
	}
	if !strings.Contains(runs[0].text, "Check the valid attachments.") ||
		!strings.Contains(runs[0].text, "/tmp/uploads/notes.txt") {
		t.Fatalf("run text missing preserved text or valid file path:\n%s", runs[0].text)
	}
	if len(runs[0].images) != 1 || runs[0].images[0].Data != base64.StdEncoding.EncodeToString([]byte("valid-png")) {
		t.Fatalf("images = %+v, want 1 valid image", runs[0].images)
	}

	notes := f.appParams(AppFeishu, FeishuText)
	if len(notes) != 1 {
		t.Fatalf("notes = %+v, want 1 combined notice", notes)
	}
	wantNote := i18n.T(i18n.En, "assistant-feishu.file_too_large", i18n.Args{"files": "dump.tar.gz"}) + "\n" +
		i18n.T(i18n.En, "assistant-feishu.file_restricted", i18n.Args{"files": "img_restricted, locked.pdf"})
	if notes[0]["text"] != wantNote {
		t.Fatalf("note text = %q, want %q", notes[0]["text"], wantNote)
	}
}

func TestAttachmentRefusalOnlyAttachmentsReturnUserError(t *testing.T) {
	t.Run("only restricted file returns attachment_restricted user error", func(t *testing.T) {
		f := newFakeHub()
		f.answerApp(AppFeishu, FeishuSave, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu download: 234038 file is restricted")
		})
		s := newTestService(t, f)
		s.ch().hello.Locale = "en"
		var ev botcard.MessageEvent
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_only_res", testChat, "p2p"
		ev.Message.MessageType = "file"
		target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
		err := s.chat().botSend(context.Background(), &ev, botcard.Content{
			Media: []botcard.Media{{Kind: "file", Key: "file_1", Name: "confidential.pdf"}},
		}, target)
		if err == nil {
			t.Fatal("expected user error for restricted-only attachment, got nil")
		}
		chatText, code, alert := botcard.ClassifyInboundFailure(i18n.En, err, false)
		wantText := i18n.T(i18n.En, "assistant-feishu.file_restricted_only", i18n.Args{"files": "confidential.pdf"})
		if code != "attachment_restricted" || alert || chatText != wantText {
			t.Fatalf("ClassifyInboundFailure = (%q, %q, alert=%v), want (%q, attachment_restricted, alert=false)", chatText, code, alert, wantText)
		}
		if len(s.ch().started) != 0 || len(f.appParams(AppFeishu, FeishuText)) != 0 {
			t.Fatalf("expected no run and no async note; started=%d notes=%d", len(s.ch().started), len(f.appParams(AppFeishu, FeishuText)))
		}
	})

	t.Run("only too-large 234037 file returns file_too_large user error", func(t *testing.T) {
		f := newFakeHub()
		f.answerApp(AppFeishu, FeishuSave, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu download: 234037 file exceeds limit")
		})
		s := newTestService(t, f)
		s.ch().hello.Locale = "en"
		var ev botcard.MessageEvent
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_only_big", testChat, "p2p"
		ev.Message.MessageType = "file"
		target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
		err := s.chat().botSend(context.Background(), &ev, botcard.Content{
			Media: []botcard.Media{{Kind: "file", Key: "file_2", Name: "huge.bin"}},
		}, target)
		if err == nil {
			t.Fatal("expected user error for too-large-only attachment, got nil")
		}
		chatText, code, alert := botcard.ClassifyInboundFailure(i18n.En, err, false)
		wantText := i18n.T(i18n.En, "assistant-feishu.file_too_large_only", i18n.Args{"files": "huge.bin"})
		if code != "file_too_large" || alert || chatText != wantText {
			t.Fatalf("ClassifyInboundFailure = (%q, %q, alert=%v), want (%q, file_too_large, alert=false)", chatText, code, alert, wantText)
		}
		if len(s.ch().started) != 0 {
			t.Fatalf("expected no run, got %d", len(s.ch().started))
		}
	})

	t.Run("only mixed too-large and restricted attachments returns both reasons", func(t *testing.T) {
		f := newFakeHub()
		f.answerApp(AppFeishu, FeishuResource, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu download: 413 Request Entity Too Large")
		})
		f.answerApp(AppFeishu, FeishuSave, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu download: 234009 external group permission")
		})
		s := newTestService(t, f)
		s.ch().hello.Locale = "en"
		var ev botcard.MessageEvent
		ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_only_mix", testChat, "p2p"
		ev.Message.MessageType = "post"
		target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
		err := s.chat().botSend(context.Background(), &ev, botcard.Content{
			Media: []botcard.Media{
				{Kind: "image", Key: "img_huge"},
				{Kind: "file", Key: "file_ext", Name: "partner.xlsx"},
			},
		}, target)
		if err == nil {
			t.Fatal("expected user error, got nil")
		}
		chatText, _, alert := botcard.ClassifyInboundFailure(i18n.En, err, false)
		wantTooBig := i18n.T(i18n.En, "assistant-feishu.file_too_large_only", i18n.Args{"files": "img_huge"})
		wantRestricted := i18n.T(i18n.En, "assistant-feishu.file_restricted_only", i18n.Args{"files": "partner.xlsx"})
		if alert || !strings.Contains(chatText, wantTooBig) || !strings.Contains(chatText, wantRestricted) {
			t.Fatalf("ClassifyInboundFailure = (%q, alert=%v), want both %q and %q with alert=false", chatText, alert, wantTooBig, wantRestricted)
		}
	})
}

func TestAttachmentNonRefusalErrorsPreserveFailureBehavior(t *testing.T) {
	cases := []struct {
		name       string
		media      botcard.Media
		appMethod  string
		appErr     error
		wantPrefix string
	}{
		{
			name:       "image 503 fails delivery",
			media:      botcard.Media{Kind: "image", Key: "img_503"},
			appMethod:  FeishuResource,
			appErr:     errors.New("feishu download: 503 Service Unavailable"),
			wantPrefix: i18n.T(i18n.En, "assistant-feishu.download_image"),
		},
		{
			name:       "file auth failure 99991663 fails delivery",
			media:      botcard.Media{Kind: "file", Key: "file_auth", Name: "report.pdf"},
			appMethod:  FeishuSave,
			appErr:     errors.New("feishu download: 99991663 token expired"),
			wantPrefix: i18n.T(i18n.En, "assistant-feishu.save_file", i18n.Args{"machine": "server"}),
		},
		{
			name:       "file missing app scope 99991672 fails delivery",
			media:      botcard.Media{Kind: "file", Key: "file_perm", Name: "report.pdf"},
			appMethod:  FeishuSave,
			appErr:     errors.New("feishu download: 99991672 missing permission"),
			wantPrefix: i18n.T(i18n.En, "assistant-feishu.save_file", i18n.Args{"machine": "server"}),
		},
		{
			name:       "image save rpc error keeps save_file prefix",
			media:      botcard.Media{Kind: "image", Key: "img_save"},
			appMethod:  FeishuResource,
			appErr:     &rpc.Error{Code: assistantwire.CodeFeishuSave, Message: "disk full"},
			wantPrefix: i18n.T(i18n.En, "assistant-feishu.save_file", i18n.Args{"machine": "server"}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			f.answerApp(AppFeishu, tc.appMethod, func(json.RawMessage) (any, error) {
				return nil, tc.appErr
			})
			s := newTestService(t, f)
			s.ch().hello.Locale = "en"
			var ev botcard.MessageEvent
			ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType = "om_fail_1", testChat, "p2p"
			ev.Message.MessageType = "post"
			target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
			err := s.chat().botSend(context.Background(), &ev, botcard.Content{
				Text:  "Do not drop errors silently.",
				Media: []botcard.Media{tc.media},
			}, target)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !strings.HasPrefix(err.Error(), tc.wantPrefix) {
				t.Fatalf("err = %q, want prefix %q", err.Error(), tc.wantPrefix)
			}
			if _, _, alert := botcard.ClassifyInboundFailure(i18n.En, err, false); !alert {
				t.Fatalf("expected alert=true for non-refusal error %v", err)
			}
			if len(s.ch().started) != 0 {
				t.Fatalf("expected 0 started runs on non-refusal error, got %d", len(s.ch().started))
			}
		})
	}
}
