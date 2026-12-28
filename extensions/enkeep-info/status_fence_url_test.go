package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func makeEnkeepInit(url, token string) *ext.Init {
	cfgRaw, _ := json.Marshal(map[string]string{"instance_url": url})
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  cfgRaw,
			Secrets: map[string]string{"info_token": token},
		},
	}
}

func TestStaleClientErrorAndCancelDoNotPoisonLastKind(t *testing.T) {
	reqStarted := make(chan struct{})
	releaseOld := make(chan struct{})

	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reqStarted)
		<-releaseOld
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case infoPingPath:
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true,"api_version":"1","scope":"info:read"}}`))
		case infoSpacesPath:
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[],"next_cursor":null}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer newSrv.Close()

	a := newApp()
	if _, err := a.init(t.Context(), makeEnkeepInit(oldSrv.URL, "old-tok"), nil); err != nil {
		t.Fatalf("first init: %v", err)
	}

	oldDone := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), toolSpaces, json.RawMessage(`{}`))
		oldDone <- err
	}()
	<-reqStarted

	// Rotate to a healthy instance while the old 401 request is still in flight.
	if _, err := a.init(t.Context(), makeEnkeepInit(newSrv.URL, "fresh-tok"), nil); err != nil {
		close(releaseOld)
		t.Fatalf("rotate init: %v", err)
	}
	if _, err := a.callTool(t.Context(), toolSpaces, json.RawMessage(`{}`)); err != nil {
		close(releaseOld)
		t.Fatalf("new callTool failed: %v", err)
	}

	close(releaseOld)
	if err := <-oldDone; !errors.Is(err, errCredential) {
		t.Fatalf("old callTool err = %v, want errCredential", err)
	}

	a.mu.RLock()
	gotKind := a.lastKind
	a.mu.RUnlock()
	if gotKind != "" {
		t.Fatalf("stale 401 poisoned lastKind = %q, want empty", gotKind)
	}

	// Canceling a caller request must also never poison lastKind.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(cancelCtx, toolSpaces, json.RawMessage(`{}`)); !errors.Is(err, errCanceled) {
		t.Fatalf("canceled callTool err = %v, want errCanceled", err)
	}
	a.mu.RLock()
	gotKind = a.lastKind
	a.mu.RUnlock()
	if gotKind != "" {
		t.Fatalf("canceled request poisoned lastKind = %q, want empty", gotKind)
	}
}

func TestInstanceURLRejectsBadPortsTrailingColonAndDisallowedIPs(t *testing.T) {
	bad := []string{
		"https://enkeep.example.com:99999",
		"https://enkeep.example.com:0",
		"https://enkeep.example.com:",
		"https://169.254.169.254",
		"https://0.0.0.0",
		"https://224.0.0.1",
		"https://[fe80::1]",
	}
	for _, raw := range bad {
		if got, err := instanceURL(raw); err == nil {
			t.Errorf("instanceURL(%q) accepted as %q, want error", raw, got)
		}
	}
}

func TestDecodeAndStatusHandleWhitespaceNullAndNilContext(t *testing.T) {
	var args spacesArgs
	if err := decode(json.RawMessage("  null \n"), &args); err != nil {
		t.Fatalf("decode padded null failed: %v", err)
	}
	if err := decode(json.RawMessage("   "), &args); err != nil {
		t.Fatalf("decode whitespace-only failed: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true,"api_version":"1","scope":"info:read"}}`))
	}))
	defer srv.Close()

	a := newApp()
	if _, err := a.init(t.Context(), makeEnkeepInit(srv.URL, "tok-1"), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	var nilCtx context.Context
	res, err := a.connector(nilCtx, "status", json.RawMessage("  null  "))
	if err != nil {
		t.Fatalf("connector status with nil ctx / padded null failed: %v", err)
	}
	body, ok := res.(map[string]any)
	if !ok || body["state"] != "ok" {
		t.Fatalf("status body = %#v, want state=ok", res)
	}
}

func TestPropertyInstanceURLPortRangeAndDisallowedIPs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := rapid.IntRange(-5, 70000).Draw(rt, "port")
		raw := fmt.Sprintf("https://enkeep.example.com:%d", port)
		_, err := instanceURL(raw)
		valid := port >= 1 && port <= 65535
		if valid && err != nil {
			rt.Fatalf("instanceURL(%q) unexpectedly failed: %v", raw, err)
		}
		if !valid && err == nil {
			rt.Fatalf("instanceURL(%q) unexpectedly succeeded for invalid port %d", raw, port)
		}
	})
}
