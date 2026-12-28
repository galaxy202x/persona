package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initRequest(dir, instanceURL, token string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": instanceURL})
	secrets := map[string]string{}
	if token != "" {
		secrets["api_token"] = token
	}
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   secrets,
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestInitClearingCredentialsResetsClientAndStatus(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(currentUser{ID: 7, Name: "Alex"})
	}))
	defer srv.Close()

	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initRequest(dir, srv.URL, "secret-tok-1"), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("configured status = %v, want ok", got)
	}

	// Clearing both URL and token must revoke the previous client and token.
	if _, err := a.init(context.Background(), initRequest(dir, "", ""), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("status after clearing config = %v, want not_configured", got)
	}
	if _, err := a.callTool(context.Background(), "openproject_projects", []byte(`{}`)); err == nil {
		t.Fatal("callTool succeeded after credentials were cleared")
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("old server received %d requests after credentials were cleared", got)
	}
}

func TestInitResetsStaleStatusAndFencesInFlightErrors(t *testing.T) {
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
		switch {
		case r.URL.Path == "/api/v3/projects":
			_ = json.NewEncoder(w).Encode(collection[project]{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer newSrv.Close()

	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initRequest(dir, oldSrv.URL, "bad-tok"), nil); err != nil {
		t.Fatal(err)
	}

	// Launch an in-flight call on the old client that will fail with 401 after re-init.
	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(context.Background(), "openproject_projects", []byte(`{}`))
		done <- err
	}()
	<-oldEntered

	// Re-init with a new working instance while the old call is still in flight.
	if _, err := a.init(context.Background(), initRequest(dir, newSrv.URL, "good-tok"), nil); err != nil {
		close(releaseOld)
		t.Fatal(err)
	}
	close(releaseOld)
	if err := <-done; err == nil {
		t.Fatal("expected old 401 call to return an error")
	}

	// The stale 401 from the old client must not poison the new client's status.
	st := a.status()
	if st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale error poisoned re-initialized status: %+v", st)
	}

	// A canceled request on the active client must not mark the connector broken.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = a.callTool(ctx, "openproject_projects", []byte(`{}`))
	st = a.status()
	if st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("canceled request poisoned status: %+v", st)
	}
}

func TestDoActionUnconfiguredDoesNotPoisonReceiptStore(t *testing.T) {
	f := newFakeOpenProject(t)
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initRequest(dir, "", ""), nil); err != nil {
		t.Fatal(err)
	}

	args := []byte(`{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"Fix receipt fence"}`)
	if _, err := a.doAction(context.Background(), "req-unconf-1", "openproject_create_work_package", args); err == nil {
		t.Fatal("expected error while unconfigured")
	}

	// Now configure the app; the same request_id must succeed rather than being
	// stuck as an unknown pending receipt.
	if _, err := a.init(context.Background(), initRequest(dir, f.srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}
	out, err := a.doAction(context.Background(), "req-unconf-1", "openproject_create_work_package", args)
	if err != nil {
		t.Fatalf("retry with same request_id after configuring failed: %v", err)
	}
	if !strings.Contains(out["text"].(string), "Fix receipt fence") {
		t.Fatalf("unexpected output: %+v", out)
	}
}

func TestConcurrentInitAndOperationsRaceFree(t *testing.T) {
	f1 := newFakeOpenProject(t)
	f2 := newFakeOpenProject(t)
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initRequest(dir, f1.srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writer goroutine repeatedly re-initializing between two valid instances.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			url := f1.srv.URL
			if i%2 == 1 {
				url = f2.srv.URL
			}
			_, _ = a.init(context.Background(), initRequest(dir, url, testToken), nil)
		}
		close(stop)
	}()

	// Concurrent readers exercising callTool, render, and status.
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
					_, _ = a.callTool(context.Background(), "openproject_work_packages", []byte(`{}`))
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
