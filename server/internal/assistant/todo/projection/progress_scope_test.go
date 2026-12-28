package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestActiveProgressScopesLastActivityAndCanonicalDone(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	created := now.Add(-30 * time.Minute)
	released := now.Add(-10 * time.Minute)
	staleProgressAt := now.Add(-2 * time.Minute)
	activeLinkedAt := now.Add(-5 * time.Minute)

	stale := Facts{
		ID:        "todo_prog_scope",
		Title:     "Progress scope",
		CreatedAt: created,
		UpdatedAt: activeLinkedAt,
		Agents: []Agent{
			{MachineID: "box", SessionID: "s1", LinkedAt: &created, ReleasedAt: &released},
			{MachineID: "box", SessionID: "s2", LinkedAt: &activeLinkedAt},
		},
		Supervision: &Supervision{
			Supervisor: "conv1",
			UpdatedAt:  created,
			Progress:   &Progress{Kind: progressKindDone, At: staleProgressAt, MachineID: "box", SessionID: "s1"},
		},
		Sessions: []proto.Session{
			{MachineID: "box", SessionID: "s2", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: activeLinkedAt, StateSince: activeLinkedAt},
		},
	}

	if got := lastActivity(&stale, now); !got.Equal(activeLinkedAt) {
		t.Fatalf("lastActivity with stale s1 progress = %v, want %v", got, activeLinkedAt)
	}
	if got := activeProgress(&stale); got != nil {
		t.Fatalf("activeProgress with released s1 while s2 active = %+v, want nil", got)
	}

	// Canonical settled finish must not treat a superseded session's done progress as current-session completion.
	stale.Canonical = &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"}
	if _, _, ok := read(&stale, now).settledSupervisedFinish(); ok {
		t.Fatal("settledSupervisedFinish accepted stale done progress from released session s1")
	}

	// Progress reported by active session s2 advances lastActivity and counts for settledSupervisedFinish.
	live := stale
	live.Supervision = &Supervision{
		Supervisor: "conv1",
		UpdatedAt:  created,
		Progress:   &Progress{Kind: progressKindDone, At: staleProgressAt, MachineID: "box", SessionID: "s2"},
	}
	if got := lastActivity(&live, now); !got.Equal(staleProgressAt) {
		t.Fatalf("lastActivity with active s2 progress = %v, want %v", got, staleProgressAt)
	}
	if at, _, ok := read(&live, now).settledSupervisedFinish(); !ok || !at.Equal(staleProgressAt) {
		t.Fatalf("settledSupervisedFinish with active s2 done progress = (%v, %v), want (%v, true)", at, ok, staleProgressAt)
	}

	// When no active agents remain (e.g. post-release summary), tagged progress stays visible.
	noActive := stale
	noActive.Agents = []Agent{{MachineID: "box", SessionID: "s1", LinkedAt: &created, ReleasedAt: &released}}
	if got := activeProgress(&noActive); got == nil || !got.At.Equal(staleProgressAt) {
		t.Fatalf("activeProgress with no active agents = %+v, want preserved progress", got)
	}
}

func TestActiveProgressIgnoresFailedStartAgent(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	created := now.Add(-30 * time.Minute)
	released := now.Add(-10 * time.Minute)
	failedLinkedAt := now.Add(-5 * time.Minute)
	doneProgressAt := now.Add(-2 * time.Minute)

	f := Facts{
		ID:        "todo_failed_start_proj",
		Title:     "Failed start progress",
		CreatedAt: created,
		UpdatedAt: failedLinkedAt,
		Agents: []Agent{
			{MachineID: "box", SessionID: "s1", LinkedAt: &created, ReleasedAt: &released, Title: "Worker"},
			{MachineID: "box", SessionID: "s_failed", LinkedAt: &failedLinkedAt, StartError: "spawn failed"},
		},
		Supervision: &Supervision{
			Supervisor: "conv1",
			UpdatedAt:  created,
			Progress:   &Progress{Kind: progressKindDone, At: doneProgressAt, MachineID: "box", SessionID: "s1"},
		},
		Canonical: &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"},
	}

	if got := activeProgress(&f); got == nil || !got.At.Equal(doneProgressAt) {
		t.Fatalf("activeProgress with failed-start agent = %+v, want done progress at %v", got, doneProgressAt)
	}
	if got := lastActivity(&f, now); !got.Equal(doneProgressAt) {
		t.Fatalf("lastActivity with failed-start agent = %v, want %v", got, doneProgressAt)
	}
	if at, _, ok := read(&f, now).settledSupervisedFinish(); !ok || !at.Equal(doneProgressAt) {
		t.Fatalf("settledSupervisedFinish with failed-start agent = (%v, %v), want (%v, true)", at, ok, doneProgressAt)
	}
}

func TestProgressScopeHelpers(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rel := now.Add(-time.Minute)
	activeFn := func(a Agent) (string, string, bool) {
		return a.MachineID, a.SessionID, a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
	}

	if !ProgressFromSession("m1", "s1", "m1", "s1") {
		t.Fatal("ProgressFromSession exact match = false, want true")
	}
	if ProgressFromSession("", "s1", "", "s1") || ProgressFromSession("m1", "s1", "m1", "s2") {
		t.Fatal("ProgressFromSession matched empty or different session")
	}

	agentsS1AndS2 := []Agent{
		{MachineID: "m1", SessionID: "s1"},
		{MachineID: "m1", SessionID: "s2"},
	}
	agentsS1ReleasedS2Active := []Agent{
		{MachineID: "m1", SessionID: "s1", ReleasedAt: &rel},
		{MachineID: "m1", SessionID: "s2"},
	}
	agentsS1ReleasedFailedS2 := []Agent{
		{MachineID: "m1", SessionID: "s1", ReleasedAt: &rel},
		{MachineID: "m1", SessionID: "s2", StartError: "spawn failed"},
	}

	// Same session never clears.
	if ShouldClearProgressOnLink("m1", "s1", "progress", progressKindDone, "m1", "s1", false, agentsS1AndS2, activeFn) {
		t.Fatal("ShouldClearProgressOnLink cleared progress for the same session")
	}
	// Non-spawned session switch clears prior session's progress.
	if !ShouldClearProgressOnLink("m1", "s1", "progress", progressKindDone, "m1", "s2", false, agentsS1AndS2, activeFn) {
		t.Fatal("ShouldClearProgressOnLink did not clear progress on replacement session switch")
	}
	// Spawned subagent keeps live non-done progress from an active parent session.
	if ShouldClearProgressOnLink("m1", "s1", "progress", progressKindDone, "m1", "s2", true, agentsS1AndS2, activeFn) {
		t.Fatal("ShouldClearProgressOnLink cleared active parent progress when spawned subagent linked")
	}
	// Spawned subagent still clears done progress and stale progress from a released session.
	if !ShouldClearProgressOnLink("m1", "s1", progressKindDone, progressKindDone, "m1", "s2", true, agentsS1AndS2, activeFn) {
		t.Fatal("ShouldClearProgressOnLink kept done progress when spawned subagent linked")
	}
	if !ShouldClearProgressOnLink("m1", "s1", "progress", progressKindDone, "m1", "s2", true, agentsS1ReleasedS2Active, activeFn) {
		t.Fatal("ShouldClearProgressOnLink kept released session progress when spawned subagent linked")
	}
	// Failed-start agent does not mask prior session progress.
	if !ProgressActiveForAgents("m1", "s1", agentsS1ReleasedFailedS2, activeFn) {
		t.Fatal("ProgressActiveForAgents hid prior progress due to failed-start agent")
	}
	// Untagged progress always stays visible.
	if !ProgressActiveForAgents("", "", agentsS1ReleasedS2Active, activeFn) {
		t.Fatal("ProgressActiveForAgents hid untagged progress")
	}
}
