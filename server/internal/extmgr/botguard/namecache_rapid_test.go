package botguard

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"pgregory.net/rapid"
)

// TestNameCacheScopeBreakerAndIsolationRapid exercises randomized sequences of apps, domains,
// legacy non-identity clients, openIDs, response kinds (success, empty, transient errors,
// definitive errors, and 99991672 scope-denied errors), fallback functions, and clock advances
// to verify cross-app isolation, per-app 99991672 breaker suppression/re-probing, once-per-window
// warning logs, fallback non-caching, and bounded capacity invariants.
func TestNameCacheScopeBreakerAndIsolationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var cache NameCache
		now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		logsThisStep := 0
		cache.SetLogf(func(string, ...any) {
			logsThisStep++
		})

		type scopeSpec struct {
			legacy bool
			appID  string
			domain string
		}
		scopes := []scopeSpec{
			{appID: "cli_app_0", domain: "https://open.feishu.cn"},
			{appID: "cli_app_1", domain: "https://open.feishu.cn"},
			{appID: "cli_app_0", domain: "https://open.larksuite.com"},
			{legacy: true},
		}

		steps := rapid.IntRange(1, 100).Draw(rt, "steps")
		userPool := rapid.IntRange(2, 12).Draw(rt, "user_pool")

		// Reference model for per-scope breaker windows to verify isolation and logging.
		modelBreakerUntil := map[nameScope]time.Time{}

		for i := 0; i < steps; i++ {
			advanceSec := rapid.IntRange(0, 2100).Draw(rt, fmt.Sprintf("adv_%d", i))
			now = now.Add(time.Duration(advanceSec) * time.Second)

			spec := scopes[rapid.IntRange(0, len(scopes)-1).Draw(rt, fmt.Sprintf("scope_%d", i))]
			scope := nameScope{appID: spec.appID, domain: spec.domain}
			if spec.legacy {
				scope = nameScope{}
			}
			uid := fmt.Sprintf("ou_%d", rapid.IntRange(0, userPool-1).Draw(rt, fmt.Sprintf("uid_%d", i)))
			key := nameCacheKey{scope: scope, openID: uid}

			outcome := rapid.SampledFrom([]string{
				"ok", "empty", "transient_500", "transient_429",
				"def_41050", "def_99992361", "def_41012", "def_40001",
				"scope_99991672", "scope_99991672_text",
			}).Draw(rt, fmt.Sprintf("outcome_%d", i))

			wantFallback := rapid.SampledFrom([]string{"", "Someone", "Owner"}).Draw(rt, fmt.Sprintf("fb_%d", i))
			wantName := fmt.Sprintf("Name-%s-%s-%s", scope.appID, scope.domain, uid)

			cache.mu.Lock()
			prevEntry, wasPos := cache.scopedNames[key]
			prevMiss, hadMiss := cache.scopedMisses[key]
			missActive := hadMiss && now.Before(prevMiss.exp)
			cache.mu.Unlock()

			prevBreakerUntil := modelBreakerUntil[scope]
			breakerActive := !prevBreakerUntil.IsZero() && now.Before(prevBreakerUntil)

			called := false
			logsThisStep = 0
			respond := func(_ context.Context, _ string) (string, error) {
				called = true
				switch outcome {
				case "ok":
					return wantName, nil
				case "empty":
					return "  ", nil
				case "transient_500":
					return "", &botcard.APIError{Op: "user", Code: 500, Msg: "server error"}
				case "transient_429":
					return "", &botcard.APIError{Op: "user", Code: 99991400, Msg: "rate limited"}
				case "def_41050":
					return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible"}
				case "def_99992361":
					return "", &botcard.APIError{Op: "user", Code: 99992361, Msg: "cross app"}
				case "def_41012":
					return "", &botcard.APIError{Op: "user", Code: 41012, Msg: "no such user"}
				case "def_40001":
					return "", &botcard.APIError{Op: "user", Code: 40001, Msg: "invalid param"}
				case "scope_99991672":
					return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "missing scope"}
				default:
					return "", errors.New("feishu user: 99991672 missing contact scope")
				}
			}

			var client UserNameReader
			if spec.legacy {
				client = &legacyUserNameClient{fn: respond}
			} else {
				client = &fakeClient{appID: spec.appID, domain: spec.domain, userNameFn: respond}
			}

			got := cache.Resolve(context.Background(), client, uid, clock, func() string { return wantFallback })

			switch {
			case wasPos:
				if called || got != prevEntry.name || logsThisStep != 0 {
					rt.Fatalf("step %d positive hit violated: called=%t got=%q want=%q logs=%d", i, called, got, prevEntry.name, logsThisStep)
				}
			case breakerActive:
				if called || got != wantFallback || logsThisStep != 0 {
					rt.Fatalf("step %d active breaker violated: called=%t got=%q want=%q logs=%d", i, called, got, wantFallback, logsThisStep)
				}
			case missActive:
				if called || got != wantFallback || logsThisStep != 0 {
					rt.Fatalf("step %d active negative cache violated: called=%t got=%q want=%q logs=%d", i, called, got, wantFallback, logsThisStep)
				}
			default:
				if !called {
					rt.Fatalf("step %d expected upstream probe for uncached (%v, %s)", i, scope, uid)
				}
				cache.mu.Lock()
				_, nowPos := cache.scopedNames[key]
				_, nowMiss := cache.scopedMisses[key]
				cache.mu.Unlock()
				switch outcome {
				case "ok":
					if got != wantName || !nowPos || nowMiss || logsThisStep != 0 {
						rt.Fatalf("step %d ok violated: got=%q want=%q pos=%t miss=%t logs=%d", i, got, wantName, nowPos, nowMiss, logsThisStep)
					}
					delete(modelBreakerUntil, scope)
				case "empty", "transient_500", "transient_429":
					if got != wantFallback || nowPos || nowMiss || logsThisStep != 0 {
						rt.Fatalf("step %d transient violated: got=%q want=%q pos=%t miss=%t logs=%d", i, got, wantFallback, nowPos, nowMiss, logsThisStep)
					}
				case "scope_99991672", "scope_99991672_text":
					if got != wantFallback || nowPos || nowMiss || logsThisStep != 1 {
						rt.Fatalf("step %d scope breaker trip violated: got=%q want=%q pos=%t miss=%t logs=%d", i, got, wantFallback, nowPos, nowMiss, logsThisStep)
					}
					modelBreakerUntil[scope] = now.Add(NameScopeBreakerTTL)
				default:
					if got != wantFallback || nowPos || !nowMiss || logsThisStep != 0 {
						rt.Fatalf("step %d definitive miss violated: got=%q want=%q pos=%t miss=%t logs=%d", i, got, wantFallback, nowPos, nowMiss, logsThisStep)
					}
				}
			}

			// Verify strict bounds and primary-scope mirror lockstep at every step.
			cache.mu.Lock()
			if len(cache.scopedNames) > NamesCap || len(cache.scopedOrder) != len(cache.scopedNames) {
				rt.Fatalf("step %d scoped positive bounds violated: names=%d order=%d", i, len(cache.scopedNames), len(cache.scopedOrder))
			}
			if len(cache.names) > NamesCap || len(cache.order) != len(cache.names) {
				rt.Fatalf("step %d primary mirror bounds violated: names=%d order=%d", i, len(cache.names), len(cache.order))
			}
			if len(cache.scopedMisses) > NameMissesCap || len(cache.misses) > NameMissesCap {
				rt.Fatalf("step %d negative bounds violated: scoped=%d primary=%d", i, len(cache.scopedMisses), len(cache.misses))
			}
			if len(cache.scopeState) > ScopeBreakersCap {
				rt.Fatalf("step %d scopeState bounds violated: %d > %d", i, len(cache.scopeState), ScopeBreakersCap)
			}
			if len(cache.inflight) != 0 {
				rt.Fatalf("step %d leaked inflight entries: %d", i, len(cache.inflight))
			}
			cache.mu.Unlock()
		}
	})
}

// TestNameCacheCapacityBoundsMultiScopeRapid verifies that positive cache, negative cache,
// and per-scope breaker maps stay strictly bounded when churning past their capacities
// across many distinct apps and openIDs.
func TestNameCacheCapacityBoundsMultiScopeRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var cache NameCache
		cache.SetLogf(func(string, ...any) {})
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		kind := rapid.SampledFrom([]string{"positive", "negative", "breaker"}).Draw(rt, "kind")
		extra := rapid.IntRange(1, 30).Draw(rt, "extra")

		var total int
		switch kind {
		case "positive":
			total = NamesCap + extra
		case "negative":
			total = NameMissesCap + extra
		default:
			total = ScopeBreakersCap + extra
		}

		for i := 0; i < total; i++ {
			now = now.Add(time.Millisecond)
			appID := fmt.Sprintf("cli_cap_%d", i%300)
			if kind == "breaker" {
				appID = fmt.Sprintf("cli_brk_%d", i)
			}
			uid := fmt.Sprintf("ou_cap_%d", i)
			client := &fakeClient{
				appID:  appID,
				domain: "https://open.feishu.cn",
				userNameFn: func(_ context.Context, openID string) (string, error) {
					switch kind {
					case "positive":
						return "User-" + openID, nil
					case "negative":
						return "", &botcard.APIError{Op: "user", Code: 41050, Msg: "not visible"}
					default:
						return "", &botcard.APIError{Op: "user", Code: ContactScopeDeniedCode, Msg: "no scope"}
					}
				},
			}
			_ = cache.Resolve(context.Background(), client, uid, clock, func() string { return "" })
		}

		cache.mu.Lock()
		nPos, nPosOrd := len(cache.scopedNames), len(cache.scopedOrder)
		nPri, nPriOrd := len(cache.names), len(cache.order)
		nNeg, nPriNeg := len(cache.scopedMisses), len(cache.misses)
		nScopes := len(cache.scopeState)
		cache.mu.Unlock()

		if nPos > NamesCap || nPosOrd != nPos || nPri > NamesCap || nPriOrd != nPri {
			rt.Fatalf("positive bounds exceeded: scoped=(%d,%d) primary=(%d,%d) cap=%d", nPos, nPosOrd, nPri, nPriOrd, NamesCap)
		}
		if nNeg > NameMissesCap || nPriNeg > NameMissesCap {
			rt.Fatalf("negative bounds exceeded: scoped=%d primary=%d cap=%d", nNeg, nPriNeg, NameMissesCap)
		}
		if nScopes > ScopeBreakersCap {
			rt.Fatalf("scopeState bounds exceeded: %d > %d", nScopes, ScopeBreakersCap)
		}
	})
}
