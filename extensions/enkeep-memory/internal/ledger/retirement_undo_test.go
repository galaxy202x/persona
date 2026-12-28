package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// All fixtures in this file use synthetic, neutral placeholders.

func makeSynthRule(id, text string, status RuleStatus, evIDs ...string) *LedgerRule {
	return &LedgerRule{
		ID:             id,
		Kind:           KindRule,
		Scope:          "global",
		Text:           text,
		CompactText:    text,
		Status:         status,
		Origin:         OriginUserAuthored,
		ConfirmedBy:    "user",
		ConfirmedAt:    "2026-12-01",
		EvidenceIDs:    slices.Clone(evIDs),
		EvidenceCount:  len(evIDs),
		DistinctDays:   []string{"2026-12-01"},
		FirstSeen:      "2026-12-01",
		LastEvidenceAt: "2026-12-01",
	}
}

func TestRetireRuleOperationAndExactUndo(t *testing.T) {
	dir := t.TempDir()
	s := NewState()
	s.Rules["lr-alpha"] = makeSynthRule("lr-alpha", "Check greenhouse humidity before misting", StatusActive, "ev-alpha-1")
	s.Rules["lr-alpha"].HardReason = ""
	s.Rules["lr-alpha"].ConfirmedBy = "seed"
	s.Rules["lr-alpha"].ConfirmedAt = "2026-11-15"

	op, ok := s.RetireRuleOperation("lr-alpha", "ledger_retire", "2026-12-05", "retired")
	if !ok {
		t.Fatal("RetireRuleOperation returned false")
	}
	if op.ID == "" || op.Kind != RetireOpLedgerRule || len(op.Rules) != 1 || len(op.LedgerTombstones) != 1 {
		t.Fatalf("unexpected operation record: %+v", op)
	}
	if op.LedgerTombstones[0].OperationID != op.ID {
		t.Fatalf("tombstone operation_id = %q, want %q", op.LedgerTombstones[0].OperationID, op.ID)
	}
	if s.Rules["lr-alpha"].Status != StatusRetired || s.Rules["lr-alpha"].Revision != 1 {
		t.Fatalf("rule after retire: status=%q rev=%d", s.Rules["lr-alpha"].Status, s.Rules["lr-alpha"].Revision)
	}
	if !s.IsRuleTombstoned(s.Rules["lr-alpha"]) {
		t.Fatal("retired rule must be tombstoned")
	}

	// Persist and reload from disk to prove operation record survives restart cleanly.
	if err := SaveState(dir, s); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	reloaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	undoRes, err := reloaded.UndoRetirementOperation(op.ID, "2026-12-05T10:00:00Z")
	if err != nil {
		t.Fatalf("UndoRetirementOperation: %v", err)
	}
	if undoRes.AlreadyUndone || !slices.Equal(undoRes.RestoredRules, []string{"lr-alpha"}) || len(undoRes.Conflicts) != 0 {
		t.Fatalf("unexpected undo result: %+v", undoRes)
	}
	r := reloaded.Rules["lr-alpha"]
	if r.Status != StatusActive || r.ConfirmedBy != "seed" || r.ConfirmedAt != "2026-11-15" || r.Revision != 2 {
		t.Fatalf("restored rule state mismatch: %+v", r)
	}
	if reloaded.IsRuleTombstoned(r) || len(reloaded.RejectedLineages) != 0 {
		t.Fatalf("tombstone remained after undo: %+v", reloaded.RejectedLineages)
	}

	// Repeat undo must be strictly idempotent with zero revision advance or state mutation.
	rawBeforeRepeat, err := json.Marshal(reloaded)
	if err != nil {
		t.Fatalf("marshal before repeat undo: %v", err)
	}
	repeatRes, err := reloaded.UndoRetirementOperation(op.ID, "2026-12-05T10:05:00Z")
	if err != nil {
		t.Fatalf("repeat undo failed: %v", err)
	}
	if !repeatRes.AlreadyUndone || !slices.Equal(repeatRes.RestoredRules, []string{"lr-alpha"}) {
		t.Fatalf("repeat undo summary mismatch: %+v", repeatRes)
	}
	rawAfterRepeat, err := json.Marshal(reloaded)
	if err != nil {
		t.Fatalf("marshal after repeat undo: %v", err)
	}
	if string(rawBeforeRepeat) != string(rawAfterRepeat) {
		t.Fatalf("repeat undo mutated persisted state:\nbefore: %s\nafter:  %s", rawBeforeRepeat, rawAfterRepeat)
	}
}

func TestSharedEvidenceIsolationAcrossRetireAndUndo(t *testing.T) {
	s := NewState()
	s.Rules["lr-a"] = makeSynthRule("lr-a", "Label compost bins by intake week", StatusActive, "ev-shared", "ev-only-a")
	s.Rules["lr-b"] = makeSynthRule("lr-b", "Store pruning shears on the dry rack", StatusActive, "ev-shared", "ev-only-b")

	opA, ok := s.RetireRuleOperation("lr-a", "ledger_retire", "2026-12-05", "retired")
	if !ok {
		t.Fatal("retire lr-a failed")
	}
	if s.Rules["lr-b"].Status != StatusActive || s.IsRuleTombstoned(s.Rules["lr-b"]) {
		t.Fatalf("retiring lr-a affected lr-b: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-b"].Status, s.IsRuleTombstoned(s.Rules["lr-b"]), s.RejectedLineages)
	}
	if !s.IsRuleTombstoned(s.Rules["lr-a"]) {
		t.Fatal("lr-a should be tombstoned")
	}

	opB, ok := s.RetireRuleOperation("lr-b", "ledger_retire", "2026-12-05", "retired")
	if !ok {
		t.Fatal("retire lr-b failed")
	}
	if opA.ID == opB.ID {
		t.Fatalf("operation IDs collided: %q", opA.ID)
	}
	if len(s.RejectedLineages) != 2 {
		t.Fatalf("expected 2 isolated tombstones, got %+v", s.RejectedLineages)
	}

	// Undo only opA -> lr-a restored and unblocked, lr-b remains retired and tombstoned.
	resA, err := s.UndoRetirementOperation(opA.ID, "2026-12-05T11:00:00Z")
	if err != nil {
		t.Fatalf("undo opA: %v", err)
	}
	if !slices.Equal(resA.RestoredRules, []string{"lr-a"}) || len(resA.Conflicts) != 0 {
		t.Fatalf("undo opA result: %+v", resA)
	}
	if s.Rules["lr-a"].Status != StatusActive || s.IsRuleTombstoned(s.Rules["lr-a"]) {
		t.Fatalf("lr-a not cleanly restored: status=%q tombstoned=%v", s.Rules["lr-a"].Status, s.IsRuleTombstoned(s.Rules["lr-a"]))
	}
	if s.Rules["lr-b"].Status != StatusRetired || !s.IsRuleTombstoned(s.Rules["lr-b"]) {
		t.Fatalf("undoing opA cleared lr-b retirement/tombstone: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-b"].Status, s.IsRuleTombstoned(s.Rules["lr-b"]), s.RejectedLineages)
	}

	// Undo opB -> lr-b restored cleanly too.
	resB, err := s.UndoRetirementOperation(opB.ID, "2026-12-05T11:01:00Z")
	if err != nil {
		t.Fatalf("undo opB: %v", err)
	}
	if !slices.Equal(resB.RestoredRules, []string{"lr-b"}) || s.Rules["lr-b"].Status != StatusActive || s.IsRuleTombstoned(s.Rules["lr-b"]) {
		t.Fatalf("undo opB failed: res=%+v status=%q tombstoned=%v", resB, s.Rules["lr-b"].Status, s.IsRuleTombstoned(s.Rules["lr-b"]))
	}
}

func TestConflictRetirementBatchPartialUndoPreservesSubsequentActions(t *testing.T) {
	s := NewState()
	s.Rules["lr-winner"] = makeSynthRule("lr-winner", "Prefer morning irrigation schedules", StatusActive, "ev-win")
	s.Rules["lr-loser-1"] = makeSynthRule("lr-loser-1", "Prefer afternoon irrigation schedules", StatusActive, "ev-shared", "ev-l1")
	s.Rules["lr-loser-2"] = makeSynthRule("lr-loser-2", "Prefer evening irrigation schedules", StatusProposed, "ev-shared", "ev-l2")
	s.Rules["lr-loser-3"] = makeSynthRule("lr-loser-3", "Prefer midnight irrigation schedules", StatusActive, "ev-shared", "ev-l3")
	s.Rules["lr-loser-4"] = makeSynthRule("lr-loser-4", "Prefer random irrigation schedules", StatusActive, "ev-shared", "ev-l4")
	s.Rules["lr-hard"] = &LedgerRule{
		ID: "lr-hard", Kind: KindRule, Scope: "global", Text: "Never flood seedling trays",
		Status: StatusHard, Origin: OriginSeedConfirmed, ConfirmedBy: "seed", HardReason: HardSeedHard,
		EvidenceIDs: []string{"ev-shared", "ev-hard"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
	}

	op1, err := s.RetireConflictOperation(
		"lr-winner",
		[]string{"lr-loser-1", "lr-loser-2", "lr-loser-3", "lr-loser-4", "lr-hard"},
		"conflict_retire",
		"2026-12-06",
		"preference_correction",
	)
	if err != nil {
		t.Fatalf("RetireConflictOperation: %v", err)
	}
	// Confirmed-hard rule must be isolated by non-ledger_retire conflict retirement.
	if s.Rules["lr-hard"].Status != StatusHard {
		t.Fatalf("confirmed hard rule was retired by conflict op: %+v", s.Rules["lr-hard"])
	}
	if s.Rules["lr-winner"].SupersedesRuleID != "lr-loser-1" {
		t.Fatalf("winner SupersedesRuleID = %q, want lr-loser-1", s.Rules["lr-winner"].SupersedesRuleID)
	}

	// Intervening independent actions on losers 2, 3, and 4:
	if !s.EditRuleText("lr-loser-2", "Edited evening schedule wording by user", "2026-12-07") {
		t.Fatal("EditRuleText on lr-loser-2 failed")
	}
	delete(s.Rules, "lr-loser-3")
	op2, ok := s.RetireRuleOperation("lr-loser-4", "ledger_retire", "2026-12-07", "explicit_second_retire")
	if !ok {
		t.Fatal("second retire on lr-loser-4 failed")
	}

	// Undo op1: only lr-loser-1 and lr-winner should be restored; losers 2, 3, 4 must conflict and stay preserved.
	res1, err := s.UndoRetirementOperation(op1.ID, "2026-12-07T12:00:00Z")
	if err != nil {
		t.Fatalf("UndoRetirementOperation(op1): %v", err)
	}
	if !slices.Equal(res1.RestoredRules, []string{"lr-loser-1", "lr-winner"}) {
		t.Fatalf("RestoredRules = %v, want [lr-loser-1 lr-winner]", res1.RestoredRules)
	}
	conflictByID := map[string]string{}
	for _, c := range res1.Conflicts {
		conflictByID[c.ID] = c.Reason
	}
	if len(res1.Conflicts) != 3 ||
		conflictByID["lr-loser-2"] != ConflictEdited ||
		conflictByID["lr-loser-3"] != ConflictDeleted ||
		conflictByID["lr-loser-4"] != ConflictReRetired {
		t.Fatalf("unexpected conflicts map (len=%d): %+v (full=%+v)", len(res1.Conflicts), conflictByID, res1.Conflicts)
	}

	// Verify restored items.
	if s.Rules["lr-loser-1"].Status != StatusActive || s.IsRuleTombstoned(s.Rules["lr-loser-1"]) {
		t.Fatalf("lr-loser-1 not restored cleanly: status=%q tombstoned=%v", s.Rules["lr-loser-1"].Status, s.IsRuleTombstoned(s.Rules["lr-loser-1"]))
	}
	if s.Rules["lr-winner"].SupersedesRuleID != "" {
		t.Fatalf("lr-winner SupersedesRuleID not reverted: %q", s.Rules["lr-winner"].SupersedesRuleID)
	}

	// Verify preserved subsequent actions.
	if s.Rules["lr-loser-2"].Text != "Edited evening schedule wording by user" || !s.Rules["lr-loser-2"].UserEdited || s.Rules["lr-loser-2"].Status != StatusRetired {
		t.Fatalf("lr-loser-2 subsequent edit was clobbered: %+v", s.Rules["lr-loser-2"])
	}
	if !s.IsRuleTombstoned(s.Rules["lr-loser-2"]) {
		t.Fatalf("lr-loser-2 lost tombstone protection while still retired: %+v", s.RejectedLineages)
	}
	if s.Rules["lr-loser-3"] != nil {
		t.Fatalf("deleted lr-loser-3 was recreated: %+v", s.Rules["lr-loser-3"])
	}
	if s.Rules["lr-loser-4"].Status != StatusRetired || !s.IsRuleTombstoned(s.Rules["lr-loser-4"]) {
		t.Fatalf("re-retired lr-loser-4 was altered: status=%q tombstoned=%v", s.Rules["lr-loser-4"].Status, s.IsRuleTombstoned(s.Rules["lr-loser-4"]))
	}

	// Undoing op2 later restores lr-loser-4 ONLY to op2.Before.Status (StatusRetired), NOT active!
	res2, err := s.UndoRetirementOperation(op2.ID, "2026-12-07T12:05:00Z")
	if err != nil {
		t.Fatalf("UndoRetirementOperation(op2): %v", err)
	}
	if !slices.Equal(res2.RestoredRules, []string{"lr-loser-4"}) {
		t.Fatalf("op2 RestoredRules = %v, want [lr-loser-4]", res2.RestoredRules)
	}
	if s.Rules["lr-loser-4"].Status != StatusRetired || !s.IsRuleTombstoned(s.Rules["lr-loser-4"]) {
		t.Fatalf("undoing second retire resurrected rule past op1: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-loser-4"].Status, s.IsRuleTombstoned(s.Rules["lr-loser-4"]), s.RejectedLineages)
	}
}

func TestUndoDetectsExternalRejectionMergeAndStatusChange(t *testing.T) {
	t.Run("independent_external_tombstone", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-ext"] = makeSynthRule("lr-ext", "Inspect drip hoses each Friday", StatusActive, "ev-ext")
		op, ok := s.RetireRuleOperation("lr-ext", "ledger_retire", "2026-12-06", "retired")
		if !ok {
			t.Fatal("retire failed")
		}
		// Simulate an independent external rejection tombstone arriving later without touching Revision.
		s.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef: "lr-ext",
			MarkedBy:  "hub_mark_wrong",
			MarkedAt:  "2026-12-07",
			Reason:    "independent_hub_wrong",
		})
		res, err := s.UndoRetirementOperation(op.ID, "2026-12-07T13:00:00Z")
		if err != nil {
			t.Fatalf("undo error: %v", err)
		}
		if len(res.RestoredRules) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != ConflictIndependentlyRejected {
			t.Fatalf("expected ConflictIndependentlyRejected, got %+v", res)
		}
		if s.Rules["lr-ext"].Status != StatusRetired || !s.IsRuleTombstoned(s.Rules["lr-ext"]) {
			t.Fatalf("independently rejected rule was resurrected: status=%q tombstones=%+v", s.Rules["lr-ext"].Status, s.RejectedLineages)
		}
	})

	t.Run("merged_after_op", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-m1"] = makeSynthRule("lr-m1", "Rule merged away", StatusActive, "ev-m1")
		s.Rules["lr-keep"] = makeSynthRule("lr-keep", "Target merged rule", StatusActive, "ev-keep")
		op, ok := s.RetireRuleOperation("lr-m1", "ledger_retire", "2026-12-06", "retired")
		if !ok {
			t.Fatal("retire failed")
		}
		s.Rules["lr-m1"].MergedInto = "lr-keep"
		s.Rules["lr-m1"].Revision++
		res, err := s.UndoRetirementOperation(op.ID, "2026-12-07T13:00:00Z")
		if err != nil {
			t.Fatalf("undo error: %v", err)
		}
		if len(res.RestoredRules) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != ConflictMerged {
			t.Fatalf("expected ConflictMerged, got %+v", res)
		}
		if s.Rules["lr-m1"].MergedInto != "lr-keep" {
			t.Fatalf("MergedInto was overwritten: %q", s.Rules["lr-m1"].MergedInto)
		}
	})

	t.Run("restored_and_promoted_after_op", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-p1"] = makeSynthRule("lr-p1", "Check soil pH before planting berries", StatusProposed, "ev-p1")
		op, ok := s.RetireRuleOperation("lr-p1", "ledger_retire", "2026-12-06", "retired")
		if !ok {
			t.Fatal("retire failed")
		}
		if _, ok := s.RestoreRetiredRule("lr-p1", StatusHard, "user", "2026-12-07"); !ok {
			t.Fatal("RestoreRetiredRule failed")
		}
		res, err := s.UndoRetirementOperation(op.ID, "2026-12-07T13:00:00Z")
		if err != nil {
			t.Fatalf("undo error: %v", err)
		}
		if len(res.RestoredRules) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != ConflictStatusChanged {
			t.Fatalf("expected ConflictStatusChanged, got %+v", res)
		}
		if s.Rules["lr-p1"].Status != StatusHard {
			t.Fatalf("promoted hard rule was downgraded by stale undo: %+v", s.Rules["lr-p1"])
		}
	})
}

func TestLegacyWithoutOperationIDCompatibility(t *testing.T) {
	// Legacy JSON without revision, retirement_op_seq, retirement_ops, or tombstone operation_id.
	legacyJSON := `{
		"version": 1,
		"rules": {
			"lr-leg-a": {
				"id": "lr-leg-a",
				"kind": "rule",
				"scope": "global",
				"text": "Keep seed trays above freezing",
				"status": "retired",
				"origin": "user_authored",
				"evidence_ids": ["ev-shared", "ev-leg-a"],
				"evidence_count": 2,
				"first_seen": "2026-11-01",
				"last_evidence_at": "2026-11-01"
			},
			"lr-leg-b": {
				"id": "lr-leg-b",
				"kind": "rule",
				"scope": "global",
				"text": "Record frost dates in the almanac",
				"status": "retired",
				"origin": "user_authored",
				"evidence_ids": ["ev-shared", "ev-leg-b"],
				"evidence_count": 2,
				"first_seen": "2026-11-01",
				"last_evidence_at": "2026-11-01"
			}
		},
		"rejected_lineages": [
			{"ledger_ref": "lr-leg-a", "evidence_ids": ["ev-leg-a", "ev-shared"], "marked_by": "ledger_retire", "marked_at": "2026-11-05", "reason": "retired"},
			{"ledger_ref": "lr-leg-b", "evidence_ids": ["ev-leg-b", "ev-shared"], "marked_by": "ledger_retire", "marked_at": "2026-11-05", "reason": "retired"},
			{"evidence_ids": ["ev-shared"], "marked_by": "hub_mark_wrong", "marked_at": "2026-11-06", "reason": "legacy_untargeted"}
		]
	}`

	s, err := ParseState([]byte(legacyJSON))
	if err != nil {
		t.Fatalf("ParseState legacy: %v", err)
	}
	if _, err := s.UndoRetirementOperation("missing-op", "2026-12-08"); !errors.Is(err, ErrRetirementOpNotFound) {
		t.Fatalf("unknown op error = %v, want ErrRetirementOpNotFound", err)
	}
	if _, err := s.UndoRetirementOperation("", "2026-12-08"); !errors.Is(err, ErrInvalidRetirementOp) {
		t.Fatalf("empty op error = %v, want ErrInvalidRetirementOp", err)
	}

	info, ok := s.RestoreRetiredRule("lr-leg-a", StatusActive, "user", "2026-12-08")
	if !ok || info.RuleID != "lr-leg-a" {
		t.Fatalf("RestoreRetiredRule(lr-leg-a) failed: ok=%v info=%+v", ok, info)
	}
	if s.Rules["lr-leg-a"].Status != StatusActive || s.IsRuleTombstoned(s.Rules["lr-leg-a"]) {
		t.Fatalf("restored legacy lr-leg-a still blocked: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-leg-a"].Status, s.IsRuleTombstoned(s.Rules["lr-leg-a"]), s.RejectedLineages)
	}
	if s.Rules["lr-leg-b"].Status != StatusRetired || !s.IsRuleTombstoned(s.Rules["lr-leg-b"]) {
		t.Fatalf("restoring legacy lr-leg-a wiped lr-leg-b tombstone: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-leg-b"].Status, s.IsRuleTombstoned(s.Rules["lr-leg-b"]), s.RejectedLineages)
	}
}

func TestRetirementOpHistoryBoundedEviction(t *testing.T) {
	s := NewState()
	total := MaxRetirementOps + 20
	undoneIDs := map[string]bool{}
	activeIDs := map[string]bool{}
	for i := 0; i < total; i++ {
		rid := fmt.Sprintf("lr-cap-%04d", i)
		s.Rules[rid] = makeSynthRule(rid, fmt.Sprintf("Bounded history rule %d", i), StatusActive, fmt.Sprintf("ev-cap-%04d", i))
		op, ok := s.RetireRuleOperation(rid, "ledger_retire", "2026-12-08", "retired")
		if !ok {
			t.Fatalf("retire %s failed", rid)
		}
		if i < 20 {
			if _, err := s.UndoRetirementOperation(op.ID, "2026-12-08T10:00:00Z"); err != nil {
				t.Fatalf("undo %s failed: %v", op.ID, err)
			}
			undoneIDs[op.ID] = true
		} else {
			activeIDs[op.ID] = true
		}
	}
	if len(s.RetirementOps) != MaxRetirementOps {
		t.Fatalf("RetirementOps len = %d, want %d", len(s.RetirementOps), MaxRetirementOps)
	}
	// All 20 undone ops should have been evicted before any active op.
	for _, op := range s.RetirementOps {
		if undoneIDs[op.ID] {
			t.Fatalf("undone op %s should have been evicted ahead of active ops", op.ID)
		}
		if !activeIDs[op.ID] {
			t.Fatalf("unexpected op %s in bounded history", op.ID)
		}
	}
}

func TestConfirmedHardRuleUndoWithPreExistingIsolatedTombstone(t *testing.T) {
	s := NewState()
	s.Rules["lr-hard"] = &LedgerRule{
		ID: "lr-hard", Kind: KindRule, Scope: "global",
		Text: "Never disable frost alarm relays", Status: StatusHard,
		Origin: OriginSeedConfirmed, ConfirmedBy: "seed", HardReason: HardSeedHard,
		EvidenceIDs: []string{"ev-hard-only"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
	}
	// Pre-existing isolated non-ledger_retire tombstones that never blocked lr-hard.
	s.AddLineageTombstone(entry.LineageTombstone{
		EvidenceIDs: []string{"ev-hard-only"}, MarkedBy: "hub_mark_wrong", MarkedAt: "2026-12-02", Reason: "wrong",
	})
	s.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-hard", EvidenceIDs: []string{"ev-hard-only"}, MarkedBy: "portrait_reject", MarkedAt: "2026-12-03", Reason: "portrait_rejected",
	})
	if s.IsRuleTombstoned(s.Rules["lr-hard"]) {
		t.Fatal("fixture: isolated tombstones should not block confirmed-hard rule")
	}

	op, ok := s.RetireRuleOperation("lr-hard", "ledger_retire", "2026-12-04", "retired")
	if !ok {
		t.Fatal("RetireRuleOperation(lr-hard) failed")
	}
	if _, ok := s.ActiveRetirementOpForRule("lr-hard"); !ok {
		t.Fatal("ActiveRetirementOpForRule hid undoable op on confirmed-hard rule with pre-existing isolated tombstones")
	}

	res, err := s.UndoRetirementOperation(op.ID, "2026-12-04T10:00:00Z")
	if err != nil {
		t.Fatalf("UndoRetirementOperation(lr-hard): %v", err)
	}
	if !slices.Equal(res.RestoredRules, []string{"lr-hard"}) || len(res.Conflicts) != 0 {
		t.Fatalf("unexpected undo result on confirmed-hard rule: %+v", res)
	}
	if s.Rules["lr-hard"].Status != StatusHard || s.IsRuleTombstoned(s.Rules["lr-hard"]) {
		t.Fatalf("confirmed-hard rule not restored cleanly: status=%q tombstoned=%v tombstones=%+v",
			s.Rules["lr-hard"].Status, s.IsRuleTombstoned(s.Rules["lr-hard"]), s.RejectedLineages)
	}
}

func TestSubsequentRetireByLineageOnSharedEvidenceBlocksStaleUndo(t *testing.T) {
	s := NewState()
	s.Rules["lr-a"] = makeSynthRule("lr-a", "Rule A sharing sole evidence", StatusActive, "ev-shared")
	s.Rules["lr-b"] = makeSynthRule("lr-b", "Rule B sharing sole evidence", StatusActive, "ev-shared")

	op1, ok := s.RetireRuleOperation("lr-a", "ledger_retire", "2026-12-05", "retired")
	if !ok {
		t.Fatal("retire lr-a failed")
	}
	// Independent hub_mark_wrong via RetireByLineage targeting shared evidence only.
	s.RetireByLineage("", []string{"ev-shared"}, "Unrelated entry text", "hub_mark_wrong", "2026-12-06", "wrong")

	res, err := s.UndoRetirementOperation(op1.ID, "2026-12-06T12:00:00Z")
	if err != nil {
		t.Fatalf("undo op1: %v", err)
	}
	if len(res.RestoredRules) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Reason != ConflictReRetired {
		t.Fatalf("stale undo overwrote subsequent RetireByLineage rejection: %+v", res)
	}
	if s.Rules["lr-a"].Status != StatusRetired {
		t.Fatalf("lr-a should stay retired after subsequent RetireByLineage: %+v", s.Rules["lr-a"])
	}
}

func TestRemoveLineageTombstoneUntargetedAndNarrowingReturnCount(t *testing.T) {
	// Case 1: Untargeted tombstone with TextFingerprint is fully removed (no permanent text ghost).
	s1 := NewState()
	s1.Rules["lr-u1"] = makeSynthRule("lr-u1", "Trim lavender stems after bloom", StatusRetired, "ev-u1")
	s1.AddLineageTombstone(entry.LineageTombstone{
		EvidenceIDs:     []string{"ev-u1"},
		TextFingerprint: "Trim lavender stems after bloom",
		MarkedBy:        "hub_mark_wrong",
		MarkedAt:        "2026-12-01",
	})
	if n := s1.RemoveLineageTombstone("lr-u1", []string{"ev-u1"}); n != 1 {
		t.Fatalf("RemoveLineageTombstone = %d, want 1", n)
	}
	if len(s1.RejectedLineages) != 0 || s1.IsRuleTombstoned(s1.Rules["lr-u1"]) {
		t.Fatalf("untargeted tombstone left permanent text ghost: %+v", s1.RejectedLineages)
	}

	// Case 2: Narrowing another rule's legacy tombstone returns > 0 so callers persist the narrowed state.
	s2 := NewState()
	s2.Rules["lr-b"] = makeSynthRule("lr-b", "Store bulbs in dry peat", StatusRetired, "ev-shared", "ev-b")
	s2.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:   "lr-b",
		EvidenceIDs: []string{"ev-b", "ev-shared"},
		MarkedBy:    "ledger_retire",
		MarkedAt:    "2026-12-01",
	})
	if n := s2.RemoveLineageTombstone("lr-a", []string{"ev-shared"}); n != 1 {
		t.Fatalf("narrowing-only RemoveLineageTombstone = %d, want 1", n)
	}
	if len(s2.RejectedLineages) != 1 || s2.RejectedLineages[0].LedgerRef != "lr-b" ||
		!slices.Equal(s2.RejectedLineages[0].EvidenceIDs, []string{"ev-b"}) {
		t.Fatalf("narrowed tombstone mismatch: %+v", s2.RejectedLineages)
	}

	// Case 3: Untargeted evidence-only restore (ref=="") does not re-inject restored evidence into preserved tombstone.
	s3 := NewState()
	s3.Rules["lr-sole"] = makeSynthRule("lr-sole", "Check trellis wire tension", StatusRetired, "ev-restore")
	s3.AddLineageTombstone(entry.LineageTombstone{
		EvidenceIDs: []string{"ev-restore"},
		MarkedBy:    "hub_mark_wrong",
		MarkedAt:    "2026-12-01",
	})
	if n := s3.RemoveLineageTombstone("", []string{"ev-restore"}); n != 1 {
		t.Fatalf("untargeted evidence restore returned %d, want 1", n)
	}
	for _, ts := range s3.RejectedLineages {
		if slices.Contains(ts.EvidenceIDs, "ev-restore") {
			t.Fatalf("restored evidence ev-restore was re-injected into tombstone: %+v", ts)
		}
	}
	if !s3.IsRuleTombstoned(s3.Rules["lr-sole"]) {
		t.Fatalf("lr-sole lost rule-scoped tombstone protection: %+v", s3.RejectedLineages)
	}
}

func TestRollbackV06PreventsStaleUndoResurrectingAutoPromotedRule(t *testing.T) {
	s := NewState()
	s.Rules["lr-auto"] = &LedgerRule{
		ID: "lr-auto", Kind: KindRule, Scope: "global",
		Text: "Auto-promoted workflow rule", Status: StatusActive, Origin: OriginExtracted,
		ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-12-01",
		PromotionBasis: &PromotionBasis{Method: PromotionMethod1107Strict, ISOWeeks: 3},
		EvidenceIDs:    []string{"ev-auto-1"}, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-01",
	}
	op, ok := s.RetireRuleOperation("lr-auto", "ledger_retire", "2026-12-02", "retired")
	if !ok {
		t.Fatal("retire lr-auto failed")
	}
	s.RollbackV06()
	res, err := s.UndoRetirementOperation(op.ID, "2026-12-03T10:00:00Z")
	if err != nil {
		t.Fatalf("undo after RollbackV06: %v", err)
	}
	if len(res.RestoredRules) != 0 || len(res.Conflicts) != 1 {
		t.Fatalf("stale pre-rollback undo resurrected auto-promoted rule: %+v", res)
	}
	if s.Rules["lr-auto"].Status != StatusRetired {
		t.Fatalf("lr-auto should stay retired after RollbackV06 conflict: %+v", s.Rules["lr-auto"])
	}
}

func TestUndoSummaryAndOpCloneNoSnapshotAliasing(t *testing.T) {
	s := NewState()
	s.Rules["lr-alias"] = makeSynthRule("lr-alias", "Keep soil logs clean", StatusActive, "ev-alias")
	op, ok := s.RetireRuleOperation("lr-alias", "ledger_retire", "2026-12-05", "retired")
	if !ok {
		t.Fatal("retire failed")
	}
	op.Rules[0].RuleID = "mutated-rule"
	if stored, _ := s.FindRetirementOp(op.ID); stored.Rules[0].RuleID != "lr-alias" {
		t.Fatalf("mutating returned op aliased state: %+v", stored.Rules)
	}

	sum, err := s.UndoRetirementOperation(op.ID, "2026-12-05T11:00:00Z")
	if err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	sum.RestoredRules[0] = "mutated-summary"
	stored, _ := s.FindRetirementOp(op.ID)
	if stored.UndoResult == nil || stored.UndoResult.RestoredRules[0] != "lr-alias" {
		t.Fatalf("mutating returned UndoSummary aliased stored op.UndoResult: %+v", stored.UndoResult)
	}
}

func TestRetirementOpHistoryEvictionPreservesHalfUndoneOps(t *testing.T) {
	t.Run("half_undone_skipped_under_active_fallback", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-half"] = makeSynthRule("lr-half", "Half-undone rule awaiting portrait retry", StatusActive, "ev-half")
		opHalf, ok := s.RetireRuleOperationWithPortrait(
			"",
			"lr-half",
			"ledger_retire",
			"2026-12-08",
			"retired",
			[]ClaimOpRecord{{
				ClaimID:   "pc-half",
				Dimension: entry.PortraitDimGuardrails,
				LedgerRef: "lr-half",
				Before:    ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Half-undone rule awaiting portrait retry"},
				After:     ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Half-undone rule awaiting portrait retry"},
			}},
			[]entry.LineageTombstone{{LedgerRef: "lr-half", EvidenceIDs: []string{"ev-half"}, MarkedBy: "ledger_retire"}},
		)
		if !ok {
			t.Fatal("retire lr-half failed")
		}
		phase, err := s.BeginLedgerUndo(opHalf.ID, "2026-12-08T10:00:00Z")
		if err != nil || !phase.NeedsPortraitUndo {
			t.Fatalf("BeginLedgerUndo(opHalf) = (%+v, %v), want NeedsPortraitUndo=true", phase, err)
		}

		// Append MaxRetirementOps+20 not-yet-undone operations (zero fully-undone entries exist),
		// forcing fallback eviction past MaxRetirementOps.
		var appendedIDs []string
		for i := 0; i < MaxRetirementOps+20; i++ {
			rid := fmt.Sprintf("lr-fill-%04d", i)
			s.Rules[rid] = makeSynthRule(rid, fmt.Sprintf("Fill history rule %d", i), StatusActive, fmt.Sprintf("ev-fill-%04d", i))
			op, ok := s.RetireRuleOperation(rid, "ledger_retire", "2026-12-08", "retired")
			if !ok {
				t.Fatalf("retire %s failed", rid)
			}
			appendedIDs = append(appendedIDs, op.ID)
		}

		if len(s.RetirementOps) != MaxRetirementOps {
			t.Fatalf("RetirementOps len = %d, want %d", len(s.RetirementOps), MaxRetirementOps)
		}
		storedHalf, found := s.FindRetirementOp(opHalf.ID)
		if !found {
			t.Fatalf("half-undone op %s was evicted before FinalizePortraitUndo completed", opHalf.ID)
		}
		if storedHalf.LedgerUndoneAt == "" || storedHalf.UndoneAt != "" {
			t.Fatalf("stored half-undone op corrupted: %+v", storedHalf)
		}
		// The oldest not-yet-undone ops should have been evicted instead of opHalf.
		if _, exists := s.FindRetirementOp(appendedIDs[0]); exists {
			t.Fatalf("expected oldest non-undone op %s to be evicted ahead of half-undone op", appendedIDs[0])
		}
		// Phase 2/3 retry must succeed cleanly without ErrRetirementOpNotFound.
		resumePhase, err := s.BeginLedgerUndo(opHalf.ID, "2026-12-08T11:00:00Z")
		if err != nil || resumePhase.AlreadyUndone || !resumePhase.NeedsPortraitUndo {
			t.Fatalf("Phase 2 resume after overflow failed: phase=%+v err=%v", resumePhase, err)
		}
		finalSum, err := s.FinalizePortraitUndo(opHalf.ID, "2026-12-08T11:00:05Z", []string{"pc-half"}, nil)
		if err != nil || finalSum.AlreadyUndone || !slices.Equal(finalSum.RestoredClaims, []string{"pc-half"}) {
			t.Fatalf("FinalizePortraitUndo(opHalf) = (%+v, %v)", finalSum, err)
		}

		// Once finalized (UndoneAt != ""), opHalf becomes eligible for Priority 1 eviction on next append.
		s.Rules["lr-after-final"] = makeSynthRule("lr-after-final", "After finalize rule", StatusActive, "ev-after-final")
		if _, ok := s.RetireRuleOperation("lr-after-final", "ledger_retire", "2026-12-09", "retired"); !ok {
			t.Fatal("retire lr-after-final failed")
		}
		if _, stillThere := s.FindRetirementOp(opHalf.ID); stillThere {
			t.Fatalf("finalized op %s should be evicted under priority 1 once another op is appended", opHalf.ID)
		}
	})

	t.Run("all_half_undone_overflow_retains_all_and_newly_appended_op", func(t *testing.T) {
		s := NewState()
		halfIDs := make([]string, 0, MaxRetirementOps)
		for i := 0; i < MaxRetirementOps; i++ {
			rid := fmt.Sprintf("lr-allhalf-%04d", i)
			s.Rules[rid] = makeSynthRule(rid, fmt.Sprintf("All half-undone rule %d", i), StatusActive, fmt.Sprintf("ev-allhalf-%04d", i))
			op, ok := s.RetireRuleOperationWithPortrait(
				"",
				rid,
				"ledger_retire",
				"2026-12-08",
				"retired",
				[]ClaimOpRecord{{
					ClaimID:   fmt.Sprintf("pc-allhalf-%04d", i),
					LedgerRef: rid,
					Before:    ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "x"},
					After:     ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "x"},
				}},
				[]entry.LineageTombstone{{LedgerRef: rid, MarkedBy: "ledger_retire"}},
			)
			if !ok {
				t.Fatalf("retire %s failed", rid)
			}
			if _, err := s.BeginLedgerUndo(op.ID, "2026-12-08T10:00:00Z"); err != nil {
				t.Fatalf("BeginLedgerUndo(%s): %v", op.ID, err)
			}
			halfIDs = append(halfIDs, op.ID)
		}

		// Appending a new op while all MaxRetirementOps slots hold half-undone ops must preserve
		// both every half-undone op AND the newly appended op itself.
		s.Rules["lr-extra"] = makeSynthRule("lr-extra", "Extra new op", StatusActive, "ev-extra")
		extraOp, ok := s.RetireRuleOperation("lr-extra", "ledger_retire", "2026-12-09", "retired")
		if !ok {
			t.Fatal("retire lr-extra failed")
		}
		if _, found := s.FindRetirementOp(extraOp.ID); !found {
			t.Fatalf("newly appended op %s was immediately evicted", extraOp.ID)
		}
		for _, hid := range halfIDs {
			if _, found := s.FindRetirementOp(hid); !found {
				t.Fatalf("half-undone op %s was evicted during all-half-undone overflow", hid)
			}
		}

		// Finalize first two half-undone ops: finalizing must ONLY drain older fully-undone entries
		// (Priority 1) and must NEVER evict active not-yet-undone extraOp during overflow.
		if _, err := s.FinalizePortraitUndo(halfIDs[0], "2026-12-09T10:00:00Z", []string{"pc-allhalf-0000"}, nil); err != nil {
			t.Fatalf("finalize halfIDs[0]: %v", err)
		}
		if _, found := s.FindRetirementOp(extraOp.ID); !found {
			t.Fatalf("FinalizePortraitUndo(halfIDs[0]) mistakenly evicted active not-yet-undone op %s", extraOp.ID)
		}
		if resRepeat, err := s.UndoRetirementOperation(halfIDs[0], "2026-12-09T10:00:01Z"); err != nil || !resRepeat.AlreadyUndone {
			t.Fatalf("immediate repeat undo after finalize = (%+v, %v), want AlreadyUndone", resRepeat, err)
		}
		if _, err := s.FinalizePortraitUndo(halfIDs[1], "2026-12-09T10:00:02Z", []string{"pc-allhalf-0001"}, nil); err != nil {
			t.Fatalf("finalize halfIDs[1]: %v", err)
		}
		if _, found := s.FindRetirementOp(extraOp.ID); !found {
			t.Fatalf("FinalizePortraitUndo(halfIDs[1]) mistakenly evicted active not-yet-undone op %s", extraOp.ID)
		}
		if _, stillOld := s.FindRetirementOp(halfIDs[0]); stillOld {
			t.Fatalf("older finalized op %s should have been drained under Priority 1", halfIDs[0])
		}
		if len(s.RetirementOps) != MaxRetirementOps {
			t.Fatalf("overflow did not drain back to MaxRetirementOps after finalizing: len=%d want=%d", len(s.RetirementOps), MaxRetirementOps)
		}
	})

	t.Run("initial_ledger_only_undo_drains_overflow_without_evicting_active", func(t *testing.T) {
		s := NewState()
		halfIDs := make([]string, 0, MaxRetirementOps)
		for i := 0; i < MaxRetirementOps; i++ {
			rid := fmt.Sprintf("lr-ledonly-%04d", i)
			s.Rules[rid] = makeSynthRule(rid, fmt.Sprintf("Half op %d", i), StatusActive, fmt.Sprintf("ev-ledonly-%04d", i))
			op, ok := s.RetireRuleOperationWithPortrait(
				"", rid, "ledger_retire", "2026-12-08", "retired",
				[]ClaimOpRecord{{
					ClaimID: fmt.Sprintf("pc-ledonly-%04d", i), LedgerRef: rid,
					Before: ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "x"},
					After:  ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "x"},
				}},
				[]entry.LineageTombstone{{LedgerRef: rid, MarkedBy: "ledger_retire"}},
			)
			if !ok {
				t.Fatalf("retire %s failed", rid)
			}
			if _, err := s.BeginLedgerUndo(op.ID, "2026-12-08T10:00:00Z"); err != nil {
				t.Fatalf("BeginLedgerUndo(%s): %v", op.ID, err)
			}
			halfIDs = append(halfIDs, op.ID)
		}
		// Append ledger-only op -> len == MaxRetirementOps+1 (257).
		s.Rules["lr-extra-only"] = makeSynthRule("lr-extra-only", "Ledger-only extra op", StatusActive, "ev-extra-only")
		extraOnly, ok := s.RetireRuleOperation("lr-extra-only", "ledger_retire", "2026-12-09", "retired")
		if !ok {
			t.Fatal("retire lr-extra-only failed")
		}
		// Finalize halfIDs[0]: keep=halfIDs[0], allowActiveFallback=false -> len stays 257 with halfIDs[0] finalized.
		if _, err := s.FinalizePortraitUndo(halfIDs[0], "2026-12-09T10:00:00Z", []string{"pc-ledonly-0000"}, nil); err != nil {
			t.Fatalf("finalize halfIDs[0]: %v", err)
		}
		if len(s.RetirementOps) != MaxRetirementOps+1 {
			t.Fatalf("expected overflow len=%d before ledger-only undo, got %d", MaxRetirementOps+1, len(s.RetirementOps))
		}
		// Now initial ledger-only undo on extraOnly MUST drain older finalized halfIDs[0] back to MaxRetirementOps
		// while retaining extraOnly for immediate idempotent repeat undo.
		if _, err := s.UndoRetirementOperation(extraOnly.ID, "2026-12-09T10:00:01Z"); err != nil {
			t.Fatalf("initial ledger-only undo extraOnly: %v", err)
		}
		if len(s.RetirementOps) != MaxRetirementOps {
			t.Fatalf("initial ledger-only undo did not drain overflow: len=%d want=%d", len(s.RetirementOps), MaxRetirementOps)
		}
		if _, stillOld := s.FindRetirementOp(halfIDs[0]); stillOld {
			t.Fatalf("older finalized op %s should have been drained", halfIDs[0])
		}
		if rep, err := s.UndoRetirementOperation(extraOnly.ID, "2026-12-09T10:00:02Z"); err != nil || !rep.AlreadyUndone {
			t.Fatalf("repeat undo of extraOnly = (%+v, %v), want AlreadyUndone", rep, err)
		}
	})
}

func TestPendingPortraitRestoreLifecycleAndClearing(t *testing.T) {
	dir := t.TempDir()
	s := NewState()
	s.Rules["lr-win"] = makeSynthRule("lr-win", "Prefer morning misting", StatusActive, "ev-win")
	s.Rules["lr-lose"] = makeSynthRule("lr-lose", "Prefer evening misting", StatusActive, "ev-lose")

	// Conflict op where lr-win is winner (not retired) and lr-lose is loser (retired).
	opConf, err := s.RetireConflictOperation("lr-win", []string{"lr-lose"}, "conflict_retire", "2026-12-05", "conflict")
	if err != nil {
		t.Fatalf("RetireConflictOperation: %v", err)
	}
	// Retire lr-win later via its own op, plus simulate an isolated-hard portrait_reject op (no Rules/LedgerTombstones).
	opWin, ok := s.RetireRuleOperation("lr-win", "ledger_retire", "2026-12-06", "retired")
	if !ok {
		t.Fatal("retire lr-win failed")
	}
	s.RetirementOps = append(s.RetirementOps, RetirementOperation{
		ID:            "rop-isolated-hard-001",
		Kind:          RetireOpPortraitReject,
		TargetRuleID:  "lr-win",
		TargetClaimID: "pc-win",
		MarkedBy:      "portrait_reject",
		At:            "2026-12-05",
	})

	// Restore lr-win: AllowedOpIDs must include opWin, and MUST exclude opConf (where lr-win was winner)
	// and rop-isolated-hard-001 (isolated hard reject that never retired lr-win).
	info, ok := s.RestoreRetiredRule("lr-win", StatusHard, "user", "2026-12-07")
	if !ok {
		t.Fatal("RestoreRetiredRule(lr-win) failed")
	}
	s.SetPendingPortraitRestoreAt("lr-win", "2026-12-07T09:00:00.123456789+08:00")
	if !slices.Equal(info.AllowedOpIDs, []string{opWin.ID}) {
		t.Fatalf("AllowedOpIDs = %v, want [%s] (excluding winner op %s and isolated hard op)", info.AllowedOpIDs, opWin.ID, opConf.ID)
	}

	// Edit text while pending and round-trip through disk: PendingPortraitRestoreInfo must retain
	// the original RuleText, RestoredAt, and AllowedOpIDs.
	if !s.EditRuleText("lr-win", "Updated morning misting wording", "2026-12-07") {
		t.Fatal("EditRuleText(lr-win) failed")
	}
	if err := SaveState(dir, s); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	reloaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	pInfo, pending := reloaded.PendingPortraitRestoreInfo("lr-win")
	if !pending || pInfo.Text != "Prefer morning misting" || pInfo.RestoredAt != "2026-12-07T09:00:00.123456789+08:00" || !slices.Equal(pInfo.AllowedOpIDs, []string{opWin.ID}) {
		t.Fatalf("reloaded PendingPortraitRestoreInfo mismatch: pending=%v info=%+v", pending, pInfo)
	}

	// Confirmed-hard isolation in RetireByLineage (hub_mark_wrong) must clear PendingPortraitRestore.
	reloaded.RetireByLineage("lr-win", []string{"ev-win"}, "Prefer morning misting", "hub_mark_wrong", "2026-12-07", "wrong")
	if reloaded.Rules["lr-win"].Status != StatusHard {
		t.Fatalf("confirmed-hard rule should stay hard under hub_mark_wrong: %+v", reloaded.Rules["lr-win"])
	}
	if _, stillPending := reloaded.PendingPortraitRestoreInfo("lr-win"); stillPending {
		t.Fatal("RetireByLineage confirmed-hard isolation did not clear PendingPortraitRestore")
	}

	// Untargeted RetirePortraitLinkedOperation confirmed-hard isolation also clears PendingPortraitRestore.
	reloaded.Rules["lr-win"].PendingPortraitRestore = &PendingPortraitRestore{RestoredAt: "2026-12-07T09:00:00Z", AllowedOpIDs: []string{opWin.ID}}
	reloaded.RetirePortraitLinkedOperation("", "", []string{"ev-win"}, "Updated morning misting wording", "portrait_reject", "2026-12-07", "portrait_rejected", "c-1", "pc-win", nil, nil)
	if _, stillPending := reloaded.PendingPortraitRestoreInfo("lr-win"); stillPending {
		t.Fatal("untargeted RetirePortraitLinkedOperation confirmed-hard isolation did not clear PendingPortraitRestore")
	}

	// MergeRules clears PendingPortraitRestore on merged-away rule.
	reloaded.Rules["lr-drop"] = makeSynthRule("lr-drop", "Duplicate rule", StatusActive, "ev-drop")
	reloaded.Rules["lr-drop"].PendingPortraitRestore = &PendingPortraitRestore{RestoredAt: "2026-12-07T09:00:00Z"}
	reloaded.MergeRules("lr-win", []string{"lr-drop"}, "", "", "", nil, "2026-12-07")
	if reloaded.Rules["lr-drop"].PendingPortraitRestore != nil {
		t.Fatal("MergeRules did not clear PendingPortraitRestore on merged rule")
	}

	// ClearPortraitRestorePending clears pending state cleanly.
	reloaded.Rules["lr-win"].PendingPortraitRestore = &PendingPortraitRestore{RestoredAt: "2026-12-07T09:00:00Z"}
	if !reloaded.ClearPortraitRestorePending("lr-win") {
		t.Fatal("ClearPortraitRestorePending returned false")
	}
	if reloaded.ClearPortraitRestorePending("lr-win") {
		t.Fatal("second ClearPortraitRestorePending should return false")
	}
}

func TestUntargetedPortraitRejectScopesPerClaimMatchedLedgerRefs(t *testing.T) {
	dir := t.TempDir()
	s := NewState()
	s.Rules["lr-r1"] = makeSynthRule("lr-r1", "Water ferns only at noon", StatusActive, "ev-a")
	s.Rules["lr-r2"] = makeSynthRule("lr-r2", "Mist orchids only at midnight", StatusActive, "ev-b")

	claims := []ClaimOpRecord{
		{
			ClaimID:     "pc-target",
			EvidenceIDs: []string{"ev-target", "ev-a", "ev-b"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Combined greenhouse schedule"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Combined greenhouse schedule"},
		},
		{
			ClaimID:     "pc-only-r1",
			EvidenceIDs: []string{"ev-c1", "ev-a@chats/1@2026-12-01"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Fern watering cadence"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Fern watering cadence"},
		},
		{
			ClaimID:     "pc-only-r2",
			EvidenceIDs: []string{"ev-c2", "ev-b"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Orchid misting cadence"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Orchid misting cadence"},
		},
		{
			ClaimID: "pc-text-match-r2",
			Before:  ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Mist orchids only at midnight"},
			After:   ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Mist orchids only at midnight"},
		},
		{
			ClaimID: "pc-useredit-match-r2",
			Before:  ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Original phrasing", UserEditText: "Mist orchids only at midnight"},
			After:   ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Original phrasing", UserEditText: "Mist orchids only at midnight"},
		},
		{
			ClaimID:     "pc-unrelated-evidence",
			EvidenceIDs: []string{"ev-portrait-only"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Portrait-only reflection"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Portrait-only reflection"},
		},
		{
			ClaimID: "pc-legacy-no-evidence",
			Before:  ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Legacy caller claim without evidence"},
			After:   ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Legacy caller claim without evidence"},
		},
		{
			ClaimID:     "pc-explicit-other",
			LedgerRef:   "lr-other",
			EvidenceIDs: []string{"ev-a"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Explicitly linked to lr-other"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Explicitly linked to lr-other"},
		},
		{
			ClaimID:     "pc-dup-target-text",
			EvidenceIDs: []string{"ev-dup", "ev-a"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Combined greenhouse schedule"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Combined greenhouse schedule"},
		},
		{
			ClaimID:     "pc-raw-rule-id-in-ev",
			EvidenceIDs: []string{"lr-r2"},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Unrelated text with direct rule ref in EvidenceIDs"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Unrelated text with direct rule ref in EvidenceIDs"},
		},
		{
			ClaimID:     "pc-whitespace-ev",
			EvidenceIDs: []string{"", "   "},
			Before:      ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Whitespace-only evidence fallback"},
			After:       ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Whitespace-only evidence fallback"},
		},
	}

	op, isolated := s.RetirePortraitLinkedOperation(
		"rop-untargeted-scope",
		"",
		[]string{"ev-target", "ev-a", "ev-b"},
		"Combined greenhouse schedule",
		"portrait_reject",
		"2026-12-08",
		"portrait_rejected",
		"c-scope",
		"pc-target",
		claims,
		nil,
	)
	if isolated {
		t.Fatal("expected non-isolated untargeted retirement")
	}

	// Verify Clone deep-copies EvidenceIDs without aliasing internal state.
	cloned := op.Clone()
	if len(cloned.Claims[0].EvidenceIDs) == 0 {
		t.Fatal("expected EvidenceIDs on cloned target claim")
	}
	cloned.Claims[0].EvidenceIDs[0] = "mutated-id"
	if op.Claims[0].EvidenceIDs[0] == "mutated-id" {
		t.Fatal("ClaimOpRecord.Clone aliased EvidenceIDs slice")
	}

	// Verify disk round-trip preserves EvidenceIDs and scoped MatchedLedgerRefs.
	if err := SaveState(dir, s); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	reloaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	storedOp, ok := reloaded.FindRetirementOp(op.ID)
	if !ok {
		t.Fatalf("op %s not found after reload", op.ID)
	}
	byID := map[string]ClaimOpRecord{}
	for _, rec := range storedOp.Claims {
		byID[rec.ClaimID] = rec
	}

	check := func(id, wantRef string, wantMatched []string) {
		t.Helper()
		rec, exists := byID[id]
		if !exists {
			t.Fatalf("claim %s missing from stored op", id)
		}
		if rec.LedgerRef != wantRef || !slices.Equal(rec.MatchedLedgerRefs, wantMatched) {
			t.Fatalf("claim %s = (LedgerRef=%q, MatchedLedgerRefs=%v), want (%q, %v)",
				id, rec.LedgerRef, rec.MatchedLedgerRefs, wantRef, wantMatched)
		}
	}

	check("pc-target", "lr-r1", []string{"lr-r1", "lr-r2"})
	check("pc-only-r1", "lr-r1", []string{"lr-r1"})
	check("pc-only-r2", "lr-r2", []string{"lr-r2"})
	check("pc-text-match-r2", "lr-r2", []string{"lr-r2"})
	check("pc-useredit-match-r2", "lr-r2", []string{"lr-r2"})
	check("pc-unrelated-evidence", "", nil)
	check("pc-legacy-no-evidence", "lr-r1", []string{"lr-r1", "lr-r2"})
	check("pc-explicit-other", "lr-other", nil)
	check("pc-dup-target-text", "lr-r1", []string{"lr-r1", "lr-r2"})
	check("pc-raw-rule-id-in-ev", "lr-r2", []string{"lr-r2"})
	check("pc-whitespace-ev", "lr-r1", []string{"lr-r1", "lr-r2"})

	if !slices.Equal(byID["pc-target"].EvidenceIDs, []string{"ev-target", "ev-a", "ev-b"}) {
		t.Fatalf("persisted pc-target EvidenceIDs = %v", byID["pc-target"].EvidenceIDs)
	}
	if len(byID["pc-legacy-no-evidence"].EvidenceIDs) != 0 {
		t.Fatalf("legacy claim should preserve empty EvidenceIDs, got %v", byID["pc-legacy-no-evidence"].EvidenceIDs)
	}

	// Legacy direct caller omitting EvidenceIDs on TargetClaimID whose text equals only one of two
	// retired rules must still bind TargetClaimID to ALL matched retired rules.
	sLegacyTarget := NewState()
	sLegacyTarget.Rules["lr-r1"] = makeSynthRule("lr-r1", "Water ferns only at noon", StatusActive, "ev-a")
	sLegacyTarget.Rules["lr-r2"] = makeSynthRule("lr-r2", "Mist orchids only at midnight", StatusActive, "ev-b")
	opLegacyTarget, _ := sLegacyTarget.RetirePortraitLinkedOperation(
		"rop-legacy-target",
		"",
		[]string{"ev-a", "ev-b"},
		"Mist orchids only at midnight",
		"portrait_reject",
		"2026-12-08",
		"portrait_rejected",
		"c-legacy",
		"pc-target",
		[]ClaimOpRecord{{
			ClaimID: "pc-target",
			Before:  ClaimStateSnapshot{Status: entry.PortraitStatusConfirmed, Text: "Mist orchids only at midnight"},
			After:   ClaimStateSnapshot{Revision: 1, Status: entry.PortraitStatusRejected, Text: "Mist orchids only at midnight"},
		}},
		nil,
	)
	if len(opLegacyTarget.Claims) != 1 ||
		opLegacyTarget.Claims[0].LedgerRef != "lr-r1" ||
		!slices.Equal(opLegacyTarget.Claims[0].MatchedLedgerRefs, []string{"lr-r1", "lr-r2"}) {
		t.Fatalf("legacy TargetClaimID dropped retired rule: %+v", opLegacyTarget.Claims)
	}
}
