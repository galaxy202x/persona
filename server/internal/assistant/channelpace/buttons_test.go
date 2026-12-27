package channelpace

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var buttonsAt = time.Date(2026, 1, 2, 3, 4, 5, 678, time.UTC)

const uiTool = "extension.ui"

func buttonCard(kind string, change func(*proto.Interaction)) proto.Interaction {
	ix := proto.Interaction{ID: "ix_1", Kind: kind, CreatedAt: buttonsAt}
	if kind == proto.IxPermission {
		ix.ToolName, ix.Summary = "example_tool", "Do the example"
	}
	if change != nil {
		change(&ix)
	}
	return ix
}

func ask(l i18n.Lang, ix proto.Interaction) (string, bool, *wire.ChannelAsk) {
	return ButtonAsk(l, ix, channel.NewAsk("examplechat", ix, buttonsAt), false, uiTool)
}

func ids(a *wire.ChannelAsk) string {
	if a == nil {
		return ""
	}
	var out []string
	for _, x := range a.Actions {
		id := x.ID
		if x.Confirm != "" {
			id += "?"
		}
		out = append(out, id)
	}
	return strings.Join(out, " ")
}

// Each kind of question gets its buttons under the text a text channel gets.
func TestButtonsOfEachKind(t *testing.T) {
	kept, notKept := true, false
	options := func(n int) (out []proto.QuestionOption) {
		for i := range n {
			out = append(out, proto.QuestionOption{Label: "Option " + string(rune('A'+i))})
		}
		return out
	}
	question := func(qs ...proto.Question) proto.Interaction {
		return buttonCard(proto.IxQuestion, func(ix *proto.Interaction) { ix.Questions = qs })
	}
	for name, tc := range map[string]struct {
		ix   proto.Interaction
		want string
	}{
		"question":          {question(proto.Question{Question: "Which?", Options: options(2)}), "o0 o1 dismiss"},
		"five options":      {question(proto.Question{Question: "Which?", Options: options(5)}), "o0 o1 o2 o3 o4 dismiss"},
		"six options":       {question(proto.Question{Question: "Which?", Options: options(6)}), ""},
		"several choices":   {question(proto.Question{Question: "Which?", Options: options(2), MultiSelect: true}), ""},
		"free answer":       {question(proto.Question{Question: "Why?"}), ""},
		"several at once":   {question(proto.Question{Question: "A?", Options: options(2)}, proto.Question{Question: "B?", Options: options(2)}), "o0 o1 dismiss"},
		"the first is free": {question(proto.Question{Question: "A?"}, proto.Question{Question: "B?", Options: options(2)}), ""},
		"permission":        {buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.AlwaysHonored = &notKept }), "allow deny"},
		"kept permission":   {buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.AlwaysHonored = &kept }), "allow deny always?"},
		"claude session":    {buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.SessionID = "s1" }), "allow deny always?"},
		"another agent":     {buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.SessionID, ix.Agent = "s1", "codex" }), "allow deny"},
		"plan":              {buttonCard(proto.IxPlan, func(ix *proto.Interaction) { ix.Plan = "1. Read it" }), "edits run? back"},
		"terminal dialog": {buttonCard(proto.IxScreen, func(ix *proto.Interaction) {
			ix.Dialog = &dialogwire.Dialog{Question: "Go on?", Options: []dialogwire.Option{{Key: "1", Label: "Yes"},
				{Key: "2", Label: "Say something", Kind: dialogwire.KindTypeSomething}, {Key: "3", Label: "No"}}}
		}), "o0 o2"},
		"senders": {buttonCard(proto.IxPermission, func(ix *proto.Interaction) {
			ix.AlwaysHonored, ix.DefaultSender = &kept, "bot"
			ix.SenderOptions = []proto.SenderOption{{Key: "bot", Label: "Bot"}, {Key: "off", Label: "Off", Disabled: true}, {Key: "me", Label: "Me"}}
		}), "s0 s2 deny"},
		"outward action": {buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionOutward }), "allow deny"},
	} {
		text, answerable, got := ask(i18n.En, tc.ix)
		if !answerable || ids(got) != tc.want {
			t.Errorf("%s: answerable %v, buttons %q, want %q", name, answerable, ids(got), tc.want)
		}
		plain, _ := channel.AskText(i18n.En, tc.ix, channel.NewAsk("examplechat", tc.ix, buttonsAt))
		if short := strings.TrimSuffix(plain, "\n\n"+plain[strings.LastIndex(plain, "\n\n")+2:]); tc.ix.Kind != proto.IxQuestion && got != nil {
			plain = short // the buttons say how to answer
			if name == "senders" {
				plain += "\n\nSend as:\n1. Bot\n2. Me"
			}
		}
		if text != plain {
			t.Errorf("%s: text %q, want %q", name, text, plain)
		}
		if got == nil {
			continue
		}
		raw, _ := json.Marshal(wire.ChannelSendParams{Contribution: "examplechat", Ref: "r", Text: text, Kind: wire.ChannelSendKindAsk, Ask: got})
		if err := wire.ValidateParams("channel.send", raw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// No button approves these: the text says to use the app, and a press worked out by hand is refused too.
func TestNoButtonApprovesWhatNeedsTheApp(t *testing.T) {
	no := false
	proposal := func(summary string, class proto.DecisionClass) proto.Interaction {
		return buttonCard(proto.IxPermission, func(ix *proto.Interaction) {
			ix.ID, ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID = ownercard.ActionInteractionID("batch", "item"), true, "batch", "item"
			ix.Summary, ix.DecisionClass = summary, class
		})
	}
	permission := func(change func(*proto.Interaction)) proto.Interaction { return buttonCard(proto.IxPermission, change) }
	for name, ix := range map[string]proto.Interaction{
		"money":          permission(func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionMoney }),
		"irreversible":   permission(func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionIrreversible }),
		"not reversible": permission(func(ix *proto.Interaction) { ix.Reversible = &no }),
		"in person":      permission(func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionInPerson }),
		"hand-off":       permission(func(ix *proto.Interaction) { ix.ToolName = proto.SecretHandoffTool }),
		"environment run": permission(func(ix *proto.Interaction) {
			ix.ToolName, ix.ToolInput = proto.SecretRunTool, json.RawMessage(`{"delivery":"env"}`)
		}),
		"group send":    permission(func(ix *proto.Interaction) { ix.ToolName = "collab_send" }),
		"terminal only": permission(func(ix *proto.Interaction) { ix.TerminalOnly = true }),
		"fields":        permission(func(ix *proto.Interaction) { ix.Fields = []proto.Field{{Key: "password"}} }),
		"wording to check": permission(func(ix *proto.Interaction) {
			ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
		}),
		"extension page":        permission(func(ix *proto.Interaction) { ix.ToolName = uiTool }),
		"proposal, long":        proposal(strings.Repeat("x", 1501), ""),
		"proposal for money":    proposal("Pay", proto.DecisionMoney),
		"proposal, not genuine": permission(func(ix *proto.Interaction) { ix.OwnerProposal, ix.ApprovalBatchID = true, "batch" }),
		"question for money": buttonCard(proto.IxQuestion, func(ix *proto.Interaction) {
			ix.DecisionClass = proto.DecisionMoney
			ix.Questions = []proto.Question{{Question: "Pay?", Options: []proto.QuestionOption{{Label: "Yes"}}}}
		}),
		"secret dialog": buttonCard(proto.IxScreen, func(ix *proto.Interaction) {
			ix.Secret = true
			ix.Dialog = &dialogwire.Dialog{Question: "Password?", Options: []dialogwire.Option{{Key: "1", Label: "Yes"}}}
		}),
	} {
		a := channel.NewAsk("examplechat", ix, buttonsAt)
		text, waits, got := ButtonAsk(i18n.En, ix, a, false, uiTool)
		if waits == (len(ix.Fields) > 0) || got != nil || strings.Contains(text, "Reply") {
			t.Errorf("%s: waits %v, buttons %q, text %q", name, waits, ids(got), text)
		}
		for _, reply := range []string{"allow", "1"} { // typed for it, it is no answer, and with Later it holds back only such words
			if r, done, again := channel.ReadAnswer(i18n.En, a, reply); waits && (done || again == "" || !a.Later) {
				t.Errorf("%s: %q was read as %+v, told %q", name, reply, r, again)
			}
		}
		for _, id := range []string{"allow", "always", "o0"} {
			if r, _, ok := ButtonPress(i18n.En, "examplechat", ix, 0, false, uiTool, channel.AskToken("examplechat", ix.ID, ix.CreatedAt), id, true); ok {
				t.Errorf("%s: %s counted: %+v", name, id, r)
			}
		}
	}
	if ButtonApprovable(permission(nil), true, uiTool) {
		t.Error("a settings card is approvable")
	}
	if fits := proposal("Do it", ""); !ButtonApprovable(fits, false, uiTool) {
		t.Error("an exact proposal shown whole is not approvable")
	}
}

func TestButtonPress(t *testing.T) {
	yes, no := true, false
	kept := buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.AlwaysHonored = &yes })
	senders := buttonCard(proto.IxPermission, func(ix *proto.Interaction) {
		ix.DefaultSender, ix.SenderOptions = "bot", []proto.SenderOption{{Key: "bot", Label: "Bot"}, {Key: "me", Label: "Me"}}
	})
	plan := buttonCard(proto.IxPlan, func(ix *proto.Interaction) { ix.Plan = "Go" })
	long := strings.Repeat("Long option ", 4)
	question := buttonCard(proto.IxQuestion, func(ix *proto.Interaction) {
		ix.Questions = []proto.Question{{Question: "Which?", Options: []proto.QuestionOption{{Label: "A"}, {Label: long}}}}
	})
	screen := buttonCard(proto.IxScreen, func(ix *proto.Interaction) {
		ix.Dialog = &dialogwire.Dialog{Question: "Go on?", Options: []dialogwire.Option{{Key: "k1", Label: "Yes"}}}
	})
	token := channel.AskToken("examplechat", "ix_1", buttonsAt)
	const gone = "(gone)"
	unconfirmed, unsure := i18n.T(i18n.En, "channel-asks.confirm_always"), i18n.T(i18n.En, "channel-asks.confirm_run")
	for name, tc := range map[string]struct {
		ix            proto.Interaction
		token, action string
		confirmed     bool
		want          proto.Resolution
		refused       string
	}{
		"allow":             {kept, token, "allow", false, proto.Resolution{Allow: &yes}, ""},
		"deny":              {kept, token, "deny", false, proto.Resolution{Allow: &no}, ""},
		"always, confirmed": {kept, token, "always", true, proto.Resolution{Allow: &yes, Always: true}, ""},
		"always":            {kept, token, "always", false, proto.Resolution{}, unconfirmed},
		"sender":            {senders, token, "s1", false, proto.Resolution{Allow: &yes, SelectedSender: "me"}, ""},
		"plan edits":        {plan, token, "edits", false, proto.Resolution{Approve: &yes, Mode: "acceptEdits"}, ""},
		"plan run":          {plan, token, "run", true, proto.Resolution{Approve: &yes, Mode: "bypassPermissions"}, ""},
		"plan run, unsure":  {plan, token, "run", false, proto.Resolution{}, unsure},
		"plan back":         {plan, token, "back", false, proto.Resolution{Approve: &no}, ""},
		"option":            {question, token, "o1", false, proto.Resolution{Answers: map[string]string{"Which?": long}}, ""},
		"dismiss":           {question, token, "dismiss", false, proto.Resolution{Dismiss: true}, ""},
		"dialog":            {screen, token, "o0", false, proto.Resolution{Option: "k1"}, ""},
		"never offered":     {senders, token, "always", true, proto.Resolution{}, gone},
		"another card":      {kept, channel.AskToken("examplechat", "ix_2", buttonsAt), "allow", false, proto.Resolution{}, gone},
		"another channel":   {kept, channel.AskToken("otherchat", "ix_1", buttonsAt), "allow", false, proto.Resolution{}, gone},
		"asked before":      {kept, channel.AskToken("examplechat", "ix_1", buttonsAt.Add(-time.Second)), "allow", false, proto.Resolution{}, gone},
		"no token":          {kept, "", "allow", false, proto.Resolution{}, gone},
	} {
		r, refused, ok := ButtonPress(i18n.En, "examplechat", tc.ix, 0, false, uiTool, tc.token, tc.action, tc.confirmed)
		if !ok {
			refused = gone
		}
		if refused != tc.refused || !reflect.DeepEqual(r, tc.want) {
			t.Errorf("%s: %+v refused %q, want %+v %q", name, r, refused, tc.want, tc.refused)
		}
	}
	text, _, got := ask(i18n.En, question)
	if title := got.Actions[1].Title; utf8.RuneCountInString(title) > maxActionTitle || !strings.HasSuffix(title, "…") || !strings.Contains(text, long) {
		t.Errorf("title %q, text %q: want a short title and the option in full", title, text)
	}
}

// Every title fits and every string is there in the three languages.
func TestButtonsInEveryLanguage(t *testing.T) {
	yes := true
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, ix := range []proto.Interaction{
			buttonCard(proto.IxPermission, func(ix *proto.Interaction) { ix.AlwaysHonored = &yes }),
			buttonCard(proto.IxPlan, func(ix *proto.Interaction) { ix.Plan = "Go" }),
			buttonCard(proto.IxQuestion, func(ix *proto.Interaction) {
				ix.Questions = []proto.Question{{Question: "Which?", Options: []proto.QuestionOption{{Label: "A"}}}}
			}),
		} {
			_, _, got := ask(l, ix)
			for _, a := range got.Actions {
				if n := utf8.RuneCountInString(a.Title); n == 0 || n > maxActionTitle || strings.HasSuffix(a.Title, "…") || strings.Contains(a.Title+a.Confirm, "channel-asks.") {
					t.Errorf("%s %s: title %q, confirm %q", l, a.ID, a.Title, a.Confirm)
				}
			}
		}
	}
}
