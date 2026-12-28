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

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func waitWGWithTimeout(t *testing.T, fn func(), d time.Duration) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestReinitCancelsPreviousWatchLoopWithoutDuplicates(t *testing.T) {
	var (
		activeWaits atomic.Int64
		mu          sync.Mutex
		waitEnterCh = make(chan string, 16)
		waitExitCh  = make(chan string, 16)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/me":
			fmt.Fprint(w, `{"data":{"key":{"id":1,"scopes":["mail.read","mailbox.read"]},"user":{"id":1,"username":"alice"}}}`)
		case "/v1/mailboxes":
			fmt.Fprint(w, `{"data":[{"id":1,"address":"alice@example.org","domain":"example.org"}]}`)
		case "/v1/mailboxes/shared":
			fmt.Fprint(w, `{"data":[]}`)
		case "/v1/messages":
			fmt.Fprint(w, `{"data":{"items":[],"nextCursor":null}}`)
		case "/v1/messages/wait":
			activeWaits.Add(1)
			defer activeWaits.Add(-1)
			mu.Lock()
			waitEnterCh <- auth
			mu.Unlock()
			<-r.Context().Done()
			mu.Lock()
			waitExitCh <- auth
			mu.Unlock()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := newApp(true, nil)
	a.baseBackoff = 10 * time.Millisecond
	a.maxBackoff = 50 * time.Millisecond
	a.minEmptyPoll = 10 * time.Millisecond

	parentCtx, parentCancel := context.WithCancel(t.Context())
	defer func() {
		parentCancel()
		a.waitWatchLoopDone()
	}()

	cfgJSON := fmt.Sprintf(`{"base_url":%q,"allowed_addresses":["alice@example.org"]}`, srv.URL)
	dataDir := t.TempDir()
	key1 := "hpcm_watch_reinit_key_0001"
	key2 := "hpcm_watch_reinit_key_0002"

	if _, err := a.init(parentCtx, auditInitParams(t, dataDir, cfgJSON, key1), nil); err != nil {
		t.Fatalf("init #1: %v", err)
	}
	select {
	case got := <-waitEnterCh:
		if got != "Bearer "+key1 {
			t.Fatalf("wait #1 auth = %q, want Bearer %s", got, key1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watchLoop #1 to enter /v1/messages/wait")
	}

	// Re-init with rotated API key while parentCtx stays alive: old watchLoop must exit.
	if _, err := a.init(parentCtx, auditInitParams(t, dataDir, cfgJSON, key2), nil); err != nil {
		t.Fatalf("init #2: %v", err)
	}
	select {
	case got := <-waitExitCh:
		if got != "Bearer "+key1 {
			t.Fatalf("exited wait auth = %q, want Bearer %s", got, key1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("previous watchLoop was not canceled on re-init")
	}
	select {
	case got := <-waitEnterCh:
		if got != "Bearer "+key2 {
			t.Fatalf("wait #2 auth = %q, want Bearer %s", got, key2)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watchLoop #2 to enter /v1/messages/wait")
	}
	if got := activeWaits.Load(); got != 1 {
		t.Fatalf("active /v1/messages/wait count after re-init = %d, want 1", got)
	}

	// Re-init with cleared credentials while parentCtx stays alive: active watchLoop must stop completely.
	if _, err := a.init(parentCtx, auditInitParams(t, dataDir, `{}`, ""), nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if !waitWGWithTimeout(t, a.waitWatchLoopDone, 3*time.Second) {
		t.Fatal("watchLoop did not exit after credentials were cleared by re-init")
	}

	// Start again, then trigger failInitCleanup via invalid API key: watchLoop must stop completely.
	if _, err := a.init(parentCtx, auditInitParams(t, dataDir, cfgJSON, key1), nil); err != nil {
		t.Fatalf("init #3: %v", err)
	}
	select {
	case <-waitEnterCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watchLoop #3")
	}
	if _, err := a.init(parentCtx, auditInitParams(t, dataDir, cfgJSON, "invalid_key_no_prefix"), nil); err == nil {
		t.Fatal("expected invalid API key init to fail")
	}
	if !waitWGWithTimeout(t, a.waitWatchLoopDone, 3*time.Second) {
		t.Fatal("watchLoop did not exit after failInitCleanup")
	}
}

func TestConcurrentInitAndFailInitHasNoClientDataRace(t *testing.T) {
	a := newApp(true, nil)
	dir := t.TempDir()
	validInit := auditInitParams(t, dir, `{"base_url":"https://mail.example"}`, "hpcm_race_init_key_0001")
	invalidInit := auditInitParams(t, dir, `{"base_url":"https://mail.example"}`, "bad_prefix")

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 30 {
				if (id+i)%2 == 0 {
					_, _ = a.init(nil, validInit, nil)
				} else {
					_, _ = a.init(nil, invalidInit, nil)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestCallerCancelDoesNotPoisonConnectorHealth(t *testing.T) {
	var blockMe atomic.Bool
	meEntered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			if blockMe.Load() {
				select {
				case meEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{"data":{"key":{"id":1,"scopes":["mail.read","mailbox.read"]},"user":{"id":1,"username":"alice"}}}`)
		case "/v1/mailboxes":
			fmt.Fprint(w, `{"data":[{"id":1,"address":"alice@example.org","domain":"example.org"}]}`)
		case "/v1/mailboxes/shared":
			fmt.Fprint(w, `{"data":[]}`)
		case "/v1/messages":
			fmt.Fprint(w, `{"data":{"items":[],"nextCursor":null}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := newApp(true, nil)
	cfgJSON := fmt.Sprintf(`{"base_url":%q,"allowed_addresses":["alice@example.org"]}`, srv.URL)
	if _, err := a.init(nil, auditInitParams(t, t.TempDir(), cfgJSON, "hpcm_cancel_status_0001"), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := a.syncOnce(t.Context()); err != nil {
		t.Fatalf("initial syncOnce: %v", err)
	}
	if st := a.connectorStatus(); st.State != wire.ConnectorStateOk || st.Error != "" {
		t.Fatalf("initial status = %+v, want ok with empty error", st)
	}

	// Cancel a tool call mid-/v1/me: must return canceled error without poisoning connector status.
	blockMe.Store(true)
	cctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := a.callTool(cctx, "hpcmail_list_messages", json.RawMessage(`{}`))
		errCh <- err
	}()
	select {
	case <-meEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked /v1/me")
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool err = %v, want context.Canceled", err)
	}
	if st := a.connectorStatus(); st.State != wire.ConnectorStateOk || st.Error != "" {
		t.Fatalf("caller cancellation poisoned connectorStatus: %+v", st)
	}
}

func TestWatchLoopLifecycleAndCancelStatusProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var activeLoops atomic.Int64
		var maxObserved atomic.Int64

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/me":
				fmt.Fprint(w, `{"data":{"key":{"id":1,"scopes":["mail.read","mailbox.read"]},"user":{"id":1,"username":"alice"}}}`)
			case "/v1/mailboxes":
				fmt.Fprint(w, `{"data":[{"id":1,"address":"alice@example.org","domain":"example.org"}]}`)
			case "/v1/mailboxes/shared":
				fmt.Fprint(w, `{"data":[]}`)
			case "/v1/messages":
				fmt.Fprint(w, `{"data":{"items":[],"nextCursor":null}}`)
			case "/v1/messages/wait":
				cur := activeLoops.Add(1)
				for {
					prev := maxObserved.Load()
					if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer activeLoops.Add(-1)
				<-r.Context().Done()
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		a := newApp(true, nil)
		a.baseBackoff = 5 * time.Millisecond
		a.maxBackoff = 20 * time.Millisecond
		a.minEmptyPoll = 5 * time.Millisecond

		parentCtx, parentCancel := context.WithCancel(context.Background())
		defer func() {
			parentCancel()
			a.waitWatchLoopDone()
		}()

		cfgJSON := fmt.Sprintf(`{"base_url":%q,"allowed_addresses":["alice@example.org"]}`, srv.URL)
		dir := t.TempDir()
		steps := rapid.IntRange(4, 10).Draw(rt, "steps")
		wantError := false

		for i := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op-%d", i))
			switch op {
			case 0: // valid init / key rotation
				key := fmt.Sprintf("hpcm_prop_key_%04d", i)
				if _, err := a.init(parentCtx, auditInitParams(t, dir, cfgJSON, key), nil); err != nil {
					rt.Fatalf("valid init failed: %v", err)
				}
				wantError = false
			case 1: // empty init (deconfigure)
				if _, err := a.init(parentCtx, auditInitParams(t, dir, `{}`, ""), nil); err != nil {
					rt.Fatalf("empty init failed: %v", err)
				}
				if !waitWGWithTimeout(t, a.waitWatchLoopDone, 2*time.Second) {
					rt.Fatal("watchLoop leaked after empty init")
				}
				wantError = false
			case 2: // invalid init (failInitCleanup)
				if _, err := a.init(parentCtx, auditInitParams(t, dir, cfgJSON, "bad_key"), nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				if !waitWGWithTimeout(t, a.waitWatchLoopDone, 2*time.Second) {
					rt.Fatal("watchLoop leaked after failed init")
				}
				wantError = false
			case 3: // context.Canceled error recorded on current epoch must NEVER flip ok -> error
				epoch := a.currentAuthEpoch()
				a.recordStatusErrorForEpoch(epoch, fmt.Errorf("rpc canceled: %w", context.Canceled), false, false)
				st := a.connectorStatus()
				if st.State != wire.ConnectorStateNotConfigured && !wantError && st.State != wire.ConnectorStateOk {
					rt.Fatalf("context.Canceled poisoned status: %+v", st)
				}
			case 4: // real transport error flips configured status to error
				epoch := a.currentAuthEpoch()
				if a.snapshot().client.configured() {
					a.recordStatusErrorForEpoch(epoch, errors.New("upstream 502"), false, false)
					wantError = true
					if st := a.connectorStatus(); st.State != wire.ConnectorStateError {
						rt.Fatalf("expected error state after real error, got %+v", st)
					}
				}
			}
		}

		// Final deconfigure must stop every spawned watchLoop even while parentCtx is live.
		if _, err := a.init(parentCtx, auditInitParams(t, dir, `{}`, ""), nil); err != nil {
			rt.Fatalf("final empty init: %v", err)
		}
		if !waitWGWithTimeout(t, a.waitWatchLoopDone, 2*time.Second) {
			rt.Fatal("watchLoop leaked at end of property sequence")
		}
	})
}
