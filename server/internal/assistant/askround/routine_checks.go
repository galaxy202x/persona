package askround

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
)

// RoutineChecks connects the scheduler's live dispatch to exact, manager-recorded
// start identities. A task id alone never authorizes reading or settling another ask.
type RoutineChecks struct {
	sc      *schedule.Component
	started func(machine, session, task string) time.Time
	spaces  func(context.Context, [][2]string) (map[[2]string]string, error)
}

func NewRoutineChecks(sc *schedule.Component, started func(string, string, string) time.Time, spaces func(context.Context, [][2]string) (map[[2]string]string, error)) RoutineChecks {
	return RoutineChecks{sc, started, spaces}
}

// Select runs on visible questions, not on the shared snapshot. The
// scheduler registers a round before sending its prompt. At that point the
// transcript cannot yet prove a turn, so revalidate the turn at report time.
func (s RoutineChecks) Select(ctx context.Context, machine, self string, lines []prompts.SnapshotAsked) map[string]bool {
	if machine == "" || self == "" || len(lines) == 0 {
		return nil
	}
	sc := s.sc
	round, ok := sc.LiveRound(machine, self, time.Now())
	if !ok || round.Task == "" || sc.CleanRoundSession(self) {
		return nil
	}
	task, ok := sc.ScheduledTask(ctx, round.Task)
	if !ok || !task.Enabled || task.Repeat == schedule.RepeatOnce || task.SessionID != "" || task.RunMachineID != machine || task.RunSessionID != self ||
		task.Visitor || task.DMVisitor != "" || task.Owner != nil || task.PageID != "" || task.Space != "" || task.FreshEachRun {
		return nil
	}
	current := s.started(machine, self, task.ID)
	if current.IsZero() {
		return nil
	}

	selected := make(map[string]bool)
	refs := [][2]string{{machine, self}}
	for _, l := range lines {
		if !l.NeedsRecheck || l.AskerMachine != machine || l.Asker == "" || l.Asker == self || l.At.Before(task.CreatedAt) || !l.At.Before(current) {
			continue
		}
		original := s.started(machine, l.Asker, task.ID)
		if original.IsZero() || original.After(l.At) {
			continue
		}
		selected[l.TodoID] = true
		refs = append(refs, [2]string{machine, l.Asker})
	}
	if len(selected) == 0 {
		return nil
	}
	spaces, err := s.spaces(ctx, refs)
	if err != nil {
		return nil
	}
	if space, known := spaces[refs[0]]; !known || space != "" {
		return nil
	}
	for _, l := range lines {
		if space, known := spaces[[2]string{machine, l.Asker}]; !known || space != "" {
			delete(selected, l.TodoID)
		}
	}
	return selected
}

// Prior rechecks the caller outside the write locks. A scheduled conversation
// can also host an ordinary interactive turn.
func (s RoutineChecks) Prior(ctx context.Context, h Host, b *AskTodoBook, machine, self, id string, now time.Time, hidden map[string]bool) *AskTodo {
	a, ok := FindAskTodoRecord(ctx, h, b, id)
	if !ok || string(a.SessionID) == self || hidden[string(a.SessionID)] {
		return nil
	}
	task, ok := s.sc.ScheduledRoundOf(ctx, machine, self)
	if !ok || task.RunSessionID != self {
		return nil
	}
	row := OpenLifecycle(ctx, h)[id]
	line := prompts.SnapshotAsked{TodoID: id, Asker: string(a.SessionID), AskerMachine: string(a.MachineID), At: a.AskedAt,
		NeedsRecheck: SnapshotNeedsRecheck(row.State(), overviewdigest.TimeValue(row.ExpiresAt()), a.AskedAt, now)}
	if !s.Select(ctx, machine, self, []prompts.SnapshotAsked{line})[id] {
		return nil
	}
	return &a
}
