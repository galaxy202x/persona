package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// decisionAnswerReceipt is the durable outbox entry embedded in the answered ask. The ask round is its idempotency
// key. RelayText and Answer are kept so a manager restart retries exactly the words the owner approved, not a newly
// localized rendering of them.
type decisionAnswerReceipt struct {
	// Observed is the original owner answer. A supervisor relay must be
	// reconciled against the recipient and key selected before the first send.
	Observed              *db.TodoDecisionRow        `json:"observed_decision,omitempty"`
	ProbeMachine          string                     `json:"probe_machine,omitempty"`
	ProbeSession          string                     `json:"probe_session,omitempty"`
	ProbeID               string                     `json:"probe_id,omitempty"`
	ProbePhase            proto.SessionDeliveryState `json:"probe_phase,omitempty"`
	BindingPending        bool                       `json:"binding_pending,omitempty"`
	OwnershipBlocked      bool                       `json:"ownership_blocked,omitempty"`
	ProbeLinkedAt         time.Time                  `json:"probe_linked_at,omitzero"`
	TemporaryLinkedAt     time.Time                  `json:"temporary_linked_at,omitzero"`
	Resume                decisionResume             `json:"resume,omitzero"`
	GuardedRetry          bool                       `json:"guarded_retry,omitempty"`
	DecisionAskedAt       time.Time                  `json:"decision_asked_at,omitzero"`
	DecisionBlock         string                     `json:"decision_block,omitempty"`
	HandbackReason        string                     `json:"handback_reason,omitempty"`
	PipelineResumePending bool                       `json:"pipeline_resume_pending,omitempty"`
	ExecutionMode         string                     `json:"execution_mode,omitempty"`
	SuccessorRuntime      string                     `json:"successor_runtime,omitempty"`
	WithSuccessor         bool                       `json:"with_successor,omitempty"` // it left with a new Agent's start
	Choice                string                     `json:"choice"`
	Response              string                     `json:"response,omitempty"`
	RelayText             string                     `json:"relay_text"`
	Answer                string                     `json:"answer"`
	ImageCount            int                        `json:"image_count,omitempty"`
	ImageDigest           string                     `json:"image_digest,omitempty"`
	SourceReason          string                     `json:"source_reason,omitempty"`
	SourceMessage         string                     `json:"source_message,omitempty"`
	SourceMachine         string                     `json:"source_machine,omitempty"`
	SourceSession         string                     `json:"source_session,omitempty"`
	FeedItemID            string                     `json:"feed_item_id,omitempty"`
	Delivery              string                     `json:"delivery"`
	LastError             string                     `json:"last_error,omitempty"`
	// NeedsReconcile means the previous transport outcome may have reached the Agent. Replays must ask echo_status
	// before sending again; an unknown echo result leaves the answer pending rather than risking duplicate input.
	NeedsReconcile bool `json:"needs_reconcile,omitempty"`
	// Wait is what the sweeps saw since the answer was sent (decision_unconfirmed.go).
	Wait        decisionWait `json:"wait,omitzero"`
	UpdatedAt   time.Time    `json:"updated_at"`
	ConfirmedAt time.Time    `json:"confirmed_at,omitzero"`
	// Attestation is the owner's acceptance/deployment confirmation bound to this round's snapshot (#33743).
	Attestation *assistantwire.TodoOwnerAttestation `json:"attestation,omitempty"`
}

// DecisionAnswerReceipt is persisted alongside its ask round.
type DecisionAnswerReceipt = decisionAnswerReceipt

// Verifying marks an observed reply that still needs the decision ledger.
const Verifying = "verifying"

// answerUnsubmitted reports whether the answer send itself has definitely not been submitted.
// Wake submission or readiness is tracked separately from answer submission.
func (r decisionAnswerReceipt) answerUnsubmitted() bool {
	return !r.GuardedRetry &&
		(r.ProbeID == "" || r.ProbePhase == proto.SessionDeliveryPrepared || r.ProbePhase == proto.SessionDeliveryNotSent)
}

func (r *decisionAnswerReceipt) markOwnershipBlocked() {
	if r.OwnershipBlocked || r.HandbackPending() || r.phase() == proto.SessionDeliveryDelivered {
		return
	}
	r.OwnershipBlocked = true
	if r.answerUnsubmitted() && !r.Resume.Submitted && !r.Resume.Ready {
		r.BindingPending = true
	}
}

// Historical phases were written before the shared node receipt vocabulary.
func (r decisionAnswerReceipt) phase() proto.SessionDeliveryState {
	switch r.ProbePhase {
	case "accepted", "":
		return proto.SessionDeliveryQueued // old uncertain writes may only be confirmed
	case "confirmed":
		return proto.SessionDeliveryDelivered
	}
	return r.ProbePhase
}

type probeKey struct{}

type decisionProbe struct {
	receipt        *decisionAnswerReceipt
	persist        func(previous, next *DecisionAnswerReceipt) error
	retry          bool
	handbackReason func(error, proto.SessionDeliveryState) string
}

// WithProbe installs the persistence step for the final target selected by the
// task router. A restored intent is never rebound to a different worker or key.
func (r *decisionAnswerReceipt) WithProbe(ctx context.Context, persist func(previous, next *DecisionAnswerReceipt) error) context.Context {
	return r.WithHandbackProbe(ctx, persist, nil)
}

// WithHandbackProbe applies the route's disposition to a definitive refusal
// before its first durable write, including channels without a retry button.
func (r *decisionAnswerReceipt) WithHandbackProbe(ctx context.Context, persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error,
	handbackReason func(error, proto.SessionDeliveryState) string) context.Context {
	return context.WithValue(ctx, probeKey{}, decisionProbe{receipt: r, persist: persist, retry: r.ProbeID != "", handbackReason: handbackReason})
}

func PrepareDecisionRecipient(ctx context.Context, row proto.Session, msgID string) error {
	return prepareDecisionProbe(ctx, row.MachineID, row.SessionID, msgID, wireids.SessionID(DecisionEntity(row)), false)
}

func prepareDecisionProbe(ctx context.Context, machine, session, msgID string, entity wireids.SessionID, resume bool) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return nil
	}
	if machine == "" || session == "" || msgID == "" {
		return errors.New("decision relay is missing its target or message ID")
	}
	r := p.receipt
	if r.OwnershipBlocked {
		return ErrDecisionResumePending
	}
	link, _ := ctx.Value(decisionLinkKey{}).(decisionLink)
	agy := IsAGYDecisionAddress(session)
	alreadyBound := p.retry || r.ProbeID != ""
	if alreadyBound && r.Resume.Required && !agy && !resume {
		entity = wireids.SessionID(r.recipientEntity())
	}
	owned := !agy || link.owned(ctx, string(entity))
	ready := owned && entity != "" && (!agy || link.confirms(ctx, machine, session, string(entity)))
	if alreadyBound {
		if r.HandbackPending() || r.phase() == proto.SessionDeliveryDelivered || r.phase() == proto.SessionDeliveryQueued ||
			machine != r.ProbeMachine || session != r.ProbeSession || msgID != r.ProbeID ||
			resume && !r.Resume.Required {
			return errors.New("decision relay target changed")
		}
		if !owned {
			if err := r.BlockOwnership(p.persist); err != nil {
				return err
			}
			return ErrDecisionResumePending
		}
		if !r.checkLink(ctx) || !ready || string(entity) != r.originalEntity() {
			if r.BindingPending && !r.TemporaryLinkedAt.IsZero() && link.linkedAt.Equal(r.TemporaryLinkedAt) && !r.ProbeLinkedAt.Equal(r.TemporaryLinkedAt) {
				bound := *r
				bound.ProbeLinkedAt = r.TemporaryLinkedAt
				if err := p.commit(bound); err != nil {
					return err
				}
			}
			return ErrDecisionResumePending
		}
		if !r.BindingPending {
			return nil
		}
		// An unresolved address may be confirmed only by the same entity
		// observed before the first submission and in the same link generation.
		bound := *r
		bound.BindingPending = false
		if !link.linkedAt.IsZero() && r.MatchesLink(link.linkedAt) {
			bound.ProbeLinkedAt = link.linkedAt
		}
		if bound.TemporaryLinkedAt.IsZero() && !link.temporaryLinkedAt.IsZero() && link.temporaryLinkedAt.Equal(link.linkedAt) {
			bound.TemporaryLinkedAt = link.temporaryLinkedAt
		}
		return p.commit(bound)
	}
	intent := *r
	intent.ProbeMachine, intent.ProbeSession, intent.ProbeID = machine, session, msgID
	intent.Resume.Required, intent.Resume.Entity = resume, entity
	intent.ProbePhase, intent.NeedsReconcile = proto.SessionDeliveryPrepared, true
	intent.BindingPending, intent.OwnershipBlocked, intent.ProbeLinkedAt = !ready, !owned, link.linkedAt
	if !link.temporaryLinkedAt.IsZero() && link.temporaryLinkedAt.Equal(link.linkedAt) {
		intent.TemporaryLinkedAt = link.temporaryLinkedAt
	}
	var prior *decisionAnswerReceipt
	if r.Delivery != Verifying { // a card already committed the answer and its pending receipt together
		prior = r
	}
	if err := p.persist(prior, &intent); err != nil {
		return err
	}
	*r = intent
	if !ready {
		return ErrDecisionResumePending
	}
	return nil
}

// advance persists a copy and only changes the local send after the CAS.
func (p decisionProbe) advance(phase proto.SessionDeliveryState, cause error) error {
	next := *p.receipt
	if phase == proto.SessionDeliverySubmitted && p.receipt.phase().AwaitingReceipt() {
		next.GuardedRetry = true
	}
	next.ProbePhase = phase
	if phase == proto.SessionDeliverySubmitted {
		first := p.receipt.ProbePhase == proto.SessionDeliveryPrepared || next.Delivery == "blocked" // refused before, and sent again by the owner
		if first {
			next.Wait.Since = time.Time{}
		}
		next.Wait = decisionWait{Since: cmp.Or(next.Wait.Since, time.Now().UTC())}
	}
	// Commit the handback obligation with the first definitive rejection.
	// A crash here must never offer this answer to another worker.
	if rejected, ok := errors.AsType[*rpc.Error](cause); phase == proto.SessionDeliveryRejected && ok && rejected.Code == proto.CodeAgentStopped {
		return p.handback(next, rejected.Code)
	}
	if cause != nil && p.handbackReason != nil && (phase == proto.SessionDeliveryRejected ||
		phase == proto.SessionDeliveryNotSent && (!p.retry || next.FeishuReply())) {
		if reason := p.handbackReason(cause, phase); reason != "" {
			return p.receipt.RequestHandback(reason, p.persist)
		}
	}
	if next.Delivery == "blocked" && phase == proto.SessionDeliverySubmitted {
		next.Delivery, next.LastError = "pending", ""
	}
	if phase == proto.SessionDeliveryDelivered {
		next.ConfirmedAt = time.Now().UTC()
	}
	return p.commit(next)
}

func (p decisionProbe) commit(next decisionAnswerReceipt) error {
	prior := p.receipt
	if prior.Delivery == Verifying && prior.ProbeID == "" && !prior.HandbackPending() {
		prior = nil // a supervisor relay has no record until the router picks or rules out its recipient
	}
	if err := p.persist(prior, &next); err != nil {
		return err
	}
	*p.receipt = next
	return nil
}

// decisionEcho never treats unavailable transcript evidence as a negative confirmation.
func decisionEcho(ctx context.Context, machine, session, msgID string,
	call func(context.Context, string, string, any, any) error,
) proto.SessionEchoState {
	if machine == "" || session == "" || msgID == "" {
		return proto.EchoUnknown
	}
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var receipt proto.SessionEchoStatus
	err := call(probe, machine, proto.MethodSessionEchoStatus,
		proto.SessionEchoParams{SessionID: wireids.SessionID(session), ClientMsgID: wireids.ClientMsgID(msgID)}, &receipt)
	if err != nil {
		return proto.EchoUnknown
	}
	return receipt.State
}

// CommitAnswer keeps the ask and the ledger atomic when backed by Postgres.
// An in-memory store can only proceed after confirming its insert.
func CommitAnswer(ctx context.Context, store interface {
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
}, row db.TodoDecisionRow, answer any, fallback func() error, unavailable error) (db.TodoDecisionRow, bool, error) {
	if atomic, ok := store.(interface {
		CommitTodoDecisionAnswer(context.Context, db.TodoDecisionRow, any) (db.TodoDecisionRow, bool, error)
	}); ok {
		return atomic.CommitTodoDecisionAnswer(ctx, row, answer)
	}
	if store != nil {
		if first, err := store.InsertTodoDecision(ctx, row); err != nil || !first {
			return row, false, cmp.Or(err, unavailable)
		}
	}
	return row, true, fallback()
}

// RecordObservation retries only the original ledger insert. A conflict can be
// the result of the first insert succeeding before the receipt write failed.
func RecordObservation(ctx context.Context, store interface {
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}, row db.TodoDecisionRow) (bool, error) {
	if store == nil {
		return false, nil
	}
	first, err := store.InsertTodoDecision(ctx, row)
	if first || err != nil {
		return first, err
	}
	rows, err := store.ListTodoDecisions(ctx, row.TodoID, true)
	if err != nil {
		return false, err
	}
	for _, prior := range rows {
		if prior.ID == row.ID && prior.AskID == row.AskID && prior.Choice == row.Choice && prior.SupersededBy == "" {
			return false, nil
		}
	}
	return false, db.ErrDecisionRecorded
}

func (r *decisionAnswerReceipt) Unsettled() bool {
	return r != nil && (r.Delivery == "pending" || r.Delivery == Verifying)
}

func (r decisionAnswerReceipt) NotSent() bool {
	return r.phase() == proto.SessionDeliveryNotSent
}

func (r decisionAnswerReceipt) Rejected() bool {
	return r.phase() == proto.SessionDeliveryRejected
}

// HandbackPending reports that a stopped recipient still needs a supervisor. The
// delivery transitions to none after the exact ask reaches the outbox.
func (r *decisionAnswerReceipt) HandbackPending() bool {
	return r.Unsettled() && r.Rejected() && (r.HandbackReason == proto.CodeAgentStopped || r.HandbackReason == "resume_not_allowed" || r.HandbackReason == supervisorHandoff ||
		handoffTexts[r.HandbackReason] != "")
}

// AfterWriteFailure keeps stopped evidence and the original wake key when
// the store may have committed. The wake key is saved again before dispatch.
func (r *decisionAnswerReceipt) AfterWriteFailure(prior *DecisionAnswerReceipt) *DecisionAnswerReceipt {
	if r.HandbackPending() || r.Resume.Submitted && r.Resume.Key != "" && !r.Resume.Ready && prior != nil && prior.Resume.Key == "" {
		return r
	}
	return prior
}

func (r decisionAnswerReceipt) HandbackCause(lang i18n.Lang) error {
	if !r.HandbackPending() {
		return nil
	}
	// The router handles both as a stopped recipient, while the handback
	// retains the specific reason the original recipient cannot be reached.
	if text := handoffTexts[r.HandbackReason]; text != "" {
		return unconfirmedAnswer{errors.New(r.LastError), text}
	}
	if r.HandbackReason == supervisorHandoff {
		return errors.New(r.LastError)
	}
	key := "rpc-errors.agent_stopped"
	if r.HandbackReason == "resume_not_allowed" {
		key = "rpc-errors.resume_not_allowed"
	}
	return &rpc.Error{Code: proto.CodeAgentStopped, Message: i18n.T(lang, key)}
}

// Sweepable excludes owner-actionable refusals such as an open dialog.
func (r *decisionAnswerReceipt) Sweepable() bool {
	return r.Unsettled() && (!r.Rejected() || r.HandbackPending())
}

// InitialBindMatches reports whether a nil previous intent may replace r: an
// absent receipt, or the same unbound verifying receipt before its first target bind.
func (r *decisionAnswerReceipt) InitialBindMatches(next *decisionAnswerReceipt) bool {
	if r == nil {
		return true
	}
	return r.Delivery == Verifying && r.ProbeID == "" && !r.HandbackPending() &&
		next != nil && next.Delivery == Verifying && r.Observed != nil && next.Observed != nil &&
		r.Observed.ID != "" && r.Observed.AskID != "" &&
		r.Observed.ID == next.Observed.ID && r.Observed.AskID == next.Observed.AskID &&
		r.Choice == next.Choice && r.Answer == next.Answer && r.RelayText == next.RelayText && r.DecisionAskedAt.Equal(next.DecisionAskedAt)
}

// SameAttempt guards every intermediate write, including binding a previously
// unreadable pipeline on a later scan of this exact ask.
func (r *decisionAnswerReceipt) SameAttempt(prev *DecisionAnswerReceipt) bool {
	if r == nil || prev == nil {
		return r == prev
	}
	if !r.DecisionAskedAt.Equal(prev.DecisionAskedAt) || r.GuardedRetry != prev.GuardedRetry || r.HandbackReason != prev.HandbackReason || r.Resume != prev.Resume ||
		r.Choice != prev.Choice || r.Delivery != prev.Delivery || r.DecisionBlock != prev.DecisionBlock ||
		r.PipelineResumePending != prev.PipelineResumePending || r.ProbeID != prev.ProbeID || r.ProbePhase != prev.ProbePhase ||
		r.ProbeMachine != prev.ProbeMachine || r.ProbeSession != prev.ProbeSession || r.BindingPending != prev.BindingPending || r.OwnershipBlocked != prev.OwnershipBlocked || !r.ProbeLinkedAt.Equal(prev.ProbeLinkedAt) || !r.TemporaryLinkedAt.Equal(prev.TemporaryLinkedAt) || !r.UpdatedAt.Equal(prev.UpdatedAt) {
		return false
	}
	if prev.Observed != nil || r.Observed != nil {
		return r.CanFinish(prev)
	}
	return r.Answer == prev.Answer && r.RelayText == prev.RelayText
}

func (r decisionAnswerReceipt) MatchesAsk(asked time.Time) bool {
	return r.DecisionAskedAt.IsZero() || r.DecisionAskedAt.Equal(asked)
}

func (r decisionAnswerReceipt) ValidFor(id, ask string) bool {
	return r.Observed != nil && r.Observed.AskID == ask && r.Observed.TodoID == id && r.Observed.Choice == r.Choice
}

// CanFinish fences the post-delivery write against another answer from this round.
func (r *decisionAnswerReceipt) CanFinish(next *decisionAnswerReceipt) bool {
	if r == nil {
		return next == nil || next.Delivery == "none"
	}
	return r.Delivery == Verifying && next != nil && r.Observed != nil && next.Observed != nil && r.Observed.ID == next.Observed.ID &&
		r.ProbePhase == next.ProbePhase && r.ProbeMachine == next.ProbeMachine && r.ProbeSession == next.ProbeSession && r.ProbeID == next.ProbeID &&
		r.BindingPending == next.BindingPending && r.OwnershipBlocked == next.OwnershipBlocked && r.Resume.Entity == next.Resume.Entity && r.ProbeLinkedAt.Equal(next.ProbeLinkedAt) && r.TemporaryLinkedAt.Equal(next.TemporaryLinkedAt)
}

// AnsweredAt preserves the original owner action even when its ledger entry
// can only be committed much later. ConfirmedAt records delivery confirmation.
func (r *decisionAnswerReceipt) AnsweredAt(now time.Time) time.Time {
	if r != nil && r.Observed != nil && !r.Observed.CreatedAt.IsZero() {
		return r.Observed.CreatedAt
	}
	return now
}

// RecordedDelivery updates a committed card and selects the matching message
// for the owner. A refusal or handback never authorizes stage continuation.
func RecordedDelivery[T ~string](prior, next *DecisionAnswerReceipt, at time.Time, agent, recorded T) T {
	next.UpdatedAt = at
	next.PipelineResumePending = next.needsContinuation() &&
		(prior.PipelineResumePending || prior.Delivery != "sent")
	switch next.Delivery {
	case "sent":
		return agent
	case "none", "blocked":
		return recorded
	}
	return ""
}

// ObservedChoice keeps a supervisor handback visible as recorded even when
// the owner chose the recommended option. Only a direct answer that reached
// the worker can be displayed as delivered free text.
func ObservedChoice[T ~string](r DecisionAnswerReceipt, recommended string, agent, recorded T) (string, T) {
	switch {
	case r.Delivery == "none":
		return r.Choice, recorded
	case r.Answer == "":
		return r.Choice, agent
	case r.Answer == recommended:
		return "", ""
	}
	return r.Answer, ""
}

func (r *decisionAnswerReceipt) Settled(at time.Time) *decisionAnswerReceipt {
	if r == nil {
		return nil
	}
	receipt := *r
	receipt.UpdatedAt, receipt.PipelineResumePending = at, receipt.needsContinuation()
	if receipt.Delivery == "sent" {
		if receipt.ConfirmedAt.IsZero() {
			receipt.ConfirmedAt = at
		}
		receipt.TemporaryLinkedAt = time.Time{}
	}
	receipt.Observed, receipt.NeedsReconcile = nil, false
	return &receipt
}

// Replay repairs only a previously delivered receipt that stored the display
// choice alone. Never infer a resend payload or accept a mismatched pair.
func (r decisionAnswerReceipt) Replay(chosen, recommended string, text bool) (*decisionAnswerReceipt, bool) {
	if r.Delivery == "sent" && r.Attestation == nil && r.Answer == "" && r.RelayText == "" && r.ImageCount == 0 && r.Choice == chosen {
		if text {
			r.RelayText = r.Choice
		} else {
			r.Choice = cmp.Or(r.Choice, recommended)
			r.Answer = r.Choice
		}
	}
	if r.ImageCount > 0 {
		return &r, r.Answer == "" && r.ImageDigest != "" && r.Choice != ""
	}
	return &r, r.Choice == cmp.Or(r.Answer, strings.TrimSpace(r.RelayText))
}

// RequireUnrecorded refuses a new delivery when the same ask is already in the ledger.
func RequireUnrecorded(ctx context.Context, st interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}, id, ask string, recorded func(string) error, unavailable error) error {
	if st == nil {
		return nil
	}
	rows, err := st.ListTodoDecisions(ctx, id, true)
	if err != nil {
		return fmt.Errorf("%w: %w", unavailable, err)
	}
	for _, row := range rows {
		if row.AskID == ask {
			return recorded(row.Choice)
		}
	}
	return nil
}

// Outcome maps an internal observation to the owner-visible delivery outcome.
func (r decisionAnswerReceipt) Outcome() (string, error) {
	switch r.Delivery {
	case "pending", Verifying:
		return "pending", nil
	case "blocked", "none":
		if r.LastError != "" {
			return r.Delivery, errors.New(r.LastError)
		}
		return r.Delivery, nil
	}
	return "", nil
}

// ConfirmLegacy can only recover an older uncertain answer by a positive
// transcript match for its original deterministic message key. A negative
// result never entitles us to select another recipient or submit a send.
func (r *decisionAnswerReceipt) ConfirmLegacy(ctx context.Context, machine, session, msgID string,
	call func(context.Context, string, string, any, any) error, persist func(previous, next *DecisionAnswerReceipt) error,
) error {
	if r.Observed != nil || !r.NeedsReconcile || r.Delivery != "pending" || r.RelayText == "" ||
		r.ProbeID != "" || r.ProbeMachine != "" || r.ProbeSession != "" || r.ProbePhase != "" ||
		DecisionEntity(proto.Session{SessionID: session}) == "" ||
		decisionEcho(ctx, machine, session, msgID, call) != proto.EchoSeen {
		return nil
	}
	next := *r
	next.ProbeMachine, next.ProbeSession, next.ProbeID = machine, session, msgID
	next.ProbePhase, next.ConfirmedAt = proto.SessionDeliveryDelivered, time.Now().UTC()
	if err := persist(r, &next); err != nil {
		return err
	}
	*r = next
	return nil
}

// Observation distinguishes an accepted relay from an interrupted preparation.
// A prepared receipt is itself proof of no submission. The node legitimately
// has no record of a send interrupted before the submission transition.
func (r decisionAnswerReceipt) Observation(ctx context.Context, call func(context.Context, string, string, any, any) error) (confirmed, retry bool) {
	if r.HandbackPending() {
		return false, false
	}
	if r.OwnershipBlocked {
		if r.answerUnsubmitted() || !r.NeedsReconcile || r.ProbeMachine == "" || r.ProbeSession == "" || r.ProbeID == "" {
			return false, false
		}
		phase := r.phase()
		if r.GuardedRetry && (r.NotSent() || r.Rejected()) {
			phase = proto.SessionDeliveryUnknown
		}
		if phase.AwaitingReceipt() {
			phase = callerror.ReconcileSessionDelivery(phase, decisionEcho(ctx, r.ProbeMachine, r.recipientEntity(), r.ProbeID, call))
		}
		return phase == proto.SessionDeliveryDelivered, false
	}
	if !r.NeedsReconcile {
		return r.ProbeMachine == "" && r.ProbeSession == "" && r.ProbeID == "" && r.ProbePhase == "", false
	}
	if r.ProbeMachine == "" || r.ProbeSession == "" || r.ProbeID == "" {
		return false, false
	}
	phase := r.phase()
	if r.GuardedRetry && (r.NotSent() || r.Rejected()) {
		// The last guarded RPC did not write. It does not establish absence
		// of the original submission, so obtain fresh proof before retrying.
		phase = proto.SessionDeliveryUnknown
	}
	if phase.AwaitingReceipt() {
		phase = callerror.ReconcileSessionDelivery(phase, decisionEcho(ctx, r.ProbeMachine, r.recipientEntity(), r.ProbeID, call))
	}
	return phase == proto.SessionDeliveryDelivered, phase == proto.SessionDeliveryPrepared ||
		phase == proto.SessionDeliveryNotSent || phase == proto.SessionDeliveryRejected
}

// Bind replaces an unreadable snapshot only after the caller has validated
// the current ask, document, stage, round and occurrence.
func (r *decisionAnswerReceipt) Bind(block string, persist func(previous, next *DecisionAnswerReceipt) error) bool {
	if block == r.DecisionBlock {
		return true
	}
	next := *r
	next.DecisionBlock = block
	if persist(r, &next) != nil {
		return false
	}
	*r = next
	return true
}

// ResumeSettled consumes only the continuation obligation from the same
// delivery. A failed write leaves the marker available for the next sweep.
func (r decisionAnswerReceipt) ResumeSettled(persist func(previous, next *DecisionAnswerReceipt) error) {
	if r.PipelineResumePending {
		next := r
		next.PipelineResumePending = false
		_ = persist(&r, &next)
	}
}

// Confirm persists an exact echo before the ledger write. A later failure
// must not require the same transcript entry to remain available.
func (r *decisionAnswerReceipt) Confirm(persist func(previous, next *DecisionAnswerReceipt) error) error {
	if !r.NeedsReconcile || r.phase() == proto.SessionDeliveryDelivered {
		return nil
	}
	return (decisionProbe{receipt: r, persist: persist}).advance(proto.SessionDeliveryDelivered, nil)
}

// OriginalTarget restricts a prepared retry to the worker still linked to the task.
func (r decisionAnswerReceipt) OriginalTarget(agents []proto.Session) (proto.Session, bool) {
	return OriginalDecisionSession(agents, r.ProbeMachine, r.ProbeSession, r.originalEntity())
}

func (r decisionAnswerReceipt) RequiresRecipientCheck() bool {
	return !r.OwnershipBlocked && (r.Resume.Required || r.Resume.Entity != "" || IsAGYDecisionAddress(r.ProbeSession))
}

// DecisionEntity returns the native conversation ID even when a pane is the
// primary row. A pane with no unique native ID cannot be bound durably.
func DecisionEntity(row proto.Session) string {
	if !IsAGYDecisionAddress(row.SessionID) {
		return row.SessionID
	}
	entity := ""
	for _, id := range slices.Concat([]string{row.SessionID}, row.Aliases()) {
		raw, ok := strings.CutPrefix(id, "agy-")
		if !ok || len(raw) != 36 || uuid.Validate(raw) != nil {
			continue
		}
		if entity != "" && entity != id {
			return ""
		}
		entity = id
	}
	return entity
}

// OriginalDecisionSession verifies the bound address still names the exact recipient.
func OriginalDecisionSession(agents []proto.Session, machine, address, entity string) (proto.Session, bool) {
	target, found := proto.UniqueSessionNamed(agents, machine, address)
	if !found || entity == "" || target.IsSubagent || target.IsDeleted() || DecisionEntity(target) != entity {
		return proto.Session{}, false
	}
	owner, unique := proto.UniqueSessionNamed(agents, machine, entity)
	return target, unique && owner.SessionID == target.SessionID
}

func CheckDecisionRecipient(ctx context.Context, list func(context.Context, string) []proto.Session) error {
	if p, ok := ctx.Value(probeKey{}).(decisionProbe); ok {
		r := p.receipt
		if r.BindingPending || r.OwnershipBlocked {
			return ErrDecisionResumePending
		}
		switch r.verifyLink(ctx) {
		case decisionLinkConflict:
			if err := r.BlockOwnership(p.persist); err != nil {
				return err
			}
			return ErrDecisionResumePending
		case decisionLinkIndeterminate:
			return ErrDecisionResumePending
		}
		if r.recipientEntity() != r.ProbeSession || IsAGYDecisionAddress(r.ProbeSession) {
			if _, found := r.OriginalTarget(list(ctx, r.ProbeMachine)); !found {
				return ErrDecisionResumePending
			}
		}
	}
	return nil
}

// TaskDecisionEcho confirms the original message only while its address is still bound.
func TaskDecisionEcho(ctx context.Context, machine, session, key string, list func(context.Context, string) []proto.Session,
	call func(context.Context, string, string, any, any) error) bool {
	if key == "" || CheckDecisionRecipient(ctx, list) != nil {
		return false
	}
	if p, ok := ctx.Value(probeKey{}).(decisionProbe); ok {
		session = p.receipt.recipientEntity()
	}
	return decisionEcho(ctx, machine, session, key, call) == proto.EchoSeen
}

// RoutedAnswerBody records the task address and how the answer reached it.
func RoutedAnswerBody(ctx context.Context, row proto.Session, text, relay, answer string) map[string]string {
	body := map[string]string{"text": text, "machine_id": row.MachineID, "session_id": row.SessionID}
	if DecisionUsesResume(ctx) {
		body["delivery"] = "resumed_same_session"
	}
	if relay != "" {
		body["relay"] = relay
		if short := textfmt.Clip(textfmt.OneLine(answer), cardanswer.LineMax); short != "" {
			body["answer"] = short
		}
	}
	return body
}

// SendTaskMessage runs the same durable protocol for every ordinary decision
// reply. A queued submission stays tied to the original transcript probe.
func SendTaskMessage(ctx context.Context, machine, method string, params map[string]any,
	call func(context.Context, string, string, any, any) error, afterWrite func(string, error) error,
) error {
	return SendTaskMessageWithReceipt(ctx, machine, method, params, nil, call, afterWrite)
}

func SendTaskMessageWithReceipt(ctx context.Context, machine, method string, params map[string]any, reply *proto.SessionSendReceipt,
	call func(context.Context, string, string, any, any) error, afterWrite func(string, error) error,
) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		if reply == nil {
			return call(ctx, machine, method, params, nil)
		}
		return call(ctx, machine, method, params, reply)
	}
	if p.receipt.BindingPending || p.receipt.OwnershipBlocked {
		return ErrDecisionResumePending
	}
	if r := p.receipt; r.Resume.Required || r.Resume.Entity != "" {
		if r.Resume.Required && !r.Resume.Ready || machine != r.ProbeMachine || params["session_id"] != r.ProbeSession || params["client_msg_id"] != r.ProbeID {
			return afterWrite(method, errors.New("the original decision session is not ready for this answer"))
		}
		params = maps.Clone(params)
		params["session_id"] = r.recipientEntity()
	}
	wireMethod := method
	if p.receipt.GuardedRetry || p.receipt.phase().AwaitingReceipt() {
		// Have the node verify the same proof again at the write boundary.
		wireMethod = proto.MethodSessionSendUnseen
	}
	prior := *p.receipt
	if err := p.advance(proto.SessionDeliverySubmitted, nil); err != nil {
		return err
	}
	if err := p.dispatchStillCurrent(ctx, prior); err != nil {
		return err
	}
	if reply == nil {
		reply = new(proto.SessionSendReceipt)
	}
	err := call(ctx, machine, wireMethod, params, reply)
	phase := decisionDelivery(*reply, err)
	if phase == proto.SessionDeliveryRejected && err == nil {
		err = i18n.Err("rpc-errors.not_delivered")
	}
	if saveErr := p.advance(phase, err); saveErr != nil {
		return afterWrite(method, errors.Join(err, saveErr))
	}
	if phase == proto.SessionDeliveryDelivered {
		return nil
	}
	if phase == proto.SessionDeliveryQueued || phase == proto.SessionDeliveryUnknown && p.receipt.GuardedRetry {
		return afterWrite(method, errors.Join(err, errors.New("waiting for the original decision delivery")))
	}
	if err != nil {
		return err
	}
	if phase == proto.SessionDeliveryRejected || phase == proto.SessionDeliveryNotSent {
		return errors.New("the computer refused the decision answer")
	}
	return afterWrite(method, errors.New("decision answer awaits delivery confirmation"))
}

// refuseResume closes the wake and records the original ask's supervisor
// obligation in the same write. Never clear Submitted before that write:
// a crash could otherwise issue another wake before admitting the handback.
func (p decisionProbe) refuseResume(method string, err error, afterWrite func(string, error) error) error {
	reason := "resume_not_allowed"
	if refusal, ok := errors.AsType[*rpc.Error](err); ok && refusal.Code == proto.CodeAgentStopped {
		reason = proto.CodeAgentStopped
	}
	if saveErr := p.handback(*p.receipt, reason); saveErr != nil {
		return afterWrite(method, errors.Join(err, saveErr))
	}
	return err
}
