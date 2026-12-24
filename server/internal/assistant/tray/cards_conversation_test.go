package tray

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A task handed to a leader conversation stays in that leader's In progress tray while it runs, not only when it
// reaches user_check or a decision ask (#28499). The conversation remains its origin's tray too.
func TestInConversationCountsCurrentSupervisorInEveryState(t *testing.T) {
	running := &todo{
		Origin: "main",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-1",
			State:      reviewAccepted,
		},
	}
	if !inConversation(running, "leader-1", false) {
		t.Fatal("a running task supervised by this conversation must be in its tray")
	}
	if !inConversation(running, "main", false) {
		t.Fatal("the origin conversation still owns its handed-out task")
	}
	if inConversation(running, "leader-2", false) {
		t.Fatal("a different conversation must not get the task")
	}

	// Handed from one leader to another: membership moves with the current supervisor while the origin keeps it.
	handed := &todo{
		Origin: "leader-1",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-2",
			State:      reviewAccepted,
		},
	}
	if !inConversation(handed, "leader-2", false) {
		t.Fatal("the current supervisor must list the handed-over task")
	}
	if !inConversation(handed, "leader-1", false) {
		t.Fatal("the origin leader still lists its own task")
	}

	// Existing behaviour: a supervised task waiting for the owner still counts under the old review gates.
	review := &todo{
		Origin: "main",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-1",
			State:      reviewUserCheck,
		},
	}
	if !inConversation(review, "leader-1", false) {
		t.Fatal("a user_check supervised task stays in the supervisor tray")
	}

	// A task with no supervisor is only in its origin's tray.
	plain := &todo{Origin: "main"}
	if !inConversation(plain, "main", false) {
		t.Fatal("the origin must list its own task")
	}
	if inConversation(plain, "leader-1", false) {
		t.Fatal("an unsupervised task must not appear in another conversation")
	}

	// The main conversation's every-task view is unchanged.
	if !inConversation(plain, "main", true) {
		t.Fatal("everyTodo keeps listing every task")
	}
}

func TestDirectionTrayAttributionMatchesEffectiveAndExplicitDirection(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	needsUser := assistantwire.TrayTodo{
		ID:                   "t-needs",
		Title:                "Approve rollout plan",
		Origin:               "main",
		EffectiveDirectionID: "dir-1",
		CreatedAt:            now.Add(-20 * time.Minute),
		UpdatedAt:            now.Add(-5 * time.Minute),
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      reviewNeedsUser,
			UpdatedAt:  now.Add(-5 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict: "Choose rollout option",
			AskedAt: now.Add(-5 * time.Minute),
			Outcome: "decide",
		},
	}
	userCheck := assistantwire.TrayTodo{
		ID:                   "t-verify",
		Title:                "Verify release build",
		Origin:               "other-chat",
		EffectiveDirectionID: "dir-1",
		CreatedAt:            now.Add(-30 * time.Minute),
		UpdatedAt:            now.Add(-3 * time.Minute),
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      reviewUserCheck,
			UpdatedAt:  now.Add(-3 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict: "Please verify",
			AskedAt: now.Add(-3 * time.Minute),
		},
	}
	explicitOnly := assistantwire.TrayTodo{
		ID:          "t-explicit",
		Title:       "Explicit direction task",
		Origin:      "main",
		DirectionID: "dir-2",
		CreatedAt:   now.Add(-15 * time.Minute),
		UpdatedAt:   now.Add(-2 * time.Minute),
	}

	if !inConversation(&needsUser, "dir-1", false) || !inConversation(&userCheck, "dir-1", false) {
		t.Fatal("tasks with effective_direction_id=dir-1 must belong to dir-1")
	}
	if inConversation(&needsUser, "dir-2", false) || inConversation(&userCheck, "dir-2", false) {
		t.Fatal("tasks with effective_direction_id=dir-1 must not belong to dir-2")
	}
	if !inConversation(&explicitOnly, "dir-2", false) || inConversation(&explicitOnly, "dir-1", false) {
		t.Fatal("task with explicit direction_id=dir-2 must belong only to dir-2 and its origin")
	}

	var visited []wireids.ConversationID
	VisitTodoConversations(&needsUser, func(id wireids.ConversationID) {
		visited = append(visited, id)
	})
	if !slices.Equal(visited, []wireids.ConversationID{"main", "dir-1"}) {
		t.Fatalf("VisitTodoConversations(needsUser) = %v, want [main dir-1]", visited)
	}

	todos := []assistantwire.TrayTodo{needsUser, userCheck, explicitOnly}
	analysis := Analyze(todos, now)
	if len(analysis.byConv["dir-1"]) != 2 {
		t.Fatalf("analysis.byConv[dir-1] len = %d, want 2", len(analysis.byConv["dir-1"]))
	}
	if len(analysis.byConv["dir-2"]) != 1 || analysis.byConv["dir-2"][0].ID != "t-explicit" {
		t.Fatalf("analysis.byConv[dir-2] = %+v, want [t-explicit]", analysis.byConv["dir-2"])
	}

	inDir1 := assistantwire.TrayInput{
		Conversation: "dir-1",
		Main:         "main",
		Now:          now,
		Todos:        todos,
	}
	b := newBook(nil, nil, now, false)
	e := b.splitAnalysis(&inDir1, time.UTC, analysis)
	if !slices.Equal(keys(e.needsYou), []string{"task:t-needs"}) {
		t.Fatalf("dir-1 needsYou = %v, want [task:t-needs]", keys(e.needsYou))
	}
	if !slices.Equal(keys(e.verify), []string{"task:t-verify"}) {
		t.Fatalf("dir-1 verify = %v, want [task:t-verify]", keys(e.verify))
	}
	sorted := SortWithAnalysis(inDir1, nil, time.UTC, analysis)
	if sorted.Verify == nil || sorted.Verify.N != 1 || len(sorted.Verify.Rows) != 1 || sorted.Verify.Rows[0].Key != "task:t-verify" {
		t.Fatalf("dir-1 sorted verify = %+v, want 1 row task:t-verify", sorted.Verify)
	}

	inDir2 := assistantwire.TrayInput{
		Conversation: "dir-2",
		Main:         "main",
		Now:          now,
		Todos:        todos,
	}
	sorted2 := SortWithAnalysis(inDir2, nil, time.UTC, analysis)
	if sorted2.Running == nil || len(sorted2.Running.Rows) != 1 || sorted2.Running.Rows[0].Key != "task:t-explicit" {
		t.Fatalf("dir-2 sorted running = %+v, want [task:t-explicit]", sorted2.Running)
	}
	if sorted2.Verify != nil && sorted2.Verify.N != 0 {
		t.Fatalf("dir-2 sorted verify = %+v, want empty", sorted2.Verify)
	}
}
