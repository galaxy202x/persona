package page

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/github"
	"github.com/nwverse/persona/sdk/go/wire"
)

type cardModelGate struct {
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
	relOnce   sync.Once
}

func newCardModelGate() *cardModelGate {
	return &cardModelGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *cardModelGate) markEntered() { g.enterOnce.Do(func() { close(g.entered) }) }
func (g *cardModelGate) unlock()      { g.relOnce.Do(func() { close(g.release) }) }

type cardModelSecrets struct {
	mu   sync.Mutex
	data []byte
}

func (s *cardModelSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), nil
}

func (s *cardModelSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append([]byte(nil), d...)
	return nil
}

func (s *cardModelSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

type cardModelCounters struct {
	renderCardHitSameEpoch     int
	renderCardBgInvalidated    int
	renderCardAfterLogout      int
	renderCardAfterSwitch      int
	renderCardAfterDeviceLogin int
	withinReplacedPreserved    int
}

func TestCardAndWithinEpochModelProperties(t *testing.T) {
	accounts := []struct {
		login string
		id    int64
	}{
		{"alice", 1},
		{"bob", 2},
		{"carol", 3},
	}

	var counts cardModelCounters
	for seed := uint64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		var mu sync.Mutex
		tokens := map[string]string{} // token -> login
		tokIDs := map[string]int64{}
		tokSeq := 0
		var nextDeviceTok string
		var gate *cardModelGate
		var allGates []*cardModelGate

		issueToken := func(login string, id int64) string {
			mu.Lock()
			defer mu.Unlock()
			tokSeq++
			tok := fmt.Sprintf("gho_%s_%04d", login, tokSeq)
			tokens[tok] = login
			tokIDs[tok] = id
			return tok
		}
		releaseAll := func() {
			mu.Lock()
			gs := append([]*cardModelGate(nil), allGates...)
			gate = nil
			mu.Unlock()
			for _, g := range gs {
				g.unlock()
			}
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"AAAA-1111","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
				return
			case "/login/oauth/access_token":
				mu.Lock()
				dt := nextDeviceTok
				mu.Unlock()
				_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer"}`, dt)
				return
			}
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			mu.Lock()
			login, ok := tokens[tok]
			id := tokIDs[tok]
			g := gate
			if r.URL.Path == "/graphql" && g != nil {
				gate = nil
			}
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/user":
				w.Header().Set("X-OAuth-Scopes", "repo")
				_, _ = fmt.Fprintf(w, `{"login":%q,"id":%d}`, login, id)
			case "/graphql":
				if g != nil {
					g.markEntered()
					select {
					case <-g.release:
					case <-r.Context().Done():
						return
					}
				}
				title := fmt.Sprintf("CARD_PR_%s", login)
				repo := login + "/priv"
				_, _ = fmt.Fprintf(w, `{"data":{"search":{"nodes":[{"number":%d,"title":%q,"url":"https://github.com/%s/pull/%d","updatedAt":"2026-11-27T10:00:00Z","repository":{"nameWithOwner":%q},"author":{"login":%q}}]}}}`,
					id, title, repo, id, repo, login)
			case "/search/issues":
				_, _ = w.Write([]byte(`{"items":[]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(releaseAll)

		sec := &cardModelSecrets{}
		initTok := issueToken(accounts[0].login, accounts[0].id)
		c := github.New(github.Config{Auth: github.AuthConfig{FromMachine: "m1"}}, "Mac 1", func(context.Context, string) (string, error) {
			return initTok, nil
		})
		c.UseAPI(srv.URL, srv.URL)
		c.UseSecrets(sec)

		ctx := context.Background()
		p := New(c)
		p.budget = 2 * time.Second

		// Helper that checks a rendered Overview card never leaks any other account's PR title.
		assertCardNoLeak := func(step int, v *wire.View, wantOwner string) {
			t.Helper()
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("seed=%d step=%d marshal view: %v", seed, step, err)
			}
			s := string(raw)
			for _, acc := range accounts {
				marker := "CARD_PR_" + acc.login
				if acc.login != wantOwner && strings.Contains(s, marker) {
					t.Fatalf("seed=%d step=%d RenderCard leaked %q while active owner=%q: %s", seed, step, marker, wantOwner, s)
				}
			}
		}

		// Sign in via device flow first so Status is StateOK without needing Run().
		c.UseDevice()
		firstAcc := accounts[0]
		firstTok := issueToken(firstAcc.login, firstAcc.id)
		mu.Lock()
		nextDeviceTok = firstTok
		mu.Unlock()
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatal(err)
		}
		if pr, err := c.LoginStep(ctx, "device", nil); err != nil || !pr.Done {
			t.Fatalf("initial device login: (%+v, %v)", pr, err)
		}
		activeOwner := firstAcc.login
		lastEpoch := c.AuthEpoch()

		for step := range 45 {
			uiVer := 6
			if rng.IntN(2) == 0 {
				uiVer = 2
			}
			roll := rng.IntN(100)
			switch {
			case roll < 30:
				// Background RenderCard (short budget) -> complete in background -> optionally switch/logout before next RenderCard.
				if activeOwner == "" {
					v, err := p.RenderCard(ctx, cardReq(uiVer))
					if err != nil {
						t.Fatalf("seed=%d step=%d signed-out RenderCard: %v", seed, step, err)
					}
					assertCardNoLeak(step, v, "")
					counts.renderCardAfterLogout++
					continue
				}
				// Ensure a fresh GraphQL hit by switching/invalidating or reading directly with a short budget.
				g := newCardModelGate()
				mu.Lock()
				gate = g
				allGates = append(allGates, g)
				mu.Unlock()

				prevBudget := p.budget
				p.budget = 10 * time.Millisecond
				beforeEp := c.AuthEpoch()
				v, err := p.RenderCard(ctx, cardReq(uiVer))
				if err != nil {
					t.Fatalf("seed=%d step=%d RenderCard loading: %v", seed, step, err)
				}
				assertCardNoLeak(step, v, activeOwner)

				cardKey := fmt.Sprintf("card\x00%d\x00%d", uiVer, beforeEp)
				p.mu.Lock()
				bg := p.building[cardKey]
				p.mu.Unlock()
				g.unlock()
				if bg != nil {
					<-bg.done
				}
				p.budget = prevBudget

				switch rng.IntN(3) {
				case 0:
					// Stay on same epoch: cached card should serve cleanly for activeOwner.
					v2, err := p.RenderCard(ctx, cardReq(uiVer))
					if err != nil {
						t.Fatalf("seed=%d step=%d same-epoch RenderCard: %v", seed, step, err)
					}
					assertCardNoLeak(step, v2, activeOwner)
					counts.renderCardHitSameEpoch++
				case 1:
					// Logout before next RenderCard: cached card from old epoch must NOT be served.
					if err := c.Logout(ctx); err != nil {
						t.Fatalf("seed=%d step=%d Logout: %v", seed, step, err)
					}
					activeOwner = ""
					ep := c.AuthEpoch()
					if ep <= lastEpoch {
						t.Fatalf("seed=%d step=%d Logout did not advance epoch (%d)", seed, step, ep)
					}
					lastEpoch = ep
					v2, err := p.RenderCard(ctx, cardReq(uiVer))
					if err != nil {
						t.Fatalf("seed=%d step=%d post-Logout RenderCard: %v", seed, step, err)
					}
					assertCardNoLeak(step, v2, "")
					raw, _ := json.Marshal(v2)
					if !strings.Contains(string(raw), "还没连上 GitHub") {
						t.Fatalf("seed=%d step=%d post-Logout RenderCard did not show signed-out card: %s", seed, step, raw)
					}
					counts.renderCardBgInvalidated++
					counts.renderCardAfterLogout++
				case 2:
					// Switch to another device account before next RenderCard.
					nextAcc := accounts[rng.IntN(len(accounts))]
					for nextAcc.login == activeOwner {
						nextAcc = accounts[(int(nextAcc.id))%len(accounts)]
					}
					if c.Source() != github.SourceDevice {
						c.UseDevice()
					}
					nextTok := issueToken(nextAcc.login, nextAcc.id)
					mu.Lock()
					nextDeviceTok = nextTok
					mu.Unlock()
					if _, err := c.LoginStep(ctx, "", nil); err != nil {
						t.Fatalf("seed=%d step=%d startDevice: %v", seed, step, err)
					}
					pr, err := c.LoginStep(ctx, "device", nil)
					if err != nil || !pr.Done {
						t.Fatalf("seed=%d step=%d pollDevice: (%+v, %v)", seed, step, pr, err)
					}
					activeOwner = nextAcc.login
					ep := c.AuthEpoch()
					if ep <= lastEpoch {
						t.Fatalf("seed=%d step=%d device login did not advance epoch (%d)", seed, step, ep)
					}
					lastEpoch = ep
					v2, err := p.RenderCard(ctx, cardReq(uiVer))
					if err != nil {
						t.Fatalf("seed=%d step=%d post-switch RenderCard: %v", seed, step, err)
					}
					assertCardNoLeak(step, v2, activeOwner)
					counts.renderCardBgInvalidated++
					counts.renderCardAfterSwitch++
					counts.renderCardAfterDeviceLogin++
				}

			case roll < 55:
				// Switch account via device login.
				nextAcc := accounts[rng.IntN(len(accounts))]
				if c.Source() != github.SourceDevice {
					c.UseDevice()
				}
				nextTok := issueToken(nextAcc.login, nextAcc.id)
				mu.Lock()
				nextDeviceTok = nextTok
				mu.Unlock()
				if _, err := c.LoginStep(ctx, "", nil); err != nil {
					t.Fatalf("seed=%d step=%d startDevice: %v", seed, step, err)
				}
				pr, err := c.LoginStep(ctx, "device", nil)
				if err != nil || !pr.Done || pr.Account != nextAcc.login {
					t.Fatalf("seed=%d step=%d device login = (%+v, %v), want %s", seed, step, pr, err, nextAcc.login)
				}
				activeOwner = nextAcc.login
				if ep := c.AuthEpoch(); ep <= lastEpoch {
					t.Fatalf("seed=%d step=%d device login epoch did not advance (%d)", seed, step, ep)
				} else {
					lastEpoch = ep
				}
				v, err := p.RenderCard(ctx, cardReq(uiVer))
				if err != nil {
					t.Fatalf("seed=%d step=%d RenderCard after device login: %v", seed, step, err)
				}
				assertCardNoLeak(step, v, activeOwner)
				counts.renderCardAfterDeviceLogin++

			case roll < 75:
				// Logout and verify card shows signed-out without leaking prior account.
				if err := c.Logout(ctx); err != nil {
					t.Fatalf("seed=%d step=%d Logout: %v", seed, step, err)
				}
				activeOwner = ""
				if ep := c.AuthEpoch(); ep <= lastEpoch {
					t.Fatalf("seed=%d step=%d Logout epoch did not advance (%d)", seed, step, ep)
				} else {
					lastEpoch = ep
				}
				if st := c.Status(ctx); st.State != connector.StateNotSignedIn {
					t.Fatalf("seed=%d step=%d Logout status=%+v, want StateNotSignedIn", seed, step, st)
				}
				v, err := p.RenderCard(ctx, cardReq(uiVer))
				if err != nil {
					t.Fatalf("seed=%d step=%d RenderCard after Logout: %v", seed, step, err)
				}
				assertCardNoLeak(step, v, "")
				counts.renderCardAfterLogout++

			default:
				// Verify within() completing an older build never deletes a newer build installed under the same key.
				key := fmt.Sprintf("within-model-%d-%d", seed, step)
				started := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				done := make(chan *wire.View, 1)
				go func() {
					done <- p.within(ctx, key, CardID, func(context.Context) *wire.View {
						once.Do(func() { close(started) })
						<-release
						return &wire.View{Title: "old"}
					}, func() *wire.View { return &wire.View{Title: "loading"} })
				}()
				<-started
				newer := &build{done: make(chan struct{}), view: &wire.View{Title: "new"}}
				p.mu.Lock()
				p.building[key] = newer
				p.mu.Unlock()
				close(release)
				got := <-done
				if got == nil || got.Title != "old" {
					t.Fatalf("seed=%d step=%d within old build returned %+v, want old", seed, step, got)
				}
				p.mu.Lock()
				keptBuild := p.building[key]
				delete(p.building, key)
				p.mu.Unlock()
				close(newer.done)
				if keptBuild != newer {
					t.Fatalf("seed=%d step=%d older within() completion deleted newer build", seed, step)
				}
				counts.withinReplacedPreserved++
			}
		}
	}

	checks := []struct {
		name string
		n    int
	}{
		{"renderCardHitSameEpoch", counts.renderCardHitSameEpoch},
		{"renderCardBgInvalidated", counts.renderCardBgInvalidated},
		{"renderCardAfterLogout", counts.renderCardAfterLogout},
		{"renderCardAfterSwitch", counts.renderCardAfterSwitch},
		{"renderCardAfterDeviceLogin", counts.renderCardAfterDeviceLogin},
		{"withinReplacedPreserved", counts.withinReplacedPreserved},
	}
	for _, c := range checks {
		if c.n == 0 {
			t.Fatalf("anti-vacuity gate failed: %s was never exercised", c.name)
		}
	}
}
