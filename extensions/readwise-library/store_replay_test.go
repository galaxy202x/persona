package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWriteStorePreCanceledContextDoesNotTrapPending(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls atomic.Int32
	_, _, err = store.commitContext(ctx, "req-precancel", "k1", func() (string, error) {
		calls.Add(1)
		return "ok", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("fn ran %d times on pre-canceled context, want 0", calls.Load())
	}
	text, executed, err := store.commitContext(context.Background(), "req-precancel", "k1", func() (string, error) {
		calls.Add(1)
		return "done", nil
	})
	if err != nil || !executed || text != "done" {
		t.Fatalf("retry after pre-cancel: text=%q exec=%v err=%v", text, executed, err)
	}
}

func TestAddBookTagReplaysOfflineAndRejectsMismatchWithoutAPICall(t *testing.T) {
	var bookHits atomic.Int32
	var tagHits atomic.Int32
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/books/7/":
			bookHits.Add(1)
			_ = json.NewEncoder(w).Encode(sampleBook())
		case "/api/v2/books/7/tags/":
			tagHits.Add(1)
			_ = json.NewEncoder(w).Encode(tag{ID: 2, Name: "reading"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(srv.URL, testToken), receipts: store}

	raw, _ := json.Marshal(tagArgs{BookID: 7, Name: "reading"})
	out, err := a.doAction(t.Context(), "tag-replay-1", "readwise_library_add_book_tag", raw)
	if err != nil {
		t.Fatalf("initial add_book_tag: %v", err)
	}

	// Server goes down: replaying the same request_id must return the stored receipt without hitting GET /books/7/.
	down.Store(true)
	replay, err := a.doAction(t.Context(), "tag-replay-1", "readwise_library_add_book_tag", raw)
	if err != nil {
		t.Fatalf("offline replay failed: %v", err)
	}
	if replay["text"] != out["text"] {
		t.Fatalf("replay text = %v, want %v", replay["text"], out["text"])
	}

	// Mismatched arguments for the same request_id must fail immediately without calling the API.
	down.Store(false)
	otherRaw, _ := json.Marshal(tagArgs{BookID: 7, Name: "other"})
	if _, err := a.doAction(t.Context(), "tag-replay-1", "readwise_library_add_book_tag", otherRaw); err == nil {
		t.Fatal("mismatched request_id succeeded")
	}
	if bookHits.Load() != 1 || tagHits.Load() != 1 {
		t.Fatalf("unexpected extra API hits: book=%d tag=%d, want 1 and 1", bookHits.Load(), tagHits.Load())
	}
}

func TestDoActionLeaderCancelPreservesCoalescedWaiter(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v2/highlights/" {
			writes.Add(1)
			close(entered)
			select {
			case <-release:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sampleHighlight())
			case <-r.Context().Done():
				w.WriteHeader(http.StatusRequestTimeout)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	defer closeRelease()

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{}, 1)
	store.onInflightWait = func(id string) {
		if id == "hl-coalesce-1" {
			joined <- struct{}{}
		}
	}
	a := &app{client: newClient(srv.URL, testToken), receipts: store}
	raw, _ := json.Marshal(createArgs{Text: "Important passage", Title: "Book Title"})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "hl-coalesce-1", "readwise_library_create_highlight", raw)
		leaderErr <- err
	}()
	<-entered

	waiterRes := make(chan struct {
		text string
		err  error
	}, 1)
	go func() {
		out, err := a.doAction(context.Background(), "hl-coalesce-1", "readwise_library_create_highlight", raw)
		txt, _ := out["text"].(string)
		waiterRes <- struct {
			text string
			err  error
		}{txt, err}
	}()
	<-joined

	cancelLeader()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		closeRelease()
		t.Fatal("leader did not unblock on context cancellation")
	}

	closeRelease()
	res := <-waiterRes
	if res.err != nil || res.text == "" {
		t.Fatalf("coalesced waiter failed after leader cancel: text=%q err=%v", res.text, res.err)
	}
	if writes.Load() != 1 {
		t.Fatalf("remote write executed %d times, want 1", writes.Load())
	}
}
