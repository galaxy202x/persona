package wecom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api/apitest"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func errIsCannotSend(err error) bool {
	var e *ext.Error
	return errors.As(err, &e) && e.Code == wire.ChannelErrorCodeCannotSend
}

type loginGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newLoginGate() *loginGate {
	return &loginGate{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *loginGate) block() {
	g.entered <- struct{}{}
	<-g.release
}

func (g *loginGate) unblock() {
	g.once.Do(func() { close(g.release) })
}

func sendParams(t *testing.T, ref, text string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(wire.ChannelSendParams{Contribution: ID, Ref: ref, Text: text, Kind: wire.ChannelSendKindAnswer})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestLogoutCancelsInFlightCredentialBinding verifies that a sign-out completing while a
// credential binding is still checking the robot cancels that binding instead of letting
// it resurrect credentials and a pairing code after logout returned.
func TestLogoutCancelsInFlightCredentialBinding(t *testing.T) {
	f := apitest.New(t)
	sec := &memSecrets{}
	gate := newLoginGate()
	var blockOnce sync.Once
	bot := New(Options{
		Hub:        &memHub{},
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(id, secret string) (*api.Client, error) {
			blockOnce.Do(gate.block)
			return api.New(f.Options(id, secret))
		},
	}, sec)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()
	t.Cleanup(func() {
		gate.unblock()
		cancel()
		<-runDone
	})

	done := make(chan error, 1)
	go func() {
		_, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
		done <- err
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		gate.unblock()
		t.Fatal("credential check did not start")
	}
	if err := bot.Logout(ctx); err != nil {
		gate.unblock()
		<-done
		t.Fatalf("Logout: %v", err)
	}
	gate.unblock()
	err := <-done
	if err == nil {
		t.Fatal("in-flight credential binding completed after logout")
	}
	if err.Error() != msg("login.canceled") {
		t.Fatalf("canceled binding error = %q, want %q", err.Error(), msg("login.canceled"))
	}
	f.WaitConnected(t) // the canceled credential check
	if raw, _ := sec.Load(ctx); len(raw) != 0 {
		t.Fatalf("logout secret resurrected by in-flight binding: %s", raw)
	}
	bot.mu.Lock()
	botID, owner, pairing := bot.st.BotID, bot.st.Owner, bot.pairing
	paused, pauseCount := bot.paused, bot.pauseCount
	bot.mu.Unlock()
	if botID != "" || owner != nil || pairing != nil || paused || pauseCount != 0 {
		t.Fatalf("state after canceled binding: botID=%q owner=%v pairing=%v paused=%v count=%d", botID, owner, pairing, paused, pauseCount)
	}
	if st := bot.Status(ctx); st.State != wire.ConnectorStateNotSignedIn || st.Error != msg("wecom.not_configured") {
		t.Fatalf("status after canceled binding = %+v", st)
	}

	// A fresh binding started after logout is not blocked by the earlier cancellation.
	p, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
	if err != nil || p.Kind != wire.ConnectorPromptKindDeviceCode || p.UserCode != code {
		t.Fatalf("binding after logout: %+v, %v", p, err)
	}
	f.WaitConnected(t) // credential check
	f.WaitConnected(t) // long-lived connection
}

// TestCredentialBindingCanceledByContextReturnsContextError verifies that canceling the
// login call while the credential check is in flight returns the context error instead of
// reporting the credentials as refused.
func TestCredentialBindingCanceledByContextReturnsContextError(t *testing.T) {
	entered := make(chan struct{}, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if _, _, err := c.Read(r.Context()); err != nil { // subscribe frame
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)

	bot := New(Options{
		Hub:        &memHub{},
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{
				BotID: id, Secret: secret,
				URL: "wss://" + srv.Listener.Addr().String() + "/", HTTP: srv.Client(),
				DialTimeout: 5 * time.Second, AnswerWait: 5 * time.Second,
			})
		},
	}, &memSecrets{})
	bot.mu.Lock()
	bot.loaded = true
	bot.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct {
		p   wire.ConnectorPrompt
		err error
	}, 1)
	go func() {
		p, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
		done <- struct {
			p   wire.ConnectorPrompt
			err error
		}{p, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("credential check never reached the server")
	}
	cancel()
	res := <-done
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("LoginStep canceled during credential check = (%+v, %v), want context.Canceled", res.p, res.err)
	}
	if res.p.Step != "" || res.p.Error != "" {
		t.Fatalf("canceled LoginStep returned a prompt: %+v", res.p)
	}
	bot.mu.Lock()
	paused, count := bot.paused, bot.pauseCount
	bot.mu.Unlock()
	if paused || count != 0 {
		t.Fatalf("pause leaked after canceled credential check: paused=%v count=%d", paused, count)
	}
}

// TestSendWhileDisconnectedIsRetryableAndDeliveredAfterReconnect verifies that a channel.send
// while the bound, paired robot's long connection is temporarily down reports a retryable
// failure rather than cannot_send, so the hub retries the same ref and it is delivered once
// the connection returns.
func TestSendWhileDisconnectedIsRetryableAndDeliveredAfterReconnect(t *testing.T) {
	f := apitest.New(t)
	sec := &memSecrets{}
	var gateMu sync.Mutex
	var gate *loginGate
	var gates []*loginGate
	bot := New(Options{
		Hub:        &memHub{},
		KickedWait: time.Hour,
		Code:       func() string { return code },
		NewClient: func(id, secret string) (*api.Client, error) {
			gateMu.Lock()
			g := gate
			gate = nil
			gateMu.Unlock()
			if g != nil {
				g.block()
			}
			return api.New(f.Options(id, secret))
		},
	}, sec)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(ctx)
	}()
	t.Cleanup(func() {
		for _, g := range gates {
			g.unblock()
		}
		cancel()
		<-runDone
	})

	if p, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret}); err != nil || p.Kind != wire.ConnectorPromptKindDeviceCode {
		t.Fatalf("LoginStep: %+v, %v", p, err)
	}
	f.WaitConnected(t)
	f.WaitConnected(t)
	apitest.Eventually(t, "session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	f.Text(t, "m-pair", ownerID, code)
	apitest.Eventually(t, "paired", func() bool { return bot.Status(ctx).State == wire.ConnectorStateOk })

	// Pause the live connection by starting a credential check with a wrong secret; hold it
	// inside NewClient so the robot is bound and paired but has no session.
	g := newLoginGate()
	gates = append(gates, g)
	gateMu.Lock()
	gate = g
	gateMu.Unlock()
	loginDone := make(chan error, 1)
	go func() {
		_, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": "wrong-secret"})
		loginDone <- err
	}()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		g.unblock()
		t.Fatal("credential check did not start")
	}
	bot.mu.Lock()
	sessionNil := bot.session == nil
	paired := bot.st.Owner != nil
	bot.mu.Unlock()
	if !sessionNil || !paired {
		t.Fatalf("while credential check is paused: session nil=%v paired=%v", sessionNil, paired)
	}

	p := &program{bot: bot}
	raw := sendParams(t, "ref-reconnect", "answer while reconnecting")
	before := len(f.Sent())
	_, err := p.channel(ctx, "send", raw)
	if err == nil {
		t.Fatal("channel.send succeeded while disconnected")
	}
	if errIsCannotSend(err) {
		t.Fatalf("channel.send while transiently disconnected returned cannot_send: %v", err)
	}
	var sf sendFailed
	if !errors.As(err, &sf) {
		t.Fatalf("channel.send while disconnected = %v, want retryable sendFailed", err)
	}
	if got := len(f.Sent()) - before; got != 0 {
		t.Fatalf("disconnected send delivered %d messages, want 0", got)
	}

	// Let the credential check fail; the existing binding resumes its long connection.
	g.unblock()
	if err := <-loginDone; err != nil {
		t.Fatalf("failed credential check returned error: %v", err)
	}
	f.WaitConnected(t)
	apitest.Eventually(t, "resumed session", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.session != nil
	})
	if _, err := p.channel(ctx, "send", raw); err != nil {
		t.Fatalf("retry after reconnect: %v", err)
	}
	if got := len(f.Sent()) - before; got != 1 {
		t.Fatalf("retry after reconnect delivered %d messages, want 1", got)
	}
}

// TestBindingAndSendLifecycleSeededProperty runs bounded seeded state sequences over the
// binding and send lifecycle (login, logout during an in-flight binding, failed delete,
// pairing, connected sends, kicked sends, and sends without a binding) and checks state,
// persistence, status, and error-classification invariants after every step.
func TestBindingAndSendLifecycleSeededProperty(t *testing.T) {
	type coverage struct {
		logins            int
		loginsAfterLogout int
		canceledLogins    int
		logouts           int
		deleteFailures    int
		pairs             int
		sendsConnected    int
		kicks             int
		sendsDisconnected int
		sendsUnbound      int
	}
	var cov coverage

	const (
		seeds = 16
		steps = 24
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed*37+11, seed*101+7))
			f := apitest.New(t)
			sec := &failingSecrets{}
			hub := &memHub{}
			var gateMu sync.Mutex
			var gate *loginGate
			var gates []*loginGate
			bot := New(Options{
				Hub:        hub,
				KickedWait: time.Hour,
				Code:       func() string { return code },
				NewClient: func(id, secret string) (*api.Client, error) {
					gateMu.Lock()
					g := gate
					gate = nil
					gateMu.Unlock()
					if g != nil {
						g.block()
					}
					return api.New(f.Options(id, secret))
				},
			}, sec)
			ctx, cancel := context.WithCancel(context.Background())
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				bot.Run(ctx)
			}()
			t.Cleanup(func() {
				for _, g := range gates {
					g.unblock()
				}
				cancel()
				<-runDone
			})
			p := &program{bot: bot}

			var (
				bound     bool
				paired    bool
				kicked    bool
				sawLogout bool
				msgSeq    int
			)

			waitSession := func() {
				t.Helper()
				apitest.Eventually(t, "connected session", func() bool {
					bot.mu.Lock()
					defer bot.mu.Unlock()
					return bot.session != nil
				})
			}

			doLogin := func(step int) {
				t.Helper()
				pr, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
				if err != nil || pr.Kind != wire.ConnectorPromptKindDeviceCode || pr.UserCode != code {
					t.Fatalf("seed %d step %d: LoginStep = %+v, %v", seed, step, pr, err)
				}
				f.WaitConnected(t) // credential check
				f.WaitConnected(t) // long-lived connection
				waitSession()
				if !bound && sawLogout {
					cov.loginsAfterLogout++
				}
				bound, paired, kicked = true, false, false
				cov.logins++
			}

			doCanceledLogin := func(step int) {
				t.Helper()
				g := newLoginGate()
				gates = append(gates, g)
				gateMu.Lock()
				gate = g
				gateMu.Unlock()
				done := make(chan error, 1)
				go func() {
					_, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
					done <- err
				}()
				select {
				case <-g.entered:
				case <-time.After(5 * time.Second):
					gateMu.Lock()
					gate = nil
					gateMu.Unlock()
					g.unblock()
					t.Fatal("credential check did not start")
				}
				if err := bot.Logout(ctx); err != nil {
					g.unblock()
					<-done
					t.Fatalf("seed %d step %d: Logout during binding: %v", seed, step, err)
				}
				g.unblock()
				if err := <-done; err == nil || err.Error() != msg("login.canceled") {
					t.Fatalf("seed %d step %d: canceled binding err = %v, want %q", seed, step, err, msg("login.canceled"))
				}
				f.WaitConnected(t) // the canceled credential check
				bound, paired, kicked, sawLogout = false, false, false, true
				cov.canceledLogins++
			}

			doLogout := func(step int, failDelete bool) {
				t.Helper()
				sec.mu.Lock()
				if failDelete {
					sec.failDelete = errors.New("delete failed")
				} else {
					sec.failDelete = nil
				}
				sec.mu.Unlock()
				err := bot.Logout(ctx)
				sec.mu.Lock()
				sec.failDelete = nil
				sec.mu.Unlock()
				if failDelete {
					if err == nil {
						t.Fatalf("seed %d step %d: Logout ignored delete failure", seed, step)
					}
					if !bound || !paired || kicked {
						t.Fatalf("seed %d step %d: delete-failure logout used outside connected paired state", seed, step)
					}
					f.WaitConnected(t) // resumed connection
					waitSession()
					cov.deleteFailures++
					return
				}
				if err != nil {
					t.Fatalf("seed %d step %d: Logout: %v", seed, step, err)
				}
				bound, paired, kicked, sawLogout = false, false, false, true
				cov.logouts++
			}

			doPair := func(step int) {
				t.Helper()
				msgSeq++
				id := fmt.Sprintf("pair-%d-%d", seed, msgSeq)
				before := len(f.Sent())
				f.Text(t, id, ownerID, code)
				apitest.Eventually(t, "paired", func() bool {
					return len(f.Sent()) > before && bot.Status(ctx).State == wire.ConnectorStateOk
				})
				paired = true
				cov.pairs++
			}

			doKick := func(step int) {
				t.Helper()
				f.Kick(t)
				apitest.Eventually(t, "kicked wait", func() bool {
					bot.mu.Lock()
					session := bot.session
					problem := bot.problem
					bot.mu.Unlock()
					return session == nil && problem == msg("wecom.kicked")
				})
				kicked = true
				cov.kicks++
			}

			doSend := func(step int, want string) {
				t.Helper()
				raw := sendParams(t, fmt.Sprintf("send-%d-%d", seed, step), "lifecycle property")
				before := len(f.Sent())
				_, err := p.channel(ctx, "send", raw)
				switch want {
				case "connected":
					if err != nil {
						t.Fatalf("seed %d step %d: connected send: %v", seed, step, err)
					}
					if got := len(f.Sent()) - before; got != 1 {
						t.Fatalf("seed %d step %d: connected send delivered %d, want 1", seed, step, got)
					}
					cov.sendsConnected++
				case "disconnected":
					var sf sendFailed
					if err == nil || errIsCannotSend(err) || !errors.As(err, &sf) {
						t.Fatalf("seed %d step %d: disconnected send = %v, want retryable sendFailed", seed, step, err)
					}
					if got := len(f.Sent()) - before; got != 0 {
						t.Fatalf("seed %d step %d: disconnected send delivered %d, want 0", seed, step, got)
					}
					cov.sendsDisconnected++
				case "unbound":
					if !errIsCannotSend(err) {
						t.Fatalf("seed %d step %d: unbound/unpaired send = %v, want cannot_send", seed, step, err)
					}
					if got := len(f.Sent()) - before; got != 0 {
						t.Fatalf("seed %d step %d: unbound send delivered %d, want 0", seed, step, got)
					}
					cov.sendsUnbound++
				}
			}

			for step := range steps {
				op := rng.IntN(100)
				switch {
				case !bound:
					switch {
					case op < 45:
						doLogin(step)
					case op < 80:
						doCanceledLogin(step)
					default:
						doSend(step, "unbound")
					}
				case !paired && !kicked:
					switch {
					case op < 20:
						doLogin(step)
					case op < 55:
						doPair(step)
					case op < 75:
						doLogout(step, false)
					default:
						doSend(step, "unbound")
					}
				case kicked:
					switch {
					case op < 45:
						doSend(step, "disconnected")
					case op < 65:
						doLogout(step, false)
					case op < 90:
						doLogin(step)
					default:
						doCanceledLogin(step)
					}
				default:
					switch {
					case op < 30:
						doSend(step, "connected")
					case op < 50:
						doKick(step)
					case op < 65:
						doLogout(step, false)
					case op < 75:
						doLogout(step, true)
					case op < 90:
						doLogin(step)
					default:
						doCanceledLogin(step)
					}
				}

				// Post-call invariants from observed state.
				bot.mu.Lock()
				gotBound := bot.st.BotID != ""
				gotPaired := bot.st.Owner != nil
				gotPairing := bot.pairing != nil
				gotPaused, gotPauseCount := bot.paused, bot.pauseCount
				gotSession := bot.session
				bot.mu.Unlock()
				if gotBound != bound || gotPaired != paired {
					t.Fatalf("seed %d step %d: bound/paired = (%v,%v), want (%v,%v)", seed, step, gotBound, gotPaired, bound, paired)
				}
				if gotPairing != (bound && !paired) {
					t.Fatalf("seed %d step %d: pairing active=%v, want %v", seed, step, gotPairing, bound && !paired)
				}
				if gotPaused || gotPauseCount != 0 {
					t.Fatalf("seed %d step %d: pause leaked paused=%v count=%d", seed, step, gotPaused, gotPauseCount)
				}
				if paired && !kicked && gotSession == nil {
					t.Fatalf("seed %d step %d: paired connected state has no session", seed, step)
				}
				if (!bound || kicked) && gotSession != nil {
					t.Fatalf("seed %d step %d: session present while bound=%v kicked=%v", seed, step, bound, kicked)
				}
				rawSecret, _ := sec.Load(ctx)
				if (len(rawSecret) > 0) != bound {
					t.Fatalf("seed %d step %d: persisted secret present=%v, want %v", seed, step, len(rawSecret) > 0, bound)
				}
				if bound {
					var st state
					if err := json.Unmarshal(rawSecret, &st); err != nil {
						t.Fatalf("seed %d step %d: persisted state unreadable: %v", seed, step, err)
					}
					if st.BotID != apitest.BotID || (st.Owner != nil) != paired {
						t.Fatalf("seed %d step %d: persisted state bot=%q owner=%v, want paired=%v", seed, step, st.BotID, st.Owner, paired)
					}
				}
				st := bot.Status(ctx)
				switch {
				case !bound:
					if st.State != wire.ConnectorStateNotSignedIn || st.Error != msg("wecom.not_configured") {
						t.Fatalf("seed %d step %d: unbound status = %+v", seed, step, st)
					}
				case !paired:
					if st.State != wire.ConnectorStateNotSignedIn || st.Error != msg("wecom.not_paired") {
						t.Fatalf("seed %d step %d: unpaired status = %+v", seed, step, st)
					}
				case kicked:
					if st.State != wire.ConnectorStateError || st.Error != msg("wecom.kicked") {
						t.Fatalf("seed %d step %d: kicked status = %+v", seed, step, st)
					}
				default:
					if st.State != wire.ConnectorStateOk || st.Error != "" {
						t.Fatalf("seed %d step %d: paired status = %+v", seed, step, st)
					}
				}
			}
		})
	}

	t.Logf("binding and send lifecycle coverage: %+v", cov)
	if cov.logins == 0 || cov.loginsAfterLogout == 0 || cov.canceledLogins == 0 ||
		cov.logouts == 0 || cov.deleteFailures == 0 || cov.pairs == 0 ||
		cov.sendsConnected == 0 || cov.kicks == 0 || cov.sendsDisconnected == 0 || cov.sendsUnbound == 0 {
		t.Fatalf("anti-vacuity failure: incomplete binding/send lifecycle coverage: %+v", cov)
	}
}
