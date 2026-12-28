package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func makeReadeckInit(t *testing.T, instanceURL, token, dataDir string) *ext.Init {
	t.Helper()
	var rawCfg json.RawMessage
	if instanceURL != "" {
		b, err := json.Marshal(map[string]string{"instance_url": instanceURL})
		if err != nil {
			t.Fatal(err)
		}
		rawCfg = b
	}
	secrets := map[string]string{}
	if token != "" {
		secrets["api_token"] = token
	}
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Config:    rawCfg,
			Extension: &wire.ExtensionInfo{DataDir: dataDir},
			Secrets:   secrets,
		},
	}
}

func TestInitNilHubDoesNotPanicOnAction(t *testing.T) {
	f := newFakeReadeck(t)
	a := newApp()
	if _, err := a.init(t.Context(), makeReadeckInit(t, f.srv.URL, testToken, t.TempDir()), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	raw, _ := json.Marshal(saveArgs{URL: "https://example.com/article", Title: "Example"})
	out, err := a.doAction(t.Context(), "req-nil-hub", "readeck_save_bookmark", raw)
	if err != nil {
		t.Fatalf("doAction with nil hub: %v", err)
	}
	if out["text"] == "" {
		t.Fatalf("expected action result text, got %+v", out)
	}
}

func TestInitClearCredentialsResetsClientAndStatus(t *testing.T) {
	f := newFakeReadeck(t)
	a := newApp()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), makeReadeckInit(t, f.srv.URL, testToken, dir), nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}
	if _, err := a.callTool(t.Context(), "readeck_bookmarks", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("initial callTool: %v", err)
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("state before clear = %v, want ok", got)
	}

	// Clearing both instance_url and api_token must revoke the old client.
	if _, err := a.init(t.Context(), makeReadeckInit(t, "", "", dir), nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state after clear = %v, want not_configured", got)
	}
	if _, err := a.callTool(t.Context(), "readeck_bookmarks", json.RawMessage(`{}`)); err == nil {
		t.Fatal("callTool succeeded after credentials were cleared")
	}
}

func TestStaleClientErrorFencedAcrossReinitAndConcurrentRace(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer oldSrv.Close()

	newFake := newFakeReadeck(t)
	a := newApp()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), makeReadeckInit(t, oldSrv.URL, "old-token", dir), nil); err != nil {
		t.Fatalf("old init: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = a.callTool(context.Background(), "readeck_bookmarks", json.RawMessage(`{}`))
	}()
	<-started

	// Rotate credentials while the old request is still in flight.
	if _, err := a.init(t.Context(), makeReadeckInit(t, newFake.srv.URL, testToken, dir), nil); err != nil {
		t.Fatalf("new init: %v", err)
	}
	close(release)
	wg.Wait()

	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale 401 polluted new client status: %+v", st)
	}

	// Canceled caller context must not mark the healthy client as errored.
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = a.callTool(cctx, "readeck_bookmarks", json.RawMessage(`{}`))
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("context.Canceled polluted status: %+v", st)
	}
}
