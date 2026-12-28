package dingtalk

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona/sdk/go/wire"
)

type loginTokenGate struct {
	mu      sync.Mutex
	block   bool
	entered chan struct{}
	release chan struct{}
}

func (g *loginTokenGate) arm() (chan struct{}, func()) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	g.mu.Lock()
	g.block, g.entered, g.release = true, entered, release
	g.mu.Unlock()
	return entered, func() { close(release) }
}

func (g *loginTokenGate) take() (bool, chan struct{}, chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.block {
		return false, nil, nil
	}
	g.block = false
	return true, g.entered, g.release
}

func waitLoginSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// Bounded seeded property test with an independent reference model oracle and anti-vacuity gates covering
// credential login, logout and newer-login fencing while a credential check is in flight, pairing, pairing polls,
// persisted secret state, and session generation increments.
func TestLoginSessionStateMachineSeededProperty(t *testing.T) {
	type loginResult struct {
		p   wire.ConnectorPrompt
		err error
	}
	type loginModel struct {
		clientID, secret, owner string
		pairing                 bool
		gen                     uint64
	}

	var (
		loginsCommitted   int
		logouts           int
		logoutDuringCheck int
		loginDuringCheck  int
		pollDuringCheck   int
		gatedCommitted    int
		gatedFenced       int
		pairings          int
		pollDone          int
		pollPrompt        int
		pollExpired       int
	)

	creds := [][2]string{{"app-a", "secret-a"}, {"app-b", "secret-b"}}
	seeds := [][2]uint64{
		{1, 1001}, {2, 2002}, {3, 3003}, {4, 4004}, {5, 5005},
		{6, 6006}, {7, 7007}, {8, 8008}, {9, 9009}, {10, 10010},
		{11, 11011}, {12, 12012}, {13, 13013}, {14, 14014}, {15, 15015},
		{16, 16016}, {17, 17017}, {18, 18018}, {19, 19019}, {20, 20020},
	}

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed[0], seed[1]))
		var gate loginTokenGate
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1.0/oauth2/accessToken" {
				http.NotFound(w, r)
				return
			}
			if blocked, entered, release := gate.take(); blocked {
				entered <- struct{}{}
				<-release
			}
			_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
		}))
		store := &memSecrets{}
		b := New(Options{
			Hub: &memHub{},
			NewClient: func(id, secret string) (*api.Client, error) {
				return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: srv.URL, HTTP: srv.Client()})
			},
			Code: func() string { return code },
		}, store)
		model := loginModel{}

		checkModel := func(step int) {
			t.Helper()
			b.mu.Lock()
			gotGen := b.sessionGen
			gotID, gotSecret := b.st.ClientID, b.st.ClientSecret
			gotOwner := ""
			if b.st.Owner != nil {
				gotOwner = b.st.Owner.StaffID
			}
			gotPairing := b.pairing != nil
			gotPairCode := ""
			if b.pairing != nil {
				gotPairCode = b.pairing.code
			}
			b.mu.Unlock()
			if gotGen != model.gen || gotID != model.clientID || gotSecret != model.secret || gotOwner != model.owner || gotPairing != model.pairing {
				t.Fatalf("seed=%v step=%d: state mismatch got gen=%d id=%q secret=%q owner=%q pairing=%v, want gen=%d id=%q secret=%q owner=%q pairing=%v",
					seed, step, gotGen, gotID, gotSecret, gotOwner, gotPairing, model.gen, model.clientID, model.secret, model.owner, model.pairing)
			}
			if gotPairing && gotPairCode != code {
				t.Fatalf("seed=%v step=%d: pairing code %q, want %q", seed, step, gotPairCode, code)
			}
			store.mu.Lock()
			raw := append([]byte(nil), store.data...)
			store.mu.Unlock()
			if model.clientID == "" {
				if len(raw) != 0 {
					t.Fatalf("seed=%v step=%d: logged-out secret retained: %s", seed, step, raw)
				}
				return
			}
			var saved state
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatalf("seed=%v step=%d: stored state does not read: %v", seed, step, err)
			}
			savedOwner := ""
			if saved.Owner != nil {
				savedOwner = saved.Owner.StaffID
			}
			if saved.ClientID != model.clientID || saved.ClientSecret != model.secret || savedOwner != model.owner {
				t.Fatalf("seed=%v step=%d: stored state got %q/%q/%q, want %q/%q/%q",
					seed, step, saved.ClientID, saved.ClientSecret, savedOwner, model.clientID, model.secret, model.owner)
			}
		}

		expectPoll := func(step int) {
			t.Helper()
			p, err := b.LoginStep(context.Background(), stepPair, nil)
			switch {
			case model.owner != "" && !model.pairing:
				if err != nil || !p.Done || p.Account != ownerNick {
					t.Fatalf("seed=%v step=%d: pair poll after pairing = %+v, %v", seed, step, p, err)
				}
				pollDone++
			case model.pairing:
				if err != nil || p.Done || p.Step != stepPair || p.UserCode != code {
					t.Fatalf("seed=%v step=%d: pair poll while pairing = %+v, %v", seed, step, p, err)
				}
				pollPrompt++
			default:
				if err == nil || err.Error() != msg("login.pair_expired") {
					t.Fatalf("seed=%v step=%d: pair poll without pairing = %+v, %v", seed, step, p, err)
				}
				pollExpired++
			}
		}

		for step := range 40 {
			op := rng.IntN(100)
			switch {
			case op < 25: // Normal credential login
				c := creds[rng.IntN(len(creds))]
				p, err := b.LoginStep(context.Background(), stepCreds, map[string]string{"client_id": c[0], "client_secret": c[1]})
				if err != nil || p.Step != stepPair || p.UserCode != code || p.Error != "" {
					t.Fatalf("seed=%v step=%d: login = %+v, %v", seed, step, p, err)
				}
				model.clientID, model.secret, model.owner, model.pairing = c[0], c[1], "", true
				model.gen++
				loginsCommitted++

			case op < 50: // Credential login racing a logout, a newer login, or a pair poll
				c := creds[rng.IntN(len(creds))]
				entered, release := gate.arm()
				done := make(chan loginResult, 1)
				go func() {
					p, err := b.LoginStep(context.Background(), stepCreds, map[string]string{"client_id": c[0], "client_secret": c[1]})
					done <- loginResult{p: p, err: err}
				}()
				waitLoginSignal(t, entered, "gated credential check")

				concurrent := rng.IntN(3)
				switch concurrent {
				case 0: // Logout wins
					if err := b.Logout(context.Background()); err != nil {
						t.Fatalf("seed=%v step=%d: Logout: %v", seed, step, err)
					}
					model = loginModel{gen: model.gen + 1}
					logoutDuringCheck++
					logouts++
				case 1: // A newer login wins
					c2 := creds[rng.IntN(len(creds))]
					p, err := b.LoginStep(context.Background(), stepCreds, map[string]string{"client_id": c2[0], "client_secret": c2[1]})
					if err != nil || p.Step != stepPair || p.UserCode != code || p.Error != "" {
						t.Fatalf("seed=%v step=%d: newer login = %+v, %v", seed, step, p, err)
					}
					model.clientID, model.secret, model.owner, model.pairing = c2[0], c2[1], "", true
					model.gen++
					loginDuringCheck++
				default: // A pair poll leaves the generation alone, so the gated login commits
					expectPoll(step)
					pollDuringCheck++
				}

				release()
				var got loginResult
				select {
				case got = <-done:
				case <-time.After(5 * time.Second):
					t.Fatalf("seed=%v step=%d: gated login did not return", seed, step)
				}
				if concurrent == 2 {
					if got.err != nil || got.p.Step != stepPair || got.p.UserCode != code || got.p.Error != "" {
						t.Fatalf("seed=%v step=%d: gated login after poll = %+v, %v", seed, step, got.p, got.err)
					}
					model.clientID, model.secret, model.owner, model.pairing = c[0], c[1], "", true
					model.gen++
					gatedCommitted++
				} else {
					if got.err != nil || got.p.Step != stepCreds || got.p.Error != msg("login.changed") {
						t.Fatalf("seed=%v step=%d: stale gated login = %+v, %v", seed, step, got.p, got.err)
					}
					gatedFenced++
				}

			case op < 70: // Pairing code from a stranger, or a poll when not waiting for one
				if model.owner == "" && model.pairing {
					msg := api.Message{
						ID:               fmt.Sprintf("m-%v-%d", seed, step),
						ConversationType: api.ConversationSingle,
						SenderStaffID:    "staff-pair",
						SenderNick:       ownerNick,
						Kind:             api.KindText,
					}
					msg.Text.Content = code
					if settled := b.handle(context.Background(), nil, model.gen, msg); !settled {
						t.Fatalf("seed=%v step=%d: pairing message was not settled", seed, step)
					}
					model.owner, model.pairing = "staff-pair", false
					pairings++
				} else {
					expectPoll(step)
				}

			case op < 85: // Logout
				if err := b.Logout(context.Background()); err != nil {
					t.Fatalf("seed=%v step=%d: Logout: %v", seed, step, err)
				}
				model = loginModel{gen: model.gen + 1}
				logouts++

			default: // Pair poll
				expectPoll(step)
			}
			checkModel(step)
		}
		srv.Close()
	}

	if loginsCommitted == 0 || logouts == 0 || logoutDuringCheck == 0 || loginDuringCheck == 0 ||
		pollDuringCheck == 0 || gatedCommitted == 0 || gatedFenced == 0 || pairings == 0 ||
		pollDone == 0 || pollPrompt == 0 || pollExpired == 0 ||
		gatedFenced != logoutDuringCheck+loginDuringCheck {
		t.Fatalf("vacuous property test coverage: logins=%d logouts=%d logoutDuringCheck=%d loginDuringCheck=%d pollDuringCheck=%d gatedCommitted=%d gatedFenced=%d pairings=%d pollDone=%d pollPrompt=%d pollExpired=%d",
			loginsCommitted, logouts, logoutDuringCheck, loginDuringCheck, pollDuringCheck, gatedCommitted, gatedFenced, pairings, pollDone, pollPrompt, pollExpired)
	}
}
