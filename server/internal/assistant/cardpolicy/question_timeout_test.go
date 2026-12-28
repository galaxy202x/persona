package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGoesOnUnanswered(t *testing.T) {
	no := false
	question := func(change func(ix *proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, Agent: "codex", ToolName: "request_user_input", Questions: []proto.Question{{Question: "Which branch?"}}}
		change(&ix)
		return ix
	}
	for name, tc := range map[string]struct {
		change func(ix *proto.Interaction)
		want   bool
	}{
		"a Codex of its own":         {func(*proto.Interaction) {}, true},
		"Claude Code":                {func(ix *proto.Interaction) { ix.Agent, ix.ToolName = "claude", "AskUserQuestion" }, true},
		"a shared Codex":             {func(ix *proto.Interaction) { ix.ID = "codex-1" }, false},
		"the assistant's own":        {func(ix *proto.Interaction) { ix.ToolName = "ask_user" }, false},
		"a triage card":              {func(ix *proto.Interaction) { ix.ToolName = assistantwire.WorkCardTool }, false},
		"another runtime's question": {func(ix *proto.Interaction) { ix.ToolName = "request_user_input_async" }, false},
		"an approval":                {func(ix *proto.Interaction) { ix.Kind, ix.ToolName, ix.Questions = proto.IxPermission, "Bash", nil }, false},
		"a plan":                     {func(ix *proto.Interaction) { ix.Kind, ix.ToolName, ix.Plan = proto.IxPlan, "ExitPlanMode", "1. Do it" }, false},
		"an MCP server's form":       {func(ix *proto.Interaction) { ix.Kind = proto.IxElicitation }, false},
		"nothing asked":              {func(ix *proto.Interaction) { ix.Questions = nil }, false},
		"fields to fill in":          {func(ix *proto.Interaction) { ix.Fields = []proto.Field{{Key: "token", Label: "Token"}} }, false},
		"a password":                 {func(ix *proto.Interaction) { ix.Secret = true }, false},
		"private":                    {func(ix *proto.Interaction) { ix.Private = true }, false},
		"a decision of the owner's":  {func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionDirection }, false},
		"left to the owner":          {func(ix *proto.Interaction) { ix.Delegate = &proto.Delegate{Reason: "about the goal"} }, false},
		"cannot be undone":           {func(ix *proto.Interaction) { ix.Reversible = &no }, false},
	} {
		if got := GoesOnUnanswered(question(tc.change)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
