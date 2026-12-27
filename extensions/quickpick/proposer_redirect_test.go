package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHubSessionClientDoesNotFollowRedirects pins the redirect credential
// gate: the bearer token must never be carried onto a redirect target, so the
// client is configured with ext.NoRedirectCheck and a 3xx response is not
// followed.
func TestHubSessionClientDoesNotFollowRedirects(t *testing.T) {
	c := newHubSessionClient("https://hub.example", "secret")
	if c == nil || c.client == nil {
		t.Fatal("hub session client was not constructed")
	}
	if c.client.CheckRedirect == nil {
		t.Fatal("client must install a CheckRedirect policy")
	}
	err := c.client.CheckRedirect(&http.Request{}, []*http.Request{{}})
	if !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	followed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q, want Bearer secret", got)
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
		followed = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[{"session_id":"s"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c = newHubSessionClient(srv.URL, "secret")
	if _, err := c.Session(context.Background(), "m", "s"); err == nil {
		t.Fatal("Session must fail when the server answers with a redirect that is not followed")
	}
	if followed {
		t.Fatal("the redirect target was reached; the bearer token client must not follow redirects")
	}
}
