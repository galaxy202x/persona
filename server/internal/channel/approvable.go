package channel

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Tools whose cards only the owner's own answer in the app allows. This library cannot import their owners.
const (
	collabSendTool  = "collab_send"              // extmgr/collab_executor.go
	actionBatchTool = "propose_external_actions" // actionbatch.Tool
)

// ReplyRefused says whether the core turns down the owner's yes to ix when it comes from a channel, whatever the
// channel: the one rule for what a channel may offer to approve. The core refuses on its own (the assistant's
// channelResolveAt and resolveActiveAnswer), and channelpace's TestReplyRuleIsTheCores holds the two together; this
// keeps a channel from promising what would then fail. It is no judgement of risk: a payment the core takes from a
// channel is not refused here. Cards with fields are AskText's own case, since one channel can fill some in
// (CanSubmitPermissionFields), and a settings card is known by its id to the assistant alone and is not sent to channels.
func ReplyRefused(ix proto.Interaction) bool {
	switch {
	case ix.TerminalOnly: // only the place that asked takes the answer
		return true
	case ix.ToolName == proto.SecretHandoffTool, proto.SecretRunEnvInteraction(ix): // needs a device that showed the card
		return true
	case ix.ToolName == collabSendTool, ix.OwnerProposal && ix.ToolName == actionBatchTool: // the app's own answer only
		return true
	case ix.HasVoiceLintHardBlocks(): // its warnings are acknowledged on the card
		return true
	}
	return len(ix.SenderOptions) > 0 && !slices.ContainsFunc(ix.SenderOptions, func(o proto.SenderOption) bool {
		return o.Key == ix.DefaultSender && !o.Disabled // a plain yes sends as the default sender
	})
}

// Where a card ReplyRefused is answered (Ask.Refused).
const (
	refusedInApp      = "app"
	refusedInTerminal = "terminal"
	// RefusedTyped: its buttons in this channel answer it, a typed reply does not.
	RefusedTyped = "typed"
)

// refuse has a wait as the refused card ix, and is what a channel says of it: where it is answered, never how to reply.
func refuse(l i18n.Lang, ix proto.Interaction, a *Ask) string {
	a.Refused, a.Later = refusedInApp, true
	if !ix.TerminalOnly {
		return i18n.T(l, "channel-asks.other", i18n.Args{"summary": cmp.Or(FirstLine(ix.Summary), toolName(l, ix))})
	}
	a.Refused = refusedInTerminal
	a.numberOptions(ix) // so that a number is known to be meant for it
	what := ToReadText(ix)
	if ix.Kind == proto.IxScreen {
		if what = ix.Summary; ix.Dialog != nil {
			what = cmp.Or(strings.TrimSpace(ix.Dialog.Question), what)
		}
		what = Clip(what, 1500)
	}
	return what + "\n\n" + refusedWhere(l, a)
}

// refusedWhere says where the refused card a waits for is answered.
func refusedWhere(l i18n.Lang, a *Ask) string {
	switch {
	case a.Refused == RefusedTyped:
		return i18n.T(l, "channel-asks.again_button")
	case a.Refused != refusedInTerminal:
		return i18n.T(l, "channel-asks.again_app")
	case a.Kind == proto.IxScreen:
		return i18n.T(l, "assistant-codex_delivery.terminal_review")
	}
	return i18n.T(l, "assistant-codex_delivery.terminal_only")
}

// maxPermissionText is how much of what a permission asks to do AskText shows, in characters.
const maxPermissionText = 1500

// PermissionFits says whether AskText shows all of what permission ix asks to do and why, with nothing cut.
func PermissionFits(ix proto.Interaction) bool {
	what := utf8.RuneCountInString(strings.TrimSpace(ix.Summary))
	const label = 20 // the words before the reason, in any language
	return what > 0 && what+label+utf8.RuneCountInString(ix.Reason) <= maxPermissionText
}

// RefuseInApp has a wait as a card this channel may not approve (Ask.Refused), and is the text asking it: ix is answered
// in the app, with a line on what it is about.
func RefuseInApp(l i18n.Lang, ix proto.Interaction, a *Ask) string {
	a.Refused, a.Later = refusedInApp, true
	a.numberOptions(ix)
	about := ix.Summary
	switch {
	case about != "":
	case len(ix.Questions) > 0:
		about = ix.Questions[0].Question
	case ix.Dialog != nil:
		about = ix.Dialog.Question
	case ix.Kind == proto.IxPlan:
		about = ix.Plan
	}
	return AskHead(l, a) + i18n.T(l, "channel-asks.other", i18n.Args{"summary": cmp.Or(FirstLine(about), toolName(l, ix))})
}
