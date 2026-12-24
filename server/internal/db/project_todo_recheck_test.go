package db

// Regression tests of the store: rechecks under the locks, the handover export, the writer lease and a pool of one
// connection. Isolated throwaway databases and synthetic data only.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// ptOpenAt is ptOpen with the database's URL (for a second pool).
func ptOpenAt(t *testing.T, opts ...OpenOption) (*DB, string) {
	t.Helper()
	url := migratedDatabase(t, AllSets)
	d, err := Open(context.Background(), url, AllSets, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(testTodoState)
	d.SetProjectTodoNotesKey(ptKey)
	return d, url
}

// Verification and enable are bound to the adopted to-dos' project and visibility, the full seal and the preview.
func TestProjectTodoVerifyAndEnableRecheckUnderLock(t *testing.T) {
	d := ptOpen(t)
	d.SetProjectTodoNotesKey(ptKey)
	ctx := context.Background()
	s, _ := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptManager, "owner-synth")
	f := FreezeRecord{FSha: Sha256Hex([]byte("ledger")), Entries: map[string]FreezeEntry{
		"1": {Sha: Sha256Hex([]byte("e1")), State: "open"}, "3": {Sha: Sha256Hex([]byte("e3")), State: "resolved"}}, A: []int{1}, X: []int{}, O: []int{3}}
	sSha := ScopeSplitDigest(f.A, f.X, f.O)
	if _, err := d.FreezeProjectTodoScope(ctx, s.ID, f, sSha, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a, err := d.CreateProjectTodo(ctx, ProjectTodoCreate{SourceKey: "ledger-issue:1", Title: "one", Row: TodoRow{ID: "todo-v1", CreatedAt: now, UpdatedAt: now},
		Adopt: &ProjectTodoAdopt{ScopeID: s.ID, FSha: f.FSha, SSha: sSha, Actor: "o"}})
	if err != nil {
		t.Fatal(err)
	}
	ledger := map[string]LedgerEntryFacts{"1": {EntrySha: f.Entries["1"].Sha, Title: "one", Status: "open"}}
	seal := ptSeal([]string{a.EvidenceID}, 3)
	if _, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, ptSeal([]string{a.EvidenceID}, 2), ptVis(t, d, s.ID), "o"); !isCode(err, "seal_floor_mismatch") {
		t.Fatalf("seal floor: %v", err)
	}
	hidden := ptVis(t, d, s.ID)
	snap := hidden[a.Created.ID]
	snap.Shown = false
	hidden[a.Created.ID] = snap
	if _, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, hidden, "o"); !isCode(err, "adopted_hidden:ledger-issue:1") {
		t.Fatalf("hidden adopted to-do: %v", err)
	}
	if _, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, map[string]ProjectTodoSnap{}, "o"); !isCode(err, "snapshot_moved") {
		t.Fatalf("no snapshot: %v", err)
	}
	if _, err := d.EditTodo(ctx, a.Created.ID, TodoEdit{Project: str("proj-elsewhere")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, ptVis(t, d, s.ID), "o"); !isCode(err, "adopted_moved:ledger-issue:1") {
		t.Fatalf("moved adopted to-do: %v", err)
	}
	if _, err := d.EditTodo(ctx, a.Created.ID, TodoEdit{Project: str("proj-synth")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	v, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, ptVis(t, d, s.ID), "o")
	if err != nil || v.PreviewDigest == "" || v.SealSha != DigestOf(seal) {
		t.Fatalf("verify: %+v %v", v, err)
	}
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, v.Seq, Sha256Hex([]byte("r")), "o"); err != nil {
		t.Fatal(err)
	}
	other := seal
	other.LocatorTail = Sha256Hex([]byte("another locator"))
	if err := d.EnableProjectTodoScope(ctx, s.ID, ledger, f.FSha, other, ptVis(t, d, s.ID), "o"); !isCode(err, "seal_changed") {
		t.Fatalf("enable with another seal: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	if err := d.EnableProjectTodoScope(ctx, s.ID, ledger, f.FSha, seal, ptVis(t, d, s.ID), "o"); err != nil {
		t.Fatalf("enable: %v", err)
	}
}

// An approval names a recorded final export and its own snapshot's facts; a facts digest of a later state never pairs
// with an older export (export, edit, fresh facts, old export).
func TestProjectTodoApprovalBoundToExportSnapshot(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "title A")
	fin := ptStopped(t, f)
	if _, err := f.d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	e2 := ptE2(t, f)
	if _, err := f.d.EditTodo(ctx, c.Created.ID, TodoEdit{Title: str("title B")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var current string
	if err := ReadSnapshot(ctx, f.d, func(tx pgx.Tx) error {
		var err error
		current, err = factsDigestTx(ctx, tx, f.scope.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if current == e2.FactsDigest {
		t.Fatal("the edit did not move the facts")
	}
	ap := func(e2Digest, facts string) error {
		_, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 1, FinalizeDigest: fin.Digest, E2Digest: e2Digest, FactsDigest: facts,
			PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: Sha256Hex([]byte("plan"))}, "owner-synth")
		return err
	}
	if err := ap(e2.ExportDigest, current); !isCode(err, "approval_facts_not_e2") {
		t.Fatalf("old export with fresh facts: %v", err)
	}
	if err := ap(e2.ExportDigest, e2.FactsDigest); !isCode(err, "approval_facts_changed") {
		t.Fatalf("old export with its own facts after an edit: %v", err)
	}
	if err := ap(Sha256Hex([]byte("an E2 nobody recorded")), current); !isCode(err, "e2_unknown") {
		t.Fatalf("unrecorded export: %v", err)
	}
	e2b := ptE2(t, f)
	if err := ap(e2b.ExportDigest, e2b.FactsDigest); err != nil {
		t.Fatalf("fresh export: %v", err)
	}
}

// The handover export puts every key in exactly one class from one snapshot, and discloses content only for active
// entries (or an earlier export's active content as last_in_scope).
func TestProjectTodoHandoverExportFourClasses(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	notes := "synthetic notes"
	active := f.create(t, ptOpID(), 1, "active one").Created.ID
	moved := f.create(t, ptOpID(), 2, "moved two").Created.ID
	hidden := f.create(t, ptOpID(), 3, "hidden three").Created.ID
	retired := f.create(t, ptOpID(), 4, "retired four").Created.ID
	missing := f.create(t, ptOpID(), 5, "missing five").Created.ID
	if _, err := f.d.EditTodo(ctx, active, TodoEdit{Notes: &notes}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := f.d.DeleteTodo(ctx, retired); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.pool.Exec(ctx, `DELETE FROM todos WHERE id = $1`, missing); err != nil { // round the application: no evidence
		t.Fatal(err)
	}
	ptHandoverReady(t, f) // stop, round 1, integrity settled: the first export needs them
	e1, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, e1.ExportDigest, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.EditTodo(ctx, moved, TodoEdit{Project: str("proj-elsewhere")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	vis := ptVis(t, f.d, f.scope.ID)
	s := vis[hidden]
	s.Shown = false
	vis[hidden] = s
	e2, err := f.d.ExportHandover(ctx, f.scope.ID, "E2", vis, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]HandoverEntry{}
	for _, e := range e2.Entries {
		by[e.TodoID+e.InstanceID] = e
		by[e.Key] = e
	}
	if e := by["ledger-issue:1"]; e.Class != "active" || e.Title == nil || *e.Title != "active one" || e.NotesFull == nil || *e.NotesFull != notes || e.Status != "open" {
		t.Fatalf("active: %+v", e)
	}
	if e := by["ledger-issue:2"]; e.Class != "moved_or_hidden" || e.Title != nil || e.Status != "" || e.LastInScope == nil ||
		e.LastInScope.ExportID != e1.ExportID || e.LastInScope.Title != "moved two" {
		t.Fatalf("moved: %+v", e)
	}
	if e := by["ledger-issue:3"]; e.Class != "moved_or_hidden" || e.Title != nil || e.Status != "" {
		t.Fatalf("hidden: %+v", e)
	}
	if e := by["ledger-issue:4"]; e.Class != "retired" || e.Flag != "retired_restricted" || e.Title != nil || e.Status != "" || e.Events != nil || e.LastInScope != nil {
		t.Fatalf("retired: %+v", e)
	}
	if e := by["ledger-issue:5"]; e.Class != "missing_evidence" || e.Title != nil || e.Status != "" {
		t.Fatalf("missing: %+v", e)
	}
	if len(e2.Entries) != 5 || e2.FactsDigest == "" || e2.ExportDigest == "" || e2.Integrity == nil {
		t.Fatalf("export: %d entries %+v", len(e2.Entries), e2)
	}
	// A memory snapshot that is not the row: no mixed export.
	stale := ptVis(t, f.d, f.scope.ID)
	st := stale[active]
	st.Fields = Sha256Hex([]byte("stale"))
	stale[active] = st
	if _, err := f.d.ExportHandover(ctx, f.scope.ID, "E2", stale, "owner-synth"); !isCode(err, "snapshot_moved") {
		t.Fatalf("stale snapshot: %v", err)
	}
	// The stop-proof export carries no current content, project or close state.
	ex, err := f.d.ExportProjectTodoScope(ctx, f.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ex.Members {
		for _, k := range []string{"status", "current_project", "title", "notes"} {
			if _, ok := m[k]; ok {
				t.Fatalf("stop-proof export member has %s: %v", k, m)
			}
		}
	}
	for _, e := range ex.Events {
		for _, k := range []string{"title_snapshot", "status_at_close", "deleted_at", "project"} {
			if _, ok := e[k]; ok {
				t.Fatalf("stop-proof export event has %s: %v", k, e)
			}
		}
	}
}

// An early-exit refusal is written only when the key maps to the request's to-do and instance, the envelope generation
// is current, and the target is live, in the project and shown; otherwise a target error, no terminal.
func TestProjectTodoAdjudicationRechecksTarget(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	inst := c.Op.Result["instance_ref"].(string)
	now := time.Now().UTC()
	if err := f.d.CreateTodo(ctx, TodoRow{ID: "todo-elsewhere", Title: "another project's", Project: "proj-other", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	op := ptOpID()
	rej := ProjectTodoOp{BindingID: f.writer.BindingID, OpID: op, ScopeID: f.scope.ID, Identity: Sha256Hex([]byte("identity-" + op)), Type: "update",
		SourceKey: "ledger-issue:11", Outcome: "blocked_by_policy", Result: map[string]any{"code": "blocked_by_policy"}}
	in := AdjudicateInput{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, Route: RouteUpdate, TodoID: "todo-elsewhere",
		InstanceID: inst, Generation: f.gen(t), Snap: f.snap(t, "todo-elsewhere"), Reject: rej}
	decided, _, attempt, target, err := f.d.AdjudicateOp(ctx, in)
	if err != nil || decided != nil || attempt != nil || target == nil || target.Code != "source_mismatch" {
		t.Fatalf("other project's to-do: %v %v %v %v", decided, attempt, target, err)
	}
	in.TodoID, in.Snap, in.InstanceID = c.Created.ID, f.snap(t, c.Created.ID), "pti_0000000000000000"
	if _, _, _, target, _ := f.d.AdjudicateOp(ctx, in); target == nil || target.Code != "source_mismatch" {
		t.Fatalf("another instance: %v", target)
	}
	in.InstanceID, in.Generation = inst, 1
	if _, _, attempt, _, _ := f.d.AdjudicateOp(ctx, in); attempt == nil || attempt.Code != "stale_generation" {
		t.Fatalf("stale envelope: %v", attempt)
	}
	in.Generation = f.gen(t)
	in.Snap.Shown = false
	if _, _, _, target, _ := f.d.AdjudicateOp(ctx, in); target == nil || target.Code != "source_key_unavailable" {
		t.Fatalf("hidden target: %v", target)
	}
	if n := f.count(t, `SELECT count(*) FROM project_todo_ops WHERE op_id = $1`, op); n != 0 {
		t.Fatalf("a refused adjudication wrote %d terminal(s)", n)
	}
	in.Snap.Shown = true
	if decided, _, _, target, err := f.d.AdjudicateOp(ctx, in); err != nil || target != nil || decided == nil {
		t.Fatalf("supported refusal: %v %v %v", decided, target, err)
	}
}

// A replay is decided against the visible, snapshot-bound target and carries no current content; a list is bound to the
// snapshots of all members.
func TestProjectTodoReplayAndListsBoundToVisibility(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	id := c.Created.ID
	replay := func(snap ProjectTodoSnap) ProjectTodoCreateResult {
		t.Helper()
		now := time.Now().UTC()
		r, err := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
			Generation: f.gen(t), SourceKey: "ledger-issue:11", OriginRef: Sha256Hex([]byte("biz-11")), Title: "eleven",
			Row: TodoRow{ID: "todo-x-" + ptOpID()[30:], CreatedAt: now, UpdatedAt: now}, SnapTodoID: id, Snap: snap})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	hidden := f.snap(t, id)
	hidden.Shown = false
	if r := replay(hidden); r.Op == nil || r.Op.Outcome != "source_key_unavailable" {
		t.Fatalf("hidden replay: %+v", r.Op)
	}
	stale := f.snap(t, id)
	stale.Fields = Sha256Hex([]byte("stale"))
	if r := replay(stale); !r.Moved || r.Op != nil {
		t.Fatalf("stale replay: %+v", r)
	}
	r := replay(f.snap(t, id))
	if r.Op == nil || r.Op.Outcome != "replayed" {
		t.Fatalf("replay: %+v", r.Op)
	}
	if _, ok := r.Op.Result["status"]; ok {
		t.Fatalf("a replay terminal carries current content: %v", r.Op.Result)
	}
	c2 := f.create(t, ptOpID(), 12, "twelve")
	vis := ptVis(t, f.d, f.scope.ID)
	res, err := f.d.ScopeMembers(ctx, f.reader, f.reader.BindingID, ptManager, RouteList, vis)
	if err != nil || res.Moved || len(res.Members) != 2 {
		t.Fatalf("list: %+v %v", res, err)
	}
	h := vis[c2.Created.ID]
	h.Shown = false
	vis[c2.Created.ID] = h
	if res, _ = f.d.ScopeMembers(ctx, f.reader, f.reader.BindingID, ptManager, RouteList, vis); res.Moved || len(res.Members) != 1 || res.Members[0].TodoID != id {
		t.Fatalf("hidden member listed: %+v", res)
	}
	h.Fields = Sha256Hex([]byte("stale"))
	vis[c2.Created.ID] = h
	if res, _ = f.d.ScopeMembers(ctx, f.reader, f.reader.BindingID, ptManager, RouteList, vis); !res.Moved || len(res.Members) != 0 {
		t.Fatalf("stale member: %+v", res)
	}
}

// A real writer-lease handover. In enforce mode the stale holder's integration write rolls back whole
// (writer_lease_lost); in observe mode it lands and is counted (a known limit of observe mode).
func TestProjectTodoWriterLeaseHandover(t *testing.T) {
	ctx := context.Background()
	d1, url := ptOpenAt(t)
	f := ptDeliveringOn(t, d1)
	d2, err := Open(ctx, url, AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d2.Close)
	l1, err := d1.AcquireManagerWriterLease(ctx, "mgr-synth-1", 5*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("lease 1: %v", err)
	}
	d1.SetWriterLease(l1)
	d1.SetWriterFenceMode(WriterFenceModeEnforce)
	live := f.create(t, ptOpID(), 21, "under the live lease")
	if live.Op == nil || live.Op.Outcome != "created" {
		t.Fatalf("live lease create: %+v", live)
	}
	liveInst := live.Op.Result["instance_ref"].(string)
	l2, err := d2.TakeoverManagerWriterLease(ctx, "mgr-synth-2", 5*time.Second)
	if err != nil || l2 == nil || l2.Epoch <= l1.Epoch {
		t.Fatalf("takeover: %+v %v", l2, err)
	}
	before := f.count(t, `SELECT count(*) FROM todos`)
	ops := f.count(t, `SELECT count(*) FROM project_todo_ops`)
	now := time.Now().UTC()
	_, err = d1.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
		Generation: f.gen(t), SourceKey: "ledger-issue:22", OriginRef: Sha256Hex([]byte("biz-22")), Title: "stale holder",
		Row: TodoRow{ID: "todo-stale-holder", CreatedAt: now, UpdatedAt: now}})
	if !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale holder in enforce: %v", err)
	}
	if f.count(t, `SELECT count(*) FROM todos`) != before || f.count(t, `SELECT count(*) FROM project_todo_ops`) != ops ||
		f.count(t, `SELECT count(*) FROM project_todo_key_gates WHERE source_key = 'ledger-issue:22'`) != 0 {
		t.Fatal("the fenced write left rows")
	}
	// Observe mode: the integration fence only counts the stale epoch, but the mainline matter projection inside
	// CreateTodoTx fences strictly in every mode, so a stale holder's create still rolls back whole.
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	_, err = d1.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
		Generation: f.gen(t), SourceKey: "ledger-issue:23", OriginRef: Sha256Hex([]byte("biz-23")), Title: "observe",
		Row: TodoRow{ID: "todo-observe", CreatedAt: now, UpdatedAt: now}})
	if !errors.Is(err, ErrWriterLeaseLost) || f.count(t, `SELECT count(*) FROM todos`) != before {
		t.Fatalf("stale holder create in observe: %v", err)
	}
	// A title-only update by the stale holder in observe mode is that known limit: it lands (counted), and op identity
	// plus base_version keep it from repeating or overwriting a newer version.
	var u ProjectTodoUpdateResult
	u, err = d1.UpdateProjectTodo(ctx, ProjectTodoUpdate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
		Generation: f.gen(t), TodoID: live.Created.ID, SourceKey: "ledger-issue:21", InstanceID: liveInst, BaseVersion: 1,
		Set: ProjectTodoSet{Title: str("stale title")}, Snap: f.snap(t, live.Created.ID)}, TodoEdit{Title: str("stale title")}, time.Now().UTC())
	t.Logf("stale holder title update in observe mode: op=%+v err=%v (the known limit of observe mode)", u.Op, err)
	if err == nil && u.Op != nil && u.Op.Outcome == "updated" {
		// it landed: a second stale write with the same base_version is a version conflict, never an overwrite
		u2, _ := d1.UpdateProjectTodo(ctx, ProjectTodoUpdate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
			Generation: f.gen(t), TodoID: live.Created.ID, SourceKey: "ledger-issue:21", InstanceID: liveInst, BaseVersion: 1,
			Set: ProjectTodoSet{Title: str("again")}, Snap: f.snap(t, live.Created.ID)}, TodoEdit{Title: str("again")}, time.Now().UTC())
		if u2.Reject == nil || u2.Reject.Outcome != "version_conflict" {
			t.Fatalf("second stale write: %+v", u2)
		}
	}
}

// Every integration transaction works on a pool of one connection (no re-entrant acquire, no self-lock).
func TestProjectTodoSingleConnectionPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	d1, url := ptOpenAt(t)
	f0 := ptDeliveringOn(t, d1)
	one, err := Open(ctx, url, AllSets, WithMaxConns(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	one.UseTodoState(testTodoState)
	one.SetProjectTodoNotesKey(ptKey)
	f := ptFixture{d: one, scope: f0.scope, writer: f0.writer, reader: f0.reader}
	c := f.create(t, ptOpID(), 31, "one connection")
	inst := c.Op.Result["instance_ref"].(string)
	if u := f.update(t, ptOpID(), c.Created.ID, inst, 1, ProjectTodoSet{Title: str("still one")}); u.Op == nil || u.Op.Outcome != "updated" {
		t.Fatalf("update: %+v", u)
	}
	if rv, err := one.ReturnVerify(ctx, RVInput{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, Route: RouteGet,
		TodoID: c.Created.ID, Snap: f.snap(t, c.Created.ID)}); err != nil || rv.Fields == nil {
		t.Fatalf("return verify: %+v %v", rv, err)
	}
	if q, err := one.QueryProjectTodoOp(ctx, f.writer, f.writer.BindingID, ptManager, ptOpID(), Sha256Hex([]byte("x"))); err != nil || q.Outcome != "absent" {
		t.Fatalf("op query: %+v %v", q, err)
	}
	if res, err := one.ScopeMembers(ctx, f.reader, f.reader.BindingID, ptManager, RouteList, ptVis(t, one, f.scope.ID)); err != nil || len(res.Members) != 1 {
		t.Fatalf("members: %+v %v", res, err)
	}
	ptHandoverReady(t, f)
	if _, err := one.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, one, f.scope.ID), "owner-synth"); err != nil {
		t.Fatalf("export: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("a single connection deadlocked")
	}
}
