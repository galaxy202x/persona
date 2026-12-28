package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestResolveWorkDriveDoesNotApplyOldAccountResourceDrive(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "at-a", RefreshToken: "rt-a", UserID: "user-a",
		DefaultDrive: "drive-a", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/user/get" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enteredOnce.Do(func() { close(entered) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_id": "user-a", "resource_drive_id": "drive-a-resource",
		})
	}))
	defer func() {
		unblock()
		srv.Close()
	}()

	c := newWebClient(store)
	c.apiBase = srv.URL
	c.userBase = srv.URL
	c.refreshURL = srv.URL + "/token/refresh"

	type result struct {
		drive string
		rec   *webTokenRecord
		err   error
	}
	done := make(chan result, 1)
	go func() {
		drive, rec, err := c.resolveWorkDrive(context.Background())
		done <- result{drive: drive, rec: rec, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("user info discovery never entered")
	}

	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "at-b", RefreshToken: "rt-b", UserID: "user-b",
		DefaultDrive: "drive-b", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	unblock()
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.drive != "drive-b" {
		t.Fatalf("resolveWorkDrive returned drive=%q for new account; want drive-b", res.drive)
	}
	persisted, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != "at-b" || persisted.UserID != "user-b" {
		t.Fatalf("persisted token=%+v want new account token", persisted)
	}
	if persisted.ResourceDrive != "" {
		t.Fatalf("old account resource drive leaked into new token: %q", persisted.ResourceDrive)
	}
}
