// Package projection adapts shared task facts and execution views to the flat Core Task read model.
//
//persona:layer library
package projection

import (
	"cmp"
	"slices"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Summary projects a task from its own ledger facts and execution view.
func Summary(manager assistantwire.TaskManagerID, facts *todoview.Facts, view assistantwire.TodoSummary,
	wait *assistantwire.TodoWait, gate bool,
) assistantwire.TaskSummary {
	return summary(manager, facts, view, wait, gate, time.Time{})
}

// SummaryAt is Summary with the decision freshness group worked out at now on the summary wire.
func SummaryAt(manager assistantwire.TaskManagerID, facts *todoview.Facts, view assistantwire.TodoSummary,
	wait *assistantwire.TodoWait, gate bool, now time.Time,
) assistantwire.TaskSummary {
	return summary(manager, facts, view, wait, gate, now)
}

func summary(manager assistantwire.TaskManagerID, facts *todoview.Facts, view assistantwire.TodoSummary,
	wait *assistantwire.TodoWait, gate bool, now time.Time,
) assistantwire.TaskSummary {
	phase := phaseOf(facts, view)
	task := assistantwire.TaskSummary{
		ID: assistantwire.TaskID(facts.ID), Manager: manager, Title: assistantwire.TaskTitle(facts.Title),
		UpdatedAt: facts.UpdatedAt.UTC(), Phase: phase,
		CreatedAt: utcTime(facts.CreatedAt), DoneAt: utcPtr(doneAtOf(facts, phase)), CancelledAt: utcPtr(cancelledAtOf(facts, phase)),
		DoneBy: facts.DoneBy, CancelledReason: facts.CancelledReason, ReopenedAt: utcPtr(facts.ReopenedAt),
		DueAt: utcPtr(facts.DueAt), Project: facts.Project,
		SeenAt: utcPtr(facts.SeenAt), PartOf: assistantwire.TaskID(facts.PartOf),
		EffectiveDirectionID:   wireids.ConversationID(facts.EffectiveDirectionID),
		EffectiveDirectionName: facts.EffectiveDirectionName,
		DirectionID:            wireids.ConversationID(facts.DirectionID),
		StateRevision:          facts.StateRevision,
		OwnerRequested:         facts.OwnerRequested,
		Kind:                   assistantwire.CoreTaskKind(facts.Kind),
		InboxItem:              wireids.InboxItemID(facts.InboxItem),
		SplitFrom:              assistantwire.TaskID(facts.SplitFrom),
		MergedInto:             assistantwire.TaskID(facts.MergedInto),
		Origin:                 wireids.ConversationID(facts.Origin),
		Supervisor:             supervisorOf(facts),
		AskPending:             facts.Ask != nil,
		Quiet:                  facts.Quiet,
		Priority:               priorityOf(facts.Priority),
		CloseGuard:             view.CloseGuard,
	}
	if startFailed(facts) {
		task.FailedStartSuperseded = assistantwire.FailedStartSupersededFalse
		if facts.Superseded {
			task.FailedStartSuperseded = assistantwire.FailedStartSupersededTrue
		}
	}
	switch task.Phase {
	case assistantwire.CoreTaskPhaseWaiting:
		task.Wait = waitOf(wait, gate)
	case assistantwire.CoreTaskPhaseIdle:
		task.Idle = idleOf(facts, view)
	case assistantwire.CoreTaskPhaseWorking:
		task.Working = workingOf(facts, view)
	case assistantwire.CoreTaskPhaseNeedsYou:
		task.Needs = needsOf(view)
	}
	if !now.IsZero() {
		if group, reason, ok := todoview.DecisionFreshnessAt(facts, now); ok {
			task.Freshness, task.FreshnessReason = string(group), reason
			task.FreshnessCheckedAt = facts.SourceCheck().CheckedAt(reason)
		}
	}
	return task
}

// supervisorOf reports the conversation supervising the task, or the empty id when none does.
func supervisorOf(facts *todoview.Facts) wireids.ConversationID {
	if facts.Supervision == nil {
		return ""
	}
	return wireids.ConversationID(facts.Supervision.Supervisor)
}

// WithoutEffectiveDirections returns summary with the board-resolved direction pair removed. The Core list route
// withholds owner direction labels from extension tokens, matching the legacy /todos list, which resolves directions
// only for the owner; the detail route keeps the pair because its neighborhood is first filtered to rows the caller
// may see.
func WithoutEffectiveDirections(summary assistantwire.TaskSummary) assistantwire.TaskSummary {
	summary.EffectiveDirectionID = ""
	summary.EffectiveDirectionName = ""
	return summary
}

// ShownTo is what a reader of rows, the tasks it may see, gets of each one's summary. The owner's apps get it whole. An
// extension's token gets it without the direction pair (WithoutEffectiveDirections) and without a parent that is not one
// of rows, so a subtask it sees never names a task it does not. idOf is a row's task id.
func ShownTo[R any](extension bool, rows []R, idOf func(R) string) func(assistantwire.TaskSummary) assistantwire.TaskSummary {
	if !extension {
		return func(summary assistantwire.TaskSummary) assistantwire.TaskSummary { return summary }
	}
	shown := make(map[assistantwire.TaskID]bool, len(rows))
	for _, row := range rows {
		shown[assistantwire.TaskID(idOf(row))] = true
	}
	return func(summary assistantwire.TaskSummary) assistantwire.TaskSummary {
		summary.StoryProgress = nil
		if !shown[summary.PartOf] {
			summary.PartOf = ""
		}
		return WithoutEffectiveDirections(summary)
	}
}

// utcTime normalizes a stored time to UTC and keeps the zero value zero so an optional date-time is omitted by
// omitzero rather than serialized as the year-one instant.
func utcTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at.UTC()
}

// utcPtr dereferences an optional stored time; a nil pointer becomes the zero time the wire omits.
func utcPtr(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

// doneAtOf keeps stored done_at only for closed/cancelled tasks and active initial failed starts.
// Follow-up retry start failures after a prior agent round (and retries that already moved to
// queued or running) stay open on the Core wire without failed_start_superseded=false, so omitting
// FailTodo's done_at prevents Core TaskSummary consumers from classifying them as closed history.
func doneAtOf(facts *todoview.Facts, phase assistantwire.CoreTaskPhase) *time.Time {
	if facts.DoneAt == nil {
		return nil
	}
	if phase == assistantwire.CoreTaskPhaseDone || phase == assistantwire.CoreTaskPhaseCancelled || startFailed(facts) {
		return facts.DoneAt
	}
	return nil
}

// cancelledAtOf normalizes the cancellation timestamp the same boundary rule formatTodo applies: a cancellation whose
// own marker time was never stored (the legacy done_by=cancelled or review-verdict rows) takes the closed row's
// done_at, so the flat Core summary and the wide to-do/detail reads carry one cancelled_at for the same cancelled task.
func cancelledAtOf(facts *todoview.Facts, phase assistantwire.CoreTaskPhase) *time.Time {
	return cancelledAtValue(facts.CancelledAt, facts.DoneAt, phase == assistantwire.CoreTaskPhaseCancelled)
}

// cancelledAtValue is the shared cancellation boundary normalization behind both TaskSummary and the committed
// TaskWritten receipt: the stored marker wins; a cancelled row without its own marker borrows the closed row's done_at;
// an open row yields nil.
func cancelledAtValue(marked, doneAt *time.Time, cancelled bool) *time.Time {
	if marked != nil {
		return marked
	}
	if cancelled {
		return doneAt
	}
	return nil
}

// priorityOf maps the stored todos.priority vocabulary to the closed CoreTaskPriority set. The column constraint
// allows only the empty string (the normal default), "high" and "low"; tododir.Priority additionally accepts the
// explicit alias "normal" and folds it to the empty string, but a historical or raw row may still carry "normal".
// The empty default and any value outside the closed set return the zero value so the optional field is omitted; a
// dirty value is never forged into a known priority (clients keep and count unknown values on decode instead).
func priorityOf(raw string) assistantwire.CoreTaskPriority {
	switch raw {
	case "high":
		return assistantwire.CoreTaskPriorityHigh
	case "normal":
		return assistantwire.CoreTaskPriorityNormal
	case "low":
		return assistantwire.CoreTaskPriorityLow
	default:
		return ""
	}
}

// idleOf says why an idle task is idle, so a client does not call work an Agent already did "not started" (#24266):
// the first that holds of a failed start, a queued start, a computer that is away, Agents gone (the orphan watch),
// a finished turn nobody closed, Agents that worked and stopped, and no Agent yet. Since is from stored facts only;
// nil for a to-do put off to Someday, which says so itself.
func idleOf(f *todoview.Facts, view assistantwire.TodoSummary) *assistantwire.CoreTaskIdle {
	orphan := func(reason string) bool { return f.OrphanReason == reason }
	orphanSince := f.OrphanSince
	idle := func(reason assistantwire.CoreTaskIdleReason, at time.Time) *assistantwire.CoreTaskIdle {
		if at.IsZero() {
			return &assistantwire.CoreTaskIdle{Reason: reason}
		}
		return &assistantwire.CoreTaskIdle{Reason: reason, Since: at.UTC()}
	}
	switch {
	case view.Phase == assistantwire.TodoPhaseSomeday:
		return nil
	case startFailed(f):
		failed := f.UpdatedAt
		if f.DoneAt != nil {
			failed = *f.DoneAt
		}
		return idle(assistantwire.CoreTaskIdleReasonStartFailed, failed)
	case view.Reason == assistantwire.TodoReasonQueued || orphan("queued"):
		return idle(assistantwire.CoreTaskIdleReasonQueued, cmp.Or(orphanSince, f.StartQueuedAt, view.Since))
	case orphan("offline") || view.Reason == assistantwire.TodoReasonComputerOffline:
		return idle(assistantwire.CoreTaskIdleReasonComputerOffline, orphanSince)
	case f.OrphanReason != "":
		return idle(assistantwire.CoreTaskIdleReasonStopped, orphanSince)
	case view.Phase == assistantwire.TodoPhaseReady || view.Reason == assistantwire.TodoReasonFinishedSeen:
		return idle(assistantwire.CoreTaskIdleReasonFinished, view.Since)
	case slices.ContainsFunc(f.Agents, func(a todoview.Agent) bool { return a.DismissedAt == nil }):
		var last time.Time
		for _, c := range f.Sessions {
			if c.UpdatedAt.After(last) {
				last = c.UpdatedAt
			}
		}
		return idle(assistantwire.CoreTaskIdleReasonStopped, last)
	}
	return idle(assistantwire.CoreTaskIdleReasonNotStarted, time.Time{})
}

// workingOf says why a working task works (#38669), from the view its phase came from: its Agent starting, waiting on
// its own background work, else the supervisor checking a reported result, else someone working on it now. Since is
// the view's moment for a start or the background (the state's start, which holds while the state does) and the stored
// report time for a review; a running Agent's moment is left out, as its session's own activity says what it last did
// and would change the row, and so the task revision, at every step.
func workingOf(f *todoview.Facts, view assistantwire.TodoSummary) *assistantwire.CoreTaskWorking {
	working := func(reason assistantwire.CoreTaskWorkingReason, at time.Time) *assistantwire.CoreTaskWorking {
		return &assistantwire.CoreTaskWorking{Reason: reason, Since: utcTime(at)}
	}
	switch {
	case view.Reason == assistantwire.TodoReasonStarting:
		return working(assistantwire.CoreTaskWorkingReasonStarting, view.Since)
	case view.Reason == assistantwire.TodoReasonBackground:
		return working(assistantwire.CoreTaskWorkingReasonBackground, view.Since)
	case view.Reason != assistantwire.TodoReasonAgentRunning && f.Supervision != nil && f.Supervision.State == "pending_review":
		return working(assistantwire.CoreTaskWorkingReasonReviewing, utcPtr(f.Supervision.PendingSince))
	}
	return working(assistantwire.CoreTaskWorkingReasonRunning, time.Time{})
}

// needsOf says what a needs_you task asks of the owner (#38669): the kind of the view's most urgent ask, since the view's
// moment. Nil when no ask is listed or its kind is one the Core contract does not know.
func needsOf(view assistantwire.TodoSummary) *assistantwire.CoreTaskNeeds {
	if len(view.Asks) == 0 {
		return nil
	}
	kind := assistantwire.CoreTaskNeedsKind(view.Asks[0].Kind)
	if !kind.Valid() {
		return nil
	}
	return &assistantwire.CoreTaskNeeds{Kind: kind, Since: utcTime(view.Since)}
}

// BriefingHoldReleased reports whether the manager's projected view has already released a briefing-held decision
// (for example, once the Can wait SLA elapses) so Core detail rows without a legacy view do not keep Ask.ForBriefing true.
func BriefingHoldReleased(view *assistantwire.TodoSummary) bool {
	return view != nil && view.Section == assistantwire.TodoListSectionNeedsYou && view.Reason == assistantwire.TodoReasonOwnerDecides
}

// ReleaseBriefingHold returns a shallow copy of ask with its briefing-hold flag cleared when view has already released
// a briefing-held decision; otherwise it returns ask unchanged.
func ReleaseBriefingHold[T any](ask *T, forBriefing func(*T) *bool, view *assistantwire.TodoSummary) *T {
	if ask == nil || !BriefingHoldReleased(view) {
		return ask
	}
	if held := forBriefing(ask); held == nil || !*held {
		return ask
	}
	cp := *ask
	*forBriefing(&cp) = false
	return &cp
}

func startFailed(f *todoview.Facts) bool {
	if f.HasPriorAgentRound() {
		return false
	}
	if f.Canonical != nil {
		return f.Canonical.ExecutionState == "start_failed"
	}
	return f.StartError != ""
}

func phaseOf(facts *todoview.Facts, view assistantwire.TodoSummary) assistantwire.CoreTaskPhase {
	if (facts.DoneAt != nil && facts.StartError == "") || view.Phase == assistantwire.TodoPhaseDone {
		if facts.CancelledAt != nil || view.Reason == assistantwire.TodoReasonCanceled {
			return assistantwire.CoreTaskPhaseCancelled
		}
		return assistantwire.CoreTaskPhaseDone
	}
	failed := startFailed(facts)
	if failed && view.Phase == assistantwire.TodoPhaseWorking {
		// The To-dos view can file a failed start under its supervisor's work.
		return assistantwire.CoreTaskPhaseIdle
	}
	if !failed && facts.Supervision != nil {
		switch facts.Supervision.State {
		case "pending_review":
			return assistantwire.CoreTaskPhaseWorking
		case "user_check":
			return assistantwire.CoreTaskPhasePendingReview
		}
	}
	switch view.Phase {
	case assistantwire.TodoPhaseNeedsYou:
		return assistantwire.CoreTaskPhaseNeedsYou
	case assistantwire.TodoPhaseWorking:
		return assistantwire.CoreTaskPhaseWorking
	case assistantwire.TodoPhaseWaiting:
		return assistantwire.CoreTaskPhaseWaiting
	default:
		return assistantwire.CoreTaskPhaseIdle
	}
}

func waitOf(wait *assistantwire.TodoWait, gate bool) *assistantwire.CoreTaskWait {
	if wait == nil {
		return nil
	}
	kind := assistantwire.TaskWaitKind(wait.Kind)
	switch {
	case gate || wait.Kind == assistantwire.TodoWaitKindTodoHandoff:
		kind = assistantwire.TaskWaitKindDependency
	case wait.Kind == assistantwire.TodoWaitKindPersonReply:
		kind = assistantwire.TaskWaitKindUser
	case wait.Kind == assistantwire.TodoWaitKindExternalEvent || wait.Kind == assistantwire.TodoWaitKindMergeReview ||
		wait.Kind == assistantwire.TodoWaitKindPrMerge:
		kind = assistantwire.TaskWaitKindExternal
	}
	return &assistantwire.CoreTaskWait{
		Kind: kind, Reason: assistantwire.TaskWaitReason(wait.Reason), WakeAt: utcTime(wait.WakeAt), Until: utcTime(wait.Until), Since: utcTime(wait.Since),
	}
}

// Count adds one visible row to the flat Core list's filter totals.
// TaskListCounts.NeedsYou counts every row that belongs to the Core needs_you filter.
func Count(c *assistantwire.TaskListCounts, phase assistantwire.CoreTaskPhase) {
	if assistantwire.TaskListFilterClosed.Matches(phase) {
		c.Closed++
		return
	}
	c.Open++
	if assistantwire.TaskListFilterNeedsYou.Matches(phase) {
		c.NeedsYou++
	}
}

// ExternalRun adapts a stored generic binding to the Core Task contract.
func ExternalRun(run *assistantwire.TodoExternalRun) *assistantwire.TaskExternalRun {
	if run == nil {
		return nil
	}
	return &assistantwire.TaskExternalRun{
		Source: assistantwire.TaskExternalRunSource(run.Source), RunID: assistantwire.TaskExternalRunID(run.RunID),
		Status: assistantwire.TaskExternalRunStatus(run.Status), UpdatedAt: run.UpdatedAt,
		Summary: assistantwire.TaskExternalRunSummary(run.Summary), URL: assistantwire.TaskExternalRunURL(run.URL),
	}
}

// ApplyPipelineAttention folds an owner-action-required collaboration pipeline into the task's unified "needs you"
// phase, so a blocked, escalated or failed pipeline surfaces where every client already looks for the owner's action.
func ApplyPipelineAttention(task *assistantwire.TaskSummary, rp *assistantwire.RolePipelineSummary) {
	if task == nil || rp == nil || rp.OwnerActionRequired == nil || !*rp.OwnerActionRequired {
		return
	}
	if task.Phase == assistantwire.CoreTaskPhaseDone || task.Phase == assistantwire.CoreTaskPhaseCancelled {
		return
	}
	if task.Phase == assistantwire.CoreTaskPhaseNeedsYou && task.Needs != nil {
		return
	}
	task.Phase = assistantwire.CoreTaskPhaseNeedsYou
	task.Wait, task.Idle, task.Working = nil, nil, nil
	kind := assistantwire.CoreTaskNeedsKindDecision
	switch rp.EffectiveState {
	case assistantwire.RolePipelineEffectiveStateFailed, assistantwire.RolePipelineEffectiveStateInterrupted:
		kind = assistantwire.CoreTaskNeedsKindRetry
	}
	task.Needs = &assistantwire.CoreTaskNeeds{Kind: kind, Since: utcTime(rp.UpdatedAt)}
}
