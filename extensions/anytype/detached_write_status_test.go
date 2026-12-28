package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type spyHubNotifier struct {
	mu    sync.Mutex
	pages []string
	ch    chan string
}

func newSpyHubNotifier() *spyHubNotifier {
	return &spyHubNotifier{ch: make(chan string, 8)}
}

func (s *spyHubNotifier) Invalidate(page string) error {
	s.mu.Lock()
	s.pages = append(s.pages, page)
	s.mu.Unlock()
	select {
	case s.ch <- page:
	default:
	}
	return nil
}

func (s *spyHubNotifier) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func TestDoActionDetachesWriteFromLeaderCancelAndInvalidatesUI(t *testing.T) {
	createStarted := make(chan struct{})
	releaseCreate := make(chan struct{})
	var createCalls atomic.Int32
	var createCtxCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/spaces/space-1/types":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"key":"page","layout":"basic","name":"Page"}],"pagination":{"has_more":false}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/spaces/space-1/objects":
			createCalls.Add(1)
			close(createStarted)
			select {
			case <-releaseCreate:
			case <-r.Context().Done():
				createCtxCanceled.Store(true)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"object":{"id":"obj-99","name":"Design Doc"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newApp()
	hub := newSpyHubNotifier()
	store := newWriteStore("")
	waiterReady := make(chan struct{})
	var waitOnce sync.Once
	store.onWait = func() { waitOnce.Do(func() { close(waiterReady) }) }
	a.mu.Lock()
	a.client = newClient(srv.URL, "secret-api-key")
	a.hub = hub
	a.receipts = store
	a.mu.Unlock()

	rawArgs, _ := json.Marshal(createArgs{
		SpaceID: "space-1",
		TypeKey: "page",
		Name:    "Design Doc",
		Body:    "Hello world",
	})

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "req-detach-1", "anytype_create_object", rawArgs)
		leaderErrCh <- err
	}()
	<-createStarted

	type waiterOut struct {
		res map[string]any
		err error
	}
	waiterCh := make(chan waiterOut, 1)
	go func() {
		res, err := a.doAction(t.Context(), "req-detach-1", "anytype_create_object", rawArgs)
		waiterCh <- waiterOut{res: res, err: err}
	}()
	<-waiterReady

	// Cancel the leader while the POST is still in flight.
	cancelLeader()

	select {
	case err := <-leaderErrCh:
		if !errors.Is(err, context.Canceled) {
			close(releaseCreate)
			t.Fatalf("leader error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		close(releaseCreate)
		t.Fatal("leader did not return promptly after cancellation")
	}

	// Release the remote POST; detached write must complete cleanly for the live waiter.
	close(releaseCreate)

	select {
	case out := <-waiterCh:
		if out.err != nil {
			t.Fatalf("live waiter failed after leader cancel: %v", out.err)
		}
		if got, _ := out.res["text"].(string); !strings.Contains(got, "obj-99") {
			t.Fatalf("waiter text = %q, want created object ID obj-99", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("live waiter did not complete")
	}

	if createCtxCanceled.Load() {
		t.Fatal("remote create request was canceled when leader context canceled")
	}
	if got := createCalls.Load(); got != 1 {
		t.Fatalf("createCalls = %d, want 1", got)
	}
	select {
	case page := <-hub.ch:
		if page != pageUI {
			t.Fatalf("invalidated page = %q, want %q", page, pageUI)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected UI invalidation after detached write completion")
	}

	// Subsequent replay must return the stored receipt without re-invoking create or invalidating again.
	replayRes, err := a.doAction(t.Context(), "req-detach-1", "anytype_create_object", rawArgs)
	if err != nil {
		t.Fatalf("replay after detached completion failed: %v", err)
	}
	if got, _ := replayRes["text"].(string); !strings.Contains(got, "obj-99") {
		t.Fatalf("replay text = %q, want obj-99", got)
	}
	if got := createCalls.Load(); got != 1 {
		t.Fatalf("createCalls after replay = %d, want 1", got)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("hub invalidation count = %d, want 1", got)
	}
}

func TestInitNilHubDoesNotPanicOnActionInvalidate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/spaces/space-1/types":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"key":"page","layout":"basic","name":"Page"}],"pagination":{"has_more":false}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/spaces/space-1/objects":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"object":{"id":"obj-nilhub","name":"Safe"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newApp()
	cfgJSON, _ := json.Marshal(map[string]string{"instance_url": srv.URL})
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"api_key": "valid-key"},
		},
	}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("init with nil hub failed: %v", err)
	}

	rawArgs, _ := json.Marshal(createArgs{
		SpaceID: "space-1",
		TypeKey: "page",
		Name:    "Safe",
		Body:    "Body",
	})
	res, err := a.doAction(t.Context(), "req-nilhub-1", "anytype_create_object", rawArgs)
	if err != nil {
		t.Fatalf("doAction with nil hub failed: %v", err)
	}
	if got, _ := res["text"].(string); !strings.Contains(got, "obj-nilhub") {
		t.Fatalf("unexpected text %q", got)
	}
}

func TestStaleClientErrorDoesNotPoisonRotatedConfigStatus(t *testing.T) {
	reqStarted := make(chan struct{})
	releaseOld := make(chan struct{})

	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reqStarted)
		<-releaseOld
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"sp-1","name":"Main"}],"pagination":{"has_more":false}}`))
	}))
	defer newSrv.Close()

	a := newApp()
	oldCfg, _ := json.Marshal(map[string]string{"instance_url": oldSrv.URL})
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  oldCfg,
			Secrets: map[string]string{"api_key": "expired-key"},
		},
	}, nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}

	oldDone := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`))
		oldDone <- err
	}()
	<-reqStarted

	// Rotate credentials to the healthy server while the old request is in flight.
	newCfg, _ := json.Marshal(map[string]string{"instance_url": newSrv.URL})
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  newCfg,
			Secrets: map[string]string{"api_key": "fresh-key"},
		},
	}, nil); err != nil {
		close(releaseOld)
		t.Fatalf("rotate init: %v", err)
	}

	// Verify fresh config works.
	if _, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`)); err != nil {
		close(releaseOld)
		t.Fatalf("callTool on fresh config: %v", err)
	}

	// Let the stale 401 finish; it must NOT poison status.
	close(releaseOld)
	if err := <-oldDone; !errors.Is(err, errToken) {
		t.Fatalf("old callTool error = %v, want errToken", err)
	}

	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("status after stale 401 = %#v, want state=ok", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("status after stale 401 unexpectedly kept error: %#v", st)
	}
}

func TestRedactSecretsHandlesAtSignInProxyPassword(t *testing.T) {
	msg := `Get "https://anytype.local/v1/spaces": proxyconnect tcp: http://alice:p@ss:w@rd!123@proxy.internal:8080: EOF`
	redacted := redactSecrets(msg, "tok+secret/1")
	for _, leak := range []string{"alice", "p@ss", "w@rd!123"} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("redacted error leaked %q: %s", leak, redacted)
		}
	}
	if !strings.Contains(redacted, "http://[REDACTED]@proxy.internal:8080") {
		t.Fatalf("expected host preserved after redaction, got: %s", redacted)
	}
	if !strings.Contains(redacted, "https://anytype.local/v1/spaces") {
		t.Fatalf("expected adjacent non-credential URL preserved, got: %s", redacted)
	}

	escapedTok := url.QueryEscape("tok+secret/1")
	if got := redactSecrets("query token="+escapedTok, "tok+secret/1"); strings.Contains(got, escapedTok) {
		t.Fatalf("query-escaped token leaked: %s", got)
	}

	c := newClient("https://anytype.local", "valid-token")
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxy http://bob:s@cret@proxy:8080 failed")
		}),
	}
	err := c.do(t.Context(), http.MethodGet, "/v1/spaces", nil, nil, nil)
	if err == nil {
		t.Fatal("expected error from failing transport")
	}
	if strings.Contains(err.Error(), "s@cret") || strings.Contains(err.Error(), "bob") {
		t.Fatalf("transport error leaked proxy credentials: %v", err)
	}
}

func TestPropertyDetachedSingleflightWriteStore(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
		numWaiters := rapid.IntRange(1, 4).Draw(rt, "numWaiters")
		failWrite := rapid.Bool().Draw(rt, "failWrite")
		reqID := fmt.Sprintf("prop-req-%d", rapid.IntRange(1, 1000).Draw(rt, "reqNum"))
		key := fmt.Sprintf("anytype_create_object:sha256:%04x", rapid.IntRange(0, 0xffff).Draw(rt, "keyNum"))

		store := newWriteStore("")
		started := make(chan struct{})
		release := make(chan struct{})
		var execCount atomic.Int32

		leaderCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		type res struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan res, 1)
		go func() {
			txt, rep, err := store.commitWithKeys(leaderCtx, reqID, key, "", nil, func() (string, error) {
				execCount.Add(1)
				close(started)
				<-release
				if failWrite {
					return "", errors.New("boom")
				}
				return "created-ok", nil
			})
			leaderCh <- res{text: txt, replayed: rep, err: err}
		}()
		<-started

		waiterChs := make([]chan res, numWaiters)
		var waitersReady atomic.Int32
		allReady := make(chan struct{})
		var readyOnce sync.Once
		store.mu.Lock()
		store.onWait = func() {
			if int(waitersReady.Add(1)) == numWaiters {
				readyOnce.Do(func() { close(allReady) })
			}
		}
		store.mu.Unlock()

		for i := 0; i < numWaiters; i++ {
			ch := make(chan res, 1)
			waiterChs[i] = ch
			go func() {
				txt, rep, err := store.commitWithKeys(t.Context(), reqID, key, "", nil, func() (string, error) {
					execCount.Add(1)
					return "duplicate", nil
				})
				ch <- res{text: txt, replayed: rep, err: err}
			}()
		}
		<-allReady

		if cancelLeader {
			cancel()
			got := <-leaderCh
			if !errors.Is(got.err, context.Canceled) {
				close(release)
				rt.Fatalf("canceled leader err = %v, want context.Canceled", got.err)
			}
		}

		close(release)

		if !cancelLeader {
			got := <-leaderCh
			if failWrite {
				if got.err == nil {
					rt.Fatal("expected leader error on failed write")
				}
			} else if got.err != nil || got.replayed || got.text != "created-ok" {
				rt.Fatalf("leader got (%q, %v, %v), want (created-ok, false, nil)", got.text, got.replayed, got.err)
			}
		}

		for i, ch := range waiterChs {
			got := <-ch
			if failWrite {
				if got.err == nil {
					rt.Fatalf("waiter %d expected error on failed write", i)
				}
			} else if got.err != nil || !got.replayed || got.text != "created-ok" {
				rt.Fatalf("waiter %d got (%q, %v, %v), want (created-ok, true, nil)", i, got.text, got.replayed, got.err)
			}
		}

		if c := execCount.Load(); c != 1 {
			rt.Fatalf("fn executed %d times, want exactly 1", c)
		}
	})
}

func TestPropertyRedactURLUserinfoNeverLeaksPassword(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "user")
		passA := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "passA")
		passB := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "passB")
		pass := passA + "@" + passB
		host := rapid.StringMatching(`[a-z]{4,8}\.internal:8080`).Draw(rt, "host")
		raw := fmt.Sprintf(`Get "https://api.example.com/v1": dial proxy http://%s:%s@%s/connect failed`, user, pass, host)

		out := redactSecrets(raw, "")
		if strings.Contains(out, passA) || strings.Contains(out, passB) || strings.Contains(out, user+":") {
			rt.Fatalf("redaction leaked credential from %q -> %q", raw, out)
		}
		if !strings.Contains(out, "https://api.example.com/v1") {
			rt.Fatalf("redaction damaged unrelated URL: %q", out)
		}
		if !strings.Contains(out, "[REDACTED]@"+host) {
			rt.Fatalf("redaction failed to keep proxy host %q in %q", host, out)
		}
	})
}
