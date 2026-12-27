package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type launchMatterStore struct {
	*matterIntegrationStore

	planMu         sync.Mutex
	plans          map[string]db.TaskPlanRow
	openPlans      []db.TaskPlanRow
	queuedPlans    []db.TaskPlanRow
	queuedPlanErr  error
	failTodoErr    error
	failTodoCalled chan struct{}
	failTodoOnce   sync.Once
}

func newLaunchMatterStore() *launchMatterStore {
	return &launchMatterStore{
		matterIntegrationStore: newMatterIntegrationStore(),
		plans:                  map[string]db.TaskPlanRow{},
	}
}

func (s *launchMatterStore) sweepSnapshot() (sweeps int, complete bool, live []string) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	return s.sweeps, s.lastComplete, slices.Clone(s.lastLive)
}

func (s *launchMatterStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	return slices.Clone(s.openPlans), nil
}

func (s *launchMatterStore) TaskPlansQueued(_ context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if s.queuedPlanErr != nil {
		return nil, s.queuedPlanErr
	}
	return slices.Clone(s.queuedPlans), nil
}

func (s *launchMatterStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	cp := row
	return &cp, nil
}

func (s *launchMatterStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := s.plans[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *launchMatterStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if row.Conversation == conversation {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *launchMatterStore) UpdateTaskPlan(_ context.Context, id, from, state string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok || row.State != from {
		return false, nil
	}
	row.State, row.Tasks, row.UpdatedAt = state, slices.Clone(tasks), at
	s.plans[id] = row
	return true, nil
}

func (s *launchMatterStore) RetryTodo(_ context.Context, id string, at time.Time, failedAt ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todos {
		if s.todos[i].ID != id {
			continue
		}
		if len(failedAt) > 0 && (s.todos[i].DoneAt == nil || !s.todos[i].DoneAt.Equal(failedAt[0])) {
			return nil, nil, nil
		}
		s.todos[i].DoneAt = nil
		s.todos[i].StartError = ""
		s.todos[i].UpdatedAt = at
		cp := s.todos[i]
		return &cp, &db.TodoRun{ReopenEpoch: 1, RunEpoch: 2}, nil
	}
	return nil, nil, db.ErrTodoNotFound
}

func (s *launchMatterStore) QueueTodoRun(_ context.Context, _ string, _ bool, expected *db.TodoRun) (*db.TodoRun, error) {
	if expected != nil {
		return expected, nil
	}
	return &db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}, nil
}

func (s *launchMatterStore) StartTodoRun(_ context.Context, _ string, expected *db.TodoRun, _ bool) (*db.TodoRun, error) {
	return expected, nil
}

func (s *launchMatterStore) FailTodo(_ context.Context, id, reason string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failTodoCalled != nil {
		s.failTodoOnce.Do(func() { close(s.failTodoCalled) })
	}
	if s.failTodoErr != nil {
		return nil, s.failTodoErr
	}
	for i := range s.todos {
		if s.todos[i].ID != id {
			continue
		}
		s.todos[i].DoneAt = &at
		s.todos[i].StartError = reason
		s.todos[i].UpdatedAt = at
		cp := s.todos[i]
		return &cp, nil
	}
	return nil, db.ErrTodoNotFound
}

type launchBlockingHub struct {
	*backlogHub
	startEntered chan struct{}
	startRelease chan struct{}
	startExited  chan struct{}
	startErr     error
	startOnce    sync.Once
	exitOnce     sync.Once
}

func (h *launchBlockingHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{{
				ID:        "server",
				Name:      "server",
				Online:    true,
				Reachable: true,
			}},
		})
	case "session.start":
		h.startOnce.Do(func() { close(h.startEntered) })
		defer h.exitOnce.Do(func() {
			if h.startExited != nil {
				close(h.startExited)
			}
		})
		select {
		case <-h.startRelease:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if h.startErr != nil {
			return nil, h.startErr
		}
		return json.Marshal(map[string]any{"session_id": "sess_started"})
	}
	return h.backlogHub.DeviceCall(ctx, call)
}

func hasUnattendedSend(hub *backlogHub, todoID string) bool {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, send := range hub.sends {
		if send.SessionID == "conv1" && strings.Contains(send.Text, "This task has no active next step.") &&
			(todoID == "" || strings.Contains(send.Text, todoID)) {
			return true
		}
	}
	return false
}

func runLaunchMatterServiceUntil(t *testing.T, st *launchMatterStore, hub assistant.Hub, done func() bool) {
	t.Helper()
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-deadline.C:
			cancel()
			<-stopped
			svc.Close()
			sweeps, complete, live := st.sweepSnapshot()
			t.Fatalf("timed out waiting for supervision watch and digest pass: sweeps=%d complete=%v live=%v", sweeps, complete, live)
		case <-tick.C:
		}
	}
	cancel()
	<-stopped
	svc.Close()
}

// Regression for #42885: newly created tasks get a bounded startup grace relative to t.CreatedAt,
// while failed launches and post-grace unattended tasks still flip to violation and alert.
func TestSweepMattersStartupGraceAndFailureBoundaries(t *testing.T) {
	restore := assistant.SetSuperviseTimings(5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	defer restore()

	now := time.Now().UTC()
	fresh := now.Add(-15 * time.Second)
	expired := now.Add(-truth.StartupGrace - 30*time.Second)

	st := newLaunchMatterStore()
	st.seedSetting("assistant", map[string]any{
		"main":                  "conv1",
		"machine_id":            "server",
		"auto_supervision_mode": "all",
	})
	st.todos = []db.TodoRow{
		{ID: "todo_fresh_ok", Title: "Freshly created task", Origin: "conv1", CreatedAt: fresh, UpdatedAt: fresh},
		{ID: "todo_fresh_failed_start", Title: "Fresh task with start error", Origin: "conv1", StartError: "launcher exited", CreatedAt: fresh, UpdatedAt: fresh},
		{ID: "todo_fresh_errored_agent", Title: "Fresh task with failed session", Origin: "conv1", CreatedAt: fresh, UpdatedAt: fresh},
		{ID: "todo_expired_unattended", Title: "Past-grace unattended task", Origin: "conv1", CreatedAt: expired, UpdatedAt: expired},
	}
	st.agents = []db.TodoAgentRow{
		{TodoID: "todo_fresh_errored_agent", MachineID: "server", SessionID: "sess_errored", LinkedAt: fresh},
	}
	for _, row := range st.todos {
		st.supervision = append(st.supervision, db.TodoSupervisionRow{
			TodoID:     row.ID,
			Supervisor: "conv1",
			UpdatedAt:  row.CreatedAt,
		})
		st.matters[row.ID] = matterRowState{
			title:      row.Title,
			supervisor: "conv1",
			state:      "ok",
			updatedAt:  row.CreatedAt,
		}
	}

	hub := &backlogHub{sessions: []proto.Session{
		{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
		{MachineID: "server", SessionID: "sess_errored", Status: proto.StatusDone, State: proto.StateUnread, TurnError: "upstream failed", TurnErrorCode: proto.TurnErrorUpstreamUnavailable, UpdatedAt: fresh},
	}}

	runLaunchMatterServiceUntil(t, st, hub, func() bool {
		sweeps, _, _ := st.sweepSnapshot()
		return sweeps >= 1 &&
			hasUnattendedSend(hub, "todo_fresh_failed_start") &&
			hasUnattendedSend(hub, "todo_fresh_errored_agent") &&
			hasUnattendedSend(hub, "todo_expired_unattended")
	})

	_, complete, live := st.sweepSnapshot()
	if !complete {
		t.Fatal("sweepMatters did not complete truth.Read scan")
	}
	for _, tc := range []struct {
		id, want string
	}{
		{"todo_fresh_ok", "ok"},
		{"todo_fresh_failed_start", "violation"},
		{"todo_fresh_errored_agent", "violation"},
		{"todo_expired_unattended", "violation"},
	} {
		if got := st.matterState(tc.id); got != tc.want {
			t.Errorf("%s matter state = %q, want %q (live=%v)", tc.id, got, tc.want, live)
		}
	}
	if hasUnattendedSend(hub, "todo_fresh_ok") {
		t.Fatal("fresh task within startup grace received false unattended alert")
	}
}

// Regression for #42885: queued planStarted scheduling waits are treated as active launching work in
// sweepMatters and waitHost.ReadWaits (without fabricating owner-wait cards in compact recovery),
// while failed/skipped/unqueued/pre-reopen/prerequisite-blocked entries still follow their rules.
func TestSweepMattersAndCompactRecoveryQueuedPlanStarted(t *testing.T) {
	restore := assistant.SetSuperviseTimings(5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	defer restore()

	now := time.Now().UTC()
	old := now.Add(-10 * time.Minute)
	reopened := old.Add(2 * time.Minute)

	st := newLaunchMatterStore()
	st.seedSetting("assistant", map[string]any{
		"main":                  "conv1",
		"machine_id":            "server",
		"auto_supervision_mode": "all",
	})
	st.todos = []db.TodoRow{
		{ID: "todo_queued_launch", Title: "Queued placement task", Origin: "conv1", PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: old},
		{ID: "todo_failed_plan", Title: "Failed plan task", Origin: "conv1", PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: old},
		{ID: "todo_skipped_plan", Title: "Skipped plan task", Origin: "conv1", PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: old},
		{ID: "todo_unqueued_plan", Title: "Unqueued settled plan task", Origin: "conv1", PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: old},
		{ID: "todo_reopened_stale_queue", Title: "Reopened task with stale queue", Origin: "conv1", PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: reopened, ReopenedAt: &reopened},
		{ID: "todo_blocker_queue_same_tree", Title: "Step waiting on dead prerequisite", Origin: "conv1", PartOf: "todo_dead_prereq", After: []string{"todo_dead_prereq"}, PlanID: "plan_started_1", CreatedAt: old, UpdatedAt: old},
		{ID: "todo_dead_prereq", Title: "Dead prerequisite root", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
	}
	for _, row := range st.todos {
		if row.PartOf == "" {
			st.supervision = append(st.supervision, db.TodoSupervisionRow{
				TodoID:     row.ID,
				Supervisor: "conv1",
				UpdatedAt:  old,
			})
			st.matters[row.ID] = matterRowState{
				title:      row.Title,
				supervisor: "conv1",
				state:      "ok",
				updatedAt:  old,
			}
		}
	}
	// Positive owner-wait control for compact recovery assertions.
	st.openPlans = []db.TaskPlanRow{{
		ID:           "plan_open_control",
		Conversation: "conv1",
		State:        "open",
		CreatedAt:    old,
		UpdatedAt:    old,
		Tasks:        mustRawJSON(t, []map[string]any{{"title": "Pending owner approval"}}),
	}}
	st.queuedPlans = []db.TaskPlanRow{{
		ID:           "plan_started_1",
		Conversation: "conv1",
		State:        "started",
		CreatedAt:    old,
		UpdatedAt:    old,
		Tasks: mustRawJSON(t, []map[string]any{
			{
				"todo_id": "todo_queued_launch",
				"queue":   map[string]any{"key": "pending_placement", "reason": "Waiting for computer", "attempt": 1, "queued_at": old, "next_at": now.Add(time.Minute)},
			},
			{
				"todo_id": "todo_failed_plan",
				"error":   "start failed",
				"queue":   map[string]any{"key": "admission_load", "reason": "Busy", "attempt": 1, "queued_at": old, "next_at": now.Add(time.Minute)},
			},
			{
				"todo_id": "todo_skipped_plan",
				"skipped": true,
				"queue":   map[string]any{"key": "pending_placement", "reason": "Skipped", "attempt": 1, "queued_at": old, "next_at": now.Add(time.Minute)},
			},
			{
				"todo_id": "todo_unqueued_plan",
			},
			{
				"todo_id": "todo_reopened_stale_queue",
				"queue":   map[string]any{"key": "pending_placement", "reason": "Stale pre-reopen queue", "attempt": 1, "queued_at": old, "next_at": now.Add(time.Minute)},
			},
			{
				"todo_id": "todo_blocker_queue_same_tree",
				"queue":   map[string]any{"key": "todo_blockers", "reason": "Waiting on prerequisite", "attempt": 1, "queued_at": old, "next_at": now.Add(time.Minute), "blockers": []string{"todo_dead_prereq"}},
			},
		}),
	}}

	hub := &backlogHub{sessions: []proto.Session{
		{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
	}}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		sweeps, _, _ := st.sweepSnapshot()
		if sweeps >= 1 &&
			hasUnattendedSend(hub, "todo_failed_plan") &&
			hasUnattendedSend(hub, "todo_skipped_plan") &&
			hasUnattendedSend(hub, "todo_unqueued_plan") &&
			hasUnattendedSend(hub, "todo_reopened_stale_queue") &&
			hasUnattendedSend(hub, "todo_dead_prereq") {
			break
		}
		select {
		case <-deadline.C:
			cancel()
			<-stopped
			svc.Close()
			sweeps, complete, live := st.sweepSnapshot()
			t.Fatalf("timed out waiting for sweeps: sweeps=%d complete=%v live=%v", sweeps, complete, live)
		case <-tick.C:
		}
	}

	// Compact recovery must remain non-empty and complete, include the real open-plan owner wait,
	// and must not fabricate an owner-wait card for the queued launch.
	rec := svc.Context(ctx, assistant.ContextParams{
		MachineID:    "server",
		SessionID:    "conv1",
		RecoveryID:   "cp-queued-launch",
		RecoveryOnly: true,
	})
	cancel()
	<-stopped
	svc.Close()

	_, complete, live := st.sweepSnapshot()
	if !complete {
		t.Fatal("sweepMatters did not complete truth.Read scan")
	}
	for _, tc := range []struct {
		id, want string
	}{
		{"todo_queued_launch", "ok"},
		{"todo_failed_plan", "violation"},
		{"todo_skipped_plan", "violation"},
		{"todo_unqueued_plan", "violation"},
		{"todo_reopened_stale_queue", "violation"},
		{"todo_dead_prereq", "violation"},
	} {
		if got := st.matterState(tc.id); got != tc.want {
			t.Errorf("%s matter state = %q, want %q (live=%v)", tc.id, got, tc.want, live)
		}
	}
	if slices.Contains(live, "todo_blocker_queue_same_tree") {
		t.Fatalf("same-tree blocker queue must not be marked live via launching: live=%v", live)
	}
	if hasUnattendedSend(hub, "todo_queued_launch") {
		t.Fatal("queued planStarted task received false unattended alert")
	}
	if rec.Recovery == "" || strings.Contains(rec.Recovery, "incomplete") || strings.Contains(rec.Recovery, "未能完整读取") {
		t.Fatalf("compact recovery unexpectedly empty or incomplete:\n%s", rec.Recovery)
	}
	if !strings.Contains(rec.Recovery, "[wait | plan_open_control]\nplan_start") {
		t.Fatalf("compact recovery missing positive open-plan control wait:\n%s", rec.Recovery)
	}
	if strings.Contains(rec.Recovery, "[wait | todo_queued_launch]") {
		t.Fatalf("compact recovery fabricated owner-wait card for queued launch:\n%s", rec.Recovery)
	}
}

// Regression for #42885: a queued-plan read error fails closed in sweepMatters without breaking
// owner-wait completeness in compaction recovery.
func TestSweepMattersFailsClosedWhenQueuedPlanReadFails(t *testing.T) {
	restore := assistant.SetSuperviseTimings(5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	defer restore()

	now := time.Now().UTC()
	old := now.Add(-10 * time.Minute)

	st := newLaunchMatterStore()
	st.queuedPlanErr = errors.New("database temporarily unavailable")
	st.seedSetting("assistant", map[string]any{
		"main":                  "conv1",
		"machine_id":            "server",
		"auto_supervision_mode": "all",
	})
	st.todos = []db.TodoRow{
		{ID: "todo_plan_read_err", Title: "Task during plan read error", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
	}
	st.supervision = []db.TodoSupervisionRow{
		{TodoID: "todo_plan_read_err", Supervisor: "conv1", UpdatedAt: old},
	}
	st.matters["todo_plan_read_err"] = matterRowState{
		title:      "Task during plan read error",
		supervisor: "conv1",
		state:      "ok",
		updatedAt:  old,
	}

	hub := &backlogHub{sessions: []proto.Session{
		{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
	}}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(ctx)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		sweeps, _, _ := st.sweepSnapshot()
		if sweeps >= 1 {
			break
		}
		select {
		case <-deadline.C:
			cancel()
			<-stopped
			svc.Close()
			t.Fatal("timed out waiting for sweep")
		case <-tick.C:
		}
	}
	rec := svc.Context(ctx, assistant.ContextParams{
		MachineID:    "server",
		SessionID:    "conv1",
		RecoveryID:   "cp-plan-err",
		RecoveryOnly: true,
	})
	cancel()
	<-stopped
	svc.Close()

	_, complete, _ := st.sweepSnapshot()
	if complete {
		t.Fatal("expected incomplete sweep when queued plan store returns error")
	}
	if got := st.matterState("todo_plan_read_err"); got != "ok" {
		t.Fatalf("matter state = %q, want ok when plan read failed", got)
	}
	if rec.Recovery == "" || strings.Contains(rec.Recovery, "incomplete") || strings.Contains(rec.Recovery, "未能完整读取") {
		t.Fatalf("queued-plan read error must not mark compact recovery owner-wait scan incomplete:\n%s", rec.Recovery)
	}
}

// Regression for #42885: an in-flight async launch (taskStartOnWay + startPlanTaskAsync) keeps a
// past-grace matter attended while session.start is running, and once that same service releases
// its in-flight tracking without linking a live session, a subsequent sweep flips it to violation.
func TestSweepMattersKeepsInFlightAsyncLaunchAttended(t *testing.T) {
	restore := assistant.SetSuperviseTimings(5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
	defer restore()

	now := time.Now().UTC()
	old := now.Add(-10 * time.Minute)

	st := newLaunchMatterStore()
	st.seedSetting("assistant", map[string]any{
		"main":                  "conv1",
		"machine_id":            "server",
		"auto_supervision_mode": "all",
	})
	const todoID = "todo_inflight_retry"
	failedAt := old
	st.todos = []db.TodoRow{
		{ID: todoID, Title: "In-flight launch task", Origin: "conv1", PlanID: "plan_retry", DoneAt: &failedAt, StartError: "transient", CreatedAt: old, UpdatedAt: old},
	}
	st.supervision = []db.TodoSupervisionRow{
		{TodoID: todoID, Supervisor: "conv1", UpdatedAt: old},
	}
	st.matters[todoID] = matterRowState{
		title:      "In-flight launch task",
		supervisor: "conv1",
		state:      "ok",
		updatedAt:  old,
	}
	st.plans["plan_retry"] = db.TaskPlanRow{
		ID:           "plan_retry",
		Conversation: "conv1",
		State:        "started",
		CreatedAt:    old,
		UpdatedAt:    old,
		Tasks: mustRawJSON(t, []map[string]any{{
			"todo_id":    todoID,
			"title":      "In-flight launch task",
			"prompt":     "Do the work",
			"machine":    "server",
			"cwd":        "/tmp",
			"launcher":   "claude",
			"permission": "bypassPermissions",
		}}),
	}

	baseHub := &backlogHub{sessions: []proto.Session{
		{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
	}}
	hub := &launchBlockingHub{
		backlogHub:   baseHub,
		startEntered: make(chan struct{}),
		startRelease: make(chan struct{}),
		startExited:  make(chan struct{}),
		startErr:     errors.New("cancelled at test shutdown"),
	}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	defer svc.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todoID+"/retry", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST retry status = %d, body = %s", rec.Code, rec.Body.String())
	}

	select {
	case <-hub.startEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async session.start to enter")
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	stopped1 := make(chan struct{})
	go func() {
		defer close(stopped1)
		svc.Run(ctx1)
	}()

	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		sweeps, _, _ := st.sweepSnapshot()
		if sweeps >= 1 {
			break
		}
		select {
		case <-deadline.C:
			close(hub.startRelease)
			cancel1()
			<-stopped1
			t.Fatal("timed out waiting for sweepMatters while launch is in flight")
		case <-tick.C:
		}
	}

	_, complete, live := st.sweepSnapshot()
	if !complete {
		close(hub.startRelease)
		cancel1()
		<-stopped1
		t.Fatal("sweepMatters did not complete truth.Read scan")
	}
	if got := st.matterState(todoID); got != "ok" {
		close(hub.startRelease)
		cancel1()
		<-stopped1
		t.Fatalf("matter state while launch in flight = %q, want ok (live=%v)", got, live)
	}
	if !slices.Contains(live, todoID) {
		close(hub.startRelease)
		cancel1()
		<-stopped1
		t.Fatalf("expected %s in live set during in-flight launch, got %v", todoID, live)
	}
	if hasUnattendedSend(baseHub, todoID) {
		close(hub.startRelease)
		cancel1()
		<-stopped1
		t.Fatal("in-flight launch received false unattended alert")
	}

	// Release the blocked start on this same Service instance while keeping the todo open without
	// a live session. Once the async launch clears in-flight state on svc, a second pass on the
	// same svc must flip ok -> violation and emit the unattended alert.
	st.mu.Lock()
	st.failTodoErr = errors.New("leave todo open after cleared launch")
	st.failTodoCalled = make(chan struct{})
	st.mu.Unlock()
	close(hub.startRelease)
	cancel1()
	<-stopped1

	select {
	case <-st.failTodoCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async launch failure settlement")
	}

	// Run subsequent watch passes on the same svc until the deferred in-flight cleanup finishes
	// and the open, past-grace task transitions to violation and queues its matter_unattended wake.
	deadline2 := time.Now().Add(3 * time.Second)
	for st.matterState(todoID) != "violation" {
		if time.Now().After(deadline2) {
			sweeps, complete, live := st.sweepSnapshot()
			t.Fatalf("same service did not detect violation after in-flight launch cleared: sweeps=%d complete=%v state=%q live=%v",
				sweeps, complete, st.matterState(todoID), live)
		}
		beforeSweeps, _, _ := st.sweepSnapshot()
		ctx2, cancel2 := context.WithCancel(context.Background())
		stopped2 := make(chan struct{})
		go func() {
			defer close(stopped2)
			svc.Run(ctx2)
		}()
		passDeadline := time.NewTimer(time.Second)
		for {
			sweeps, _, _ := st.sweepSnapshot()
			if sweeps > beforeSweeps && (st.matterState(todoID) != "violation" || strings.Contains(string(st.rawSetting(relaySettingKey)), "matter_unattended")) {
				break
			}
			select {
			case <-passDeadline.C:
				goto stopPass
			case <-tick.C:
			}
		}
	stopPass:
		passDeadline.Stop()
		cancel2()
		<-stopped2
		if st.matterState(todoID) != "violation" {
			<-tick.C
		}
	}
	_, complete, live = st.sweepSnapshot()
	if !complete || slices.Contains(live, todoID) {
		t.Fatalf("expected %s absent from live set after launch cleared: complete=%v live=%v", todoID, complete, live)
	}
	if !strings.Contains(string(st.rawSetting(relaySettingKey)), "matter_unattended") {
		t.Fatalf("expected matter_unattended wake queued in relay outbox, got: %s", string(st.rawSetting(relaySettingKey)))
	}
}
