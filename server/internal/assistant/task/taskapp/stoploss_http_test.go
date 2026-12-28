package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

type fakeDetailedStopLossDevs struct {
	nodeInterrupted [][2]string
}

func (f *fakeDetailedStopLossDevs) BroadcastStopLossDetailed(_ context.Context, _ proto.StopLossSnapshot) (int, int, [][2]string) {
	return len(f.nodeInterrupted), 1, f.nodeInterrupted
}

func TestApplyStopLossEffectsDeduplicatesNodeInterruptsAndPreservesAllOwnerCards(t *testing.T) {
	ctrl := stoploss.NewController(nil)
	d, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID: "sl-dedup", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionCancel, Reason: "halt",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	devs := &fakeDetailedStopLossDevs{
		nodeInterrupted: [][2]string{{"box", "s-node-already"}},
	}
	var mgrInterrupted []string
	interrupted, _ := ApplyStopLossEffects(
		t.Context(), ctrl, d, snap, devs,
		nil,
		func() []proto.Interaction {
			return []proto.Interaction{
				{ID: "ix-perm", MachineID: "box", SessionID: "s-perm", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Delete production release and send announcement", ToolInput: json.RawMessage(`{"command":"delete prod release and send announcement"}`)},
				{ID: "ix-q", MachineID: "box", SessionID: "s-form", Kind: proto.IxQuestion, Fields: []proto.Field{{Key: "token", Label: "Token", Secret: true}}},
			}
		},
		func(m string) string { return m },
		func(context.Context) []proto.Session {
			return []proto.Session{
				{MachineID: "box", SessionID: "s-node-already", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-mgr-only", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-perm", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-form", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
			}
		},
		func(_ context.Context, sess proto.Session) stoploss.Target {
			return StopLossTarget("", "", "", sess.MachineID, sess.Launcher, sess.Model, sess.SessionID)
		},
		func(_ context.Context, _ string, sid string) error {
			mgrInterrupted = append(mgrInterrupted, sid)
			return nil
		},
	)
	if len(mgrInterrupted) != 1 || mgrInterrupted[0] != "s-mgr-only" {
		t.Fatalf("mgrInterrupted = %v, want [s-mgr-only] (node-interrupted & ownerDecides sessions must be skipped)", mgrInterrupted)
	}
	if interrupted != 2 {
		t.Fatalf("total interrupted = %d, want 2 (1 node + 1 manager, zero double-count)", interrupted)
	}
}

type fallbackHealStore struct {
	mu          sync.Mutex
	failSnap    bool
	rev         int64
	expireCount int64
	items       map[proto.StopLossDirectiveID]proto.StopLossDirective
}

func (s *fallbackHealStore) ActivateStopLossDirective(_ context.Context, req proto.StopLossDirective, _ int64) (proto.StopLossDirective, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev++
	req.Revision = s.rev
	req.State = proto.StopLossStateActive
	if s.items == nil {
		s.items = map[proto.StopLossDirectiveID]proto.StopLossDirective{}
	}
	s.items[req.ID] = req
	return req, nil
}

func (s *fallbackHealStore) ClearStopLossDirective(_ context.Context, _ proto.StopLossDirectiveID, _ string) (proto.StopLossDirective, bool, error) {
	return proto.StopLossDirective{}, false, nil
}

func (s *fallbackHealStore) ActiveStopLossSnapshot(_ context.Context) (proto.StopLossSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSnap {
		return proto.StopLossSnapshot{}, errors.New("snapshot unavailable")
	}
	out := make([]proto.StopLossDirective, 0, len(s.items))
	for _, d := range s.items {
		out = append(out, d)
	}
	return proto.StopLossSnapshot{Revision: s.rev, Directives: out}, nil
}

func (s *fallbackHealStore) ListStopLossDirectives(_ context.Context, _ bool, _ int) ([]proto.StopLossDirective, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSnap {
		return nil, 0, errors.New("list unavailable")
	}
	out := make([]proto.StopLossDirective, 0, len(s.items))
	for _, d := range s.items {
		out = append(out, d)
	}
	return out, s.rev, nil
}

func (s *fallbackHealStore) ExpireStopLossDirectives(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.expireCount
	s.expireCount = 0
	if n > 0 {
		s.rev++
	}
	return n, nil
}

type fakeHealDevs struct {
	broadcasts []proto.StopLossSnapshot
	wakes      int
}

func (f *fakeHealDevs) BroadcastStopLoss(_ context.Context, snap proto.StopLossSnapshot) (int, int) {
	f.broadcasts = append(f.broadcasts, snap)
	return 0, 1
}

func (f *fakeHealDevs) WakeHeldForStopLoss() { f.wakes++ }

func TestSweepExpiredStopLossBroadcastsOnFallbackAutoHeal(t *testing.T) {
	for _, preHeal := range []string{"expire", "list", "hydrate"} {
		t.Run("healed_via_"+preHeal, func(t *testing.T) {
			st := &fallbackHealStore{failSnap: true, rev: 5}
			ctrl := stoploss.NewController(st)
			if _, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
				ID: "sl-fb", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain,
			}, 0); err != nil || snap.FallbackSeq <= 0 {
				t.Fatalf("Activate fallback: snap=%+v err=%v", snap, err)
			}

			// Store recovers; optionally heal controller via List or Hydrate before the zero-expiration sweep.
			st.mu.Lock()
			st.failSnap = false
			st.mu.Unlock()
			switch preHeal {
			case "list":
				if _, _, err := ctrl.List(t.Context(), false, 100); err != nil {
					t.Fatalf("List recovery: %v", err)
				}
			case "hydrate":
				if _, err := ctrl.Hydrate(t.Context()); err != nil {
					t.Fatalf("Hydrate recovery: %v", err)
				}
			}

			devs := &fakeHealDevs{}
			if n := SweepExpiredStopLoss(t.Context(), ctrl, devs, nil); n != 0 {
				t.Fatalf("SweepExpiredStopLoss n=%d, want 0", n)
			}
			if len(devs.broadcasts) != 1 || devs.broadcasts[0].Revision != 6 || devs.broadcasts[0].FallbackSeq != 0 || devs.wakes != 1 {
				t.Fatalf("expected authoritative heal broadcast + wake: broadcasts=%+v wakes=%d", devs.broadcasts, devs.wakes)
			}

			// Subsequent sweep with already-authoritative cache and n=0 is a no-op.
			if n := SweepExpiredStopLoss(t.Context(), ctrl, devs, nil); n != 0 || len(devs.broadcasts) != 1 {
				t.Fatalf("steady-state sweep should not broadcast again: n=%d broadcasts=%+v", n, devs.broadcasts)
			}
		})
	}
}

func TestSweepExpiredStopLossUsesHealedSnapshotWhenExpireReturnsPositiveCount(t *testing.T) {
	st := &fallbackHealStore{rev: 5, expireCount: 1}
	ctrl := stoploss.NewController(st)
	if _, err := ctrl.Hydrate(t.Context()); err != nil {
		t.Fatalf("Hydrate initial: %v", err)
	}

	devs := &fakeHealDevs{}
	n := sweepExpiredStopLoss(t.Context(), ctrl, devs, nil, func() {
		// Simulate a concurrent fallback activation + authoritative List heal between
		// ctrl.Expire returning (n=1, rev=6) and ctrl.ConsumeHealBroadcast().
		st.mu.Lock()
		st.failSnap = true
		st.mu.Unlock()
		if _, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
			ID: "sl-concurrent", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionDrain,
		}, 0); err != nil || snap.FallbackSeq <= 0 {
			t.Fatalf("concurrent Activate fallback: snap=%+v err=%v", snap, err)
		}
		st.mu.Lock()
		st.failSnap = false
		st.mu.Unlock()
		if _, _, err := ctrl.List(t.Context(), false, 100); err != nil {
			t.Fatalf("concurrent List heal: %v", err)
		}
	})
	if n != 1 {
		t.Fatalf("sweepExpiredStopLoss n=%d, want 1", n)
	}
	if len(devs.broadcasts) != 1 || devs.broadcasts[0].Revision != 7 || devs.broadcasts[0].FallbackSeq != 0 || len(devs.broadcasts[0].Directives) != 1 || devs.broadcasts[0].Directives[0].ID != "sl-concurrent" {
		t.Fatalf("expected sweep to broadcast newer authoritative heal (rev=7, sl-concurrent), got broadcasts=%+v", devs.broadcasts)
	}
	if devs.wakes != 1 {
		t.Fatalf("wakes=%d, want 1", devs.wakes)
	}
	// Subsequent zero-expiration sweep sees no pending heal and does not re-broadcast.
	if n2 := SweepExpiredStopLoss(t.Context(), ctrl, devs, nil); n2 != 0 || len(devs.broadcasts) != 1 {
		t.Fatalf("subsequent steady-state sweep should not broadcast again: n=%d broadcasts=%+v", n2, devs.broadcasts)
	}
}
