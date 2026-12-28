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
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestUnconfiguredWriteDoesNotPoisonRequestID(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(apiBase, ""), receipts: store}
	rawSave := []byte(`{"url":"https://example.com/article"}`)
	rawUpdate := []byte(`{"id":"doc-1","location":"archive"}`)

	if _, err := a.doAction(context.Background(), "unconf-save", "readwise_save", rawSave); err == nil {
		t.Fatal("expected unconfigured error on save")
	}
	if _, err := a.doAction(context.Background(), "unconf-update", "readwise_update", rawUpdate); err == nil {
		t.Fatal("expected unconfigured error on update")
	}

	// Once configured, retrying the same request_ids must succeed without
	// hitting a stale pending receipt.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/save/":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "saved-99"})
		case r.Method == http.MethodPatch && r.URL.Path == "/update/doc-1/":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a.mu.Lock()
	a.client = newClient(srv.URL, "rw-valid-token")
	a.mu.Unlock()

	out, err := a.doAction(context.Background(), "unconf-save", "readwise_save", rawSave)
	if err != nil {
		t.Fatalf("save retry after configure failed: %v", err)
	}
	if text, _ := out["text"].(string); !strings.Contains(text, "saved-99") {
		t.Fatalf("unexpected save text %q", text)
	}
	if _, err := a.doAction(context.Background(), "unconf-update", "readwise_update", rawUpdate); err != nil {
		t.Fatalf("update retry after configure failed: %v", err)
	}
}

func TestRedactSecretsCoversProxyEnvAndProxyAuthorization(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://alice:p%40ss-secret-42@proxy.example.invalid:8080")
	t.Setenv("HTTP_PROXY", "http://proxy-only-token-888@proxy2.example.invalid:3128")

	raw := "dial failed: Proxy-Authorization: Digest-Cred-XYZ; pass p@ss-secret-42 escaped p%40ss-secret-42 tok proxy-only-token-888"
	got := redactSecrets(raw, "rw-api-tok-1")
	for _, leak := range []string{"Digest-Cred-XYZ", "p@ss-secret-42", "p%40ss-secret-42", "proxy-only-token-888"} {
		if strings.Contains(got, leak) {
			t.Fatalf("redactSecrets leaked %q in %q", leak, got)
		}
	}
}

func TestClientDoPreservesDeadlineExceeded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	c := newClient(srv.URL, "rw-valid-token")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	err := c.do(ctx, http.MethodGet, "/list/", nil, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error = %v, want errors.Is(_, context.DeadlineExceeded)", err)
	}
}

func TestRapidUnconfiguredWritesNeverReserveReceiptsAndProxySecretsRedacted(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		action := rapid.SampledFrom([]string{"readwise_save", "readwise_update"}).Draw(rt, "action")
		reqID := rapid.StringMatching(`[a-z0-9_-]{1,24}`).Draw(rt, "reqID")
		store := newWriteStore("")
		a := &app{client: newClient(apiBase, ""), receipts: store}

		raw := []byte(`{"url":"https://example.com/p"}`)
		if action == "readwise_update" {
			raw = []byte(`{"id":"doc-1","location":"later"}`)
		}
		if _, err := a.doAction(context.Background(), reqID, action, raw); err == nil {
			rt.Fatalf("unconfigured %s unexpectedly succeeded", action)
		}
		store.mu.Lock()
		n := len(store.entries)
		store.mu.Unlock()
		if n != 0 {
			rt.Fatalf("unconfigured %s reserved %d pending receipt(s), want 0", action, n)
		}

		// Verify Proxy-Authorization and URL userinfo containing '@' are never leaked.
		secret := rapid.StringMatching(`[A-Za-z0-9_.-]{6,20}`).Draw(rt, "secret")
		msg := fmt.Sprintf("Proxy-Authorization: %s via http://u:%s@extra@proxy.invalid:8080/x", secret, secret)
		redacted := redactSecrets(msg, "")
		if strings.Contains(redacted, secret) || strings.Contains(redacted, url.QueryEscape(secret)) {
			rt.Fatalf("redactSecrets leaked %q in %q", secret, redacted)
		}
	})
}
