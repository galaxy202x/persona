package agentwait

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReplyWaitConcurrentSendsKeepLatest(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	row := proto.Session{SessionID: "a"}
	policy := NewReplyWakePolicy(ReplyWakeImmediate)
	send := func(at time.Time) { waits.Track("sender", "task", "machine", row, at, policy, "", "Agent", nil) }
	send(now)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() { send(now.Add(time.Duration(i) * time.Second)) })
		wg.Go(func() {
			if got := waits.PendingTimes("task"); len(got) != 1 {
				t.Errorf("active targets %d", len(got))
			}
		})
	}
	wg.Wait()
	send(now)
	latest := now.Add(11 * time.Second)
	got := waits.PendingTimes("task")
	if len(got) != 1 || !got[0].Equal(latest) {
		t.Fatalf("pending after a late send %v, want %v", got, latest)
	}
	got[0] = time.Time{}
	if !waits.PendingTimes("task")[0].Equal(latest) {
		t.Fatal("pending time was borrowed")
	}
	if wakes := waits.Observe("machine", row, now, t.Logf); len(wakes) != 0 {
		t.Fatal("old completion consumed the newer send")
	}
	if wakes := waits.Observe("machine", row, latest, t.Logf); len(wakes) != 1 || len(waits.PendingTimes("task")) != 0 {
		t.Fatalf("completion %v", wakes)
	}
}

func TestReplyWaitSnapshotPreservesDeferredAndHandled(t *testing.T) {
	var waits, restored ReplyWaits
	now := time.Now().UTC()
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}
	policy := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	waits.Track("sender", "task", "machine", a, now, policy, "", "First", nil)
	first := waits.Observe("machine", a, now.Add(time.Second), t.Logf)
	if len(first) != 1 {
		t.Fatalf("first wake %v", first)
	}
	waits.Track("sender", "task", "machine", b, now.Add(2*time.Second), policy, "second", "Second", nil)
	waits.CloseTodo("closed", now)
	ver, raw, err := waits.Snapshot(now.Add(3*time.Second), 1024)
	if err != nil || ver != 1 {
		t.Fatalf("snapshot v%d %v", ver, err)
	}
	restored.ObserveRestored([]string{"100@40~41"}, map[string]string{"legacy": "100@43"})
	if err := restored.Restore(ver, raw, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := restored.PendingTimes("task"); len(got) != 1 || !got[0].Equal(now.Add(2*time.Second)) {
		t.Fatalf("pending after handover %v", got)
	}
	var closed time.Time
	restored.DrainClosedTodos(func(_, id string, at time.Time) {
		if id == "closed" {
			closed = at
		}
	})
	if !closed.Equal(now) {
		t.Fatal("lost pending retraction")
	}
	next := restored.Observe("machine", b, now.Add(5*time.Second), t.Logf)
	want := fmt.Sprintf("%d@44", now.Add(2*time.Second).UnixNano())
	if len(next) != 1 || next[0].key != want || len(next[0].targets) != 2 || !next[0].notBefore.Equal(first[0].notBefore) {
		t.Fatalf("next wake %+v, want key %s with both targets and original deadline", next, want)
	}
}

func TestReplyWaitCloseDefersRetraction(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	row := proto.Session{SessionID: "target"}
	waits.Track("sender", "task", "machine", row, now, NewReplyWakePolicy(ReplyWakeImmediate), "", "Worker", nil)
	wakes := waits.Observe("machine", row, now.Add(time.Second), t.Logf)
	if len(wakes) != 1 {
		t.Fatal(wakes)
	}
	at := now.Add(2 * time.Second)
	waits.CloseTodo("task", at)
	if _, ok := waits.Validate(wakes[0], wakes[0].detail, true, false, false); ok {
		t.Fatal("closed wake remained deliverable")
	}
	calls := 0
	drain := func(self, id string, stamp time.Time) {
		if !waits.mu.TryLock() {
			t.Fatal("outer work called under wait lock")
		}
		waits.mu.Unlock()
		if self != "" || id != "task" || !stamp.Equal(at) {
			t.Fatal("wrong deferred retraction")
		}
		calls++
	}
	waits.DrainClosedTodos(drain)
	waits.DrainClosedTodos(drain)
	if calls != 1 {
		t.Fatalf("retractions %d", calls)
	}
}

func TestReplyWaitTrackingAfterInlineObservation(t *testing.T) {
	if !ShouldTrackReplyWake(true, 1, nil) || !ShouldTrackReplyWake(false, 0, nil) || !ShouldTrackReplyWake(false, 0, &Result{State: "unavailable"}) || ShouldTrackReplyWake(false, 0, &Result{State: "question"}) {
		t.Fatal("tracking disagrees with command or inline observation semantics")
	}
}

func TestReplyWaitRetargetMergesOnlyTransferredTargets(t *testing.T) {
	var waits ReplyWaits
	now := time.Now()
	policy := NewReplyWakePolicy(ReplyWakeImmediate)
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}
	waits.Track("new", "task", "box", a, now, policy, "", "Current", nil)
	waits.Track("old", "task", "box", a, now.Add(-time.Second), policy, "", "Old", nil)
	waits.Track("old", "task", "box", b, now, policy, "", "Second", nil)
	waits.Track("old", "other", "box", a, now, policy, "", "Unmoved", nil)
	waits.Retarget("old", "new", map[string]bool{"task": true})
	other := waits.Observe("box", a, now, t.Logf)
	if len(other) != 1 || other[0].to != "old" || other[0].todo != "other" {
		t.Fatalf("unexpected transfer %+v", other)
	}
	merged := waits.Observe("box", b, now.Add(time.Second), t.Logf)
	if len(merged) != 1 || merged[0].to != "new" || len(merged[0].targets) != 2 {
		t.Fatalf("merged replies %+v", merged)
	}
	for _, target := range merged[0].targets {
		if target.SessionID() == "a" && target.Label() != "Current" {
			t.Fatal("transfer replaced the new supervisor's wait")
		}
	}
}

func TestReplyWaitInitialDeferredBatchAggregatesTargets(t *testing.T) {
	var waits ReplyWaits
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	policy := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}

	waits.Track("sender", "task", "box", a, base, policy, "", "First", nil)
	waits.Track("sender", "task", "box", b, base.Add(time.Second), policy, "", "Second", nil)

	// First ordinary reply in a 2-target deferred batch must wait for the second
	// target without anchoring the deferred deadline prematurely.
	if wakes := waits.Observe("box", a, base.Add(2*time.Second), t.Logf); len(wakes) != 0 {
		t.Fatalf("first deferred target woke before batch completed: %+v", wakes)
	}
	batch := waits.batches[batchKey{supervisor: "sender", todo: "task", mode: ReplyWakeDeferred}]
	if batch == nil {
		t.Fatal("deferred batch disappeared after first reply")
	}
	if !batch.replyWake.Deadline().IsZero() {
		t.Fatalf("partial initial deferred batch anchored deadline %v", batch.replyWake.Deadline())
	}

	// Second ordinary reply completes the initial batch and anchors the deadline at t2.
	t2 := base.Add(30 * time.Second)
	wakes := waits.Observe("box", b, t2, t.Logf)
	if len(wakes) != 1 {
		t.Fatalf("completed deferred batch wakes = %d, want 1", len(wakes))
	}
	if len(wakes[0].targets) != 2 {
		t.Fatalf("aggregated targets = %d, want 2", len(wakes[0].targets))
	}
	wantDue := t2.Add(10 * time.Minute)
	if !wakes[0].notBefore.Equal(wantDue) {
		t.Fatalf("notBefore = %v, want %v (anchored on batch completion)", wakes[0].notBefore, wantDue)
	}

	// Verify urgent needs_you still bypasses an initial multi-target deferred batch immediately.
	var urgentWaits ReplyWaits
	urgentWaits.Track("sender", "task-u", "box", a, base, policy, "", "First", nil)
	urgentWaits.Track("sender", "task-u", "box", b, base.Add(time.Second), policy, "", "Second", nil)
	blocked := proto.Session{SessionID: "a", PendingInteractions: 1}
	uWakes := urgentWaits.Observe("box", blocked, base.Add(2*time.Second), t.Logf)
	if len(uWakes) != 1 || !uWakes[0].incomplete || !uWakes[0].notBefore.IsZero() {
		t.Fatalf("urgent deferred target = %+v, want immediate incomplete wake", uWakes)
	}
}

func TestReplyWaitTrackIgnoresForeignModeRestoredNotice(t *testing.T) {
	var waits ReplyWaits
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	imm := NewReplyWakePolicy(ReplyWakeImmediate)
	def := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
	none := NewReplyWakePolicy(ReplyWakeNone)
	a, b, c := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}

	// 1. Immediate target A settles and is pending delivery.
	waits.Track("sender", "task", "box", a, base, imm, "", "Alpha", nil)
	immWakes := waits.Observe("box", a, base.Add(time.Second), t.Logf)
	if len(immWakes) != 1 {
		t.Fatalf("immediate wake = %+v", immWakes)
	}

	// 2. Caller sends B in deferred mode while passing the canonical pending immediate wake as restored.
	waits.Track("sender", "task", "box", b, base.Add(2*time.Second), def, "", "Beta", &immWakes[0])

	// 3. Deliver the immediate wake for A.
	waits.Delivered(immWakes, base.Add(3*time.Second))

	// 4. B settles normally: must only carry B (not already-delivered A) and must honor the deferred hold window.
	tB := base.Add(4 * time.Second)
	defWakes := waits.Observe("box", b, tB, t.Logf)
	if len(defWakes) != 1 {
		t.Fatalf("deferred wake = %+v, want 1", defWakes)
	}
	if len(defWakes[0].targets) != 1 || defWakes[0].targets[0].SessionID() != "b" {
		t.Fatalf("deferred wake leaked foreign target: %+v", defWakes[0].targets)
	}
	wantDue := tB.Add(10 * time.Minute)
	if !defWakes[0].notBefore.Equal(wantDue) {
		t.Fatalf("deferred notBefore = %v, want %v (foreign immediate wake bypassed deferred hold)", defWakes[0].notBefore, wantDue)
	}

	// 5. Same isolation check when tracking a ReplyWakeNone target while a deferred wake is pending.
	waits.Track("sender", "task", "box", c, base.Add(5*time.Second), none, "", "Gamma", &defWakes[0])
	waits.Delivered(defWakes, base.Add(6*time.Second))
	blockedC := proto.Session{SessionID: "c", PendingInteractions: 1}
	noneWakes := waits.Observe("box", blockedC, base.Add(7*time.Second), t.Logf)
	if len(noneWakes) != 1 || len(noneWakes[0].targets) != 1 || noneWakes[0].targets[0].SessionID() != "c" {
		t.Fatalf("none wake leaked foreign deferred target: %+v", noneWakes)
	}

	// 6. Same-mode restore must still adopt the pending notice (recovery path).
	var restoredWaits ReplyWaits
	d := proto.Session{SessionID: "d"}
	restoredWaits.Track("sender", "task", "box", d, base.Add(8*time.Second), def, "", "Delta", &defWakes[0])
	sameModeWakes := restoredWaits.Observe("box", d, base.Add(9*time.Second), t.Logf)
	if len(sameModeWakes) != 1 || len(sameModeWakes[0].targets) != 2 || !sameModeWakes[0].notBefore.Equal(defWakes[0].notBefore) {
		t.Fatalf("same-mode restore failed to preserve targets/deadline: %+v", sameModeWakes)
	}
}

func TestReplyWaitRetireMergedResetsWindowAndPreservesConcurrentSettle(t *testing.T) {
	t.Run("resets_window_and_key_for_remaining_unsettled_targets", func(t *testing.T) {
		var waits ReplyWaits
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		def := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
		imm := NewReplyWakePolicy(ReplyWakeImmediate)
		a, b, c, d := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}, proto.Session{SessionID: "d"}

		// A settles urgently (needs_you -> due is zero, wakeKey non-empty) in deferred batch.
		waits.Track("sender", "task", "box", a, base, def, "", "Alpha", nil)
		otherWakes := waits.Observe("box", proto.Session{SessionID: "a", PendingInteractions: 1}, base.Add(time.Second), t.Logf)
		if len(otherWakes) != 1 || !otherWakes[0].notBefore.IsZero() {
			t.Fatalf("urgent deferred wake = %+v", otherWakes)
		}
		// B and D join the deferred batch while unsettled.
		waits.Track("sender", "task", "box", b, base.Add(2*time.Second), def, "", "Beta", nil)
		waits.Track("sender", "task", "box", d, base.Add(3*time.Second), def, "", "Delta", nil)

		// Immediate target C settles and merges with otherWakes[0].
		waits.Track("sender", "task", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		mergedWakes := waits.Observe("box", c, base.Add(5*time.Second), t.Logf)
		if len(mergedWakes) != 1 {
			t.Fatalf("immediate wake = %+v", mergedWakes)
		}
		waits.RetireMerged(otherWakes[0], mergedWakes[0])

		// Remaining deferred batch {B, D} must have cleared wakeKey and zero deadline so B+D aggregate into a fresh window.
		if wakes := waits.Observe("box", b, base.Add(6*time.Second), t.Logf); len(wakes) != 0 {
			t.Fatalf("remaining deferred batch failed to aggregate after RetireMerged: %+v", wakes)
		}
		tD := base.Add(20 * time.Second)
		fresh := waits.Observe("box", d, tD, t.Logf)
		if len(fresh) != 1 {
			t.Fatalf("fresh deferred wake = %+v, want 1", fresh)
		}
		if len(fresh[0].targets) != 2 {
			t.Fatalf("fresh wake targets = %d, want 2 (B and D)", len(fresh[0].targets))
		}
		wantDue := tD.Add(10 * time.Minute)
		if !fresh[0].notBefore.Equal(wantDue) {
			t.Fatalf("fresh wake notBefore = %v, want %v (stale urgent/window state leaked)", fresh[0].notBefore, wantDue)
		}
	})

	t.Run("preserves_concurrently_settled_target_when_wakeKey_advanced", func(t *testing.T) {
		var waits ReplyWaits
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		def := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
		imm := NewReplyWakePolicy(ReplyWakeImmediate)
		a, b, c := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}

		// A settles in deferred batch -> other1 (key1, targets=[A]).
		waits.Track("sender", "task", "box", a, base, def, "", "Alpha", nil)
		other1 := waits.Observe("box", a, base.Add(time.Second), t.Logf)
		if len(other1) != 1 {
			t.Fatalf("other1 = %+v", other1)
		}
		// B joins deferred batch.
		waits.Track("sender", "task", "box", b, base.Add(2*time.Second), def, "", "Beta", nil)

		// Goroutine 1: B settles concurrently, advancing batch.wakeKey to other2.key before entering queueSignal.
		other2 := waits.Observe("box", b, base.Add(3*time.Second), t.Logf)
		if len(other2) != 1 || other2[0].key == other1[0].key {
			t.Fatalf("other2 = %+v", other2)
		}

		// Goroutine 2: Immediate C merges with stale other1 ([A] only) and calls RetireMerged(other1, merged).
		waits.Track("sender", "task", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		merged := waits.Observe("box", c, base.Add(5*time.Second), t.Logf)
		if len(merged) != 1 {
			t.Fatalf("merged = %+v", merged)
		}
		waits.RetireMerged(other1[0], merged[0])

		// B's concurrently emitted wake other2 MUST remain valid and narrow to ONLY surviving target B
		// (so A, already merged into immediate C, is never delivered twice).
		live, ok := waits.Validate(other2[0], other2[0].detail, true, false, false)
		if !ok {
			t.Fatal("RetireMerged wiped concurrently settled batch and dropped B's wake")
		}
		if len(live) != 1 || live[0].SessionID() != "b" {
			t.Fatalf("Validate(other2) = %+v, want only surviving target B", live)
		}
		batch := waits.batches[other1[0].batch()]
		if batch == nil {
			t.Fatal("deferred batch deleted while concurrently settled B remained")
		}
		if batch.targets[assistantwire.SessionRef{MachineID: "box", SessionID: "a"}] != nil {
			t.Fatal("merged target A was not removed from deferred batch")
		}
		if batch.targets[assistantwire.SessionRef{MachineID: "box", SessionID: "b"}] == nil {
			t.Fatal("concurrently settled target B was wrongly deleted")
		}
	})

	t.Run("preserves_concurrent_urgent_none_mode_reply_with_distinct_key", func(t *testing.T) {
		var waits ReplyWaits
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		none := NewReplyWakePolicy(ReplyWakeNone)
		imm := NewReplyWakePolicy(ReplyWakeImmediate)
		a, b, c := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}

		// Track both A and B in ReplyWakeNone before either settles.
		waits.Track("sender", "task", "box", a, base, none, "", "Alpha", nil)
		waits.Track("sender", "task", "box", b, base.Add(time.Second), none, "", "Beta", nil)

		// Urgent A settles -> other1.
		other1 := waits.Observe("box", proto.Session{SessionID: "a", PendingInteractions: 1}, base.Add(2*time.Second), t.Logf)
		if len(other1) != 1 {
			t.Fatalf("other1 = %+v", other1)
		}
		// Urgent B settles before A merges -> other2 MUST get a distinct wake key.
		other2 := waits.Observe("box", proto.Session{SessionID: "b", PendingInteractions: 1}, base.Add(3*time.Second), t.Logf)
		if len(other2) != 1 || other2[0].key == other1[0].key {
			t.Fatalf("expanded urgent none-mode wake reused key: other1=%+v other2=%+v", other1, other2)
		}

		// Immediate C merges with other1 ([A]) and retires it.
		waits.Track("sender", "task", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		merged := waits.Observe("box", c, base.Add(5*time.Second), t.Logf)
		if len(merged) != 1 {
			t.Fatalf("merged = %+v", merged)
		}
		waits.RetireMerged(other1[0], merged[0])

		// other2 must remain valid and narrow strictly to surviving urgent B.
		live, ok := waits.Validate(other2[0], other2[0].detail, true, false, false)
		if !ok {
			t.Fatal("RetireMerged stranded concurrent urgent none-mode reply B")
		}
		if len(live) != 1 || live[0].SessionID() != "b" {
			t.Fatalf("Validate(other2) = %+v, want only surviving urgent target B", live)
		}

		// If B had settled non-urgently (replied) while A was urgent, retiring A leaves no urgent target in none-mode.
		var nonUrgentWaits ReplyWaits
		nonUrgentWaits.Track("sender", "task2", "box", a, base, none, "", "Alpha", nil)
		nonUrgentWaits.Track("sender", "task2", "box", b, base.Add(time.Second), none, "", "Beta", nil)
		u1 := nonUrgentWaits.Observe("box", proto.Session{SessionID: "a", PendingInteractions: 1}, base.Add(2*time.Second), t.Logf)
		u2 := nonUrgentWaits.Observe("box", b, base.Add(3*time.Second), t.Logf)
		nonUrgentWaits.Track("sender", "task2", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		m2 := nonUrgentWaits.Observe("box", c, base.Add(5*time.Second), t.Logf)
		nonUrgentWaits.RetireMerged(u1[0], m2[0])
		if len(u2) == 1 {
			if live2, ok2 := nonUrgentWaits.Validate(u2[0], u2[0].detail, true, false, false); ok2 {
				t.Fatalf("none-mode wake remained valid with only non-urgent target after urgent target merged: %+v", live2)
			}
		}
	})

	t.Run("legacy_empty_targets_notice_does_not_wipe_advanced_batch", func(t *testing.T) {
		var waits ReplyWaits
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		def := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
		imm := NewReplyWakePolicy(ReplyWakeImmediate)
		a, b, c := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}

		waits.Track("sender", "task", "box", a, base, def, "", "Alpha", nil)
		other1 := waits.Observe("box", a, base.Add(time.Second), t.Logf)
		waits.Track("sender", "task", "box", b, base.Add(2*time.Second), def, "", "Beta", nil)
		other2 := waits.Observe("box", b, base.Add(3*time.Second), t.Logf)
		waits.Track("sender", "task", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		merged := waits.Observe("box", c, base.Add(5*time.Second), t.Logf)

		legacyOther := other1[0]
		legacyOther.targets = nil
		waits.RetireMerged(legacyOther, merged[0])
		if _, ok := waits.Validate(other2[0], other2[0].detail, true, false, false); !ok {
			t.Fatal("legacy RetireMerged wiped concurrently advanced batch")
		}
	})

	t.Run("cross_policy_merged_notice_preserves_targets_from_retired_policy_in_validate", func(t *testing.T) {
		var waits ReplyWaits
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		def := NewReplyWakePolicy(ReplyWakeDeferred, 10*time.Minute)
		imm := NewReplyWakePolicy(ReplyWakeImmediate)
		a, b, c := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}, proto.Session{SessionID: "c"}

		// Deferred A settles and is pending in the supervision queue.
		waits.Track("sender", "task", "box", a, base, def, "", "Alpha", nil)
		defWakes := waits.Observe("box", a, base.Add(time.Second), t.Logf)
		if len(defWakes) != 1 {
			t.Fatalf("defWakes = %+v", defWakes)
		}

		// Immediate B completes for the same supervisor/todo and merges [A, B] under B's immediate key.
		waits.Track("sender", "task", "box", b, base.Add(2*time.Second), imm, "", "Beta", nil)
		immWakes := waits.Observe("box", b, base.Add(3*time.Second), t.Logf)
		if len(immWakes) != 1 {
			t.Fatalf("immWakes = %+v", immWakes)
		}
		merged := immWakes[0]
		merged.targets = MergeReplyWakeTargets(defWakes[0].targets, immWakes[0].targets)
		merged.detail, merged.incomplete, merged.at, _ = FormatReplyWakeTargets(merged.targets)
		merged.notBefore, merged.interval = MergeReplyWakeTiming(defWakes[0].notBefore, defWakes[0].interval, immWakes[0].notBefore, immWakes[0].interval)
		waits.RetireMerged(defWakes[0], merged)

		// Digest validation on the merged notice MUST preserve both A (from retired deferred batch) and B.
		got, ok := waits.Validate(merged, merged.detail, true, false, false)
		if !ok {
			t.Fatal("Validate rejected cross-policy merged notice")
		}
		if len(got) != 2 {
			t.Fatalf("Validate dropped merged target from retired policy: got %+v, want [a, b]", got)
		}

		// Also verify simultaneous concurrent advance on deferred batch + cross-policy merge:
		// merged [A, C] preserves both A and C, while deferred [A, B] narrows to [B] alone.
		var raceWaits ReplyWaits
		raceWaits.Track("sender", "task2", "box", a, base, def, "", "Alpha", nil)
		d1 := raceWaits.Observe("box", a, base.Add(time.Second), t.Logf)
		raceWaits.Track("sender", "task2", "box", b, base.Add(2*time.Second), def, "", "Beta", nil)
		d2 := raceWaits.Observe("box", b, base.Add(3*time.Second), t.Logf)
		raceWaits.Track("sender", "task2", "box", c, base.Add(4*time.Second), imm, "", "Gamma", nil)
		i1 := raceWaits.Observe("box", c, base.Add(5*time.Second), t.Logf)
		mergedAC := i1[0]
		mergedAC.targets = MergeReplyWakeTargets(d1[0].targets, i1[0].targets)
		mergedAC.detail, mergedAC.incomplete, mergedAC.at, _ = FormatReplyWakeTargets(mergedAC.targets)
		raceWaits.RetireMerged(d1[0], mergedAC)

		gotAC, okAC := raceWaits.Validate(mergedAC, mergedAC.detail, true, false, false)
		if !okAC || len(gotAC) != 2 {
			t.Fatalf("Validate(mergedAC) = %+v, %v; want both [a, c]", gotAC, okAC)
		}
		gotB, okB := raceWaits.Validate(d2[0], d2[0].detail, true, false, false)
		if !okB || len(gotB) != 1 || gotB[0].SessionID() != "b" {
			t.Fatalf("Validate(d2) = %+v, %v; want only [b]", gotB, okB)
		}

		// Reverse merge: if d2 (narrowed to [B]) then merges with still-pending mergedAC ([A, C]),
		// the resulting deferred notice [A, B, C] supersedes mergedAC and must retain A, B, and C.
		narrowedD2 := d2[0]
		narrowedD2.targets = gotB
		narrowedD2.detail, narrowedD2.incomplete, narrowedD2.at, _ = FormatReplyWakeTargets(gotB)
		mergedABC := narrowedD2
		mergedABC.targets = MergeReplyWakeTargets(mergedAC.targets, narrowedD2.targets)
		mergedABC.detail, mergedABC.incomplete, mergedABC.at, _ = FormatReplyWakeTargets(mergedABC.targets)
		mergedABC.notBefore, mergedABC.interval = MergeReplyWakeTiming(mergedAC.notBefore, mergedAC.interval, narrowedD2.notBefore, narrowedD2.interval)
		raceWaits.RetireMerged(mergedAC, mergedABC)

		gotABC, okABC := raceWaits.Validate(mergedABC, mergedABC.detail, true, false, false)
		if !okABC || len(gotABC) != 3 {
			t.Fatalf("Validate(mergedABC) = %+v, %v; want all [a, b, c] after reverse merge", gotABC, okABC)
		}
	})
}

func TestReplyWaitsStateMachineProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var waits ReplyWaits
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		sessions := []string{"s1", "s2", "s3", "s4"}
		modes := []ReplyWakeMode{ReplyWakeImmediate, ReplyWakeDeferred, ReplyWakeNone}
		var pending []ReplyNotice

		steps := rapid.IntRange(5, 30).Draw(rt, "steps")
		for range steps {
			now = now.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "dt")) * time.Second)
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // Track with optional restored notice (including cross-policy)
				sid := rapid.SampledFrom(sessions).Draw(rt, "sid")
				mode := rapid.SampledFrom(modes).Draw(rt, "mode")
				policy := NewReplyWakePolicy(mode, 10*time.Minute)
				var restored *ReplyNotice
				if len(pending) > 0 && rapid.Bool().Draw(rt, "useRestored") {
					idx := rapid.IntRange(0, len(pending)-1).Draw(rt, "restoredIdx")
					cp := pending[idx]
					restored = &cp
				}
				key := batchKey{supervisor: "sup", todo: "todo", mode: mode}
				hadBatch := waits.batches[key] != nil
				waits.Track("sup", "todo", "m1", proto.Session{SessionID: sid}, now, policy, "", sid, restored)
				// Invariant: Track must never adopt a restored notice from a different mode.
				if !hadBatch && restored != nil && restored.mode != mode {
					b := waits.batches[key]
					if b == nil {
						rt.Fatal("batch missing after Track")
					}
					if b.wakeKey != "" {
						rt.Fatalf("foreign restored mode %s leaked wakeKey %q into mode %s", restored.mode, b.wakeKey, mode)
					}
					if len(b.targets) != 1 || b.targets[assistantwire.SessionRef{MachineID: "m1", SessionID: sid}] == nil {
						rt.Fatalf("foreign restored mode %s leaked targets into mode %s: %d", restored.mode, mode, len(b.targets))
					}
				}
			case 1: // Observe normal or urgent completion
				sid := rapid.SampledFrom(sessions).Draw(rt, "obsSid")
				urgent := rapid.Bool().Draw(rt, "urgent")
				sess := proto.Session{SessionID: sid}
				if urgent {
					sess.PendingInteractions = 1
				}
				defKey := batchKey{supervisor: "sup", todo: "todo", mode: ReplyWakeDeferred}
				var defInitialPartial bool
				if db := waits.batches[defKey]; db != nil && db.wakeKey == "" && db.replyWake.Deadline().IsZero() && !urgent {
					ref := assistantwire.SessionRef{MachineID: "m1", SessionID: sid}
					if tgt := db.targets[ref]; tgt != nil && !tgt.settled && !now.Before(tgt.sentAt) {
						settledCount := 1
						anyUrgent := false
						for r, t2 := range db.targets {
							if r != ref && t2.settled {
								settledCount++
								if t2.outcome == "needs_you" {
									anyUrgent = true
								}
							}
						}
						defInitialPartial = settledCount < len(db.targets) && !anyUrgent
					}
				}
				wakes := waits.Observe("m1", sess, now, func(string, ...any) {})
				// Invariant: an initial deferred batch with unsettled targets and no urgent outcome
				// must neither emit a wake nor anchor its deadline.
				if defInitialPartial {
					for _, w := range wakes {
						if w.mode == ReplyWakeDeferred {
							rt.Fatalf("initial partial deferred batch emitted premature wake: %+v", w)
						}
					}
					if db := waits.batches[defKey]; db != nil && !db.replyWake.Deadline().IsZero() {
						rt.Fatalf("initial partial deferred batch anchored deadline %v", db.replyWake.Deadline())
					}
				}
				pending = append(pending, wakes...)
			case 2: // RetireMerged across two pending wakes of distinct modes
				if len(pending) < 2 {
					continue
				}
				i := rapid.IntRange(0, len(pending)-1).Draw(rt, "otherIdx")
				j := rapid.IntRange(0, len(pending)-1).Draw(rt, "mergedIdx")
				other, merged := pending[i], pending[j]
				if !ShouldRetireMergedReplyWake(other.mode, merged.mode, other.key, merged.key) {
					continue
				}
				otherBatch := waits.batches[other.batch()]
				var prevWakeKey string
				keptRefs := map[assistantwire.SessionRef]bool{}
				if otherBatch != nil {
					prevWakeKey = otherBatch.wakeKey
					otherRefs := map[assistantwire.SessionRef]time.Time{}
					for _, dt := range other.targets {
						otherRefs[assistantwire.SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}] = dt.SentAt()
					}
					for ref, tgt := range otherBatch.targets {
						sentAt, inOther := otherRefs[ref]
						if !tgt.settled || !inOther || (!sentAt.IsZero() && tgt.sentAt.After(sentAt)) {
							keptRefs[ref] = true
						}
					}
				}
				merged.targets = MergeReplyWakeTargets(other.targets, merged.targets)
				merged.detail, merged.incomplete, merged.at, _ = FormatReplyWakeTargets(merged.targets)
				waits.RetireMerged(other, merged)
				// Invariant: if merged is still the live wake for merged.batch() and had no targets
				// retired from merged.batch(), Validate(merged) must preserve every merged target.
				if mb := waits.batches[merged.batch()]; mb != nil && mb.wakeKey == merged.key && len(mb.retired) == 0 {
					gotMerged, okMerged := waits.Validate(merged, merged.detail, true, false, false)
					if !okMerged || len(gotMerged) != len(merged.targets) {
						rt.Fatalf("Validate(merged) dropped cross-policy merged targets: got=%d want=%d ok=%v", len(gotMerged), len(merged.targets), okMerged)
					}
				}
				after := waits.batches[other.batch()]
				// Invariant: RetireMerged must never drop targets not covered by other.targets.
				for ref := range keptRefs {
					if after == nil || after.targets[ref] == nil {
						rt.Fatalf("RetireMerged dropped uncovered target %+v", ref)
					}
				}
				// Invariant: if otherBatch.wakeKey matched other.key and targets remain,
				// RetireMerged must clear wakeKey and reset the deferred window.
				if otherBatch != nil && prevWakeKey == other.key && after != nil {
					if after.wakeKey != "" {
						rt.Fatalf("RetireMerged left stale wakeKey %q", after.wakeKey)
					}
					if !after.replyWake.Deadline().IsZero() {
						rt.Fatalf("RetireMerged left stale deadline %v", after.replyWake.Deadline())
					}
				}
				// Invariant: any surviving notice for other.batch() that still passes Validate
				// must narrow strictly to targets still present in the live batch.
				if after != nil {
					for _, cand := range pending {
						if cand.batch() != other.batch() || cand.key != after.wakeKey {
							continue
						}
						if live, ok := waits.Validate(cand, cand.detail, true, false, false); ok {
							for _, lt := range live {
								ref := assistantwire.SessionRef{MachineID: lt.MachineID(), SessionID: lt.SessionID()}
								if after.targets[ref] == nil {
									rt.Fatalf("Validate returned retired target %+v", ref)
								}
							}
							if cand.mode == ReplyWakeNone {
								if _, incomplete, _, _ := FormatReplyWakeTargets(live); !incomplete {
									rt.Fatalf("Validate admitted non-urgent none-mode targets: %+v", live)
								}
							}
						}
					}
				}
			case 3: // Deliver a pending wake
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, "delivIdx")
				g := pending[idx]
				pending = append(pending[:idx], pending[idx+1:]...)
				_, wakes := waits.Delivered([]ReplyNotice{g}, now)
				pending = append(pending, wakes...)
			case 4: // Retire a pending wake
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, "retireIdx")
				g := pending[idx]
				pending = append(pending[:idx], pending[idx+1:]...)
				wakes := waits.Retire([]ReplyNotice{g}, now)
				pending = append(pending, wakes...)
			}
		}
	})
}
