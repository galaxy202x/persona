package agentwait

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRetireMergedResetsWakeKeyAndDeferredDeadlineForRemainingTargets(t *testing.T) {
	var waits ReplyWaits
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	const interval = 10 * time.Minute
	deferred := NewReplyWakePolicy(ReplyWakeDeferred, interval)
	immediate := NewReplyWakePolicy(ReplyWakeImmediate)

	a := proto.Session{SessionID: "a"}
	b := proto.Session{SessionID: "b"}
	c := proto.Session{SessionID: "c"}

	// Target A settles under deferred policy -> emits wake1 anchored at t0+1m+10m = t0+11m.
	waits.Track("sup", "task", "box", a, t0, deferred, "", "A", nil)
	wakes1 := waits.Observe("box", a, t0.Add(time.Minute), t.Logf)
	if len(wakes1) != 1 {
		t.Fatalf("expected initial deferred wake for A, got %+v", wakes1)
	}
	deferredNotice := wakes1[0]

	// Target B is sent onto the same deferred batch while wake1 is still pending.
	waits.Track("sup", "task", "box", b, t0.Add(2*time.Minute), deferred, "", "B", nil)

	// An immediate wake arrives and merges deferredNotice into mergedNotice, retiring deferredNotice.
	mergedNotice := PendingReply("sup", "task", "imm@99", immediate.Mode(), t0.Add(3*time.Minute), time.Time{}, 0, deferredNotice.targets)
	waits.RetireMerged(deferredNotice, mergedNotice)

	// Target C is sent onto the same deferred batch after deferredNotice was retired.
	waits.Track("sup", "task", "box", c, t0.Add(4*time.Minute), deferred, "", "C", nil)

	// Target B settles at t0+5m while Target C is STILL pending.
	// Because the previous wake was retired, B alone must NOT prematurely wake while C is pending,
	// nor inherit Target A's stale deadline.
	premature := waits.Observe("box", b, t0.Add(5*time.Minute), t.Logf)
	if len(premature) != 0 {
		t.Fatalf("RetireMerged left stale wake/deadline causing premature wake while C is pending: %+v", premature)
	}

	// Target C settles at t0+6m -> now the fresh batch (B + C) completes and anchors a fresh deadline at t0+6m+10m = t0+16m.
	wakes2 := waits.Observe("box", c, t0.Add(6*time.Minute), t.Logf)
	if len(wakes2) != 1 {
		t.Fatalf("expected fresh deferred wake once B and C settled, got %+v", wakes2)
	}
	wantNotBefore := t0.Add(6*time.Minute + interval)
	if !wakes2[0].notBefore.Equal(wantNotBefore) {
		t.Fatalf("fresh deferred batch inherited stale deadline %v, want %v", wakes2[0].notBefore, wantNotBefore)
	}
	if len(wakes2[0].targets) != 2 {
		t.Fatalf("fresh wake targets = %d, want 2 (B and C)", len(wakes2[0].targets))
	}
}

func TestRetireMergedDoesNotDeleteNewerSettledTargetsOutsideMergedNotice(t *testing.T) {
	var waits ReplyWaits
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	deferred := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	immediate := NewReplyWakePolicy(ReplyWakeImmediate)

	a := proto.Session{SessionID: "a"}
	b := proto.Session{SessionID: "b"}

	// Target A settles -> wake1 contains ONLY A.
	waits.Track("sup", "task", "box", a, t0, deferred, "", "A", nil)
	wakes1 := waits.Observe("box", a, t0.Add(time.Minute), t.Logf)
	if len(wakes1) != 1 {
		t.Fatalf("wake1 = %+v", wakes1)
	}
	wake1 := wakes1[0]

	// Target B is sent and settles -> wake2 supersedes wake1 in the batch and contains both A and B.
	waits.Track("sup", "task", "box", b, t0.Add(2*time.Minute), deferred, "", "B", nil)
	wakes2 := waits.Observe("box", b, t0.Add(3*time.Minute), t.Logf)
	if len(wakes2) != 1 || wakes2[0].key == wake1.key {
		t.Fatalf("wake2 = %+v (wake1 key=%s)", wakes2, wake1.key)
	}
	wake2 := wakes2[0]

	// A stale merge retires wake1 (which carried only A). Target B and wake2 MUST NOT be wiped!
	merged := PendingReply("sup", "task", "imm@100", immediate.Mode(), t0.Add(4*time.Minute), time.Time{}, 0, wake1.targets)
	waits.RetireMerged(wake1, merged)

	if !waits.OwnsTarget(wake2, assistantwire.SessionRef{MachineID: "box", SessionID: "b"}) {
		t.Fatalf("RetireMerged(wake1) wiped newer settled target B / wake2 (%s)", wake2.key)
	}
	if _, ok := waits.Validate(wake2, wake2.detail, true, false, false); !ok {
		t.Fatalf("RetireMerged(wake1) invalidated newer live wake2 (%s)", wake2.key)
	}
	if _, ok := waits.Validate(wake1, wake1.detail, true, false, false); ok {
		t.Fatalf("retired wake1 (%s) remained valid", wake1.key)
	}
}

func TestRetireMergedInvariantsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var waits ReplyWaits
		t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		interval := time.Duration(rapid.IntRange(1, 30).Draw(rt, "interval_min")) * time.Minute
		deferred := NewReplyWakePolicy(ReplyWakeDeferred, interval)
		immediate := NewReplyWakePolicy(ReplyWakeImmediate)

		nInitial := rapid.IntRange(1, 3).Draw(rt, "initial_settled")
		nPending := rapid.IntRange(1, 3).Draw(rt, "remaining_pending")
		extraAfter := rapid.Bool().Draw(rt, "extra_settled_after_wake1")

		var wake1 ReplyNotice
		for i := range nInitial {
			sess := proto.Session{SessionID: fmt.Sprintf("init-%d", i)}
			waits.Track("sup", "task", "box", sess, t0.Add(time.Duration(i)*time.Second), deferred, "", sess.SessionID, nil)
		}
		for i := range nInitial {
			sess := proto.Session{SessionID: fmt.Sprintf("init-%d", i)}
			if ws := waits.Observe("box", sess, t0.Add(time.Minute+time.Duration(i)*time.Second), func(string, ...any) {}); len(ws) > 0 {
				wake1 = ws[len(ws)-1]
			}
		}
		if wake1.key == "" {
			rt.Fatal("expected initial deferred wake")
		}

		// Track pending targets before RetireMerged.
		for i := range nPending {
			sess := proto.Session{SessionID: fmt.Sprintf("pend-%d", i)}
			waits.Track("sup", "task", "box", sess, t0.Add(2*time.Minute+time.Duration(i)*time.Second), deferred, "", sess.SessionID, nil)
		}

		var wake2 ReplyNotice
		if extraAfter {
			sess := proto.Session{SessionID: "extra-settled"}
			waits.Track("sup", "task", "box", sess, t0.Add(3*time.Minute), deferred, "", sess.SessionID, nil)
			ws := waits.Observe("box", sess, t0.Add(3*time.Minute+time.Second), func(string, ...any) {})
			if len(ws) == 0 {
				rt.Fatal("expected wake2 after extra settled target")
			}
			wake2 = ws[len(ws)-1]
		}

		merged := PendingReply("sup", "task", "imm@999", immediate.Mode(), t0.Add(4*time.Minute), time.Time{}, 0, wake1.targets)
		waits.RetireMerged(wake1, merged)

		// Invariant 1: wake1 is always retracted and never validates.
		if _, ok := waits.Validate(wake1, wake1.detail, true, false, false); ok {
			rt.Fatal("retired wake1 still validated")
		}

		// Invariant 2: if a newer wake2 superseded wake1, extra-settled target and wake2 remain intact.
		if extraAfter {
			if !waits.OwnsTarget(wake2, assistantwire.SessionRef{MachineID: "box", SessionID: "extra-settled"}) {
				rt.Fatal("newer settled target outside wake1 was deleted by RetireMerged")
			}
			return
		}

		// Invariant 3: if wake1 was the current wake and pending targets remain, batch wakeKey and deadline
		// must be reset so settling only a strict subset does not emit prematurely, and settling all anchors a fresh deadline.
		settleBase := t0.Add(5 * time.Minute)
		var lastWake []ReplyNotice
		for i := range nPending {
			sess := proto.Session{SessionID: fmt.Sprintf("pend-%d", i)}
			at := settleBase.Add(time.Duration(i) * time.Second)
			ws := waits.Observe("box", sess, at, func(string, ...any) {})
			if i < nPending-1 && len(ws) != 0 {
				rt.Fatalf("premature wake emitted at %d/%d settled targets after RetireMerged: %+v", i+1, nPending, ws)
			}
			lastWake = ws
		}
		if len(lastWake) != 1 {
			rt.Fatalf("final wake count = %d, want 1", len(lastWake))
		}
		finalAt := settleBase.Add(time.Duration(nPending-1) * time.Second)
		wantDue := finalAt.Add(interval)
		if !lastWake[0].notBefore.Equal(wantDue) {
			rt.Fatalf("final deferred deadline = %v, want fresh %v", lastWake[0].notBefore, wantDue)
		}
	})
}
