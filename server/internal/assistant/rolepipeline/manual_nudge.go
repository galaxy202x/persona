package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A pending manual reminder owns its message key. Automatic timers must
// not replace it while the device might still accept the same message.
func pendingManualNudge(p *assistantwire.RolePipeline) bool {
	for _, op := range p.RecoveryOps {
		if op.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt && op.Pending && !op.Stale && op.DeliveredAt.IsZero() {
			return true
		}
	}
	return false
}

func manualNudgeStage(p *assistantwire.RolePipeline) bool {
	if !currentBoundStage(p) || p.Delivery != nil || p.HandedOffToSupervisor || !p.ArchivedAt.IsZero() || parallelStageOf(p) || needsStageHandoff(p) {
		return false
	}
	if p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework {
		return true
	}
	n := currentNudge(p)
	ss, _ := StageSessionFor(p, p.Current)
	return p.State == assistantwire.RolePipelineNeedsUser && n != nil && n.Escalated &&
		(n.MachineID == "" || n.MachineID == ss.MachineID) && (n.SessionID == "" || n.SessionID == ss.SessionID)
}

func manualNudgeState(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p.State != assistantwire.RolePipelineNeedsUser {
		return p.State
	}
	if n := currentNudge(p); n != nil && (n.PriorState == assistantwire.RolePipelineRunning || n.PriorState == assistantwire.RolePipelineStateRework) {
		return n.PriorState
	}
	return activeStateOf(p)
}

func (facts *taskFacts) observeReceipt(p *assistantwire.RolePipeline, sessions []proto.Session, now time.Time) {
	facts.ReceiptMissing, facts.receiptUnknown = false, false
	if !manualNudgeStage(p) {
		return
	}
	// An escalation is still a block until the device acknowledges a
	// reminder. Only the observation sees the prior active state.
	active := *p
	active.State = manualNudgeState(p)
	facts.receiptUnknown = len(matchedStageSessions(&active, sessions)) == 0
	facts.ReceiptMissing = ObserveSessions(&active, sessions, now) == assistantwire.RolePipelineEffectiveStateReceiptMissing
}

func manualNudgeAllowed(p *assistantwire.RolePipeline, facts TaskFacts) bool {
	return manualNudgeStage(p) && !pendingAutomaticNudge(p) && !factsBlockReminder(facts) && !facts.SessionActive && facts.ReceiptMissing
}

func manualNudgeAwaitingReceipt(op *assistantwire.RolePipelineRecoveryOp) bool {
	return op.NudgeDelivery.AwaitingReceipt() || op.NudgeDelivery == "" && op.NudgeSubmitted
}

func manualNudgeExhausted(op *assistantwire.RolePipelineRecoveryOp) bool {
	return op.NudgeDelivery == proto.SessionDeliveryRejected ||
		!op.NudgeDispatching && !manualNudgeAwaitingReceipt(op) && (op.NudgeChecks >= receiptNudgeAttemptsMax || op.NudgeAttempts >= receiptNudgeAttemptsMax)
}

// Retire a manual owner and atomically hand back terminal outcomes or guarded-retry
// evidence (RetryUnseen and charged attempts) to the matching automatic reservation.
func retireManualNudge(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
	op.Pending, op.Stale = false, true
	op.ClaimedAt, op.ClaimUntil, op.NudgeRetryAt = time.Time{}, time.Time{}, time.Time{}
	if op.NudgeDispatching || manualNudgeAwaitingReceipt(op) {
		return
	}
	prior := interruptedAutomaticNudge(p)
	if prior == nil || prior.LastKey != op.EffectKey {
		return
	}
	terminal := op.NudgeDelivery == proto.SessionDeliveryRejected ||
		op.NudgeDelivery == proto.SessionDeliveryNotSent && op.NudgeAttempts >= receiptNudgeAttemptsMax
	progressed := op.NudgeRetryUnseen || op.NudgeAttempts > prior.Attempts
	if !terminal && !progressed {
		return
	}
	n := *prior
	if n.Max <= 0 {
		n.Max = ReceiptNudgeMax
	}
	if n.Attempts == 0 && op.NudgeAttempts > 0 {
		n.Count++
	}
	n.Attempts = max(n.Attempts, op.NudgeAttempts)
	n.RetryUnseen = n.RetryUnseen || op.NudgeRetryUnseen
	n.Dispatching = false
	n.Delivery = op.NudgeDelivery
	n.LastAt, n.NextAt = now, now
	p.ReceiptNudge = &n
}

// Charge observations against their own backoff. Once the reminder may be
// inside the device, an unavailable echo never exhausts the send budget.
func prepareManualNudge(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp, readFacts func() TaskFacts, now time.Time) error {
	op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
	if recoveryTargetMatches(p, *op) {
		if manualNudgeExhausted(op) {
			retireManualNudge(p, op, now)
			return errRecoveryStale
		}
		if op.NudgeDispatching || manualNudgeAwaitingReceipt(op) {
			op.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(max(1, op.NudgeAttempts)))
			return nil
		}
		facts := readFacts()
		op.NudgeChecks++
		op.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(op.NudgeChecks))
		if manualNudgeAllowed(p, facts) {
			return nil
		}
		if (facts.ReadFailed || facts.receiptUnknown && !factsBlockReminder(facts)) && op.NudgeChecks < receiptNudgeAttemptsMax {
			return ErrTaskFactsUnavailable
		}
	}
	retireManualNudge(p, op, now)
	return errRecoveryStale
}

func manualNudgeClaim(p *assistantwire.RolePipeline, expected assistantwire.RolePipelineRecoveryOp, now time.Time) *assistantwire.RolePipelineRecoveryOp {
	idx := recoveryOpIndex(p, expected)
	if idx < 0 || !recoveryTargetMatches(p, expected) {
		return nil
	}
	op := &p.RecoveryOps[idx]
	if !op.Pending || op.Stale || !op.DeliveredAt.IsZero() || op.ClaimedAt.IsZero() ||
		!op.ClaimedAt.Equal(expected.ClaimedAt) || !now.Before(op.ClaimUntil) || op.NudgeAttempts != expected.NudgeAttempts ||
		op.NudgeDispatching != expected.NudgeDispatching || op.NudgeDelivery != expected.NudgeDelivery ||
		op.NudgeRetryUnseen != expected.NudgeRetryUnseen {
		return nil
	}
	return op
}

// A manual takeover is still the same reminder only while the dispatch
// belongs to this stage round and its original worker.
func interruptedAutomaticNudge(p *assistantwire.RolePipeline) *assistantwire.RolePipelineReceiptNudge {
	n := currentNudge(p)
	if n == nil || !n.Dispatching || n.LastKey == "" || !n.SentAt.IsZero() || n.Escalated {
		return nil
	}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok || n.MachineID != "" && n.MachineID != ss.MachineID || n.SessionID != "" && n.SessionID != ss.SessionID {
		return nil
	}
	return n
}

func manualReminder(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp, now time.Time) *assistantwire.RolePipelineReceiptNudge {
	n := &assistantwire.RolePipelineReceiptNudge{
		StageIndex: op.StageIndex, Round: op.ReworkRounds + 1, MachineID: op.MachineID, SessionID: op.SessionID,
		Count: 1, Max: ReceiptNudgeMax, Attempts: op.NudgeAttempts, LastKey: op.EffectKey,
		LastAt: now, NextAt: now.Add(ReceiptNudgeDelay),
	}
	if prior := interruptedAutomaticNudge(p); prior != nil && prior.LastKey == op.EffectKey {
		// Compute the same ordinal as the automatic sender, including a
		// retry of an already counted key. The original stays unmodified
		// until confirmation, even if a queued write survives a restart.
		attempt := *prior
		spendReminderAttempt(&attempt, now)
		n.Count, n.Attempts = attempt.Count, max(attempt.Attempts, op.NudgeAttempts)
		if prior.Max > 0 {
			n.Max = prior.Max
		}
	}
	return n
}

func confirmManualNudge(p *assistantwire.RolePipeline, expected assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	op := manualNudgeClaim(p, expected, now)
	if op == nil {
		return errRecoveryStale
	}
	chargeManualAttempt(op)
	op.NudgeSubmitted, op.NudgeDelivery = true, proto.SessionDeliveryDelivered
	op.DeliveredAt, op.DeliveredSession, op.NudgeRetryAt = now, op.SessionID, time.Time{}
	if manualNudgeStage(p) && !p.BlockedAt.After(op.At) {
		p.State = manualNudgeState(p)
	}
	p.ReceiptNudge = manualReminder(p, *op, now)
	p.ReceiptNudge.Delivery = proto.SessionDeliveryDelivered
	p.ReceiptNudge.SentAt, p.UpdatedAt = now, now
	return nil
}

func chargeManualAttempt(op *assistantwire.RolePipelineRecoveryOp) {
	if op.NudgeDispatching {
		op.NudgeAttempts++
		op.NudgeDispatching = false
	}
}

func sendManualReceiptNudge(ctx context.Context, h DeliveryHost, op assistantwire.RolePipelineRecoveryOp, lang string, now time.Time) error {
	p, err := h.Load(ctx)
	if err != nil {
		return err
	}
	claim := manualNudgeClaim(p, op, now)
	if !h.On(ctx) || ctx.Err() != nil {
		return ErrConflict
	}
	if claim == nil {
		return errRecoveryStale
	}
	if op.NudgeDispatching && dispatchConfirmed(ctx, h, manualReminder(p, op, now)) {
		return recordManualNudge(context.WithoutCancel(ctx), h, op, now, proto.SessionDeliveryDelivered)
	}
	retryUnseen := op.NudgeRetryUnseen
	if manualNudgeAwaitingReceipt(&op) {
		state := op.NudgeDelivery
		if state == "" {
			// Legacy submissions could include an accepted queue entry.
			state = proto.SessionDeliveryQueued
		}
		status, err := probeReceiptReminder(ctx, h, manualReminder(p, op, now), state)
		if err != nil {
			return err
		}
		switch status {
		case proto.SessionDeliveryDelivered:
			return recordManualNudge(ctx, h, op, now, status)
		case proto.SessionDeliveryNotSent:
			if op.NudgeAttempts >= receiptNudgeAttemptsMax {
				// Only authoritative absence resolves the final uncertain write.
				if err := recordManualNudge(context.WithoutCancel(ctx), h, op, now, status); err != nil {
					return err
				}
				return errRecoveryStale
			}
			retryUnseen = true
		default:
			return recoveryInProgressErr(lang)
		}
	}
	source, ok := h.(SessionSource)
	if !ok {
		return ErrTaskFactsUnavailable
	}
	// Keep the original budget and the session-scoped key until an RPC
	// actually occurs. An interrupted dispatch can only use this key.
	replaying := claim.NudgeDispatching
	claim.NudgeSubmitted, claim.NudgeRetryUnseen = false, retryUnseen
	claim.NudgeDelivery, claim.NudgeDispatching = proto.SessionDeliveryPrepared, true
	op = *claim
	p, err = h.Save(ctx, p, p.Revision, now)
	if err != nil {
		return err
	}
	deferAttempt := func(cause error) error {
		if replaying {
			// The first call may have reached a working or queued worker.
			// Keep its identity until a receipt or a guarded replay resolves it.
			return ErrConflict
		}
		next := Clone(p)
		held := manualNudgeClaim(next, op, now)
		if held == nil {
			return ErrConflict
		}
		held.NudgeDispatching, held.NudgeDelivery = false, proto.SessionDeliveryNotSent
		if saveErr := cancelReminderClaim(ctx, h, next, now); saveErr != nil {
			return saveErr
		}
		return cause
	}
	cur, err := checkManualNudge(ctx, h, source, p, op, now)
	if err != nil {
		return deferAttempt(err)
	}
	ss, _ := StageSessionFor(cur, cur.Current)
	status, sendErr := sendReceiptReminder(ctx, h, cur, ss, manualReminder(cur, op, now), lang, retryUnseen)
	if status == proto.SessionDeliveryNotSent {
		return deferAttempt(reminderOutcome(status, sendErr, lang))
	}
	if err := recordManualNudge(context.WithoutCancel(ctx), h, op, now, status); err != nil {
		return err
	}
	return reminderOutcome(status, sendErr, lang)
}

func checkManualNudge(ctx context.Context, h DeliveryHost, source SessionSource, claim *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	sessions, known := source.StageSessions(ctx, claim)
	facts := taskFactsOf(h, ctx)
	facts.observeReceipt(claim, sessions, now)
	cur, err := h.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !h.On(ctx) || ctx.Err() != nil || cur == nil || cur.Revision != claim.Revision {
		return nil, ErrConflict
	}
	if manualNudgeClaim(cur, op, now) == nil {
		return nil, errRecoveryStale
	}
	if facts.ReadFailed || !known || facts.receiptUnknown {
		return nil, ErrTaskFactsUnavailable
	}
	if !manualNudgeAllowed(cur, facts) {
		return nil, errRecoveryStale
	}
	return cur, nil
}

func recordManualNudge(ctx context.Context, h DeliveryHost, op assistantwire.RolePipelineRecoveryOp, now time.Time, status proto.SessionDeliveryState) error {
	_, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(next *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, next, expected, at)
		}, now, func(next *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			if status == proto.SessionDeliveryDelivered {
				err := confirmManualNudge(next, op, now)
				return assistantwire.RolePipelineDecision{}, err == nil, err
			}
			claim := manualNudgeClaim(next, op, now)
			if claim == nil {
				return assistantwire.RolePipelineDecision{}, false, errRecoveryStale
			}
			chargeManualAttempt(claim)
			claim.NudgeDelivery = status
			claim.NudgeSubmitted = status != proto.SessionDeliveryNotSent && status != proto.SessionDeliveryRejected
			if manualNudgeExhausted(claim) {
				retireManualNudge(next, claim, now)
			} else {
				claim.NudgeRetryAt = now.Add(ReceiptNudgeDelay * time.Duration(claim.NudgeAttempts))
			}
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	return err
}
