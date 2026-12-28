package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func macroInitReq(dir string, rawCfg string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(rawCfg),
		Extension: &wire.ExtensionInfo{DataDir: dir},
		Hub:       wire.HubInfo{Timezone: "Asia/Shanghai"},
	}}
}

func TestInitCancelsPreviousSyncLoopOnReinitAndReset(t *testing.T) {
	var seq atomic.Int32
	started := make(chan int32, 8)
	canceled := make(chan int32, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := seq.Add(1)
		select {
		case started <- id:
		default:
		}
		<-r.Context().Done()
		select {
		case canceled <- id:
		default:
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	a := newApp()
	a.fetcher = &Fetcher{
		Client:         srv.Client(),
		WSCNBaseURL:    srv.URL + "/wscn",
		FaireconomyURL: srv.URL + "/ff",
		FedRSSURL:      srv.URL + "/fed",
		YahooBaseURL:   srv.URL + "/yahoo",
		UserAgent:      "syncloop-lifecycle-test",
	}

	cfgJSON := `{"enable_faireconomy_fallback":false,"enable_fed_rss":false}`
	if _, err := a.init(ctx, macroInitReq(dir, cfgJSON), nil); err != nil {
		t.Fatal(err)
	}

	// Wait for loop 1 to start its first sync request.
	var firstID int32
	select {
	case firstID = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first syncLoop never started a sync request")
	}

	// Re-initializing with updated settings must cancel loop 1 immediately so
	// repeated settings saves do not leak concurrent polling goroutines.
	if _, err := a.init(ctx, macroInitReq(dir, cfgJSON), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-canceled:
		if got != firstID {
			t.Fatalf("canceled request %d, want %d", got, firstID)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("previous syncLoop was not canceled on re-init (goroutine leak)")
	}

	// Wait for loop 2 to start its sync request.
	var secondID int32
	select {
	case secondID = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("second syncLoop never started a sync request")
	}

	// A failed re-init (calling resetRuntime) must also stop loop 2 immediately.
	if _, err := a.init(ctx, macroInitReq(dir, `{invalid-json`), nil); err == nil {
		t.Fatal("expected error for malformed config")
	}
	select {
	case got := <-canceled:
		if got != secondID {
			t.Fatalf("canceled request %d, want %d", got, secondID)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("active syncLoop was not canceled on failed re-init / resetRuntime")
	}
}

func TestConcurrentInitAndSyncNowRaceFree(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":20000,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	a := newApp()
	a.disableAuto = true
	a.fetcher = &Fetcher{
		Client:         srv.Client(),
		WSCNBaseURL:    srv.URL + "/wscn",
		FaireconomyURL: srv.URL + "/ff",
		FedRSSURL:      srv.URL + "/fed",
		YahooBaseURL:   srv.URL + "/yahoo",
		UserAgent:      "race-test",
	}
	cfgJSON := `{"enable_faireconomy_fallback":false,"enable_fed_rss":false}`

	var wg sync.WaitGroup
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if id == 0 {
					_, _ = a.init(ctx, macroInitReq(dir, cfgJSON), nil)
				} else {
					a.syncNow(ctx)
				}
			}
		}(g)
	}
	wg.Wait()
}
