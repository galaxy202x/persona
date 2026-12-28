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

type spyHubNotifier struct {
	calls atomic.Int32
}

func (s *spyHubNotifier) Invalidate(string) error {
	s.calls.Add(1)
	return nil
}

func TestDoActionLeaderCancelPreservesCoalescedWaiterAndInvalidatesUI(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	var creates atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/projects/7.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"project": namedResource{ID: 7, Name: "Reading"}})
		case r.Method == http.MethodPost && r.URL.Path == "/issues.json":
			creates.Add(1)
			close(entered)
			select {
			case <-release:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"issue": issue{ID: 88, Subject: "Keep writing"},
				})
			case <-r.Context().Done():
				w.WriteHeader(http.StatusRequestTimeout)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	defer closeRelease()

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{}, 1)
	store.onWait = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}
	hub := &spyHubNotifier{}
	a := &app{client: newClient(srv.URL, testToken), hub: hub, receipts: store}
	raw, _ := json.Marshal(createArgs{ProjectID: 7, Subject: "Keep writing"})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "redmine-detach-1", "redmine_create_issue", raw)
		leaderErr <- err
	}()
	<-entered

	waiterRes := make(chan struct {
		text string
		err  error
	}, 1)
	go func() {
		out, err := a.doAction(context.Background(), "redmine-detach-1", "redmine_create_issue", raw)
		waiterRes <- struct {
			text string
			err  error
		}{out.Text, err}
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
	if creates.Load() != 1 {
		t.Fatalf("remote create executed %d times, want 1", creates.Load())
	}
	if hub.calls.Load() != 1 {
		t.Fatalf("hub.Invalidate calls = %d, want 1", hub.calls.Load())
	}
	if st := a.status(); st["last_sync"] == nil {
		t.Fatalf("expected last_sync to be recorded after detached write success: %+v", st)
	}
}
