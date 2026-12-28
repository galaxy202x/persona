package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func nextcloudInitReq(dir, rawURL, user, pass string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": rawURL})
	secrets := map[string]string{}
	if user != "" {
		secrets["username"] = user
	}
	if pass != "" {
		secrets["app_password"] = pass
	}
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   secrets,
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestInitWithNilHubDoesNotPanicOnActionCommit(t *testing.T) {
	f := newFakeNextcloud(t)
	a := newApp()
	if _, err := a.init(context.Background(), nextcloudInitReq(t.TempDir(), f.srv.URL, testUsername, testPassword), nil); err != nil {
		t.Fatal(err)
	}
	_, hub, _ := a.snapshot()
	if hub != nil {
		t.Fatalf("nil *ext.Hub stored as non-nil interface (%T)", hub)
	}
	args := []byte(`{"path":"Notes/new-note.md","text":"Verify nil hub does not panic on commit."}`)
	res, err := a.doAction(context.Background(), "req-nil-hub-1", "nextcloud_create_note", args)
	if err != nil {
		t.Fatalf("doAction failed: %v", err)
	}
	if res.Text == "" {
		t.Fatal("expected non-empty result text")
	}
}

func TestFailedInitClearsPreviousCredentials(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"></d:multistatus>`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), nextcloudInitReq(dir, srv.URL, testUsername, testPassword), nil); err != nil {
		t.Fatal(err)
	}

	// Re-init with an invalid non-HTTPS remote URL must fail AND revoke the prior client.
	if _, err := a.init(context.Background(), nextcloudInitReq(dir, "http://remote.example.com", testUsername, testPassword), nil); err == nil {
		t.Fatal("expected error for non-HTTPS remote URL")
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("status after failed init = %+v, want not_configured", st)
	}
	if _, err := a.callTool(context.Background(), "nextcloud_search", []byte(`{"query":"reading"}`)); err == nil {
		t.Fatal("callTool succeeded using stale credentials after failed init")
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("old server received %d requests after failed init", got)
	}
}

func TestInFlightSearchErrorDoesNotPoisonReinitializedClient(t *testing.T) {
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
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"></d:multistatus>`))
	}))
	defer newSrv.Close()

	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), nextcloudInitReq(dir, oldSrv.URL, testUsername, "bad-pass"), nil); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(context.Background(), "nextcloud_search", []byte(`{"query":"notes"}`))
		done <- err
	}()
	<-oldEntered

	if _, err := a.init(context.Background(), nextcloudInitReq(dir, newSrv.URL, testUsername, testPassword), nil); err != nil {
		close(releaseOld)
		t.Fatal(err)
	}
	close(releaseOld)
	if err := <-done; err == nil {
		t.Fatal("expected stale 401 call to fail")
	}

	st := a.status()
	if st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale search error poisoned re-initialized client status: %+v", st)
	}
}
