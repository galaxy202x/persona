package supervisequeue

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPickRelayIndexMultipleStuckCandidatesDeferBehindHealthy(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	maxWait := 5 * time.Minute

	items := []RelayCandidate{
		NewRelayCandidate(0, true, false, false, RankOther, now.Add(-time.Minute)),
		NewRelayCandidate(0, true, false, false, RankOther, now.Add(-30*time.Second)),
		NewRelayCandidate(0, false, false, false, RankOther, now.Add(-10*time.Second)),
	}
	if idx, wait := PickRelayIndex(items, now, maxWait, true); idx != 2 || wait != 0 {
		t.Fatalf("healthy candidate behind two stuck items: got (%d, %v), want (2, 0)", idx, wait)
	}

	higherRankStuck := []RelayCandidate{
		NewRelayCandidate(0, true, false, false, RankOther, now.Add(-time.Minute)),
		NewRelayCandidate(0, true, false, false, RankDecision, now.Add(-30*time.Second)),
		NewRelayCandidate(0, false, false, false, RankReport, now.Add(-10*time.Second)),
	}
	if idx, wait := PickRelayIndex(higherRankStuck, now, maxWait, true); idx != 2 || wait != 0 {
		t.Fatalf("healthy report behind two stuck items: got (%d, %v), want (2, 0)", idx, wait)
	}

	allStuck := []RelayCandidate{
		NewRelayCandidate(0, true, false, false, RankOther, now.Add(-time.Minute)),
		NewRelayCandidate(0, true, false, false, RankOther, now.Add(-30*time.Second)),
	}
	if idx, wait := PickRelayIndex(allStuck, now, maxWait, true); idx != 0 || wait != 0 {
		t.Fatalf("all-stuck fallback should select first stuck item FIFO: got (%d, %v), want (0, 0)", idx, wait)
	}
}

func TestFoldDirectionBatchPreservesFoldedSiblingsWhenPrimaryRepeats(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	entries := []denoiseEntry{
		{todo: "todo_1", kind: "stalled", text: "Waiting on shared CI"},
		{todo: "todo_2", kind: "stalled", text: "Waiting on shared CI"},
		{todo: "todo_1", kind: "stalled", text: "Waiting on shared CI"},
		{todo: "todo_3", kind: "stalled", text: "Waiting on shared CI"},
	}
	signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k1", at: base},
		{direction: "lead-alpha", todo: "todo_2", kind: "stalled", key: "k2", at: base.Add(time.Second)},
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k3", at: base.Add(2 * time.Second)},
		{direction: "lead-alpha", todo: "todo_3", kind: "stalled", key: "k4", at: base.Add(3 * time.Second)},
	}

	keptEntries, keptSignals, updates, suppressed, stats := FoldDirectionBatch(
		entries, signals, base.Add(4*time.Second), DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != 2 || len(keptSignals) != 2 || len(suppressed) != 0 || stats.FoldedInBatch() != 2 {
		t.Fatalf("unexpected fold counts: kept=%d suppressed=%v stats=%+v", len(keptEntries), suppressed, stats)
	}
	wantNote := "[folded 2 sibling task(s) in this direction: todo_2, todo_3]"
	if keptEntries[0].note != wantNote {
		t.Fatalf("primary entry lost folded siblings: got %q, want %q (second=%q)", keptEntries[0].note, wantNote, keptEntries[1].note)
	}
	if keptEntries[1].note != "" {
		t.Fatalf("second entry for primary task should not split folded siblings: got %q", keptEntries[1].note)
	}
	key, hash, ok := DirectionFingerprint(testNoticeOf(entries[0], signals[0]))
	if !ok {
		t.Fatal("expected valid direction fingerprint")
	}
	compKey := DirectionCompositeKey(key, hash)
	wantToken := DirectionReservationToken("todo_1", "k1")
	if got := updates[compKey].ReservedKey(); got != wantToken {
		t.Fatalf("reservation token = %q, want first representative %q", got, wantToken)
	}
}

func TestDirectionNoiseTrackerEmptyReserveTokenFailsOpenAndIsolatesRollback(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name  string
		token func(DirectionNotice) string
	}{
		{name: "nil_token_fn", token: nil},
		{name: "empty_token_fn", token: func(DirectionNotice) string { return "" }},
		{name: "shared_static_token", token: func(DirectionNotice) string { return "shared-token" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tracker DirectionNoiseTracker
			n1 := DescribeDirectionNotice("lead-alpha", "todo_1", "stalled", "", "waiting on CI", false, base, "k1")
			n2 := DescribeDirectionNotice("lead-alpha", "todo_2", "stalled", "", "waiting on CI", false, base.Add(10*time.Second), "k2")
			n3 := DescribeDirectionNotice("lead-alpha", "todo_3", "stalled", "", "waiting on CI", false, base.Add(20*time.Second), "k3")

			kept1, _, _, rollback1, stats1 := tracker.Filter([]DirectionNotice{n1}, base, DefaultDirectionDenoiseWindow, tc.token)
			if len(kept1) != 1 || stats1.SuppressedCrossBatch() != 0 {
				t.Fatalf("first notice should pass: kept=%d stats=%+v", len(kept1), stats1)
			}

			// Before batch 1 confirms, an overlapping sibling batch must fail open.
			kept2, _, confirm2, _, stats2 := tracker.Filter([]DirectionNotice{n2}, base.Add(10*time.Second), DefaultDirectionDenoiseWindow, tc.token)
			if len(kept2) != 1 || stats2.SuppressedCrossBatch() != 0 {
				t.Fatalf("unconfirmed reservation must not suppress sibling: kept=%d stats=%+v", len(kept2), stats2)
			}

			// Batch 2 confirms delivery, then batch 1 fails and rolls back.
			// Batch 1's rollback must not erase batch 2's confirmed delivery.
			confirm2()
			rollback1()

			kept3, _, _, _, stats3 := tracker.Filter([]DirectionNotice{n3}, base.Add(20*time.Second), DefaultDirectionDenoiseWindow, tc.token)
			if len(kept3) != 0 || stats3.SuppressedCrossBatch() != 1 {
				t.Fatalf("confirmed batch 2 should still suppress batch 3 after batch 1 rollback: kept=%d stats=%+v", len(kept3), stats3)
			}

			// Overlapping reservations where batch 1 rolls back BEFORE batch 2 confirms:
			// batch 1's rollback must not delete batch 2's active reservation.
			var tracker2 DirectionNoiseTracker
			_, _, _, rb1, _ := tracker2.Filter([]DirectionNotice{n1}, base, DefaultDirectionDenoiseWindow, tc.token)
			_, _, cf2, _, _ := tracker2.Filter([]DirectionNotice{n2}, base.Add(10*time.Second), DefaultDirectionDenoiseWindow, tc.token)
			rb1()
			cf2()
			keptAfter, _, _, _, statsAfter := tracker2.Filter([]DirectionNotice{n3}, base.Add(20*time.Second), DefaultDirectionDenoiseWindow, tc.token)
			if len(keptAfter) != 0 || statsAfter.SuppressedCrossBatch() != 1 {
				t.Fatalf("batch 1 rollback before batch 2 confirm broke confirmation: kept=%d stats=%+v", len(keptAfter), statsAfter)
			}
		})
	}
}

func TestApplyDirectionDenoisePreservesKeptPerTaskOutKeyOnCollision(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	now := base.Add(time.Minute)

	prior := DescribeDirectionNotice("lead-alpha", "todo_prev", "stalled", "", "same routine", false, base, "k-prev")
	pk, ph, ok := DirectionFingerprint(prior)
	if !ok {
		t.Fatal("expected valid prior fingerprint")
	}
	priorCompKey := DirectionCompositeKey(pk, ph)

	previous := map[string]DirectionSeen{
		priorCompKey: DescribeDirectionSeen(ph, "todo_prev", "", base),
		"shared-key": DescribeDirectionSeen("old-hash", "todo_1", "old-k", base),
	}
	next := map[string]DirectionSeen{
		priorCompKey: DescribeDirectionSeen(ph, "todo_prev", "", base),
		"shared-key": DescribeDirectionSeen("new-hash", "todo_1", "new-k", now),
	}
	entries := []denoiseEntry{
		{todo: "todo_1", kind: "stalled", text: "distinct kept update"},
		{todo: "todo_1", kind: "stalled", text: "same routine"},
	}
	signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k-kept", at: now},
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k-sup", at: now},
	}
	outKeys := []string{"shared-key", "shared-key"}

	out, kept, _, stats := ApplyDirectionDenoise(
		entries, signals, outKeys, now, DefaultDirectionDenoiseWindow, previous, next,
		func(s DirectionSeen) string { return s.Hash() },
		func(s DirectionSeen) string { return s.ReservedKey() },
		func(s DirectionSeen) time.Time { return s.At() },
		func(hash, token string, at time.Time) DirectionSeen {
			return DescribeDirectionSeen(hash, "", token, at)
		},
		testNoticeOf, testAnnotate,
	)
	if len(out) != 1 || len(kept) != 1 || stats.SuppressedCrossBatch() != 1 {
		t.Fatalf("unexpected denoise result: out=%d kept=%d stats=%+v", len(out), len(kept), stats)
	}
	if got := next["shared-key"].Hash(); got != "new-hash" {
		t.Fatalf("suppressed entry clobbered kept per-task dedup key: got %q, want %q", got, "new-hash")
	}
}

func TestCollectBacklogTotalOrderAcrossUntimestampedSibling(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// Promoted head (T20), untimestamped legacy sibling (zero), older sibling (T10).
	// Signals carry zero signal timestamps so compaction relies on chronological backlog ordering.
	queue := []testRelay{
		{
			tool: "supervise", tag: "head-t20",
			queuedAt: base.Add(20 * time.Minute), at: base.Add(20 * time.Minute),
			signals: []testSignal{{todo: "todo_a", kind: "stalled", key: "k20", detail: "newest-t20"}},
		},
		{
			tool: "supervise", tag: "legacy-zero",
			signals: []testSignal{{todo: "todo_a", kind: "stalled", key: "k0", detail: "legacy-zero"}},
		},
		{
			tool: "supervise", tag: "older-t10",
			queuedAt: base.Add(10 * time.Minute), at: base.Add(10 * time.Minute),
			signals: []testSignal{{todo: "todo_a", kind: "stalled", key: "k10", detail: "older-t10"}},
		},
	}

	sigs, _, _, _ := CollectBacklog(queue, testEligible, testItemMeta, testSignalMeta, mergeTestSignal)
	if len(sigs) != 1 || sigs[0].detail != "newest-t20" {
		t.Fatalf("expected newest-t20 to survive chronological compaction, got %+v", sigs)
	}

	// Same queuedAt with mixed zero/non-zero At timestamps.
	sameQueued := []testRelay{
		{
			tool: "supervise", tag: "head-at20",
			queuedAt: base, at: base.Add(20 * time.Minute),
			signals: []testSignal{{todo: "todo_a", kind: "stalled", key: "k20", detail: "newest-at20"}},
		},
		{
			tool: "supervise", tag: "mid-at0",
			queuedAt: base,
			signals:  []testSignal{{todo: "todo_a", kind: "stalled", key: "k0", detail: "mid-at0"}},
		},
		{
			tool: "supervise", tag: "old-at10",
			queuedAt: base, at: base.Add(10 * time.Minute),
			signals: []testSignal{{todo: "todo_a", kind: "stalled", key: "k10", detail: "old-at10"}},
		},
	}
	sigs2, _, _, _ := CollectBacklog(sameQueued, testEligible, testItemMeta, testSignalMeta, mergeTestSignal)
	if len(sigs2) != 1 || sigs2[0].detail != "newest-at20" {
		t.Fatalf("expected newest-at20 to survive same-queuedAt compaction, got %+v", sigs2)
	}
}

func TestCompactSignalsSupersedingPreservesMaxTimestampAcrossUntimestamped(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	in := []testSignal{
		{todo: "todo_a", kind: "review", key: "rev-t10", detail: "review", at: base.Add(10 * time.Minute)},
		{todo: "todo_a", kind: "stalled", key: "stall-t8", detail: "older stall", at: base.Add(8 * time.Minute)},
		{todo: "todo_a", kind: "all_stopped", key: "stop-zero", detail: "untimestamped"},
		{todo: "todo_a", kind: "pr_merged", key: "pr-t5", detail: "earlier merge", at: base.Add(5 * time.Minute)},
	}
	got, stats := CompactSignals(in, testSignalMeta, mergeTestSignal)
	for _, s := range got {
		if s.kind == "stalled" {
			t.Fatalf("stalled@T8 should be pruned by review@T10, got %+v (stats=%+v)", got, stats)
		}
	}
	if stats.PrunedSuperseded() != 1 {
		t.Fatalf("pruned = %d, want 1", stats.PrunedSuperseded())
	}
}

func TestMissingSupervisorsPrimaryOnlineRowAndCallerMachinesSlice(t *testing.T) {
	backing := []string{"node-a", "sentinel-must-stay"}
	machines := backing[:1]

	read := func(_ context.Context, node string) ([]proto.Session, error) {
		if node == "node-a" {
			return []proto.Session{
				{SessionID: "lead-1", Status: proto.StatusIdle},
				{SessionID: "lead-1", Status: proto.StatusOffline},
			}, nil
		}
		return nil, nil
	}

	_, missing := MissingSupervisors(
		t.Context(),
		"node-a",
		machines,
		[]string{"lead-1"},
		read,
		func(s string) string { return s },
		func(string) (string, string) { return "node-b", "node-c" },
	)
	if missing["lead-1"] {
		t.Fatal("online primary row was overwritten by later offline row")
	}
	if backing[1] != "sentinel-must-stay" {
		t.Fatalf("caller machines backing array was mutated: got %q", backing[1])
	}
}

func TestRelayRateDueNonPositiveLimitsAndInputIsolation(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	pairTs := []time.Time{base.Add(2 * time.Minute), base}
	fromTs := []time.Time{base.Add(3 * time.Minute), base.Add(time.Minute)}
	pairSnap := slices.Clone(pairTs)
	fromSnap := slices.Clone(fromTs)

	if due, _, _, _ := RelayRateDue(nil, nil, 10*time.Minute, 0, 5, false); !due.IsZero() {
		t.Fatalf("zero pairMax should return zero due without panicking, got %v", due)
	}
	if due, _, _, _ := RelayRateDue(pairTs, fromTs, 10*time.Minute, -1, 0, false); !due.IsZero() {
		t.Fatalf("non-positive limits should return zero due without panicking, got %v", due)
	}
	due, _, _, _ := RelayRateDue(pairTs, fromTs, 10*time.Minute, 2, 2, false)
	if !due.Equal(base.Add(11 * time.Minute)) {
		t.Fatalf("due = %v, want %v", due, base.Add(11*time.Minute))
	}
	if !slices.Equal(pairTs, pairSnap) || !slices.Equal(fromTs, fromSnap) {
		t.Fatalf("RelayRateDue mutated caller slices: pair=%v from=%v", pairTs, fromTs)
	}
}

func TestReportRateOutOfOrderTimestampsAndNonPositiveLimit(t *testing.T) {
	var rate ReportRate
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	const window = 10 * time.Minute

	// Non-positive limit must reject cleanly without leaking map entries.
	if ok, retry := rate.AllowRetry("box", "zero-limit", base, 0, window); ok || retry <= 0 {
		t.Fatalf("limit=0: got ok=%v retry=%v, want false >0", ok, retry)
	}
	if len(rate.seen) != 0 {
		t.Fatalf("limit=0 leaked map entry: %+v", rate.seen)
	}

	// Session A records two reports at T+5m, then an out-of-order replayed report at T-5m.
	if !rate.Allow("box", "sess-a", base.Add(5*time.Minute), 3, window) {
		t.Fatal("first report for sess-a should be allowed")
	}
	if !rate.Allow("box", "sess-a", base.Add(5*time.Minute+time.Second), 3, window) {
		t.Fatal("second report for sess-a should be allowed")
	}
	if !rate.Allow("box", "sess-a", base.Add(-5*time.Minute), 3, window) {
		t.Fatal("replayed report for sess-a should be allowed")
	}

	// Unrelated Session B reports at T+6m (11m after sess-a's out-of-order T-5m timestamp,
	// but only 1m after sess-a's active T+5m timestamps). Session A's active timestamps must stay.
	if !rate.Allow("box", "sess-b", base.Add(6*time.Minute), 3, window) {
		t.Fatal("report for sess-b should be allowed")
	}

	// Session A now has 2 active reports within [T-4m, T+6m]; a 3rd succeeds, and a 4th must be rate-limited.
	if !rate.Allow("box", "sess-a", base.Add(6*time.Minute), 3, window) {
		t.Fatal("3rd active report for sess-a should be allowed")
	}
	if ok, retry := rate.AllowRetry("box", "sess-a", base.Add(6*time.Minute), 3, window); ok || retry <= 0 || retry > window {
		t.Fatalf("4th active report for sess-a should be rate-limited with bounded retry: ok=%v retry=%v", ok, retry)
	}
}

func TestDeliveredTrackerPrunesExpiredOtherTargetsAndWithDeferredUpdatesStaged(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var tr DeliveredTracker
	tr.Record("retired-conv", []string{SignalKey("s1", "k1")}, base)
	tr.Record("active-conv", []string{SignalKey("s2", "k2")}, base.Add(25*time.Hour))

	if tr.Has("retired-conv", SignalKey("s1", "k1")) {
		t.Fatal("expired entry on retired target should have been pruned")
	}
	if len(tr.byTarget) != 1 {
		t.Fatalf("retired target leaked in DeliveredTracker map: len=%d", len(tr.byTarget))
	}

	g1 := testSignal{todo: "t1", kind: "review", key: "k1", detail: "first"}
	g2 := testSignal{todo: "t1", kind: "review", key: "k2", detail: "second"}
	next, staged := WithDeferred(nil, []testSignal{g1, g2}, testSignal.id, func(newer, older testSignal) testSignal {
		newer.detail += "+" + older.detail
		return newer
	})
	if len(staged) != 1 || staged[0] != next[g1.id()] {
		t.Fatalf("staged diverged from next on duplicate deferred ID: staged=%+v next=%+v", staged, next)
	}
}

func TestHeldAsksRenderDeterministicOrderAndNoInputMutation(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	exp := now.Add(time.Hour)
	ixA := proto.Interaction{ID: "ix_a", MachineID: "m1", SessionID: "s1", CreatedAt: now, ExpiresAt: exp}
	ixB := proto.Interaction{ID: "ix_b", MachineID: "m1", SessionID: "s2", CreatedAt: now, ExpiresAt: exp}

	var listAB, listBA HeldAsks
	listAB.Add(ixA, 0, false, true, now)
	listAB.Add(ixB, 0, false, true, now)
	listBA.Add(ixB, 0, false, true, now)
	listBA.Add(ixA, 0, false, true, now)

	snapBA := slices.Clone(listBA)
	renderAB := listAB.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })
	renderBA := listBA.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })

	if !slices.Equal(renderAB, renderBA) {
		t.Fatalf("equal-timestamp render depended on input order: AB=%+v BA=%+v", renderAB, renderBA)
	}
	if renderBA[0].ID != "ix_a" || renderBA[1].ID != "ix_b" {
		t.Fatalf("unexpected tie-break order: %+v", renderBA)
	}
	if listBA[0].ix.ID != snapBA[0].ix.ID || listBA[1].ix.ID != snapBA[1].ix.ID {
		t.Fatalf("HeldAsks.Render mutated caller slice in place: got %+v", listBA)
	}
}

func TestNativeWakeFailsOpenOnOfflineStartingAndArchived(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)

	for _, tc := range []struct {
		name   string
		mutate func(*proto.Session)
	}{
		{"state_offline", func(c *proto.Session) { c.State = proto.StateOffline }},
		{"state_working", func(c *proto.Session) { c.State = proto.StateWorking }},
		{"starting", func(c *proto.Session) { c.Starting = true }},
		{"archived", func(c *proto.Session) { c.Archived = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := proto.Session{
				SessionID: "agent",
				Status:    proto.StatusDone,
				TurnError: "synthetic turn failure",
				Loop:      &proto.LoopInfo{Kind: "wakeup", NextAt: next},
			}
			tc.mutate(&c)
			if wake, _, ok := FutureNativeWake([]proto.Session{c}, now); ok || !wake.IsZero() {
				t.Fatalf("FutureNativeWake must fail open on %s: wake=%v ok=%v", tc.name, wake, ok)
			}

			clean := proto.Session{SessionID: "agent", Status: proto.StatusDone}
			tc.mutate(&clean)
			if SafelyStopped([]proto.Session{clean}) {
				t.Fatalf("SafelyStopped must return false on %s", tc.name)
			}
		})
	}

	offlineWorking := proto.Session{
		SessionID: "agent",
		Status:    proto.StatusWorking,
		State:     proto.StateOffline,
		Loop:      &proto.LoopInfo{Kind: "wakeup", NextAt: next},
	}
	if _, ok := RunningWakeup([]proto.Session{offlineWorking}); ok {
		t.Fatal("RunningWakeup must ignore offline session")
	}
	archivedWorking := proto.Session{
		SessionID: "agent",
		Status:    proto.StatusWorking,
		Archived:  true,
		Loop:      &proto.LoopInfo{Kind: "wakeup", NextAt: next},
	}
	if _, ok := RunningWakeup([]proto.Session{archivedWorking}); ok {
		t.Fatal("RunningWakeup must ignore archived session")
	}
}

func TestIncidentOverdueTransferPreservesEscalateAfterSeconds(t *testing.T) {
	start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var m Incidents
	o := ObserveStall("task-1", "overdue@due", StuckOverdue, "lead-1", "overdue", 10, 300, start, time.Time{})
	if got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1); len(got) != 1 || got[0].escalation {
		t.Fatalf("expected initial overdue wake, got %+v", got)
	}
	// Transfer to a new supervisor before escalation; custom 300s escalation grace must survive.
	o.supervisor = "lead-2"
	o.now = start.Add(time.Minute)
	if got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1); len(got) != 1 || got[0].escalation {
		t.Fatalf("expected transfer wake, got %+v", got)
	}
	o.now = start.Add(6 * time.Minute)
	got, _ := m.Sweep([]Observation{o}, nil, nil, "main", time.Hour, 1)
	if len(got) != 1 || !got[0].escalation {
		t.Fatalf("custom EscalateAfterSeconds was lost across overdue transfer: got %+v", got)
	}
}

func TestRecordFailedEmptyTriedPreservesEmptyIDQueuedSender(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var setup SetupTracker
	var offline OfflineTracker
	var notified map[string][]string
	h := NewHeldQueues(&setup, &offline, &notified)

	type qMsg struct {
		id, from, tool string
		queued         time.Time
	}
	queues := map[string][]qMsg{
		"chat": {{id: "", from: "lead", tool: "conversation_send", queued: now}},
	}
	err := &rpc.Error{Code: proto.CodeLauncherMissing, Message: "missing", Data: json.RawMessage(`{"delivered":"none","launcher":"gw"}`)}
	failed := RecordFailed(h, "chat", "chat", "hub", "box", Sender{}, err, queues, func(m qMsg) Sender {
		return SentBy(m.id, m.from, m.tool, false, m.queued)
	}, 30*time.Second, now)

	var told []string
	failed.Tell(nil, func(string, string) {}, func(m qMsg, _ prompts.RelayRefused) { told = append(told, m.from) })
	if !slices.Equal(told, []string{"lead"}) {
		t.Fatalf("empty tried overwrote queued sender metadata: told=%v, want [lead]", told)
	}
}

func TestNormalizeProgressClipsLinksBeforeDedup(t *testing.T) {
	longURL := "https://example.com/logs/" + strings.Repeat("a", 600)
	snap, err := NormalizeProgress(assistantwire.LeaderProgressInput{
		Doing: "running tests",
		Links: []string{longURL, longURL},
	}, time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("NormalizeProgress failed: %v", err)
	}
	if len(snap.Links) != 1 {
		t.Fatalf("duplicate long URL was not deduplicated after clipping: got %d links", len(snap.Links))
	}
}
