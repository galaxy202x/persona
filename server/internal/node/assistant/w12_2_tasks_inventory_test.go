package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskInventory is one process's inventory: current says whether it is its conversation's process, and saves counts
// the lists that went to the conversation's record.
type taskInventory struct {
	TaskInventoryDeps // the rest of the port, which these rules never call
	current, observed bool
	tasks             []string
	details           []proto.BackgroundTask
	tracker           subagentlife.Tracker
	revision          uint64
	saves             int
}

func (i *taskInventory) ProcLock()                                     {}
func (i *taskInventory) ProcUnlock()                                   {}
func (i *taskInventory) Tasks() []string                               { return i.tasks }
func (i *taskInventory) SetTasks(tasks []string)                       { i.tasks = tasks }
func (i *taskInventory) TaskDetails() []proto.BackgroundTask           { return i.details }
func (i *taskInventory) SetTaskDetails(details []proto.BackgroundTask) { i.details = details }
func (i *taskInventory) Tracker() *subagentlife.Tracker                { return &i.tracker }
func (i *taskInventory) TasksObserved() bool                           { return i.observed }
func (i *taskInventory) SetTasksObserved(observed bool)                { i.observed = observed }
func (i *taskInventory) TasksRevision() uint64                         { return i.revision }
func (i *taskInventory) BumpTasksRevision()                            { i.revision++ }
func (i *taskInventory) SetLastActive(time.Time)                       {}
func (i *taskInventory) UpdateInventory(change func(current, kept bool) bool) {
	if change(i.current, false) {
		i.saves++
	}
}

func TestUpdateClaudeBackgroundRequiresExplicitObservation(t *testing.T) {
	for _, current := range []bool{true, false} {
		p := &taskInventory{current: current}
		if _, _, err := ObservedUpdateTasks(p); err == nil {
			t.Fatal("initial nil task cache became an explicit empty inventory")
		}
		if _, _, err := RecordBackgroundTasksChanged(p, json.RawMessage(`[]`)); err != nil {
			t.Fatal(err)
		}
		list, revision, err := ObservedUpdateTasks(p)
		if err != nil || len(list) != 0 || revision != 1 {
			t.Fatalf("explicit empty observation lost: %v %d %v", list, revision, err)
		}
		if (p.saves == 1) != current {
			t.Fatalf("current=%t wrote the record %d times", current, p.saves)
		}
	}
}

func TestUpdateClaudeMalformedInventoryInvalidatesWithoutDroppingTasks(t *testing.T) {
	for _, value := range []string{"", "null", `{}`, `[null]`, `"invalid"`} {
		t.Run(value, func(t *testing.T) {
			p := &taskInventory{current: true}
			if _, _, err := RecordBackgroundTasksChanged(p, json.RawMessage(`[{"description":"synthetic work"}]`)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := RecordBackgroundTasksChanged(p, json.RawMessage(value)); err == nil {
				t.Fatal("invalid inventory was accepted")
			}
			if _, _, err := ObservedUpdateTasks(p); err == nil {
				t.Fatal("invalid event retained a complete-inventory claim")
			}
			if len(p.tasks) != 1 || p.tasks[0] != "synthetic work" {
				t.Fatal("unknown evidence erased the existing active task")
			}
			if p.saves != 1 {
				t.Fatalf("the record was written %d times, want only for the valid list", p.saves)
			}
		})
	}
}
