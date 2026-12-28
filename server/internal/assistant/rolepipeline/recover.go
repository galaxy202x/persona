package rolepipeline

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrStaleRevision says the pipeline changed since the caller loaded it and the recovery action was not applied.
var ErrStaleRevision = errors.New("pipeline revision conflict")

// ErrNotAllowed says the recovery action does not apply to the pipeline's current state.
var ErrNotAllowed = errors.New("pipeline action not allowed")

// ErrSupervisorNotify says there is no confirmed delivery to the supervisor.
var ErrSupervisorNotify = errors.New("the supervisor notification was not confirmed")

// errRecoveryStale is the internal marker that the operation's target drifted and must be abandoned, distinct from
// a transient side-effect conflict that leaves the operation pending for retry.
var errRecoveryStale = errors.New("recovery target stale")

const (
	// recoveryClaimLease bounds how long one caller owns a recovery side effect before a crashed owner's claim may be
	// reclaimed. The side effect itself uses a stable idempotency key, so reclaiming it is safe.
	recoveryClaimLease = 45 * time.Second
	recoveryWaitMost   = 3 * time.Second
)

type localizedSentinel struct {
	kind error
	key  string
	args i18n.Args
	text string
}

func (e localizedSentinel) Error() string { return e.text }
func (e localizedSentinel) Unwrap() error { return e.kind }

type localizedCause struct {
	text  string
	cause error
}

func (e localizedCause) Error() string { return e.text }
func (e localizedCause) Unwrap() error { return e.cause }

func localizedErr(kind error, lang, key string, args ...i18n.Args) error {
	var a i18n.Args
	if len(args) > 0 {
		a = args[0]
	}
	return localizedSentinel{kind: kind, key: key, args: a, text: i18n.T(i18n.Lang(lang), key, a)}
}

func staleRevisionErr(lang string) error {
	return localizedErr(ErrStaleRevision, lang, "assistant-role_pipeline.err_revision_conflict")
}

func actionNotAllowedErr(lang string) error {
	return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_action_not_allowed")
}

func invalidActionErr(lang string) error {
	return localizedErr(ErrInvalid, lang, "assistant-role_pipeline.err_action_invalid")
}

func invalidRecoveryStateErr(lang, key string) error {
	return localizedErr(ErrInvalid, lang, key)
}

func recoveryStaleErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_recovery_stale")
}

func recoveryInProgressErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_recovery_in_progress")
}

func recoveryNotFoundErr(lang string) error {
	return localizedErr(ErrNotFound, lang, "assistant-role_pipeline.err_not_found")
}

func recoveryConflictErr(lang string) error {
	return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_conflict")
}

// localizeRecoveryError renders the classified error in this caller’s language, including a replay from another request.
func localizeRecoveryError(err error, lang string) error {
	if err == nil {
		return nil
	}
	var ls localizedSentinel
	if errors.As(err, &ls) {
		return localizedErr(ls.kind, lang, ls.key, ls.args)
	}
	switch {
	case errors.Is(err, ErrTaskFactsUnavailable):
		return localizedErr(ErrTaskFactsUnavailable, lang, "assistant-role_pipeline.err_projection_unavailable")
	case errors.Is(err, ErrOff):
		return localizedErr(ErrOff, lang, "assistant-role_pipeline.err_off")
	case errors.Is(err, errRecoveryStale):
		return recoveryStaleErr(lang)
	case errors.Is(err, ErrSupervisorNotify):
		return localizedErr(ErrSupervisorNotify, lang, "assistant-role_pipeline.err_supervisor_notify_failed")
	case errors.Is(err, ErrStaleRevision):
		return staleRevisionErr(lang)
	case errors.Is(err, ErrNotAllowed):
		return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_action_not_allowed")
	case errors.Is(err, ErrInvalid):
		return localizedErr(ErrInvalid, lang, "assistant-role_pipeline.err_action_invalid")
	case errors.Is(err, ErrNotFound):
		return recoveryNotFoundErr(lang)
	case errors.Is(err, ErrConflict):
		return recoveryConflictErr(lang)
	}
	return localizedCause{text: i18n.T(i18n.Lang(lang), "assistant-role_pipeline.err_recovery_failed"), cause: err}
}

// KeyedRedispatchHost is the optional surface a recovery host implements to receive the operation's stable delivery
// key with a stage redispatch.
type KeyedRedispatchHost interface {
	RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error
}

// RecoverHost is the manager surface the recovery orchestrator needs for side effects and live task facts.
type RecoverHost interface {
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) error
	Lang(ctx context.Context) string
	TaskFacts(ctx context.Context, todoID string) TaskFacts
	// Supervisor is the conversation that supervises the task now and can be told of it, "" for none.
	Supervisor(ctx context.Context, todoID string) string
	RetryStart(ctx context.Context, todoID string, failedAt time.Time) (bool, error)
	Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	NudgeReceipt(ctx context.Context, todoID string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error
	NotifySupervisor(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error
	SkipReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

type recoveryResult struct {
	Changed       bool
	Replayed      bool
	Action        assistantwire.RolePipelineRecoveryAction
	ParallelReset bool
	ReleaseSeats  bool
	EffectKey     string
	StartFailedAt time.Time
}

// RecoveryResult is the planned recovery outcome shape (an alias keeps the package's exported-record count at zero).
type RecoveryResult = recoveryResult

func isTerminalState(p *assistantwire.RolePipeline) bool {
	return p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled
}

func activeStateOf(p *assistantwire.RolePipeline) assistantwire.RolePipelineState {
	if p.HandoffPriorState == assistantwire.RolePipelineRunning || p.HandoffPriorState == assistantwire.RolePipelineStateRework {
		return p.HandoffPriorState
	}
	return stageActiveState(p)
}

func clearBlocked(p *assistantwire.RolePipeline) {
	endHandoff(p)
	p.ReceiptNudge = nil
	p.HandoffPending = false
}

func taskFactsClosed(f TaskFacts) bool {
	return f.Done || f.Cancelled || f.TakenOver || f.Superseded || f.Closed
}

func parallelStageOf(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	st := p.Stages[p.Current]
	return len(st.ParallelRoles) > 0 || len(st.VerifySeats) > 0
}

func currentBoundStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	ss, ok := StageSessionFor(p, p.Current)
	return ok && ss.SessionID != "" && ss.MachineID != ""
}

// recoveryActionAllowed is the single action-eligibility predicate shared by recovery validation and the projected
// suggested_actions, so a recommendation is never refused by the recovery endpoint.
func recoveryActionAllowed(p *assistantwire.RolePipeline, action assistantwire.RolePipelineRecoveryAction, facts TaskFacts, lang string) error {
	if p == nil {
		return recoveryNotFoundErr(lang)
	}
	if !action.Valid() {
		return invalidActionErr(lang)
	}
	if facts.ReadFailed {
		return ErrTaskFactsUnavailable
	}
	if action == assistantwire.RolePipelineRecoveryActionArchive {
		return nil
	}
	if !p.ArchivedAt.IsZero() || taskFactsClosed(facts) || isTerminalState(p) {
		return actionNotAllowedErr(lang)
	}
	if action != assistantwire.RolePipelineRecoveryActionHandoffSupervisor &&
		(facts.Waiting || facts.OwnerHeld || facts.DecisionOpen) {
		return actionNotAllowedErr(lang)
	}
	if action == assistantwire.RolePipelineRecoveryActionSkipReview {
		if p.State != assistantwire.RolePipelinePendingReview {
			return actionNotAllowedErr(lang)
		}
		return nil
	}
	if action == assistantwire.RolePipelineRecoveryActionRetryStart {
		if !facts.StartFailed || facts.StartFailedAt.IsZero() || p.Current != 0 || p.PersonalTurn != nil || p.Delivery != nil || facts.SessionActive ||
			p.State == assistantwire.RolePipelinePendingReview {
			return actionNotAllowedErr(lang)
		}
		return nil
	}
	if facts.StartFailed || p.Delivery != nil || p.State == assistantwire.RolePipelinePendingReview {
		return actionNotAllowedErr(lang)
	}
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return actionNotAllowedErr(lang)
	}
	switch action {
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if op := currentSupervisorHandoff(p); p.HandedOffToSupervisor && op != nil && op.Pending && !op.Stale {
			return recoveryInProgressErr(lang)
		}
		if facts.SupervisorSession == "" {
			return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_no_supervisor")
		}
		if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework &&
			p.State != assistantwire.RolePipelineNeedsUser && p.State != assistantwire.RolePipelineReady {
			return actionNotAllowedErr(lang)
		}
		return nil
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock,
		assistantwire.RolePipelineRecoveryActionNudgeReceipt:
	default:
		return invalidActionErr(lang)
	}
	if facts.DecisionOpen {
		return actionNotAllowedErr(lang)
	}
	if action == assistantwire.RolePipelineRecoveryActionNudgeReceipt {
		if !currentBoundStage(p) && !parallelStageOf(p) {
			return invalidRecoveryStateErr(lang, "assistant-role_pipeline.err_no_bound_session")
		}
		if pendingManualNudge(p) || !manualNudgeAllowed(p, facts) {
			return actionNotAllowedErr(lang)
		}
		return nil
	}
	if action == assistantwire.RolePipelineRecoveryActionUnblock {
		n := currentNudge(p)
		if p.State != assistantwire.RolePipelineNeedsUser && !(n != nil && n.Escalated) && !handoffClaimed(p) {
			return actionNotAllowedErr(lang)
		}
	}
	if (action == assistantwire.RolePipelineRecoveryActionRetryStage || action == assistantwire.RolePipelineRecoveryActionUnblock) &&
		p.Current >= 0 && p.Current < len(p.Stages) && p.Stages[p.Current].PersonalAgent != nil && !p.Stages[p.Current].PersonalAgent.Background {
		return localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_no_runner")
	}
	return nil
}

// ApplyRecovery validates and applies one user recovery action to a working copy of p. It is pure: the caller records
// the pending operation, saves the document with compare-and-set and performs the side effect the result asks for.
func ApplyRecovery(p *assistantwire.RolePipeline, in assistantwire.RolePipelineRecoverRequest, facts TaskFacts, now time.Time) (RecoveryResult, error) {
	lang := facts.Lang
	if p == nil {
		return RecoveryResult{}, recoveryNotFoundErr(lang)
	}
	if !in.Action.Valid() {
		return RecoveryResult{}, invalidActionErr(lang)
	}
	if !p.ArchivedAt.IsZero() && in.Action != assistantwire.RolePipelineRecoveryActionArchive {
		return RecoveryResult{}, actionNotAllowedErr(lang)
	}
	key := in.IdempotencyKey
	if strings.IndexByte(key, 0) >= 0 {
		return RecoveryResult{}, ErrInvalid
	}
	if found, err := compactedRecovery(p, key, in.Action, lang); found {
		return RecoveryResult{Replayed: err == nil}, err
	}
	if key != "" {
		for i := len(p.RecoveryOps) - 1; i >= 0; i-- {
			op := p.RecoveryOps[i]
			if op.Key != key {
				continue
			}
			if op.Action != in.Action {
				return RecoveryResult{}, actionNotAllowedErr(lang)
			}
			if !op.Pending {
				if op.Stale {
					return RecoveryResult{}, recoveryStaleErr(lang)
				}
				return RecoveryResult{Replayed: true}, nil
			}
		}
	}
	if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
		return RecoveryResult{}, staleRevisionErr(lang)
	}
	if err := recoveryActionAllowed(p, in.Action, facts, lang); err != nil {
		return RecoveryResult{}, err
	}
	result := RecoveryResult{Changed: true, Action: in.Action}
	switch in.Action {
	case assistantwire.RolePipelineRecoveryActionRetryStage:
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		if parallelStageOf(p) {
			p.State = activeStateOf(p)
			clearBlocked(p)
			reserveParallelStage(p, p.Current, now)
			result.ParallelReset = true
		} else {
			p.State = activeStateOf(p)
			clearBlocked(p)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		result.StartFailedAt = facts.StartFailedAt
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		p.State = assistantwire.RolePipelineRunning
		clearBlocked(p)
		p.ClosedReason, p.ClosedAt = "", time.Time{}
		if parallelStageOf(p) {
			reserveParallelStage(p, p.Current, now)
			result.ParallelReset = true
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		// The operation owns the key. Keep the original escalation and
		// reminder budget intact until the worker confirms receipt. A manual
		// takeover of an interrupted automatic write must adopt its key.
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		if n := interruptedAutomaticNudge(p); n != nil {
			result.EffectKey = n.LastKey
		}
	case assistantwire.RolePipelineRecoveryActionUnblock:
		result.EffectKey = string(proto.NewStartIdempotencyKey(now))
		if parallelStageOf(p) {
			p.State = activeStateOf(p)
			clearBlocked(p)
			reserveParallelStage(p, p.Current, now)
			result.ParallelReset = true
		} else {
			p.State = activeStateOf(p)
			clearBlocked(p)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		if parallelStageOf(p) {
			retainSeats(p, p.Stages[p.Current].VerifySeats)
		}
		p.ReceiptNudge = nil
		p.HandoffPending = false
		endHandoff(p)
		if FinalPassed(p) {
			p.PersonalTurn = nil
			p.State = assistantwire.RolePipelineCompleted
			p.ClosedReason, p.ClosedAt = "", time.Time{}
		} else if !CloseForTask(p, assistantwire.RolePipelineClosedTaskAccepted, now) {
			return RecoveryResult{}, actionNotAllowedErr(lang)
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if parallelStageOf(p) {
			retainSeats(p, p.Stages[p.Current].VerifySeats)
		}
		if p.PersonalTurn != nil && (p.PersonalTurn.ID == "" || p.PersonalTurn.SendPending) && p.PersonalTurn.SessionKey == "" {
			if key := p.PersonalTurn.RecoveryKey; key != "" {
				if op := deliveryRecovery(p, proto.StartIdempotencyKey(key)); op != nil && op.Pending && op.DeliveredAt.IsZero() {
					op.Pending, op.Stale = false, true
					op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
				}
			}
			p.PersonalTurn = nil
		}
		result.EffectKey = autoHandOverEffect(p, key)
		p.HandoffPriorState = activeStateOf(p)
		p.HandedOffToSupervisor = true
		p.Supervisor = facts.SupervisorSession
		p.HandoffNote = textfmt.Clip(textfmt.OneLine(in.Note), 300)
		p.HandoffNotifiedAt = time.Time{}
		p.ReceiptNudge = nil
		p.HandoffPending = false
		if p.State == assistantwire.RolePipelineNeedsUser || p.State == assistantwire.RolePipelineReady {
			p.State = p.HandoffPriorState
		}
		p.UpdatedAt = now
	case assistantwire.RolePipelineRecoveryActionArchive:
		if !p.ArchivedAt.IsZero() {
			return RecoveryResult{Replayed: true}, nil
		}
		p.ArchivedAt = now
		p.ReopenPending = false
		p.PersonalTurn = nil
		clearBlocked(p)
		if p.State != assistantwire.RolePipelineCompleted && p.State != assistantwire.RolePipelineCancelled {
			CloseForTask(p, assistantwire.RolePipelineClosedArchived, now)
		}
		p.UpdatedAt = now
		result.ReleaseSeats = true
	default:
		return RecoveryResult{}, invalidActionErr(lang)
	}
	return result, nil
}

func findRecoveryOp(p *assistantwire.RolePipeline, key string) int {
	if p == nil || key == "" {
		return -1
	}
	for i := len(p.RecoveryOps) - 1; i >= 0; i-- {
		if p.RecoveryOps[i].Key == key {
			return i
		}
	}
	return -1
}

func compactedRecovery(p *assistantwire.RolePipeline, key string, action assistantwire.RolePipelineRecoveryAction, lang string) (bool, error) {
	receipt, found := p.RecoveryReceipts[key]
	if !found {
		return false, nil
	}
	if receipt.Action != action {
		return true, actionNotAllowedErr(lang)
	}
	if receipt.Stale {
		return true, recoveryStaleErr(lang)
	}
	return true, nil
}

// HasPendingRecovery reports whether p carries an unresolved recovery operation.
func HasPendingRecovery(p *assistantwire.RolePipeline) bool { return hasPendingRecovery(p) }

func hasPendingRecovery(p *assistantwire.RolePipeline) bool {
	if p == nil {
		return false
	}
	if p.ReopenPending || len(p.RetiredSeats) > 0 {
		return true
	}
	for _, op := range p.RecoveryOps {
		if op.Pending && !op.Stale {
			return true
		}
	}
	return false
}

func newRecoveryOp(p *assistantwire.RolePipeline, in assistantwire.RolePipelineRecoverRequest, res RecoveryResult, oldSeats []assistantwire.RolePipelineVerifySeat, now time.Time) assistantwire.RolePipelineRecoveryOp {
	op := assistantwire.RolePipelineRecoveryOp{
		Key: in.IdempotencyKey, Action: in.Action, Revision: p.Revision,
		At: now, Pending: true, DocCreatedAt: p.CreatedAt, Note: textfmt.Clip(textfmt.OneLine(in.Note), 300),
		EffectKey: res.EffectKey, Supervisor: p.Supervisor, StartFailedAt: res.StartFailedAt,
	}
	if in.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt {
		op.NudgeDelivery = proto.SessionDeliveryPrepared
		if n := interruptedAutomaticNudge(p); n != nil && n.LastKey == op.EffectKey {
			op.NudgeDispatching, op.NudgeRetryUnseen, op.NudgeAttempts = true, n.RetryUnseen, n.Attempts
		}
	}
	if op.Key == "" {
		op.Key = string(proto.NewStartIdempotencyKey(now))
	}
	if op.EffectKey == "" {
		op.EffectKey = string(proto.NewStartIdempotencyKey(now))
	}
	if p.Current >= 0 && p.Current < len(p.Stages) {
		st := p.Stages[p.Current]
		op.StageIndex, op.StageID, op.ReworkRounds, op.StageGeneration = p.Current, st.ID, p.ReworkRounds, st.VerifyGeneration
	}
	if ss, ok := StageSessionFor(p, p.Current); ok {
		op.MachineID, op.SessionID = ss.MachineID, ss.SessionID
	}
	if res.ParallelReset || res.ReleaseSeats {
		op.RetiredSeats = append([]assistantwire.RolePipelineVerifySeat(nil), oldSeats...)
	}
	return op
}

func recordPendingRecovery(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) {
	if op.Key == "" {
		return
	}
	p.RecoveryOps = append(p.RecoveryOps, op)
	for len(p.RecoveryOps) > 20 {
		drop := -1
		for i, existing := range p.RecoveryOps {
			if !existing.Pending {
				drop = i
				break
			}
		}
		if drop < 0 {
			break // never drop an unresolved pending operation
		}
		expired := p.RecoveryOps[drop]
		if p.RecoveryReceipts == nil {
			p.RecoveryReceipts = make(map[string]assistantwire.RolePipelineRecoveryReceipt)
		}
		p.RecoveryReceipts[expired.Key] = assistantwire.RolePipelineRecoveryReceipt{
			Action: expired.Action, Stale: expired.Stale || stageDeliveryOutcome(p, expired, "") != nil,
		}
		p.RecoveryOps = append(p.RecoveryOps[:drop], p.RecoveryOps[drop+1:]...)
	}
}

// ReleaseRetiredSeats resolves any interrupted starts before retiring their exact assignments.
// A partial failure keeps the batch pending. Releasing an already retired assignment is idempotent.
func ReleaseRetiredSeats(ctx context.Context, h DeliveryHost, seats []assistantwire.RolePipelineVerifySeat, release func(assistantwire.RolePipelineVerifySeat) error) error {
	var errs []error
	var pending bool
	for _, seat := range seats {
		resolved, err := ResolveRetiredSeat(ctx, h, seat)
		if errors.Is(err, errSeatStartPending) {
			pending = true
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if resolved.MachineID != "" && resolved.SessionID != "" {
			if err := release(resolved); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if pending && len(errs) == 0 {
		return errSeatStartPending
	}
	return errors.Join(errs...)
}

func reconcileRetiredSeats(ctx context.Context, host RecoverHost, todoID string, p *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, error) {
	if err := host.ReleaseSeats(ctx, todoID, p.RetiredSeats); err != nil {
		return p, err
	}
	next := Clone(p)
	next.RetiredSeats = nil
	return host.Save(ctx, next, p.Revision, now)
}

func currentSupervisorHandoff(p *assistantwire.RolePipeline) *assistantwire.RolePipelineRecoveryOp {
	for i := len(p.RecoveryOps) - 1; i >= 0; i-- {
		op := &p.RecoveryOps[i]
		if op.Action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor && op.DocCreatedAt.Equal(p.CreatedAt) {
			return op
		}
	}
	return nil
}

type recoveryDispatchTarget struct {
	stage, round, generation     int
	stageID, supervisor, handoff string
	handedOff                    bool
}

func observedRecoveryDispatch(p *assistantwire.RolePipeline) recoveryDispatchTarget {
	target := recoveryDispatchTarget{stage: p.Current, round: p.ReworkRounds, handedOff: p.HandedOffToSupervisor, supervisor: string(p.Supervisor)}
	if p.Current >= 0 && p.Current < len(p.Stages) {
		stage := p.Stages[p.Current]
		target.stageID, target.generation = string(stage.ID), stage.VerifyGeneration
	}
	if op := currentSupervisorHandoff(p); op != nil {
		target.handoff = op.EffectKey
	}
	return target
}

func recoveryTargetMatches(cur *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) bool {
	if cur == nil || !cur.CreatedAt.Equal(op.DocCreatedAt) {
		return false
	}
	if op.Action != assistantwire.RolePipelineRecoveryActionArchive && !cur.ArchivedAt.IsZero() {
		return false
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionArchive:
		return !cur.ArchivedAt.IsZero() && isTerminalState(cur)
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		return cur.Current == op.StageIndex && cur.ReworkRounds == op.ReworkRounds &&
			(cur.State == assistantwire.RolePipelineCompleted ||
				cur.State == assistantwire.RolePipelineCancelled && cur.ClosedReason == assistantwire.RolePipelineClosedTaskAccepted)
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		current := currentSupervisorHandoff(cur)
		return current != nil && current.EffectKey == op.EffectKey && current.At.Equal(op.At) &&
			cur.HandedOffToSupervisor && cur.Supervisor == op.Supervisor && cur.Current == op.StageIndex &&
			cur.ReworkRounds == op.ReworkRounds && cur.Current >= 0 && cur.Current < len(cur.Stages) &&
			cur.Stages[cur.Current].ID == op.StageID && cur.Stages[cur.Current].VerifyGeneration == op.StageGeneration
	}
	if cur.Current != op.StageIndex || cur.ReworkRounds != op.ReworkRounds || cur.Current < 0 || cur.Current >= len(cur.Stages) {
		return false
	}
	st := cur.Stages[cur.Current]
	if st.ID != op.StageID || st.VerifyGeneration != op.StageGeneration {
		return false
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock,
		assistantwire.RolePipelineRecoveryActionRetryStart:
		return cur.State == assistantwire.RolePipelineRunning || cur.State == assistantwire.RolePipelineStateRework
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		ss, ok := StageSessionFor(cur, cur.Current)
		accounting := op.NudgeDispatching || manualNudgeAwaitingReceipt(&op) || !op.DeliveredAt.IsZero()
		return ok && ss.MachineID == op.MachineID && ss.SessionID == op.SessionID &&
			(manualNudgeStage(cur) || accounting && nudgeReceiptBound(cur)) &&
			len(cur.RecoveryOps) > 0 && recoveryOpIndex(cur, op) == len(cur.RecoveryOps)-1
	}
	return false
}

// claimReady reports whether op has no live execution lease and may be claimed now.
func claimReady(op assistantwire.RolePipelineRecoveryOp, now time.Time) bool {
	return !now.Before(op.NudgeRetryAt) && (op.ClaimedAt.IsZero() || !now.Before(op.ClaimUntil))
}

// A request key is scoped to one document. Never attach a stale sweep or a late
// acknowledgement to a new operation which happens to use the same key.
func recoveryOpIndex(p *assistantwire.RolePipeline, expected assistantwire.RolePipelineRecoveryOp) int {
	if p == nil || !p.CreatedAt.Equal(expected.DocCreatedAt) {
		return -1
	}
	idx := findRecoveryOp(p, expected.Key)
	if idx < 0 {
		return -1
	}
	op := p.RecoveryOps[idx]
	if !op.DocCreatedAt.Equal(expected.DocCreatedAt) || !op.At.Equal(expected.At) ||
		op.Revision != expected.Revision || op.Action != expected.Action || op.EffectKey != expected.EffectKey {
		return -1
	}
	return idx
}

// updateRecoveryOp fences every lease transition, cleanup receipt and settlement
// with the same operation identity. A lost CAS never creates a new operation.
func updateRecoveryOp(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp,
	now time.Time, update func(*assistantwire.RolePipeline, *assistantwire.RolePipelineRecoveryOp) error) (*assistantwire.RolePipeline, error) {
	for attempt := 0; attempt < 8; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, err
		}
		idx := recoveryOpIndex(cur, expected)
		if idx < 0 {
			return nil, errRecoveryStale
		}
		next := Clone(cur)
		op := &next.RecoveryOps[idx]
		if !op.Pending || op.Stale || !op.ClaimedAt.Equal(expected.ClaimedAt) {
			return nil, ErrConflict
		}
		if err := update(next, op); err != nil {
			return nil, err
		}
		saved, err := host.Save(ctx, next, cur.Revision, now)
		if !errors.Is(err, ErrConflict) {
			return saved, err
		}
	}
	return nil, ErrConflict
}

func claimRecoveryOp(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	var refused error
	saved, err := updateRecoveryOp(ctx, host, todoID, expected, now, func(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp) error {
		if !claimReady(*op, now) {
			return ErrConflict
		}
		refused = nil
		if op.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt && op.DeliveredAt.IsZero() &&
			!recoveryEffectDone(p, *op, TaskFacts{}) {
			if refused = prepareManualNudge(p, op, func() TaskFacts { return host.TaskFacts(ctx, todoID) }, now); refused != nil {
				return nil // persist the refusal or retry deadline without taking a lease
			}
		}
		op.ClaimedAt, op.ClaimUntil = now, now.Add(recoveryClaimLease)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, refused
}

func releaseRecoveryClaim(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time, stale bool) {
	_, _ = updateRecoveryOp(ctx, host, todoID, expected, now, func(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp) error {
		op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
		if op.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt && op.DeliveredAt.IsZero() {
			if stale || manualNudgeExhausted(op) {
				retireManualNudge(p, op, now)
			}
			return nil
		}
		if stale && (len(op.RetiredSeats) == 0 || !op.SeatsReleasedAt.IsZero()) {
			op.Pending, op.Stale = false, true
		} else if !stale && autoHandOverOp(op) {
			deferHandOver(op, now)
		}
		return nil
	})
}

func awaitingStageReceipt(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp) bool {
	if op.Action != assistantwire.RolePipelineRecoveryActionRetryStage && op.Action != assistantwire.RolePipelineRecoveryActionUnblock {
		return false
	}
	if !op.DeliveredAt.IsZero() {
		return false
	}
	if p.Delivery != nil && string(p.Delivery.Key) == op.EffectKey {
		return true
	}
	return p.PersonalTurn != nil && p.PersonalTurn.ID != "" && p.PersonalTurn.RecoveryKey == op.EffectKey && p.PersonalTurn.SessionKey == ""
}

// A launch intent (including a legacy "completed" intent) is not a successful
// handoff. Only the receipt written with its binding proves execution.
func stageDeliveryOutcome(p *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp, lang string) error {
	if op.Action != assistantwire.RolePipelineRecoveryActionRetryStage && op.Action != assistantwire.RolePipelineRecoveryActionUnblock {
		return nil
	}
	if !op.DeliveredAt.IsZero() && op.DeliveredSession != "" {
		return nil
	}
	if awaitingStageReceipt(p, op) {
		return recoveryInProgressErr(lang)
	}
	if op.DeliveryTarget != nil || op.Pending && (p.Delivery != nil || p.HandedOffToSupervisor) {
		return recoveryStaleErr(lang)
	}
	if p.Current >= 0 && p.Current < len(p.Stages) && p.Stages[p.Current].PersonalAgent != nil {
		return recoveryInProgressErr(lang)
	}
	return nil
}

func completeRecoveryOp(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	return updateRecoveryOp(ctx, host, todoID, expected, now, func(p *assistantwire.RolePipeline, op *assistantwire.RolePipelineRecoveryOp) error {
		if err := stageDeliveryOutcome(p, *op, host.Lang(ctx)); err != nil {
			return err
		}
		op.Pending = false
		op.CompletedAt = now
		op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
		if op.Action == assistantwire.RolePipelineRecoveryActionHandoffSupervisor {
			if !recoveryTargetMatches(p, *op) {
				return errRecoveryStale
			}
			op.DeliveredAt, op.DeliveredSession = now, assistantwire.RolePipelineSessionID(op.Supervisor)
			p.HandoffNotifiedAt = now
		}
		return nil
	})
}

// waitRecoveryOp waits briefly for the current claimant of the same key to finish. It returns done=true when the op
// is finalized (or stale), ready=true when the claim expired and the caller may retry claiming it.
func waitRecoveryOp(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time, lang string) (*assistantwire.RolePipeline, bool, error) {
	deadline := time.Now().Add(recoveryWaitMost)
	for {
		cur, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, false, err
		}
		if cur == nil {
			return nil, false, recoveryNotFoundErr(lang)
		}
		if !cur.CreatedAt.Equal(expected.DocCreatedAt) {
			return nil, false, recoveryStaleErr(lang)
		}
		if !cur.ArchivedAt.IsZero() && expected.Action != assistantwire.RolePipelineRecoveryActionArchive {
			return nil, false, actionNotAllowedErr(lang)
		}
		if found, err := compactedRecovery(cur, expected.Key, expected.Action, lang); found {
			return cur, err == nil, err
		}
		idx := recoveryOpIndex(cur, expected)
		if idx < 0 {
			return nil, false, recoveryStaleErr(lang)
		}
		op := cur.RecoveryOps[idx]
		if !op.Pending {
			if op.Stale {
				return cur, false, recoveryStaleErr(lang)
			}
			if err := stageDeliveryOutcome(cur, op, lang); err != nil {
				return cur, false, err
			}
			return cur, true, nil
		}
		if claimReady(op, now) {
			return nil, false, nil
		}
		if op.ClaimedAt.IsZero() && now.Before(op.NudgeRetryAt) || time.Now().After(deadline) {
			return nil, false, recoveryInProgressErr(lang)
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func recoveryEffectDone(cur *assistantwire.RolePipeline, op assistantwire.RolePipelineRecoveryOp, facts TaskFacts) bool {
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock:
		return !op.DeliveredAt.IsZero() && op.DeliveredSession != ""
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		return cur.ReceiptNudge != nil && cur.ReceiptNudge.LastKey == op.EffectKey && !cur.ReceiptNudge.SentAt.IsZero()
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		return !factsBlockAuto(facts)
	}
	return false
}

func performRecoverySideEffect(ctx context.Context, host RecoverHost, todoID string, p *assistantwire.RolePipeline,
	op assistantwire.RolePipelineRecoveryOp, now time.Time, lang string) error {
	if !op.DeliveredAt.IsZero() && op.DeliveredSession != "" {
		// The worker may already have reported and advanced the stage. The
		// original receipt is sufficient to settle its operation.
		return nil
	}
	if !recoveryTargetMatches(p, op) {
		return errRecoveryStale
	}
	// A submitted reminder can be confirmed even while the task is held.
	// A guarded retry must still pass the device's live observation.
	if op.Action == assistantwire.RolePipelineRecoveryActionNudgeReceipt && (op.NudgeDispatching || manualNudgeAwaitingReceipt(&op)) && !recoveryEffectDone(p, op, TaskFacts{}) {
		return host.NudgeReceipt(ctx, todoID, op, now)
	}
	facts := host.TaskFacts(ctx, todoID)
	if facts.ReadFailed {
		return ErrTaskFactsUnavailable
	}
	facts.Lang = lang
	if recoveryEffectDone(p, op, facts) {
		return nil
	}
	switch op.Action {
	case assistantwire.RolePipelineRecoveryActionArchive:
		return nil
	case assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock:
		if awaitingStageReceipt(p, op) {
			return recoveryInProgressErr(lang)
		}
		if p.HandedOffToSupervisor || p.Delivery != nil && string(p.Delivery.Key) != op.EffectKey {
			return errRecoveryStale
		}
		bound, _ := StageSessionFor(p, p.Current)
		if op.DeliveryTarget != nil || bound.MachineID != op.MachineID || bound.SessionID != op.SessionID {
			// An older manager may have bound a new session without persisting a
			// receipt. Never turn that ambiguous start into a new send.
			return errRecoveryStale
		}
		if factsBlockAuto(facts) {
			if taskFactsClosed(facts) {
				return errRecoveryStale
			}
			return ErrConflict
		}
		ctx = withPersonalRecoveryClaim(ctx, op.EffectKey, op.ClaimedAt)
		if keyed, ok := host.(KeyedRedispatchHost); ok {
			return keyed.RedispatchWithKey(ctx, todoID, p, op.EffectKey, now)
		}
		return host.Redispatch(ctx, todoID, p, now)
	case assistantwire.RolePipelineRecoveryActionRetryStart:
		if facts.Waiting && !facts.StartFailed && !taskFactsClosed(facts) {
			// A wait alone cannot prove this retry has already reopened the task.
			return ErrConflict
		}
		if taskFactsClosed(facts) || facts.Waiting || facts.OwnerHeld || facts.DecisionOpen ||
			op.StartFailedAt.IsZero() || !op.StartFailedAt.Equal(facts.StartFailedAt) {
			return errRecoveryStale
		}
		if facts.SessionActive {
			return actionNotAllowedErr(lang)
		}
		latest, err := host.Load(ctx, todoID)
		if err != nil {
			return err
		}
		idx := recoveryOpIndex(latest, op)
		if idx < 0 || !latest.RecoveryOps[idx].Pending || !latest.RecoveryOps[idx].ClaimedAt.Equal(op.ClaimedAt) ||
			!recoveryTargetMatches(latest, op) || latest.Delivery != nil || latest.PersonalTurn != nil {
			return errRecoveryStale
		}
		started, err := host.RetryStart(ctx, todoID, op.StartFailedAt)
		if err != nil {
			return err
		}
		if !started {
			return actionNotAllowedErr(lang)
		}
		return nil
	case assistantwire.RolePipelineRecoveryActionNudgeReceipt:
		if facts.receiptUnknown && !factsBlockReminder(facts) {
			return ErrTaskFactsUnavailable
		}
		if !manualNudgeAllowed(p, facts) {
			return errRecoveryStale
		}
		return host.NudgeReceipt(ctx, todoID, op, now)
	case assistantwire.RolePipelineRecoveryActionHandoffSupervisor:
		if !p.HandedOffToSupervisor || p.Supervisor == "" || p.Supervisor != op.Supervisor {
			return errRecoveryStale
		}
		if autoHandOverOp(&op) {
			if taskFactsClosed(facts) || host.Supervisor(ctx, todoID) != op.Supervisor {
				return errRecoveryStale // handOverNotStarted looks who has it now
			}
			if factsBlockReminder(facts) {
				return ErrConflict // something of the owner's came up before the message went out
			}
		}
		return host.NotifySupervisor(ctx, todoID, p, op.EffectKey, op.Note, firstTried(p, op))
	case assistantwire.RolePipelineRecoveryActionSkipReview:
		return host.SkipReview(ctx, todoID, p, now)
	default:
		return invalidActionErr(lang)
	}
}

// finishRecoveryOp retires the previous seats even if a later retry has already
// superseded this dispatch. The cleanup receipt survives unrelated dispatch failures.
func finishRecoveryOp(ctx context.Context, host RecoverHost, todoID, key string, claimed *assistantwire.RolePipeline,
	now time.Time, lang string, fresh bool) (*assistantwire.RolePipeline, bool, error) {
	idx := findRecoveryOp(claimed, key)
	if idx < 0 {
		return nil, false, recoveryStaleErr(lang)
	}
	op := claimed.RecoveryOps[idx]
	cur, err := host.Load(ctx, todoID)
	if err != nil {
		releaseRecoveryClaim(ctx, host, todoID, op, now, false)
		return nil, false, err
	}
	idx = recoveryOpIndex(cur, op)
	if idx < 0 || !cur.RecoveryOps[idx].Pending || !cur.RecoveryOps[idx].ClaimedAt.Equal(op.ClaimedAt) {
		return nil, false, recoveryStaleErr(lang)
	}
	op = cur.RecoveryOps[idx]
	if len(op.RetiredSeats) > 0 && op.SeatsReleasedAt.IsZero() {
		err = host.ReleaseSeats(ctx, todoID, op.RetiredSeats)
		if err == nil {
			cur, err = updateRecoveryOp(ctx, host, todoID, op, now, func(_ *assistantwire.RolePipeline, current *assistantwire.RolePipelineRecoveryOp) error {
				current.SeatsReleasedAt = now
				return nil
			})
		}
		if err != nil {
			releaseRecoveryClaim(ctx, host, todoID, op, now, false)
			return nil, false, localizeRecoveryError(err, lang)
		}
		idx = recoveryOpIndex(cur, op)
		if idx < 0 {
			return nil, false, recoveryStaleErr(lang)
		}
		op = cur.RecoveryOps[idx]
	}
	if err := performRecoverySideEffect(ctx, host, todoID, cur, op, now, lang); err != nil {
		stale := errors.Is(err, errRecoveryStale) || errors.Is(err, ErrNotAllowed)
		releaseRecoveryClaim(ctx, host, todoID, op, now, stale)
		return nil, false, localizeRecoveryError(err, lang)
	}
	latest, err := completeRecoveryOp(ctx, host, todoID, op, now)
	if err != nil {
		releaseRecoveryClaim(ctx, host, todoID, op, now, false)
		return nil, false, localizeRecoveryError(err, lang)
	}
	return latest, !fresh, nil
}

// Recover applies one recovery request with compare-and-set and runs the dispatch, reminder or start retry the action
// requires. A stale expected_revision is refused without writing. Side-effect execution is leased to exactly one
// caller by compare-and-set; same-key replays wait for or observe that single execution instead of running it again.
// The operation persists its target document/stage and stable effect key so a pending operation can never act on a
// later stage or send under a new key.
func Recover(ctx context.Context, host RecoverHost, todoID string, in assistantwire.RolePipelineRecoverRequest, now time.Time) (*assistantwire.RolePipeline, bool, error) {
	lang := host.Lang(ctx)
	userKey := in.IdempotencyKey
	if strings.IndexByte(userKey, 0) >= 0 {
		return nil, false, localizeRecoveryError(ErrInvalid, lang)
	}
	if !in.Action.Valid() {
		return nil, false, invalidActionErr(lang)
	}
	key := userKey
	if key == "" {
		key = string(proto.NewStartIdempotencyKey(now))
	}
	fresh := false
	var original time.Time
	var observed *assistantwire.RolePipelineRecoveryOp
	var dispatchTarget recoveryDispatchTarget
	for attempt := 0; attempt < 32; attempt++ {
		p, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, false, err
		}
		if p == nil {
			return nil, false, recoveryNotFoundErr(lang)
		}
		if attempt == 0 {
			original = p.CreatedAt
			dispatchTarget = observedRecoveryDispatch(p)
		}
		if !p.CreatedAt.Equal(original) {
			return nil, false, recoveryStaleErr(lang)
		}
		if !p.ArchivedAt.IsZero() && in.Action != assistantwire.RolePipelineRecoveryActionArchive {
			return nil, false, actionNotAllowedErr(lang)
		}
		if found, err := compactedRecovery(p, key, in.Action, lang); found {
			return p, err == nil, err
		}
		if observed != nil && recoveryOpIndex(p, *observed) < 0 {
			return nil, false, recoveryStaleErr(lang)
		}
		if idx := findRecoveryOp(p, key); idx >= 0 {
			op := p.RecoveryOps[idx]
			observed = &op
			if op.Action != in.Action {
				return nil, false, actionNotAllowedErr(lang)
			}
			if !op.Pending {
				if op.Stale {
					return p, false, recoveryStaleErr(lang)
				}
				if err := stageDeliveryOutcome(p, op, lang); err != nil {
					return p, false, err
				}
				return p, true, nil
			}
			if awaitingStageReceipt(p, op) {
				return p, false, recoveryInProgressErr(lang)
			}
			if claimReady(op, now) {
				claimed, cerr := claimRecoveryOp(ctx, host, todoID, op, now)
				if errors.Is(cerr, ErrConflict) {
					continue
				}
				if cerr != nil {
					return nil, false, localizeRecoveryError(cerr, lang)
				}
				return finishRecoveryOp(ctx, host, todoID, key, claimed, now, lang, fresh)
			}
			cur, done, werr := waitRecoveryOp(ctx, host, todoID, op, now, lang)
			if werr != nil {
				return nil, false, werr
			}
			if done {
				return cur, true, nil
			}
			continue
		}
		if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
			return nil, false, staleRevisionErr(lang)
		}
		if (in.Action == assistantwire.RolePipelineRecoveryActionRetryStage || in.Action == assistantwire.RolePipelineRecoveryActionUnblock) &&
			observedRecoveryDispatch(p) != dispatchTarget {
			return nil, false, recoveryStaleErr(lang)
		}
		facts := host.TaskFacts(ctx, todoID)
		facts.Lang = lang
		oldSeats := []assistantwire.RolePipelineVerifySeat(nil)
		if p.Current >= 0 && p.Current < len(p.Stages) {
			oldSeats = append(oldSeats, p.Stages[p.Current].VerifySeats...)
		}
		res, rerr := ApplyRecovery(p, in, facts, now)
		if rerr != nil {
			return nil, false, rerr
		}
		if res.Replayed || !res.Changed {
			return p, res.Replayed, nil
		}
		next := p
		op := newRecoveryOp(next, in, res, oldSeats, now)
		op.Key = key
		recordPendingRecovery(next, op)
		_, serr := host.Save(ctx, next, next.Revision, now)
		if errors.Is(serr, ErrConflict) {
			continue
		}
		if serr != nil {
			return nil, false, serr
		}
		fresh = true
		observed = &op
	}
	return nil, false, recoveryInProgressErr(lang)
}

// SkipReviewAllowed reports whether a pipeline can have its review skipped: a genuine passed completion or an
// honestly accepted unpassed closure, never an archived or still-open document.
func SkipReviewAllowed(p *assistantwire.RolePipeline) bool {
	return p != nil && p.ArchivedAt.IsZero() && (p.State == assistantwire.RolePipelineCompleted ||
		p.State == assistantwire.RolePipelineCancelled && p.ClosedReason == assistantwire.RolePipelineClosedTaskAccepted)
}

// ReconcileRecovery resumes or abandons pending recovery operations on startup and during the periodic sweep. An
// operation whose lease is still live is left to its owner. A stage that did not start goes to the supervisor here.
func ReconcileRecovery(ctx context.Context, host RecoverHost, todoID string, now time.Time) error {
	p, err := host.Load(ctx, todoID)
	if err != nil || p == nil {
		return err
	}
	var errs []error
	if len(p.RetiredSeats) > 0 {
		if next, err := reconcileRetiredSeats(ctx, host, todoID, p, now); err != nil {
			errs = append(errs, err)
		} else {
			p = next
		}
	}
	for _, op := range p.RecoveryOps {
		if !op.Pending || op.Stale {
			continue
		}
		if awaitingStageReceipt(p, op) {
			if p.Delivery != nil && string(p.Delivery.Key) == op.EffectKey && (p.Delivery.SendPending) {
				reset, rerr := resetUnsubmittedRecoveryDelivery(ctx, host, todoID, op, now)
				if rerr != nil {
					errs = append(errs, rerr)
					continue
				}
				if reset != nil {
					p = reset
				}
			} else if p.PersonalTurn != nil && p.PersonalTurn.SendPending && p.PersonalTurn.RecoveryKey == op.EffectKey && p.PersonalTurn.SessionKey == "" {
				if !claimReady(op, now) {
					continue
				}
				reset, rerr := resetUnsubmittedPersonalTurn(ctx, host, todoID, op, now)
				if rerr != nil {
					errs = append(errs, rerr)
					continue
				}
				if reset == nil || awaitingStageReceipt(reset, op) {
					continue // the original goroutine committed SendPending=false concurrently
				}
				if idx := recoveryOpIndex(reset, op); idx < 0 || !reset.RecoveryOps[idx].Pending || reset.RecoveryOps[idx].Stale {
					p = reset
					continue
				}
				p = reset
			} else {
				continue // the delivery or committed personal turn owns the outstanding attempt
			}
		}
		if !claimReady(op, now) {
			continue
		}
		claimed, err := claimRecoveryOp(ctx, host, todoID, op, now)
		if err != nil {
			errs = append(errs, localizeRecoveryError(err, host.Lang(ctx)))
			continue
		}
		if _, _, err := finishRecoveryOp(ctx, host, todoID, op.Key, claimed, now, host.Lang(ctx), false); err != nil {
			errs = append(errs, err)
		}
	}
	if mayHandOver(p) {
		errs = append(errs, handOverNotStarted(ctx, host, todoID, p, now))
	}
	return errors.Join(errs...)
}

func resetUnsubmittedPersonalTurn(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	for attempt := 0; attempt < casAttempts; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil || cur == nil {
			return nil, err
		}
		if cur.PersonalTurn == nil || !cur.PersonalTurn.SendPending ||
			cur.PersonalTurn.RecoveryKey != expected.EffectKey || cur.PersonalTurn.SessionKey != "" {
			return cur, nil
		}
		next := Clone(cur)
		next.PersonalTurn = nil
		if cur.HandedOffToSupervisor {
			if idx := recoveryOpIndex(next, expected); idx >= 0 && next.RecoveryOps[idx].Pending && next.RecoveryOps[idx].DeliveredAt.IsZero() {
				next.RecoveryOps[idx].Pending, next.RecoveryOps[idx].Stale = false, true
				next.RecoveryOps[idx].ClaimedAt, next.RecoveryOps[idx].ClaimUntil = time.Time{}, time.Time{}
			}
		}
		saved, err := host.Save(ctx, next, cur.Revision, now)
		if !errors.Is(err, ErrConflict) {
			return saved, err
		}
	}
	return nil, ErrConflict
}

func resetUnsubmittedRecoveryDelivery(ctx context.Context, host RecoverHost, todoID string, expected assistantwire.RolePipelineRecoveryOp, now time.Time) (*assistantwire.RolePipeline, error) {
	for attempt := 0; attempt < 8; attempt++ {
		cur, err := host.Load(ctx, todoID)
		if err != nil || cur == nil {
			return nil, err
		}
		if cur.Delivery == nil || string(cur.Delivery.Key) != expected.EffectKey ||
			!cur.Delivery.SendPending {
			return cur, nil
		}
		next := Clone(cur)
		if idx := recoveryOpIndex(next, expected); idx >= 0 {
			next.RecoveryOps[idx].DeliveryTarget = nil
		}
		next.Delivery = nil
		saved, err := host.Save(ctx, next, cur.Revision, now)
		if !errors.Is(err, ErrConflict) {
			return saved, err
		}
	}
	return nil, ErrConflict
}
