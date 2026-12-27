package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type matterRowState struct {
	title      string
	supervisor string
	state      string
	updatedAt  time.Time
}

type matterIntegrationStore struct {
	*backlogStore

	matterMu     sync.Mutex
	matters      map[string]matterRowState
	agents       []db.TodoAgentRow
	briefs       []db.TaskBriefRow
	briefLinks   []db.TaskBriefTodoRow
	sweeps       int
	lastComplete bool
	lastLive     []string
}

func (s *matterIntegrationStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	return slices.Clone(s.agents), nil
}

func newMatterIntegrationStore() *matterIntegrationStore {
	return &matterIntegrationStore{
		backlogStore: newBacklogStore(false),
		matters:      map[string]matterRowState{},
	}
}

func (s *matterIntegrationStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func (s *matterIntegrationStore) A2AWaitingParticipants(context.Context, []db.A2AParticipant) ([]db.A2AParticipant, error) {
	return nil, nil
}

func (s *matterIntegrationStore) ListTaskBriefs(context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	return slices.Clone(s.briefs), slices.Clone(s.briefLinks), nil
}

func (s *matterIntegrationStore) CreateTaskBrief(context.Context, db.TaskBriefRow) (bool, error) {
	return true, nil
}

func (s *matterIntegrationStore) PutTaskBriefState(context.Context, string, json.RawMessage, time.Time) (bool, error) {
	return true, nil
}

func (s *matterIntegrationStore) LinkTaskBriefTodo(context.Context, db.TaskBriefTodoRow) (bool, error) {
	return true, nil
}

func (s *matterIntegrationStore) UnlinkTaskBriefTodo(context.Context, string) error {
	return nil
}

func (s *matterIntegrationStore) ReconcileMatters(_ context.Context, seen, live []string, complete bool, now time.Time, hasMain bool) ([]db.MatterTransition, error) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	s.sweeps++
	s.lastComplete = complete
	s.lastLive = slices.Clone(live)
	seenSet := map[string]bool{}
	for _, id := range seen {
		seenSet[id] = true
	}
	liveSet := map[string]bool{}
	for _, id := range live {
		liveSet[id] = true
	}
	var out []db.MatterTransition
	for id, row := range s.matters {
		var next string
		switch {
		case liveSet[id]:
			next = "ok"
		case complete && seenSet[id] && row.state == "ok":
			next = "violation"
		case complete && seenSet[id] && hasMain && row.state == "violation" && !now.Before(row.updatedAt.Add(30*time.Minute)):
			next = "escalated"
		default:
			continue
		}
		if next == row.state {
			continue
		}
		row.state, row.updatedAt = next, now
		s.matters[id] = row
		if next != "ok" {
			out = append(out, db.MatterTransition{ID: id, Supervisor: row.supervisor, State: next, At: now})
		}
	}
	return out, nil
}

func (s *matterIntegrationStore) MatterWakeCount(_ context.Context, id, owner string, at time.Time) (int, error) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	count := 0
	for tid, row := range s.matters {
		if !row.updatedAt.Equal(at) {
			continue
		}
		if id == "" && row.state == "escalated" || tid == id && row.supervisor == owner && row.state == "violation" {
			count++
		}
	}
	return count, nil
}

func (s *matterIntegrationStore) MatterWakeDetails(_ context.Context, id, owner string, at time.Time) ([]db.MatterWakeRow, error) {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	var rows []db.MatterWakeRow
	for tid, row := range s.matters {
		if !row.updatedAt.Equal(at) {
			continue
		}
		if id == "" && row.state == "escalated" || tid == id && row.supervisor == owner && row.state == "violation" {
			rows = append(rows, db.MatterWakeRow{
				ID:         tid,
				Title:      row.title,
				Supervisor: row.supervisor,
				State:      row.state,
			})
		}
	}
	return rows, nil
}

func (s *matterIntegrationStore) matterState(id string) string {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	return s.matters[id].state
}

func (s *matterIntegrationStore) sweepCount() int {
	s.matterMu.Lock()
	defer s.matterMu.Unlock()
	return s.sweeps
}

func mustRawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runMatterServiceUntil(t *testing.T, st *matterIntegrationStore, hub *backlogHub, done func() bool) {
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
			hub.mu.Lock()
			sends := slices.Clone(hub.sends)
			hub.mu.Unlock()
			st.matterMu.Lock()
			matters := map[string]matterRowState{}
			for k, v := range st.matters {
				matters[k] = v
			}
			sweeps, complete, live := st.sweeps, st.lastComplete, slices.Clone(st.lastLive)
			st.matterMu.Unlock()
			t.Fatalf("timed out waiting for supervision watch and digest pass: sweeps=%d complete=%v live=%v matters=%+v sends=%+v", sweeps, complete, live, matters, sends)
		case <-tick.C:
		}
	}
	cancel()
	<-stopped
}

// Regression for #40004: routine signals generated by superviseWatch and dropped by the digest on every pass
// must not mask an unattended task in sweepMatters, while real deliverable signals still suppress false alerts.
func TestSweepMattersDetectsUnattendedDespiteDroppedRoutineSignals(t *testing.T) {
	t.Run("watch generates and digest drops estimate_due every pass", func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond)
		defer restore()

		now := time.Now().UTC()
		old := now.Add(-2 * time.Hour)
		st := newMatterIntegrationStore()
		st.seedSetting("assistant", map[string]any{
			"main":                  "conv1",
			"machine_id":            "server",
			"auto_supervision_mode": "all",
		})
		const todoID = "todo_dropped_estimate"
		st.todos = []db.TodoRow{{
			ID:        todoID,
			Title:     "Settled wait with expired estimate",
			Origin:    "conv1",
			CreatedAt: old,
			UpdatedAt: old,
		}}
		st.supervision = []db.TodoSupervisionRow{{
			TodoID:        todoID,
			Supervisor:    "conv1",
			ExpectMinutes: 30,
			UpdatedAt:     old,
			Waits:         mustRawJSON(t, map[string]any{"at": old, "cardless_told_at": old}),
		}}
		st.briefs = []db.TaskBriefRow{{
			ID:        "brief_1",
			CreatedAt: old,
			UpdatedAt: old,
			Brief: mustRawJSON(t, map[string]any{
				"id":              "brief_1",
				"created_at":      old,
				"started_by":      "owner",
				"conversation":    "conv1",
				"goal":            "Verify unattended watch",
				"done_when":       []string{"done"},
				"expect_minutes":  30,
				"estimate_source": "override",
			}),
			State: mustRawJSON(t, map[string]any{}),
		}}
		st.briefLinks = []db.TaskBriefTodoRow{{
			TodoID:   todoID,
			BriefID:  "brief_1",
			LinkedAt: old,
		}}
		st.matters[todoID] = matterRowState{
			title:      "Settled wait with expired estimate",
			supervisor: "conv1",
			state:      "ok",
			updatedAt:  old,
		}

		hub := &backlogHub{sessions: []proto.Session{
			{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
		}}
		hasSend := func(substr string) bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			for _, send := range hub.sends {
				if send.SessionID == "conv1" && strings.Contains(send.Text, substr) {
					return true
				}
			}
			return false
		}

		// Pass 1: briefClock generates estimate_due before sweepMatters; digest later drops estimate_due
		// because Waits is set, and delivers matter_unattended.
		runMatterServiceUntil(t, st, hub, func() bool {
			return st.sweepCount() >= 1 && hasSend("This task has no active next step.")
		})
		if !st.lastComplete {
			t.Fatal("sweepMatters did not complete truth.Read scan")
		}
		if got := st.matterState(todoID); got != "violation" {
			t.Fatalf("pass 1 matter state = %q, want violation", got)
		}
		if hasSend("signal=estimate_due") {
			t.Fatal("suppressed routine estimate_due signal was delivered")
		}

		// Pass 2 (past the 30-minute escalation window): briefClock regenerates estimate_due again because
		// pass 1 dropped it without marking it told; sweepMatters must escalate to main rather than resetting to ok.
		st.matterMu.Lock()
		row := st.matters[todoID]
		row.updatedAt = time.Now().UTC().Add(-31 * time.Minute)
		st.matters[todoID] = row
		beforeSweeps := st.sweeps
		st.matterMu.Unlock()

		runMatterServiceUntil(t, st, hub, func() bool {
			return st.sweepCount() > beforeSweeps && st.matterState(todoID) == "escalated" && hasSend("open tasks still have no next step after 30 minutes.")
		})
		if hasSend("signal=estimate_due") {
			t.Fatal("suppressed routine estimate_due signal was delivered on pass 2")
		}
	})

	t.Run("suppressed pending signals vs deliverable pending signals", func(t *testing.T) {
		// Hold digest longer than the test so sweepMatters inspects pending signals while they sit in the gather.
		restore := assistant.SetSuperviseTimings(time.Hour, time.Hour, time.Hour)
		defer restore()

		now := time.Now().UTC()
		old := now.Add(-2 * time.Hour)
		st := newMatterIntegrationStore()
		st.seedSetting("assistant", map[string]any{
			"main":                  "conv1",
			"machine_id":            "server",
			"auto_supervision_mode": "all",
		})
		older := now.Add(-48 * time.Hour)
		st.todos = []db.TodoRow{
			{ID: "todo_user_check", Title: "Owner check without card", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_expired_park", Title: "Expired park", Origin: "conv1", CreatedAt: older, UpdatedAt: older},
			{ID: "todo_real_signal", Title: "Has real wake", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_active_routine", Title: "Deliverable routine", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
		}
		st.supervision = []db.TodoSupervisionRow{
			{
				TodoID:     "todo_user_check",
				Supervisor: "conv1",
				State:      "user_check",
				UpdatedAt:  old,
			},
			{
				TodoID:     "todo_expired_park",
				Supervisor: "conv1",
				State:      "parked",
				UpdatedAt:  older,
				Reviews: mustRawJSON(t, []map[string]any{{
					"at":          older,
					"verdict":     "parked",
					"waiting_on":  "someone_else",
					"reason":      "external wait",
					"until":       older,
					"due_at":      older,
					"due_resends": 3,
				}}),
			},
			{
				TodoID:     "todo_real_signal",
				Supervisor: "conv1",
				UpdatedAt:  old,
				Waits:      mustRawJSON(t, map[string]any{"at": old, "cardless_told_at": old}),
			},
			{
				TodoID:        "todo_active_routine",
				Supervisor:    "conv1",
				ExpectMinutes: 30,
				UpdatedAt:     old,
			},
		}
		// Give todo_active_routine an expired explicit brief so superviseWatch generates an unsuppressed estimate_due.
		st.briefs = []db.TaskBriefRow{{
			ID:        "brief_active",
			CreatedAt: old,
			UpdatedAt: old,
			Brief: mustRawJSON(t, map[string]any{
				"id":              "brief_active",
				"created_at":      old,
				"started_by":      "owner",
				"conversation":    "conv1",
				"goal":            "Active task",
				"done_when":       []string{"done"},
				"expect_minutes":  30,
				"estimate_source": "override",
			}),
			State: mustRawJSON(t, map[string]any{}),
		}}
		st.briefLinks = []db.TaskBriefTodoRow{{
			TodoID:   "todo_active_routine",
			BriefID:  "brief_active",
			LinkedAt: old,
		}}
		// Seed durable pending signals restored into s.supervise.pending before sweepMatters runs.
		st.seedSetting(relaySettingKey, map[string]any{
			"supervise_pending": map[string]any{
				"todo_user_check|stalled":        map[string]any{"Todo": "todo_user_check", "Kind": "stalled", "Key": "stalled@1", "At": now},
				"todo_user_check|orphaned":       map[string]any{"Todo": "todo_user_check", "Kind": "orphaned", "Key": "closed@0", "At": now},
				"todo_expired_park|estimate_due": map[string]any{"Todo": "todo_expired_park", "Kind": "estimate_due", "Key": "est@1", "At": now},
				"todo_expired_park|no_progress":  map[string]any{"Todo": "todo_expired_park", "Kind": "no_progress", "Key": "np@1", "At": now},
				"todo_real_signal|orphaned":      map[string]any{"Todo": "todo_real_signal", "Kind": "orphaned", "Key": "closed@1", "At": now},
				"todo_real_signal|failed":        map[string]any{"Todo": "todo_real_signal", "Kind": "failed", "Key": "failed@1", "At": now},
			},
		})
		for _, row := range st.todos {
			st.matters[row.ID] = matterRowState{title: row.Title, supervisor: "conv1", state: "ok", updatedAt: old}
		}

		hub := &backlogHub{sessions: []proto.Session{
			{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
		}}
		runMatterServiceUntil(t, st, hub, func() bool { return st.sweepCount() >= 1 })
		if !st.lastComplete {
			t.Fatal("sweepMatters did not complete truth.Read scan")
		}
		for _, tc := range []struct {
			id, want string
		}{
			{"todo_user_check", "violation"},
			{"todo_expired_park", "violation"},
			{"todo_real_signal", "ok"},
			{"todo_active_routine", "ok"},
		} {
			if got := st.matterState(tc.id); got != tc.want {
				t.Errorf("%s matter state = %q, want %q (live=%v)", tc.id, got, tc.want, st.lastLive)
			}
		}
	})

	t.Run("recent owner input keeps pending and held-back routine signals attending the task", func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(time.Hour, time.Hour, time.Hour)
		defer restore()

		now := time.Now().UTC()
		old := now.Add(-2 * time.Hour)
		older := now.Add(-48 * time.Hour)
		recent := now.Add(-30 * time.Second)
		st := newMatterIntegrationStore()
		st.seedSetting("assistant", map[string]any{
			"main":                  "conv1",
			"machine_id":            "server",
			"auto_supervision_mode": "all",
		})
		st.todos = []db.TodoRow{
			{ID: "todo_owner_idle", Title: "Owner chatting with idle agent", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_owner_stalled", Title: "Owner chatting with stalled signal", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_owner_waits", Title: "Recent owner input with settled wait", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_owner_parked", Title: "Recent owner input on expired park", Origin: "conv1", CreatedAt: older, UpdatedAt: older},
			{ID: "todo_owner_held_back_estimate", Title: "Owner chatting with held-back estimate", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
			{ID: "todo_owner_held_back_waits", Title: "Recent owner input with settled wait and held-back estimate", Origin: "conv1", CreatedAt: old, UpdatedAt: old},
		}
		st.agents = []db.TodoAgentRow{
			{TodoID: "todo_owner_idle", MachineID: "server", SessionID: "sess_owner_idle", LinkedAt: old},
			{TodoID: "todo_owner_stalled", MachineID: "server", SessionID: "sess_owner_stalled", LinkedAt: old},
			{TodoID: "todo_owner_waits", MachineID: "server", SessionID: "sess_owner_waits", LinkedAt: old},
			{TodoID: "todo_owner_parked", MachineID: "server", SessionID: "sess_owner_parked", LinkedAt: older},
			{TodoID: "todo_owner_held_back_estimate", MachineID: "server", SessionID: "sess_owner_held_back_estimate", LinkedAt: old},
			{TodoID: "todo_owner_held_back_waits", MachineID: "server", SessionID: "sess_owner_held_back_waits", LinkedAt: old},
		}
		ownerWorkFor := func(sessionID string) json.RawMessage {
			return mustRawJSON(t, []map[string]any{{
				"machine_id": "server",
				"session_id": sessionID,
				"instruction": map[string]any{
					"at":      recent,
					"source":  "app",
					"excerpt": "Follow up on this result.",
				},
			}})
		}
		st.supervision = []db.TodoSupervisionRow{
			{
				TodoID:     "todo_owner_idle",
				Supervisor: "conv1",
				UpdatedAt:  old,
				OwnerWork:  ownerWorkFor("sess_owner_idle"),
			},
			{
				TodoID:     "todo_owner_stalled",
				Supervisor: "conv1",
				UpdatedAt:  old,
				OwnerWork:  ownerWorkFor("sess_owner_stalled"),
			},
			{
				TodoID:     "todo_owner_waits",
				Supervisor: "conv1",
				UpdatedAt:  old,
				Waits:      mustRawJSON(t, map[string]any{"at": old, "cardless_told_at": old}),
				OwnerWork:  ownerWorkFor("sess_owner_waits"),
			},
			{
				TodoID:     "todo_owner_parked",
				Supervisor: "conv1",
				State:      "parked",
				UpdatedAt:  older,
				Reviews: mustRawJSON(t, []map[string]any{{
					"at":          older,
					"verdict":     "parked",
					"waiting_on":  "someone_else",
					"reason":      "external wait",
					"until":       older,
					"due_at":      older,
					"due_resends": 3,
				}}),
				OwnerWork: ownerWorkFor("sess_owner_parked"),
			},
			{
				TodoID:        "todo_owner_held_back_estimate",
				Supervisor:    "conv1",
				ExpectMinutes: 30,
				UpdatedAt:     old,
				OwnerWork:     ownerWorkFor("sess_owner_held_back_estimate"),
			},
			{
				TodoID:        "todo_owner_held_back_waits",
				Supervisor:    "conv1",
				ExpectMinutes: 30,
				UpdatedAt:     old,
				Waits:         mustRawJSON(t, map[string]any{"at": old, "cardless_told_at": old}),
				OwnerWork:     ownerWorkFor("sess_owner_held_back_waits"),
			},
		}
		for _, pair := range []struct{ briefID, todoID string }{
			{"brief_owner_held_back", "todo_owner_held_back_estimate"},
			{"brief_owner_held_back_waits", "todo_owner_held_back_waits"},
		} {
			st.briefs = append(st.briefs, db.TaskBriefRow{
				ID:        pair.briefID,
				CreatedAt: old,
				UpdatedAt: old,
				Brief: mustRawJSON(t, map[string]any{
					"id":              pair.briefID,
					"created_at":      old,
					"started_by":      "owner",
					"conversation":    "conv1",
					"goal":            "Verify held-back recent owner input",
					"done_when":       []string{"done"},
					"expect_minutes":  30,
					"estimate_source": "override",
				}),
				State: mustRawJSON(t, map[string]any{}),
			})
			st.briefLinks = append(st.briefLinks, db.TaskBriefTodoRow{
				TodoID:   pair.todoID,
				BriefID:  pair.briefID,
				LinkedAt: old,
			})
		}
		st.seedSetting(relaySettingKey, map[string]any{
			"supervise_pending": map[string]any{
				"todo_owner_idle|idle":       map[string]any{"Todo": "todo_owner_idle", "Kind": "idle", "Key": "idle@1", "At": now},
				"todo_owner_stalled|stalled": map[string]any{"Todo": "todo_owner_stalled", "Kind": "stalled", "Key": "stalled@1", "At": now},
				"todo_owner_waits|idle":      map[string]any{"Todo": "todo_owner_waits", "Kind": "idle", "Key": "idle@2", "At": now},
				"todo_owner_parked|stalled":  map[string]any{"Todo": "todo_owner_parked", "Kind": "stalled", "Key": "stalled@2", "At": now},
			},
		})
		for _, row := range st.todos {
			st.matters[row.ID] = matterRowState{title: row.Title, supervisor: "conv1", state: "ok", updatedAt: old}
		}

		hub := &backlogHub{sessions: []proto.Session{
			{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "server", SessionID: "sess_owner_idle", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "server", SessionID: "sess_owner_stalled", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "server", SessionID: "sess_owner_waits", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "server", SessionID: "sess_owner_parked", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "server", SessionID: "sess_owner_held_back_estimate", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "server", SessionID: "sess_owner_held_back_waits", Status: proto.StatusIdle, State: proto.StateIdle},
		}}
		runMatterServiceUntil(t, st, hub, func() bool { return st.sweepCount() >= 1 })
		if !st.lastComplete {
			t.Fatal("sweepMatters did not complete truth.Read scan")
		}
		var persisted struct {
			Pending map[string]any `json:"supervise_pending"`
		}
		if _, err := st.Setting(context.Background(), relaySettingKey, &persisted); err != nil {
			t.Fatal(err)
		}
		if _, queued := persisted.Pending["todo_owner_held_back_estimate|estimate_due"]; queued {
			t.Fatalf("expected estimate_due for todo_owner_held_back_estimate to stay held back rather than queued: %+v", persisted.Pending)
		}
		for _, tc := range []struct {
			id, want string
		}{
			{"todo_owner_idle", "ok"},
			{"todo_owner_stalled", "ok"},
			{"todo_owner_waits", "violation"},
			{"todo_owner_parked", "violation"},
			{"todo_owner_held_back_estimate", "ok"},
			{"todo_owner_held_back_waits", "violation"},
		} {
			if got := st.matterState(tc.id); got != tc.want {
				t.Errorf("%s matter state = %q, want %q (live=%v)", tc.id, got, tc.want, st.lastLive)
			}
		}
	})
}
