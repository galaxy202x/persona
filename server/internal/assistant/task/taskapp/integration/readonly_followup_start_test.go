package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type followupTestDevices struct {
	*legacyFindingsDevices
}

func (d *followupTestDevices) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, s := range list {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (d *followupTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	out := make([]proto.Session, 0, len(list))
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

func TestReadonlyClaudeReportChannelAndFollowUpStartFailureProjection(t *testing.T) {
	t.Run("readonly_capability_allows_report_to_supervisor_and_keeps_writes_denied", func(t *testing.T) {
		reportRule := capabilityadapt.Rule("readonly", "permission", "report_to_supervisor", true, false)
		if reportRule.Verdict != "allow" {
			t.Fatalf("readonly report_to_supervisor rule = %+v, want allow", reportRule)
		}
		searchRule := capabilityadapt.Rule("readonly", "permission", "persona_tools_search", true, false)
		if searchRule.Verdict != "allow" {
			t.Fatalf("readonly persona_tools_search rule = %+v, want allow", searchRule)
		}
		writeRule := capabilityadapt.Rule("readonly", "permission", "Write", false, false)
		if writeRule.Verdict != "deny" || writeRule.Reason != "readonly_write" {
			t.Fatalf("readonly Write rule = %+v, want deny/readonly_write", writeRule)
		}
	})

	t.Run("readonly_claude_report_unblocks_task_review_acceptance", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		ctx, now := t.Context(), time.Now().UTC().Truncate(time.Second)

		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_ro_claude", Title: "Read-only Claude review", Origin: "conv1",
			ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_ro_claude", Supervisor: "conv1", Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_ro_claude", "box", "claude-ro-1", "Claude review", "/repo", "claude", "", "plan", "plan-1", now); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSetting(ctx, db.TodoStagesKey, map[string]any{"todo_ro_claude": map[string]bool{"readonly": true}}); err != nil {
			t.Fatal(err)
		}
		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{{
			SessionID:      "claude-ro-1",
			MachineID:      "box",
			Title:          "Claude review",
			State:          proto.StateUnread,
			Status:         proto.StatusIdle,
			Agent:          "claude",
			PermissionMode: proto.ModePlan,
			StateSince:     now,
			UpdatedAt:      now,
			LastText:       "Read-only review complete with zero defects.",
		}}
		fx.hub.mu.Unlock()

		// Before report_to_supervisor(kind=done, findings=[]), acceptance fails with findings_required.
		refused := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_ro_claude",
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified review report",
		})
		if !refused.IsError || len(refused.Content) == 0 || !strings.Contains(refused.Content[0].Text, "findings_required") {
			t.Fatalf("expected findings_required before report, got: %+v", refused)
		}

		// Once the read-only Claude worker calls report_to_supervisor(kind=done, findings=[]), acceptance closes the task.
		rep := callAgentTool(t, fx.s, "box", "claude-ro-1", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Read-only review complete.","findings":[]}`))
		if rep.IsError {
			t.Fatalf("report_to_supervisor failed: %+v", rep)
		}
		accepted := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_ro_claude",
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified review report",
		})
		if accepted.IsError {
			t.Fatalf("task_review after report_to_supervisor failed: %+v", accepted)
		}
		row, err := store.GetTodo(ctx, "todo_ro_claude")
		if err != nil || row.DoneAt == nil {
			t.Fatalf("expected accepted read-only task to close, got row=%+v err=%v", row, err)
		}
	})

	t.Run("follow_up_start_failed_after_completed_round1_preserves_visibility_in_task_get_and_lists", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		fx.s = newService(assistant.Options{
			Hub:     fx.hub,
			Devices: &followupTestDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub}},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		round1At := now.Add(-20 * time.Minute)
		retryFailedAt := now.Add(-2 * time.Minute)

		// Create task whose Round 1 worker ran and finished, then Round 2 follow-up retry failed to start
		// (setting DoneAt = &retryFailedAt and StartError, matching db.FailTodo) with a coded plan assignment.
		if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           "plan-r2",
			Conversation: "conv1",
			State:        "started",
			Tasks: json.RawMessage(`[{
				"todo_id":"todo_followup_fail",
				"machine":"box",
				"error":"readonly_unsupported: fallback launcher does not support read-only starts",
				"error_code":"readonly_unsupported",
				"error_args":{"launcher":"work"},
				"retry_with":["claude","codex"]
			}]`),
			CreatedAt: retryFailedAt,
			UpdatedAt: retryFailedAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_followup_fail", Title: "Read-only review with follow-up retry", Origin: "conv1",
			PlanID: "plan-r2", ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: retryFailedAt,
			DoneAt: &retryFailedAt, StartError: "readonly_unsupported: fallback launcher does not support read-only starts",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_followup_fail", Supervisor: "conv1", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_fail", "box", "worker-r1", "Round 1 review", "/repo", "claude", "", "plan", "plan-1", round1At); err != nil {
			t.Fatal(err)
		}

		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{{
			SessionID:      "worker-r1",
			MachineID:      "box",
			Title:          "Round 1 review",
			State:          proto.StateUnread,
			Status:         proto.StatusIdle,
			Agent:          "claude",
			PermissionMode: proto.ModePlan,
			StateSince:     round1At,
			UpdatedAt:      round1At,
			LastText:       "Round 1 delivered full review report.",
			Work: &proto.WorkState{
				TurnAt:   round1At,
				Closeout: &proto.Closeout{Status: proto.CloseoutDone},
			},
		}}
		fx.hub.mu.Unlock()

		// 1. task_get preserves Round 1 completion visibility, omits done_at and failed_start_superseded,
		// and keeps follow-up start_error/start_failure diagnostics.
		getRes := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"id":"todo_followup_fail","view":"full"}`),
		})
		if getRes.IsError || len(getRes.Content) == 0 {
			t.Fatalf("task_get failed: %+v", getRes)
		}
		rawGet := getRes.Content[0].Text
		if strings.Contains(rawGet, `"failed_start_superseded"`) {
			t.Fatalf("task_get unexpectedly included failed_start_superseded: %s", rawGet)
		}
		type startFailureWire struct {
			Code    string            `json:"code"`
			Args    map[string]string `json:"args"`
			Machine string            `json:"machine"`
			Retry   bool              `json:"retry"`
		}
		var gotTask struct {
			Task struct {
				Phase        assistantwire.CoreTaskPhase `json:"phase"`
				DoneAt       string                      `json:"done_at"`
				CancelledAt  string                      `json:"cancelled_at"`
				Idle         *assistantwire.CoreTaskIdle `json:"idle"`
				StartError   string                      `json:"start_error"`
				StartFailure *startFailureWire           `json:"start_failure"`
				RetryWith    []string                    `json:"retry_with"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(rawGet), &gotTask); err != nil {
			t.Fatalf("decode task_get: %v (%s)", err, rawGet)
		}
		if gotTask.Task.DoneAt != "" || gotTask.Task.CancelledAt != "" {
			t.Fatalf("task_get leaked closed timestamps on open follow-up failure: done_at=%q cancelled_at=%q (%s)", gotTask.Task.DoneAt, gotTask.Task.CancelledAt, rawGet)
		}
		if gotTask.Task.Phase != assistantwire.CoreTaskPhaseIdle || gotTask.Task.Idle == nil ||
			gotTask.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished {
			t.Fatalf("task_get phase=%q idle=%+v, want idle/finished (not start_failed)", gotTask.Task.Phase, gotTask.Task.Idle)
		}
		if !strings.Contains(gotTask.Task.StartError, "readonly_unsupported") ||
			gotTask.Task.StartFailure == nil ||
			gotTask.Task.StartFailure.Code != "readonly_unsupported" ||
			gotTask.Task.StartFailure.Machine != "box" ||
			gotTask.Task.StartFailure.Args["launcher"] != "work" ||
			!slices.Equal(gotTask.Task.RetryWith, []string{"claude", "codex"}) {
			t.Fatalf("task_get lost follow-up retry error details: start_error=%q start_failure=%+v retry_with=%v", gotTask.Task.StartError, gotTask.Task.StartFailure, gotTask.Task.RetryWith)
		}

		// 1b. Batch task_get(ids=[...]) also omits done_at and keeps phase=idle.
		batchRes := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"ids":["todo_followup_fail"]}`),
		})
		if batchRes.IsError || len(batchRes.Content) == 0 {
			t.Fatalf("batch task_get failed: %+v", batchRes)
		}
		if strings.Contains(batchRes.Content[0].Text, `"done_at"`) {
			t.Fatalf("batch task_get leaked done_at on open follow-up failure: %s", batchRes.Content[0].Text)
		}
		var batchPayload struct {
			Tasks []struct {
				ID    string                      `json:"id"`
				Phase assistantwire.CoreTaskPhase `json:"phase"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal([]byte(batchRes.Content[0].Text), &batchPayload); err != nil {
			t.Fatalf("decode batch task_get: %v (%s)", err, batchRes.Content[0].Text)
		}
		if len(batchPayload.Tasks) != 1 || batchPayload.Tasks[0].ID != "todo_followup_fail" || batchPayload.Tasks[0].Phase != assistantwire.CoreTaskPhaseIdle {
			t.Fatalf("batch task_get tasks = %+v, want single todo_followup_fail with phase=idle", batchPayload.Tasks)
		}

		assertActiveTaskListOpenFinished := func(stage string) {
			t.Helper()
			listRes := fx.s.Tool(ctx, assistant.ToolCall{
				Name:      "task_list",
				MachineID: "server",
				SessionID: "conv1",
				Arguments: json.RawMessage(`{"filter":"active"}`),
			})
			if listRes.IsError || len(listRes.Content) == 0 {
				t.Fatalf("%s task_list failed: %+v", stage, listRes)
			}
			var rawList struct {
				Tasks []map[string]any `json:"tasks"`
			}
			if err := json.Unmarshal([]byte(listRes.Content[0].Text), &rawList); err != nil {
				t.Fatalf("%s decode raw task_list: %v (%s)", stage, err, listRes.Content[0].Text)
			}
			var rawFound map[string]any
			for _, item := range rawList.Tasks {
				if item["id"] == "todo_followup_fail" {
					rawFound = item
					break
				}
			}
			if rawFound == nil {
				t.Fatalf("%s raw task_list missing todo_followup_fail: %s", stage, listRes.Content[0].Text)
			}
			for _, forbidden := range []string{"done_at", "cancelled_at", "failed_start_superseded", "start_error"} {
				if _, present := rawFound[forbidden]; present {
					t.Fatalf("%s task_list wire row unexpectedly contains %q: %+v", stage, forbidden, rawFound)
				}
			}
			var listPayload struct {
				Tasks []assistantwire.TaskSummary `json:"tasks"`
			}
			if err := json.Unmarshal([]byte(listRes.Content[0].Text), &listPayload); err != nil {
				t.Fatalf("%s decode task_list: %v (%s)", stage, err, listRes.Content[0].Text)
			}
			var found *assistantwire.TaskSummary
			for i := range listPayload.Tasks {
				if listPayload.Tasks[i].ID == "todo_followup_fail" {
					found = &listPayload.Tasks[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("%s task_list missing todo_followup_fail: %+v", stage, listPayload.Tasks)
			}
			if found.Phase != assistantwire.CoreTaskPhaseIdle || found.Idle == nil || found.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished ||
				!found.DoneAt.IsZero() || found.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("%s task_list summary = %+v, want open idle/finished without done_at or failed_start_superseded", stage, found)
			}
		}

		// 2. task_list preserves Round 1 completion visibility and omits done_at, failed_start_superseded,
		// and start_error so Core TaskSummary clients (Web taskSummaryToTodo / isClosedForHistory / todoStatus)
		// keep the task open instead of classifying it as closed/done or failed.
		assertActiveTaskListOpenFinished("round 2")

		// 3. Per-round follow-up failure alert update: a subsequent Round 3 retry failing with a different
		// error updates task_get's start_error, structured start_failure code/fields, and retry_with
		// while task_list still preserves Round 1 completion without done_at.
		round3FailAt := now.Add(-1 * time.Minute)
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_fail", "box", "worker-r2-failed", "Round 2 retry", "/repo", "codex", "readonly_unsupported: fallback launcher does not support read-only starts", "", "plan-r2", retryFailedAt); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           "plan-r3",
			Conversation: "conv1",
			State:        "started",
			Tasks: json.RawMessage(`[{
				"todo_id":"todo_followup_fail",
				"machine":"box",
				"error":"launcher_missing: codex is unavailable on box",
				"error_code":"launcher_missing",
				"error_args":{"launcher":"codex"},
				"retry_with":["claude"]
			}]`),
			CreatedAt: round3FailAt,
			UpdatedAt: round3FailAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_followup_fail", Title: "Read-only review with follow-up retry", Origin: "conv1",
			PlanID: "plan-r3", ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: round3FailAt,
			DoneAt: &round3FailAt, StartError: "launcher_missing: codex is unavailable on box",
		}); err != nil {
			t.Fatal(err)
		}
		// Force a fresh service read of the updated round 3 failure state.
		fx.s = newService(assistant.Options{
			Hub:     fx.hub,
			Devices: &followupTestDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub}},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		getR3 := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"id":"todo_followup_fail","view":"full"}`),
		})
		if getR3.IsError || len(getR3.Content) == 0 {
			t.Fatalf("round 3 task_get failed: %+v", getR3)
		}
		var gotR3 struct {
			Task struct {
				Phase        assistantwire.CoreTaskPhase `json:"phase"`
				DoneAt       string                      `json:"done_at"`
				Idle         *assistantwire.CoreTaskIdle `json:"idle"`
				StartError   string                      `json:"start_error"`
				StartFailure *startFailureWire           `json:"start_failure"`
				RetryWith    []string                    `json:"retry_with"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(getR3.Content[0].Text), &gotR3); err != nil {
			t.Fatalf("decode round 3 task_get: %v", err)
		}
		if gotR3.Task.Phase != assistantwire.CoreTaskPhaseIdle || gotR3.Task.Idle == nil ||
			gotR3.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished || gotR3.Task.DoneAt != "" {
			t.Fatalf("round 3 task_get overwrote headline or leaked done_at: %+v", gotR3.Task)
		}
		if !strings.Contains(gotR3.Task.StartError, "launcher_missing") ||
			gotR3.Task.StartFailure == nil ||
			gotR3.Task.StartFailure.Code != proto.CodeLauncherMissing ||
			gotR3.Task.StartFailure.Machine != "box" ||
			gotR3.Task.StartFailure.Args["launcher"] != "codex" ||
			gotR3.Task.StartFailure.Retry ||
			!slices.Equal(gotR3.Task.RetryWith, []string{"claude"}) {
			t.Fatalf("round 3 task_get did not surface latest per-round failure/retry_with: start_error=%q start_failure=%+v retry_with=%v", gotR3.Task.StartError, gotR3.Task.StartFailure, gotR3.Task.RetryWith)
		}
		assertActiveTaskListOpenFinished("round 3")

		// 4. GET /api/v1/todos projects Round 1 finished view instead of failed_start while retaining
		// the stored start_error for detail/retry diagnostics (legacy Web/Apple status precedence over
		// start_error is a separate client-side contract boundary).
		code, body := resumeHTTPJSON(t, fx.s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
		}
		var todosPayload struct {
			Todos []struct {
				ID         string                    `json:"id"`
				StartError string                    `json:"start_error"`
				View       assistantwire.TodoSummary `json:"view"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(body, &todosPayload); err != nil {
			t.Fatalf("decode /api/v1/todos: %v (%s)", err, body)
		}
		var sawTodo bool
		for _, item := range todosPayload.Todos {
			if item.ID != "todo_followup_fail" {
				continue
			}
			sawTodo = true
			if item.View.Phase != assistantwire.TodoPhaseReady || item.View.Reason != assistantwire.TodoReasonFinishedUnseen {
				t.Fatalf("/api/v1/todos view = %+v, want ready/finished_unseen", item.View)
			}
			if !strings.Contains(item.StartError, "launcher_missing") {
				t.Fatalf("/api/v1/todos lost start_error: %q", item.StartError)
			}
		}
		if !sawTodo {
			t.Fatalf("/api/v1/todos missing todo_followup_fail: %s", body)
		}
	})
}

type followupWriteStore struct {
	*legacyFindingsStore
}

func (s *followupWriteStore) SeeTodo(_ context.Context, id string, at *time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if at != nil {
		cpAt := *at
		cur.SeenAt = &cpAt
	} else {
		cur.SeenAt = nil
	}
	s.todos[id] = cur
	cp := cur
	return &cp, nil
}

func (s *followupWriteStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	row, err := s.legacyFindingsStore.EditTodo(ctx, id, e, updatedAt)
	if err != nil {
		return nil, err
	}
	if e.Quiet != nil {
		s.mu.Lock()
		cur := s.todos[id]
		cur.Quiet = *e.Quiet
		cur.UpdatedAt = updatedAt
		s.todos[id] = cur
		cp := cur
		s.mu.Unlock()
		return &cp, nil
	}
	return row, nil
}

func (s *followupWriteStore) CancelTodo(_ context.Context, id, reason string, _ *int64, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	at := updatedAt
	cur.DoneAt = &at
	cur.DoneBy = db.DoneByCancelled
	cur.DoneReason = reason
	cur.StartError = ""
	cur.UpdatedAt = updatedAt
	s.todos[id] = cur
	cp := cur
	return &cp, nil
}

func TestFollowUpStartFailureWriteReceiptsAndSupersession(t *testing.T) {
	newFixture := func(t *testing.T) (*dispositionFixture, *followupWriteStore, time.Time) {
		t.Helper()
		fx, base := newLegacyFindingsFixture(t)
		store := &followupWriteStore{legacyFindingsStore: base}
		fx.s = newService(assistant.Options{
			Hub:     fx.hub,
			Devices: &followupTestDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub}},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		return fx, store, time.Now().UTC().Truncate(time.Second)
	}

	t.Run("write_receipts_omit_done_at_for_open_followup_failure_and_keep_for_initial_or_closed", func(t *testing.T) {
		fx, store, now := newFixture(t)
		ctx := t.Context()
		round1At := now.Add(-20 * time.Minute)
		failedAt := now.Add(-2 * time.Minute)
		closedAt := now.Add(-5 * time.Minute)

		for _, row := range []db.TodoRow{
			{
				ID: "todo_followup_write", Title: "Follow-up retry task", Origin: "conv1",
				ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: failedAt,
				DoneAt: &failedAt, StartError: "readonly_unsupported",
			},
			{
				ID: "todo_followup_cancel", Title: "Follow-up retry task to cancel", Origin: "conv1",
				ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: failedAt,
				DoneAt: &failedAt, StartError: "readonly_unsupported",
			},
			{
				ID: "todo_initial_write", Title: "Initial failed task", Origin: "conv1",
				ItemType: db.ItemTypeTask, CreatedAt: failedAt.Add(-5 * time.Minute), UpdatedAt: failedAt,
				DoneAt: &failedAt, StartError: "readonly_unsupported",
			},
			{
				ID: "todo_closed_write", Title: "Completed task", Origin: "conv1",
				ItemType: db.ItemTypeTask, CreatedAt: round1At, UpdatedAt: closedAt,
				DoneAt: &closedAt, DoneBy: db.DoneByReview,
			},
		} {
			if err := store.CreateTodo(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"todo_followup_write", "todo_followup_cancel"} {
			if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
				TodoID: id, Supervisor: "conv1", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LinkTodoAgentWithSource(ctx, id, "box", "worker-"+id, "Round 1", "/repo", "claude", "", "plan", "plan-1", round1At); err != nil {
				t.Fatal(err)
			}
		}
		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{
			{SessionID: "worker-todo_followup_write", MachineID: "box", State: proto.StateUnread, Status: proto.StatusIdle, StateSince: round1At, UpdatedAt: round1At},
			{SessionID: "worker-todo_followup_cancel", MachineID: "box", State: proto.StateUnread, Status: proto.StatusIdle, StateSince: round1At, UpdatedAt: round1At},
		}
		fx.hub.mu.Unlock()

		decodeTaskReceipt := func(t *testing.T, label string, code int, body []byte) map[string]any {
			t.Helper()
			if code != http.StatusOK {
				t.Fatalf("%s HTTP %d: %s", label, code, body)
			}
			var envelope struct {
				Task map[string]any `json:"task"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil || envelope.Task == nil {
				t.Fatalf("%s decode reply failed: err=%v body=%s", label, err, body)
			}
			return envelope.Task
		}

		// Open follow-up start failure: seen, quiet, and edit receipts must omit done_at.
		code, body := resumeHTTPJSON(t, fx.s, http.MethodPut, "/api/v1/tasks/todo_followup_write/seen", nil)
		seenReceipt := decodeTaskReceipt(t, "followup seen", code, body)
		if _, has := seenReceipt["done_at"]; has {
			t.Fatalf("followup seen receipt leaked done_at: %s", body)
		}
		if seenReceipt["seen_at"] == nil {
			t.Fatalf("followup seen receipt missing seen_at: %s", body)
		}

		code, body = resumeHTTPJSON(t, fx.s, http.MethodPut, "/api/v1/tasks/todo_followup_write/quiet", map[string]any{"quiet": true})
		quietReceipt := decodeTaskReceipt(t, "followup quiet", code, body)
		if _, has := quietReceipt["done_at"]; has {
			t.Fatalf("followup quiet receipt leaked done_at: %s", body)
		}
		if quietReceipt["quiet"] != true {
			t.Fatalf("followup quiet receipt quiet=%v, want true", quietReceipt["quiet"])
		}

		code, body = resumeHTTPJSON(t, fx.s, http.MethodPatch, "/api/v1/tasks/todo_followup_write", map[string]any{"title": "Follow-up retry task edited", "notes": "updated notes"})
		editReceipt := decodeTaskReceipt(t, "followup edit", code, body)
		if _, has := editReceipt["done_at"]; has {
			t.Fatalf("followup edit receipt leaked done_at: %s", body)
		}
		if editReceipt["title"] != "Follow-up retry task edited" {
			t.Fatalf("followup edit receipt title=%v", editReceipt["title"])
		}

		// Initial failed start without prior round keeps done_at across seen, quiet, and edit.
		for _, op := range []struct {
			name, method, path string
			payload            any
		}{
			{"initial seen", http.MethodPut, "/api/v1/tasks/todo_initial_write/seen", nil},
			{"initial quiet", http.MethodPut, "/api/v1/tasks/todo_initial_write/quiet", map[string]any{"quiet": true}},
			{"initial edit", http.MethodPatch, "/api/v1/tasks/todo_initial_write", map[string]any{"notes": "still failed"}},
		} {
			code, body = resumeHTTPJSON(t, fx.s, op.method, op.path, op.payload)
			receipt := decodeTaskReceipt(t, op.name, code, body)
			if receipt["done_at"] == nil {
				t.Fatalf("%s receipt dropped done_at: %s", op.name, body)
			}
		}

		// Formally completed task edit retains done_at.
		code, body = resumeHTTPJSON(t, fx.s, http.MethodPatch, "/api/v1/tasks/todo_closed_write", map[string]any{"notes": "post-close note"})
		closedReceipt := decodeTaskReceipt(t, "closed edit", code, body)
		if closedReceipt["done_at"] == nil {
			t.Fatalf("closed edit receipt dropped done_at: %s", body)
		}

		// Cancelling a follow-up failed start emits both done_at and cancelled_at.
		code, body = resumeHTTPJSON(t, fx.s, http.MethodPost, "/api/v1/tasks/todo_followup_cancel/cancel", map[string]any{"reason": "no longer needed"})
		cancelReceipt := decodeTaskReceipt(t, "followup cancel", code, body)
		if cancelReceipt["done_at"] == nil || cancelReceipt["cancelled_at"] == nil {
			t.Fatalf("cancel receipt missing done_at or cancelled_at: %s", body)
		}
	})

	t.Run("related_active_and_completed_work_does_not_supersede_prior_round_followup_failure", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			completed bool
		}{
			{name: "related_active_work", completed: false},
			{name: "related_completed_work", completed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fx, store, now := newFixture(t)
				ctx := t.Context()
				round1At := now.Add(-30 * time.Minute)
				failedAt := now.Add(-5 * time.Minute)
				coverAt := now.Add(-1 * time.Minute)

				cover := db.TodoRow{
					ID: "todo_cover", Title: "Audit issue #39513 follow-up", Origin: "conv1",
					PlanID: "plan-rel", ItemType: db.ItemTypeTask, CreatedAt: coverAt.Add(-time.Minute), UpdatedAt: coverAt,
				}
				if tc.completed {
					cover.DoneAt = &coverAt
					cover.DoneBy = db.DoneByReview
				}
				for _, row := range []db.TodoRow{
					{
						ID: "todo_followup_rel", Title: "Audit issue #39513 follow-up", Origin: "conv1",
						PlanID: "plan-rel", ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: failedAt,
						DoneAt: &failedAt, StartError: "readonly_unsupported",
					},
					{
						ID: "todo_initial_rel", Title: "Audit issue #39513 follow-up", Origin: "conv1",
						PlanID: "plan-rel", ItemType: db.ItemTypeTask, CreatedAt: failedAt.Add(-5 * time.Minute), UpdatedAt: failedAt,
						DoneAt: &failedAt, StartError: "readonly_unsupported",
					},
					cover,
				} {
					if err := store.CreateTodo(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
				if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
					TodoID: "todo_followup_rel", Supervisor: "conv1", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_rel", "box", "worker-r1", "Round 1", "/repo", "claude", "", "plan", "plan-1", round1At); err != nil {
					t.Fatal(err)
				}
				fx.hub.mu.Lock()
				fx.hub.sessions["box"] = []proto.Session{{
					SessionID: "worker-r1", MachineID: "box", State: proto.StateUnread, Status: proto.StatusIdle,
					StateSince: round1At, UpdatedAt: round1At, LastText: "Round 1 completed.",
					Work: &proto.WorkState{TurnAt: round1At, Closeout: &proto.Closeout{Status: proto.CloseoutDone}},
				}}
				fx.hub.mu.Unlock()

				// Active task_list must keep todo_followup_rel open (idle/finished, no done_at, no failed_start_superseded)
				// and exclude todo_initial_rel (which IS superseded by todo_cover).
				activeRes := fx.s.Tool(ctx, assistant.ToolCall{
					Name: "task_list", MachineID: "server", SessionID: "conv1",
					Arguments: json.RawMessage(`{"filter":"active"}`),
				})
				if activeRes.IsError || len(activeRes.Content) == 0 {
					t.Fatalf("active task_list failed: %+v", activeRes)
				}
				var activeList struct {
					Tasks []assistantwire.TaskSummary `json:"tasks"`
				}
				if err := json.Unmarshal([]byte(activeRes.Content[0].Text), &activeList); err != nil {
					t.Fatalf("decode active task_list: %v (%s)", err, activeRes.Content[0].Text)
				}
				var foundFollowUp *assistantwire.TaskSummary
				for i := range activeList.Tasks {
					switch activeList.Tasks[i].ID {
					case "todo_followup_rel":
						foundFollowUp = &activeList.Tasks[i]
					case "todo_initial_rel":
						t.Fatalf("initial failed start todo_initial_rel was not superseded: %+v", activeList.Tasks[i])
					}
				}
				if foundFollowUp == nil {
					t.Fatalf("todo_followup_rel missing from active task_list (falsely marked superseded/done): %s", activeRes.Content[0].Text)
				}
				if foundFollowUp.Phase != assistantwire.CoreTaskPhaseIdle || foundFollowUp.Idle == nil ||
					foundFollowUp.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished || !foundFollowUp.DoneAt.IsZero() ||
					foundFollowUp.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
					t.Fatalf("todo_followup_rel summary = %+v (idle=%+v), want open idle/finished without done_at or failed_start_superseded", foundFollowUp, foundFollowUp.Idle)
				}

				// Closed task_list must include superseded todo_initial_rel and MUST NOT include todo_followup_rel.
				closedRes := fx.s.Tool(ctx, assistant.ToolCall{
					Name: "task_list", MachineID: "server", SessionID: "conv1",
					Arguments: json.RawMessage(`{"filter":"closed"}`),
				})
				if closedRes.IsError || len(closedRes.Content) == 0 {
					t.Fatalf("closed task_list failed: %+v", closedRes)
				}
				var closedList struct {
					Tasks []assistantwire.TaskSummary `json:"tasks"`
				}
				if err := json.Unmarshal([]byte(closedRes.Content[0].Text), &closedList); err != nil {
					t.Fatalf("decode closed task_list: %v (%s)", err, closedRes.Content[0].Text)
				}
				var foundInitialClosed *assistantwire.TaskSummary
				for i := range closedList.Tasks {
					switch closedList.Tasks[i].ID {
					case "todo_followup_rel":
						t.Fatalf("todo_followup_rel falsely appeared in closed task_list: %+v", closedList.Tasks[i])
					case "todo_initial_rel":
						foundInitialClosed = &closedList.Tasks[i]
					}
				}
				if foundInitialClosed == nil || foundInitialClosed.Phase != assistantwire.CoreTaskPhaseDone ||
					foundInitialClosed.FailedStartSuperseded != assistantwire.FailedStartSupersededTrue {
					t.Fatalf("todo_initial_rel in closed list = %+v, want done with failed_start_superseded=true", foundInitialClosed)
				}

				// Single-task detail read (subset neighborhood -> todoSupersededFor -> projectTodoReads) must also keep todo_followup_rel open.
				getRes := fx.s.Tool(ctx, assistant.ToolCall{
					Name: "task_get", MachineID: "server", SessionID: "conv1",
					Arguments: json.RawMessage(`{"id":"todo_followup_rel","view":"full"}`),
				})
				if getRes.IsError || len(getRes.Content) == 0 {
					t.Fatalf("task_get failed: %+v", getRes)
				}
				var gotDetail struct {
					Task struct {
						Phase  assistantwire.CoreTaskPhase `json:"phase"`
						DoneAt string                      `json:"done_at"`
						Idle   *assistantwire.CoreTaskIdle `json:"idle"`
					} `json:"task"`
				}
				if err := json.Unmarshal([]byte(getRes.Content[0].Text), &gotDetail); err != nil {
					t.Fatalf("decode task_get: %v (%s)", err, getRes.Content[0].Text)
				}
				if gotDetail.Task.Phase != assistantwire.CoreTaskPhaseIdle || gotDetail.Task.Idle == nil ||
					gotDetail.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished || gotDetail.Task.DoneAt != "" {
					t.Fatalf("task_get todo_followup_rel = %+v, want open idle/finished without done_at", gotDetail.Task)
				}
			})
		}
	})

	t.Run("followup_start_failed_preserves_active_round1_report_review_and_acceptance", func(t *testing.T) {
		fx, store, now := newFixture(t)
		ctx := t.Context()
		round1At := now.Add(-20 * time.Minute)
		retryFailedAt := now.Add(-2 * time.Minute)

		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_followup_review", Title: "Read-only review after failed retry", Origin: "conv1",
			ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: retryFailedAt,
			DoneAt: &retryFailedAt, StartError: "readonly_unsupported: fallback launcher does not support read-only starts",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_followup_review", Supervisor: "conv1", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_review", "box", "worker-r1", "Round 1 review", "/repo", "claude", "", "plan", "plan-1", round1At); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSetting(ctx, db.TodoStagesKey, map[string]any{"todo_followup_review": map[string]bool{"readonly": true}}); err != nil {
			t.Fatal(err)
		}
		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{{
			SessionID: "worker-r1", MachineID: "box", Title: "Round 1 review",
			State: proto.StateUnread, Status: proto.StatusIdle, Agent: "claude",
			PermissionMode: proto.ModePlan, StateSince: round1At, UpdatedAt: round1At,
			LastText: "Round 1 review complete with zero defects.",
		}}
		fx.hub.mu.Unlock()

		// 1. todo_get text must not claim "did not start" when Round 1 already ran.
		todoGet := fx.s.Tool(ctx, assistant.ToolCall{
			Name: "todo_get", MachineID: "server", SessionID: "conv1",
			Arguments: json.RawMessage(`{"id":"todo_followup_review"}`),
		})
		if todoGet.IsError || len(todoGet.Content) == 0 {
			t.Fatalf("todo_get failed: %+v", todoGet)
		}
		if strings.Contains(todoGet.Content[0].Text, "did not start") || !strings.Contains(todoGet.Content[0].Text, "follow-up start failed") {
			t.Fatalf("todo_get text hid prior round: %s", todoGet.Content[0].Text)
		}

		// 2. Round 1's active worker still belongs to the task and can report_to_supervisor(kind=done, findings=[]).
		rep := callAgentTool(t, fx.s, "box", "worker-r1", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Round 1 clean.","findings":[]}`))
		if rep.IsError {
			t.Fatalf("Round 1 worker report_to_supervisor after follow-up start failure failed: %+v", rep)
		}

		// 3. Non-closing task_review (e.g., parked) must not fail with "task is done already".
		parked := fx.tool("conv1", "task_review", map[string]any{
			"todo_id":    "todo_followup_review",
			"verdict":    "parked",
			"reason":     "Waiting for external CI check before final accept",
			"waiting_on": "external_event",
			"until":      now.Add(24 * time.Hour).Format(time.RFC3339),
			"evidence": map[string]any{
				"kind":       "external_event",
				"target":     "ci-check-1",
				"url":        "https://example.com/ci/1",
				"wake":       "Check CI completion",
				"next_actor": "external",
			},
		})
		if parked.IsError {
			t.Fatalf("task_review(parked) after follow-up start failure failed: %+v", parked)
		}

		// 4. task_review(accepted) cleanly closes the task and clears StartError.
		accepted := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_followup_review",
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified Round 1 report cleanly.",
		})
		if accepted.IsError {
			t.Fatalf("task_review(accepted) after follow-up start failure failed: %+v", accepted)
		}
		row, err := store.GetTodo(ctx, "todo_followup_review")
		if err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview || row.StartError != "" {
			t.Fatalf("expected cleanly accepted to-do with cleared StartError, got row=%+v err=%v", row, err)
		}
	})
}
