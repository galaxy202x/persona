package askround

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// ScheduleChecks shares the ordinary ask rotation across the current and
// earlier conversations after applying visibility and task ownership.
func ScheduleChecks(h checkHost, b *AskTodoBook, rot *livesnapshot.AskRotation, checks func(context.Context) RoutineChecks,
	hidden func(context.Context, string) map[string]bool, outward func(context.Context, string, string) bool,
	refusal func(context.Context, string, string, string, bool) (toolfold.Scene, error)) schedule.Option {
	selectBatch := func(ctx context.Context, machine, self string) prompts.Snapshot {
		var snap prompts.Snapshot
		if outward(ctx, machine, self) {
			return snap
		}
		for _, tool := range []string{"todo_get", "todo_update"} {
			if _, err := refusal(ctx, machine, self, tool, true); err != nil {
				return snap
			}
		}
		lines, _ := SnapshotAskTodoBook(ctx, h, b, time.UTC, time.Now(), 0, func(id string) bool {
			open, known := h.AskTodoStillOpen(ctx, id)
			return known && open
		}, func(AskTodo) bool { return false }, true)
		return checks(ctx).batch(ctx, machine, self, lines, hidden(ctx, self), rot)
	}
	return schedule.WithQuestionChecks(selectBatch, func(ctx context.Context, run schedule.ScheduleRun) (complete, known bool) {
		return checksConfirmed(ctx, h, run)
	})
}

func (s RoutineChecks) batch(ctx context.Context, machine, self string, lines []prompts.SnapshotAsked, hidden map[string]bool, rot *livesnapshot.AskRotation) prompts.Snapshot {
	snap := livesnapshot.Visible(prompts.Snapshot{Asked: lines}, hidden, nil)
	selected := s.Select(ctx, machine, self, snap.Asked)
	for i, a := range snap.Asked {
		snap.Asked[i].NeedsRecheck = selected[a.TodoID]
	}
	rot.SelectForRound(&snap, machine, self, prompts.AskRecheckSlots, false, selected)
	return snap
}

// Read persisted assessments, never the model's reply or the in-memory book.
// A question that left the queue concurrently no longer needs a report.
func checksConfirmed(ctx context.Context, h checkHost, run schedule.ScheduleRun) (complete, known bool) {
	var list []AskTodo
	if h.Store() == nil || run.ID == "" {
		return false, false
	}
	if _, err := h.Store().Setting(ctx, Key, &list); err != nil {
		return false, false
	}
	for _, id := range run.QuestionChecks {
		if id == "" {
			continue
		}
		open, known := h.AskTodoStillOpen(ctx, id)
		if !known {
			return false, false
		}
		if !open {
			continue
		}
		ok := false
		for _, a := range list {
			if string(a.TodoID) != id || string(a.MachineID) != run.MachineID {
				continue
			}
			check := a.Recheck
			if !a.asker(run.MachineID, run.SessionID) {
				check = a.RoutineCheck
				if check == nil || string(check.Reporter) != run.SessionID {
					return false, true
				}
			}
			ok = check != nil && string(check.RunID) == run.ID && !check.At.Before(run.At)
			break
		}
		if !ok {
			return false, true
		}
	}
	return true, true
}
