package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingHub struct {
	mu     sync.Mutex
	calls  int
	pages  []string
	signal chan struct{}
	once   sync.Once
}

func newCountingHub() *countingHub {
	return &countingHub{signal: make(chan struct{})}
}

func (h *countingHub) Invalidate(page string) error {
	h.mu.Lock()
	h.calls++
	h.pages = append(h.pages, page)
	h.mu.Unlock()
	h.once.Do(func() { close(h.signal) })
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

// TestCanceledLeaderStillSyncsAndInvalidatesOnce proves the detached leader
// records success and invalidates the UI even when the waiting caller cancelled,
// and that a later done replay does not repeat the side effects.
func TestCanceledLeaderStillSyncsAndInvalidatesOnce(t *testing.T) {
	var posts atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/links" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		posts.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"response":{"id":102,"name":"New article","url":"https://example.com/new"}}`)
	}))
	t.Cleanup(srv.Close)

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := newCountingHub()
	a := &app{client: newClient(srv.URL, testKey), receipts: store, hub: hub}
	args := json.RawMessage(`{"url":"https://example.com/new"}`)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, derr := a.doAction(ctx, "cancel-leader-1", "linkwarden_save", args)
		errCh <- derr
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("write never reached the server")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled leader returned %v want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled doAction did not return")
	}

	close(release)
	select {
	case <-hub.signal:
	case <-time.After(5 * time.Second):
		t.Fatal("background write success did not invalidate the UI")
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("Invalidate calls=%d want exactly 1", got)
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("last_sync was not updated after the background write")
	}

	// Replay the same request_id: the done receipt returns without another
	// remote write or another UI invalidation.
	text, err := a.doAction(context.Background(), "cancel-leader-1", "linkwarden_save", args)
	if err != nil {
		t.Fatalf("done replay failed: %v", err)
	}
	if text["text"] != "Saved to Linkwarden: 102" {
		t.Fatalf("replay text=%v", text)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("replay called Invalidate %d times total, want 1", got)
	}
	if posts.Load() != 1 {
		t.Fatalf("replay performed %d POSTs, want 1", posts.Load())
	}
}

func TestSuccessfulActionSyncsAndInvalidatesOnce(t *testing.T) {
	f := newFakeLinkwarden(t)
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := newCountingHub()
	a := f.app()
	a.receipts = store
	a.hub = hub

	args := json.RawMessage(`{"url":"https://example.com/new"}`)
	text, err := a.doAction(context.Background(), "ok-1", "linkwarden_save", args)
	if err != nil {
		t.Fatal(err)
	}
	if text["text"] != "Saved to Linkwarden: 102" {
		t.Fatalf("text=%v", text)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("Invalidate calls=%d want 1", got)
	}
	if len(hub.pages) == 0 || hub.pages[0] != pageUI {
		t.Fatalf("invalidated pages=%v want %q", hub.pages, pageUI)
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("last_sync missing after success")
	}

	_, err = a.doAction(context.Background(), "ok-1", "linkwarden_save", args)
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("replay invalidated %d times total, want 1", got)
	}
}

func TestUnconfiguredDoActionDoesNotPoisonReceiptStore(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"url":"https://example.com/new"}`)

	for name, cl := range map[string]*client{
		"empty_client":  newClient("", ""),
		"missing_token": newClient("https://linkwarden.example.com", ""),
		"missing_base":  newClient("", testKey),
	} {
		t.Run(name, func(t *testing.T) {
			a := &app{client: cl, receipts: store}
			reqID := "unconfigured-" + name
			if _, err := a.doAction(t.Context(), reqID, "linkwarden_save", args); err == nil {
				t.Fatalf("doAction(%s) unexpectedly succeeded", name)
			}
			store.mu.Lock()
			_, persisted := store.entries[reqID]
			store.mu.Unlock()
			if persisted {
				t.Fatalf("unconfigured doAction(%s) left a pending receipt for %q even though no HTTP request was sent", name, reqID)
			}

			// After configuring credentials, retrying with the same request_id must succeed.
			f := newFakeLinkwarden(t)
			configured := f.app()
			configured.receipts = store
			res, err := configured.doAction(t.Context(), reqID, "linkwarden_save", args)
			if err != nil {
				t.Fatalf("retry after configuring credentials failed: %v", err)
			}
			if res["text"] != "Saved to Linkwarden: 102" {
				t.Fatalf("unexpected retry result: %+v", res)
			}
		})
	}
}
