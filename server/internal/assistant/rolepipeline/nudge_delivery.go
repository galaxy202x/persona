package rolepipeline

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type reminderReceipt struct {
	proto.SessionSendReceipt
	SentBefore bool `json:"sent_before"`
}

// Both reminder paths use the same device receipt. An acknowledged queue
// retains ownership of the key even when the transcript is still empty.
func sendReceiptReminder(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, ss assistantwire.RolePipelineStageSession, n *assistantwire.RolePipelineReceiptNudge, lang string, retryUnseen bool) (proto.SessionDeliveryState, error) {
	// The hub claims the exact machine, session and key before forwarding
	// session.send. A manager which lost its local outcome can safely call
	// the same guard again. An authoritative unseen retry is guarded on-node.
	method := assistantwire.DeviceSessionSendOnce
	if retryUnseen {
		method = proto.MethodSessionSendUnseen
	}
	send, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var reply reminderReceipt
	err := h.Call(send, string(ss.MachineID), method, map[string]any{
		"session_id": string(ss.SessionID), "client_msg_id": n.LastKey, "text": ReceiptNudgeMessage(p, n, lang),
	}, &reply)
	var refusal *rpc.Error
	if reply.SentBefore || errors.As(err, &refusal) && refusal.Code == assistantwire.CodeChannelSendInDoubt {
		// The hub may own an in-flight or queued write. An unseen echo
		// cannot authorize bypassing the hub guard in either case.
		return proto.SessionDeliveryQueued, err
	}
	return callerror.SessionDelivery(reply.SessionSendReceipt, err), err
}

func probeReceiptReminder(ctx context.Context, h DeliveryHost, n *assistantwire.RolePipelineReceiptNudge, state proto.SessionDeliveryState) (proto.SessionDeliveryState, error) {
	read, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var echo proto.SessionEchoStatus
	err := h.Call(read, string(n.MachineID), proto.MethodSessionEchoStatus, proto.SessionEchoParams{
		SessionID: wireids.SessionID(n.SessionID), ClientMsgID: wireids.ClientMsgID(n.LastKey),
	}, &echo)
	if err != nil {
		return state, err
	}
	return callerror.ReconcileSessionDelivery(state, echo.State), nil
}

func reminderOutcome(state proto.SessionDeliveryState, sendErr error, lang string) error {
	switch state {
	case proto.SessionDeliveryDelivered:
		return nil
	case proto.SessionDeliveryRejected:
		return actionNotAllowedErr(lang)
	case proto.SessionDeliveryNotSent:
		if sendErr != nil {
			return sendErr
		}
	}
	return recoveryInProgressErr(lang)
}

func pendingAutomaticNudge(p *assistantwire.RolePipeline) bool {
	n := currentNudge(p)
	return n != nil && !n.Escalated && n.SentAt.IsZero() && n.LastKey != "" &&
		(n.Delivery.AwaitingReceipt() || n.Delivery == "")
}

func automaticNudgeNeedsProbe(p *assistantwire.RolePipeline) bool {
	n := currentNudge(p)
	return nudgeReceiptBound(p) && !pendingManualNudge(p) &&
		(pendingAutomaticNudge(p) || n != nil && n.Dispatching && n.LastKey != "" && !n.Escalated && n.SentAt.IsZero())
}

// Eligibility to account for a message is independent of permission to send.
func nudgeReceiptBound(p *assistantwire.RolePipeline) bool {
	return currentBoundStage(p) && p.Delivery == nil && p.ArchivedAt.IsZero() &&
		!p.HandedOffToSupervisor && !isTerminalState(p) && !parallelStageOf(p)
}

func nudgeScheduled(n *assistantwire.RolePipelineReceiptNudge) bool {
	return n != nil && !n.Escalated && (n.Count > 0 || n.LastKey != "" &&
		(n.Delivery == proto.SessionDeliveryPrepared || n.Delivery == proto.SessionDeliveryNotSent))
}

// The final CAS grants one writer permission to check the live target. It
// does not spend an attempt. Even if a crash or a failed cancellation
// leaves this exact claim in the store, the same key is safe to reconcile.
func claimAutomaticNudge(ctx context.Context, h DeliveryHost, prepared *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, error) {
	cur, err := h.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !nudgeSendable(cur) || cur.Revision != prepared.Revision || !nudgeTargetMatches(cur, prepared) ||
		factsBlockReminder(taskFactsOf(h, ctx)) || !h.On(ctx) || ctx.Err() != nil {
		return nil, ErrConflict
	}
	cur.ReceiptNudge.Dispatching = true
	return h.Save(ctx, cur, prepared.Revision, now)
}

// Compensation never needs an enabled reader. In particular, disabling
// roles hides the pipeline from Load, but Save can still safely compare the
// exact revision. A concurrent writer wins and its document is left intact.
func cancelReminderClaim(ctx context.Context, h DeliveryHost, claim *assistantwire.RolePipeline, now time.Time) error {
	_, err := h.Save(context.WithoutCancel(ctx), claim, claim.Revision, now)
	return err
}

func checkAutomaticNudge(ctx context.Context, h DeliveryHost, source SessionSource, claim *assistantwire.RolePipeline, now time.Time) bool {
	sessions, known := source.StageSessions(ctx, claim)
	if !known || ObserveSessions(claim, sessions, now) != assistantwire.RolePipelineEffectiveStateReceiptMissing || factsBlockReminder(taskFactsOf(h, ctx)) {
		return false
	}
	cur, err := h.Load(ctx)
	return err == nil && nudgeSendable(cur) && cur.Revision == claim.Revision && nudgeTargetMatches(cur, claim) && h.On(ctx) && ctx.Err() == nil
}

func spendReminderAttempt(n *assistantwire.RolePipelineReceiptNudge, now time.Time) {
	if n.Attempts == 0 {
		n.Count++
	}
	n.Attempts++
	n.Dispatching, n.DeferredChecks, n.LastAt = false, 0, now
	n.NextAt = now.Add(ReceiptNudgeDelay * time.Duration(n.Attempts))
}

// Keep the attempt, session and delivery state in the CAS. An old timer
// cannot mark a later retry delivered or send after another caller won.
func recordAutomaticNudge(ctx context.Context, h DeliveryHost, expected *assistantwire.RolePipeline, now time.Time, status proto.SessionDeliveryState, probe bool) (*assistantwire.RolePipeline, error) {
	saved, _, err := updateRound(ctx, h, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !nudgeTargetMatches(cur, expected) || !nudgeSendable(cur) && !(probe && automaticNudgeNeedsProbe(cur)) {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		n := cur.ReceiptNudge
		if n.MachineID == "" || n.SessionID == "" {
			ss, _ := StageSessionFor(cur, cur.Current)
			n.MachineID, n.SessionID = ss.MachineID, ss.SessionID
		}
		if n.Dispatching {
			spendReminderAttempt(n, now)
		}
		n.Delivery = status
		if probe {
			n.NextAt = now.Add(ReceiptNudgeDelay)
			if status == proto.SessionDeliveryNotSent {
				// The node must verify absence again immediately before writing.
				n.RetryUnseen, n.NextAt = true, now
			}
		}
		switch status {
		case proto.SessionDeliveryDelivered:
			n.SentAt, n.NextAt = now, now.Add(ReceiptNudgeDelay)
		case proto.SessionDeliveryRejected:
			// While the owner checks the work the refusal is only kept: planReceiptNudge escalates it if the stage goes on.
			if nudgeSendable(cur) && !taskFactsOf(h, ctx).UserCheck {
				escalateNudge(cur, n, now)
			}
		}
		cur.UpdatedAt = now
		return assistantwire.RolePipelineDecision{}, true, nil
	})
	return saved, err
}

// A lost dispatch outcome could hide a queued input. Only a positive
// echo settles it. Every other result still requires the original guard.
func dispatchConfirmed(ctx context.Context, h DeliveryHost, n *assistantwire.RolePipelineReceiptNudge) bool {
	state, _ := probeReceiptReminder(ctx, h, n, proto.SessionDeliveryQueued)
	return state == proto.SessionDeliveryDelivered
}

// A busy worker may already be processing the reminder. Only an interrupted
// dispatch without confirmation can continue to the guarded send checks.
func reconcileAutomaticNudge(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, now time.Time) (retry bool, err error) {
	cur, err := h.Load(ctx)
	if err != nil || !automaticNudgeNeedsProbe(cur) || !nudgeTargetMatches(cur, p) {
		return false, err
	}
	n := *cur.ReceiptNudge
	if n.Delivery == "" {
		// A legacy write could have been interrupted before saving its reply.
		n.Delivery = proto.SessionDeliverySubmitted
		ss, _ := StageSessionFor(cur, cur.Current)
		n.MachineID, n.SessionID = ss.MachineID, ss.SessionID
	}
	state := proto.SessionDeliveryDelivered
	var probeErr error
	if n.Dispatching {
		if !dispatchConfirmed(ctx, h, &n) {
			return true, nil
		}
	} else {
		state, probeErr = probeReceiptReminder(ctx, h, &n, n.Delivery)
	}
	saved, err := recordAutomaticNudge(ctx, h, cur, now, state, true)
	if err != nil {
		return false, err
	}
	if state != proto.SessionDeliveryNotSent {
		ScheduleReceiptNudge(ctx, h, saved)
	}
	return false, probeErr
}
