package healthhost

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

type testAuthority struct {
	state string
	epoch int64
	err   error
}

func (a testAuthority) HealthAuthorityState(context.Context) (string, int64, error) {
	return a.state, a.epoch, a.err
}
func (a testAuthority) EnableHealthAuthority(context.Context) error       { return nil }
func (a testAuthority) CheckHealthAuthorityStartup(context.Context) error { return nil }
func (a testAuthority) CloseHealthAdmission()                             {}

type testProviderSource struct {
	status ProviderStatus
	err    error
}

func (s testProviderSource) ModuleProviderStatus(context.Context) (ProviderStatus, error) {
	return s.status, s.err
}

func TestProjectProviderAuthorityMatrix(t *testing.T) {
	claimed := ProviderStatus{Authority: AuthorityClaimed, Epoch: 9, Matched: true, Enabled: true}
	tests := []struct {
		name          string
		status        ProviderStatus
		legacy        bool
		feature       bool
		legacyWrites  bool
		providerWrite bool
	}{
		{name: "legacy module on", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2}, legacy: true, feature: true, legacyWrites: true, providerWrite: true},
		{name: "legacy module off", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2}, feature: false},
		{name: "legacy ignores a claimed-looking provider", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2, Matched: true, Enabled: true, Active: true}, legacy: true, feature: true, legacyWrites: true, providerWrite: true},
		{name: "frozen stops every writer", status: ProviderStatus{Authority: AuthorityFrozen, Epoch: 3}, legacy: true},
		{name: "unknown authority fails closed", status: ProviderStatus{Authority: "", Epoch: 4}, legacy: true},
		{name: "claimed active provider", status: withActive(claimed, true), feature: true, providerWrite: true},
		{name: "claimed restart keeps feature but not writes", status: claimed, feature: true},
		{name: "claimed disabled provider", status: withEnabled(claimed, false)},
		{name: "claimed uninstalled or stale provider", status: withMatched(claimed, false)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ProjectProvider(tc.status, tc.legacy)
			if got.Feature != tc.feature || got.Legacy != tc.legacyWrites || got.Writes != tc.providerWrite {
				t.Fatalf("ProjectProvider() = %+v, want feature=%v legacy=%v writes=%v",
					got, tc.feature, tc.legacyWrites, tc.providerWrite)
			}
			if got.Authority != tc.status.Authority || got.Epoch != tc.status.Epoch {
				t.Fatalf("projection lost authority identity: %+v", got)
			}
			wantBlocked := tc.status.Authority != AuthorityLegacy && tc.status.Authority != AuthorityClaimed
			if blocked := WorkoutsBlocked(got); blocked != wantBlocked {
				t.Fatalf("WorkoutsBlocked() = %v, want %v", blocked, wantBlocked)
			}
		})
	}
}

func TestProjectorFailsClosedAndPreservesLegacyWithoutAuthorityStore(t *testing.T) {
	ctx := t.Context()
	legacy := testAuthority{state: AuthorityLegacy, epoch: 1}
	projector := new(Projector)
	if got := projector.Project(ctx, true, nil, nil, false); !got.Legacy || !got.Feature {
		t.Fatalf("missing store must preserve legacy tests/embedders: %+v", got)
	}
	if got := projector.Project(ctx, true, nil, legacy, true); !got.Legacy {
		t.Fatalf("LEGACY authority did not preserve the module: %+v", got)
	}
	broken := testAuthority{err: errors.New("database unavailable")}
	got := projector.Project(ctx, true, nil, broken, true)
	if got.Feature || got.Legacy || got.Writes {
		t.Fatalf("authority read error admitted Health: %+v", got)
	}
	source := testProviderSource{err: errors.New("market unavailable")}
	got = projector.Project(ctx, true, source, legacy, true)
	if got.Feature || got.Legacy || got.Writes {
		t.Fatalf("provider verification error admitted Health: %+v", got)
	}
}

func TestProjectModuleFeaturesNeverRevivesLegacyHealth(t *testing.T) {
	initial := []string{"module.health", "module.recording"}
	frozen := ProjectProvider(ProviderStatus{Authority: AuthorityFrozen}, true)
	if got := ProjectModuleFeatures(slices.Clone(initial), frozen); !slices.Equal(got, []string{"module.recording"}) {
		t.Fatalf("frozen features = %v", got)
	}
	restarting := ProjectProvider(ProviderStatus{Authority: AuthorityClaimed, Matched: true, Enabled: true}, false)
	got := ProjectModuleFeatures([]string{"module.health"}, restarting)
	if !slices.Equal(got, []string{"module.health"}) {
		t.Fatalf("temporary restart features = %v, want health visibility", got)
	}
	disabled := ProjectProvider(ProviderStatus{Authority: AuthorityClaimed, Matched: true}, false)
	if got := ProjectModuleFeatures([]string{"module.health"}, disabled); len(got) != 0 {
		t.Fatalf("disabled claimed features = %v", got)
	}
}

func TestLegacyToolGate(t *testing.T) {
	if !LegacyToolAvailable(Tool, true) || !LegacyToolAvailable("other", false) || LegacyToolAvailable(Tool, false) {
		t.Fatal("legacy tool gate admitted the wrong state")
	}
}

type ctxAwareProviderSource struct {
	status  ProviderStatus
	failErr atomic.Pointer[error]
	calls   atomic.Int32
}

func (s *ctxAwareProviderSource) ModuleProviderStatus(ctx context.Context) (ProviderStatus, error) {
	s.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return ProviderStatus{}, err
	}
	if p := s.failErr.Load(); p != nil && *p != nil {
		return ProviderStatus{}, *p
	}
	return s.status, nil
}

type ctxAwareAuthority struct {
	state   string
	epoch   int64
	failErr atomic.Pointer[error]
	calls   atomic.Int32
}

func (a *ctxAwareAuthority) HealthAuthorityState(ctx context.Context) (string, int64, error) {
	a.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if p := a.failErr.Load(); p != nil && *p != nil {
		return "", 0, *p
	}
	return a.state, a.epoch, nil
}
func (a *ctxAwareAuthority) EnableHealthAuthority(context.Context) error       { return nil }
func (a *ctxAwareAuthority) CheckHealthAuthorityStartup(context.Context) error { return nil }
func (a *ctxAwareAuthority) CloseHealthAdmission()                             {}

func TestProjectorDoesNotCacheReadErrorsOrCanceledContext(t *testing.T) {
	claimed := ProviderStatus{Authority: AuthorityClaimed, Epoch: 7, Matched: true, Enabled: true, Active: true}
	t.Run("canceled caller does not poison provider cache", func(t *testing.T) {
		src := &ctxAwareProviderSource{status: claimed}
		p := new(Projector)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		if got := p.Project(canceled, true, src, nil, false); got.Feature || got.Legacy || got.Writes || got.Authority != "" {
			t.Fatalf("canceled caller must fail closed: %+v", got)
		}
		got := p.Project(t.Context(), true, src, nil, false)
		if !got.Feature || !got.Writes || got.Authority != AuthorityClaimed {
			t.Fatalf("healthy caller poisoned by prior canceled request: %+v", got)
		}
	})

	t.Run("transient authority error does not poison cache for TTL", func(t *testing.T) {
		auth := &ctxAwareAuthority{state: AuthorityLegacy, epoch: 3}
		boom := errors.New("db blip")
		auth.failErr.Store(&boom)
		p := new(Projector)

		if got := p.Project(t.Context(), true, nil, auth, false); got.Feature || got.Legacy || got.Writes {
			t.Fatalf("transient error must fail closed: %+v", got)
		}
		auth.failErr.Store(nil)
		got := p.Project(t.Context(), true, nil, auth, false)
		if !got.Feature || !got.Legacy || !got.Writes || got.Authority != AuthorityLegacy {
			t.Fatalf("healthy caller poisoned after transient DB error recovered: %+v", got)
		}
	})
}

func TestProjectorErrorRecoveryProperty(t *testing.T) {
	claimed := ProviderStatus{Authority: AuthorityClaimed, Epoch: 11, Matched: true, Enabled: true, Active: true}
	boom := errors.New("transient store failure")

	rapid.Check(t, func(rt *rapid.T) {
		useSource := rapid.Bool().Draw(rt, "use_source")
		src := &ctxAwareProviderSource{status: claimed}
		auth := &ctxAwareAuthority{state: AuthorityLegacy, epoch: 4}
		p := new(Projector)
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		cachedValid := false

		for range steps {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // Invalidate
				p.Invalidate()
				cachedValid = false
			case 1: // Canceled caller with force or cold cache
				force := rapid.Bool().Draw(rt, "cancel_force")
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				var got Projection
				if useSource {
					got = p.Project(cctx, true, src, nil, force)
				} else {
					got = p.Project(cctx, true, nil, auth, force)
				}
				if force || !cachedValid {
					if got.Feature || got.Legacy || got.Writes || got.Authority != "" {
						rt.Fatalf("canceled uncached/forced read did not fail closed: %+v", got)
					}
					cachedValid = false
				}
			case 2: // Transient store error with force or cold cache
				force := rapid.Bool().Draw(rt, "err_force")
				src.failErr.Store(&boom)
				auth.failErr.Store(&boom)
				var got Projection
				if useSource {
					got = p.Project(context.Background(), true, src, nil, force)
				} else {
					got = p.Project(context.Background(), true, nil, auth, force)
				}
				src.failErr.Store(nil)
				auth.failErr.Store(nil)
				if force || !cachedValid {
					if got.Feature || got.Legacy || got.Writes || got.Authority != "" {
						rt.Fatalf("failed uncached/forced read did not fail closed: %+v", got)
					}
					cachedValid = false
				}
			default: // Healthy call must always observe live state, never a cached error
				force := rapid.Bool().Draw(rt, "ok_force")
				var got Projection
				if useSource {
					got = p.Project(context.Background(), true, src, nil, force)
					if !got.Feature || !got.Writes || got.Authority != AuthorityClaimed {
						rt.Fatalf("healthy source call saw stale/poisoned projection: %+v", got)
					}
				} else {
					got = p.Project(context.Background(), true, nil, auth, force)
					if !got.Feature || !got.Legacy || !got.Writes || got.Authority != AuthorityLegacy {
						rt.Fatalf("healthy authority call saw stale/poisoned projection: %+v", got)
					}
				}
				cachedValid = true
			}
		}
	})
}

func withActive(s ProviderStatus, active bool) ProviderStatus { s.Active = active; return s }
func withEnabled(s ProviderStatus, enabled bool) ProviderStatus {
	s.Enabled = enabled
	return s
}
func withMatched(s ProviderStatus, matched bool) ProviderStatus {
	s.Matched = matched
	return s
}
