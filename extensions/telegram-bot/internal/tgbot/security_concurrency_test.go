package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type apiRespEnvelope struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code,omitempty"`
	Description string `json:"description,omitempty"`
	Result      any    `json:"result,omitempty"`
}

type msgIDResult struct {
	MessageID int64 `json:"message_id"`
}

type fileResult struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	FilePath string `json:"file_path"`
}

type sendMsgBody struct {
	ChatID int64  `json:"chat_id"`
	Text   string `json:"text"`
}

type chatActionBody struct {
	ChatID int64  `json:"chat_id"`
	Action string `json:"action"`
}

type getUpdatesBody struct {
	Offset int64 `json:"offset"`
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if status != 0 {
		w.WriteHeader(status)
	}
	_ = json.NewEncoder(w).Encode(v)
}

func TestSecurityDownloadPathEncodingAndBounds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			writeJSONResp(w, http.StatusInternalServerError, apiRespEnvelope{OK: true, Result: User{ID: 1, IsBot: true}})
		case strings.HasSuffix(r.URL.Path, "/file/bot"+validTestToken+"/photos/oversized.bin"):
			w.Header().Set("Content-Length", strconv.FormatInt(1024, 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
		default:
			_, _ = w.Write([]byte("secret"))
		}
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, validTestToken, "")
	if err != nil {
		t.Fatal(err)
	}

	unsafePaths := []string{
		"photos/%2e%2e/secret",
		"photos/%2E%2E/secret",
		"photos/.%2e/secret",
		"photos%2f..%2fsecret",
		"photos%2Fsecret",
		"photos/a%3fx=1",
		"photos/a%23frag",
		"photos%5ca",
		"photos/a%0d%0ab",
		"photos/a%00b",
		".",
		"./a.jpg",
		"photos/./a.jpg",
		"photos//a.jpg",
		"photos/",
		"/photos/a.jpg",
	}
	for _, p := range unsafePaths {
		if _, err := c.DownloadFile(t.Context(), p, 1024); err == nil {
			t.Errorf("DownloadFile accepted unsafe path %q", p)
		}
	}
	for _, limit := range []int64{0, -1, -100} {
		if _, err := c.DownloadFile(t.Context(), "photos/ok.jpg", limit); err == nil {
			t.Errorf("DownloadFile accepted non-positive maxBytes=%d", limit)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("unsafe DownloadFile inputs triggered %d HTTP requests", got)
	}

	if _, err := c.DownloadFile(t.Context(), "photos/oversized.bin", 64); err == nil {
		t.Fatal("DownloadFile accepted response with oversized Content-Length")
	}

	if _, err := c.GetMe(t.Context()); err == nil {
		t.Fatal("doJSON accepted HTTP 500 response carrying ok:true")
	}
}

func TestSecurityTokenProxyRedactionAndURLValidation(t *testing.T) {
	if _, err := NewClient("https://user:BASEPASS@bot.example.invalid:443", validTestToken, ""); err == nil {
		t.Fatal("NewClient accepted base URL with embedded userinfo")
	}
	for _, badTok := range []string{"", "123:abc?x=1", "123:abc#frag", "123:abc/evil", "123:abc def", "123:abc%2f"} {
		if _, err := NewClient("https://api.telegram.org", badTok, ""); err == nil {
			t.Errorf("NewClient accepted unsafe token %q", badTok)
		}
	}
	if _, err := ParseProxyURL("http://:7890"); err == nil {
		t.Fatal("ParseProxyURL accepted hostless proxy URL")
	}

	c, err := NewClient("https://api.telegram.org", validTestToken, "http://alice:pass%20word@proxy.example.invalid:7890")
	if err != nil {
		t.Fatal(err)
	}
	samples := []struct {
		name      string
		raw       string
		forbidden []string
	}{
		{
			name:      "query-escaped token",
			raw:       "upstream failed for /bot" + strings.ReplaceAll(validTestToken, ":", "%3A") + "/getMe",
			forbidden: []string{validTestToken, strings.ReplaceAll(validTestToken, ":", "%3A")},
		},
		{
			name:      "path-escaped proxy password",
			raw:       "proxy rejected pass%20word",
			forbidden: []string{"pass%20word", "pass word"},
		},
		{
			name:      "full proxy userinfo",
			raw:       "proxy http://alice:pass%20word@proxy.example.invalid:7890 refused",
			forbidden: []string{"alice", "pass%20word", "pass word"},
		},
	}
	for _, tc := range samples {
		scrubbed := c.scrub(tc.raw)
		for _, bad := range tc.forbidden {
			if strings.Contains(scrubbed, bad) {
				t.Errorf("%s: scrubbed %q still contains %q", tc.name, scrubbed, bad)
			}
		}
	}

	t.Setenv("HTTPS_PROXY", "http://envuser:ENVPROXYSECRET@proxy.example.invalid:7890")
	envClient, err := NewClient("https://api.telegram.org", validTestToken, "")
	if err != nil {
		t.Fatal(err)
	}
	if scrubbed := envClient.scrub("dial via http://envuser:ENVPROXYSECRET@proxy.example.invalid:7890 failed"); strings.Contains(scrubbed, "ENVPROXYSECRET") || strings.Contains(scrubbed, "envuser") {
		t.Fatalf("env proxy credentials leaked in scrub: %q", scrubbed)
	}
}

func TestSecurityDocumentFilenameSanitization(t *testing.T) {
	fg := &fakeTelegram{
		token: validTestToken,
		files: map[string][]byte{
			"docs/file_1.txt": []byte("hello"),
			"docs/file_2.bin": []byte("world"),
		},
	}
	srv := httptest.NewServer(fg.handler())
	defer srv.Close()

	hub := &fakeHub{}
	creds := credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
	bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
	bot.st.Creds, bot.loaded = &creds, true
	c, err := NewClient(srv.URL, validTestToken, "")
	if err != nil {
		t.Fatal(err)
	}

	bot.handleMessage(t.Context(), c, creds, Message{
		MessageID: 1,
		Chat:      Chat{ID: 777, Type: "private"},
		From:      &User{ID: 777},
		Document:  &Document{FileID: "docs/file_1.txt", FileName: "../../etc/evil\r\nname.txt", MimeType: "text/plain", FileSize: 5},
	})
	bot.handleMessage(t.Context(), c, creds, Message{
		MessageID: 2,
		Chat:      Chat{ID: 777, Type: "private"},
		From:      &User{ID: 777},
		Document:  &Document{FileID: "docs/file_2.bin", FileName: `..\..\evil.exe`, MimeType: "application/octet-stream", FileSize: 5},
	})

	msgs := hub.all()
	if len(msgs) != 2 {
		t.Fatalf("expected 2 hub messages, got %d", len(msgs))
	}
	if len(msgs[0].Files) != 1 || msgs[0].Files[0].Name != "evilname.txt" {
		t.Fatalf("unix traversal filename not sanitized: %+v", msgs[0].Files)
	}
	if len(msgs[1].Files) != 1 || msgs[1].Files[0].Name != "evil.exe" {
		t.Fatalf("windows traversal filename not sanitized: %+v", msgs[1].Files)
	}
}

func TestSecurityPostLogoutBlocksInFlightAndUnboundDelivery(t *testing.T) {
	// Case A: unbound/logged-out bot must fail closed in handleMessage.
	t.Run("unbound fail closed", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		srv := httptest.NewServer(fg.handler())
		defer srv.Close()

		hub := &fakeHub{}
		bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
		bot.loaded = true
		c, err := NewClient(srv.URL, validTestToken, "")
		if err != nil {
			t.Fatal(err)
		}
		staleCreds := credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
		bot.handleMessage(t.Context(), c, staleCreds, Message{
			MessageID: 10,
			Chat:      Chat{ID: 777, Type: "private"},
			From:      &User{ID: 777},
			Text:      "after logout",
		})
		if hub.count() != 0 {
			t.Fatalf("logged-out bot delivered %d messages to hub", hub.count())
		}
		bot.mu.Lock()
		seenLen := len(bot.st.Seen)
		lastEv := bot.status.LastEvent
		bot.mu.Unlock()
		if seenLen != 0 || !lastEv.IsZero() {
			t.Fatalf("logged-out bot mutated state: seen=%d lastEvent=%v", seenLen, lastEv)
		}
	})

	// Case B: Logout during in-flight GetFile in Run must cancel download and block Hub.Receive.
	t.Run("inflight download during logout", func(t *testing.T) {
		getFileEntered := make(chan struct{}, 1)
		getFileCanceled := make(chan struct{}, 1)
		releaseGetFile := make(chan struct{})
		var updatesSent atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				if updatesSent.Add(1) == 1 {
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{
						OK: true,
						Result: []Update{{
							UpdateID: 10,
							Message: &Message{
								MessageID: 100,
								Chat:      Chat{ID: 777, Type: "private"},
								From:      &User{ID: 777},
								Caption:   "photo after logout",
								Photo:     []PhotoSize{{FileID: "p1", Width: 100, Height: 100, FileSize: 4}},
							},
						}},
					})
					return
				}
				<-r.Context().Done()
			case strings.HasSuffix(r.URL.Path, "/getFile"):
				select {
				case getFileEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					select {
					case getFileCanceled <- struct{}{}:
					default:
					}
					return
				case <-releaseGetFile:
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{
						OK:     true,
						Result: fileResult{FileID: "p1", FileSize: 4, FilePath: "photos/p1.jpg"},
					})
				}
			case strings.HasPrefix(r.URL.Path, "/file/bot"):
				_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		hub := &fakeHub{}
		sec := &memSecrets{}
		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		_ = sec.Save(t.Context(), saved)

		bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, sec)
		runCtx, stopRun := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			bot.Run(runCtx)
		}()
		defer func() {
			stopRun()
			<-runDone
		}()

		select {
		case <-getFileEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("getFile did not start")
		}

		if err := bot.Logout(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-getFileCanceled:
		case <-time.After(2 * time.Second):
			close(releaseGetFile)
			t.Fatal("Logout did not cancel in-flight getFile")
		}
		close(releaseGetFile)
		stopRun()
		<-runDone

		if hub.count() != 0 {
			t.Fatalf("message reached hub after Logout: %+v", hub.all())
		}
		raw, _ := sec.Load(t.Context())
		if len(raw) != 0 {
			t.Fatalf("secret resurrected after Logout: %s", string(raw))
		}
	})

	// Case C: In-flight Hub.Press during Run + Logout must cancel press ctx and suppress post-logout Telegram calls.
	t.Run("inflight callback press during logout", func(t *testing.T) {
		var updatesSent atomic.Int32
		var postLogoutCalls atomic.Int32
		var loggedOut atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if strings.HasSuffix(r.URL.Path, "/getUpdates") {
				if updatesSent.Add(1) == 1 {
					q := press(777, 777, buttonData(cardToken, "allow", false))
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{
						OK:     true,
						Result: []Update{{UpdateID: 20, CallbackQuery: &q}},
					})
					return
				}
				<-r.Context().Done()
				return
			}
			if loggedOut.Load() {
				postLogoutCalls.Add(1)
			}
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: true})
		}))
		defer srv.Close()

		pressEntered := make(chan struct{}, 1)
		pressCanceled := make(chan struct{}, 1)
		releasePress := make(chan struct{})
		hub := &hookHub{
			onPress: func(ctx context.Context, _ wire.ChannelPressParams) (wire.ChannelPressResult, error) {
				select {
				case pressEntered <- struct{}{}:
				default:
				}
				select {
				case <-ctx.Done():
					select {
					case pressCanceled <- struct{}{}:
					default:
					}
					return wire.ChannelPressResult{}, ctx.Err()
				case <-releasePress:
					return wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "over"}, nil
				}
			},
		}
		sec := &memSecrets{}
		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		_ = sec.Save(t.Context(), saved)

		bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en", Buttons: true}, sec)
		runCtx, stopRun := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			bot.Run(runCtx)
		}()
		defer func() {
			stopRun()
			<-runDone
		}()

		select {
		case <-pressEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("Hub.Press did not start")
		}
		loggedOut.Store(true)
		if err := bot.Logout(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-pressCanceled:
		case <-time.After(2 * time.Second):
			close(releasePress)
			t.Fatal("Logout did not cancel in-flight Hub.Press")
		}
		close(releasePress)
		stopRun()
		<-runDone

		if got := postLogoutCalls.Load(); got != 0 {
			t.Fatalf("post-logout Telegram API calls made during callback handling: %d", got)
		}
	})

	// Case D: Run context cancel mid-batch must stop processing remaining updates.
	t.Run("batch stops on shutdown", func(t *testing.T) {
		var updatesSent atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if strings.HasSuffix(r.URL.Path, "/getUpdates") {
				if updatesSent.Add(1) == 1 {
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{
						OK: true,
						Result: []Update{
							{UpdateID: 1, Message: &Message{MessageID: 1, Chat: Chat{ID: 777, Type: "private"}, From: &User{ID: 777}, Text: "first"}},
							{UpdateID: 2, Message: &Message{MessageID: 2, Chat: Chat{ID: 777, Type: "private"}, From: &User{ID: 777}, Text: "second"}},
						},
					})
					return
				}
				<-r.Context().Done()
			}
		}))
		defer srv.Close()

		runCtx, stopRun := context.WithCancel(t.Context())
		var received atomic.Int32
		hub := &hookHub{
			onReceive: func(_ context.Context, _ wire.ChannelMessage) error {
				if received.Add(1) == 1 {
					stopRun()
				}
				return nil
			},
		}
		sec := &memSecrets{}
		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		_ = sec.Save(t.Context(), saved)

		bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, sec)
		bot.Run(runCtx)

		if got := received.Load(); got != 1 {
			t.Fatalf("expected batch to stop after first message on shutdown, got %d deliveries", got)
		}
		bot.mu.Lock()
		off := bot.st.Offset
		seen := len(bot.st.Seen)
		bot.mu.Unlock()
		if off != 2 || seen != 1 {
			t.Fatalf("expected offset=2 seen=1 after mid-batch shutdown, got offset=%d seen=%d", off, seen)
		}
	})
}

type hookHub struct {
	onReceive func(context.Context, wire.ChannelMessage) error
	onPress   func(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error)
}

func (h *hookHub) Receive(ctx context.Context, m wire.ChannelMessage) error {
	if h.onReceive != nil {
		return h.onReceive(ctx, m)
	}
	return nil
}

func (h *hookHub) Press(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	if h.onPress != nil {
		return h.onPress(ctx, p)
	}
	return wire.ChannelPressResult{}, nil
}

func TestSecurityCrossBindingSendDoesNotLeakToNewOwner(t *testing.T) {
	firstSendStarted := make(chan struct{}, 1)
	releaseFirstSend := make(chan struct{})
	var mu sync.Mutex
	var sentToChats []int64
	var sendCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body sendMsgBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			n := sendCalls.Add(1)
			if n == 1 {
				select {
				case firstSendStarted <- struct{}{}:
				default:
				}
				<-releaseFirstSend
				writeJSONResp(w, http.StatusBadGateway, apiRespEnvelope{OK: false, ErrorCode: 502, Description: "Bad Gateway"})
				return
			}
			mu.Lock()
			sentToChats = append(sentToChats, body.ChatID)
			mu.Unlock()
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: msgIDResult{MessageID: 900}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bot := New(Options{BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
	bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
	bot.loaded = true
	bot.sendGen = 1
	waiterQueued := make(chan struct{}, 1)
	p := &program{bot: bot}
	p.sent.waiting = func(string) {
		select {
		case waiterQueued <- struct{}{}:
		default:
		}
	}

	raw, _ := json.Marshal(wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "secret-for-owner-a",
		Text:         "Owner A private reply",
		Kind:         wire.ChannelSendKindAnswer,
	})

	err1Ch := make(chan error, 1)
	go func() {
		_, err := p.channel(t.Context(), "send", raw)
		err1Ch <- err
	}()

	select {
	case <-firstSendStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first sendMessage did not start")
	}

	// Start concurrent duplicate send for the same ref while Owner A is still bound (gen=1),
	// and wait until it has captured gen=1 and queued on sentRefs before rebinding to Owner B.
	err2Ch := make(chan error, 1)
	go func() {
		_, err := p.channel(t.Context(), "send", raw)
		err2Ch <- err
	}()
	select {
	case <-waiterQueued:
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not queue on sentRefs")
	}

	// Rebind to Owner B (ChatID=888) BEFORE releasing the failed Owner A send.
	bot.mu.Lock()
	bot.sessionGen++
	bot.sendGen++
	bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 888, ChatID: 888}
	bot.mu.Unlock()

	close(releaseFirstSend)

	err1 := <-err1Ch
	err2 := <-err2Ch

	var e1, e2 *ext.Error
	if !errors.As(err1, &e1) || e1.Code != wire.ChannelErrorCodeCannotSend {
		t.Fatalf("first send after rebind returned %v, want cannot_send", err1)
	}
	if !errors.As(err2, &e2) || e2.Code != wire.ChannelErrorCodeCannotSend {
		t.Fatalf("queued retry after rebind returned %v, want cannot_send", err2)
	}
	mu.Lock()
	leaked := append([]int64(nil), sentToChats...)
	mu.Unlock()
	if len(leaked) != 0 {
		t.Fatalf("Owner A message leaked after rebind to chats %v", leaked)
	}
}

type gatedSecrets struct {
	mu         sync.Mutex
	data       []byte
	loadErrs   []error
	saveErr    error
	delEntered chan struct{}
	delRelease chan struct{}
	delCount   atomic.Int32
}

func (s *gatedSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.loadErrs) > 0 {
		err := s.loadErrs[0]
		s.loadErrs = s.loadErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return append([]byte(nil), s.data...), nil
}

func (s *gatedSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.data = append([]byte(nil), d...)
	return nil
}

func (s *gatedSecrets) Delete(context.Context) error {
	s.delCount.Add(1)
	if s.delEntered != nil {
		select {
		case s.delEntered <- struct{}{}:
		default:
		}
	}
	if s.delRelease != nil {
		<-s.delRelease
	}
	s.mu.Lock()
	s.data = nil
	s.mu.Unlock()
	return nil
}

func TestConcurrencyLogoutDeleteDoesNotWipeConcurrentPairSave(t *testing.T) {
	// Part 1: Logout's Delete must be serialized with pollPair's Save.
	t.Run("delete serialized with pair save", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		pairPolled := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fg.handler().ServeHTTP(w, r)
			if strings.HasSuffix(r.URL.Path, "/getUpdates") {
				fg.mu.Lock()
				hasUpdates := len(fg.updates) > 0
				fg.mu.Unlock()
				if hasUpdates {
					select {
					case pairPolled <- struct{}{}:
					default:
					}
				}
			}
		}))
		defer srv.Close()

		sec := &gatedSecrets{
			delEntered: make(chan struct{}, 1),
			delRelease: make(chan struct{}),
		}
		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
		bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 111, ChatID: 111}
		bot.loaded = true

		logoutDone := make(chan error, 1)
		go func() {
			logoutDone <- bot.Logout(t.Context())
		}()

		select {
		case <-sec.delEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("secrets.Delete did not start")
		}

		// Start pairing while Logout's Delete is blocked.
		prompt, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
		if err != nil || prompt.Step != stepPair {
			t.Fatalf("submitToken failed: prompt=%+v err=%v", prompt, err)
		}
		fg.mu.Lock()
		fg.updates = []Update{{
			UpdateID: 1,
			Message:  &Message{MessageID: 1, Chat: Chat{ID: 222, Type: "private"}, From: &User{ID: 222, FirstName: "Bob"}, Text: prompt.UserCode},
		}}
		fg.mu.Unlock()

		pairDone := make(chan wire.ConnectorPrompt, 1)
		pairErr := make(chan error, 1)
		go func() {
			pr, perr := bot.LoginStep(t.Context(), stepPair, nil)
			pairErr <- perr
			pairDone <- pr
		}()

		select {
		case <-pairPolled:
		case <-time.After(3 * time.Second):
			close(sec.delRelease)
			t.Fatal("pollPair did not fetch pairing updates")
		}

		close(sec.delRelease)
		if err := <-logoutDone; err != nil {
			t.Fatal(err)
		}
		if err := <-pairErr; err != nil {
			t.Fatal(err)
		}
		pr := <-pairDone
		if !pr.Done {
			t.Fatalf("expected pairing to complete, got %+v", pr)
		}
		raw, _ := sec.Load(t.Context())
		if len(raw) == 0 {
			t.Fatal("Logout Delete wiped newly paired credentials")
		}
	})

	// Part 2: pollPair must fail if secrets.Save fails (never claim Done).
	t.Run("pair fails on save error", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		srv := httptest.NewServer(fg.handler())
		defer srv.Close()

		sec := &gatedSecrets{saveErr: errors.New("hub storage unavailable")}
		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
		prompt, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
		if err != nil || prompt.Step != stepPair {
			t.Fatalf("submitToken failed: %+v %v", prompt, err)
		}
		fg.mu.Lock()
		fg.updates = []Update{{
			UpdateID: 1,
			Message:  &Message{MessageID: 1, Chat: Chat{ID: 222, Type: "private"}, From: &User{ID: 222, FirstName: "Bob"}, Text: prompt.UserCode},
		}}
		fg.mu.Unlock()

		pr, err := bot.LoginStep(t.Context(), stepPair, nil)
		if err == nil || pr.Done {
			t.Fatalf("pollPair succeeded despite secrets.Save error: prompt=%+v err=%v", pr, err)
		}
		if bot.Status(t.Context()).State == wire.ConnectorStateOk {
			t.Fatalf("bot became Ok despite failed secrets.Save")
		}
	})

	// Part 3: Logout during paired_reply SendMessage must not have status overwritten back to Ok.
	t.Run("logout during paired reply preserves NotSignedIn", func(t *testing.T) {
		replyEntered := make(chan struct{}, 1)
		releaseReply := make(chan struct{})
		var code atomic.Value

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/getMe"):
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: User{ID: 999, IsBot: true, Username: "test_bot"}})
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				var req getUpdatesBody
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Offset == -1 {
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: []Update{}})
					return
				}
				c, _ := code.Load().(string)
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{
					OK: true,
					Result: []Update{{
						UpdateID: 5,
						Message:  &Message{MessageID: 5, Chat: Chat{ID: 777, Type: "private"}, From: &User{ID: 777, FirstName: "Alice"}, Text: c},
					}},
				})
			case strings.HasSuffix(r.URL.Path, "/sendMessage"):
				select {
				case replyEntered <- struct{}{}:
				default:
				}
				<-releaseReply
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: msgIDResult{MessageID: 1}})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
		pr, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
		if err != nil {
			t.Fatal(err)
		}
		code.Store(pr.UserCode)

		pairDone := make(chan struct{})
		go func() {
			defer close(pairDone)
			_, _ = bot.LoginStep(t.Context(), stepPair, nil)
		}()

		select {
		case <-replyEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("paired reply sendMessage did not start")
		}
		if err := bot.Logout(t.Context()); err != nil {
			t.Fatal(err)
		}
		close(releaseReply)
		<-pairDone

		if st := bot.Status(t.Context()); st.State != wire.ConnectorStateNotSignedIn {
			t.Fatalf("status after Logout overwritten by late pollPair: %+v", st)
		}
	})

	// Part 4: pollPair rejects bot sender, zero IDs, propagates ctx cancel, and handles 401.
	t.Run("pair guards bot sender cancel and 401", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		srv := httptest.NewServer(fg.handler())
		defer srv.Close()

		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
		pr, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
		if err != nil {
			t.Fatal(err)
		}

		// Bot sender or zero ChatID must not pair.
		fg.mu.Lock()
		fg.updates = []Update{
			{UpdateID: 1, Message: &Message{MessageID: 1, Chat: Chat{ID: 777, Type: "private"}, From: &User{ID: 777, IsBot: true}, Text: pr.UserCode}},
			{UpdateID: 2, Message: &Message{MessageID: 2, Chat: Chat{ID: 0, Type: "private"}, From: &User{ID: 777}, Text: pr.UserCode}},
		}
		fg.mu.Unlock()
		res, err := bot.LoginStep(t.Context(), stepPair, nil)
		if err != nil || res.Done {
			t.Fatalf("bot/zero-chat message should not pair: res=%+v err=%v", res, err)
		}

		// Canceled context must propagate error.
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := bot.LoginStep(canceled, stepPair, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("pollPair swallowed canceled ctx: got %v", err)
		}

		// Revoked token (401) must return to token step with error instead of polling forever.
		fg.mu.Lock()
		fg.reject401 = true
		fg.mu.Unlock()
		res, err = bot.LoginStep(t.Context(), stepPair, nil)
		if err != nil || res.Step != stepToken || res.Error == "" {
			t.Fatalf("401 during pollPair did not return to token prompt: res=%+v err=%v", res, err)
		}
	})
}

func TestConcurrencyRunRecoversFromLoadErrorAndSendLoadsOnDemand(t *testing.T) {
	// Part 1: Run must survive transient initial load error and resume polling once paired.
	t.Run("run survives initial load failure", func(t *testing.T) {
		polled := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case strings.HasSuffix(r.URL.Path, "/getMe"):
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: User{ID: 999, IsBot: true, Username: "test_bot"}})
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				select {
				case polled <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		sec := &gatedSecrets{
			data:     saved,
			loadErrs: []error{errors.New("temporary hub restart")},
		}
		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
		runCtx, stopRun := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			bot.Run(runCtx)
		}()
		defer func() {
			stopRun()
			<-runDone
		}()

		// Trigger wake so Run retries load without waiting for backoff timer.
		// First wait until status shows error or loadErrs consumed.
		for {
			sec.mu.Lock()
			rem := len(sec.loadErrs)
			sec.mu.Unlock()
			if rem == 0 {
				break
			}
			select {
			case <-runDone:
				t.Fatal("Run exited permanently after transient secrets.Load failure")
			default:
			}
		}
		bot.kick()
		select {
		case <-polled:
		case <-runDone:
			t.Fatal("Run exited permanently instead of retrying load")
		case <-time.After(3 * time.Second):
			t.Fatal("Run did not resume polling after transient load error cleared")
		}
	})

	// Part 2: Send/Edit before Run finishes load must load secrets on demand instead of returning cannot_send.
	t.Run("send and edit load secrets on demand", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/editMessageText") {
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: true})
				return
			}
			fg.handler().ServeHTTP(w, r)
		}))
		defer srv.Close()

		sec := &memSecrets{}
		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		_ = sec.Save(t.Context(), saved)

		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
		// Do NOT call bot.Run — simulates channel.send arriving before Run completes load().
		res, err := bot.Send(t.Context(), wire.ChannelSendParams{Contribution: ID, Ref: "r1", Text: "early push", Kind: wire.ChannelSendKindPush})
		if err != nil || res.MessageID == "" {
			t.Fatalf("early Send before Run load failed: res=%+v err=%v", res, err)
		}
		if err := bot.Edit(t.Context(), wire.ChannelEditParams{Contribution: ID, MessageID: res.MessageID, Text: "edited"}); err != nil {
			t.Fatalf("early Edit failed: %v", err)
		}

		// Transient load error in Send must NOT map to errCannotSend.
		failSec := &gatedSecrets{loadErrs: []error{errors.New("temporary secret error")}}
		bot2 := New(Options{BaseURL: srv.URL, Lang: "en"}, failSec)
		_, err = bot2.Send(t.Context(), wire.ChannelSendParams{Contribution: ID, Ref: "r2", Text: "hi", Kind: wire.ChannelSendKindNote})
		if err == nil || errors.Is(err, errCannotSend) {
			t.Fatalf("transient load error mapped to errCannotSend or nil: %v", err)
		}
	})
}

func TestConcurrencyTypingDrainsOnRunShutdownAndGuardsCancelAndRebind(t *testing.T) {
	// Part 1: Run shutdown must cancel and drain active typingLoop.
	t.Run("run shutdown drains typing", func(t *testing.T) {
		pollStarted := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case strings.HasSuffix(r.URL.Path, "/sendChatAction"):
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: true})
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				select {
				case pollStarted <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		sec := &memSecrets{}
		saved, _ := json.Marshal(state{Creds: &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}})
		_ = sec.Save(t.Context(), saved)

		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, sec)
		runCtx, stopRun := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			bot.Run(runCtx)
		}()

		select {
		case <-pollStarted:
		case <-time.After(3 * time.Second):
			stopRun()
			<-runDone
			t.Fatal("Run did not start polling")
		}

		if err := bot.Typing(t.Context(), true); err != nil {
			stopRun()
			<-runDone
			t.Fatal(err)
		}
		bot.mu.Lock()
		tl := bot.typing
		bot.mu.Unlock()
		if tl == nil {
			stopRun()
			<-runDone
			t.Fatal("expected active typingLoop")
		}

		stopRun()
		<-runDone

		select {
		case <-tl.done:
		default:
			t.Fatal("typingLoop goroutine leaked after Run exited")
		}
	})

	// Part 2: Canceled ctx to Typing(ctx, true) must not spawn a background goroutine.
	t.Run("canceled ctx does not spawn typing loop", func(t *testing.T) {
		fg := &fakeTelegram{token: validTestToken}
		srv := httptest.NewServer(fg.handler())
		defer srv.Close()

		bot := New(Options{BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
		bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
		bot.loaded = true

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		err := bot.Typing(canceled, true)
		bot.mu.Lock()
		tl := bot.typing
		bot.mu.Unlock()
		if err == nil || tl != nil {
			if tl != nil {
				bot.stopTyping()
			}
			t.Fatalf("Typing(canceled, true) leaked typingLoop: err=%v tl=%v", err, tl)
		}
	})

	// Part 3: Re-pairing same token to a new ChatID during Typing setup must not send typing to old ChatID.
	t.Run("same token rebind does not type old chat", func(t *testing.T) {
		var mu sync.Mutex
		var typedChats []int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/sendChatAction") {
				var body chatActionBody
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				typedChats = append(typedChats, body.ChatID)
				mu.Unlock()
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: true})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		var bot *Bot
		bot = New(Options{
			BaseURL: srv.URL,
			Lang:    "en",
			NewClient: func(token, proxy string) (*Client, error) {
				// Simulate re-pair of same token to ChatID=888 between snapshot and lock re-acquire.
				bot.mu.Lock()
				bot.sessionGen++
				bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 888, ChatID: 888}
				bot.mu.Unlock()
				return NewClient(srv.URL, token, proxy)
			},
		}, &memSecrets{})
		bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 777, ChatID: 777}
		bot.loaded = true

		_ = bot.Typing(t.Context(), true)
		bot.stopTyping()

		mu.Lock()
		got := append([]int64(nil), typedChats...)
		mu.Unlock()
		for _, id := range got {
			if id == 777 {
				t.Fatalf("typing action sent to stale ChatID 777 after rebind: %v", got)
			}
		}
	})
}

func TestConcurrencySentRefsEvictionDoesNotDuplicateSend(t *testing.T) {
	waiterEntered := make(chan struct{}, 1)
	r := sentRefs{
		sent: map[string]*sentRef{},
		waiting: func(string) {
			select {
			case waiterEntered <- struct{}{}:
			default:
			}
		},
	}
	e0 := &sentRef{key: "k0", done: make(chan struct{})}
	r.sent["r0"] = e0

	var calls atomic.Int32
	resCh := make(chan wire.ChannelSendResult, 1)
	errCh := make(chan error, 1)

	go func() {
		res, err := r.do(t.Context(), "r0", "k0", func() (wire.ChannelSendResult, error) {
			calls.Add(1)
			return wire.ChannelSendResult{MessageID: "dup"}, nil
		})
		resCh <- res
		errCh <- err
	}()

	select {
	case <-waiterEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not enter wait path")
	}

	// Simulate e0 completing and being evicted from r.sent before the waiter wakes up.
	r.mu.Lock()
	e0.res = wire.ChannelSendResult{MessageID: "501"}
	e0.err = nil
	delete(r.sent, "r0")
	close(e0.done)
	r.mu.Unlock()

	res := <-resCh
	err := <-errCh
	if err != nil || res.MessageID != "501" {
		t.Fatalf("expected cached result 501 after eviction, got res=%+v err=%v", res, err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("waiter re-executed send %d times after eviction", got)
	}

	// Panic safety: a panicking send must release waiters instead of deadlocking forever.
	var rp sentRefs
	func() {
		defer func() { _ = recover() }()
		_, _ = rp.do(t.Context(), "ref-panic", "k-panic", func() (wire.ChannelSendResult, error) {
			panic("boom")
		})
	}()
	retryDone := make(chan error, 1)
	go func() {
		_, err := rp.do(t.Context(), "ref-panic", "k-panic", func() (wire.ChannelSendResult, error) {
			return wire.ChannelSendResult{MessageID: "777"}, nil
		})
		retryDone <- err
	}()
	select {
	case err := <-retryDone:
		if err != nil {
			t.Fatalf("retry after panic failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sentRefs deadlocked after panicking send")
	}
}

func TestProtocolButtonAskBoundsAndStrictRPC(t *testing.T) {
	// Part 1: Multi-chunk ask failing on 2nd chunk must NOT return errNoButtons.
	t.Run("partial chunked ask must not return no_buttons", func(t *testing.T) {
		var sendCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/sendMessage") {
				if sendCalls.Add(1) == 1 {
					writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: msgIDResult{MessageID: 601}})
					return
				}
				writeJSONResp(w, http.StatusBadRequest, apiRespEnvelope{OK: false, ErrorCode: 400, Description: "Bad Request: BUTTON_DATA_INVALID"})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		bot := New(Options{BaseURL: srv.URL, Lang: "en", Buttons: true}, &memSecrets{})
		bot.st.Creds = &credentials{Token: validTestToken, OwnerID: 7, ChatID: 7}
		bot.loaded = true

		q := question()
		q.Text = strings.Repeat("a", MaxText+50)
		_, err := bot.Send(t.Context(), q)
		if err == nil {
			t.Fatal("expected error on failed 2nd chunk")
		}
		if errors.Is(err, errNoButtons) {
			t.Fatal("returned errNoButtons after chunk 1 was already delivered")
		}
	})

	// Part 2: Empty text with Ask must return errNoButtons (not nil).
	t.Run("empty text with ask returns no_buttons", func(t *testing.T) {
		b := newButtonBot(t)
		q := question()
		q.Text = "   "
		if _, err := b.Send(t.Context(), q); !errors.Is(err, errNoButtons) {
			t.Fatalf("empty text Ask returned %v, want errNoButtons", err)
		}
	})

	// Part 3: Invalid Ask payloads must yield nil keyboard (no_buttons), never corrupting callback data.
	t.Run("keyboardOf rejects invalid ask payloads", func(t *testing.T) {
		badAsks := []*wire.ChannelAsk{
			{Token: cardToken, Actions: nil},
			{Token: "", Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}}},
			{Token: cardToken, Actions: []wire.MessagingAction{{ID: "", Title: "Allow"}}},
			{Token: cardToken, Actions: []wire.MessagingAction{{ID: "allow", Title: "   "}}},
			{Token: cardToken, Actions: []wire.MessagingAction{{ID: "bad:id", Title: "Allow"}}},
		}
		for i, ask := range badAsks {
			if k := keyboardOf(ask); k != nil {
				t.Errorf("case %d: keyboardOf accepted invalid ask %+v -> %+v", i, ask, k)
			}
		}
	})

	// Part 4: program.init nil-safety & strict RPC param decoding.
	t.Run("program init nil safety and strict params", func(t *testing.T) {
		var p program
		if _, err := p.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init accepted nil init and hub")
		}
		if _, err := p.init(t.Context(), &ext.Init{}, nil); err == nil {
			t.Fatal("init accepted nil hub")
		}

		b := newButtonBot(t)
		p2 := &program{bot: b.Bot}
		for _, badJSON := range []string{"{bad", "123", "null", `{"contribution":123}`, `{"contribution":"telegrambot"} trailing`} {
			if _, err := p2.connector(t.Context(), "status", json.RawMessage(badJSON)); err == nil {
				t.Errorf("connector.status accepted invalid JSON %q", badJSON)
			}
			if _, err := p2.channel(t.Context(), "typing", json.RawMessage(badJSON)); err == nil {
				t.Errorf("channel.typing accepted invalid JSON %q", badJSON)
			}
		}
		wsRef, _ := json.Marshal(wire.ChannelSendParams{Contribution: ID, Ref: "   ", Text: "hi", Kind: wire.ChannelSendKindNote})
		if _, err := p2.channel(t.Context(), "send", wsRef); err == nil {
			t.Fatal("channel.send accepted whitespace-only ref")
		}
		blankEdit, _ := json.Marshal(wire.ChannelEditParams{Contribution: ID, MessageID: "501", Text: "   "})
		if _, err := p2.channel(t.Context(), "edit", blankEdit); err == nil {
			t.Fatal("channel.edit accepted blank text")
		}
	})
}
