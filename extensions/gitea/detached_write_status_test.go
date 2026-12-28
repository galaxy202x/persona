package main

import (
	"context"
	"encoding/json"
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

type spyGiteaHub struct {
	mu    sync.Mutex
	pages []string
}

func (s *spyGiteaHub) Invalidate(page string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages = append(s.pages, page)
	return nil
}

func (s *spyGiteaHub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func TestDetachedWriteLeaderCancelCompletesForWaiterAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     string
		args       string
		pathSuffix string
		respCode   int
		respBody   string
		wantText   string
	}{
		{
			name:       "gitea_approve",
			action:     "gitea_approve",
			args:       `{"owner":"org","repo":"app","number":7}`,
			pathSuffix: "/api/v1/repos/org/app/pulls/7/reviews",
			respCode:   http.StatusOK,
			respBody:   `{"id":1}`,
			wantText:   "Approved PR #7",
		},
		{
			name:       "gitea_comment",
			action:     "gitea_comment",
			args:       `{"owner":"org","repo":"app","number":7,"body":"Looks great"}`,
			pathSuffix: "/api/v1/repos/org/app/issues/7/comments",
			respCode:   http.StatusCreated,
			respBody:   `{"id":2,"body":"Looks great"}`,
			wantText:   "Commented on PR #7",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(release) }) }
			defer doRelease()

			var posts atomic.Int32
			var reqCanceled atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == tc.pathSuffix {
					if posts.Add(1) == 1 {
						close(entered)
					}
					select {
					case <-release:
					case <-r.Context().Done():
						reqCanceled.Store(true)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.respCode)
					_, _ = io.WriteString(w, tc.respBody)
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()

			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			hub := &spyGiteaHub{}
			a := &app{
				client:   newClient(srv.URL, "valid-gitea-token"),
				receipts: store,
				hub:      hub,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leaderErr := make(chan error, 1)
			go func() {
				_, err := a.doAction(leaderCtx, "req-gt-1", tc.action, json.RawMessage(tc.args))
				leaderErr <- err
			}()
			<-entered

			type waiterRes struct {
				out actionResult
				err error
			}
			waiterCh := make(chan waiterRes, 1)
			go func() {
				out, err := a.doAction(t.Context(), "req-gt-1", tc.action, json.RawMessage(tc.args))
				waiterCh <- waiterRes{out, err}
			}()

			cancelLeader()

			select {
			case err := <-leaderErr:
				if !errors.Is(err, context.Canceled) {
					doRelease()
					t.Fatalf("leader err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				doRelease()
				t.Fatal("leader blocked on in-flight write after context cancellation")
			}

			doRelease()

			res := <-waiterCh
			if res.err != nil || res.out.Text != tc.wantText {
				t.Fatalf("live waiter got (%+v, %v), want (%q, nil)", res.out, res.err, tc.wantText)
			}
			if reqCanceled.Load() {
				t.Fatal("remote HTTP write was aborted when leader canceled")
			}
			if posts.Load() != 1 {
				t.Fatalf("POST count = %d, want 1", posts.Load())
			}
			if hub.count() != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", hub.count())
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			a.receipts = reloaded
			a.mu.Unlock()
			out, err := a.doAction(t.Context(), "req-gt-1", tc.action, json.RawMessage(tc.args))
			if err != nil || out.Text != tc.wantText {
				t.Fatalf("replay got (%+v, %v), want (%q, nil)", out, err, tc.wantText)
			}
			if posts.Load() != 1 {
				t.Fatalf("POST count after replay = %d, want 1", posts.Load())
			}
			if st := a.status(); st["state"] != "ok" {
				t.Fatalf("status = %v, want ok", st)
			}
		})
	}
}

func TestStatusFencesStaleClientAndIgnoresNotFound(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer doRelease()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "token old-tok":
			close(entered)
			<-release
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "token new-tok":
			if strings.HasSuffix(r.URL.Path, "/pulls/404") {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	a := newApp()
	a.mu.Lock()
	a.client = newClient(srv.URL, "old-tok")
	a.mu.Unlock()

	oldDone := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), "gitea_prs", json.RawMessage(`{"owner":"org","repo":"app"}`))
		oldDone <- err
	}()
	<-entered

	a.mu.Lock()
	a.client = newClient(srv.URL, "new-tok")
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()

	doRelease()
	if err := <-oldDone; !errors.Is(err, errToken) {
		t.Fatalf("old request err = %v, want errToken", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale 401 poisoned active status: %v", st)
	}

	if _, err := a.callTool(t.Context(), "gitea_prs", json.RawMessage(`{"owner":"org","repo":"app"}`)); err != nil {
		t.Fatalf("healthy read failed: %v", err)
	}
	if _, err := a.callTool(t.Context(), "gitea_pr", json.RawMessage(`{"owner":"org","repo":"app","number":404}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("missing PR err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("404 lookup poisoned connector status: %v", st)
	}
}

type trackingGiteaBody struct {
	closed atomic.Bool
}

func (b *trackingGiteaBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingGiteaBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestClientDoClosesBodyOnRedirectError(t *testing.T) {
	body := &trackingGiteaBody{}
	c := newClient("https://gitea.example.com", "valid-gitea-token")
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://other.example.com/"}},
				Body:       body,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect refused")
		},
	}
	if err := c.do(t.Context(), http.MethodGet, "/api/v1/repos/o/r/pulls", nil, nil, nil); err == nil {
		t.Fatal("expected error from failing CheckRedirect")
	}
	if !body.closed.Load() {
		t.Fatal("res.Body was leaked when httpClient.Do returned both res and err")
	}
}

func TestDetachedWriteAndStatusFencing_RapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			rt.Fatal(err)
		}

		steps := rapid.IntRange(4, 14).Draw(rt, "steps")
		var wg sync.WaitGroup
		var execCounts sync.Map
		doneText := map[string]string{}

		for i := range steps {
			id := fmt.Sprintf("gt-%d", rapid.IntRange(0, 3).Draw(rt, "id"))
			key := "gitea_approve:" + id
			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			attachWaiter := rapid.Bool().Draw(rt, "attachWaiter")
			succeed := rapid.Bool().Draw(rt, "succeed")

			cv, _ := execCounts.LoadOrStore(id, &atomic.Int32{})
			counter := cv.(*atomic.Int32)

			if want, ok := doneText[id]; ok {
				got, replayed, err := store.commitWithPreflight(context.Background(), id, key, nil, func() (string, error) {
					counter.Add(1)
					return "dup", nil
				})
				if err != nil || !replayed || got != want {
					rt.Fatalf("replay %s got (%q, %v, %v), want (%q, true, nil)", id, got, replayed, err, want)
				}
				continue
			}

			store.mu.Lock()
			prev, exists := store.entries[id]
			store.mu.Unlock()
			if exists && prev.Status == "pending" {
				_, _, err := store.commitWithPreflight(context.Background(), id, key, nil, func() (string, error) {
					counter.Add(1)
					return "dup", nil
				})
				if err == nil {
					rt.Fatalf("pending id %s unexpectedly succeeded", id)
				}
				continue
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			leaderCtx, cancel := context.WithCancel(context.Background())
			defer cancel()

			type res struct {
				text     string
				replayed bool
				err      error
			}
			leaderCh := make(chan res, 1)
			wantText := fmt.Sprintf("Approved PR #%d", i+1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				text, replayed, err := store.commitWithPreflight(leaderCtx, id, key, nil, func() (string, error) {
					counter.Add(1)
					close(entered)
					<-release
					if !succeed {
						return "", errUnavailable
					}
					return wantText, nil
				})
				leaderCh <- res{text, replayed, err}
			}()
			<-entered

			var waiterCh chan res
			if attachWaiter {
				waiterCh = make(chan res, 1)
				wg.Add(1)
				go func() {
					defer wg.Done()
					text, replayed, err := store.commitWithPreflight(context.Background(), id, key, nil, func() (string, error) {
						counter.Add(1)
						return "dup", nil
					})
					waiterCh <- res{text, replayed, err}
				}()
			}

			if cancelLeader {
				cancel()
				select {
				case lres := <-leaderCh:
					if !errors.Is(lres.err, context.Canceled) {
						close(release)
						rt.Fatalf("canceled leader got err=%v, want context.Canceled", lres.err)
					}
				case <-time.After(2 * time.Second):
					close(release)
					rt.Fatal("canceled leader blocked on in-flight write")
				}
			}

			close(release)

			if !cancelLeader {
				lres := <-leaderCh
				cancel()
				if succeed {
					if lres.err != nil || lres.replayed || lres.text != wantText {
						rt.Fatalf("live leader got (%q, %v, %v), want (%q, false, nil)", lres.text, lres.replayed, lres.err, wantText)
					}
				} else if lres.err == nil {
					rt.Fatal("failed write returned nil error to leader")
				}
			}

			if waiterCh != nil {
				wres := <-waiterCh
				if succeed {
					if wres.err != nil || !wres.replayed || wres.text != wantText {
						rt.Fatalf("live waiter got (%q, %v, %v), want (%q, true, nil)", wres.text, wres.replayed, wres.err, wantText)
					}
				} else if wres.err == nil {
					rt.Fatal("failed write returned nil error to waiter")
				}
			}

			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				_, active := store.inFlight[id]
				store.mu.Unlock()
				if !active {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("inFlight entry %s never settled", id)
				}
				time.Sleep(time.Millisecond)
			}

			if counter.Load() != 1 {
				rt.Fatalf("id %s executed %d times, want 1", id, counter.Load())
			}
			if succeed {
				doneText[id] = wantText
			}
		}
		wg.Wait()
	})
}
