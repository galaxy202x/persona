package wecom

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

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api/apitest"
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

func (h *funcHub) messages() []wire.ChannelMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.msgs)
}

func newPairedWeComBot(t testing.TB, hub Hub) (*Bot, uint64) {
	t.Helper()
	sec := &memSecrets{}
	raw, err := json.Marshal(state{
		BotID:  "bot-1",
		Secret: "sec-1",
		Owner:  &owner{UserID: ownerID, PairedAt: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	sec.data = raw
	b := New(Options{Hub: hub}, sec)
	if err := b.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen := b.sessionGen
	b.mu.Unlock()
	return b, gen
}

func makeWeComMixedMessage(t testing.TB, id string, baseURL, aesKey string, numPics int, hasText bool) api.Message {
	t.Helper()
	items := make([]map[string]any, 0, numPics+1)
	if hasText {
		items = append(items, map[string]any{"msgtype": "text", "text": map[string]string{"content": "hello"}})
	}
	for i := range numPics {
		items = append(items, map[string]any{
			"msgtype": "image",
			"image":   map[string]string{"url": fmt.Sprintf("%s/media/pic-%d", baseURL, i+1), "aeskey": aesKey},
		})
	}
	body, err := json.Marshal(map[string]any{
		"msgid":    id,
		"aibotid":  "bot-1",
		"chatid":   "chat-1",
		"chattype": api.ChatSingle,
		"from":     map[string]string{"userid": ownerID},
		"msgtype":  api.KindMixed,
		"mixed":    map[string]any{"msg_item": items},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseMessage(body)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func makeWeComFileMessage(t testing.TB, id string, baseURL, aesKey string) api.Message {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"msgid":    id,
		"aibotid":  "bot-1",
		"chatid":   "chat-1",
		"chattype": api.ChatSingle,
		"from":     map[string]string{"userid": ownerID},
		"msgtype":  api.KindFile,
		"file":     map[string]string{"url": baseURL + "/media/doc-1", "aeskey": aesKey, "filename": "report.pdf"},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseMessage(body)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestWeComComposeAndForwardCancelGuards(t *testing.T) {
	aesStr, aesRaw := apitest.Key("cancel-test")
	encryptedPNG := api.Encrypt([]byte("\x89PNG\r\n\x1a\npayload"), aesRaw)

	t.Run("compose_stops_remaining_downloads_on_cancel", func(t *testing.T) {
		var cancelCtx context.CancelFunc
		var dlCalls atomic.Int32
		unblock := make(chan struct{})

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlCalls.Add(1)
			cancelCtx()
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		c, err := api.New(api.Options{BotID: "bot-1", Secret: "sec-1", URL: "wss://127.0.0.1/ws", HTTP: srv.Client(), MediaHosts: []string{"127.0.0.1"}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := newPairedWeComBot(t, &funcHub{})
		m := makeWeComMixedMessage(t, "m-mix-1", srv.URL, aesStr, 3, true)

		ctx, cancel := context.WithCancel(context.Background())
		cancelCtx = cancel
		defer cancel()

		got := b.compose(ctx, c, m)
		if !empty(got) {
			t.Fatalf("compose after cancel returned degraded message %+v, want empty", got)
		}
		if n := dlCalls.Load(); n != 1 {
			t.Fatalf("download calls = %d, want 1 (must stop after canceled attachment)", n)
		}
	})

	t.Run("forward_cancel_during_hub_receive_does_not_poison_hubErrorTold", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		hub := &funcHub{
			receive: func(rctx context.Context, _ wire.ChannelMessage) error {
				cancel()
				return rctx.Err()
			},
		}
		b, gen := newPairedWeComBot(t, hub)
		body, _ := json.Marshal(map[string]any{
			"msgid":    "m-hub-cancel",
			"aibotid":  "bot-1",
			"chatid":   "chat-1",
			"chattype": api.ChatSingle,
			"from":     map[string]string{"userid": ownerID},
			"msgtype":  api.KindText,
			"text":     map[string]string{"content": "hello"},
		})
		m, err := api.ParseMessage(body)
		if err != nil {
			t.Fatal(err)
		}

		if ok := b.forward(ctx, nil, gen, m); ok {
			t.Fatal("forward returned true after Hub.Receive failed with cancel")
		}
		b.mu.Lock()
		told := b.hubErrorTold[m.ID]
		b.mu.Unlock()
		if told {
			t.Fatal("cancellation during Hub.Receive poisoned hubErrorTold")
		}
	})

	t.Run("forward_stale_generation_skips_attachment_downloads", func(t *testing.T) {
		var dlCalls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dlCalls.Add(1)
			_, _ = w.Write(encryptedPNG)
		}))
		defer srv.Close()

		c, err := api.New(api.Options{BotID: "bot-1", Secret: "sec-1", URL: "wss://127.0.0.1/ws", HTTP: srv.Client(), MediaHosts: []string{"127.0.0.1"}})
		if err != nil {
			t.Fatal(err)
		}
		b, gen := newPairedWeComBot(t, &funcHub{})
		m := makeWeComFileMessage(t, "m-stale-file", srv.URL, aesStr)

		if ok := b.forward(context.Background(), c, gen+1, m); ok {
			t.Fatal("stale generation forward returned true")
		}
		if n := dlCalls.Load(); n != 0 {
			t.Fatalf("stale generation ran %d downloads, want 0", n)
		}
	})

	t.Run("pre_canceled_send_returns_context_canceled", func(t *testing.T) {
		r := newRig(t)
		r.pair()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		before := len(r.sentTo(ownerID))
		if _, err := r.bot.Send(ctx, wire.ChannelSendParams{Ref: "ref-cancel", Text: "should not send"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled Send err = %v, want context.Canceled", err)
		}
		if after := len(r.sentTo(ownerID)); after != before {
			t.Fatalf("pre-canceled Send delivered %d messages", after-before)
		}
	})
}

func TestWeComInboundCancellationProperty(t *testing.T) {
	const (
		cancelNone = iota
		cancelBeforeHandle
		cancelMidDownload
		cancelDuringHubReceive
	)

	aesStr, aesRaw := apitest.Key("prop-test")
	encryptedPNG := api.Encrypt([]byte("\x89PNG\r\n\x1a\npayload"), aesRaw)

	var (
		mu             sync.Mutex
		cancelAtDL     int
		failDownloadAt int
		cancelFn       context.CancelFunc
		dlCount        atomic.Int32
	)
	unblock := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		_, _ = w.Write(encryptedPNG)
	}))
	defer srv.Close()
	defer close(unblock)

	c, err := api.New(api.Options{BotID: "bot-1", Secret: "sec-1", URL: "wss://127.0.0.1/ws", HTTP: srv.Client(), MediaHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		isFile := rapid.Bool().Draw(rt, "is_file")
		numPics := 1
		if !isFile {
			numPics = rapid.IntRange(1, 3).Draw(rt, "num_pics")
		}
		hasText := !isFile && rapid.Bool().Draw(rt, "has_text")
		cancelStage := rapid.IntRange(cancelNone, cancelDuringHubReceive).Draw(rt, "cancel_stage")
		cancelIdx := rapid.IntRange(1, numPics).Draw(rt, "cancel_idx")
		downloadFail := cancelStage == cancelNone && rapid.Bool().Draw(rt, "download_fail")
		failIdx := rapid.IntRange(1, numPics).Draw(rt, "fail_idx")
		hubFails := cancelStage == cancelNone && rapid.Bool().Draw(rt, "hub_fails")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		dlCount.Store(0)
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
		b, gen := newPairedWeComBot(t, hub)

		var m api.Message
		id := fmt.Sprintf("m-%v-%d", isFile, numPics)
		if isFile {
			m = makeWeComFileMessage(t, id, srv.URL, aesStr)
		} else {
			m = makeWeComMixedMessage(t, id, srv.URL, aesStr, numPics, hasText)
		}

		b.handle(ctx, c, gen, m)
		msgs := hub.messages()
		b.mu.Lock()
		seen := slices.Contains(b.st.Seen, m.ID)
		told := b.hubErrorTold[m.ID]
		b.mu.Unlock()

		switch cancelStage {
		case cancelBeforeHandle:
			if len(msgs) != 0 || seen || told || dlCount.Load() != 0 {
				rt.Fatalf("beforeHandle cancel leaked: msgs=%d seen=%v told=%v dl=%d", len(msgs), seen, told, dlCount.Load())
			}
		case cancelMidDownload:
			if len(msgs) != 0 || seen || told || int(dlCount.Load()) != cancelIdx {
				rt.Fatalf("midDownload cancel mismatch: msgs=%d seen=%v told=%v dl=%d wantDL=%d",
					len(msgs), seen, told, dlCount.Load(), cancelIdx)
			}
		case cancelDuringHubReceive:
			if len(msgs) != 0 || seen || told {
				rt.Fatalf("duringHubReceive cancel leaked: msgs=%d seen=%v told=%v", len(msgs), seen, told)
			}
		case cancelNone:
			if hubFails {
				if len(msgs) != 0 || seen || !told {
					rt.Fatalf("non-cancel hub fail mismatch: msgs=%d seen=%v told=%v", len(msgs), seen, told)
				}
			} else {
				if len(msgs) != 1 || !seen || told {
					rt.Fatalf("live delivery mismatch: msgs=%d seen=%v told=%v", len(msgs), seen, told)
				}
				if downloadFail && len(msgs[0].Unsupported) == 0 {
					rt.Fatalf("non-cancel download failure missing unsupported fallback: %+v", msgs[0])
				}
			}
		}
	})
}
