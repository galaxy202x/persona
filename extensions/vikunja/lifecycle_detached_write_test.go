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

type vikunjaCountingHub struct {
	invalidates atomic.Int32
}

func (h *vikunjaCountingHub) Invalidate(string) error {
	h.invalidates.Add(1)
	return nil
}

func vikunjaInit(dir, instanceURL, token string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": instanceURL})
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "vikunja", DataDir: dir},
			Config:    cfg,
			Secrets:   map[string]string{"api_token": token},
		},
	}
}

func TestInitClearsCredentialsResetsStatusAndAvoidsTypedNilHub(t *testing.T) {
	f := newFakeVikunja(t)
	dir := t.TempDir()
	a := newApp()

	// nil init must return an error rather than panicking.
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("init(nil) panicked: %v", r)
			}
		}()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) succeeded, want error")
		}
	}()

	// Initializing with a nil *ext.Hub must not store a typed-nil interface that panics on Invalidate.
	if _, err := a.init(t.Context(), vikunjaInit(dir, f.srv.URL, testToken), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("doAction panicked on nil *ext.Hub: %v", r)
			}
		}()
		if _, err := a.doAction(t.Context(), "typed-nil-hub-1", "vikunja_complete_task", json.RawMessage(`{"task_id":42}`)); err != nil {
			t.Fatalf("doAction with nil hub: %v", err)
		}
	}()

	// Re-init must clear stale error and last_sync.
	a.record(errToken)
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("pre-reinit status = %+v, want not_signed_in", st)
	}
	if _, err := a.init(t.Context(), vikunjaInit(dir, f.srv.URL, testToken), nil); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("re-init retained stale error: %+v", st)
	} else if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("re-init retained stale last_sync: %+v", st)
	}

	// Clearing configuration must tear down the previous authenticated client.
	if _, err := a.init(t.Context(), vikunjaInit(dir, "", ""), nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("status after clearing config = %+v, want not_configured", st)
	}
	if _, err := a.callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`)); err == nil {
		t.Fatal("cleared connector still executed authenticated vikunja_projects call")
	}
}

func TestConcurrentInitAndToolActionNoRace(t *testing.T) {
	f := newFakeVikunja(t)
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(t.Context(), vikunjaInit(dir, f.srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for range 15 {
			_, _ = a.init(t.Context(), vikunjaInit(dir, f.srv.URL, testToken), nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 15 {
			_, _ = a.callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`))
		}
	}()
	go func() {
		defer wg.Done()
		for range 15 {
			_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "projects"})
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 10 {
			_, _ = a.doAction(t.Context(), fmt.Sprintf("race-req-%d", i), "vikunja_complete_task", json.RawMessage(`{"task_id":42}`))
		}
	}()
	wg.Wait()
}

func TestDetachedWriteLeaderCancelCompletesForWaiterAndReplay(t *testing.T) {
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
			name:     "vikunja_create_task",
			action:   "vikunja_create_task",
			args:     `{"project_id":7,"title":"Detached Task"}`,
			wantMeth: http.MethodPut,
			wantPath: "/api/v1/projects/7/tasks",
			wantText: "Created Vikunja task #43: Detached Task",
			respCode: http.StatusCreated,
			respBody: `{"id":43,"title":"Detached Task","project_id":7}`,
		},
		{
			name:     "vikunja_complete_task",
			action:   "vikunja_complete_task",
			args:     `{"task_id":42}`,
			wantMeth: http.MethodPost,
			wantPath: "/api/v1/tasks/42",
			wantText: "Completed Vikunja task #42",
			respCode: http.StatusOK,
			respBody: `{"id":42,"title":"Done","done":true}`,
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
				if r.Method != tc.wantMeth || r.URL.Path != tc.wantPath {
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
				w.WriteHeader(tc.respCode)
				fmt.Fprint(w, tc.respBody)
			}))
			defer srv.Close()

			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			waitJoined := make(chan struct{}, 4)
			store.onInflightWait = func(string) { waitJoined <- struct{}{} }

			hub := &vikunjaCountingHub{}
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

			if got := hits.Load(); got != 1 {
				t.Fatalf("server hits = %d, want 1", got)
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
			if got := hits.Load(); got != 1 {
				t.Fatalf("replay unexpectedly hit server (hits=%d)", got)
			}
			if got := hub.invalidates.Load(); got != 1 {
				t.Fatalf("replay unexpectedly invalidated hub (count=%d)", got)
			}
		})
	}

	t.Run("unconfigured_action_does_not_poison_request_id", func(t *testing.T) {
		f := newFakeVikunja(t)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient("", ""), receipts: store}
		if _, err := a.doAction(t.Context(), "unconf-1", "vikunja_complete_task", json.RawMessage(`{"task_id":42}`)); err == nil {
			t.Fatal("expected error when unconfigured")
		}
		// Once configured, the same request_id must succeed instead of being permanently wedged as pending.
		if _, err := a.init(t.Context(), vikunjaInit(dir, f.srv.URL, testToken), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.doAction(t.Context(), "unconf-1", "vikunja_complete_task", json.RawMessage(`{"task_id":42}`)); err != nil {
			t.Fatalf("retry after configuring failed (request_id poisoned as pending): %v", err)
		}
	})
}

func TestStatusFencesStaleClientAndIgnoresCancelAndNotFound(t *testing.T) {
	t.Run("stale_client_401_across_reinit", func(t *testing.T) {
		oldStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		var releaseOnce sync.Once
		doRelease := func() { releaseOnce.Do(func() { close(releaseOld) }) }
		defer doRelease()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer old-vikunja-token":
				close(oldStarted)
				<-releaseOld
				w.WriteHeader(http.StatusUnauthorized)
			case "Bearer new-vikunja-token":
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `[{"id":7,"title":"Reading","identifier":"READ"}]`)
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		defer srv.Close()

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(t.Context(), vikunjaInit(dir, srv.URL, "old-vikunja-token"), nil); err != nil {
			t.Fatal(err)
		}

		oldDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`))
			oldDone <- err
		}()
		select {
		case <-oldStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("old request never reached server")
		}

		if _, err := a.init(t.Context(), vikunjaInit(dir, srv.URL, "new-vikunja-token"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("new client call failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("new client status = %+v, want ok", st)
		}

		doRelease()
		if err := <-oldDone; !errors.Is(err, errToken) {
			t.Fatalf("stale call err = %v, want errToken", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale client 401 poisoned active status: %+v", st)
		}
	})

	t.Run("active_404_and_cancel_do_not_poison_status", func(t *testing.T) {
		f := newFakeVikunja(t)
		a := f.app()
		if _, err := a.callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := a.callTool(t.Context(), "vikunja_task", json.RawMessage(`{"task_id":99999}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("missing task err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("404 lookup poisoned status: %+v", st)
		}

		cctx, ccancel := context.WithCancel(t.Context())
		ccancel()
		if _, err := a.callTool(cctx, "vikunja_projects", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("caller cancel poisoned status: %+v", st)
		}
	})
}

func TestDetachedWriteAndStatusLifecycle_RapidProperty(t *testing.T) {
	t.Run("detached_commit_context_invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			waitJoined := make(chan struct{}, 16)
			store.onInflightWait = func(string) { waitJoined <- struct{}{} }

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
				text   string
				reused bool
				err    error
			}
			leaderCh := make(chan callRes, 1)
			go func() {
				txt, reused, err := store.commitContext(leaderCtx, "prop-vik", "k-prop", func() (string, error) {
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
				leaderCh <- callRes{text: txt, reused: reused, err: err}
			}()
			<-entered

			waiterChs := make([]chan callRes, waiterCount)
			for i := range waiterCount {
				ch := make(chan callRes, 1)
				waiterChs[i] = ch
				go func() {
					txt, reused, err := store.commitContext(context.Background(), "prop-vik", "k-prop", func() (string, error) {
						execs.Add(1)
						return "must-not-run", nil
					})
					ch <- callRes{text: txt, reused: reused, err: err}
				}()
				<-waitJoined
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
					if lres.err != nil || lres.reused || lres.text != "saved-ok" {
						rt.Fatalf("live leader success got %+v", lres)
					}
				} else if lres.err == nil {
					rt.Fatalf("live leader failure/panic expected err, got %+v", lres)
				}
			}

			for i, ch := range waiterChs {
				wres := <-ch
				if outcome == 0 {
					if wres.err != nil || !wres.reused || wres.text != "saved-ok" {
						rt.Fatalf("waiter %d on ok got %+v", i, wres)
					}
				} else if wres.err == nil {
					rt.Fatalf("waiter %d on failure/panic expected err, got %+v", i, wres)
				}
			}

			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				rem := len(store.inflight)
				store.mu.Unlock()
				if rem == 0 {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("inflight did not drain (remaining=%d)", rem)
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
			rec, ok := reloaded.entries["prop-vik"]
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

	t.Run("init_rotation_and_status_state_machine", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			var nextCode atomic.Int32
			nextCode.Store(http.StatusOK)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				code := int(nextCode.Load())
				if code == http.StatusOK {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/api/v1/projects" {
						fmt.Fprint(w, `[{"id":7,"title":"Reading","identifier":"READ"}]`)
					} else {
						fmt.Fprint(w, `{"id":42,"title":"T","project_id":7}`)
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
				if _, err := a.init(context.Background(), vikunjaInit(dir, srv.URL, fmt.Sprintf("tok-%d", gen)), nil); err != nil {
					rt.Fatal(err)
				}
			}
			configure()
			modelState := "ok"

			steps := rapid.IntRange(5, 16).Draw(rt, "steps")
			for range steps {
				op := rapid.IntRange(0, 7).Draw(rt, "op")
				switch op {
				case 0: // rotate config
					configure()
					modelState = "ok"
				case 1: // clear config
					if _, err := a.init(context.Background(), vikunjaInit(dir, "", ""), nil); err != nil {
						rt.Fatal(err)
					}
					modelState = "not_configured"
				case 2: // active 200
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusOK)
					_, _ = a.callTool(context.Background(), "vikunja_projects", json.RawMessage(`{}`))
					modelState = "ok"
				case 3: // active 401
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusUnauthorized)
					_, _ = a.callTool(context.Background(), "vikunja_projects", json.RawMessage(`{}`))
					modelState = "not_signed_in"
				case 4: // active 429
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusTooManyRequests)
					_, _ = a.callTool(context.Background(), "vikunja_projects", json.RawMessage(`{}`))
					modelState = "rate_limited"
				case 5: // active 500
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusInternalServerError)
					_, _ = a.callTool(context.Background(), "vikunja_projects", json.RawMessage(`{}`))
					modelState = "error"
				case 6: // active 404 (must not change modelState)
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusNotFound)
					_, _ = a.callTool(context.Background(), "vikunja_task", json.RawMessage(`{"task_id":42}`))
				case 7: // caller cancel (must not change modelState)
					if modelState == "not_configured" {
						continue
					}
					nextCode.Store(http.StatusOK)
					cctx, ccancel := context.WithCancel(context.Background())
					ccancel()
					_, _ = a.callTool(cctx, "vikunja_projects", json.RawMessage(`{}`))
				}
				if got := a.status()["state"]; got != modelState {
					rt.Fatalf("op=%d: status state = %v, want %q", op, got, modelState)
				}
			}
		})
	})
}
