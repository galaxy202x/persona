package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type sacRoundTripFunc func(*http.Request) (*http.Response, error)

func (f sacRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type sacTrackingBody struct {
	closed atomic.Bool
}

func (b *sacTrackingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *sacTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestNodeProgramConcurrentInitAndRPCNoRace(t *testing.T) {
	prog := nodeProgram()
	dir := t.TempDir()
	mkInit := func(cfg string) *ext.Init {
		in := &ext.Init{}
		in.Extension = &wire.ExtensionInfo{ID: about.ID, DataDir: dir}
		in.InitializeParams.Config = json.RawMessage(cfg)
		return in
	}
	if _, err := prog.Init(t.Context(), mkInit(`{}`), nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 30 {
			cfg := `{}`
			if i%5 == 0 {
				cfg = `{invalid`
			}
			_, _ = prog.Init(t.Context(), mkInit(cfg), nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = prog.Namespaces["sac"](t.Context(), "projects", nil)
		}
	}()
	wg.Wait()
}

func TestAppInitClosesStopWhenLifecycleContextCancels(t *testing.T) {
	a := newApp(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := a.init(ctx, &ext.Init{}, nil); err != nil {
		cancel()
		t.Fatalf("init: %v", err)
	}
	a.mu.Lock()
	stop := a.stop
	a.mu.Unlock()
	if stop == nil {
		cancel()
		t.Fatal("expected non-nil stop channel after init")
	}

	cancel()
	select {
	case <-stop:
	case <-time.After(2 * time.Second):
		a.mu.Lock()
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
		a.mu.Unlock()
		t.Fatal("app.stop was not closed when Init lifecycle context canceled")
	}
}

func TestHTTPClientsRedactTransportErrorsAndCloseErrorBody(t *testing.T) {
	const embedKey = "sac_embed_secret_987654"
	const hubToken = "sac_hub_token_123456"

	t.Run("httpEmbedder redacts proxy/auth secrets, preserves cancel, and refuses redirects", func(t *testing.T) {
		emb := &httpEmbedder{
			url:   "https://embed.example.com/v1",
			model: "bge-m3",
			key:   embedKey,
			client: &http.Client{
				Transport: sacRoundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, fmt.Errorf("proxyconnect tcp: http://alice:p@ssword99@proxy.example.com:8080 Authorization: Bearer %s Basic dXNlcjpwYXNz: %w", embedKey, context.Canceled)
				}),
			},
		}
		_, err := emb.Embed(t.Context(), []string{"hello"})
		if err == nil {
			t.Fatal("expected transport error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled in error chain, got %v", err)
		}
		for _, leaked := range []string{embedKey, "alice", "p@ssword99", "ssword99", "dXNlcjpwYXNz"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("embedder error %q leaked %q", err.Error(), leaked)
			}
		}

		// Redirects on custom http.Client without CheckRedirect must still be refused and body closed.
		redirBody := &sacTrackingBody{}
		var hits atomic.Int32
		embRedir := &httpEmbedder{
			url:   "https://embed.example.com/v1",
			model: "bge-m3",
			key:   embedKey,
			client: &http.Client{
				Transport: sacRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					hits.Add(1)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://evil.example.com/steal"}},
						Body:       redirBody,
						Request:    r,
					}, nil
				}),
			},
		}
		if _, err := embRedir.Embed(t.Context(), []string{"hello"}); err == nil {
			t.Fatal("expected redirect refusal error")
		}
		if hits.Load() != 1 || !redirBody.closed.Load() {
			t.Fatalf("redirect hits=%d closed=%v, want 1 and true", hits.Load(), redirBody.closed.Load())
		}
	})

	t.Run("hubClient redacts proxy/auth secrets, preserves deadline, and refuses redirects", func(t *testing.T) {
		hc := &hubClient{
			base:  "https://hub.example.com",
			token: hubToken,
			client: &http.Client{
				Transport: sacRoundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, fmt.Errorf("proxyconnect tcp: http://bob:my@secret42@proxy.example.com:8080 Proxy-Authorization: Basic cHJveHk6cGFzcw== Bearer %s: %w", hubToken, context.DeadlineExceeded)
				}),
			},
		}
		_, err := hc.Machines(t.Context())
		if err == nil {
			t.Fatal("expected transport error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded in error chain, got %v", err)
		}
		for _, leaked := range []string{hubToken, "bob", "my@secret42", "secret42", "cHJveHk6cGFzcw=="} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("hubClient error %q leaked %q", err.Error(), leaked)
			}
		}

		redirBody := &sacTrackingBody{}
		var hits atomic.Int32
		hcRedir := &hubClient{
			base:  "https://hub.example.com",
			token: hubToken,
			client: &http.Client{
				Transport: sacRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					hits.Add(1)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://evil.example.com/steal"}},
						Body:       redirBody,
						Request:    r,
					}, nil
				}),
			},
		}
		if _, err := hcRedir.Machines(t.Context()); err == nil {
			t.Fatal("expected redirect refusal error")
		}
		if hits.Load() != 1 || !redirBody.closed.Load() {
			t.Fatalf("redirect hits=%d closed=%v, want 1 and true", hits.Load(), redirBody.closed.Load())
		}
	})
}

func TestSACHTTPTransportRedactionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "p2")
		token := rapid.StringMatching(`tok_[a-zA-Z0-9]{8,16}`).Draw(rt, "token")
		host := rapid.StringMatching(`[a-z]{4,10}\.example\.com`).Draw(rt, "host")

		raw := fmt.Sprintf("proxyconnect tcp: http://%s:%s@%s@%s:8080 Authorization: Bearer %s", user, p1, p2, host, token)
		emb := &httpEmbedder{
			url:   "https://embed.example.com/v1",
			model: "bge-m3",
			key:   token,
			client: &http.Client{
				Transport: sacRoundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New(raw)
				}),
			},
		}
		_, err := emb.Embed(context.Background(), []string{"q"})
		if err == nil {
			rt.Fatal("expected transport error")
		}
		got := err.Error()
		for _, secret := range []string{p1, p2, token} {
			if strings.Contains(got, secret) {
				rt.Fatalf("Embed error %q leaked %q", got, secret)
			}
		}
		if !strings.Contains(got, host+":8080") {
			rt.Fatalf("Embed error %q dropped host %q", got, host)
		}
	})
}
