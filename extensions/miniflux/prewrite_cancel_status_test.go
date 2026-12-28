package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestUnconfiguredWriteDoesNotPoisonRequestID(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient("", ""), receipts: store}
	raw := []byte(`{"entry_id":42}`)

	// Calling while unconfigured must fail without reserving a pending receipt.
	if _, err := a.doAction(context.Background(), "unconf-req-1", "miniflux_mark_read", raw); err == nil {
		t.Fatal("expected unconfigured error")
	}

	// Once configured, retrying the same request_id must succeed cleanly.
	f := newFakeMiniflux(t)
	if _, err := a.init(context.Background(), minifluxInit(validInitConfig(t, f.srv.URL), map[string]string{"api_key": testToken}, dir), nil); err != nil {
		t.Fatal(err)
	}
	out, err := a.doAction(context.Background(), "unconf-req-1", "miniflux_mark_read", raw)
	if err != nil {
		t.Fatalf("retry after configuring was poisoned by unconfigured attempt: %v", err)
	}
	if text, _ := out["text"].(string); !strings.Contains(text, "#42") {
		t.Fatalf("unexpected result text %q", text)
	}
}

func TestCanceledReadDoesNotPoisonConnectorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := a.callTool(ctx, "miniflux_entries", json.RawMessage(`{"view":"unread"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool err = %v, want context.Canceled", err)
	}
	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("canceled request poisoned status to %+v", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("canceled request left status error: %+v", st)
	}
}

func TestStatusRedactsTokenAndProxySecrets(t *testing.T) {
	secret := "miniflux-super-secret-token-999"
	a := &app{
		client:   newClient("https://miniflux.example.invalid", secret),
		receipts: newWriteStore(""),
		lastErr:  fmt.Errorf("proxy http://alice:p@ssw0rd@proxy.example.invalid:8080 rejected %s", secret),
	}
	st := a.status()
	errText, _ := st["error"].(string)
	if strings.Contains(errText, secret) || strings.Contains(errText, "p@ssw0rd") || strings.Contains(errText, "alice:") {
		t.Fatalf("status leaked secret in error: %q", errText)
	}
}

func TestInitStoreFailureClearsStaleCredentials(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	dir := t.TempDir()
	cfg := validInitConfig(t, f.srv.URL)
	if _, err := a.init(context.Background(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil); err != nil {
		t.Fatal(err)
	}
	// Plant a corrupted receipts file so openWriteStore fails on re-init.
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(`{bad json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.init(context.Background(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil); err == nil {
		t.Fatal("expected init to fail on corrupted write store")
	}
	cli, _, _ := a.snapshot()
	if cli.token != "" {
		t.Fatalf("stale API key remained live after openWriteStore failure: %q", cli.token)
	}
}

func TestStoreOnWaitRunsWithoutHoldingMutex(t *testing.T) {
	store := newWriteStore("")
	entered := make(chan struct{})
	release := make(chan struct{})
	lockFree := make(chan bool, 1)

	store.onWait = func() {
		if store.mu.TryLock() {
			store.mu.Unlock()
			lockFree <- true
		} else {
			lockFree <- false
		}
	}

	leadDone := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(context.Background(), "wait-lock-1", "k1", func() (string, error) {
			close(entered)
			<-release
			return "ok", nil
		})
		leadDone <- err
	}()
	<-entered

	waitDone := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(context.Background(), "wait-lock-1", "k1", func() (string, error) {
			return "should not run", nil
		})
		waitDone <- err
	}()

	gotFree := <-lockFree
	close(release)
	if err := <-leadDone; err != nil {
		t.Fatalf("leader failed: %v", err)
	}
	if err := <-waitDone; err != nil {
		t.Fatalf("waiter failed: %v", err)
	}
	if !gotFree {
		t.Fatal("store.onWait was invoked while store.mu was held")
	}
}

func TestRapidUnconfiguredAttemptsNeverReserveReceipts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		action := rapid.SampledFrom([]string{"miniflux_mark_read", "miniflux_toggle_bookmark"}).Draw(rt, "action")
		entryID := rapid.Int64Range(1, 10000).Draw(rt, "entryID")
		reqID := rapid.StringMatching(`[a-z0-9_-]{1,24}`).Draw(rt, "reqID")
		mode := rapid.IntRange(0, 2).Draw(rt, "unconfiguredMode")

		store := newWriteStore("")
		var cli *client
		switch mode {
		case 0:
			cli = nil
		case 1:
			cli = newClient("", "")
		case 2:
			cli = newClient("https://miniflux.example.invalid", "")
		}
		a := &app{client: cli, receipts: store}
		raw := []byte(fmt.Sprintf(`{"entry_id":%d}`, entryID))
		if _, err := a.doAction(context.Background(), reqID, action, raw); err == nil {
			rt.Fatalf("unconfigured doAction(%s, %d) unexpectedly succeeded", action, entryID)
		}
		store.mu.Lock()
		n := len(store.entries)
		store.mu.Unlock()
		if n != 0 {
			rt.Fatalf("unconfigured attempt reserved %d receipt(s), want 0", n)
		}
	})
}
