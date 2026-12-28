package channel

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func permissionCard(change func(*proto.Interaction)) proto.Interaction {
	ix := proto.Interaction{ID: "ix_1", Kind: proto.IxPermission, ToolName: "example_tool", Summary: "Do the example"}
	if change != nil {
		change(&ix)
	}
	return ix
}

// What the core refuses from a channel is never put to the owner as something a reply can allow.
func TestAskTextOfACardTheCoreRefuses(t *testing.T) {
	const app = "An agent is waiting on you: Do the example\nThis one needs the app."
	const session = "Answer this question in the original Codex session."
	sender := proto.SenderOption{Key: "personal", Label: "Me", Disabled: true}
	for name, tc := range map[string]struct {
		ix   proto.Interaction
		want string
	}{
		"password hand-off": {permissionCard(func(ix *proto.Interaction) { ix.ToolName = proto.SecretHandoffTool }), app},
		"password run in the environment": {permissionCard(func(ix *proto.Interaction) {
			ix.ToolName, ix.ToolInput = proto.SecretRunTool, json.RawMessage(`{"delivery":"env"}`)
		}), app},
		"group send": {permissionCard(func(ix *proto.Interaction) { ix.ToolName = "collab_send" }), app},
		"exact batch": {permissionCard(func(ix *proto.Interaction) {
			ix.ToolName, ix.OwnerProposal = "propose_external_actions", true
		}), app},
		"wording to acknowledge": {permissionCard(func(ix *proto.Interaction) {
			ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
		}), app},
		"no usable default sender": {permissionCard(func(ix *proto.Interaction) {
			ix.SenderOptions, ix.DefaultSender = []proto.SenderOption{sender}, sender.Key
		}), app},
		"no summary": {permissionCard(func(ix *proto.Interaction) {
			ix.ToolName, ix.Summary, ix.ToolTitle = proto.SecretHandoffTool, "", "Hand over a secret"
		}), "An agent is waiting on you: Hand over a secret\nThis one needs the app."},
		"permission for the terminal": {permissionCard(func(ix *proto.Interaction) { ix.TerminalOnly = true }),
			"example_tool\nDo the example\n\n" + session},
		"question for the terminal": {proto.Interaction{Kind: proto.IxQuestion, TerminalOnly: true, Questions: []proto.Question{{
			Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}}}}}, "Which branch?\n• main\n\n" + session},
		"dialog for the terminal": {proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true, Dialog: &dialogwire.Dialog{
			Question: "Trust these hooks?", Options: []dialogwire.Option{{Key: "1", Label: "Yes"}}}},
			"Trust these hooks?\n\nReview the hooks in the original Codex terminal."},
	} {
		a := NewAsk("examplechat", tc.ix, time.Now())
		text, waits := AskText(i18n.En, tc.ix, a)
		if !waits || text != tc.want {
			t.Errorf("%s: waits %v, text %q, want %q", name, waits, text, tc.want)
		}
		for _, reply := range []string{"allow", "deny", "1", "main"} {
			if r, done, again := ReadAnswer(i18n.En, a, reply); done || again == "" || !reflect.DeepEqual(r, proto.Resolution{}) {
				t.Errorf("%s: %q was read as %+v (done %v), told %q", name, reply, r, done, again)
			}
		}
		if ReadsAsAnswer(a, "how is the build?") || StillAsks(i18n.En, a) != "" {
			t.Errorf("%s: takes other words, or asks again for a reply", name)
		}
		if !ReplyRefused(tc.ix) {
			t.Errorf("%s: ReplyRefused is false", name)
		}
	}
}

// What the core takes from a channel today reads exactly as it did, money and other high-risk decisions included.
// Whether those should stay answerable by text is the owner's to decide, not this rule's.
func TestAskTextOfACardTheCoreTakesIsUnchanged(t *testing.T) {
	const permission = "Wants your approval for “example_tool”:\nDo the example\n\nReply “allow” to let it do this once, or “deny” to stop it. After “deny”, a colon and a reason say why, e.g. “deny: use the other file”."
	no := false
	class := func(c proto.DecisionClass) proto.Interaction {
		return permissionCard(func(ix *proto.Interaction) { ix.DecisionClass = c })
	}
	for name, tc := range map[string]struct {
		ix   proto.Interaction
		want string
	}{
		"ordinary":       {permissionCard(nil), permission},
		"money":          {class(proto.DecisionMoney), permission},
		"irreversible":   {class(proto.DecisionIrreversible), permission},
		"in person":      {class(proto.DecisionInPerson), permission},
		"outward":        {class(proto.DecisionOutward), permission},
		"not reversible": {permissionCard(func(ix *proto.Interaction) { ix.Reversible = &no }), permission},
		"owner proposal": {permissionCard(func(ix *proto.Interaction) {
			ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID = true, "batch", "item"
		}), permission},
		"wording hints only": {permissionCard(func(ix *proto.Interaction) {
			ix.LintReport = &proto.VoiceLintReport{SoftHints: []proto.VoiceLintSoftHint{{}}}
		}), permission},
		"usable default sender": {permissionCard(func(ix *proto.Interaction) {
			ix.SenderOptions, ix.DefaultSender = []proto.SenderOption{{Key: "bot", Label: "Bot"}}, "bot"
		}), permission},
		"plan": {proto.Interaction{Kind: proto.IxPlan, Plan: "1. Read it"}, "The agent wrote a plan:\n\n1. Read it\n\nReply 1 to approve and run it on its own, 2 to approve and auto-accept file edits, or “deny” to send it back. You can also write what to change; it goes back with your note."},
		"question": {proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which?",
			Options: []proto.QuestionOption{{Label: "A"}, {Label: "B"}}}}}, "The agent asks: Which?\n1. A\n2. B\n\nReply with a number, or write your answer."},
		"dialog": {proto.Interaction{Kind: proto.IxScreen, Dialog: &dialogwire.Dialog{Question: "Go on?",
			Options: []dialogwire.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}},
			"The terminal is asking:\nGo on?\n1. Yes\n2. No\n\nReply with a number."},
	} {
		text, answerable := AskText(i18n.En, tc.ix, NewAsk("examplechat", tc.ix, time.Now()))
		if !answerable || text != tc.want {
			t.Errorf("%s: answerable %v, text %q, want %q", name, answerable, text, tc.want)
		}
	}
	// Cards that already named another place keep their words.
	fields := permissionCard(func(ix *proto.Interaction) {
		ix.ToolName, ix.ToolInput = proto.SecretRunTool, json.RawMessage(`{"delivery":"env"}`)
		ix.Fields = []proto.Field{{Key: "password", Label: "Password"}}
	})
	if text, answerable := AskText(i18n.En, fields, NewAsk("examplechat", fields, time.Now())); answerable ||
		text != "There's a step to fill in in the app before this can be approved: Do the example" {
		t.Errorf("a card with fields: %v %q", answerable, text)
	}
}

func TestRefusedCardReadsInEveryLanguage(t *testing.T) {
	ix := permissionCard(func(ix *proto.Interaction) { ix.ToolName = proto.SecretHandoffTool })
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text, _ := AskText(l, ix, NewAsk("examplechat", ix, time.Now()))
		if !strings.Contains(text, "Do the example") || text != i18n.T(l, "channel-asks.other", i18n.Args{"summary": "Do the example"}) {
			t.Errorf("%s: %q", l, text)
		}
	}
}

// The rule says what testdata/reply_rule.json does; channelpace's TestReplyRuleIsTheCores holds the core's checks to the
// same file.
func TestReplyRefused(t *testing.T) {
	raw, err := os.ReadFile("testdata/reply_rule.json")
	var cases map[string]proto.Interaction
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for name, card := range cases {
		if got := ReplyRefused(card); got != strings.HasPrefix(name, "refused: ") {
			t.Errorf("%s: ReplyRefused is %v", name, got)
		}
	}
}
