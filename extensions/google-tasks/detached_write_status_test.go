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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type gtasksCountingHub struct {
	invalidates atomic.Int32
}

func (h *gtasksCountingHub) Invalidate(string) error {
	h.invalidates.Add(1)
	return nil
}

func (h *gtasksCountingHub) AuthChanged() error { return nil }

func TestDetachedWriteLeaderCancelCompletesForWaiterAndReplay(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "SYNTH_DETACHED_ACCESS",
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer oauthSrv.Close()

	cases := []struct {
		name     string
		action   string
		args     string
		wantText string
		wantHits int32
		handle   func(w http.ResponseWriter, r *http.Request)
	}{
		{
			name:     "gtasks_create",
			action:   "gtasks_create",
			args:     `{"title":"Detached Create","tasklist_id":"list-1"}`,
			wantText: "Created Google Task t-created: Detached Create",
			wantHits: 1,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/lists/list-1/tasks" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "t-created", "title": "Detached Create", "status": "needsAction"})
			},
		},
		{
			name:     "gtasks_update_patch_and_move",
			action:   "gtasks_update",
			args:     `{"task_id":"t-1","tasklist_id":"list-1","title":"Renamed","parent":"p-1"}`,
			wantText: "Updated Google Task t-1: Renamed",
			wantHits: 2,
			handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPatch && r.URL.Path == "/lists/list-1/tasks/t-1":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "t-1", "title": "Renamed", "status": "needsAction"})
				case r.Method == http.MethodPost && r.URL.Path == "/lists/list-1/tasks/t-1/move":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "t-1", "title": "Renamed", "status": "needsAction"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			},
		},
		{
			name:     "gtasks_complete",
			action:   "gtasks_complete",
			args:     `{"task_id":"t-2","tasklist_id":"list-1"}`,
			wantText: "Completed Google Task t-2: Done Item",
			wantHits: 1,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/lists/list-1/tasks/t-2" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "t-2", "title": "Done Item", "status": "completed"})
			},
		},
		{
			name:     "gtasks_delete",
			action:   "gtasks_delete",
			args:     `{"task_id":"t-3","tasklist_id":"list-1"}`,
			wantText: "Deleted Google Task t-3 from list list-1",
			wantHits: 1,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.Path != "/lists/list-1/tasks/t-3" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			},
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
				if hits.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				tc.handle(w, r)
			}))
			defer srv.Close()

			dir := t.TempDir()
			ts := newTestTokenSource(t, "", "test-client-id.apps.googleusercontent.com", "SYNTH_SECRET_VALUE_999", "SYNTH_REFRESH_TOKEN_888", "", oauthSrv.URL)
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			waitJoined := make(chan struct{}, 4)
			store.onInflightWait = func(string) { waitJoined <- struct{}{} }

			hub := &gtasksCountingHub{}
			a := &app{
				client:          newClient(srv.URL, ts),
				hub:             hub,
				receipts:        store,
				defaultTaskList: "@default",
				timezone:        "UTC",
				now:             time.Now,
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

			if got := hits.Load(); got != tc.wantHits {
				t.Fatalf("server hits = %d, want %d", got, tc.wantHits)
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
			if got := hits.Load(); got != tc.wantHits {
				t.Fatalf("replay unexpectedly hit server (hits=%d, want=%d)", got, tc.wantHits)
			}
			if got := hub.invalidates.Load(); got != 1 {
				t.Fatalf("replay unexpectedly invalidated hub (count=%d)", got)
			}
		})
	}
}

func TestStatusIgnoresNotFound(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "SYNTH_TOK_404", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "@default", Title: "My Tasks"}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":404,"message":"Task or tasklist not found","status":"NOT_FOUND"}}`)
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	if _, err := a.client.listTaskLists(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.recordFor(a.client, nil)

	r := &ext.UIRequest{UIParams: wire.UIParams{TZ: "UTC"}}
	if _, err := a.callTool(t.Context(), r, "gtasks_list", json.RawMessage(`{"tasklist_id":"missing-list"}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("gtasks_list missing list err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("404 list lookup poisoned connector status: %+v", st)
	}

	if _, err := a.doAction(t.Context(), "req-404-del", "gtasks_delete", json.RawMessage(`{"task_id":"missing-task","tasklist_id":"@default"}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("gtasks_delete missing task err = %v, want errNotFound", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("404 delete poisoned connector status: %+v", st)
	}
}

func TestDetachedWriteAndNotFoundStatus_RapidProperty(t *testing.T) {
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
				text     string
				executed bool
				err      error
				panicked bool
			}
			leaderCh := make(chan callRes, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						leaderCh <- callRes{panicked: true}
					}
				}()
				txt, exec, err := store.commitContext(leaderCtx, "prop-gtasks", "k-prop", func() (string, error) {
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
				leaderCh <- callRes{text: txt, executed: exec, err: err}
			}()
			<-entered

			waiterChs := make([]chan callRes, waiterCount)
			for i := range waiterCount {
				ch := make(chan callRes, 1)
				waiterChs[i] = ch
				go func() {
					defer func() {
						if r := recover(); r != nil {
							ch <- callRes{panicked: true}
						}
					}()
					txt, exec, err := store.commitContext(context.Background(), "prop-gtasks", "k-prop", func() (string, error) {
						execs.Add(1)
						return "must-not-run", nil
					})
					ch <- callRes{text: txt, executed: exec, err: err}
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
					if lres.panicked || lres.err != nil || !lres.executed || lres.text != "saved-ok" {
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
				switch outcome {
				case 0:
					if wres.err != nil || wres.executed || wres.text != "saved-ok" {
						rt.Fatalf("waiter %d on ok got %+v", i, wres)
					}
				case 1:
					if wres.err == nil {
						rt.Fatalf("waiter %d on error expected err, got %+v", i, wres)
					}
				case 2:
					if !errors.Is(wres.err, errInflightAborted) {
						rt.Fatalf("waiter %d on panic got %v, want errInflightAborted", i, wres.err)
					}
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
				time.Sleep(time.Millisecond)
			}

			if got := execs.Load(); got != 1 {
				rt.Fatalf("fn executed %d times, want 1", got)
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			rec, ok := reloaded.entries["prop-gtasks"]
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

	t.Run("recordFor_state_machine_ignores_notfound_and_stale", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			a, _ := newTestApp(t, "https://oauth2.googleapis.com/token", "https://tasks.googleapis.com/tasks/v1")
			stale := newClient("https://tasks.googleapis.com/tasks/v1", a.client.auth)
			active := a.client
			modelState := "ok"

			steps := rapid.IntRange(5, 25).Draw(rt, "steps")
			for range steps {
				op := rapid.IntRange(0, 7).Draw(rt, "op")
				switch op {
				case 0:
					a.recordFor(active, nil)
					modelState = "ok"
				case 1:
					a.recordFor(active, errAuth)
					modelState = "not_signed_in"
				case 2:
					a.recordFor(active, errRateLimited)
					modelState = "rate_limited"
				case 3:
					a.recordFor(active, errUnavailable)
					modelState = "error"
				case 4:
					a.recordFor(active, errNotFound)
					// 404 must not change connector health state.
				case 5:
					a.recordFor(active, context.Canceled)
					// cancellation must not change connector health state.
				case 6:
					a.recordFor(stale, errAuth)
					// stale client must not change connector health state.
				case 7:
					a.recordFor(stale, nil)
					// stale client success must not clear active error.
				}
				if got := a.status()["state"]; got != modelState {
					rt.Fatalf("op=%d: status state = %v, want %q", op, got, modelState)
				}
			}
		})
	})
}
