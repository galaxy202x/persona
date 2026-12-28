package transcripttext

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Project marks, on items going to the apps, the user lines Persona wrote for the model (a task's notice, a
// scheduled run, a wake-up…): the apps show one line instead of a bubble with the model's instructions in it
// (docs/protocol/protocol.md "Messages injected by Persona"). Read off the text so old lines get it too.
// App delivery IDs keep their messages user-authored; logical relay and restart continuation IDs can carry provenance.
// A task notice is tied to its task when the assistant's report names one open task by that title. A reply's language
// (text_lang) comes from the node with the item and passes through unchanged.
func Project(items []proto.Item, lang i18n.Lang, taskByTitle func(string) string) []proto.Item {
	if slices.ContainsFunc(items, transcript.IsRefusedNotice) {
		items = slices.Clone(items) // the machine's own page stays as it was read
	}
	for i := range items {
		it := &items[i]
		if transcript.IsRefusedNotice(*it) {
			// A notice would go into the work between two messages. This line is drawn where a message would be, as all of Persona's are.
			in := &proto.Injected{Kind: proto.InjectedSystem, State: "refused", Line: it.Text}
			in.Line = Line(lang, in)
			it.Role, it.Kind, it.Text, it.Queued, it.Injected = "user", proto.KindText, in.Line, true, in
			continue
		}
		explicitSupervisionSource := it.Source != nil && it.Source.Kind == proto.SourceSupervision
		it.Source = prompts.ItemSource(*it)
		if it.Source != nil && it.Source.Kind == proto.SourceScheduledTask {
			continue // already classified by the runtime; its visible instructions are not a Persona envelope
		}
		logicalRelay := strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix+"relay-")
		if it.Role != "user" || it.Kind != proto.KindText || (it.ClientMsgID != "" && !logicalRelay && !transcript.IsAutoResumeContinuationID(it.ClientMsgID)) || it.From != "" || it.Injected != nil || prompts.UserAuthoredContext(it.Text) {
			continue
		}
		in := transcript.InjectedInput(*it)
		logicalSupervision := logicalRelay && it.Source != nil && it.Source.Kind == proto.SourceSupervision
		logicalOwnerCard := in != nil && in.Kind == proto.InjectedSystem && in.State == "ask_answered" &&
			logicalRelay && it.Source != nil && it.Source.Kind == proto.SourceNotice && it.Source.OwnerSubscribed
		if in == nil || logicalRelay && !logicalSupervision && !logicalOwnerCard && !prompts.IsApprovalResult(in) {
			continue
		}
		if prompts.IsRoutedCardInjected(in) {
			// Routed-card review classification cannot be self-attested from historical
			// text alone: require a non-self-attesting server/runtime delivery credential.
			relayID := prompts.RelayMessageID(it.Text)
			trustedDelivery := explicitSupervisionSource ||
				(logicalSupervision && relayID != "" && it.ClientMsgID == proto.SegmentOnceIDPrefix+relayID)
			if !trustedDelivery {
				if !explicitSupervisionSource {
					it.Source = nil
				}
				continue
			}
		}
		if in.Kind == proto.InjectedTaskNotice {
			in.TodoID = taskByTitle(in.Title)
		}
		in.Line = Line(lang, in)
		it.Injected = in
		it.Source = prompts.ItemSource(*it)
	}
	return items
}

// injectedLine is the one line the apps show for an injected message, in l (docs/protocol/i18n.md). The message itself stays as
// the model read it; localized wakes carry a structured marker and legacy messages retain their template fallback.
// The line follows the viewer's language. ParseInjected supplies the canonical zh-Hans line.
func Line(l i18n.Lang, in *proto.Injected) string {
	if prompts.IsApprovalResult(in) {
		return prompts.ApprovalResultLine(l, in)
	}
	if in.Kind == proto.InjectedExtensionEvent {
		if in.Line != "" {
			return in.Line
		}
		if in.Title != "" {
			return i18n.T(l, "injected.extension_event", i18n.Args{"title": in.Title})
		}
		return i18n.T(l, "injected.extension_event_generic")
	}
	if l == i18n.ZhHans {
		return in.Line
	}
	args := i18n.Args{"title": in.Title}
	switch in.Kind {
	case proto.InjectedTaskNotice:
		if in.State != "" {
			return i18n.T(l, "injected.task_"+in.State, args)
		}
	case proto.InjectedFollowup:
		switch in.State {
		case "wake":
			return i18n.T(l, "injected.wake", args)
		case "limit_continue":
			return i18n.T(l, "injected.limit_continue")
		case "limit_fallback":
			return i18n.T(l, "injected.limit_fallback")
		case "once":
			return i18n.T(l, "injected.followup_due", args)
		case "daily", "interval":
			return i18n.T(l, "injected.routine_started", args)
		}
	case proto.InjectedSystem:
		switch in.State {
		case "supervise":
			if prompts.IsRoutedCardInjected(in) {
				return i18n.T(l, "injected.internal_card_review")
			}
		case "inbox":
			return i18n.T(l, "injected.inbox_update", args)
		case "ask_answered":
			return i18n.T(l, "injected.ask_answered", args)
		case "ask_expired", "ask_closed", "ask_todo_answered", "ask_todo_defaulted", "ask_todo_dropped", "answer_again", "restart_continued", "refused":
			return i18n.T(l, "injected."+in.State)
		}
		if in.State == "lost_tasks" {
			// the count is in the Chinese line: "node restarted, 3 background tasks stopped"
			n := 0
			for _, f := range strings.FieldsFunc(in.Line, func(r rune) bool { return r < '0' || r > '9' }) {
				for _, c := range f {
					n = n*10 + int(c-'0')
				}
				break
			}
			if n > 0 {
				return i18n.T(l, "injected.lost_tasks_n", i18n.Args{"count": n})
			}
			return i18n.T(l, "injected.lost_tasks")
		}
	}
	return in.Line
}
