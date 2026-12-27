package page

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRenderCardDoesNotServeStaleAccountCacheAfterLogoutOrSwitch(t *testing.T) {
	for _, mode := range []string{"logout", "switch"} {
		t.Run(mode, func(t *testing.T) {
			f := busy()
			inner := f.serve(t)
			firstStarted := make(chan struct{})
			releaseFirst := make(chan struct{})
			bobChecked := make(chan struct{})
			var startedOnce, bobOnce sync.Once

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer gho_bob" {
					switch r.URL.Path {
					case "/user":
						_, _ = w.Write([]byte(`{"login":"bob","id":2}`))
						bobOnce.Do(func() { close(bobChecked) })
					case "/graphql":
						_, _ = w.Write([]byte(`{"data":{"search":{"nodes":[]}}}`))
					case "/search/issues":
						_, _ = w.Write([]byte(`{"items":[]}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
					return
				}
				if r.URL.Path == "/graphql" {
					startedOnce.Do(func() {
						close(firstStarted)
						<-releaseFirst
					})
				}
				inner.Config.Handler.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)

			p := signedInTo(t, srv)
			p.budget = 20 * time.Millisecond
			ctx := context.Background()

			// Start Alice's slow card render so it exceeds budget and completes in the background.
			aliceEpoch := p.c.AuthEpoch()
			v, err := p.RenderCard(ctx, cardReq(6))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(v)
			if !strings.Contains(string(raw), "正在从 GitHub 读取") {
				t.Fatalf("expected loading card, got %s", raw)
			}
			<-firstStarted

			// Grab the in-flight build handle and wait deterministically for it to finish caching Alice's card.
			aliceKey := fmt.Sprintf("card\x00%d\x00%d", 6, aliceEpoch)
			p.mu.Lock()
			aliceBuild := p.building[aliceKey]
			p.mu.Unlock()
			if aliceBuild == nil {
				t.Fatalf("expected background card build under key %q", aliceKey)
			}
			close(releaseFirst)
			<-aliceBuild.done

			if mode == "logout" {
				if err := p.c.Logout(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				p.c.UseMachine(ctx, "bob-mac", "Bob Mac", func(context.Context, string) (string, error) {
					return "gho_bob", nil
				})
				select {
				case <-bobChecked:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for Bob /user check")
				}
				// Ensure Status reflects StateOK before rendering Bob's card.
				deadline := time.Now().Add(5 * time.Second)
				for p.c.Status(ctx).State != connector.StateOK && time.Now().Before(deadline) {
					runtime.Gosched()
				}
			}

			// RenderCard after logout/switch must never return Alice's cached private PR card.
			p.budget = 5 * time.Second
			gotView, err := p.RenderCard(ctx, cardReq(6))
			if err != nil {
				t.Fatal(err)
			}
			gotRaw, _ := json.Marshal(gotView)
			if strings.Contains(string(gotRaw), "Add the cache") || strings.Contains(string(gotRaw), "Fix the build") {
				t.Fatalf("%s: RenderCard leaked previous account's cached card: %s", mode, gotRaw)
			}
			if mode == "logout" && !strings.Contains(string(gotRaw), "还没连上 GitHub") {
				t.Fatalf("logout: expected signed-out card, got %s", gotRaw)
			}
			if mode == "switch" && !strings.Contains(string(gotRaw), "没有等你处理的") {
				t.Fatalf("switch: expected Bob's empty card, got %s", gotRaw)
			}
		})
	}
}

func TestWithinDoesNotDeleteNewerBuildForSameKey(t *testing.T) {
	p := New(nil)
	p.budget = 5 * time.Second

	b1Release := make(chan struct{})
	b1Started := make(chan struct{})
	var startOnce sync.Once
	draw1 := func(context.Context) *wire.View {
		startOnce.Do(func() { close(b1Started) })
		<-b1Release
		return &wire.View{Title: "first"}
	}
	loading := func() *wire.View { return &wire.View{Title: "loading"} }

	waiter1Done := make(chan *wire.View, 1)
	go func() {
		waiter1Done <- p.within(context.Background(), "k", ID, draw1, loading)
	}()
	<-b1Started

	// Swap in a newer in-flight build b2 under the same key while waiter1 is still waiting on b1.
	b2 := &build{done: make(chan struct{}), view: &wire.View{Title: "second"}}
	p.mu.Lock()
	p.building["k"] = b2
	p.mu.Unlock()

	close(b1Release)
	got := <-waiter1Done
	if got == nil || got.Title != "first" {
		t.Fatalf("waiter1 = %+v, want first", got)
	}

	// waiter1 returning b1 must not delete b2 from p.building.
	p.mu.Lock()
	still := p.building["k"]
	p.mu.Unlock()
	if still != b2 {
		t.Fatal("completing an older build deleted a newer in-flight build for the same key")
	}
	close(b2.done)
}

func TestReviewActionScrubsTokensFromFailureToast(t *testing.T) {
	p, _ := signedIn(t)
	ctx := context.Background()
	s := state{V: viewDiff, Repo: "bad/repo/ghp_EXAMPLE0000000000000000000000000000", Number: 12}
	res, err := p.Action(ctx, req(5, s, "mark_viewed", map[string]string{"path": "a.go", "viewed": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.Toast == "" {
		t.Fatalf("expected failure toast, got %+v", res)
	}
	if strings.Contains(res.Toast, "ghp_") {
		t.Fatalf("reviewAction toast leaked token-like string: %q", res.Toast)
	}
	if !strings.Contains(res.Toast, "[token]") {
		t.Fatalf("reviewAction toast was not scrubbed: %q", res.Toast)
	}
}
