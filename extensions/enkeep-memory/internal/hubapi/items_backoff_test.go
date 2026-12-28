package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestOwnershipBackoffPersistsAndRechecks(t *testing.T) {
	for _, trigger := range []string{"deadline", "source changed", "root changed"} {
		t.Run(trigger, func(t *testing.T) {
			dir := t.TempDir()
			var reads atomic.Int32
			var recovered atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if !recovered.Load() {
					w.WriteHeader(http.StatusConflict)
					fmt.Fprint(w, `{"code":"bad_request","error":"请通过所属对话打开这条消息"}`)
					return
				}
				fmt.Fprint(w, `{"items":[{"seq":5,"kind":"text","role":"user","text":"A recovered message."}]}`)
			}))
			defer srv.Close()
			now := time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC)
			open := func() *HTTP {
				b := OpenItemsBackoff(dir, t.Logf)
				b.now = func() time.Time { return now }
				return &HTTP{Base: srv.URL, Client: srv.Client(), ItemsBackoff: b}
			}
			ctx := context.Background()
			session := "old-address"
			h := open()
			origin := ItemsOrigin{Manager: "manager", SourceKind: "runtime"}
			q := ItemsQuery{Fold: true}
			_, err := h.ItemsPaged(WithItemsOrigin(ctx, origin), "machine", session, q)
			if reason, permanent := ItemsFailure(err); reason != "private_segment" || !permanent || errors.Is(err, ErrItemsDeferred) {
				t.Fatalf("first refusal = %v (%q, %t)", err, reason, permanent)
			}
			now = now.Add(ownershipRetry - time.Minute)
			h = open()
			_, err = h.Items(ctx, "machine", session, ItemsQuery{From: 1, Through: 7})
			if !errors.Is(err, ErrItemsDeferred) || reads.Load() != 1 {
				t.Fatalf("persisted refusal got %v after %d requests", err, reads.Load())
			}
			recovered.Store(true)
			switch trigger {
			case "deadline":
				now = now.Add(time.Minute)
			case "source changed":
				origin.SourceKind = "interactive"
			case "root changed":
				session = "public-root"
			}
			p, err := h.ItemsPaged(WithItemsOrigin(ctx, origin), "machine", session, q)
			if err != nil || len(p.Items) != 1 || reads.Load() != 2 {
				t.Fatalf("recovered read = %+v, %v after %d requests", p, err, reads.Load())
			}
			if trigger != "root changed" {
				h = open()
				if _, err := h.Items(ctx, "machine", session, ItemsQuery{}); err != nil {
					t.Fatalf("success left a persisted refusal: %v", err)
				}
			}
		})
	}
}

func TestItemsBackoffDoesNotDeferTransientConflicts(t *testing.T) {
	for _, code := range []string{"runtime_away", "identity_conflict", "bad_request"} {
		t.Run(code, func(t *testing.T) {
			var reads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				w.WriteHeader(http.StatusConflict)
				fmt.Fprintf(w, `{"code":%q,"error":"Temporary failure."}`, code)
			}))
			defer srv.Close()
			h := &HTTP{Base: srv.URL, Client: srv.Client(), ItemsBackoff: OpenItemsBackoff(t.TempDir(), t.Logf)}
			for range 2 {
				if _, err := h.Items(context.Background(), "machine", "session", ItemsQuery{}); err == nil || errors.Is(err, ErrItemsDeferred) {
					t.Fatalf("transient 409 got %v", err)
				}
			}
			if reads.Load() != 2 {
				t.Fatalf("items requested %d times, want 2", reads.Load())
			}
		})
	}
}
