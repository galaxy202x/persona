package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

type coldHandoffStore struct {
	*dispositionTestStore
}

func (s *coldHandoffStore) TodoDetailsByID(_ context.Context, ids []string) ([]db.TodoDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoDetail, 0, len(ids))
	for _, id := range ids {
		row, ok := s.todos[id]
		if !ok {
			continue
		}
		d := db.TodoDetail{ID: id, Notes: row.Notes}
		if sup, ok := s.sups[id]; ok {
			d.Ledger, _ = json.Marshal(sup)
		}
		out = append(out, d)
	}
	return out, nil
}

type guardedCancelRaceStore struct {
	*dispositionTestStore
	beforeLock func()
}

func (s *guardedCancelRaceStore) CancelTodoGuarded(
	ctx context.Context,
	id, reason string,
	expectedVersion *int64,
	updatedAt time.Time,
	guard func(ctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow, decisions []db.TodoDecisionRow) error,
) (*db.TodoRow, error) {
	if s.beforeLock != nil {
		s.beforeLock()
	}
	s.mu.Lock()
	cur, ok := s.todos[id]
	if !ok {
		s.mu.Unlock()
		return nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(expectedVersion, cur.StateRevision); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var sup *db.TodoSupervisionRow
	if row, ok := s.sups[id]; ok {
		cp := row
		sup = &cp
	}
	decisions := []db.TodoDecisionRow{}
	for _, d := range s.decisions {
		if d.TodoID == id && d.SupersededBy == "" {
			decisions = append(decisions, d)
		}
	}
	s.mu.Unlock()
	if guard != nil {
		if err := guard(ctx, cur, sup, decisions); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur = s.todos[id]
	cur.ProjectCancelled(reason, updatedAt)
	s.todos[id] = cur
	cp := cur
	return &cp, nil
}

type reviewCancelRaceStore struct {
	*dispositionTestStore
	beforeCheckTx func()
}

func (s *reviewCancelRaceStore) ReviewTodo(
	ctx context.Context,
	id, reason string,
	accepted bool,
	at time.Time,
	review *db.TodoSupervisionRow,
	notice *db.FeedRow,
	expected db.TodoReviewGuard,
	guard func() error,
) (*db.TodoRow, bool, error) {
	if s.beforeCheckTx != nil {
		s.beforeCheckTx()
	}
	return s.dispositionTestStore.ReviewTodo(ctx, id, reason, accepted, at, review, notice, expected, guard)
}

func handoffAcceptanceFixture(t *testing.T, withoutCriteria bool) *dispositionFixture {
	t.Helper()
	fx := newDispositionFixture(t)
	doneWhen := []string{"Regression passes"}
	if withoutCriteria {
		doneWhen = nil
	}
	fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit report", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
		InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Missing validation","next":"Repair request validation","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
	})
	// No part_of or title match: the exact next action is bound only through notes.
	fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Complete the repair", Notes: "Repair request validation", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review", DoneWhen: doneWhen,
	})
	return fx
}

func TestInvestigationHandoffOwnerPass(t *testing.T) {
	for _, via := range []string{"http", "task_decided", "already_closed", "supervisor", "http_no_criteria", "task_decided_no_criteria", "already_closed_no_criteria", "supervisor_no_criteria"} {
		t.Run(via, func(t *testing.T) {
			fx := handoffAcceptanceFixture(t, strings.HasSuffix(via, "_no_criteria"))
			via = strings.TrimSuffix(via, "_no_criteria")
			result := fx.tool("conv1", "task_review", map[string]any{
				"todo_id": "todo_receiver", "verdict": "accepted", "user_check": via != "supervisor",
				"note":   "Verified the repair and its regression.",
				"checks": []map[string]any{{"criterion": "Regression passes", "met": true, "evidence": "Targeted regression passed"}},
			})
			if result.IsError {
				t.Fatalf("supervisor acceptance: %+v", result)
			}
			if via != "supervisor" {
				asked, _, open := fx.readAsk("todo_receiver")
				if !open {
					t.Fatal("missing owner verification round")
				}
				if via == "already_closed" {
					// Recover a persisted legacy closure whose owner verification is unfinished.
					row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
					if err != nil {
						t.Fatal(err)
					}
					at := time.Now().UTC()
					row.DoneAt, row.DoneBy = &at, db.DoneByReview
					fx.store.mu.Lock()
					fx.store.todos[row.ID] = *row
					fx.store.mu.Unlock()
					fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
				}
				if via == "task_decided" {
					if got := fx.tool("conv1", "task_decided", map[string]any{"todo_id": "todo_receiver", "option": "Pass", "said": "Looks good, passed"}); got.IsError {
						t.Fatalf("spoken Pass: %+v", got)
					}
				} else {
					code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/accept", map[string]any{"asked_at": asked})
					if code != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
						t.Fatalf("owner Pass: %d %s", code, body)
					}
				}
			}
			row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview {
				t.Fatalf("receiver did not close by review: %+v, %v", row, err)
			}
			if _, _, open := fx.readAsk("todo_receiver"); open {
				t.Fatal("owner verification remains open")
			}
		})
	}
}

func TestInvestigationHandoffBareCompletionBlocked(t *testing.T) {
	for _, via := range []string{"todo_complete", "task_complete", "manual", "todo_complete_no_criteria", "task_complete_no_criteria", "manual_no_criteria"} {
		t.Run(via, func(t *testing.T) {
			fx := handoffAcceptanceFixture(t, strings.HasSuffix(via, "_no_criteria"))
			via = strings.TrimSuffix(via, "_no_criteria")
			if via == "manual" {
				code, body := fx.httpJSON(http.MethodPatch, "/api/v1/todos/todo_receiver", map[string]any{"done": true})
				var response struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(body, &response); err != nil {
					t.Fatal(err)
				}
				if code != http.StatusConflict || response.Code != "outside_decision_pending" || !strings.Contains(response.Error, "Complete or reassign the investigation finding") {
					t.Fatalf("manual completion allowed: %d %s", code, body)
				}
			} else if got := fx.tool("conv1", via, map[string]any{"id": "todo_receiver"}); !got.IsError || len(got.Content) == 0 || !strings.Contains(got.Content[0].Text, "Complete or reassign the investigation finding") {
				t.Fatalf("bare completion did not hit the handoff guard: %+v", got)
			}
			row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || row.DoneAt != nil {
				t.Fatalf("blocked closure mutated receiver: %+v, %v", row, err)
			}
		})
	}
}

func TestInvestigationHandoffCancelBlockedAndViewSurfacesCloseGuard(t *testing.T) {
	for _, path := range []string{"/api/v1/todos/todo_receiver/cancel", "/api/v1/tasks/todo_receiver/cancel"} {
		t.Run(path, func(t *testing.T) {
			fx := handoffAcceptanceFixture(t, false)
			code, body := fx.httpJSON(http.MethodPost, path, map[string]any{"reason": "No owner decision"})
			var response struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatal(err)
			}
			if code != http.StatusConflict || response.Code != "outside_decision_pending" || !strings.Contains(response.Error, "Complete or reassign the investigation finding") {
				t.Fatalf("cancel bypassed handoff guard: %d %s", code, body)
			}
			row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || row.DoneAt != nil {
				t.Fatalf("blocked cancel mutated receiver: %+v, %v", row, err)
			}
		})
	}

	t.Run("view_surfaces_close_guard", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		code, body := fx.httpJSON(http.MethodGet, "/api/v1/todos/todo_receiver", nil)
		if code != http.StatusOK {
			t.Fatalf("GET todo_receiver: %d %s", code, body)
		}
		var detail struct {
			Todo struct {
				View *struct {
					CloseGuard *struct {
						Code string `json:"code"`
					} `json:"close_guard"`
				} `json:"view"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Todo.View == nil || detail.Todo.View.CloseGuard == nil || detail.Todo.View.CloseGuard.Code != "investigation_handoff_open" {
			t.Fatalf("expected investigation_handoff_open close_guard in view, got %s", body)
		}
	})

	t.Run("core_task_detail_and_list_surface_close_guard", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		code, body := fx.httpJSON(http.MethodGet, "/api/v1/tasks/todo_receiver", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /tasks/todo_receiver: %d %s", code, body)
		}
		var detail struct {
			Task struct {
				CloseGuard *struct {
					Code string `json:"code"`
				} `json:"close_guard"`
			} `json:"task"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Task.CloseGuard == nil || detail.Task.CloseGuard.Code != "investigation_handoff_open" {
			t.Fatalf("expected investigation_handoff_open in /tasks/{id}, got %s", body)
		}

		listCode, listBody := fx.httpJSON(http.MethodGet, "/api/v1/tasks", nil)
		if listCode != http.StatusOK {
			t.Fatalf("GET /tasks: %d %s", listCode, listBody)
		}
		var listed struct {
			Tasks []struct {
				ID         string `json:"id"`
				CloseGuard *struct {
					Code string `json:"code"`
				} `json:"close_guard"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(listBody, &listed); err != nil {
			t.Fatal(err)
		}
		var got string
		for _, row := range listed.Tasks {
			if row.ID == "todo_receiver" && row.CloseGuard != nil {
				got = row.CloseGuard.Code
			}
		}
		if got != "investigation_handoff_open" {
			t.Fatalf("expected investigation_handoff_open in /tasks list, got %q (%s)", got, listBody)
		}
	})

	t.Run("failed_start_cancel_and_complete_blocked_and_view_surfaces_close_guard", func(t *testing.T) {
		for _, path := range []string{"/api/v1/todos/todo_receiver/cancel", "/api/v1/tasks/todo_receiver/cancel"} {
			fx := handoffAcceptanceFixture(t, false)
			at := time.Now().UTC().Add(-time.Minute)
			fx.store.mu.Lock()
			row := fx.store.todos["todo_receiver"]
			row.DoneAt = &at
			row.DoneBy = ""
			row.StartError = "agent failed to launch"
			fx.store.todos["todo_receiver"] = row
			fx.store.mu.Unlock()
			fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})

			for _, readPath := range []string{"/api/v1/todos/todo_receiver", "/api/v1/tasks/todo_receiver"} {
				rCode, rBody := fx.httpJSON(http.MethodGet, readPath, nil)
				if rCode != http.StatusOK || !strings.Contains(string(rBody), `"investigation_handoff_open"`) {
					t.Fatalf("%s failed-start missing close_guard: %d %s", readPath, rCode, rBody)
				}
			}

			patchCode, patchBody := fx.httpJSON(http.MethodPatch, "/api/v1/todos/todo_receiver", map[string]any{"done": true})
			if patchCode != http.StatusConflict || !strings.Contains(string(patchBody), `"outside_decision_pending"`) {
				t.Fatalf("failed-start manual completion bypassed handoff guard: %d %s", patchCode, patchBody)
			}
			persisted, err := fx.store.GetTodo(t.Context(), "todo_receiver")
			if err != nil || persisted.StartError == "" || persisted.DoneBy != "" {
				t.Fatalf("blocked failed-start completion mutated row: %+v, %v", persisted, err)
			}

			code, body := fx.httpJSON(http.MethodPost, path, map[string]any{"reason": "drop failed start"})
			var reply struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &reply); err != nil {
				t.Fatal(err)
			}
			if code != http.StatusConflict || reply.Code != "outside_decision_pending" || !strings.Contains(reply.Error, "Complete or reassign the investigation finding") {
				t.Fatalf("%s failed-start cancel bypassed handoff guard: %d %s", path, code, body)
			}
		}
	})

	t.Run("cold_parent_retains_handoff_guard_and_close_guard", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		oldDone := time.Now().UTC().Add(-14 * 24 * time.Hour)
		fx.store.mu.Lock()
		parent := fx.store.todos["todo_source"]
		parent.DoneAt = &oldDone
		parent.DoneBy = db.DoneByReview
		fx.store.todos["todo_source"] = parent
		fx.store.mu.Unlock()

		coldStore := &coldHandoffStore{dispositionTestStore: fx.store}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return coldStore }, Logf: func(string, ...any) {}})

		code, body := fx.httpJSON(http.MethodGet, "/api/v1/tasks/todo_receiver", nil)
		if code != http.StatusOK || !strings.Contains(string(body), `"investigation_handoff_open"`) {
			t.Fatalf("cold parent lost close_guard on /tasks/{id}: %d %s", code, body)
		}
		cancelCode, cancelBody := fx.httpJSON(http.MethodPost, "/api/v1/tasks/todo_receiver/cancel", map[string]any{"reason": "cancel after cold parent"})
		if cancelCode != http.StatusConflict || !strings.Contains(string(cancelBody), `"outside_decision_pending"`) {
			t.Fatalf("cold parent lost cancel guard: %d %s", cancelCode, cancelBody)
		}
	})

	t.Run("stale_expected_version_returns_version_conflict_before_handoff_guard", func(t *testing.T) {
		for _, badVer := range []int64{1, 3} {
			fx := handoffAcceptanceFixture(t, false)
			fx.store.mu.Lock()
			row := fx.store.todos["todo_receiver"]
			row.StateRevision = 2
			fx.store.todos["todo_receiver"] = row
			fx.store.mu.Unlock()
			fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})

			code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"expected_version": badVer, "reason": "stale"})
			var reply struct {
				Code           string `json:"code"`
				CurrentVersion int64  `json:"current_version"`
			}
			if err := json.Unmarshal(body, &reply); err != nil {
				t.Fatal(err)
			}
			if code != http.StatusConflict || reply.Code != "version_conflict" || reply.CurrentVersion != 2 {
				t.Fatalf("expected_version=%d: expected 409 version_conflict (current_version=2), got %d %s", badVer, code, body)
			}
		}
	})

	t.Run("merge_investigation_guard_maps_to_409", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		fx.seedTodo(db.TodoRow{ID: "todo_target", Title: "Merge target", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_target", Supervisor: "conv1", State: "pending_review",
		})
		code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_target/merge", map[string]any{"source_id": "todo_receiver"})
		var reply struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &reply); err != nil {
			t.Fatal(err)
		}
		if code != http.StatusConflict || reply.Code != "outside_decision_pending" {
			t.Fatalf("expected 409 outside_decision_pending from merge, got %d %s", code, body)
		}
	})

	t.Run("superseded_abandonment_decision_live_checked_for_cancelled_and_open_followups", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		reported := now.Add(-10 * time.Minute)
		decided := now.Add(-5 * time.Minute)

		for _, cancelled := range []bool{true, false} {
			name := "open_followup"
			if cancelled {
				name = "cancelled_followup"
			}
			t.Run(name, func(t *testing.T) {
				fx := newDispositionFixture(t)
				dec := db.TodoDecisionRow{
					ID:            "dec_abandon",
					TodoID:        "todo_child",
					Question:      "Keep follow-up?",
					Choice:        "Cancel it",
					Source:        db.DecisionCard,
					SourceMachine: "server",
					SourceSession: "conv1",
					SourceMessage: "msg-1",
					CreatedAt:     decided,
					SupersededBy:  "dec_supersede",
				}
				if _, err := fx.store.InsertTodoDecision(t.Context(), dec); err != nil {
					t.Fatal(err)
				}
				recordedDec := dec
				recordedDec.SupersededBy = ""
				rawAbandon, _ := json.Marshal(recordedDec)
				findings := `{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Fix gap","reported_at":"` + reported.Format(time.RFC3339) + `","disposition":{"follow_up_todo_ids":["todo_child"]},"owner_abandoned_follow_ups":{"todo_child":` + string(rawAbandon) + `}}]}`
				fx.seedTodo(db.TodoRow{ID: "todo_parent", Title: "Audit", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
					TodoID: "todo_parent", Supervisor: "conv1", State: "accepted", InvestigationFindings: json.RawMessage(findings),
				})
				child := db.TodoRow{ID: "todo_child", Title: "Fix gap", Notes: "Fix gap", Origin: "conv1", PartOf: "todo_parent", CreatedAt: reported}
				if cancelled {
					doneAt := now.Add(-2 * time.Minute)
					child.DoneAt = &doneAt
					child.DoneBy = db.DoneByCancelled
				}
				fx.seedTodo(child, &db.TodoSupervisionRow{TodoID: "todo_child", Supervisor: "conv1", State: "pending_review"})

				code, body := fx.httpJSON(http.MethodGet, "/api/v1/todos/todo_parent", nil)
				if code != http.StatusOK {
					t.Fatalf("GET todo_parent: %d %s", code, body)
				}
				var detail struct {
					Todo struct {
						View *struct {
							CloseGuard *struct {
								Code string `json:"code"`
							} `json:"close_guard"`
						} `json:"view"`
					} `json:"todo"`
				}
				if err := json.Unmarshal(body, &detail); err != nil {
					t.Fatal(err)
				}
				if cancelled {
					if detail.Todo.View == nil || detail.Todo.View.CloseGuard == nil || detail.Todo.View.CloseGuard.Code != "investigation_findings_open" {
						t.Fatalf("cancelled follow-up with superseded abandonment must block, got %s", body)
					}
				} else if detail.Todo.View != nil && detail.Todo.View.CloseGuard != nil {
					t.Fatalf("still-open follow-up with superseded abandonment must not falsely block, got %+v", detail.Todo.View.CloseGuard)
				}
			})
		}
	})

	t.Run("dismissed_replacement_worker_blocks_stale_confirmed_close_guard", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		reported := now.Add(-10 * time.Minute)
		later := now.Add(-5 * time.Minute)
		dismissed := now.Add(-2 * time.Minute)
		findings := `{"version":1,"confirmed":1,"stale":true,"reported_at":"` + reported.Format(time.RFC3339) + `","worker":{"machine_id":"server","session_id":"w1"},"items":[{"id":"f1","summary":"Gap","next":"Fix gap","reported_at":"` + reported.Format(time.RFC3339) + `","disposition":{"done_evidence":"Fixed"}}]}`
		fx.seedTodo(db.TodoRow{ID: "todo_stale", Title: "Audit", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_stale", Supervisor: "conv1", State: "accepted",
			DoneWhen:              []string{"Fix gap"},
			Criteria:              []db.TodoCriterion{{Criterion: "Fix gap", State: "met", Evidence: "Fixed", At: &reported, By: "supervisor:conv1"}},
			InvestigationFindings: json.RawMessage(findings),
		})
		fx.store.mu.Lock()
		fx.store.agents = append(fx.store.agents, db.TodoAgentRow{
			TodoID: "todo_stale", MachineID: "server", SessionID: "w2",
			LinkedAt: later, DismissedAt: &dismissed,
		})
		fx.store.mu.Unlock()
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})

		code, body := fx.httpJSON(http.MethodGet, "/api/v1/todos/todo_stale", nil)
		if code != http.StatusOK || !strings.Contains(string(body), `"investigation_review_required"`) {
			t.Fatalf("dismissed replacement worker must block stale close_guard, got %d %s", code, body)
		}
	})

	t.Run("cancel_revalidates_superseded_abandonment_inside_locked_tx", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		reported := now.Add(-10 * time.Minute)
		decided := now.Add(-5 * time.Minute)
		dec := db.TodoDecisionRow{
			ID: "dec_abandon", TodoID: "todo_receiver", Question: "Keep?", Choice: "Cancel it",
			Source: db.DecisionCard, SourceMachine: "server", SourceSession: "conv1", SourceMessage: "msg-1",
			CreatedAt: decided,
		}
		if _, err := fx.store.InsertTodoDecision(t.Context(), dec); err != nil {
			t.Fatal(err)
		}
		rawAbandon, _ := json.Marshal(dec)
		findings := `{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Fix gap","reported_at":"` + reported.Format(time.RFC3339) + `","disposition":{"follow_up_todo_ids":["todo_receiver"]},"owner_abandoned_follow_ups":{"todo_receiver":` + string(rawAbandon) + `}}]}`
		fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_source", Supervisor: "conv1", State: "accepted", InvestigationFindings: json.RawMessage(findings),
		})
		fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Fix gap", Notes: "Fix gap", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review",
		})
		raceStore := &guardedCancelRaceStore{
			dispositionTestStore: fx.store,
			beforeLock: func() {
				fx.store.mu.Lock()
				for i := range fx.store.decisions {
					if fx.store.decisions[i].ID == "dec_abandon" {
						fx.store.decisions[i].SupersededBy = "dec_supersede"
					}
				}
				fx.store.mu.Unlock()
			},
		}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return raceStore }, Logf: func(string, ...any) {}})

		code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"reason": "raced cancel"})
		if code != http.StatusConflict || !strings.Contains(string(body), `"outside_decision_pending"`) {
			t.Fatalf("raced supersede before locked cancel tx must block cancel, got %d %s", code, body)
		}
		row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
		if err != nil || row.DoneAt != nil {
			t.Fatalf("raced cancel unexpectedly closed receiver: %+v, %v", row, err)
		}
	})

	t.Run("cold_completed_receiver_preserves_verification_for_open_parent", func(t *testing.T) {
		fx := newDispositionFixture(t)
		oldDone := time.Now().UTC().Add(-14 * 24 * time.Hour).Truncate(time.Second)
		reported := oldDone.Add(-time.Hour)
		fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
			InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Fix gap","reported_at":"` + reported.Format(time.RFC3339) + `","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
		})
		fx.seedTodo(db.TodoRow{
			ID: "todo_receiver", Title: "Complete repair", Notes: "Fix gap", Origin: "conv1",
			CreatedAt: reported, UpdatedAt: oldDone, DoneAt: &oldDone, DoneBy: db.DoneByReview,
		}, &db.TodoSupervisionRow{
			TodoID: "todo_receiver", Supervisor: "conv1", State: "accepted",
			DoneWhen: []string{"Regression passes"},
			Criteria: []db.TodoCriterion{{Criterion: "Regression passes", State: "met", Evidence: "Passed", At: &oldDone, By: "supervisor:conv1"}},
		})
		coldStore := &coldHandoffStore{dispositionTestStore: fx.store}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return coldStore }, Logf: func(string, ...any) {}})

		for _, readPath := range []string{"/api/v1/todos/todo_source", "/api/v1/tasks/todo_source"} {
			code, body := fx.httpJSON(http.MethodGet, readPath, nil)
			if code != http.StatusOK || strings.Contains(string(body), `"close_guard"`) {
				t.Fatalf("%s cold completed receiver caused false close_guard: %d %s", readPath, code, body)
			}
		}
	})

	t.Run("reopened_receiver_cannot_reuse_previous_round_criterion", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		oldMet := now.Add(-10 * time.Minute)
		cycleAt := now.Add(-2 * time.Minute)
		for _, mode := range []string{"reopened", "resumed"} {
			t.Run(mode, func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: oldMet}, &db.TodoSupervisionRow{
					TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
					InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Repair request validation","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
				})
				recvRow := db.TodoRow{ID: "todo_receiver", Title: "Repair request validation", Notes: "Repair request validation", Origin: "conv1", CreatedAt: oldMet}
				recvSup := &db.TodoSupervisionRow{
					TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review",
					DoneWhen: []string{"Repair request validation"},
					Criteria: []db.TodoCriterion{{Criterion: "Repair request validation", State: "met", Evidence: "Old round check", At: &oldMet, By: "supervisor:conv1"}},
				}
				if mode == "reopened" {
					recvRow.ReopenedAt = &cycleAt
				} else {
					recvSup.ResumedAt = &cycleAt
				}
				fx.seedTodo(recvRow, recvSup)

				cCode, cBody := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"reason": "skip new proof"})
				if cCode != http.StatusConflict || !strings.Contains(string(cBody), `"outside_decision_pending"`) {
					t.Fatalf("%s cancel reused stale criterion: %d %s", mode, cCode, cBody)
				}
				pCode, pBody := fx.httpJSON(http.MethodPatch, "/api/v1/todos/todo_receiver", map[string]any{"done": true})
				if pCode != http.StatusConflict || !strings.Contains(string(pBody), `"outside_decision_pending"`) {
					t.Fatalf("%s complete reused stale criterion: %d %s", mode, pCode, pBody)
				}
				gCode, gBody := fx.httpJSON(http.MethodGet, "/api/v1/tasks/todo_receiver", nil)
				if gCode != http.StatusOK || !strings.Contains(string(gBody), `"investigation_handoff_open"`) {
					t.Fatalf("%s /tasks/{id} missed close_guard: %d %s", mode, gCode, gBody)
				}
			})
		}
	})

	t.Run("owner_notes_patch_reply_omits_outside_decision_pending_close_guard", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		fx.seedTodo(db.TodoRow{ID: "todo_od_1", Title: "Outside decision task", Origin: "conv1", CreatedAt: now}, &db.TodoSupervisionRow{
			TodoID: "todo_od_1", Supervisor: "conv1", State: "needs_user",
		})
		if err := fx.store.PutSetting(t.Context(), "assistant.acceptance", map[string]any{
			"todo_od_1": map[string]any{"asked_at": now.Format(time.RFC3339), "outside_id": "dec_out_1", "reason": "Approve rollout?"},
		}); err != nil {
			t.Fatal(err)
		}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})

		pCode, pBody := fx.httpJSON(http.MethodPatch, "/api/v1/todos/todo_od_1", map[string]any{"notes": "updated"})
		if pCode != http.StatusOK || !strings.Contains(string(pBody), `"summary"`) {
			t.Fatalf("PATCH notes missing summary: %d %s", pCode, pBody)
		}
		if strings.Contains(string(pBody), `"outside_decision_pending"`) {
			t.Fatalf("owner PATCH notes reply falsely included outside_decision_pending: %s", pBody)
		}
	})

	t.Run("supervisor_cancel_revalidates_superseded_abandonment_inside_locked_tx", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		reported := now.Add(-10 * time.Minute)
		decided := now.Add(-5 * time.Minute)
		dec := db.TodoDecisionRow{
			ID: "dec_abandon", TodoID: "todo_receiver", Question: "Keep?", Choice: "Cancel it",
			Source: db.DecisionCard, SourceMachine: "server", SourceSession: "conv1", SourceMessage: "msg-1",
			CreatedAt: decided,
		}
		if _, err := fx.store.InsertTodoDecision(t.Context(), dec); err != nil {
			t.Fatal(err)
		}
		fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
			InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Fix gap","reported_at":"` + reported.Format(time.RFC3339) + `","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
		})
		fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Fix gap", Notes: "Fix gap", Origin: "conv1", CreatedAt: reported}, &db.TodoSupervisionRow{
			TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review",
		})
		raceStore := &reviewCancelRaceStore{
			dispositionTestStore: fx.store,
			beforeCheckTx: func() {
				fx.store.mu.Lock()
				for i := range fx.store.decisions {
					if fx.store.decisions[i].ID == "dec_abandon" {
						fx.store.decisions[i].SupersededBy = "dec_supersede"
					}
				}
				fx.store.mu.Unlock()
			},
		}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return raceStore }, Logf: func(string, ...any) {}})

		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_receiver", "verdict": "cancelled", "note": "Owner cancelled",
			"owner_cancel_decision_id": "dec_abandon",
		})
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "Complete or reassign the investigation finding") {
			t.Fatalf("raced supersede before ReviewTodo CheckTx must reject supervisor cancel, got %+v", res)
		}
		row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
		if err != nil || row.DoneAt != nil {
			t.Fatalf("raced supervisor cancel unexpectedly closed receiver: %+v, %v", row, err)
		}
	})

	t.Run("cancel_without_expected_version_revalidates_resumed_supervision_inside_locked_tx", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		metAt := now.Add(-10 * time.Minute)
		resumedAt := now.Add(-time.Minute)
		fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: metAt}, &db.TodoSupervisionRow{
			TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
			InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Repair request validation","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
		})
		fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Repair request validation", Notes: "Repair request validation", Origin: "conv1", CreatedAt: metAt}, &db.TodoSupervisionRow{
			TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review",
			DoneWhen: []string{"Repair request validation"},
			Criteria: []db.TodoCriterion{{Criterion: "Repair request validation", State: "met", Evidence: "Verified earlier", At: &metAt, By: "supervisor:conv1"}},
		})
		raceStore := &guardedCancelRaceStore{
			dispositionTestStore: fx.store,
			beforeLock: func() {
				fx.store.mu.Lock()
				sup := fx.store.sups["todo_receiver"]
				sup.ResumedAt = &resumedAt
				fx.store.sups["todo_receiver"] = sup
				fx.store.mu.Unlock()
			},
		}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return raceStore }, Logf: func(string, ...any) {}})

		code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"reason": "cancel racing resume"})
		if code != http.StatusConflict || !strings.Contains(string(body), `"outside_decision_pending"`) {
			t.Fatalf("raced ResumedAt before locked cancel tx must block cancel, got %d %s", code, body)
		}
		row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
		if err != nil || row.DoneAt != nil {
			t.Fatalf("raced cancel unexpectedly closed receiver: %+v, %v", row, err)
		}
	})

	t.Run("expected_version_matching_stale_memory_still_checks_persisted_revision", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		fx.store.mu.Lock()
		row := fx.store.todos["todo_receiver"]
		row.StateRevision = 2
		fx.store.todos["todo_receiver"] = row
		fx.store.mu.Unlock()
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
		// Warm in-memory book at StateRevision=2, then advance persisted DB revision to 3.
		if gCode, gBody := fx.httpJSON(http.MethodGet, "/api/v1/todos/todo_receiver", nil); gCode != http.StatusOK {
			t.Fatalf("warm GET: %d %s", gCode, gBody)
		}
		fx.store.mu.Lock()
		row = fx.store.todos["todo_receiver"]
		row.StateRevision = 3
		fx.store.todos["todo_receiver"] = row
		fx.store.mu.Unlock()

		code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"expected_version": 2, "reason": "stale vs db"})
		var reply struct {
			Code           string `json:"code"`
			CurrentVersion int64  `json:"current_version"`
		}
		if err := json.Unmarshal(body, &reply); err != nil {
			t.Fatal(err)
		}
		if code != http.StatusConflict || reply.Code != "version_conflict" || reply.CurrentVersion != 3 {
			t.Fatalf("expected 409 version_conflict (current_version=3), got %d %s", code, body)
		}
	})

	t.Run("supervisor_cancel_uses_locked_row_reopened_at", func(t *testing.T) {
		fx := newDispositionFixture(t)
		now := time.Now().UTC().Truncate(time.Second)
		metAt := now.Add(-10 * time.Minute)
		reopenedAt := now.Add(-time.Minute)
		fx.seedTodo(db.TodoRow{ID: "todo_source", Title: "Audit", Origin: "conv1", CreatedAt: metAt}, &db.TodoSupervisionRow{
			TodoID: "todo_source", Supervisor: "conv1", State: "accepted",
			InvestigationFindings: json.RawMessage(`{"version":1,"confirmed":1,"items":[{"id":"f1","summary":"Gap","next":"Repair request validation","disposition":{"follow_up_todo_ids":["todo_receiver"]}}]}`),
		})
		fx.seedTodo(db.TodoRow{ID: "todo_receiver", Title: "Repair request validation", Notes: "Repair request validation", Origin: "conv1", CreatedAt: metAt}, &db.TodoSupervisionRow{
			TodoID: "todo_receiver", Supervisor: "conv1", State: "pending_review",
			DoneWhen: []string{"Repair request validation"},
			Criteria: []db.TodoCriterion{{Criterion: "Repair request validation", State: "met", Evidence: "Previous round proof", At: &metAt, By: "supervisor:conv1"}},
		})
		raceStore := &reviewCancelRaceStore{
			dispositionTestStore: fx.store,
			beforeCheckTx: func() {
				fx.store.mu.Lock()
				row := fx.store.todos["todo_receiver"]
				row.ReopenedAt = &reopenedAt
				fx.store.todos["todo_receiver"] = row
				fx.store.mu.Unlock()
			},
		}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return raceStore }, Logf: func(string, ...any) {}})

		res := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_receiver", "verdict": "cancelled", "note": "Cancel using stale round proof",
		})
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "Complete or reassign the investigation finding") {
			t.Fatalf("raced ReopenedAt in DB must reject supervisor cancel inside CheckTx, got %+v", res)
		}
		row, err := fx.store.GetTodo(t.Context(), "todo_receiver")
		if err != nil || row.DoneAt != nil {
			t.Fatalf("raced supervisor cancel unexpectedly closed receiver: %+v, %v", row, err)
		}
	})

	t.Run("direct_cancel_installs_guard_when_memory_stale_closed_but_db_reopened", func(t *testing.T) {
		fx := handoffAcceptanceFixture(t, false)
		now := time.Now().UTC().Truncate(time.Second)
		closedAt := now.Add(-10 * time.Minute)
		fx.store.mu.Lock()
		row := fx.store.todos["todo_receiver"]
		row.DoneAt = &closedAt
		row.DoneBy = db.DoneByReview
		fx.store.todos["todo_receiver"] = row
		fx.store.mu.Unlock()

		raceStore := &guardedCancelRaceStore{dispositionTestStore: fx.store}
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return raceStore }, Logf: func(string, ...any) {}})
		// Warm in-memory book while receiver still appears closed, then reopen in DB without reloading memory.
		if gCode, gBody := fx.httpJSON(http.MethodGet, "/api/v1/todos/todo_receiver", nil); gCode != http.StatusOK {
			t.Fatalf("warm GET: %d %s", gCode, gBody)
		}
		fx.store.mu.Lock()
		row = fx.store.todos["todo_receiver"]
		row.DoneAt = nil
		row.DoneBy = ""
		row.ReopenedAt = &now
		fx.store.todos["todo_receiver"] = row
		fx.store.mu.Unlock()

		code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/todo_receiver/cancel", map[string]any{"reason": "cancel stale-closed memory row"})
		if code != http.StatusConflict || !strings.Contains(string(body), `"outside_decision_pending"`) {
			t.Fatalf("direct cancel with stale closed memory row must still run locked tx guard, got %d %s", code, body)
		}
		persisted, err := fx.store.GetTodo(t.Context(), "todo_receiver")
		if err != nil || persisted.DoneAt != nil {
			t.Fatalf("blocked cancel unexpectedly closed reopened receiver: %+v, %v", persisted, err)
		}
	})
}
