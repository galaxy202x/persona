package larksync

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
	"pgregory.net/rapid"
)

type fencingHookUserAuth struct {
	larksyncwire.UserAuth
	onExchange    func(ctx context.Context, app larksyncwire.App, code, redirectURI, verifier string) (larksyncwire.Token, error)
	onDeviceBegin func(ctx context.Context, app larksyncwire.App, scopes []string) (larksyncwire.DeviceChallenge, error)
	onDevicePoll  func(ctx context.Context, app larksyncwire.App, deviceCode string) (larksyncwire.DevicePoll, error)
}

func (h *fencingHookUserAuth) Exchange(ctx context.Context, app larksyncwire.App, code, redirectURI, verifier string) (larksyncwire.Token, error) {
	if h.onExchange != nil {
		return h.onExchange(ctx, app, code, redirectURI, verifier)
	}
	return h.UserAuth.Exchange(ctx, app, code, redirectURI, verifier)
}

func (h *fencingHookUserAuth) DeviceBegin(ctx context.Context, app larksyncwire.App, scopes []string) (larksyncwire.DeviceChallenge, error) {
	if h.onDeviceBegin != nil {
		return h.onDeviceBegin(ctx, app, scopes)
	}
	return h.UserAuth.DeviceBegin(ctx, app, scopes)
}

func (h *fencingHookUserAuth) DevicePoll(ctx context.Context, app larksyncwire.App, deviceCode string) (larksyncwire.DevicePoll, error) {
	if h.onDevicePoll != nil {
		return h.onDevicePoll(ctx, app, deviceCode)
	}
	return h.UserAuth.DevicePoll(ctx, app, deviceCode)
}

func TestLarkSyncCallbackConsumesStateAtomically(t *testing.T) {
	t.Run("concurrent_callbacks_exchange_once", func(t *testing.T) {
		w := newServiceWorld(t)
		w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
		ctx := t.Context()

		if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
			t.Fatalf("authorize: %v", err)
		}
		state := w.ua.authorized[0].State

		entered := make(chan struct{})
		release := make(chan struct{})
		var exchangeCalls atomic.Int32
		w.svc.userAuth = &fencingHookUserAuth{
			UserAuth: w.ua,
			onExchange: func(_ context.Context, _ larksyncwire.App, code, _, _ string) (larksyncwire.Token, error) {
				if exchangeCalls.Add(1) == 1 {
					close(entered)
					<-release
				}
				return larksyncwire.Token{
					AccessToken: "acc-" + code, RefreshToken: "ref-" + code,
					ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_race", TenantKey: "tk",
					Scopes: larksyncwire.ScopesDocs,
				}, nil
			},
		}

		const workers = 4
		errs := make([]error, workers)
		attempted := make(chan struct{}, workers-1)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = w.svc.callback(ctx, state, "c1")
		}()
		<-entered

		for i := 1; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = w.svc.callback(ctx, state, "c1")
				attempted <- struct{}{}
			}(i)
		}
		// Let every concurrent caller reach the callback (so it races the in-flight Exchange) before releasing the
		// first one: a channel orders this deterministically instead of a fixed sleep.
		for i := 1; i < workers; i++ {
			<-attempted
		}
		close(release)
		wg.Wait()

		if got := exchangeCalls.Load(); got != 1 {
			t.Fatalf("Exchange calls = %d, want 1", got)
		}
		succeeded, stateErrs := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, errState):
				stateErrs++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}
		if succeeded != 1 || stateErrs != workers-1 {
			t.Fatalf("succeeded=%d stateErrs=%d errs=%v, want 1 success and %d errState", succeeded, stateErrs, errs, workers-1)
		}
	})

	t.Run("adopt_failure_still_consumes_state", func(t *testing.T) {
		w := newServiceWorld(t)
		w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
		ctx := t.Context()

		if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
			t.Fatalf("authorize: %v", err)
		}
		state := w.ua.authorized[0].State
		// First code returns a malformed token (empty RefreshToken -> adoptAs returns errExchange).
		w.ua.exchange["bad"] = larksyncwire.Token{AccessToken: "acc", OpenID: "ou_bad"}
		w.ua.exchange["good"] = larksyncwire.Token{
			AccessToken: "acc", RefreshToken: "ref", ExpiresAt: w.now().Add(time.Hour),
			OpenID: "ou_good", TenantKey: "tk", Scopes: larksyncwire.ScopesDocs,
		}
		if err := w.svc.callback(ctx, state, "bad"); !errors.Is(err, errExchange) {
			t.Fatalf("callback(bad) = %v, want errExchange", err)
		}
		// Replaying the same single-use state with a second code must be refused as errState.
		if err := w.svc.callback(ctx, state, "good"); !errors.Is(err, errState) {
			t.Fatalf("replay callback(good) after adopt failure = %v, want errState", err)
		}
	})
}

func TestLarkSyncStaleAuthDoesNotClobberNewerPending(t *testing.T) {
	t.Run("stale_browser_callback_preserves_newer_pending", func(t *testing.T) {
		w := newServiceWorld(t)
		w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
		ctx := t.Context()

		if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
			t.Fatalf("authorize #1: %v", err)
		}
		state1 := w.ua.authorized[0].State

		var state2 string
		w.svc.userAuth = &fencingHookUserAuth{
			UserAuth: w.ua,
			onExchange: func(ectx context.Context, _ larksyncwire.App, _, _, _ string) (larksyncwire.Token, error) {
				// Start a newer authorization while callback #1 is exchanging its code.
				w.advance(time.Second)
				if _, err := w.svc.authorize(ectx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
					return larksyncwire.Token{}, err
				}
				state2 = w.ua.authorized[1].State
				return larksyncwire.Token{
					AccessToken: "acc-1", RefreshToken: "ref-1", ExpiresAt: w.now().Add(2 * time.Hour),
					OpenID: "ou_1", TenantKey: "tk", Scopes: larksyncwire.ScopesDocs,
				}, nil
			},
		}

		if err := w.svc.callback(ctx, state1, "c1"); err != nil {
			t.Fatalf("callback #1: %v", err)
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p := st.binding(pendingKey(larksyncwire.PrimaryBot))
		if p == nil || p.AuthState != state2 {
			t.Fatalf("newer pending auth clobbered: got %+v, want AuthState=%q", p, state2)
		}
	})

	for _, tc := range []struct {
		name string
		poll larksyncwire.DevicePoll
	}{
		{"device_expired", larksyncwire.DevicePoll{Status: larksyncwire.DeviceExpired}},
		{"device_denied", larksyncwire.DevicePoll{Status: larksyncwire.DeviceDenied}},
		{"device_slow_down", larksyncwire.DevicePoll{Status: larksyncwire.DeviceSlowDown}},
		{"device_done", larksyncwire.DevicePoll{
			Status: larksyncwire.DeviceDone,
			Token: larksyncwire.Token{
				AccessToken: "dev-acc", RefreshToken: "dev-ref",
				OpenID: "ou_dev", TenantKey: "tk", Scopes: larksyncwire.ScopesDocs,
			},
		}},
	} {
		t.Run("stale_device_poll_"+tc.name+"_preserves_newer_pending", func(t *testing.T) {
			w := newServiceWorld(t)
			w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true}
			ctx := t.Context()

			var seq atomic.Int32
			hook := &fencingHookUserAuth{
				UserAuth: w.ua,
				onDeviceBegin: func(_ context.Context, _ larksyncwire.App, _ []string) (larksyncwire.DeviceChallenge, error) {
					n := seq.Add(1)
					return larksyncwire.DeviceChallenge{
						DeviceCode: "dev-code-" + string(rune('0'+n)),
						URL:        "https://accounts.example.com/device",
						UserCode:   "UC-" + string(rune('0'+n)),
						ExpiresIn:  300,
						Interval:   5,
					}, nil
				},
			}
			w.svc.userAuth = hook

			if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
				t.Fatalf("device authorize #1: %v", err)
			}
			var newerStarted time.Time
			var newerDeviceEnc string
			hook.onDevicePoll = func(pctx context.Context, _ larksyncwire.App, deviceCode string) (larksyncwire.DevicePoll, error) {
				if deviceCode != "dev-code-1" {
					t.Errorf("deviceCode = %q, want dev-code-1", deviceCode)
				}
				// Start device authorization #2 while poll #1 is in flight.
				w.advance(time.Second)
				if _, err := w.svc.authorize(pctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
					return larksyncwire.DevicePoll{}, err
				}
				st, err := w.svc.load(pctx)
				if err != nil {
					return larksyncwire.DevicePoll{}, err
				}
				p := st.binding(pendingKey(larksyncwire.PrimaryBot))
				newerStarted = p.AuthStartedAt
				newerDeviceEnc = p.AuthDeviceEnc
				return tc.poll, nil
			}

			if _, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot); err != nil {
				t.Fatalf("pollDevice: %v", err)
			}
			st, err := w.svc.load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			p := st.binding(pendingKey(larksyncwire.PrimaryBot))
			if p == nil || !p.AuthStartedAt.Equal(newerStarted) || p.AuthDeviceEnc != newerDeviceEnc {
				t.Fatalf("newer device pending auth clobbered: got %+v, want started=%v", p, newerStarted)
			}
			if p.AuthInterval != 5 {
				t.Fatalf("newer device AuthInterval = %d, want untouched 5", p.AuthInterval)
			}
		})
	}
}

func TestLarkSyncPendingAuthFencingProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		w := newServiceWorld(t)
		ctx := context.Background()
		useDevice := rapid.Bool().Draw(rt, "use_device")
		startNewer := rapid.Bool().Draw(rt, "start_newer_midflight")

		if !useDevice {
			w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
			if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
				rt.Fatalf("authorize #1: %v", err)
			}
			state1 := w.ua.authorized[0].State
			outcome := rapid.SampledFrom([]string{"ok", "exchange_err", "incomplete_token"}).Draw(rt, "outcome")
			var state2 string
			var exchangeCount atomic.Int32
			w.svc.userAuth = &fencingHookUserAuth{
				UserAuth: w.ua,
				onExchange: func(ectx context.Context, _ larksyncwire.App, _, _, _ string) (larksyncwire.Token, error) {
					exchangeCount.Add(1)
					if startNewer {
						w.advance(time.Second)
						if _, err := w.svc.authorize(ectx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
							return larksyncwire.Token{}, err
						}
						state2 = w.ua.authorized[len(w.ua.authorized)-1].State
					}
					switch outcome {
					case "exchange_err":
						return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "exchange", Msg: "bad"}
					case "incomplete_token":
						return larksyncwire.Token{AccessToken: "acc", OpenID: "ou_x"}, nil
					default:
						return larksyncwire.Token{
							AccessToken: "acc", RefreshToken: "ref", ExpiresAt: w.now().Add(time.Hour),
							OpenID: "ou_ok", TenantKey: "tk", Scopes: larksyncwire.ScopesDocs,
						}, nil
					}
				},
			}

			_ = w.svc.callback(ctx, state1, "c1")
			// Replay of state1 must always fail with errState and never invoke Exchange again.
			if err := w.svc.callback(ctx, state1, "c2"); !errors.Is(err, errState) {
				rt.Fatalf("replay of state1 = %v, want errState", err)
			}
			if got := exchangeCount.Load(); got != 1 {
				rt.Fatalf("Exchange invoked %d times for one state, want 1", got)
			}
			st, err := w.svc.load(ctx)
			if err != nil {
				rt.Fatalf("load: %v", err)
			}
			p := st.binding(pendingKey(larksyncwire.PrimaryBot))
			if startNewer {
				if p == nil || p.AuthState != state2 {
					rt.Fatalf("newer pending auth %q lost after stale callback: got %+v", state2, p)
				}
			} else if p != nil {
				rt.Fatalf("consumed pending auth remained: %+v", p)
			}
			return
		}

		// Device flow property
		w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true}
		var seq atomic.Int32
		hook := &fencingHookUserAuth{
			UserAuth: w.ua,
			onDeviceBegin: func(_ context.Context, _ larksyncwire.App, _ []string) (larksyncwire.DeviceChallenge, error) {
				n := seq.Add(1)
				return larksyncwire.DeviceChallenge{
					DeviceCode: "dev-" + string(rune('a'+n)),
					URL:        "https://accounts.example.com/device",
					UserCode:   "UC",
					ExpiresIn:  300,
					Interval:   5,
				}, nil
			},
		}
		w.svc.userAuth = hook
		if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
			rt.Fatalf("device authorize #1: %v", err)
		}
		status := rapid.SampledFrom([]string{
			larksyncwire.DevicePending, larksyncwire.DeviceSlowDown,
			larksyncwire.DeviceExpired, larksyncwire.DeviceDenied, larksyncwire.DeviceDone,
		}).Draw(rt, "device_status")
		var newerEnc string
		hook.onDevicePoll = func(pctx context.Context, _ larksyncwire.App, _ string) (larksyncwire.DevicePoll, error) {
			if startNewer {
				w.advance(time.Second)
				if _, err := w.svc.authorize(pctx, larksyncwire.PrimaryBot, testRedirect, ""); err != nil {
					return larksyncwire.DevicePoll{}, err
				}
				st, err := w.svc.load(pctx)
				if err != nil {
					return larksyncwire.DevicePoll{}, err
				}
				newerEnc = st.binding(pendingKey(larksyncwire.PrimaryBot)).AuthDeviceEnc
			}
			if status == larksyncwire.DeviceDone {
				return larksyncwire.DevicePoll{
					Status: status,
					Token: larksyncwire.Token{
						AccessToken: "a", RefreshToken: "r", ExpiresAt: w.now().Add(time.Hour),
						OpenID: "ou_d", TenantKey: "tk", Scopes: larksyncwire.ScopesDocs,
					},
				}, nil
			}
			return larksyncwire.DevicePoll{Status: status}, nil
		}
		if _, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot); err != nil {
			rt.Fatalf("pollDevice: %v", err)
		}
		st, err := w.svc.load(ctx)
		if err != nil {
			rt.Fatalf("load: %v", err)
		}
		p := st.binding(pendingKey(larksyncwire.PrimaryBot))
		if startNewer {
			if p == nil || p.AuthDeviceEnc != newerEnc || p.AuthInterval != 5 {
				rt.Fatalf("newer device auth mutated/dropped by stale poll(%s): got %+v", status, p)
			}
		} else if status == larksyncwire.DeviceExpired || status == larksyncwire.DeviceDenied || status == larksyncwire.DeviceDone {
			if p != nil {
				rt.Fatalf("terminal poll(%s) left pending binding behind: %+v", status, p)
			}
		}
	})
}
