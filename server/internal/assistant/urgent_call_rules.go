package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/livecalls"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// urgent_call.rules and assistant.urgent_call.* in persona_settings (docs/assistant/urgent-call.md): the owner's
// urgent-call rules, Feishu oncall trigger settings, trusted bot whitelist, and undoable auto-tightenings. Every
// change goes through the owner's approval card and commits through urgentcall's Postgres revision CAS.

const urgentRulesSettingKey = "urgent_call.rules"

// urgentcall gets urgent calls on first use, including for a Service a test builds as a literal, with the loop's
// wake-up the Service's own field had before the component moved.
func (s *Service) urgentcall() *urgentcall.Component {
	if c := s.urgentcallComponent.Load(); c != nil {
		return c
	}
	s.urgentcallComponent.CompareAndSwap(nil, assembly.NewUrgentCall(s, s, assembly.UrgentCallPorts{
		Presence: s.urgentCallPresence,
		ChannelsCopied: func(machine, session, title, body string) {
			s.channelsCopied(machine, session, title, body)
		},
		ChannelsPushed: s.channelsPushed,
		ExitRedacts: func(ctx context.Context, text, sid, space string) bool {
			return s.exitPolicy(ctx, text, sid, space).Redacts()
		},
		JustMeNow: s.meetingHooks().JustMeNow,
		MainConversation: func(ctx context.Context) (machine, conversation string) {
			set := s.settings(ctx)
			return set.MachineID, set.Main
		},
		NorthStarNoted: func() { s.northStar().RecordingNoted() },
		PendingIx:      s.pendingIx,
		PushResult: func(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
			return s.pushResult(withCard(ctx, cardUrgentCall), n) // every push of a call carries its card source
		},
		RecordNotify: func(ctx context.Context, machine, session, missed string) {
			s.northStar().RecordNotify(ctx, machine, session, missed)
		},
		RedactedNotice: s.redactedNotice,
		ReviewCallLive: func(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
			livecalls.NewWired(s, s, s.broadcastLiveCalls, &s.calls, func() bool {
				return !s.writerLease.D3Closed()
			}).ReviewCallLive(ctx, c, state, device, now)
		},
		Ringer: func() urgentcall.CallRinger {
			r, _ := s.hub.(urgentcall.CallRinger)
			return r
		},
		SelfSpace: s.selfSpace,
		ToolsChanged: func() {
			if err := s.hub.Tell(assistantwire.EventToolsChanged, map[string]any{}); err != nil {
				s.logf("assistant: %s: %v", assistantwire.EventToolsChanged, err)
			}
		},
		TrackRedacts: func(ctx context.Context, space string) bool {
			return s.trackPolicy(ctx, space).Redacts()
		},
		WorkEvent: s.workEvent,
	}))
	return s.urgentcallComponent.Load()
}

func (s *Service) urgentCallPresence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence {
	s.fleet.mu.Lock()
	desktop := s.fleet.clients.DesktopActive
	s.fleet.mu.Unlock()
	activeRec := false
	if m := s.settings(ctx).MachineID; m != "" {
		activeRec, _ = s.meetingHooks().TurnAgentRunning(ctx, m)
	}
	return urgentcall.PresenceOf(desktop, snapshotCalendar(s.connectorSnapshots(ctx), now), activeRec,
		s.inboxItemHandled(itemKey), now)
}

func wrapUrgentChange(key, action, unchanged, before, after string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error)) *ownChange {
	if unchanged != "" {
		return &ownChange{summary: unchanged}
	}
	ch := &ownChange{cardText: cardText, apply: apply}
	if before != "" || after != "" {
		ch.preview = &settingChangePreview{before: before, after: after}
		ch.proposalDigest = settingProposalDigest(key, action, before, after)
	}
	return ch
}

func urgentCallOwnSettings(s *Service) []ownSetting {
	out := []ownSetting{s.urgentRulesSetting()}
	s.urgentcall().SettingEntries(func(key string, actions []string, get func(context.Context) (string, error),
		prepare func(context.Context, string, json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)) {
		wrap := func(ctx context.Context, action string, raw json.RawMessage) (*ownChange, error) {
			u, b, a, ct, ap, err := prepare(ctx, action, raw)
			if err != nil {
				return nil, err
			}
			return wrapUrgentChange(key, action, u, b, a, ct, ap), nil
		}
		o := ownSetting{Setting: settings.ManagerEntry(key, actions), get: get}
		if slices.Contains(actions, "set") {
			o.set = func(ctx context.Context, raw json.RawMessage) (*ownChange, error) { return wrap(ctx, "set", raw) }
		} else {
			o.change = wrap
		}
		out = append(out, o)
	})
	return out
}

func (s *Service) urgentRulesSetting() ownSetting {
	return ownSetting{Setting: Setting{Key: urgentRulesSettingKey, Title: "What counts as urgent (urgent calls)",
		Actions: []string{"get", "add", "update", "remove"},
		About: "the rules an urgent_call with why rule must match; the built-in ones are money_loss, harm and agent_disaster. " +
			"Add one only when the owner asked to be called about that kind of matter, in their words, after reading it back to them",
		Value: `add: {"text": "<the kind of matter, in the owner's words>"}; update: {"id", "text"}; remove: {"id"}`},
		get: s.getUrgentRules, change: s.changeUrgentRules}
}

func (s *Service) getUrgentRules(ctx context.Context) (string, error) {
	return s.urgentcall().FormatRulesSummary(ctx)
}

func (s *Service) changeUrgentRules(ctx context.Context, action string, raw json.RawMessage) (*ownChange, error) {
	u, b, a, ct, ap, err := s.urgentcall().PrepareRuleChange(ctx, action, raw)
	if err != nil {
		return nil, err
	}
	return wrapUrgentChange(urgentRulesSettingKey, action, u, b, a, ct, ap), nil
}
