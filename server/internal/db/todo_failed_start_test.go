package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// A task whose agent never started is closed by the hub with its start error, and waits on the owner (#1077). Ticking it
// done is the owner closing it (#3713): no longer failed, done at that moment by them. Done again on a to-do that was
// simply done leaves it as it was; reopening a failed start still clears the error.
func TestTodoOwnerClosesAFailedStart(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_failed", "todo_done", "todo_retry"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Deploy the panel", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"todo_failed", "todo_retry"} {
		if _, err := d.FailTodo(ctx, id, "machine offline", base.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	done, notDone := true, false
	at := base.Add(time.Hour)
	row, err := d.EditTodo(ctx, "todo_failed", TodoEdit{Done: &done}, at)
	if err != nil || row.StartError != "" || row.DoneAt == nil || !row.DoneAt.Equal(at) || row.DoneBy != "" || row.DoneReason != "" {
		t.Fatalf("owner closing a failed start: %+v %v", row, err)
	}
	if got, err := d.GetTodo(ctx, "todo_failed"); err != nil || got.StartError != "" || !got.DoneAt.Equal(at) {
		t.Fatalf("stored: %+v %v", got, err)
	}

	first := base.Add(2 * time.Minute)
	if _, err := d.EditTodo(ctx, "todo_done", TodoEdit{Done: &done}, first); err != nil {
		t.Fatal(err)
	}
	row, err = d.EditTodo(ctx, "todo_done", TodoEdit{Done: &done}, at)
	if err != nil || row.DoneAt == nil || !row.DoneAt.Equal(first) {
		t.Fatalf("done twice moved done_at: %+v %v", row, err)
	}

	row, err = d.EditTodo(ctx, "todo_retry", TodoEdit{Done: &notDone}, at)
	if err != nil || row.StartError != "" || row.DoneAt != nil || row.ReopenedAt == nil {
		t.Fatalf("reopening a failed start: %+v %v", row, err)
	}
}

func TestCheckPlanTaskSettlementRaw(t *testing.T) {
	run1 := &TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	run2 := &TodoRun{ReopenEpoch: 1, RunEpoch: 2}
	validRaw := json.RawMessage(`{"todo_id":"t1","todo_run":{"reopen_epoch":1,"run_epoch":1},"start_attempt":{"idempotency_key":"k1"}}`)
	for _, tc := range []struct {
		name  string
		state string
		index int
		raw   json.RawMessage
		todo  string
		key   string
		run   *TodoRun
		want  error
	}{
		{"matching task run and key", "started", 0, validRaw, "t1", "k1", run1, nil},
		{"superseded by newer attempt key", "started", 0, validRaw, "t1", "k0", run1, ErrStartAttemptSuperseded},
		{"superseded by newer run", "started", 0, validRaw, "t1", "k1", run2, ErrStartAttemptSuperseded},
		{"superseded when caller has nil run against persisted run", "started", 0, validRaw, "t1", "k1", nil, ErrStartAttemptSuperseded},
		{"superseded by different todo id", "started", 0, validRaw, "t2", "k1", run1, ErrStartAttemptSuperseded},
		{"plan no longer started", "dismissed", 0, validRaw, "t1", "k1", run1, ErrStartAttemptSuperseded},
		{"empty task json", "started", 0, nil, "t1", "k1", run1, ErrStartAttemptSuperseded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkPlanTaskSettlementRaw(tc.state, tc.index, tc.raw, tc.todo, tc.key, tc.run); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func testPlanTasksJSON(t *testing.T, todoID string, run TodoRun, attemptKey string, queue json.RawMessage) json.RawMessage {
	t.Helper()
	task := map[string]any{
		"todo_id": todoID,
		"todo_run": map[string]int64{
			"reopen_epoch": run.ReopenEpoch,
			"run_epoch":    run.RunEpoch,
		},
		"start_attempt": map[string]string{
			"idempotency_key": attemptKey,
		},
	}
	if len(queue) > 0 {
		task["queue"] = queue
	}
	raw, err := json.Marshal([]map[string]any{task})
	if err != nil {
		t.Fatalf("marshal plan tasks: %v", err)
	}
	return raw
}

func waitForPGBackendLock(t *testing.T, d *DB, ctx context.Context, queryFilter string, earlyDone <-chan error) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-earlyDone:
			t.Fatalf("operation returned before holder released lock: %v", err)
		default:
		}
		var ev string
		err := d.pool.QueryRow(ctx, `
			SELECT COALESCE(wait_event, '')
			FROM pg_stat_activity
			WHERE datname = current_database()
			  AND pid <> pg_backend_pid()
			  AND state = 'active'
			  AND wait_event_type = 'Lock'
			  AND ($1 = '' OR query ILIKE $1)
			LIMIT 1
		`, queryFilter).Scan(&ev)
		if err == nil && ev != "" {
			return ev
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for backend lock (%s): last err=%v", queryFilter, err)
		}
		select {
		case err := <-earlyDone:
			t.Fatalf("operation returned before holder released lock: %v", err)
		case <-ticker.C:
		}
	}
}

func TestFailTodoForPlanTaskMatchingAndMissingPlan(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)

	t.Run("matching_succeeds", func(t *testing.T) {
		if err := d.CreateTodo(ctx, TodoRow{ID: "todo_match", Title: "Matching settlement", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, "todo_match", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: "plan_match", Conversation: "conv1",
			Tasks:     testPlanTasksJSON(t, "todo_match", run, "k1", nil),
			State:     "started",
			CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		failAt := base.Add(time.Minute)
		row, err := d.FailTodoForPlanTask(ctx, "todo_match", "launcher refused", failAt, "plan_match", 0, "k1", &run)
		if err != nil || row == nil || row.StartError != "launcher refused" || row.DoneAt == nil || !row.DoneAt.Equal(failAt) {
			t.Fatalf("FailTodoForPlanTask = %+v, %v", row, err)
		}
		got, err := d.GetTodo(ctx, "todo_match")
		if err != nil || got.StartError != "launcher refused" || got.DoneAt == nil || !got.DoneAt.Equal(failAt) {
			t.Fatalf("persisted todo = %+v, %v", got, err)
		}
	})

	t.Run("missing_plan_fails_closed", func(t *testing.T) {
		if err := d.CreateTodo(ctx, TodoRow{ID: "todo_missing_plan", Title: "Missing plan", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, "todo_missing_plan", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		row, err := d.FailTodoForPlanTask(ctx, "todo_missing_plan", "stale failure", base.Add(time.Minute), "plan_does_not_exist", 0, "k1", &run)
		if !errors.Is(err, ErrStartAttemptSuperseded) || row != nil {
			t.Fatalf("expected ErrStartAttemptSuperseded for missing plan, got row=%+v err=%v", row, err)
		}
		got, err := d.GetTodo(ctx, "todo_missing_plan")
		if err != nil || got.DoneAt != nil || got.StartError != "" {
			t.Fatalf("todo mutated despite missing plan: %+v, %v", got, err)
		}
	})

	// No newer attempt can settle an unkeyed start (an older node, or a plan never saved), so a missing plan does not
	// leave its definite failure, or its Agent's link, unrecorded.
	t.Run("missing_plan_unkeyed_still_settles", func(t *testing.T) {
		if err := d.CreateTodo(ctx, TodoRow{ID: "todo_unkeyed", Title: "Unkeyed start", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, "todo_unkeyed", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		failAt := base.Add(time.Minute)
		row, err := d.FailTodoForPlanTask(ctx, "todo_unkeyed", "deadline exceeded", failAt, "plan_does_not_exist", 0, "", &run)
		if err != nil || row == nil || row.StartError != "deadline exceeded" || row.DoneAt == nil {
			t.Fatalf("FailTodoForPlanTask without a key = %+v, %v", row, err)
		}
		if err := d.CreateTodo(ctx, TodoRow{ID: "todo_unkeyed_link", Title: "Unkeyed link", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		linkRun, err := d.QueueTodoRun(ctx, "todo_unkeyed_link", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkTodoAgentForPlanTask(ctx, "todo_unkeyed_link", "box", "sess-unkeyed", "Unkeyed link", "/code", "claude", "", "assistant_start", "", false, failAt, "plan_does_not_exist", 0, "", &linkRun); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask without a key: %v", err)
		}
	})
}

func TestFailTodoForPlanTaskConcurrentKeySwapWhileLocked(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 19, 1, 5, 0, 0, time.UTC)

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_swap", Title: "Row-lock swap", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	run, err := d.QueueTodoRun(ctx, "todo_swap", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{
		ID: "plan_swap", Conversation: "conv1",
		Tasks:     testPlanTasksJSON(t, "todo_swap", run, "k1", nil),
		State:     "started",
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}

	holderTx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holderTx.Rollback(ctx) }()
	var lockedID string
	if err := holderTx.QueryRow(ctx, `SELECT id FROM task_plans WHERE id = $1 FOR UPDATE`, "plan_swap").Scan(&lockedID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, ferr := d.FailTodoForPlanTask(ctx, "todo_swap", "stale k1 failure", base.Add(time.Minute), "plan_swap", 0, "k1", &run)
		done <- ferr
	}()
	waitForPGBackendLock(t, d, ctx, `%FROM task_plans%`, done)

	nextTasks := testPlanTasksJSON(t, "todo_swap", run, "k2", nil)
	if _, err := holderTx.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
		"plan_swap", []byte(nextTasks), base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := holderTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-done; !errors.Is(err, ErrStartAttemptSuperseded) {
		t.Fatalf("expected ErrStartAttemptSuperseded after concurrent key swap, got %v", err)
	}
	got, err := d.GetTodo(ctx, "todo_swap")
	if err != nil || got.DoneAt != nil || got.StartError != "" {
		t.Fatalf("todo mutated after key swap: %+v, %v", got, err)
	}
	plan, err := d.TaskPlan(ctx, "plan_swap")
	if err != nil {
		t.Fatal(err)
	}
	var stored []struct {
		StartAttempt *struct {
			Key string `json:"idempotency_key"`
		} `json:"start_attempt"`
	}
	if err := json.Unmarshal(plan.Tasks, &stored); err != nil || len(stored) != 1 || stored[0].StartAttempt == nil || stored[0].StartAttempt.Key != "k2" {
		t.Fatalf("plan did not preserve k2: %s (%v)", string(plan.Tasks), err)
	}
}

func TestFailTodoForPlanTaskAndCompareTaskQueueNoDeadlock(t *testing.T) {
	t.Run("interleaved_todos_then_task_plans_no_deadlock", func(t *testing.T) {
		d, ctx := open(t), context.Background()
		base := time.Date(2026, 12, 19, 1, 20, 0, 0, time.UTC)

		if err := d.CreateTodo(ctx, TodoRow{ID: "todo_dl", Title: "Lock order interleave", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, "todo_dl", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: "plan_dl", Conversation: "conv1",
			Tasks:     testPlanTasksJSON(t, "todo_dl", run, "k1", nil),
			State:     "started",
			CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}

		// Connection 1 locks todos FIRST (same order as CompareTaskQueue / ClaimUnstartedTaskQueue).
		tx1, err := d.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()
		if _, err := LockTodoTx(ctx, tx1, "todo_dl"); err != nil {
			t.Fatal(err)
		}

		// Connection 2 runs FailTodoForPlanTask and must wait on todos WITHOUT holding task_plans.
		failDone := make(chan error, 1)
		go func() {
			_, ferr := d.FailTodoForPlanTask(ctx, "todo_dl", "stale k1 failure", base.Add(time.Minute), "plan_dl", 0, "k1", &run)
			failDone <- ferr
		}()
		waitForPGBackendLock(t, d, ctx, `%FROM todos%`, failDone)

		// Connection 1 now updates task_plans replacing k1 -> k2 and commits: must not deadlock (40P01).
		nextTasks := testPlanTasksJSON(t, "todo_dl", run, "k2", nil)
		if _, err := tx1.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
			"plan_dl", []byte(nextTasks), base.Add(30*time.Second)); err != nil {
			t.Fatalf("tx1 update task_plans failed: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("tx1 commit failed: %v", err)
		}

		failErr := <-failDone
		var pgErr *pgconn.PgError
		if errors.As(failErr, &pgErr) && pgErr.Code == "40P01" {
			t.Fatalf("unexpected PostgreSQL deadlock 40P01: %v", failErr)
		}
		if !errors.Is(failErr, ErrStartAttemptSuperseded) {
			t.Fatalf("expected ErrStartAttemptSuperseded after tx1 replaced key, got %v", failErr)
		}
		got, err := d.GetTodo(ctx, "todo_dl")
		if err != nil || got.DoneAt != nil || got.StartError != "" {
			t.Fatalf("todo mutated despite superseded key: %+v, %v", got, err)
		}
	})

	t.Run("concurrent_compare_task_queue_and_fail_todo_no_deadlock", func(t *testing.T) {
		d, ctx := open(t), context.Background()
		base := time.Date(2026, 12, 19, 1, 25, 0, 0, time.UTC)
		beforeQ := json.RawMessage(`{"key":"machine_reconnect","claimed":false}`)
		afterQ := json.RawMessage(`{"key":"machine_reconnect","claimed":true}`)

		for round := range 8 {
			todoID := fmt.Sprintf("todo_conc_%d", round)
			planID := fmt.Sprintf("plan_conc_%d", round)
			if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Concurrent lock order", CreatedAt: base, UpdatedAt: base}); err != nil {
				t.Fatal(err)
			}
			run, err := d.QueueTodoRun(ctx, todoID, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.CreateTaskPlan(ctx, TaskPlanRow{
				ID: planID, Conversation: "conv1",
				Tasks:     testPlanTasksJSON(t, todoID, run, "k1", beforeQ),
				State:     "started",
				CreatedAt: base, UpdatedAt: base,
			}); err != nil {
				t.Fatal(err)
			}

			start := make(chan struct{})
			qDone := make(chan error, 1)
			fDone := make(chan error, 1)
			go func() {
				<-start
				_, qerr := d.CompareTaskQueue(ctx, planID, 0, todoID, beforeQ, afterQ, nil, &run, base.Add(10*time.Second), &TodoDispatchGate{})
				qDone <- qerr
			}()
			go func() {
				<-start
				_, ferr := d.FailTodoForPlanTask(ctx, todoID, "launcher refused", base.Add(20*time.Second), planID, 0, "k1", &run)
				fDone <- ferr
			}()
			close(start)

			qErr, fErr := <-qDone, <-fDone
			for name, err := range map[string]error{"CompareTaskQueue": qErr, "FailTodoForPlanTask": fErr} {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					t.Fatalf("round %d %s hit deadlock 40P01: %v", round, name, err)
				}
				if err != nil {
					t.Fatalf("round %d %s unexpected error: %v", round, name, err)
				}
			}
			got, err := d.GetTodo(ctx, todoID)
			if err != nil || got.StartError != "launcher refused" || got.DoneAt == nil {
				t.Fatalf("round %d final todo state unexpected: %+v, %v", round, got, err)
			}
		}
	})
}

func TestLinkTodoAgentForPlanTaskAtomicSettlement(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 19, 1, 30, 0, 0, time.UTC)

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_link_ok", Title: "Link match", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	runOK, err := d.QueueTodoRun(ctx, "todo_link_ok", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{
		ID: "plan_link_ok", Conversation: "conv1",
		Tasks:     testPlanTasksJSON(t, "todo_link_ok", runOK, "k1", nil),
		State:     "started",
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := d.LinkTodoAgentForPlanTask(ctx, "todo_link_ok", "box", "sess-stale", "Link match", "/code", "claude", "", "assistant_start", "", false, base.Add(time.Second), "plan_link_ok", 0, "k0", &runOK); !errors.Is(err, ErrStartAttemptSuperseded) {
		t.Fatalf("stale key link = %v, want ErrStartAttemptSuperseded", err)
	}
	if _, err := d.LinkTodoAgentForPlanTask(ctx, "todo_link_ok", "box", "sess-missing", "Link match", "/code", "claude", "", "assistant_start", "", false, base.Add(time.Second), "plan_missing", 0, "k1", &runOK); !errors.Is(err, ErrStartAttemptSuperseded) {
		t.Fatalf("missing plan link = %v, want ErrStartAttemptSuperseded", err)
	}
	agents, err := d.ListAllTodoAgents(ctx)
	if err != nil || len(agents) != 0 {
		t.Fatalf("superseded/missing link inserted agent rows: %+v, %v", agents, err)
	}

	if _, err := d.LinkTodoAgentForPlanTask(ctx, "todo_link_ok", "box", "sess-ok", "Link match", "/code", "claude", "", "assistant_start", "", false, base.Add(2*time.Second), "plan_link_ok", 0, "k1", &runOK); err != nil {
		t.Fatalf("matching LinkTodoAgentForPlanTask failed: %v", err)
	}
	agents, err = d.ListAllTodoAgents(ctx)
	if err != nil || len(agents) != 1 || agents[0].SessionID != "sess-ok" {
		t.Fatalf("matching link did not persist agent: %+v, %v", agents, err)
	}
}

func TestCompareTaskQueueAttemptRejectsConcurrentKeySwap(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_q_swap", Title: "Queue CAS attempt key", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	run, err := d.QueueTodoRun(ctx, "todo_q_swap", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{
		ID: "plan_q_swap", Conversation: "conv1",
		Tasks:     testPlanTasksJSON(t, "todo_q_swap", run, "k1", nil),
		State:     "started",
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}

	holderTx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holderTx.Rollback(ctx) }()
	var lockedID string
	if err := holderTx.QueryRow(ctx, `SELECT id FROM task_plans WHERE id = $1 FOR UPDATE`, "plan_q_swap").Scan(&lockedID); err != nil {
		t.Fatal(err)
	}

	waitQ := json.RawMessage(`{"key":"machine_reconnect","claimed":false}`)
	type casResult struct {
		changed bool
		err     error
	}
	done := make(chan casResult, 1)
	earlyErr := make(chan error, 1)
	go func() {
		changed, cerr := d.CompareTaskQueueAttempt(ctx, "plan_q_swap", 0, "todo_q_swap", json.RawMessage(`null`), waitQ, nil, &run, "k1", base.Add(time.Minute), nil)
		if cerr != nil {
			earlyErr <- cerr
		}
		done <- casResult{changed: changed, err: cerr}
	}()
	waitForPGBackendLock(t, d, ctx, `%UPDATE task_plans%`, earlyErr)

	// Swap attempt key k1 -> k2 while the old CompareTaskQueueAttempt waits on task_plans row lock.
	nextTasks := testPlanTasksJSON(t, "todo_q_swap", run, "k2", nil)
	if _, err := holderTx.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
		"plan_q_swap", []byte(nextTasks), base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := holderTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	res := <-done
	if res.err != nil || res.changed {
		t.Fatalf("stale CompareTaskQueueAttempt = (%v, %v), want (false, nil)", res.changed, res.err)
	}
	plan, err := d.TaskPlan(ctx, "plan_q_swap")
	if err != nil {
		t.Fatal(err)
	}
	var stored []struct {
		Queue        json.RawMessage `json:"queue"`
		StartAttempt *struct {
			Key string `json:"idempotency_key"`
		} `json:"start_attempt"`
	}
	if err := json.Unmarshal(plan.Tasks, &stored); err != nil || len(stored) != 1 || stored[0].StartAttempt == nil || stored[0].StartAttempt.Key != "k2" || len(stored[0].Queue) != 0 {
		t.Fatalf("stale queue CAS corrupted newer attempt: %s (%v)", string(plan.Tasks), err)
	}

	// Mismatched run with matching key must also be rejected.
	wrongRun := TodoRun{ReopenEpoch: run.ReopenEpoch, RunEpoch: run.RunEpoch + 1}
	if changed, err := d.CompareTaskQueueAttempt(ctx, "plan_q_swap", 0, "todo_q_swap", json.RawMessage(`null`), waitQ, nil, &wrongRun, "k2", base.Add(2*time.Minute), nil); err != nil || changed {
		t.Fatalf("mismatched run CompareTaskQueueAttempt = (%v, %v), want (false, nil)", changed, err)
	}

	// Matching key and run succeeds.
	if changed, err := d.CompareTaskQueueAttempt(ctx, "plan_q_swap", 0, "todo_q_swap", json.RawMessage(`null`), waitQ, nil, &run, "k2", base.Add(3*time.Minute), nil); err != nil || !changed {
		t.Fatalf("matching CompareTaskQueueAttempt = (%v, %v), want (true, nil)", changed, err)
	}
}

func TestCompareTaskQueueAttemptReconnectClaimRelease(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 19, 2, 30, 0, 0, time.UTC)

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_rc_rel", Title: "Reconnect claim release", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	run1, err := d.QueueTodoRun(ctx, "todo_rc_rel", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	claimedQ := json.RawMessage(`{"key":"machine_reconnect","claimed":true}`)
	unclaimedQ := json.RawMessage(`{"key":"machine_reconnect","claimed":false}`)
	initialTask, err := json.Marshal([]map[string]any{{
		"todo_id": "todo_rc_rel",
		"queue":   json.RawMessage(claimedQ),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{
		ID: "plan_rc_rel", Conversation: "conv1",
		Tasks:     initialTask,
		State:     "started",
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate first reconnect ensureStartAttempt persisting key k1 and run1 while queue remains claimed.
	mintedTasks := testPlanTasksJSON(t, "todo_rc_rel", run1, "k1", claimedQ)
	if _, err := d.pool.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
		"plan_rc_rel", []byte(mintedTasks), base.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}

	// Old empty-key / nil-run callback must NOT match and must NOT relax empty-key matching.
	if changed, err := d.CompareTaskQueueAttempt(ctx, "plan_rc_rel", 0, "todo_rc_rel", claimedQ, unclaimedQ, nil, nil, "", base.Add(20*time.Second), nil); err != nil || changed {
		t.Fatalf("empty-key CompareTaskQueueAttempt = (%v, %v), want (false, nil)", changed, err)
	}

	// Passing the execution's owned run1 and minted key k1 releases the claim atomically.
	if changed, err := d.CompareTaskQueueAttempt(ctx, "plan_rc_rel", 0, "todo_rc_rel", claimedQ, unclaimedQ, nil, &run1, "k1", base.Add(30*time.Second), nil); err != nil || !changed {
		t.Fatalf("owned (run1, k1) CompareTaskQueueAttempt = (%v, %v), want (true, nil)", changed, err)
	}

	// Concurrent two-connection interleaving: stale (run1, k1) release must reject both key swap and run change
	// without touching the newer claim or placement.
	for _, tc := range []struct {
		name    string
		swapKey bool
	}{
		{name: "concurrent_key_swap_preserves_new_claim_and_placement", swapKey: true},
		{name: "concurrent_run_change_preserves_new_claim_and_placement", swapKey: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTasks := testPlanTasksJSON(t, "todo_rc_rel", run1, "k1", claimedQ)
			if _, err := d.pool.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
				"plan_rc_rel", []byte(resetTasks), base.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}

			holderTx, err := d.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holderTx.Rollback(ctx) }()
			var lockedID string
			if err := holderTx.QueryRow(ctx, `SELECT id FROM task_plans WHERE id = $1 FOR UPDATE`, "plan_rc_rel").Scan(&lockedID); err != nil {
				t.Fatal(err)
			}

			type casResult struct {
				changed bool
				err     error
			}
			done := make(chan casResult, 1)
			earlyErr := make(chan error, 1)
			stalePlacement := json.RawMessage(`{"reason":"stale-release-placement"}`)
			go func() {
				changed, cerr := d.CompareTaskQueueAttempt(ctx, "plan_rc_rel", 0, "todo_rc_rel", claimedQ, unclaimedQ, stalePlacement, &run1, "k1", base.Add(2*time.Minute), nil)
				if cerr != nil {
					earlyErr <- cerr
				}
				done <- casResult{changed: changed, err: cerr}
			}()
			waitForPGBackendLock(t, d, ctx, `%UPDATE task_plans%`, earlyErr)

			nextRun := run1
			nextKey := "k1"
			if tc.swapKey {
				nextKey = "k2"
			} else {
				nextRun = TodoRun{ReopenEpoch: run1.ReopenEpoch, RunEpoch: run1.RunEpoch + 1}
			}
			nextRow, err := json.Marshal([]map[string]any{{
				"todo_id":  "todo_rc_rel",
				"todo_run": map[string]int64{"reopen_epoch": nextRun.ReopenEpoch, "run_epoch": nextRun.RunEpoch},
				"start_attempt": map[string]string{
					"idempotency_key": nextKey,
				},
				"queue":     json.RawMessage(claimedQ),
				"placement": map[string]string{"reason": "newer-pg-placement"},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holderTx.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, updated_at = $3 WHERE id = $1`,
				"plan_rc_rel", []byte(nextRow), base.Add(90*time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := holderTx.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			res := <-done
			if res.err != nil || res.changed {
				t.Fatalf("stale CompareTaskQueueAttempt = (%v, %v), want (false, nil)", res.changed, res.err)
			}
			plan, err := d.TaskPlan(ctx, "plan_rc_rel")
			if err != nil {
				t.Fatal(err)
			}
			var stored []struct {
				Run          *TodoRun `json:"todo_run"`
				StartAttempt *struct {
					Key string `json:"idempotency_key"`
				} `json:"start_attempt"`
				Queue *struct {
					Claimed bool `json:"claimed"`
				} `json:"queue"`
				Placement *struct {
					Reason string `json:"reason"`
				} `json:"placement"`
			}
			if err := json.Unmarshal(plan.Tasks, &stored); err != nil || len(stored) != 1 {
				t.Fatalf("unmarshal plan tasks: %v raw=%s", err, string(plan.Tasks))
			}
			if stored[0].StartAttempt == nil || stored[0].StartAttempt.Key != nextKey {
				t.Fatalf("attempt key corrupted: %+v, want %q", stored[0].StartAttempt, nextKey)
			}
			if stored[0].Run == nil || *stored[0].Run != nextRun {
				t.Fatalf("todo_run corrupted: %+v, want %+v", stored[0].Run, nextRun)
			}
			if stored[0].Queue == nil || !stored[0].Queue.Claimed {
				t.Fatalf("new claim released by stale callback: %+v", stored[0].Queue)
			}
			if stored[0].Placement == nil || stored[0].Placement.Reason != "newer-pg-placement" {
				t.Fatalf("new placement overwritten by stale callback: %+v", stored[0].Placement)
			}
		})
	}
}

func TestLinkTodoAgentForPlanTaskClearsStartFailedButKeepsClosedDone(t *testing.T) {
	d, ctx := open(t), context.Background()
	base := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)

	t.Run("start_failed_recovers_to_running_on_live_plan_link", func(t *testing.T) {
		const todoID = "todo_link_recover_failed"
		const planID = "plan_link_recover_failed"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Slow launch", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1",
			Tasks:     testPlanTasksJSON(t, todoID, run, "", nil),
			State:     "started",
			CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.FailTodo(ctx, todoID, "Another task session is already starting in this workspace.", base.Add(30*time.Second), &run); err != nil {
			t.Fatalf("FailTodo: %v", err)
		}
		failedState, err := d.ReadTodoState(ctx, todoID)
		if err != nil || failedState.State.ExecutionState != "start_failed" || failedState.Legacy.DoneAt == nil || failedState.Legacy.StartError == "" {
			t.Fatalf("precondition failed: state=%+v err=%v", failedState, err)
		}

		// Original launch succeeds and attaches its live session (allowDone=false, startError="").
		beforeRun := run
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-orig", "Slow launch", "/ws/a", "codex", "", "manual", "", false, base.Add(2*time.Minute), planID, 0, "", &run); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask on start_failed todo = %v, want nil", err)
		}
		if run.ReopenEpoch != beforeRun.ReopenEpoch || run.RunEpoch != beforeRun.RunEpoch+1 {
			t.Fatalf("recovered run = %+v, want reopen=%d run=%d", run, beforeRun.ReopenEpoch, beforeRun.RunEpoch+1)
		}
		if dbRun, err := d.ReadTodoRun(ctx, todoID); err != nil || dbRun != run {
			t.Fatalf("ReadTodoRun after recovery = (%+v, %v), want %+v", dbRun, err, run)
		}
		row, err := d.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt != nil || row.StartError != "" || row.DoneBy != "" || row.DoneReason != "" {
			t.Fatalf("stale start_failed fields survived live link: DoneAt=%v StartError=%q DoneBy=%q DoneReason=%q",
				row.DoneAt, row.StartError, row.DoneBy, row.DoneReason)
		}
		st, err := d.ReadTodoState(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
			t.Fatalf("state after live link = %+v, want lifecycle=open execution_state=running", st.State)
		}
	})

	t.Run("user_completed_todo_still_returns_ErrTodoCompleted_and_stays_done", func(t *testing.T) {
		const todoID = "todo_link_closed_by_user"
		const planID = "plan_link_closed_by_user"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "User finished", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1",
			Tasks:     testPlanTasksJSON(t, todoID, run, "", nil),
			State:     "started",
			CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		done := true
		if _, err := d.UpdateTodo(ctx, todoID, nil, nil, &done, base.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-late", "User finished", "/ws/b", "codex", "", "manual", "", false, base.Add(20*time.Second), planID, 0, "", &run); !errors.Is(err, ErrTodoCompleted) {
			t.Fatalf("LinkTodoAgentForPlanTask(allowDone=false) on closed todo = %v, want ErrTodoCompleted", err)
		}
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-late", "User finished", "/ws/b", "codex", "", "manual", "", true, base.Add(20*time.Second), planID, 0, "", &run); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask(allowDone=true) on closed todo = %v", err)
		}
		row, err := d.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt == nil || row.StartError != "" {
			t.Fatalf("closed todo altered by allowDone link: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
		}
		st, err := d.ReadTodoState(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State.Lifecycle != "closed" {
			t.Fatalf("closed todo lifecycle = %q, want closed", st.State.Lifecycle)
		}
	})

	t.Run("unrelated_link_does_not_clear_start_failed_but_exact_creation_id_does", func(t *testing.T) {
		const todoID = "todo_link_creation_guard"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Creation guard", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.FailTodo(ctx, todoID, "launcher crashed", base.Add(15*time.Second), &run); err != nil {
			t.Fatal(err)
		}
		// Unrelated manual or workspace auto-link must NOT clear a genuine start_failed.
		if _, err := d.LinkTodoAgent(ctx, todoID, "box", "sess-unrelated", "Unrelated", "/ws/u", "codex", "", base.Add(20*time.Second)); !errors.Is(err, ErrTodoCompleted) {
			t.Fatalf("manual LinkTodoAgent on start_failed = %v, want ErrTodoCompleted", err)
		}
		if _, _, err := d.AutoLinkUnlinkedTodoAgent(ctx, todoID, "box", "sess-ws", "Workspace", "/ws/u", "codex", "", "space", "box/u", base.Add(21*time.Second), nil); !errors.Is(err, ErrTodoCompleted) {
			t.Fatalf("AutoLinkUnlinkedTodoAgent on start_failed = %v, want ErrTodoCompleted", err)
		}
		if st, err := d.ReadTodoState(ctx, todoID); err != nil || st.State.ExecutionState != "start_failed" {
			t.Fatalf("unrelated links altered start_failed state: %+v %v", st, err)
		}

		// Delayed exact creation-id link (source="assistant_start") recovers start_failed -> running,
		// leaves the caller's shared CreationRun pointer untouched (no data race), and atomically
		// settles matching started task_plans rows so a late RPC return or queue sweep stays aligned.
		const planID = "plan_link_creation_guard"
		const siblingID = "todo_link_creation_sibling"
		if err := d.CreateTodo(ctx, TodoRow{ID: siblingID, Title: "Sibling", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		siblingRun, err := d.QueueTodoRun(ctx, siblingID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		planTasks, err := json.Marshal([]map[string]any{
			{
				"todo_id":       siblingID,
				"todo_run":      map[string]int64{"reopen_epoch": siblingRun.ReopenEpoch, "run_epoch": siblingRun.RunEpoch},
				"start_attempt": map[string]string{"idempotency_key": "k-sib"},
			},
			{
				"todo_id":             todoID,
				"todo_run":            map[string]int64{"reopen_epoch": run.ReopenEpoch, "run_epoch": run.RunEpoch},
				"start_attempt":       map[string]string{"idempotency_key": "k-create"},
				"start_op_id":         "k-create",
				"dispatch_action_key": "act-1",
				"error":               "launcher crashed",
				"error_code":          "launcher_failed",
				"queue":               map[string]any{"key": "machine_reconnect", "claimed": true},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1", Tasks: planTasks, State: "started", CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		beforeRun := run
		inserted, _, err := d.AutoLinkUnlinkedTodoAgentOfDoneTask(ctx, todoID, "box", "sess-created", "Creation guard", "/ws/c", "codex", "", "assistant_start", todoID, base.Add(30*time.Second), &run)
		if err != nil || !inserted {
			t.Fatalf("AutoLinkUnlinkedTodoAgentOfDoneTask = (%v, %v), want (true, nil)", inserted, err)
		}
		if run != beforeRun {
			t.Fatalf("AutoLinkUnlinkedTodoAgentOfDoneTask mutated caller run pointer: got %+v, want unchanged %+v", run, beforeRun)
		}
		wantRun := TodoRun{ReopenEpoch: beforeRun.ReopenEpoch, RunEpoch: beforeRun.RunEpoch + 1}
		if dbRun, err := d.ReadTodoRun(ctx, todoID); err != nil || dbRun != wantRun {
			t.Fatalf("delayed creation-id DB run = (%+v, %v), want %+v", dbRun, err, wantRun)
		}
		row, err := d.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt != nil || row.StartError != "" {
			t.Fatalf("delayed creation-id link kept stale start_failed: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
		}
		st, err := d.ReadTodoState(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
			t.Fatalf("state after delayed creation-id link = %+v, want open/running", st.State)
		}
		planRow, err := d.TaskPlan(ctx, planID)
		if err != nil {
			t.Fatal(err)
		}
		var hasQueue bool
		if err := d.QueryRow(ctx, `SELECT COALESCE(has_queue, false) FROM task_plans WHERE id = $1`, planID).Scan(&hasQueue); err != nil {
			t.Fatal(err)
		}
		var stored []struct {
			TodoID       string          `json:"todo_id"`
			StartOpID    string          `json:"start_op_id"`
			ActionKey    string          `json:"dispatch_action_key"`
			Error        string          `json:"error"`
			ErrorCode    string          `json:"error_code"`
			Run          *TodoRun        `json:"todo_run"`
			StartAttempt json.RawMessage `json:"start_attempt"`
			Queue        json.RawMessage `json:"queue"`
		}
		if err := json.Unmarshal(planRow.Tasks, &stored); err != nil {
			t.Fatalf("unmarshal plan tasks: %v", err)
		}
		if len(stored) != 2 {
			t.Fatalf("stored tasks len = %d, want 2", len(stored))
		}
		if stored[0].Run == nil || *stored[0].Run != siblingRun || len(stored[0].StartAttempt) == 0 {
			t.Fatalf("sibling task modified by delayed auto-link plan settlement: %+v", stored[0])
		}
		if stored[1].Run == nil || *stored[1].Run != wantRun {
			t.Fatalf("delayed auto-link did not rebind plan todo_run: got %+v, want %+v", stored[1].Run, wantRun)
		}
		if hasQueue || len(stored[1].Queue) != 0 || len(stored[1].StartAttempt) != 0 || stored[1].StartOpID != "" || stored[1].ActionKey != "" || stored[1].Error != "" || stored[1].ErrorCode != "" {
			t.Fatalf("delayed auto-link left stale plan settlement fields: hasQueue=%v task=%+v", hasQueue, stored[1])
		}
		// A late original session.start RPC returning after delayed auto-link already settled the plan
		// sees ErrStartAttemptSuperseded and exits cleanly without failing the task.
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-created", "Creation guard", "/ws/c", "codex", "", "manual", "", false, base.Add(35*time.Second), planID, 1, "k-create", &beforeRun); !errors.Is(err, ErrStartAttemptSuperseded) {
			t.Fatalf("late LinkTodoAgentForPlanTask after delayed auto-link = %v, want ErrStartAttemptSuperseded", err)
		}
	})

	t.Run("cancelled_todo_is_not_revived_by_delayed_creation_id_link", func(t *testing.T) {
		const todoID = "todo_link_cancelled_guard"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Cancelled launch", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.CancelTodo(ctx, todoID, "", nil, base.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
		inserted, _, err := d.AutoLinkUnlinkedTodoAgentOfDoneTask(ctx, todoID, "box", "sess-cancel", "Cancelled launch", "/ws/x", "codex", "", "assistant_start", todoID, base.Add(20*time.Second), &run)
		if err != nil || !inserted {
			t.Fatalf("AutoLinkUnlinkedTodoAgentOfDoneTask on cancelled = (%v, %v), want (true, nil)", inserted, err)
		}
		row, err := d.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt == nil || row.DoneBy != DoneByCancelled {
			t.Fatalf("cancelled todo was revived: DoneAt=%v DoneBy=%q", row.DoneAt, row.DoneBy)
		}
		if st, err := d.ReadTodoState(ctx, todoID); err != nil || st.State.Lifecycle != "cancelled" {
			t.Fatalf("cancelled lifecycle altered: %+v %v", st, err)
		}
	})

	t.Run("start_failed_recovery_rebinds_plan_todo_run_atomically_for_settlement", func(t *testing.T) {
		const siblingID = "todo_link_rebind_sibling"
		const todoID = "todo_link_rebind_target"
		const planID = "plan_link_rebind_target"
		for _, id := range []string{siblingID, todoID} {
			if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
				t.Fatal(err)
			}
		}
		siblingRun, err := d.QueueTodoRun(ctx, siblingID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		queueJSON := json.RawMessage(`{"key":"machine_reconnect","queued_at":"2026-12-27T18:00:00Z","next_at":"2026-12-27T18:30:00Z","claimed":true}`)
		tasksRaw, err := json.Marshal([]map[string]any{
			{
				"todo_id": siblingID,
				"todo_run": map[string]int64{
					"reopen_epoch": siblingRun.ReopenEpoch,
					"run_epoch":    siblingRun.RunEpoch,
				},
				"start_attempt": map[string]string{"idempotency_key": "k-sib"},
			},
			{
				"todo_id": todoID,
				"todo_run": map[string]int64{
					"reopen_epoch": run.ReopenEpoch,
					"run_epoch":    run.RunEpoch,
				},
				"start_attempt": map[string]string{"idempotency_key": "k1"},
				"queue":         queueJSON,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1", Tasks: tasksRaw, State: "started", CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.FailTodoForPlanTask(ctx, todoID, "Another task session is already starting in this workspace.", base.Add(30*time.Second), planID, 1, "k1", &run); err != nil {
			t.Fatalf("FailTodoForPlanTask precondition: %v", err)
		}

		// A superseded attempt key must roll back atomically without mutating todo, plan, or caller run.
		staleRun := run
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-stale", "Target", "/ws/a", "codex", "", "manual", "", false, base.Add(40*time.Second), planID, 1, "k0", &staleRun); !errors.Is(err, ErrStartAttemptSuperseded) {
			t.Fatalf("stale key recovery link = %v, want ErrStartAttemptSuperseded", err)
		}
		if staleRun != run {
			t.Fatalf("caller run mutated on rollback: got %+v, want %+v", staleRun, run)
		}

		// Matching late original link recovers start_failed -> running and atomically rebinds tasks[1].todo_run.
		beforeRun := run
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-orig", "Target", "/ws/a", "codex", "", "manual", "", false, base.Add(2*time.Minute), planID, 1, "k1", &run); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask recovery = %v, want nil", err)
		}
		wantRun := TodoRun{ReopenEpoch: beforeRun.ReopenEpoch, RunEpoch: beforeRun.RunEpoch + 1}
		if run != wantRun {
			t.Fatalf("caller run after recovery = %+v, want %+v", run, wantRun)
		}

		planRow, err := d.TaskPlan(ctx, planID)
		if err != nil {
			t.Fatal(err)
		}
		var stored []struct {
			TodoID       string   `json:"todo_id"`
			Run          *TodoRun `json:"todo_run"`
			StartAttempt *struct {
				Key string `json:"idempotency_key"`
			} `json:"start_attempt"`
			Queue json.RawMessage `json:"queue"`
		}
		if err := json.Unmarshal(planRow.Tasks, &stored); err != nil {
			t.Fatalf("unmarshal tasks: %v", err)
		}
		if len(stored) != 2 {
			t.Fatalf("stored tasks len = %d, want 2", len(stored))
		}
		if stored[0].Run == nil || *stored[0].Run != siblingRun || stored[0].StartAttempt == nil || stored[0].StartAttempt.Key != "k-sib" {
			t.Fatalf("sibling task modified by rebind: %+v", stored[0])
		}
		if stored[1].Run == nil || *stored[1].Run != wantRun {
			t.Fatalf("persisted plan todo_run = %+v, want %+v", stored[1].Run, wantRun)
		}
		if stored[1].StartAttempt == nil || stored[1].StartAttempt.Key != "k1" || len(stored[1].Queue) == 0 {
			t.Fatalf("rebind unexpectedly dropped attempt/queue before settlement: %+v", stored[1])
		}

		// Queue CAS with stale epoch must fail; queue CAS with recovered epoch must succeed.
		okOld, err := d.CompareTaskQueueAttempt(ctx, planID, 1, todoID, queueJSON, json.RawMessage(`null`), nil, &beforeRun, "k1", base.Add(3*time.Minute), nil)
		if err != nil || okOld {
			t.Fatalf("CompareTaskQueueAttempt with stale run = (%v, %v), want (false, nil)", okOld, err)
		}
		okNew, err := d.CompareTaskQueueAttempt(ctx, planID, 1, todoID, queueJSON, json.RawMessage(`null`), nil, &run, "k1", base.Add(3*time.Minute), nil)
		if err != nil || !okNew {
			t.Fatalf("CompareTaskQueueAttempt with recovered run = (%v, %v), want (true, nil)", okNew, err)
		}

		// Subsequent failure settlement (e.g. post-link deferred activation failure) must reject stale run and accept recovered run.
		if _, err := d.FailTodoForPlanTask(ctx, todoID, "stale failure", base.Add(4*time.Minute), planID, 1, "k1", &beforeRun); !errors.Is(err, ErrTodoRunChanged) {
			t.Fatalf("FailTodoForPlanTask with stale run = %v, want ErrTodoRunChanged", err)
		}
		if _, err := d.FailTodoForPlanTask(ctx, todoID, "post-link activation failed", base.Add(4*time.Minute), planID, 1, "k1", &run); err != nil {
			t.Fatalf("FailTodoForPlanTask with recovered run = %v, want nil", err)
		}
	})

	t.Run("nil_run_legacy_plan_recovery_does_not_inject_todo_run", func(t *testing.T) {
		const todoID = "todo_link_nil_run_legacy"
		const planID = "plan_link_nil_run_legacy"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Legacy nil run", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.QueueTodoRun(ctx, todoID, false, nil); err != nil {
			t.Fatal(err)
		}
		tasksRaw := json.RawMessage(`[{"todo_id":"` + todoID + `"}]`)
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1", Tasks: tasksRaw, State: "started", CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.FailTodo(ctx, todoID, "failed before link", base.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-legacy", "Legacy", "/ws/l", "codex", "", "manual", "", false, base.Add(20*time.Second), planID, 0, ""); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask(nil run) = %v, want nil", err)
		}
		planRow, err := d.TaskPlan(ctx, planID)
		if err != nil {
			t.Fatal(err)
		}
		var stored []struct {
			Run *TodoRun `json:"todo_run"`
		}
		if err := json.Unmarshal(planRow.Tasks, &stored); err != nil {
			t.Fatal(err)
		}
		if len(stored) != 1 || stored[0].Run != nil {
			t.Fatalf("nil-run legacy plan unexpectedly gained todo_run: %+v", stored)
		}
	})

	t.Run("review_cancelled_failed_start_stays_closed_on_plan_link_and_delayed_autolink", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			mode string
		}{
			{name: "plan_link", mode: "plan_link"},
			{name: "delayed_autolink", mode: "delayed_autolink"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				todoID := "todo_review_cancel_" + tc.name
				planID := "plan_review_cancel_" + tc.name
				if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Review cancelled failed start", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
					t.Fatal(err)
				}
				run, err := d.QueueTodoRun(ctx, todoID, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				queueJSON := json.RawMessage(`{"key":"machine_reconnect","queued_at":"2026-12-19T01:00:00Z","next_at":"2026-12-19T01:30:00Z","claimed":true}`)
				tasksRaw, err := json.Marshal([]map[string]any{{
					"todo_id": todoID,
					"todo_run": map[string]int64{
						"reopen_epoch": run.ReopenEpoch,
						"run_epoch":    run.RunEpoch,
					},
					"start_attempt": map[string]string{"idempotency_key": "k-cancel"},
					"queue":         queueJSON,
				}})
				if err != nil {
					t.Fatal(err)
				}
				if err := d.CreateTaskPlan(ctx, TaskPlanRow{
					ID: planID, Conversation: "conv1", Tasks: tasksRaw, State: "started", CreatedAt: base, UpdatedAt: base,
				}); err != nil {
					t.Fatal(err)
				}
				failAt := base.Add(30 * time.Second)
				if _, err := d.FailTodoForPlanTask(ctx, todoID, "launcher refused", failAt, planID, 0, "k-cancel", &run); err != nil {
					t.Fatalf("FailTodoForPlanTask: %v", err)
				}

				// Seed legacy supervision review cancellation at or after the failed start while keeping
				// done_by empty and done_at/start_error set (docs/assistant/todo-status-sop.md #24264).
				cancelAt := failAt.Add(15 * time.Second)
				reviewsJSON, err := json.Marshal([]map[string]any{{
					"at":      cancelAt,
					"verdict": "cancelled",
					"note":    "superseded by supervisor",
				}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.pool.Exec(ctx, `INSERT INTO todo_supervision (todo_id, supervisor, state, round, reviews, updated_at)
					VALUES ($1, 'conv1', 'cancelled', 1, $2::jsonb, $3)`, todoID, reviewsJSON, cancelAt); err != nil {
					t.Fatalf("seed legacy cancelled supervision ledger: %v", err)
				}

				beforeRun := run
				linkAt := cancelAt.Add(30 * time.Second)
				sessionID := "sess-late-" + tc.name
				if tc.mode == "plan_link" {
					if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", sessionID, "Late", "/ws/c", "codex", "", "assistant_start", todoID, false, linkAt, planID, 0, "k-cancel", &run); !errors.Is(err, ErrTodoCompleted) {
						t.Fatalf("LinkTodoAgentForPlanTask(allowDone=false) on review-cancelled failed start = %v, want ErrTodoCompleted", err)
					}
					if run != beforeRun {
						t.Fatalf("caller run mutated on rejected plan link: got %+v, want %+v", run, beforeRun)
					}
					// Follow-up allowDone=true attaches the late session for retirement without reopening or clearing start_error.
					if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", sessionID, "Late", "/ws/c", "codex", "", "assistant_start", todoID, true, linkAt, planID, 0, "k-cancel", &run); err != nil {
						t.Fatalf("LinkTodoAgentForPlanTask(allowDone=true) = %v, want nil", err)
					}
				} else {
					inserted, _, err := d.AutoLinkUnlinkedTodoAgentOfDoneTask(ctx, todoID, "box", sessionID, "Late", "/ws/c", "codex", "", "assistant_start", todoID, linkAt, &run)
					if err != nil || !inserted {
						t.Fatalf("AutoLinkUnlinkedTodoAgentOfDoneTask = (%v, %v), want (true, nil)", inserted, err)
					}
				}

				row, err := d.GetTodo(ctx, todoID)
				if err != nil {
					t.Fatal(err)
				}
				if row.DoneAt == nil || row.StartError != "launcher refused" || row.DoneBy != "" {
					t.Fatalf("review-cancelled failed start was reopened or altered: DoneAt=%v DoneBy=%q StartError=%q", row.DoneAt, row.DoneBy, row.StartError)
				}
				gotRun, err := d.ReadTodoRun(ctx, todoID)
				if err != nil {
					t.Fatal(err)
				}
				if gotRun != beforeRun {
					t.Fatalf("run_epoch advanced on review-cancelled failed start: got %+v, want %+v", gotRun, beforeRun)
				}
				planRow, err := d.TaskPlan(ctx, planID)
				if err != nil {
					t.Fatal(err)
				}
				var stored []struct {
					Run   *TodoRun        `json:"todo_run"`
					Queue json.RawMessage `json:"queue"`
				}
				if err := json.Unmarshal(planRow.Tasks, &stored); err != nil || len(stored) != 1 {
					t.Fatalf("unmarshal plan tasks: %v (%s)", err, string(planRow.Tasks))
				}
				if stored[0].Run == nil || *stored[0].Run != beforeRun || len(stored[0].Queue) == 0 {
					t.Fatalf("plan task was rebound/settled on review-cancelled failed start: %+v", stored[0])
				}
			})
		}
	})

	t.Run("older_cancelled_review_before_failed_start_still_recovers", func(t *testing.T) {
		const todoID = "todo_old_cancel_then_fail"
		const planID = "plan_old_cancel_then_fail"
		if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Older cancel then new fail", Origin: "conv1", CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
		run, err := d.QueueTodoRun(ctx, todoID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		tasksRaw, err := json.Marshal([]map[string]any{{
			"todo_id": todoID,
			"todo_run": map[string]int64{
				"reopen_epoch": run.ReopenEpoch,
				"run_epoch":    run.RunEpoch,
			},
			"start_attempt": map[string]string{"idempotency_key": "k-newer"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{
			ID: planID, Conversation: "conv1", Tasks: tasksRaw, State: "started", CreatedAt: base, UpdatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		oldCancelAt := base.Add(10 * time.Second)
		failAt := base.Add(60 * time.Second)
		if _, err := d.FailTodoForPlanTask(ctx, todoID, "transient refusal", failAt, planID, 0, "k-newer", &run); err != nil {
			t.Fatal(err)
		}
		reviewsJSON, err := json.Marshal([]map[string]any{{
			"at":      oldCancelAt,
			"verdict": "cancelled",
			"note":    "old round",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.pool.Exec(ctx, `INSERT INTO todo_supervision (todo_id, supervisor, state, round, reviews, updated_at)
			VALUES ($1, 'conv1', 'cancelled', 1, $2::jsonb, $3)`, todoID, reviewsJSON, oldCancelAt); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkTodoAgentForPlanTask(ctx, todoID, "box", "sess-recovered", "Recovered", "/ws/r", "codex", "", "assistant_start", todoID, false, failAt.Add(30*time.Second), planID, 0, "k-newer", &run); err != nil {
			t.Fatalf("LinkTodoAgentForPlanTask with older cancel review = %v, want nil", err)
		}
		row, err := d.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt != nil || row.StartError != "" {
			t.Fatalf("expected recovery when cancelled review predates DoneAt: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
		}
	})
}
