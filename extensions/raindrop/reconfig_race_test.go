package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestListCollectionsDoesNotPoisonCacheAfterCredentialRotation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/collections":
			close(started)
			<-release
			fmt.Fprint(w, `{"result":true,"items":[{"_id":101,"title":"Old Account"}]}`)
		case "/rest/v1/collections/childrens":
			fmt.Fprint(w, `{"result":true,"items":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/collections":
			fmt.Fprint(w, `{"result":true,"items":[{"_id":202,"title":"New Account"}]}`)
		case "/rest/v1/collections/childrens":
			fmt.Fprint(w, `{"result":true,"items":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer newSrv.Close()

	a := &app{api: newAPIClient(oldSrv.URL, "old-token"), receipts: newSaveStore("")}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = a.listCollections(context.Background())
	}()
	<-started

	// Rotate credentials (as init does) while the old collection fetch is in flight.
	a.mu.Lock()
	a.api = newAPIClient(newSrv.URL, "new-token")
	a.cols, a.colsAt = nil, time.Time{}
	a.mu.Unlock()

	close(release)
	wg.Wait()

	// The new account must see its own collections, never the old account's.
	got, err := a.listCollections(t.Context())
	if err != nil {
		t.Fatalf("new account listCollections: %v", err)
	}
	if len(got) != 1 || got[0].ID != 202 || got[0].Title != "New Account" {
		t.Fatalf("stale collections poisoned new account cache: %+v", got)
	}
}

func TestRenderAndInitConcurrentDefaultIDRaceFree(t *testing.T) {
	a := newApp()
	dir := t.TempDir()
	initParams := func(col string) *ext.Init {
		cfg, _ := json.Marshal(map[string]string{"default_collection": col})
		return &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol:  ext.Protocol,
				Config:    cfg,
				Extension: &wire.ExtensionInfo{DataDir: dir},
			},
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 20 {
			col := "0"
			if i%2 == 1 {
				col = "-1"
			}
			_, _ = a.init(t.Context(), initParams(col), nil)
		}
	}()
	go func() {
		defer wg.Done()
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		for range 20 {
			_, _ = a.render(t.Context(), req)
		}
	}()
	wg.Wait()
}
