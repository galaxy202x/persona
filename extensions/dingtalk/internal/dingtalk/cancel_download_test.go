package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type funcHub struct {
	mu      sync.Mutex
	msgs    []wire.ChannelMessage
	receive func(context.Context, wire.ChannelMessage) error
}

func (h *funcHub) Receive(ctx context.Context, m wire.ChannelMessage) error {
	if h.receive != nil {
		if err := h.receive(ctx, m); err != nil {
			return err
		}
	}
	h.mu.Lock()
	h.msgs = append(h.msgs, m)
	h.mu.Unlock()
	return nil
}

func (h *funcHub) Press(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	return wire.ChannelPressResult{}, errors.New("not used")
}

func (h *funcHub) messages() []wire.ChannelMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.msgs)
}

func newPairedBotForCancelTest(t testing.TB, hub Hub, store *memStore) (*Bot, uint64) {
	t.Helper()
	initial, err := json.Marshal(state{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		Owner:        &owner{StaffID: "staff-1", Name: "Alice", PairedAt: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.data = initial
	b := New(Options{Hub: hub}, store)
	if err := b.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen := b.sessionGen
	b.mu.Unlock()
	return b, gen
}

func TestHandleCancelMidDownloadDoesNotForwardDegradedOrMarkSeen(t *testing.T) {
	t.Run("rich_text_pictures_cancel_mid_download_then_retry_succeeds", func(t *testing.T) {
		var cancelCtx context.CancelFunc
		var cancelOnDownload atomic.Bool
		cancelOnDownload.Store(true)
		var downloadCalls atomic.Int32
		var replyCalls atomic.Int32
		unblock := make(chan struct{})

		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1.0/oauth2/accessToken":
				_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
			case "/v1.0/robot/messageFiles/download":
				downloadCalls.Add(1)
				if cancelOnDownload.Load() {
					cancelCtx()
					select {
					case <-r.Context().Done():
					case <-unblock:
					}
					return
				}
				_, _ = w.Write([]byte(`{"downloadUrl":"` + srv.URL + `/blob"}`))
			case "/blob":
				_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nsynthetic"))
			case "/webhook":
				replyCalls.Add(1)
				_, _ = w.Write([]byte(`{"errcode":0}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		defer close(unblock)

		c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		store := &memStore{}
		hub := &funcHub{} // Accepts any Receive call regardless of ctx, exposing degraded forwards.
		b, gen := newPairedBotForCancelTest(t, hub, store)

		content, _ := json.Marshal(map[string]any{
			"richText": []map[string]string{
				{"text": "check these screenshots"},
				{"type": "picture", "downloadCode": "pic-1"},
				{"type": "picture", "downloadCode": "pic-2"},
			},
		})
		msg := api.Message{
			ID:                        "msg-rich-1",
			ConversationType:          api.ConversationSingle,
			SenderStaffID:             "staff-1",
			SenderNick:                "Alice",
			SessionWebhook:            srv.URL + "/webhook",
			SessionWebhookExpiredTime: time.Now().Add(time.Hour).UnixMilli(),
			Kind:                      api.KindRichText,
			Content:                   content,
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancelCtx = cancel
		defer cancel()

		if settled := b.handle(ctx, c, gen, msg); settled {
			t.Fatal("handle returned settled=true after context canceled mid-download")
		}
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("hub received degraded message after cancel: %+v", got)
		}
		if got := downloadCalls.Load(); got != 1 {
			t.Fatalf("download calls = %d, want 1 (must stop after canceled attachment)", got)
		}
		if replyCalls.Load() != 0 {
			t.Fatalf("unexpected reply webhook calls = %d", replyCalls.Load())
		}
		b.mu.Lock()
		seen := slices.Contains(b.st.Seen, msg.ID)
		told := b.hubErrorTold[msg.ID]
		b.mu.Unlock()
		if seen {
			t.Fatal("canceled message was marked seen")
		}
		if told {
			t.Fatal("canceled message poisoned hubErrorTold")
		}
		if store.saves != 0 {
			t.Fatalf("state was saved %d times on canceled message, want 0", store.saves)
		}

		// Redelivery after restart with a live context must deliver both images intact.
		cancelOnDownload.Store(false)
		if settled := b.handle(context.Background(), c, gen, msg); !settled {
			t.Fatal("redelivered message was not settled")
		}
		got := hub.messages()
		if len(got) != 1 || len(got[0].Images) != 2 || len(got[0].Unsupported) != 0 {
			t.Fatalf("redelivered message = %+v, want 2 intact images and no unsupported markers", got)
		}
	})

	t.Run("file_cancel_mid_download_does_not_forward_degraded", func(t *testing.T) {
		var cancelCtx context.CancelFunc
		unblock := make(chan struct{})
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1.0/oauth2/accessToken":
				_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
			case "/v1.0/robot/messageFiles/download":
				_, _ = w.Write([]byte(`{"downloadUrl":"` + srv.URL + `/blob"}`))
			case "/blob":
				cancelCtx()
				select {
				case <-r.Context().Done():
				case <-unblock:
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		defer close(unblock)

		c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		store := &memStore{}
		hub := &funcHub{}
		b, gen := newPairedBotForCancelTest(t, hub, store)

		content, _ := json.Marshal(map[string]string{
			"downloadCode": "doc-1",
			"fileName":     "report.pdf",
		})
		msg := api.Message{
			ID:               "msg-file-1",
			ConversationType: api.ConversationSingle,
			SenderStaffID:    "staff-1",
			SenderNick:       "Alice",
			Kind:             api.KindFile,
			Content:          content,
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancelCtx = cancel
		defer cancel()

		if settled := b.handle(ctx, c, gen, msg); settled {
			t.Fatal("handle returned settled=true after file download canceled")
		}
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("hub received degraded file message after cancel: %+v", got)
		}
		b.mu.Lock()
		seen := slices.Contains(b.st.Seen, msg.ID)
		b.mu.Unlock()
		if seen {
			t.Fatal("canceled file message was marked seen")
		}
	})
}

func TestHandleCancelDuringHubReceiveDoesNotPoisonHubErrorTold(t *testing.T) {
	var replyCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
		case "/webhook":
			replyCalls.Add(1)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := &memStore{}
	hub := &funcHub{
		receive: func(rctx context.Context, _ wire.ChannelMessage) error {
			cancel()
			return rctx.Err()
		},
	}
	b, gen := newPairedBotForCancelTest(t, hub, store)

	msg := api.Message{
		ID:                        "msg-hub-cancel",
		ConversationType:          api.ConversationSingle,
		SenderStaffID:             "staff-1",
		SenderNick:                "Alice",
		SessionWebhook:            srv.URL + "/webhook",
		SessionWebhookExpiredTime: time.Now().Add(time.Hour).UnixMilli(),
		Kind:                      api.KindText,
	}
	msg.Text.Content = "hello"

	if settled := b.handle(ctx, c, gen, msg); settled {
		t.Fatal("handle returned settled=true when Hub.Receive failed due to cancellation")
	}
	if replyCalls.Load() != 0 {
		t.Fatalf("expected 0 hub_error replies on cancellation, got %d", replyCalls.Load())
	}
	b.mu.Lock()
	told := b.hubErrorTold[msg.ID]
	seen := slices.Contains(b.st.Seen, msg.ID)
	b.mu.Unlock()
	if told {
		t.Fatal("cancellation during Hub.Receive poisoned hubErrorTold")
	}
	if seen {
		t.Fatal("canceled message was marked seen")
	}
}

func TestHandleCancellationAndDownloadProperty(t *testing.T) {
	const (
		cancelNone = iota
		cancelBeforeHandle
		cancelMidDownload
		cancelDuringHubReceive
	)

	var (
		mu             sync.Mutex
		failDownloadAt int
		cancelAtDL     int
		cancelFn       context.CancelFunc
		dlCount        atomic.Int32
		replyCount     atomic.Int32
	)

	unblock := make(chan struct{})
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
		case "/v1.0/robot/messageFiles/download":
			idx := int(dlCount.Add(1))
			mu.Lock()
			cAt := cancelAtDL
			fAt := failDownloadAt
			cf := cancelFn
			mu.Unlock()
			if cAt == idx && cf != nil {
				cf()
				select {
				case <-r.Context().Done():
				case <-unblock:
				}
				return
			}
			if fAt == idx {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"downloadUrl":"` + srv.URL + `/blob"}`))
		case "/blob":
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\npayload"))
		case "/webhook":
			replyCount.Add(1)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(unblock)

	c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		isFile := rapid.Bool().Draw(rt, "is_file")
		numAttachments := 1
		if !isFile {
			numAttachments = rapid.IntRange(1, 3).Draw(rt, "num_pictures")
		}
		hasText := !isFile && rapid.Bool().Draw(rt, "has_text")
		cancelStage := rapid.IntRange(cancelNone, cancelDuringHubReceive).Draw(rt, "cancel_stage")
		cancelIdx := rapid.IntRange(1, numAttachments).Draw(rt, "cancel_idx")
		downloadFail := cancelStage == cancelNone && rapid.Bool().Draw(rt, "download_fail")
		failIdx := rapid.IntRange(1, numAttachments).Draw(rt, "fail_idx")
		hubFails := cancelStage == cancelNone && rapid.Bool().Draw(rt, "hub_fails")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		dlCount.Store(0)
		replyCount.Store(0)
		mu.Lock()
		cancelFn = cancel
		if cancelStage == cancelMidDownload {
			cancelAtDL = cancelIdx
		} else {
			cancelAtDL = 0
		}
		if downloadFail {
			failDownloadAt = failIdx
		} else {
			failDownloadAt = 0
		}
		mu.Unlock()

		if cancelStage == cancelBeforeHandle {
			cancel()
		}

		hub := &funcHub{
			receive: func(rctx context.Context, _ wire.ChannelMessage) error {
				if cancelStage == cancelDuringHubReceive {
					cancel()
					return rctx.Err()
				}
				if hubFails {
					return errors.New("hub unavailable")
				}
				return nil
			},
		}
		store := &memStore{}
		b, gen := newPairedBotForCancelTest(t, hub, store)

		msg := api.Message{
			ID:                        fmt.Sprintf("msg-%d-%v", numAttachments, isFile),
			ConversationType:          api.ConversationSingle,
			SenderStaffID:             "staff-1",
			SenderNick:                "Alice",
			SessionWebhook:            srv.URL + "/webhook",
			SessionWebhookExpiredTime: time.Now().Add(time.Hour).UnixMilli(),
		}
		if isFile {
			msg.Kind = api.KindFile
			msg.Content, _ = json.Marshal(map[string]string{
				"downloadCode": "file-1",
				"fileName":     "notes.bin",
			})
		} else {
			msg.Kind = api.KindRichText
			parts := make([]map[string]string, 0, numAttachments+1)
			if hasText {
				parts = append(parts, map[string]string{"text": "hello"})
			}
			for i := range numAttachments {
				parts = append(parts, map[string]string{
					"type":         "picture",
					"downloadCode": fmt.Sprintf("pic-%d", i+1),
				})
			}
			msg.Content, _ = json.Marshal(map[string]any{"richText": parts})
		}

		settled := b.handle(ctx, c, gen, msg)
		msgs := hub.messages()
		b.mu.Lock()
		seen := slices.Contains(b.st.Seen, msg.ID)
		told := b.hubErrorTold[msg.ID]
		b.mu.Unlock()

		switch cancelStage {
		case cancelBeforeHandle:
			if settled || len(msgs) != 0 || seen || told || dlCount.Load() != 0 || replyCount.Load() != 0 {
				rt.Fatalf("beforeHandle cancel leaked side effects: settled=%v msgs=%d seen=%v told=%v dl=%d replies=%d",
					settled, len(msgs), seen, told, dlCount.Load(), replyCount.Load())
			}
		case cancelMidDownload:
			if settled || len(msgs) != 0 || seen || told || replyCount.Load() != 0 {
				rt.Fatalf("midDownload cancel leaked side effects: settled=%v msgs=%+v seen=%v told=%v replies=%d",
					settled, msgs, seen, told, replyCount.Load())
			}
			if int(dlCount.Load()) != cancelIdx {
				rt.Fatalf("midDownload cancel ran %d downloads, want %d", dlCount.Load(), cancelIdx)
			}
		case cancelDuringHubReceive:
			if settled || len(msgs) != 0 || seen || told || replyCount.Load() != 0 {
				rt.Fatalf("duringHubReceive cancel leaked side effects: settled=%v msgs=%d seen=%v told=%v replies=%d",
					settled, len(msgs), seen, told, replyCount.Load())
			}
		case cancelNone:
			if hubFails {
				if settled || len(msgs) != 0 || seen || !told || replyCount.Load() != 1 {
					rt.Fatalf("non-cancel hub failure mismatch: settled=%v msgs=%d seen=%v told=%v replies=%d",
						settled, len(msgs), seen, told, replyCount.Load())
				}
			} else {
				if !settled || len(msgs) != 1 || !seen || told || replyCount.Load() != 0 {
					rt.Fatalf("live delivery mismatch: settled=%v msgs=%d seen=%v told=%v replies=%d",
						settled, len(msgs), seen, told, replyCount.Load())
				}
				if downloadFail {
					if len(msgs[0].Unsupported) == 0 {
						rt.Fatalf("non-cancel download failure missing unsupported fallback: %+v", msgs[0])
					}
				} else if isFile {
					if len(msgs[0].Files) != 1 || len(msgs[0].Unsupported) != 0 {
						rt.Fatalf("live file delivery mismatch: %+v", msgs[0])
					}
				} else if len(msgs[0].Images) != numAttachments || len(msgs[0].Unsupported) != 0 {
					rt.Fatalf("live picture delivery mismatch: %+v", msgs[0])
				}
			}
		}
	})
}
