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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type spyGitLabHub struct {
	mu    sync.Mutex
	pages []string
}

func (s *spyGitLabHub) Invalidate(page string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages = append(s.pages, page)
	return nil
}

func (s *spyGitLabHub) count() int {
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
			name:       "gitlab_approve",
			action:     "gitlab_approve",
			args:       `{"project":"17","iid":42}`,
			pathSuffix: "/api/v4/projects/17/merge_requests/42/approve",
			respCode:   http.StatusCreated,
			respBody:   `{"approved":true}`,
			wantText:   "Approved MR !42",
		},
		{
			name:       "gitlab_unapprove",
			action:     "gitlab_unapprove",
			args:       `{"project":"17","iid":42}`,
			pathSuffix: "/api/v4/projects/17/merge_requests/42/unapprove",
			respCode:   http.StatusCreated,
			respBody:   `{}`,
			wantText:   "Removed approval from MR !42",
		},
		{
			name:       "gitlab_comment",
			action:     "gitlab_comment",
			args:       `{"project":"17","iid":42,"body":"Ship it"}`,
			pathSuffix: "/api/v4/projects/17/merge_requests/42/notes",
			respCode:   http.StatusCreated,
			respBody:   `{"id":99}`,
			wantText:   "Commented on MR !42",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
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
			hub := &spyGitLabHub{}
			a := &app{
				client:   newClient(srv.URL+"/api/v4", "valid-gl-token"),
				receipts: store,
				hub:      hub,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leaderErrCh := make(chan error, 1)
			go func() {
				_, err := a.doAction(leaderCtx, "req-gl-1", tc.action, json.RawMessage(tc.args))
				leaderErrCh <- err
			}()

			<-entered

			type waiterRes struct {
				out map[string]any
				err error
			}
			waiterCh := make(chan waiterRes, 1)
			go func() {
				out, err := a.doAction(t.Context(), "req-gl-1", tc.action, json.RawMessage(tc.args))
				waiterCh <- waiterRes{out: out, err: err}
			}()

			cancelLeader()

			select {
			case err := <-leaderErrCh:
				if !errors.Is(err, context.Canceled) {
					close(release)
					t.Fatalf("leader err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				close(release)
				t.Fatal("leader blocked on in-flight write after context cancellation")
			}

			close(release)

			res := <-waiterCh
			if res.err != nil {
				t.Fatalf("live waiter failed after leader cancel: %v", res.err)
			}
			if got, _ := res.out["text"].(string); got != tc.wantText {
				t.Fatalf("waiter text = %q, want %q", got, tc.wantText)
			}
			if reqCanceled.Load() {
				t.Fatal("remote HTTP write was aborted when leader canceled")
			}
			if posts.Load() != 1 {
				t.Fatalf("remote POST count = %d, want 1", posts.Load())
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
			out, err := a.doAction(t.Context(), "req-gl-1", tc.action, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("replay after detached completion failed: %v", err)
			}
			if got, _ := out["text"].(string); got != tc.wantText {
				t.Fatalf("replay text = %q, want %q", got, tc.wantText)
			}
			if posts.Load() != 1 {
				t.Fatalf("remote POST count after replay = %d, want 1", posts.Load())
			}
			if st := a.status(); st["state"] != "ok" {
				t.Fatalf("status after detached completion = %v, want ok", st)
			}
		})
	}
}

func TestStatusFencesStaleClientResetsLastSyncAndIgnoresNotFound(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseOld := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseOld()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("PRIVATE-TOKEN") {
		case "old-token":
			if r.URL.Path == "/api/v4/merge_requests" && r.URL.Query().Get("page") == "2" {
				close(entered)
				<-release
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case "new-token":
			if strings.HasSuffix(r.URL.Path, "/merge_requests/404") {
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
	inOld := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
			Secrets: map[string]string{"access_token": "old-token"},
		},
	}
	if _, err := a.init(t.Context(), inOld, nil); err != nil {
		t.Fatal(err)
	}
	// Populate lastOK on the old client first.
	if _, err := a.callTool(t.Context(), "gitlab_merge_requests", json.RawMessage(`{"page":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("expected last_sync after successful read")
	}

	// Start a slow request on old client that will return 401 after re-init.
	oldDone := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), "gitlab_merge_requests", json.RawMessage(`{"page":2}`))
		oldDone <- err
	}()
	<-entered

	// Rotate credentials via init; last_sync must reset and stale 401 must not poison status.
	inNew := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
			Secrets: map[string]string{"access_token": "new-token"},
		},
	}
	if _, err := a.init(t.Context(), inNew, nil); err != nil {
		t.Fatal(err)
	}
	if _, hasOldSync := a.status()["last_sync"]; hasOldSync {
		t.Fatalf("init with new token retained stale last_sync: %v", a.status())
	}

	releaseOld()
	if err := <-oldDone; !errors.Is(err, errToken) {
		t.Fatalf("old request err = %v, want errToken", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale 401 poisoned active status: %v", st)
	}

	// Single-item 404 lookup on the active client must not poison connector status.
	if _, err := a.callTool(t.Context(), "gitlab_merge_requests", json.RawMessage(`{"page":1}`)); err != nil {
		t.Fatalf("healthy read failed: %v", err)
	}
	if _, err := a.callTool(t.Context(), "gitlab_merge_request", json.RawMessage(`{"project":"17","iid":404}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("missing MR err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("404 lookup poisoned connector status: %v", st)
	}
}

type trackingGLBody struct {
	closed atomic.Bool
}

func (b *trackingGLBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingGLBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestClientDoClosesBodyOnRedirectError(t *testing.T) {
	body := &trackingGLBody{}
	c := newClient("https://gitlab.example.com/api/v4", "valid-gl-token")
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
	_, err := c.do(t.Context(), http.MethodGet, "/merge_requests", nil, nil, nil)
	if err == nil {
		t.Fatal("expected error from failing CheckRedirect")
	}
	if !body.closed.Load() {
		t.Fatal("res.Body was leaked when c.http.Do returned both res and err")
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
			id := fmt.Sprintf("gl-%d", rapid.IntRange(0, 3).Draw(rt, "id"))
			key := hashReceiptKey("key-" + id)
			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			attachWaiter := rapid.Bool().Draw(rt, "attachWaiter")
			succeed := rapid.Bool().Draw(rt, "succeed")

			counterVal, _ := execCounts.LoadOrStore(id, &atomic.Int32{})
			counter := counterVal.(*atomic.Int32)

			if want, ok := doneText[id]; ok {
				got, replayed, err := store.commitWithKeys(context.Background(), id, key, "", nil, func() (string, error) {
					counter.Add(1)
					return "dup", nil
				})
				if err != nil || !replayed || got != want {
					rt.Fatalf("replay for %s got (%q, %v, %v), want (%q, true, nil)", id, got, replayed, err, want)
				}
				continue
			}

			store.mu.Lock()
			prev, exists := store.entries[id]
			store.mu.Unlock()
			if exists && prev.Status == "pending" {
				_, _, err := store.commitWithKeys(context.Background(), id, key, "", nil, func() (string, error) {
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
			wantText := fmt.Sprintf("Approved MR !%d", i+1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				text, replayed, err := store.commitWithKeys(leaderCtx, id, key, "", nil, func() (string, error) {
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
					text, replayed, err := store.commitWithKeys(context.Background(), id, key, "", nil, func() (string, error) {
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
					rt.Fatalf("failed write returned nil error to leader")
				}
			}

			if waiterCh != nil {
				wres := <-waiterCh
				if succeed {
					if wres.err != nil || !wres.replayed || wres.text != wantText {
						rt.Fatalf("live waiter got (%q, %v, %v), want (%q, true, nil)", wres.text, wres.replayed, wres.err, wantText)
					}
				} else if wres.err == nil {
					rt.Fatalf("failed write returned nil error to waiter")
				}
			}

			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				_, active := store.inflight[id]
				store.mu.Unlock()
				if !active {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("inflight entry %s never settled", id)
				}
				time.Sleep(time.Millisecond)
			}

			if n := counter.Load(); n != 1 {
				rt.Fatalf("id %s executed %d times, want 1", id, n)
			}
			if succeed {
				doneText[id] = wantText
			}
		}
		wg.Wait()

		// Property-check status fencing across client rotations and error classes via real callTool calls.
		var activeStatus atomic.Int32
		activeStatus.Store(http.StatusOK)
		makeSwitchable := func(tok string) *client {
			c := newClient("https://gitlab.example.com/api/v4", tok)
			c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Context().Err() != nil {
					return nil, r.Context().Err()
				}
				code := int(activeStatus.Load())
				body := `[]`
				if strings.Contains(r.URL.Path, "/merge_requests/") {
					body = `{"id":1,"iid":1,"project_id":17,"title":"t"}`
				}
				return &http.Response{
					StatusCode: code,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			})}
			return c
		}

		a := newApp()
		a.mu.Lock()
		a.client = makeSwitchable("tok-0")
		a.mu.Unlock()
		wantState := "ok"
		statusSteps := rapid.IntRange(5, 14).Draw(rt, "statusSteps")
		for j := range statusSteps {
			op := rapid.IntRange(0, 5).Draw(rt, "statusOp")
			switch op {
			case 0:
				oldBlock := make(chan struct{})
				oldRelease := make(chan struct{})
				oldCli := newClient("https://gitlab.example.com/api/v4", fmt.Sprintf("old-%d", j))
				oldCli.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					close(oldBlock)
					<-oldRelease
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Body:       io.NopCloser(strings.NewReader("unauthorized")),
					}, nil
				})}
				a.mu.Lock()
				a.client = oldCli
				a.lastOK = time.Time{}
				a.lastErr = nil
				a.mu.Unlock()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = a.callTool(context.Background(), "gitlab_merge_requests", json.RawMessage(`{}`))
				}()
				<-oldBlock
				a.mu.Lock()
				a.client = makeSwitchable(fmt.Sprintf("tok-%d", j+1))
				a.lastOK = time.Time{}
				a.lastErr = nil
				a.mu.Unlock()
				close(oldRelease)
				<-done
				wantState = "ok"
			case 1:
				activeStatus.Store(http.StatusNotFound)
				_, _ = a.callTool(context.Background(), "gitlab_merge_request", json.RawMessage(`{"project":"17","iid":404}`))
			case 2:
				cctx, ccancel := context.WithCancel(context.Background())
				ccancel()
				_, _ = a.callTool(cctx, "gitlab_merge_requests", json.RawMessage(`{}`))
			case 3:
				activeStatus.Store(http.StatusUnauthorized)
				_, _ = a.callTool(context.Background(), "gitlab_merge_requests", json.RawMessage(`{}`))
				wantState = "not_signed_in"
			case 4:
				activeStatus.Store(http.StatusTooManyRequests)
				_, _ = a.callTool(context.Background(), "gitlab_merge_requests", json.RawMessage(`{}`))
				wantState = "rate_limited"
			case 5:
				activeStatus.Store(http.StatusOK)
				_, _ = a.callTool(context.Background(), "gitlab_merge_requests", json.RawMessage(`{}`))
				wantState = "ok"
			}
			if gotState, _ := a.status()["state"].(string); gotState != wantState {
				rt.Fatalf("step %d op %d: status state = %q, want %q (status=%v)", j, op, gotState, wantState, a.status())
			}
		}
	})
}
