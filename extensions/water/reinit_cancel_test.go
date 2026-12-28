package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestTickCanceledNotifyDoesNotPoisonReasonOrClobberState(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "water.json")
	cfg := defaults()
	a, err := openApp(path, cfg, newHub(srv.URL, "tok", []string{"notify"}), now, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return now }
	// Simulate attempt 2 already consumed so this call is attempt 3.
	a.s.Pending = &pending{
		At:       now.Add(-time.Minute),
		Notice:   notification(cfg, a.s, now),
		Attempts: 2,
		RetryAt:  now,
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		done <- a.tick(ctx, now)
	}()

	<-started
	cancel()

	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("tick err = %v, want context.Canceled", err)
	}
	if a.s.Reason != "" {
		t.Fatalf("canceled notify poisoned state.Reason = %q, want empty", a.s.Reason)
	}
	if !a.s.LastReminder.IsZero() {
		t.Fatalf("canceled notify advanced LastReminder = %v, want zero", a.s.LastReminder)
	}
}

func TestReinitDrainsPreviousAppBeforeOpeningNewStore(t *testing.T) {
	var inNotify atomic.Bool
	notifyStarted := make(chan struct{}, 4)
	releaseNotify := make(chan struct{})
	var notifyCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/notify" {
			notifyCount.Add(1)
			inNotify.Store(true)
			defer inNotify.Store(false)
			select {
			case notifyStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-releaseNotify:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"sent":true}`))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"enabled":false}`))
	}))
	defer srv.Close()
	defer close(releaseNotify)

	dir := t.TempDir()
	prog := program()
	cfgJSON, _ := json.Marshal(map[string]any{
		"goal_ml":          2000,
		"cup_ml":           250,
		"remind":           true,
		"start":            "00:00",
		"end":              "23:59",
		"interval_minutes": 15,
		"weekends":         true,
	})
	makeInit := func() *ext.Init {
		return &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:    cfgJSON,
				Extension: &wire.ExtensionInfo{DataDir: dir},
				Hub: wire.HubInfo{
					URL:      srv.URL,
					Token:    "tok",
					Scopes:   []string{"notify"},
					Timezone: "UTC",
				},
			},
		}
	}

	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	if _, err := prog.Init(ctx1, makeInit(), nil); err != nil {
		t.Fatalf("first Init: %v", err)
	}

	// Wait until the first app's background run goroutine enters /api/v1/notify (1s initial timer).
	select {
	case <-notifyStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first app run loop did not start notify")
	}

	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	if _, err := prog.Init(ctx2, makeInit(), nil); err != nil {
		t.Fatalf("second Init: %v", err)
	}

	// By the time second Init returns, the first run goroutine must have exited and
	// must NOT have written reasonUnreachable to water.json.
	st, err := load(filepath.Join(dir, "water.json"), time.Now(), "UTC")
	if err != nil {
		t.Fatalf("load after re-init: %v", err)
	}
	if st.Reason != "" {
		t.Fatalf("stale state.Reason = %q after re-init, want empty", st.Reason)
	}

	// Log a drink immediately after re-init and verify it stays persisted on disk.
	res, err := prog.UI["water"].Action(t.Context(), &ext.UIRequest{
		UIParams: wire.UIParams{Action: "drink", TZ: "UTC"},
	})
	if err != nil || res == nil {
		t.Fatalf("drink action after re-init: res=%v err=%v", res, err)
	}
	stAfter, err := load(filepath.Join(dir, "water.json"), time.Now(), "UTC")
	if err != nil {
		t.Fatalf("load after drink: %v", err)
	}
	if len(stAfter.Records) != 1 || stAfter.Records[0].ML != 250 {
		t.Fatalf("drink record lost after re-init: %+v", stAfter.Records)
	}
}

func TestProgramInitNilParamsAndNilRequestsDoNotPanic(t *testing.T) {
	prog := program()
	if _, err := prog.Init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected error for nil *ext.Init")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Hub:       wire.HubInfo{Timezone: "UTC"},
		},
	}, nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := prog.UI["water"].Render(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil UIRequest in render")
	}
	if _, err := prog.UI["water"].Action(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil UIRequest in action")
	}
	if _, err := prog.UI["water-today"].Render(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil UIRequest in renderWidget")
	}
	if _, err := prog.Shortcuts["log_water"](t.Context(), nil); err == nil {
		t.Fatal("expected error for nil ShortcutRequest")
	}
}

func TestPropertyTickCancelPreservesStateAcrossAttempts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		priorAttempts := rapid.IntRange(0, 2).Draw(rt, "priorAttempts")
		existingDrinks := rapid.IntRange(0, 3).Draw(rt, "existingDrinks")

		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)

		now := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
		path := filepath.Join(t.TempDir(), "water.json")
		cfg := defaults()
		a, err := openApp(path, cfg, newHub(srv.URL, "tok", []string{"notify"}), now, "UTC")
		if err != nil {
			rt.Fatal(err)
		}
		a.now = func() time.Time { return now }
		for i := 0; i < existingDrinks; i++ {
			logDrink(&a.s, now.Add(-time.Duration(i+1)*time.Hour), 200)
		}
		if priorAttempts > 0 {
			a.s.Pending = &pending{
				At:       now.Add(-time.Minute),
				Notice:   notification(cfg, a.s, now),
				Attempts: priorAttempts,
				RetryAt:  now,
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			errCh <- a.tick(ctx, now)
		}()
		<-started
		cancel()

		if err := <-errCh; !errors.Is(err, context.Canceled) {
			rt.Fatalf("got err=%v, want context.Canceled", err)
		}
		if a.s.Reason != "" {
			rt.Fatalf("cancel poisoned Reason=%q", a.s.Reason)
		}
		if len(a.s.Records) != existingDrinks {
			rt.Fatalf("records count = %d, want %d", len(a.s.Records), existingDrinks)
		}
	})
}
