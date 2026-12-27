package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// closeTrackingTransport wraps the real transport so tests can prove the
// verifier closes the response body of a 3xx response returned directly by
// CheckRedirect (ErrUseLastResponse leaves that body unclosed by net/http).
type closeTrackingTransport struct {
	base   http.RoundTripper
	closed *atomic.Bool
}

func (t *closeTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &closeTrackingBody{ReadCloser: resp.Body, closed: t.closed}
	return resp, nil
}

type closeTrackingBody struct {
	io.ReadCloser
	closed *atomic.Bool
}

func (b *closeTrackingBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

func redirectCheckParams() wire.DeployCheckParams {
	return wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "acme.test/api",
	}
}

func assertRedirectFailure(t *testing.T, err error, status int) {
	t.Helper()
	if err == nil {
		t.Fatalf("status %d redirect must fail the health check", status)
	}
	var extErr *ext.Error
	if !errors.As(err, &extErr) {
		t.Fatalf("expected *ext.Error for status %d, got %T: %v", status, err, err)
	}
	if extErr.Code != wire.DeployErrorCodeFailed {
		t.Fatalf("expected error code %q, got %q: %v", wire.DeployErrorCodeFailed, extErr.Code, err)
	}
	wantMessage := fmt.Sprintf("endpoint returned %d", status)
	if extErr.Message != wantMessage {
		t.Fatalf("expected message %q, got %q", wantMessage, extErr.Message)
	}
}

// TestHealthVerifierDoesNotFollowRedirects covers 302 and 307 bouncing from
// the registered endpoint to a second httptest server (a different authority).
// The redirect target must never be requested, the check must fail with the
// status, and the redirect response body must be closed.
func TestHealthVerifierDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var targetHits atomic.Int32
			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				_, _ = w.Write([]byte(`{"commit":"0123456789abcdef0123456789abcdef01234567","version":"9.9.9"}`))
			}))
			defer targetSrv.Close()

			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", targetSrv.URL+"/health")
				w.WriteHeader(status)
			}))
			defer source.Close()

			t.Run("default client", func(t *testing.T) {
				v := NewVerifier(map[string]target{
					"prod:acme.test/api": {EndpointURL: source.URL},
				}, nil)
				_, err := v.Check(context.Background(), redirectCheckParams())
				assertRedirectFailure(t, err, status)
				if got := targetHits.Load(); got != 0 {
					t.Fatalf("redirect target was requested %d time(s); redirects must not be followed", got)
				}
			})

			t.Run("injected client without CheckRedirect closes body", func(t *testing.T) {
				var bodyClosed atomic.Bool
				client := &http.Client{Transport: &closeTrackingTransport{
					base:   http.DefaultTransport,
					closed: &bodyClosed,
				}}
				v := NewVerifier(map[string]target{
					"prod:acme.test/api": {EndpointURL: source.URL},
				}, client)
				_, err := v.Check(context.Background(), redirectCheckParams())
				assertRedirectFailure(t, err, status)
				if got := targetHits.Load(); got != 0 {
					t.Fatalf("redirect target was requested %d time(s); redirects must not be followed", got)
				}
				if !bodyClosed.Load() {
					t.Fatal("the 3xx response body was not closed")
				}
			})
		})
	}
}

// TestHealthVerifierDoesNotFollowDowngradeRedirect covers an HTTPS endpoint
// redirecting (302/307) to a plain-HTTP second server. The downgrade target
// must never be contacted.
func TestHealthVerifierDoesNotFollowDowngradeRedirect(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var targetHits atomic.Int32
			plainTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				_, _ = w.Write([]byte(`{"commit":"0123456789abcdef0123456789abcdef01234567","version":"9.9.9"}`))
			}))
			defer plainTarget.Close()

			secureSource := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", plainTarget.URL+"/health")
				w.WriteHeader(status)
			}))
			defer secureSource.Close()

			// The test server's client trusts its certificate; CheckRedirect is
			// left unset so NewVerifier installs the no-redirect policy.
			v := NewVerifier(map[string]target{
				"prod:acme.test/api": {EndpointURL: secureSource.URL},
			}, secureSource.Client())
			_, err := v.Check(context.Background(), redirectCheckParams())
			assertRedirectFailure(t, err, status)
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("plain-HTTP downgrade target was requested %d time(s)", got)
			}
		})
	}
}

// TestNewVerifierKeepsExplicitCheckRedirect ensures a caller-configured policy
// is not overwritten by the safe default.
func TestNewVerifierKeepsExplicitCheckRedirect(t *testing.T) {
	explicit := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &http.Client{CheckRedirect: explicit}
	v := NewVerifier(nil, client)
	if v.client != client {
		t.Fatal("NewVerifier must not copy a client that already defines CheckRedirect")
	}
	if v.client.CheckRedirect == nil {
		t.Fatal("caller-provided CheckRedirect was lost")
	}
}

// TestAdditionalRedirectStatusesNotFollowed covers 301, 303, and 308 redirect
// responses so every standard redirect status fails closed and closes its body.
func TestAdditionalRedirectStatusesNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusSeeOther, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var targetHits atomic.Int32
			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				_, _ = w.Write([]byte(`{"commit":"0123456789abcdef0123456789abcdef01234567"}`))
			}))
			defer targetSrv.Close()

			var bodyClosed atomic.Bool
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", targetSrv.URL+"/health")
				w.WriteHeader(status)
			}))
			defer source.Close()

			client := &http.Client{
				Transport: &closeTrackingTransport{base: http.DefaultTransport, closed: &bodyClosed},
			}
			v := NewVerifier(map[string]target{
				"prod:acme.test/api": {EndpointURL: source.URL},
			}, client)
			_, err := v.Check(context.Background(), redirectCheckParams())
			assertRedirectFailure(t, err, status)
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was hit for status %d", status)
			}
			if !bodyClosed.Load() {
				t.Fatalf("redirect body not closed for status %d", status)
			}
		})
	}
}
