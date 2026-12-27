package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const buttonChat = "examplechat"

// pressChat is a chat with buttons beside the questions waiting: what an answer does there, and what is shown.
type pressChat struct {
	*askChat
	channelpace.NotifyPort
	mu        sync.Mutex // cards up, messages, notes
	up        []proto.Interaction
	drives    bool
	allAsks   bool
	sensitive bool
	unread    error
	slow      time.Duration
	broken    error
	given     []proto.Resolution
	givenTo   []proto.Interaction // the askings given were for
	tries     int                 // answers sent in, taken or not
	quiet     bool                // that a card ended is said later than its answer is taken
	unsaid    []proto.Interaction // those
	actions   []string
	told      []string
	between   func() // happens once, while a press is being read
}

func newPressChat(cards ...proto.Interaction) *pressChat {
	c := &pressChat{askChat: &askChat{now: time.Unix(1000, 0), buttons: true}, drives: true}
	for i := range cards {
		cards[i].CreatedAt = c.now.Add(time.Duration(i) * time.Second)
	}
	c.up = cards
	return c
}

func (c *pressChat) ask(t *testing.T) {
	t.Helper()
	for _, ix := range slices.Clone(c.up) {
		channelpace.InteractionFanout(t.Context(), c, ix)
	}
}

func (c *pressChat) TextChannels(context.Context) []channel.View {
	return []channel.View{{ID: buttonChat, Capabilities: channel.Capabilities{Asks: channel.AsksButtons},
		Features: []channel.Feature{{ID: channel.FeatureAsks, On: true}, {ID: channel.FeatureAllAsks, On: c.allAsks}}}}
}
func (c *pressChat) Drives(context.Context, string, string, string) bool { return c.drives }
func (c *pressChat) IxSensitive(context.Context, proto.Interaction) bool { return c.sensitive }
func (c *pressChat) BotLang(ctx context.Context) i18n.Lang               { return c.askChat.BotLang(ctx) }
func (c *pressChat) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	channelpace.AskInChannel(ctx, c, id, ix)
}
func (c *pressChat) CardRules(ix proto.Interaction) (bool, string) {
	if f := c.between; f != nil {
		c.between = nil
		f()
	}
	return c.askChat.CardRules(ix)
}
func (c *pressChat) Send(ctx context.Context, id, ref, text, kind, replyTo string) error {
	return c.askChat.Send(ctx, id, ref, text, kind, replyTo)
}
func (c *pressChat) Tell(_ context.Context, _, replyTo, text, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.told = append(c.told, replyTo+": "+text)
	return nil
}
func (c *pressChat) EditCard(id, messageID, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.askChat.EditCard(id, messageID, text)
}
func (c *pressChat) PendingCards(context.Context) ([]proto.Interaction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.up), c.unread
}
func (c *pressChat) PendingIDs(context.Context) map[string]time.Time {
	c.mu.Lock()
	out := map[string]time.Time{}
	for _, ix := range c.up {
		out[ix.ID] = ix.CreatedAt
	}
	c.mu.Unlock()
	if f := c.looked; f != nil {
		c.looked = nil
		f()
	}
	return out
}

// ResolveAt takes one answer to a card, as the hub does, and says that the card ended before it returns.
func (c *pressChat) ResolveAt(ctx context.Context, _, id string, r proto.Resolution, action string, at *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	if c.slow > 0 {
		time.Sleep(c.slow) // sleep-ok: the synctest bubble's clock
	}
	if c.broken != nil {
		return assistantwire.InteractionResolveReceipt{}, c.broken
	}
	c.mu.Lock()
	c.tries++
	i := slices.IndexFunc(c.up, func(ix proto.Interaction) bool { return ix.ID == id && ix.CreatedAt.Equal(*at) })
	if i < 0 {
		c.mu.Unlock()
		return assistantwire.InteractionResolveReceipt{Status: "resolved"}, nil
	}
	ix := c.up[i]
	c.up = slices.Delete(c.up, i, i+1)
	c.given, c.givenTo, c.actions = append(c.given, r), append(c.givenTo, ix), append(c.actions, action)
	if c.quiet {
		c.unsaid = append(c.unsaid, ix)
		c.mu.Unlock()
		return assistantwire.InteractionResolveReceipt{OK: true}, nil
	}
	c.mu.Unlock()
	channelpace.InteractionEnded(ctx, c, ix, "Done here", false)
	return assistantwire.InteractionResolveReceipt{OK: true}, nil
}

func (c *pressChat) press(t *testing.T, card int, button string, confirmed bool) string {
	t.Helper()
	return c.pressToken(t, c.cards[card].ask.Token, button, confirmed)
}

func (c *pressChat) pressToken(t *testing.T, token, button string, confirmed bool) string {
	t.Helper()
	r := channelpace.Press(t.Context(), c, assistantwire.ChannelPress{Channel: buttonChat, MessageID: "m1", Token: token, Button: button, Confirmed: confirmed, Action: "act"})
	if r.Text == "" {
		t.Errorf("%s: %s without a word", button, r.Status)
	}
	return string(r.Status)
}

func permission(id string) proto.Interaction {
	kept := true
	return proto.Interaction{ID: id, Kind: proto.IxPermission, ToolName: "example_tool", Summary: "make deploy", AlwaysHonored: &kept}
}

func choices(id string, questions ...string) proto.Interaction {
	ix := proto.Interaction{ID: id, Kind: proto.IxQuestion}
	for _, q := range questions {
		ix.Questions = append(ix.Questions, proto.Question{Question: q, Options: []proto.QuestionOption{{Label: "Red"}, {Label: "Blue"}}})
	}
	return ix
}

func want(t *testing.T, what string, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("%s: %s, want %s", what, g, w)
	}
}

// A press answers its question once and with its own action; the message then says how it ended, without buttons.
func TestPressAnswersOnce(t *testing.T) {
	c := newPressChat(permission("ix_1"))
	c.ask(t)
	want(t, "typed how-to on a card with buttons", strings.Contains(c.cards[0].text, "Reply"), false)
	want(t, "press", c.press(t, 0, "allow", false), "answered")
	want(t, "press again", c.press(t, 0, "allow", false), "over")
	want(t, "another button after it", c.press(t, 0, "deny", false), "over")
	want(t, "answers", len(c.given), 1)
	want(t, "action", c.actions, []string{"act"})
	want(t, "edits", len(c.edits), 1)
	if !strings.HasPrefix(c.edits[0], "m1: Done here\n\n") || !strings.Contains(c.edits[0], "make deploy") {
		t.Fatalf("the message says %q", c.edits[0])
	}
	want(t, "asks left", len(c.asks), 0)
}

// Two presses at the same moment: one counts.
func TestPressTwiceAtOnce(t *testing.T) {
	c := newPressChat(permission("ix_1"))
	c.ask(t)
	var wg sync.WaitGroup
	got := make([]string, 6)
	for i := range got {
		wg.Go(func() { got[i] = c.press(t, 0, []string{"allow", "deny"}[i%2], false) })
	}
	wg.Wait()
	slices.Sort(got)
	want(t, "presses", got, []string{"answered", "over", "over", "over", "over", "over"})
	want(t, "answers", len(c.given), 1)
	want(t, "edits", len(c.edits), 1)
}

func TestPressThatDoesNotCount(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*pressChat)
		token  string
		button string
		want   string
	}{
		"another channel's card":          {token: channel.AskToken("otherchat", "ix_1", time.Unix(1000, 0)), want: "over"},
		"another card":                    {token: channel.AskToken(buttonChat, "ix_9", time.Unix(1000, 0)), want: "over"},
		"the same number before":          {token: channel.AskToken(buttonChat, "ix_1", time.Unix(999, 0)), want: "over"},
		"no such button":                  {button: "o0", want: "over"},
		"to be confirmed":                 {button: "always", want: "confirm"},
		"over elsewhere":                  {change: func(c *pressChat) { c.up = nil }, want: "over"},
		"the hub is away":                 {change: func(c *pressChat) { c.unread = errors.New("offline") }, want: "refused"},
		"the answer is lost":              {change: func(c *pressChat) { c.broken = errors.New("timeout") }, want: "refused"},
		"bound anew, and not its to show": {change: func(c *pressChat) { c.asks, c.drives = nil, false }, want: "over"},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newPressChat(permission("ix_1"))
			chat.ask(t)
			if c.change != nil {
				c.change(chat)
			}
			if c.token == "" {
				c.token = chat.cards[0].ask.Token
			}
			if c.button == "" {
				c.button = "allow"
			}
			want(t, "press", chat.pressToken(t, c.token, c.button, false), c.want)
			want(t, "answers", len(chat.given), 0)
		})
	}
	c := newPressChat(permission("ix_1"))
	c.ask(t)
	want(t, "confirmed", c.press(t, 0, "always", true), "answered")
	want(t, "always", c.given[0].Always, true)
}

// Answered in the app, on another device or by the clock: the message says so and its buttons go.
func TestAnsweredElsewhereTakesTheButtonsOff(t *testing.T) {
	c := newPressChat(permission("ix_1"))
	c.ask(t)
	ix := c.up[0]
	c.up = nil
	channelpace.InteractionEnded(t.Context(), c, ix, "Allowed on the phone", false)
	want(t, "edits", c.edits, []string{"m1: Allowed on the phone\n\n" + c.cards[0].text})
	want(t, "press after it", c.press(t, 0, "deny", false), "over")
	want(t, "answers", len(c.given), 0)
}

// The message is in the chat before the book has it: a press then counts, and the message still says how it ended.
func TestPressBeforeTheBookHasTheAsk(t *testing.T) {
	c := newPressChat(permission("ix_1"))
	token := channel.AskToken(buttonChat, "ix_1", c.now)
	c.over = map[string]bool{}
	c.sending = func() {
		want(t, "press", c.pressToken(t, token, "allow", false), "answered")
		c.over["ix_1"] = true
	}
	c.ask(t)
	want(t, "answers", len(c.given), 1)
	want(t, "asks left", len(c.asks), 0)
	if len(c.edits) != 1 || !strings.HasPrefix(c.edits[0], "m1: ") {
		t.Fatalf("edits %q", c.edits)
	}
	several := newPressChat(choices("ix_1", "A?", "B?"))
	several.sending = func() {
		want(t, "press on the first of several", several.pressToken(t, channel.AskToken(buttonChat, "ix_1", several.now), "o0", false), "refused")
	}
	several.ask(t)
	want(t, "the same press once it has", several.press(t, 0, "o0", false), "answered")
}

// The terminal cannot be read for a while: a press then changes nothing, and once the card is back it is asked anew,
// since the old buttons name the asking before.
func TestPressWhileTheTerminalCannotBeRead(t *testing.T) {
	ix := proto.Interaction{ID: "scr_1", Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Go on?", Options: []screen.Option{{Key: "k1", Label: "Yes"}, {Key: "k2", Label: "No"}}}}
	c := newPressChat(ix)
	c.ask(t)
	ix = c.up[0]
	c.up, c.away = nil, map[string]bool{"scr_1": true}
	channelpace.InteractionAway(t.Context(), c, ix)
	want(t, "press", c.press(t, 0, "o0", false), "refused")
	want(t, "edits meanwhile", len(c.edits), 0)
	ix.CreatedAt = ix.CreatedAt.Add(time.Hour)
	c.up, c.away = []proto.Interaction{ix}, nil
	_, _ = channelpace.AnswerAsk(t.Context(), c, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: "1"}, "1", "act", func(string) {}, nil) // before the chat is told
	channelpace.InteractionBack(t.Context(), c, ix)
	want(t, "messages", len(c.cards), 2)
	want(t, "refs differ", c.cards[0].ref != c.cards[1].ref, true)
	want(t, "the old one", strings.HasPrefix(c.edits[0], "m1: Asked again"), true)
	want(t, "a press on the old one", c.press(t, 0, "o0", false), "over")
	want(t, "a press on the new one", c.press(t, 1, "o1", false), "answered")
	want(t, "option", c.given[0].Option, "k2")
}

// The terminal went on while its card was put away, which nobody says: when the chat finds out and gives the question up, its
// message says so. Another question waiting, in this chat or under the same number in another, keeps its buttons.
func TestPutAwayQuestionThatIsGivenUp(t *testing.T) {
	const gone, again = "The answer could not be delivered because the Agent ended or the question is no longer open.", "Asked again in a new message."
	for name, c := range map[string]struct {
		after time.Duration
		text  string // typed; empty: the same dialog is asked again
		says  string
		told  []string
		other int // edits of the other chat's message
	}{
		"a number is typed for it": {time.Minute, "1", gone, []string{gone}, 0},
		"a day later":              {25 * time.Hour, "how is the build?", gone, nil, 1}, // given up in every chat
		"asked again":              {time.Hour, "", again, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dialog := &screen.Dialog{Question: "Go on?", Options: []screen.Option{{Key: "k1", Label: "Yes"}, {Key: "k2", Label: "No"}}}
			chat := newPressChat(permission("ix_1"), proto.Interaction{ID: "scr_1", Kind: proto.IxScreen, Dialog: dialog})
			chat.ask(t)
			ix := chat.up[1]
			chat.asks = append(chat.asks, &channel.Ask{ID: ix.ID, Channel: "otherchat", Kind: ix.Kind, CreatedAt: ix.CreatedAt, AwayAt: chat.now, MessageID: "other"})
			chat.up = chat.up[:1]
			channelpace.InteractionAway(t.Context(), chat, ix)
			chat.now = chat.now.Add(c.after)
			var told []string
			if c.text == "" {
				ix.CreatedAt = chat.now
				chat.up = append(chat.up, ix)
				channelpace.InteractionFanout(t.Context(), chat, ix)
				want(t, "a press on the new one", chat.press(t, 2, "o1", false), "answered")
				want(t, "the new one says", chat.edits[1:], []string{"m3: Done here\n\n" + chat.cards[2].text})
				chat.edits = chat.edits[:1]
			} else if _, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: c.text}, c.text, "act", func(s string) { told = append(told, s) }, nil); err != nil {
				t.Fatal(err)
			}
			want(t, "told", told, c.told)
			edits := slices.DeleteFunc(slices.Clone(chat.edits), func(e string) bool { return strings.HasPrefix(e, "other: ") })
			want(t, "edits of the other chat", len(chat.edits)-len(edits), c.other)
			want(t, "edits", edits, []string{"m2: " + c.says + "\n\n" + chat.cards[1].text})
			want(t, "a press on the old one", chat.press(t, 1, "o0", false), "over")
			want(t, "a press on the other question", chat.press(t, 0, "allow", false), "answered")
		})
	}
}

// The book as it was stored: the buttons sent before a restart still work, and the message is still taken down.
func TestPressAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPressChat(choices("ix_1", "A?", "B?"))
		c.ask(t)
		want(t, "first", c.press(t, 0, "o0", false), "answered")
		synctest.Wait()
		raw, _ := json.Marshal(c.asks)
		again := newPressChat()
		again.up, again.cards = c.up, c.cards
		if err := json.Unmarshal(raw, &again.asks); err != nil {
			t.Fatal(err)
		}
		want(t, "second", again.press(t, 1, "q1_o1", false), "answered")
		want(t, "answers", again.given[0].Answers, map[string]string{"A?": "Red", "B?": "Blue"})
		want(t, "edits", again.edits, []string{"m2: Done here\n\n" + c.cards[1].text})
	})
}

// Several questions are asked a message at a time; a button of one already answered does nothing, and words answer too.
func TestSeveralQuestionsAreAskedInTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPressChat(choices("ix_1", "A?", "B?", "C?"))
		c.ask(t)
		want(t, "first", c.press(t, 0, "o0", false), "answered")
		synctest.Wait()
		want(t, "first again", c.press(t, 0, "o1", false), "over")
		want(t, "messages", len(c.cards), 2)
		want(t, "the first says", c.edits[0], "m1: Your answer: Red\n\n"+c.cards[0].text)
		var told []string
		taken, err := channelpace.AnswerAsk(t.Context(), c, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: "green"}, "green", "act",
			func(s string) { told = append(told, s) }, nil)
		if !taken || err != nil {
			t.Fatalf("typed: %v, %v", taken, err)
		}
		want(t, "told", told, nil)
		want(t, "messages after a typed answer", len(c.cards), 3)
		want(t, "a button of the second", c.press(t, 1, "q1_o0", false), "over")
		want(t, "last", c.press(t, 2, "q2_o1", false), "answered")
		want(t, "answers", c.given[0].Answers, map[string]string{"A?": "Red", "B?": "green", "C?": "Blue"})
		want(t, "edits", len(c.edits), 3)
	})
}

// Two presses on one of several questions at the same moment: the first counts, and the next question comes once.
func TestPressOneOfSeveralTwiceAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPressChat(choices("ix_1", "A?", "B?"))
		c.ask(t)
		c.between = func() { want(t, "the first", c.press(t, 0, "o0", false), "answered") }
		want(t, "the second", c.press(t, 0, "o1", false), "over")
		synctest.Wait()
		want(t, "messages", len(c.cards), 2)
		want(t, "answers so far", c.asks[0].Answers, map[string]string{"A?": "Red"})
	})
}

// The next question's message may have arrived although its send failed: it is not asked a second time in text.
func TestNextQuestionOfUnknownFate(t *testing.T) {
	for name, c := range map[string]struct {
		refuses error
		told    int
	}{"unknown": {errors.New("timeout"), 0}, "no buttons": {channel.ErrNoButtons, 1}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chat := newPressChat(choices("ix_1", "A?", "B?"))
				chat.ask(t)
				chat.refuses = c.refuses
				want(t, "press", chat.press(t, 0, "o0", false), "answered")
				synctest.Wait()
				want(t, "told", len(chat.told), c.told)
			})
		})
	}
}

// In a chat with buttons only a question takes words: a permission, a plan and a terminal take their buttons, and what is
// typed for them reaches no earlier question.
func TestTypedAnswersInAChatWithButtons(t *testing.T) {
	plan := proto.Interaction{ID: "ix_2", Kind: proto.IxPlan, Plan: "Ship it"}
	for name, c := range map[string]struct {
		cards []proto.Interaction
		text  string
		taken bool
		told  string
	}{
		"permission":      {[]proto.Interaction{permission("ix_1")}, "allow", true, "Answer this one with its buttons."},
		"plan":            {[]proto.Interaction{permission("ix_1"), plan}, "approve", true, "Answer this one with its buttons."},
		"words past them": {[]proto.Interaction{permission("ix_1")}, "how is the build?", false, ""},
		"question":        {[]proto.Interaction{choices("ix_1", "A?")}, "2", true, "Answered."},
	} {
		t.Run(name, func(t *testing.T) {
			chat, told := newPressChat(c.cards...), ""
			chat.ask(t)
			taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: c.text}, c.text, "act", func(s string) { told = s }, nil)
			if err != nil || taken != c.taken || told != c.told {
				t.Fatalf("%q: taken %v, told %q, %v; want %v, %q", c.text, taken, told, err, c.taken, c.told)
			}
			want(t, "answers", len(chat.given) > 0, name == "question")
			want(t, "edits", len(chat.edits), len(chat.given))
		})
	}
}

// The question ends elsewhere after the reply looked at what waits and before its answer is in: the answer did not count, so
// the message says what the owner is told, and what the ending says later changes it no more.
func TestTypedAnswerToAQuestionThatJustEnded(t *testing.T) {
	c := newPressChat(choices("ix_1", "A?"))
	c.ask(t)
	ix := c.up[0]
	c.looked = func() { c.up = nil }
	var told []string
	taken, err := channelpace.AnswerAsk(t.Context(), c, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: "2"}, "2", "act", func(s string) { told = append(told, s) }, nil)
	if !taken || err != nil {
		t.Fatalf("typed: %v, %v", taken, err)
	}
	channelpace.InteractionEnded(t.Context(), c, ix, "Answered on the phone", false)
	want(t, "answers", len(c.given), 0)
	want(t, "told", told, []string{"This was already handled elsewhere."})
	want(t, "edits", c.edits, []string{"m1: This was already handled elsewhere.\n\n" + c.cards[0].text})
}

// Longer than two seconds: the owner hears that it is being worked on, and of a failure after that.
func TestSlowPress(t *testing.T) {
	for name, broken := range map[string]error{"it counts": nil, "it fails": errors.New("node away")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newPressChat(permission("ix_1"))
				c.ask(t)
				c.slow, c.broken = 5*time.Second, broken
				start := time.Now()
				want(t, "press", c.press(t, 0, "allow", false), "processing")
				want(t, "after", time.Since(start), 2*time.Second)
				time.Sleep(5 * time.Second) // sleep-ok: the synctest bubble's clock
				synctest.Wait()
				want(t, "told", len(c.told), map[bool]int{true: 0, false: 1}[broken == nil])
				want(t, "edits", len(c.edits), map[bool]int{true: 1, false: 0}[broken == nil])
			})
		})
	}
}

// The chat app takes no buttons: the question goes in text and words answer it. When it is not known whether the message
// arrived, nothing is sent again.
func TestQuestionWhoseButtonsAreNotTaken(t *testing.T) {
	c := newPressChat(permission("ix_1"))
	c.refuses = channel.ErrNoButtons
	c.ask(t)
	if len(c.texts) != 1 || !strings.Contains(c.texts[0], "Reply “allow”") {
		t.Fatalf("sent %q", c.texts)
	}
	taken, err := channelpace.AnswerAsk(t.Context(), c, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: "allow"}, "allow", "act", func(string) {}, nil)
	if !taken || err != nil || len(c.given) != 1 {
		t.Fatalf("typed: %v, %v, %v", taken, err, c.given)
	}
	lost := newPressChat(permission("ix_1"))
	lost.refuses = errors.New("timeout")
	lost.ask(t)
	want(t, "sent in text", len(lost.texts), 0)
	want(t, "waits", len(lost.asks), 0)
	lost.refuses = nil
	want(t, "its buttons, if it did arrive", lost.pressToken(t, channel.AskToken(buttonChat, "ix_1", lost.now), "allow", false), "answered")
}

// What a channel with buttons is never asked is what a text channel is not, and a button cannot fetch it either.
func TestWhatAChatWithButtonsIsNotAsked(t *testing.T) {
	private := permission("ix_1")
	private.Private = true
	for name, c := range map[string]struct {
		ix     proto.Interaction
		change func(*pressChat)
		asked  bool
	}{
		"just me":                           {private, func(*pressChat) {}, false},
		"just me, all questions":            {private, func(c *pressChat) { c.allAsks = true }, false},
		"another conversation":              {permission("ix_1"), func(c *pressChat) { c.drives = false }, false},
		"all questions":                     {permission("ix_1"), func(c *pressChat) { c.drives, c.allAsks = false, true }, true},
		"all questions, sensitive":          {permission("ix_1"), func(c *pressChat) { c.drives, c.allAsks, c.sensitive = false, true, true }, false},
		"sensitive in its own conversation": {permission("ix_1"), func(c *pressChat) { c.sensitive = true }, true},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newPressChat(c.ix)
			c.change(chat)
			chat.ask(t)
			want(t, "asked", chat.sent > 0, c.asked)
			chat.asks = nil
			want(t, "press", chat.pressToken(t, channel.AskToken(buttonChat, "ix_1", chat.now), "allow", false) == string(wire.ChannelPressStatusAnswered), c.asked)
		})
	}
}
