package codexq

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

var (
	ErrUnavailable    = i18n.Err("assistant-codex_delivery.unavailable_source")
	ErrTerminalReview = i18n.Err("assistant-codex_delivery.terminal_review")
	ErrTerminalOnly   = i18n.Err("assistant-codex_delivery.terminal_only")
	ErrQueued         = errors.New("the answer is queued")
	ErrUnconfirmed    = i18n.Err("assistant-codex_delivery.unconfirmed")
	ErrInvalidAnswer  = i18n.Err("assistant-codex_delivery.invalid_answer")
)

// ParseSyncPayload decodes a codex.interactions payload, rejecting native-evidence frames with nil interactions.
func ParseSyncPayload(params json.RawMessage) (proto.CodexInteractions, bool) {
	var p proto.CodexInteractions
	if json.Unmarshal(params, &p) != nil || p.NativeEvidence && p.Interactions == nil {
		return proto.CodexInteractions{}, false
	}
	return p, true
}

// StripNodeOwnedFields clears manager-owned display/policy fields on a node-reported Codex card.
func StripNodeOwnedFields(ix proto.Interaction) proto.Interaction {
	ix.AnswerState = proto.AnswerDelivery{}
	ix.LintReport, ix.DraftSHA256 = nil, ""
	return StripCardFields(ix)
}

// StripCardFields discards policy and display metadata before a card is routed.
func StripCardFields(ix proto.Interaction) proto.Interaction {
	ix.LoopPathsVerified, ix.WorkspaceWriteVerified, ix.ReadPathsVerified, ix.ExternalReadVerified = false, false, false, false
	ix.PlanSelfEntered = false
	ix.MirrorOf, ix.MirrorMain = "", false
	ix.TodoID = ""
	ix.Delegating, ix.Delegate, ix.PushLevel = false, nil, ""
	ix.ApprovalBatchID, ix.ApprovalItemID = "", ""
	ix.OwnerProposal, ix.NoExpiry = false, false
	ix.OwnerApprovalPhrases = nil
	ix.NoHandBack = false
	ix.RequiresReview = false
	ix.OutwardWrite = ix.OutwardWrite && ix.Kind == proto.IxPermission
	if ix.Kind != proto.IxPermission {
		ix.GatedCommand, ix.MessagePreview = nil, nil
	}
	ix.DecisionClass, ix.ContextView, ix.ReadOnlyCommand, ix.ReadPathsUnconfirmed = "", nil, false, false
	ix = ix.WithoutQuestionBodies()
	ix.SenderOptions, ix.DefaultSender = nil, ""
	return ix
}

// SameNativeCall reports whether two interactions denote the same native Codex question call occurrence.
func SameNativeCall(a, b proto.Interaction) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.ToolUseID == b.ToolUseID && a.CreatedAt.Equal(b.CreatedAt)
}

// MachineScopedID derives a deterministic per-machine ID when two machines clone the same Codex profile.
func MachineScopedID(raw, machine string) string {
	sum := sha256.Sum256([]byte(machine))
	return raw + "_m" + hex.EncodeToString(sum[:8])
}

// ResolveCollisions re-keys native Codex question IDs that collide with another machine's live or durable record,
// dropping entries whose durable lookup fails so partial storage errors do not hijack another machine's card.
func ResolveCollisions(
	machine string,
	listed map[string]proto.Interaction,
	liveMachine func(id string) (string, bool),
	loadRecord func(id string) (*db.InteractionRecord, error),
) map[string]*db.InteractionRecord {
	recs := make(map[string]*db.InteractionRecord)
	for raw, ix := range maps.Clone(listed) {
		if !ix.IsNativeCodexQuestion() {
			continue
		}
		existMachine, hasLive := liveMachine(raw)
		if hasLive && existMachine == machine {
			continue
		}
		var rec *db.InteractionRecord
		if loadRecord != nil && !hasLive {
			var err error
			rec, err = loadRecord(raw)
			if err != nil {
				delete(listed, raw)
				continue
			}
		}
		if hasLive && existMachine != machine || rec != nil && rec.Interaction.MachineID != machine {
			delete(listed, raw)
			ix.ID, ix.NodeQuestionID = MachineScopedID(raw, machine), proto.CodexQuestionID(raw)
			listed[ix.ID] = ix
			if _, scopedLive := liveMachine(ix.ID); loadRecord != nil && !scopedLive {
				var err error
				rec, err = loadRecord(ix.ID)
				if err != nil {
					delete(listed, ix.ID)
					continue
				}
			}
		}
		recs[ix.ID] = rec
	}
	return recs
}

// Outcome is the resolved terminal state of a native Codex question: derived from node rollout facts
// (EvaluateResult), from an answer the node confirmed (Settled), its session ending (SessionOver), or expiry. The
// zero Outcome has no status.
type Outcome struct {
	status      string
	by          string
	res         *proto.Resolution
	turnAborted bool
	yields      bool // SessionOver: waits out a delivery attempt that is at the node
}

// Settled is the outcome of an answer the node confirmed: its end status, who answered, and the answer kept.
func Settled(status, by string, res *proto.Resolution) Outcome {
	return Outcome{status: status, by: by, res: res}
}

// Status is the interaction's end status, "resolved", "cancelled" or "expired".
func (o Outcome) Status() string { return o.status }

// By is the end attribution recorded with the outcome.
func (o Outcome) By() string { return o.by }

// Resolution is the answer kept with the outcome, or nil.
func (o Outcome) Resolution() *proto.Resolution { return o.res }

// TurnAborted reports a withdrawal that may come from an interrupted turn rather than a definite close.
func (o Outcome) TurnAborted() bool { return o.turnAborted }

// EvaluateResult reconciles a pending native Codex question against reported rollout facts.
func EvaluateResult(ix proto.Interaction, intent *db.CodexQuestionIntent, facts []proto.CodexQuestionFact) (Outcome, bool) {
	answers := map[string]string{}
	var withdrawn, turnAborted bool
	for i, index := range ix.NativeQuestionIndices {
		var answered, closed, definitelyClosed bool
		for _, f := range facts {
			if string(f.SessionID) != ix.SessionID || string(f.CallID) != ix.ToolUseID || f.Index != index || !f.CreatedAt.Equal(ix.CreatedAt) {
				continue
			}
			if f.Answer != nil && !f.Withdrawn {
				answers[ix.Questions[i].Question] = *f.Answer
				answered = true
				break
			}
			if f.Withdrawn && f.Answer == nil {
				closed = true
				// Older nodes only say withdrawn. An authorized interrupt can
				// produce that observation before the actual answer is recorded.
				if f.WithdrawalReason == proto.CodexQuestionSuperseded || f.WithdrawalReason == proto.CodexQuestionRejected {
					definitelyClosed = true
				}
			}
		}
		if answered {
			continue
		}
		if !closed {
			return Outcome{}, false
		}
		withdrawn = true
		turnAborted = turnAborted || !definitelyClosed
	}
	if turnAborted && intent != nil && intent.InterruptAuthorized {
		return Outcome{}, false
	}
	if withdrawn {
		out := Outcome{status: "cancelled", by: db.EndedByWithdrawn, turnAborted: turnAborted}
		if len(answers) > 0 {
			out.res = &proto.Resolution{Answers: answers}
		}
		return out, true
	}
	if intent != nil && maps.Equal(answers, intent.Resolution.Answers) {
		r := intent.Resolution
		return Outcome{status: "resolved", by: intent.By, res: &r}, true
	}
	return Outcome{status: "resolved", by: db.EndedByTerminal, res: &proto.Resolution{Answers: answers}}, true
}

// DisplayInteraction overlays manager-owned delivery/source status onto a pending interaction copy.
func DisplayInteraction(ix proto.Interaction, delivery proto.AnswerDelivery, terminalOnly, sourceUnknown bool, waitReason string, interruptRequested, canSkip bool) proto.Interaction {
	ix.AnswerState = delivery
	ix.TerminalOnly = ix.TerminalOnly || terminalOnly
	if ix.IsNativeCodexQuestion() {
		// A terminal-only card refuses every answer but a hand-back, a skip included: offer none.
		ix.CanCancel = canSkip && !ix.TerminalOnly
	}
	ix.QuestionSourceUnavailable = sourceUnknown || ix.QuestionSourceUnavailable
	ix.AnswerWaitReason = waitReason
	ix.CanInterruptAnswer = ix.CanInterruptAnswer && delivery.IsQueued() && !interruptRequested
	return ix
}

// ValidateAnswer ensures every question in ix carries a non-blank answer in r.
func ValidateAnswer(ix proto.Interaction, r proto.Resolution) error {
	if len(ix.Questions) == 0 || len(r.Answers) != len(ix.Questions) {
		return ErrInvalidAnswer
	}
	for _, q := range ix.Questions {
		if strings.TrimSpace(r.Answers[q.Question]) == "" {
			return ErrInvalidAnswer
		}
	}
	return nil
}

// DeliveryParams constructs the node codex.answer RPC payload for a queued question answer.
func DeliveryParams(ix proto.Interaction, r proto.Resolution) map[string]any {
	params := map[string]any{
		"session_id": ix.SessionID, "id": cmp.Or(string(ix.NodeQuestionID), ix.ID), "created_at": ix.CreatedAt,
		"resolution": r, "wait_until_idle": true,
	}
	if ix.CanAnswerWorking || ix.CanInterruptAnswer {
		params["allow_native_question"] = true
	}
	return params
}

// WaitReason extracts the structured waiting reason from a CodexAnswerBusy RPC error.
func WaitReason(ix proto.Interaction, re *rpc.Error) string {
	reason := "busy"
	if !ix.CanAnswerWorking {
		reason = "older_peer"
	}
	if re != nil {
		var detail struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(re.Data, &detail)
		if detail.Reason != "" {
			reason = detail.Reason
		}
	}
	return reason
}

// PruneHistory removes announced/ended/answered Codex card markers older than ttl.
func PruneHistory(now time.Time, ttl time.Duration, announced, ended, answered map[string]time.Time) {
	for id, at := range announced {
		if now.Sub(at) > ttl {
			delete(announced, id)
		}
	}
	for id, at := range ended {
		if now.Sub(at) > ttl {
			delete(ended, id)
			delete(answered, id)
		}
	}
}

// DeliveryHooks is what the queued answer retry loop asks of the manager for one card.
type DeliveryHooks interface {
	// IsCurrent reports whether the manager still tracks this card.
	IsCurrent() bool
	// Show sends the card's current display state.
	Show()
	// CallNode sends one codex.answer attempt to the card's node.
	CallNode(ctx context.Context, params map[string]any) error
	// SetWait records why the answer waits and reports whether the reason changed.
	SetWait(reason string) bool
	// LogWait logs a changed wait reason.
	LogWait(reason string)
	// MarkFailure records a stopped delivery, including a native question awaiting its final receipt.
	MarkFailure(ctx context.Context, code string)
	// Finish ends the card with the answer, who gave it, and the failure code ("" once delivered).
	Finish(r proto.Resolution, by, failure string)
	// Rested is called after each attempt, once the card's slot is free again: an end that waited for the attempt's
	// result (SessionOver) can be asked for now.
	Rested()
}

const (
	answerRetryFirst  = time.Second
	answerRetryMax    = 30 * time.Second
	answerRetryParked = 5 * time.Minute
)

// This refusal persists until an interrupt, a card-list change, or expiry.
const waitClaudeHook = "claude_hook_unavailable"

// retryPace tracks the last ordinary delay. Its zero value starts at answerRetryFirst.
type retryPace struct{ last time.Duration }

func (p *retryPace) next(reason string, changed bool) time.Duration {
	switch {
	case reason == waitClaudeHook:
		return answerRetryParked
	case p.last == 0, changed && p.last >= answerRetryMax:
		p.last = answerRetryFirst
	default:
		p.last = min(p.last*2, answerRetryMax)
	}
	return p.last
}

// Recheck tells each waiting delivery to ask its node again now. One pending signal is enough.
func Recheck(chs ...chan<- struct{}) {
	for _, ch := range chs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// RecheckOnIdle wakes a queued answer when a turn ends without changing the
// question inventory. A reconnect can put an unknown snapshot between the two.
// This is only a hint: the node still checks the original occurrence and writer.
func RecheckOnIdle(ch chan<- struct{}, ix *proto.Interaction, machine, previous, current string) {
	if current != proto.StatusIdle && current != proto.StatusDone {
		return
	}
	if previous != proto.StatusWorking && previous != proto.StatusBlocked && previous != proto.StatusUnknown {
		return
	}
	if ix.MachineID == machine && ix.IsNativeCodexQuestion() {
		Recheck(ch)
	}
}

// Deliver owns one occurrence's answer delivery loop until confirmed, gone, or unconfirmed. slot is the card's
// attempt slot (NewAttemptSlot), or nil when nothing can skip the card.
func Deliver(ctx context.Context, ix proto.Interaction, r proto.Resolution, by string, timeout time.Duration,
	interruptCh, recheckCh <-chan struct{}, slot chan struct{}, h DeliveryHooks) {
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	h.Show()
	params := DeliveryParams(ix, r)
	var pace retryPace
	for {
		reason, changed, retry := attempt(ctx, ix, r, by, timeout, slot, params, h)
		h.Rested()
		if !retry {
			return
		}
		timer := time.NewTimer(pace.next(reason, changed))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		case <-recheckCh:
			timer.Stop()
			// The session list can turn idle just before the rollout or send lock
			// catches up. Don't carry the busy turn's full delay across that edge.
			if ix.IsNativeCodexQuestion() {
				pace = retryPace{}
			}
		case <-interruptCh:
			timer.Stop()
			pace = retryPace{}
			r.Action = "interrupt_and_deliver"
			params["resolution"] = r
			h.Show()
		}
	}
}

// attempt makes one codex.answer call and applies its result, all while it holds the card's slot: a skip is
// never saved between the last check that the card is current and the card settling on what the node answered.
// retry is false when the loop is over. Otherwise the node refused before typing: reason says why, and changed
// whether that is new.
func attempt(ctx context.Context, ix proto.Interaction, r proto.Resolution, by string, timeout time.Duration,
	slot chan struct{}, params map[string]any, h DeliveryHooks) (reason string, changed, retry bool) {
	if !takeSlot(ctx, slot) {
		if h.IsCurrent() {
			h.Finish(r, by, proto.CodexAnswerGone)
		}
		return "", false, false
	}
	defer freeSlot(slot)
	if !h.IsCurrent() {
		return "", false, false
	}
	if ctx.Err() != nil {
		h.Finish(r, by, proto.CodexAnswerGone)
		return "", false, false
	}
	call, stop := context.WithTimeout(ctx, timeout)
	err := h.CallNode(call, params)
	stop()
	if err == nil {
		h.Finish(r, by, "")
		return "", false, false
	}
	var re *rpc.Error
	code := proto.AnswerUnconfirmed
	if errors.As(err, &re) {
		code = re.Code
	}
	switch code {
	case proto.CodexAnswerBusy:
		reason = WaitReason(ix, re)
		changed = h.SetWait(reason)
		if changed {
			h.LogWait(reason)
			h.Show()
		}
		return reason, changed, true
	case proto.CodexAnswerGone, screen.PromptChanged:
		if ix.IsNativeCodexQuestion() {
			// The native receipt, not the disappearance of the prompt, determines the outcome.
			h.MarkFailure(ctx, proto.AnswerUnconfirmed)
			h.Show()
			return "", false, false
		}
		h.Finish(r, by, code)
	default:
		if code != screen.InputDraft && code != screen.DialogOpen {
			code = proto.AnswerUnconfirmed
		}
		h.MarkFailure(ctx, code)
		h.Show()
	}
	return "", false, false
}

// LocalHooks is what one direct (non-queued) Codex card answer asks of the manager.
type LocalHooks interface {
	// OnDismiss forgets the card's announcement before a dismissal goes to the node.
	OnDismiss(ctx context.Context)
	// CallNode sends the codex.answer call to the card's node.
	CallNode(ctx context.Context, params map[string]any) error
	// MarkEnded records when the card's occurrence ended.
	MarkEnded(ended time.Time)
	// Reopen puts the card back when the answer did not reach Codex.
	Reopen()
}

// AnswerLocal executes a direct node codex.answer RPC for a Codex TUI card.
func AnswerLocal(answerCtx context.Context, ix proto.Interaction, r proto.Resolution, timeout, askedAgain time.Duration, h LocalHooks) error {
	if r.Dismiss {
		h.OnDismiss(answerCtx)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(answerCtx), timeout)
	defer cancel()
	err := h.CallNode(ctx, map[string]any{"session_id": ix.SessionID, "id": cmp.Or(string(ix.NodeQuestionID), ix.ID), "created_at": ix.CreatedAt, "resolution": r})
	var re *rpc.Error
	changed := errors.As(err, &re) && (re.Code == screen.PromptChanged || re.Code == "command_input_gone")
	if (err == nil || changed) && !r.Dismiss {
		ended := time.Now()
		if err == nil && ix.Kind == proto.IxPermission {
			ended = ended.Add(-askedAgain)
		}
		h.MarkEnded(ended)
	}
	if err != nil && !r.Dismiss && !changed {
		h.Reopen()
	}
	return err
}
