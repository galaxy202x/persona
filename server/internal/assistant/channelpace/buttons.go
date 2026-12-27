package channelpace

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The buttons of a question in a channel with asks: buttons (docs/extensions/channels.md "Questions with buttons").
// The hub decides them here; the channel draws them and says which was pressed. Nothing is stored: the same card gives
// the same token and the same buttons, so a press is read by working them out again.

const (
	maxAskActions  = 6  // ChannelAsk.actions
	maxActionTitle = 20 // MessagingAction.title, in characters
)

// askButton is one button and the answer a press of it gives.
type askButton struct {
	action wire.MessagingAction
	answer proto.Resolution
}

// ButtonApprovable says whether a button in a channel may approve ix. It is channel.ReplyRefused, what the core turns
// down from any channel, and on top of it what only the app may approve: a settings card (settingsCard, as
// ownercard.ClassifyOnly takes it, which leaves both to their own flows), a form or a secret, an extension's page, a
// payment, an irreversible decision and one that needs the owner in person. An exact owner-action proposal may be
// approved when its whole text is on the card. An outward or deleting action (ownercard.OnlyApproval) is the owner's
// to allow, and it is the owner who presses.
func ButtonApprovable(ix proto.Interaction, settingsCard bool, uiConfirmTool string) bool {
	if settingsCard || channel.ReplyRefused(ix) {
		return false
	}
	if _, apart := senderLines(ix); !apart {
		return false
	}
	why := ownercard.ClassifyOnly(ix, settingsCard, uiConfirmTool)
	if why == ownercard.OnlyOwnerAction && ownercard.IsProposal(ix) && channel.PermissionFits(ix) {
		// What the proposal itself does still counts: read it again as an ordinary card.
		ix.OwnerProposal, ix.ApprovalBatchID = false, ""
		why = ownercard.ClassifyOnly(ix, settingsCard, uiConfirmTool)
	}
	return why == ownercard.OnlyNone || why == ownercard.OnlyApproval
}

// ButtonAsk is ix as a question with buttons in channel a.Channel: the text question (channel.AskText, which fills in a)
// and its buttons, without how to answer in words where only they answer it (channel.RefusedTyped). Of several questions it
// asks the first (stepAsk the rest). ask is nil when it is answered by typing (several choices, no options or too many) or not in this channel at all: the text then says where. waits is AskText's: a card no button approves waits too, so
// that a yes typed for it reaches no earlier question (channel.Ask.Refused).
func ButtonAsk(l i18n.Lang, ix proto.Interaction, a *channel.Ask, settingsCard bool, uiConfirmTool string) (text string, waits bool, ask *wire.ChannelAsk) {
	text, waits = channel.AskText(l, ix, a)
	if !waits || a.Refused != "" {
		return text, waits, nil
	}
	if !ButtonApprovable(ix, settingsCard, uiConfirmTool) {
		return channel.RefuseInApp(l, ix, a), true, nil
	}
	if ask = drawnAsk(l, a.Channel, ix, 0); ask != nil && ix.Kind != proto.IxQuestion {
		a.Refused, a.Later = channel.RefusedTyped, true
		text, _ = channel.AskText(l, ix, a)
	}
	if len(ix.SenderOptions) > 0 {
		if ask == nil { // more senders than fit: a typed yes would not say which
			return channel.RefuseInApp(l, ix, a), true, nil
		}
		lines, _ := senderLines(ix)
		text += i18n.T(l, "channel-asks.senders", i18n.Args{"list": i18n.Verbatim(strings.Join(lines, "\n"))})
	}
	return text, true, ask
}

// stepAsk is the buttons of the question a, an ask of several, is at; nil when it is answered by typing.
func stepAsk(l i18n.Lang, a *channel.Ask) *wire.ChannelAsk {
	return drawnAsk(l, a.Channel, proto.Interaction{ID: a.ID, Kind: a.Kind, Questions: a.Questions, CreatedAt: a.CreatedAt}, a.Step)
}

func drawnAsk(l i18n.Lang, ch string, ix proto.Interaction, step int) *wire.ChannelAsk {
	buttons := askButtons(l, ix, step)
	if len(buttons) == 0 {
		return nil
	}
	ask := &wire.ChannelAsk{Token: channel.AskToken(ch, ix.ID, ix.CreatedAt)}
	for _, b := range buttons {
		ask.Actions = append(ask.Actions, b.action)
	}
	return ask
}

// ButtonPress reads a press of action on the card token names in channel ch as the answer to ix, the question waiting now
// (of several, the one at step). Not ok: another card's or an earlier occurrence's token, or an action the card does
// not have now. confirm is the sentence the owner has to confirm first. The caller has checked that the owner pressed.
func ButtonPress(l i18n.Lang, ch string, ix proto.Interaction, step int, settingsCard bool, uiConfirmTool, token, action string, confirmed bool) (r proto.Resolution, confirm string, ok bool) {
	if token != channel.AskToken(ch, ix.ID, ix.CreatedAt) || !ButtonApprovable(ix, settingsCard, uiConfirmTool) {
		return r, "", false
	}
	buttons := askButtons(l, ix, step)
	i := slices.IndexFunc(buttons, func(b askButton) bool { return b.action.ID == action })
	switch {
	case i < 0:
		return r, "", false
	case buttons[i].action.Confirm != "" && !confirmed:
		return r, buttons[i].action.Confirm, true
	}
	return buttons[i].answer, "", true
}

// askButtons are ix's buttons, in order; none when it is answered by typing. Of several questions they are the one's at
// step, whose number their ids carry: a press on an earlier one's message names no button.
func askButtons(l i18n.Lang, ix proto.Interaction, step int) []askButton {
	yes, no := true, false
	var out []askButton
	add := func(id, title string, answer proto.Resolution) *wire.MessagingAction {
		out = append(out, askButton{wire.MessagingAction{ID: id, Title: actionTitle(title)}, answer})
		return &out[len(out)-1].action
	}
	label := func(key string) string { return i18n.T(l, "channel-asks."+key) }
	switch ix.Kind {
	case proto.IxQuestion:
		if step < 0 || step >= len(ix.Questions) || ix.Questions[step].MultiSelect || len(ix.Questions[step].Options) == 0 {
			return nil
		}
		q, at := ix.Questions[step], ""
		if step > 0 {
			at = "q" + strconv.Itoa(step) + "_"
		}
		for i, o := range q.Options {
			add(at+"o"+strconv.Itoa(i), o.Label, proto.Resolution{Answers: map[string]string{q.Question: o.Label}})
		}
		add(at+"dismiss", label("button_dismiss"), proto.Resolution{Dismiss: true})
	case proto.IxPlan:
		add("edits", label("button_approve_edits"), proto.Resolution{Approve: &yes, Mode: "acceptEdits"})
		add("run", label("button_approve_run"), proto.Resolution{Approve: &yes, Mode: "bypassPermissions"}).Confirm = label("confirm_run")
		add("back", label("button_send_back"), proto.Resolution{Approve: &no}).Destructive = true
	case proto.IxPermission:
		if len(ix.SenderOptions) > 0 {
			n := 0
			for i, o := range ix.SenderOptions {
				if !o.Disabled {
					n++ // its number in senderLines, since a title can be cut short
					add("s"+strconv.Itoa(i), strconv.Itoa(n)+". "+o.Label, proto.Resolution{Allow: &yes, SelectedSender: o.Key})
				}
			}
		} else {
			add("allow", label("button_allow"), proto.Resolution{Allow: &yes})
		}
		add("deny", label("button_deny"), proto.Resolution{Allow: &no}).Destructive = true
		if keepsAlways(ix) {
			add("always", label("button_always"), proto.Resolution{Allow: &yes, Always: true}).Confirm = label("confirm_always")
		}
	case proto.IxScreen:
		if ix.Dialog == nil || ix.Dialog.Multi {
			return nil
		}
		for i, o := range ix.Dialog.Options {
			if o.Kind == "" { // the others want words typed
				add("o"+strconv.Itoa(i), o.Label, proto.Resolution{Option: o.Key})
			}
		}
	}
	if len(out) > maxAskActions || slices.ContainsFunc(out, func(b askButton) bool { return b.action.Title == "" }) {
		return nil // too many to draw, or one that would say nothing: the text lists them all
	}
	return out
}

// senderLines are the senders ix may be sent as, numbered as their buttons are, each with its whole name and detail. Not
// apart: one has no name, or reads the same as another, so that the owner could not know which they approve.
func senderLines(ix proto.Interaction) (lines []string, apart bool) {
	seen := map[string]bool{}
	for _, o := range ix.SenderOptions {
		line, detail := strings.Join(strings.Fields(o.Label), " "), strings.Join(strings.Fields(o.Detail), " ")
		if line == "" && !o.Disabled {
			return nil, false
		}
		if detail != "" {
			line += " — " + detail
		}
		if key := strings.ToLower(line); seen[key] {
			return nil, false
		} else {
			seen[key] = true
		}
		if !o.Disabled {
			lines = append(lines, strconv.Itoa(len(lines)+1)+". "+line)
		}
	}
	return lines, true
}

// keepsAlways says whether "Always allow" would be kept for permission ix: the manager's word where it gave one, else
// what the card says it keeps, else Claude's own session rule. A choice of sender is made each time.
func keepsAlways(ix proto.Interaction) bool {
	switch {
	case len(ix.SenderOptions) > 0:
		return false
	case ix.AlwaysHonored != nil:
		return *ix.AlwaysHonored
	}
	return ix.AlwaysLabel != "" || (ix.Agent == "" || ix.Agent == "claude") && ix.SessionID != ""
}

// actionTitle is s on one line of at most maxActionTitle characters; the message has the option in full.
func actionTitle(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > maxActionTitle {
		return strings.TrimSpace(string(r[:maxActionTitle-1])) + "…"
	}
	return string(r)
}
