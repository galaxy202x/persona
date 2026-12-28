package channelpace_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// denyChat records every resolution handed to the hub, for asserting the reason field and the card answered.
type denyChat struct {
	*askChat
	given   []proto.Resolution
	givenID []string
}

func (c *denyChat) ResolveAt(ctx context.Context, ch, id string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	receipt, err := c.askChat.ResolveAt(ctx, ch, id, r, action, expected)
	c.given = append(c.given, r)
	c.givenID = append(c.givenID, id)
	return receipt, err
}

var _ channelpace.AskBook = (*denyChat)(nil)

func newDenyChat() *denyChat {
	return &denyChat{askChat: &askChat{now: time.Unix(1000, 0), pending: map[string]time.Time{}}}
}

// A typed "deny: reason" answers the same latest card a bare deny would, carries the reason in Resolution.Message
// (the same field the built-in Lark card fills). Each message answers one card; the channel's one-time owner action
// (ledger) is what makes a single message used once.
func TestTypedDenyReasonAnswersLatestCardLikeBareDeny(t *testing.T) {
	setup := func() *denyChat {
		chat := newDenyChat()
		mk := func(id string, at time.Time) proto.Interaction {
			chat.pending[id] = at
			return proto.Interaction{ID: id, Kind: proto.IxPermission, Summary: "make deploy", CreatedAt: at}
		}
		channelpace.AskInChannel(t.Context(), chat, "examplechat", mk("earlier", chat.now))
		chat.now = chat.now.Add(time.Minute)
		channelpace.AskInChannel(t.Context(), chat, "examplechat", mk("later", chat.now))
		return chat
	}
	answer := func(chat *denyChat, text string) (bool, error) {
		return channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
			channel.Message{Text: text}, text, "act", func(string) {}, nil)
	}

	// Bare deny and deny-with-reason target the same latest card.
	for _, tc := range []struct{ text, wantMsg string }{
		{"deny", ""},
		{"deny: address it to the whole team", "address it to the whole team"},
	} {
		chat := setup()
		taken, err := answer(chat, tc.text)
		if err != nil || !taken {
			t.Fatalf("%q: taken=%v err=%v", tc.text, taken, err)
		}
		if len(chat.given) != 1 {
			t.Fatalf("%q: resolved %d cards, want 1", tc.text, len(chat.given))
		}
		r := chat.given[0]
		if r.Allow == nil || *r.Allow || r.Message != tc.wantMsg {
			t.Fatalf("%q: resolution = %+v, want deny message %q", tc.text, r, tc.wantMsg)
		}
		if len(chat.givenID) != 1 || chat.givenID[0] != "later" {
			t.Fatalf("%q: answered %v, want the latest card later", tc.text, chat.givenID)
		}
		if len(chat.asks) != 1 || chat.asks[0].ID != "earlier" {
			t.Fatalf("%q: asks left = %v, want earlier", tc.text, chat.asks)
		}
	}

	// After the latest card is answered, the next message answers the earlier one, once each.
	chat := setup()
	if _, err := answer(chat, "deny: first reason"); err != nil {
		t.Fatal(err)
	}
	if _, err := answer(chat, "deny: second reason"); err != nil {
		t.Fatal(err)
	}
	if len(chat.givenID) != 2 || chat.givenID[0] != "later" || chat.givenID[1] != "earlier" {
		t.Fatalf("order = %v, want later then earlier", chat.givenID)
	}
	if chat.given[0].Message != "first reason" || chat.given[1].Message != "second reason" {
		t.Fatalf("reasons = %+v", chat.given)
	}
	if len(chat.asks) != 0 {
		t.Fatalf("asks left = %v", chat.asks)
	}
}

// In a channel with buttons, only "deny: reason" is let through for a RefusedTyped permission card. A bare deny/allow
// still points to the buttons; a colon with no reason, a comma or a space sentence is ordinary conversation text and
// reaches no card (the existing behavior before this change).
func TestButtonChannelTypedDenyReason(t *testing.T) {
	for _, tc := range []struct {
		name        string
		text        string
		wantResolve bool
		wantTaken   bool // false: ordinary conversation; true: recognized for the card and answered with a prompt
	}{
		{"colon reason", "deny: use the other file", true, true},
		{"fullwidth colon reason", "拒绝：换方案", true, true},
		{"bare deny", "deny", false, true},
		{"bare allow", "allow", false, true},
		{"empty reason", "deny:", false, false},
		{"comma sentence", "no, use the other file", false, false},
		{"chinese comma sentence", "不要，换一个方案", false, false},
		{"space sentence", "deny reason", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := newDenyChat()
			ix := proto.Interaction{ID: "btn", Kind: proto.IxPermission, Summary: "make deploy", CreatedAt: chat.now}
			chat.pending["btn"] = chat.now
			a := channel.NewAsk("examplechat", ix, chat.now)
			a.Refused = channel.RefusedTyped
			a.Later = true
			chat.asks = []*channel.Ask{a}

			heard := []string{}
			taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
				channel.Message{Text: tc.text}, tc.text, "act", func(s string) { heard = append(heard, s) }, nil)
			if err != nil {
				t.Fatal(err)
			}
			if taken != tc.wantTaken {
				t.Fatalf("taken=%v, want %v (heard=%q)", taken, tc.wantTaken, heard)
			}
			if tc.wantResolve {
				if len(chat.given) != 1 {
					t.Fatalf("given=%v, want the deny reason resolved", chat.given)
				}
				r := chat.given[0]
				if r.Allow == nil || *r.Allow || r.Message == "" {
					t.Fatalf("resolution = %+v, want deny with reason", r)
				}
			} else {
				if len(chat.given) != 0 {
					t.Fatalf("%q resolved: %+v", tc.text, chat.given)
				}
				if tc.wantTaken && len(heard) != 1 {
					t.Fatalf("%q: heard=%v, want one button prompt", tc.text, heard)
				}
				if !tc.wantTaken && len(heard) != 0 {
					t.Fatalf("%q: ordinary text must not prompt, heard=%v", tc.text, heard)
				}
			}
		})
	}
}

// A text channel asks again for the comma/space sentences and an empty colon reason; only the colon+reason denies.
func TestTextChannelDenyReasonPromptAgain(t *testing.T) {
	for _, text := range []string{"no, use the other file", "不要，换一个方案", "deny reason", "deny:"} {
		chat := newDenyChat()
		ix := proto.Interaction{ID: "txt", Kind: proto.IxPermission, Summary: "make deploy", CreatedAt: chat.now}
		chat.pending["txt"] = chat.now
		channelpace.AskInChannel(t.Context(), chat, "examplechat", ix)

		heard := []string{}
		taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
			channel.Message{Text: text}, text, "act", func(s string) { heard = append(heard, s) }, nil)
		if err != nil || !taken {
			t.Fatalf("%q: taken=%v err=%v, want it asked again", text, taken, err)
		}
		if len(chat.given) != 0 {
			t.Fatalf("%q resolved: %+v", text, chat.given)
		}
		if len(heard) != 1 || heard[0] == "" {
			t.Fatalf("%q: heard=%v, want one again prompt", text, heard)
		}
	}
}

// The app-only and terminal-only refusals stay blocked even when the reply carries a colon reason: only the
// RefusedTyped + permission + colon-reason case is let through.
func TestDenyReasonDoesNotUnlockAppOrTerminalRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused string
		ix      proto.Interaction
	}{
		{"app refusal", "app", proto.Interaction{ID: "app", Kind: proto.IxPermission, Summary: "secret", ToolName: "secret_handoff"}},
		{"terminal refusal", "terminal", proto.Interaction{ID: "term", Kind: proto.IxPermission, TerminalOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := newDenyChat()
			tc.ix.CreatedAt = chat.now
			chat.pending[tc.ix.ID] = chat.now
			a := channel.NewAsk("examplechat", tc.ix, chat.now)
			a.Refused = tc.refused
			a.Later = true
			chat.asks = []*channel.Ask{a}

			heard := []string{}
			taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
				channel.Message{Text: "deny: reason"}, "deny: reason", "act", func(s string) { heard = append(heard, s) }, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !taken || len(heard) != 1 {
				t.Fatalf("taken=%v heard=%v, want one where-to-answer prompt", taken, heard)
			}
			if len(chat.given) != 0 {
				t.Fatalf("app-only card resolved from channel: %+v", chat.given)
			}
		})
	}
}

// A permission card with fields is asked only in the app: AskText reports it does not wait for a channel reply, so it
// never enters the channel ask book and a typed deny reason cannot resolve it.
func TestFieldsCardIsNotAnsweredFromTheChannel(t *testing.T) {
	chat := newDenyChat()
	chat.buttons = true
	ix := proto.Interaction{
		ID: "fields", Kind: proto.IxPermission, Summary: "password", CreatedAt: chat.now,
		Fields: []proto.Field{{Key: "password"}},
	}
	chat.pending["fields"] = chat.now
	channelpace.AskInChannel(t.Context(), chat, "examplechat", ix)
	if len(chat.asks) != 0 {
		t.Fatalf("fields card entered the channel book: %+v", chat.asks)
	}
	taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
		channel.Message{Text: "deny: reason"}, "deny: reason", "act", func(string) {}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if taken || len(chat.given) != 0 {
		t.Fatalf("taken=%v given=%+v, a fields card must not be answered from the channel", taken, chat.given)
	}
}

// Plan and terminal-dialog cards in a button channel keep their existing behavior: the typed reason is not a
// permission answer, so the sentence is ordinary conversation and nothing resolves. The new path is permission only.
func TestButtonChannelNonPermissionDenyReasonIsOrdinaryText(t *testing.T) {
	for _, kind := range []string{proto.IxPlan, proto.IxScreen} {
		chat := newDenyChat()
		ix := proto.Interaction{ID: kind, Kind: kind, CreatedAt: chat.now}
		if kind == proto.IxScreen {
			ix.Dialog = &screen.Dialog{Question: "Pick", Options: []screen.Option{{Key: "1", Label: "one"}}}
		}
		chat.pending[kind] = chat.now
		a := channel.NewAsk("examplechat", ix, chat.now)
		a.Refused = channel.RefusedTyped
		a.Later = true
		if kind == proto.IxScreen {
			a.Options = []string{"1"}
		}
		chat.asks = []*channel.Ask{a}

		taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0),
			channel.Message{Text: "deny: reason"}, "deny: reason", "act", func(string) {}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if taken || len(chat.given) != 0 {
			t.Fatalf("%s: taken=%v given=%+v, want ordinary text and no resolve", kind, taken, chat.given)
		}
	}
}
