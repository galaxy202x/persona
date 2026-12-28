package wechat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/wire"
)

func waitCh(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitErrCh(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func drainReqBody(req *http.Request) []byte {
	if req.Body == nil {
		return nil
	}
	b, _ := io.ReadAll(req.Body)
	return b
}

func TestLoginStepStaleQRCannotBindAfterLogout(t *testing.T) {
	pollEntered := make(chan struct{}, 1)
	releasePoll := make(chan struct{})
	var pollCanceled atomic.Bool

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		var body string
		switch req.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			body = `{"ret":0,"qrcode":"qr-stale","qrcode_img_content":"https://liteapp.weixin.qq.com/q/stale"}`
		case "/ilink/bot/get_qrcode_status":
			select {
			case pollEntered <- struct{}{}:
			default:
			}
			select {
			case <-req.Context().Done():
				pollCanceled.Store(true)
				return nil, req.Context().Err()
			case <-releasePoll:
				body = `{"ret":0,"status":"confirmed","bot_token":"STALE-TOK","ilink_bot_id":"bot-stale","ilink_user_id":"stale@im.wechat","baseurl":"https://ilinkai.weixin.qq.com/"}`
			}
		default:
			body = `{"ret":0}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})

	sec := &memSecrets{}
	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	ctx := context.Background()
	if _, err := bot.LoginStep(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	type stepRes struct {
		prompt wire.ConnectorPrompt
		err    error
	}
	done := make(chan stepRes, 1)
	go func() {
		p, err := bot.LoginStep(ctx, stepQR, nil)
		done <- stepRes{p, err}
	}()
	waitCh(t, pollEntered, "PollQR entry")

	if err := bot.Logout(ctx); err != nil {
		t.Fatal(err)
	}

	var res stepRes
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		close(releasePoll)
		t.Fatal("Logout did not cancel hung PollQR")
	}
	close(releasePoll)
	if res.prompt.Done || res.err == nil {
		t.Fatalf("stale PollQR after Logout should fail and not confirm: prompt=%+v err=%v", res.prompt, res.err)
	}
	if !pollCanceled.Load() {
		t.Fatal("Logout did not cancel in-flight PollQR")
	}
	if st := sec.state(t); st.Creds != nil {
		t.Fatalf("stale QR bound credentials after Logout: %+v", st.Creds)
	}
	if st := bot.Status(ctx); st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("status after Logout + stale QR = %+v, want not_signed_in", st)
	}
}

func TestLoginStepStaleQRConfirmedAfterNewLoginDoesNotClobberNewQR(t *testing.T) {
	poll1Entered := make(chan struct{}, 1)
	releasePoll1 := make(chan struct{})
	var qrSeq atomic.Int32

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		var body string
		switch req.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			n := qrSeq.Add(1)
			if n == 1 {
				body = `{"ret":0,"qrcode":"qr-1","qrcode_img_content":"https://liteapp.weixin.qq.com/q/1"}`
			} else {
				body = `{"ret":0,"qrcode":"qr-2","qrcode_img_content":"https://liteapp.weixin.qq.com/q/2"}`
			}
		case "/ilink/bot/get_qrcode_status":
			if req.URL.Query().Get("qrcode") == "qr-1" {
				select {
				case poll1Entered <- struct{}{}:
				default:
				}
				// Even if the transport ignores cancellation and delivers a confirmed response,
				// confirmQR must reject the stale pendingQR atomically.
				<-releasePoll1
				body = `{"ret":0,"status":"confirmed","bot_token":"OLD-QR-TOK","ilink_bot_id":"bot-old","ilink_user_id":"old@im.wechat","baseurl":"https://ilinkai.weixin.qq.com/"}`
			} else {
				body = `{"ret":0,"status":"wait"}`
			}
		default:
			body = `{"ret":0}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})

	sec := &memSecrets{}
	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	ctx := context.Background()
	if _, err := bot.LoginStep(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := bot.LoginStep(ctx, stepQR, nil)
		done <- err
	}()
	waitCh(t, poll1Entered, "qr-1 PollQR entry")

	// Start a fresh QR login while qr-1 is still in flight.
	p2, err := bot.LoginStep(ctx, "", nil)
	if err != nil || p2.URL != "https://liteapp.weixin.qq.com/q/2" {
		t.Fatalf("fresh LoginStep: prompt=%+v err=%v", p2, err)
	}
	close(releasePoll1)
	if err := waitErrCh(t, done, "stale qr-1 LoginStep"); err == nil {
		t.Fatal("stale qr-1 confirmation must fail after fresh LoginStep")
	}
	if st := sec.state(t); st.Creds != nil {
		t.Fatalf("stale qr-1 bound credentials over fresh QR: %+v", st.Creds)
	}
	bot.mu.Lock()
	curQR := bot.qr
	bot.mu.Unlock()
	if curQR == nil || curQR.qr.Code != "qr-2" {
		t.Fatalf("fresh qr-2 was lost or overwritten: %+v", curQR)
	}
}

func TestLoginStepCancellationAndUnknownStep(t *testing.T) {
	pollEntered := make(chan struct{}, 1)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		if req.URL.Path == "/ilink/bot/get_bot_qrcode" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"ret":0,"qrcode":"qr-c","qrcode_img_content":"https://liteapp.weixin.qq.com/q/c"}`)),
				Request:    req,
			}, nil
		}
		select {
		case pollEntered <- struct{}{}:
		default:
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})

	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, &memSecrets{})

	ctx := context.Background()
	if _, err := bot.LoginStep(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := bot.LoginStep(ctx, "bogus-step", nil); err == nil {
		t.Fatal("unknown LoginStep step was accepted instead of rejected")
	}

	cctx, cancel := context.WithCancel(ctx)
	errCh := make(chan error, 1)
	go func() {
		_, err := bot.LoginStep(cctx, stepQR, nil)
		errCh <- err
	}()
	waitCh(t, pollEntered, "PollQR entry")
	cancel()
	if err := waitErrCh(t, errCh, "cancelled LoginStep"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled LoginStep returned %v, want context.Canceled", err)
	}
}

func TestLogoutUnbindsBeforeNotifyStopPreventingPollRestartAndRebindClobber(t *testing.T) {
	notifyStopEntered := make(chan struct{}, 1)
	releaseNotifyStop := make(chan struct{})
	pollStartedA := make(chan struct{}, 1)
	var oldTokenPollsAfterLogout atomic.Int32
	var logoutTriggered atomic.Bool

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		auth := req.Header.Get("Authorization")
		switch req.URL.Path {
		case "/ilink/bot/msg/notifystop":
			if auth == "Bearer tok-a" {
				select {
				case notifyStopEntered <- struct{}{}:
				default:
				}
				<-releaseNotifyStop
			}
		case "/ilink/bot/getupdates":
			if auth == "Bearer tok-a" {
				if logoutTriggered.Load() {
					oldTokenPollsAfterLogout.Add(1)
				}
				select {
				case pollStartedA <- struct{}{}:
				default:
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ret":0}`)),
			Request:    req,
		}, nil
	})

	sec := &memSecrets{}
	saved, _ := json.Marshal(state{
		Creds: &ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin},
	})
	_ = sec.Save(context.Background(), saved)

	bot := New(Options{
		Lang: "en",
		Hub:  &testHub{},
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	runCtx, stopRun := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(runCtx)
	}()
	defer func() {
		stopRun()
		waitCh(t, runDone, "Run exit")
	}()

	waitCh(t, pollStartedA, "initial poll for tok-a")
	logoutTriggered.Store(true)

	logoutDone := make(chan error, 1)
	go func() {
		logoutDone <- bot.Logout(context.Background())
	}()
	waitCh(t, notifyStopEntered, "NotifyStop entry")

	// While NotifyStop is still in-flight, local state must already be unbound so Run cannot restart tok-a,
	// and a new binding established now must survive Logout returning.
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("status while NotifyStop in flight = %+v, want not_signed_in", st)
	}
	if st := sec.state(t); st.Creds != nil {
		t.Fatalf("creds still present while NotifyStop in flight: %+v", st.Creds)
	}

	newCreds := ilink.Credentials{Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), newCreds)
	close(releaseNotifyStop)
	if err := waitErrCh(t, logoutDone, "Logout completion"); err != nil {
		t.Fatal(err)
	}

	if got := oldTokenPollsAfterLogout.Load(); got != 0 {
		t.Fatalf("Run restarted %d GetUpdates poll(s) on logged-out token during Logout", got)
	}
	if st := sec.state(t); st.Creds == nil || st.Creds.Token != "tok-b" {
		t.Fatalf("Logout clobbered newly bound account B: %+v", st.Creds)
	}
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateOk || !strings.Contains(st.Account, "wner-b") {
		t.Fatalf("Logout clobbered newly bound account B status: %+v", st)
	}
}

func TestRebindClearsCrossAccountTypingSeenLastEventAndClient(t *testing.T) {
	var mu sync.Mutex
	var getConfigUsers []string
	type setTypingCall struct {
		user   string
		ticket string
	}
	var setTypingCalls []setTypingCall
	var ticketSeq atomic.Int32

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw := drainReqBody(req)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		out := `{"ret":0}`
		switch req.URL.Path {
		case "/ilink/bot/getconfig":
			n := ticketSeq.Add(1)
			mu.Lock()
			getConfigUsers = append(getConfigUsers, body["ilink_user_id"].(string))
			mu.Unlock()
			out = `{"ret":0,"typing_ticket":"ticket-` + string(rune('0'+n)) + `"}`
		case "/ilink/bot/sendtyping":
			mu.Lock()
			setTypingCalls = append(setTypingCalls, setTypingCall{
				user:   body["ilink_user_id"].(string),
				ticket: body["typing_ticket"].(string),
			})
			mu.Unlock()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(out)),
			Request:    req,
		}, nil
	})

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	hub := &testHub{}
	sec := &memSecrets{}
	bot := New(Options{
		Hub:  hub,
		Lang: "en",
		Now: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		},
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	credsA := ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin}
	clientA, err := bot.opt.NewClient(credsA.BaseURL, credsA.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = clientA
	bot.st.Creds = &credsA
	bot.mu.Unlock()

	ctx := context.Background()
	bot.handle(ctx, clientA, credsA, ilink.Message{ID: "message:1", From: credsA.UserID, ContextToken: "ctx-a", Text: "hello A"})
	if len(hub.all()) != 1 {
		t.Fatalf("expected owner A message delivered, got %d", len(hub.all()))
	}
	if err := bot.Typing(ctx, true); err != nil {
		t.Fatal(err)
	}

	// Directly rebind from Account A to Account B without Logout.
	credsB := ilink.Credentials{Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(ctx, credsB)

	if !bot.Status(ctx).LastEvent.IsZero() {
		t.Fatalf("account B inherited account A LastEvent: %v", bot.Status(ctx).LastEvent)
	}
	bot.mu.Lock()
	staleClient := bot.client
	staleTyping := bot.typing
	bot.mu.Unlock()
	if staleClient != nil {
		t.Fatal("bound left account A's client installed")
	}
	if staleTyping != nil {
		t.Fatal("bound left account A's typing ticket installed")
	}

	clientB, err := bot.opt.NewClient(credsB.BaseURL, credsB.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.client = clientB
	bot.mu.Unlock()

	// Account B receives message:1 (same ID as Account A's message:1) — must NOT be dropped as Seen!
	bot.handle(ctx, clientB, credsB, ilink.Message{ID: "message:1", From: credsB.UserID, ContextToken: "ctx-b", Text: "hello B"})
	if len(hub.all()) != 2 {
		t.Fatalf("account B's message:1 was dropped due to stale Seen from account A: %+v", hub.all())
	}

	// Advance clock by 6s and call Typing(true) for Account B: must fetch a NEW ticket for Account B, never reuse ticket-1!
	nowMu.Lock()
	now = now.Add(6 * time.Second)
	nowMu.Unlock()
	if err := bot.Typing(ctx, true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotUsers := append([]string(nil), getConfigUsers...)
	gotCalls := append([]setTypingCall(nil), setTypingCalls...)
	mu.Unlock()
	if len(gotUsers) != 2 || gotUsers[1] != credsB.UserID {
		t.Fatalf("account B Typing did not fetch its own ticket: getConfigUsers=%v", gotUsers)
	}
	if len(gotCalls) != 2 || gotCalls[1].user != credsB.UserID || gotCalls[1].ticket == gotCalls[0].ticket {
		t.Fatalf("account B Typing reused account A's ticket: calls=%+v", gotCalls)
	}

	// Logout must also clear Seen so a subsequent binding can receive message:1.
	if err := bot.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	credsC := ilink.Credentials{Token: "tok-c", BotID: "bot-c", UserID: "owner-c@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(ctx, credsC)
	clientC, err := bot.opt.NewClient(credsC.BaseURL, credsC.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.client = clientC
	bot.mu.Unlock()
	bot.handle(ctx, clientC, credsC, ilink.Message{ID: "message:1", From: credsC.UserID, ContextToken: "ctx-c", Text: "hello C"})
	if len(hub.all()) != 3 {
		t.Fatalf("account C's message:1 was dropped due to stale Seen across Logout: %+v", hub.all())
	}
}

func TestStaleServeBadAddressDoesNotUnbindNewerAccount(t *testing.T) {
	newClientEntered := make(chan struct{}, 1)
	releaseBadNewClient := make(chan struct{})

	sec := &memSecrets{}
	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			if token == "tok-bad" {
				select {
				case newClientEntered <- struct{}{}:
				default:
				}
				<-releaseBadNewClient
				return nil, errors.New("invalid base address")
			}
			return ilink.New(ilink.Options{BaseURL: base, Token: token})
		},
	}, sec)

	badCreds := ilink.Credentials{Token: "tok-bad", BotID: "bot-bad", UserID: "bad@im.wechat", BaseURL: "https://bad.invalid"}
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &badCreds
	bot.mu.Unlock()

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		bot.serve(context.Background(), badCreds)
	}()
	waitCh(t, newClientEntered, "NewClient for tok-bad")

	goodCreds := ilink.Credentials{Token: "tok-good", BotID: "bot-good", UserID: "good@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), goodCreds)
	close(releaseBadNewClient)
	waitCh(t, serveDone, "stale serve exit")

	if st := sec.state(t); st.Creds == nil || st.Creds.Token != "tok-good" {
		t.Fatalf("stale bad-address serve unbound the new valid account: %+v", st.Creds)
	}
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateOk {
		t.Fatalf("stale bad-address serve clobbered new valid account status: %+v", st)
	}
}

func TestStaleSendForgetCannotWipeNewBindingsProgressAndStopsBetweenPieces(t *testing.T) {
	part1Entered := make(chan struct{}, 1)
	releasePart1 := make(chan struct{})
	var mu sync.Mutex
	var sentToA int

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw := drainReqBody(req)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if req.URL.Path == "/ilink/bot/sendmessage" {
			msg := body["msg"].(map[string]any)
			if msg["to_user_id"] == "owner-a@im.wechat" {
				mu.Lock()
				sentToA++
				n := sentToA
				mu.Unlock()
				if n == 1 {
					select {
					case part1Entered <- struct{}{}:
					default:
					}
					<-releasePart1
				}
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ret":0,"message_id":"srv-1"}`)),
			Request:    req,
		}, nil
	})

	sec := &memSecrets{}
	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	credsA := ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin}
	clientA, err := bot.opt.NewClient(credsA.BaseURL, credsA.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = clientA
	bot.st.Creds = &credsA
	bot.st.Context = "ctx-a"
	bot.mu.Unlock()

	twoParts := strings.Repeat("answer-body-", 300) // splits into 2 WeChat pieces
	sendDone := make(chan error, 1)
	go func() {
		_, err := bot.Send(context.Background(), wire.ChannelSendParams{
			Ref:  "shared-ref",
			Text: twoParts,
			Kind: wire.ChannelSendKindAnswer,
		})
		sendDone <- err
	}()
	waitCh(t, part1Entered, "Account A part 1 send")

	// Rebind to Account B and record Account B's in-progress state for the same ref.
	credsB := ilink.Credentials{Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), credsB)
	genB := bot.sendGeneration()
	bot.keep("shared-ref", genB, sendProgress{
		sum:   "sum-b",
		round: 1,
		done:  map[string]bool{"piece-b-1": true},
	})

	// Release Account A's part 1: Account A must NOT send part 2 and must NOT wipe Account B's progress!
	close(releasePart1)
	err = waitErrCh(t, sendDone, "Account A send completion")
	if !errors.Is(err, errRebound) {
		t.Fatalf("stale multi-part send across rebind returned %v, want errRebound", err)
	}
	mu.Lock()
	aSends := sentToA
	mu.Unlock()
	if aSends != 1 {
		t.Fatalf("Account A sent %d parts after rebind, want 1 (part 2 must be aborted)", aSends)
	}
	bot.mu.Lock()
	prB, ok := bot.progress["shared-ref"]
	bot.mu.Unlock()
	if !ok || prB.sum != "sum-b" || !prB.done["piece-b-1"] {
		t.Fatalf("stale Account A send wiped Account B's sendProgress: ok=%v pr=%+v", ok, prB)
	}
}

func TestTypingOffDuringTypingTicketPreventsStuckTypingIndicator(t *testing.T) {
	ticketEntered := make(chan struct{}, 1)
	releaseTicket := make(chan struct{})
	var setTypingOn atomic.Int32

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw := drainReqBody(req)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		out := `{"ret":0}`
		switch req.URL.Path {
		case "/ilink/bot/getconfig":
			select {
			case ticketEntered <- struct{}{}:
			default:
			}
			<-releaseTicket
			out = `{"ret":0,"typing_ticket":"TT-1"}`
		case "/ilink/bot/sendtyping":
			if body["status"] == float64(1) {
				setTypingOn.Add(1)
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(out)),
			Request:    req,
		}, nil
	})

	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, &memSecrets{})
	creds := ilink.Credentials{Token: "tok-1", BotID: "b1", UserID: "u1@im.wechat", BaseURL: ilink.AuthOrigin}
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &creds
	bot.st.Context = "ctx-1"
	bot.mu.Unlock()

	onDone := make(chan error, 1)
	go func() {
		onDone <- bot.Typing(context.Background(), true)
	}()
	waitCh(t, ticketEntered, "TypingTicket entry")

	// Turn ends and hub turns typing OFF while TypingTicket is still in flight.
	if err := bot.Typing(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	close(releaseTicket)
	if err := waitErrCh(t, onDone, "Typing(true) exit"); err != nil {
		t.Fatal(err)
	}

	if got := setTypingOn.Load(); got != 0 {
		t.Fatalf("stale Typing(true) still sent SetTyping(on) %d time(s) after Typing(false)", got)
	}
	bot.mu.Lock()
	stuck := bot.typing
	bot.mu.Unlock()
	if stuck != nil {
		t.Fatalf("stale Typing(true) left typing state stuck on: %+v", stuck)
	}
}

func TestHandleAbortedByLogoutDoesNotDeliverPartialMessageOrResurrectQuotes(t *testing.T) {
	dlEntered := make(chan struct{}, 1)
	keyHex := "00112233445566778899aabbccddeeff"

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		if req.URL.Path == "/c2c/download" {
			select {
			case dlEntered <- struct{}{}:
			default:
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ret":0}`)),
			Request:    req,
		}, nil
	})

	hub := &testHub{}
	sec := &memSecrets{}
	bot := New(Options{
		Hub:     hub,
		Lang:    "en",
		DataDir: t.TempDir(),
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	creds := ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin}
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(context.Background())
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.pollCancel = cancel
	bot.st.Creds = &creds
	bot.mu.Unlock()

	handleDone := make(chan struct{})
	go func() {
		defer close(handleDone)
		bot.handle(sctx, c, creds, ilink.Message{
			ID:           "message:99",
			SvrID:        "99",
			From:         creds.UserID,
			ContextToken: "ctx-a",
			Text:         "photo caption",
			Media: []ilink.Media{{
				Kind:   ilink.MediaImage,
				Query:  "Q-img",
				KeyHex: keyHex,
			}},
		})
	}()
	waitCh(t, dlEntered, "media download entry")

	if err := bot.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitCh(t, handleDone, "handle exit")

	if msgs := hub.all(); len(msgs) != 0 {
		t.Fatalf("aborted handle delivered message to hub after Logout: %+v", msgs)
	}
	if got := bot.quotes.lookup(quoteCacheID(creds.UserID, "99")); got != "" {
		t.Fatalf("aborted handle left quote entry after Logout: %q", got)
	}
}

type blockingSecrets struct {
	mu          sync.Mutex
	data        []byte
	blockFirst  bool
	saveEntered chan struct{}
	releaseSave chan struct{}
	saves       int
}

func (s *blockingSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), nil
}

func (s *blockingSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	s.saves++
	shouldBlock := s.blockFirst && s.saves == 1
	s.mu.Unlock()
	if shouldBlock {
		select {
		case s.saveEntered <- struct{}{}:
		default:
		}
		<-s.releaseSave
	}
	s.mu.Lock()
	s.data = append([]byte(nil), d...)
	s.mu.Unlock()
	return nil
}

func (s *blockingSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

func TestPersistStateDoesNotBlockStatusAndPreservesLatestState(t *testing.T) {
	sec := &blockingSecrets{
		blockFirst:  true,
		saveEntered: make(chan struct{}, 1),
		releaseSave: make(chan struct{}),
	}
	bot := New(Options{Lang: "en"}, sec)
	bot.mu.Lock()
	bot.loaded = true
	bot.mu.Unlock()

	bindADone := make(chan struct{})
	go func() {
		defer close(bindADone)
		bot.bound(context.Background(), ilink.Credentials{
			Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin,
		})
	}()
	waitCh(t, sec.saveEntered, "first secrets.Save entry")

	// Status() must remain responsive from memory even while secrets.Save is blocked.
	statusDone := make(chan wire.ConnectorStatus, 1)
	go func() {
		statusDone <- bot.Status(context.Background())
	}()
	select {
	case st := <-statusDone:
		if st.State != wire.ConnectorStateOk {
			t.Fatalf("unexpected status during save: %+v", st)
		}
	case <-time.After(500 * time.Millisecond):
		close(sec.releaseSave)
		waitCh(t, bindADone, "bind A cleanup")
		t.Fatal("Status() deadlocked behind slow secrets.Save holding b.mu")
	}

	// Bind B while A's save is still blocked; final persisted state must be B, never overwritten by A.
	bindBDone := make(chan struct{})
	go func() {
		defer close(bindBDone)
		bot.bound(context.Background(), ilink.Credentials{
			Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin,
		})
	}()
	// Wait until B has updated in-memory status before releasing A's save.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(bot.Status(context.Background()).Account, "wner-b") {
			break
		}
		runtime.Gosched()
	}
	close(sec.releaseSave)
	waitCh(t, bindADone, "bind A exit")
	waitCh(t, bindBDone, "bind B exit")

	var st state
	if err := json.Unmarshal(sec.data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Creds == nil || st.Creds.Token != "tok-b" {
		t.Fatalf("final persisted state lost newer binding B: %+v", st.Creds)
	}
}

func TestSentRefsPanicRecoveryUnblocksWaitersAndAllowsRetry(t *testing.T) {
	var r sentRefs
	started := make(chan struct{})
	release := make(chan struct{})
	waiterRegistered := make(chan struct{}, 1)
	r.waiting = func(string) {
		select {
		case waiterRegistered <- struct{}{}:
		default:
		}
	}

	var uncaughtPanic atomic.Bool
	firstDone := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				uncaughtPanic.Store(true)
				firstDone <- errors.New("uncaught panic")
			}
		}()
		_, err := r.do(context.Background(), "ref-panic", "k", func() (wire.ChannelSendResult, error) {
			close(started)
			<-release
			panic("simulated send panic")
		})
		firstDone <- err
	}()
	waitCh(t, started, "first send start")

	waiterDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, err := r.do(ctx, "ref-panic", "k", func() (wire.ChannelSendResult, error) {
			return wire.ChannelSendResult{MessageID: "unexpected"}, nil
		})
		waiterDone <- err
	}()
	waitCh(t, waiterRegistered, "waiter registration")

	close(release)
	firstErr := waitErrCh(t, firstDone, "first send completion")
	waiterErr := waitErrCh(t, waiterDone, "waiter completion")

	if uncaughtPanic.Load() {
		t.Fatal("sentRefs.do let send() panic escape uncaught")
	}
	if firstErr == nil {
		t.Fatal("panicking send returned nil error")
	}
	if waiterErr == nil || errors.Is(waiterErr, errStillSending) {
		t.Fatalf("waiter of panicking send got %v, want immediate non-timeout error", waiterErr)
	}

	retryCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	res, err := r.do(retryCtx, "ref-panic", "k", func() (wire.ChannelSendResult, error) {
		return wire.ChannelSendResult{MessageID: "recovered-ok"}, nil
	})
	if err != nil || res.MessageID != "recovered-ok" {
		t.Fatalf("retry after panic failed: res=%+v err=%v", res, err)
	}
}

func TestProgramStrictRPCParamValidation(t *testing.T) {
	sec := &memSecrets{}
	bot := New(Options{Lang: "en"}, sec)
	creds := ilink.Credentials{Token: "tok-1", BotID: "b1", UserID: "u1@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &creds
	bot.typing = &typing{ticket: "TT", at: time.Now(), shown: time.Now()}
	bot.mu.Unlock()
	p := &program{bot: bot}
	ctx := context.Background()

	// Malformed JSON on logout must fail and NOT log out the bound account.
	if _, err := p.connector(ctx, "logout", json.RawMessage(`{corrupt`)); err == nil {
		t.Fatal("connector.logout accepted malformed JSON")
	}
	bot.mu.Lock()
	stillBound := bot.st.Creds != nil
	bot.mu.Unlock()
	if !stillBound {
		t.Fatal("malformed connector.logout unbound the account")
	}

	// null params on login.step must fail instead of starting a QR.
	if _, err := p.connector(ctx, "login.step", json.RawMessage(`null`)); err == nil {
		t.Fatal("connector.login.step accepted null params")
	}

	// null params on channel.typing must fail and NOT clear active typing state.
	if _, err := p.channel(ctx, "typing", json.RawMessage(`null`)); err == nil {
		t.Fatal("channel.typing accepted null params")
	}
	bot.mu.Lock()
	stillTyping := bot.typing != nil
	bot.mu.Unlock()
	if !stillTyping {
		t.Fatal("null channel.typing cleared active typing state")
	}

	// Whitespace-only ref, null, and trailing JSON tokens on channel.send must fail.
	for _, raw := range []string{
		`{"contribution":"wechat","ref":"   ","text":"hi"}`,
		`null`,
		`{"contribution":"wechat","ref":"r1","text":"hi"}{"extra":1}`,
	} {
		if _, err := p.channel(ctx, "send", json.RawMessage(raw)); err == nil {
			t.Fatalf("channel.send accepted invalid params: %s", raw)
		}
	}
}

func TestQuoteStoreRejectsSymlinkAndSanitizeFileNameHardening(t *testing.T) {
	// 1) Symlink quote-index.json must not be followed.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	payload := `{"version":1,"entries":[{"id":"k1","text":"secret-outside","stored_at":1798329600000}]}`
	if err := os.WriteFile(outside, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, quoteFileName)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	store := openQuoteStoreWithPolicy(dir, func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) }, testQuotePolicy())
	if got := store.lookup("k1"); got != "" {
		t.Fatalf("quoteStore followed symlink and loaded %q", got)
	}

	// 2) sanitizeFileName strips Unicode bidi overrides, C1 controls, and bounds overly long names.
	if got := sanitizeFileName("invoice\u202efdp.exe"); got != "invoicefdp.exe" {
		t.Fatalf("bidi override not stripped: %q", got)
	}
	if got := sanitizeFileName("a\u0085b.pdf"); got != "ab.pdf" {
		t.Fatalf("C1 control not stripped: %q", got)
	}
	longName := strings.Repeat("a", 400) + ".pdf"
	sanitized := sanitizeFileName(longName)
	if len(sanitized) > 255 || !strings.HasSuffix(sanitized, ".pdf") {
		t.Fatalf("overlong filename not bounded with extension preserved: len=%d suffix=%q", len(sanitized), filepath.Ext(sanitized))
	}

	// 3) compose with nil client must never panic on image/file/video items.
	keyHex := "00112233445566778899aabbccddeeff"
	key64 := base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	got := (&Bot{}).compose(context.Background(), nil, owner, ilink.Message{
		ID: "message:nil-client",
		Media: []ilink.Media{
			{Kind: ilink.MediaImage, Query: "q1", KeyHex: keyHex},
			{Kind: ilink.MediaFile, Query: "q2", KeyB64: key64, FileName: "doc.pdf"},
			{Kind: ilink.MediaVideo, Query: "q3", KeyB64: key64},
		},
	})
	if len(got.Images) != 0 || len(got.Files) != 0 || len(got.Unsupported) != 3 {
		t.Fatalf("compose with nil client handed unexpected result: %+v", got)
	}
}

func TestStaleServeCodeReplacedDoesNotClobberNewBinding(t *testing.T) {
	pollEntered := make(chan struct{}, 1)
	releaseReplaced := make(chan struct{})

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = drainReqBody(req)
		body := `{"ret":0}`
		if req.URL.Path == "/ilink/bot/getupdates" && req.Header.Get("Authorization") == "Bearer tok-a" {
			select {
			case pollEntered <- struct{}{}:
			default:
			}
			// Simulate a CodeReplaced response arriving right as the binding changes.
			<-releaseReplaced
			body = `{"errcode":-14}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})

	sec := &memSecrets{}
	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, sec)

	credsA := ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.mu.Lock()
	bot.loaded = true
	bot.st.Creds = &credsA
	bot.mu.Unlock()

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		bot.serve(context.Background(), credsA)
	}()
	waitCh(t, pollEntered, "tok-a GetUpdates entry")

	credsB := ilink.Credentials{Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), credsB)
	close(releaseReplaced)
	waitCh(t, serveDone, "stale serve exit")

	if st := sec.state(t); st.Creds == nil || st.Creds.Token != "tok-b" {
		t.Fatalf("stale CodeReplaced unbound newer account B: %+v", st.Creds)
	}
	if st := bot.Status(context.Background()); st.State != wire.ConnectorStateOk || !strings.Contains(st.Account, "wner-b") {
		t.Fatalf("stale CodeReplaced clobbered newer account B status: %+v", st)
	}
}

func TestStaleBeginQRAndRenewQRCannotResurrectAfterLogout(t *testing.T) {
	t.Run("BeginQR in flight during Logout", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = drainReqBody(req)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"ret":0,"qrcode":"qr-late","qrcode_img_content":"https://liteapp.weixin.qq.com/q/late"}`)),
				Request:    req,
			}, nil
		})
		bot := New(Options{
			Lang: "en",
			NewClient: func(base, token string) (*ilink.Client, error) {
				return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
			},
		}, &memSecrets{})
		errCh := make(chan error, 1)
		go func() {
			_, err := bot.LoginStep(context.Background(), "", nil)
			errCh <- err
		}()
		waitCh(t, entered, "BeginQR entry")
		if err := bot.Logout(context.Background()); err != nil {
			t.Fatal(err)
		}
		close(release)
		if err := waitErrCh(t, errCh, "BeginQR exit"); !errors.Is(err, errLoginCanceled) {
			t.Fatalf("stale BeginQR returned %v, want errLoginCanceled", err)
		}
		bot.mu.Lock()
		qr := bot.qr
		bot.mu.Unlock()
		if qr != nil {
			t.Fatalf("stale BeginQR resurrected pending QR after Logout: %+v", qr)
		}
	})

	t.Run("renewQR in flight during Logout", func(t *testing.T) {
		var beginCalls atomic.Int32
		renewEntered := make(chan struct{}, 1)
		releaseRenew := make(chan struct{})
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = drainReqBody(req)
			switch req.URL.Path {
			case "/ilink/bot/get_bot_qrcode":
				if beginCalls.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"ret":0,"qrcode":"qr-1","qrcode_img_content":"https://liteapp.weixin.qq.com/q/1"}`)),
						Request:    req,
					}, nil
				}
				select {
				case renewEntered <- struct{}{}:
				default:
				}
				<-releaseRenew
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"ret":0,"qrcode":"qr-2","qrcode_img_content":"https://liteapp.weixin.qq.com/q/2"}`)),
					Request:    req,
				}, nil
			case "/ilink/bot/get_qrcode_status":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"ret":0,"status":"expired"}`)),
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"ret":0}`)),
				Request:    req,
			}, nil
		})
		bot := New(Options{
			Lang: "en",
			NewClient: func(base, token string) (*ilink.Client, error) {
				return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
			},
		}, &memSecrets{})
		if _, err := bot.LoginStep(context.Background(), "", nil); err != nil {
			t.Fatal(err)
		}
		errCh := make(chan error, 1)
		go func() {
			_, err := bot.LoginStep(context.Background(), stepQR, nil)
			errCh <- err
		}()
		waitCh(t, renewEntered, "renewQR BeginQR entry")
		if err := bot.Logout(context.Background()); err != nil {
			t.Fatal(err)
		}
		close(releaseRenew)
		if err := waitErrCh(t, errCh, "renewQR exit"); !errors.Is(err, errLoginCanceled) {
			t.Fatalf("stale renewQR returned %v, want errLoginCanceled", err)
		}
		bot.mu.Lock()
		qr := bot.qr
		bot.mu.Unlock()
		if qr != nil {
			t.Fatalf("stale renewQR resurrected pending QR after Logout: %+v", qr)
		}
	})
}

func TestTypingOffWhileSetTypingOnInFlightSendsClear(t *testing.T) {
	onEntered := make(chan struct{}, 1)
	releaseOn := make(chan struct{})
	var mu sync.Mutex
	var statuses []int

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw := drainReqBody(req)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		out := `{"ret":0}`
		switch req.URL.Path {
		case "/ilink/bot/getconfig":
			out = `{"ret":0,"typing_ticket":"TT-inflight"}`
		case "/ilink/bot/sendtyping":
			st := int(body["status"].(float64))
			mu.Lock()
			statuses = append(statuses, st)
			mu.Unlock()
			if st == 1 {
				select {
				case onEntered <- struct{}{}:
				default:
				}
				<-releaseOn
			}
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(out)),
			Request:    req,
		}, nil
	})

	bot := New(Options{
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
		},
	}, &memSecrets{})
	creds := ilink.Credentials{Token: "tok-1", BotID: "b1", UserID: "u1@im.wechat", BaseURL: ilink.AuthOrigin}
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &creds
	bot.st.Context = "ctx-1"
	bot.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- bot.Typing(context.Background(), true) }()
	waitCh(t, onEntered, "SetTyping(on) entry")

	if err := bot.Typing(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	close(releaseOn)
	if err := waitErrCh(t, done, "Typing(true) exit"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	got := append([]int(nil), statuses...)
	mu.Unlock()
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("expected SetTyping(on) followed by SetTyping(cancel), got %v", got)
	}
	bot.mu.Lock()
	stuck := bot.typing
	bot.mu.Unlock()
	if stuck != nil {
		t.Fatalf("typing state left installed after Typing(false): %+v", stuck)
	}
}

func TestLoadIgnoresCorruptPartialCredentialsAndSendDoesNotBurnRound(t *testing.T) {
	sec := &memSecrets{
		data: []byte(`{"creds":{"token":"   ","bot_id":"b1","user_id":"u1@im.wechat","base_url":"https://ilinkai.weixin.qq.com/"}}`),
	}
	bot := New(Options{Lang: "en"}, sec)
	if err := bot.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	creds := bot.st.Creds
	bot.mu.Unlock()
	if creds != nil {
		t.Fatalf("load kept corrupt blank-token credentials: %+v", creds)
	}

	// Send while unbound returns errCannotSend and does not burn a round.
	if _, err := bot.Send(context.Background(), wire.ChannelSendParams{Ref: "ref-unbound", Text: "hi"}); !errors.Is(err, errCannotSend) {
		t.Fatalf("unbound Send returned %v, want errCannotSend", err)
	}
	bot.mu.Lock()
	_, hasRound := bot.rounds["ref-unbound"]
	bot.mu.Unlock()
	if hasRound {
		t.Fatal("errCannotSend burned a round entry")
	}

	// Bound with context while poller client is reconnecting returns retryable sendFailed (not errCannotSend) and burns no round.
	bot.mu.Lock()
	bot.st.Creds = &ilink.Credentials{Token: "tok-1", BotID: "b1", UserID: "u1@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.st.Context = "ctx-1"
	bot.client = nil
	bot.mu.Unlock()
	_, err := bot.Send(context.Background(), wire.ChannelSendParams{Ref: "ref-reconnecting", Text: "hi"})
	var sf sendFailed
	if !errors.As(err, &sf) {
		t.Fatalf("Send while client reconnecting returned %v, want retryable sendFailed", err)
	}
	bot.mu.Lock()
	_, hasRound = bot.rounds["ref-reconnecting"]
	bot.mu.Unlock()
	if hasRound {
		t.Fatal("reconnecting sendFailed burned a round entry")
	}
}

func TestLateRememberOutboundCannotResurrectWipedQuotes(t *testing.T) {
	bot := New(Options{Lang: "en", DataDir: t.TempDir()}, &memSecrets{})
	credsA := ilink.Credentials{Token: "tok-a", BotID: "bot-a", UserID: "owner-a@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), credsA)
	genA := bot.sendGeneration()

	// Rebind to Account B (resets quotes and bumps sendGen).
	credsB := ilink.Credentials{Token: "tok-b", BotID: "bot-b", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin}
	bot.bound(context.Background(), credsB)

	// Late outbound quote write from genA must be dropped even if owner-a were somehow re-bound later.
	bot.rememberOutbound(genA, true, credsA.UserID, "srv-old", "secret A", nil)
	if got := bot.quotes.lookup(quoteCacheID(credsA.UserID, "srv-old")); got != "" {
		t.Fatalf("stale rememberOutbound resurrected quote after rebind: %q", got)
	}

	// Even if owner-a binds again later (new generation), genA still cannot write into the quote store.
	bot.bound(context.Background(), ilink.Credentials{Token: "tok-a2", BotID: "bot-a", UserID: credsA.UserID, BaseURL: ilink.AuthOrigin})
	bot.rememberOutbound(genA, true, credsA.UserID, "srv-old-2", "secret A2", nil)
	if got := bot.quotes.lookup(quoteCacheID(credsA.UserID, "srv-old-2")); got != "" {
		t.Fatalf("stale rememberOutbound from earlier generation wrote quote into new generation: %q", got)
	}
}

// TestBotStateMachineBoundedSeededProperty exercises randomized, deterministic sequences and concurrent bursts
// across login/logout/rebind/serve/handle/send/typing/sentRefs/quoteStore, asserting state-machine invariants and
// anti-vacuity coverage across every modeled transition.
func TestBotStateMachineBoundedSeededProperty(t *testing.T) {
	prevWait := sendRetryWait
	sendRetryWait = time.Microsecond
	t.Cleanup(func() { sendRetryWait = prevWait })

	type antiVacuity struct {
		loginBegins        atomic.Int64
		loginConfirms      atomic.Int64
		loginStaleRejected atomic.Int64
		logouts            atomic.Int64
		sameAccountRebinds atomic.Int64
		crossAccountRebind atomic.Int64
		codeReplacedUnbind atomic.Int64
		staleCodeReplaced  atomic.Int64
		ownerHandles       atomic.Int64
		strangerHandles    atomic.Int64
		sendsSucceeded     atomic.Int64
		sendsCannotSend    atomic.Int64
		sendsRebound       atomic.Int64
		sendsPanicked      atomic.Int64
		typingOn           atomic.Int64
		typingOff          atomic.Int64
	}
	var cov antiVacuity

	accounts := []struct {
		botID  string
		userID string
	}{
		{botID: "bot-alpha", userID: "alpha@im.wechat"},
		{botID: "bot-beta", userID: "beta@im.wechat"},
		{botID: "bot-gamma", userID: "gamma@im.wechat"},
	}

	seeds := []uint64{1, 2, 3, 5, 7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 20261227}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

			var netMu sync.Mutex
			tokenOwner := map[string]string{}
			ticketOwner := map[string]string{}
			qrConfirmCreds := map[string]ilink.Credentials{}
			qrSeq := 0
			ticketSeq := 0
			tokenSeq := 0
			var crossAccountTypingErr string
			var crossAccountSendErr string
			var pendingQRStatus string
			var nextCodeReplaced bool

			nextToken := func(userID string) string {
				netMu.Lock()
				defer netMu.Unlock()
				tokenSeq++
				tok := fmt.Sprintf("tok-%d-%d", seed, tokenSeq)
				tokenOwner[tok] = userID
				return tok
			}

			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				raw := drainReqBody(req)
				var body map[string]any
				if len(raw) > 0 {
					_ = json.Unmarshal(raw, &body)
				}
				authTok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
				out := `{"ret":0}`

				netMu.Lock()
				switch req.URL.Path {
				case "/ilink/bot/get_bot_qrcode":
					qrSeq++
					code := fmt.Sprintf("qr-%d-%d", seed, qrSeq)
					out = fmt.Sprintf(`{"ret":0,"qrcode":%q,"qrcode_img_content":"https://liteapp.weixin.qq.com/q/%s"}`, code, code)
				case "/ilink/bot/get_qrcode_status":
					code := req.URL.Query().Get("qrcode")
					if cr, ok := qrConfirmCreds[code]; ok {
						delete(qrConfirmCreds, code)
						out = fmt.Sprintf(`{"ret":0,"status":"confirmed","bot_token":%q,"ilink_bot_id":%q,"ilink_user_id":%q,"baseurl":%q}`,
							cr.Token, cr.BotID, cr.UserID, cr.BaseURL)
					} else if pendingQRStatus != "" {
						st := pendingQRStatus
						pendingQRStatus = ""
						out = fmt.Sprintf(`{"ret":0,"status":%q}`, st)
					} else {
						out = `{"ret":0,"status":"wait"}`
					}
				case "/ilink/bot/getupdates":
					if nextCodeReplaced {
						nextCodeReplaced = false
						out = `{"errcode":-14}`
					} else {
						out = `{"ret":0,"get_updates_buf":"cur-prop","msgs":[]}`
					}
				case "/ilink/bot/getconfig":
					u, _ := body["ilink_user_id"].(string)
					ticketSeq++
					tk := fmt.Sprintf("tk-%d-%d", seed, ticketSeq)
					ticketOwner[tk] = u
					out = fmt.Sprintf(`{"ret":0,"typing_ticket":%q}`, tk)
				case "/ilink/bot/sendtyping":
					u, _ := body["ilink_user_id"].(string)
					tk, _ := body["typing_ticket"].(string)
					if ownerOfTk, ok := ticketOwner[tk]; ok && ownerOfTk != u && crossAccountTypingErr == "" {
						crossAccountTypingErr = fmt.Sprintf("ticket %s owned by %s sent to %s", tk, ownerOfTk, u)
					}
					if ownerOfTok, ok := tokenOwner[authTok]; ok && ownerOfTok != u && crossAccountTypingErr == "" {
						crossAccountTypingErr = fmt.Sprintf("token %s owned by %s sent typing to %s", authTok, ownerOfTok, u)
					}
				case "/ilink/bot/sendmessage":
					msg, _ := body["msg"].(map[string]any)
					to, _ := msg["to_user_id"].(string)
					if ownerOfTok, ok := tokenOwner[authTok]; ok && ownerOfTok != to && !strings.HasPrefix(to, "stranger-") && crossAccountSendErr == "" {
						crossAccountSendErr = fmt.Sprintf("token %s owned by %s sent message to %s", authTok, ownerOfTok, to)
					}
					out = `{"ret":0,"message_id":"srv-prop"}`
				}
				netMu.Unlock()

				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(out)),
					Request:    req,
				}, nil
			})

			nowVal := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			var nowMu sync.Mutex
			advanceClock := func(d time.Duration) {
				nowMu.Lock()
				nowVal = nowVal.Add(d)
				nowMu.Unlock()
			}
			hub := &testHub{}
			sec := &memSecrets{}
			bot := New(Options{
				Hub:     hub,
				Lang:    "en",
				DataDir: t.TempDir(),
				Now: func() time.Time {
					nowMu.Lock()
					defer nowMu.Unlock()
					return nowVal
				},
				NewClient: func(base, token string) (*ilink.Client, error) {
					return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: rt}})
				},
			}, sec)
			bot.mu.Lock()
			bot.loaded = true
			bot.mu.Unlock()
			prog := &program{bot: bot}
			ctx := context.Background()

			// Shadow state for Phase A sequential oracle checks.
			var shadowBound *ilink.Credentials
			msgCounter := 0
			attachClient := func() {
				bot.mu.Lock()
				cr := bot.st.Creds
				if cr != nil && bot.client == nil {
					c, err := bot.opt.NewClient(cr.BaseURL, cr.Token)
					if err == nil {
						bot.client = c
					}
				}
				bot.mu.Unlock()
			}

			checkInvariants := func(stepLabel string) {
				t.Helper()
				netMu.Lock()
				typingViolation := crossAccountTypingErr
				sendViolation := crossAccountSendErr
				netMu.Unlock()
				if typingViolation != "" {
					t.Fatalf("%s: cross-account typing violation: %s", stepLabel, typingViolation)
				}
				if sendViolation != "" {
					t.Fatalf("%s: cross-account send violation: %s", stepLabel, sendViolation)
				}
				bot.mu.Lock()
				creds := bot.st.Creds
				client := bot.client
				tp := bot.typing
				ctxTok := bot.st.Context
				cursor := bot.st.Cursor
				seenLen := len(bot.st.Seen)
				progLen := len(bot.progress)
				roundLen := len(bot.rounds)
				status := bot.status
				bot.mu.Unlock()

				if creds == nil {
					if client != nil || tp != nil || ctxTok != "" || cursor != "" || seenLen != 0 || progLen != 0 || roundLen != 0 || !status.LastEvent.IsZero() {
						t.Fatalf("%s: unbound state retained residue: client=%v typing=%v ctx=%q cur=%q seen=%d prog=%d rounds=%d lastEvent=%v",
							stepLabel, client != nil, tp != nil, ctxTok, cursor, seenLen, progLen, roundLen, status.LastEvent)
					}
				} else if status.State == wire.ConnectorStateOk {
					wantAccount := account(bot.lang(), creds)
					if status.Account != wantAccount {
						t.Fatalf("%s: status account=%q, want %q", stepLabel, status.Account, wantAccount)
					}
				}
				if shadowBound != nil {
					if creds == nil || creds.Token != shadowBound.Token {
						t.Fatalf("%s: creds=%+v, shadow=%+v", stepLabel, creds, shadowBound)
					}
				} else if creds != nil {
					t.Fatalf("%s: unexpected bound creds=%+v when shadow is unbound", stepLabel, creds)
				}
				persisted := sec.state(t)
				if (persisted.Creds == nil) != (creds == nil) || (creds != nil && persisted.Creds.Token != creds.Token) {
					t.Fatalf("%s: persisted creds=%+v disagrees with memory creds=%+v", stepLabel, persisted.Creds, creds)
				}
				// Verify no quote from another account is visible when bound, and no quotes remain when unbound.
				if creds == nil {
					bot.quotes.mu.Lock()
					qCount := len(bot.quotes.entries)
					bot.quotes.mu.Unlock()
					if qCount != 0 {
						t.Fatalf("%s: quote store kept %d entries while unbound", stepLabel, qCount)
					}
				}
				// Verify sentRefs consistency.
				prog.sent.mu.Lock()
				if len(prog.sent.sent) != len(prog.sent.order) || len(prog.sent.order) > doneMost {
					prog.sent.mu.Unlock()
					t.Fatalf("%s: sentRefs mismatch sent=%d order=%d", stepLabel, len(prog.sent.sent), len(prog.sent.order))
				}
				for ref, sr := range prog.sent.sent {
					select {
					case <-sr.done:
					default:
						prog.sent.mu.Unlock()
						t.Fatalf("%s: orphaned in-flight sentRef %q", stepLabel, ref)
					}
				}
				prog.sent.mu.Unlock()
			}

			// Phase A: 60 seeded model-checked steps.
			for step := range 60 {
				op := rng.IntN(10)
				switch op {
				case 0: // Begin QR + possibly confirm or stale-reject after Logout
					if _, err := bot.LoginStep(ctx, "", nil); err != nil {
						t.Fatalf("step %d LoginStep begin: %v", step, err)
					}
					cov.loginBegins.Add(1)
					bot.mu.Lock()
					p := bot.qr
					bot.mu.Unlock()
					if p != nil {
						acc := accounts[rng.IntN(len(accounts))]
						cr := ilink.Credentials{Token: nextToken(acc.userID), BotID: acc.botID, UserID: acc.userID, BaseURL: ilink.AuthOrigin}
						if rng.IntN(3) == 0 {
							// Invalidate p via Logout, then verify confirmQR rejects stale p.
							_ = bot.Logout(ctx)
							shadowBound = nil
							cov.logouts.Add(1)
							if _, err := bot.confirmQR(ctx, p, cr); !errors.Is(err, errLoginCanceled) {
								t.Fatalf("step %d stale confirmQR succeeded: %v", step, err)
							}
							cov.loginStaleRejected.Add(1)
						} else {
							netMu.Lock()
							qrConfirmCreds[p.qr.Code] = cr
							netMu.Unlock()
							pr, err := bot.LoginStep(ctx, stepQR, nil)
							if err != nil || !pr.Done {
								t.Fatalf("step %d LoginStep confirm: %+v %v", step, pr, err)
							}
							if shadowBound != nil {
								if shadowBound.UserID == cr.UserID && shadowBound.BotID == cr.BotID {
									cov.sameAccountRebinds.Add(1)
								} else {
									cov.crossAccountRebind.Add(1)
								}
							}
							shadowBound = &cr
							cov.loginConfirms.Add(1)
							attachClient()
						}
					}
				case 1: // Logout
					if err := bot.Logout(ctx); err != nil {
						t.Fatalf("step %d Logout: %v", step, err)
					}
					shadowBound = nil
					cov.logouts.Add(1)
				case 2: // Direct rebind (same or cross account)
					var acc struct{ botID, userID string }
					if shadowBound != nil && rng.IntN(2) == 0 {
						acc.botID, acc.userID = shadowBound.BotID, shadowBound.UserID
						cov.sameAccountRebinds.Add(1)
					} else {
						acc = accounts[rng.IntN(len(accounts))]
						if shadowBound != nil && (shadowBound.UserID != acc.userID || shadowBound.BotID != acc.botID) {
							cov.crossAccountRebind.Add(1)
						} else if shadowBound != nil {
							cov.sameAccountRebinds.Add(1)
						}
					}
					cr := ilink.Credentials{Token: nextToken(acc.userID), BotID: acc.botID, UserID: acc.userID, BaseURL: ilink.AuthOrigin}
					bot.bound(ctx, cr)
					shadowBound = &cr
					attachClient()
				case 3: // CodeReplaced (active or stale token)
					if shadowBound != nil && rng.IntN(2) == 0 {
						tok := shadowBound.Token
						ok := bot.unbindWithStatus(ctx, tok, wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn, Error: "revoked"})
						if !ok {
							t.Fatalf("step %d expected active token unbind", step)
						}
						shadowBound = nil
						cov.codeReplacedUnbind.Add(1)
					} else {
						ok := bot.unbindWithStatus(ctx, "stale-nonmatching-token", wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn, Error: "revoked"})
						if ok {
							t.Fatalf("step %d stale token unexpectedly unbound current account", step)
						}
						cov.staleCodeReplaced.Add(1)
					}
				case 4: // Handle owner message
					bot.mu.Lock()
					c, cr := bot.client, bot.st.Creds
					bot.mu.Unlock()
					if c != nil && cr != nil {
						msgCounter++
						bot.handle(ctx, c, *cr, ilink.Message{
							ID:           "message:" + strconv.Itoa(msgCounter),
							SvrID:        strconv.Itoa(msgCounter),
							From:         cr.UserID,
							ContextToken: "ctx-" + strconv.Itoa(msgCounter),
							Text:         "msg-" + strconv.Itoa(msgCounter),
						})
						cov.ownerHandles.Add(1)
					}
				case 5: // Handle stranger message
					bot.mu.Lock()
					c, cr := bot.client, bot.st.Creds
					bot.mu.Unlock()
					if c != nil && cr != nil {
						msgCounter++
						bot.handle(ctx, c, *cr, ilink.Message{
							ID:           "stranger-msg:" + strconv.Itoa(msgCounter),
							From:         "stranger-" + strconv.Itoa(rng.IntN(4)) + "@im.wechat",
							ContextToken: "sctx-" + strconv.Itoa(msgCounter),
							Text:         "hi",
						})
						cov.strangerHandles.Add(1)
					}
				case 6: // Channel send via program
					ref := fmt.Sprintf("prop-ref-%d-%d", seed, rng.IntN(8))
					params, _ := json.Marshal(wire.ChannelSendParams{
						Contribution: ID,
						Ref:          ref,
						Text:         fmt.Sprintf("reply-%d", step),
						Kind:         wire.ChannelSendKindAnswer,
					})
					_, err := prog.channel(ctx, "send", params)
					if err == nil {
						cov.sendsSucceeded.Add(1)
					} else {
						cov.sendsCannotSend.Add(1)
					}
				case 7: // Stale generation sendIn
					staleGen := bot.sendGeneration()
					if shadowBound != nil {
						// Pick a different account to bump generation.
						nextAcc := accounts[0]
						if shadowBound.UserID == nextAcc.userID {
							nextAcc = accounts[1]
						}
						cr := ilink.Credentials{Token: nextToken(nextAcc.userID), BotID: nextAcc.botID, UserID: nextAcc.userID, BaseURL: ilink.AuthOrigin}
						bot.bound(ctx, cr)
						shadowBound = &cr
						attachClient()
						cov.crossAccountRebind.Add(1)
						_, err := bot.sendIn(ctx, staleGen, wire.ChannelSendParams{Ref: "stale-ref", Text: "old"})
						if !errors.Is(err, errRebound) {
							t.Fatalf("step %d stale sendIn returned %v, want errRebound", step, err)
						}
						cov.sendsRebound.Add(1)
					}
				case 8: // Typing on / off
					advanceClock(6 * time.Second)
					if rng.IntN(2) == 0 {
						_ = bot.Typing(ctx, true)
						cov.typingOn.Add(1)
					} else {
						_ = bot.Typing(ctx, false)
						cov.typingOff.Add(1)
					}
				case 9: // sentRefs panic recovery
					ref := fmt.Sprintf("panic-ref-%d-%d", seed, step)
					_, err := prog.sent.do(ctx, ref, "k-panic", func() (wire.ChannelSendResult, error) {
						panic("seeded panic")
					})
					if !errors.Is(err, errSendPanicked) {
						t.Fatalf("step %d sentRefs panic returned %v, want errSendPanicked", step, err)
					}
					cov.sendsPanicked.Add(1)
				}
				checkInvariants(fmt.Sprintf("seed=%d step=%d op=%d", seed, step, op))
			}

			// Phase B: Concurrent interleaving burst under -race.
			var wg sync.WaitGroup
			for worker := range 6 {
				worker := worker
				wg.Add(1)
				go func() {
					defer wg.Done()
					wrng := rand.New(rand.NewPCG(seed+uint64(worker+1)*101, uint64(worker+1)*7919))
					for i := range 15 {
						switch wrng.IntN(7) {
						case 0:
							_, _ = bot.LoginStep(ctx, "", nil)
						case 1:
							_, _ = bot.LoginStep(ctx, stepQR, nil)
						case 2:
							_ = bot.Logout(ctx)
						case 3:
							acc := accounts[wrng.IntN(len(accounts))]
							cr := ilink.Credentials{Token: nextToken(acc.userID), BotID: acc.botID, UserID: acc.userID, BaseURL: ilink.AuthOrigin}
							bot.bound(ctx, cr)
							attachClient()
						case 4:
							advanceClock(6 * time.Second)
							_ = bot.Typing(ctx, wrng.IntN(2) == 0)
						case 5:
							bot.mu.Lock()
							c, cr := bot.client, bot.st.Creds
							bot.mu.Unlock()
							if c != nil && cr != nil {
								bot.handle(ctx, c, *cr, ilink.Message{
									ID:           fmt.Sprintf("conc-%d-%d-%d", seed, worker, i),
									SvrID:        fmt.Sprintf("s-%d-%d-%d", seed, worker, i),
									From:         cr.UserID,
									ContextToken: fmt.Sprintf("cctx-%d-%d", worker, i),
									Text:         "concurrent",
								})
							}
						case 6:
							params, _ := json.Marshal(wire.ChannelSendParams{
								Contribution: ID,
								Ref:          fmt.Sprintf("cref-%d", wrng.IntN(4)),
								Text:         fmt.Sprintf("ctext-%d-%d", worker, i),
								Kind:         wire.ChannelSendKindAnswer,
							})
							_, _ = prog.channel(ctx, "send", params)
						}
						_ = bot.Status(ctx)
					}
				}()
			}
			wg.Wait()

			// Post-quiescence invariants (independent of shadowBound since Phase B was concurrent).
			netMu.Lock()
			typingViolation := crossAccountTypingErr
			sendViolation := crossAccountSendErr
			netMu.Unlock()
			if typingViolation != "" {
				t.Fatalf("concurrent burst cross-account typing violation: %s", typingViolation)
			}
			if sendViolation != "" {
				t.Fatalf("concurrent burst cross-account send violation: %s", sendViolation)
			}
			bot.mu.Lock()
			creds := bot.st.Creds
			if creds == nil {
				if bot.client != nil || bot.typing != nil || bot.st.Context != "" || bot.st.Cursor != "" || len(bot.st.Seen) != 0 || len(bot.progress) != 0 {
					bot.mu.Unlock()
					t.Fatalf("post-burst unbound state leaked residue")
				}
			}
			bot.mu.Unlock()
			persisted := sec.state(t)
			if (persisted.Creds == nil) != (creds == nil) || (creds != nil && persisted.Creds.Token != creds.Token) {
				t.Fatalf("post-burst persisted creds=%+v disagrees with memory creds=%+v", persisted.Creds, creds)
			}
			prog.sent.mu.Lock()
			if len(prog.sent.sent) != len(prog.sent.order) || len(prog.sent.order) > doneMost {
				prog.sent.mu.Unlock()
				t.Fatalf("post-burst sentRefs invariant broken: sent=%d order=%d", len(prog.sent.sent), len(prog.sent.order))
			}
			for ref, sr := range prog.sent.sent {
				select {
				case <-sr.done:
				default:
					prog.sent.mu.Unlock()
					t.Fatalf("post-burst orphaned in-flight sentRef %q", ref)
				}
			}
			prog.sent.mu.Unlock()
		})
	}

	// Anti-vacuity gate: every modeled state-machine transition MUST have executed across the seeded runs.
	checks := []struct {
		name string
		got  int64
	}{
		{"loginBegins", cov.loginBegins.Load()},
		{"loginConfirms", cov.loginConfirms.Load()},
		{"loginStaleRejected", cov.loginStaleRejected.Load()},
		{"logouts", cov.logouts.Load()},
		{"sameAccountRebinds", cov.sameAccountRebinds.Load()},
		{"crossAccountRebinds", cov.crossAccountRebind.Load()},
		{"codeReplacedUnbinds", cov.codeReplacedUnbind.Load()},
		{"staleCodeReplacedIgnored", cov.staleCodeReplaced.Load()},
		{"ownerHandles", cov.ownerHandles.Load()},
		{"strangerHandles", cov.strangerHandles.Load()},
		{"sendsSucceeded", cov.sendsSucceeded.Load()},
		{"sendsCannotSend", cov.sendsCannotSend.Load()},
		{"sendsRebound", cov.sendsRebound.Load()},
		{"sendsPanicked", cov.sendsPanicked.Load()},
		{"typingOn", cov.typingOn.Load()},
		{"typingOff", cov.typingOff.Load()},
	}
	for _, c := range checks {
		if c.got == 0 {
			t.Errorf("anti-vacuity gate failed: transition %q executed 0 times", c.name)
		}
	}
}
