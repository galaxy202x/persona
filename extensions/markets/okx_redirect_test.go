package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// okxRedirect is the production CheckRedirect policy installed on the OKX client.
func okxRedirect(t *testing.T) func(*http.Request, []*http.Request) error {
	t.Helper()
	o := newOKX(okxBase)
	if o.http == nil || o.http.CheckRedirect == nil {
		t.Fatal("OKX client has no redirect policy")
	}
	return o.http.CheckRedirect
}

func okxReq(method, raw string) *http.Request {
	return httptest.NewRequest(method, raw, nil)
}

func TestOKXRedirectStaysSameOrigin(t *testing.T) {
	check := okxRedirect(t)

	allowed := []struct {
		name   string
		first  string
		target string
	}{
		{"path", "https://www.okx.com/api/v5/market/ticker", "https://www.okx.com/api/v5/market/tickers"},
		{"default port", "https://www.okx.com:443/x", "https://www.okx.com/y"},
		{"trailing dot", "https://www.okx.com/x", "https://www.okx.com./y"},
		{"uppercase host", "https://www.okx.com/x", "https://WWW.OKX.COM/y"},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			first := okxReq(http.MethodGet, tc.first)
			next := okxReq(http.MethodGet, tc.target)
			if err := check(next, []*http.Request{first}); err != nil {
				t.Fatalf("same-origin redirect rejected: %v", err)
			}
		})
	}

	denied := []struct {
		name   string
		first  string
		target string
	}{
		{"other host", "https://www.okx.com/x", "https://other.example.test/y"},
		{"other port", "https://www.okx.com/x", "https://www.okx.com:8443/y"},
		{"scheme downgrade", "https://www.okx.com/x", "http://www.okx.com/y"},
		{"userinfo", "https://www.okx.com/x", "https://user:pass@www.okx.com/y"},
		{"non-http scheme", "https://www.okx.com/x", "ftp://www.okx.com/y"},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			first := okxReq(http.MethodGet, tc.first)
			next := okxReq(http.MethodGet, tc.target)
			err := check(next, []*http.Request{first})
			if !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("redirect was followed: %v", err)
			}
		})
	}
}

func TestOKXRedirectFailsClosedOnEmptyVia(t *testing.T) {
	check := okxRedirect(t)
	next := okxReq(http.MethodGet, "https://www.okx.com/")
	// The previous implementation indexed via[0] and panicked; the shared policy
	// refuses an empty chain without panicking.
	if err := check(next, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("empty via was followed: %v", err)
	}
}

func TestOKXRedirectRejectsWriteReplay(t *testing.T) {
	check := okxRedirect(t)
	first := okxReq(http.MethodPost, "https://www.okx.com/api/v5/market/order")
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		next := okxReq(method, "https://www.okx.com/api/v5/market/order")
		if err := check(next, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("write method replayed as %s: %v", method, err)
		}
	}
}

func TestOKXRedirectHopLimit(t *testing.T) {
	check := okxRedirect(t)
	const origin = "https://www.okx.com/x"
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = okxReq(http.MethodGet, origin)
	}
	next := okxReq(http.MethodGet, origin)
	if err := check(next, via); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("chain of 10 hops was followed: %v", err)
	}
}
