package closeoutgate

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestAggregateReturnsEveryGapWithCopyableFix(t *testing.T) {
	f1 := ForFinding(NewFacts("f1", "First issue", "do action one").Build())
	f2 := ForFinding(NewFacts("f2", "Second issue", "do action two").
		FollowUp("todo_x", true, FollowUp{supervised: true, doneAt: new(time.Time)}, false).Build())
	f3 := ForFinding(NewFacts("f3", "Third issue", "do action three").
		Done("observed").Build())
	accept := []AcceptanceGap{NewAcceptanceGap("unmet criterion", "criterion A", "mark it met with evidence")}

	text := Aggregate(Gap{}, append(append(f1, f2...), f3...), accept)
	// 1 f1 + 1 f2 (unsupervised closed target) + 1 f3 + 1 acceptance = 4.
	for _, want := range []string{
		"4 unresolved item(s)",
		"4. [acceptance:unmet criterion]",
		"[finding:f1]",
		"[finding:f2]",
		"[finding:f3]",
		"[acceptance:unmet criterion]",
		"do action one",
		"follow_up_todo_id",
		"task_review(verdict=\"accepted\")",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("aggregated report missing %q\n%s", want, text)
		}
	}
	// Numbering must be complete and ordered.
	if strings.Index(text, "[finding:f1]") > strings.Index(text, "[acceptance:") {
		t.Fatal("findings must be listed before ordinary acceptance gaps")
	}
}

func TestForFindingCollectsMultipleProblemsAtOnce(t *testing.T) {
	// A follow-up that is unknown must report only the unknown-id problem,
	// while a known-but-unlinked/unsupervised/unbound target reports every
	// distinct defect in one pass.
	// Open, supervised but not bound to the exact next action: one unbound gap.
	got := ForFinding(NewFacts("f9", "Multi", "next nine").
		FollowUp("todo_9", true, FollowUp{supervised: true}, false).Build())
	kinds := map[string]bool{}
	for _, g := range got {
		kinds[g.Kind()] = true
	}
	if !kinds[KindFollowUpUnbound] {
		t.Fatalf("want %s among %v", KindFollowUpUnbound, kinds)
	}
	if len(got) != 1 {
		t.Fatalf("expected exactly one actionable gap, got %d: %+v", len(got), got)
	}
	// A known closed-but-unverified target reports the supervision gap.
	closed := ForFinding(NewFacts("f10", "Closed", "next ten").
		FollowUp("todo_10", true, FollowUp{supervised: true, doneAt: new(time.Time)}, false).Build())
	if len(closed) != 1 || closed[0].Kind() != KindFollowUpUnsupervised {
		t.Fatalf("closed unverified target should be one unsupervised gap, got %+v", closed)
	}
}

func TestForFindingDoneEvidenceMissingStillRejected(t *testing.T) {
	got := ForFinding(NewFacts("d1", "Done", "next d").Done("   ").Build())
	kinds := map[string]bool{}
	for _, g := range got {
		kinds[g.Kind()] = true
	}
	if !kinds[KindDoneEvidenceWeak] {
		t.Fatalf("blank evidence must raise weak-evidence gap, got %+v", got)
	}
	if !kinds[KindDoneUnscoped] {
		t.Fatalf("unscoped next must also be listed in one pass, got %+v", got)
	}
}

func TestForFindingDoneScopedButUnmetReportsWeakOnly(t *testing.T) {
	got := ForFinding(NewFacts("d2", "Done", "next d2").
		Done("proof").Scope(true, false, false, false).Build())
	if len(got) != 1 || got[0].Kind() != KindDoneEvidenceWeak {
		t.Fatalf("scoped but unmet should be weak-evidence gap, got %+v", got)
	}
}

func TestForFindingDoneFindingScopedPasses(t *testing.T) {
	got := ForFinding(NewFacts("d3", "Done", "next d3").
		Done("proof").Scope(false, false, false, true).Build())
	if len(got) != 0 {
		t.Fatalf("finding-scoped evidence should cover over-capacity next, got %+v", got)
	}
}

func TestForFindingOwnerAbandonment(t *testing.T) {
	closed := FollowUp{id: "child", supervised: true, doneAt: new(time.Time), cancelled: true}
	open := FollowUp{id: "child", supervised: true, title: "Check logs"}
	for _, test := range []struct {
		name                     string
		target                   FollowUp
		known, verified, allowed bool
	}{
		{"cancelled", closed, true, true, true},
		{"unknown", closed, false, true, false},
		{"unverified", closed, true, false, false},
		{"pending", open, true, true, false},
		{"reopened_open", open, true, false, true},
		{"not_cancelled", FollowUp{supervised: true, doneAt: new(time.Time)}, true, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := NewFacts("issue", "Missing logs", "Check logs").
				FollowUp("child", test.known, test.target, test.verified).Build()
			if gaps := ForFinding(facts); (len(gaps) == 0) != test.allowed || facts.followUps[0].completedMet {
				t.Fatalf("unexpected coverage: %+v, gaps: %+v", facts.followUps, gaps)
			}
		})
	}
}

func TestForFindingDeletedAbandonedFollowUp(t *testing.T) {
	// An explicitly archived deleted owner-abandoned follow-up satisfies the finding
	// without being mistaken for completed work, while a plain unknown follow-up
	// stays fail-closed even if ownerAbandoned is true.
	facts := NewFacts("issue", "Missing logs", "Check logs").DeletedAbandonedFollowUp("child").Build()
	if gaps := ForFinding(facts); len(gaps) != 0 || facts.followUps[0].completedMet || !facts.followUps[0].ownerAbandoned {
		t.Fatalf("archived deleted owner-abandoned follow-up failed: %+v, gaps: %+v", facts.followUps, gaps)
	}
	// Combined with an unresolved sibling follow-up, closeout still refuses on the sibling.
	mixed := NewFacts("issue", "Missing logs", "Check logs").
		DeletedAbandonedFollowUp("child-1").
		FollowUp("child-2", true, FollowUp{id: "child-2", parentID: "parent", supervised: true}, false).Build()
	if gaps := ForFinding(mixed); len(gaps) != 1 || gaps[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("expected unbound gap on live sibling, got %+v", gaps)
	}
	// Unknown follow-up without explicit DeletedAbandonedFollowUp still fails closed.
	unknown := NewFacts("issue", "Missing logs", "Check logs").
		FollowUp("missing", false, FollowUp{}, true).Build()
	if gaps := ForFinding(unknown); len(gaps) != 1 || gaps[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("unknown follow-up must remain fail-closed, got %+v", gaps)
	}
}

func TestRapidForFindingDeletedAndSiblingFollowUps(t *testing.T) {
	const (
		parentID = "parent"
		nextAct  = "Check logs"
	)
	closedAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	type siblingKind int
	const (
		sibDeletedAbandoned siblingKind = iota
		sibMissingUnarchived
		sibLiveCancelledAbandoned
		sibLiveOpenAbandoned
		sibLiveCompletedMet
		sibLiveOpenHealthyBound
		sibLiveOpenUnbound
		sibLiveUnsupervised
		sibLiveCancelledUnverified
		sibLiveClosedUnmet
		sibLiveClosedNotCancelledAbandonedFlag
	)

	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(t, "siblings")
		b := NewFacts("issue", "Missing logs", nextAct)

		var wantGapKinds []string
		var wantGapIDs []string
		var kinds []siblingKind

		for i := range n {
			id := fmt.Sprintf("child-%d", i)
			k := siblingKind(rapid.IntRange(int(sibDeletedAbandoned), int(sibLiveClosedNotCancelledAbandonedFlag)).Draw(t, fmt.Sprintf("kind-%d", i)))
			kinds = append(kinds, k)

			switch k {
			case sibDeletedAbandoned:
				b.DeletedAbandonedFollowUp(id)
			case sibMissingUnarchived:
				ownerAb := rapid.Bool().Draw(t, fmt.Sprintf("missing-abandoned-%d", i))
				var doneAt *time.Time
				if rapid.Bool().Draw(t, fmt.Sprintf("missing-closed-%d", i)) {
					doneAt = &closedAt
				}
				b.FollowUp(id, false, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					supervised: rapid.Bool().Draw(t, fmt.Sprintf("missing-sup-%d", i)),
					doneAt:     doneAt,
					cancelled:  rapid.Bool().Draw(t, fmt.Sprintf("missing-cancel-%d", i)),
				}, ownerAb)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnbound)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveCancelledAbandoned:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID,
					supervised: rapid.Bool().Draw(t, fmt.Sprintf("cancel-ab-sup-%d", i)),
					doneAt:     &closedAt, cancelled: true,
				}, true)
			case sibLiveOpenAbandoned:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					title: nextAct, supervised: true,
				}, true)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnbound)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveCompletedMet:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					supervised: true, doneAt: &closedAt,
					doneWhen: []string{nextAct},
					criteria: []db.TodoCriterion{{Criterion: nextAct, State: "met", Evidence: "verified", By: "supervisor:owner"}},
				}, false)
			case sibLiveOpenHealthyBound:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					title: nextAct, supervised: true,
				}, false)
			case sibLiveOpenUnbound:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, supervised: true,
				}, false)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnbound)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveUnsupervised:
				var doneAt *time.Time
				if rapid.Bool().Draw(t, fmt.Sprintf("unsup-closed-%d", i)) {
					doneAt = &closedAt
				}
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					title: nextAct, supervised: false, doneAt: doneAt,
				}, false)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnsupervised)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveCancelledUnverified:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, supervised: true,
					doneAt: &closedAt, cancelled: true,
				}, false)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnsupervised)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveClosedUnmet:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					supervised: true, doneAt: &closedAt,
					doneWhen: []string{nextAct},
				}, false)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnsupervised)
				wantGapIDs = append(wantGapIDs, id)
			case sibLiveClosedNotCancelledAbandonedFlag:
				b.FollowUp(id, true, FollowUp{
					id: id, parentID: parentID, partOf: parentID,
					supervised: true, doneAt: &closedAt,
					doneWhen: []string{nextAct},
				}, true)
				wantGapKinds = append(wantGapKinds, KindFollowUpUnsupervised)
				wantGapIDs = append(wantGapIDs, id)
			}
		}

		facts := b.Build()
		gaps := ForFinding(facts)

		// Invariant 1: completedMet and ownerAbandoned are strictly separated for every sibling.
		for i, fu := range facts.followUps {
			if fu.completedMet && fu.ownerAbandoned {
				t.Fatalf("sibling %d (%v) marked both completedMet and ownerAbandoned: %+v", i, kinds[i], fu)
			}
			switch kinds[i] {
			case sibDeletedAbandoned, sibLiveCancelledAbandoned:
				if !fu.ownerAbandoned || fu.completedMet || fu.open {
					t.Fatalf("abandoned terminal sibling %d (%v) wrong flags: %+v", i, kinds[i], fu)
				}
			case sibLiveCompletedMet:
				if !fu.completedMet || fu.ownerAbandoned {
					t.Fatalf("completed sibling %d wrong flags: %+v", i, fu)
				}
			case sibLiveOpenAbandoned, sibLiveClosedNotCancelledAbandonedFlag:
				if fu.ownerAbandoned || fu.completedMet {
					t.Fatalf("non-cancelled sibling %d (%v) must not be marked abandoned or completed: %+v", i, kinds[i], fu)
				}
			}
		}

		// Invariant 2: exact gap list matches every unresolved, missing, or open-abandoned sibling,
		// and zero gaps occur iff every sibling is covered by completion, healthy open binding,
		// live cancelled owner abandonment, or archived DeletedAbandonedFollowUp.
		if len(gaps) != len(wantGapKinds) {
			t.Fatalf("kinds=%v: got %d gaps (%+v), want %d (%v)", kinds, len(gaps), gaps, len(wantGapKinds), wantGapKinds)
		}
		for i, g := range gaps {
			if g.Kind() != wantGapKinds[i] {
				t.Fatalf("kinds=%v gap[%d]: got kind %q, want %q (fix=%q)", kinds, i, g.Kind(), wantGapKinds[i], g.Fix())
			}
			if !strings.Contains(g.Fix(), wantGapIDs[i]) {
				t.Fatalf("kinds=%v gap[%d]: fix %q does not identify sibling %q", kinds, i, g.Fix(), wantGapIDs[i])
			}
		}
	})
}

func TestForFindingHealthyFollowUpHasNoGap(t *testing.T) {
	got := ForFinding(NewFacts("fok", "OK", "next ok").
		FollowUp("todo_ok", true, FollowUp{id: "todo_ok", supervised: true, partOf: "parent", parentID: "parent"}, false).Build())
	if len(got) != 0 {
		t.Fatalf("healthy bound open supervised follow-up should pass, got %+v", got)
	}
}

func TestReminderDueOncePerRound(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	if ReminderDue(0, base, time.Time{}, base.Add(ReminderDelay)) {
		t.Fatal("no rejection must not remind")
	}
	if ReminderDue(1, base, time.Time{}, base.Add(9*time.Minute)) {
		t.Fatal("before 10m must not remind")
	}
	if !ReminderDue(1, base, time.Time{}, base.Add(10*time.Minute)) {
		t.Fatal("at 10m must remind")
	}
	if ReminderDue(1, base, base.Add(10*time.Minute), base.Add(20*time.Minute)) {
		t.Fatal("already reminded round must not remind again")
	}
	// A new rejection starts a fresh round: lastAt moves but RemindedAt is
	// reset by the root ledger Record helper (tested via the root type).
	if !ReminderDue(2, base.Add(11*time.Minute), time.Time{}, base.Add(21*time.Minute)) {
		t.Fatal("new rejection round should be due after 10m")
	}
}

func TestHealthLabel(t *testing.T) {
	if HealthLabel(0) != "" {
		t.Fatal("zero rejection must have no health label")
	}
	if got := HealthLabel(3); got != "结项被拒，等主管处理" {
		t.Fatalf("health label = %q", got)
	}
}

func TestEvidenceBindingCapacity(t *testing.T) {
	if EvidenceBinding(6, false) != BindingFindingScoped {
		t.Fatal("six existing criteria leaves no room")
	}
	if EvidenceBinding(5, false) != BindingDoneWhen {
		t.Fatal("five criteria still has room")
	}
	if EvidenceBinding(10, true) != BindingDoneWhen {
		t.Fatal("already scoped next stays done_when even at capacity")
	}
}

func TestAllowParkWithFindings(t *testing.T) {
	if AllowParkWithFindings(NewParkFacts(false, true, false)) {
		t.Fatal("switch off must preserve the #15578 refusal")
	}
	if !AllowParkWithFindings(NewParkFacts(true, true, false)) {
		t.Fatal("switch on should allow parking with open findings")
	}
	if AllowParkWithFindings(NewParkFacts(true, false, false)) {
		t.Fatal("no unresolved findings: nothing special to allow")
	}
	if !AllowParkWithFindings(NewParkFacts(false, true, true)) {
		t.Fatal("verified external wait carve-out must hold even with switch off")
	}
}

// TestOpenFindingCopySpecifiesWaitTargetRequirements pins the rework clarity
// fix: the disposition refusal must say what a legal wait_target is (a real
// external target that exactly matches the park evidence), not just list the
// field name. The literal internal marker is deliberately absent from the
// public copy.
func TestOpenFindingCopySpecifiesWaitTargetRequirements(t *testing.T) {
	gaps := ForFinding(NewFacts("mem-leak", "Main process memory leak", "Diagnose the leak").Build())
	if len(gaps) != 1 || gaps[0].Kind() != KindFindingOpen {
		t.Fatalf("want one open-finding gap, got %+v", gaps)
	}
	text := Aggregate(Gap{}, gaps, nil)
	for _, want := range []string{
		"wait_target",
		"exactly equal",
		"evidence.target",
		"real external actor, object or date",
		"not an arbitrary marker",
		"not an unrelated open todo id",
		"at most one finding may use wait_target per review",
		"kind watch/external_event",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("wait_target refusal copy missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "guard-r4.done") {
		t.Fatal("public copy must not embed the internal incident marker")
	}
}

func TestClosedParentDoneScopeAndRefusalCopyNeverSuggestTaskScope(t *testing.T) {
	// Closed parent whose done_when has room must bind directly to the finding
	// (MarkScoped) instead of appending to frozen done_when.
	plan := PlanDoneScopeForClosed(false, true, true, false)
	if plan.AppendCriterion() || !plan.MarkScoped() || plan.Skip() {
		t.Fatalf("closed parent PlanDoneScopeForClosed = %+v, want MarkScoped only", plan)
	}
	// Already-scoped criterion on closed parent marks met without appending.
	already := PlanDoneScopeForClosed(true, true, true, false)
	if already.AppendCriterion() || already.MarkScoped() || already.Skip() {
		t.Fatalf("already-scoped closed parent = %+v, want neither append nor markScoped", already)
	}
	// Contradiction still skips mutation on closed parent.
	contra := PlanDoneScopeForClosed(false, true, true, true)
	if !contra.Skip() || contra.AppendCriterion() || contra.MarkScoped() {
		t.Fatalf("contradictory closed parent = %+v, want Skip", contra)
	}
	// Open parent retains auto-append behavior when capacity remains.
	open := PlanDoneScopeForClosed(false, true, false, false)
	if !open.AppendCriterion() || open.MarkScoped() {
		t.Fatalf("open parent PlanDoneScopeForClosed = %+v, want AppendCriterion", open)
	}

	// Refusal copy on a closed parent never recommends task_scope or verdict="accepted".
	gaps := ForFinding(NewFacts("f_closed", "Follow-up gap", "Verify migration").
		Done("   ").BriefClosed(true).Build())
	msg := AggregateFor(Gap{}, gaps, nil, true)
	for _, want := range []string{"already closed", "done_when is frozen", `verdict="findings"`, "finding-scoped"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("closed-parent refusal missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "add it with task_scope") || strings.Contains(msg, `Then call task_review(verdict="accepted")`) {
		t.Fatalf("closed-parent refusal recommended an illegal action:\n%s", msg)
	}

	if got := FindingsReviewReply(3, true); !strings.Contains(got, "remains closed") {
		t.Fatalf("closed FindingsReviewReply = %q", got)
	}
	if got := FindingsReviewReply(3, false); !strings.Contains(got, "stays open") {
		t.Fatalf("open FindingsReviewReply = %q", got)
	}
}

func TestUnreportedInvestigation(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		version       uint64
		confirmed     uint64
		round         int
		stale         bool
		required      bool
		reportedAt    time.Time
		workerMachine string
		workerSession string
		itemCount     int
		want          bool
	}{
		{"all_zero", 0, 0, 0, false, false, time.Time{}, "", "", 0, true},
		{"version_nonzero", 1, 0, 0, false, false, time.Time{}, "", "", 0, false},
		{"confirmed_nonzero", 0, 1, 0, false, false, time.Time{}, "", "", 0, false},
		{"round_nonzero", 0, 0, 1, false, false, time.Time{}, "", "", 0, false},
		{"stale_true", 0, 0, 0, true, false, time.Time{}, "", "", 0, false},
		{"required_true", 0, 0, 0, false, true, time.Time{}, "", "", 0, false},
		{"reported_at_nonzero", 0, 0, 0, false, false, now, "", "", 0, false},
		{"worker_machine_set", 0, 0, 0, false, false, time.Time{}, "box", "", 0, false},
		{"worker_session_set", 0, 0, 0, false, false, time.Time{}, "", "s1", 0, false},
		{"items_present", 0, 0, 0, false, false, time.Time{}, "", "", 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UnreportedInvestigation(tc.version, tc.confirmed, tc.round, tc.stale, tc.required, tc.reportedAt, tc.workerMachine, tc.workerSession, tc.itemCount)
			if got != tc.want {
				t.Fatalf("UnreportedInvestigation(%s) = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}
