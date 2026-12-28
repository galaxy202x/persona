package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type staticErrRoundTripper struct{ err error }

func (rt staticErrRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

type trackingIdleTransport struct {
	base   http.RoundTripper
	closed atomic.Int32
}

func (tr *trackingIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return tr.base.RoundTrip(req)
}

func (tr *trackingIdleTransport) CloseIdleConnections() { tr.closed.Add(1) }

func TestLinearTransportRedactionCancelStatusAndInitSafety(t *testing.T) {
	t.Run("transport errors redact proxy credentials, escaped key, and bearer tokens", func(t *testing.T) {
		const apiKey = "lin_api_secret+key/98765"
		const proxyPass = "proxy_secret_pw_54321"
		a := newApp()
		a.client = newClient("https://api.linear.app/graphql", apiKey)
		a.client.http.Transport = staticErrRoundTripper{
			err: fmt.Errorf(`proxyconnect tcp: proxy https://proxyuser:%s@proxy.example.com:8080 refused (Bearer %s)`, proxyPass, apiKey),
		}

		_, err := a.api().teams(t.Context())
		if err == nil {
			t.Fatal("expected transport error")
		}
		a.record(err)
		statusErr, _ := a.status()["error"].(string)
		for _, text := range []string{err.Error(), statusErr} {
			for _, leaked := range []string{apiKey, proxyPass, "proxyuser:"} {
				if strings.Contains(text, leaked) {
					t.Fatalf("leaked credential %q in %q", leaked, text)
				}
			}
		}
	})

	t.Run("caller-canceled read does not poison connector status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"teams":{"nodes":[]}}}`))
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		a.client = newClient(srv.URL, testKey)
		if _, err := a.api().teams(t.Context()); err != nil {
			t.Fatalf("initial call failed: %v", err)
		}
		a.record(nil)
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("initial status = %v, want ok", st)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.api().teams(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call err = %v, want context.Canceled", err)
		}
		a.record(err)
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("canceled read poisoned status: %v", st)
		}
	})

	t.Run("init with nil hub avoids typed-nil panic, closes old idle conns, and resets status", func(t *testing.T) {
		a := newApp()
		oldTr := &trackingIdleTransport{base: http.DefaultTransport}
		a.client = newClient("https://api.linear.app/graphql", "old-key")
		a.client.http.Transport = oldTr
		a.record(errToken)

		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "linear", DataDir: t.TempDir()},
			Secrets:   map[string]string{"api_key": ""},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if oldTr.closed.Load() != 1 {
			t.Fatalf("old client CloseIdleConnections count = %d, want 1", oldTr.closed.Load())
		}
		if st := a.status(); st["state"] != "not_configured" || st["error"] != nil {
			t.Fatalf("stale error survived re-init: %v", st)
		}
	})

	t.Run("init with nil hub does not store typed-nil interface that panics on notifyPage", func(t *testing.T) {
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "linear", DataDir: t.TempDir()},
			Secrets:   map[string]string{"api_key": testKey},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		a.notifyPage()
	})
}
