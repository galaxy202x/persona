package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func TestStreamDialErrorRedactsTicket(t *testing.T) {
	const secretTicket = "super-secret/stream+ticket=987654"

	// Closed TLS listener so websocket.Dial fails with a transport error carrying the dial URL.
	dead := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadHost := strings.TrimPrefix(dead.URL, "https://")
	dead.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1.0/gateway/connections/open" {
			_, _ = w.Write([]byte(`{"endpoint":"wss://` + deadHost + `/connect","ticket":"` + secretTicket + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c, err := New(Options{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		BaseURL:      srv.URL,
		HTTP:         srv.Client(),
		DialTimeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Stream(context.Background(), []string{BotTopic}, nil, nil)
	if err == nil {
		t.Fatal("expected Stream dial error")
	}
	if strings.Contains(err.Error(), secretTicket) || strings.Contains(err.Error(), "987654") || strings.Contains(err.Error(), "ticket=") {
		t.Fatalf("Stream error leaked ticket: %v", err)
	}
	if !Retryable(err) {
		t.Fatalf("scrubbed dial error lost Retryable classification: %v", err)
	}
}

func TestDownloadAndReplyErrorsRedactSignedQueryParams(t *testing.T) {
	const (
		ossSig     = "oss-secret-signature-xyz"
		webhookTok = "webhook-secret-session-abc"
	)

	dead := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok-1","expireIn":7200}`))
		case "/v1.0/robot/messageFiles/download":
			_, _ = w.Write([]byte(`{"downloadUrl":"` + deadURL + `/obj?Signature=` + ossSig + `&OSSAccessKeyId=key123"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Download(context.Background(), "dc-1", 1024); err == nil {
		t.Fatal("expected Download error")
	} else if strings.Contains(err.Error(), ossSig) || strings.Contains(err.Error(), "key123") {
		t.Fatalf("Download error leaked signed URL params: %v", err)
	}

	if err := c.Reply(context.Background(), deadURL+"/robot/send?session="+webhookTok, "hi"); err == nil {
		t.Fatal("expected Reply error")
	} else if strings.Contains(err.Error(), webhookTok) {
		t.Fatalf("Reply error leaked session webhook token: %v", err)
	}
}

func TestTokenSingleflightCoalescingAndWaiterCancellation(t *testing.T) {
	var tokenCalls atomic.Int32
	tokenEntered := make(chan struct{}, 8)
	releaseToken := make(chan struct{})
	reqCanceled := make(chan struct{}, 4)
	testDone := make(chan struct{})
	defer close(testDone)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/oauth2/accessToken" {
			http.NotFound(w, r)
			return
		}
		// Drain the HTTP/1.1 POST body so net/http starts background close detection for r.Context().Done().
		_, _ = io.Copy(io.Discard, r.Body)
		n := tokenCalls.Add(1)
		tokenEntered <- struct{}{}
		select {
		case <-releaseToken:
			_, _ = fmt.Fprintf(w, `{"accessToken":"tok-%d","expireIn":7200}`, n)
		case <-r.Context().Done():
			reqCanceled <- struct{}{}
		case <-testDone:
		}
	}))
	defer srv.Close()

	c, err := New(Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}

	// Phase 1: Two concurrent callers join the same fetch; canceling caller 1 must NOT abort caller 2.
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2 := context.Background()
	err1 := make(chan error, 1)
	tok2 := make(chan string, 1)
	err2 := make(chan error, 1)

	go func() {
		_, err := c.Token(ctx1)
		err1 <- err
	}()
	<-tokenEntered

	go func() {
		tok, err := c.Token(ctx2)
		tok2 <- tok
		err2 <- err
	}()
	waitUntil(t, "second waiter joins singleflight", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.fetching != nil && c.fetching.waiters == 2
	})

	cancel1()
	if err := <-err1; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter 1 got %v, want context.Canceled", err)
	}
	waitUntil(t, "waiter count drops to 1", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.fetching != nil && c.fetching.waiters == 1
	})

	releaseToken <- struct{}{}
	if err := <-err2; err != nil {
		t.Fatalf("surviving waiter 2 failed: %v", err)
	}
	if got := <-tok2; got != "tok-1" {
		t.Fatalf("waiter 2 got %q, want tok-1", got)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("singleflight issued %d token HTTP calls, want 1", got)
	}

	// Phase 2: When ALL waiters cancel, the in-flight HTTP fetch aborts immediately and a later caller starts fresh.
	c.forgetToken("tok-1")
	ctx3, cancel3 := context.WithCancel(context.Background())
	err3 := make(chan error, 1)
	go func() {
		_, err := c.Token(ctx3)
		err3 <- err
	}()
	<-tokenEntered
	cancel3()
	if err := <-err3; !errors.Is(err, context.Canceled) {
		t.Fatalf("solo canceled waiter got %v, want context.Canceled", err)
	}
	select {
	case <-reqCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight token HTTP call was not canceled when all waiters left")
	}

	// Subsequent live caller must start a fresh unpoisoned fetch and succeed.
	doneFresh := make(chan error, 1)
	tokFresh := make(chan string, 1)
	go func() {
		tok, err := c.Token(context.Background())
		tokFresh <- tok
		doneFresh <- err
	}()
	<-tokenEntered
	releaseToken <- struct{}{}
	if err := <-doneFresh; err != nil {
		t.Fatalf("fresh caller after cancel failed: %v", err)
	}
	if got := <-tokFresh; got != "tok-3" {
		t.Fatalf("fresh caller got %q, want tok-3", got)
	}
}

func TestTokenSingleflightAndCompareAndClearRevocation(t *testing.T) {
	// Deterministic test for stale 401 not wiping a freshly refreshed token.
	var refreshCount atomic.Int32
	req2InHandler := make(chan struct{})
	releaseReq2 := make(chan struct{})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			n := refreshCount.Add(1)
			if n == 1 {
				_, _ = w.Write([]byte(`{"accessToken":"tok-old","expireIn":7200}`))
			} else {
				_, _ = w.Write([]byte(`{"accessToken":"tok-new","expireIn":7200}`))
			}
		case "/v1.0/robot/oToMessages/batchSend":
			tok := r.Header.Get("x-acs-dingtalk-access-token")
			if tok == "tok-new" {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "msg-2") {
				close(req2InHandler)
				<-releaseReq2
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"InvalidAuthentication","message":"expired"}`))
		}
	}))
	defer srv.Close()

	c, err := New(Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if tok, err := c.Token(context.Background()); err != nil || tok != "tok-old" {
		t.Fatalf("initial Token = %q, %v", tok, err)
	}

	// Start req2 using tok-old and pause it inside the server BEFORE returning 401.
	req2Done := make(chan error, 1)
	go func() {
		req2Done <- c.SendMarkdown(context.Background(), "staff-1", "t", "msg-2")
	}()
	<-req2InHandler

	// Now req1 sends tok-old, gets 401, refreshes to tok-new, and succeeds.
	if err := c.SendMarkdown(context.Background(), "staff-1", "t", "msg-1"); err != nil {
		t.Fatalf("req1 failed: %v", err)
	}
	if got := refreshCount.Load(); got != 2 {
		t.Fatalf("after req1 refresh, token fetches = %d, want 2", got)
	}

	// Release req2's stale 401 for tok-old: it MUST NOT wipe tok-new from cache!
	close(releaseReq2)
	if err := <-req2Done; err != nil {
		t.Fatalf("req2 failed: %v", err)
	}
	if got := refreshCount.Load(); got != 2 {
		t.Fatalf("stale 401 wiped fresh tok-new: token fetches = %d, want 2", got)
	}
}

func TestTokenShortExpireInIsNotStretchedPastLifetime(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fetches.Add(1)
		_, _ = fmt.Fprintf(w, `{"accessToken":"tok-%d","expireIn":60}`, n)
	}))
	defer srv.Close()

	c, err := New(Options{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		BaseURL:      srv.URL,
		HTTP:         srv.Client(),
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Advance past the token's 60-second lifetime: it MUST refresh, not stay cached for 5 minutes!
	now = now.Add(61 * time.Second)
	tok, err := c.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fetches.Load() != 2 || tok != "tok-2" {
		t.Fatalf("short-lived 60s token remained cached after 61s: fetches=%d tok=%q", fetches.Load(), tok)
	}
}

func TestReplyRejectsOversizedBodyAndDownloadRejectsNegativeBound(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/webhook":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":0,"pad":"` + strings.Repeat("a", (64<<10)+128) + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Reply(context.Background(), srv.URL+"/webhook", "hi"); err == nil {
		t.Fatal("Reply silently truncated >64KiB response instead of returning error")
	}
	if _, err := c.Download(context.Background(), "dc-1", -1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Download with negative bound = %v, want ErrTooLarge", err)
	}
}

func TestStreamCallbackDoneIsIdempotentAndRespectsCancel(t *testing.T) {
	var ackCount atomic.Int32
	gotAck := make(chan struct{}, 8)
	pushed := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.0/gateway/connections/open", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"endpoint":"wss://` + r.Host + `/ws","ticket":"t1"}`))
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		f1 := `{"specVersion":"1.0","type":"CALLBACK","headers":{"topic":"/v1.0/im/bot/messages/get","messageId":"m-once"},"data":"{}"}`
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(f1))
		f2 := `{"specVersion":"1.0","type":"CALLBACK","headers":{"topic":"/v1.0/im/bot/messages/get","messageId":"m-canceled"},"data":"{}"}`
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(f2))
		close(pushed)
		for {
			_, _, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			ackCount.Add(1)
			gotAck <- struct{}{}
		}
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	c, err := New(Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var canceledSettle func()
	secondSeen := make(chan struct{})
	streamDone := make(chan error, 1)
	go func() {
		streamDone <- c.Stream(ctx, []string{BotTopic}, nil, func(_ context.Context, f Frame, settle func()) {
			if f.Headers["messageId"] == "m-once" {
				settle()
				settle() // second call must be a no-op
				return
			}
			canceledSettle = settle
			close(secondSeen)
		})
	}()

	<-pushed
	<-secondSeen
	<-gotAck

	// Cancel stream before settling m-canceled: settle must respect cancellation and not send an ack.
	cancel()
	canceledSettle()
	<-streamDone
	if got := ackCount.Load(); got != 1 {
		t.Fatalf("acks sent = %d, want 1 (idempotent once + canceled settle skipped)", got)
	}
}

// Bounded seeded property test for Client.Token singleflight, waiter-refcount cancellation,
// compare-and-clear revocation, and TTL expiry invariants with anti-vacuity assertions.
func TestTokenStateMachineSeededProperty(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

		srvMu     sync.Mutex
		nextSeq   int
		nextTTL   int64 = 7200
		nextFail  bool
		blockMode bool
		enteredCh chan struct{}
		releaseCh chan struct{}
		canceledN atomic.Int32
	)

	testDone := make(chan struct{})
	defer close(testDone)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/oauth2/accessToken" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		srvMu.Lock()
		nextSeq++
		seq := nextSeq
		ttl := nextTTL
		fail := nextFail
		block := blockMode
		entered := enteredCh
		release := releaseCh
		srvMu.Unlock()

		if block {
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				canceledN.Add(1)
				return
			case <-testDone:
				return
			}
		}
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"ServiceUnavailable","message":"busy"}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"accessToken":"tok-%d","expireIn":%d}`, seq, ttl)
	}))
	defer srv.Close()

	// Anti-vacuity counters across all seeds.
	var (
		cacheHits             int
		singleflightCoalesced int
		partialCancelSurvived int
		allWaitersCanceled    int
		staleRevokeIgnored    int
		currentRevokeCleared  int
		shortTTLExpired       int
		errorRecovered        int
	)

	seeds := [][2]uint64{
		{1, 101}, {2, 202}, {3, 303}, {4, 404}, {5, 505}, {6, 606}, {7, 707}, {8, 808},
		{9, 909}, {10, 1010}, {11, 1111}, {12, 1212}, {13, 1313}, {14, 1414}, {15, 1515}, {16, 1616},
	}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed[0], seed[1]))
		clockMu.Lock()
		now = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		clockMu.Unlock()

		c, err := New(Options{
			ClientID:     "app-prop",
			ClientSecret: "sec-prop",
			BaseURL:      srv.URL,
			HTTP:         srv.Client(),
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return now
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		seenTokens := []string{}
		for step := range 45 {
			op := rng.IntN(8)
			switch op {
			case 0: // Cache hit or fresh single fetch with varied TTLs
				ttls := []int64{7200, 60, 0, -10, math.MaxInt64}
				ttl := ttls[rng.IntN(len(ttls))]
				srvMu.Lock()
				nextTTL, nextFail, blockMode = ttl, false, false
				beforeSeq := nextSeq
				srvMu.Unlock()

				tok, err := c.Token(context.Background())
				if err != nil || tok == "" {
					t.Fatalf("seed=%v step=%d: Token failed: %q, %v", seed, step, tok, err)
				}
				srvMu.Lock()
				afterSeq := nextSeq
				srvMu.Unlock()
				if afterSeq == beforeSeq {
					cacheHits++
				} else {
					seenTokens = append(seenTokens, tok)
				}

			case 1: // Concurrent singleflight burst with partial waiter cancellation
				c.mu.Lock()
				c.token, c.expires = "", time.Time{}
				c.mu.Unlock()

				entered := make(chan struct{}, 4)
				release := make(chan struct{})
				srvMu.Lock()
				nextTTL, nextFail, blockMode = 7200, false, true
				enteredCh, releaseCh = entered, release
				beforeSeq := nextSeq
				srvMu.Unlock()

				ctx1, cancel1 := context.WithCancel(context.Background())
				err1 := make(chan error, 1)
				go func() {
					_, e := c.Token(ctx1)
					err1 <- e
				}()
				<-entered

				liveN := 2 + rng.IntN(2)
				resCh := make(chan string, liveN)
				errCh := make(chan error, liveN)
				for range liveN {
					go func() {
						tok, e := c.Token(context.Background())
						resCh <- tok
						errCh <- e
					}()
				}
				waitUntil(t, "burst waiters join", func() bool {
					c.mu.Lock()
					defer c.mu.Unlock()
					return c.fetching != nil && c.fetching.waiters == 1+liveN
				})

				cancel1()
				if e := <-err1; !errors.Is(e, context.Canceled) {
					t.Fatalf("seed=%v step=%d: canceled burst waiter got %v", seed, step, e)
				}
				close(release)

				var first string
				for range liveN {
					if e := <-errCh; e != nil {
						t.Fatalf("seed=%v step=%d: surviving burst waiter failed: %v", seed, step, e)
					}
					tok := <-resCh
					if first == "" {
						first = tok
					} else if tok != first {
						t.Fatalf("seed=%v step=%d: singleflight returned divergent tokens %q vs %q", seed, step, first, tok)
					}
				}
				srvMu.Lock()
				delta := nextSeq - beforeSeq
				srvMu.Unlock()
				if delta != 1 {
					t.Fatalf("seed=%v step=%d: singleflight burst fired %d HTTP requests, want 1", seed, step, delta)
				}
				seenTokens = append(seenTokens, first)
				singleflightCoalesced++
				partialCancelSurvived++

			case 2: // All waiters cancel -> fetch aborts and detaches cleanly
				c.mu.Lock()
				c.token, c.expires = "", time.Time{}
				c.mu.Unlock()

				entered := make(chan struct{}, 2)
				release := make(chan struct{})
				srvMu.Lock()
				nextTTL, nextFail, blockMode = 7200, false, true
				enteredCh, releaseCh = entered, release
				srvMu.Unlock()
				beforeCancel := canceledN.Load()

				ctx1, cancel1 := context.WithCancel(context.Background())
				err1 := make(chan error, 1)
				go func() {
					_, e := c.Token(ctx1)
					err1 <- e
				}()
				<-entered
				cancel1()
				if e := <-err1; !errors.Is(e, context.Canceled) {
					t.Fatalf("seed=%v step=%d: all-cancel got %v", seed, step, e)
				}
				waitUntil(t, "aborted fetch finishes", func() bool {
					return canceledN.Load() > beforeCancel
				})
				allWaitersCanceled++

			case 3: // Compare-and-clear revocation with stale vs current token
				c.mu.Lock()
				cur := c.token
				c.mu.Unlock()
				if cur != "" && len(seenTokens) > 0 {
					stale := "tok-stale-other"
					for _, s := range seenTokens {
						if s != cur {
							stale = s
							break
						}
					}
					c.forgetToken(stale)
					c.mu.Lock()
					afterStale := c.token
					c.mu.Unlock()
					if afterStale != cur {
						t.Fatalf("seed=%v step=%d: forgetToken(%q) cleared current token %q", seed, step, stale, cur)
					}
					staleRevokeIgnored++
				}
				if cur != "" && rng.IntN(2) == 0 {
					c.forgetToken(cur)
					c.mu.Lock()
					afterCur := c.token
					c.mu.Unlock()
					if afterCur != "" {
						t.Fatalf("seed=%v step=%d: forgetToken(%q) failed to clear current token", seed, step, cur)
					}
					currentRevokeCleared++
				}

			case 4: // Short TTL fetch followed by clock advance past lifetime
				c.mu.Lock()
				c.token, c.expires = "", time.Time{}
				c.mu.Unlock()
				srvMu.Lock()
				nextTTL, nextFail, blockMode = 40, false, false
				beforeSeq := nextSeq
				srvMu.Unlock()
				tok1, err := c.Token(context.Background())
				if err != nil {
					t.Fatalf("seed=%v step=%d: short TTL fetch failed: %v", seed, step, err)
				}
				clockMu.Lock()
				now = now.Add(41 * time.Second)
				clockMu.Unlock()
				tok2, err := c.Token(context.Background())
				if err != nil {
					t.Fatalf("seed=%v step=%d: refresh after short TTL failed: %v", seed, step, err)
				}
				srvMu.Lock()
				delta := nextSeq - beforeSeq
				srvMu.Unlock()
				if delta != 2 || tok1 == tok2 {
					t.Fatalf("seed=%v step=%d: short TTL did not expire after 41s: delta=%d tok1=%q tok2=%q", seed, step, delta, tok1, tok2)
				}
				seenTokens = append(seenTokens, tok1, tok2)
				shortTTLExpired++

			case 5: // Transient error must not cache empty/broken token and next call recovers
				c.mu.Lock()
				c.token, c.expires = "", time.Time{}
				c.mu.Unlock()
				srvMu.Lock()
				nextTTL, nextFail, blockMode = 7200, true, false
				srvMu.Unlock()
				if _, err := c.Token(context.Background()); err == nil {
					t.Fatalf("seed=%v step=%d: expected transient token error", seed, step)
				}
				srvMu.Lock()
				nextFail = false
				srvMu.Unlock()
				tok, err := c.Token(context.Background())
				if err != nil || tok == "" {
					t.Fatalf("seed=%v step=%d: recovery after error failed: %q, %v", seed, step, tok, err)
				}
				seenTokens = append(seenTokens, tok)
				errorRecovered++

			case 6: // Advance clock moderately
				clockMu.Lock()
				now = now.Add(time.Duration(rng.IntN(4000)) * time.Second)
				clockMu.Unlock()

			case 7: // Pre-canceled context never touches server or mutates fetching
				pre, cancel := context.WithCancel(context.Background())
				cancel()
				c.mu.Lock()
				c.token, c.expires = "", time.Time{}
				c.mu.Unlock()
				srvMu.Lock()
				beforeSeq := nextSeq
				srvMu.Unlock()
				if _, err := c.Token(pre); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%v step=%d: pre-canceled Token got %v", seed, step, err)
				}
				srvMu.Lock()
				afterSeq := nextSeq
				srvMu.Unlock()
				if afterSeq != beforeSeq {
					t.Fatalf("seed=%v step=%d: pre-canceled Token issued HTTP request", seed, step)
				}
			}

			// Global state-machine invariants after every quiescent step.
			c.mu.Lock()
			if c.fetching != nil {
				c.mu.Unlock()
				t.Fatalf("seed=%v step=%d: dangling in-flight fetch after step", seed, step)
			}
			clockMu.Lock()
			curNow := now
			clockMu.Unlock()
			if c.token != "" && c.expires.Sub(curNow) > 24*time.Hour {
				exp := c.expires
				c.mu.Unlock()
				t.Fatalf("seed=%v step=%d: cached expiry %v exceeds 24h bound from %v", seed, step, exp, curNow)
			}
			c.mu.Unlock()
		}
	}

	// Anti-vacuity gate: every critical branch must have executed.
	if cacheHits == 0 || singleflightCoalesced == 0 || partialCancelSurvived == 0 ||
		allWaitersCanceled == 0 || staleRevokeIgnored == 0 || currentRevokeCleared == 0 ||
		shortTTLExpired == 0 || errorRecovered == 0 {
		t.Fatalf("vacuous property test coverage: cacheHits=%d singleflight=%d partialCancel=%d allCancel=%d staleRevoke=%d curRevoke=%d shortTTL=%d errRec=%d",
			cacheHits, singleflightCoalesced, partialCancelSurvived, allWaitersCanceled,
			staleRevokeIgnored, currentRevokeCleared, shortTTLExpired, errorRecovered)
	}
}
