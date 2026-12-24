package db

// Version tracking without any cooperation of the writer (project_todo_track.go): direct SQL stands for every writer
// that goes round this program, an older release included. Isolated throwaway databases and synthetic data only.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func (f ptFixture) sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if tag, err := f.d.pool.Exec(context.Background(), q, args...); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("%s: %v %v", q, tag, err)
	}
}

// read is a get: the current fields and version, or the target error's code.
func (f ptFixture) read(t *testing.T, id string) (int64, string) {
	t.Helper()
	var snap ProjectTodoSnap
	if _, err := f.d.GetTodo(context.Background(), id); err == nil {
		snap = f.snap(t, id)
	}
	r, err := f.d.ReturnVerify(context.Background(), RVInput{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager,
		Route: RouteGet, TodoID: id, Snap: snap})
	if err != nil || r.RouteErr != nil || r.Moved {
		t.Fatalf("read %s: %+v %v", id, r, err)
	}
	if r.TargetErr != nil {
		return 0, r.TargetErr.Code
	}
	return r.Fields.Revision, ""
}

func (f ptFixture) lastEvent(t *testing.T, id string) (kind, via string, rev int64, evidence bool) {
	t.Helper()
	if err := f.d.pool.QueryRow(context.Background(), `SELECT kind, coalesce(deleted_via, ''), revision, title_snapshot IS NOT NULL
		FROM todo_instance_events WHERE todo_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&kind, &via, &rev, &evidence); err != nil {
		t.Fatal(err)
	}
	return
}

func TestProjectTodoDirectWritesMoveTheVersion(t *testing.T) {
	f := ptDelivering(t)
	c := f.create(t, ptOpID(), 21, "twenty-one")
	id, inst := c.Created.ID, c.Op.Result["instance_ref"].(string)
	want := int64(1)
	for _, w := range []struct{ set, kind string }{
		{`title = 'direct'`, "revised"}, {`notes = 'direct notes'`, "revised"}, {`done_at = now()`, "revised"},
		{`done_at = NULL`, "revised"}, {`start_error = 'direct failure'`, "revised"}, {`start_error = ''`, "revised"},
		{`part_of = 'todo-parent'`, "revised"}, {`part_of = ''`, "revised"}, {`after_ids = ARRAY['todo-x']`, "revised"}, {`after_ids = '{}'`, "revised"},
	} {
		f.sql(t, `UPDATE todos SET `+w.set+` WHERE id = $1`, id)
		want++
		if got, code := f.read(t, id); got != want || code != "" {
			t.Fatalf("after %s: version %d (%s), want %d", w.set, got, code, want)
		}
		if kind, _, rev, _ := f.lastEvent(t, id); kind != w.kind || rev != want {
			t.Fatalf("after %s: event %s at %d", w.set, kind, rev)
		}
	}
	f.sql(t, `UPDATE todos SET priority = 'high', updated_at = now() WHERE id = $1`, id) // not tracked
	if got, _ := f.read(t, id); got != want {
		t.Fatalf("an untracked field moved the version to %d", got)
	}
	f.sql(t, `UPDATE todos SET project = 'proj-elsewhere' WHERE id = $1`, id)
	if _, code := f.read(t, id); code != "source_key_unavailable" {
		t.Fatalf("moved out: %q", code)
	}
	if kind, _, _, _ := f.lastEvent(t, id); kind != "moved" {
		t.Fatalf("move event: %s", kind)
	}
	f.sql(t, `UPDATE todos SET project = 'proj-synth' WHERE id = $1`, id)
	want += 2
	if got, _ := f.read(t, id); got != want {
		t.Fatalf("moved back: version %d, want %d", got, want)
	}
	// The client's version is from before a direct write: refused, the direct write stays, and the recorded refusal
	// carries the version a reread returns.
	f.sql(t, `UPDATE todos SET title = 'direct again' WHERE id = $1`, id)
	op := ptOpID()
	in := ProjectTodoUpdate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: op, Generation: f.gen(t), TodoID: id,
		SourceKey: "ledger-issue:21", InstanceID: inst, BaseVersion: want, Set: ProjectTodoSet{Title: str("stale client")}, Snap: f.snap(t, id)}
	res, err := f.d.UpdateProjectTodo(context.Background(), in, TodoEdit{Title: in.Set.Title}, time.Now().UTC())
	if err != nil || res.Reject == nil || res.Reject.Outcome != "version_conflict" {
		t.Fatalf("stale update: %+v %v", res, err)
	}
	decided, _, attempt, target, err := f.d.AdjudicateOp(context.Background(), AdjudicateInput{Principal: f.writer, PathBinding: f.writer.BindingID,
		Manager: ptManager, Route: RouteUpdate, TodoID: id, InstanceID: inst, Generation: in.Generation, Snap: in.Snap, Reject: *res.Reject})
	if err != nil || attempt != nil || target != nil || decided == nil || decided.Result["current_version"] != want+1 {
		t.Fatalf("adjudication: %+v %v %v %v", decided, attempt, target, err)
	}
	if got, _ := f.read(t, id); got != want+1 {
		t.Fatalf("version after the refusal %d, want %d", got, want+1)
	}
	if r, _ := f.d.GetTodo(context.Background(), id); r.Title != "direct again" {
		t.Fatalf("overwritten: %q", r.Title)
	}
	if u := f.update(t, ptOpID(), id, inst, want+1, ProjectTodoSet{Title: str("fresh client")}); u.Op == nil || u.Op.Outcome != "updated" || u.Op.Result["result_version"] != want+2 {
		t.Fatalf("fresh update: %+v", u)
	}
}

// A change undone before anyone looks is not seen, and needs not be: the client's view is the current content.
func TestProjectTodoDirectChangeUndone(t *testing.T) {
	f := ptDelivering(t)
	c := f.create(t, ptOpID(), 22, "A")
	id, inst := c.Created.ID, c.Op.Result["instance_ref"].(string)
	f.sql(t, `UPDATE todos SET title = 'B' WHERE id = $1`, id)
	f.sql(t, `UPDATE todos SET title = 'A' WHERE id = $1`, id)
	if u := f.update(t, ptOpID(), id, inst, 1, ProjectTodoSet{Title: str("C")}); u.Op == nil || u.Op.Outcome != "updated" || u.Op.Result["result_version"] != int64(2) {
		t.Fatalf("after A-B-A: %+v", u)
	}
	// Seen in between, both changes count.
	f.sql(t, `UPDATE todos SET title = 'B' WHERE id = $1`, id)
	if got, _ := f.read(t, id); got != 3 {
		t.Fatalf("B: %d", got)
	}
	f.sql(t, `UPDATE todos SET title = 'C' WHERE id = $1`, id)
	if got, _ := f.read(t, id); got != 4 {
		t.Fatalf("back to C: %d", got)
	}
}

func TestProjectTodoDirectDelete(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 23, "gone")
	id, inst := c.Created.ID, c.Op.Result["instance_ref"].(string)
	f.sql(t, `DELETE FROM todos WHERE id = $1`, id)
	// An update finds no row to lock: retired, and recorded.
	res, err := f.d.UpdateProjectTodo(ctx, ProjectTodoUpdate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
		Generation: f.gen(t), TodoID: id, SourceKey: "ledger-issue:23", InstanceID: inst, BaseVersion: 1, Set: ProjectTodoSet{Title: str("x")}}, TodoEdit{Title: str("x")}, time.Now().UTC())
	if err != nil || res.Target == nil || res.Target.Code != "source_key_retired" {
		t.Fatalf("update: %+v %v", res, err)
	}
	if kind, via, rev, evidence := f.lastEvent(t, id); kind != "closed" || via != deletedUnseen || rev != 1 || evidence {
		t.Fatalf("event %s %s %d %v", kind, via, rev, evidence)
	}
	if n := f.count(t, `SELECT count(*) FROM project_todo_instances WHERE todo_id = $1 AND closed AND tracked_digest IS NULL`, id); n != 1 {
		t.Fatal("not closed")
	}
	// The number is retired for good: the same key, or its business identity under another key, makes nothing.
	if r := f.create(t, ptOpID(), 23, "gone"); r.Created != nil || r.Op == nil || r.Op.Outcome != "source_key_retired" {
		t.Fatalf("recreate: %+v", r.Op)
	}
	// A key whose row is gone and nobody noticed: the replay itself finds it.
	f.create(t, ptOpID(), 24, "gone too")
	f.sql(t, `DELETE FROM todos WHERE title = 'gone too'`)
	if r := f.create(t, ptOpID(), 24, "gone too"); r.Created != nil || r.Op == nil || r.Op.Outcome != "source_key_retired" {
		t.Fatalf("replay on a missing row: %+v", r)
	}
	// Its business identity under another key.
	f.create(t, ptOpID(), 25, "third")
	f.sql(t, `DELETE FROM todos WHERE title = 'third'`)
	now := time.Now().UTC()
	r, err := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, OpID: ptOpID(),
		Generation: f.gen(t), SourceKey: "ledger-issue:26", OriginRef: Sha256Hex([]byte("biz-25")), Title: "third", Row: TodoRow{ID: "todo-synth-26", CreatedAt: now, UpdatedAt: now}})
	if err != nil || r.Created != nil || r.Op.Outcome != "origin_ref_retired" {
		t.Fatalf("same identity, another key: %+v %v", r.Op, err)
	}
	// The export says so without calling it done.
	ptHandoverReady(t, f)
	e1, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range e1.Entries {
		if e.Class != "missing_evidence" || e.Status != "" || e.Title != nil {
			t.Fatalf("export entry %+v", e)
		}
	}
}

func TestProjectTodoSameIDAgain(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	remake := func(id, title string) {
		t.Helper()
		now := time.Now().UTC()
		if err := f.d.CreateTodo(ctx, TodoRow{ID: id, Title: title, Project: "proj-synth", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	// Deleted and made again round the application, content and all: another to-do.
	a := f.create(t, ptOpID(), 27, "same").Created.ID
	f.sql(t, `DELETE FROM todos WHERE id = $1`, a)
	remake(a, "same")
	if _, code := f.read(t, a); code != "source_key_retired" {
		t.Fatalf("a remade row: %q", code)
	}
	if kind, via, _, evidence := f.lastEvent(t, a); kind != "closed" || via != deletedReplaced || evidence {
		t.Fatalf("event %s %s %v", kind, via, evidence)
	}
	// Deleted here, then made again: closed with evidence, and stays closed.
	b := f.create(t, ptOpID(), 28, "here").Created.ID
	if err := f.d.DeleteTodo(ctx, b); err != nil {
		t.Fatal(err)
	}
	remake(b, "here")
	if _, code := f.read(t, b); code != "source_key_retired" {
		t.Fatalf("remade after a delete: %q", code)
	}
	if kind, via, _, evidence := f.lastEvent(t, b); kind != "closed" || via != deletedHere || !evidence {
		t.Fatalf("event %s %s %v", kind, via, evidence)
	}
	// Deleting the remade row is nobody's close.
	n := f.count(t, `SELECT count(*) FROM todo_instance_events`)
	if err := f.d.DeleteTodo(ctx, b); err != nil {
		t.Fatal(err)
	}
	if f.count(t, `SELECT count(*) FROM todo_instance_events`) != n {
		t.Fatal("an event for a to-do that is not the integration's")
	}
}

// A write round the application lands under a held claim. Nothing it changes is released over: resume and close go
// through and record it, and every next step refuses.
func TestCatchupClaimDirectWriteIsFound(t *testing.T) {
	for _, write := range []string{`UPDATE todos SET title = 'direct' WHERE id = $1`, `DELETE FROM todos WHERE id = $1`} {
		c := ptClaimReady(t)
		ctx := context.Background()
		cl, err := c.open(t, claimOwner, c.epoch)
		if err != nil {
			t.Fatal(err)
		}
		c.sql(t, write, c.todoID)
		epoch, err := c.d.AcquireReleaseOwnership(ctx, c.scope.ID, "taker-synth")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-synth", epoch); err != nil {
			t.Fatalf("resume must stay possible: %v", err)
		}
		if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-synth", epoch, "completed"); err != nil {
			t.Fatalf("close must stay possible: %v", err)
		}
		if n := c.count(t, `SELECT count(*) FROM project_todo_audit WHERE kind = 'catchup_claim' AND detail->>'approval_stale' = 'approval_facts_changed'
			AND detail->>'event' IN ('resume', 'close')`); n != 2 {
			t.Fatalf("recorded %d times", n)
		}
		if _, err := c.open(t, "taker-synth", epoch); !isCode(err, "approval_facts_changed") {
			t.Fatalf("next open: %v", err)
		}
		if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, ReleaseRequest{Owner: "taker-synth", Epoch: epoch, IntentSha: Sha256Hex([]byte("i")),
			ApprovalDigest: c.ap.Digest, Round: 1, FinalizeDigest: c.fin.Digest, HostChecksSha: Sha256Hex([]byte("h"))}); !isCode(err, "approval_facts_changed") {
			t.Fatalf("release: %v", err)
		}
		if reason, err := c.d.ApprovalStatus(ctx, c.scope.ID, c.ap.Digest); err != nil || reason != "approval_facts_changed" {
			t.Fatalf("approval status %q %v", reason, err)
		}
	}
}

// Without a claim, a direct write between the export, the approval and the release is found by whichever comes next.
func TestProjectTodoDirectWriteStopsApprovalAndRelease(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	rel := ReleaseRequest{Owner: claimOwner, Epoch: c.epoch, IntentSha: Sha256Hex([]byte("i")), ApprovalDigest: c.ap.Digest, Round: 1,
		FinalizeDigest: c.fin.Digest, HostChecksSha: Sha256Hex([]byte("h"))}
	e2 := ptE2(t, c.ptFixture)
	c.sql(t, `UPDATE todos SET title = 'direct' WHERE id = $1`, c.todoID)
	next := Approval{K: 2, R: 1, FinalizeDigest: c.fin.Digest, E2Digest: e2.ExportDigest, FactsDigest: e2.FactsDigest, PrevApproval: c.ap.Digest, PlanDigest: c.plan}
	if _, err := c.d.RegisterApproval(ctx, c.scope.ID, next, "o"); !isCode(err, "approval_facts_changed") {
		t.Fatalf("approval on a stale export: %v", err)
	}
	if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rel); !isCode(err, "approval_facts_changed") {
		t.Fatalf("release: %v", err)
	}
	e2 = ptE2(t, c.ptFixture)
	if e2.Entries[0].Title == nil || *e2.Entries[0].Title != "direct" || e2.Entries[0].Revision != 2 {
		t.Fatalf("export after the write: %+v", e2.Entries[0])
	}
	next.E2Digest, next.FactsDigest = e2.ExportDigest, e2.FactsDigest
	a, err := c.d.RegisterApproval(ctx, c.scope.ID, next, "o")
	if err != nil {
		t.Fatal(err)
	}
	// From the checks to the commit the rows are held: a direct write waits too.
	w, err := c.d.OpenCatchupWindow(ctx, c.scope.ID, claimOwner, c.epoch, CatchupWrite, a.Digest, c.plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.d.pool.Exec(ctx, `WITH t AS (SELECT set_config('lock_timeout', '200ms', true)) UPDATE todos SET title = 'late' FROM t WHERE id = $1`, c.todoID); err == nil || !strings.Contains(err.Error(), "lock timeout") {
		t.Fatalf("a direct write went through the window: %v", err)
	}
	_ = w.Close(ctx)
	rel.ApprovalDigest = a.Digest
	if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rel); err != nil {
		t.Fatalf("release on current facts: %v", err)
	}
}

// Readers that find the same change at once record it once.
func TestProjectTodoSyncIsSerialized(t *testing.T) {
	f := ptDelivering(t)
	id := f.create(t, ptOpID(), 29, "one").Created.ID
	f.create(t, ptOpID(), 30, "two")
	f.sql(t, `UPDATE todos SET notes = 'direct'`)
	snap := f.snap(t, id)
	vis := ptVis(t, f.d, f.scope.ID)
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := range 24 {
		wg.Go(func() {
			if i%2 == 0 {
				r, err := f.d.ReturnVerify(context.Background(), RVInput{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, Route: RouteGet, TodoID: id, Snap: snap})
				if err == nil && (r.Fields == nil || r.Fields.Revision != 2) {
					err = errors.New("read a version of neither state")
				}
				errs <- err
				return
			}
			r, err := f.d.ScopeMembers(context.Background(), f.reader, f.reader.BindingID, ptManager, RouteList, vis)
			if err == nil && (len(r.Members) != 2 || r.Members[0].Version != 2 || r.Members[1].Version != 2) {
				err = errors.New("listed a version of neither state")
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM todo_instance_events WHERE kind = 'revised'`); n != 2 {
		t.Fatalf("%d events for two changes", n)
	}
}

// The export reads one snapshot: a row that changes between it and the row's lock makes it retry, never mix.
func TestHandoverExportRacedByADirectWrite(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	hold, err := c.d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := hold.Exec(ctx, `UPDATE todos SET title = 'racing' WHERE id = $1`, c.todoID); err != nil {
		t.Fatal(err)
	}
	vis := ptVis(t, c.d, c.scope.ID)
	done := make(chan error, 1)
	go func() {
		_, err := c.d.ExportHandover(ctx, c.scope.ID, "E2", vis, "o")
		done <- err
	}()
	waitForPGBackendLock(t, c.d, ctx, "", done)
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !isCode(err, "snapshot_moved") {
		t.Fatalf("raced export: %v", err)
	}
	if e := ptE2(t, c.ptFixture); *e.Entries[0].Title != "racing" || e.Entries[0].Revision != 2 {
		t.Fatalf("retried export: %+v", e.Entries[0])
	}
}

// The digest covers the notes: it is in no export and no event, goes with the close, and is the same in every session.
func TestProjectTodoTrackedDigestStaysPrivate(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	id := f.create(t, ptOpID(), 31, "private").Created.ID
	done := true
	if _, err := f.d.EditTodo(ctx, id, TodoEdit{Notes: str("secret notes"), Done: &done}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var digest string
	if err := f.d.pool.QueryRow(ctx, `SELECT tracked_digest FROM project_todo_instances WHERE todo_id = $1`, id).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	tx, err := f.d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var other string
	if _, err = tx.Exec(ctx, `SET LOCAL TimeZone = 'Asia/Tokyo'`); err == nil {
		if _, err = tx.Exec(ctx, `SET LOCAL DateStyle = 'SQL, DMY'`); err == nil {
			err = tx.QueryRow(ctx, `SELECT `+trackedDigest+` FROM todos t WHERE t.id = $1`, id).Scan(&other)
		}
	}
	_ = tx.Rollback(ctx)
	if err != nil || other != digest {
		t.Fatalf("another session's digest %s, want %s (%v)", other, digest, err)
	}
	ptHandoverReady(t, f)
	e1, err := f.d.ExportHandover(ctx, f.scope.ID, "E1", ptVis(t, f.d, f.scope.ID), "o")
	if err != nil {
		t.Fatal(err)
	}
	ex, err := f.d.ExportProjectTodoScope(ctx, f.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]any{e1, ex})
	if strings.Contains(string(raw), digest) {
		t.Fatal("an export carries the digest")
	}
	if n := f.count(t, `SELECT (SELECT count(*) FROM todo_instance_events e WHERE to_jsonb(e)::text LIKE '%'||$1||'%')
		+ (SELECT count(*) FROM project_todo_audit a WHERE to_jsonb(a)::text LIKE '%'||$1||'%')`, digest); n != 0 {
		t.Fatal("an event or audit row carries the digest")
	}
}

// The whole path: a claim is opened and closed under a valid approval, then a direct write lands before the release. The
// release refuses and leaves nothing of itself; a new export and approval release the current content.
func TestReleaseAfterCloseFindsADirectWrite(t *testing.T) {
	for _, write := range []string{`UPDATE todos SET title = 'direct' WHERE id = $1`, `UPDATE todos SET notes = 'direct' WHERE id = $1`, `DELETE FROM todos WHERE id = $1`} {
		c := ptClaimReady(t)
		ctx := context.Background()
		cl, err := c.open(t, claimOwner, c.epoch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, claimOwner, c.epoch, "completed"); err != nil {
			t.Fatal(err)
		}
		if n := c.count(t, `SELECT count(*) FROM project_todo_audit WHERE kind = 'catchup_claim' AND detail->>'event' = 'close' AND detail->>'approval_stale' = ''`); n != 1 {
			t.Fatal("the approval was not valid at the close")
		}
		before, err := c.d.ProjectTodoScopeByID(ctx, c.scope.ID)
		if err != nil {
			t.Fatal(err)
		}
		c.sql(t, write, c.todoID)
		intent := Sha256Hex([]byte("intent-1"))
		rel := ReleaseRequest{Owner: claimOwner, Epoch: c.epoch, IntentSha: intent, ApprovalDigest: c.ap.Digest, Round: 1,
			FinalizeDigest: c.fin.Digest, HostChecksSha: Sha256Hex([]byte("host"))}
		for range 2 { // a retry of the same request fares no better
			if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rel); !isCode(err, "approval_facts_changed") {
				t.Fatalf("release after %q: %v", write, err)
			}
		}
		after, err := c.d.ProjectTodoScopeByID(ctx, c.scope.ID)
		if err != nil || after.Phase != "stopped" || after.Status != before.Status || after.Generation != before.Generation {
			t.Fatalf("the refused release moved the scope: %+v -> %+v (%v)", before, after, err)
		}
		if n := c.count(t, `SELECT (SELECT count(*) FROM project_todo_cutover WHERE phase = 'ledger_released') + (SELECT count(*) FROM project_todo_audit
			WHERE kind = 'release' OR kind = 'phase' AND detail->>'phase' = 'ledger_released')`); n != 0 {
			t.Fatalf("%d records of a release", n)
		}
		v, err := c.d.VerifyReleaseIntent(ctx, c.scope.ID, 1, intent, "verifier-synth")
		if err != nil || v.Outcome != "not_released" {
			t.Fatalf("verification: %+v %v", v, err)
		}
		// The way on: export, approve and release what is there now.
		e2 := ptE2(t, c.ptFixture)
		a, err := c.d.RegisterApproval(ctx, c.scope.ID, Approval{K: 2, R: 1, FinalizeDigest: c.fin.Digest, E2Digest: e2.ExportDigest,
			FactsDigest: e2.FactsDigest, PrevApproval: c.ap.Digest, PlanDigest: c.plan}, "o")
		if err != nil {
			t.Fatal(err)
		}
		rel.Owner, rel.Epoch, rel.ApprovalDigest, rel.IntentSha = "verifier-synth", v.Epoch, a.Digest, Sha256Hex([]byte("intent-2"))
		if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rel); err != nil {
			t.Fatalf("release of the current content: %v", err)
		}
	}
}
