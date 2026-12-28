//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestSupervisionProgressClearedOnSessionSwitch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	for _, kind := range []string{upReportProgress, upReportBlocked, upReportQuestion, upReportDone} {
		t.Run("switch_clears_"+kind, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			td := e.create("Fix task modal lag")
			if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
				t.Fatalf("superviseTodo: %v", err)
			}
			if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s1", "First worker", "/code", "claude"); err != nil {
				t.Fatalf("link s1: %v", err)
			}
			if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: kind, Text: "Old session report", At: now, machine: "box", session: "s1"}) {
				t.Fatal("noteProgress returned false")
			}

			// Re-linking the same session preserves its live report.
			if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s1", "First worker", "/code", "claude"); err != nil {
				t.Fatalf("relink s1: %v", err)
			}
			if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Old session report" {
				t.Fatalf("relinking same session dropped progress: %+v", got)
			}

			// Linking a new session clears the previous session's report regardless of kind.
			if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s2", "Second worker", "/code", "claude"); err != nil {
				t.Fatalf("link s2: %v", err)
			}
			if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
				t.Fatalf("linking new session kept stale %q progress: %+v", kind, got)
			}
		})
	}

	t.Run("spawned_subagent_keeps_active_primary_progress", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Parent task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if err := e.s.linkTodoAgent(ctx, td.ID, "box", "primary", "Primary", "/code", "claude"); err != nil {
			t.Fatalf("link primary: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Primary working", At: now, machine: "box", session: "primary"}) {
			t.Fatal("noteProgress returned false")
		}
		if err := e.s.linkTodoAgentWithSource(ctx, td.ID, "box", "sub1", "Subagent", "/code", "claude", "", sourceSpawned, "box/primary"); err != nil {
			t.Fatalf("link subagent: %v", err)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Primary working" {
			t.Fatalf("linking spawned subagent cleared active primary progress: %+v", got)
		}
	})
}

func TestSupervisionProgressClearedOnStartSupervisionRound(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	e := newTodoEnv(t, nil)
	td := e.create("Continuation task")
	if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
		t.Fatalf("superviseTodo: %v", err)
	}
	if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s1", "First worker", "/code", "claude"); err != nil {
		t.Fatalf("link s1: %v", err)
	}
	if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Prior round report", At: now, machine: "box", session: "s1"}) {
		t.Fatal("noteProgress returned false")
	}

	// Taking over an open in-progress to-do for a new round must drop the previous round's progress immediately.
	e.s.startSupervisionRound(ctx, td.ID)
	if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
		t.Fatalf("startSupervisionRound kept prior round progress: %+v", got)
	}
}

func TestSupervisionProgressClearedOnUnlinkReleaseAndMove(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	t.Run("unlink_clears_matching_session_progress", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Unlink task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatalf("link s1: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Working on s1", At: now, machine: "box", session: "s1"}) {
			t.Fatal("noteProgress returned false")
		}
		if w := e.do("DELETE", "/api/v1/todos/"+td.ID+"/agents/box/s1", ""); w.Code != http.StatusOK {
			t.Fatalf("DELETE agent: %d %s", w.Code, w.Body)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
			t.Fatalf("unlinking session kept its progress: %+v", got)
		}
	})

	t.Run("release_stopped_agent_clears_matching_progress", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Release task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatalf("link s1: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportBlocked, Text: "Blocked on s1", At: now, machine: "box", session: "s1"}) {
			t.Fatal("noteProgress returned false")
		}
		cur, ok := e.s.todoNow(td.ID)
		if !ok {
			t.Fatal("todoNow missing")
		}
		if err := e.s.releaseStoppedAgents(ctx, td.ID, cur.Agents); err != nil {
			t.Fatalf("releaseStoppedAgents: %v", err)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
			t.Fatalf("releasing stopped session kept its progress: %+v", got)
		}
	})

	t.Run("moving_session_to_another_todo_clears_old_todo_progress", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		t1 := e.create("Old task")
		t2 := e.create("New task")
		if err := e.s.superviseTodo(ctx, t1.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo t1: %v", err)
		}
		if err := e.s.linkTodoAgent(ctx, t1.ID, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatalf("link s1 to t1: %v", err)
		}
		if !e.s.noteProgress(ctx, t1.ID, TaskProgress{Kind: upReportProgress, Text: "Working on t1", At: now, machine: "box", session: "s1"}) {
			t.Fatal("noteProgress returned false")
		}
		if err := e.s.linkTodoAgent(ctx, t2.ID, "box", "s1", "Worker", "/code", "claude"); err != nil {
			t.Fatalf("link s1 to t2: %v", err)
		}
		if got := e.get(t1.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
			t.Fatalf("moving session off open todo kept stale progress: %+v", got)
		}
	})
}

func TestSupervisionProgressActiveSessionIsolation(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	released := now.Add(-time.Minute)
	base := Todo{
		ID:    "todo_iso",
		Title: "Isolation test",
		Agents: []TodoAgent{
			{MachineID: "box", SessionID: "s1", LinkedAt: now.Add(-10 * time.Minute), ReleasedAt: &released},
			{MachineID: "box", SessionID: "s2", LinkedAt: now},
		},
		Supervision: &Supervision{
			Supervisor: "conv1",
			Progress:   &TaskProgress{Kind: upReportProgress, Text: "Stale s1 progress", At: now.Add(-2 * time.Minute), machine: "box", session: "s1"},
		},
	}

	if got := formatTodo(base); got.Supervision.Progress != nil {
		t.Fatalf("formatTodo exposed released session progress while s2 is active: %+v", got.Supervision.Progress)
	}

	// Progress from the active session s2 is preserved.
	active := base
	active.Supervision = &Supervision{
		Supervisor: "conv1",
		Progress:   &TaskProgress{Kind: upReportProgress, Text: "Live s2 progress", At: now, machine: "box", session: "s2"},
	}
	if got := formatTodo(active); got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Live s2 progress" {
		t.Fatalf("formatTodo dropped active session progress: %+v", got.Supervision)
	}

	// Post-completion progress with no active agents remains visible.
	closed := base
	closed.DoneAt = &now
	closed.Agents = []TodoAgent{
		{MachineID: "box", SessionID: "s1", LinkedAt: now.Add(-10 * time.Minute), ReleasedAt: &released},
	}
	if got := formatTodo(closed); got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Stale s1 progress" {
		t.Fatalf("formatTodo dropped completed task progress when no active agent remains: %+v", got.Supervision)
	}
}

func TestSupervisionProgressIgnoresFailedStartAgent(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	released := now.Add(-time.Minute)
	td := Todo{
		ID:    "todo_failed_start",
		Title: "Failed start isolation",
		Agents: []TodoAgent{
			{MachineID: "box", SessionID: "s1", LinkedAt: now.Add(-10 * time.Minute), ReleasedAt: &released},
			{MachineID: "box", SessionID: "s_failed", LinkedAt: now, StartError: "spawn failed"},
		},
		Supervision: &Supervision{
			Supervisor: "conv1",
			Progress:   &TaskProgress{Kind: upReportDone, Text: "Completed work on s1", At: now.Add(-2 * time.Minute), machine: "box", session: "s1"},
		},
	}

	if !td.Supervision.Progress.activeForAgents(td.Agents) {
		t.Fatal("activeForAgents hid released done progress because of failed-start agent")
	}
	if got := formatTodoWithSupervision(td, td.Supervision.view()); got.Supervision == nil || got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Completed work on s1" {
		t.Fatalf("formatTodoWithSupervision hid released done progress because of failed-start agent: %+v", got.Supervision)
	}
}

func TestSupervisionProgressClearedOnSpaceUnlink(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	t.Run("unlink_space_clears_removed_agent_progress", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Space unlink task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if _, err := e.s.linkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("linkTodoSpace: %v", err)
		}
		if err := e.s.linkTodoAgentWithSource(ctx, td.ID, "box", "s1", "Space worker", "/code", "claude", "", "space", spaceKey("box", "dev")); err != nil {
			t.Fatalf("link space agent: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Working in space", At: now, machine: "box", session: "s1"}) {
			t.Fatal("noteProgress returned false")
		}
		if err := e.s.unlinkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("unlinkTodoSpace: %v", err)
		}
		if cur, ok := e.s.todoNow(td.ID); !ok || len(cur.Agents) != 0 || cur.Supervision == nil || cur.Supervision.Progress != nil {
			t.Fatalf("unlinkTodoSpace kept stale progress after removing space agent: ok=%v cur=%+v", ok, cur)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
			t.Fatalf("GET todos still exposed removed space agent progress: %+v", got)
		}
	})

	t.Run("unlink_space_clears_progress_for_kept_dismissed_link", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Kept space link task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if _, err := e.s.linkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("linkTodoSpace: %v", err)
		}
		if err := e.s.linkTodoAgentWithSource(ctx, td.ID, "box", "s1", "Space worker", "/tmp/.persona/health", "claude", "", "space", spaceKey("box", "dev")); err != nil {
			t.Fatalf("link space agent: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Working in kept space", At: now, machine: "box", session: "s1"}) {
			t.Fatal("noteProgress returned false")
		}
		if err := e.s.unlinkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("unlinkTodoSpace: %v", err)
		}
		cur, ok := e.s.todoNow(td.ID)
		if !ok || len(cur.Agents) != 1 || cur.Agents[0].Source != "manual" || cur.Agents[0].ReleasedAt == nil || cur.Agents[0].DismissedAt == nil {
			t.Fatalf("expected space link in assistant space to be kept as released/dismissed manual link: ok=%v agents=%+v", ok, cur.Agents)
		}
		if cur.Supervision == nil || cur.Supervision.Progress != nil {
			t.Fatalf("unlinkTodoSpace kept stale progress of kept dismissed space link: %+v", cur.Supervision)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress != nil {
			t.Fatalf("GET todos still exposed stale progress of kept dismissed space link: %+v", got)
		}
	})

	t.Run("unlink_space_keeps_progress_for_active_manual_agent", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Mixed space and manual task")
		if err := e.s.superviseTodo(ctx, td.ID, "conv1", []string{"tests pass"}, 30); err != nil {
			t.Fatalf("superviseTodo: %v", err)
		}
		if _, err := e.s.linkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("linkTodoSpace: %v", err)
		}
		if err := e.s.linkTodoAgentWithSource(ctx, td.ID, "box", "s1", "Space worker", "/code", "claude", "", "space", spaceKey("box", "dev")); err != nil {
			t.Fatalf("link space agent: %v", err)
		}
		if err := e.s.linkTodoAgent(ctx, td.ID, "box", "s2", "Manual worker", "/code", "claude"); err != nil {
			t.Fatalf("link manual agent: %v", err)
		}
		if !e.s.noteProgress(ctx, td.ID, TaskProgress{Kind: upReportProgress, Text: "Working on manual s2", At: now, machine: "box", session: "s2"}) {
			t.Fatal("noteProgress returned false")
		}
		if err := e.s.unlinkTodoSpace(ctx, td.ID, "box", "dev"); err != nil {
			t.Fatalf("unlinkTodoSpace: %v", err)
		}
		cur, ok := e.s.todoNow(td.ID)
		if !ok || len(cur.Agents) != 1 || cur.Agents[0].SessionID != "s2" || cur.Agents[0].Source != "manual" || !cur.Agents[0].active() {
			t.Fatalf("expected active manual agent s2 to remain linked: ok=%v agents=%+v", ok, cur.Agents)
		}
		if cur.Supervision == nil || cur.Supervision.Progress == nil || cur.Supervision.Progress.Text != "Working on manual s2" {
			t.Fatalf("unlinkTodoSpace cleared progress of active manual agent s2: %+v", cur.Supervision)
		}
		if got := e.get(td.ID); got == nil || got.Supervision == nil || got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Working on manual s2" {
			t.Fatalf("GET todos lost progress of active manual agent s2: %+v", got)
		}
	})
}
