package tgbot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestCancelDuringDownloadPreservesOffsetAndSeenForRedelivery(t *testing.T) {
	getFileEntered := make(chan struct{}, 1)
	var getFileCalls atomic.Int32
	var docGetFileCalls atomic.Int32
	var runPhase atomic.Int32 // 1 = first run (canceled), 2 = restart (succeeds)
	runPhase.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var req struct {
				Offset int64 `json:"offset"`
			}
			_ = json.Unmarshal(bodyBytes, &req)
			if req.Offset <= 50 {
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{
					OK: true,
					Result: []Update{{
						UpdateID: 50,
						Message: &Message{
							MessageID: 500,
							Chat:      Chat{ID: 777, Type: "private"},
							From:      &User{ID: 777},
							Caption:   "photo and doc",
							Photo:     []PhotoSize{{FileID: "photo-1", Width: 100, Height: 100, FileSize: 4}},
							Document:  &Document{FileID: "doc-1", FileName: "report.pdf", MimeType: "application/pdf", FileSize: 4},
						},
					}},
				})
				return
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			var req struct {
				FileID string `json:"file_id"`
			}
			_ = json.Unmarshal(bodyBytes, &req)
			if req.FileID == "doc-1" && runPhase.Load() == 1 {
				docGetFileCalls.Add(1)
			}
			if req.FileID == "photo-1" && runPhase.Load() == 1 {
				if getFileCalls.Add(1) == 1 {
					select {
					case getFileEntered <- struct{}{}:
					default:
					}
				}
				<-r.Context().Done()
				return
			}
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{
				OK:     true,
				Result: fileResult{FileID: req.FileID, FileSize: 4, FilePath: "files/" + req.FileID + ".bin"},
			})
		case strings.HasPrefix(r.URL.Path, "/file/bot"):
			_, _ = w.Write([]byte("DATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	hub := &fakeHub{}
	sec := &memSecrets{}
	saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
	_ = sec.Save(t.Context(), saved)

	bot1 := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, sec)
	runCtx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		bot1.Run(runCtx1)
	}()

	select {
	case <-getFileEntered:
	case <-time.After(3 * time.Second):
		cancel1()
		<-done1
		t.Fatal("first getFile never started")
	}
	cancel1()
	<-done1

	if got := docGetFileCalls.Load(); got != 0 {
		t.Fatalf("compose kept downloading document after cancel: %d calls", got)
	}
	if hub.count() != 0 {
		t.Fatalf("canceled message should not have been delivered, got %d", hub.count())
	}

	rawAfterCancel, _ := sec.Load(t.Context())
	var stAfterCancel state
	if err := json.Unmarshal(rawAfterCancel, &stAfterCancel); err != nil {
		t.Fatal(err)
	}
	if stAfterCancel.Offset != 0 || len(stAfterCancel.Seen) != 0 {
		t.Fatalf("canceled mid-download mutated persisted cursor: offset=%d seen=%v, want 0 and empty", stAfterCancel.Offset, stAfterCancel.Seen)
	}

	// Restart a fresh Bot from persisted secrets; the message must be redelivered intact.
	runPhase.Store(2)
	delivered := make(chan wire.ChannelMessage, 1)
	hub2 := &hookHub{
		onReceive: func(_ context.Context, m wire.ChannelMessage) error {
			select {
			case delivered <- m:
			default:
			}
			return nil
		},
	}
	bot2 := New(Options{Hub: hub2, BaseURL: srv.URL, Lang: "en"}, sec)
	runCtx2, cancel2 := context.WithCancel(t.Context())
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		bot2.Run(runCtx2)
	}()
	defer func() {
		cancel2()
		<-done2
	}()

	select {
	case msg := <-delivered:
		if len(msg.Images) != 1 || len(msg.Files) != 1 || len(msg.Unsupported) != 0 {
			t.Fatalf("redelivered message degraded: images=%d files=%d unsupported=%v", len(msg.Images), len(msg.Files), msg.Unsupported)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("message was permanently lost across restart")
	}
}

func TestCancelDuringHubReceivePreservesOffsetAndSeen(t *testing.T) {
	receiveEntered := make(chan struct{}, 1)
	var sendErrCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var req struct {
				Offset int64 `json:"offset"`
			}
			_ = json.Unmarshal(bodyBytes, &req)
			if req.Offset <= 70 {
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{
					OK: true,
					Result: []Update{{
						UpdateID: 70,
						Message: &Message{
							MessageID: 700,
							Chat:      Chat{ID: 777, Type: "private"},
							From:      &User{ID: 777},
							Text:      "important message",
						},
					}},
				})
				return
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			sendErrCalls.Add(1)
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: Message{MessageID: 1}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sec := &memSecrets{}
	saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
	_ = sec.Save(t.Context(), saved)

	hub := &hookHub{
		onReceive: func(ctx context.Context, _ wire.ChannelMessage) error {
			select {
			case receiveEntered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}

	bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, sec)
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		bot.Run(runCtx)
	}()

	select {
	case <-receiveEntered:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("Hub.Receive did not start")
	}
	cancel()
	<-done

	if sendErrCalls.Load() != 0 {
		t.Fatalf("canceled Hub.Receive sent %d error notices", sendErrCalls.Load())
	}
	raw, _ := sec.Load(t.Context())
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Offset != 0 || len(st.Seen) != 0 {
		t.Fatalf("canceled Hub.Receive advanced offset=%d seen=%v, want 0 and empty", st.Offset, st.Seen)
	}
}

func TestSendAndClientPreserveContextCancelAndStopImageLoop(t *testing.T) {
	var photoCalls atomic.Int32
	var noticeCalls atomic.Int32
	photoEntered := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			if photoCalls.Load() > 0 {
				noticeCalls.Add(1)
			}
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: Message{MessageID: 10}})
		case strings.HasSuffix(r.URL.Path, "/sendPhoto"):
			if photoCalls.Add(1) == 1 {
				select {
				case photoEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: Message{MessageID: 11}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sec := &memSecrets{}
	saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
	_ = sec.Save(t.Context(), saved)

	bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
	// Part 1: Canceled Send during text send preserves context.Canceled.
	canceledCtx, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	if _, err := bot.Send(canceledCtx, wire.ChannelSendParams{Text: "hello"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled text Send err = %v, want context.Canceled", err)
	}

	// Part 2: Canceled Send during first image upload stops remaining images, returns context.Canceled, and sends no images_not_sent notice.
	sendCtx, cancelSend := context.WithCancel(t.Context())
	defer cancelSend()
	errCh := make(chan error, 1)
	imgData := base64.StdEncoding.EncodeToString([]byte("png-bytes"))
	go func() {
		_, err := bot.Send(sendCtx, wire.ChannelSendParams{
			Text: "with photos",
			Images: []wire.ChannelBlob{
				{Name: "1.png", Mime: "image/png", Data: imgData},
				{Name: "2.png", Mime: "image/png", Data: imgData},
			},
		})
		errCh <- err
	}()
	select {
	case <-photoEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first SendPhoto did not start")
	}
	cancelSend()

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled image Send err = %v, want context.Canceled", err)
	}
	if photoCalls.Load() != 1 {
		t.Fatalf("SendPhoto continued after cancel: %d calls, want 1", photoCalls.Load())
	}
	if noticeCalls.Load() != 0 {
		t.Fatalf("canceled Send emitted %d images_not_sent notices, want 0", noticeCalls.Load())
	}
}

type trackingTGBody struct {
	closed atomic.Bool
}

func (b *trackingTGBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingTGBody) Close() error {
	b.closed.Store(true)
	return nil
}

type tgRoundTripFunc func(*http.Request) (*http.Response, error)

func (f tgRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientClosesBodyOnErrorAndPreservesDeadline(t *testing.T) {
	body := &trackingTGBody{}
	c, err := NewClient("https://api.telegram.org", validTestToken, "")
	if err != nil {
		t.Fatal(err)
	}
	c.http = &http.Client{
		Transport: tgRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://evil.example/"}},
				Body:       body,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect stopped")
		},
	}
	if _, err := c.GetMe(t.Context()); err == nil {
		t.Fatal("expected error from failing CheckRedirect")
	}
	if !body.closed.Load() {
		t.Fatal("doJSON leaked resp.Body when http.Do returned both resp and err")
	}

	// Verify context.DeadlineExceeded is preserved while token remains redacted.
	c2, err := NewClient("https://api.telegram.org", validTestToken, "")
	if err != nil {
		t.Fatal(err)
	}
	c2.http = &http.Client{
		Transport: tgRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("Post https://api.telegram.org/bot" + validTestToken + "/getMe: context deadline exceeded")
		}),
	}
	dlCtx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = c2.GetMe(dlCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GetMe error lost DeadlineExceeded: %v", err)
	}
	if strings.Contains(err.Error(), validTestToken) {
		t.Fatalf("GetMe error leaked bot token: %v", err)
	}
}

func TestInboundDeliveryCursorInvariants_RapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nMsgs := rapid.IntRange(1, 6).Draw(rt, "nMsgs")
		cancelKind := rapid.IntRange(0, 2).Draw(rt, "cancelKind") // 0: no cancel, 1: cancel on download, 2: cancel on hub receive
		cancelIdx := rapid.IntRange(0, nMsgs-1).Draw(rt, "cancelIdx")

		var mu sync.Mutex
		delivered := map[int64]bool{}
		var batchesServed atomic.Int32

		runCtx, stopRun := context.WithCancel(context.Background())
		defer stopRun()

		updates := make([]Update, nMsgs)
		for i := range nMsgs {
			msg := &Message{
				MessageID: int64(100 + i),
				Chat:      Chat{ID: 777, Type: "private"},
				From:      &User{ID: 777},
				Text:      "msg",
			}
			if cancelKind == 1 && i == cancelIdx {
				msg.Photo = []PhotoSize{{FileID: "p-cancel", Width: 10, Height: 10, FileSize: 3}}
				msg.Document = &Document{FileID: "d-after", FileName: "f.txt", MimeType: "text/plain", FileSize: 3}
			}
			updates[i] = Update{UpdateID: int64(10 + i), Message: msg}
		}

		var docFetchedAfterCancel atomic.Int32
		mkClient := func(tok, proxy string) (*Client, error) {
			c, err := NewClient(DefaultBaseURL, tok, proxy)
			if err != nil {
				return nil, err
			}
			c.http = &http.Client{Transport: tgRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				var bodyBytes []byte
				if r.Body != nil {
					bodyBytes, _ = io.ReadAll(r.Body)
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/getUpdates"):
					if batchesServed.Add(1) == 1 {
						raw, _ := json.Marshal(apiRespEnvelope{OK: true, Result: updates})
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(string(raw))),
						}, nil
					}
					stopRun()
					return nil, context.Canceled
				case strings.HasSuffix(r.URL.Path, "/getFile"):
					var req struct {
						FileID string `json:"file_id"`
					}
					_ = json.Unmarshal(bodyBytes, &req)
					if req.FileID == "p-cancel" {
						stopRun()
						return nil, context.Canceled
					}
					if req.FileID == "d-after" {
						docFetchedAfterCancel.Add(1)
					}
					raw, _ := json.Marshal(apiRespEnvelope{OK: true, Result: fileResult{FileID: req.FileID, FileSize: 3, FilePath: "p/a.jpg"}})
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(string(raw))),
					}, nil
				default:
					raw, _ := json.Marshal(apiRespEnvelope{OK: true, Result: Message{MessageID: 1}})
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(string(raw))),
					}, nil
				}
			})}
			return c, nil
		}

		sec := &memSecrets{}
		creds := credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
		saved, _ := json.Marshal(state{Creds: &creds})
		_ = sec.Save(context.Background(), saved)

		hub := &hookHub{
			onReceive: func(_ context.Context, m wire.ChannelMessage) error {
				id := parseID(m.ID)
				if cancelKind == 2 && id == int64(100+cancelIdx) {
					stopRun()
					return context.Canceled
				}
				mu.Lock()
				delivered[id] = true
				mu.Unlock()
				return nil
			},
		}
		bot := New(Options{Hub: hub, NewClient: mkClient, Lang: "en"}, sec)
		bot.Run(runCtx)

		if docFetchedAfterCancel.Load() != 0 {
			rt.Fatalf("compose fetched document after cancel: %d", docFetchedAfterCancel.Load())
		}

		bot.mu.Lock()
		gotOff := bot.st.Offset
		gotSeen := append([]int64(nil), bot.st.Seen...)
		bot.mu.Unlock()

		expectedDelivered := nMsgs
		if cancelKind != 0 {
			expectedDelivered = cancelIdx
		}
		wantOff := int64(0)
		if expectedDelivered > 0 {
			wantOff = int64(10 + expectedDelivered)
		}
		if gotOff != wantOff {
			rt.Fatalf("offset = %d, want %d (nMsgs=%d cancelKind=%d cancelIdx=%d)", gotOff, wantOff, nMsgs, cancelKind, cancelIdx)
		}
		if len(gotSeen) != expectedDelivered {
			rt.Fatalf("len(seen) = %d (%v), want %d", len(gotSeen), gotSeen, expectedDelivered)
		}
		mu.Lock()
		gotDeliv := len(delivered)
		mu.Unlock()
		if gotDeliv != expectedDelivered {
			rt.Fatalf("delivered = %d, want %d", gotDeliv, expectedDelivered)
		}
		for i := range expectedDelivered {
			msgID := int64(100 + i)
			if !containsInt64(gotSeen, msgID) {
				rt.Fatalf("delivered msg %d missing from seen %v", msgID, gotSeen)
			}
		}
	})
}

func parseID(s string) int64 {
	var n int64
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n = n*10 + int64(r-'0')
		}
	}
	return n
}

func containsInt64(xs []int64, target int64) bool {
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}
