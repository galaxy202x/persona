package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type countingHub struct {
	mu    sync.Mutex
	pages []string
}

func (h *countingHub) Invalidate(page string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pages = append(h.pages, page)
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pages)
}

type trackingReadCloser struct {
	closed atomic.Bool
}

func (r *trackingReadCloser) Read([]byte) (int, error) { return 0, io.EOF }
func (r *trackingReadCloser) Close() error {
	r.closed.Store(true)
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDetachedLeaderCancelStillRecordsSyncAndInvalidatesUI(t *testing.T) {
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/assets/"+assetID {
			calls.Add(1)
			entered <- struct{}{}
			<-release
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	hub := &countingHub{}
	cli := newClient(srv.URL, testToken)
	a := &app{client: cli, hub: hub, receipts: newWriteStore(""), lastErr: errUnavailable}
	raw := []byte(`{"asset_id":"` + assetID + `","favorite":true}`)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "cancel-lead-inval", "immich_set_favorite", raw)
		leaderDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("leader write never reached the server")
	}

	// Cancel leader before server responds; no waiter is attached yet.
	cancelLeader()
	select {
	case err := <-leaderDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled leader did not return")
	}

	// Allow the detached remote write to complete.
	close(release)

	// Replay with the same request_id must return the committed text without
	// repeating the remote write or losing the single UI invalidation/status update.
	out, err := a.doAction(context.Background(), "cancel-lead-inval", "immich_set_favorite", raw)
	if err != nil {
		t.Fatalf("replay after detached commit failed: %v", err)
	}
	if text, _ := out["text"].(string); !strings.Contains(text, "Updated Immich asset") {
		t.Fatalf("replay text = %q, want Updated Immich asset", text)
	}
	// Second replay must remain idempotent.
	if _, err := a.doAction(context.Background(), "cancel-lead-inval", "immich_set_favorite", raw); err != nil {
		t.Fatalf("second replay failed: %v", err)
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("remote PUT count = %d, want 1", got)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("hub.Invalidate count = %d, want 1", got)
	}
	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("status state = %v, want ok (error=%v)", st["state"], st["error"])
	}
	if _, hasSync := st["last_sync"]; !hasSync {
		t.Fatalf("status missing last_sync after detached commit: %+v", st)
	}
}

func TestDoRequestClosesResponseBodyOnDoError(t *testing.T) {
	body := &trackingReadCloser{}
	cli := newClient("https://immich.example.invalid", testToken)
	cli.http = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect refused")
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Location", "https://other.example.invalid/albums")
			return &http.Response{StatusCode: http.StatusFound, Header: hdr, Body: body}, nil
		}),
	}
	if err := cli.do(context.Background(), http.MethodGet, "/albums", nil, nil); err == nil {
		t.Fatal("expected transport error")
	}
	if !body.closed.Load() {
		t.Fatal("response body was not closed when http.Client.Do returned an error with a non-nil response")
	}
}

func TestRapidDetachedWriteInvalidationExactlyOnce(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
		waiters := rapid.IntRange(0, 3).Draw(rt, "waiters")
		replays := rapid.IntRange(1, 3).Draw(rt, "replays")
		fav := rapid.Bool().Draw(rt, "favorite")

		var puts atomic.Int64
		entered := make(chan struct{}, 1)
		release := make(chan struct{})

		cli := newClient("https://immich.example.invalid", testToken)
		cli.http = &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPut {
					puts.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					<-release
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}),
		}

		hub := &countingHub{}
		a := &app{client: cli, hub: hub, receipts: newWriteStore(""), lastErr: errUnavailable}
		raw := []byte(fmt.Sprintf(`{"asset_id":"%s","favorite":%v}`, assetID, fav))
		reqID := fmt.Sprintf("rapid-%v-%d-%d", cancelLeader, waiters, replays)

		lctx, lcancel := context.WithCancel(context.Background())
		defer lcancel()
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = a.doAction(lctx, reqID, "immich_set_favorite", raw)
		}()
		<-entered

		attached := make(chan struct{}, waiters)
		a.receipts.onWait = func() { attached <- struct{}{} }
		for range waiters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = a.doAction(context.Background(), reqID, "immich_set_favorite", raw)
			}()
		}
		for range waiters {
			<-attached
		}

		if cancelLeader {
			lcancel()
		}
		close(release)
		wg.Wait()

		for range replays {
			if _, err := a.doAction(context.Background(), reqID, "immich_set_favorite", raw); err != nil {
				rt.Fatalf("replay failed: %v", err)
			}
		}

		if got := puts.Load(); got != 1 {
			rt.Fatalf("remote PUT count = %d, want 1", got)
		}
		if got := hub.count(); got != 1 {
			rt.Fatalf("hub.Invalidate count = %d, want 1", got)
		}
		if st := a.status(); st["state"] != "ok" {
			rt.Fatalf("status = %+v, want ok", st)
		}
	})
}
