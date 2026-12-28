package stoploss

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestEvaluateScopesPrecedenceAndExpiry(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	directives := []proto.StopLossDirective{
		{ID: "d-wf", Scope: proto.StopLossScopeWorkflow, Target: "todo:t1", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 1, Reason: "drain workflow"},
		{ID: "d-dir", Scope: proto.StopLossScopeDirection, Target: "dir-eng", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 2},
		{ID: "d-launch", Scope: proto.StopLossScopeLauncher, Target: "Claude", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 3, Reason: "bad launcher"},
		{ID: "d-model", Scope: proto.StopLossScopeModel, Target: "sonnet-4", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4, ExpiresAt: t0.Add(time.Minute)},
		{ID: "d-mach", Scope: proto.StopLossScopeMachine, Target: "m1", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 5},
		{ID: "d-cleared", Scope: proto.StopLossScopeMachine, Target: "m2", Action: proto.StopLossActionCancel, State: proto.StopLossStateCleared, Revision: 6},
	}

	// Cancel takes precedence over drain when multiple directives match.
	dec := EvaluateSlice(directives, NewTarget().WithWorkflow("todo:t1").WithLauncher("claude"), t0)
	if !dec.Blocked() || !dec.CancelsActive() || dec.Directive().ID != "d-launch" || dec.Reason() != "bad launcher" {
		t.Fatalf("cancel precedence failed: %+v", dec)
	}

	// Drain blocks new starts while allowing in-flight work.
	dec = EvaluateSlice(directives, NewTarget().WithWorkflow("todo:t1").WithLauncher("codex"), t0)
	if !dec.Blocked() || !dec.DrainsNewOnly() || !dec.AllowInFlight() || dec.Directive().ID != "d-wf" {
		t.Fatalf("workflow drain failed: %+v", dec)
	}

	// Direction, model (case-insensitive), and machine scopes match.
	if d := EvaluateSlice(directives, NewTarget().WithDirection("dir-eng"), t0); !d.Blocked() || d.Directive().ID != "d-dir" {
		t.Fatalf("direction match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithModel("SONNET-4"), t0); !d.Blocked() || d.Directive().ID != "d-model" {
		t.Fatalf("model match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithModel("SONNET-4"), t0.Add(time.Minute)); d.Blocked() {
		t.Fatalf("expired model directive should not match: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithMachine("m1"), t0); !d.Blocked() || d.Directive().ID != "d-mach" {
		t.Fatalf("machine match failed: %+v", d)
	}
	if d := EvaluateSlice(directives, NewTarget().WithMachine("m2"), t0); d.Blocked() {
		t.Fatalf("cleared directive must not match: %+v", d)
	}

	// Wildcard matches any non-empty dimension value.
	wild := []proto.StopLossDirective{
		{ID: "d-wild", Scope: proto.StopLossScopeMachine, Target: "*", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 10},
	}
	if d := EvaluateSlice(wild, NewTarget().WithMachine("any-box"), t0); !d.CancelsActive() {
		t.Fatalf("wildcard machine failed: %+v", d)
	}
	if d := EvaluateSlice(wild, NewTarget(), t0); d.Blocked() {
		t.Fatalf("wildcard must not match empty dimension: %+v", d)
	}

	// RootWorkflow inheritance: child todo matches BOTH root workflow directives and direct child directives.
	childTarget := NewTarget().WithWorkflow("todo:child-1").WithRootWorkflow("todo:t1")
	if d := EvaluateSlice(directives, childTarget, t0); !d.Blocked() || d.Directive().ID != "d-wf" {
		t.Fatalf("child todo should inherit root workflow directive, got %+v", d)
	}
	childDirect := []proto.StopLossDirective{
		{ID: "d-child", Scope: proto.StopLossScopeWorkflow, Target: "todo:child-1", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 11},
	}
	if d := EvaluateSlice(childDirect, childTarget, t0); !d.CancelsActive() || d.Directive().ID != "d-child" {
		t.Fatalf("direct child workflow directive should match child target, got %+v", d)
	}
}

func TestControllerLifecycleMonotonicRevisionAndBreakers(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctrl := NewController(nil, WithClock(func() time.Time { return now }))

	// Closed summary when no active directives exist.
	snaps := ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != BreakerName || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("empty breaker snapshots = %+v", snaps)
	}

	// Activate drain directive -> revision 1, breaker paused.
	d1, snap1, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		Scope: proto.StopLossScopeMachine, Target: "box-1", Action: proto.StopLossActionDrain, Reason: "maintenance",
	}, 5*time.Minute)
	if err != nil {
		t.Fatalf("activate drain: %v", err)
	}
	if d1.Revision != 1 || snap1.Revision != 1 || len(snap1.Directives) != 1 {
		t.Fatalf("unexpected drain activation: d=%+v snap=%+v", d1, snap1)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-1")); !IsBlocked(err) {
		t.Fatalf("expected blocked start error, got %v", err)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-1")); cancel {
		t.Fatal("drain must not cancel active work")
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StatePaused {
		t.Fatalf("drain breaker snapshots = %+v, want paused", snaps)
	}

	// Activate cancel directive -> revision 2, breaker open for cancel.
	d2, snap2, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		Scope: proto.StopLossScopeLauncher, Target: "codex", Action: proto.StopLossActionCancel, Reason: "runaway loop",
	}, 0)
	if err != nil {
		t.Fatalf("activate cancel: %v", err)
	}
	if d2.Revision != 2 || snap2.Revision != 2 {
		t.Fatalf("expected revision 2, got d=%d snap=%d", d2.Revision, snap2.Revision)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithLauncher("codex")); !cancel {
		t.Fatal("cancel directive must cancel active matching work")
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 2 {
		t.Fatalf("expected 2 active breaker snapshots, got %+v", snaps)
	}

	// Clear drain directive -> revision strictly advances to 3.
	cleared, snap3, found, err := ctrl.Clear(context.Background(), d1.ID, "owner")
	if err != nil || !found {
		t.Fatalf("clear drain: found=%v err=%v", found, err)
	}
	if cleared.Revision != 3 || snap3.Revision != 3 || cleared.State != proto.StopLossStateCleared {
		t.Fatalf("clear must advance revision monotonically: d=%+v snap=%+v", cleared, snap3)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-1")); err != nil {
		t.Fatalf("cleared machine directive still blocked: %v", err)
	}

	// Clear cancel directive -> revision advances to 4 and breakers return to closed.
	cleared2, snap4, found, err := ctrl.Clear(context.Background(), d2.ID, "owner")
	if err != nil || !found || cleared2.Revision != 4 || snap4.Revision != 4 {
		t.Fatalf("clear cancel: found=%v err=%v d=%+v snap=%+v", found, err, cleared2, snap4)
	}
	snaps = ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("cleared breaker snapshots = %+v, want closed", snaps)
	}

	// Invalid directive validation fails cleanly.
	if _, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{Scope: "bogus", Target: "x", Action: proto.StopLossActionDrain}, 0); !errors.Is(err, ErrInvalidDirective) {
		t.Fatalf("expected ErrInvalidDirective, got %v", err)
	}
	// Overlong Clear ID (>128 runes) is rejected with ErrInvalidDirective.
	if _, _, _, err := ctrl.Clear(context.Background(), proto.StopLossDirectiveID(strings.Repeat("a", 129)), "owner"); !errors.Is(err, ErrInvalidDirective) {
		t.Fatalf("expected ErrInvalidDirective for >128 rune id, got %v", err)
	}
	// Clearing an already-cleared directive does not mutate history or bump revision.
	revBefore := ctrl.Snapshot().Revision
	again, snapAgain, foundAgain, err := ctrl.Clear(context.Background(), d1.ID, "other-actor")
	if err != nil || !foundAgain || again.Revision != d1.Revision+2 || snapAgain.Revision != revBefore || again.ClearedBy != "owner" {
		t.Fatalf("second Clear mutated already-cleared row: d=%+v snap=%+v revBefore=%d err=%v", again, snapAgain, revBefore, err)
	}
	// Expire transitions expired active directives and monotonically advances revision.
	expD, _, err := ctrl.Activate(context.Background(), proto.StopLossDirective{
		ID: "sl-mem-exp", Scope: proto.StopLossScopeMachine, Target: "https://user:secret@host.internal/path?token=xyz\nline2",
		Action: proto.StopLossActionDrain, Reason: "leak https://tok:pass@api.example/x?k=1\r\n" + strings.Repeat("r", 200),
	}, time.Minute)
	if err != nil {
		t.Fatalf("activate expD: %v", err)
	}
	// BreakerSnapshots sanitizes URL creds, query params, control chars, and bounds length.
	sanitized := ctrl.BreakerSnapshots(now)
	if len(sanitized) != 1 || strings.Contains(sanitized[0].Scope(), "secret") || strings.Contains(sanitized[0].Scope(), "\n") ||
		strings.Contains(sanitized[0].Reason(), "pass") || strings.Contains(sanitized[0].Reason(), "\n") || len([]rune(sanitized[0].Reason())) > 128 {
		t.Fatalf("breaker snapshot not properly sanitized: %+v", sanitized)
	}
	now = now.Add(2 * time.Minute)
	nExp, expSnap, err := ctrl.Expire(context.Background())
	if err != nil || nExp != 1 || expSnap.Revision <= expD.Revision || len(expSnap.Directives) != 0 {
		t.Fatalf("Expire mismatch: n=%d snap=%+v err=%v", nExp, expSnap, err)
	}
	if !PreservesOwnerCard("outward write") || PreservesOwnerCard("  ") {
		t.Fatal("PreservesOwnerCard mismatch")
	}
}

func TestFenceMonotonicityAndLegacyRelease(t *testing.T) {
	f := NewFence()
	if f.IsReady() {
		t.Fatal("fresh fence must not be ready")
	}

	applied, rev := f.ApplySnapshot(proto.StopLossSnapshot{
		Revision:  5,
		MachineID: wireids.MachineID("m-node"),
		Directives: []proto.StopLossDirective{
			{ID: "d1", Scope: proto.StopLossScopeMachine, Target: "m-node", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 5},
		},
	})
	if !applied || rev != 5 || !f.IsReady() || f.IsLegacy() {
		t.Fatalf("ApplySnapshot(5): applied=%v rev=%d ready=%v legacy=%v", applied, rev, f.IsReady(), f.IsLegacy())
	}
	// Default machine ID from snapshot matches even when target leaves machine empty.
	if _, cancel := f.CancelsActive(NewTarget()); !cancel {
		t.Fatal("expected fence default MachineID to match machine-scoped directive")
	}

	// Stale AND duplicate same-revision snapshots must be rejected after initial sync.
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 4})
	if applied || rev != 5 {
		t.Fatalf("stale snapshot must be rejected: applied=%v rev=%d", applied, rev)
	}
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 5, MachineID: wireids.MachineID("m-node")})
	if applied || rev != 5 {
		t.Fatalf("duplicate same-revision snapshot must be rejected: applied=%v rev=%d", applied, rev)
	}
	if _, cancel := f.CancelsActive(NewTarget()); !cancel {
		t.Fatal("stale/duplicate snapshot must not clear active directive")
	}

	// Initial empty revision=0 snapshot must still release a fresh fence cleanly.
	fZero := NewFence()
	if applied0, rev0 := fZero.ApplySnapshot(proto.StopLossSnapshot{Revision: 0, MachineID: wireids.MachineID("m-zero")}); !applied0 || rev0 != 0 || !fZero.IsReady() {
		t.Fatalf("initial rev=0 snapshot must apply and release fence: applied=%v rev=%d ready=%v", applied0, rev0, fZero.IsReady())
	}
	if appliedDup0, _ := fZero.ApplySnapshot(proto.StopLossSnapshot{Revision: 0}); appliedDup0 {
		t.Fatal("second rev=0 snapshot after initial sync must be rejected")
	}

	// Newer empty snapshot (after clear) replaces active set.
	applied, rev = f.ApplySnapshot(proto.StopLossSnapshot{Revision: 6, MachineID: wireids.MachineID("m-node")})
	if !applied || rev != 6 {
		t.Fatalf("ApplySnapshot(6): applied=%v rev=%d", applied, rev)
	}
	if _, blocked := f.BlocksNewStart(NewTarget()); blocked {
		t.Fatal("cleared snapshot should unblock node")
	}

	// Legacy manager release closes Ready immediately.
	legacy := NewFence()
	legacy.MarkLegacyReady()
	if !legacy.IsReady() || !legacy.IsLegacy() {
		t.Fatalf("legacy fence state: ready=%v legacy=%v", legacy.IsReady(), legacy.IsLegacy())
	}
	select {
	case <-legacy.Ready():
	default:
		t.Fatal("legacy Ready channel must be closed")
	}
}

type flakyStopLossStore struct {
	mu            sync.Mutex
	failSnap      bool
	snapCalls     int
	lastTTLMillis int64
	snap          proto.StopLossSnapshot
}

func (f *flakyStopLossStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, ttlMillis int64) (proto.StopLossDirective, error) {
	f.mu.Lock()
	f.lastTTLMillis = ttlMillis
	f.mu.Unlock()
	return req, nil
}
func (f *flakyStopLossStore) ClearStopLossDirective(_ context.Context, _ proto.StopLossDirectiveID, _ string) (proto.StopLossDirective, bool, error) {
	return proto.StopLossDirective{}, false, nil
}
func (f *flakyStopLossStore) ActiveStopLossSnapshot(_ context.Context) (proto.StopLossSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapCalls++
	if f.failSnap {
		return proto.StopLossSnapshot{}, errors.New("db unavailable")
	}
	return f.snap, nil
}
func (f *flakyStopLossStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return nil, 0, errors.New("db unavailable")
	}
	return f.snap.Directives, f.snap.Revision, nil
}
func (f *flakyStopLossStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return 0, errors.New("db unavailable")
	}
	return 0, nil
}

func TestControllerUnhydratedFailClosedAutoHealAndSameRevExpiryFilter(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := &flakyStopLossStore{
		failSnap: true,
		snap: proto.StopLossSnapshot{
			Revision: 7,
			Directives: []proto.StopLossDirective{
				{
					ID: "sl-no-ttl", Scope: proto.StopLossScopeMachine, Target: "box-blocked",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 7, Reason: "no ttl drain",
				},
				{
					ID: "sl-short-ttl", Scope: proto.StopLossScopeMachine, Target: "box-ttl",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 6, ExpiresAt: now.Add(time.Minute),
				},
			},
		},
	}
	ctrl := NewController(st, WithClock(func() time.Time { return now }))

	// Initial Hydrate fails during DB outage.
	if _, err := ctrl.Hydrate(t.Context()); err == nil {
		t.Fatal("expected initial Hydrate error while store is failing")
	}
	if ctrl.IsHydrated() {
		t.Fatal("controller must remain unhydrated after failed Hydrate")
	}

	// Unhydrated store-backed controller fails closed on CheckNewStart (as drain), keeps ShouldCancelActive false,
	// and reports breakerreg.StateDegraded ("unhydrated") instead of false StateClosed.
	err := ctrl.CheckNewStart(NewTarget().WithMachine("box-ok"))
	if be, ok := AsBlocked(err); !ok || !be.Decision().DrainsNewOnly() {
		t.Fatalf("unhydrated CheckNewStart must fail closed as drain, got err=%v", err)
	}
	if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-ok")); cancel {
		t.Fatal("unhydrated controller must NOT falsely cancel active sessions")
	}
	snaps := ctrl.BreakerSnapshots(now)
	if len(snaps) != 1 || snaps[0].Name() != BreakerName || snaps[0].Scope() != "store" ||
		snaps[0].State() != breakerreg.StateDegraded || snaps[0].Reason() != "unhydrated" {
		t.Fatalf("unhydrated BreakerSnapshots = %+v, want degraded/unhydrated", snaps)
	}

	// TryHydrate throttles rapid retries within minInterval.
	beforeCalls := st.snapCalls
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("TryHydrate must fail while store is still down")
	}
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("throttled TryHydrate should return false")
	}
	if st.snapCalls != beforeCalls+1 {
		t.Fatalf("TryHydrate was not throttled: calls=%d, want %d", st.snapCalls, beforeCalls+1)
	}

	// Store recovers: Expire auto-heals hydration even when n == 0 (no-TTL directive!).
	st.mu.Lock()
	st.failSnap = false
	st.mu.Unlock()
	if n, snap, err := ctrl.Expire(t.Context()); err != nil || n != 0 || snap.Revision != 7 {
		t.Fatalf("Expire auto-heal: n=%d snap=%+v err=%v", n, snap, err)
	}
	if !ctrl.IsHydrated() {
		t.Fatal("Expire must mark controller hydrated once store recovers")
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-blocked")); !IsBlocked(err) {
		t.Fatalf("hydrated controller must block box-blocked, got %v", err)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-ok")); err != nil {
		t.Fatalf("hydrated controller must allow unaffected box-ok, got %v", err)
	}

	// Same-revision Hydrate after local TTL expiry must filter out the expired directive.
	now = now.Add(2 * time.Minute)
	sameRevSnap, err := ctrl.Hydrate(t.Context())
	if err != nil {
		t.Fatalf("same-rev Hydrate: %v", err)
	}
	for _, d := range sameRevSnap.Directives {
		if d.ID == "sl-short-ttl" {
			t.Fatalf("locally expired directive leaked on same-rev Hydrate: %+v", sameRevSnap)
		}
	}

	// List(includeAll=false) also marks a fresh store-backed controller hydrated.
	ctrl2 := NewController(st, WithClock(func() time.Time { return now }))
	if ctrl2.IsHydrated() {
		t.Fatal("fresh store-backed controller must start unhydrated")
	}
	if _, _, err := ctrl2.List(t.Context(), false, 100); err != nil {
		t.Fatalf("List: %v", err)
	}
	if !ctrl2.IsHydrated() {
		t.Fatal("List(includeAll=false) with full result must mark controller hydrated")
	}
}

type fallbackStopLossStore struct {
	mu       sync.Mutex
	failSnap bool
	rev      int64
	items    map[proto.StopLossDirectiveID]proto.StopLossDirective
}

func (f *fallbackStopLossStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, _ int64) (proto.StopLossDirective, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rev++
	req.Revision = f.rev
	req.State = proto.StopLossStateActive
	if f.items == nil {
		f.items = map[proto.StopLossDirectiveID]proto.StopLossDirective{}
	}
	f.items[req.ID] = req
	return req, nil
}

func (f *fallbackStopLossStore) ClearStopLossDirective(_ context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.items[id]
	if !ok {
		return proto.StopLossDirective{}, false, nil
	}
	f.rev++
	cur.Revision = f.rev
	cur.State = proto.StopLossStateCleared
	cur.ClearedBy = clearedBy
	f.items[id] = cur
	return cur, true, nil
}

func (f *fallbackStopLossStore) activeLocked() []proto.StopLossDirective {
	var out []proto.StopLossDirective
	for _, d := range f.items {
		if d.State == proto.StopLossStateActive {
			out = append(out, d)
		}
	}
	return out
}

func (f *fallbackStopLossStore) ActiveStopLossSnapshot(_ context.Context) (proto.StopLossSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable")
	}
	return proto.StopLossSnapshot{Revision: f.rev, Directives: f.activeLocked()}, nil
}

func (f *fallbackStopLossStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return nil, 0, errors.New("db list unavailable")
	}
	return f.activeLocked(), f.rev, nil
}

func (f *fallbackStopLossStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSnap {
		return 0, errors.New("db expire unavailable")
	}
	return 0, nil
}

func TestControllerFallbackSnapshotReplacedBySameRevisionAuthoritativeRead(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("unhydrated Activate fallback healed by same-revision Hydrate", func(t *testing.T) {
		st := &fallbackStopLossStore{
			failSnap: true,
			rev:      5,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-existing": {
					ID: "sl-existing", Scope: proto.StopLossScopeMachine, Target: "box-preexisting",
					Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 5,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))

		// Activate persists sl-new at rev 6, but ActiveStopLossSnapshot fails -> partial fallback.
		created, fallbackSnap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-new", Scope: proto.StopLossScopeMachine, Target: "box-new", Action: proto.StopLossActionDrain,
		}, 0)
		if err != nil || created.Revision != 6 || fallbackSnap.Revision != 6 {
			t.Fatalf("Activate fallback: created=%+v snap=%+v err=%v", created, fallbackSnap, err)
		}
		if ctrl.IsHydrated() {
			t.Fatal("unhydrated controller must stay unhydrated after fallback Activate")
		}

		// A stale Hydrate (rev 5 < fallback rev 6) must neither regress fallback nor falsely mark hydrated.
		st.mu.Lock()
		st.failSnap = false
		st.rev = 5
		st.mu.Unlock()
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("stale Hydrate: %v", err)
		}
		if ctrl.IsHydrated() {
			t.Fatal("stale Hydrate rejected against non-authoritative fallback must not mark controller hydrated")
		}

		// Store recovers: Hydrate returns authoritative rev 6 containing both sl-existing and sl-new.
		st.mu.Lock()
		st.rev = 6
		st.mu.Unlock()
		snap, err := ctrl.Hydrate(t.Context())
		if err != nil {
			t.Fatalf("Hydrate after recovery: %v", err)
		}
		if !ctrl.IsHydrated() {
			t.Fatal("authoritative same-revision Hydrate must mark controller hydrated")
		}
		if len(snap.Directives) != 2 {
			t.Fatalf("Hydrate same-rev Directives = %+v, want both sl-existing and sl-new", snap.Directives)
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-preexisting")); !cancel {
			t.Fatal("pre-existing directive was lost after same-revision Hydrate")
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-new")); !IsBlocked(err) {
			t.Fatalf("new directive should stay enforced, got %v", err)
		}
	})

	t.Run("hydrated Activate fallback auto-heals on Expire without failing closed", func(t *testing.T) {
		st := &fallbackStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-init": {
					ID: "sl-init", Scope: proto.StopLossScopeMachine, Target: "box-init",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		// Peer activates sl-peer at rev 5 while this controller only knows rev 4.
		st.mu.Lock()
		st.rev = 5
		st.items["sl-peer"] = proto.StopLossDirective{
			ID: "sl-peer", Scope: proto.StopLossScopeMachine, Target: "box-peer",
			Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 5,
		}
		st.failSnap = true
		st.mu.Unlock()

		// Local Activate hits snapshot read error at rev 6.
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-local", Scope: proto.StopLossScopeMachine, Target: "box-local", Action: proto.StopLossActionDrain,
		}, 0); err != nil {
			t.Fatalf("Activate: %v", err)
		}
		// Already-hydrated controller must NOT falsely fail closed on unrelated targets.
		if !ctrl.IsHydrated() {
			t.Fatal("already-hydrated controller must remain hydrated during snapshot read blip")
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-unrelated")); err != nil {
			t.Fatalf("unrelated machine blocked after fallback Activate: %v", err)
		}

		// Store recovers: Expire (with n == 0) must re-hydrate non-authoritative cache and restore sl-peer.
		st.mu.Lock()
		st.failSnap = false
		st.mu.Unlock()
		if _, snap, err := ctrl.Expire(t.Context()); err != nil || len(snap.Directives) != 3 {
			t.Fatalf("Expire auto-heal: snap=%+v err=%v, want 3 directives", snap, err)
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-peer")); !cancel {
			t.Fatal("peer directive sl-peer not restored after Expire auto-heal")
		}
	})

	t.Run("Clear fallback healed by same-revision Hydrate and rejects older revision", func(t *testing.T) {
		st := &fallbackStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-drop": {
					ID: "sl-drop", Scope: proto.StopLossScopeMachine, Target: "box-drop",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		// Peer adds sl-peer at rev 5, then local Clear clears sl-drop at rev 6 while snapshot read fails.
		st.mu.Lock()
		st.rev = 5
		st.items["sl-peer"] = proto.StopLossDirective{
			ID: "sl-peer", Scope: proto.StopLossScopeMachine, Target: "box-peer",
			Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 5,
		}
		st.failSnap = true
		st.mu.Unlock()

		if _, _, found, err := ctrl.Clear(t.Context(), "sl-drop", "operator"); err != nil || !found {
			t.Fatalf("Clear fallback: found=%v err=%v", found, err)
		}

		// Strictly older authoritative snapshot (rev 5 < rev 6) must not regress revision or resurrect
		// sl-drop, stays non-authoritative, and rebases newer peer directives from rev 5.
		st.mu.Lock()
		st.failSnap = false
		st.rev = 5
		st.mu.Unlock()
		olderOut, err := ctrl.Hydrate(t.Context())
		if err != nil {
			t.Fatalf("stale-rev Hydrate: %v", err)
		}
		if olderOut.Revision != 6 || olderOut.FallbackSeq <= 0 || ctrl.isCacheAuthoritative() {
			t.Fatalf("older authoritative snapshot regressed revision or marked authoritative: %+v", olderOut)
		}
		if hasDirectiveID(olderOut.Directives, "sl-drop") || !hasDirectiveID(olderOut.Directives, "sl-peer") {
			t.Fatalf("older authoritative snapshot rebased directives = %+v, want [sl-peer] without sl-drop", olderOut.Directives)
		}

		// Authoritative rev 6 snapshot heals to authoritative (FallbackSeq == 0) with [sl-peer].
		st.mu.Lock()
		st.rev = 6
		st.mu.Unlock()
		healed, err := ctrl.Hydrate(t.Context())
		if err != nil {
			t.Fatalf("Hydrate after Clear fallback: %v", err)
		}
		if healed.Revision != 6 || healed.FallbackSeq != 0 || !ctrl.isCacheAuthoritative() || len(healed.Directives) != 1 || healed.Directives[0].ID != "sl-peer" {
			t.Fatalf("healed snapshot = %+v, want authoritative [sl-peer] at rev 6", healed)
		}
	})
}

func TestTryHydrateBackwardClock(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st := &flakyStopLossStore{
		failSnap: true,
		snap:     proto.StopLossSnapshot{Revision: 3},
	}
	ctrl := NewController(st, WithClock(func() time.Time { return now }))

	// First attempt fails at t0 and records last retry time.
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("TryHydrate must fail while store is down")
	}

	// Wall clock jumps backward: throttle must reset and allow retry immediately.
	now = now.Add(-10 * time.Second)
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("TryHydrate must still fail while store is down")
	}
	if st.snapCalls != 2 {
		t.Fatalf("backward clock must not stall TryHydrate: calls=%d, want 2", st.snapCalls)
	}

	// Subsequent retry within minInterval of the reset timestamp stays throttled.
	now = now.Add(2 * time.Second)
	st.mu.Lock()
	st.failSnap = false
	st.mu.Unlock()
	if ctrl.TryHydrate(t.Context(), 5*time.Second) {
		t.Fatal("retry within minInterval after backward-clock reset should remain throttled")
	}

	// Another backward jump (or advancing past minInterval) lets TryHydrate succeed.
	now = now.Add(-3 * time.Second)
	if !ctrl.TryHydrate(t.Context(), 5*time.Second) || !ctrl.IsHydrated() {
		t.Fatalf("TryHydrate after recovery + backward clock failed: hydrated=%v calls=%d", ctrl.IsHydrated(), st.snapCalls)
	}
}

func TestZeroValueControllerAndFence(t *testing.T) {
	var ctrl Controller
	d, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID:     "sl-zero",
		Scope:  proto.StopLossScopeMachine,
		Target: "box-z",
		Action: proto.StopLossActionDrain,
	}, 0)
	if err != nil || d.ID != "sl-zero" || snap.Revision != 1 {
		t.Fatalf("zero Controller.Activate = (%+v, %+v, %v)", d, snap, err)
	}
	if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-z")); !IsBlocked(err) {
		t.Fatalf("zero Controller.CheckNewStart = %v, want blocked", err)
	}

	var legacy Fence
	ch := legacy.Ready()
	if ch == nil || legacy.IsReady() {
		t.Fatalf("zero Fence before release: ch=%v ready=%v", ch, legacy.IsReady())
	}
	legacy.MarkLegacyReady()
	if !legacy.IsReady() || !legacy.IsLegacy() {
		t.Fatalf("zero Fence after MarkLegacyReady: ready=%v legacy=%v", legacy.IsReady(), legacy.IsLegacy())
	}
	select {
	case <-ch:
	default:
		t.Fatal("zero Fence Ready channel did not close on MarkLegacyReady")
	}

	var synced Fence
	ch2 := synced.Ready()
	if ch2 == nil || synced.IsReady() {
		t.Fatalf("zero synced Fence before ApplySnapshot: ch=%v ready=%v", ch2, synced.IsReady())
	}
	applied, rev := synced.ApplySnapshot(proto.StopLossSnapshot{Revision: 1})
	if !applied || rev != 1 || !synced.IsReady() {
		t.Fatalf("zero Fence ApplySnapshot: applied=%v rev=%d ready=%v", applied, rev, synced.IsReady())
	}
	select {
	case <-ch2:
	default:
		t.Fatal("zero Fence Ready channel did not close on ApplySnapshot")
	}
}

func TestFenceApplySnapshotClearsLegacyAndTrimsMachineID(t *testing.T) {
	f := NewFence()
	f.MarkLegacyReady()
	if !f.IsLegacy() || !f.IsReady() {
		t.Fatalf("expected legacy ready fence: ready=%v legacy=%v", f.IsReady(), f.IsLegacy())
	}

	applied, rev := f.ApplySnapshot(proto.StopLossSnapshot{
		Revision:  3,
		MachineID: wireids.MachineID("  box-trim  "),
		Directives: []proto.StopLossDirective{
			{
				ID: "sl-m", Scope: proto.StopLossScopeMachine, Target: "box-trim",
				Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 3,
			},
		},
	})
	if !applied || rev != 3 {
		t.Fatalf("ApplySnapshot = (%v, %d), want (true, 3)", applied, rev)
	}
	if f.IsLegacy() {
		t.Fatal("ApplySnapshot must clear legacy flag once an authoritative snapshot is applied")
	}
	if got := f.MachineID(); got != "box-trim" {
		t.Fatalf("MachineID = %q, want %q", got, "box-trim")
	}
	if _, cancel := f.CancelsActive(NewTarget()); !cancel {
		t.Fatal("trimmed MachineID must match ScopeMachine directive when target omits machine")
	}
	f.MarkLegacyReady()
	if f.IsLegacy() {
		t.Fatal("late MarkLegacyReady must not revert an already-synced fence back to legacy")
	}
}

func TestControllerActivateSubMillisecondTTLClampsToOneMS(t *testing.T) {
	st := &flakyStopLossStore{snap: proto.StopLossSnapshot{Revision: 1}}
	ctrl := NewController(st)

	if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID:     "sl-subms",
		Scope:  proto.StopLossScopeMachine,
		Target: "box-1",
		Action: proto.StopLossActionDrain,
	}, 500*time.Microsecond); err != nil {
		t.Fatalf("Activate sub-ms TTL: %v", err)
	}
	if st.lastTTLMillis != 1 {
		t.Fatalf("sub-ms positive TTL passed ttlMillis=%d, want 1 (must not truncate to permanent 0)", st.lastTTLMillis)
	}

	if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID:     "sl-zero-ttl",
		Scope:  proto.StopLossScopeMachine,
		Target: "box-1",
		Action: proto.StopLossActionDrain,
	}, 0); err != nil {
		t.Fatalf("Activate zero TTL: %v", err)
	}
	if st.lastTTLMillis != 0 {
		t.Fatalf("zero TTL passed ttlMillis=%d, want 0", st.lastTTLMillis)
	}
}
