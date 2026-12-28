package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type decisionLinkKey struct{}

type decisionLink struct {
	linkedAt          time.Time
	temporaryLinkedAt time.Time
	current           func(ctx context.Context, entity string) bool
	list              func(context.Context, string) []proto.Session
}

// WithDecisionLink supplies the active membership and authoritative session inventory for a linked address.
func WithDecisionLink(ctx context.Context, at time.Time, current func(context.Context, string) bool, list func(context.Context, string) []proto.Session) context.Context {
	return context.WithValue(ctx, decisionLinkKey{}, decisionLink{linkedAt: at.Truncate(time.Microsecond), current: current, list: list})
}

// WithTemporaryDecisionLink marks the active decision link in ctx as a temporary controlled relink at generation at.
func WithTemporaryDecisionLink(ctx context.Context, at time.Time) context.Context {
	link, ok := ctx.Value(decisionLinkKey{}).(decisionLink)
	if !ok || at.IsZero() {
		return ctx
	}
	link.temporaryLinkedAt = at.Truncate(time.Microsecond)
	return context.WithValue(ctx, decisionLinkKey{}, link)
}

func IsAGYDecisionAddress(id string) bool { return strings.HasPrefix(id, "agy-") }

func (r decisionAnswerReceipt) MatchesLink(at time.Time) bool {
	t := at.Truncate(time.Microsecond)
	if !r.TemporaryLinkedAt.IsZero() && r.TemporaryLinkedAt.Equal(t) {
		return true
	}
	if r.ProbeLinkedAt.IsZero() {
		return !r.BindingPending // old unbound receipts cannot establish ownership of a recycled address
	}
	return r.ProbeLinkedAt.Equal(t)
}

func (r decisionAnswerReceipt) originalEntity() string {
	return cmp.Or(string(r.Resume.Entity), r.recipientEntity())
}

// OriginalEntity returns the corroborated original entity ID bound to r, if any.
func (r decisionAnswerReceipt) OriginalEntity() string { return r.originalEntity() }

// NeedsTemporaryCleanup reports whether a settled refusal or an unsubmitted ownership-blocked receipt
// still owns a temporary controlled relink to release at its exact generation.
func (r *decisionAnswerReceipt) NeedsTemporaryCleanup() bool {
	return r != nil && !r.TemporaryLinkedAt.IsZero() && r.ProbeMachine != "" && r.ProbeSession != "" &&
		(r.Delivery == "none" || r.OwnershipBlocked && r.Unsettled() && r.answerUnsubmitted())
}

// TemporaryLinkCleaned clears the temporary link marker after releasing its exact generation.
func (r decisionAnswerReceipt) TemporaryLinkCleaned(persist func(previous, next *DecisionAnswerReceipt) error) {
	if !r.TemporaryLinkedAt.IsZero() {
		next := r
		next.TemporaryLinkedAt = time.Time{}
		_ = persist(&r, &next)
	}
}

// CleanupTemporaryLink releases a receipt's temporary controlled relink generation and clears the marker on success.
func CleanupTemporaryLink(r *decisionAnswerReceipt, release func(machine, session string, at time.Time) error,
	persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) {
	if r != nil && r.NeedsTemporaryCleanup() && release(r.ProbeMachine, r.ProbeSession, r.TemporaryLinkedAt) == nil {
		r.TemporaryLinkCleaned(persist)
	}
}

// HandbackReasonFor builds the handback reason callback for a decision receipt.
func (r *decisionAnswerReceipt) HandbackReasonFor(unavailable func(error) bool, reason func(error) string) func(error, proto.SessionDeliveryState) string {
	return func(cause error, phase proto.SessionDeliveryState) string {
		if r.MayHandBack(phase, unavailable(cause)) {
			return reason(cause)
		}
		return ""
	}
}

func (r decisionAnswerReceipt) NeedsLinkCheck() bool {
	return !r.ProbeLinkedAt.IsZero() || r.BindingPending && IsAGYDecisionAddress(r.ProbeSession)
}

const (
	decisionLinkValid = iota
	decisionLinkIndeterminate
	decisionLinkConflict
)

func (r decisionAnswerReceipt) verifyLink(ctx context.Context) int {
	if !r.NeedsLinkCheck() {
		return decisionLinkValid
	}
	link, ok := ctx.Value(decisionLinkKey{}).(decisionLink)
	if !ok {
		return decisionLinkIndeterminate
	}
	if !r.MatchesLink(link.linkedAt) || !link.owned(ctx, r.originalEntity()) {
		return decisionLinkConflict
	}
	return decisionLinkValid
}

func (r decisionAnswerReceipt) verifyDispatchLink(ctx context.Context) int {
	if !r.NeedsLinkCheck() {
		return decisionLinkValid
	}
	link, ok := ctx.Value(decisionLinkKey{}).(decisionLink)
	if !ok {
		return decisionLinkIndeterminate
	}
	entity := r.originalEntity()
	if !r.MatchesLink(link.linkedAt) || !link.owned(ctx, entity) {
		return decisionLinkConflict
	}
	recip := r.recipientEntity()
	if recip == "" {
		return decisionLinkIndeterminate
	}
	if recip != entity && !link.owned(ctx, recip) {
		return decisionLinkConflict
	}
	if _, found := OriginalDecisionSession(link.list(ctx, r.ProbeMachine), r.ProbeMachine, r.ProbeSession, recip); !found {
		return decisionLinkIndeterminate
	}
	if !link.owned(ctx, recip) {
		return decisionLinkConflict
	}
	return decisionLinkValid
}

func (r decisionAnswerReceipt) checkLink(ctx context.Context) bool {
	return r.verifyLink(ctx) == decisionLinkValid
}

func (link decisionLink) owned(ctx context.Context, entity string) bool {
	return !link.linkedAt.IsZero() && link.current != nil && link.current(ctx, entity)
}

func (link decisionLink) confirms(ctx context.Context, machine, address, entity string) bool {
	if entity == "" || !link.owned(ctx, entity) {
		return false
	}
	_, ok := OriginalDecisionSession(link.list(ctx, machine), machine, address, entity)
	return ok && link.owned(ctx, entity)
}

// RetryTarget can present an unbound stopped address to local preflight. It
// conveys no permission to wake or send. That requires corroborated identity.
func (r decisionAnswerReceipt) RetryTarget(agents []proto.Session) (proto.Session, bool) {
	if row, ok := r.OriginalTarget(agents); ok {
		return row, true
	}
	if r.BindingPending && r.Resume.Required && r.Resume.Entity == "" {
		row, ok := proto.UniqueSessionNamed(agents, r.ProbeMachine, r.ProbeSession)
		if ok && !row.IsSubagent && !row.IsDeleted() && !CanReceiveOwnerAnswer(row) {
			return row, true
		}
	}
	return proto.Session{}, false
}

// A claim was written locally, but membership changed before the first RPC.
func (p decisionProbe) dispatchStillCurrent(ctx context.Context, prior decisionAnswerReceipt) error {
	status := p.receipt.verifyDispatchLink(ctx)
	if status == decisionLinkValid {
		return nil
	}
	next := prior
	if status == decisionLinkConflict {
		next.markOwnershipBlocked()
	}
	if err := p.commit(next); err != nil {
		return err
	}
	return ErrDecisionResumePending
}

// SelectDecisionLink picks the task link represented by c, preferring an active
// exact match for AGY addresses so a released history row never shadows an active alias.
func SelectDecisionLink[T any](links []T, c proto.Session,
	meta func(T) (machine, session string, linkedAt time.Time, active, dismissed bool),
	names func(proto.Session, string) bool) (T, bool) {
	var alias T
	var aliasSession string
	var aliasAt time.Time
	var aliasActive bool
	aliases := 0
	agy := IsAGYDecisionAddress(c.SessionID)
	for _, a := range links {
		machine, session, linkedAt, active, dismissed := meta(a)
		if dismissed || machine != c.MachineID || !names(c, session) {
			continue
		}
		if session == c.SessionID && (!agy || active) {
			return a, true
		}
		if !agy || aliasSession == "" || active && (!aliasActive || linkedAt.After(aliasAt)) {
			alias, aliasSession, aliasAt, aliasActive = a, session, linkedAt, active
		}
		aliases++
	}
	return alias, aliases == 1 || agy && aliases > 0
}

// HasLinkGeneration reports whether any candidate matches the exact link generation at microsecond precision.
func HasLinkGeneration[T any](links []T, want time.Time, match func(T) (time.Time, bool)) bool {
	target := want.Truncate(time.Microsecond)
	for _, item := range links {
		if at, ok := match(item); ok && at.Truncate(time.Microsecond).Equal(target) {
			return true
		}
	}
	return false
}

// SendBook deduplicates concurrent decision-answer deliveries for the same ask round.
type SendBook struct{ running sync.Map }

func (b *SendBook) Begin(key string) bool { _, busy := b.running.LoadOrStore(key, true); return !busy }
func (b *SendBook) End(key string)        { b.running.Delete(key) }

func (b *SendBook) Schedule(key string, timeout time.Duration, run func(context.Context)) {
	if !b.Begin(key) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		defer b.End(key)
		run(ctx)
	}()
}

// ReceiptKey formats the ask-round decision ledger key.
func ReceiptKey(askedAt time.Time, layout string) string {
	return "todo:decision@" + askedAt.UTC().Format(layout)
}

// SendKey formats the per-round delivery deduplication key.
func SendKey(id string, askedAt time.Time) string {
	return id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
}

// DecisionProbeRetainsLink reports whether the durable decision receipt in ctx
// is still pending on link generation linkedAt and must not have that link rolled back.
func DecisionProbeRetainsLink(ctx context.Context, linkedAt time.Time, err error, terminal ...error) bool {
	if errors.Is(err, db.ErrTodoCompleted) || errors.Is(err, db.ErrTodoNotFound) {
		return false
	}
	for _, stop := range terminal {
		if stop != nil && errors.Is(err, stop) {
			return false
		}
	}
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok && p.receipt != nil && p.receipt.ProbeID != "" && !p.receipt.HandbackPending() && !p.receipt.OwnershipBlocked && p.receipt.MatchesLink(linkedAt)
}

// NextTemporaryLinkTime picks a microsecond-truncated relink timestamp strictly newer than prior link timestamps.
func NextTemporaryLinkTime(now, linkedAt time.Time, releasedAt *time.Time) time.Time {
	t := now.UTC().Truncate(time.Microsecond)
	if base := linkedAt.Truncate(time.Microsecond); !t.After(base) {
		t = base.Add(time.Microsecond)
	}
	if releasedAt != nil {
		if rel := releasedAt.Truncate(time.Microsecond); !t.After(rel) {
			t = rel.Add(time.Microsecond)
		}
	}
	return t
}

func sameOptLinkTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// HasExactLinkGeneration reports whether links contains a non-dismissed row for (mid, sid)
// matching the exact (linkedAt, releasedAt, dismissedAt) generation read before lock.
func HasExactLinkGeneration[T any](links []T, mid, sid string, wantLinkedAt time.Time, wantReleasedAt, wantDismissedAt *time.Time,
	meta func(T) (machine, session string, linkedAt time.Time, releasedAt, dismissedAt *time.Time)) bool {
	if wantDismissedAt != nil {
		return false
	}
	wantAt := wantLinkedAt.Truncate(time.Microsecond)
	for _, item := range links {
		m, s, at, rel, dis := meta(item)
		if m == mid && s == sid && dis == nil && at.Truncate(time.Microsecond).Equal(wantAt) && sameOptLinkTime(rel, wantReleasedAt) {
			return true
		}
	}
	return false
}

// DecisionEntityAddresses resolves every known address (sid, entity, extra aliases, and the authoritative
// inventory row's SessionID and Aliases) representing the same AGY entity on machine.
func DecisionEntityAddresses(agents []proto.Session, machine, sid, entity string, extra ...string) []string {
	addrs := make([]string, 0, 4+len(extra))
	add := func(id string) {
		if id != "" && !slices.Contains(addrs, id) {
			addrs = append(addrs, id)
		}
	}
	add(sid)
	add(entity)
	for _, id := range extra {
		add(id)
	}
	agy := IsAGYDecisionAddress(sid) || IsAGYDecisionAddress(entity)
	for _, id := range extra {
		agy = agy || IsAGYDecisionAddress(id)
	}
	if !agy {
		return addrs
	}
	for range 2 {
		before := len(addrs)
		for _, row := range agents {
			if row.MachineID != machine || row.IsSubagent || row.IsDeleted() {
				continue
			}
			rowEntity := DecisionEntity(row)
			matched := slices.Contains(addrs, row.SessionID) || rowEntity != "" && slices.Contains(addrs, rowEntity)
			if !matched {
				for _, alias := range row.Aliases() {
					if slices.Contains(addrs, alias) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
			add(row.SessionID)
			add(rowEntity)
			for _, alias := range row.Aliases() {
				add(alias)
			}
		}
		if len(addrs) == before {
			break
		}
	}
	return addrs
}

// HasActiveOrNewerEntityLink reports whether links holds an active open-task link or a newer link/release
// generation for any address in addrs (excluding skipSid) on machine mid.
func HasActiveOrNewerEntityLink[T any](links []T, open bool, mid string, addrs []string, skipSid string, wantLinkedAt time.Time, wantReleasedAt *time.Time,
	meta func(T) (machine, session string, linkedAt time.Time, releasedAt, dismissedAt *time.Time)) bool {
	wantAt := wantLinkedAt.Truncate(time.Microsecond)
	for _, item := range links {
		m, s, at, rel, dis := meta(item)
		if m != mid || s == skipSid || !slices.Contains(addrs, s) {
			continue
		}
		if open && rel == nil && dis == nil {
			return true
		}
		if at.Truncate(time.Microsecond).After(wantAt) ||
			rel != nil && rel.Truncate(time.Microsecond).After(wantAt) ||
			wantReleasedAt != nil && rel != nil && rel.Truncate(time.Microsecond).After(wantReleasedAt.Truncate(time.Microsecond)) {
			return true
		}
	}
	return false
}

// NewPendingReceipt constructs the initial durable pending receipt for a committed decision row.
func NewPendingReceipt(row db.TodoDecisionRow, relayText, answer, successorRuntime, decisionBlock string,
	askedAt time.Time, attestation *assistantwire.TodoOwnerAttestation) *DecisionAnswerReceipt {
	return &DecisionAnswerReceipt{
		Choice: row.Choice, RelayText: relayText, Answer: answer, ExecutionMode: row.ExecutionMode,
		SourceReason: row.Reason, SourceMessage: row.SourceMessage, SourceMachine: row.SourceMachine, SourceSession: row.SourceSession,
		Delivery: "pending", UpdatedAt: row.CreatedAt, DecisionAskedAt: askedAt, Attestation: attestation,
		SuccessorRuntime: successorRuntime, DecisionBlock: decisionBlock,
	}
}

// NewObservedReceipt constructs the initial verifying receipt for an observed owner reply.
func NewObservedReceipt(row *db.TodoDecisionRow, option, text string, askedAt time.Time) DecisionAnswerReceipt {
	return DecisionAnswerReceipt{
		Choice: row.Choice, Answer: option, RelayText: text, Observed: row, ExecutionMode: row.ExecutionMode,
		Delivery: Verifying, UpdatedAt: row.CreatedAt, DecisionAskedAt: askedAt,
	}
}

// VerifyRelinkGeneration verifies under the write lock that the target task is still open,
// still holds the exact released link generation read before lock, and no other task owns or has a newer generation
// for any address (pane, native UUID, or alias) in addrs.
func VerifyRelinkGeneration[T any](mid, sid string, addrs []string, wantMid, wantSid string, curExists, curDone bool, curLinks []T,
	wantLinkedAt time.Time, wantReleasedAt, wantDismissedAt *time.Time,
	otherTasks func(visit func(open bool, links []T) bool),
	meta func(T) (string, string, time.Time, *time.Time, *time.Time)) error {
	if wantMid != mid || wantSid != sid {
		return ErrDecisionResumePending
	}
	if !curExists {
		return db.ErrTodoNotFound
	}
	if curDone {
		return db.ErrTodoCompleted
	}
	if !HasExactLinkGeneration(curLinks, mid, sid, wantLinkedAt, wantReleasedAt, wantDismissedAt, meta) {
		return ErrDecisionResumePending
	}
	if HasActiveOrNewerEntityLink(curLinks, true, mid, addrs, sid, wantLinkedAt, wantReleasedAt, meta) {
		return ErrDecisionResumePending
	}
	claimed := false
	otherTasks(func(open bool, links []T) bool {
		if HasActiveOrNewerEntityLink(links, open, mid, addrs, "", wantLinkedAt, wantReleasedAt, meta) {
			claimed = true
			return false
		}
		return true
	})
	if claimed {
		return ErrDecisionResumePending
	}
	return nil
}

// VerifyDecisionEntityOwned verifies that the open task still owns (mid, sid) at wantLinkedAt (or at an
// in-flight pre-relink generation tempLinkedAt) and no other task actively owns or has a newer generation
// for any address (pane, native UUID, or alias) in addrs.
func VerifyDecisionEntityOwned[T any](mid, sid string, addrs []string, wantLinkedAt time.Time, curOpen bool, curLinks []T,
	otherTasks func(visit func(open bool, links []T) bool),
	meta func(T) (string, string, time.Time, *time.Time, *time.Time), tempLinkedAt ...time.Time) bool {
	if !curOpen || wantLinkedAt.IsZero() {
		return false
	}
	checkAt := wantLinkedAt
	matched := HasExactLinkGeneration(curLinks, mid, sid, wantLinkedAt, nil, nil, meta)
	if !matched && len(tempLinkedAt) > 0 && !tempLinkedAt[0].IsZero() {
		if HasExactLinkGeneration(curLinks, mid, sid, tempLinkedAt[0], nil, nil, meta) {
			matched, checkAt = true, tempLinkedAt[0]
		} else {
			// Crash Point 1: pre-relink intent persisted before DB relink committed; allow only if original released link is intact.
			wantAt := wantLinkedAt.Truncate(time.Microsecond)
			for _, item := range curLinks {
				m, s, at, rel, dis := meta(item)
				if m == mid && s == sid && dis == nil && rel != nil && at.Truncate(time.Microsecond).Equal(wantAt) {
					matched = true
					break
				}
			}
		}
	}
	if !matched {
		return false
	}
	if HasActiveOrNewerEntityLink(curLinks, false, mid, addrs, sid, checkAt, nil, meta) {
		return false
	}
	claimed := false
	otherTasks(func(open bool, links []T) bool {
		if HasActiveOrNewerEntityLink(links, open, mid, addrs, "", checkAt, nil, meta) {
			claimed = true
			return false
		}
		return true
	})
	return !claimed
}

// PrepareStoredReceipt validates a stored ask's receipt for replay against ask time at.
func PrepareStoredReceipt(r *DecisionAnswerReceipt, at time.Time, chosen, recommend string, agentText bool, staleErr, recordedErr error) (*DecisionAnswerReceipt, error) {
	if !r.MatchesAsk(at) {
		return r, staleErr
	}
	next, valid := r.Replay(chosen, recommend, agentText)
	if !valid {
		return next, recordedErr
	}
	return next, nil
}

// MapCommitError maps decision-commit storage errors into ask/decision domain errors.
func MapCommitError(err error, todoID, choice string, recorded func(string) error, staleErr, storeErr error, logf func(string, ...any)) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, db.ErrDecisionRecorded):
		return recorded(choice)
	case errors.Is(err, db.ErrTodoStateConflict):
		return staleErr
	case errors.Is(err, db.ErrTodoNotFound):
		return err
	default:
		logf("task %s: save answered decision: %v", todoID, err)
		return fmt.Errorf("%w: %w", storeErr, err)
	}
}

// ApplyDeliveryFailure updates receipt state for a non-handback transport failure and reports whether the round is blocked.
func ApplyDeliveryFailure(receipt *DecisionAnswerReceipt, nodeRefused bool, delivered, reason, localized string) bool {
	if receipt.Rejected() || !receipt.FeishuReply() && nodeRefused && delivered == "none" {
		receipt.Delivery, receipt.LastError = "blocked", reason
		return true
	}
	receipt.LastError = localized
	receipt.NeedsReconcile = receipt.ProbeID != "" || delivered != "none"
	return false
}

// ConfirmLegacyAgents probes pre-probe linked agents for legacy echo confirmation before retrying a decision.
func ConfirmLegacyAgents[T any](ctx context.Context, r *DecisionAnswerReceipt, agents []T, acceptedAt time.Time,
	meta func(T) (string, string, time.Time, *time.Time), key func(string) string,
	call func(context.Context, string, string, any, any) error, write func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) error {
	for _, agent := range agents {
		mid, sid, linkedAt, releasedAt := meta(agent)
		if linkedAt.After(acceptedAt) || releasedAt != nil && releasedAt.Before(acceptedAt) {
			continue
		}
		if err := r.ConfirmLegacy(ctx, mid, sid, key(sid), call, write); err != nil {
			return err
		}
	}
	return nil
}

// ResolveHandback normalizes the error for a pending handback or records a new handback obligation.
func (r *decisionAnswerReceipt) ResolveHandback(err error, lang i18n.Lang,
	handback func(error, proto.SessionDeliveryState) string,
	persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) (error, error) {
	if r.HandbackPending() {
		if r.LastError == "" {
			err = r.HandbackCause(lang)
		}
		return err, nil
	}
	if reason := handback(err, r.ProbePhase); reason != "" {
		if saveErr := r.RequestHandback(reason, persist); saveErr != nil {
			return nil, saveErr
		}
	}
	return err, nil
}

// CheckReplayChoice checks whether a replay request's choice matches the recorded choice.
func CheckReplayChoice(choice, recommend, recorded string, blocked bool, recordedErr, optionErr error) error {
	if cmp.Or(choice, recommend) == recorded {
		return nil
	}
	if blocked {
		return recordedErr
	}
	return optionErr
}

// CheckReplayAnswer verifies the recorded choice, full custom reply text (preventing clipped-Choice collisions), and
// any attached reply image digest. When a blocked round is resent via a choice-only Resend button (rawText == "" and
// digest == ""), it allows re-sending the already-persisted answer verbatim.
func CheckReplayAnswer(choice, rawText, recommend, recorded, recordedAnswer, recordedRelayText, digest, recordedDigest string, blocked bool, recordedErr, optionErr error) error {
	if err := CheckReplayChoice(choice, recommend, recorded, blocked, recordedErr, optionErr); err != nil {
		return err
	}
	if blocked && rawText == "" && digest == "" {
		return nil
	}
	if digest != recordedDigest {
		if blocked {
			return recordedErr
		}
		return optionErr
	}
	if recordedAnswer == "" && rawText != "" && strings.TrimSpace(rawText) != strings.TrimSpace(recordedRelayText) {
		if blocked {
			return recordedErr
		}
		return optionErr
	}
	return nil
}

// NeedsReplay reports whether a stored receipt still needs settlement, pipeline resume, temporary link cleanup, or hub retell.
func (r *decisionAnswerReceipt) NeedsReplay(retell time.Duration) bool {
	return r != nil && (r.Unsettled() || r.HandedUnconfirmed() || r.PipelineResumePending || r.NeedsTemporaryCleanup() || time.Since(r.UpdatedAt) < retell)
}

// InitDecisionRow populates default ID, ask key, timestamp, and source message on a decision row.
func InitDecisionRow(row *db.TodoDecisionRow, todoID, askID string, at time.Time, newID func() string) {
	if row.ID == "" {
		row.ID = newID()
	}
	row.TodoID, row.CreatedAt, row.AskID = todoID, at, askID
	if row.SourceMessage == "" {
		row.SourceMessage = askID
	}
}

// HandbackUnpreparedFeishu records a supervisor handback when a non-prepared Feishu reply needs retry.
func (r *decisionAnswerReceipt) HandbackUnpreparedFeishu(reason func(error) string,
	persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) (error, bool, error) {
	if !r.FeishuReply() || r.ProbePhase == proto.SessionDeliveryPrepared {
		return nil, false, nil
	}
	cause := i18n.Err("rpc-errors.not_delivered")
	if err := r.RequestHandback(reason(cause), persist); err != nil {
		return nil, true, err
	}
	return cause, true, nil
}

// SelectLiveDecisionWorker chooses the live worker for a direct (non-resume) receipt,
// or falls back to local refusal preflight when the original entity is stopped.
func SelectLiveDecisionWorker(r *decisionAnswerReceipt, live []proto.Session) (proto.Session, bool) {
	worker, ok := r.OriginalTarget(live)
	if !ok {
		return proto.Session{}, false
	}
	return PinDecisionSession(worker, r.ProbeSession), true
}

// CheckTodoGuard evaluates an optional task guard against a live lookup, mapping missing/failed checks to domain errors.
func CheckTodoGuard[T any](guard func(T) bool, lookup func() (T, bool)) error {
	if guard == nil {
		return nil
	}
	cur, ok := lookup()
	if !ok {
		return db.ErrTodoNotFound
	}
	if !guard(cur) {
		return db.ErrTodoCompleted
	}
	return nil
}

// PrepareUnlistedDecision records a direct prepared intent on an active AGY link when inventory has no uniquely routable row.
func PrepareUnlistedDecision[T any](links []T, activeAGY func(T) (string, string, bool),
	withLink func(T, proto.Session) context.Context, msgID func(string) string) error {
	for _, a := range links {
		mid, sid, ok := activeAGY(a)
		if !ok {
			continue
		}
		addr := proto.Session{MachineID: mid, SessionID: sid}
		return cmp.Or(PrepareDecisionRecipient(withLink(a, addr), addr, msgID(sid)), ErrDecisionResumePending)
	}
	return nil
}

// OtherRunningAgent finds another active linked session on the same machine that can still receive input.
func OtherRunningAgent[T any](links []T, c proto.Session,
	meta func(T) (machine, session string, inactive bool),
	names func(proto.Session, string) bool,
	resolve func(machine, session string) (proto.Session, bool),
	stopped func(proto.Session) bool) (int, bool) {
	for i, a := range links {
		machine, session, inactive := meta(a)
		if inactive || machine != c.MachineID || session == c.SessionID || names(c, session) {
			continue
		}
		row, ok := resolve(machine, session)
		if !ok || stopped(row) || !CanReceiveOwnerAnswer(row) {
			continue
		}
		return i, true
	}
	return -1, false
}

// SelectResumeCandidate picks the latest non-dismissed, non-subagent task link eligible for owner-answer resume.
func SelectResumeCandidate[T any](links []T,
	meta func(T) (machine, session, cwd, agent string, linkedAt time.Time, skip bool),
	resolve func(machine, session string) (proto.Session, bool)) (proto.Session, bool) {
	ordered := slices.Clone(links)
	slices.SortFunc(ordered, func(a, b T) int {
		_, _, _, _, at, _ := meta(a)
		_, _, _, _, bt, _ := meta(b)
		return bt.Compare(at)
	})
	for _, a := range ordered {
		machine, session, cwd, agent, _, skip := meta(a)
		if skip {
			continue
		}
		c, ok := resolve(machine, session)
		if !ok || c.IsSubagent {
			continue
		}
		c.MachineID = machine
		c.Cwd = cmp.Or(c.Cwd, cwd)
		c.Agent = cmp.Or(c.Agent, agent)
		return c, true
	}
	return proto.Session{}, false
}
