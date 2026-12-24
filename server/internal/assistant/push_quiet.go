package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/notifygate"
)

// The hub's low-distraction mode, as the assistant honours it (docs/server/server.md "Push grading"), is the
// decision-rights gate's (internal/assistant/notifygate's push_quiet.go). The root keeps the switch's type under its
// name, for service.go's pushQuiet, and the names its callers read.

// quietSwitch overrides the hub's answer in tests (notifygate.Quiet).
type quietSwitch = notifygate.Quiet

// quietModeOn says whether the hub's push tiering switch is on (notifygate.Component.QuietModeOn).
func (s *Service) quietModeOn(ctx context.Context) bool { return s.notifyGate().QuietModeOn(ctx) }

// quietHoldsAsk: low-distraction mode keeps ask a off the Feishu bot: a conclusion (task_review accepted, cannot) or a "Please verify"
// is listed by the briefing, the board and the web app instead (NoCard), as one held for a briefing is. A decision is
// not: what the owner must decide still goes out (its own push is P0, todo_ask.go).
func (s *Service) quietHoldsAsk(ctx context.Context, a *acceptAsk) bool {
	return a != nil && !decideAsk(a) && s.quietModeOn(ctx)
}

// askKind names ask a in a log line.
func askKind(a *acceptAsk) string {
	if a.Conclusion {
		return "conclusion"
	}
	return "acceptance"
}

// leaderReportLevel is the push level a leader report carries to the extensions in low-distraction mode
// (notifygate.Component.LeaderReportLevel).
func (s *Service) leaderReportLevel(ctx context.Context, kind string) string {
	return s.notifyGate().LeaderReportLevel(ctx, kind)
}

// notifyGate is the Service's decision-rights gate for notify_user and phone_notify (internal/assistant/notifygate),
// with the low-distraction switch's override and a track's push_cap. It holds no state, so each use makes it on the
// Service, a Service a test builds as a literal too; the switch's override is the Service's pushQuiet.
func (s *Service) notifyGate() *notifygate.Component {
	return assembly.NewNotifyGate(s, assembly.NotifyGatePorts{
		AttentionNow:      s.attentionNow,
		ConversationSpace: s.conversationSpace,
		InboxOrigin:       s.inboxOrigin,
		IsMain:            s.isMain,
		MainAndSupervisor: func(ctx context.Context) (main, supervisor string) {
			cfg := s.settings(ctx)
			return cfg.Main, cfg.BackgroundSupervisor
		},
		OwnerSubscribedExternalWatch: s.ownerSubscribedExternalWatch,
		Quotes:                       func() *notifygate.Quotes { return &s.notifs.quotes },
		Schedule:                     s.schedule,
		TaskOrigin:                   s.notifyTaskOrigin,
		Tracks: func(ctx context.Context) []notifygate.Track {
			list := s.tracks(ctx)
			out := make([]notifygate.Track, len(list))
			for i := range list {
				out[i] = &trackRow{list[i]}
			}
			return out
		},
	}, &s.pushQuiet, cardNotifyScheduled, cardNotifyOwnerAsked, reportLead)
}

// notifyTaskOrigin reads the conversations' origins: session's, when it is OriginTask and its machine matches.
func (s *Service) notifyTaskOrigin(machine, session string) string {
	origins, ok := s.conversationOrigins()
	if !ok {
		return ""
	}
	if o, found := origins[session]; found && o.origin == OriginTask && (machine == "" || o.machine == "" || o.machine == machine) {
		return o.ref
	}
	return ""
}

// notifyGateDecision is the gate's verdict, under the name tools.go and fleet_tools.go read it.
type notifyGateDecision = notifygate.Decision

// classifyNotifyAlert is the gate's class for a notify_user call (notifygate.Component.Classify), as tools.go calls it:
// the caller settles the owner quote it holds (Decision.Quote).
func (s *Service) classifyNotifyAlert(ctx context.Context, machine, session, rawLevel, ownerQuote, defaultSource string, now time.Time) notifyGateDecision {
	return s.notifyGate().Reserving().Classify(ctx, machine, session, rawLevel, ownerQuote, defaultSource, now)
}

// evaluatePhoneNotifyGate is the gate's verdict on a phone_notify call (notifygate.Component.EvaluatePhoneNotify), as
// fleet_tools.go calls it.
func (s *Service) evaluatePhoneNotifyGate(ctx context.Context, machine, session, space, rawLevel, ownerQuote string, now time.Time) (allow bool, heldReason string, decision notifyGateDecision) {
	return s.notifyGate().Reserving().EvaluatePhoneNotify(ctx, machine, session, space, rawLevel, ownerQuote, now)
}
