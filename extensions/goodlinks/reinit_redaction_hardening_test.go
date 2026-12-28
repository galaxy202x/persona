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

func goodlinksInit(dir, rawURL, token string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": rawURL})
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    cfg,
			Secrets:   map[string]string{"api_token": token},
			Extension: &wire.ExtensionInfo{DataDir: dir},
		},
	}
}

func TestReinitPreservesWriteStoreInFlightAndReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var updates atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPatch {
				updates.Add(1)
				if r.URL.Path == "/api/v1/links/link-slow" && slowEntered.CompareAndSwap(false, true) {
					close(enteredCh)
					<-releaseSlow
				}
				_ = json.NewEncoder(w).Encode(sampleLink())
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(context.Background(), goodlinksInit(dir, srv.URL, testToken), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "goodlinks_mark_read", []byte(`{"link_id":"link-slow"}`))
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow update did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is in flight.
		if _, err := a.init(context.Background(), goodlinksInit(dir, srv.URL, testToken), nil); err != nil {
			close(releaseSlow)
			t.Fatalf("re-init: %v", err)
		}

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "goodlinks_mark_read", []byte(`{"link_id":"link-slow"}`))
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(context.Background(), "req-other", "goodlinks_mark_read", []byte(`{"link_id":"link-other"}`))
		if err != nil {
			close(releaseSlow)
			t.Fatalf("req-other: %v", err)
		}

		close(releaseSlow)
		slowRes := <-slowCh
		retryRes := <-retryCh
		if slowRes.err != nil {
			t.Fatalf("req-slow failed: %v", slowRes.err)
		}
		if retryRes.err != nil {
			t.Fatalf("coalesced retry after re-init failed: %v", retryRes.err)
		}
		if retryRes.out["text"] != slowRes.out["text"] {
			t.Fatalf("retry text %v != leader %v", retryRes.out["text"], slowRes.out["text"])
		}
		if updates.Load() != 2 {
			t.Fatalf("upstream PATCH calls = %d, want 2", updates.Load())
		}

		diskStore, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore: %v", err)
		}
		if got, ok := diskStore.entries["req-slow"]; !ok || got.Status != "done" || got.Text != slowRes.out["text"] {
			t.Fatalf("disk req-slow = (%+v, %v)", got, ok)
		}
		if got, ok := diskStore.entries["req-other"]; !ok || got.Status != "done" || got.Text != otherOut["text"] {
			t.Fatalf("disk req-other clobbered = (%+v, %v)", got, ok)
		}
	})

	t.Run("in-memory and transient-error reinit preserve idempotency receipts", func(t *testing.T) {
		var updates atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			updates.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sampleLink())
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		if _, err := a.init(context.Background(), goodlinksInit("", srv.URL, testToken), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}
		first, err := a.doAction(context.Background(), "req-mem", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`))
		if err != nil {
			t.Fatalf("first update: %v", err)
		}

		// Transient bad URL followed by valid re-init must not wipe receipts.
		if _, err := a.init(context.Background(), goodlinksInit("", "https://remote.example.com", testToken), nil); err == nil {
			t.Fatal("expected non-loopback URL error")
		}
		if _, err := a.init(context.Background(), goodlinksInit("", srv.URL, testToken), nil); err != nil {
			t.Fatalf("re-init: %v", err)
		}

		second, err := a.doAction(context.Background(), "req-mem", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`))
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || updates.Load() != 1 {
			t.Fatalf("updates=%d first=%v second=%v", updates.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactSecretsAuthorizationBearerQuotedAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "gl_tok/with+special=chars"
	c := newClient("http://127.0.0.1:9428", token)
	c.http = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			msg := strings.Join([]string{
				"proxy failed user=envuser",
				"decoded=p ss@word",
				"query=" + url.QueryEscape("p ss@word"),
				"path=" + url.PathEscape("p ss@word"),
				"raw=p%20ss%40word",
				"Authorization: Bearer leaked-after-scheme-secret",
				`Authorization: Bearer "quoted bearer secret"`,
				`Basic "YWxpY2U6cEBzcw=="`,
				`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
				`X-API-Key: "header-secret-val"`,
				"tokpath=" + url.PathEscape(token),
			}, "; ")
			return nil, errors.New(msg)
		}),
	}

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(context.Background(), "goodlinks_links", []byte(`{"view":"unread"}`))
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("want errUnavailable, got %v", err)
	}
	statusErr, _ := a.status()["error"].(string)
	for _, out := range []string{err.Error(), statusErr} {
		for _, leaked := range []string{
			"envuser",
			"p ss@word",
			"p+ss%40word",
			"p%20ss@word",
			"p%20ss%40word",
			"leaked-after-scheme-secret",
			"quoted bearer secret",
			"YWxpY2U6cEBzcw==",
			"cHJveHk6c2VjcmV0",
			"header-secret-val",
			token,
			url.PathEscape(token),
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("secret fragment %q leaked in %q", leaked, out)
			}
		}
	}
}

func TestCustomHTTPClientBlocksRedirectsAndNilStoreFailsClosed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"data":[]}`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v1/lists/unread", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	c.http = &http.Client{Timeout: 5 * time.Second}
	_, err := c.links(context.Background(), "unread", "", 0)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target contacted %d times", targetHits.Load())
	}

	// Nil receipts store must fail closed rather than substituting a throwaway store.
	a := &app{client: newClient(origin.URL, testToken), receipts: nil}
	if _, err := a.doAction(context.Background(), "req-nil-store", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`)); !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("nil receipts store err=%v want errStoreUnavailable", err)
	}
}

func TestGoodLinksReinitAndRedactionRapidProperty(t *testing.T) {
	var (
		totalWrites     int
		totalReplays    int
		totalValidInits int
		totalFailInits  int
		totalRedactions int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu   sync.Mutex
			hits = map[string]int{}
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(sampleLink())
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initValid := func() {
			if _, err := a.init(context.Background(), goodlinksInit(dir, srv.URL, testToken), nil); err != nil {
				rt.Fatalf("init: %v", err)
			}
		}
		initValid()
		configured := true

		type rec struct {
			linkID string
			text   string
		}
		model := map[string]rec{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // mark read
				reqID := fmt.Sprintf("gl-req-%d", step)
				linkID := fmt.Sprintf("link-%d", step)
				raw := []byte(fmt.Sprintf(`{"link_id":%q}`, linkID))
				out, err := a.doAction(context.Background(), reqID, "goodlinks_mark_read", raw)
				if configured {
					if err != nil {
						rt.Fatalf("mark_read %s: %v", reqID, err)
					}
					model[reqID] = rec{linkID: linkID, text: out["text"].(string)}
					reqIDs = append(reqIDs, reqID)
					totalWrites++
				} else if !errors.Is(err, errNotConfigured) {
					rt.Fatalf("unconfigured write err=%v want errNotConfigured", err)
				}

			case 1: // replay existing request_id
				if len(reqIDs) == 0 {
					continue
				}
				reqID := reqIDs[rapid.IntRange(0, len(reqIDs)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				raw := []byte(fmt.Sprintf(`{"link_id":%q}`, want.linkID))
				out, err := a.doAction(context.Background(), reqID, "goodlinks_mark_read", raw)
				if !configured {
					if !errors.Is(err, errNotConfigured) {
						rt.Fatalf("unconfigured replay err=%v want errNotConfigured", err)
					}
					continue
				}
				if err != nil {
					rt.Fatalf("replay %s: %v", reqID, err)
				}
				if out["text"] != want.text {
					rt.Fatalf("replay %s text=%v want %q", reqID, out["text"], want.text)
				}
				totalReplays++

			case 2: // valid hot re-init
				initValid()
				configured = true
				totalValidInits++

			case 3: // failed re-init (must fail closed without wiping receipts)
				if _, err := a.init(context.Background(), goodlinksInit(dir, "https://remote.example.com", testToken), nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				configured = false
				totalFailInits++
				if st := a.status()["state"]; st != "not_configured" {
					rt.Fatalf("failed init state=%v want not_configured", st)
				}

			case 4: // redaction invariant with Authorization: Bearer + quoted values + multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u023a Authorization: Bearer %s Basic \"%s %s\" X-API-Key: \"%s\"", secret, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			path := "/api/v1/links/" + r.linkID
			if hits[path] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s path %s executed %d times, want 1", id, path, hits[path])
			}
		}
		mu.Unlock()
	})

	if totalWrites == 0 || totalReplays == 0 || totalValidInits == 0 || totalFailInits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: writes=%d replays=%d validInits=%d failInits=%d redactions=%d",
			totalWrites, totalReplays, totalValidInits, totalFailInits, totalRedactions)
	}
}
