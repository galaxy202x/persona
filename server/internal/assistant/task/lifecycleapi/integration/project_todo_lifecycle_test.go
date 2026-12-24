package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
)

type ptLifecycleEnv struct {
	d      *db.DB
	svc    *assistant.Service
	scope  *db.ProjectTodoScope
	writer db.ProjectTodoPrincipal
	reader db.ProjectTodoPrincipal
	mgr    string
}

func newPTLifecycleEnv(t *testing.T) *ptLifecycleEnv {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := context.Background()
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	d.SetProjectTodoNotesKey([]byte("fictitious-isolated-test-key-not-a-secret"))

	const mgr = "mgr-synth"
	sc, err := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", mgr, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, wtok, err := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoWriter, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	_, rtok, err := d.IssueProjectTodoCredential(ctx, sc.ID, db.ProjectTodoReader, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	fr := db.FreezeRecord{
		FSha:    db.Sha256Hex([]byte("frozen-ledger-synth")),
		Entries: map[string]db.FreezeEntry{"1": {Sha: db.Sha256Hex([]byte("entry-1")), State: "resolved"}},
		A:       []int{},
		X:       []int{},
		O:       []int{1},
	}
	if _, err := d.FreezeProjectTodoScope(ctx, sc.ID, fr, db.ScopeSplitDigest(fr.A, fr.X, fr.O), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	seal := db.SealRecord{
		IdentityTail:    db.Sha256Hex([]byte("id-tail")),
		LocatorTail:     db.Sha256Hex([]byte("loc-tail")),
		EvidenceListSha: db.EvidenceListDigest(nil),
		Floor:           1,
	}
	vr, err := d.VerifyProjectTodoScope(ctx, sc.ID, nil, seal, nil, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ApproveProjectTodoVerification(ctx, sc.ID, vr.Seq, db.Sha256Hex([]byte("report")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if err := d.EnableProjectTodoScope(ctx, sc.ID, nil, fr.FSha, seal, nil, "owner-synth"); err != nil {
		t.Fatal(err)
	}
	if err := d.OpenProjectTodoDelivery(ctx, sc.ID, db.Sha256Hex([]byte("entry-ev")), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	sc, err = d.ProjectTodoScopeByID(ctx, sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	wp, ok, err := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(wtok)), mgr)
	if err != nil || !ok {
		t.Fatalf("lookup writer: %v %v", ok, err)
	}
	rp, ok, err := d.LookupProjectTodoCredential(ctx, db.Sha256Hex([]byte(rtok)), mgr)
	if err != nil || !ok {
		t.Fatalf("lookup reader: %v %v", ok, err)
	}
	env := &ptLifecycleEnv{d: d, scope: sc, writer: wp, reader: rp, mgr: mgr}
	t.Cleanup(func() {
		if env.svc != nil {
			env.svc.Close()
			env.svc = nil
		}
	})
	env.restartService(t)
	return env
}

func (e *ptLifecycleEnv) restartService(t *testing.T) {
	t.Helper()
	if e.svc != nil {
		e.svc.Close()
	}
	st := repositorystore.New(e.d)
	svc := assistant.New(assistant.Options{
		ID:      e.mgr,
		Hub:     stubHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	if rec := doJSON(svc, http.MethodGet, "/api/v1/todos", "", "full"); rec.Code != http.StatusOK {
		t.Fatalf("load todos: %d %s", rec.Code, rec.Body.String())
	}
	e.svc = svc
}

func (e *ptLifecycleEnv) ptDo(t *testing.T, p db.ProjectTodoPrincipal, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/project-todos/"+e.scope.ActiveBinding+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistantwire.RoleHeader, assistantwire.ProjectTodoRole)
	req.Header.Set(assistantwire.ProjectTodoCredentialHeader, p.CredentialID)
	req.Header.Set(assistantwire.ProjectTodoGenerationHeader, fmt.Sprint(p.Generation))
	req.Header.Set(assistantwire.ProjectTodoRoleHeader, p.Role)
	req.Header.Set(assistantwire.ProjectTodoBindingHeader, p.BindingID)
	req.Header.Set(assistantwire.ProjectTodoManagerHeader, p.ManagerID)
	rec := httptest.NewRecorder()
	e.svc.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s (%d): invalid json %q: %v", method, path, rec.Code, rec.Body.String(), err)
	}
	return rec.Code, out
}

func (e *ptLifecycleEnv) adminDo(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := doJSON(e.svc, method, "/api/v1/project-todos-admin/scopes/"+e.scope.ID+path, body, "full")
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("admin %s %s (%d): %q: %v", method, path, rec.Code, rec.Body.String(), err)
	}
	return rec.Code, out
}

func (e *ptLifecycleEnv) createMappedTodo(t *testing.T, opID string, num int, title, notes string) (todoID, inst string) {
	t.Helper()
	body := fmt.Sprintf(`{"op_id":%q,"generation":%d,"source_type":"ledger-issue","source_id":"%d","origin_ref":%q,"title":%q,"notes":%q}`,
		opID, e.scope.Generation, num, db.Sha256Hex([]byte(fmt.Sprintf("biz-%d", num))), title, notes)
	code, out := e.ptDo(t, e.writer, http.MethodPost, "/todos", body)
	if code != http.StatusOK {
		t.Fatalf("create %d: status=%d body=%v", num, code, out)
	}
	res := out["op"].(map[string]any)["result"].(map[string]any)
	return res["todo_id"].(string), res["instance_ref"].(string)
}

func TestProjectTodoCancelUnderCatchupClaimReturns409(t *testing.T) {
	e := newPTLifecycleEnv(t)
	ctx := context.Background()
	id, _ := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000011", 11, "handback cancel target", "notes-11")

	sc, err := e.d.StopProjectTodoScope(ctx, e.scope.ID, "owner-synth", "")
	if err != nil {
		t.Fatal(err)
	}
	e.scope = sc
	fd := db.Sha256Hex([]byte("fd-1-1"))
	if _, err := e.d.RegisterFinalization(ctx, sc.ID, db.Finalization{
		Round: 1, Attempt: 1, Digest: fd, PrevSha: db.FinalizeGenesis(sc.Digest),
		AttemptID: db.AttemptID(sc.Digest, 1, 1, fd),
	}, "plugin-synth"); err != nil {
		t.Fatal(err)
	}
	code, e1 := e.adminDo(t, http.MethodPost, "/handover-export", `{"kind":"E1"}`)
	if code != http.StatusOK {
		t.Fatalf("E1 export: %d %v", code, e1)
	}
	if err := e.d.MarkProjectTodoStopped(ctx, sc.ID, e1["export_digest"].(string), "owner-synth"); err != nil {
		t.Fatal(err)
	}
	code, e2 := e.adminDo(t, http.MethodPost, "/handover-export", `{"kind":"E2"}`)
	if code != http.StatusOK {
		t.Fatalf("E2 export: %d %v", code, e2)
	}
	ap, err := e.d.RegisterApproval(ctx, sc.ID, db.Approval{
		K: 1, R: 1, FinalizeDigest: fd,
		E2Digest:     e2["export_digest"].(string),
		FactsDigest:  e2["facts_digest"].(string),
		PrevApproval: db.ApprovalGenesis(sc.Digest),
		PlanDigest:   db.Sha256Hex([]byte("plan-synth")),
	}, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := e.d.AcquireReleaseOwnership(ctx, sc.ID, "catchup-synth")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.OpenCatchupClaim(ctx, sc.ID, db.ClaimOpen{
		OwnerID: "catchup-synth", Epoch: epoch, Mode: db.CatchupWrite,
		ApprovalDigest: ap.Digest, PlanDigest: ap.PlanDigest, Item: 1,
	}); err != nil {
		t.Fatal(err)
	}

	for _, call := range []struct {
		method, target, body string
	}{
		{http.MethodPost, "/api/v1/todos/" + id + "/cancel", `{"reason":"cancel during handback"}`},
		{http.MethodPost, "/api/v1/tasks/" + id + "/cancel", `{"reason":"cancel during handback"}`},
		{http.MethodPatch, "/api/v1/todos/" + id, `{"title":"edit todo during handback"}`},
		{http.MethodPatch, "/api/v1/tasks/" + id, `{"title":"edit task during handback"}`},
		{http.MethodDelete, "/api/v1/todos/" + id, ``},
		{http.MethodDelete, "/api/v1/tasks/" + id, ``},
	} {
		rec := doJSON(e.svc, call.method, call.target, call.body, "full")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"catchup_in_progress"`) {
			t.Fatalf("%s %s under claim: status=%d body=%s, want 409 catchup_in_progress", call.method, call.target, rec.Code, rec.Body.String())
		}
	}
	row, err := e.d.GetTodo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt != nil || row.DoneBy != "" || row.Title != "handback cancel target" {
		t.Fatalf("row mutated despite catch-up fence: %+v", row)
	}
}

func TestProjectTodoCompletionRefusedOnCloseBlockers(t *testing.T) {
	ctx := context.Background()

	assertRefusedIdempotent := func(t *testing.T, e *ptLifecycleEnv, num int, id, inst, opID, wantTitle, wantNotes string) {
		t.Helper()
		patchBody := fmt.Sprintf(`{"op_id":%q,"generation":%d,"source_key":"ledger-issue:%d","instance_id":%q,"base_version":1,"set":{"title":"partial overwrite","notes":"partial notes","status":"done"}}`,
			opID, e.scope.Generation, num, inst)
		code, first := e.ptDo(t, e.writer, http.MethodPatch, "/todos/"+id, patchBody)
		if code != http.StatusConflict {
			t.Fatalf("first completion attempt: status=%d body=%v, want 409", code, first)
		}
		op, _ := first["op"].(map[string]any)
		if op == nil || op["outcome"] != "blocked_by_policy" {
			t.Fatalf("expected recorded outcome blocked_by_policy, got %v", first)
		}
		res, _ := op["result"].(map[string]any)
		if res == nil || res["code"] != "blocked_by_policy" {
			t.Fatalf("expected result.code=blocked_by_policy, got %v", res)
		}
		identity, _ := op["op_identity"].(string)

		// Verify zero partial write in both Postgres and integration GET.
		row, err := e.d.GetTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt != nil || row.Title != wantTitle || row.Notes != wantNotes {
			t.Fatalf("partial write leaked into DB: done_at=%v title=%q notes=%q", row.DoneAt, row.Title, row.Notes)
		}
		gcode, got := e.ptDo(t, e.writer, http.MethodGet, "/todos/"+id, "")
		if gcode != http.StatusOK || got["status"] != "open" || got["title"] != wantTitle || got["notes"] != wantNotes || got["version"].(float64) != 1 {
			t.Fatalf("GET after refused completion: status=%d body=%v", gcode, got)
		}

		// Retry with the same op_id must return the exact same deterministic refusal.
		code2, retry := e.ptDo(t, e.writer, http.MethodPatch, "/todos/"+id, patchBody)
		if code2 != http.StatusConflict {
			t.Fatalf("retry same op_id: status=%d body=%v, want 409", code2, retry)
		}
		op2, _ := retry["op"].(map[string]any)
		if op2 == nil || op2["outcome"] != "blocked_by_policy" || op2["op_identity"] != identity {
			t.Fatalf("retry op mismatch: got %v, want identity %q", retry, identity)
		}
		qcode, qout := e.ptDo(t, e.writer, http.MethodGet, "/ops/"+opID+"?identity="+identity, "")
		if qcode != http.StatusOK || qout["outcome"] != "blocked_by_policy" {
			t.Fatalf("op query: status=%d body=%v", qcode, qout)
		}
	}

	t.Run("external_wait", func(t *testing.T) {
		e := newPTLifecycleEnv(t)
		id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000101", 21, "wait item", "wait notes")
		if rec := doJSON(e.svc, http.MethodPatch, "/api/v1/todos/"+id, `{"waiting_kind":"external","waiting_on":"vendor deployment"}`, "full"); rec.Code != http.StatusOK {
			t.Fatalf("set external wait: %d %s", rec.Code, rec.Body.String())
		}
		assertRefusedIdempotent(t, e, 21, id, inst, "00000000-0000-4000-8000-000000000102", "wait item", "wait notes")

		// Once external wait is cleared, a fresh op_id completes the to-do.
		if rec := doJSON(e.svc, http.MethodPatch, "/api/v1/todos/"+id, `{"waiting_kind":""}`, "full"); rec.Code != http.StatusOK {
			t.Fatalf("clear external wait: %d %s", rec.Code, rec.Body.String())
		}
		doneBody := fmt.Sprintf(`{"op_id":"00000000-0000-4000-8000-000000000103","generation":%d,"source_key":"ledger-issue:21","instance_id":%q,"base_version":1,"set":{"status":"done"}}`,
			e.scope.Generation, inst)
		if code, out := e.ptDo(t, e.writer, http.MethodPatch, "/todos/"+id, doneBody); code != http.StatusOK || out["op"].(map[string]any)["outcome"] != "updated" {
			t.Fatalf("complete after wait cleared: %d %v", code, out)
		}
	})

	t.Run("runtime_external_wait", func(t *testing.T) {
		e := newPTLifecycleEnv(t)
		id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000111", 22, "runtime wait item", "runtime wait notes")
		if err := e.d.PutSetting(ctx, db.TodoStagesKey, map[string]any{
			id: map[string]any{
				"phase": "waiting",
				"wait_state": map[string]any{
					"waiting_on":  "external",
					"reason":      "Waiting for upstream release tag",
					"wait_target": map[string]any{"kind": "url", "ref": "https://example.com/releases/1"},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		e.restartService(t)
		assertRefusedIdempotent(t, e, 22, id, inst, "00000000-0000-4000-8000-000000000112", "runtime wait item", "runtime wait notes")
	})

	t.Run("open_pr", func(t *testing.T) {
		e := newPTLifecycleEnv(t)
		id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000201", 23, "pr item", "pr notes")
		prURL := "https://github.com/example/repo/pull/42"
		if err := e.d.PutSetting(ctx, db.TodoStagesKey, map[string]any{
			id: map[string]any{
				"stage": "review",
				"pr":    prURL,
				"pr_status": map[string]any{
					"url":        prURL,
					"state":      "open",
					"draft":      false,
					"checked_at": time.Now().UTC(),
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		e.restartService(t)
		assertRefusedIdempotent(t, e, 23, id, inst, "00000000-0000-4000-8000-000000000202", "pr item", "pr notes")
	})

	t.Run("external_run", func(t *testing.T) {
		e := newPTLifecycleEnv(t)
		id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000301", 24, "run item", "run notes")
		runBody := fmt.Sprintf(`{"source":"ci.example","run_id":"run-24","status":"running","summary":"Pipeline running","url":"https://ci.example/24","updated_at":%q}`,
			time.Now().UTC().Format(time.RFC3339))
		if rec := doJSON(e.svc, http.MethodPut, "/api/v1/todos/"+id+"/external-run", runBody, "full"); rec.Code != http.StatusOK {
			t.Fatalf("bind external run: %d %s", rec.Code, rec.Body.String())
		}
		assertRefusedIdempotent(t, e, 24, id, inst, "00000000-0000-4000-8000-000000000302", "run item", "run notes")

		// Once external run finishes, completion succeeds.
		doneRunBody := fmt.Sprintf(`{"source":"ci.example","run_id":"run-24","status":"done","summary":"Pipeline passed","url":"https://ci.example/24","updated_at":%q}`,
			time.Now().UTC().Add(time.Second).Format(time.RFC3339))
		if rec := doJSON(e.svc, http.MethodPut, "/api/v1/todos/"+id+"/external-run", doneRunBody, "full"); rec.Code != http.StatusOK {
			t.Fatalf("finish external run: %d %s", rec.Code, rec.Body.String())
		}
		doneBody := fmt.Sprintf(`{"op_id":"00000000-0000-4000-8000-000000000303","generation":%d,"source_key":"ledger-issue:24","instance_id":%q,"base_version":1,"set":{"status":"done"}}`,
			e.scope.Generation, inst)
		if code, out := e.ptDo(t, e.writer, http.MethodPatch, "/todos/"+id, doneBody); code != http.StatusOK || out["op"].(map[string]any)["outcome"] != "updated" {
			t.Fatalf("complete after external run done: %d %v", code, out)
		}
	})

	t.Run("active_watch", func(t *testing.T) {
		e := newPTLifecycleEnv(t)
		id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000401", 25, "watch item", "watch notes")
		now := time.Now().UTC()
		reviews, err := json.Marshal([]map[string]any{{
			"at":      now,
			"verdict": "parked",
			"reason":  "Monitoring deployment rollout",
			"until":   now.Add(time.Hour),
			"evidence": map[string]any{
				"kind": "watch",
				"watch": map[string]any{
					"machine":    "server",
					"command":    "check-rollout",
					"interval_s": 300,
					"timeout_s":  30,
					"trigger":    "exit_code",
				},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.d.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID:    id,
			State:     "parked",
			Round:     1,
			Reviews:   reviews,
			UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		e.restartService(t)
		assertRefusedIdempotent(t, e, 25, id, inst, "00000000-0000-4000-8000-000000000402", "watch item", "watch notes")
	})
}

func TestProjectTodoOwnerCancelReadsAsDoneAndAdvancesVersion(t *testing.T) {
	e := newPTLifecycleEnv(t)
	id, inst := e.createMappedTodo(t, "00000000-0000-4000-8000-000000000501", 26, "cancel status quo", "cancel notes")

	// Owner cancels via main's direct cancel endpoint.
	rec := doJSON(e.svc, http.MethodPost, "/api/v1/todos/"+id+"/cancel", `{"reason":"owner cancelled"}`, "full")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel todo: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Integration GET and list read the cancelled to-do as status="done" with version bumped from 1 to 2.
	code, got := e.ptDo(t, e.writer, http.MethodGet, "/todos/"+id, "")
	if code != http.StatusOK || got["status"] != "done" || got["version"].(float64) != 2 {
		t.Fatalf("GET after owner cancel: status=%d body=%v, want 200 status=done version=2", code, got)
	}
	lcode, list := e.ptDo(t, e.reader, http.MethodGet, "/todos", "")
	if lcode != http.StatusOK || list["count"].(float64) != 1 {
		t.Fatalf("list after owner cancel: status=%d body=%v", lcode, list)
	}
	member := list["members"].([]any)[0].(map[string]any)
	if member["status"] != "done" || member["version"].(float64) != 2 {
		t.Fatalf("list member after owner cancel: %v, want status=done version=2", member)
	}

	// An integration update carrying stale base_version=1 is refused with 409 version_conflict (current_version=2).
	staleBody := fmt.Sprintf(`{"op_id":"00000000-0000-4000-8000-000000000502","generation":%d,"source_key":"ledger-issue:26","instance_id":%q,"base_version":1,"set":{"title":"stale overwrite"}}`,
		e.scope.Generation, inst)
	ucode, uout := e.ptDo(t, e.writer, http.MethodPatch, "/todos/"+id, staleBody)
	if ucode != http.StatusConflict {
		t.Fatalf("stale update after owner cancel: status=%d body=%v, want 409", ucode, uout)
	}
	op, _ := uout["op"].(map[string]any)
	res, _ := op["result"].(map[string]any)
	if op == nil || op["outcome"] != "version_conflict" || res["current_version"].(float64) != 2 {
		t.Fatalf("expected version_conflict current_version=2, got %v", uout)
	}
}
