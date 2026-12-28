package todoids

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMergeSharedTodoBlockersKeepsResolvedTarget(t *testing.T) {
	available := json.RawMessage(`[{"key":"todo:todo_release","kind":"todo","label":"Write release notes",
		"target_todo_id":"todo_release","target_status":"done","todo_ids":["todo_a","todo_b"],"count":2}]`)
	unavailable := json.RawMessage(`[{"key":"todo:todo_release","kind":"todo","label":"Related to-do",
		"todo_ids":["todo_c","todo_d"],"count":2}]`)
	for _, input := range [][]json.RawMessage{{available, unavailable}, {unavailable, available}} {
		raw, ok := MergeSharedBlockers(input)
		var groups []assistantwire.TodoSharedBlocker
		if !ok || json.Unmarshal(raw, &groups) != nil || len(groups) != 1 {
			t.Fatalf("expected one merged blocker: %s", raw)
		}
		group := groups[0]
		if group.Kind != assistantwire.TodoSharedBlockerKindTodo || group.Label != "Write release notes" || group.TargetTodoID != "todo_release" ||
			group.TargetStatus != assistantwire.TodoBlockerTargetStatusDone ||
			group.Count != 4 || !slices.Equal(group.TodoIds, []wireids.TodoID{"todo_a", "todo_b", "todo_c", "todo_d"}) {
			t.Fatalf("resolved prerequisite metadata was lost: %+v", group)
		}
	}
}
