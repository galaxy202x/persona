package channelpace

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// AskFlowPort is what the text-ask fan-out needs from the root: the locked ask
// book, the channel's runs for the approval reply target, the binding
// generation fence and the terminal-occurrence guard, and the send effect.
// GenerationLocked and EndedForLocked assume the caller holds the book lock.
type AskFlowPort interface {
	AskBook
	Send(ctx context.Context, id, ref, text, kind, replyTo string) error
	Runs(id string) []channel.Run
	GenerationLocked(id string) uint64
	EndedForLocked(ix proto.Interaction) bool
}

// AskInChannel asks one interaction card in id, with its buttons or as text, unless that
// occurrence is already known. A send failure means the channel is not there
// yet, so the ask is not remembered (the app still has the card). An
// answerable ask is appended only when the binding generation and the
// terminal-occurrence guard still hold under the book lock.
func AskInChannel(ctx context.Context, p AskFlowPort, id string, ix proto.Interaction) {
	p.Lock()
	p.LoadState(ctx)
	known := slices.ContainsFunc(p.Asks(), func(a *channel.Ask) bool {
		return a.Channel == id && SameAskOccurrence(a, ix)
	})
	generation := p.GenerationLocked(id)
	p.Unlock()
	if known {
		return
	}
	a, answerable, err := sendAsk(ctx, p, id, ix)
	if err != nil {
		return // not asked there (nowhere to send to yet): the app has it
	}
	if !answerable {
		return
	}
	over := false
	var past []channel.Ask
	p.Lock()
	a.At = p.Now() // the chat has it now: several can be on their way at once
	switch {
	case p.GenerationLocked(id) != generation || slices.ContainsFunc(p.Asks(), func(x *channel.Ask) bool {
		return x.Channel == id && SameAskOccurrence(x, ix)
	}):
	case p.EndedForLocked(ix): // while its text was on its way: a reply to that is late
		p.NoteEndedLocked(a)
		over = true
	default:
		// The card asks anew: what is left of the time before it was put away is past.
		p.SetAsks(append(slices.DeleteFunc(p.Asks(), func(x *channel.Ask) bool {
			replaced := x.Channel == id && x.ID == ix.ID && !x.AwayAt.IsZero()
			if replaced {
				past = append(past, *x)
			}
			return replaced
		}), a))
		_ = p.SaveStateLocked(ctx)
	}
	p.Unlock()
	if over {
		takeDown(p, *a, overText(p.BotLang(ctx)))
	}
	for _, x := range past {
		takeDown(p, x, i18n.T(p.BotLang(ctx), "channel-asks.press_asked_again"))
	}
}

// awayAskFor is how long an ask waits for its put-away card (screencard reads such a terminal on for as long).
const awayAskFor = 24 * time.Hour

// InteractionAway keeps the channel asks naming ix while its card is put away: what was sent as text cannot be taken back,
// and the card may ask again.
func InteractionAway(ctx context.Context, b AskBook, ix proto.Interaction) {
	updateAsks(ctx, b, func(a *channel.Ask) bool {
		if !SameAskOccurrence(a, ix) {
			return false
		}
		a.AwayAt = b.Now()
		return true
	})
}

// InteractionBack has the asks of a card that went and is back as the same question (ix) wait for its answer again,
// without sending it a second time. Buttons name the asking they are for, so those are asked anew: the old message says
// so.
func InteractionBack(ctx context.Context, p AskFlowPort, ix proto.Interaction) {
	var anew []*channel.Ask
	updateAsks(ctx, p, func(a *channel.Ask) bool {
		switch {
		case a.ID != ix.ID || a.AwayAt.IsZero():
			return false
		case a.MessageID != "":
			anew = append(anew, a)
			return false
		}
		a.AwayAt, a.CreatedAt = time.Time{}, ix.CreatedAt
		return true
	})
	if len(anew) == 0 {
		return
	}
	p.Lock()
	p.SetAsks(slices.DeleteFunc(p.Asks(), func(a *channel.Ask) bool { return slices.Contains(anew, a) }))
	_ = p.SaveStateLocked(ctx)
	p.Unlock()
	for _, a := range anew {
		takeDown(p, *a, i18n.T(p.BotLang(ctx), "channel-asks.press_asked_again"))
		AskInChannel(ctx, p, a.Channel, ix)
	}
}

func updateAsks(ctx context.Context, b AskBook, change func(*channel.Ask) bool) {
	b.Lock()
	defer b.Unlock()
	changed := false
	if b.StateLoaded() {
		for _, a := range b.Asks() {
			changed = change(a) || changed
		}
	}
	if changed {
		_ = b.SaveStateLocked(ctx)
	}
}

// InteractionEnded drops the channel asks naming ix and remembers each, so that
// a late answer to it is known. With inChat (the owner wrote into the
// conversation, so their next words are not a late answer) only while other
// asks of the channel wait, which a late answer must not reach. The book is loaded only when the
// root has loaded its state; a process that never loaded asks has nothing to
// drop. how says how it ended: a message with buttons says it in their place;
// text already sent stays as it is.
func InteractionEnded(ctx context.Context, b AskBook, ix proto.Interaction, how string, inChat bool) {
	var gone []*channel.Ask
	var said []channel.Ask
	defer func() { // after the lock
		for _, a := range said {
			takeDown(b, a, how)
		}
	}()
	b.Lock()
	defer b.Unlock()
	if !b.StateLoaded() {
		return
	}
	b.SetAsks(slices.DeleteFunc(b.Asks(), func(a *channel.Ask) bool {
		if !SameAskOccurrence(a, ix) {
			return false
		}
		gone, said = append(gone, a), append(said, *a)
		return true
	}))
	for _, a := range gone {
		if !inChat || slices.ContainsFunc(b.Asks(), func(x *channel.Ask) bool { return x.Channel == a.Channel }) {
			b.NoteEndedLocked(a)
		}
	}
	if len(gone) > 0 {
		_ = b.SaveStateLocked(ctx)
	}
}
