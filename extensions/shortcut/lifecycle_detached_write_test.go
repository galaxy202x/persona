package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type shortcutCountingHub struct {
	invalidates atomic.Int32
}

func (h *shortcutCountingHub) Invalidate(string) error {
	h.invalidates.Add(1)
	return nil
}

func shortcutInit(dir, token string) *ext.Init {
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "shortcut", DataDir: dir},
			Secrets:   map[string]string{"api_token": token},
		},
	}
}

func TestInitClearsCredentialsResetsStatusAndAvoidsTypedNilHub(t *testing.T) {
	f := newFakeShortcut(t)
	dir := t.TempDir()
	a := newApp()

	// Initializing with a nil *ext.Hub must not store a typed-nil interface that panics on Invalidate.
	if _, err := a.init(t.Context(), shortcutInit(dir, testToken), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	a.mu.Lock()
	a.client.base = f.srv.URL
	a.mu.Unlock()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("doAction panicked on nil *ext.Hub: %v", r)
			}
		}()
		if _, err := a.doAction(t.Context(), "typed-nil-hub-1", "shortcut_update_story_state", json.RawMessage(`{"story_id":42,"workflow_state_id":11}`)); err != nil {
			t.Fatalf("doAction with nil hub: %v", err)
		}
	}()

	// Re-init must clear stale error and last_sync.
	a.record(errToken)
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("pre-reinit status = %+v, want not_signed_in", st)
	}
	if _, err := a.init(t.Context(), shortcutInit(dir, testToken), nil); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("re-init retained stale error: %+v", st)
	} else if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("re-init retained stale last_sync: %+v", st)
	}

	// Clearing api_token must tear down the previous authenticated client.
	if _, err := a.init(t.Context(), shortcutInit(dir, ""), nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("status after clearing token = %+v, want not_configured", st)
	}
	if _, err := a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{}`)); err == nil {
		t.Fatal("cleared connector still executed authenticated shortcut_workflows call")
	}
}

func TestDetachedWriteCoalescesWaiterAndSurvivesLeaderCancel(t *testing.T) {
	cases := []struct {
		name     string
		action   string
		args     string
		wantMeth string
		wantPath string
		wantText string
		respCode int
		respBody string
	}{
		{
			name:     "shortcut_create_story",
			action:   "shortcut_create_story",
			args:     `{"name":"Detached Story","workflow_state_id":10}`,
			wantMeth: http.MethodPost,
			wantPath: "/stories",
			wantText: "Created Shortcut story #43: Detached Story",
			respCode: http.StatusCreated,
			respBody: `{"id":43,"name":"Detached Story","workflow_id":1,"workflow_state_id":10}`,
		},
		{
			name:     "shortcut_update_story_state",
			action:   "shortcut_update_story_state",
			args:     `{"story_id":42,"workflow_state_id":11}`,
			wantMeth: http.MethodPut,
			wantPath: "/stories/42",
			wantText: "Moved Shortcut story #42 to state 11",
			respCode: http.StatusOK,
			respBody: `{"id":42,"name":"Preserve reading context","workflow_id":1,"workflow_state_id":11}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var writeHits atomic.Int32
			writeStarted := make(chan struct{})
			releaseWrite := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(releaseWrite) }) }
			defer doRelease()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Shortcut-Token") != testToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == tc.wantMeth && r.URL.Path == tc.wantPath {
					if writeHits.Add(1) == 1 {
						close(writeStarted)
						select {
						case <-releaseWrite:
						case <-r.Context().Done():
							return
						}
					}
					w.WriteHeader(tc.respCode)
					fmt.Fprint(w, tc.respBody)
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/member":
					_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader"})
				case r.Method == http.MethodGet && r.URL.Path == "/workflows":
					_ = json.NewEncoder(w).Encode(sampleWorkflows())
				case r.Method == http.MethodGet && r.URL.Path == "/stories/42":
					_ = json.NewEncoder(w).Encode(sampleStory())
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			hub := &shortcutCountingHub{}
			a := &app{
				client:   newClient(srv.URL, testToken),
				hub:      hub,
				receipts: store,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()

			type resMsg struct {
				res map[string]any
				err error
			}
			leaderCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(leaderCtx, "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				leaderCh <- resMsg{res: res, err: err}
			}()

			select {
			case <-writeStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("leader write never reached server")
			}

			waiterCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(t.Context(), "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				waiterCh <- resMsg{res: res, err: err}
			}()

			// Wait briefly for the waiter to enter the store lookup, or fail immediately on unpatched code.
			select {
			case wres := <-waiterCh:
				doRelease()
				t.Fatalf("overlapping matching waiter returned early instead of coalescing on in-flight write: res=%+v err=%v", wres.res, wres.err)
			case <-time.After(50 * time.Millisecond):
			}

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

			doRelease()

			select {
			case wres := <-waiterCh:
				if wres.err != nil {
					t.Fatalf("live waiter failed after leader cancel: %v", wres.err)
				}
				if got, _ := wres.res["text"].(string); got != tc.wantText {
					t.Fatalf("live waiter text = %q, want %q", got, tc.wantText)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("live waiter did not complete after server released")
			}

			if got := writeHits.Load(); got != 1 {
				t.Fatalf("server write hits = %d, want 1", got)
			}
			if got := hub.invalidates.Load(); got != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", got)
			}
			st := a.status()
			if st["state"] != "ok" {
				t.Fatalf("status after detached write = %+v, want ok", st)
			}
			if _, ok := st["last_sync"]; !ok {
				t.Fatalf("status after detached write missing last_sync: %+v", st)
			}

			// Replay after reload must not hit server or re-invalidate hub.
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
			if got, _ := replayRes["text"].(string); got != tc.wantText {
				t.Fatalf("replay text = %q, want %q", got, tc.wantText)
			}
			if got := writeHits.Load(); got != 1 {
				t.Fatalf("replay unexpectedly hit server (hits=%d)", got)
			}
			if got := hub.invalidates.Load(); got != 1 {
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
			switch r.Header.Get("Shortcut-Token") {
			case "old-shortcut-token":
				close(oldStarted)
				<-releaseOld
				w.WriteHeader(http.StatusUnauthorized)
			case "new-shortcut-token":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(sampleWorkflows())
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		defer srv.Close()

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(t.Context(), shortcutInit(dir, "old-shortcut-token"), nil); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.client.base = srv.URL
		a.mu.Unlock()

		oldDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{}`))
			oldDone <- err
		}()
		select {
		case <-oldStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("old client request never reached server")
		}

		if _, err := a.init(t.Context(), shortcutInit(dir, "new-shortcut-token"), nil); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.client.base = srv.URL
		a.mu.Unlock()

		if _, err := a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("new client call failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("new client status = %+v, want ok", st)
		}

		doRelease()
		if err := <-oldDone; !errors.Is(err, errToken) {
			t.Fatalf("stale client err = %v, want errToken", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale client 401 poisoned active status: %+v", st)
		}
	})

	t.Run("active_404_does_not_poison_status", func(t *testing.T) {
		f := newFakeShortcut(t)
		a := f.app()
		if _, err := a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := a.callTool(t.Context(), "shortcut_story", json.RawMessage(`{"story_id":99999}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("missing story err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("404 story lookup poisoned connector status: %+v", st)
		}
	})
}

func TestDetachedWriteAndLifecycle_RapidProperty(t *testing.T) {
	t.Run("detached_commit_with_keys_invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}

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

			type callRes struct {
				text     string
				replayed bool
				err      error
			}
			leaderCh := make(chan callRes, 1)
			go func() {
				txt, rep, err := store.commitWithKeys(leaderCtx, "prop-sc", "k-prop", "", nil, func() (string, error) {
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
				leaderCh <- callRes{text: txt, replayed: rep, err: err}
			}()
			<-entered

			waiterChs := make([]chan callRes, waiterCount)
			for i := range waiterCount {
				ch := make(chan callRes, 1)
				waiterChs[i] = ch
				go func() {
					txt, rep, err := store.commitWithKeys(context.Background(), "prop-sc", "k-prop", "", nil, func() (string, error) {
						execs.Add(1)
						return "must-not-run", nil
					})
					ch <- callRes{text: txt, replayed: rep, err: err}
				}()
			}

			if cancelLeader {
				leaderCancel()
				select {
				case lres := <-leaderCh:
					if !errors.Is(lres.err, context.Canceled) {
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
				if outcome == 0 {
					if lres.err != nil || lres.replayed || lres.text != "saved-ok" {
						rt.Fatalf("live leader success got %+v", lres)
					}
				} else if lres.err == nil {
					rt.Fatalf("live leader failure/panic expected err, got %+v", lres)
				}
			}

			for i, ch := range waiterChs {
				wres := <-ch
				if outcome == 0 {
					if wres.err != nil || !wres.replayed || wres.text != "saved-ok" {
						rt.Fatalf("waiter %d on ok got %+v", i, wres)
					}
				} else if wres.err == nil {
					rt.Fatalf("waiter %d on failure/panic expected err, got %+v", i, wres)
				}
			}

			// Wait for disk receipt to settle when cancelLeader && waiterCount == 0.
			wantStatus := "pending"
			if outcome == 0 {
				wantStatus = "done"
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				rec := store.entries["prop-sc"]
				store.mu.Unlock()
				if outcome != 0 || rec.Status == "done" {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("receipt status never settled to done: %+v", rec)
				}
				runtime.Gosched()
			}

			if got := execs.Load(); got != 1 {
				rt.Fatalf("fn executed %d times, want 1", got)
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			rec, ok := reloaded.entries["prop-sc"]
			if !ok {
				rt.Fatal("missing persisted receipt")
			}
			if rec.Status != wantStatus {
				rt.Fatalf("persisted status = %q, want %q", rec.Status, wantStatus)
			}
		})
	})

	t.Run("init_rotation_and_status_state_machine", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			var nextCode atomic.Int32
			nextCode.Store(http.StatusOK)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				code := int(nextCode.Load())
				if code == http.StatusOK {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/workflows" {
						_ = json.NewEncoder(w).Encode(sampleWorkflows())
					} else {
						_ = json.NewEncoder(w).Encode(sampleStory())
					}
					return
				}
				w.WriteHeader(code)
			}))
			defer srv.Close()

			dir := t.TempDir()
			a := newApp()
			gen := 0
			configure := func() {
				gen++
				if _, err := a.init(context.Background(), shortcutInit(dir, fmt.Sprintf("tok-%d", gen)), nil); err != nil {
					rt.Fatal(err)
				}
				a.mu.Lock()
				a.client.base = srv.URL
				a.mu.Unlock()
			}
			configure()
			modelState := "ok"

			steps := rapid.IntRange(5, 16).Draw(rt, "steps")
			for range steps {
				op := rapid.IntRange(0, 7).Draw(rt, "op")
				switch op {
				case 0: // rotate token
					configure()
					modelState = "ok"
				case 1: // clear token
					if _, err := a.init(context.Background(), shortcutInit(dir, ""), nil); err != nil {
						rt.Fatal(err)
					}
					modelState = "not_configured"
				case 2: // active 200
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusOK)
					_, _ = a.callTool(context.Background(), "shortcut_workflows", json.RawMessage(`{}`))
					modelState = "ok"
				case 3: // active 401
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusUnauthorized)
					_, _ = a.callTool(context.Background(), "shortcut_workflows", json.RawMessage(`{}`))
					modelState = "not_signed_in"
				case 4: // active 429
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusTooManyRequests)
					_, _ = a.callTool(context.Background(), "shortcut_workflows", json.RawMessage(`{}`))
					modelState = "rate_limited"
				case 5: // active 500
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusInternalServerError)
					_, _ = a.callTool(context.Background(), "shortcut_workflows", json.RawMessage(`{}`))
					modelState = "error"
				case 6: // active 404 (must not change modelState)
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusNotFound)
					_, _ = a.callTool(context.Background(), "shortcut_story", json.RawMessage(`{"story_id":99999}`))
				case 7: // caller cancel (must not change modelState)
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusOK)
					cctx, ccancel := context.WithCancel(context.Background())
					ccancel()
					_, _ = a.callTool(cctx, "shortcut_workflows", json.RawMessage(`{}`))
				}
				if got := a.status()["state"]; got != modelState {
					rt.Fatalf("op=%d: status state = %v, want %q", op, got, modelState)
				}
			}
		})
	})
}
