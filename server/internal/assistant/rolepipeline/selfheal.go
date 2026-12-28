package rolepipeline

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// ReceiptNudgeMax bounds the automatic reminders for one stage round that stopped without a receipt.
	ReceiptNudgeMax = 2
	// ReceiptNudgeDelay is the quiet period between reminders before the next observation is due.
	ReceiptNudgeDelay = 2 * time.Minute
	// receiptNudgeAttemptsMax bounds send attempts for one reminder, including retries of an unconfirmed send.
	receiptNudgeAttemptsMax = 3
	// Only the delay is capped for a reminder held before the device call.
	receiptNudgeCheckBackoffMax = 3
)

// SessionSource lists the live sessions of the task bound to a pipeline, for observing whether its stage stopped.
// known is false when the task or its machine session list could not be read; an unknown observation never changes
// reminder state.
type SessionSource interface {
	StageSessions(ctx context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool)
}

// LanguageSource returns the caller's locale for agent-facing reminders.
type LanguageSource interface {
	Lang(ctx context.Context) string
}

// TaskFactSource supplies the live task-side facts for a pipeline so self-heal never acts on a terminal task, an
// external wait or a real open owner decision.
type TaskFactSource interface {
	TaskFactsFor(ctx context.Context) TaskFacts
}

type receiptNudgeAction struct{ send, escalate bool }

var (
	receiptNudgeNone     = receiptNudgeAction{}
	receiptNudgeSend     = receiptNudgeAction{send: true}
	receiptNudgeEscalate = receiptNudgeAction{escalate: true}
)

func taskFactsOf(h any, ctx context.Context) TaskFacts {
	if src, ok := h.(TaskFactSource); ok {
		return src.TaskFactsFor(ctx)
	}
	return TaskFacts{}
}

func factsBlockAuto(f TaskFacts) bool {
	return f.ReadFailed || f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed || f.StartFailed ||
		f.Waiting || f.DecisionOpen || f.OwnerHeld
}

// factsBlockReminder reports whether task facts keep the manager from asking for a missing receipt or a result: also
// while the owner checks work the supervisor accepted. That check is no reason to hold back a handoff (factsBlockAuto),
// since the owner's own feedback goes out through one while the check is still open.
func factsBlockReminder(f TaskFacts) bool { return factsBlockAuto(f) || f.UserCheck }

// Reserve a stable key without spending the send budget. A restart can
// resume a prepared reminder even if its first observation was deferred.
func planReceiptNudge(p *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession, now time.Time) (receiptNudgeAction, bool) {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return receiptNudgeNone, false
	}
	n := currentNudge(p)
	if n == nil || n.MachineID != "" && n.MachineID != ss.MachineID || n.SessionID != "" && n.SessionID != ss.SessionID {
		n = &assistantwire.RolePipelineReceiptNudge{
			StageIndex: p.Current, Round: p.ReworkRounds + 1, MachineID: ss.MachineID, SessionID: ss.SessionID,
			Max: ReceiptNudgeMax,
		}
		p.ReceiptNudge = n
	}
	if n.Escalated || pendingAutomaticNudge(p) || now.Before(n.NextAt) {
		return receiptNudgeNone, false
	}
	if n.Max <= 0 {
		n.Max = ReceiptNudgeMax
	}
	reserved := n.LastKey != "" && n.SentAt.IsZero()
	if reserved && (n.Delivery == proto.SessionDeliveryRejected || n.Attempts >= receiptNudgeAttemptsMax) ||
		!reserved && n.Count >= n.Max {
		escalateNudge(p, n, now)
		return receiptNudgeEscalate, true
	}
	if !reserved {
		n.LastKey = string(proto.NewStartIdempotencyKey(now))
		n.Attempts, n.DeferredChecks, n.RetryUnseen = 0, 0, false
		n.LastAt, n.SentAt = time.Time{}, time.Time{}
	}
	n.Delivery = proto.SessionDeliveryPrepared
	n.NextAt = now.Add(ReceiptNudgeDelay)
	p.UpdatedAt = now
	return receiptNudgeSend, true
}

func escalateNudge(p *assistantwire.RolePipeline, n *assistantwire.RolePipelineReceiptNudge, now time.Time) {
	if p.State != assistantwire.RolePipelineNeedsUser {
		n.PriorState = p.State
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	}
	n.Escalated, n.EscalatedAt = true, now
	p.UpdatedAt = now
}

// ResetReceiptNudge clears reminder progress for the current stage round.
func ResetReceiptNudge(p *assistantwire.RolePipeline) bool {
	if p == nil || p.ReceiptNudge == nil {
		return false
	}
	p.ReceiptNudge = nil
	return true
}

// ReceiptNudgeMessage renders the reminder prompt for the current stage round.
func ReceiptNudgeMessage(p *assistantwire.RolePipeline, n *assistantwire.RolePipelineReceiptNudge, lang string) string {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return ""
	}
	stage := p.Stages[p.Current]
	contract := stage.Contract
	summary := contract.Summary || !contract.Commit && !contract.Artifact && !contract.Verdict
	return prompts.RenderRoleReceiptNudge(prompts.RoleReceiptNudgePrompt{
		Language: answerlang.Of(lang), Index: p.Current + 1, Total: len(p.Stages), Role: string(stage.Role), Kind: string(stage.Kind),
		Attempt: n.Count, Max: n.Max, Commit: contract.Commit, Artifact: contract.Artifact, Verdict: contract.Verdict, Summary: summary,
	})
}

func nudgeTargetMatches(cur, expected *assistantwire.RolePipeline) bool {
	if currentNudge(cur) == nil || currentNudge(expected) == nil || cur.TodoID != expected.TodoID {
		return false
	}
	if !cur.CreatedAt.Equal(expected.CreatedAt) || cur.Current != expected.Current || cur.ReworkRounds != expected.ReworkRounds {
		return false
	}
	if cur.ReceiptNudge.LastKey == "" || cur.ReceiptNudge.LastKey != expected.ReceiptNudge.LastKey || cur.ReceiptNudge.Escalated {
		return false
	}
	if !cur.ReceiptNudge.SentAt.IsZero() || !expected.ReceiptNudge.SentAt.IsZero() {
		return false
	}
	if cur.ReceiptNudge.Count != expected.ReceiptNudge.Count || cur.ReceiptNudge.Attempts != expected.ReceiptNudge.Attempts ||
		cur.ReceiptNudge.Delivery != expected.ReceiptNudge.Delivery || cur.ReceiptNudge.RetryUnseen != expected.ReceiptNudge.RetryUnseen ||
		cur.ReceiptNudge.Dispatching != expected.ReceiptNudge.Dispatching || cur.ReceiptNudge.DeferredChecks != expected.ReceiptNudge.DeferredChecks ||
		!cur.ReceiptNudge.NextAt.Equal(expected.ReceiptNudge.NextAt) || !cur.ReceiptNudge.LastAt.Equal(expected.ReceiptNudge.LastAt) {
		return false
	}
	curSS, curOK := StageSessionFor(cur, cur.Current)
	expSS, expOK := StageSessionFor(expected, expected.Current)
	if !curOK || !expOK || curSS.MachineID == "" || curSS.SessionID == "" ||
		curSS.MachineID != expSS.MachineID || curSS.SessionID != expSS.SessionID {
		return false
	}
	if cur.ReceiptNudge.MachineID != "" && cur.ReceiptNudge.MachineID != curSS.MachineID ||
		cur.ReceiptNudge.SessionID != "" && cur.ReceiptNudge.SessionID != curSS.SessionID {
		return false
	}
	return true
}

func nudgeSendable(p *assistantwire.RolePipeline) bool {
	return p != nil && p.Delivery == nil && p.ArchivedAt.IsZero() && !p.HandedOffToSupervisor && !pendingManualNudge(p) &&
		(p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

// SendReceiptNudge delivers the persisted reminder key to the stage's bound session and records the confirmed send.
func SendReceiptNudge(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, lang string, now time.Time) error {
	if !h.On(ctx) || currentNudge(p) == nil || p.ReceiptNudge.LastKey == "" || p.ReceiptNudge.Delivery != proto.SessionDeliveryPrepared {
		return ErrConflict
	}
	source, ok := h.(SessionSource)
	if !ok {
		return ErrConflict
	}
	claim, err := claimAutomaticNudge(ctx, h, p, now)
	if err != nil {
		return err
	}
	deferAttempt := func(cause error, notSent bool) error {
		next := Clone(claim)
		n := next.ReceiptNudge
		// A local failure on re-entry proves nothing about the earlier call.
		n.Dispatching = p.ReceiptNudge.Dispatching
		if notSent && !n.Dispatching {
			n.Delivery = proto.SessionDeliveryNotSent
		}
		n.DeferredChecks = min(n.DeferredChecks+1, receiptNudgeCheckBackoffMax)
		n.NextAt = now.Add(ReceiptNudgeDelay * time.Duration(n.DeferredChecks))
		if err := cancelReminderClaim(ctx, h, next, now); err != nil {
			return err
		}
		return cause
	}
	if !checkAutomaticNudge(ctx, h, source, claim, now) {
		return deferAttempt(ErrConflict, false)
	}
	ss, _ := StageSessionFor(claim, claim.Current)
	attempt := *claim.ReceiptNudge
	spendReminderAttempt(&attempt, now)
	status, sendErr := sendReceiptReminder(ctx, h, claim, ss, &attempt, lang, attempt.RetryUnseen)
	if status == proto.SessionDeliveryNotSent {
		return deferAttempt(reminderOutcome(status, sendErr, lang), true)
	}
	if _, err := recordAutomaticNudge(context.WithoutCancel(ctx), h, claim, now, status, false); err != nil {
		return err
	}
	return reminderOutcome(status, sendErr, lang)
}

// SelfHealReceiptMissing observes the bound stage session and advances the bounded reminder/escalation loop for a
// single stage that stopped normally without delivering its receipt. It is idempotent and safe to call from the
// periodic sweep and from timers.
func SelfHealReceiptMissing(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, now time.Time) error {
	if p == nil || !h.On(ctx) {
		return nil
	}
	if n := currentNudge(p); n != nil && now.Before(n.NextAt) {
		return nil
	}
	if automaticNudgeNeedsProbe(p) {
		if retry, err := reconcileAutomaticNudge(ctx, h, p, now); err != nil || !retry {
			return err
		}
	}
	if !NeedsReceiptWatch(p) {
		return nil
	}
	if factsBlockReminder(taskFactsOf(h, ctx)) {
		return nil
	}
	source, ok := h.(SessionSource)
	if !ok {
		return nil
	}
	sessions, known := source.StageSessions(ctx, p)
	if !known {
		return nil
	}
	if ObserveSessions(p, sessions, now) != assistantwire.RolePipelineEffectiveStateReceiptMissing {
		return nil
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || ss.SessionID == "" || ss.MachineID == "" {
		return nil
	}
	var action receiptNudgeAction
	var planned *assistantwire.RolePipeline
	saved, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(cur *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, expected, at)
		}, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			// Reset every attempt's plan: a CAS loser whose retry finds nothing left to do must never reuse an
			// earlier attempt's action.
			action, planned = receiptNudgeNone, nil
			if !sameHealTarget(cur, p, ss) || factsBlockReminder(taskFactsOf(h, ctx)) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			a, changed := planReceiptNudge(cur, ss, now)
			if !changed || a == receiptNudgeNone {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			action = a
			planned = Clone(cur)
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	if err != nil || saved == nil || action == receiptNudgeNone || planned == nil {
		if err != nil && saved != nil {
			return err
		}
		return nil
	}
	if !nudgePlanMatches(saved, planned) {
		// Another writer changed the reminder between the CAS and the send; drop this observation.
		return nil
	}
	if action == receiptNudgeSend {
		lang := ""
		if l, ok := h.(LanguageSource); ok {
			lang = l.Lang(ctx)
		}
		if sendErr := SendReceiptNudge(ctx, h, saved, lang, now); sendErr != nil && !errors.Is(sendErr, ErrConflict) {
			if log, ok := h.(interface{ Logf(string, ...any) }); ok {
				log.Logf("task %s: stage %d receipt reminder: %v", saved.TodoID, saved.Current+1, sendErr)
			}
		}
		if cur, err := h.Load(ctx); err == nil && cur != nil {
			saved = cur
		}
	}
	ScheduleReceiptNudge(ctx, h, saved)
	return nil
}

// nudgePlanMatches verifies the saved document is still the exact reminder plan this call committed: same document,
// stage, round and reminder key, no recorded send, and the planned count/attempt state.
func nudgePlanMatches(saved, planned *assistantwire.RolePipeline) bool {
	if saved == nil || planned == nil || saved.ReceiptNudge == nil || planned.ReceiptNudge == nil {
		return false
	}
	if !saved.CreatedAt.Equal(planned.CreatedAt) || saved.Current != planned.Current ||
		saved.ReworkRounds != planned.ReworkRounds || saved.State != planned.State {
		return false
	}
	if !saved.ReceiptNudge.SentAt.IsZero() || saved.ReceiptNudge.LastKey != planned.ReceiptNudge.LastKey ||
		saved.ReceiptNudge.Escalated != planned.ReceiptNudge.Escalated ||
		saved.ReceiptNudge.Count != planned.ReceiptNudge.Count || saved.ReceiptNudge.Attempts != planned.ReceiptNudge.Attempts {
		return false
	}
	return true
}

// sameHealTarget verifies the loaded document still names the same todo, document, stage, round and bound session as
// the observation, so an old observation or timer can never touch a later stage or another document.
func sameHealTarget(cur, observed *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession) bool {
	if !NeedsReceiptWatch(cur) || !cur.CreatedAt.Equal(observed.CreatedAt) || string(cur.TodoID) != string(observed.TodoID) ||
		cur.Current != observed.Current || cur.ReworkRounds != observed.ReworkRounds {
		return false
	}
	curSS, ok := StageSessionFor(cur, cur.Current)
	if !ok || curSS.MachineID != ss.MachineID || curSS.SessionID != ss.SessionID || curSS.SessionID == "" || curSS.MachineID == "" {
		return false
	}
	if expSS, ok := StageSessionFor(observed, observed.Current); !ok || expSS.MachineID != ss.MachineID || expSS.SessionID != ss.SessionID {
		return false
	}
	if n := currentNudge(cur); n != nil && (n.MachineID != "" && n.MachineID != ss.MachineID ||
		n.SessionID != "" && n.SessionID != ss.SessionID) {
		return false
	}
	return true
}

type receiptTimerTarget struct {
	todoID    string
	createdAt time.Time
	stage     int
	round     int
	machine   string
	session   string
	lastKey   string
}

func receiptTimerMatches(cur *assistantwire.RolePipeline, t receiptTimerTarget) bool {
	if (!NeedsReceiptWatch(cur) && !automaticNudgeNeedsProbe(cur)) || string(cur.TodoID) != t.todoID || !cur.CreatedAt.Equal(t.createdAt) ||
		cur.Current != t.stage || cur.ReworkRounds+1 != t.round {
		return false
	}
	ss, ok := StageSessionFor(cur, cur.Current)
	if !ok || string(ss.MachineID) != t.machine || string(ss.SessionID) != t.session {
		return false
	}
	n := currentNudge(cur)
	return nudgeScheduled(n) && n.LastKey == t.lastKey
}

// ScheduleReceiptNudge arms a timer for the next missing-receipt reminder deadline of p. The timer carries the exact
// document, stage, round, session and reminder key it was armed for and does nothing if any of them changed.
func ScheduleReceiptNudge(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline) {
	if p == nil || !h.On(ctx) {
		return
	}
	if _, ok := h.(SessionSource); !ok {
		return
	}
	deadline, ok := nextReceiptNudgeAt(p, time.Now())
	if !ok {
		return
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || ss.SessionID == "" || p.ReceiptNudge == nil {
		return
	}
	target := receiptTimerTarget{todoID: string(p.TodoID), createdAt: p.CreatedAt, stage: p.Current,
		round: p.ReworkRounds + 1, machine: string(ss.MachineID), session: string(ss.SessionID), lastKey: p.ReceiptNudge.LastKey}
	wait := time.Until(deadline)
	if wait < 0 {
		wait = 0
	}
	time.AfterFunc(wait, func() {
		runCtx := context.Background()
		if !h.On(runCtx) {
			return
		}
		cur, err := h.Load(runCtx)
		if err != nil || cur == nil || !receiptTimerMatches(cur, target) {
			return
		}
		if err := SelfHealReceiptMissing(runCtx, h, cur, time.Now()); err != nil {
			if log, ok := h.(interface{ Logf(string, ...any) }); ok {
				log.Logf("task %s: receipt self-heal: %v", target.todoID, err)
			}
		}
	})
}

func stageActiveState(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p != nil && len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].ToStage == p.Current && p.ReworkRounds > 0 {
		return assistantwire.RolePipelineStateRework
	}
	return assistantwire.RolePipelineRunning
}
