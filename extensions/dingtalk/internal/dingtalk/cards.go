package dingtalk

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona/sdk/go/wire"
)

// A question with buttons (channel.send's ask) is an interactive card. A card's id holds the hub's token for the question
// and a button's id is the hub's action, so nothing has to be kept to say what a press means, and the hub decides what it
// does. All of this waits for Options.Buttons.

const (
	// confirmMark goes before the action of a button that confirms it; no action has a colon.
	confirmMark = "confirm:"
	// cardsMost is how many cards' looks are remembered, pressesMost how many presses wait at once.
	cardsMost   = 256
	pressesMost = 64
)

// errNoButtons: DingTalk did not show the question with its buttons; the hub asks it in text.
var errNoButtons = errors.New("dingtalk took no buttons")

// actionID is what the hub names an action (MessagingAction.id).
var actionID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// card is how a card looks now, for drawing it again. It says nothing about who may press or what a press means, and a
// restart may lose it.
type card struct {
	mu      sync.Mutex // held while the card is changed, so that changes arrive in order
	over    bool       // the question is over: a press has nothing left to say
	buttons []api.CardButton
}

// newCardID is a new card's id for the question token names; tokenOf reads it back.
func newCardID(token string) string { return token + "." + rand.Text() }

func tokenOf(cardID string) (string, bool) {
	i := strings.LastIndexByte(cardID, '.')
	if i <= 0 || i == len(cardID)-1 {
		return "", false
	}
	return cardID[:i], true
}

// cardOf is what is remembered of card id, from now on when nothing was.
func (b *Bot) cardOf(id string) *card {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[id]
	if c == nil {
		if len(b.cards) >= cardsMost {
			clear(b.cards)
		}
		c = &card{}
		b.cards[id] = c
	}
	return c
}

// sendCard asks p's question on a card. Creating it is tried again only when DingTalk certainly did not take it, drawing
// it whenever that may help: drawing twice changes nothing.
func (b *Bot) sendCard(ctx context.Context, c *api.Client, o *owner, p wire.ChannelSendParams) (wire.ChannelSendResult, error) {
	look := api.Card{Text: strings.TrimSpace(p.Text)}
	for _, a := range p.Ask.Actions {
		look.Buttons = append(look.Buttons, api.CardButton{ID: a.ID, Text: a.Title})
	}
	if !b.opt.Buttons || look.Text == "" || !look.Fits() {
		return wire.ChannelSendResult{}, errNoButtons
	}
	id := newCardID(p.Ask.Token)
	uncertain := func(doing string, err error) (wire.ChannelSendResult, error) {
		log.Printf("dingtalk: %s a card, outcome unknown: %s", doing, api.Redact(err))
		return wire.ChannelSendResult{}, kept{sendUncertain{b.lang()}}
	}
	err := tries(ctx, api.NotSent, func() error { return c.CreateCard(ctx, id, o.StaffID, Title(look.Text)) })
	switch {
	case err == nil:
	case api.NotSent(err) || api.Refused(err):
		log.Printf("dingtalk: creating a card: %s", api.Redact(err))
		return wire.ChannelSendResult{}, errNoButtons
	default:
		return uncertain("creating", err)
	}
	shown := b.cardOf(id) // before it can be pressed
	shown.mu.Lock()
	shown.buttons = look.Buttons
	shown.mu.Unlock()
	unsure := false
	err = tries(ctx, func(err error) bool { return !api.Refused(err) }, func() error {
		err := c.DrawCard(ctx, id, look)
		unsure = unsure || err != nil && !api.NotSent(err) && !api.Refused(err)
		return err
	})
	switch {
	case err == nil:
		return wire.ChannelSendResult{MessageID: id}, nil
	case unsure:
		return uncertain("drawing", err)
	}
	log.Printf("dingtalk: drawing a card: %s", api.Redact(err))
	if err := c.FailCard(ctx, id); err != nil {
		log.Printf("dingtalk: ending an empty card: %s", api.Redact(err))
	}
	return wire.ChannelSendResult{}, errNoButtons
}

// tries does do up to three times, while again says that its failure is worth another.
func tries(ctx context.Context, again func(error) bool, do func() error) error {
	for attempt := 1; ; attempt++ {
		err := do()
		if err == nil || attempt == 3 || !again(err) || !sleep(ctx, time.Duration(attempt)*sendRetryWait) {
			return err
		}
	}
}

// Edit is the hub's channel.edit: card p.MessageID says how its question ended, without buttons.
func (b *Bot) Edit(ctx context.Context, p wire.ChannelEditParams) error {
	b.mu.Lock()
	c, o := b.client, b.st.Owner
	b.mu.Unlock()
	if c == nil || o == nil {
		return errCannotSend
	}
	if _, ok := tokenOf(p.MessageID); !ok {
		return errors.New("channel.edit without a card of this chat")
	}
	shown := b.cardOf(p.MessageID)
	shown.mu.Lock()
	defer shown.mu.Unlock()
	shown.over = true
	if err := c.DrawCard(ctx, p.MessageID, api.Card{Text: api.ClipCard(strings.TrimSpace(p.Text))}); err != nil {
		log.Printf("dingtalk: ending a card: %s", api.Redact(err))
		return sendFailed{b.lang()}
	}
	return nil
}

// queuedPress is a press the Stream took, waiting for its turn.
type queuedPress struct {
	c   *api.Client
	gen uint64
	p   api.CardPress
}

// takePress answers the frame at once, since DingTalk waits two seconds and the hub may take longer, and queues the press.
// A press lost here is one the owner makes again.
func (b *Bot) takePress(c *api.Client, gen uint64, f api.Frame, done func()) {
	done()
	p, err := api.ReadCardPress(f.Data)
	if err != nil {
		log.Printf("dingtalk: a press was refused: %v", err)
		return
	}
	select {
	case b.presses <- queuedPress{c: c, gen: gen, p: p}:
	default:
		log.Print("dingtalk: a press was dropped: too many are waiting")
	}
}

// workPresses handles the presses one at a time, in the order they came.
func (b *Bot) workPresses(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case q := <-b.presses:
			b.press(ctx, q)
		}
	}
}

// press reports the owner's press to the hub and shows on the card what became of it. Only the person who paired counts,
// and only for a button this robot drew.
func (b *Bot) press(ctx context.Context, q queuedPress) {
	b.mu.Lock()
	o := b.st.Owner
	bound := q.gen == b.sessionGen && o != nil
	owned := bound && q.p.User == o.StaffID
	if owned {
		b.last = b.opt.Now()
	}
	b.mu.Unlock()
	token, ours := tokenOf(q.p.Card)
	action, confirmed := strings.CutPrefix(q.p.Button, confirmMark)
	why := ""
	switch {
	case !bound:
		why = "the binding it was made under is gone"
	case !owned:
		why = "it is not the owner's"
	case !ours:
		why = "it is on a card of someone else"
	case !actionID.MatchString(action):
		why = "its button is not one of a question"
	}
	if why != "" {
		log.Printf("dingtalk: a press was refused: %s", why)
		return
	}
	shown := b.cardOf(q.p.Card)
	shown.mu.Lock()
	over := shown.over
	known := len(shown.buttons) == 0 || slices.ContainsFunc(shown.buttons, func(x api.CardButton) bool { return x.ID == action })
	shown.mu.Unlock()
	switch {
	case over:
		return // pressed twice, or as it ended: the card says how
	case !known:
		log.Print("dingtalk: a press was refused: its card has no such button")
		return
	}
	// Once: a press without an answer may have counted.
	res, err := b.opt.Hub.Press(ctx, wire.ChannelPressParams{MessageID: wire.ChannelMessageID(q.p.Card), Token: token, Action: action, Owner: true, Confirmed: confirmed})
	if err != nil {
		log.Printf("dingtalk: handing a press to the hub: %v", err)
		res = wire.ChannelPressResult{Status: wire.ChannelPressStatusRefused, Text: t(b.lang(), "chat.press_failed")}
	}
	b.showPress(ctx, q, shown, action, res)
}

// showPress puts res on the card, or in a message when the card does not take it. A card that is over keeps its end.
func (b *Bot) showPress(ctx context.Context, q queuedPress, shown *card, action string, res wire.ChannelPressResult) {
	shown.mu.Lock()
	defer shown.mu.Unlock()
	if shown.over {
		return
	}
	title, instead := api.ClipCard(res.Text), res.Text
	var err error
	switch res.Status {
	case wire.ChannelPressStatusConfirm:
		instead = t(b.lang(), "chat.card_stuck")
		err = q.c.SetCardButtons(ctx, q.p.Card, title, b.toConfirm(shown.buttons, action))
	case wire.ChannelPressStatusAnswered, wire.ChannelPressStatusOver:
		shown.over = true
		err = q.c.SetCardButtons(ctx, q.p.Card, title, nil)
	default:
		err = q.c.SetCardTitle(ctx, q.p.Card, title)
	}
	if err == nil {
		return
	}
	log.Printf("dingtalk: showing a press on its card: %s", api.Redact(err))
	b.mu.Lock()
	o := b.st.Owner
	bound := q.gen == b.sessionGen && o != nil
	b.mu.Unlock()
	if !bound {
		return
	}
	if err := q.c.SendMarkdown(ctx, o.StaffID, Title(instead), instead); err != nil {
		log.Printf("dingtalk: saying what became of a press: %s", api.Redact(err))
	}
}

// toConfirm is buttons with action's now confirming it; just that one when the card's buttons are not known.
func (b *Bot) toConfirm(buttons []api.CardButton, action string) []api.CardButton {
	out := slices.Clone(buttons)
	for i, x := range out {
		if x.ID == action {
			out[i] = api.CardButton{ID: confirmMark + action, Text: t(b.lang(), "button.confirm", "title", x.Text)}
			return out
		}
	}
	return append(out, api.CardButton{ID: confirmMark + action, Text: t(b.lang(), "button.confirm", "title", t(b.lang(), "button.yes"))})
}
