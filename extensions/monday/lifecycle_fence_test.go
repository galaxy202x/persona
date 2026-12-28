package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initParamsWithToken(dir, token string) *ext.Init {
	secrets := map[string]string{}
	if token != "" {
		secrets["api_token"] = token
	}
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   secrets,
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestReplaySucceedsWithoutBoardPreflightWhenOffline(t *testing.T) {
	f := newFakeMonday(t)
	a := f.app()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	args := []byte(`{"board_id":7,"name":"Offline replay check"}`)
	first, err := a.doAction(context.Background(), "req-offline-1", "monday_create_item", args)
	if err != nil {
		t.Fatal(err)
	}

	// Shut down the upstream server to simulate offline / removed board.
	f.srv.Close()

	second, err := a.doAction(context.Background(), "req-offline-1", "monday_create_item", args)
	if err != nil {
		t.Fatalf("replay of completed request failed when server was unreachable: %v", err)
	}
	if second["text"] != first["text"] {
		t.Fatalf("replayed text = %q, want %q", second["text"], first["text"])
	}

	// Mismatched arguments for the same request_id must still be rejected as a
	// receipt mismatch rather than a transport error.
	_, err = a.doAction(context.Background(), "req-offline-1", "monday_create_item", []byte(`{"board_id":7,"name":"Different"}`))
	if err == nil || !strings.Contains(err.Error(), "different monday parameters") {
		t.Fatalf("mismatch error = %v, want receipt mismatch", err)
	}
}

func TestStaleClientErrorAndCancellationDoNotPoisonStatus(t *testing.T) {
	oldEntered := make(chan struct{}, 1)
	releaseOld := make(chan struct{})
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case oldEntered <- struct{}{}:
		default:
		}
		<-releaseOld
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"boards": []any{}}})
	}))
	defer newSrv.Close()

	a := newApp()
	a.client = newClient(oldSrv.URL, "bad-tok")

	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(context.Background(), "monday_boards", []byte(`{}`))
		done <- err
	}()
	<-oldEntered

	// Swap in a fresh client via init while the old call is still in flight.
	dir := t.TempDir()
	if _, err := a.init(context.Background(), initParamsWithToken(dir, "good-tok"), nil); err != nil {
		close(releaseOld)
		t.Fatal(err)
	}
	// Point the newly installed client at our local test server under the lock.
	a.mu.Lock()
	a.client = newClient(newSrv.URL, "good-tok")
	a.mu.Unlock()

	close(releaseOld)
	if err := <-done; err == nil {
		t.Fatal("expected old 401 call to fail")
	}

	st := a.status()
	if st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale 401 poisoned new client status: %+v", st)
	}

	// A canceled request on the active client must not mark status as error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = a.callTool(ctx, "monday_boards", []byte(`{}`))
	st = a.status()
	if st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("canceled request poisoned status: %+v", st)
	}
}

func TestConcurrentInitAndReadsRaceFree(t *testing.T) {
	f := newFakeMonday(t)
	dir := t.TempDir()
	a := f.app()

	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			if i%2 == 0 {
				_, _ = a.init(context.Background(), initParamsWithToken(dir, ""), nil)
			} else {
				a.mu.Lock()
				a.client = newClient(f.srv.URL, testToken)
				a.mu.Unlock()
			}
		}
		close(stop)
	}()

	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				switch id % 3 {
				case 0:
					_, _ = a.callTool(context.Background(), "monday_boards", []byte(`{}`))
				case 1:
					_, _ = a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				default:
					_ = a.status()
				}
			}
		}(g)
	}
	wg.Wait()
}
