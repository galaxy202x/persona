package rolepipeline

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// autoHandOverPrefix marks a hand-over the manager makes by itself, in the keys of its operation: the effect key names
	// the stage, the round and the supervisor, so that the message to one supervisor is one message however often it is
	// tried; the operation's own key adds which try it is.
	autoHandOverPrefix = "not-started:"
	// autoHandOverWaitMost caps the wait before a supervisor that did not take the message is tried again.
	autoHandOverWaitMost = 5 * time.Minute
)

func autoHandOverStage(p *assistantwire.RolePipeline) string {
	return fmt.Sprintf("%s%d:%d:", autoHandOverPrefix, p.Current, p.ReworkRounds+1)
}

func autoHandOverOp(op *assistantwire.RolePipelineRecoveryOp) bool {
	return op != nil && op.Action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor && strings.HasPrefix(op.Key, autoHandOverPrefix)
}

// handedOverByManager reports that p's hand-over in force is one of handOverNotStarted.
func handedOverByManager(p *assistantwire.RolePipeline) bool {
	return p.HandedOffToSupervisor && autoHandOverOp(currentSupervisorHandoff(p))
}

// mayHandOver reports a stage that no Agent could start, also when the manager handed it over already: whom the task has
// for a supervisor may have changed since. It tells by the document alone.
func mayHandOver(p *assistantwire.RolePipeline) bool {
	if p == nil || !p.ArchivedAt.IsZero() || p.Delivery != nil || isTerminalState(p) || hasPendingRecovery(p) || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	if p.HandedOffToSupervisor {
		return handedOverByManager(p) && strings.HasPrefix(currentSupervisorHandoff(p).Key, autoHandOverStage(p))
	}
	if last := len(p.Attempts) - 1; (last < 0 || p.Attempts[last].NotStarted == "") && !p.Stages[p.Current].ReadOnly {
		// A document from before the reason was kept. A writing Agent that started and failed its check left the same.
		return false
	}
	return stageNotStarted(p)
}

// handOvers counts what the manager did for the current stage in this round: to is how often it named supervisor, and
// made says that a hand-over to anybody was not given up, so whoever took the stage back since knows of it. One the owner
// made themselves counts for that too, whatever became of its message.
func handOvers(p *assistantwire.RolePipeline, supervisor string) (made bool, to int) {
	count := func(key string, stale bool) {
		rest, ours := strings.CutPrefix(key, autoHandOverStage(p))
		if !ours {
			return
		}
		if _, whom, _ := strings.Cut(rest, ":"); whom == supervisor {
			to++
		}
		made = made || !stale
	}
	for _, op := range p.RecoveryOps {
		count(op.Key, op.Stale)
		made = made || op.Action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor && !autoHandOverOp(&op) && op.StageIndex == p.Current && op.ReworkRounds == p.ReworkRounds
	}
	for key, receipt := range p.RecoveryReceipts { // older ones
		count(key, receipt.Stale)
	}
	return made, to
}

// handOverNotStarted hands a stage that no Agent could start to the task's supervisor, as the owner can: the same
// operation, so it is claimed once, tried again after a restart and taken back by the owner's own retry. When that is
// refused too, the stage stays with the owner, who knows of it. The hand-over holds for the supervisor the task has:
// another one is told in turn, and with none that can be told the stage waits for the owner again. It leaves alone a task
// that cannot be read, is closed, waits, has the owner's decision or hold open, or is with the owner for their check
// after the supervisor accepted it; a later pass looks again.
func handOverNotStarted(ctx context.Context, host RecoverHost, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	supervisor := host.Supervisor(ctx, todoID)
	made, to := handOvers(p, supervisor)
	if p.HandedOffToSupervisor {
		if supervisor == p.Supervisor && !currentSupervisorHandoff(p).Stale {
			return nil
		}
	} else if supervisor == "" || made {
		return nil
	}
	facts := host.TaskFacts(ctx, todoID)
	if factsBlockReminder(facts) {
		return nil
	}
	if supervisor == "" {
		return takeBackHandOver(ctx, host, p, now)
	}
	if facts.SupervisorSession != supervisor {
		return nil
	}
	_, _, err := Recover(ctx, host, todoID, assistantwire.RolePipelineRecoverRequest{
		Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: fmt.Sprintf("%s%d:%s", autoHandOverStage(p), to+1, supervisor),
		ExpectedRevision: p.Revision}, now)
	return err
}

// takeBackHandOver puts a stage the manager handed over back to waiting for the owner, as it was: nobody has it any more.
// What was handed over does not count, so a supervisor the task gets later is told.
func takeBackHandOver(ctx context.Context, host RecoverHost, p *assistantwire.RolePipeline, now time.Time) error {
	next, stage := Clone(p), autoHandOverStage(p)
	endHandoff(next)
	next.State = assistantwire.RolePipelineNeedsUser
	for i := range next.RecoveryOps {
		if op := &next.RecoveryOps[i]; strings.HasPrefix(op.Key, stage) {
			op.Pending, op.Stale = false, true
		}
	}
	for key, receipt := range next.RecoveryReceipts {
		if strings.HasPrefix(key, stage) {
			receipt.Stale = true
			next.RecoveryReceipts[key] = receipt
		}
	}
	next.UpdatedAt = now
	_, err := host.Save(ctx, next, p.Revision, now)
	return err
}

// autoHandOverEffect is the effect key of a hand-over with key: the same for every try to tell one supervisor.
func autoHandOverEffect(p *assistantwire.RolePipeline, key string) string {
	rest, ours := strings.CutPrefix(key, autoHandOverStage(p))
	if _, to, ok := strings.Cut(rest, ":"); ours && ok {
		return autoHandOverStage(p) + to
	}
	return ""
}

// firstTried is when the message of op may first have been sent: an earlier try, given up when the owner took the stage
// back, can have arrived, and is looked for from then on.
func firstTried(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) time.Time {
	at := op.At
	for _, earlier := range p.RecoveryOps {
		if earlier.EffectKey == op.EffectKey && earlier.DocCreatedAt.Equal(op.DocCreatedAt) && earlier.At.Before(at) {
			at = earlier.At
		}
	}
	return at
}

// deferHandOver spaces the tries to reach a supervisor that did not take the message.
func deferHandOver(op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
	op.NudgeAttempts++
	op.NudgeRetryAt = now.Add(min(30*time.Second<<min(op.NudgeAttempts, 10), autoHandOverWaitMost))
}

// notStartedWhy is what kept the stage the manager handed over from starting.
func notStartedWhy(p *assistantwire.RolePipeline) string {
	why := ""
	if n := len(p.Attempts); n > 0 {
		why = p.Attempts[n-1].Summary
	}
	return textfmt.Clip(textfmt.OneLine(why), 500)
}
