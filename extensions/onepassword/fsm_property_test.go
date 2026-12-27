package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/1password/onepassword-sdk-go"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type propertyCLI struct {
	mu              sync.Mutex
	whoamiSupported bool
	unlocked        bool
	missing         bool
	prompts         int
	dataCalls       int
}

func (c *propertyCLI) run(ctx context.Context, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, &ext.Error{Code: codeFailed, Message: "op request was canceled"}
		}
		return nil, &ext.Error{Code: codeLocked, Message: "op timed out"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.missing {
		return nil, &ext.Error{Code: codeMissing, Message: "op is not installed"}
	}
	if len(args) > 0 && args[0] == "--version" {
		return []byte("2.30.3\n"), nil
	}
	if len(args) > 0 && args[0] == "whoami" {
		if c.whoamiSupported && c.unlocked {
			return []byte(`{"url":"my.1password.com"}`), nil
		}
		return nil, opError("[ERROR] 2026/12/10 00:00:00 account is not signed in")
	}
	c.dataCalls++
	if !c.unlocked {
		c.prompts++
		return nil, opError("[ERROR] 2026/12/10 00:00:00 authorization prompt dismissed, please try again")
	}
	return []byte(`[{"id":"` + fixVault + `","name":"Dev","items":1}]`), nil
}

func (c *propertyCLI) promptCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.prompts
}

// TestNodeAuthorizationLeaseFSMProperty exercises the resident node authorization, keepalive,
// cancellation, and store-gate state machine across deterministic seeds and verifies all safety
// invariants and anti-vacuity coverage bounds with zero time.Sleep.
func TestNodeAuthorizationLeaseFSMProperty(t *testing.T) {
	oldLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(oldLog)

	type coverage struct {
		authorizeSucceeded          int
		reauthorizedInHardGrace     int
		whoamiSupportedLockedReject int
		canceledWhileAuthorized     int
		noTimeLeftWhileAuthorized   int
		quietSucceeded              int
		quietRejected               int
		storeDescribeSucceeded      int
		storeDescribeColdRejected   int
		keepaliveRefreshed          int
		keepaliveBlockedOnLock      int
	}
	var cov coverage

	quietVaults := json.RawMessage(`{"quiet":true}`)
	noTimeLeft := json.RawMessage(`{"within_ms":100}`)
	descBytes, err := json.Marshal(wire.SecretStoreParams{
		Phase: "describe", Machine: "box", Session: "s1", Target: storeTarget(),
	})
	if err != nil {
		t.Fatal(err)
	}

	for seed := uint64(1); seed <= 12; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		supported := seed%2 == 0
		cli := &propertyCLI{whoamiSupported: supported, unlocked: true}
		now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
		n := &nodeApp{run: cli.run, now: func() time.Time { return now }}
		if !supported {
			n.whoami = whoamiUnsupported
		}

		for step := range 160 {
			action := rng.IntN(12)
			switch action {
			case 0, 10: // explicit op.authorize (weighted so hard-grace & lock recovery are well-covered)
				wasInHardGrace := !n.keepaliveStarted.IsZero() && !n.keepaliveBlocked &&
					now.Sub(n.keepaliveStarted) >= authHardWindow && now.Sub(n.keepaliveStarted) < 12*time.Hour
				cli.mu.Lock()
				unlocked, missing := cli.unlocked, cli.missing
				cli.mu.Unlock()
				got, err := n.handle(context.Background(), "authorize", nil)
				if err != nil {
					t.Fatalf("seed=%d step=%d authorize unexpected error: %v", seed, step, err)
				}
				res := got.(authorizeResult)
				if res.State == authStateAuthorized {
					cov.authorizeSucceeded++
					if wasInHardGrace {
						cov.reauthorizedInHardGrace++
					}
					if !n.authValid(now) || n.keepaliveBlocked || n.connectionState() != authStateAuthorized {
						t.Fatalf("seed=%d step=%d authorized result violated lease validity: valid=%t blocked=%t state=%q",
							seed, step, n.authValid(now), n.keepaliveBlocked, n.connectionState())
					}
					if supported && (!unlocked || missing) {
						t.Fatalf("seed=%d step=%d whoamiSupported authorize falsely claimed authorized while unlocked=%t missing=%t",
							seed, step, unlocked, missing)
					}
				} else if supported && !unlocked && !missing {
					cov.whoamiSupportedLockedReject++
				}

			case 1: // op.authorize with no_time_left must never corrupt connState or prompt
				beforeState := n.connectionState()
				beforePrompts := cli.promptCount()
				got, err := n.handle(context.Background(), "authorize", noTimeLeft)
				if err != nil {
					t.Fatalf("seed=%d step=%d no_time_left authorize error: %v", seed, step, err)
				}
				res := got.(authorizeResult)
				if res.Prompt || cli.promptCount() != beforePrompts {
					t.Fatalf("seed=%d step=%d no_time_left prompted desktop app", seed, step)
				}
				if n.connectionState() != beforeState {
					t.Fatalf("seed=%d step=%d no_time_left mutated connState %q -> %q", seed, step, beforeState, n.connectionState())
				}
				if beforeState == authStateAuthorized {
					cov.noTimeLeftWhileAuthorized++
				}

			case 2: // quiet vaults read: must never prompt when unauthorized
				beforePrompts := cli.promptCount()
				cli.mu.Lock()
				unlocked := cli.unlocked
				cli.mu.Unlock()
				_, err := n.handle(context.Background(), "vaults", quietVaults)
				if err == nil {
					cov.quietSucceeded++
				} else {
					cov.quietRejected++
					// In whoamiUnsupported mode, a single mid-lease lock detection hits run() once then blocks;
					// if the lease was already invalid or in whoamiSupported mode, zero prompts are allowed.
					if supported && !unlocked && cli.promptCount() != beforePrompts {
						t.Fatalf("seed=%d step=%d quiet vaults prompted in whoamiSupported mode", seed, step)
					}
				}

			case 3: // store describe: must never prompt when cold/expired/locked
				beforePrompts := cli.promptCount()
				wasCold := !n.keepaliveBlocked && (n.keepaliveStarted.IsZero() ||
					now.Sub(n.keepaliveStarted) >= authHardWindow || now.Sub(n.keepaliveAt) >= authIdleWindow)
				_, err := n.handle(context.Background(), "store", descBytes)
				if err == nil {
					cov.storeDescribeSucceeded++
				} else if opCode(err) == codeAuthorizationRequired {
					cov.storeDescribeColdRejected++
					if cli.promptCount() != beforePrompts {
						t.Fatalf("seed=%d step=%d cold store describe prompted", seed, step)
					}
				} else if wasCold && !n.keepaliveBlocked && !supported {
					t.Fatalf("seed=%d step=%d cold store describe returned %q, want %q", seed, step, opCode(err), codeAuthorizationRequired)
				}

			case 4: // canceled foreground request must NEVER poison an existing valid lease
				wasValid := n.authValid(now)
				wasBlocked := n.keepaliveBlocked
				beforeState := n.connectionState()
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				_, err := n.handle(cctx, "vaults", nil)
				if err == nil || opCode(err) == codeLocked {
					t.Fatalf("seed=%d step=%d canceled call returned %v (code %q)", seed, step, err, opCode(err))
				}
				if wasValid {
					cov.canceledWhileAuthorized++
					if !n.authValid(now) || n.keepaliveBlocked != wasBlocked || n.connectionState() != beforeState {
						t.Fatalf("seed=%d step=%d canceled call poisoned lease: valid=%t blocked=%t state=%q",
							seed, step, n.authValid(now), n.keepaliveBlocked, n.connectionState())
					}
				}

			case 5, 11: // keepaliveTick (also advance into keepalive window half the time when currently authorized)
				if action == 11 && !n.keepaliveStarted.IsZero() && !n.keepaliveBlocked && now.Sub(n.keepaliveStarted) < authHardWindow-keepaliveEvery-time.Minute {
					now = now.Add(keepaliveEvery + time.Minute)
				}
				wasDue := n.keepaliveDue(now)
				beforeAt := n.keepaliveAt
				n.keepaliveTick(context.Background(), now)
				if wasDue {
					if !n.keepaliveBlocked && n.keepaliveAt.Equal(now) && !beforeAt.Equal(now) {
						cov.keepaliveRefreshed++
					} else if n.keepaliveBlocked {
						cov.keepaliveBlockedOnLock++
					}
				}

			case 6: // advance clock (including targeted landing inside [authHardWindow, 12h))
				switch rng.IntN(5) {
				case 0:
					now = now.Add(keepaliveEvery + time.Minute)
				case 1:
					now = now.Add(authIdleWindow + time.Minute)
				case 2, 3:
					if !n.keepaliveStarted.IsZero() && now.Sub(n.keepaliveStarted) < authHardWindow {
						now = n.keepaliveStarted.Add(authHardWindow + time.Minute)
					} else {
						now = now.Add(4 * time.Hour)
					}
				default:
					now = now.Add(12*time.Hour + time.Minute)
				}

			case 7: // toggle lock state
				cli.mu.Lock()
				cli.unlocked = !cli.unlocked
				cli.mu.Unlock()

			case 8: // foreground vaults read
				_, _ = n.handle(context.Background(), "vaults", nil)

			case 9: // occasionally toggle missing op binary
				cli.mu.Lock()
				if rng.IntN(4) == 0 {
					cli.missing = !cli.missing
				} else {
					cli.missing = false
				}
				cli.mu.Unlock()
			}

			// Global invariant: connState must always be one of the closed state constants.
			switch st := n.connectionState(); st {
			case authStateAbsent, authStateCold, authStateAwaitingApproval, authStateAuthorized, authStateLocked:
			default:
				t.Fatalf("seed=%d step=%d invalid connState %q", seed, step, st)
			}
			// Global invariant: expired lease is never reported valid.
			if !n.keepaliveStarted.IsZero() && (now.Sub(n.keepaliveStarted) >= authHardWindow || now.Sub(n.keepaliveAt) >= authIdleWindow) {
				if n.authValid(now) {
					t.Fatalf("seed=%d step=%d expired lease reported authValid=true", seed, step)
				}
			}
		}
	}

	// Anti-vacuity gates: prove every critical transition and branch actually executed.
	checks := []struct {
		name string
		got  int
		want int
	}{
		{"authorizeSucceeded", cov.authorizeSucceeded, 10},
		{"reauthorizedInHardGrace", cov.reauthorizedInHardGrace, 3},
		{"whoamiSupportedLockedReject", cov.whoamiSupportedLockedReject, 5},
		{"canceledWhileAuthorized", cov.canceledWhileAuthorized, 5},
		{"noTimeLeftWhileAuthorized", cov.noTimeLeftWhileAuthorized, 5},
		{"quietSucceeded", cov.quietSucceeded, 10},
		{"quietRejected", cov.quietRejected, 10},
		{"storeDescribeSucceeded", cov.storeDescribeSucceeded, 5},
		{"storeDescribeColdRejected", cov.storeDescribeColdRejected, 5},
		{"keepaliveRefreshed", cov.keepaliveRefreshed, 5},
		{"keepaliveBlockedOnLock", cov.keepaliveBlockedOnLock, 3},
	}
	for _, c := range checks {
		if c.got < c.want {
			t.Errorf("anti-vacuity gate failed: %s=%d, want >= %d", c.name, c.got, c.want)
		}
	}
}

type propertyMetadataOP struct {
	fakeOP
}

func (p *propertyMetadataOP) listItems(_ context.Context, vaultID string) ([]op.ItemOverview, error) {
	if err := p.note("items " + vaultID); err != nil {
		return nil, err
	}
	return []op.ItemOverview{{ID: "itm-" + vaultID, Title: "Item " + vaultID, VaultID: vaultID, Category: op.ItemCategoryLogin}}, nil
}

// TestMetadataCachePersistenceFSMProperty verifies bounded cache size, forgetMeta load-error recovery,
// unread-snapshot protection, storeMetadata rollback consistency, and secret-free persistence across
// deterministic seeded operation sequences.
func TestMetadataCachePersistenceFSMProperty(t *testing.T) {
	oldLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(oldLog)

	type coverage struct {
		loadFailuresBlocked int
		forgetClearedErr    int
		saveFailures        int
		storeMetaOK         int
		storeMetaFailed     int
		evictions           int
		rateLimitFallbacks  int
	}
	var cov coverage

	for seed := uint64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewPCG(seed+100, seed^0x517cc1b727220a95))
		f := &propertyMetadataOP{}
		a := newApp(func(context.Context, string) (opAPI, error) { return f, nil })
		a.token = testToken
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		a.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}
		slot := &memoryMetadata{}
		source := metadataSource("", testToken)
		restoreMetadata(t, a, slot, source)

		for step := range 80 {
			switch rng.IntN(9) {
			case 0: // readVaults
				_, err := a.listVaults(context.Background())
				if err == nil {
					f.mu.Lock()
					wasRate := f.failAll != nil
					f.mu.Unlock()
					if wasRate {
						cov.rateLimitFallbacks++
					}
				}

			case 1: // readItems with rotating vault IDs
				vid := fmt.Sprintf("vlt-%d", rng.IntN(160))
				_, _ = a.readItems(context.Background(), vid, rng.IntN(3) == 0)

			case 2: // storeMetadata
				d := itemDetail{
					itemInfo: itemInfo{ID: fixItem, VaultID: vaultDev, Title: "Stored item"},
					Version:  uint32(step + 1),
				}
				slot.mu.Lock()
				saveWillFail := slot.saveErr != nil
				slot.mu.Unlock()
				err := a.storeMetadata(d)
				if err == nil {
					cov.storeMetaOK++
				} else if saveWillFail {
					cov.storeMetaFailed++
					if len(slot.bytes()) != 0 {
						t.Fatalf("seed=%d step=%d failed storeMetadata left stale snapshot in Hub storage", seed, step)
					}
				}

			case 3: // forgetMeta
				a.metaMu.Lock()
				hadLoadErr := a.metaLoadErr != nil
				a.metaMu.Unlock()
				if err := a.forgetMeta(); err == nil {
					if hadLoadErr {
						cov.forgetClearedErr++
					}
					if err := a.waitMeta(context.Background()); err != nil {
						t.Fatalf("seed=%d step=%d waitMeta failed right after successful forgetMeta: %v", seed, step, err)
					}
					a.metaMu.Lock()
					empty := a.meta.vaults == nil && len(a.meta.items) == 0 && len(a.meta.details) == 0
					a.metaMu.Unlock()
					if !empty || len(slot.bytes()) != 0 {
						t.Fatalf("seed=%d step=%d forgetMeta left residual data", seed, step)
					}
				}

			case 4: // restart with failing Load: unread snapshot must block provider calls
				slot.mu.Lock()
				slot.loadErr = errors.New("temporary Hub outage")
				slot.mu.Unlock()
				a.startMeta(context.Background(), slot, source)
				beforeCalls := f.count()
				if _, err := a.listVaults(context.Background()); !errors.Is(err, errMetadataStore) {
					t.Fatalf("seed=%d step=%d read with failed load returned %v, want errMetadataStore", seed, step, err)
				}
				if f.count() != beforeCalls {
					t.Fatalf("seed=%d step=%d unread load failure triggered provider call", seed, step)
				}
				cov.loadFailuresBlocked++
				// Wait for spawned retry to settle with loadErr so forgetMeta can also test clearing it.
				a.metaMu.Lock()
				ch := a.metaLoaded
				a.metaMu.Unlock()
				<-ch
				if rng.IntN(2) == 0 {
					slot.mu.Lock()
					slot.loadErr = nil
					slot.mu.Unlock()
				}

			case 5: // toggle saveErr
				slot.mu.Lock()
				if slot.saveErr == nil {
					slot.saveErr = errors.New("save fault")
					cov.saveFailures++
				} else {
					slot.saveErr = nil
				}
				slot.mu.Unlock()

			case 6: // exercise rate-limit fallback when vaults are cached and stale
				f.mu.Lock()
				if f.failAll == nil {
					f.mu.Unlock()
					if _, err := a.listVaults(context.Background()); err == nil {
						advance(metaTTL + time.Minute)
						f.mu.Lock()
						f.failAll = &op.RateLimitExceededError{}
						f.mu.Unlock()
						if vs, err := a.listVaults(context.Background()); err == nil && len(vs) > 0 {
							cov.rateLimitFallbacks++
							if st := a.status(); st["state"] != "rate_limited" {
								t.Fatalf("seed=%d step=%d status after rate limit fallback = %v, want rate_limited", seed, step, st)
							}
						}
					}
				} else {
					f.failAll = nil
					f.mu.Unlock()
				}

			case 7: // advance clock
				switch rng.IntN(3) {
				case 0:
					advance(time.Minute)
				case 1:
					advance(metaTTL + time.Minute)
				default:
					advance(rateWindow + time.Minute)
				}

			case 8: // bounded burst >128 distinct vault item keys once per seed to verify eviction
				if cov.evictions < int(seed) {
					slot.mu.Lock()
					prevSave, prevLoad := slot.saveErr, slot.loadErr
					slot.saveErr, slot.loadErr = nil, nil
					slot.mu.Unlock()
					f.mu.Lock()
					prevFail := f.failAll
					f.failAll = nil
					f.mu.Unlock()
					if err := a.forgetMeta(); err == nil {
						advance(rateWindow + time.Minute)
						for i := range maxMetaCacheEntries + 5 {
							_, _ = a.readItems(context.Background(), fmt.Sprintf("burst-%d", i), true)
						}
						cov.evictions++
					}
					slot.mu.Lock()
					slot.saveErr, slot.loadErr = prevSave, prevLoad
					slot.mu.Unlock()
					f.mu.Lock()
					f.failAll = prevFail
					f.mu.Unlock()
				}
			}

			// Global invariants after every step.
			a.metaMu.Lock()
			nItems, nDetails := len(a.meta.items), len(a.meta.details)
			a.metaMu.Unlock()
			if nItems > maxMetaCacheEntries || nDetails > maxMetaCacheEntries {
				t.Fatalf("seed=%d step=%d cache bounds exceeded: items=%d details=%d", seed, step, nItems, nDetails)
			}
			raw := slot.bytes()
			if len(raw) > maxMetadataBytes {
				t.Fatalf("seed=%d step=%d persisted snapshot exceeded %d bytes: %d", seed, step, maxMetadataBytes, len(raw))
			}
			assertNoSecrets(t, "property snapshot", string(raw))
		}
	}

	checks := []struct {
		name string
		got  int
		want int
	}{
		{"loadFailuresBlocked", cov.loadFailuresBlocked, 5},
		{"forgetClearedErr", cov.forgetClearedErr, 3},
		{"saveFailures", cov.saveFailures, 3},
		{"storeMetaOK", cov.storeMetaOK, 5},
		{"storeMetaFailed", cov.storeMetaFailed, 3},
		{"evictions", cov.evictions, 1},
		{"rateLimitFallbacks", cov.rateLimitFallbacks, 3},
	}
	for _, c := range checks {
		if c.got < c.want {
			t.Errorf("anti-vacuity gate failed: %s=%d, want >= %d", c.name, c.got, c.want)
		}
	}
}

// TestConcurrentNodeAndMetadataStress exercises concurrent goroutines across nodeApp and app
// under -race with zero time.Sleep to verify race-freedom and clean goroutine completion.
func TestConcurrentNodeAndMetadataStress(t *testing.T) {
	oldLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(oldLog)

	cli := &propertyCLI{whoamiSupported: true, unlocked: true}
	n := &nodeApp{run: cli.run}
	n.noteAuthorization(time.Now())

	a, _ := connected(t)
	slot := &memoryMetadata{}
	restoreMetadata(t, a, slot, metadataSource("", testToken))

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 6 {
				case 0:
					_, _ = n.handle(context.Background(), "status", nil)
				case 1:
					_, _ = n.handle(context.Background(), "authorize", json.RawMessage(`{"within_ms":100}`))
				case 2:
					_, _ = n.handle(context.Background(), "vaults", json.RawMessage(`{"quiet":true}`))
				case 3:
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					_, _ = n.handle(ctx, "vaults", nil)
				case 4:
					_, _ = a.listVaults(context.Background())
					_ = a.status()
				case 5:
					if i%5 == 0 {
						_ = a.forgetMeta()
					} else {
						a.noteUse(wire.SecretsUsedEvent{
							Reference: "op://Dev/GitHub token/credential",
							Purpose:   wire.SecretPurpose{Kind: "extension", ID: "stress"},
						})
						_ = a.view(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
					}
				}
			}
		}(g)
	}
	wg.Wait()

	// Ensure no secret value or token leaked into persisted metadata or page view.
	assertNoSecrets(t, "stress snapshot", string(slot.bytes()))
	v := a.view(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView after concurrent stress: %v", err)
	}
	if strings.Contains(viewText(v), testToken) {
		t.Fatal("token leaked in view after concurrent stress")
	}
}
