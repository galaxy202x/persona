package channelpace_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// channel.ReplyRefused says no to exactly the cards whose plain yes the core's own checks turn down when it comes from
// a channel: with no device vouched for (a nil HandoffApprover) and not as the app's owner answer.
func TestReplyRuleIsTheCores(t *testing.T) {
	raw, err := os.ReadFile("../../channel/testdata/reply_rule.json")
	var cases map[string]proto.Interaction
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	ctx, allow := t.Context(), true
	yes := proto.Resolution{Allow: &allow}
	var device *assistantwire.HandoffApprover
	for name, ix := range cases {
		refused := ix.TerminalOnly && !cardanswer.HandsBack(ix, yes) ||
			cardanswer.ValidateSenderSelection(ix, yes) != nil ||
			outboundvoice.ValidateVoiceGateResolution(ix, yes, "") != nil ||
			!actionbatchhost.Permitted(ctx, ix, yes) ||
			ix.ToolName == proto.SecretHandoffTool && !device.AllowsHandoff() ||
			proto.SecretRunEnvInteraction(ix) && !device.AllowsSecretRunEnv() ||
			ix.ToolName == "collab_send" && !devicewire.IsOwnerAnswer(ctx)
		if refused != channel.ReplyRefused(ix) || refused != strings.HasPrefix(name, "refused: ") {
			t.Errorf("%s: the core refuses %v, ReplyRefused %v", name, refused, channel.ReplyRefused(ix))
		}
	}
}

// A reply meant for a card the core refuses from a channel reaches no earlier question: it is told where the card is
// answered. Other words are for the conversation, and the earlier question takes its answer once the card is over.
func TestReplyToARefusedCardReachesNoEarlierQuestion(t *testing.T) {
	const app = "This one needs the app."
	dialog := &screen.Dialog{Question: "Pick a colour", Options: []screen.Option{{Key: "k1", Label: "red"}, {Key: "k2", Label: "blue"}}}
	command := proto.Interaction{ID: "command", Kind: proto.IxPermission, ToolName: "Bash", Summary: "make deploy"}
	choice := proto.Interaction{ID: "choice", Kind: proto.IxScreen, Dialog: dialog}
	handoff := proto.Interaction{ID: "refused", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, Summary: "Hand over a secret"}
	for name, c := range map[string]struct {
		earlier, refused   proto.Interaction
		reply, told, after string
	}{
		"allow":  {command, handoff, "allow", app, "command allow"},
		"deny":   {command, handoff, "deny", app, "command deny"},
		"number": {choice, proto.Interaction{ID: "refused", Kind: proto.IxScreen, TerminalOnly: true, Dialog: dialog}, "2", "Review the hooks in the original Codex terminal.", "choice k2"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Unix(1000, 0)
			chat := &askChat{now: start, pending: map[string]time.Time{}}
			for i, ix := range []proto.Interaction{c.earlier, c.refused} {
				ix.CreatedAt = start.Add(time.Duration(i) * time.Minute)
				chat.now = ix.CreatedAt
				chat.pending[ix.ID] = ix.CreatedAt
				channelpace.AskInChannel(t.Context(), chat, "examplechat", ix)
			}
			say := func(text string) (taken bool, told string) {
				taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0), channel.Message{Text: text}, text, "act",
					func(s string) { told = s }, nil)
				if err != nil {
					t.Fatal(err)
				}
				return taken, told
			}
			if taken, told := say(c.reply); !taken || told != c.told || len(chat.answered) != 0 {
				t.Fatalf("%q: taken %v, told %q, answered %v; want %q and nothing answered", c.reply, taken, told, chat.answered, c.told)
			}
			delete(chat.pending, c.refused.ID)
			chat.asks = slices.DeleteFunc(chat.asks, func(a *channel.Ask) bool { return a.ID == c.refused.ID })
			if taken, _ := say(c.reply); !taken || !slices.Equal(chat.answered, []string{c.after}) {
				t.Fatalf("once the card is over: taken %v, answered %v, want %q", taken, chat.answered, c.after)
			}
		})
	}
	alone := &askChat{now: time.Unix(1000, 0), pending: map[string]time.Time{"refused": time.Unix(1000, 0)}}
	handoff.CreatedAt = alone.now
	channelpace.AskInChannel(t.Context(), alone, "examplechat", handoff)
	for text, want := range map[string]bool{"how is the build?": false, "allow": true} {
		if taken, _ := channelpace.AnswerAsk(t.Context(), alone, channelpace.NewBinding("examplechat", "", 0, 0, 0), channel.Message{Text: text}, text, "act", func(string) {}, nil); taken != want {
			t.Errorf("with only the refused card waiting, %q was taken: %v, want %v", text, taken, want)
		}
	}
}

// Words that are no reply to a card the core refuses from a channel are an ordinary message while it waits, also with an
// earlier question that would take any words: the owner saw the card last, so they are not for what was asked before it.
func TestOrdinaryWordsPastARefusedCardReachNoEarlierQuestion(t *testing.T) {
	question := proto.Interaction{ID: "question", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which database?",
		Options: []proto.QuestionOption{{Label: "SQLite"}, {Label: "PostgreSQL"}}}}}
	plan := proto.Interaction{ID: "plan", Kind: proto.IxPlan, Plan: "Ship it"}
	inApp := proto.Interaction{ID: "app", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, Summary: "Hand over a secret"}
	inTerminal := proto.Interaction{ID: "terminal", Kind: proto.IxScreen, TerminalOnly: true, Dialog: &screen.Dialog{Question: "Pick a colour",
		Options: []screen.Option{{Key: "k1", Label: "red"}, {Key: "k2", Label: "blue"}}}}
	for name, c := range map[string]struct {
		asked []proto.Interaction
		text  string
		taken bool
	}{
		"question, app card":               {[]proto.Interaction{question, inApp}, "how is the build?", false},
		"question, terminal card":          {[]proto.Interaction{question, inTerminal}, "how is the build?", false},
		"question, number of no option":    {[]proto.Interaction{question, inTerminal}, "9", false},
		"plan, app card":                   {[]proto.Interaction{plan, inApp}, "how is the build?", false},
		"no refused card":                  {[]proto.Interaction{question}, "how is the build?", true},
		"a question after the refused one": {[]proto.Interaction{inApp, question}, "how is the build?", true},
	} {
		t.Run(name, func(t *testing.T) {
			chat := &askChat{now: time.Unix(1000, 0), pending: map[string]time.Time{}}
			for _, ix := range c.asked {
				chat.now = chat.now.Add(time.Minute)
				ix.CreatedAt = chat.now
				chat.pending[ix.ID] = ix.CreatedAt
				channelpace.AskInChannel(t.Context(), chat, "examplechat", ix)
			}
			if len(chat.asks) != len(c.asked) {
				t.Fatalf("%d of %d cards wait", len(chat.asks), len(c.asked))
			}
			taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0), channel.Message{Text: c.text}, c.text, "act", func(string) {}, nil)
			if err != nil || taken != c.taken || (len(chat.answered) > 0) != c.taken {
				t.Fatalf("%q: taken %v, answered %v, err %v; want taken %v", c.text, taken, chat.answered, err, c.taken)
			}
			if len(chat.asks) != len(c.asked) && !c.taken {
				t.Fatalf("an ordinary message dropped a waiting card: %d left", len(chat.asks))
			}
		})
	}
}

func TestRapidRefusedCardReplySelection(t *testing.T) {
	dialog := &screen.Dialog{Question: "Pick a colour", Options: []screen.Option{{Key: "k1", Label: "red"}, {Key: "k2", Label: "blue"}}}
	question := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Next step?"}}}
	app := proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, Summary: "Hand over a secret"}
	terminal := proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true, Dialog: dialog}
	rapid.Check(t, func(rt *rapid.T) {
		chat := &askChat{now: time.Unix(1000, 0), pending: map[string]time.Time{}, away: map[string]bool{}}
		ask := func(id string, ix *proto.Interaction) {
			chat.now = chat.now.Add(time.Minute)
			ix.ID, ix.CreatedAt = id, chat.now
			chat.pending[id] = ix.CreatedAt
			channelpace.AskInChannel(t.Context(), chat, "examplechat", *ix)
		}
		ask("earlier", &question)
		isTerminal := rapid.Bool().Draw(rt, "terminal")
		refused := app
		if isTerminal {
			refused = terminal
		}
		ask("refused", &refused)
		later := rapid.Bool().Draw(rt, "later question")
		if later {
			ask("later", &question)
		}
		state := "active"
		if !later {
			state = rapid.SampledFrom([]string{"active", "away", "ended"}).Draw(rt, "refused state")
		}
		if state != "active" {
			delete(chat.pending, "refused")
			if state == "away" {
				chat.away["refused"] = true
				channelpace.InteractionAway(t.Context(), chat, refused)
			} else {
				channelpace.InteractionEnded(t.Context(), chat, refused, "", false)
			}
		}
		text := rapid.SampledFrom([]string{"how is the build?", "9", "allow", "deny", "1", "2"}).Draw(rt, "text")
		picture := rapid.Bool().Draw(rt, "picture")
		m := channel.Message{Text: text}
		if picture {
			m.Images = []channel.Blob{{}}
		}
		reads := !isTerminal && (text == "allow" || text == "deny") || isTerminal && (text == "1" || text == "2")
		answerID, handled := "", false
		switch {
		case later:
			answerID, handled = "later", true
		case state != "active" && !reads:
			answerID, handled = "earlier", true
		case state == "active":
			handled = reads
		default:
			handled = !picture
		}
		before := len(chat.answered)
		taken, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("examplechat", "", 0, 0, 0), m, text, "act", func(string) {}, nil)
		if err != nil || taken != handled {
			rt.Fatalf("%s/%s, text %q, picture %v: handled %v, err %v; want %v", state, refused.ToolName, text, picture, taken, err, handled)
		}
		answered := chat.answered[before:]
		if answerID == "" {
			if len(answered) != 0 {
				rt.Fatalf("%s, text %q, picture %v: unexpectedly answered %v", state, text, picture, answered)
			}
		} else if len(answered) != 1 || !strings.HasPrefix(answered[0], answerID+" ") {
			rt.Fatalf("%s, text %q: answered %v; want %s", state, text, answered, answerID)
		}
	})
}
