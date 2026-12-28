package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoReactiveRefreshWithFutureExpiry(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{name: "http 401 AccessTokenExpired", status: http.StatusUnauthorized, code: "AccessTokenExpired"},
		{name: "http 401 AccessTokenInvalid", status: http.StatusUnauthorized, code: "AccessTokenInvalid"},
		{name: "http 200 AccessTokenExpired", status: http.StatusOK, code: "AccessTokenExpired"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var refreshCalls atomic.Int32
			var apiCalls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("/token/refresh", func(w http.ResponseWriter, r *http.Request) {
				refreshCalls.Add(1)
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["refresh_token"] != "rt-1" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": "InvalidParameter", "message": "wrong refresh_token"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "at-2",
					"refresh_token": "rt-2",
					"expires_in":    3600,
					"user_id":       "u1",
				})
			})
			mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
				apiCalls.Add(1)
				if r.Header.Get("Authorization") != "Bearer at-2" {
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": tc.code, "message": "token rejected"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()

			store := &tokenStore{path: filepath.Join(t.TempDir(), "t.json")}
			if err := store.saveWeb(&webTokenRecord{
				AccessToken:  "at-1",
				RefreshToken: "rt-1",
				UserID:       "u1",
				DefaultDrive: "d1",
				ExpireAt:     time.Now().Add(time.Hour),
			}); err != nil {
				t.Fatal(err)
			}
			wc := newWebClient(store)
			wc.apiBase = srv.URL
			wc.userBase = srv.URL
			wc.refreshURL = srv.URL + "/token/refresh"

			_, rec, err := wc.do(context.Background(), srv.URL+"/adrive/v3/file/list", map[string]any{})
			if err != nil {
				t.Fatalf("do() failed after server rejected locally-valid token: %v", err)
			}
			if rec == nil || rec.AccessToken != "at-2" {
				t.Fatalf("returned token = %+v, want at-2", rec)
			}
			if got := refreshCalls.Load(); got != 1 {
				t.Fatalf("refresh calls = %d, want 1", got)
			}
			if got := apiCalls.Load(); got != 2 {
				t.Fatalf("api calls = %d, want 2 (initial + retry)", got)
			}
			persisted, err := store.loadWeb()
			if err != nil {
				t.Fatal(err)
			}
			if persisted.AccessToken != "at-2" || persisted.RefreshToken != "rt-2" {
				t.Fatalf("persisted token = %+v, want at-2/rt-2", persisted)
			}
		})
	}
}

func TestResolveWorkDriveDoesNotClobberRefreshedToken(t *testing.T) {
	var refreshCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token/refresh", func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":     "at-new",
			"refresh_token":    "rt-new",
			"expires_in":       3600,
			"user_id":          "u1",
			"default_drive_id": "backup-1",
		})
	})
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-new" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "AccessTokenExpired", "message": "expired"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_id":           "u1",
			"default_drive_id":  "backup-1",
			"resource_drive_id": "resource-1",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := &tokenStore{path: filepath.Join(t.TempDir(), "t.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken:  "at-old",
		RefreshToken: "rt-old",
		UserID:       "u1",
		DefaultDrive: "backup-1",
		ExpireAt:     time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	wc.userBase = srv.URL
	wc.refreshURL = srv.URL + "/token/refresh"

	driveID, rec, err := wc.resolveWorkDrive(context.Background())
	if err != nil {
		t.Fatalf("resolveWorkDrive failed: %v", err)
	}
	if driveID != "resource-1" {
		t.Fatalf("driveID = %q, want resource-1", driveID)
	}
	if rec == nil || rec.AccessToken != "at-new" || rec.RefreshToken != "rt-new" {
		t.Fatalf("returned token = %+v, want at-new/rt-new", rec)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
	persisted, err := store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != "at-new" || persisted.RefreshToken != "rt-new" || persisted.ResourceDrive != "resource-1" {
		t.Fatalf("persisted token clobbered: got %+v, want at-new/rt-new/resource-1", persisted)
	}
}

func TestDoReactiveRefreshWithoutRefreshTokenDoesNotCallRefreshEndpoint(t *testing.T) {
	var refreshCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token/refresh", func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "AccessTokenExpired", "message": "expired"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := &tokenStore{path: filepath.Join(t.TempDir(), "t.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken:  "at-only",
		RefreshToken: "",
		DefaultDrive: "d1",
		ExpireAt:     time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	wc.userBase = srv.URL
	wc.refreshURL = srv.URL + "/token/refresh"

	_, _, err := wc.do(context.Background(), srv.URL+"/adrive/v3/file/list", map[string]any{})
	if err == nil {
		t.Fatal("expected error when refresh token is missing")
	}
	if got := refreshCalls.Load(); got != 0 {
		t.Fatalf("refresh endpoint called %d times without refresh token, want 0", got)
	}
}

func TestReactiveRefreshSingleFlightAndDrivePersistence(t *testing.T) {
	totalWaves := 0
	for seed := 0; seed < 12; seed++ {
		rng := rand.New(rand.NewSource(int64(seed*65537 + 17)))
		waves := 1 + rng.Intn(3)
		goroutines := 3 + rng.Intn(8)

		dir := t.TempDir()
		store := &tokenStore{path: filepath.Join(dir, "t.json")}
		wc := newWebClient(store)

		var gen atomic.Int32
		gen.Store(1)
		if err := store.saveWeb(&webTokenRecord{
			AccessToken:  "at-1",
			RefreshToken: "rt-1",
			UserID:       "u1",
			DefaultDrive: "backup-1",
			ExpireAt:     time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		for w := 0; w < waves; w++ {
			totalWaves++
			nextGen := gen.Load() + 1
			wantToken := fmt.Sprintf("at-%d", nextGen)
			wantRefresh := fmt.Sprintf("rt-%d", nextGen)
			rejectStatus := http.StatusUnauthorized
			if rng.Intn(2) == 0 {
				rejectStatus = http.StatusOK
			}

			var refreshHits atomic.Int32
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/token/refresh":
					refreshHits.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					<-release
					_ = json.NewEncoder(rw).Encode(map[string]any{
						"access_token":     wantToken,
						"refresh_token":    wantRefresh,
						"expires_in":       3600,
						"user_id":          "u1",
						"default_drive_id": "backup-1",
					})
				case "/v2/user/get":
					if r.Header.Get("Authorization") != "Bearer "+wantToken {
						rw.WriteHeader(rejectStatus)
						_ = json.NewEncoder(rw).Encode(map[string]any{"code": "AccessTokenExpired", "message": "revoked"})
						return
					}
					_ = json.NewEncoder(rw).Encode(map[string]any{
						"user_id":           "u1",
						"default_drive_id":  "backup-1",
						"resource_drive_id": "resource-1",
					})
				case "/adrive/v3/file/list":
					if r.Header.Get("Authorization") != "Bearer "+wantToken {
						rw.WriteHeader(rejectStatus)
						_ = json.NewEncoder(rw).Encode(map[string]any{"code": "AccessTokenInvalid", "message": "revoked"})
						return
					}
					_ = json.NewEncoder(rw).Encode(map[string]any{"items": []any{}})
				default:
					rw.WriteHeader(http.StatusNotFound)
				}
			}))
			wc.apiBase = srv.URL
			wc.userBase = srv.URL
			wc.refreshURL = srv.URL + "/token/refresh"

			var wg sync.WaitGroup
			var mu sync.Mutex
			var errs []error
			for g := 0; g < goroutines; g++ {
				useDrive := g == 0 && w == 0
				wg.Add(1)
				go func() {
					defer wg.Done()
					var err error
					if useDrive {
						var did string
						did, _, err = wc.resolveWorkDrive(context.Background())
						if err == nil && did != "resource-1" {
							err = fmt.Errorf("drive = %q, want resource-1", did)
						}
					} else {
						_, _, err = wc.do(context.Background(), srv.URL+"/adrive/v3/file/list", map[string]any{})
					}
					if err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
					}
				}()
			}
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				wg.Wait()
				srv.Close()
				t.Fatalf("seed %d wave %d: refresh was never invoked", seed, w)
			}
			close(release)
			wg.Wait()
			srv.Close()

			if len(errs) > 0 {
				t.Fatalf("seed %d wave %d: caller errors: %v", seed, w, errs)
			}
			if got := refreshHits.Load(); got != 1 {
				t.Fatalf("seed %d wave %d: refresh hits = %d, want 1", seed, w, got)
			}
			persisted, err := store.loadWeb()
			if err != nil {
				t.Fatal(err)
			}
			if persisted.AccessToken != wantToken || persisted.RefreshToken != wantRefresh {
				t.Fatalf("seed %d wave %d: persisted token = %+v, want %s/%s", seed, w, persisted, wantToken, wantRefresh)
			}
			if persisted.ResourceDrive != "resource-1" {
				t.Fatalf("seed %d wave %d: persisted ResourceDrive = %q, want resource-1", seed, w, persisted.ResourceDrive)
			}
			gen.Store(nextGen)
		}
	}
	if totalWaves < 12 {
		t.Fatalf("anti-vacuity: totalWaves=%d", totalWaves)
	}
}
