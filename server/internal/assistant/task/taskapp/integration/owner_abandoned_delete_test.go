package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type failingDeleteTodoStore struct {
	*repositorystore.Store
	failID string
}

func (f *failingDeleteTodoStore) DeleteTodo(ctx context.Context, id string) error {
	if id == f.failID {
		return errors.New("injected delete failure")
	}
	return f.Store.DeleteTodo(ctx, id)
}

type failingListDecisionsStore struct {
	*repositorystore.Store
	targetID    string
	failOnCall  int
	calls       int
	deleteCalls int
	putCounts   map[string]int
}

func (f *failingListDecisionsStore) ListTodoDecisions(ctx context.Context, todoID string, includeSuperseded bool) ([]db.TodoDecisionRow, error) {
	if todoID == f.targetID {
		f.calls++
		if f.failOnCall > 0 && f.calls == f.failOnCall {
			return nil, errors.New("injected transient ListTodoDecisions failure")
		}
	}
	return f.Store.ListTodoDecisions(ctx, todoID, includeSuperseded)
}

func (f *failingListDecisionsStore) DeleteTodo(ctx context.Context, id string) error {
	if id == f.targetID {
		f.deleteCalls++
	}
	return f.Store.DeleteTodo(ctx, id)
}

func (f *failingListDecisionsStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if f.putCounts != nil {
		f.putCounts[row.TodoID]++
	}
	return f.Store.PutTodoSupervision(ctx, row)
}

type testFindingRecord struct {
	ID                  string                        `json:"id"`
	Summary             string                        `json:"summary"`
	Next                string                        `json:"next"`
	Source              string                        `json:"source"`
	Disposition         map[string]any                `json:"disposition"`
	ReportedAt          time.Time                     `json:"reported_at"`
	OwnerAbandonments   map[string]db.TodoDecisionRow `json:"owner_abandoned_follow_ups,omitempty"`
	DeletedAbandonments map[string]string             `json:"deleted_abandoned_follow_ups,omitempty"`
}

type testInvestigationRecord struct {
	Version    uint64              `json:"version"`
	Confirmed  uint64              `json:"confirmed"`
	Round      int                 `json:"round"`
	ReportedAt time.Time           `json:"reported_at"`
	Items      []testFindingRecord `json:"items"`
}

func seedInvestigationParentAndFollowUps(
	t *testing.T,
	database *db.DB,
	store *repositorystore.Store,
	parentID string,
	findingID string,
	followUpIDs []string,
	parentClosed bool,
	now time.Time,
) {
	t.Helper()
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "owner", "tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	const nextAction = "Inspect the failing webhook retry logs"
	parentRow := db.TodoRow{
		ID: parentID, Title: "Investigate webhook retries", Origin: "owner",
		ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
	}
	if parentClosed {
		doneAt := now.Add(time.Minute)
		parentRow.DoneAt = &doneAt
		parentRow.DoneBy = db.DoneByReview
	}
	if err := database.CreateTodo(ctx, parentRow); err != nil {
		t.Fatal(err)
	}
	disp := map[string]any{"id": findingID}
	if len(followUpIDs) == 1 {
		disp["follow_up_todo_id"] = followUpIDs[0]
	} else {
		disp["follow_up_todo_ids"] = followUpIDs
	}
	inv := testInvestigationRecord{
		Version: 1, Confirmed: 1, Round: 0, ReportedAt: now,
		Items: []testFindingRecord{{
			ID: findingID, Summary: "Webhook retry logs missing", Next: nextAction,
			Source: "audit#1", Disposition: disp, ReportedAt: now,
		}},
	}
	invRaw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	state := "pending_review"
	if parentClosed {
		state = "accepted"
	}
	if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: parentID, Supervisor: "owner", State: state,
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`),
		InvestigationFindings: invRaw, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, fid := range followUpIDs {
		if _, err := database.GetTodo(ctx, fid); err == nil {
			continue
		}
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID: fid, Title: nextAction, Origin: "owner", PartOf: parentID,
			ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: fid, Supervisor: "owner", State: "pending_review",
			DoneWhen: []string{nextAction}, Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func insertOwnerCancelDecision(t *testing.T, database *db.DB, todoID, decisionID string, at time.Time) db.TodoDecisionRow {
	t.Helper()
	receipt := "todo:decision@" + at.UTC().Format(time.RFC3339Nano)
	d := db.TodoDecisionRow{
		ID: decisionID, TodoID: todoID, Question: "Continue the follow-up?",
		Choice: "Stop work", Source: db.DecisionCard,
		SourceMessage: receipt, AskID: receipt, CreatedAt: at.UTC(),
	}
	if _, err := database.InsertTodoDecision(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func deleteTodoHTTP(s *assistant.Service, todoID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/"+todoID, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func reviewTaskTool(t *testing.T, s *assistant.Service, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.Tool(t.Context(), assistant.ToolCall{
		Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: raw,
	})
}

func readPersistedInvestigation(t *testing.T, database *db.DB, parentID string) testInvestigationRecord {
	t.Helper()
	rows, err := database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == parentID {
			var inv testInvestigationRecord
			if err := json.Unmarshal(r.InvestigationFindings, &inv); err != nil {
				t.Fatal(err)
			}
			return inv
		}
	}
	t.Fatalf("supervision row for %s not found", parentID)
	return testInvestigationRecord{}
}

// TestOwnerAbandonedFollowUpDeleteOrderAndRestart verifies that a legitimately
// owner-abandoned investigation follow-up and its source parent can be deleted
// in either order without deadlocking or leaving dangling parent references,
// including across a service restart after child-first deletion.
func TestOwnerAbandonedFollowUpDeleteOrderAndRestart(t *testing.T) {
	t.Run("parent_first_then_child", func(t *testing.T) {
		for _, parentClosed := range []bool{false, true} {
			name := "open_parent"
			if parentClosed {
				name = "closed_parent"
			}
			t.Run(name, func(t *testing.T) {
				database, store := openTerminalTestDB(t)
				now := time.Now().UTC().Truncate(time.Second)
				seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, parentClosed, now)
				d := insertOwnerCancelDecision(t, database, "todo_child", "dec_stop", now.Add(time.Second))

				s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
				res := reviewTaskTool(t, s, map[string]any{
					"todo_id": "todo_child", "verdict": "cancelled",
					"owner_cancel_decision_id": d.ID, "note": "Owner confirmed cancellation.",
				})
				if res.IsError {
					t.Fatalf("owner cancel failed: %+v", res)
				}

				if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusOK {
					t.Fatalf("DELETE parent = %d %s, want 200", rec.Code, rec.Body.String())
				}
				if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusOK {
					t.Fatalf("DELETE child after parent = %d %s, want 200", rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("child_first_archives_on_open_parent_survives_restart_then_close_and_delete", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_child", "dec_stop", now.Add(time.Second))

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled",
			"owner_cancel_decision_id": d.ID, "note": "Owner confirmed cancellation.",
		})
		if res.IsError {
			t.Fatalf("owner cancel failed: %+v", res)
		}

		// Delete child first while parent is still open.
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE owner-abandoned child = %d %s, want 200", rec.Code, rec.Body.String())
		}
		// Child and cascaded todo_decisions are gone, while parent durably retains the abandonment + deleted marker.
		if _, err := database.GetTodo(t.Context(), "todo_child"); !errors.Is(err, db.ErrTodoNotFound) {
			t.Fatalf("child still exists after DELETE: %v", err)
		}
		if rows, err := database.ListTodoDecisions(t.Context(), "todo_child", false); err != nil || len(rows) != 0 {
			t.Fatalf("expected cascaded todo_decisions to be empty, got %+v %v", rows, err)
		}
		inv := readPersistedInvestigation(t, database, "todo_parent")
		if len(inv.Items) != 1 || inv.Items[0].OwnerAbandonments["todo_child"].ID != d.ID || inv.Items[0].DeletedAbandonments["todo_child"] != d.ID {
			t.Fatalf("parent missing durable archived abandonment: %+v", inv)
		}

		// Simulate hub restart with a fresh Service backed by the same Postgres DB.
		restarted := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		closeRes := reviewTaskTool(t, restarted, map[string]any{
			"todo_id": "todo_parent", "verdict": "accepted", "note": "All findings resolved or owner-abandoned.", "checks": []any{},
		})
		if closeRes.IsError {
			t.Fatalf("parent closeout after child delete + restart failed: %+v", closeRes)
		}
		if row, err := database.GetTodo(t.Context(), "todo_parent"); err != nil || row.DoneAt == nil {
			t.Fatalf("parent did not close after restart: %+v %v", row, err)
		}
		if rec := deleteTodoHTTP(restarted, "todo_parent"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE parent after child delete + restart = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("child_first_while_parent_closed_then_parent_delete", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, true, now)
		d := insertOwnerCancelDecision(t, database, "todo_child", "dec_stop", now.Add(time.Second))

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled",
			"owner_cancel_decision_id": d.ID, "note": "Owner confirmed cancellation.",
		}); res.IsError {
			t.Fatalf("owner cancel failed: %+v", res)
		}
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE child = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE closed parent after child = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})
}

// TestOwnerAbandonedFollowUpDeleteFailClosed verifies that unverified, open,
// pending, reopened, superseded, unauthorized-cancelled, and unarchived missing
// follow-ups remain strictly rejected with 409 Conflict on both child and parent DELETE.
func TestOwnerAbandonedFollowUpDeleteFailClosed(t *testing.T) {
	for _, scenario := range []string{
		"open", "pending_not_cancelled", "unauthorized_cancelled",
		"reopened_open", "reopened_recancelled", "superseded_cancelled",
	} {
		t.Run(scenario, func(t *testing.T) {
			database, store := openTerminalTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
			s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})

			switch scenario {
			case "open":
				// No abandonment, child remains open.
			case "pending_not_cancelled":
				// Recorded OwnerAbandonments on parent, but child is still open (DoneAt == nil).
				d := insertOwnerCancelDecision(t, database, "todo_child", "dec_pending", now.Add(time.Second))
				inv := readPersistedInvestigation(t, database, "todo_parent")
				inv.Items[0].OwnerAbandonments = map[string]db.TodoDecisionRow{"todo_child": d}
				raw, _ := json.Marshal(inv)
				if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
					TodoID: "todo_parent", Supervisor: "owner", State: "pending_review",
					DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: raw, UpdatedAt: now.Add(2 * time.Second),
				}); err != nil {
					t.Fatal(err)
				}
				s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			case "unauthorized_cancelled":
				if _, err := database.CancelTodo(t.Context(), "todo_child", "No owner decision", nil, now.Add(2*time.Second)); err != nil {
					t.Fatal(err)
				}
				s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			case "reopened_open", "reopened_recancelled":
				d := insertOwnerCancelDecision(t, database, "todo_child", "dec_old", now.Add(time.Second))
				if res := reviewTaskTool(t, s, map[string]any{
					"todo_id": "todo_child", "verdict": "cancelled",
					"owner_cancel_decision_id": d.ID, "note": "Cancelled once.",
				}); res.IsError {
					t.Fatalf("initial cancel failed: %+v", res)
				}
				reopenAt := now.Add(3 * time.Second)
				reopen := false
				if _, err := database.EditTodo(t.Context(), "todo_child", db.TodoEdit{Done: &reopen}, reopenAt); err != nil {
					t.Fatal(err)
				}
				if scenario == "reopened_recancelled" {
					if _, err := database.CancelTodo(t.Context(), "todo_child", "No new decision", nil, now.Add(4*time.Second)); err != nil {
						t.Fatal(err)
					}
				}
				s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			case "superseded_cancelled":
				d := insertOwnerCancelDecision(t, database, "todo_child", "dec_old", now.Add(time.Second))
				if res := reviewTaskTool(t, s, map[string]any{
					"todo_id": "todo_child", "verdict": "cancelled",
					"owner_cancel_decision_id": d.ID, "note": "Cancelled once.",
				}); res.IsError {
					t.Fatalf("initial cancel failed: %+v", res)
				}
				if _, err := database.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
					ID: "dec_replacement", TodoID: "todo_child", Question: d.Question,
					Choice: "Continue", Source: db.DecisionManual, SupersedesID: d.ID, CreatedAt: now.Add(3 * time.Second),
				}); err != nil {
					t.Fatal(err)
				}
			}

			if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusConflict {
				t.Fatalf("%s: DELETE child = %d %s, want 409", scenario, rec.Code, rec.Body.String())
			}
			if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusConflict {
				t.Fatalf("%s: DELETE parent = %d %s, want 409", scenario, rec.Code, rec.Body.String())
			}
			// Parent must not have acquired any DeletedAbandonments marker.
			if inv := readPersistedInvestigation(t, database, "todo_parent"); len(inv.Items[0].DeletedAbandonments) != 0 {
				t.Fatalf("%s: refused delete mutated DeletedAbandonments: %+v", scenario, inv.Items[0].DeletedAbandonments)
			}
		})
	}

	t.Run("unarchived_missing_followup_stays_fail_closed", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_child", "dec_pending", now.Add(time.Second))
		inv := readPersistedInvestigation(t, database, "todo_parent")
		// OwnerAbandonments present, but no DeletedAbandonments marker (child vanished outside guard).
		inv.Items[0].OwnerAbandonments = map[string]db.TodoDecisionRow{"todo_child": d}
		raw, _ := json.Marshal(inv)
		if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_parent", Supervisor: "owner", State: "pending_review",
			DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: raw, UpdatedAt: now.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.DeleteTodo(t.Context(), "todo_child"); err != nil {
			t.Fatal(err)
		}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusConflict {
			t.Fatalf("DELETE parent with unarchived missing child = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_parent", "verdict": "accepted", "note": "Should fail.", "checks": []any{},
		}); !res.IsError {
			t.Fatalf("parent closeout with unarchived missing child unexpectedly succeeded: %+v", res)
		}
	})
}

// TestOwnerAbandonedFollowUpMultiSplitAndMultiParentAndRollback verifies:
// 1) split follow-ups [c1, c2]: deleting abandoned c1 leaves parent blocked on open c2 until c2 resolves,
// 2) one follow-up referenced by two parents: partial abandonment blocks delete without mutating either parent,
// 3) DeleteTodo DB error rolls back DeletedAbandonments on the source parent.
func TestOwnerAbandonedFollowUpMultiSplitAndMultiParentAndRollback(t *testing.T) {
	t.Run("split_followups_one_abandoned_one_open", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_c1", "todo_c2"}, false, now)
		d1 := insertOwnerCancelDecision(t, database, "todo_c1", "dec_c1", now.Add(time.Second))

		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_c1", "verdict": "cancelled", "owner_cancel_decision_id": d1.ID, "note": "Stop c1",
		}); res.IsError {
			t.Fatalf("cancel c1 failed: %+v", res)
		}
		if rec := deleteTodoHTTP(s, "todo_c1"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE c1 = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if rec := deleteTodoHTTP(s, "todo_c2"); rec.Code != http.StatusConflict {
			t.Fatalf("DELETE open c2 = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusConflict {
			t.Fatalf("DELETE parent with open c2 = %d %s, want 409", rec.Code, rec.Body.String())
		}

		// Now abandon c2 too -> parent delete succeeds.
		d2 := insertOwnerCancelDecision(t, database, "todo_c2", "dec_c2", now.Add(2*time.Second))
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_c2", "verdict": "cancelled", "owner_cancel_decision_id": d2.ID, "note": "Stop c2",
		}); res.IsError {
			t.Fatalf("cancel c2 failed: %+v", res)
		}
		if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE parent after both abandoned = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("multi_parent_partial_refused_then_both_archived", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p1", "f1", []string{"todo_shared"}, false, now)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p2", "f2", []string{"todo_shared"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_shared", "dec_shared", now.Add(time.Second))

		// Abandon only on p1 manually and cancel child -> p2 still blocks child DELETE without mutating p1.
		inv1 := readPersistedInvestigation(t, database, "todo_p1")
		inv1.Items[0].OwnerAbandonments = map[string]db.TodoDecisionRow{"todo_shared": d}
		raw1, _ := json.Marshal(inv1)
		if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_p1", Supervisor: "owner", State: "pending_review",
			DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: raw1, UpdatedAt: now.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CancelTodo(t.Context(), "todo_shared", "Partial cancel", nil, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if rec := deleteTodoHTTP(s, "todo_shared"); rec.Code != http.StatusConflict {
			t.Fatalf("DELETE shared child with only p1 abandoned = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if inv := readPersistedInvestigation(t, database, "todo_p1"); len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("p1 was mutated despite p2 refusal: %+v", inv)
		}

		// Record matching abandonment on p2 as well -> child DELETE succeeds and archives on both p1 and p2.
		inv2 := readPersistedInvestigation(t, database, "todo_p2")
		inv2.Items[0].OwnerAbandonments = map[string]db.TodoDecisionRow{"todo_shared": d}
		raw2, _ := json.Marshal(inv2)
		if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_p2", Supervisor: "owner", State: "pending_review",
			DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: raw2, UpdatedAt: now.Add(3 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		s = newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if rec := deleteTodoHTTP(s, "todo_shared"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE shared child with both parents abandoned = %d %s, want 200", rec.Code, rec.Body.String())
		}
		for _, pid := range []string{"todo_p1", "todo_p2"} {
			if inv := readPersistedInvestigation(t, database, pid); inv.Items[0].DeletedAbandonments["todo_shared"] != d.ID {
				t.Fatalf("%s missing archived abandonment: %+v", pid, inv)
			}
			if rec := deleteTodoHTTP(s, pid); rec.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d %s, want 200", pid, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("delete_todo_db_error_rolls_back_parent_deleted_abandonment", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_child", "dec_stop", now.Add(time.Second))

		wrapped := &failingDeleteTodoStore{Store: store, failID: "todo_child"}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return wrapped }})
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled", "owner_cancel_decision_id": d.ID, "note": "Stop work",
		}); res.IsError {
			t.Fatalf("cancel failed: %+v", res)
		}
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code == http.StatusOK {
			t.Fatalf("expected injected DB error on DELETE child, got 200")
		}
		if inv := readPersistedInvestigation(t, database, "todo_parent"); len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("DeletedAbandonments was not rolled back on DeleteTodo error: %+v", inv)
		}
		if _, err := database.GetTodo(t.Context(), "todo_child"); err != nil {
			t.Fatalf("child missing after failed delete: %v", err)
		}
	})
}

// TestOwnerAbandonedFollowUpArchiveVerifyFailureRollback verifies that a transient
// ListTodoDecisions error during abandonment archival (after the deletion guard succeeds)
// fails closed, aborts DeleteTodo, rolls back any earlier parent archival markers, and
// succeeds cleanly once decision reads recover.
func TestOwnerAbandonedFollowUpArchiveVerifyFailureRollback(t *testing.T) {
	t.Run("single_parent_transient_second_read_aborts_delete_then_recovers", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_child", "dec_stop", now.Add(time.Second))

		wrapped := &failingListDecisionsStore{Store: store, targetID: "todo_child", putCounts: map[string]int{}}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return wrapped }})
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_child", "verdict": "cancelled", "owner_cancel_decision_id": d.ID, "note": "Stop work",
		}); res.IsError {
			t.Fatalf("cancel failed: %+v", res)
		}

		// Call #1 succeeds in receivedFindingsTransitionError; call #2 fails during archival.
		wrapped.calls = 0
		wrapped.failOnCall = 2
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code == http.StatusOK {
			t.Fatalf("DELETE child unexpectedly succeeded on transient archival read failure: %d %s", rec.Code, rec.Body.String())
		}
		if wrapped.deleteCalls != 0 {
			t.Fatalf("DeleteTodo was called %d times despite archival verification failure", wrapped.deleteCalls)
		}
		if _, err := database.GetTodo(t.Context(), "todo_child"); err != nil {
			t.Fatalf("child was deleted despite archival verification failure: %v", err)
		}
		if rows, err := database.ListTodoDecisions(t.Context(), "todo_child", false); err != nil || len(rows) == 0 {
			t.Fatalf("child decisions missing after aborted delete: %+v %v", rows, err)
		}
		if inv := readPersistedInvestigation(t, database, "todo_parent"); len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("parent acquired DeletedAbandonments on failed archival: %+v", inv)
		}

		// Once decision reads recover, retrying DELETE archives and removes the child cleanly.
		wrapped.failOnCall = 0
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusOK {
			t.Fatalf("retry DELETE child = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if wrapped.deleteCalls != 1 {
			t.Fatalf("DeleteTodo call count after retry = %d, want 1", wrapped.deleteCalls)
		}
		if inv := readPersistedInvestigation(t, database, "todo_parent"); inv.Items[0].DeletedAbandonments["todo_child"] != d.ID {
			t.Fatalf("parent missing archived abandonment after retry: %+v", inv)
		}
		if rec := deleteTodoHTTP(s, "todo_parent"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE parent after retry = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("multi_parent_transient_read_error_rolls_back_prior_parent_then_recovers", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p1", "f1", []string{"todo_shared"}, false, now)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_p2", "f2", []string{"todo_shared"}, false, now)
		d := insertOwnerCancelDecision(t, database, "todo_shared", "dec_shared", now.Add(time.Second))

		wrapped := &failingListDecisionsStore{Store: store, targetID: "todo_shared", putCounts: map[string]int{}}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return wrapped }})
		if res := reviewTaskTool(t, s, map[string]any{
			"todo_id": "todo_shared", "verdict": "cancelled", "owner_cancel_decision_id": d.ID, "note": "Stop shared",
		}); res.IsError {
			t.Fatalf("cancel shared child failed: %+v", res)
		}

		// Calls #1 and #2 pass the guard for both parents; call #3 archives todo_p1;
		// call #4 fails transiently while verifying todo_p2, forcing rollback of todo_p1.
		wrapped.calls = 0
		wrapped.putCounts = map[string]int{}
		wrapped.failOnCall = 4
		if rec := deleteTodoHTTP(s, "todo_shared"); rec.Code == http.StatusOK {
			t.Fatalf("DELETE shared child unexpectedly succeeded on second-parent archival failure: %d %s", rec.Code, rec.Body.String())
		}
		if wrapped.deleteCalls != 0 {
			t.Fatalf("DeleteTodo was called %d times despite multi-parent archival failure", wrapped.deleteCalls)
		}
		if wrapped.putCounts["todo_p1"] < 2 {
			t.Fatalf("expected todo_p1 archive write + rollback write, got %d PutTodoSupervision calls", wrapped.putCounts["todo_p1"])
		}
		if _, err := database.GetTodo(t.Context(), "todo_shared"); err != nil {
			t.Fatalf("shared child missing after aborted delete: %v", err)
		}
		for _, pid := range []string{"todo_p1", "todo_p2"} {
			if inv := readPersistedInvestigation(t, database, pid); len(inv.Items[0].DeletedAbandonments) != 0 {
				t.Fatalf("%s retained DeletedAbandonments after rollback: %+v", pid, inv)
			}
		}

		// Recover decision reads and retry DELETE: both parents archive and child deletes cleanly.
		wrapped.failOnCall = 0
		if rec := deleteTodoHTTP(s, "todo_shared"); rec.Code != http.StatusOK {
			t.Fatalf("retry DELETE shared child = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if wrapped.deleteCalls != 1 {
			t.Fatalf("DeleteTodo call count after retry = %d, want 1", wrapped.deleteCalls)
		}
		for _, pid := range []string{"todo_p1", "todo_p2"} {
			if inv := readPersistedInvestigation(t, database, pid); inv.Items[0].DeletedAbandonments["todo_shared"] != d.ID {
				t.Fatalf("%s missing archived abandonment after retry: %+v", pid, inv)
			}
			if rec := deleteTodoHTTP(s, pid); rec.Code != http.StatusOK {
				t.Fatalf("DELETE %s after retry = %d %s, want 200", pid, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("met_finding_parent_without_abandonment_not_blocked_during_cancelled_delete", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "logs", []string{"todo_child"}, false, now)
		const nextAction = "Inspect the failing webhook retry logs"
		// Mark the finding's criterion supervisor-met on the child, then cancel without OwnerAbandonments.
		if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_child", Supervisor: "owner", State: "pending_review",
			DoneWhen: []string{nextAction},
			Criteria: []db.TodoCriterion{{Criterion: nextAction, State: "met", Evidence: "checked", By: "supervisor:owner"}},
			Reviews:  json.RawMessage(`[]`), UpdatedAt: now.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CancelTodo(t.Context(), "todo_child", "Already verified", nil, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
		if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != http.StatusOK {
			t.Fatalf("DELETE cancelled child already covered by met criterion = %d %s, want 200", rec.Code, rec.Body.String())
		}
		if inv := readPersistedInvestigation(t, database, "todo_parent"); len(inv.Items[0].DeletedAbandonments) != 0 {
			t.Fatalf("covered parent unexpectedly gained DeletedAbandonments: %+v", inv)
		}
	})
}
