package tododir

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestMatchesSupervisorDirection(t *testing.T) {
	leaders := []string{"lead1", "lead2", "dir_outside"}
	cases := []struct {
		name                           string
		sup, dir, origin, self, closed string
		want                           bool
	}{
		{"supervisor_wins_matching", "lead2", "lead1", "main1", "lead2", "lead2", true},
		{"supervisor_wins_non_matching", "lead2", "lead1", "main1", "lead1", "lead1", false},
		{"current_label_belongs_to_lead", "", "lead1", "lead2", "lead1", "lead1", true},
		{"current_label_excludes_opener", "", "lead1", "lead2", "lead2", "lead2", false},
		{"outside_direction_label_is_nobodys_backlog", "", "dir_outside", "lead1", "lead1", "lead1", false},
		{"ended_direction_falls_back_to_opener", "", "ended1", "lead1", "lead1", "lead1", true},
		{"ended_direction_closedDir_match", "", "ended1", "main1", "lead1", "ended1", true},
		{"unlabelled_falls_back_to_opener", "", "", "lead1", "lead1", "lead1", true},
		{"unlabelled_other_opener", "", "", "main1", "lead1", "lead1", false},
	}
	for _, tc := range cases {
		if got := MatchesSupervisorDirection(tc.sup, tc.dir, tc.origin, tc.self, tc.closed, leaders); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCheckDirectionLabelAndPhrases(t *testing.T) {
	leaders := []string{"lead1", "lead2"}
	isLeader := func(id string) bool { return slices.Contains(leaders, id) }
	isMain := func(id string) bool { return id == "conv1" }
	describe := func(id string) string {
		return ConversationPhrase(id, isMain(id), isLeader(id), strings.HasPrefix(id, "tl:"))
	}

	if err := CheckDirectionLabel("", isLeader); err != nil {
		t.Fatalf("empty label refused: %v", err)
	}
	if err := CheckDirectionLabel("lead1", isLeader); err != nil {
		t.Fatalf("current leader refused: %v", err)
	}
	if err := CheckDirectionLabel("ghost", isLeader); err == nil || !strings.Contains(err.Error(), `direction_id "ghost" is not a current direction`) {
		t.Fatalf("unknown label error = %v", err)
	}
	if got := HolderPhrase("conv1", "lead1", "lead2", isLeader, describe); got != "The main conversation (conv1)" {
		t.Fatalf("holder with supervisor = %q", got)
	}
	if got := HolderPhrase("", "lead1", "conv1", isLeader, describe); got != "The direction lead lead1" {
		t.Fatalf("holder with current label = %q", got)
	}
	if got := HolderPhrase("", "ended1", "lead2", isLeader, describe); got != "The direction lead lead2" {
		t.Fatalf("holder with ended label = %q", got)
	}
	if got := HolderPhrase("", "", "", isLeader, describe); got != "The owner" {
		t.Fatalf("holder owner = %q", got)
	}
	if err := TaskTodoRefusal("todo_1", "The direction lead lead1"); !strings.Contains(err.Error(), "transfer_supervision") || strings.Contains(err.Error(), "leave todo_id out") {
		t.Fatalf("task refusal = %v", err)
	}
	if !CompleteCrossSession("lead1", "conv1", "conv1") || CompleteCrossSession("lead1", "conv1", "lead1") {
		t.Fatal("CompleteCrossSession supervisor mismatch")
	}
	if !CompleteCrossSession("", "conv1", "lead1") || CompleteCrossSession("", "", "lead1") {
		t.Fatal("CompleteCrossSession origin mismatch")
	}
}

func TestPlanSupervisionMoveAndOwnershipNotes(t *testing.T) {
	leaders := []string{"lead1", "lead2", "dir_outside"}
	isMain := func(id string) bool { return id == "conv1" }
	isLeader := func(id string) bool { return slices.Contains(leaders, id) }
	isOutside := func(id string) bool { return id == "dir_outside" }
	describe := func(id string) string { return ConversationPhrase(id, isMain(id), isLeader(id), false) }
	checkTarget := func(id string) error {
		if isOutside(id) {
			return errors.New("outside direction has no conversation")
		}
		return nil
	}
	strPtr := func(s string) *string { return &s }

	supervised := NewTodoRef("t1", "Ship fix", "conv1", "lead1", "", "conv1", true, false)
	if plan, err := PlanSupervisionMove("conv1", "conv1", supervised, nil, isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "lead1" || plan.RequireSupervisor() != "" {
		t.Fatalf("main move to current label: %+v %v", plan, err)
	}
	if plan, err := PlanSupervisionMove("conv1", "conv1", supervised, strPtr(""), isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "" {
		t.Fatalf("main already supervising hand-back should be no-op: %+v %v", plan, err)
	}
	ledByLead1 := NewTodoRef("t2", "Lead fix", "lead1", "lead1", "", "lead1", true, false)
	if plan, err := PlanSupervisionMove("lead1", "conv1", ledByLead1, strPtr("lead2"), isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "lead2" || plan.RequireSupervisor() != "lead1" {
		t.Fatalf("lead move own task: %+v %v", plan, err)
	}
	if _, err := PlanSupervisionMove("lead1", "conv1", supervised, strPtr("lead1"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "only the main conversation or the owner can move it") {
		t.Fatalf("lead stealing main task: %v", err)
	}
	if _, err := PlanSupervisionMove("lead2", "conv1", ledByLead1, strPtr("lead2"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "only that supervisor, the main conversation, or the owner can move it") {
		t.Fatalf("lead stealing other lead task: %v", err)
	}
	if _, err := PlanSupervisionMove("side1", "conv1", supervised, strPtr("lead1"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "only the main conversation or a supervisor transfers supervision") {
		t.Fatalf("side conversation transfer: %v", err)
	}
	ownerTodo := NewTodoRef("t3", "Personal", "", "lead1", "", "", true, false)
	if _, err := PlanSupervisionMove("conv1", "conv1", ownerTodo, strPtr("lead1"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "is the owner's own: it stays theirs") {
		t.Fatalf("owner todo transfer: %v", err)
	}
	legacyEmptyOrigin := NewTodoRef("t3_legacy", "Legacy task", "", "lead1", "lead1", "lead1", true, false)
	if plan, err := PlanSupervisionMove("lead1", "conv1", legacyEmptyOrigin, nil, isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "lead1" || plan.RequireSupervisor() != "lead1" {
		t.Fatalf("legacy empty-origin self-repair: %+v %v", plan, err)
	}
	if plan, err := PlanSupervisionMove("lead1", "conv1", legacyEmptyOrigin, strPtr("lead2"), isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "lead2" || plan.RequireSupervisor() != "lead1" {
		t.Fatalf("legacy empty-origin lead transfer: %+v %v", plan, err)
	}
	if plan, err := PlanSupervisionMove("conv1", "conv1", legacyEmptyOrigin, strPtr("lead2"), isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "lead2" || plan.RequireSupervisor() != "" {
		t.Fatalf("legacy empty-origin main transfer: %+v %v", plan, err)
	}
	if _, err := PlanSupervisionMove("lead2", "conv1", legacyEmptyOrigin, strPtr("lead2"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "only that supervisor, the main conversation, or the owner can move it") {
		t.Fatalf("unrelated lead stealing legacy empty-origin task: %v", err)
	}
	if _, err := PlanSupervisionMove("conv1", "conv1", supervised, strPtr("dir_outside"), isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "outside direction") {
		t.Fatalf("outside direction target: %v", err)
	}
	noLabel := NewTodoRef("t4", "Unlabelled", "conv1", "", "", "conv1", true, false)
	if _, err := PlanSupervisionMove("conv1", "conv1", noLabel, nil, isMain, isLeader, describe, checkTarget); err == nil || !strings.Contains(err.Error(), "is filed under no direction") {
		t.Fatalf("no label transfer: %v", err)
	}
	unsupervised := NewTodoRef("t5", "Backlog", "lead2", "lead1", "", "", false, false)
	if plan, err := PlanSupervisionMove("conv1", "conv1", unsupervised, strPtr("lead1"), isMain, isLeader, describe, checkTarget); err != nil || plan.Target() != "" {
		t.Fatalf("unsupervised transfer should be no-op: %+v %v", plan, err)
	}

	notes := OwnershipNotes(NewTodoRef("t1", "Ship", "conv1", "lead1", "conv1", "conv1", true, false), false, false, isLeader, isOutside, describe)
	if len(notes) != 2 || !strings.Contains(notes[0], "transfer_supervision=true") || !strings.Contains(notes[1], `conversation_id=""`) {
		t.Fatalf("label-only + room notes = %v", notes)
	}
	outNotes := OwnershipNotes(NewTodoRef("t1", "Ship", "conv1", "dir_outside", "", "conv1", true, false), false, false, isLeader, isOutside, describe)
	if len(outNotes) != 1 || !strings.Contains(outNotes[0], "outside direction") {
		t.Fatalf("outside direction notes = %v", outNotes)
	}
	noLedgerNotes := OwnershipNotes(unsupervised, true, false, isLeader, isOutside, describe)
	if len(noLedgerNotes) != 1 || !strings.Contains(noLedgerNotes[0], "has no supervision ledger, so there was none to transfer") {
		t.Fatalf("no-ledger notes = %v", noLedgerNotes)
	}
	clearedNotes := OwnershipNotes(NewTodoRef("t5", "Backlog", "lead2", "", "", "", false, false), false, false, isLeader, isOutside, describe)
	if len(clearedNotes) != 1 || !strings.Contains(clearedNotes[0], "the direction lead lead2 by the conversation that opened it") {
		t.Fatalf("cleared label notes = %v", clearedNotes)
	}
}

func TestToolArgHelpers(t *testing.T) {
	if got, err := ResolveToolConversationID(" self ", "conv1"); err != nil || got != "conv1" {
		t.Fatalf("resolve self: %q %v", got, err)
	}
	if _, err := ResolveToolConversationID("self", ""); err == nil {
		t.Fatal("expected error resolving self without caller")
	}
	if v, set, err := OptionalText(nil, "notes"); err != nil || set || v != "" {
		t.Fatalf("nil optional: %q %v %v", v, set, err)
	}
	if v, set, err := OptionalText(json.RawMessage("null"), "notes"); err != nil || !set || v != "" {
		t.Fatalf("null optional: %q %v %v", v, set, err)
	}
	if _, _, err := OptionalText(json.RawMessage("123"), "notes"); err == nil {
		t.Fatal("expected error on non-string optional")
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	parseErr := func(string, time.Time, *time.Location) (time.Time, error) { return time.Time{}, errors.New("bad") }
	dueAt, dueDate, set, err := ParseToolDue("2026-12-10", now, time.UTC, "2006-01-02", parseErr)
	if err != nil || !set || dueAt != nil || dueDate == nil || dueDate.Format("2006-01-02") != "2026-12-10" {
		t.Fatalf("parse day due: %v %v %v %v", dueAt, dueDate, set, err)
	}
	if _, _, err := ParseToolRemind("2026-12-07T09:00", now, time.UTC, "2006-01-02", "2006-01-02 Mon 15:04", parseErr); err == nil {
		t.Fatal("expected past reminder error")
	}
	if got := FormatDue(nil, "2026-12-10", now.Add(time.Hour), true, false, false, time.UTC, "2006-01-02", "2006-01-02 Mon 15:04",
		func(time.Time) string { return "1h ago" }, func(time.Time) string { return "in 1h" }); !strings.Contains(got, "the whole day") || !strings.Contains(got, "in 1h") {
		t.Fatalf("format due = %q", got)
	}
}

func TestCompareByDueAndFormatLine(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	if CompareByDue(false, true, time.Time{}, time.Time{}, false, false, "", "", t0, t0) >= 0 {
		t.Fatal("open item must sort before done item")
	}
	if CompareByDue(false, false, t0, time.Time{}, true, false, "", "", t0, t0) >= 0 {
		t.Fatal("item with due date must sort before item without due date")
	}
	if CompareByDue(false, false, time.Time{}, time.Time{}, false, false, "high", "low", t0, t0) >= 0 {
		t.Fatal("high priority must sort before low priority")
	}
	remind := t0.Add(time.Hour)
	line := FormatLine(NewLineInput(
		"todo_1", "Ship patch", "high", "core", false, false, false, true,
		"", " · due soon", "", &remind, true, 2, true, "person", "Alex", "conv1",
		"external", "vendor", true, "ci", "run_1", "running",
	), time.UTC, "2006-01-02 Mon 15:04", func(s string, _ int) string { return s })
	for _, want := range []string{`todo_1 "Ship patch" [open, high priority, task]`, "project core", "(pushed)", "2 agent(s) on it", "responsible person: Alex", "conv conv1", "waiting(external): vendor", "external run ci/run_1 running"} {
		if !strings.Contains(line, want) {
			t.Fatalf("FormatLine %q missing %q", line, want)
		}
	}
}

func TestClaimPromotedDirectionIDs(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	endedAt := t0.Add(30 * time.Minute)
	promotedAt := t0.Add(time.Hour)

	candidates := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "", "side", t0, t0),
		NewClaimCandidate("t_sup_child", "t_sup", "main", "", "", "", t0.Add(time.Minute), t0.Add(time.Minute)),
		NewClaimCandidate("t_sup_child_other_sup", "t_sup", "side", "", "", "main", t0.Add(time.Minute), t0.Add(time.Minute)),
		NewClaimCandidate("t_unsup_origin", "", "side", "", "", "", t0.Add(5*time.Minute), t0.Add(5*time.Minute)),
		NewClaimCandidate("t_unsup_conv", "", "main", "side", "", "", t0.Add(6*time.Minute), t0.Add(6*time.Minute)),
		NewClaimCandidate("t_unsup_conv_moved", "", "side", "other", "", "", t0.Add(7*time.Minute), t0.Add(7*time.Minute)),
		NewClaimCandidate("t_handed_back", "", "side", "", "", "main", t0.Add(8*time.Minute), t0.Add(8*time.Minute)),
		NewClaimCandidate("t_other_dir", "", "side", "", "lead_other", "side", t0.Add(9*time.Minute), t0.Add(9*time.Minute)),
		NewClaimCandidate("t_after_end", "", "side", "", "", "", endedAt.Add(time.Minute), endedAt.Add(time.Minute)),
		NewClaimCandidate("t_after_end_child", "t_after_end", "main", "", "", "", endedAt.Add(2*time.Minute), endedAt.Add(2*time.Minute)),
		NewClaimCandidate("t_cleared_after_promo", "", "side", "", "", "side", t0, promotedAt.Add(time.Minute)),
		NewClaimCandidate("t_created_after_promo", "", "side", "", "", "side", promotedAt.Add(time.Minute), promotedAt.Add(time.Minute)),
	}

	// First-time promotion claims all owned unassigned tasks and their unassigned descendants,
	// while skipping main-supervised tasks, other-direction tasks, and tasks moved to another conversation.
	gotFirst := ClaimPromotedDirectionIDs("side", candidates, 0, 0)
	wantFirst := []string{"t_after_end", "t_after_end_child", "t_cleared_after_promo", "t_created_after_promo", "t_sup", "t_sup_child", "t_unsup_conv", "t_unsup_origin"}
	if !slices.Equal(gotFirst, wantFirst) {
		t.Fatalf("first promotion = %v, want %v", gotFirst, wantFirst)
	}

	// Reopening an ended direction skips pre-end unsupervised tasks (and pre-end unsupervised children) whose labels
	// were cleared on end, claims post-end tasks + their children, and never reclaims tasks handed back to main.
	gotReopen := ClaimPromotedDirectionIDs("side", candidates, endedAt.UnixNano(), 0)
	wantReopen := []string{"t_after_end", "t_after_end_child", "t_cleared_after_promo", "t_created_after_promo", "t_sup"}
	if !slices.Equal(gotReopen, wantReopen) {
		t.Fatalf("reopen promotion = %v, want %v", gotReopen, wantReopen)
	}

	// Startup reconciliation for an already-promoted direction only claims tasks created before promotion
	// and not edited after promotion, preserving explicit post-promotion direction_id clears.
	gotReconcile := ClaimPromotedDirectionIDs("side", candidates, 0, promotedAt.UnixNano())
	wantReconcile := []string{"t_after_end", "t_after_end_child", "t_sup", "t_sup_child", "t_unsup_conv", "t_unsup_origin"}
	if !slices.Equal(gotReconcile, wantReconcile) {
		t.Fatalf("startup reconcile = %v, want %v", gotReconcile, wantReconcile)
	}

	// Startup reconciliation on a reopened direction preserves both fences: pre-end cleared unsupervised tasks stay
	// unassigned even though CreatedAt < promotedAt && UpdatedAt <= promotedAt.
	gotReopenReconcile := ClaimPromotedDirectionIDs("side", candidates, endedAt.UnixNano(), promotedAt.UnixNano())
	wantReopenReconcile := []string{"t_after_end", "t_after_end_child", "t_sup"}
	if !slices.Equal(gotReopenReconcile, wantReopenReconcile) {
		t.Fatalf("reopen startup reconcile = %v, want %v", gotReopenReconcile, wantReopenReconcile)
	}
}

func TestCanClaimPromotedDirectionRevalidatesLiveState(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	endedAt := t0.Add(30 * time.Minute)
	promotedAt := t0.Add(time.Hour)

	base := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "", "side", t0, t0),
		NewClaimCandidate("t_child", "t_sup", "main", "", "", "", t0.Add(time.Minute), t0.Add(time.Minute)),
		NewClaimCandidate("t_unsup_pre", "", "side", "", "", "", t0.Add(5*time.Minute), t0.Add(5*time.Minute)),
		NewClaimCandidate("t_unsup_post", "", "side", "", "", "", endedAt.Add(time.Minute), endedAt.Add(time.Minute)),
	}

	if !CanClaimPromotedDirection("side", "t_sup", base, 0, promotedAt.UnixNano()) {
		t.Fatal("expected eligible supervised task to pass revalidation")
	}
	if !CanClaimPromotedDirection("side", "t_child", base, 0, promotedAt.UnixNano()) {
		t.Fatal("expected eligible child task to pass revalidation")
	}

	// Parent already claimed earlier in the pass keeps its child eligible, unless child was moved to another supervisor.
	parentClaimed := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "side", "side", t0, promotedAt.Add(time.Second)),
		NewClaimCandidate("t_child", "t_sup", "main", "", "", "", t0.Add(time.Minute), t0.Add(time.Minute)),
	}
	if !CanClaimPromotedDirection("side", "t_child", parentClaimed, 0, promotedAt.UnixNano()) {
		t.Fatal("child of already-claimed parent should stay eligible")
	}

	// Concurrent transfer to main leaves direction_id empty but changes supervisor: revalidation must reject both task and child.
	transferredToMain := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "", "main", t0, t0),
		NewClaimCandidate("t_child", "t_sup", "main", "", "", "", t0.Add(time.Minute), t0.Add(time.Minute)),
	}
	if CanClaimPromotedDirection("side", "t_sup", transferredToMain, 0, 0) {
		t.Fatal("task concurrently transferred to main must fail revalidation")
	}
	if CanClaimPromotedDirection("side", "t_child", transferredToMain, 0, 0) {
		t.Fatal("child whose parent was transferred to main must fail revalidation")
	}

	// Child concurrently supervised by main fails even when parent is claimed by side.
	childMovedToMain := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "side", "side", t0, t0),
		NewClaimCandidate("t_child", "t_sup", "main", "", "", "main", t0.Add(time.Minute), t0.Add(time.Minute)),
	}
	if CanClaimPromotedDirection("side", "t_child", childMovedToMain, 0, 0) {
		t.Fatal("child concurrently supervised by main must fail revalidation")
	}

	// Startup backfill revalidation rejects a task concurrently edited after promotedAt (e.g. manual clear).
	editedAfterPromo := []ClaimCandidate{
		NewClaimCandidate("t_sup", "", "side", "", "", "side", t0, promotedAt.Add(time.Second)),
	}
	if CanClaimPromotedDirection("side", "t_sup", editedAfterPromo, 0, promotedAt.UnixNano()) {
		t.Fatal("task updated after promotedAt must fail backfill revalidation")
	}

	// Reopen fence rejects pre-end unsupervised task while allowing post-end unsupervised task.
	if CanClaimPromotedDirection("side", "t_unsup_pre", base, endedAt.UnixNano(), promotedAt.UnixNano()) {
		t.Fatal("pre-end unsupervised task must fail reopen backfill revalidation")
	}
	if !CanClaimPromotedDirection("side", "t_unsup_post", base, endedAt.UnixNano(), promotedAt.UnixNano()) {
		t.Fatal("post-end unsupervised task should pass reopen backfill revalidation")
	}
}

func TestCreatedItemTypeNeedsLastingEvidence(t *testing.T) {
	for _, tc := range []struct{ chosen, origin, planID, want string }{
		{"", "", "", ""}, {"", "chat", "", db.ItemTypeTask}, {"", "", "plan", db.ItemTypeTask}, {"", "chat", "plan", db.ItemTypeTask},
		{db.ItemTypePersonal, "chat", "plan", db.ItemTypePersonal}, {db.ItemTypeTask, "", "", db.ItemTypeTask},
	} {
		if got := CreatedItemType(tc.chosen, tc.origin, tc.planID); got != tc.want {
			t.Errorf("CreatedItemType(%q, %q, %q) = %q, want %q", tc.chosen, tc.origin, tc.planID, got, tc.want)
		}
	}
}
