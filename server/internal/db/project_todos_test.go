package db

// Isolated tests of the project-todo store. Synthetic data only: project "proj-synth", namespace "ns-synth", manager
// "mgr-synth"; no real identity, ledger or credential.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const ptManager = "mgr-synth"

// ptKey is a fictitious notes HMAC key, used only by these isolated tests.
var ptKey = []byte("fictitious-isolated-test-key-not-a-secret")

type ptFixture struct {
	d      *DB
	scope  *ProjectTodoScope
	writer ProjectTodoPrincipal
	reader ProjectTodoPrincipal
}

// ptOpen is a database of the test's own (a migrated copy).
func ptOpen(t *testing.T) *DB {
	t.Helper()
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(testTodoState)
	return d
}

// ptVis is the memory snapshot of every mapped to-do of scope as the assistant would take it holding the writer: here
// the stored row itself, every to-do shown (tests that need hidden or stale ones edit the map).
func ptVis(t *testing.T, d *DB, scope string) map[string]ProjectTodoSnap {
	t.Helper()
	ids, err := d.ProjectTodoIDsOfScope(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ProjectTodoSnap{}
	for _, id := range ids {
		if r, err := d.GetTodo(context.Background(), id); err == nil {
			out[id] = ProjectTodoSnap{Present: true, Shown: true, Fields: rowSnapDigest(r)}
		}
	}
	return out
}

// ptSeal is a synthetic plugin seal of evidence ids with floor (tails are fixed synthetic digests).
func ptSeal(ids []string, floor int) SealRecord {
	return SealRecord{IdentityTail: Sha256Hex([]byte("identity-tail")), LocatorTail: Sha256Hex([]byte("locator-tail")),
		EvidenceListSha: EvidenceListDigest(ids), Floor: floor}
}

// ptE2 records a final export of f's scope (phase stopping/stopped) and returns it.
func ptE2(t *testing.T, f ptFixture) *HandoverExport {
	t.Helper()
	e, err := f.d.ExportHandover(context.Background(), f.scope.ID, "E2", ptVis(t, f.d, f.scope.ID), "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func ptPrincipal(t *testing.T, d *DB, token string) ProjectTodoPrincipal {
	t.Helper()
	p, ok, err := d.LookupProjectTodoCredential(context.Background(), Sha256Hex([]byte(token)), ptManager)
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	return p
}

// ptDelivering makes a scope and walks it pending -> frozen -> previewed -> enabled -> delivering with an empty adopt set
// (F = {#1 resolved} in O), the real admin path.
func ptDelivering(t *testing.T) ptFixture {
	t.Helper()
	return ptDeliveringOn(t, ptOpen(t))
}

// ptDeliveringOn is ptDelivering on an open database.
func ptDeliveringOn(t *testing.T, d *DB) ptFixture {
	t.Helper()
	ctx := context.Background()
	d.SetProjectTodoNotesKey(ptKey)
	s, err := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptManager, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, wtok, err := d.IssueProjectTodoCredential(ctx, s.ID, ProjectTodoWriter, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, rtok, err := d.IssueProjectTodoCredential(ctx, s.ID, ProjectTodoReader, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	f := FreezeRecord{FSha: Sha256Hex([]byte("synthetic ledger")), Entries: map[string]FreezeEntry{"1": {Sha: Sha256Hex([]byte("e1")), State: "resolved"}},
		A: []int{}, X: []int{}, O: []int{1}}
	if _, err := d.FreezeProjectTodoScope(ctx, s.ID, f, ScopeSplitDigest(f.A, f.X, f.O), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	v, err := d.VerifyProjectTodoScope(ctx, s.ID, nil, ptSeal(nil, 1), nil, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, v.Seq, Sha256Hex([]byte("report")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if err := d.EnableProjectTodoScope(ctx, s.ID, nil, f.FSha, ptSeal(nil, 1), nil, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if err := d.OpenProjectTodoDelivery(ctx, s.ID, Sha256Hex([]byte("entry")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	s, _ = d.ProjectTodoScopeByID(ctx, s.ID)
	if s.Phase != "delivering" || s.Gate != "open" || s.Status != ProjectTodoEnabled {
		t.Fatalf("scope %+v", s)
	}
	return ptFixture{d: d, scope: s, writer: ptPrincipal(t, d, wtok), reader: ptPrincipal(t, d, rtok)}
}

var ptOpSeq int

func ptOpID() string {
	ptOpSeq++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", ptOpSeq)
}

func (f ptFixture) create(t *testing.T, op string, n int, title string) ProjectTodoCreateResult {
	t.Helper()
	key := "ledger-issue:" + strconv.Itoa(n)
	now := time.Now().UTC()
	snapID, snap := f.snapOfKey(t, key)
	res, err := f.d.CreateProjectTodo(context.Background(), ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID,
		Manager: ptManager, OpID: op, Generation: f.gen(t), SourceKey: key, OriginRef: Sha256Hex([]byte("biz-" + strconv.Itoa(n))),
		Title: title, Row: TodoRow{ID: "todo-synth-" + op[len(op)-6:], CreatedAt: now, UpdatedAt: now}, SnapTodoID: snapID, Snap: snap})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// snapOfKey is the handler's pre-transaction snapshot of the to-do key maps to (none when unmapped), shown.
func (f ptFixture) snapOfKey(t *testing.T, key string) (string, ProjectTodoSnap) {
	t.Helper()
	id, err := f.d.MappedTodoID(context.Background(), f.writer.CredentialID, key)
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.d.GetTodo(context.Background(), id)
	if err != nil { // deleted: nothing in memory either
		return id, ProjectTodoSnap{}
	}
	return id, ProjectTodoSnap{Present: true, Shown: true, Fields: rowSnapDigest(r)}
}

func (f ptFixture) gen(t *testing.T) int64 {
	s, err := f.d.ProjectTodoScopeByID(context.Background(), f.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s.Generation
}

func (f ptFixture) snap(t *testing.T, id string) ProjectTodoSnap {
	t.Helper()
	r, err := f.d.GetTodo(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ProjectTodoSnap{Present: true, Shown: true, Fields: rowSnapDigest(r)}
}

func (f ptFixture) update(t *testing.T, op, todoID, instance string, base int64, set ProjectTodoSet) ProjectTodoUpdateResult {
	t.Helper()
	m, _ := f.mapping(t, todoID)
	e := TodoEdit{Title: set.Title, Notes: set.Notes}
	if set.Status != nil {
		done := *set.Status == "done"
		e.Done = &done
	}
	res, err := f.d.UpdateProjectTodo(context.Background(), ProjectTodoUpdate{Principal: f.writer, PathBinding: f.writer.BindingID,
		Manager: ptManager, OpID: op, Generation: f.gen(t), TodoID: todoID, SourceKey: m.SourceKey, InstanceID: instance,
		BaseVersion: base, Set: set, Snap: f.snap(t, todoID)}, e, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (f ptFixture) mapping(t *testing.T, todoID string) (*ProjectTodoMapping, error) {
	var m *ProjectTodoMapping
	err := f.d.Transaction(context.Background(), func(tx pgx.Tx) error {
		var err error
		m, err = readMappingByTodo(context.Background(), tx, f.scope.ID, todoID, false)
		return err
	})
	if err != nil || m == nil {
		t.Fatalf("mapping %s: %v", todoID, err)
	}
	return m, nil
}

func (f ptFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.d.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func str(s string) *string { return &s }

func TestProjectTodoMigrationAddsOnlyItsOwnTables(t *testing.T) {
	d := ptOpen(t)
	ctx := context.Background()
	for _, table := range []string{"project_todo_scopes", "project_todo_cutover", "project_todo_credentials", "project_todo_key_gates",
		"project_todo_instances", "project_todo_mappings", "project_todo_origin_refs", "project_todo_ops", "project_todo_audit",
		"project_todo_projections", "project_todo_followups", "project_todo_integrity_decisions", "project_todo_adopt_evidence",
		"project_todo_verifications", "project_todo_finalizations", "project_todo_finalize_fence", "project_todo_approvals",
		"project_todo_release_owner", "project_todo_catchup_claims", "project_todo_handover_exports", "todo_instance_events"} {
		var ok bool
		if err := d.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&ok); err != nil || !ok {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	// Nothing of it is on a table an earlier release writes, and the data generation stays the one that release opens.
	var foreign int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_trigger g JOIN pg_proc p ON p.oid = g.tgfoid WHERE NOT g.tgisinternal
			AND p.proname LIKE 'project_todo%' AND g.tgrelid::regclass::text !~ '^(project_todo_|todo_instance_events)')
		+ (SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND confrelid::regclass::text LIKE 'project_todo%'
			AND conrelid::regclass::text !~ '^project_todo_')`).Scan(&foreign); err != nil || foreign != 0 {
		t.Fatalf("objects on other tables: %d %v", foreign, err)
	}
	l, err := ReadMigrationLedger(ctx, d)
	if err != nil || l.Generation(ManagerMigrationTrack()) != BaselineGeneration || CurrentCompatibility(ManagerMigrationTrack()).Write.Max != BaselineGeneration {
		t.Fatalf("manager generation %d %v", l.Generation(ManagerMigrationTrack()), err)
	}
}

func TestProjectTodoCreateReplayAndConflicts(t *testing.T) {
	f := ptDelivering(t)
	op := ptOpID()
	r := f.create(t, op, 12, "synthetic twelve")
	if r.Op == nil || r.Op.Outcome != "created" || r.Created == nil {
		t.Fatalf("create: %+v", r)
	}
	if r.Op.Result["instance_ref"] == "" || r.Op.Result["result_version"] != int64(1) {
		t.Fatalf("result %+v", r.Op.Result)
	}
	// Same op, same identity: the original terminal (the caller runs ReturnVerify), nothing new.
	again := f.create(t, op, 12, "synthetic twelve")
	if again.Same == nil || again.Same.Outcome != "created" || again.Op != nil {
		t.Fatalf("replay same op: %+v", again)
	}
	// Same op id, other content: attempt refused, no row leak.
	reused := f.create(t, op, 12, "other title")
	if reused.Attempt == nil || reused.Attempt.Code != "op_id_reused" || reused.Op != nil {
		t.Fatalf("op reuse: %+v", reused)
	}
	// New op, same key, same body: replayed.
	rp := f.create(t, ptOpID(), 12, "synthetic twelve")
	if rp.Op == nil || rp.Op.Outcome != "replayed" {
		t.Fatalf("replayed: %+v", rp.Op)
	}
	// New op, same key, other title: source_key_reused, zero business write.
	before := f.count(t, `SELECT count(*) FROM todos`)
	sk := f.create(t, ptOpID(), 12, "changed")
	if sk.Op == nil || sk.Op.Outcome != "source_key_reused" || sk.Op.Result["subcode"] != "same_identity_content_changed" {
		t.Fatalf("source_key_reused: %+v", sk.Op)
	}
	// Same origin_ref under another key.
	now := time.Now().UTC()
	or, err := f.d.CreateProjectTodo(context.Background(), ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID,
		Manager: ptManager, OpID: ptOpID(), Generation: f.gen(t), SourceKey: "ledger-issue:13", OriginRef: Sha256Hex([]byte("biz-12")),
		Title: "x", Row: TodoRow{ID: "todo-synth-or", CreatedAt: now, UpdatedAt: now}})
	if err != nil || or.Op == nil || or.Op.Outcome != "origin_ref_reused" {
		t.Fatalf("origin_ref_reused: %+v %v", or.Op, err)
	}
	if after := f.count(t, `SELECT count(*) FROM todos`); after != before {
		t.Fatalf("refusals wrote to-dos: %d -> %d", before, after)
	}
	// A refused key never got a key gate row it did not need: :13's gate exists only as a lock row (no mapping).
	if n := f.count(t, `SELECT count(*) FROM project_todo_mappings WHERE source_key = 'ledger-issue:13'`); n != 0 {
		t.Fatal("refusal mapped a key")
	}
}

func TestProjectTodoRouteLayer(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	b := f.writer.BindingID
	// reader cannot create
	_, err := f.d.AuthorizeProjectTodo(ctx, f.reader, b, ptManager, RouteCreate)
	if pe, ok := AsProjectTodoError(err); !ok || pe.Code != "role_forbidden" {
		t.Fatalf("reader create: %v", err)
	}
	// writer cannot list
	if _, err := f.d.AuthorizeProjectTodo(ctx, f.writer, b, ptManager, RouteList); !isCode(err, "role_forbidden") {
		t.Fatalf("writer list: %v", err)
	}
	// wrong manager
	if _, err := f.d.AuthorizeProjectTodo(ctx, f.writer, b, "mgr-other", RouteCreate); !isCode(err, "wrong_manager") {
		t.Fatalf("wrong manager: %v", err)
	}
	// path binding not the credential's
	if _, err := f.d.AuthorizeProjectTodo(ctx, f.writer, "ptb_0000000000000000", ptManager, RouteCreate); !isCode(err, "binding_inactive") {
		t.Fatalf("binding: %v", err)
	}
	// stale envelope generation
	now := time.Now().UTC()
	r, err := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: b, Manager: ptManager, OpID: ptOpID(),
		Generation: 1, SourceKey: "ledger-issue:20", OriginRef: Sha256Hex([]byte("g")), Title: "g", Row: TodoRow{ID: "todo-g", CreatedAt: now, UpdatedAt: now}})
	if err != nil || r.Attempt == nil || r.Attempt.Code != "stale_generation" {
		t.Fatalf("stale generation: %+v %v", r.Attempt, err)
	}
	// revoked credential
	if err := f.d.RevokeProjectTodoCredential(ctx, f.writer.CredentialID, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.AuthorizeProjectTodo(ctx, f.writer, b, ptManager, RouteCreate); !isCode(err, "credential_revoked") {
		t.Fatalf("revoked: %v", err)
	}
	if _, ok, _ := f.d.LookupProjectTodoCredential(ctx, "0000000000000000000000000000000000000000000000000000000000000000", ptManager); ok {
		t.Fatal("unknown hash opened")
	}
	if n := f.count(t, `SELECT count(*) FROM todos`); n != 0 {
		t.Fatalf("route refusals wrote %d to-dos", n)
	}
}

func isCode(err error, code string) bool {
	pe, ok := AsProjectTodoError(err)
	return ok && pe.Code == code
}

func TestProjectTodoProjectIsolation(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	g, err := f.d.CreateProjectTodoScope(ctx, "proj-other", "ns-synth", ptManager, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, otok, _ := f.d.IssueProjectTodoCredential(ctx, g.ID, ProjectTodoWriter, "owner-synth")
	other := ptPrincipal(t, f.d, otok)
	r := f.create(t, ptOpID(), 31, "in scope")
	id := r.Created.ID
	// The other scope's writer cannot read this to-do through ReturnVerify (not its mapping) even naming the right id.
	rv, err := f.d.ReturnVerify(ctx, RVInput{Principal: other, PathBinding: other.BindingID, Manager: ptManager, Route: RouteGet,
		TodoID: id, Snap: f.snap(t, id)})
	if err != nil {
		t.Fatal(err)
	}
	if rv.RouteErr == nil || rv.RouteErr.Code != "scope_not_readable" {
		t.Fatalf("pending other scope get: %+v", rv)
	}
	// Moving the to-do to another project: ReturnVerify returns no fields (the project is checked before visibility).
	if _, err := f.d.EditTodo(ctx, id, TodoEdit{Project: str("proj-elsewhere")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	rv, err = f.d.ReturnVerify(ctx, RVInput{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager, Route: RouteGet,
		TodoID: id, Snap: ProjectTodoSnap{Present: true, Shown: true}})
	if err != nil || rv.TargetErr == nil || rv.TargetErr.Code != "source_key_unavailable" || rv.Fields != nil {
		t.Fatalf("moved: %+v %v", rv, err)
	}
	if n := f.count(t, `SELECT count(*) FROM todo_instance_events WHERE todo_id = $1 AND kind = 'moved'`, id); n != 1 {
		t.Fatalf("moved events %d", n)
	}
}

func TestProjectTodoUpdateVersionsAndCompletion(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	id, inst := c.Created.ID, c.Op.Result["instance_ref"].(string)
	u := f.update(t, ptOpID(), id, inst, 1, ProjectTodoSet{Title: str("eleven b")})
	if u.Op == nil || u.Op.Outcome != "updated" || u.Op.Result["result_version"] != int64(2) {
		t.Fatalf("update: %+v", u)
	}
	// The owner's ordinary edit moves the revision too.
	if _, err := f.d.EditTodo(ctx, id, TodoEdit{Notes: str("owner note")}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	stale := f.update(t, ptOpID(), id, inst, 2, ProjectTodoSet{Title: str("lost")})
	if stale.Reject == nil || stale.Reject.Outcome != "version_conflict" || stale.Reject.Result["current_version"] != int64(3) {
		t.Fatalf("version conflict: %+v", stale)
	}
	row, _ := f.d.GetTodo(ctx, id)
	if row.Title != "eleven b" {
		t.Fatalf("conflict overwrote: %q", row.Title)
	}
	// Adjudication writes the deterministic refusal terminal; the same op then reads as that terminal.
	decided, _, attempt, target, err := f.d.AdjudicateOp(ctx, AdjudicateInput{Principal: f.writer, PathBinding: f.writer.BindingID,
		Manager: ptManager, Route: RouteUpdate, TodoID: id, InstanceID: inst, Generation: f.gen(t), Snap: f.snap(t, id), Reject: *stale.Reject})
	if err != nil || attempt != nil || target != nil || decided == nil {
		t.Fatalf("adjudicate: %v %v %v", decided, attempt, err)
	}
	q, _ := f.d.QueryProjectTodoOp(ctx, f.writer, f.writer.BindingID, ptManager, stale.Reject.OpID, stale.Reject.Identity)
	if q.Outcome != "version_conflict" {
		t.Fatalf("op query after adjudication: %+v", q)
	}
	// Wrong instance: target error, no terminal.
	wi := f.update(t, ptOpID(), id, "pti_0000000000000000", 3, ProjectTodoSet{Title: str("x")})
	if wi.Target == nil || wi.Target.Code != "source_mismatch" {
		t.Fatalf("wrong instance: %+v", wi)
	}
	// open -> done: a real completion registers follow-ups.
	done := f.update(t, ptOpID(), id, inst, 3, ProjectTodoSet{Status: str("done")})
	if done.Op == nil || !done.Completed || done.Op.Result["status"] != "done" {
		t.Fatalf("done: %+v", done)
	}
	if n := f.count(t, `SELECT count(*) FROM project_todo_followups WHERE op_key = $1`, OpKey(f.writer.BindingID, done.Op.OpID)); n != len(CompletionFollowups) {
		t.Fatalf("followups %d", n)
	}
	// Reopen is unsupported.
	re := f.update(t, ptOpID(), id, inst, 4, ProjectTodoSet{Status: str("open")})
	if re.Reject == nil || re.Reject.Outcome != "reopen_unsupported" {
		t.Fatalf("reopen: %+v", re)
	}
	// A failed to-do (stop-loss or any start error) refuses every field with system_failed.
	c2 := f.create(t, ptOpID(), 14, "fourteen")
	if _, err := f.d.FailTodo(ctx, c2.Created.ID, "synthetic start failure", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	m2, _ := f.mapping(t, c2.Created.ID)
	sf := f.update(t, ptOpID(), c2.Created.ID, m2.InstanceID, m2.Revision, ProjectTodoSet{Title: str("y")})
	if sf.Reject == nil || sf.Reject.Outcome != "system_failed" {
		t.Fatalf("system_failed: %+v", sf)
	}
}

func TestProjectTodoDeleteRetiresKey(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 40, "forty")
	if err := f.d.DeleteTodo(ctx, c.Created.ID); err != nil {
		t.Fatal(err)
	}
	var kind, status string
	var last int64
	if err := f.d.pool.QueryRow(ctx, `SELECT kind, status_at_close, last_revision FROM todo_instance_events WHERE todo_id = $1 ORDER BY id DESC LIMIT 1`,
		c.Created.ID).Scan(&kind, &status, &last); err != nil || kind != "closed" || status != "open" || last != 1 {
		t.Fatalf("closed event: %s %s %d %v", kind, status, last, err)
	}
	r := f.create(t, ptOpID(), 40, "forty")
	if r.Op == nil || r.Op.Outcome != "source_key_retired" {
		t.Fatalf("retired replay: %+v", r.Op)
	}
	now := time.Now().UTC()
	or, _ := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager,
		OpID: ptOpID(), Generation: f.gen(t), SourceKey: "ledger-issue:41", OriginRef: Sha256Hex([]byte("biz-40")), Title: "x",
		Row: TodoRow{ID: "todo-synth-41", CreatedAt: now, UpdatedAt: now}})
	if or.Op == nil || or.Op.Outcome != "origin_ref_retired" {
		t.Fatalf("origin_ref_retired: %+v", or.Op)
	}
	// append-only logs refuse rewrites
	if _, err := f.d.pool.Exec(ctx, `UPDATE project_todo_ops SET outcome = 'created'`); err == nil || !strings.Contains(err.Error(), "append only") {
		t.Fatalf("ops rewrite: %v", err)
	}
}

func TestProjectTodoRollbackLeavesNothing(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// An invalid row makes CreateTodoTx fail in the business step: the whole transaction rolls back.
	_, err := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager,
		OpID: ptOpID(), Generation: f.gen(t), SourceKey: "ledger-issue:50", OriginRef: Sha256Hex([]byte("rb")), Title: "rb",
		Row: TodoRow{ID: "todo-rb", Audience: "not-an-audience", CreatedAt: now, UpdatedAt: now}})
	if err == nil {
		t.Fatal("expected business failure")
	}
	for _, tbl := range []string{"todos", "project_todo_ops", "project_todo_key_gates", "project_todo_mappings", "project_todo_origin_refs",
		"project_todo_instances", "project_todo_projections"} {
		if n := f.count(t, `SELECT count(*) FROM `+tbl); n != 0 {
			t.Fatalf("%s kept %d rows after rollback", tbl, n)
		}
	}
	// The operation query while enabled: absent with a stop proof that does not prove anything (status enabled).
	q, err := f.d.QueryProjectTodoOp(ctx, f.writer, f.writer.BindingID, ptManager, "00000000-0000-4000-8000-999999999999", Sha256Hex([]byte("i")))
	if err != nil || q.Outcome != "absent" || q.StopProof == nil || q.StopProof.Status != ProjectTodoEnabled {
		t.Fatalf("op query enabled: %+v %v", q, err)
	}
	if n := f.count(t, `SELECT count(*) FROM project_todo_key_gates`); n != 0 {
		t.Fatal("the op query created a key gate")
	}
}

func TestProjectTodoStopWaitsForInFlightWrites(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	before := f.gen(t)
	tx, err := f.d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockScope(ctx, tx, f.scope.ID, false); err != nil { // an in-flight write's FOR SHARE
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { _, err := f.d.StopProjectTodoScope(ctx, f.scope.ID, "owner-synth", ""); stopped <- err }()
	select {
	case err := <-stopped:
		t.Fatalf("stop did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = tx.Commit(ctx)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	s, _ := f.d.ProjectTodoScopeByID(ctx, f.scope.ID)
	if s.Status != ProjectTodoStopped || s.Phase != "stopping" || s.Generation != before+1 {
		t.Fatalf("after stop: %+v", s)
	}
	// Idempotent.
	if _, err := f.d.StopProjectTodoScope(ctx, f.scope.ID, "owner-synth", ""); err != nil {
		t.Fatal(err)
	}
	// A write with the old generation is refused at the route layer (stopped), and the operation query now proves
	// absence.
	now := time.Now().UTC()
	r, _ := f.d.CreateProjectTodo(ctx, ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID, Manager: ptManager,
		OpID: ptOpID(), Generation: before, SourceKey: "ledger-issue:60", OriginRef: Sha256Hex([]byte("s")), Title: "s",
		Row: TodoRow{ID: "todo-s", CreatedAt: now, UpdatedAt: now}})
	if r.Attempt == nil || r.Attempt.Code != "stopped" {
		t.Fatalf("write after stop: %+v", r.Attempt)
	}
	q, _ := f.d.QueryProjectTodoOp(ctx, f.writer, f.writer.BindingID, ptManager, "00000000-0000-4000-8000-999999999998", Sha256Hex([]byte("i")))
	if q.Outcome != "absent" || q.StopProof.Status != ProjectTodoStopped || q.StopProof.Generation <= before || q.StopProof.ScopeDigest != f.scope.Digest {
		t.Fatalf("stop proof: %+v", q.StopProof)
	}
	var epoch int64
	if err := f.d.pool.QueryRow(ctx, `SELECT owner_epoch FROM project_todo_release_owner WHERE scope_id = $1`, f.scope.ID).Scan(&epoch); err != nil || epoch != 0 {
		t.Fatalf("owner row: %d %v", epoch, err)
	}
}

func TestProjectTodoConcurrentSameKeyCreates(t *testing.T) {
	f := ptDelivering(t)
	var wg sync.WaitGroup
	results := make([]ProjectTodoCreateResult, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			now := time.Now().UTC()
			r, err := f.d.CreateProjectTodo(context.Background(), ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID,
				Manager: ptManager, OpID: fmt.Sprintf("00000000-0000-4000-9000-%012d", i), Generation: f.scope.Generation,
				SourceKey: "ledger-issue:70", OriginRef: Sha256Hex([]byte("c70")), Title: "seventy",
				Row: TodoRow{ID: fmt.Sprintf("todo-c70-%d", i), CreatedAt: now, UpdatedAt: now}})
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		}(i)
	}
	wg.Wait()
	// Without the to-do writer the racers have no snapshot of the row the first one made: each either replays against
	// it or comes back Moved (no terminal, no second to-do). Retried with the snapshot, as the handler does, they
	// replay.
	created, moved := 0, 0
	for i, r := range results {
		switch {
		case r.Op != nil && r.Op.Outcome == "created":
			created++
		case r.Moved:
			moved++
			snapID, snap := f.snapOfKey(t, "ledger-issue:70")
			now := time.Now().UTC()
			again, err := f.d.CreateProjectTodo(context.Background(), ProjectTodoCreate{Principal: f.writer, PathBinding: f.writer.BindingID,
				Manager: ptManager, OpID: fmt.Sprintf("00000000-0000-4000-9000-%012d", i), Generation: f.scope.Generation,
				SourceKey: "ledger-issue:70", OriginRef: Sha256Hex([]byte("c70")), Title: "seventy",
				Row: TodoRow{ID: fmt.Sprintf("todo-c70-r%d", i), CreatedAt: now, UpdatedAt: now}, SnapTodoID: snapID, Snap: snap})
			if err != nil || again.Op == nil || again.Op.Outcome != "replayed" {
				t.Fatalf("retry %d: %+v %v", i, again, err)
			}
		default:
			t.Fatalf("racer %d: %+v", i, r)
		}
	}
	if created != 1 || moved != 7 || f.count(t, `SELECT count(*) FROM todos`) != 1 {
		t.Fatalf("created %d moved %d", created, moved)
	}
}

// ptStopped stops f's scope and registers round 1.
func ptStopped(t *testing.T, f ptFixture) Finalization {
	t.Helper()
	ctx := context.Background()
	if _, err := f.d.StopProjectTodoScope(ctx, f.scope.ID, "owner-synth", ""); err != nil {
		t.Fatal(err)
	}
	fd := Sha256Hex([]byte("finalize-1-2"))
	fin := Finalization{Round: 1, Attempt: 2, Digest: fd, PrevSha: FinalizeGenesis(f.scope.Digest), AttemptID: AttemptID(f.scope.Digest, 1, 2, fd)}
	if r, err := f.d.RegisterFinalization(ctx, f.scope.ID, fin, "plugin-synth"); err != nil || r.Outcome != "registered" {
		t.Fatalf("register: %+v %v", r, err)
	}
	return fin
}

func TestProjectTodoFinalizeFence(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	if _, err := f.d.StopProjectTodoScope(ctx, f.scope.ID, "owner-synth", ""); err != nil {
		t.Fatal(err)
	}
	g := FinalizeGenesis(f.scope.Digest)
	fd1 := Sha256Hex([]byte("fd-1-1"))
	a11 := Finalization{Round: 1, Attempt: 1, Digest: fd1, PrevSha: g, AttemptID: AttemptID(f.scope.Digest, 1, 1, fd1)}
	// The check arrives first on an empty store: fence initialized to 0, then raised to 1; absent.
	c, err := f.d.CheckFinalization(ctx, f.scope.ID, a11, "plugin-synth")
	if err != nil || c.Outcome != "absent_fenced" || c.Fence != 1 {
		t.Fatalf("check first: %+v %v", c, err)
	}
	// The old request arrives late: fenced.
	r, _ := f.d.RegisterFinalization(ctx, f.scope.ID, a11, "plugin-synth")
	if r.Outcome != "rejected" || r.Code != "attempt_fenced" {
		t.Fatalf("late (1,1): %+v", r)
	}
	// Round 2 before round 1: prev missing.
	fdx := Sha256Hex([]byte("fd-2-1"))
	r, _ = f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fdx, PrevSha: fd1, AttemptID: AttemptID(f.scope.Digest, 2, 1, fdx)}, "p")
	if r.Code != "prev_missing" {
		t.Fatalf("prev missing: %+v", r)
	}
	// Round 1, attempt 2 registers with GENESIS.
	fd2 := Sha256Hex([]byte("fd-1-2"))
	a12 := Finalization{Round: 1, Attempt: 2, Digest: fd2, PrevSha: g, AttemptID: AttemptID(f.scope.Digest, 1, 2, fd2)}
	if r, _ := f.d.RegisterFinalization(ctx, f.scope.ID, a12, "p"); r.Outcome != "registered" {
		t.Fatalf("(1,2): %+v", r)
	}
	// The check of (1,2) reads the same row; another digest for (1,2) is a conflict.
	if c, _ := f.d.CheckFinalization(ctx, f.scope.ID, a12, "p"); c.Outcome != "same" {
		t.Fatalf("same: %+v", c)
	}
	bad := a12
	bad.Digest = Sha256Hex([]byte("other"))
	bad.AttemptID = AttemptID(f.scope.Digest, 1, 2, bad.Digest)
	if c, _ := f.d.CheckFinalization(ctx, f.scope.ID, bad, "p"); c.Outcome != "conflict" {
		t.Fatalf("conflict: %+v", c)
	}
	// Round 2 chains on round 1's digest.
	fd21 := Sha256Hex([]byte("fd-2-1b"))
	if r, _ := f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fd21, PrevSha: fd2, AttemptID: AttemptID(f.scope.Digest, 2, 1, fd21)}, "p"); r.Outcome != "registered" {
		t.Fatalf("round 2: %+v", r)
	}
	var fence int64
	_ = f.d.pool.QueryRow(ctx, `SELECT max_closed_attempt FROM project_todo_finalize_fence WHERE scope_id = $1 AND round = 1`, f.scope.ID).Scan(&fence)
	if fence != 2 {
		t.Fatalf("fence only grows: %d", fence)
	}
}

func TestProjectTodoApprovalsWindowAndRelease(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	fin := ptStopped(t, f)
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "owner-synth"); err == nil {
		t.Fatal("stopped with an open projection") // the create's projection is still pending in this store-only test
	}
	if _, err := f.d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	e2 := ptE2(t, f)
	facts := e2.FactsDigest
	plan := Sha256Hex([]byte("plan-1"))
	a1, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 1, FinalizeDigest: fin.Digest, E2Digest: e2.ExportDigest,
		FactsDigest: facts, PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: plan}, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	// k must be last+1.
	if _, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 1, FinalizeDigest: fin.Digest, E2Digest: a1.E2Digest,
		FactsDigest: facts, PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: plan}, "o"); !isCode(err, "approval_sequence_stale") {
		t.Fatalf("k reuse: %v", err)
	}
	epoch, err := f.d.AcquireReleaseOwnership(ctx, f.scope.ID, "catchup-synth")
	if err != nil || epoch != 1 {
		t.Fatalf("own: %d %v", epoch, err)
	}
	// The window holds: a registration of round 2 waits until it closes.
	w, err := f.d.OpenCatchupWindow(ctx, f.scope.ID, "catchup-synth", epoch, CatchupWrite, a1.Digest, plan)
	if err != nil {
		t.Fatal(err)
	}
	fd21 := Sha256Hex([]byte("fd-2-1"))
	reg := make(chan FinalizationResult, 1)
	go func() {
		r, _ := f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fd21, PrevSha: fin.Digest,
			AttemptID: AttemptID(f.scope.Digest, 2, 1, fd21)}, "p")
		reg <- r
	}()
	select {
	case r := <-reg:
		t.Fatalf("registration passed the window: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	// An ordinary edit waits behind the window too.
	edited := make(chan error, 1)
	go func() {
		_, err := f.d.EditTodo(ctx, c.Created.ID, TodoEdit{Title: str("owner edit")}, time.Now().UTC())
		edited <- err
	}()
	select {
	case err := <-edited:
		t.Fatalf("edit passed the window: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = w.Close(ctx)
	if r := <-reg; r.Outcome != "registered" {
		t.Fatalf("round 2 after window: %+v", r)
	}
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	// The first approval is now stale twice over (round and facts): no write window, no release; closure window
	// allowed.
	if _, err := f.d.OpenCatchupWindow(ctx, f.scope.ID, "catchup-synth", epoch, CatchupWrite, a1.Digest, plan); !isCode(err, "approval_round_stale") {
		t.Fatalf("stale write window: %v", err)
	}
	cw, err := f.d.OpenCatchupWindow(ctx, f.scope.ID, "catchup-synth", epoch, CatchupClosure, a1.Digest, plan)
	if err != nil {
		t.Fatalf("closure window: %v", err)
	}
	_ = cw.Close(ctx)
	intent := Sha256Hex([]byte("release-intent-1"))
	rr := ReleaseRequest{Owner: "catchup-synth", Epoch: epoch, IntentSha: intent, ApprovalDigest: a1.Digest, Round: 1, FinalizeDigest: fin.Digest,
		HostChecksSha: Sha256Hex([]byte("host"))}
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); !isCode(err, "approval_round_stale") {
		t.Fatalf("release with stale approval: %v", err)
	}
	// The round-1 export is refused for round 2 (an export is bound to its round); a new one passes.
	if _, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 2, R: 2, FinalizeDigest: fd21, E2Digest: a1.E2Digest, FactsDigest: facts,
		PrevApproval: a1.Digest, PlanDigest: plan}, "o"); !isCode(err, "e2_round_stale") {
		t.Fatalf("old facts: %v", err)
	}
	e2b := ptE2(t, f)
	facts2 := e2b.FactsDigest
	a2, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 2, R: 2, FinalizeDigest: fd21, E2Digest: e2b.ExportDigest,
		FactsDigest: facts2, PrevApproval: a1.Digest, PlanDigest: plan}, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	// Same round, next number: approval 3 supersedes approval 2.
	a3, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 3, R: 2, FinalizeDigest: fd21, E2Digest: a2.E2Digest, FactsDigest: facts2,
		PrevApproval: a2.Digest, PlanDigest: plan}, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	rr.ApprovalDigest, rr.Round, rr.FinalizeDigest = a2.Digest, 2, fd21
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); !isCode(err, "approval_superseded") {
		t.Fatalf("older k release: %v", err)
	}
	// Verification before release: not_released, and it takes the epoch (the old holder's release then fails).
	v, err := f.d.VerifyReleaseIntent(ctx, f.scope.ID, 1, intent, "verifier-synth")
	if err != nil || v.Outcome != "not_released" || v.Epoch != 2 {
		t.Fatalf("verify before: %+v %v", v, err)
	}
	rr.ApprovalDigest = a3.Digest
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); !isCode(err, "owner_epoch_stale") {
		t.Fatalf("release after epoch moved: %v", err)
	}
	rr.Owner, rr.Epoch = "verifier-synth", 2
	if err := f.d.ReleaseProjectTodoScope(ctx, f.scope.ID, rr); err != nil {
		t.Fatalf("release: %v", err)
	}
	v, _ = f.d.VerifyReleaseIntent(ctx, f.scope.ID, 1, intent, "verifier-synth")
	if v.Outcome != "released" {
		t.Fatalf("verify after: %+v", v)
	}
	v, _ = f.d.VerifyReleaseIntent(ctx, f.scope.ID, 2, Sha256Hex([]byte("other intent")), "verifier-synth")
	if v.Outcome != "integrity" {
		t.Fatalf("other intent: %+v", v)
	}
	// After release: no ownership, no window, no finalization.
	if _, err := f.d.AcquireReleaseOwnership(ctx, f.scope.ID, "x"); !isCode(err, "ledger_released") {
		t.Fatalf("own after release: %v", err)
	}
	fd31 := Sha256Hex([]byte("fd-3-1"))
	if r, _ := f.d.RegisterFinalization(ctx, f.scope.ID, Finalization{Round: 3, Attempt: 1, Digest: fd31, PrevSha: fd21, AttemptID: AttemptID(f.scope.Digest, 3, 1, fd31)}, "p"); r.Code != "ledger_released" {
		t.Fatalf("finalize after release: %+v", r)
	}
	// No path back to enabled.
	if err := f.d.EnableProjectTodoScope(ctx, f.scope.ID, nil, "", SealRecord{}, nil, "o"); !isCode(err, "first_release_no_resume") {
		t.Fatalf("re-enable: %v", err)
	}
}

func TestProjectTodoAdoptAndEnableVerification(t *testing.T) {
	d := ptOpen(t)
	d.SetProjectTodoNotesKey(ptKey)
	ctx := context.Background()
	s, _ := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptManager, "owner-synth")
	f := FreezeRecord{FSha: Sha256Hex([]byte("ledger v1")), Entries: map[string]FreezeEntry{
		"1": {Sha: Sha256Hex([]byte("e1")), State: "open"}, "2": {Sha: Sha256Hex([]byte("e2")), State: "open"},
		"3": {Sha: Sha256Hex([]byte("e3")), State: "resolved"}, "4": {Sha: Sha256Hex([]byte("e4")), State: "open"},
		"5": {Sha: Sha256Hex([]byte("e5")), State: "other"}}, A: []int{1, 2}, X: []int{4, 5}, O: []int{3}}
	sSha := ScopeSplitDigest(f.A, f.X, f.O)
	bad := f
	bad.X, bad.O = []int{4}, []int{3, 5}
	if _, err := d.FreezeProjectTodoScope(ctx, s.ID, bad, ScopeSplitDigest(bad.A, bad.X, bad.O), "o"); !isCode(err, "split_other_not_excluded") {
		t.Fatalf("other outside X: %v", err)
	}
	if _, err := d.FreezeProjectTodoScope(ctx, s.ID, f, sSha, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	adopt := func(n int, fs string) (ProjectTodoCreateResult, error) {
		now := time.Now().UTC()
		return d.CreateProjectTodo(ctx, ProjectTodoCreate{SourceKey: "ledger-issue:" + strconv.Itoa(n), Title: "entry " + strconv.Itoa(n),
			Row:   TodoRow{ID: "todo-adopt-" + strconv.Itoa(n), CreatedAt: now, UpdatedAt: now},
			Adopt: &ProjectTodoAdopt{ScopeID: s.ID, FSha: fs, SSha: sSha, Actor: "owner-synth"}})
	}
	if _, err := adopt(1, Sha256Hex([]byte("other ledger"))); !isCode(err, "freeze_mismatch") {
		t.Fatalf("adopt with wrong F: %v", err)
	}
	if _, err := adopt(4, f.FSha); !isCode(err, "not_in_adopt_set") {
		t.Fatalf("adopt X: %v", err)
	}
	a1, err := adopt(1, f.FSha)
	if err != nil || a1.EvidenceID == "" {
		t.Fatal(err)
	}
	again, err := adopt(1, f.FSha)
	if err != nil || again.EvidenceID != a1.EvidenceID {
		t.Fatalf("adopt rerun not idempotent: %+v %v", again, err)
	}
	a2, _ := adopt(2, f.FSha)
	ev, _ := d.ListAdoptEvidence(ctx, s.ID)
	if len(ev) != 2 || ev[0].EntrySha != f.Entries["1"].Sha {
		t.Fatalf("evidence: %+v", ev)
	}
	seal := ptSeal([]string{a1.EvidenceID, a2.EvidenceID}, 5)
	ledger := map[string]LedgerEntryFacts{"1": {EntrySha: f.Entries["1"].Sha, Title: "entry 1", Status: "open"},
		"2": {EntrySha: f.Entries["2"].Sha, Title: "entry 2", Status: "open"}}
	v1, err := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, ptVis(t, d, s.ID), "owner-synth")
	seq1 := v1.Seq
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, seq1, Sha256Hex([]byte("r1")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	// The owner edits #1 away and back, #2 away: the approved round no longer enables.
	_, _ = d.EditTodo(ctx, a1.Created.ID, TodoEdit{Title: str("T'")}, time.Now().UTC())
	_, _ = d.EditTodo(ctx, a1.Created.ID, TodoEdit{Title: str("entry 1")}, time.Now().UTC())
	_, _ = d.EditTodo(ctx, a2.Created.ID, TodoEdit{Title: str("U'")}, time.Now().UTC())
	if err := d.EnableProjectTodoScope(ctx, s.ID, ledger, f.FSha, seal, ptVis(t, d, s.ID), "o"); !isCode(err, "verification_stale") {
		t.Fatalf("enable with the old approval after edits: %v", err)
	}
	v2, _ := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, ptVis(t, d, s.ID), "owner-synth")
	seq2, rows := v2.Seq, v2.Rows
	if rows[0].Match != true || rows[1].Match != false {
		t.Fatalf("second verification: %+v", rows)
	}
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, seq2, Sha256Hex([]byte("r2")), "o"); !isCode(err, "verification_mismatch") {
		t.Fatalf("approve mismatch: %v", err)
	}
	_, _ = d.EditTodo(ctx, a2.Created.ID, TodoEdit{Title: str("entry 2")}, time.Now().UTC())
	v3, _ := d.VerifyProjectTodoScope(ctx, s.ID, ledger, seal, ptVis(t, d, s.ID), "owner-synth")
	seq3 := v3.Seq
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, seq1, Sha256Hex([]byte("r1")), "o"); !isCode(err, "verification_superseded") {
		t.Fatalf("old seq approval: %v", err)
	}
	if err := d.ApproveProjectTodoVerification(ctx, s.ID, seq3, Sha256Hex([]byte("r3")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE project_todo_projections SET state = 'refresh_scheduled'`); err != nil {
		t.Fatal(err)
	}
	if err := d.EnableProjectTodoScope(ctx, s.ID, ledger, f.FSha, seal, ptVis(t, d, s.ID), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	s, _ = d.ProjectTodoScopeByID(ctx, s.ID)
	if s.Status != ProjectTodoEnabled || s.Gate != "closed" || !s.EnabledOnce {
		t.Fatalf("enabled: %+v", s)
	}
}

func TestProjectTodoWriterFenceEnforceRollsBack(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	// A fence error inside the transaction rolls the whole write back: no terminal, no to-do.
	failing := TodoEditHooks{Before: func(context.Context, pgx.Tx, *TodoRow) error { return errors.New("writer_lease_lost (synthetic)") }}
	c := f.create(t, ptOpID(), 80, "eighty")
	if _, err := f.d.EditTodoWith(ctx, c.Created.ID, TodoEdit{Title: str("never")}, time.Now().UTC(), failing); err == nil {
		t.Fatal("expected failure")
	}
	row, _ := f.d.GetTodo(ctx, c.Created.ID)
	m, _ := f.mapping(t, c.Created.ID)
	if row.Title != "eighty" || m.Revision != 1 {
		t.Fatalf("partial write: %q rev %d", row.Title, m.Revision)
	}
	// A tail failure after the business write also rolls back the business write.
	tail := TodoEditHooks{After: func(context.Context, pgx.Tx, *TodoRow) error { return errors.New("tail failure (synthetic)") }}
	if _, err := f.d.EditTodoWith(ctx, c.Created.ID, TodoEdit{Title: str("never2")}, time.Now().UTC(), tail); err == nil {
		t.Fatal("expected tail failure")
	}
	row, _ = f.d.GetTodo(ctx, c.Created.ID)
	if row.Title != "eighty" {
		t.Fatalf("tail failure kept business write: %q", row.Title)
	}
	// Unhooked EditTodoWith is EditTodo.
	r1, err := f.d.EditTodoWith(ctx, c.Created.ID, TodoEdit{Title: str("plain")}, time.Now().UTC(), TodoEditHooks{})
	if err != nil || r1.Title != "plain" {
		t.Fatalf("plain: %+v %v", r1, err)
	}
}

func TestProjectTodoNotesHMACFailsClosed(t *testing.T) {
	f := ptDelivering(t)
	ctx := context.Background()
	notes := "synthetic notes"
	c := f.create(t, ptOpID(), 90, "ninety")
	if _, err := f.d.EditTodo(ctx, c.Created.ID, TodoEdit{Notes: &notes}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	f.d.SetProjectTodoNotesKey(nil)
	// Without a key, a delete records no notes evidence at all (never a public digest).
	c2 := f.create(t, ptOpID(), 91, "ninety-one")
	if _, err := f.d.EditTodo(ctx, c2.Created.ID, TodoEdit{Notes: &notes}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := f.d.DeleteTodo(ctx, c2.Created.ID); err != nil {
		t.Fatal(err)
	}
	var got *string
	if err := f.d.pool.QueryRow(ctx, `SELECT notes_hmac FROM todo_instance_events WHERE todo_id = $1 AND kind = 'closed'`, c2.Created.ID).Scan(&got); err != nil || got != nil {
		t.Fatalf("keyless notes_hmac: %v %v", got, err)
	}
	f.d.SetProjectTodoNotesKey(ptKey)
	if err := f.d.DeleteTodo(ctx, c.Created.ID); err != nil {
		t.Fatal(err)
	}
	var mac string
	if err := f.d.pool.QueryRow(ctx, `SELECT notes_hmac FROM todo_instance_events WHERE todo_id = $1 AND kind = 'closed'`, c.Created.ID).Scan(&mac); err != nil {
		t.Fatal(err)
	}
	if want := NotesHMAC(ptKey, f.scope.Digest, notes); mac != want || mac == Sha256Hex([]byte(f.scope.Digest+":"+notes)) {
		t.Fatalf("notes HMAC %s, want %s", mac, want)
	}
	// Verification needs the key: without it, it fails closed.
	f.d.SetProjectTodoNotesKey(nil)
	if _, err := f.d.VerifyProjectTodoScope(ctx, f.scope.ID, nil, ptSeal(nil, 1), nil, "o"); !isCode(err, "notes_hmac_key_missing") {
		t.Fatalf("keyless verify: %v", err)
	}
	if err := f.d.EnableProjectTodoScope(ctx, f.scope.ID, nil, "", SealRecord{}, nil, "o"); !isCode(err, "notes_hmac_key_missing") {
		t.Fatalf("keyless enable: %v", err)
	}
}
