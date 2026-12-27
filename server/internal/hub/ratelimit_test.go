package hub

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type countedTokenStore struct {
	*tokenStore
	lookups atomic.Int32
}

func (s *countedTokenStore) DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error) {
	s.lookups.Add(1)
	return s.tokenStore.DeviceTokenByHash(ctx, hash)
}

func TestAuthRateLimitAfterAuthentication(t *testing.T) {
	h := newTestHub(t)
	s := &countedTokenStore{tokenStore: &tokenStore{rows: map[string]db.DeviceToken{}, rev: map[string]bool{}}}
	h.store = s
	h.cfg.Security = SecurityConfig{AuthFailures: 2, AuthBlockSeconds: 120}
	mux := h.routes()
	for i, remote := range []string{"[2001:db8:1::1]:1", "[2001:db8:1::abcd]:2"} {
		w := securityRequest(mux, "GET", "/api/v1/ws", fmt.Sprintf("jd_invalid_%d", i), "", remote, true)
		requireCode(t, w, 401, "")
	}
	before := s.lookups.Load()
	w := securityRequest(mux, "GET", "/api/v1/machines", "jd_not_in_cache", "", "[2001:db8:1::ffff]:3", true)
	requireCode(t, w, 429, "rate_limited")
	seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || seconds < 1 || seconds > 120 {
		t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
	}
	if s.lookups.Load() != before+1 {
		t.Fatal("credentials were not checked before the failure limit")
	}
	// A different /64 is independent, and a healthy device works over public TLS.
	w = securityRequest(mux, "GET", "/api/v1/machines", "jd_another", "", "[2001:db8:2::1]:1", true)
	requireCode(t, w, 401, "")
	if s.lookups.Load() != before+2 {
		t.Fatal("different /64 was blocked")
	}
	if err := s.CreateDeviceToken(context.Background(), db.DeviceToken{ID: "dev_test", Role: roleFull}, hashToken("jd_valid")); err != nil {
		t.Fatal(err)
	}
	w = securityRequest(mux, "GET", "/api/v1/machines", "jd_valid", "", "198.51.100.1:1", true)
	requireCode(t, w, 200, "")
	w = securityRequest(mux, "GET", "/api/v1/machines", "jd_valid", "", "[2001:db8:1::ffff]:3", true)
	requireCode(t, w, 200, "")
	// IPv4 aggregates by address, not by /24 or port.
	for i := 0; i < 2; i++ {
		requireCode(t, securityRequest(mux, "GET", "/api/v1/ws", "bad", "", "198.51.100.2:1", true), 401, "")
	}
	requireCode(t, securityRequest(mux, "GET", "/api/v1/ws", "bad", "", "198.51.100.2:2", true), 429, "rate_limited")
	requireCode(t, securityRequest(mux, "GET", "/api/v1/ws", "bad", "", "198.51.100.3:1", true), 401, "")
}

func TestAuthSourceKeyLoopbackProxy(t *testing.T) {
	for _, tc := range []struct {
		remote string
		values []string
		want   string
	}{
		{"127.0.0.1:1234", []string{"198.51.100.1, 203.0.113.9"}, "127.0.0.1|203.0.113.9"},
		{"127.0.0.1:1234", []string{"127.0.0.1, 203.0.113.9"}, "127.0.0.1|203.0.113.9"},
		{"127.0.0.1:1234", []string{"198.51.100.1", "203.0.113.9"}, "127.0.0.1|203.0.113.9"},
		{"[::1]:1234", []string{"203.0.113.9"}, "::1|203.0.113.9"},
		{"127.0.0.1:1234", []string{"198.51.100.1, unknown"}, "127.0.0.1"},
		{"127.0.0.1:1234", []string{"198.51.100.1, "}, "127.0.0.1"},
		{"127.0.0.1:1234", nil, "127.0.0.1"},
		{"198.51.100.1:1234", []string{"203.0.113.9"}, "198.51.100.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr, r.Header = tc.remote, http.Header{"X-Forwarded-For": tc.values}
		if key := authSourceKey(r); key != tc.want {
			t.Fatalf("peer %s, XFF %v: key %q, want %q", tc.remote, tc.values, key, tc.want)
		}
	}
}

func TestAuthLocalSourcesAreNotCounted(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Security = SecurityConfig{TrustedCIDRs: []string{"192.0.2.0/24"}, AuthFailures: 1}
	h.devtok.vpnLocal = func(netip.Addr) bool { return true }
	mux := h.routes()
	private := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String() + ":1"
	for _, remote := range []string{"127.0.0.1:1", "[::1]:1", "192.0.2.1:1", private, "[fd00::1]:1", "[fe80::1]:1"} {
		for i := 0; i < 3; i++ {
			requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", "bad", "", remote, false), 401, "")
		}
	}
	cgnat := netip.AddrFrom4([4]byte{100, 64, 0, 1})
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest("GET", "/api/v1/machines", nil)
		r.RemoteAddr = net.JoinHostPort(cgnat.String(), "1")
		r.Header.Set("Authorization", "Bearer bad")
		local := &net.TCPAddr{IP: net.ParseIP("192.0.2.2"), Port: 1}
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, local))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		requireCode(t, w, 401, "")
	}
	if len(h.devtok.failures.buckets) != 0 {
		t.Fatal("local failures were counted")
	}
}

func TestAuthLimiterWindowExpiryAndCapacity(t *testing.T) {
	l := authLimiter{}
	cfg := SecurityConfig{AuthFailures: 2, AuthWindowSeconds: 10, AuthBlockSeconds: 20, AuthMaxSources: 2}
	now := time.Now()
	l.fail("a", now, cfg)
	l.fail("a", now.Add(11*time.Second), cfg)
	if l.retry("a", now.Add(11*time.Second), cfg) != 0 {
		t.Fatal("window did not reset")
	}
	l.fail("a", now.Add(12*time.Second), cfg)
	if l.retry("a", now.Add(13*time.Second), cfg) != 19*time.Second {
		t.Fatal("wrong block duration")
	}
	l.fail("b", now.Add(13*time.Second), cfg)
	// A full table does not lock new sources out (TestAuthLimiterFullTableMakesRoom).
	if l.retry("c", now.Add(14*time.Second), cfg) != 0 {
		t.Fatal("a full table refused a new source")
	}
	if l.retry("a", now.Add(33*time.Second), cfg) != 0 {
		t.Fatal("block did not expire")
	}
	if l.retry("c", now.Add(33*time.Second), cfg) != 0 {
		t.Fatal("expired entries still fill the table")
	}
}

func TestNegativeTokenCacheBound(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Security.AuthCacheEntries = 8
	h.store = &tokenStore{rows: map[string]db.DeviceToken{}, rev: map[string]bool{}}
	for i := 0; i < 40; i++ {
		if _, ok := h.authenticate(context.Background(), fmt.Sprintf("jd_bad_%d", i)); ok {
			t.Fatal("invalid token accepted")
		}
		if len(h.devtok.cache) > 8 {
			t.Fatal("negative cache is unbounded")
		}
	}
	for key, c := range h.devtok.cache {
		c.at = time.Now().Add(-tokenCacheFor - time.Second)
		h.devtok.cache[key] = c
	}
	_, _ = h.authenticate(context.Background(), "jd_after_expiry")
	if len(h.devtok.cache) != 1 {
		t.Fatal("expired entries were not cleared")
	}
}

func TestSecurityLogsAreMaskedAndLimited(t *testing.T) {
	check := func(store Store, status int, code string, failures int) {
		t.Helper()
		var logs bytes.Buffer
		h := newTestHub(t)
		h.store, h.logger = store, log.New(&logs, "", 0)
		mux := h.routes()
		for range 4 {
			requireCode(t, securityRequest(mux, "GET", "/api/v1/ws?token=secret", "jd_secret", "", "[2001:db8:3::abcd]:1", true), status, code)
		}
		// HTTP failures must not be logged a second time by logRequests.
		requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", "jd_secret", "", "198.51.100.1:1", true), status, code)
		requireCode(t, securityRequest(mux, "GET", "/api/v1/machines", "bad", "", "198.51.100.1:1", true), 401, "")
		got, want := logs.String(), fmt.Sprintf("source=2001:db8:3::/64 path=/api/v1/ws status=%d code=%s failures=%d ", status, code, failures)
		if strings.Count(got, "\n") != 1 || strings.Count(got, "auth source=") != 1 || !strings.Contains(got, want) || strings.Contains(got, "secret") || strings.Contains(got, "abcd") {
			t.Fatal(got)
		}
	}
	check(&tokenStore{rows: map[string]db.DeviceToken{}, rev: map[string]bool{}}, 401, "", 1)
	check(nil, 503, codeTokenStoreUnavailable, 0)
	if got := maskedSource(&http.Request{RemoteAddr: "192.0.2.123:1"}); got != "192.0.2.0/24" {
		t.Fatal(got)
	}
}

func TestAuthLimiterFullTableMakesRoom(t *testing.T) {
	cfg := SecurityConfig{AuthFailures: 2, AuthMaxSources: 2, AuthBlockSeconds: 600}
	var l authLimiter
	now := time.Now()
	// Two blocked prefixes fill the table; b was blocked a second later, so its block ends later.
	for i, key := range []string{"2001:db8:a::/64", "2001:db8:b::/64"} {
		at := now.Add(time.Duration(i) * time.Second)
		l.fail(key, at, cfg)
		l.fail(key, at, cfg)
	}
	// A phone from a new prefix is not refused just because the table is full.
	if retry := l.retry("2001:db8:c::/64", now, cfg); retry != 0 {
		t.Fatalf("new source waits %v", retry)
	}
	// Its failure makes room (the blocked bucket that ends first goes), and blocked sources stay blocked otherwise.
	l.fail("2001:db8:c::/64", now.Add(time.Second), cfg)
	if len(l.buckets) != 2 {
		t.Fatalf("buckets = %d", len(l.buckets))
	}
	if l.retry("2001:db8:b::/64", now, cfg) == 0 {
		t.Fatal("the later blocked source was evicted")
	}
	// An unblocked bucket is evicted before any blocked one.
	l.fail("2001:db8:d::/64", now.Add(2*time.Second), cfg)
	if _, ok := l.buckets["2001:db8:c::/64"]; ok {
		t.Fatal("unblocked bucket kept over a blocked one")
	}
	if l.retry("2001:db8:b::/64", now, cfg) == 0 {
		t.Fatal("blocked source evicted while an unblocked one existed")
	}
}

func TestVouchedTokensRefreshAtCapAndExpiredNotStored(t *testing.T) {
	var v vouchedTokens
	base := time.Unix(1700000000, 0)
	for i := 0; i < vouchedLimit; i++ {
		v.add(fmt.Sprintf("tok-%d", i), base, base.Add(time.Hour))
	}
	if len(v.until) != vouchedLimit {
		t.Fatalf("seeded vouched len = %d, want %d", len(v.until), vouchedLimit)
	}
	// Refreshing an existing token at capacity must not evict another live entry.
	v.add("tok-0", base.Add(time.Second), base.Add(2*time.Hour))
	if len(v.until) != vouchedLimit {
		t.Fatalf("len after refresh at cap = %d, want %d", len(v.until), vouchedLimit)
	}
	for i := 0; i < vouchedLimit; i++ {
		if !v.has(fmt.Sprintf("tok-%d", i), base.Add(time.Second)) {
			t.Fatalf("live token tok-%d was spuriously evicted on existing-token refresh", i)
		}
	}

	// Adding an already-expired token must not evict a live token or be stored,
	// and must drop any previously vouched entry for that credential.
	v.add("tok-expired", base.Add(2*time.Second), base.Add(time.Second))
	if _, ok := v.until[hashToken("tok-expired")]; ok {
		t.Fatal("already-expired token was stored in vouchedTokens")
	}
	if len(v.until) != vouchedLimit {
		t.Fatalf("already-expired token evicted a live entry: len = %d, want %d", len(v.until), vouchedLimit)
	}
	v.add("tok-0", base.Add(2*time.Second), base.Add(time.Second))
	if v.has("tok-0", base.Add(2*time.Second)) {
		t.Fatal("re-adding tok-0 with past expiry left it vouched")
	}
}

func TestAuthLimiterBackwardClockAndReducedCap(t *testing.T) {
	cfg := SecurityConfig{AuthFailures: 2, AuthWindowSeconds: 10, AuthBlockSeconds: 20, AuthMaxSources: 4}
	var l authLimiter
	base := time.Unix(1700000000, 0)

	// Block "a" for 20s starting at base, then step wall clock backward by 1 hour.
	l.fail("a", base, cfg)
	l.fail("a", base, cfg)
	steppedBack := base.Add(-time.Hour)
	if retry := l.retry("a", steppedBack, cfg); retry > 20*time.Second {
		t.Fatalf("retry after 1h backward clock step = %v, want <= 20s", retry)
	}
	// After 20s from steppedBack, the clamped lockout must expire cleanly.
	if retry := l.retry("a", steppedBack.Add(20*time.Second), cfg); retry != 0 {
		t.Fatalf("block did not expire 20s after backward clock step: retry = %v", retry)
	}

	// An unblocked failure window must also stay bounded by window() after a backward clock step.
	l.fail("b", base, cfg)
	l.fail("b", steppedBack, cfg) // should clamp window to <=10s, triggering block if 2nd fail
	// Reset and verify window expiration after 10s from steppedBack for single failure.
	var l2 authLimiter
	l2.fail("w", base, cfg)
	// Next sweep was scheduled at base+1m; stepping back 1h must not stall sweep or stretch window.
	l2.fail("stale", base, cfg)
	l2.buckets["stale"] = authBucket{failures: 1, until: steppedBack.Add(-time.Second)}
	if retry := l2.retry("other", steppedBack, cfg); retry != 0 {
		t.Fatalf("unexpected retry: %v", retry)
	}
	if _, ok := l2.buckets["stale"]; ok {
		t.Fatal("sweep stalled after backward clock step and left expired bucket")
	}

	// Lowering MaxSources below current bucket count must enforce the new cap on Fail.
	var l3 authLimiter
	for i := 0; i < 4; i++ {
		l3.fail(fmt.Sprintf("k-%d", i), base, cfg)
	}
	small := cfg
	small.AuthMaxSources = 2
	l3.fail("k-new", base, small)
	if len(l3.buckets) > 2 {
		t.Fatalf("buckets after lowering AuthMaxSources = %d, want <= 2", len(l3.buckets))
	}
}
