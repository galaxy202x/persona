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

type notionRoundTripFunc func(*http.Request) (*http.Response, error)

func (f notionRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type notionTrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *notionTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestDetachedWriteLeaderCancelCompletesForWaiterAndReplay(t *testing.T) {
	cases := []struct {
		name         string
		action       string
		args         string
		expectedPath string
		expectedMeth string
		wantText     string
		responseBody string
	}{
		{
			name:         "notion_append",
			action:       "notion_append",
			args:         `{"page_id":"page-1","kind":"paragraph","text":"detached append"}`,
			expectedPath: "/blocks/page-1/children",
			expectedMeth: http.MethodPatch,
			wantText:     "Appended paragraph to Notion page page-1",
			responseBody: `{}`,
		},
		{
			name:         "notion_create",
			action:       "notion_create",
			args:         `{"parent_id":"page-1","title":"Detached Child","content":"body"}`,
			expectedPath: "/pages",
			expectedMeth: http.MethodPost,
			wantText:     "Created Notion page: Detached Child",
			responseBody: `{"object":"page","id":"new-detached","url":"https://www.notion.so/new-detached","properties":{"title":{"title":[{"plain_text":"Detached Child"}]}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(release) }) }
			defer doRelease()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.expectedMeth || r.URL.Path != tc.expectedPath {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if hits.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.responseBody)
			}))
			defer srv.Close()

			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			waitJoined := make(chan struct{}, 4)
			store.onWait = func() { waitJoined <- struct{}{} }

			hub := &countingHub{}
			a := &app{
				base:     srv.URL,
				client:   newClient(srv.URL, testSecret),
				hub:      hub,
				receipts: store,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()

			type resMsg struct {
				res actionResult
				err error
			}
			leaderCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(leaderCtx, "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				leaderCh <- resMsg{res: res, err: err}
			}()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("leader request never reached server")
			}

			waiterCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(t.Context(), "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				waiterCh <- resMsg{res: res, err: err}
			}()

			select {
			case <-waitJoined:
			case <-time.After(2 * time.Second):
				t.Fatal("waiter never coalesced on in-flight write")
			}

			// Cancel the leader while the server is still blocked.
			cancelLeader()

			select {
			case lres := <-leaderCh:
				if !errors.Is(lres.err, context.Canceled) {
					t.Fatalf("canceled leader err = %v, want context.Canceled", lres.err)
				}
			case <-time.After(2 * time.Second):
				doRelease()
				t.Fatal("canceled leader blocked instead of returning context.Canceled promptly")
			}

			// Allow the detached write to finish and verify the live waiter gets the result.
			doRelease()

			select {
			case wres := <-waiterCh:
				if wres.err != nil {
					t.Fatalf("live waiter failed after leader cancel: %v", wres.err)
				}
				if wres.res.Text != tc.wantText {
					t.Fatalf("live waiter text = %q, want %q", wres.res.Text, tc.wantText)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("live waiter did not complete after server released")
			}

			if got := hits.Load(); got != 1 {
				t.Fatalf("server hits = %d, want 1", got)
			}
			if got := hub.count.Load(); got != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", got)
			}
			st := a.status()
			if st["state"] != "ok" {
				t.Fatalf("status after detached write = %+v, want ok", st)
			}
			if _, ok := st["last_sync"]; !ok {
				t.Fatalf("status after detached write missing last_sync: %+v", st)
			}

			// Reload from disk and confirm the receipt persisted as done and replays without hitting Notion.
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			a.receipts = reloaded
			a.mu.Unlock()

			replayRes, err := a.doAction(t.Context(), "req-"+tc.name, tc.action, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("replay after reload failed: %v", err)
			}
			if replayRes.Text != tc.wantText {
				t.Fatalf("replay text = %q, want %q", replayRes.Text, tc.wantText)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("replay unexpectedly hit server (hits=%d)", got)
			}
			if got := hub.count.Load(); got != 1 {
				t.Fatalf("replay unexpectedly invalidated hub (count=%d)", got)
			}
		})
	}
}

func TestStatusFencesStaleClientAndIgnoresNotFound(t *testing.T) {
	t.Run("stale_client_401_across_reinit", func(t *testing.T) {
		oldStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		var releaseOnce sync.Once
		doRelease := func() { releaseOnce.Do(func() { close(releaseOld) }) }
		defer doRelease()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer old-notion-secret":
				close(oldStarted)
				<-releaseOld
				w.WriteHeader(http.StatusUnauthorized)
			case "Bearer new-notion-secret":
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"results":[],"has_more":false,"next_cursor":null}`)
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		defer srv.Close()

		dir := t.TempDir()
		a := newApp()
		a.base = srv.URL

		if _, err := a.init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: "notion", DataDir: dir},
				Secrets:   map[string]string{"integration_secret": "old-notion-secret"},
			},
		}, nil); err != nil {
			t.Fatal(err)
		}

		oldDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "notion_search", json.RawMessage(`{}`))
			oldDone <- err
		}()

		select {
		case <-oldStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("old client request never reached server")
		}

		// Rotate credentials while the old client request is still in flight.
		if _, err := a.init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: "notion", DataDir: dir},
				Secrets:   map[string]string{"integration_secret": "new-notion-secret"},
			},
		}, nil); err != nil {
			t.Fatal(err)
		}

		if _, err := a.callTool(t.Context(), "notion_search", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("new client search failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("new client status = %+v, want ok", st)
		}

		// Release the superseded client's 401 response; it must not poison the active client's status.
		doRelease()
		if err := <-oldDone; !errors.Is(err, errToken) {
			t.Fatalf("stale client err = %v, want errToken", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale client 401 poisoned active status: %+v", st)
		}
	})

	t.Run("active_404_does_not_poison_status", func(t *testing.T) {
		f := newFakeNotion(t)
		a := f.app()
		if _, err := a.callTool(t.Context(), "notion_search", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("initial search: %v", err)
		}
		if _, err := a.callTool(t.Context(), "notion_read", json.RawMessage(`{"id":"missing-page"}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("notion_read missing page err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("404 lookup poisoned connector status: %+v", st)
		}
	})

	t.Run("error_response_body_closed", func(t *testing.T) {
		cl := newClient("https://api.notion.com/v1", testSecret)
		body := &notionTrackingBody{Reader: strings.NewReader("redirect body")}
		cl.http = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirect refused")
			},
			Transport: notionRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://example.invalid/next"}},
					Body:       body,
					Request:    r,
				}, nil
			}),
		}
		err := cl.do(t.Context(), http.MethodGet, "/pages/page-1", nil, nil, nil)
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("err = %v, want errUnavailable", err)
		}
		if !body.closed.Load() {
			t.Fatal("non-nil response body was not closed when http.Client.Do returned a CheckRedirect error")
		}
	})
}

func TestDetachedWriteAndStatusFencing_RapidProperty(t *testing.T) {
	t.Run("detached_write_store_invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			waitJoined := make(chan struct{}, 16)
			store.onWait = func() { waitJoined <- struct{}{} }

			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			waiterCount := rapid.IntRange(0, 3).Draw(rt, "waiterCount")
			outcome := rapid.IntRange(0, 2).Draw(rt, "outcome") // 0=ok, 1=err, 2=panic

			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(release) }) }
			defer doRelease()

			var execs atomic.Int32
			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()

			type leaderResult struct {
				text     string
				replayed bool
				err      error
				panicked bool
			}
			leaderCh := make(chan leaderResult, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						leaderCh <- leaderResult{panicked: true}
					}
				}()
				txt, rep, err := store.commitWithKeys(leaderCtx, "prop-req", "k-prop", "", nil, func() (string, error) {
					execs.Add(1)
					close(entered)
					<-release
					switch outcome {
					case 1:
						return "", errors.New("remote boom")
					case 2:
						panic("remote panic")
					default:
						return "saved-ok", nil
					}
				})
				leaderCh <- leaderResult{text: txt, replayed: rep, err: err}
			}()
			<-entered

			type waiterResult struct {
				text     string
				replayed bool
				err      error
				panicked bool
			}
			waiterChs := make([]chan waiterResult, waiterCount)
			for i := range waiterCount {
				ch := make(chan waiterResult, 1)
				waiterChs[i] = ch
				go func() {
					defer func() {
						if r := recover(); r != nil {
							ch <- waiterResult{panicked: true}
						}
					}()
					txt, rep, err := store.commitWithKeys(context.Background(), "prop-req", "k-prop", "", nil, func() (string, error) {
						execs.Add(1)
						return "must-not-run", nil
					})
					ch <- waiterResult{text: txt, replayed: rep, err: err}
				}()
				<-waitJoined
			}

			if cancelLeader {
				leaderCancel()
				select {
				case lres := <-leaderCh:
					if lres.panicked || !errors.Is(lres.err, context.Canceled) {
						rt.Fatalf("canceled leader got %+v, want context.Canceled", lres)
					}
				case <-time.After(2 * time.Second):
					doRelease()
					rt.Fatal("canceled leader blocked waiting on detached write")
				}
			}

			doRelease()

			if !cancelLeader {
				lres := <-leaderCh
				switch outcome {
				case 0:
					if lres.panicked || lres.err != nil || lres.replayed || lres.text != "saved-ok" {
						rt.Fatalf("live leader success got %+v", lres)
					}
				case 1:
					if lres.panicked || lres.err == nil {
						rt.Fatalf("live leader error got %+v", lres)
					}
				case 2:
					if !lres.panicked {
						rt.Fatalf("live leader expected panic propagation, got %+v", lres)
					}
				}
			}

			for i, ch := range waiterChs {
				wres := <-ch
				if wres.panicked {
					rt.Fatalf("waiter %d panicked unexpectedly", i)
				}
				if outcome == 0 {
					if wres.err != nil || !wres.replayed || wres.text != "saved-ok" {
						rt.Fatalf("waiter %d on ok got %+v", i, wres)
					}
				} else if wres.err == nil {
					rt.Fatalf("waiter %d on failure/panic expected error, got %+v", i, wres)
				}
			}

			// Wait until background goroutine finishes cleanup when cancelLeader && waiterCount == 0.
			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				rem := len(store.inFlight)
				store.mu.Unlock()
				if rem == 0 {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("inFlight did not drain (remaining=%d)", rem)
				}
				time.Sleep(time.Millisecond)
			}

			if got := execs.Load(); got != 1 {
				rt.Fatalf("fn executed %d times, want 1", got)
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			rec, ok := reloaded.entries["prop-req"]
			if !ok {
				rt.Fatal("missing persisted receipt")
			}
			wantStatus := "pending"
			if outcome == 0 {
				wantStatus = "done"
			}
			if rec.Status != wantStatus {
				rt.Fatalf("persisted status = %q, want %q", rec.Status, wantStatus)
			}
		})
	})

	t.Run("status_fencing_state_machine", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			var nextStatus atomic.Int32
			nextStatus.Store(http.StatusOK)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				code := int(nextStatus.Load())
				if code == http.StatusOK {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/search" {
						fmt.Fprint(w, `{"results":[],"has_more":false,"next_cursor":null}`)
					} else {
						fmt.Fprint(w, `{"object":"page","id":"page-1","url":"https://www.notion.so/p","properties":{"title":{"title":[{"plain_text":"P"}]}}}`)
					}
					return
				}
				w.WriteHeader(code)
			}))
			defer srv.Close()

			dir := t.TempDir()
			a := newApp()
			a.base = srv.URL

			gen := 0
			rotate := func() {
				gen++
				_, err := a.init(context.Background(), &ext.Init{
					InitializeParams: wire.InitializeParams{
						Extension: &wire.ExtensionInfo{ID: "notion", DataDir: dir},
						Secrets:   map[string]string{"integration_secret": fmt.Sprintf("sec-%d", gen)},
					},
				}, nil)
				if err != nil {
					rt.Fatal(err)
				}
			}
			rotate()
			modelState := "ok"

			steps := rapid.IntRange(4, 14).Draw(rt, "steps")
			for range steps {
				op := rapid.IntRange(0, 6).Draw(rt, "op")
				switch op {
				case 0: // rotate client
					rotate()
					modelState = "ok"
				case 1: // active 200
					nextStatus.Store(http.StatusOK)
					_, _ = a.callTool(context.Background(), "notion_search", json.RawMessage(`{}`))
					modelState = "ok"
				case 2: // active 401
					nextStatus.Store(http.StatusUnauthorized)
					_, _ = a.callTool(context.Background(), "notion_search", json.RawMessage(`{}`))
					modelState = "not_signed_in"
				case 3: // active 429
					nextStatus.Store(http.StatusTooManyRequests)
					_, _ = a.callTool(context.Background(), "notion_search", json.RawMessage(`{}`))
					modelState = "rate_limited"
				case 4: // active 500
					nextStatus.Store(http.StatusInternalServerError)
					_, _ = a.callTool(context.Background(), "notion_search", json.RawMessage(`{}`))
					modelState = "error"
				case 5: // active 404 (must NOT change modelState)
					nextStatus.Store(http.StatusNotFound)
					_, _ = a.callTool(context.Background(), "notion_read", json.RawMessage(`{"id":"missing-1"}`))
				case 6: // canceled request (must NOT change modelState)
					nextStatus.Store(http.StatusOK)
					cctx, ccancel := context.WithCancel(context.Background())
					ccancel()
					_, _ = a.callTool(cctx, "notion_search", json.RawMessage(`{}`))
				}
				if got := a.status()["state"]; got != modelState {
					rt.Fatalf("op=%d: status state = %v, want %q", op, got, modelState)
				}
			}
		})
	})
}
