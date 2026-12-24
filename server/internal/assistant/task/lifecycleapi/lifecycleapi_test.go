package lifecycleapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type stubCancelHost struct {
	readable bool
	called   bool
	gotID    string
	gotWhy   string
	gotVer   *int64
	err      error
}

func (h *stubCancelHost) TodosReadable(_ context.Context, w http.ResponseWriter) bool {
	if !h.readable {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	return h.readable
}

func (h *stubCancelHost) CancelAndReply(_ context.Context, w http.ResponseWriter, _ *http.Request, id, reason string, expectedVersion *int64) error {
	h.called, h.gotID, h.gotWhy, h.gotVer = true, id, reason, expectedVersion
	if h.err != nil {
		return h.err
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func TestServeCancelRoleAndValidation(t *testing.T) {
	t.Run("non-full role forbidden", func(t *testing.T) {
		h := &stubCancelHost{readable: true}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"reason":"dup"}`))
		req.Header.Set(assistantwire.RoleHeader, "readonly")
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusForbidden || h.called {
			t.Fatalf("got status=%d called=%v, want 403/false", rec.Code, h.called)
		}
	})

	t.Run("negative expected_version rejected", func(t *testing.T) {
		h := &stubCancelHost{readable: true}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"expected_version":-1}`))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusBadRequest || h.called {
			t.Fatalf("got status=%d called=%v, want 400/false", rec.Code, h.called)
		}
	})

	t.Run("overlong reason rejected", func(t *testing.T) {
		h := &stubCancelHost{readable: true}
		body := `{"reason":"` + strings.Repeat("a", 501) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(body))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusBadRequest || h.called {
			t.Fatalf("got status=%d called=%v, want 400/false", rec.Code, h.called)
		}
	})

	t.Run("version conflict returns 409 with current_version", func(t *testing.T) {
		h := &stubCancelHost{readable: true, err: db.NewTodoVersionConflict(2, 5)}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"reason":"obsolete","expected_version":2}`))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("got status %d, want 409", rec.Code)
		}
		var reply assistantwire.TodoVersionConflictReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Code != "version_conflict" || reply.CurrentVersion != 5 {
			t.Fatalf("unexpected conflict reply: %+v", reply)
		}
	})

	t.Run("investigation handoff guard returns 409", func(t *testing.T) {
		h := &stubCancelHost{
			readable: true,
			err:      i18n.ErrEnglish("assistant-tasks.investigation_handoff_open", i18n.Args{"finding": "Missing check", "parent_todo_id": "todo_parent", "finding_id": "f1"}),
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/cancel", strings.NewReader(`{"reason":"drop"}`))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		lifecycleapi.ServeCancel(h)(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("got status %d, want 409", rec.Code)
		}
		var reply struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Code != "outside_decision_pending" || !strings.Contains(reply.Error, "Complete or reassign the investigation finding") {
			t.Fatalf("unexpected investigation guard reply: %+v", reply)
		}
	})

	t.Run("catchup_in_progress maps to 409 on cancel and patch", func(t *testing.T) {
		for _, target := range []string{"/api/v1/todos/t1/cancel", "/api/v1/tasks/t1/cancel"} {
			h := &stubCancelHost{readable: true, err: db.ErrCatchupInProgress}
			req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"reason":"handback"}`))
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			lifecycleapi.ServeCancel(h)(rec, req)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"catchup_in_progress"`) {
				t.Fatalf("%s: got status=%d body=%s, want 409 catchup_in_progress", target, rec.Code, rec.Body.String())
			}
		}
		for _, target := range []string{"/api/v1/todos/t1", "/api/v1/tasks/t1"} {
			req := httptest.NewRequest(http.MethodPatch, target, nil)
			rec := httptest.NewRecorder()
			if !lifecycleapi.WriteEditCommonError(rec, req, db.ErrCatchupInProgress) {
				t.Fatalf("%s: WriteEditCommonError did not handle ErrCatchupInProgress", target)
			}
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"catchup_in_progress"`) {
				t.Fatalf("%s: got status=%d body=%s, want 409 catchup_in_progress", target, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("catchup_in_progress maps to 409 on delete", func(t *testing.T) {
		for _, target := range []string{"/api/v1/todos/t1", "/api/v1/tasks/t1"} {
			req := httptest.NewRequest(http.MethodDelete, target, nil)
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			handler := lifecycleapi.ServeDelete(
				func(context.Context, http.ResponseWriter) bool { return true },
				func(context.Context, http.ResponseWriter, *http.Request, string) error {
					return db.ErrCatchupInProgress
				},
				func(error) bool { return false },
				func(error) bool { return false },
				func(context.Context, string, error) {},
			)
			handler(rec, req)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"catchup_in_progress"`) {
				t.Fatalf("DELETE %s: got status=%d body=%s, want 409 catchup_in_progress", target, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestCollectCommitmentBlockersAndAutoClose(t *testing.T) {
	run := &assistantwire.TodoExternalRun{
		Source:    "ci.example",
		RunID:     "run-42",
		Status:    assistantwire.TodoExternalRunStatusRunning,
		URL:       "https://ci.example/runs/42",
		UpdatedAt: time.Now().UTC(),
	}
	blockers := lifecycleapi.CollectCommitmentBlockers(
		"running turn", "mac/s1",
		"waiting for review", "https://github.com/example/repo/pull/7",
		"", "",
		"", "", "",
		[]string{"https://github.com/example/repo/pull/7"},
		run,
		"gh pr checks 7",
	)
	if len(blockers) != 5 {
		t.Fatalf("expected 5 blockers (agent, wait, pr, run, watch), got %d: %+v", len(blockers), blockers)
	}
	blocked, summary := lifecycleapi.EvaluateAutoClose(blockers)
	if !blocked || !strings.Contains(summary, "Open pull request") || !strings.Contains(summary, "Active watch") {
		t.Fatalf("expected auto close blocked with rich summary, got blocked=%v summary=%q", blocked, summary)
	}

	terminalRun := &assistantwire.TodoExternalRun{
		Source: "ci.example",
		RunID:  "run-42",
		Status: assistantwire.TodoExternalRunStatusDone,
	}
	empty := lifecycleapi.CollectCommitmentBlockers("", "", "", "", "", "", "", "", "", nil, terminalRun, "")
	if len(empty) != 0 {
		t.Fatalf("expected 0 blockers for settled todo, got %+v", empty)
	}
	if blocked, _ := lifecycleapi.EvaluateAutoClose(empty); blocked {
		t.Fatal("expected auto close allowed with no blockers")
	}
}

func TestEvaluateManualCloseModes(t *testing.T) {
	blockers := []assistantwire.TodoCloseBlocker{
		{Kind: assistantwire.TodoCloseBlockerOpenPR, Summary: "Open pull request waiting to merge", Ref: "https://github.com/example/repo/pull/10"},
	}

	t.Run("strict blocks without force", func(t *testing.T) {
		rec := httptest.NewRecorder()
		_, _, _, handled := lifecycleapi.EvaluateManualClose(rec, "t1", true, true, blockers, false, "")
		if !handled || rec.Code != http.StatusConflict {
			t.Fatalf("got handled=%v status=%d, want true/409", handled, rec.Code)
		}
		var reply assistantwire.TodoCloseBlockedReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Code != "todo_close_blocked" || len(reply.Blockers) != 1 {
			t.Fatalf("unexpected blocked reply: %+v", reply)
		}
	})

	t.Run("strict allows with force and reason", func(t *testing.T) {
		rec := httptest.NewRecorder()
		forced, reason, warnings, handled := lifecycleapi.EvaluateManualClose(rec, "t1", true, true, blockers, true, "  merged manually  ")
		if handled || !forced || reason != "merged manually" || len(warnings) != 1 {
			t.Fatalf("got handled=%v forced=%v reason=%q warnings=%d", handled, forced, reason, len(warnings))
		}
	})

	t.Run("force without reason returns 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		_, _, _, handled := lifecycleapi.EvaluateManualClose(rec, "t1", true, true, blockers, true, "   ")
		if !handled || rec.Code != http.StatusBadRequest {
			t.Fatalf("got handled=%v status=%d, want true/400", handled, rec.Code)
		}
	})

	t.Run("owner non-strict warns without blocking", func(t *testing.T) {
		rec := httptest.NewRecorder()
		forced, _, warnings, handled := lifecycleapi.EvaluateManualClose(rec, "t1", true, false, blockers, false, "")
		if handled || forced || len(warnings) != 1 {
			t.Fatalf("got handled=%v forced=%v warnings=%d", handled, forced, len(warnings))
		}
	})

	t.Run("non-owner active-agent-only preserves legacy todo_close_active code", func(t *testing.T) {
		rec := httptest.NewRecorder()
		agentOnly := []assistantwire.TodoCloseBlocker{{Kind: assistantwire.TodoCloseBlockerActiveAgent, Summary: "running turn", Ref: "m1/s1"}}
		_, _, _, handled := lifecycleapi.EvaluateManualClose(rec, "t1", false, false, agentOnly, false, "")
		if !handled || rec.Code != http.StatusConflict {
			t.Fatalf("got handled=%v status=%d, want true/409", handled, rec.Code)
		}
		var reply assistantwire.TodoCloseBlockedReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Code != "todo_close_active" {
			t.Fatalf("got code %q, want todo_close_active", reply.Code)
		}
	})
}

type stubBatchDecisionStore struct {
	batchCalls int
	single     int
	rows       map[string][]db.TodoDecisionRow
	err        error
}

func (s *stubBatchDecisionStore) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	s.single++
	if s.err != nil {
		return nil, s.err
	}
	return s.rows[todoID], nil
}

func (s *stubBatchDecisionStore) ListTodoDecisionsByTodos(_ context.Context, todoIDs []string) (map[string][]db.TodoDecisionRow, error) {
	s.batchCalls++
	if s.err != nil {
		return nil, s.err
	}
	out := make(map[string][]db.TodoDecisionRow, len(todoIDs))
	for _, id := range todoIDs {
		out[id] = s.rows[id]
	}
	return out, nil
}

func TestOwnerReadCloseCtxAndDecisionSnapshot(t *testing.T) {
	fullReq := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	if !lifecycleapi.HasOwnerOutsideWithdraw(lifecycleapi.OwnerReadCloseCtx(context.Background(), fullReq)) {
		t.Fatal("expected full-role read to carry owner outside-withdraw flag")
	}
	extReq := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	extReq.Header.Set(assistantwire.RoleHeader, "extension")
	if lifecycleapi.HasOwnerOutsideWithdraw(lifecycleapi.OwnerReadCloseCtx(context.Background(), extReq)) {
		t.Fatal("expected extension read not to carry owner outside-withdraw flag")
	}

	st := &stubBatchDecisionStore{rows: map[string][]db.TodoDecisionRow{
		"t1": {{ID: "d1", TodoID: "t1", Source: db.DecisionManual, Choice: "Drop"}},
	}}
	observed := false
	ctx := lifecycleapi.PrefetchDecisions(context.Background(), st, []string{"t1", "t2"},
		func(_ context.Context, _ map[string][]db.TodoDecisionRow, _ func(context.Context) map[string][]db.TodoDecisionRow) {
			observed = true
		}, nil)
	if st.batchCalls != 1 || st.single != 0 || !observed {
		t.Fatalf("expected single batch decision query + observe, got batch=%d single=%d observed=%v", st.batchCalls, st.single, observed)
	}
	if !lifecycleapi.IsSilentGuard(ctx) {
		t.Fatal("expected PrefetchDecisions to set silent guard")
	}
	got, err := lifecycleapi.LiveDecisions(ctx, st, "t1", nil)
	if err != nil || len(got) != 1 || got[0].ID != "d1" || st.single != 0 {
		t.Fatalf("expected cached decision snapshot hit, got %+v err=%v single=%d", got, err, st.single)
	}
}

type stubVersionStore struct {
	row *db.TodoRow
}

func (s *stubVersionStore) GetTodo(_ context.Context, _ string) (*db.TodoRow, error) {
	return s.row, nil
}

func TestCheckCancelCASChecksPersistedVersionForSmallerAndLargerMismatch(t *testing.T) {
	st := &stubVersionStore{row: &db.TodoRow{ID: "t1", StateRevision: 2}}
	for _, bad := range []int64{1, 3} {
		v := bad
		err := lifecycleapi.CheckCancelCAS(context.Background(), st, "t1", &v, 2)
		if err == nil || !strings.Contains(err.Error(), "version") {
			t.Fatalf("expected version conflict for expected=%d current=2, got %v", bad, err)
		}
	}
	okVer := int64(2)
	if err := lifecycleapi.CheckCancelCAS(context.Background(), st, "t1", &okVer, 2); err != nil {
		t.Fatalf("matching version rejected: %v", err)
	}
	// Memory lags DB (memory=2, persisted=3): expected=2 must still hit persisted version_conflict.
	st.row.StateRevision = 3
	if err := lifecycleapi.CheckCancelCAS(context.Background(), st, "t1", &okVer, 2); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("expected persisted version conflict when memory lags DB, got %v", err)
	}
}
