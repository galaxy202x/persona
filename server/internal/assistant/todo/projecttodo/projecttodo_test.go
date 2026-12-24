package projecttodo

// HTTP tests of the integration routes on the real manager handlers with an isolated database. Synthetic scope,
// project, manager and credentials only; requests carry the relay headers the hub would rebuild.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db/dbtest"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const ptTestManager = "mgr-synth"

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// testSeal is a synthetic plugin seal of evidence ids with floor.
func testSeal(ids []string, floor int) db.SealRecord {
	return db.SealRecord{IdentityTail: db.Sha256Hex([]byte("identity-tail")), LocatorTail: db.Sha256Hex([]byte("locator-tail")),
		EvidenceListSha: db.EvidenceListDigest(ids), Floor: floor}
}

// fakeHost is Host on an in-memory book: every to-do shown, no mainline hold, and the follow-ups it ran.
type fakeHost struct {
	d       *db.DB
	writer  sync.Mutex
	mu      sync.Mutex
	rows    map[string]db.TodoRow
	changed int
	held    bool
	hidden  map[string]bool // ids whose visibility verdict is not shown
	noPush  bool            // the completion push could not be sent
	inside  func()          // runs once, when a committed row has just been put into memory (arm)
	refresh func()          // runs in every TodosChanged
	effects error           // the context's error when a write's after-effects ran
	logs    []string
}

func (h *fakeHost) Store() any          { return h.d }
func (h *fakeHost) ManagerID() string   { return ptTestManager }
func (h *fakeHost) Writer() sync.Locker { return &h.writer }
func (h *fakeHost) CompletionBlocked(context.Context, string) error {
	if h.held {
		return errors.New("synthetic close guard")
	}
	return nil
}
func (h *fakeHost) Row(id string) (db.TodoRow, bool) { return h.row(id) }
func (h *fakeHost) Rows(_ context.Context, ids []string) (map[string]db.TodoRow, error) {
	out := map[string]db.TodoRow{}
	for _, id := range ids {
		if r, ok := h.row(id); ok {
			out[id] = r
		}
	}
	return out, nil
}
func (h *fakeHost) AddRow(_ context.Context, row db.TodoRow) {
	h.mu.Lock()
	h.rows[row.ID] = row
	h.mu.Unlock()
	h.entered()
}

// arm sets what runs once, when the next committed row has just been put into memory.
func (h *fakeHost) arm(fn func()) { h.mu.Lock(); h.inside = fn; h.mu.Unlock() }

func (h *fakeHost) entered() {
	h.mu.Lock()
	fn := h.inside
	h.inside = nil
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (h *fakeHost) TodosChanged(context.Context) {
	h.mu.Lock()
	h.changed++
	fn := h.refresh
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}
func (h *fakeHost) Shown(_ context.Context, ids []string) (map[string]bool, bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = !h.hidden[id]
	}
	return out, false, nil
}
func (h *fakeHost) SetRow(id string, row db.TodoRow) (func(context.Context) map[string]string, bool) {
	h.mu.Lock()
	_, ok := h.rows[id]
	if ok {
		h.rows[id] = row
	}
	h.mu.Unlock()
	if !ok {
		return nil, false
	}
	h.entered()
	return func(ctx context.Context) map[string]string {
		h.mu.Lock()
		h.effects = ctx.Err()
		h.mu.Unlock()
		marks := map[string]string{"todo_row_set": "fulfilled", "category_refresh": "fulfilled"}
		if !h.noPush {
			marks["push_over"] = "fulfilled"
		}
		return marks
	}, true
}

func (h *fakeHost) row(id string) (db.TodoRow, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.rows[id]
	return r, ok
}

type ptEnv struct {
	h      *fakeHost
	mux    *http.ServeMux
	d      *db.DB
	scope  *db.ProjectTodoScope
	writer db.ProjectTodoPrincipal
	reader db.ProjectTodoPrincipal
}

func ptSetup(t *testing.T) ptEnv {
	t.Helper()
	ctx := context.Background()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	// A fresh database of the test's own.
	own, drop, err := dbtest.Own(ctx, url)
	if err != nil || own == url {
		t.Skipf("requires a role that can create disposable databases: %v", err)
	}
	t.Cleanup(drop)
	d, err := db.Open(ctx, own, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	d.SetProjectTodoNotesKey([]byte("fictitious-isolated-test-key-not-a-secret"))
	h := &fakeHost{d: d, rows: map[string]db.TodoRow{}}
	mux := http.NewServeMux()
	Routes(h, func(p string, fn http.HandlerFunc) { mux.HandleFunc(p, fn) })
	sc, err := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptTestManager, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, wtok, _ := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoWriter, "owner-synth")
	_, rtok, _ := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoReader, "owner-synth")
	f := db.FreezeRecord{FSha: db.Sha256Hex([]byte("ledger")), Entries: map[string]db.FreezeEntry{"1": {Sha: db.Sha256Hex([]byte("e1")), State: "resolved"}},
		A: []int{}, X: []int{}, O: []int{1}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = d.FreezeProjectTodoScope(ctx, sc.ID, f, db.ScopeSplitDigest(f.A, f.X, f.O), "owner-synth")
	must(err)
	seal := testSeal(nil, 1)
	v, err := d.VerifyProjectTodoScope(ctx, sc.ID, nil, seal, nil, "owner-synth")
	must(err)
	must(d.ApproveProjectTodoVerification(ctx, sc.ID, v.Seq, db.Sha256Hex([]byte("r")), "owner-synth"))
	must(d.EnableProjectTodoScope(ctx, sc.ID, nil, f.FSha, seal, nil, "owner-synth"))
	must(d.OpenProjectTodoDelivery(ctx, sc.ID, db.Sha256Hex([]byte("entry")), "owner-synth"))
	sc, _ = d.ProjectTodoScopeByID(ctx, sc.ID)
	look := func(tok string) db.ProjectTodoPrincipal {
		p, ok, err := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(tok)), ptTestManager)
		if !ok || err != nil {
			t.Fatal("lookup")
		}
		return p
	}
	return ptEnv{h: h, mux: mux, d: d, scope: sc, writer: look(wtok), reader: look(rtok)}
}

func (e ptEnv) do(t *testing.T, p *db.ProjectTodoPrincipal, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr *strings.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = strings.NewReader(string(raw))
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "/api/v1/project-todos/"+e.scope.ActiveBinding+path, rdr)
	if p != nil {
		req.Header.Set(assistantwire.RoleHeader, assistantwire.ProjectTodoRole)
		req.Header.Set(assistantwire.ProjectTodoCredentialHeader, p.CredentialID)
		req.Header.Set(assistantwire.ProjectTodoGenerationHeader, fmt.Sprint(p.Generation))
		req.Header.Set(assistantwire.ProjectTodoRoleHeader, p.Role)
		req.Header.Set(assistantwire.ProjectTodoBindingHeader, p.BindingID)
		req.Header.Set(assistantwire.ProjectTodoManagerHeader, p.ManagerID)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func TestProjectTodoRoutesEndToEnd(t *testing.T) {
	e := ptSetup(t)
	// scope
	code, out := e.do(t, &e.writer, "GET", "/scope", nil)
	if code != 200 || dig(out, "scope", "phase") != "delivering" || dig(out, "scope", "delivery_gate") != "open" {
		t.Fatalf("scope: %d %v", code, out)
	}
	gen := int64(dig(out, "scope", "generation").(float64))
	// create
	op := "00000000-0000-4000-8000-000000000001"
	origin := db.Sha256Hex([]byte("biz-11"))
	body := map[string]any{"op_id": op, "generation": gen, "source_type": "ledger-issue", "source_id": "11", "origin_ref": origin, "title": "eleven"}
	code, out = e.do(t, &e.writer, "POST", "/todos", body)
	if code != 200 || dig(out, "op", "outcome") != "created" || dig(out, "current", "title") != "eleven" {
		t.Fatalf("create: %d %v", code, out)
	}
	wantIdentity := db.OpIdentity(e.writer.BindingID, "writer", "create", e.scope.Digest, "ledger-issue:11", "", "", 0, db.CreateBodyDigest(origin, "eleven", nil))
	if dig(out, "attempt", "received_identity") != wantIdentity || dig(out, "op", "op_identity") != wantIdentity {
		t.Fatalf("identity: %v want %s", out, wantIdentity)
	}
	todoID := dig(out, "op", "result", "todo_id").(string)
	inst := dig(out, "op", "result", "instance_ref").(string)
	if _, ok := e.h.row(todoID); !ok {
		t.Fatal("not projected to memory")
	}
	// same bytes again: the original terminal
	code, again := e.do(t, &e.writer, "POST", "/todos", body)
	if code != 200 || dig(again, "op", "outcome") != "created" || dig(again, "op", "result", "todo_id") != todoID {
		t.Fatalf("create replay: %d %v", code, again)
	}
	// same op id, other bytes: op_id_reused, no op section
	body2 := map[string]any{"op_id": op, "generation": gen, "source_type": "ledger-issue", "source_id": "11", "origin_ref": origin, "title": "other"}
	code, out = e.do(t, &e.writer, "POST", "/todos", body2)
	if code != 409 || dig(out, "attempt", "code") != "op_id_reused" || out["op"] != nil {
		t.Fatalf("op reuse: %d %v", code, out)
	}
	// unknown field
	bad := map[string]any{"op_id": "00000000-0000-4000-8000-000000000002", "generation": gen, "source_type": "ledger-issue", "source_id": "12",
		"origin_ref": origin, "title": "x", "extra": 1}
	if code, out = e.do(t, &e.writer, "POST", "/todos", bad); code != 400 || dig(out, "attempt", "code") != "unknown_field" {
		t.Fatalf("unknown field: %d %v", code, out)
	}
	// get
	code, out = e.do(t, &e.writer, "GET", "/todos/"+todoID, nil)
	if code != 200 || out["instance_id"] != inst || out["version"].(float64) != 1 || out["status"] != "open" {
		t.Fatalf("get: %d %v", code, out)
	}
	// update, then version conflict with the old base
	op3 := "00000000-0000-4000-8000-000000000003"
	upd := map[string]any{"op_id": op3, "generation": gen, "source_key": "ledger-issue:11", "instance_id": inst, "base_version": 1,
		"set": map[string]any{"title": "eleven b", "notes": "n"}}
	code, out = e.do(t, &e.writer, "PATCH", "/todos/"+todoID, upd)
	if code != 200 || dig(out, "op", "outcome") != "updated" || dig(out, "op", "result", "result_version").(float64) != 2 {
		t.Fatalf("update: %d %v", code, out)
	}
	if mem, _ := e.h.row(todoID); mem.Title != "eleven b" {
		t.Fatalf("memory not updated: %q", mem.Title)
	}
	upd2 := map[string]any{"op_id": "00000000-0000-4000-8000-000000000004", "generation": gen, "source_key": "ledger-issue:11",
		"instance_id": inst, "base_version": 1, "set": map[string]any{"title": "lost"}}
	code, out = e.do(t, &e.writer, "PATCH", "/todos/"+todoID, upd2)
	if code != 409 || dig(out, "op", "outcome") != "version_conflict" || dig(out, "op", "result", "current_version").(float64) != 2 {
		t.Fatalf("update conflict: %d %v", code, out)
	}
	// The operation query claims the conflict by identity; another identity is identity_mismatch with nothing disclosed
	id4 := dig(out, "op", "op_identity").(string)
	code, out = e.do(t, &e.writer, "GET", "/ops/00000000-0000-4000-8000-000000000004?identity="+id4, nil)
	if code != 200 || out["outcome"] != "version_conflict" || out["queried_identity"] != id4 {
		t.Fatalf("op query: %d %v", code, out)
	}
	other := db.Sha256Hex([]byte("other"))
	code, out = e.do(t, &e.writer, "GET", "/ops/00000000-0000-4000-8000-000000000004?identity="+other, nil)
	if out["outcome"] != "identity_mismatch" || out["result"] != nil || out["queried_identity"] != other {
		t.Fatalf("op query mismatch: %d %v", code, out)
	}
	code, out = e.do(t, &e.writer, "GET", "/ops/00000000-0000-4000-8000-000000000099?identity="+other, nil)
	if out["outcome"] != "absent" || dig(out, "stop_proof", "status") != "enabled" {
		t.Fatalf("op query absent: %d %v", code, out)
	}
	// The list is for the reader; the writer may not list
	code, out = e.do(t, &e.reader, "GET", "/todos", nil)
	if code != 200 || out["count"].(float64) != 1 || out["complete"] != true || out["visible_digest"] == "" {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out = e.do(t, &e.writer, "GET", "/todos", nil); code != 403 || dig(out, "error", "code") != "role_forbidden" {
		t.Fatalf("writer list: %d %v", code, out)
	}
	// The preview works only while pending
	if code, out = e.do(t, &e.reader, "GET", "/preview", nil); code != 409 || dig(out, "error", "code") != "preview_unavailable" {
		t.Fatalf("preview: %d %v", code, out)
	}
	// done, then reopen unsupported
	done := map[string]any{"op_id": "00000000-0000-4000-8000-000000000005", "generation": gen, "source_key": "ledger-issue:11",
		"instance_id": inst, "base_version": 2, "set": map[string]any{"status": "done"}}
	code, out = e.do(t, &e.writer, "PATCH", "/todos/"+todoID, done)
	if code != 200 || dig(out, "op", "result", "status") != "done" {
		t.Fatalf("done: %d %v", code, out)
	}
	items, _ := e.d.ProjectTodoIntegrity(context.Background(), e.scope.ID)
	for _, it := range items {
		if it.State == "pending" {
			t.Fatalf("followup left pending: %+v", it)
		}
	}
	reopen := map[string]any{"op_id": "00000000-0000-4000-8000-000000000006", "generation": gen, "source_key": "ledger-issue:11",
		"instance_id": inst, "base_version": 3, "set": map[string]any{"status": "open"}}
	if code, out = e.do(t, &e.writer, "PATCH", "/todos/"+todoID, reopen); dig(out, "op", "outcome") != "reopen_unsupported" {
		t.Fatalf("reopen: %d %v", code, out)
	}
}

func TestProjectTodoRoutesRefuseOtherPrincipals(t *testing.T) {
	e := ptSetup(t)
	// No ptc_ principal at all (a full device, or a test's bare request): route_forbidden, never "full".
	if code, out := e.do(t, nil, "GET", "/scope", nil); code != 403 || dig(out, "error", "code") != "route_forbidden" {
		t.Fatalf("bare: %d %v", code, out)
	}
	full := httptest.NewRequest("GET", "/api/v1/project-todos/"+e.scope.ActiveBinding+"/scope", nil)
	full.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, full)
	if rec.Code != 403 {
		t.Fatalf("full role: %d %s", rec.Code, rec.Body.String())
	}
	// Another manager's credential headers.
	wrong := e.writer
	wrong.ManagerID = "mgr-other"
	if code, out := e.do(t, &wrong, "GET", "/scope", nil); code != 401 || dig(out, "error", "code") != "wrong_manager" {
		t.Fatalf("wrong manager: %d %v", code, out)
	}
	// Revoked credential: refused before any target read; the refusal is audited (no body stored).
	if err := e.d.RevokeProjectTodoCredential(context.Background(), e.writer.CredentialID, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if code, out := e.do(t, &e.writer, "GET", "/todos/todo_doesnotexist", nil); code != 401 || dig(out, "error", "code") != "credential_revoked" {
		t.Fatalf("revoked: %d %v", code, out)
	}
	var n int
	if err := e.d.QueryRow(context.Background(), `SELECT count(*) FROM project_todo_audit WHERE kind = 'route_refused'`).Scan(&n); err != nil || n < 3 {
		t.Fatalf("refusal audits: %d %v", n, err)
	}
	// The routes are in the relayed list and nowhere else is needed for the hub to relay them.
	for _, r := range assistantwire.ProjectTodoRoutes {
		found := false
		for _, x := range assistantwire.Routes {
			found = found || x == r
		}
		if !found {
			t.Fatalf("%s not relayed", r)
		}
	}
	_ = http.MethodGet
}

func TestProjectTodoStoppedScope(t *testing.T) {
	e := ptSetup(t)
	ctx := context.Background()
	before := e.scope.Generation
	if _, err := e.d.StopProjectTodoScope(ctx, e.scope.ID, "owner-synth", ""); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"op_id": "00000000-0000-4000-8000-000000000010", "generation": before, "source_type": "ledger-issue",
		"source_id": "20", "origin_ref": db.Sha256Hex([]byte("s")), "title": "late"}
	code, out := e.do(t, &e.writer, "POST", "/todos", body)
	if code != 409 || dig(out, "attempt", "code") != "stopped" || dig(out, "attempt", "detail", "status") != "stopped" {
		t.Fatalf("write after stop: %d %v", code, out)
	}
	code, out = e.do(t, &e.writer, "GET", "/ops/00000000-0000-4000-8000-000000000010?identity="+db.Sha256Hex([]byte("i")), nil)
	if out["outcome"] != "absent" || dig(out, "stop_proof", "status") != "stopped" || dig(out, "stop_proof", "generation").(float64) <= float64(before) {
		t.Fatalf("stop proof: %d %v", code, out)
	}
	// Get and list still read while stopped.
	if code, _ := e.do(t, &e.reader, "GET", "/todos", nil); code != 200 {
		t.Fatalf("list stopped: %d", code)
	}
}

func TestProjectTodoDoneHeldAndManualFollowups(t *testing.T) {
	e := ptSetup(t)
	ctx := context.Background()
	gen := e.scope.Generation
	body := map[string]any{"op_id": "00000000-0000-4000-8000-000000000020", "generation": gen, "source_type": "ledger-issue",
		"source_id": "30", "origin_ref": db.Sha256Hex([]byte("b30")), "title": "thirty"}
	_, out := e.do(t, &e.writer, "POST", "/todos", body)
	id, inst := dig(out, "op", "result", "todo_id").(string), dig(out, "op", "result", "instance_ref").(string)
	// The mainline would hold this completion: a deterministic refusal, no business write.
	e.h.held = true
	done := map[string]any{"op_id": "00000000-0000-4000-8000-000000000021", "generation": gen, "source_key": "ledger-issue:30",
		"instance_id": inst, "base_version": 1, "set": map[string]any{"status": "done"}}
	code, out := e.do(t, &e.writer, "PATCH", "/todos/"+id, done)
	if code != 409 || dig(out, "op", "outcome") != "blocked_by_policy" {
		t.Fatalf("held: %d %v", code, out)
	}
	if r, _ := e.d.GetTodo(ctx, id); r.DoneAt != nil {
		t.Fatal("held completion was written")
	}
	e.h.held = false
	done["op_id"] = "00000000-0000-4000-8000-000000000022"
	if code, out = e.do(t, &e.writer, "PATCH", "/todos/"+id, done); code != 200 {
		t.Fatalf("done: %d %v", code, out)
	}
	items, _ := e.d.ProjectTodoIntegrity(ctx, e.scope.ID)
	var manual []string
	for _, it := range items {
		if it.State == "pending" {
			t.Fatalf("pending follow-up: %+v", it)
		}
		manual = append(manual, it.Kind)
	}
	if len(manual) != 1 || manual[0] != "task_outcome" {
		t.Fatalf("manual follow-ups %v, want only the unobserved task_outcome", manual)
	}
}

func TestVerdicts(t *testing.T) {
	shown, untold := Verdicts(map[string]int{"a": 0, "b": 2}, 0, 1)
	if !shown["a"] || shown["b"] || untold {
		t.Fatalf("%v %v", shown, untold)
	}
	if _, untold = Verdicts(map[string]int{"a": 1}, 0, 1); !untold {
		t.Fatal("untold missed")
	}
}
