package autonomy

import (
	"bytes"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// MessageSendSenderAllowsAutonomous reports whether a prepared message_send draft is eligible for
// cardless autonomous delivery. Outward messages in autonomous mode may ONLY send without owner
// confirmation when the configured identity is empty or "bot" and defaultSender resolves uniquely
// to an enabled bot SenderOption; personal ("user") identity sends and unavailable/unselected/ambiguous
// bot sends always fail closed to an owner approval card.
func MessageSendSenderAllowsAutonomous(identity string, options []proto.SenderOption, defaultSender proto.SenderKey) bool {
	return MessageSendSenderAllowsAutonomousWithUser(identity, options, defaultSender, false)
}

// MessageSendSenderAllowsAutonomousWithUser mirrors MessageSendSenderAllowsAutonomous and, when
// allowUserSender is true (the owner explicitly turned assistant.outbound_user_confirm off), also
// admits a configured "user" identity or a unique enabled personal ("user") SenderOption while
// preserving fail-closed checks on unknown identities, missing/disabled/duplicate options, and bot_invite.
func MessageSendSenderAllowsAutonomousWithUser(identity string, options []proto.SenderOption, defaultSender proto.SenderKey, allowUserSender bool) bool {
	id := strings.TrimSpace(identity)
	switch {
	case id == "", strings.EqualFold(id, string(proto.OutboundIdentityBot)):
	case allowUserSender && strings.EqualFold(id, string(proto.OutboundIdentityUser)):
	default:
		return false
	}
	return senderOptionsAllowAutonomous(options, defaultSender, true, allowUserSender) == ""
}

func senderOptionsAllowAutonomous(options []proto.SenderOption, defaultSender proto.SenderKey, requireOptions, allowUserSender bool) string {
	if len(options) == 0 {
		if requireOptions {
			return "outbound_sender_unverified"
		}
		return ""
	}
	if strings.TrimSpace(string(defaultSender)) == "" {
		return "outbound_sender_selection_required"
	}
	var matched *proto.SenderOption
	matches := 0
	for i := range options {
		if options[i].Key != defaultSender {
			continue
		}
		matches++
		matched = &options[i]
	}
	if matches != 1 {
		return "outbound_sender_unavailable"
	}
	if matched.Disabled {
		return "outbound_sender_unavailable"
	}
	if proto.IsBotInviteSenderKey(matched.Key) {
		return "outbound_bot_invite_owner_approval_required"
	}
	if matched.Identity == proto.OutboundIdentityBot {
		return ""
	}
	if allowUserSender && matched.Identity == proto.OutboundIdentityUser {
		return ""
	}
	return "outbound_user_identity_owner_approval_required"
}

func denyOutboundSender(ix proto.Interaction, allowUserSender bool) string {
	requireOptions := strings.ToLower(canonicalInnerTool(ix.ToolName)) == "message_send"
	return senderOptionsAllowAutonomous(ix.SenderOptions, ix.DefaultSender, requireOptions, allowUserSender && requireOptions)
}

// isPreExecutionPersonaMessageSendPrompt reports whether ix is a non-Claude runtime's
// pre-execution MCP permission prompt for Persona's own message_send tool before toolMessageSend
// runs. Runtime permission prompts strip SenderOptions and carry OutwardWrite=false and
// GatedCommand=nil; letting EvaluateAgentCard pass this pre-execution prompt avoids popping a
// bare duplicate card before toolMessageSend enforces EvaluatePreparedCard and
// applyPreparedMessageSend.
func isPreExecutionPersonaMessageSendPrompt(ix proto.Interaction) bool {
	if ix.OutwardWrite || ix.GatedCommand != nil || len(ix.SenderOptions) != 0 {
		return false
	}
	if ix.MCPServerName != "" && !compat.IsMCPServer(ix.MCPServerName) {
		return false
	}
	inner, ok := compat.PersonaMCPTool(ix.ToolName)
	return ok && inner == "message_send"
}

// allowedGatedCLIDomains lists statically confirmed non-IM, non-mail, non-raw-API CLI domains
// whose standalone write commands do not send personal IM messages as the owner.
var allowedGatedCLIDomains = map[string]bool{
	"docs":     true,
	"sheets":   true,
	"wiki":     true,
	"drive":    true,
	"base":     true,
	"bitable":  true,
	"task":     true,
	"calendar": true,
	"approval": true,
	"vc":       true,
	"minutes":  true,
}

func isAllowedNonIMGatedCLIRef(ref string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(ref)))
	if len(fields) < 3 || fields[0] != "lark-cli" || !allowedGatedCLIDomains[fields[1]] {
		return false
	}
	return !larkfamily.IsSendKey("lark:CLI /" + strings.Join(fields[1:], "/"))
}

func gatedCommandToolInputConfirmsNonIMCLI(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	if trimmed[0] != '{' || connector.HasRepeatedField(trimmed) {
		return false
	}
	var in struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if json.Unmarshal(trimmed, &in) != nil {
		return false
	}
	var words []string
	switch {
	case strings.TrimSpace(in.Command) != "":
		if len(in.Args) > 0 {
			return false
		}
		stages, problem := ParkWatchWords(parkWatchWithoutSinkRedirects(in.Command))
		if problem != "" || len(stages) != 1 || len(stages[0]) == 0 {
			return false
		}
		words = stages[0]
		if path.Base(strings.TrimPrefix(words[0], "=")) != "lark-cli" {
			return false
		}
		words = words[1:]
	case len(in.Args) > 0:
		words = in.Args
		if path.Base(strings.TrimPrefix(words[0], "=")) == "lark-cli" {
			words = words[1:]
		}
	default:
		return false
	}
	pos := 0
	for pos < len(words) {
		w := words[pos]
		if w == "--profile" || w == "-p" {
			pos += 2
			continue
		}
		if strings.HasPrefix(w, "--profile=") {
			pos++
			continue
		}
		break
	}
	if pos+1 >= len(words) {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(words[pos]))
	subcmd := strings.ToLower(strings.TrimSpace(words[pos+1]))
	if !allowedGatedCLIDomains[domain] || subcmd == "" || strings.HasPrefix(subcmd, "-") {
		return false
	}
	cliPath := "/" + domain + "/" + subcmd
	if !strings.HasPrefix(subcmd, "+") && pos+2 < len(words) {
		if verb := strings.ToLower(strings.TrimSpace(words[pos+2])); verb != "" && !strings.HasPrefix(verb, "-") {
			cliPath += "/" + verb
		}
	}
	return !larkfamily.IsSendKey("lark:CLI " + cliPath)
}

// isGatedCommandUserMessageSend reports whether ix is a node command-gate card that could send
// an outward personal message, comment, reply, reaction, or chat share as the owner. Explicit
// bot-actor CLI sends and verified read-only cards carry OutwardWrite=false. For any
// OutwardWrite=true command-gate card, fail closed unless GatedCommand statically proves a
// non-script, non-truncated, non-preview/non-editable standalone lark-cli read or write in an
// allowed non-IM domain whose CLI route is not an outbound emit under larkfamily.IsSendKey and
// ToolInput (when present) corroborates that single clean invocation.
func isGatedCommandUserMessageSend(ix proto.Interaction) bool {
	if ix.GatedCommand == nil || !ix.OutwardWrite {
		return false
	}
	if ix.MessagePreview != nil || strings.TrimSpace(ix.EditableText) != "" || larkfamily.CardHasSendKey(ix.AlwaysKeys) {
		return true
	}
	if (ix.GatedCommand.Risk != proto.GatedCommandWrite && ix.GatedCommand.Risk != proto.GatedCommandRead) ||
		ix.GatedCommand.Script ||
		len(ix.GatedCommand.References) == 0 ||
		len(ix.GatedCommand.References) >= 3 {
		return true
	}
	for _, ref := range ix.GatedCommand.References {
		if !isAllowedNonIMGatedCLIRef(ref) {
			return true
		}
	}
	return !gatedCommandToolInputConfirmsNonIMCLI(ix.ToolInput)
}

// previewMentionCap is how many mentions the node lists in one preview (larkgate.LarkPreviewMaxMentions).
const previewMentionCap = 20

// everyoneTagRe matches a raw mention tag of everyone in the text, whatever name the tag shows.
var everyoneTagRe = lazyre.New(`(?i)<at\b[^>]*\ball\b`)

// isPreviewedUserMessageSend reports whether a command-gate card is exactly one send or reply as the owner whose text
// the card shows in full. The node fills in MessagePreview only for a command that is one gated call with fixed text and
// nothing else around it (larkgate.LarkPreviewVerdictEligible), so a script, a second call, a comment, a mail or any
// other outward write has none. The call also names its chat or the message it answers; a reply may name only the
// message, and then TargetID is empty. A cut-off text and a mention of everyone are left to the owner.
func isPreviewedUserMessageSend(ix proto.Interaction) bool {
	if ix.GatedCommand == nil || ix.MessagePreview == nil || !ix.OutwardWrite ||
		ix.GatedCommand.Risk != proto.GatedCommandWrite || ix.GatedCommand.Script || len(ix.GatedCommand.References) != 1 {
		return false
	}
	p := ix.MessagePreview
	return !p.Truncated && strings.TrimSpace(p.Body) != "" && !mentionsEveryone(p)
}

// mentionsEveryone reads the labels the node gives a mention of everyone, "(all)" added when it carries another name.
// A full list may hide one, and so may a label cut short: older nodes cut "(all)" off a long name.
func mentionsEveryone(p *proto.ApprovalMessagePreview) bool {
	return len(p.Mentions) >= previewMentionCap || everyoneTagRe.MatchString(p.Body) ||
		slices.ContainsFunc(p.Mentions, func(label string) bool {
			label = strings.ToLower(strings.TrimLeft(strings.TrimSpace(label), "@"))
			switch label {
			case "all", "everyone", "所有人", "全体成员", "全員": // i18n-ignore: the node's labels (larkgate.IsAllMentionLabel)
				return true
			}
			return strings.HasSuffix(label, "(all)") || strings.HasSuffix(label, "…")
		})
}
