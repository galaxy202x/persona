package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/clubagentread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Startup recovery only needs to read the current stage. It must never dispatch a turn.
type personalStageReader interface {
	On(ctx context.Context) bool
	Load(ctx context.Context) (*assistantwire.RolePipeline, error)
}

// PreservePersonalStart reports whether a plan with no terminal request should stay
// out of interrupted-start recovery. A recorded turn, even one waiting for the owner,
// belongs to the personal stage. An active stage that stopped before ClaimTurn has
// nothing to poll and still needs the interrupted-start warning.
func PreservePersonalStart(ctx context.Context, h personalStageReader) (bool, error) {
	if !h.On(ctx) {
		return true, nil
	}
	p, err := h.Load(ctx)
	if err != nil || p == nil || p.Current < 0 || p.Current >= len(p.Stages) || p.Stages[p.Current].PersonalAgent == nil {
		return false, err
	}
	return p.PersonalTurn != nil || !PersonalStage(p), nil
}

// PersonalHost is what running a personal stage needs from the manager that owns one to-do's pipeline: its durable
// document, the Labs switch, the stage's handoff text and a connector call made on the owner's behalf.
type PersonalHost interface {
	Connector
	personalStageReader
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	Title() string
	Message(ctx context.Context, p *assistantwire.RolePipeline) string
	// Send calls a personal Agent tool with the originating device (empty for a background lease).
	Send(ctx context.Context, name string, args json.RawMessage, device string) (proto.ToolResult, bool)
	// Advance follows an applied receipt: the review wake-up or the next stage's dispatch.
	Advance(ctx context.Context, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error
	Logf(format string, args ...any)
	ReleaseSeat(ctx context.Context, seat assistantwire.RolePipelineVerifySeat) error
}

// CheckTurn admits a receipt only from the live turn of a personal stage, and never a turn's receipt elsewhere.
func CheckTurn(p *assistantwire.RolePipeline, turn assistantwire.RoleTurnID) error {
	if PersonalStage(p) {
		if turn == "" || p.PersonalTurn == nil || p.PersonalTurn.ID != turn {
			return ErrConflict
		}
	} else if turn != "" {
		return ErrConflict
	}
	return nil
}

type personalRecoveryClaimKey struct{}

type personalRecoveryClaim struct {
	effectKey string
	claimedAt time.Time
}

func withPersonalRecoveryClaim(ctx context.Context, effectKey string, claimedAt time.Time) context.Context {
	if effectKey == "" {
		return ctx
	}
	return context.WithValue(ctx, personalRecoveryClaimKey{}, personalRecoveryClaim{effectKey: effectKey, claimedAt: claimedAt})
}

func personalRecoveryClaimFrom(ctx context.Context) (personalRecoveryClaim, bool) {
	c, ok := ctx.Value(personalRecoveryClaimKey{}).(personalRecoveryClaim)
	return c, ok && c.effectKey != ""
}

func personalRecoveryOpMatches(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp, claim personalRecoveryClaim, checkLease bool) bool {
	if op == nil || !op.Pending || op.Stale || !op.DeliveredAt.IsZero() || op.EffectKey != claim.effectKey ||
		(op.Action != assistantwire.RolePipelineRecoveryActionRetryStage && op.Action != assistantwire.RolePipelineRecoveryActionUnblock) ||
		!recoveryTargetMatches(p, *op) {
		return false
	}
	if checkLease && !claim.claimedAt.IsZero() && !op.ClaimedAt.Equal(claim.claimedAt) {
		return false
	}
	return true
}

// ClaimTurn records a dispatch in the durable document before anything is sent, so a retry after a timeout never
// sends the same instructions twice. Without a device or a background lease the turn waits for the owner.
func ClaimTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, device string, id assistantwire.RoleTurnID, now time.Time) (*assistantwire.RolePipeline, error) {
	if p.PersonalTurn != nil && (p.PersonalTurn.ID != "" || device == "") {
		return p, nil
	}
	if !delivering(p) || !PersonalStage(p) {
		return nil, ErrConflict
	}
	if device == "" {
		if facts := taskFactsOf(h, ctx); facts.ReadFailed {
			return nil, ErrTaskFactsUnavailable
		} else if factsBlockAuto(facts) {
			return nil, ErrConflict
		}
	}
	var claim personalRecoveryClaim
	hasClaim := false
	if device == "" {
		claim, hasClaim = personalRecoveryClaimFrom(ctx)
		if hasClaim {
			op := deliveryRecovery(p, proto.StartIdempotencyKey(claim.effectKey))
			if !personalRecoveryOpMatches(p, op, claim, true) {
				return nil, ErrConflict
			}
		}
	}
	turn := &assistantwire.RolePersonalTurn{}
	if device != "" || p.Stages[p.Current].PersonalAgent.Background {
		turn.ID, turn.StartedAt, turn.SendPending = id, now.UTC(), true
		if device == "" && hasClaim {
			turn.RecoveryKey = claim.effectKey
		}
	}
	p = Clone(p)
	p.HandoffPending = false
	p.PersonalTurn = turn
	saved, err := h.Save(ctx, p, p.Revision, now)
	if err != nil {
		return nil, err
	}
	if turn.ID != "" {
		go sendTurn(context.WithoutCancel(ctx), h, Clone(saved), device)
	}
	return saved, nil
}

func sendTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, device string) {
	sendCtx, cancel := context.WithTimeout(ctx, 16*time.Minute)
	defer cancel()
	recoveryKey := p.PersonalTurn.RecoveryKey
	target, err := Resolve(sendCtx, h, p.Stages[p.Current].PersonalAgent)
	if err != nil {
		BlockTurn(ctx, h, p, "Personal Agent unavailable")
		return
	}
	if device == "" && !target.Background {
		clearPersonalTurnCAS(ctx, h, p, &assistantwire.RolePersonalTurn{}, recoveryKey, true)
		return
	}
	name, key := StartTool, target.SessionKey
	args := map[string]any{"text": h.Message(ctx, p)}
	if key != "" {
		name = SendTool
		args["session_key"] = key
	} else {
		args["account_id"] = target.AccountID
		args["title"] = textfmt.ClipRunes(h.Title(), 120)
	}
	raw, _ := json.Marshal(args)
	if device == "" {
		if facts := taskFactsOf(h, sendCtx); facts.ReadFailed || factsBlockAuto(facts) {
			// A key-less turn was never submitted: keep SendPending so the periodic ring can reclaim it instead of
			// losing the dispatch.
			if recoveryKey != "" {
				clearPersonalTurnCAS(ctx, h, p, nil, recoveryKey, taskFactsClosed(facts))
			}
			return
		}
	}
	committed, ok := commitPersonalTurnSendCAS(ctx, sendCtx, h, p, device, recoveryKey)
	if !ok {
		return
	}
	res, ok := h.Send(sendCtx, name, raw, device)
	if key == "" {
		key = assistantwire.PersonalSessionKey(clubagentread.StartedKey(res))
	}
	if !ok || res.IsError || key == "" {
		BlockTurn(ctx, h, committed, "Personal Agent dispatch was declined or could not be verified")
		return
	}
	// Only the local write can be retried. The connector has already sent the turn.
	now := time.Now()
	for attempt := 0; attempt < casAttempts; attempt++ {
		live, err := h.Load(ctx)
		if err != nil {
			h.Logf("task %s: record sent personal Agent turn: %v", p.TodoID, err)
			return
		}
		if !sameSubmittedTurn(committed, live) {
			return
		}
		live = Clone(live)
		live.PersonalTurn.SessionKey = key
		if recoveryKey != "" {
			if op := deliveryRecovery(live, proto.StartIdempotencyKey(recoveryKey)); op != nil && op.Pending && !op.Stale && op.DeliveredAt.IsZero() {
				op.DeliveredAt, op.DeliveredSession = now, assistantwire.RolePipelineSessionID(key)
				op.Pending, op.CompletedAt = false, now
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
			}
		}
		if _, err = h.Save(ctx, live, live.Revision, now); !errors.Is(err, ErrConflict) {
			if err != nil {
				h.Logf("task %s: record sent personal Agent turn: %v", p.TodoID, err)
			}
			return
		}
	}
}

func commitPersonalTurnSendCAS(ctx, factsCtx context.Context, h PersonalHost, sent *assistantwire.RolePipeline, device, recoveryKey string) (*assistantwire.RolePipeline, bool) {
	now := time.Now()
	for attempt := 0; attempt < casAttempts; attempt++ {
		if attempt > 0 && device == "" {
			if facts := taskFactsOf(h, factsCtx); facts.ReadFailed || factsBlockAuto(facts) {
				if recoveryKey != "" {
					clearPersonalTurnCAS(ctx, h, sent, nil, recoveryKey, taskFactsClosed(facts))
				}
				return nil, false
			}
		}
		live, err := h.Load(ctx)
		if err != nil {
			h.Logf("task %s: check personal Agent turn: %v", sent.TodoID, err)
			return nil, false
		}
		if !sameLiveTurn(sent, live) || !h.On(ctx) {
			return nil, false
		}
		if recoveryKey != "" {
			op := deliveryRecovery(live, proto.StartIdempotencyKey(recoveryKey))
			if !personalRecoveryOpMatches(live, op, personalRecoveryClaim{effectKey: recoveryKey}, false) {
				clearPersonalTurnCAS(ctx, h, sent, nil, "", false)
				return nil, false
			}
		}
		if device == "" && (live.Stages[live.Current].PersonalAgent == nil || !live.Stages[live.Current].PersonalAgent.Background) {
			clearPersonalTurnCAS(ctx, h, sent, &assistantwire.RolePersonalTurn{}, recoveryKey, true)
			return nil, false
		}
		if !live.PersonalTurn.SendPending {
			return live, true
		}
		next := Clone(live)
		next.PersonalTurn.SendPending = false
		saved, err := h.Save(ctx, next, live.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			h.Logf("task %s: commit personal Agent turn: %v", sent.TodoID, err)
			// Re-read storage to distinguish an uncertain write that actually committed
			// (SendPending=false) from a definite uncommitted failure (SendPending=true).
			if cur, rerr := h.Load(ctx); rerr == nil && cur != nil && sameLiveTurn(sent, cur) {
				if !cur.PersonalTurn.SendPending {
					return cur, true
				}
				// Definite uncommitted failure: a recovery-owned turn clears for recovery reconciliation, while a
				// key-less turn keeps SendPending for the periodic ring to reclaim.
				if recoveryKey != "" {
					clearPersonalTurnCAS(ctx, h, sent, nil, recoveryKey, false)
				}
			}
			return nil, false
		}
		return saved, true
	}
	return nil, false
}

func clearPersonalTurnCAS(ctx context.Context, h PersonalHost, sent *assistantwire.RolePipeline, replacement *assistantwire.RolePersonalTurn, recoveryKey string, stale bool) {
	now := time.Now()
	for attempt := 0; attempt < casAttempts; attempt++ {
		live, err := h.Load(ctx)
		if err != nil {
			h.Logf("task %s: reload personal Agent turn: %v", sent.TodoID, err)
			return
		}
		if !sameLiveTurn(sent, live) {
			return
		}
		next := Clone(live)
		next.PersonalTurn = replacement
		if recoveryKey != "" {
			if op := deliveryRecovery(next, proto.StartIdempotencyKey(recoveryKey)); op != nil && op.Pending {
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
				if stale {
					op.Pending, op.Stale = false, true
				}
			}
		}
		if _, err = h.Save(ctx, next, live.Revision, now); !errors.Is(err, ErrConflict) {
			if err != nil {
				h.Logf("task %s: save personal Agent turn: %v", sent.TodoID, err)
			}
			return
		}
	}
}

func sameLiveTurn(sent, live *assistantwire.RolePipeline) bool {
	return sameSubmittedTurn(sent, live) && !live.HandedOffToSupervisor
}

func sameSubmittedTurn(sent, live *assistantwire.RolePipeline) bool {
	return sameStageRound(sent, live) && PersonalStage(live) && live.ArchivedAt.IsZero() &&
		sent.PersonalTurn != nil && sent.PersonalTurn.ID != "" &&
		live.PersonalTurn != nil && live.PersonalTurn.ID == sent.PersonalTurn.ID &&
		live.PersonalTurn.RecoveryKey == sent.PersonalTurn.RecoveryKey && live.PersonalTurn.SessionKey == "" &&
		(sent.PersonalTurn.StartedAt.IsZero() || live.PersonalTurn.StartedAt.Equal(sent.PersonalTurn.StartedAt))
}

func saveTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline) {
	if _, err := h.Save(ctx, p, p.Revision, time.Now()); err != nil && !errors.Is(err, ErrConflict) {
		h.Logf("task %s: save personal Agent turn: %v", p.TodoID, err)
	}
}

// BlockTurn ends the live turn with a blocked receipt.
func BlockTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, reason string) {
	FinishTurn(ctx, h, p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptBlocked, StageIndex: p.Current, Summary: reason})
}

// FinishTurn applies a receipt bound to p's live turn; a done result that breaks the contract blocks the stage.
func FinishTurn(ctx context.Context, h PersonalHost, p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) {
	turn, recoveryKey := p.PersonalTurn.ID, p.PersonalTurn.RecoveryKey
	saved, decision, err := ApplyReceipt(func() (*assistantwire.RolePipeline, error) {
		cur, err := h.Load(ctx)
		if err != nil || cur == nil {
			return cur, err
		}
		return cur, CheckTurn(cur, turn)
	}, func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		if recoveryKey != "" && in.Kind == assistantwire.RoleReceiptBlocked {
			if op := deliveryRecovery(p, proto.StartIdempotencyKey(recoveryKey)); op != nil && op.Pending && op.DeliveredAt.IsZero() {
				op.Pending, op.Stale = false, true
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
			}
		}
		return h.Save(ctx, p, expected, now)
	}, in, p.Revision, time.Now())
	if err != nil {
		if errors.Is(err, ErrInvalid) && in.Kind == assistantwire.RoleReceiptDone {
			BlockTurn(ctx, h, p, err.Error())
		}
		return
	}
	if err := h.Advance(ctx, saved, decision, time.Now()); err != nil {
		h.Logf("task %s: follow up personal stage receipt: %v", saved.TodoID, err)
	}
}

func ordinaryPendingTurnReady(turn *assistantwire.RolePersonalTurn, now time.Time) bool {
	if turn == nil || turn.StartedAt.IsZero() {
		return true
	}
	return !now.Before(turn.StartedAt.Add(recoveryClaimLease))
}

// PollTurn reads one to-do's live turn and applies its receipt, or saves a change to its waiting flag.
func PollTurn(ctx context.Context, h PersonalHost, now time.Time) {
	p, err := h.Load(ctx)
	if err != nil || !PersonalStage(p) || p.PersonalTurn == nil || p.PersonalTurn.ID == "" {
		return
	}
	if p.PersonalTurn.SendPending && p.PersonalTurn.SessionKey == "" {
		if p.PersonalTurn.RecoveryKey == "" && !p.HandedOffToSupervisor &&
			p.Stages[p.Current].PersonalAgent.Background &&
			ordinaryPendingTurnReady(p.PersonalTurn, now) && !factsBlockAuto(taskFactsOf(h, ctx)) {
			reclaimOrdinaryPendingTurn(ctx, h, p, now)
		}
		return
	}
	waiting := p.PersonalTurn.Waiting
	if receipt := Poll(ctx, h, p, now); receipt != nil {
		FinishTurn(ctx, h, p, *receipt)
	} else if p.PersonalTurn.Waiting != waiting {
		saveTurn(ctx, h, p)
	}
}

func reclaimOrdinaryPendingTurn(ctx context.Context, h PersonalHost, observed *assistantwire.RolePipeline, now time.Time) {
	for attempt := 0; attempt < casAttempts; attempt++ {
		live := observed
		observed = nil
		if live == nil {
			var err error
			live, err = h.Load(ctx)
			if err != nil {
				return
			}
		}
		if !delivering(live) || !PersonalStage(live) || live.PersonalTurn == nil || live.PersonalTurn.ID == "" ||
			!live.PersonalTurn.SendPending || live.PersonalTurn.SessionKey != "" || live.PersonalTurn.RecoveryKey != "" ||
			!live.Stages[live.Current].PersonalAgent.Background || !ordinaryPendingTurnReady(live.PersonalTurn, now) ||
			factsBlockAuto(taskFactsOf(h, ctx)) {
			return
		}
		next := Clone(live)
		next.PersonalTurn = &assistantwire.RolePersonalTurn{
			ID:          assistantwire.RoleTurnID(proto.NewStartIdempotencyKey(now)),
			StartedAt:   now.UTC(),
			SendPending: true,
		}
		saved, err := h.Save(ctx, next, live.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return
		}
		go sendTurn(context.WithoutCancel(ctx), h, Clone(saved), "")
		return
	}
}

// HotSwapPersonal retires the live turn of a personal stage whose role changed, keeping the chosen executor and
// its conversation: the owner sends again instead of the linked terminal receiving the stage.
func HotSwapPersonal(p *assistantwire.RolePipeline, idx int, from assistantwire.CollaborationRoleSlug, in assistantwire.RolePipelineHotSwapRequest, now time.Time, keys ...string) error {
	key := ""
	if len(keys) > 0 {
		key = keys[0]
	}
	stage := &p.Stages[idx]
	if idx != p.Current || p.PersonalTurn == nil || in.Launcher != "" || in.Runtime != "" || in.Model != "" {
		return fmt.Errorf("%w: cannot override the personal Agent runtime", ErrInvalid)
	}
	if p.PersonalTurn.ID != "" && p.PersonalTurn.SessionKey == "" {
		return ErrConflict
	}
	if key := p.PersonalTurn.SessionKey; key != "" {
		stage.PersonalAgent.SessionKey = key
	}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{}
	p.HandoffPending = false
	recordHotSwap(p, assistantwire.RolePipelineHotSwap{StageIndex: idx, FromRole: from, ToRole: in.Role, At: now,
		Reason: hotSwapReason(in.Reason), RequestKey: key, RequestFingerprint: hotSwapFingerprint(in)})
	return nil
}
