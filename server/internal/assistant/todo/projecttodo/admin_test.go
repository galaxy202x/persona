package projecttodo

// The admin commands over HTTP, one whole synthetic lifecycle: scope, credentials, freeze, adopt (into memory),
// evidence, verification, approval, enable, open delivery, a create, stop, finalization (register, fence, check), mark
// stopped, facts, a catch-up approval, ownership, release, release verification, integrity, export.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func adminEnv(t *testing.T) (*fakeHost, *http.ServeMux, *db.DB) {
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
	reg := func(p string, fn http.HandlerFunc) { mux.HandleFunc(p, fn) }
	Routes(h, reg)
	AdminRoutes(h, reg)
	return h, mux, d
}

func adminDo(t *testing.T, mux *http.ServeMux, role, method, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	if body == nil {
		raw = nil
	}
	req := httptest.NewRequest(method, "/api/v1/project-todos-admin/scopes"+path, strings.NewReader(string(raw)))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	req.Header.Set(assistantwire.DeviceNameHeader, "owner-device-synth")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAdminTableMatchesWireList(t *testing.T) {
	var got []string
	for p := range (&server{}).adminTable() {
		got = append(got, p)
	}
	want := slices.Clone(assistantwire.ProjectTodoAdminRoutes)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("admin routes %v, wire list %v", got, want)
	}
}

func TestAdminLifecycle(t *testing.T) {
	h, mux, d := adminEnv(t)
	ctx := context.Background()
	ok := func(code int, out map[string]any) map[string]any {
		t.Helper()
		if code != 200 {
			t.Fatalf("admin call: %d %v", code, out)
		}
		return out
	}
	// Only a full device: a ptc_ principal, an extension or no role is refused before anything is read.
	for _, role := range []string{assistantwire.ProjectTodoRole, "extension", ""} {
		if code, out := adminDo(t, mux, role, "POST", "", map[string]any{"project": "p", "namespace": "n"}); code != 403 || dig(out, "error", "code") != "owner_only" {
			t.Fatalf("role %q: %d %v", role, code, out)
		}
	}
	sc := ok(adminDo(t, mux, "full", "POST", "", map[string]any{"project": "proj-synth", "namespace": "ns-synth"}))["scope_id"].(string)
	cred := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/credentials", map[string]any{"role": "writer"}))
	if !strings.HasPrefix(cred["token"].(string), "ptc_") {
		t.Fatalf("token %v", cred)
	}
	writer, _, _ := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(cred["token"].(string))), ptTestManager)
	freeze := db.FreezeRecord{FSha: db.Sha256Hex([]byte("ledger")), Entries: map[string]db.FreezeEntry{
		"1": {Sha: db.Sha256Hex([]byte("e1")), State: "open"}, "2": {Sha: db.Sha256Hex([]byte("e2")), State: "resolved"}}, A: []int{1}, X: []int{}, O: []int{2}}
	sSha := db.ScopeSplitDigest(freeze.A, freeze.X, freeze.O)
	ok(adminDo(t, mux, "full", "POST", "/"+sc+"/freeze", map[string]any{"freeze": freeze, "s_sha": sSha}))
	ad := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/adopt", map[string]any{"key": "ledger-issue:1", "title": "entry one", "f_sha": freeze.FSha, "s_sha": sSha}))
	todoID := dig(ad, "result", "todo_id").(string)
	if r, present := h.row(todoID); !present || r.Title != "entry one" {
		t.Fatal("adopt not in memory")
	}
	again := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/adopt", map[string]any{"key": "ledger-issue:1", "title": "entry one", "f_sha": freeze.FSha, "s_sha": sSha}))
	if again["evidence_id"] != ad["evidence_id"] {
		t.Fatalf("adopt rerun: %v vs %v", again, ad)
	}
	evs := ok(adminDo(t, mux, "full", "GET", "/"+sc+"/adopt-evidence", nil))["evidence"].([]any)
	if len(evs) != 1 {
		t.Fatalf("evidence %v", evs)
	}
	seal := testSeal([]string{ad["evidence_id"].(string)}, 2)
	ledger := map[string]any{"1": map[string]any{"ledger_entry_sha256": freeze.Entries["1"].Sha, "title": "entry one", "status": "open"}}
	v := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/verify", map[string]any{"ledger": ledger, "seal": seal}))
	seq := int(v["seq"].(float64))
	ok(adminDo(t, mux, "full", "POST", fmt.Sprintf("/%s/verify/%d/approve", sc, seq), map[string]any{"report_sha": db.Sha256Hex([]byte("report"))}))
	en := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/enable", map[string]any{"ledger": ledger, "f_sha": freeze.FSha, "seal": seal}))
	if en["status"] != "enabled" || en["delivery_gate"] != "closed" {
		t.Fatalf("enable: %v", en)
	}
	op := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/open-delivery", map[string]any{"entry_evidence_sha": db.Sha256Hex([]byte("entry"))}))
	gen := int64(op["generation"].(float64))
	// One create through the same mux, as the writer.
	e := ptEnv{h: h, mux: mux, d: d, scope: &db.ProjectTodoScope{ActiveBinding: writer.BindingID}, writer: writer}
	code, out := e.do(t, &e.writer, "POST", "/todos", map[string]any{"op_id": "00000000-0000-4000-8000-000000000031", "generation": gen,
		"source_type": "ledger-issue", "source_id": "3", "origin_ref": db.Sha256Hex([]byte("biz-3")), "title": "three"})
	if code != 200 || dig(out, "op", "outcome") != "created" {
		t.Fatalf("create: %d %v", code, out)
	}
	st := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/stop", map[string]any{}))
	if st["status"] != "stopped" || st["phase"] != "stopping" {
		t.Fatalf("stop: %v", st)
	}
	digest := st["scope_digest"].(string)
	fd := db.Sha256Hex([]byte("fd-1-1"))
	fin := map[string]any{"round": 1, "attempt": 1, "attempt_id": db.AttemptID(digest, 1, 1, fd), "digest": fd, "prev_sha256": db.FinalizeGenesis(digest)}
	if r := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/finalizations", fin)); r["outcome"] != "registered" {
		t.Fatalf("finalize: %v", r)
	}
	if r := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/finalizations/check", fin)); r["outcome"] != "same" {
		t.Fatalf("check: %v", r)
	}
	ok(adminDo(t, mux, "full", "POST", "/"+sc+"/mark-stopped", map[string]any{"handover_evidence_sha": db.Sha256Hex([]byte("e1-export"))}))
	e2 := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/handover-export", map[string]any{"kind": "E2"}))
	if entries := e2["entries"].([]any); len(entries) != 2 {
		t.Fatalf("final export entries: %v", entries)
	}
	facts := e2["facts_digest"].(string)
	plan := db.Sha256Hex([]byte("plan-1"))
	ap := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/approvals", map[string]any{"k": 1, "r": 1, "finalize_digest": fd, "e2_digest": e2["export_digest"].(string),
		"facts_digest": facts, "prev_approval_digest": db.ApprovalGenesis(digest), "plan_digest": plan}))
	apd := ap["approval_digest"].(string)
	if s := ok(adminDo(t, mux, "full", "GET", "/"+sc+"/approvals/"+apd, nil)); s["valid"] != true {
		t.Fatalf("approval status: %v", s)
	}
	own := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/owner", map[string]any{"owner_id": "catchup-synth"}))
	epoch := own["owner_epoch"].(float64)
	intent := db.Sha256Hex([]byte("release-intent-1"))
	ok(adminDo(t, mux, "full", "POST", "/"+sc+"/release", map[string]any{"owner_id": "catchup-synth", "owner_epoch": epoch, "release_intent_sha": intent,
		"approval_digest": apd, "round": 1, "finalize_digest": fd, "host_checks_sha": db.Sha256Hex([]byte("host"))}))
	if r := ok(adminDo(t, mux, "full", "POST", "/"+sc+"/release-verify", map[string]any{"n": 1, "release_intent_sha": intent, "verifier": "verifier-synth"})); r["outcome"] != "released" {
		t.Fatalf("verify: %v", r)
	}
	items := ok(adminDo(t, mux, "full", "GET", "/"+sc+"/integrity", nil))["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("integrity after release: %v", items)
	}
	ex := ok(adminDo(t, mux, "full", "GET", "/"+sc+"/export", nil))
	if dig(ex, "scope", "phase") != "ledger_released" || len(ex["ops"].([]any)) != 1 || len(ex["members"].([]any)) != 2 {
		t.Fatalf("export: %v", ex)
	}
	// Bad bodies and refusals keep their codes.
	if code, out := adminDo(t, mux, "full", "POST", "/"+sc+"/stop", map[string]any{"unknown": 1}); code != 400 || dig(out, "error", "code") != "invalid_body" {
		t.Fatalf("unknown field: %d %v", code, out)
	}
	if code, out := adminDo(t, mux, "full", "POST", "/"+sc+"/owner", map[string]any{"owner_id": "late"}); code != 409 || dig(out, "error", "code") != "ledger_released" {
		t.Fatalf("own after release: %d %v", code, out)
	}
}
