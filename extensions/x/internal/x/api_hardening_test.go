package x

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{}}`))
		chunk := strings.Repeat(" ", 64*1024)
		for range 257 { // 257 * 64 KiB > 16 MiB
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer srv.Close()

	c := &client{
		base:   srv.URL,
		http:   srv.Client(),
		now:    time.Now,
		limits: map[string]limit{},
	}
	var out map[string]any
	err := c.get(t.Context(), Keys{
		APIKey: "ck", APISecret: "cs", AccessToken: "at", AccessTokenSecret: "as",
	}, "/2/users/me", nil, &out)
	if err == nil {
		t.Fatal("client silently accepted oversized >16 MiB response")
	}
}

func TestEndpointNormalizesUsernameRateLimitBucket(t *testing.T) {
	if got, want := endpoint("/2/users/by/username/alice"), endpoint("/2/users/by/username/bob"); got != want {
		t.Fatalf("different handles mapped to distinct buckets: %q vs %q", got, want)
	}
	if got, want := endpoint("/2/users/by/username/alice"), endpoint("/2/users/by/username/12345"); got != want {
		t.Fatalf("numeric handle mapped to distinct bucket: %q vs %q", got, want)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.Header().Set("x-rate-limit-remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"title":"Too Many Requests"}`))
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"id":"2","username":"bob","name":"Bob"}}`)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cl := &client{
		base:   srv.URL,
		http:   srv.Client(),
		now:    func() time.Time { return now },
		limits: map[string]limit{},
	}
	k := Keys{AuthMode: "bearer", BearerToken: "synthetic-bearer"}

	var out oneUser
	err := cl.get(context.Background(), k, "/2/users/by/username/alice", nil, &out)
	var rl *rateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("first lookup error = %v, want *rateLimited", err)
	}
	// Second lookup for a different username must be locally gated by the shared bucket.
	err = cl.get(context.Background(), k, "/2/users/by/username/bob", nil, &out)
	if !errors.As(err, &rl) {
		t.Fatalf("second handle lookup bypassed shared rate limit: err=%v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream received %d requests, want 1", got)
	}
	cl.mu.Lock()
	limitKeys := len(cl.limits)
	cl.mu.Unlock()
	if limitKeys != 1 {
		t.Fatalf("client tracked %d rate-limit buckets for one endpoint, want 1", limitKeys)
	}
}

func TestLogoutClearsEndpointRateLimits(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.Header().Set("Retry-After", "900")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"title":"UsageCapExceeded"}`))
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"id":"22","username":"bob","name":"Bob"}}`)
	}))
	defer srv.Close()

	c := New(Settings{AuthMode: "oauth1"}, Options{
		Base:    srv.URL,
		DataDir: t.TempDir(),
		Now:     func() time.Time { return now },
	})
	c.secrets = &bearerSecrets{}
	c.keys = Keys{APIKey: "k1", APISecret: "s1", AccessToken: "t1", AccessTokenSecret: "ts1"}
	c.me = Account{ID: "11", Username: "alice", Name: "Alice"}

	var out oneUser
	if err := c.api.get(context.Background(), c.keys, "/2/users/me", nil, &out); err == nil {
		t.Fatal("expected 429 on first account")
	}
	if err := c.Logout(context.Background()); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}

	prompt, err := c.LoginStep(context.Background(), stepKeys, map[string]string{
		fieldAPIKey:            "k2",
		fieldAPISecret:         "s2",
		fieldAccessToken:       "t2",
		fieldAccessTokenSecret: "ts2",
	})
	if err != nil || !prompt.Done {
		t.Fatalf("sign-in after Logout was blocked by stale rate limit: prompt=%+v err=%v", prompt, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected second sign-in to reach upstream, hits=%d", got)
	}
}
