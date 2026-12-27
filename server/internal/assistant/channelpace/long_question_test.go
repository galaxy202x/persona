package channelpace_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// piecesChat is a pressChat whose messages go out as the assistant sends them, in pieces the chat app takes; the app turns
// buttons down when refuses is set. shown is what is in the chat.
type piecesChat struct {
	*pressChat
	refuses bool
	shown   []string
	drawn   int // messages with buttons that were asked for
}

var piecesView = channel.View{ID: buttonChat, Capabilities: channel.Capabilities{Asks: channel.AsksButtons, MaxText: 200}}

func (c *piecesChat) app(_ context.Context, _ string, params, result any) error {
	raw, _ := json.Marshal(params)
	var p channel.SendParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.Ask != nil {
		if c.drawn++; c.refuses {
			return &rpc.Error{Code: assistantwire.CodeNoButtons}
		}
	}
	c.shown = append(c.shown, p.Text)
	if result != nil {
		return json.Unmarshal(fmt.Appendf(nil, `{"message_id":"m%d"}`, len(c.shown)), result)
	}
	return nil
}

func (c *piecesChat) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	channelpace.AskInChannel(ctx, c, id, ix)
}

func (c *piecesChat) SendCard(ctx context.Context, _, ref, text, replyTo string, ask *wire.ChannelAsk) (string, error) {
	return channelroute.SendCard(ctx, c.app, piecesView, ref, text, replyTo, ask)
}

func (c *piecesChat) Send(ctx context.Context, _, ref, text, kind, replyTo string) error {
	return channelroute.SendPieces(piecesView, channel.SendParams{Ref: ref, Text: text, Kind: kind, ReplyTo: replyTo}, proto.ToneCardRef{}, nil,
		func(params map[string]any) error { return c.app(ctx, assistantwire.ChannelsSend, params, nil) })
}

func (c *piecesChat) Tell(ctx context.Context, id, replyTo, text, kind string) error {
	return c.Send(ctx, id, "tell", text, kind, replyTo)
}

func (c *piecesChat) typed(t *testing.T, text string) {
	t.Helper()
	taken, err := channelpace.AnswerAsk(t.Context(), c, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: text}, text, "act",
		func(s string) { _ = c.Tell(t.Context(), buttonChat, "", s, channel.OutNote) }, nil)
	if !taken || err != nil {
		t.Fatalf("typed %q: %v, %v", text, taken, err)
	}
}

// longQuestion takes more than one message; onceEach fails unless every line of it is in the chat once.
func longQuestion() (string, []string) {
	var lines []string
	for i := range 12 {
		lines = append(lines, fmt.Sprintf("Line %02d of what to decide.", i))
	}
	return strings.Join(lines, "\n"), lines
}

func (c *piecesChat) onceEach(t *testing.T, lines []string) {
	t.Helper()
	all := strings.Join(c.shown, "\n")
	for _, line := range append(lines, "1. Red", "2. Blue", "Reply with a number") {
		if n := strings.Count(all, line); n != 1 {
			t.Errorf("%q is in the chat %d times: %q", line, n, c.shown)
		}
	}
	if len(c.shown) < 2 {
		t.Errorf("the question went in %d messages", len(c.shown))
	}
}

// A question too long for one message goes in text, once, and a typed answer takes it, whether the chat app would have
// turned its buttons down or not.
func TestLongQuestionIsAskedOnce(t *testing.T) {
	for name, refuses := range map[string]bool{"buttons turned down": true, "buttons taken": false} {
		t.Run(name, func(t *testing.T) {
			long, lines := longQuestion()
			c := &piecesChat{pressChat: newPressChat(choices("ix_1", long)), refuses: refuses}
			channelpace.InteractionFanout(t.Context(), c, c.up[0])
			c.onceEach(t, lines)
			want(t, "asked for buttons", c.drawn, 0)
			c.typed(t, "2")
			want(t, "answers", c.given[0].Answers, map[string]string{long: "Blue"})
		})
	}
}

// The same for the next of several questions, after a press on the one before it and after a typed answer to it.
func TestLongNextQuestionIsAskedOnce(t *testing.T) {
	for name, press := range map[string]bool{"after a press": true, "after a typed answer": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				long, lines := longQuestion()
				c := &piecesChat{pressChat: newPressChat(choices("ix_1", "A?", long))}
				channelpace.InteractionFanout(t.Context(), c, c.up[0])
				want(t, "messages with buttons", c.drawn, 1)
				c.shown, c.refuses = nil, true
				if press {
					r := channelpace.Press(t.Context(), c, assistantwire.ChannelPress{Channel: buttonChat, MessageID: "m1",
						Token: channel.AskToken(buttonChat, "ix_1", c.up[0].CreatedAt), Button: "o0", Action: "act"})
					want(t, "press", r.Status, wire.ChannelPressStatusAnswered)
				} else {
					c.typed(t, "1")
				}
				synctest.Wait()
				c.onceEach(t, lines)
				want(t, "messages with buttons after it", c.drawn, 1)
				c.typed(t, "2")
				want(t, "answers", c.given[0].Answers, map[string]string{"A?": "Red", long: "Blue"})
			})
		})
	}
}

// A permission whose buttons cannot be sent, being too long for one message or turned down, is asked in text. With a choice
// of sender a typed yes would not say which, so the text says to use the app, and a yes sends nothing: not as the default
// sender, and not as the answer to an earlier question. Without that choice a typed yes allows it.
func TestPermissionWithoutItsButtons(t *testing.T) {
	long, _ := longQuestion()
	for name, c := range map[string]struct {
		summary string
		refuses bool
		senders bool
	}{
		"senders, too long":       {long, false, true},
		"senders, turned down":    {"Send the notes", true, true},
		"no senders, too long":    {long, false, false},
		"no senders, turned down": {"Send the notes", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			ix := permission("ix_1")
			ix.Summary = c.summary
			if c.senders {
				ix.SenderOptions, ix.DefaultSender = []proto.SenderOption{{Key: "bot", Label: "Bot"}, {Key: "me", Label: "Me"}}, "bot"
			}
			chat := &piecesChat{pressChat: newPressChat(choices("ix_0", "A?"), ix), refuses: c.refuses}
			for _, ix := range slices.Clone(chat.up) {
				channelpace.InteractionFanout(t.Context(), chat, ix)
			}
			all := strings.Join(chat.shown, "\n")
			want(t, "says to use the app", strings.Contains(all, "needs the app"), c.senders)
			want(t, "says how to reply", strings.Contains(all, "Reply “allow”"), !c.senders)
			want(t, "questions waiting", len(chat.asks), 2)
			chat.typed(t, "allow")
			if c.senders {
				want(t, "answers", chat.given, nil)
				want(t, "questions waiting after it", len(chat.asks), 2)
				return
			}
			want(t, "answers", len(chat.given), 1)
			want(t, "answered", chat.givenTo[0].ID, "ix_1")
			want(t, "allowed", chat.given[0].Allow, true)
		})
	}
}
