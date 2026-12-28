package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type checkBatch [prompts.AskRecheckSlots]string

type questionChecks struct {
	selectBatch func(context.Context, string, string) prompts.Snapshot
	confirmed   func(context.Context, ScheduleRun) (complete, known bool)
}

func WithQuestionChecks(selectBatch func(context.Context, string, string) prompts.Snapshot, confirmed func(context.Context, ScheduleRun) (complete, known bool)) Option {
	return func(c *Component) {
		c.sourceChecks = questionChecks{selectBatch, confirmed}
	}
}

// CanCheckQuestions is limited to resuming the routine's own conversation.
func (t Task) CanCheckQuestions(machine, session string) bool {
	return t.Enabled && t.Repeat != RepeatOnce && t.SessionID == "" && t.RunMachineID == machine && t.RunSessionID == session &&
		!t.Visitor && t.DMVisitor == "" && t.Owner == nil && t.PageID == "" && t.Space == "" && !t.FreshEachRun
}

// QuestionRound keeps the incremental context from rotating a second batch.
func (c *Component) QuestionRound(ctx context.Context, machine, session string) bool {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok || r.runID == "" {
		return false
	}
	t, ok := c.ScheduledTask(ctx, r.Task)
	return ok && t.CanCheckQuestions(machine, session)
}

// QuestionCheckRun binds the report to the scheduled input. Only a verified
// grant on the same turn also permits a report on a predecessor's question.
func (c *Component) QuestionCheckRun(ctx context.Context, machine, session string) (runID string, successor bool) {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok || r.runID == "" {
		return "", false
	}
	page, ok := c.readTurnOriginPage(ctx, machine, session)
	if !ok || page.Partial || page.Fallback || len(page.Items) == 0 {
		return "", false
	}
	_, turn := splitLastTurn(page.Items)
	if origin := page.TurnOrigin; origin != nil {
		if !origin.Complete || origin.Opening == nil || len(origin.UserItems) != 1 || origin.Opening.ID != origin.UserItems[0].ID {
			return "", false
		}
		turn = []proto.Item{*origin.Opening}
	}
	if len(turn) == 0 {
		return "", false
	}
	if runInput(turn) != r.runID {
		// Older nodes kept the run key but not the ID in the prompt source.
		// Only a manager-owned draft for this exact dispatch can substitute.
		key := runKeyIn(turn[0])
		draft, bound := c.currentTaskStateDraft(key)
		if !bound || draft.RunID != r.runID || draft.TaskID != r.Task || !matchesRun(turn, ScheduleRun{ID: r.runID}, key) {
			return "", false
		}
	}
	t, granted := c.taskForRound(ctx, r, true)
	return r.runID, granted && t.CanCheckQuestions(machine, session) && RoundTurn(turn, r.at, t.Label())
}

// Send the IDs in the task input itself. The node can omit identical context
// sections on consecutive turns; the watcher must verify exactly what we sent.
func (c *Component) attachQuestionChecks(ctx context.Context, t Task, params map[string]any) checkBatch {
	if c.sourceChecks.selectBatch == nil || !t.CanCheckQuestions(t.RunMachineID, t.RunSessionID) {
		return checkBatch{}
	}
	s := c.sourceChecks.selectBatch(ctx, t.RunMachineID, t.RunSessionID)
	ids := append(s.AskChecks(), s.RoutineChecks()...)
	if len(ids) > 0 {
		params["text"] = s.RenderQuestionChecks(params["text"].(string))
	}
	var batch checkBatch
	copy(batch[:], ids)
	return batch
}

// An unavailable reader is not evidence of a missing report. Keep the
// receipt unresolved so reconciliation can inspect it again without a send.
func (c *Component) questionCheckFailure(ctx context.Context, run ScheduleRun) (text string, known bool) {
	if run.QuestionChecks == (checkBatch{}) {
		return "", true
	}
	if c.sourceChecks.confirmed == nil {
		return "", false
	}
	complete, known := c.sourceChecks.confirmed(ctx, run)
	if !known || complete {
		return "", known
	}
	return i18n.T(c.lang(ctx), "assistant-schedule.question_checks_missing"), true
}
