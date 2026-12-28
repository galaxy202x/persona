package stoploss

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type gatedStopLossStore struct {
	mu       sync.Mutex
	rev      int64
	items    map[proto.StopLossDirectiveID]proto.StopLossDirective
	failSnap bool
	onSnap   func(ctx context.Context, call int) (proto.StopLossSnapshot, error, bool)
	snapSeq  int
}

func (g *gatedStopLossStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, _ int64) (proto.StopLossDirective, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rev++
	req.Revision = g.rev
	req.State = proto.StopLossStateActive
	if g.items == nil {
		g.items = map[proto.StopLossDirectiveID]proto.StopLossDirective{}
	}
	g.items[req.ID] = req
	return req, nil
}

func (g *gatedStopLossStore) ClearStopLossDirective(_ context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	cur, ok := g.items[id]
	if !ok {
		return proto.StopLossDirective{}, false, nil
	}
	g.rev++
	cur.Revision = g.rev
	cur.State = proto.StopLossStateCleared
	cur.ClearedBy = clearedBy
	g.items[id] = cur
	return cur, true, nil
}

func (g *gatedStopLossStore) activeLocked() []proto.StopLossDirective {
	var out []proto.StopLossDirective
	for _, d := range g.items {
		if d.State == proto.StopLossStateActive {
			out = append(out, d)
		}
	}
	return out
}

func (g *gatedStopLossStore) ActiveStopLossSnapshot(ctx context.Context) (proto.StopLossSnapshot, error) {
	g.mu.Lock()
	g.snapSeq++
	call := g.snapSeq
	hook := g.onSnap
	fail := g.failSnap
	snap := proto.StopLossSnapshot{Revision: g.rev, Directives: g.activeLocked()}
	g.mu.Unlock()
	if hook != nil {
		if hsnap, herr, handled := hook(ctx, call); handled {
			return hsnap, herr
		}
	}
	if fail {
		return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable")
	}
	return snap, nil
}

func (g *gatedStopLossStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.activeLocked(), g.rev, nil
}

func (g *gatedStopLossStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	return 0, nil
}

func hasDirectiveID(list []proto.StopLossDirective, id proto.StopLossDirectiveID) bool {
	return slices.ContainsFunc(list, func(d proto.StopLossDirective) bool { return d.ID == id })
}

func TestControllerConcurrentFallbackMutations(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("concurrent Activate fallbacks out of revision order preserve both directives", func(t *testing.T) {
		d1InSnap := make(chan struct{})
		releaseD1 := make(chan struct{})
		st := &gatedStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-init": {
					ID: "sl-init", Scope: proto.StopLossScopeMachine, Target: "box-0",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.failSnap = true
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 { // D1's snapshot read
				close(d1InSnap)
				<-releaseD1
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		type actRes struct {
			created proto.StopLossDirective
			snap    proto.StopLossSnapshot
			err     error
		}
		resCh := make(chan actRes, 1)
		go func() {
			created, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-d1", Scope: proto.StopLossScopeMachine, Target: "box-1", Action: proto.StopLossActionCancel,
			}, 0)
			resCh <- actRes{created, snap, err}
		}()

		<-d1InSnap
		created2, snap2, err2 := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-d2", Scope: proto.StopLossScopeMachine, Target: "box-2", Action: proto.StopLossActionDrain,
		}, 0)
		if err2 != nil || created2.Revision != 6 || snap2.Revision != 6 {
			t.Fatalf("Activate D2: created=%+v snap=%+v err=%v", created2, snap2, err2)
		}
		close(releaseD1)

		r1 := <-resCh
		if r1.err != nil || r1.created.Revision != 5 || r1.snap.Revision != 6 {
			t.Fatalf("Activate D1: created=%+v snap=%+v err=%v", r1.created, r1.snap, r1.err)
		}
		for _, id := range []proto.StopLossDirectiveID{"sl-init", "sl-d1", "sl-d2"} {
			if !hasDirectiveID(r1.snap.Directives, id) {
				t.Fatalf("snap1 missing %s: %+v", id, r1.snap.Directives)
			}
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-1")); !cancel {
			t.Fatal("D1 cancel directive not enforced locally")
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-1")); !IsBlocked(err) {
			t.Fatalf("D1 did not block new starts on box-1: %v", err)
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-2")); !IsBlocked(err) {
			t.Fatalf("D2 did not block new starts on box-2: %v", err)
		}
		if ctrl.isCacheAuthoritative() {
			t.Fatal("merged fallback cache must remain non-authoritative until Hydrate")
		}
	})

	t.Run("concurrent Clear fallback rev 5 after Activate fallback rev 6 removes cleared directive", func(t *testing.T) {
		clearInSnap := make(chan struct{})
		releaseClear := make(chan struct{})
		st := &gatedStopLossStore{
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

		st.mu.Lock()
		st.failSnap = true
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 { // Clear's snapshot read
				close(clearInSnap)
				<-releaseClear
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		type clearRes struct {
			snap  proto.StopLossSnapshot
			found bool
			err   error
		}
		resCh := make(chan clearRes, 1)
		go func() {
			_, snap, found, err := ctrl.Clear(t.Context(), "sl-drop", "operator")
			resCh <- clearRes{snap, found, err}
		}()

		<-clearInSnap
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-new", Scope: proto.StopLossScopeMachine, Target: "box-new", Action: proto.StopLossActionDrain,
		}, 0); err != nil {
			t.Fatalf("Activate sl-new: %v", err)
		}
		close(releaseClear)

		res := <-resCh
		if res.err != nil || !res.found || res.snap.Revision != 6 {
			t.Fatalf("Clear: snap=%+v found=%v err=%v", res.snap, res.found, res.err)
		}
		if hasDirectiveID(res.snap.Directives, "sl-drop") || !hasDirectiveID(res.snap.Directives, "sl-new") {
			t.Fatalf("Clear fallback lost clear or clobbered sl-new: %+v", res.snap.Directives)
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-drop")); err != nil {
			t.Fatalf("cleared directive still blocks box-drop: %v", err)
		}
		if err := ctrl.CheckNewStart(NewTarget().WithMachine("box-new")); !IsBlocked(err) {
			t.Fatalf("sl-new no longer blocks box-new: %v", err)
		}
	})

	t.Run("mixed succeeding rev 5 snapshot after rev 6 fallback still merges rev 5 directive", func(t *testing.T) {
		d1InSnap := make(chan struct{})
		releaseD1 := make(chan struct{})
		st := &gatedStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-init": {
					ID: "sl-init", Scope: proto.StopLossScopeMachine, Target: "box-0",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 { // D1's snapshot read succeeds at rev 5, then pauses before returning to Controller.
				st.mu.Lock()
				rev5Snap := proto.StopLossSnapshot{Revision: st.rev, Directives: st.activeLocked()}
				st.failSnap = true // subsequent D2 snapshot read fails
				st.mu.Unlock()
				close(d1InSnap)
				<-releaseD1
				return rev5Snap, nil, true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		resCh := make(chan proto.StopLossSnapshot, 1)
		errCh := make(chan error, 1)
		go func() {
			_, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-d1", Scope: proto.StopLossScopeMachine, Target: "box-1", Action: proto.StopLossActionCancel,
			}, 0)
			resCh <- snap
			errCh <- err
		}()

		<-d1InSnap
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-d2", Scope: proto.StopLossScopeMachine, Target: "box-2", Action: proto.StopLossActionDrain,
		}, 0); err != nil {
			t.Fatalf("Activate D2: %v", err)
		}
		close(releaseD1)

		snap1 := <-resCh
		if err := <-errCh; err != nil {
			t.Fatalf("Activate D1: %v", err)
		}
		if snap1.Revision != 6 || !hasDirectiveID(snap1.Directives, "sl-d1") || !hasDirectiveID(snap1.Directives, "sl-d2") {
			t.Fatalf("mixed rev-5 snapshot + rev-6 fallback dropped directive: %+v", snap1)
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-1")); !cancel {
			t.Fatal("D1 cancel directive not enforced after mixed rev-5 read")
		}
	})

	t.Run("out-of-order same-ID Activate rev 5 after Clear rev 6 does not resurrect", func(t *testing.T) {
		actInSnap := make(chan struct{})
		releaseAct := make(chan struct{})
		st := &gatedStopLossStore{rev: 4}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.failSnap = true
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				close(actInSnap)
				<-releaseAct
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		done := make(chan error, 1)
		go func() {
			_, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-same", Scope: proto.StopLossScopeMachine, Target: "box-same", Action: proto.StopLossActionCancel,
			}, 0)
			done <- err
		}()

		<-actInSnap
		if _, _, found, err := ctrl.Clear(t.Context(), "sl-same", "operator"); err != nil || !found {
			t.Fatalf("Clear sl-same: found=%v err=%v", found, err)
		}
		close(releaseAct)
		if err := <-done; err != nil {
			t.Fatalf("Activate sl-same: %v", err)
		}
		if hasDirectiveID(ctrl.Snapshot().Directives, "sl-same") {
			t.Fatalf("stale rev-5 Activate resurrected rev-6 Clear: %+v", ctrl.Snapshot().Directives)
		}
	})

	t.Run("out-of-order same-ID Clear rev 5 after re-Activate rev 6 does not clobber", func(t *testing.T) {
		clearInSnap := make(chan struct{})
		releaseClear := make(chan struct{})
		st := &gatedStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-same": {
					ID: "sl-same", Scope: proto.StopLossScopeMachine, Target: "box-same",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.failSnap = true
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				close(clearInSnap)
				<-releaseClear
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		done := make(chan error, 1)
		go func() {
			_, _, _, err := ctrl.Clear(t.Context(), "sl-same", "operator")
			done <- err
		}()

		<-clearInSnap
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-same", Scope: proto.StopLossScopeMachine, Target: "box-same", Action: proto.StopLossActionCancel,
		}, 0); err != nil {
			t.Fatalf("re-Activate sl-same: %v", err)
		}
		close(releaseClear)
		if err := <-done; err != nil {
			t.Fatalf("Clear sl-same: %v", err)
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-same")); !cancel {
			t.Fatalf("stale rev-5 Clear clobbered rev-6 re-Activate: %+v", ctrl.Snapshot().Directives)
		}
	})

	t.Run("delayed rev 5 Activate after authoritative rev 6 and fallback rev 7 does not resurrect", func(t *testing.T) {
		actInSnap := make(chan struct{})
		releaseAct := make(chan struct{})
		st := &gatedStopLossStore{rev: 4}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				close(actInSnap)
				<-releaseAct
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		done := make(chan error, 1)
		go func() {
			_, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-old", Scope: proto.StopLossScopeMachine, Target: "box-old", Action: proto.StopLossActionCancel,
			}, 0)
			done <- err
		}()

		<-actInSnap
		// Clear sl-old at rev 6 with a succeeding authoritative snapshot read.
		if _, snap6, found, err := ctrl.Clear(t.Context(), "sl-old", "operator"); err != nil || !found || snap6.Revision != 6 {
			t.Fatalf("Clear rev 6: snap=%+v found=%v err=%v", snap6, found, err)
		}
		// Now Activate sl-other at rev 7 with snapshot failure -> cache is non-authoritative at rev 7.
		st.mu.Lock()
		st.failSnap = true
		st.mu.Unlock()
		if _, snap7, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-other", Scope: proto.StopLossScopeMachine, Target: "box-other", Action: proto.StopLossActionDrain,
		}, 0); err != nil || snap7.Revision != 7 {
			t.Fatalf("Activate rev 7: snap=%+v err=%v", snap7, err)
		}
		// Release delayed rev-5 Activate: must NOT resurrect sl-old because authoritative rev 6 already superseded rev 5.
		close(releaseAct)
		if err := <-done; err != nil {
			t.Fatalf("delayed Activate: %v", err)
		}
		snap := ctrl.Snapshot()
		if hasDirectiveID(snap.Directives, "sl-old") || !hasDirectiveID(snap.Directives, "sl-other") {
			t.Fatalf("delayed rev-5 Activate resurrected sl-old after auth rev 6: %+v", snap.Directives)
		}
	})

	t.Run("mixed succeeding rev 5 Clear snapshot after rev 6 fallback removes cleared directive", func(t *testing.T) {
		clearInSnap := make(chan struct{})
		releaseClear := make(chan struct{})
		st := &gatedStopLossStore{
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

		st.mu.Lock()
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				st.mu.Lock()
				rev5Snap := proto.StopLossSnapshot{Revision: st.rev, Directives: st.activeLocked()}
				st.failSnap = true
				st.mu.Unlock()
				close(clearInSnap)
				<-releaseClear
				return rev5Snap, nil, true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		snapCh := make(chan proto.StopLossSnapshot, 1)
		errCh := make(chan error, 1)
		go func() {
			_, snap, _, err := ctrl.Clear(t.Context(), "sl-drop", "operator")
			snapCh <- snap
			errCh <- err
		}()

		<-clearInSnap
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-keep", Scope: proto.StopLossScopeMachine, Target: "box-keep", Action: proto.StopLossActionDrain,
		}, 0); err != nil {
			t.Fatalf("Activate sl-keep: %v", err)
		}
		close(releaseClear)

		snap := <-snapCh
		if err := <-errCh; err != nil {
			t.Fatalf("Clear sl-drop: %v", err)
		}
		if snap.Revision != 6 || hasDirectiveID(snap.Directives, "sl-drop") || !hasDirectiveID(snap.Directives, "sl-keep") {
			t.Fatalf("mixed rev-5 Clear + rev-6 fallback failed: %+v", snap)
		}
	})

	t.Run("rev 5 Activate reading rev 6 cleared snapshot after rev 7 fallback does not resurrect and restores peer", func(t *testing.T) {
		actCommitted := make(chan struct{})
		releaseRead := make(chan struct{})
		readDone := make(chan struct{})
		releaseReturn := make(chan struct{})
		st := &gatedStopLossStore{rev: 4}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 { // Activate(A) at rev 5 enters snapshot read
				close(actCommitted)
				<-releaseRead
				st.mu.Lock()
				rev6Snap := proto.StopLossSnapshot{Revision: st.rev, Directives: st.activeLocked()}
				st.failSnap = true
				st.mu.Unlock()
				close(readDone)
				<-releaseReturn
				return rev6Snap, nil, true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		snapCh := make(chan proto.StopLossSnapshot, 1)
		errCh := make(chan error, 1)
		go func() {
			_, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-a", Scope: proto.StopLossScopeMachine, Target: "box-a", Action: proto.StopLossActionCancel,
			}, 0)
			snapCh <- snap
			errCh <- err
		}()

		<-actCommitted
		// Peer clears sl-a and activates sl-peer at rev 6 directly in store before Activate(A) reads snapshot.
		st.mu.Lock()
		st.rev = 6
		curA := st.items["sl-a"]
		curA.State = proto.StopLossStateCleared
		curA.Revision = 6
		st.items["sl-a"] = curA
		st.items["sl-peer"] = proto.StopLossDirective{
			ID: "sl-peer", Scope: proto.StopLossScopeMachine, Target: "box-peer",
			Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 6,
		}
		st.mu.Unlock()
		close(releaseRead)

		<-readDone
		// Unrelated Activate(B) commits at rev 7 and installs fallback before Activate(A)'s rev-6 snapshot returns.
		_, snapB, errB := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-b", Scope: proto.StopLossScopeMachine, Target: "box-b", Action: proto.StopLossActionDrain,
		}, 0)
		if errB != nil || snapB.Revision != 7 || snapB.FallbackSeq <= 0 {
			t.Fatalf("Activate B: snap=%+v err=%v", snapB, errB)
		}
		close(releaseReturn)

		snapA := <-snapCh
		if err := <-errCh; err != nil {
			t.Fatalf("Activate A: %v", err)
		}
		if snapA.Revision != 7 || snapA.FallbackSeq <= snapB.FallbackSeq {
			t.Fatalf("expected bumped FallbackSeq at rev 7: snapB=%+v snapA=%+v", snapB, snapA)
		}
		if hasDirectiveID(snapA.Directives, "sl-a") {
			t.Fatalf("superseded rev-5 Activate resurrected sl-a cleared in rev-6 snapshot: %+v", snapA.Directives)
		}
		if !hasDirectiveID(snapA.Directives, "sl-peer") || !hasDirectiveID(snapA.Directives, "sl-b") {
			t.Fatalf("rebased rev-7 fallback missing sl-peer or sl-b: %+v", snapA.Directives)
		}
	})

	t.Run("rev 5 Clear reading rev 6 reactivated snapshot after rev 7 fallback preserves reactivation", func(t *testing.T) {
		clearCommitted := make(chan struct{})
		releaseRead := make(chan struct{})
		readDone := make(chan struct{})
		releaseReturn := make(chan struct{})
		st := &gatedStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-a": {
					ID: "sl-a", Scope: proto.StopLossScopeMachine, Target: "box-a",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		if _, err := ctrl.Hydrate(t.Context()); err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}

		st.mu.Lock()
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				close(clearCommitted)
				<-releaseRead
				st.mu.Lock()
				rev6Snap := proto.StopLossSnapshot{Revision: st.rev, Directives: st.activeLocked()}
				st.failSnap = true
				st.mu.Unlock()
				close(readDone)
				<-releaseReturn
				return rev6Snap, nil, true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		snapCh := make(chan proto.StopLossSnapshot, 1)
		errCh := make(chan error, 1)
		go func() {
			_, snap, _, err := ctrl.Clear(t.Context(), "sl-a", "operator")
			snapCh <- snap
			errCh <- err
		}()

		<-clearCommitted
		// Peer reactivates sl-a with Cancel at rev 6 before Clear(A)'s snapshot read runs.
		st.mu.Lock()
		st.rev = 6
		st.items["sl-a"] = proto.StopLossDirective{
			ID: "sl-a", Scope: proto.StopLossScopeMachine, Target: "box-a",
			Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 6,
		}
		st.mu.Unlock()
		close(releaseRead)

		<-readDone
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-b", Scope: proto.StopLossScopeMachine, Target: "box-b", Action: proto.StopLossActionDrain,
		}, 0); err != nil {
			t.Fatalf("Activate B: %v", err)
		}
		close(releaseReturn)

		snapClear := <-snapCh
		if err := <-errCh; err != nil {
			t.Fatalf("Clear A: %v", err)
		}
		if _, cancel := ctrl.ShouldCancelActive(NewTarget().WithMachine("box-a")); !cancel {
			t.Fatalf("superseded rev-5 Clear clobbered rev-6 Cancel reactivation: %+v", snapClear.Directives)
		}
		if !hasDirectiveID(snapClear.Directives, "sl-b") {
			t.Fatalf("rebased rev-7 fallback lost sl-b: %+v", snapClear.Directives)
		}
	})

	t.Run("controller-to-fence propagation delivers same-revision fallback corrections and authoritative heals", func(t *testing.T) {
		d1InSnap := make(chan struct{})
		releaseD1 := make(chan struct{})
		st := &gatedStopLossStore{
			rev: 4,
			items: map[proto.StopLossDirectiveID]proto.StopLossDirective{
				"sl-init": {
					ID: "sl-init", Scope: proto.StopLossScopeMachine, Target: "box-0",
					Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 4,
				},
			},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))
		initSnap, err := ctrl.Hydrate(t.Context())
		if err != nil {
			t.Fatalf("initial Hydrate: %v", err)
		}
		fence := NewFence(WithFenceClock(func() time.Time { return now }))
		if applied, _ := fence.ApplySnapshot(initSnap); !applied {
			t.Fatal("initial fence ApplySnapshot failed")
		}

		st.mu.Lock()
		st.failSnap = true
		st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
			if call == 2 {
				close(d1InSnap)
				<-releaseD1
				return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
			}
			return proto.StopLossSnapshot{}, nil, false
		}
		st.mu.Unlock()

		snap1Ch := make(chan proto.StopLossSnapshot, 1)
		err1Ch := make(chan error, 1)
		go func() {
			_, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-d1", Scope: proto.StopLossScopeMachine, Target: "box-1", Action: proto.StopLossActionCancel,
			}, 0)
			snap1Ch <- snap
			err1Ch <- err
		}()

		<-d1InSnap
		_, snap2, err2 := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-d2", Scope: proto.StopLossScopeMachine, Target: "box-2", Action: proto.StopLossActionDrain,
		}, 0)
		if err2 != nil {
			t.Fatalf("Activate D2: %v", err2)
		}
		// Incomplete rev-6 fallback (seq 1) is broadcast first.
		if applied, rev := fence.ApplySnapshot(snap2); !applied || rev != 6 {
			t.Fatalf("fence ApplySnapshot(snap2): applied=%v rev=%d", applied, rev)
		}
		if _, cancel := fence.CancelsActive(NewTarget().WithMachine("box-1")); cancel {
			t.Fatal("unexpected D1 before merged correction")
		}

		// Delayed rev-5 Activate merges at rev 6 (seq 2) and broadcasts corrected snapshot.
		close(releaseD1)
		snap1 := <-snap1Ch
		if err := <-err1Ch; err != nil {
			t.Fatalf("Activate D1: %v", err)
		}
		if applied, rev := fence.ApplySnapshot(snap1); !applied || rev != 6 {
			t.Fatalf("fence rejected same-revision merged fallback correction: snap2=%+v snap1=%+v applied=%v rev=%d", snap2, snap1, applied, rev)
		}
		if _, cancel := fence.CancelsActive(NewTarget().WithMachine("box-1")); !cancel {
			t.Fatal("fence did not enforce D1 after corrected rev-6 fallback")
		}
		if _, blocked := fence.BlocksNewStart(NewTarget().WithMachine("box-2")); !blocked {
			t.Fatal("fence lost D2 after corrected rev-6 fallback")
		}

		// Re-delivering the stale seq-1 fallback out of order must be rejected and keep D1.
		if applied, _ := fence.ApplySnapshot(snap2); applied {
			t.Fatal("fence accepted older same-revision fallback seq out of order")
		}
		if _, cancel := fence.CancelsActive(NewTarget().WithMachine("box-1")); !cancel {
			t.Fatal("stale fallback replay erased D1 on fence")
		}

		// Authoritative same-revision Hydrate (FallbackSeq == 0) replaces fallback on fence and locks rev 6.
		st.mu.Lock()
		st.failSnap = false
		st.onSnap = nil
		st.items["sl-peer"] = proto.StopLossDirective{
			ID: "sl-peer", Scope: proto.StopLossScopeMachine, Target: "box-peer",
			Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 6,
		}
		st.mu.Unlock()
		healed, err := ctrl.Hydrate(t.Context())
		if err != nil || healed.FallbackSeq != 0 || healed.Revision != 6 {
			t.Fatalf("Hydrate heal: snap=%+v err=%v", healed, err)
		}
		if applied, rev := fence.ApplySnapshot(healed); !applied || rev != 6 {
			t.Fatalf("fence rejected same-revision authoritative heal: applied=%v rev=%d", applied, rev)
		}
		if _, cancel := fence.CancelsActive(NewTarget().WithMachine("box-peer")); !cancel {
			t.Fatal("fence did not apply sl-peer from authoritative rev-6 heal")
		}
		// Once authoritative at rev 6, any same-revision fallback (even with a higher FallbackSeq) or duplicate is rejected.
		staleHighSeq := snap1
		staleHighSeq.FallbackSeq = snap1.FallbackSeq + 10
		if applied, _ := fence.ApplySnapshot(staleHighSeq); applied {
			t.Fatal("fence allowed partial fallback to overwrite authoritative same-revision snapshot")
		}
		if applied, _ := fence.ApplySnapshot(healed); applied {
			t.Fatal("fence accepted duplicate authoritative same-revision snapshot")
		}
	})

	for _, via := range []string{"Hydrate", "List"} {
		t.Run(via+" with authRev < rev < cur.Revision advances authRev and blocks delayed resurrection", func(t *testing.T) {
			actInSnap := make(chan struct{})
			releaseAct := make(chan struct{})
			st := &gatedStopLossStore{rev: 4}
			ctrl := NewController(st, WithClock(func() time.Time { return now }))
			if _, err := ctrl.Hydrate(t.Context()); err != nil {
				t.Fatalf("initial Hydrate: %v", err)
			}

			st.mu.Lock()
			st.failSnap = true
			st.onSnap = func(_ context.Context, call int) (proto.StopLossSnapshot, error, bool) {
				if call == 2 { // delayed rev-5 Activate(sl-a)
					close(actInSnap)
					<-releaseAct
					return proto.StopLossSnapshot{}, errors.New("db snapshot unavailable"), true
				}
				return proto.StopLossSnapshot{}, nil, false
			}
			st.mu.Unlock()

			done := make(chan error, 1)
			go func() {
				_, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
					ID: "sl-a", Scope: proto.StopLossScopeMachine, Target: "box-a", Action: proto.StopLossActionCancel,
				}, 0)
				done <- err
			}()

			<-actInSnap
			// Peer clears sl-a at rev 6, then Activate(sl-b) installs rev-7 fallback while snapshot read fails.
			st.mu.Lock()
			st.rev = 6
			curA := st.items["sl-a"]
			curA.State = proto.StopLossStateCleared
			curA.Revision = 6
			st.items["sl-a"] = curA
			st.items["sl-peer"] = proto.StopLossDirective{
				ID: "sl-peer", Scope: proto.StopLossScopeMachine, Target: "box-peer",
				Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 6,
			}
			st.mu.Unlock()
			if _, snapB, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-b", Scope: proto.StopLossScopeMachine, Target: "box-b", Action: proto.StopLossActionDrain,
			}, 0); err != nil || snapB.Revision != 7 {
				t.Fatalf("Activate B: snap=%+v err=%v", snapB, err)
			}

			// A rev-6 Hydrate or List (authRev 4 < 6 < cur.Revision 7) rebases onto rev 6 and advances authRev to 6.
			st.mu.Lock()
			st.failSnap = false
			st.rev = 6
			savedB := st.items["sl-b"]
			delete(st.items, "sl-b")
			st.mu.Unlock()
			if via == "Hydrate" {
				out, err := ctrl.Hydrate(t.Context())
				if err != nil || out.Revision != 7 || out.FallbackSeq <= 0 {
					t.Fatalf("rebased Hydrate: out=%+v err=%v", out, err)
				}
			} else {
				if _, rev, err := ctrl.List(t.Context(), false, 100); err != nil || rev != 6 {
					t.Fatalf("rebased List: rev=%d err=%v", rev, err)
				}
			}
			st.mu.Lock()
			st.rev = 7
			st.items["sl-b"] = savedB
			st.mu.Unlock()

			// Now release delayed rev-5 Activate(sl-a): authRev is 6, so sl-a must NOT resurrect.
			close(releaseAct)
			if err := <-done; err != nil {
				t.Fatalf("delayed Activate(sl-a): %v", err)
			}
			snap := ctrl.Snapshot()
			if hasDirectiveID(snap.Directives, "sl-a") {
				t.Fatalf("%s did not advance authRev; delayed rev-5 Activate resurrected sl-a: %+v", via, snap.Directives)
			}
			if !hasDirectiveID(snap.Directives, "sl-peer") || !hasDirectiveID(snap.Directives, "sl-b") {
				t.Fatalf("cache after %s rebase missing sl-peer or sl-b: %+v", via, snap.Directives)
			}
		})
	}
}

func TestControllerFallbackStateMachineProperties(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ids := []proto.StopLossDirectiveID{"sl-a", "sl-b", "sl-c", "sl-d"}

	rapid.Check(t, func(t *rapid.T) {
		type commitOp struct {
			rev       int64
			id        proto.StopLossDirectiveID
			activate  bool
			directive proto.StopLossDirective
			snapshot  proto.StopLossSnapshot // full authoritative state right after rev
		}

		// Build a monotonic store commit history.
		nOps := rapid.IntRange(1, 14).Draw(t, "n_ops")
		state := map[proto.StopLossDirectiveID]proto.StopLossDirective{}
		commits := make([]commitOp, 0, nOps)
		for i := 1; i <= nOps; i++ {
			rev := int64(i)
			id := rapid.SampledFrom(ids).Draw(t, "id")
			activate := rapid.Bool().Draw(t, "activate")
			var d proto.StopLossDirective
			if activate {
				action := rapid.SampledFrom([]proto.StopLossAction{proto.StopLossActionDrain, proto.StopLossActionCancel}).Draw(t, "action")
				d = proto.StopLossDirective{
					ID:       id,
					Scope:    proto.StopLossScopeMachine,
					Target:   "box-" + string(id),
					Action:   action,
					State:    proto.StopLossStateActive,
					Revision: rev,
				}
				state[id] = d
			} else {
				delete(state, id)
			}
			activeList := make([]proto.StopLossDirective, 0, len(state))
			for _, cur := range state {
				activeList = append(activeList, cur)
			}
			commits = append(commits, commitOp{
				rev:       rev,
				id:        id,
				activate:  activate,
				directive: d,
				snapshot:  proto.StopLossSnapshot{Revision: rev, Directives: activeDirectivesAt(activeList, now)},
			})
		}

		// Construct an arbitrary out-of-order delivery schedule of all fallback mutations
		// interspersed with authoritative snapshots (both Hydrate and rebase-eligible reads).
		type event struct {
			kind   int // 0=fallback mutation, 1=authoritative store, 2=rebase-eligible store read
			commit commitOp
		}
		events := make([]event, 0, nOps+8)
		for _, c := range commits {
			events = append(events, event{kind: 0, commit: c})
		}
		nAuth := rapid.IntRange(0, 6).Draw(t, "n_auth")
		for range nAuth {
			idx := rapid.IntRange(0, nOps-1).Draw(t, "auth_idx")
			kind := rapid.IntRange(1, 2).Draw(t, "auth_kind")
			events = append(events, event{kind: kind, commit: commits[idx]})
		}
		// Fisher-Yates shuffle driven by rapid.
		for i := len(events) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(t, "swap")
			events[i], events[j] = events[j], events[i]
		}

		ctrl := NewController(&gatedStopLossStore{}, WithClock(func() time.Time { return now }))
		fence := NewFence(WithFenceClock(func() time.Time { return now }))
		var prevRev int64
		var emitted []proto.StopLossSnapshot
		for _, ev := range events {
			ctrl.mu.Lock()
			var out proto.StopLossSnapshot
			switch ev.kind {
			case 1:
				out = ctrl.storeAuthoritativeLocked(ev.commit.snapshot)
			case 2:
				out = ctrl.storeAuthoritativeLocked(ev.commit.snapshot)
				if !ctrl.isCacheAuthoritative() {
					out = ctrl.rebaseFallbackOntoAuthoritativeLocked(ev.commit.snapshot)
				}
			default:
				if ev.commit.activate {
					d := ev.commit.directive
					out = ctrl.applyFallbackMutationLocked(ev.commit.rev, ev.commit.id, &d)
				} else {
					out = ctrl.applyFallbackMutationLocked(ev.commit.rev, ev.commit.id, nil)
				}
			}
			ctrl.mu.Unlock()

			// Invariant 1: snapshot revision is strictly monotonic non-decreasing.
			if out.Revision < prevRev {
				t.Fatalf("revision regressed from %d to %d", prevRev, out.Revision)
			}
			prevRev = out.Revision
			emitted = append(emitted, out)
		}

		// Invariant 2: once every mutation up to nOps has been delivered in ANY order,
		// the cache matches the exact ground-truth final store state for every ID.
		finalSnap := ctrl.Snapshot()
		wantFinal := commits[len(commits)-1].snapshot
		if finalSnap.Revision != wantFinal.Revision {
			t.Fatalf("final revision = %d, want %d", finalSnap.Revision, wantFinal.Revision)
		}
		if !slices.Equal(finalSnap.Directives, wantFinal.Directives) {
			t.Fatalf("final directives after out-of-order delivery = %+v, want %+v", finalSnap.Directives, wantFinal.Directives)
		}

		// Invariant 3: delivering all emitted controller snapshots in order (or shuffled) to a Fence
		// converges to the exact final controller directive set without regressing.
		for i := len(emitted) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(t, "fence_swap")
			emitted[i], emitted[j] = emitted[j], emitted[i]
		}
		for _, s := range emitted {
			fence.ApplySnapshot(s)
		}
		fence.ApplySnapshot(finalSnap)
		fenceSnap := fence.Snapshot()
		if fenceSnap.Revision != finalSnap.Revision || !slices.Equal(fenceSnap.Directives, finalSnap.Directives) {
			t.Fatalf("fence diverged from controller after delivery: fence=%+v ctrl=%+v", fenceSnap, finalSnap)
		}

		// Invariant 4: authoritative read at latest revision always heals both Controller and Fence
		// to authoritative (FallbackSeq == 0) and rejects subsequent stale/partial same-rev writes.
		ctrl.mu.Lock()
		healed := ctrl.storeAuthoritativeLocked(wantFinal)
		auth := ctrl.isCacheAuthoritative()
		ctrl.mu.Unlock()
		if !auth || healed.FallbackSeq != 0 || !slices.Equal(healed.Directives, wantFinal.Directives) || healed.Revision != wantFinal.Revision {
			t.Fatalf("final authoritative heal = (%+v, auth=%v), want (%+v, true)", healed, auth, wantFinal)
		}
		fence.ApplySnapshot(healed)
		if got := fence.Snapshot(); got.FallbackSeq != 0 || !slices.Equal(got.Directives, wantFinal.Directives) {
			t.Fatalf("fence after authoritative heal = %+v, want %+v", got, wantFinal)
		}
		if applied, _ := fence.ApplySnapshot(proto.StopLossSnapshot{Revision: wantFinal.Revision, FallbackSeq: 999}); applied {
			t.Fatal("fence accepted partial fallback over authoritative same-revision snapshot")
		}
	})
}
