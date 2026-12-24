package db

// Regression tests of the handover: retired notes, the final export bound to its round and decisions, and recovery that
// locks before it reads. Isolated throwaway databases and synthetic data only.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// ptHandoverReady stops f's scope, registers round 1 and settles integrity (projections scheduled, every manual
// follow-up decided): what the first export needs.
func ptHandoverReady(t *testing.T, f ptFixture) Finalization {
	t.Helper()
	ctx := context.Background()
	fin := ptStopped(t, f)
	if _, err := f.d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	items, err := f.d.ProjectTodoIntegrity(ctx, f.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if err := f.d.DecideProjectTodoIntegrity(ctx, f.scope.ID, it.Item, "no_action", "", "owner-synth"); err != nil {
			t.Fatal(err)
		}
	}
	return fin
}

// An entry active in the first export and deleted before the final one is retired there with no notes anywhere in its
// serialization (nor in the stored export body), flagged unrecoverable.
func TestProjectTodoRetiredEntryDisclosesNoNotes(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	const notes = "retired synthetic notes must not leak"
	c := f.create(t, ptOpID(), 7, "seven")
	if _, err := f.d.EditTodo(ctx, c.Created.ID, TodoEdit{Notes: str(notes)}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	ptHandoverReady(t, f)
	e1, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(e1); !strings.Contains(string(raw), notes) {
		t.Fatal("precondition: the first export shows the active entry's notes")
	}
	if err := f.d.DeleteTodo(ctx, c.Created.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, e1.ExportDigest, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	e2, err := f.d.ExportHandover(ctx, f.scope.ID, "E2", ptVis(t, f.d, f.scope.ID), "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(e2)
	if strings.Contains(string(raw), notes) {
		t.Fatalf("DEFECT: the final export discloses a retired entry's notes: %s", raw)
	}
	var stored string
	if err := f.d.pool.QueryRow(ctx, `SELECT body::text FROM project_todo_handover_exports WHERE export_id = $1`, e2.ExportID).Scan(&stored); err != nil || strings.Contains(stored, notes) {
		t.Fatalf("stored final export body: %v %v", strings.Contains(stored, notes), err)
	}
	e := e2.Entries[0]
	if e.Class != "retired" || e.Flag != "retired_restricted" || e.LastInScope == nil || e.LastInScope.Notes != nil || !e.LastInScope.NotesUnrecoverable ||
		e.LastInScope.Title != "seven" {
		t.Fatalf("retired entry: %+v %+v", e, e.LastInScope)
	}
}

// The first export only once the round is registered and integrity settled, the final one only once stopped; it is
// bound to the round it was taken at, so after a round 2 with no to-do edits the old one is refused and a new one
// approves.
func TestProjectTodoFinalExportBoundToRound(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	f.create(t, ptOpID(), 11, "eleven")
	if _, err := f.d.StopProjectTodoScope(ctx, f.scope.ID, "owner-synth", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "o"); !isCode(err, "not_finalized") {
		t.Fatalf("first export before finalization: %v", err)
	}
	fd1 := Sha256Hex([]byte("finalize-1-2"))
	fin1 := Finalization{Round: 1, Attempt: 2, Digest: fd1, PrevSha: FinalizeGenesis(f.scope.Digest), AttemptID: AttemptID(f.scope.Digest, 1, 2, fd1)}
	if r, err := f.d.RegisterFinalization(ctx, f.scope.ID, fin1, "p"); err != nil || r.Outcome != "registered" {
		t.Fatalf("round 1: %+v %v", r, err)
	}
	if _, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "o"); !isCode(err, "integrity_open") {
		t.Fatalf("first export with a pending projection: %v", err)
	}
	if _, err := f.d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	e1, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "o")
	if err != nil || e1.FinalizeRound != 1 || e1.FinalizeDigest != fd1 || e1.DecisionsDigest == "" {
		t.Fatalf("first export: %+v %v", e1, err)
	}
	if _, err := f.d.ExportHandover(ctx, f.scope.ID, "E2", ptVis(t, f.d, f.scope.ID), "o"); !isCode(err, "phase_not_stopped") {
		t.Fatalf("final export while stopping: %v", err)
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, e1.ExportDigest, "o"); err != nil {
		t.Fatal(err)
	}
	old := ptE2(t, f)
	// A late plugin success: round 2 is registered, no to-do changes, so the facts digest is the same.
	fd2 := Sha256Hex([]byte("finalize-2-1"))
	if r, err := f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fd2, PrevSha: fd1,
		AttemptID: AttemptID(f.scope.Digest, 2, 1, fd2)}, "p"); err != nil || r.Outcome != "registered" {
		t.Fatalf("round 2: %+v %v", r, err)
	}
	ap := func(e2 *HandoverExport) error {
		_, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 2, FinalizeDigest: fd2, E2Digest: e2.ExportDigest, FactsDigest: e2.FactsDigest,
			PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: Sha256Hex([]byte("plan"))}, "owner-synth")
		return err
	}
	if err := ap(old); !isCode(err, "e2_round_stale") {
		t.Fatalf("DEFECT: the round-1 export approved round 2: %v", err)
	}
	fresh := ptE2(t, f)
	if fresh.FactsDigest != old.FactsDigest || fresh.FinalizeRound != 2 {
		t.Fatalf("fresh export: %+v", fresh)
	}
	if err := ap(fresh); err != nil {
		t.Fatalf("fresh export: %v", err)
	}
}

// A decision recorded after the final export (its decisions digest moves) refuses that export.
func TestProjectTodoFinalExportBoundToDecisions(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	fin := ptHandoverReady(t, f)
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "o"); err != nil {
		t.Fatal(err)
	}
	e2 := ptE2(t, f)
	if err := f.d.DecideProjectTodoIntegrity(ctx, f.scope.ID, "followup:"+c.Op.BindingID+"/x#task_outcome", "other", "late", "o"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 1, FinalizeDigest: fin.Digest, E2Digest: e2.ExportDigest, FactsDigest: e2.FactsDigest,
		PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: Sha256Hex([]byte("plan"))}, "o"); !isCode(err, "e2_decisions_stale") {
		t.Fatalf("final export after a later decision: %v", err)
	}
}

// Round 1, a final export, round 2 from late plugin evidence only (no to-do edits), then an approval of round 2 naming
// the round-1 export must be refused.
func TestProjectTodoOldExportAcrossRounds(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	f.create(t, ptOpID(), 11, "eleven")
	fin := ptHandoverReady(t, f)
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "o"); err != nil {
		t.Fatal(err)
	}
	old := ptE2(t, f)
	fd2 := Sha256Hex([]byte("finalize-2-1"))
	if r, err := f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fd2, PrevSha: fin.Digest,
		AttemptID: AttemptID(f.scope.Digest, 2, 1, fd2)}, "p"); err != nil || r.Outcome != "registered" {
		t.Fatalf("round 2: %+v %v", r, err)
	}
	if _, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 2, FinalizeDigest: fd2, E2Digest: old.ExportDigest, FactsDigest: old.FactsDigest,
		PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: Sha256Hex([]byte("plan"))}, "o"); err == nil {
		t.Fatal("DEFECT: a round-1 export was approved for round 2")
	}
}

// Release rechecks, under the scope lock, that the integrity decisions are still the ones the approved export recorded.
// Approve with a manual item decided, the owner changes that decision, the old release is refused; re-export,
// re-approve, release succeeds.
func TestProjectTodoReleaseRechecksDecisions(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	inst := c.Op.Result["instance_ref"].(string)
	if u := f.update(t, ptOpID(), c.Created.ID, inst, 1, ProjectTodoSet{Status: str("done")}); u.Op == nil || !u.Completed {
		t.Fatalf("done: %+v", u)
	}
	if _, err := f.d.ManualPendingFollowups(ctx); err != nil { // as a restart would: the follow-ups are manual items
		t.Fatal(err)
	}
	fin := ptHandoverReady(t, f) // decides every manual item no_action
	items, _ := f.d.ProjectTodoIntegrity(ctx, f.scope.ID)
	if len(items) == 0 {
		t.Fatal("precondition: manual items to decide")
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "o"); err != nil {
		t.Fatal(err)
	}
	approve := func(k int64, prev string) Approval {
		t.Helper()
		e2 := ptE2(t, f)
		a, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: k, R: 1, FinalizeDigest: fin.Digest, E2Digest: e2.ExportDigest,
			FactsDigest: e2.FactsDigest, PrevApproval: prev, PlanDigest: Sha256Hex([]byte("plan"))}, "owner-synth")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a1 := approve(1, ApprovalGenesis(f.scope.Digest))
	epoch, err := f.d.AcquireReleaseOwnership(ctx, f.scope.ID, "catchup-synth")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.DecideProjectTodoIntegrity(ctx, f.scope.ID, items[0].Item, "done_by_hand", "owner corrected", "owner-synth"); err != nil {
		t.Fatal(err)
	}
	rr := ReleaseRequest{Owner: "catchup-synth", Epoch: epoch, IntentSha: Sha256Hex([]byte("intent-1")), ApprovalDigest: a1.Digest, Round: 1,
		FinalizeDigest: fin.Digest, HostChecksSha: Sha256Hex([]byte("host"))}
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); !isCode(err, "e2_decisions_stale") {
		t.Fatalf("DEFECT: release with decisions changed after the approved export: %v", err)
	}
	if s, _ := f.d.ProjectTodoScopeByID(ctx, f.scope.ID); s.Phase != "stopped" {
		t.Fatalf("phase after refused release: %s", s.Phase)
	}
	a2 := approve(2, a1.Digest)
	rr.ApprovalDigest, rr.IntentSha = a2.Digest, Sha256Hex([]byte("intent-2"))
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); err != nil {
		t.Fatalf("release after re-export and re-approval: %v", err)
	}
}
