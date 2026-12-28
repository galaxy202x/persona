package codexq

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Departed reports positive evidence that the session of a native question is over, so that its card ends instead
// of waiting for a rollout fact that can no longer come. archived is the archive ledger holding the session
// archived, by the owner or by a retired task, since the question was asked: a question an archived session asks
// later is new activity, which restores the session. unlisted is the node's latest listing with native evidence leaving
// the question out, and ended its own session inventory saying that no running terminal can own it; either alone
// is not enough, since a listing leaves a question out while its inventory is partial or its rollout cannot be
// read, and a desktop chat that is not running still lists its questions. A node that went offline says neither.
func Departed(archived, unlisted, ended bool) bool {
	return archived || unlisted && ended
}

// FirstHeard is when the manager first held the card a listing brings now: now, unless its store already has the
// same occurrence (stored, the record read for the listing). Then the manager held the card before, in an earlier
// run, and the listing only reached it before the stored cards were restored: the card is a restored one, with no
// time of its own (zero), so that an archive from before the restart still counts against it (Weighed.Ends).
func FirstHeard(now time.Time, stored *db.InteractionRecord, ix proto.Interaction, sameOccurrence func(a, b proto.Interaction) bool) time.Time {
	if stored != nil && sameOccurrence(stored.Interaction, ix) {
		return time.Time{}
	}
	return now
}

// Weighed is the evidence about the sessions of the native questions that were pending when the manager looked,
// read without its lock. The zero Weighed ends no card.
type Weighed struct {
	cards map[string]weighedCard
}

// weighedCard is the evidence about one question's session: when the node says the question was asked, which tells
// its occurrence from a later one under the same id, when the ledger archived the session, if it holds it archived,
// and whether the node lists the session as ended.
type weighedCard struct {
	asked, archivedAt time.Time
	archived, ended   bool
}

// pendingCard is the read-only view of a pending card that Weigh reads.
type pendingCard interface {
	Codex() bool
	MachineID() string
	Ix() proto.Interaction
}

// Weigh gathers the evidence for the native Codex questions among cards on machine, every machine's for "".
// archivedAt asks the archive ledger whether it holds a session archived and since when, and ended whether the node
// lists the session as ended. Neither is asked with the manager's lock held, so both may read other books.
func Weigh[C pendingCard](machine string, cards []C, archivedAt func(machine, session string) (time.Time, bool),
	ended func(proto.Interaction) bool) Weighed {
	var w Weighed
	for _, c := range cards {
		if !c.Codex() || machine != "" && c.MachineID() != machine {
			continue
		}
		ix := c.Ix()
		if !ix.IsNativeCodexQuestion() {
			continue
		}
		card := weighedCard{asked: ix.CreatedAt, ended: ended(ix)}
		card.archivedAt, card.archived = archivedAt(ix.MachineID, ix.SessionID)
		if card.archived || card.ended {
			if w.cards == nil {
				w.cards = map[string]weighedCard{}
			}
			w.cards[ix.ID] = card
		}
	}
	return w
}

// Ends reports that the session of the pending question ix is over (Departed). The manager asks under its lock,
// with what its card says now: unlisted, the node's latest listing left the question out, and heard, when the
// manager first held the card, zero for a card it restored from its store.
//
// The archive counts when it is no older than the question. Both times are the manager's own where it has one
// (heard), so a node whose clock runs behind cannot make a question it asked after the archive look older than it,
// and a question the manager first hears of after the archive, which only a running terminal lists, is new
// activity. A restored card has only the time the node stamped on the question. A question asked after the
// evidence was gathered, under the id of an earlier one, does not end by it.
func (w Weighed) Ends(ix *proto.Interaction, unlisted bool, heard time.Time) bool {
	card, ok := w.cards[ix.ID]
	if !ok || !card.asked.Equal(ix.CreatedAt) {
		return false
	}
	since := ix.CreatedAt
	if !heard.IsZero() {
		since = heard
	}
	return Departed(card.archived && !card.archivedAt.Before(since), unlisted, card.ended)
}

// SessionOver is the outcome of a native question whose session is over (Departed): withdrawn, with no answer
// kept. It yields to a delivery attempt that is at the node (Hold), whose own result then settles the card.
func SessionOver() Outcome {
	return Outcome{status: "cancelled", by: db.EndedByWithdrawn, yields: true}
}

// RetryExpired distinguishes a delivery loop reaching the question deadline
// from a failed answer. Only a card with a deadline gets an expiry pass.
func RetryExpired(ix proto.Interaction, failure string, now time.Time) bool {
	return failure == proto.CodexAnswerGone && ix.IsNativeCodexQuestion() && !ix.ExpiresAt.IsZero() && !now.Before(ix.ExpiresAt)
}

// Expired withdraws an overdue question without claiming its queued answer was delivered.
// As with SessionOver, an attempt already at the node gets to settle first.
func Expired() Outcome {
	return Outcome{status: "expired", by: db.EndedByExpired, yields: true}
}

// Hold takes the card's attempt slot for as long as the outcome is being saved, and reports whether the outcome
// may be saved now. Rollout facts and a confirmed answer always may, and take nothing. A withdrawal or expiry may
// not while an answer is at the node: that attempt's result decides, and the caller asks again once it is back.
func (o Outcome) Hold(slot chan struct{}) (release func(), ok bool) {
	if !o.yields {
		return func() {}, true
	}
	return holdSlots([]chan struct{}{slot})
}

// Close updates the queued-answer fields of the card the outcome just ended: a withdrawal or expiry drops the saved
// answer and wakes its delivery worker, which finds the card gone and sends nothing; any other marks it delivered.
func (o Outcome) Close(intent **db.CodexQuestionIntent, delivery *proto.AnswerDelivery, waitReason *string, recheckCh chan<- struct{}) {
	if o.yields {
		DropQueuedAnswer(intent, delivery, waitReason, recheckCh)
		return
	}
	*delivery = delivery.AfterAttempt("")
}
