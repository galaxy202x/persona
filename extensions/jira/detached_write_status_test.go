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

type spyHub struct {
	mu    sync.Mutex
	pages []string
}

func (s *spyHub) Invalidate(page string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages = append(s.pages, page)
	return nil
}

func (s *spyHub) count() int {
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
			name:       "jira_create",
			action:     "jira_create",
			args:       `{"project_id":"10000","issuetype_id":"10001","summary":"Deploy fix"}`,
			pathSuffix: "/rest/api/3/issue",
			respCode:   http.StatusCreated,
			respBody:   `{"id":"20001","key":"ENG-501"}`,
			wantText:   "Created Jira issue ENG-501",
		},
		{
			name:       "jira_comment",
			action:     "jira_comment",
			args:       `{"key":"ENG-501","body":"Looks good"}`,
			pathSuffix: "/rest/api/3/issue/ENG-501/comment",
			respCode:   http.StatusCreated,
			respBody:   `{"id":"30001"}`,
			wantText:   "Commented on Jira issue ENG-501",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var writePosts atomic.Int32
			var reqCanceled atomic.Bool

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/rest/api/3/issuetype" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `[{"id":"10001","name":"Task","subtask":false}]`)
					return
				}
				if r.Method == http.MethodPost && r.URL.Path == tc.pathSuffix {
					if writePosts.Add(1) == 1 {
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
			hub := &spyHub{}
			a := &app{
				client:   newClient(srv.URL+"/rest/api/3", "valid-token"),
				receipts: store,
				hub:      hub,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			leaderErrCh := make(chan error, 1)
			go func() {
				_, err := a.doAction(leaderCtx, "req-detach-1", tc.action, json.RawMessage(tc.args))
				leaderErrCh <- err
			}()

			<-entered

			type waiterRes struct {
				out map[string]any
				err error
			}
			waiterCh := make(chan waiterRes, 1)
			go func() {
				out, err := a.doAction(t.Context(), "req-detach-1", tc.action, json.RawMessage(tc.args))
				waiterCh <- waiterRes{out: out, err: err}
			}()

			// Wait until the waiter has joined the inflight entry before canceling leader.
			// Cancel leader while remote HTTP POST is still blocked on release.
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
			if writePosts.Load() != 1 {
				t.Fatalf("remote POST count = %d, want 1", writePosts.Load())
			}
			if hub.count() != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", hub.count())
			}

			// Replay from persisted receipt must succeed offline with zero additional HTTP calls.
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			a.receipts = reloaded
			a.mu.Unlock()
			out, err := a.doAction(t.Context(), "req-detach-1", tc.action, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("replay after detached completion failed: %v", err)
			}
			if got, _ := out["text"].(string); got != tc.wantText {
				t.Fatalf("replay text = %q, want %q", got, tc.wantText)
			}
			if writePosts.Load() != 1 {
				t.Fatalf("remote POST count after replay = %d, want 1", writePosts.Load())
			}
			if st := a.status(); st["state"] != "ok" {
				t.Fatalf("status after detached write completion = %v, want ok", st)
			}
		})
	}
}

func TestStatusFencesStaleClientAndIgnoresNotFound(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer old-token":
			close(entered)
			<-release
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "Bearer new-token":
			if r.URL.Path == "/rest/api/3/issue/ENG-404" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"issues":[],"isLast":true}`)
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	a := newApp()
	a.mu.Lock()
	a.client = newClient(srv.URL+"/rest/api/3", "old-token")
	a.mu.Unlock()

	oldDone := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), "jira_assigned", json.RawMessage(`{}`))
		oldDone <- err
	}()
	<-entered

	// Rotate credentials while the old request is in flight.
	a.mu.Lock()
	a.client = newClient(srv.URL+"/rest/api/3", "new-token")
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()

	close(release)
	if err := <-oldDone; !errors.Is(err, errToken) {
		t.Fatalf("old request err = %v, want errToken", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale 401 poisoned active status: %v", st)
	}

	// Single-item 404 lookup on the active client must not poison connector status.
	if _, err := a.callTool(t.Context(), "jira_assigned", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("healthy read failed: %v", err)
	}
	if _, err := a.callTool(t.Context(), "jira_issue", json.RawMessage(`{"key":"ENG-404"}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("missing issue err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("404 issue lookup poisoned connector status: %v", st)
	}
}

type trackingBody struct {
	closed atomic.Bool
}

func (b *trackingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestClientDoClosesBodyOnTransportError(t *testing.T) {
	body := &trackingBody{}
	c := newClient("https://jira.example.com/rest/api/3", "valid-token")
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

	err := c.do(t.Context(), http.MethodGet, "/project", nil, nil, nil)
	if err == nil {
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

		steps := rapid.IntRange(4, 16).Draw(rt, "steps")
		var wg sync.WaitGroup
		var execCounts sync.Map // id -> *atomic.Int32
		doneText := map[string]string{}

		for i := range steps {
			id := fmt.Sprintf("r-%d", rapid.IntRange(0, 3).Draw(rt, "id"))
			key := "key-" + id
			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			attachWaiter := rapid.Bool().Draw(rt, "attachWaiter")
			succeed := rapid.Bool().Draw(rt, "succeed")

			counterVal, _ := execCounts.LoadOrStore(id, &atomic.Int32{})
			counter := counterVal.(*atomic.Int32)

			if want, ok := doneText[id]; ok {
				got, replayed, err := store.commitWithKeys(context.Background(), id, key, "", nil, func() (string, error) {
					counter.Add(1)
					return "should-not-run", nil
				})
				if err != nil || !replayed || got != want {
					rt.Fatalf("replay for %s got (%q, %v, %v), want (%q, true, nil)", id, got, replayed, err, want)
				}
				continue
			}

			// If previously failed (pending), verify it stays blocked.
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
			wantText := fmt.Sprintf("ok-%s-%d", id, i)
			wg.Add(1)
			go func() {
				defer wg.Done()
				text, replayed, err := store.commitWithKeys(leaderCtx, id, key, "", nil, func() (string, error) {
					counter.Add(1)
					close(entered)
					<-release
					if !succeed {
						return "", errors.New("upstream error")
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
				// Wait for waiter goroutine to observe inflight or complete after release.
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

			// Wait until background goroutine has settled inflight entry before inspecting state.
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

		// Also property-check status fencing across client rotations and error classes via real callTool calls.
		a := newApp()
		var activeStatus atomic.Int32
		activeStatus.Store(http.StatusOK)
		makeSwitchableClient := func(tok string) *client {
			c := newClient("https://jira.example.com/rest/api/3", tok)
			c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Context().Err() != nil {
					return nil, r.Context().Err()
				}
				code := int(activeStatus.Load())
				body := `{"issues":[],"isLast":true}`
				if strings.HasPrefix(r.URL.Path, "/rest/api/3/issue/") {
					body = `{"id":"1","key":"ENG-1","fields":{"summary":"s"}}`
				}
				return &http.Response{
					StatusCode: code,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			})}
			return c
		}

		activeCli := makeSwitchableClient("tok-0")
		a.mu.Lock()
		a.client = activeCli
		a.mu.Unlock()
		wantState := "ok"
		statusSteps := rapid.IntRange(5, 16).Draw(rt, "statusSteps")
		for j := range statusSteps {
			op := rapid.IntRange(0, 5).Draw(rt, "statusOp")
			switch op {
			case 0: // rotate client while an older client's 401 finishes concurrently
				oldBlock := make(chan struct{})
				oldRelease := make(chan struct{})
				oldCli := newClient("https://jira.example.com/rest/api/3", fmt.Sprintf("old-%d", j))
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
					_, _ = a.callTool(context.Background(), "jira_assigned", json.RawMessage(`{}`))
				}()
				<-oldBlock
				activeCli = makeSwitchableClient(fmt.Sprintf("tok-%d", j+1))
				a.mu.Lock()
				a.client = activeCli
				a.lastOK = time.Time{}
				a.lastErr = nil
				a.mu.Unlock()
				close(oldRelease)
				<-done
				wantState = "ok"
			case 1: // 404 on single issue must not poison status
				activeStatus.Store(http.StatusNotFound)
				_, _ = a.callTool(context.Background(), "jira_issue", json.RawMessage(`{"key":"ENG-404"}`))
			case 2: // caller cancel must not poison status
				cctx, ccancel := context.WithCancel(context.Background())
				ccancel()
				_, _ = a.callTool(cctx, "jira_assigned", json.RawMessage(`{}`))
			case 3: // 401 on active client sets not_signed_in
				activeStatus.Store(http.StatusUnauthorized)
				_, _ = a.callTool(context.Background(), "jira_assigned", json.RawMessage(`{}`))
				wantState = "not_signed_in"
			case 4: // 429 on active client sets rate_limited
				activeStatus.Store(http.StatusTooManyRequests)
				_, _ = a.callTool(context.Background(), "jira_assigned", json.RawMessage(`{}`))
				wantState = "rate_limited"
			case 5: // 200 on active client recovers to ok
				activeStatus.Store(http.StatusOK)
				_, _ = a.callTool(context.Background(), "jira_assigned", json.RawMessage(`{}`))
				wantState = "ok"
			}
			if gotState, _ := a.status()["state"].(string); gotState != wantState {
				rt.Fatalf("step %d op %d: status state = %q, want %q (status=%v)", j, op, gotState, wantState, a.status())
			}
			if gotErr, _ := a.status()["error"].(string); strings.Contains(gotErr, "tok-") || strings.Contains(gotErr, "old-") {
				rt.Fatalf("status leaked token: %q", gotErr)
			}
		}
	})
}
