package cardpolicy

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// questionTimeoutTools are the Agent question tools whose answer may be any text: Claude Code's AskUserQuestion and
// Codex's request_user_input. Other runtimes' questions (and Codex's asynchronous ones) keep waiting.
var questionTimeoutTools = []string{"AskUserQuestion", "request_user_input"}

// GoesOnUnanswered reports whether ix, by itself, is an Agent's question that goes on when nobody answers it. The owner's
// are not: typed in person, private, outward, classified, left to them with context, or one that cannot be undone. Nor is a
// shared Codex's, whose node passes on what the owner said only.
func GoesOnUnanswered(ix proto.Interaction) bool {
	if ix.Kind != proto.IxQuestion || len(ix.Questions) == 0 || !slices.Contains(questionTimeoutTools, ix.ToolName) || CodexObserverCard(ix) {
		return false
	}
	return !(SecretOrForm(ix) || ix.Private || ix.OutwardWrite || ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.DecisionClass != "" ||
		ix.Delegate != nil || ix.NoExpiry || OrcaOwnerItemCard(ix) || ix.Reversible != nil && !*ix.Reversible)
}
