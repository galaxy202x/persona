package turnread

import (
	"bytes"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/proto"
)

// Whether the tool call a card asks about has finished, read from the session's items: its own result, or for a
// permission hook that left its call's id behind, a later assistant message after the one call that matches it exactly.
// It moved here from the assistant root's fleet_ix_terminal.go (#7891), which ends the card.

// PlanCallFinished is whether items hold the result of the tool call ix asks about, or a later assistant message after a permission
// call whose hook was left behind. The rest of the call's own message proves nothing: parallel calls are written while its
// dialog still waits. PermissionRequest in some Claude Code versions omits tool_use_id; then only a unique,
// recent call with the same tool name and canonically identical input identifies the call. Ambiguous calls, missing
// timestamps, missing rounds and earlier results fail closed. Ending or passing the call never invents an approval.
func PlanCallFinished(ix proto.Interaction, items []proto.Item) bool {
	id, callSeq, callRound := ix.ToolUseID, 0, ""
	if id == "" {
		if ix.CreatedAt.IsZero() {
			return false
		}
		if ix.Kind == proto.IxPermission {
			id, callSeq, callRound = permissionCall(ix, items)
		} else {
			for _, it := range items {
				if it.Role != "assistant" || it.Kind != proto.KindToolUse || it.ToolName != "ExitPlanMode" || it.ToolUseID == "" ||
					it.TS.IsZero() || it.TS.After(ix.CreatedAt) || ix.CreatedAt.Sub(it.TS) > 30*time.Second {
					continue
				}
				if id != "" && id != it.ToolUseID {
					return false // two candidate plans: neither can be safely attributed to this hook
				}
				id = it.ToolUseID
			}
		}
	}
	if id == "" {
		return false
	}
	// First pass: check every loaded page for the call's own tool_result. checkPlanInteraction appends pages newest
	// first, so a single-pass loop would inspect newer-page assistant text before an older page's non-final WaitingText
	// or ClarifyingText result (#12918).
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindToolResult && it.ToolUseID == id &&
			!it.TS.IsZero() && !it.TS.Before(ix.CreatedAt) {
			return !nonFinalApprovalResult(it)
		}
	}
	if ix.Kind != proto.IxPermission || ix.ToolUseID != "" || callRound == "" {
		return false
	}
	for _, it := range items {
		if it.Seq <= callSeq || it.Role != "assistant" || !it.TS.After(ix.CreatedAt) ||
			it.AssistantRound == "" || it.AssistantRound == callRound {
			continue
		}
		switch it.Kind {
		case proto.KindText, proto.KindThinking:
			if it.Text != "" {
				return true
			}
		case proto.KindToolUse:
			if it.ToolUseID != "" {
				return true
			}
		}
	}
	return false
}

// nonFinalApprovalResult reports whether a tool_result is a prepared hook's non-final waiting or clarification release
// rather than genuine command output: either the exact release message, or a PreToolUse hook error wrapping it (#12918).
func nonFinalApprovalResult(it proto.Item) bool {
	text := strings.TrimSpace(it.Text)
	if strings.HasPrefix(text, "PreToolUse:") {
		const marker = "hook error:"
		i := strings.Index(text, marker)
		if !it.IsError || i < 0 {
			return false
		}
		text = strings.TrimSpace(text[i+len(marker):])
	}
	return text == approvalops.WaitingText ||
		strings.HasPrefix(text, approvalops.WaitingText+" ") ||
		text == approvalops.ClarifyingText ||
		strings.HasPrefix(text, approvalops.ClarifyingText+" ")
}

// permissionCall finds the only call that can be this hook's request. Tool input, not timing alone, supplies the identity
// PermissionRequest omitted. A repeated transcript entry with the same id is one call; two different ids are ambiguous.
// It returns the call's id, seq and assistant round; the round is empty when the source cannot prove one.
func permissionCall(ix proto.Interaction, items []proto.Item) (id string, seq int, round string) {
	want, err := ownercard.CanonicalAction(ix.ToolInput)
	if err != nil {
		return "", 0, ""
	}
	for _, it := range items {
		if it.Role != "assistant" || it.Kind != proto.KindToolUse || it.ToolName != ix.ToolName || it.ToolUseID == "" ||
			it.TS.IsZero() || it.TS.After(ix.CreatedAt) || ix.CreatedAt.Sub(it.TS) > 30*time.Second {
			continue
		}
		got, err := ownercard.CanonicalAction(it.ToolInput)
		if err != nil || !bytes.Equal(got, want) {
			continue
		}
		if id != "" && id != it.ToolUseID {
			return "", 0, ""
		}
		if id == "" || it.Seq > seq {
			id, seq, round = it.ToolUseID, it.Seq, it.AssistantRound
		}
	}
	return id, seq, round
}
