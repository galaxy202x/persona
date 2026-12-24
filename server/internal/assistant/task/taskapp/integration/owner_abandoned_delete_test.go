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
