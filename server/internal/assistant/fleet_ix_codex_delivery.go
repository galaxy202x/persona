package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

var (
	errNativeQuestionUnavailable  = codexq.ErrUnavailable
	errCodexTerminalReview        = codexq.ErrTerminalReview
	errCodexAnswerQueued          = codexq.ErrQueued
	errCodexAnswerUnconfirmed     = codexq.ErrUnconfirmed
	errInvalidCodexQuestionAnswer = codexq.ErrInvalidAnswer
)

func (s *Service) persistNativeIntent(ctx context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	return codexq.PersistIntent(ctx, historyTimeout, s.store(), errNoTable, ix, intent)
}

func (p *pending) interruptAuthorized() bool {
	return p.answerIntent != nil && p.answerIntent.InterruptAuthorized
}

func (p *pending) displayInteraction() proto.Interaction {
	canSkip := p.codex && p.nativeCanSkip || !p.codex && p.ix.CanCancel
	return codexq.DisplayInteraction(p.ix, p.answerDelivery, p.nativeTerminalOnly, p.nativeSourceUnknown, p.answerWaitReason, p.answerInterruptRequested, canSkip)
}

// codexCard is the manager's side of answering one Codex card (codexq.DeliveryHooks, codexq.LocalHooks): the card's
// pending entry p, the card ix as it was when the answer started, and the machine its codex.answer goes to.
type codexCard struct {
	s       *Service
	p       *pending
	ix      proto.Interaction
	machine string
}

func (s *Service) deliverCodexAnswer(ctx context.Context, p *pending, r proto.Resolution, by string) {
	ix := p.ix
	codexq.Deliver(ctx, ix, r, by, codexAnswerTimeout, p.answerInterrupt, p.answerRecheck, p.answerSlot, codexCard{s, p, ix, ix.MachineID})
}

func (c codexCard) IsCurrent() bool { return c.s.fleet.isCurrentCard(c.p) }

func (c codexCard) Show()   { c.s.showCodexAnswer(c.p) }
func (c codexCard) Rested() { c.s.endDepartedCodexQuestions(c.machine) } // a session that ended during the attempt

func (c codexCard) CallNode(ctx context.Context, params map[string]any) error {
	return c.s.nodeCall(ctx, c.machine, "codex.answer", params, nil)
}

func (c codexCard) SetWait(reason string) bool {
	var changed bool
	c.s.fleet.withLock(func() {
		changed = c.p.answerWaitReason != reason
		c.p.answerWaitReason = reason
	})
	return changed
}

func (c codexCard) LogWait(reason string) {
	c.s.logf("Codex answer waiting session=%s card=%s reason=%s", c.ix.SessionID, c.ix.ID, reason)
}

func (c codexCard) MarkFailure(ctx context.Context, code string) {
	c.s.fleet.withLock(func() {
		if !c.s.fleet.isCurrentCardLocked(c.p) {
			return
		}
		if c.p.answerIntent != nil && (code == screen.InputDraft || code == screen.DialogOpen) {
			if err := c.s.persistNativeIntent(ctx, c.ix, nil); err == nil {
				c.p.answerIntent = nil
			} else {
				code = proto.AnswerUnconfirmed
			}
		}
		c.p.answerDelivery = c.p.answerDelivery.AfterAttempt(code)
	})
}

func (c codexCard) Finish(res proto.Resolution, who, failure string) {
	c.s.finishCodexAnswer(c.p, res, who, failure)
}

func (s *Service) showCodexAnswer(p *pending) {
	if ix, ok := s.fleet.cardDisplayIfCurrent(p); ok {
		s.show(ix)
	}
}

// skipNativeCodexQuestionLocked retires the card on Persona. An async question is a message that Codex already
// acknowledged, and its reply transports accept only actual user input. Serialize the durable write with rollout
// reconciliation, so a scan cannot republish the same call; a queued answer goes too, unless it is at the node now.
func (s *Service) skipNativeCodexQuestionLocked(ctx context.Context, p *pending, r proto.Resolution, by string) ([]*pending, error) {
	st := s.fleetStore()
	if st == nil {
		return nil, errNoTable
	}
	var same []*pending
	var slots []chan struct{}
	for _, open := range s.fleet.interactions {
		if open.codex && open.ix.IsNativeCodexQuestion() && codexq.SameNativeCall(open.ix, p.ix) {
			same, slots = append(same, open), append(slots, open.answerSlot)
		}
	}
	if err := codexq.PersistSkip(ctx, st, p.ix, r, by, historyTimeout, slots...); err != nil {
		return nil, err
	}
	now := time.Now()
	for _, open := range same {
		s.fleet.removeCardLocked(open)
		s.fleet.recordCodexEndLocked(open.ix, now)
		codexq.DropQueuedAnswer(&open.answerIntent, &open.answerDelivery, &open.answerWaitReason, open.answerRecheck)
	}
	return slices.DeleteFunc(same, func(open *pending) bool { return open == p }), nil
}

func (s *Service) finishCodexAnswer(p *pending, r proto.Resolution, by, failure string) {
	ix := p.ix
	if codexq.RetryExpired(ix, failure, time.Now()) {
		return // the expiry pass takes the card once this attempt releases its slot
	}
	if ix.IsNativeCodexQuestion() && failure == "" {
		told := redacted(ix, r)
		s.settleNativeQuestion(p, codexq.Settled(endStatus(r), by, &told))
		return
	}
	var status string
	var kept *proto.Resolution
	var ok bool
	s.fleet.withLock(func() {
		if !s.fleet.isCurrentCardLocked(p) {
			return
		}
		s.fleet.removeCardLocked(p)
		p.answerDelivery = p.answerDelivery.AfterAttempt(failure)
		status, kept = codexq.FinishState(failure, func() string { return endStatus(r) }, func() proto.Resolution { return redacted(ix, r) })
		if kept != nil {
			s.fleet.recordCodexEndLocked(ix, time.Now())
			p.answeredBy, p.answeredReason, p.answeredWith = r.AnsweredBy, r.Reason, r.Answers
		}
		ok = true
	})
	if !ok {
		return
	}
	if err := s.recordEndOccurrenceStrictBy(ix, status, by, kept); err != nil {
		s.logf("record Codex answer delivery: %v", err)
	}
	s.notifyCodexSettled(p, ix, status, by, kept)
}

func (s *Service) settleNativeQuestion(p *pending, out codexq.Outcome) {
	ix := p.ix
	switch taken := s.fleet.takeCardIf(p, func(*pending) bool { return s.endNativeLocked(p, out) }); {
	case taken == nil:
	case out.Status() == "resolved":
		s.notifyCodexSettled(p, ix, out.Status(), out.By(), out.Resolution())
	default:
		s.finished(p)
	}
}

// endNativeLocked saves the outcome under the fleet lock before the caller removes the card.
// Session end and expiry wait for any answer already at the node.
func (s *Service) endNativeLocked(p *pending, out codexq.Outcome) bool {
	release, free := out.Hold(p.answerSlot)
	defer release()
	if !free || !s.fleet.isCurrentCardLocked(p) || out.TurnAborted() && p.interruptAuthorized() {
		return false
	}
	if err := s.recordEndOccurrenceStrictBy(p.ix, out.Status(), out.By(), out.Resolution()); err != nil {
		s.logf("persist native question receipt: %v", err)
		return false
	}
	s.fleet.recordCodexEndLocked(p.ix, time.Now())
	p.expired = out.Status() == "expired"
	out.Close(&p.answerIntent, &p.answerDelivery, &p.answerWaitReason, p.answerRecheck)
	if res := out.Resolution(); res != nil {
		p.answeredBy, p.answeredReason, p.answeredWith = res.AnsweredBy, res.Reason, res.Answers
	}
	return true
}

func (s *Service) notifyCodexSettled(p *pending, ix proto.Interaction, status, by string, res *proto.Resolution) {
	if res != nil {
		s.channelsEnded(ix, res)
	}
	s.finished(p)
	// Only the winning settlement owns the receipt. A native inventory update
	// may settle the card on the bus reader, so never wait for a node call here.
	if status == "resolved" && by == db.EndedByAssistant && !(ix.Kind == proto.IxPermission && res != nil && res.Allow != nil && *res.Allow) && res != nil && res.AnsweredBy == proto.AnsweredByAssistant && res.ReceiptMessage != "" {
		go s.deliverAttribution(context.Background(), ix, res.ReceiptMessage, nil)
	}
	if res != nil {
		s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: *res, Status: status})
	}
}
