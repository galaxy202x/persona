package tgbot

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A question with buttons (channel.send's ask) is a message with an inline keyboard. Nothing about it is kept here: a
// button's data names its card and action, and the hub decides what a press does. All of this waits for Options.Buttons.

const (
	maxCallbackData = 64  // InlineKeyboardButton.callback_data, in bytes
	maxNotice       = 190 // answerCallbackQuery.text takes 200 characters
)

// errNoButtons: Telegram did not take the question with its buttons, and nothing was sent.
var errNoButtons = errors.New("telegram took no buttons")

// buttonData is a button's callback data: whether it confirms, the card's token and the action.
func buttonData(token, action string, confirmed bool) string {
	if confirmed {
		return "1" + token + ":" + action
	}
	return "0" + token + ":" + action
}

func readButtonData(data string) (token, action string, confirmed, ok bool) {
	i := strings.LastIndexByte(data, ':')
	if i < 2 || i == len(data)-1 || data[0] != '0' && data[0] != '1' {
		return "", "", false, false
	}
	return data[1:i], data[i+1:], data[0] == '1', true
}

// keyboardOf draws a question's buttons, one a row; nil when one does not fit Telegram.
func keyboardOf(ask *wire.ChannelAsk) *Keyboard {
	if ask == nil || ask.Token == "" || len(ask.Actions) == 0 {
		return nil
	}
	k := &Keyboard{}
	for _, a := range ask.Actions {
		if a.ID == "" || strings.Contains(a.ID, ":") || strings.TrimSpace(a.Title) == "" {
			return nil
		}
		data := buttonData(ask.Token, a.ID, false)
		if len(data) > maxCallbackData {
			return nil
		}
		tok, act, _, ok := readButtonData(data)
		if !ok || tok != ask.Token || act != a.ID {
			return nil
		}
		b := InlineButton{Text: a.Title, Data: data}
		if a.Destructive {
			b.Style = "danger"
		}
		k.Rows = append(k.Rows, []InlineButton{b})
	}
	return k
}

// notSent says whether a failed send surely left nothing in the chat: Telegram turned it down, or was not reached.
func notSent(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Code == http.StatusBadRequest || ae.Code == http.StatusTooManyRequests
	}
	var un *unreachedError
	return errors.As(err, &un)
}

// toConfirm is keyboard k with the button of data now confirming its action.
func toConfirm(lang string, k *Keyboard, data string) *Keyboard {
	token, action, _, _ := readButtonData(data)
	armed := func(title string) InlineButton {
		return InlineButton{Text: t(lang, "button.confirm", "title", title), Data: buttonData(token, action, true), Style: "danger"}
	}
	out, found := &Keyboard{}, false
	if k != nil {
		for _, row := range k.Rows {
			row = slices.Clone(row)
			for i, b := range row {
				if b.Data == data {
					row[i], found = armed(b.Text), true
				}
			}
			out.Rows = append(out.Rows, row)
		}
	}
	if !found { // Telegram no longer shows us the message's buttons
		out.Rows = append(out.Rows, []InlineButton{armed(t(lang, "button.yes"))})
	}
	return out
}

// handleCallback reports the owner's press of a button to the hub and shows what became of it. The one who pressed and
// the private chat both have to be the ones that were bound.
func (b *Bot) handleCallback(ctx context.Context, c *Client, creds credentials, q CallbackQuery) {
	b.mu.Lock()
	gen := b.sessionGen
	b.mu.Unlock()
	b.handleCallbackInSession(ctx, c, gen, creds, q)
}

func (b *Bot) handleCallbackInSession(ctx context.Context, c *Client, gen uint64, creds credentials, q CallbackQuery) {
	if ctx.Err() != nil {
		return
	}
	lang := b.lang()
	show := func(text string, alert bool) {
		if ctx.Err() != nil || !b.isCurrentSession(gen, &creds) {
			return
		}
		if r := []rune(text); len(r) > maxNotice {
			text = string(r[:maxNotice-1]) + "…"
		}
		if err := c.AnswerCallback(ctx, q.ID, text, alert); err != nil {
			log.Printf("telegram-bot: answer a press: %v", err)
			if alert && ctx.Err() == nil && b.isCurrentSession(gen, &creds) { // Telegram waits only so long for the answer: say it in the chat instead
				_, _ = c.SendMessage(ctx, creds.ChatID, text, 0)
			}
		}
	}
	b.mu.Lock()
	bound := b.sessionGen == gen && sameCreds(b.st.Creds, &creds)
	if !bound {
		b.mu.Unlock()
		return
	}
	isOwner := q.Message != nil && q.From.ID == creds.OwnerID && q.Message.Chat.ID == creds.ChatID && q.Message.Chat.Type == "private"
	if isOwner {
		b.status.LastEvent = b.opt.Now()
	}
	b.mu.Unlock()
	if !isOwner {
		_ = c.AnswerCallback(ctx, q.ID, t(lang, "chat.stranger"), true)
		return
	}
	token, action, confirmed, ok := readButtonData(q.Data)
	if !ok || b.opt.Hub == nil {
		show(t(lang, "chat.press_failed"), true)
		return
	}
	// Once: a press without an answer may have counted.
	res, err := b.opt.Hub.Press(ctx, wire.ChannelPressParams{MessageID: wire.ChannelMessageID(strconv.FormatInt(q.Message.MessageID, 10)),
		Token: token, Action: action, Owner: true, Confirmed: confirmed})
	if ctx.Err() != nil || !b.isCurrentSession(gen, &creds) {
		return
	}
	if err != nil {
		log.Printf("telegram-bot: hand a press to the hub: %v", err)
		show(t(lang, "chat.press_failed"), true)
		return
	}
	switch res.Status {
	case wire.ChannelPressStatusConfirm:
		if err := c.EditKeyboard(ctx, creds.ChatID, q.Message.MessageID, toConfirm(lang, q.Message.ReplyMarkup, q.Data)); err != nil {
			log.Printf("telegram-bot: ask to confirm: %v", err)
			show(t(lang, "chat.press_failed"), true)
			return
		}
		show(res.Text+"\n"+t(lang, "chat.press_again"), true)
	case wire.ChannelPressStatusOver:
		if err := c.EditKeyboard(ctx, creds.ChatID, q.Message.MessageID, &Keyboard{}); err != nil {
			log.Printf("telegram-bot: take buttons off: %v", err)
		}
		show(res.Text, true)
	case wire.ChannelPressStatusAnswered, wire.ChannelPressStatusProcessing:
		show(res.Text, false)
	default:
		show(res.Text, true)
	}
}

// Edit replaces the text of a message sent before and takes its buttons off.
func (b *Bot) Edit(ctx context.Context, p wire.ChannelEditParams) error {
	if err := b.load(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	b.mu.Lock()
	creds := b.st.Creds
	b.mu.Unlock()
	if creds == nil || creds.Token == "" || creds.ChatID == 0 {
		return errCannotSend
	}
	id, err := strconv.ParseInt(p.MessageID, 10, 64)
	if err != nil || id <= 0 {
		return errors.New("channel.edit without a message of this chat")
	}
	text := strings.TrimSpace(p.Text)
	if text == "" {
		return errors.New("channel.edit without text")
	}
	c, err := b.ensureClient(creds)
	if err != nil {
		return errCannotSend
	}
	if utf8.RuneCountInString(text) > MaxText {
		text = text[:byteIndexAtRune(text, MaxText-1)] + "…"
	}
	return c.EditText(ctx, creds.ChatID, id, text)
}
