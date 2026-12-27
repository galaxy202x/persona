package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SupervisorResult records what a task's supervisor found at the current stage (task_review's stage), for a stage that
// never started or that was handed to it, and moves the pipeline on under the stage's own contract. by is the supervising
// conversation, as the caller proved it, never as the arguments name it, and still asks that again before each write. The
// answer says where the pipeline is now. A refusal changes nothing. The same result sent again is recorded once.
func SupervisorResult(ctx context.Context, h ManagerHost, todoID, by string, in *assistantwire.RolePipelineStageResult, still func() bool, now time.Time) (string, error) {
	if in == nil {
		return "", errors.New("stage: say which stage, its round, the verdict and what you looked at")
	}
	if !h.On(ctx) {
		return "", ErrOff
	}
	supervisor := assistantwire.RolePipelineSessionID(by)
	for range casAttempts {
		p, err := h.Load(ctx, todoID)
		if err != nil {
			return "", fmt.Errorf("read the collaboration pipeline: %w", err)
		}
		if p == nil {
			return "", ErrNotFound
		}
		if err := supervisorMaySettle(p, in); err != nil {
			if !supervisorRecorded(p, supervisor, in) {
				return "", err
			}
			if p.State == assistantwire.RolePipelinePendingReview && FinalPassed(p) && in.StageIndex == p.Current && in.Round == p.ReworkRounds+1 {
				// The task may not have been put up for its review then. One that waits, is closed or has something of the
				// owner's open since is left as it is, and so is one whose own state has moved on (a conflict).
				if !still() {
					return "", errNotSupervising
				}
				facts := taskFactsOf(h.Delivery(todoID), ctx)
				if facts.ReadFailed {
					return reviewUnconfirmed(ErrTaskFactsUnavailable), nil
				}
				if factsBlockAuto(facts) {
					return "This result was recorded already. It asked for no review now: the task is closed or waiting, or something of the owner's is open on it. " + whereNow(p), nil
				}
				switch err := h.MarkReviewState(ctx, todoID, p, now); {
				case errors.Is(err, ErrConflict):
					return "This result was recorded already. It asked for no review now, because the task changed meanwhile: read the task, and send the same result again if its review is still missing. " + whereNow(p), nil
				case err != nil:
					return reviewUnconfirmed(err), nil
				}
			}
			return "This result was recorded already. " + whereNow(p), nil
		}
		if err := taskAllowsResult(ctx, h, todoID, p, now); err != nil {
			return "", err
		}
		decision, err := decideForSupervisor(p, supervisor, in, now)
		if err != nil {
			return "", err
		}
		if !still() {
			return "", errNotSupervising
		}
		saved, err := h.Save(ctx, p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue // read it again: the stage may have gone on meanwhile
		}
		if err != nil {
			return "", err
		}
		h.Logf("task %s: stage %d settled by its supervisor: %s", todoID, in.StageIndex+1, in.Verdict)
		saved = releaseManagerSeats(ctx, h, todoID, saved, now)
		if err := AdvanceStage(ctx, h, todoID, saved, decision, now); err != nil {
			h.Logf("task %s: follow up the supervisor's stage result: %v", todoID, err)
			if decision.WaitReview {
				return reviewUnconfirmed(err), nil
			}
			if latest, loadErr := h.Load(ctx, todoID); loadErr == nil && latest != nil {
				saved = latest // a start that was refused is on record by now
			}
			return "Your result is recorded, but what follows could not be started: " + err.Error() + ". " + whereNow(saved), nil
		}
		return OutcomeFor(decision, "").Note, nil
	}
	return "", ErrConflict
}

var errNotSupervising = fmt.Errorf("%w: you no longer supervise this task", ErrNotAllowed)

func reviewUnconfirmed(err error) string {
	return "Your result is recorded and the last stage passed, but the task could not be put up for its review: " + err.Error() + ". Send the same result again to retry that."
}

// taskAllowsResult refuses what would leave the next stage unable to start, or start it beside an Agent that still works:
// the owner's open decision or hold comes first, as it does for their own retry.
func taskAllowsResult(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	host := h.Delivery(todoID)
	facts := taskFactsOf(host, ctx)
	switch {
	case facts.ReadFailed:
		return ErrTaskFactsUnavailable
	case taskFactsClosed(facts):
		return fmt.Errorf("%w: the task is closed", ErrNotAllowed)
	case facts.StartFailed:
		return fmt.Errorf("%w: the task itself did not start; start it again first", ErrNotAllowed)
	case facts.DecisionOpen:
		return fmt.Errorf("%w: the owner has an open decision on this task, which comes first", ErrNotAllowed)
	case facts.OwnerHeld:
		return fmt.Errorf("%w: the owner said the last result is not what they asked for; settle that first", ErrNotAllowed)
	case facts.Waiting:
		return fmt.Errorf("%w: the task is waiting for something else; end that wait first", ErrNotAllowed)
	}
	if turn := p.PersonalTurn; turn != nil && turn.ID != "" { // followed until its answer is in, also after a hand-over
		return fmt.Errorf("%w: the stage's personal Agent is still working; its answer ends the stage, or have the owner switch the role", ErrNotAllowed)
	}
	seated := slices.ContainsFunc(p.Stages[p.Current].VerifySeats, func(seat assistantwire.RolePipelineVerifySeat) bool { return seat.SessionID != "" })
	if source, ok := host.(SessionSource); ok && (seated || currentBoundStage(p)) { // one of an earlier round or role too
		sessions, known := source.StageSessions(ctx, p)
		if !known {
			return fmt.Errorf("%w: it cannot be read whether the stage's Agent still works; try again once its computer answers", ErrNotAllowed)
		}
		if HasActiveSession(p, sessions, now) {
			return fmt.Errorf("%w: the stage's Agent is still working; let it report, or stop it first", ErrNotAllowed)
		}
	}
	return nil
}

// decideForSupervisor applies in to p, which supervisorMaySettle let through. The stage's contract decides as it does for an Agent's own receipt; a parallel
// stage is answered as a whole, one receipt for each seat of a fresh round.
func decideForSupervisor(p *assistantwire.RolePipeline, by assistantwire.RolePipelineSessionID, in *assistantwire.RolePipelineStageResult, now time.Time) (assistantwire.RolePipelineDecision, error) {
	reviewed := strings.TrimSpace(in.Reviewed)
	if reviewed == "" {
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: reviewed must say what you looked at (files, commit, checks run); it is kept with the result", ErrInvalid)
	}
	stage := p.Stages[p.Current]
	verdict := in.Verdict
	switch {
	case verdict != assistantwire.RoleVerdictPass && verdict != assistantwire.RoleVerdictChanges:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: verdict must be pass or changes", ErrInvalid)
	case stage.Contract.Verdict && verdict == assistantwire.RoleVerdictChanges && len(cleanRoleFindings(in.Findings)) == 0:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: changes needs findings: what the earlier stage has to fix", ErrInvalid)
	case !stage.Contract.Verdict && verdict == assistantwire.RoleVerdictChanges:
		return assistantwire.RolePipelineDecision{}, fmt.Errorf("%w: stage %d does not review anything; it can only pass", ErrInvalid, p.Current+1)
	case !stage.Contract.Verdict:
		verdict = ""
	}
	p.State = activeStateOf(p)
	clearBlocked(p)
	p.PersonalTurn = nil // one that was not sent
	receipt := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: assistantwire.RoleReceiptDone, Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: verdict,
		Summary: reviewed, Findings: in.Findings, Supervisor: by,
	}
	if !parallelStageOf(p) {
		return Decide(p, receipt, now)
	}
	retainSeats(p, p.Stages[p.Current].VerifySeats)
	EnterParallelStage(p, p.Current)
	var decision assistantwire.RolePipelineDecision
	for _, role := range slices.Clone(stage.ParallelRoles) {
		receipt.SeatRole = role
		var err error
		if decision, err = Decide(p, receipt, now); err != nil {
			return decision, err
		}
	}
	if decision.Rework { // one voice, not each seat's
		p.Reworks[len(p.Reworks)-1].Findings = cleanRoleFindings(in.Findings)
	}
	return decision, nil
}

// supervisorMaySettle refuses a result for another stage or round than the one the pipeline is at, and for a stage an
// Agent has: that Agent's own report counts, unless the pipeline was handed to the supervisor.
func supervisorMaySettle(p *assistantwire.RolePipeline, in *assistantwire.RolePipelineStageResult) error {
	if !p.ArchivedAt.IsZero() || isTerminalState(p) || p.State == assistantwire.RolePipelinePendingReview {
		return fmt.Errorf("%w: no stage is waiting for a result. %s", ErrNotAllowed, whereNow(p))
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return ErrInvalid
	}
	if in.StageIndex != p.Current || in.Round != p.ReworkRounds+1 {
		return fmt.Errorf("%w: the pipeline is not at stage_index %d, round %d. %s", ErrNotAllowed, in.StageIndex, in.Round, whereNow(p))
	}
	if p.Delivery != nil {
		return fmt.Errorf("%w: an Agent is being started on this stage right now. %s", ErrConflict, whereNow(p))
	}
	if handoffClaimed(p) || stageNotStarted(p) {
		return nil
	}
	return fmt.Errorf("%w: stage %d is %s's, and only that Agent reports it. Ask it, or have the owner hand the pipeline to you", ErrNotAllowed, p.Current+1, p.Stages[p.Current].Role)
}

// stageNotStarted reports that the current stage is blocked because it could not be started: no Agent ever had it in this
// round. A parallel stage counts when none of its seats got an Agent. One that started and was not taken may still work,
// whatever became of later starts.
func stageNotStarted(p *assistantwire.RolePipeline) bool {
	if p.State != assistantwire.RolePipelineNeedsUser || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	if parallelStageOf(p) {
		return !slices.ContainsFunc(p.Stages[p.Current].VerifySeats, func(seat assistantwire.RolePipelineVerifySeat) bool {
			return seat.State != assistantwire.RolePipelineSeatStateFailed || seat.SessionID != ""
		})
	}
	if len(p.Attempts) == 0 {
		return false
	}
	last := p.Attempts[len(p.Attempts)-1]
	if last.StageIndex != p.Current || last.Kind != assistantwire.RoleReceiptBlocked || !last.At.Equal(p.BlockedAt) {
		return false
	}
	if slices.ContainsFunc(p.Attempts, func(a assistantwire.RolePipelineAttempt) bool {
		return a.NotStarted == assistantwire.RolePipelineAgentNotTaken && a.StageIndex == p.Current && a.Round == p.ReworkRounds+1
	}) {
		return false
	}
	switch last.NotStarted {
	case "":
	case assistantwire.RolePipelineNoReadonlyAgent, assistantwire.RolePipelineStartRefused:
		return !boundThisRound(p)
	default:
		return false
	}
	// A document from before the reason was kept: past the first stage, an Agent that may report is one that is bound. A
	// personal Agent never is, and signs its own attempts.
	_, everBound := StageSessionFor(p, p.Current)
	return !everBound && p.Current > 0 && len(p.StageSessions) > 0 && last.PersonalSession == "" && p.Stages[p.Current].PersonalAgent == nil
}

// stageEnteredAt is when the pipeline entered its current stage, round or role swap.
func stageEnteredAt(p *assistantwire.RolePipeline) time.Time {
	came := p.CreatedAt
	later := func(at time.Time) {
		if at.After(came) {
			came = at
		}
	}
	for _, a := range p.Attempts {
		// The stage's own result of this round, a review out of rework rounds, keeps the pipeline here.
		if a.Accepted && (a.StageIndex != p.Current || a.Round != p.ReworkRounds+1) {
			later(a.At)
		}
	}
	for _, r := range p.Reworks {
		if r.ToStage == p.Current {
			later(r.At)
		}
	}
	for _, swap := range p.HotSwaps {
		if swap.StageIndex == p.Current {
			later(swap.At)
		}
	}
	return came
}

// boundThisRound reports whether an Agent was bound to the current stage since the pipeline came to it in this round, or
// since its role was switched.
func boundThisRound(p *assistantwire.RolePipeline) bool {
	session, bound := StageSessionFor(p, p.Current)
	if !bound {
		return false
	}
	return !session.At.Before(stageEnteredAt(p))
}

// supervisorRecorded finds in among the results this supervisor handed in before.
func supervisorRecorded(p *assistantwire.RolePipeline, by assistantwire.RolePipelineSessionID, in *assistantwire.RolePipelineStageResult) bool {
	return by != "" && slices.ContainsFunc(p.Attempts, func(a assistantwire.RolePipelineAttempt) bool {
		return a.Accepted && a.Supervisor == by && a.StageIndex == in.StageIndex && a.Round == in.Round &&
			(a.Verdict == in.Verdict || a.Verdict == "") && a.Head == strings.ToLower(strings.TrimSpace(in.Head)) &&
			a.ArtifactRef == strings.TrimSpace(in.ArtifactRef) && a.Summary == strings.TrimSpace(in.Reviewed) &&
			slices.Equal(a.Findings, cleanRoleFindings(in.Findings))
	})
}

// whereNow tells a supervisor what to name in its next result.
func whereNow(p *assistantwire.RolePipeline) string {
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return fmt.Sprintf("The pipeline is %s.", p.State)
	}
	return fmt.Sprintf("The pipeline is %s at stage %d/%d (%s): stage_index %d, round %d.", p.State, p.Current+1, len(p.Stages),
		p.Stages[p.Current].Role, p.Current, p.ReworkRounds+1)
}

// reviewHead is the commit a review of stage has to name; empty for a stage that makes one.
func reviewHead(p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage) string {
	if !stage.Contract.Verdict {
		return ""
	}
	return LastProducedHead(p)
}
