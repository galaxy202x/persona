package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPlaneCreateAndUpdateDetachedFromLeaderCancel(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     string
		method     string
		pathSuffix string
		args       map[string]any
		respBody   string
		wantSubstr string
	}{
		{
			name:       "create work item survives leader cancel",
			action:     "plane_create_work_item",
			method:     http.MethodPost,
			pathSuffix: "/work-items/",
			args:       map[string]any{"project_id": "proj-1", "name": "Ship detached write"},
			respBody:   `{"id":"wi-42","sequence_id":42,"name":"Ship detached write"}`,
			wantSubstr: "Created Plane work item #42: Ship detached write",
		},
		{
			name:       "update work item survives leader cancel",
			action:     "plane_update_work_item",
			method:     http.MethodPatch,
			pathSuffix: "/work-items/wi-42/",
			args:       map[string]any{"project_id": "proj-1", "work_item_id": "wi-42", "priority": "high"},
			respBody:   `{"id":"wi-42","sequence_id":42,"name":"Ship detached write","priority":"high"}`,
			wantSubstr: "Updated Plane work item wi-42",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var writeCalls atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == tc.method && strings.HasSuffix(r.URL.Path, tc.pathSuffix) {
					if writeCalls.Add(1) == 1 {
						close(started)
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.respBody))
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()

			dir := t.TempDir()
			receipts, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			waiterJoined := make(chan struct{}, 1)
			receipts.onWait = func() {
				select {
				case waiterJoined <- struct{}{}:
				default:
				}
			}
			a := &app{
				client:    newClient(srv.URL, "plane-api-test-key"),
				workspace: "acme",
				receipts:  receipts,
			}
			rawArgs, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leaderErr := make(chan error, 1)
			go func() {
				_, err := a.doAction(leaderCtx, "req-detached-1", tc.action, rawArgs)
				leaderErr <- err
			}()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("leader never reached Plane write endpoint")
			}

			type waiterOutcome struct {
				text string
				err  error
			}
			waiterCh := make(chan waiterOutcome, 1)
			go func() {
				res, err := a.doAction(t.Context(), "req-detached-1", tc.action, rawArgs)
				waiterCh <- waiterOutcome{text: res.Text, err: err}
			}()

			select {
			case <-waiterJoined:
			case <-time.After(2 * time.Second):
				t.Fatal("waiter never coalesced onto leader flight")
			}

			// Cancel leader while remote mutation is still in flight.
			cancelLeader()
			select {
			case err := <-leaderErr:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled leader err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled leader did not return promptly")
			}

			// Let the detached remote write complete.
			close(release)
			select {
			case out := <-waiterCh:
				if out.err != nil {
					t.Fatalf("live coalesced waiter failed after leader cancel: %v", out.err)
				}
				if out.text != tc.wantSubstr {
					t.Fatalf("waiter text = %q, want %q", out.text, tc.wantSubstr)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("live waiter did not finish")
			}

			if got := writeCalls.Load(); got != 1 {
				t.Fatalf("remote write executed %d times, want 1", got)
			}

			// Reopening the write store from disk must show a committed "done" receipt, not wedged "pending".
			reopened, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			a.receipts = reopened
			a.mu.Unlock()
			replay, err := a.doAction(t.Context(), "req-detached-1", tc.action, rawArgs)
			if err != nil || replay.Text != tc.wantSubstr {
				t.Fatalf("replay after reopen = (%q, %v), want (%q, nil)", replay.Text, err, tc.wantSubstr)
			}
			if got := writeCalls.Load(); got != 1 {
				t.Fatalf("replay triggered extra write: %d", got)
			}
		})
	}
}

func TestPlaneDetachedWriteStoreProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
		liveWaiters := rapid.IntRange(1, 3).Draw(rt, "liveWaiters")
		canceledWaiters := rapid.IntRange(0, 2).Draw(rt, "canceledWaiters")
		// 0: ok, 1: pre-write err, 2: unknown err
		outcome := rapid.IntRange(0, 2).Draw(rt, "outcome")

		store := newWriteStore("")
		started := make(chan struct{})
		release := make(chan struct{})
		totalWaiters := liveWaiters + canceledWaiters
		waiterJoined := make(chan struct{}, totalWaiters)
		store.onWait = func() { waiterJoined <- struct{}{} }

		var calls atomic.Int32
		fn := func() (string, error) {
			calls.Add(1)
			close(started)
			<-release
			switch outcome {
			case 1:
				return "", asPreWriteErr(errors.New("bad state"))
			case 2:
				return "", errors.New("upstream 503")
			default:
				return "done-text", nil
			}
		}

		leaderCtx, cancelL := context.WithCancel(t.Context())
		defer cancelL()
		type res struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan res, 1)
		go func() {
			txt, rep, err := store.commitCtx(leaderCtx, "prop-id", "prop-key", "prop-key", fn)
			leaderCh <- res{txt, rep, err}
		}()
		<-started

		liveCh := make(chan res, liveWaiters)
		for range liveWaiters {
			go func() {
				txt, rep, err := store.commitCtx(t.Context(), "prop-id", "prop-key", "prop-key", func() (string, error) {
					return "should-not-run", nil
				})
				liveCh <- res{txt, rep, err}
			}()
		}

		var cancelFuncs []context.CancelFunc
		canceledCh := make(chan res, canceledWaiters)
		for range canceledWaiters {
			wctx, wcancel := context.WithCancel(t.Context())
			cancelFuncs = append(cancelFuncs, wcancel)
			go func(c context.Context) {
				txt, rep, err := store.commitCtx(c, "prop-id", "prop-key", "prop-key", func() (string, error) {
					return "should-not-run", nil
				})
				canceledCh <- res{txt, rep, err}
			}(wctx)
		}

		for range totalWaiters {
			<-waiterJoined
		}

		if cancelLeader {
			cancelL()
			select {
			case lr := <-leaderCh:
				if !errors.Is(lr.err, context.Canceled) {
					close(release)
					rt.Fatalf("canceled leader got %+v, want context.Canceled", lr)
				}
			case <-time.After(500 * time.Millisecond):
				close(release)
				<-leaderCh
				rt.Fatal("canceled leader did not return promptly while write was in flight")
			}
		}
		for _, cf := range cancelFuncs {
			cf()
		}
		for range canceledWaiters {
			cr := <-canceledCh
			if !errors.Is(cr.err, context.Canceled) {
				close(release)
				rt.Fatalf("canceled waiter got %+v, want context.Canceled", cr)
			}
		}

		close(release)

		if !cancelLeader {
			lr := <-leaderCh
			switch outcome {
			case 0:
				if lr.err != nil || lr.replayed || lr.text != "done-text" {
					rt.Fatalf("live leader ok got %+v", lr)
				}
			case 1:
				if lr.err == nil || !strings.Contains(lr.err.Error(), "bad state") {
					rt.Fatalf("live leader preWrite got %+v", lr)
				}
			case 2:
				if lr.err == nil || !strings.Contains(lr.err.Error(), "unknown") {
					rt.Fatalf("live leader unknown got %+v", lr)
				}
			}
		}

		for range liveWaiters {
			wr := <-liveCh
			switch outcome {
			case 0:
				if wr.err != nil || !wr.replayed || wr.text != "done-text" {
					rt.Fatalf("live waiter ok got %+v", wr)
				}
			case 1:
				if wr.err == nil || !strings.Contains(wr.err.Error(), "bad state") {
					rt.Fatalf("live waiter preWrite got %+v", wr)
				}
			case 2:
				if wr.err == nil || !strings.Contains(wr.err.Error(), "unknown") {
					rt.Fatalf("live waiter unknown got %+v", wr)
				}
			}
		}

		if got := calls.Load(); got != 1 {
			rt.Fatalf("fn executed %d times, want 1", got)
		}
		store.mu.Lock()
		inflightLen := len(store.inflight)
		entry, hasEntry := store.entries["prop-id"]
		store.mu.Unlock()
		if inflightLen != 0 {
			rt.Fatalf("leaked inflight=%d", inflightLen)
		}
		switch outcome {
		case 0:
			if !hasEntry || entry.Status != "done" || entry.Text != "done-text" {
				rt.Fatalf("expected done receipt, got (%v, %+v)", hasEntry, entry)
			}
		case 1:
			if hasEntry {
				rt.Fatalf("pre-write error must delete receipt, got %+v", entry)
			}
		case 2:
			if !hasEntry || entry.Status != "pending" {
				rt.Fatalf("unknown error must keep pending receipt, got (%v, %+v)", hasEntry, entry)
			}
		}
		_ = fmt.Sprintf("%d", outcome)
	})
}
