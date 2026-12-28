package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRedirectIsRefusedAndNotFollowed(t *testing.T) {
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
	}))
	t.Cleanup(target.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	c := newClient(source.URL, "reader", "pass")
	_, err := c.actionToken(context.Background())
	if !errors.Is(err, errRedirect) {
		t.Fatalf("redirect error = %v, want errRedirect", err)
	}
	if targetCalls.Load() != 0 {
		t.Fatalf("redirect target was called %d times", targetCalls.Load())
	}
}

func TestWriteRejectsJSONErrorBodyOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
		case "/reader/api/0/token":
			_, _ = w.Write([]byte("abcdef0123456789abcdef0123456789\n"))
		case "/reader/api/0/edit-tag":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"error":"denied by upstream"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, "reader", "pass")
	err := c.markRead(context.Background(), itemID)
	if err == nil {
		t.Fatal("a JSON error body on the write endpoint was treated as success")
	}
}

func TestWriteAcceptsOKBody(t *testing.T) {
	f := newFakeFreshRSS(t)
	if err := f.app().client.markRead(context.Background(), itemID); err != nil {
		t.Fatalf("OK write rejected: %v", err)
	}
}

func TestReadFailsClosedOnEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "reader", "pass")
	if _, err := c.articles(context.Background(), "unread", ""); err == nil {
		t.Fatal("empty 200 read body accepted")
	}
}

func TestResponseBodyIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(make([]byte, maxResponseBody+1))
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "reader", "pass")
	_, err := c.actionToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized body error = %v", err)
	}
}

func TestInstanceURLRejectsControlAndWhitespacePath(t *testing.T) {
	for _, raw := range []string{
		"https://good.example.com/a b",
		"https://good.example.com/%0d%0a",
		"https://good.example.com/a\tb",
	} {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("accepted URL with control/whitespace path: %q", raw)
		}
	}
}

func TestLoginRedirectRateLimitAndCancelPreservation(t *testing.T) {
	t.Run("login 3xx returns errRedirect without following", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
		}))
		t.Cleanup(target.Close)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, "reader", "pass")
		_, err := c.articles(t.Context(), "unread", "")
		if !errors.Is(err, errRedirect) {
			t.Fatalf("login redirect err = %v, want errRedirect", err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target called %d times", targetHits.Load())
		}
	})

	t.Run("login 429 returns errRateLimited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, "reader", "pass")
		_, err := c.articles(t.Context(), "unread", "")
		if !errors.Is(err, errRateLimited) {
			t.Fatalf("login 429 err = %v, want errRateLimited", err)
		}
	})

	t.Run("canceled login and authenticated read preserve context.Canceled and do not poison status", func(t *testing.T) {
		f := newFakeFreshRSS(t)
		a := f.app()

		// Prime healthy state and cached auth token.
		if _, err := a.callTool(t.Context(), "freshrss_subscriptions", nil); err != nil {
			t.Fatalf("initial call failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("initial status = %v, want ok", st)
		}

		// Canceled authenticated read (doBytesWithAuth path).
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(ctx, "freshrss_subscriptions", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled authenticated read err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("canceled read poisoned status: %v", st)
		}

		// Canceled login path (no cached auth token).
		a.api().invalidateAuth(a.api().auth)
		_, err = a.callTool(ctx, "freshrss_subscriptions", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled login err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("canceled login poisoned status: %v", st)
		}
	})
}
