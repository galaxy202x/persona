package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kbsent"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// knowledgeHost is the knowledge component's Host (internal/assistant/knowledge): the Service it forwards to, held in a
// field (platform_host.go says why). Only wiring lives here; what the knowledge base does is the component's.
type knowledgeHost struct {
	platform.Base
	s *Service
}

var _ knowledge.Host = knowledgeHost{}

// newKnowledge is the knowledge base o says where to keep (nil: none), on s.
func newKnowledge(s *Service, o *knowledge.Options) *knowledge.Component {
	var opts knowledge.Options
	if o != nil {
		opts = *o
	}
	opts.ResidentSpace = recordingHost{s: s}
	opts.RecordingNowConnections = func(ctx context.Context) (map[string]bool, error) {
		return s.RecordingRuntime().RecordingConnectionIDs(ctx)
	}
	opts.BroadcastEvent = s.broadcastEvent
	return knowledge.New(knowledgeHost{s, s}, opts)
}
func (h knowledgeHost) HandleFallback(pattern string, fn http.HandlerFunc) {
	h.s.handleFallback(pattern, fn)
}
func (h knowledgeHost) Connected() bool {
	c, ok := h.s.hub.(interface{ Connected() bool })
	return !ok || c.Connected()
}

// EventPublisher is the hub when it publishes the typed kb events (BusHub.KBEvent); nil for one that does not.
func (h knowledgeHost) EventPublisher() knowledge.EventPublisher {
	p, _ := h.s.hub.(knowledge.EventPublisher)
	return p
}

// KBEvent publishes one of the knowledge base's typed events to the hub (knowledge.EventPublisher). Production's
// BusHub publishes only these two typed KB events; they never enter the public ws.broadcast path.
func (b *BusHub) KBEvent(event string, params any) error { return b.notifyHub(event, params) }
func (h knowledgeHost) Owner(ctx context.Context) string { return h.s.owner(ctx) }
func (h knowledgeHost) OwnerLanguage() i18n.Lang         { return h.s.kbOwnerLanguage() }
func (h knowledgeHost) SavedZone(ctx context.Context) (*time.Location, bool) {
	v, ok := h.s.savedSettings(ctx)
	if !ok {
		return nil, false
	}
	return zoneOf(v.Timezone), true
}
func (h knowledgeHost) SavedOwnerAliases(ctx context.Context) ([]string, bool) {
	v, ok := h.s.savedSettings(ctx)
	return v.OwnerAliases, ok
}
func (h knowledgeHost) TopicsNow() bool                   { return h.s.kbTopicsNow() }
func (h knowledgeHost) ModuleSwitch() moduleswitch.Set    { return h.s.moduleSwitch }
func (h knowledgeHost) PurposeModel(id string) *ai.Client { return h.s.models().PurposeModel(id) }
func (h knowledgeHost) ExtensionGrant(ctx context.Context, ext string) knowledge.DocGrant {
	return h.s.extensionGrantOf(ctx, ext)
}

func (h knowledgeHost) OpenTodoProjects(ctx context.Context) ([]string, error) {
	return h.s.openTodoProjects(ctx)
}
func (h knowledgeHost) InboxOfKBChat(ctx context.Context, c *kb.Chat) []knowledge.ChatInboxItem {
	return h.s.inboxOfKBChat(ctx, c)
}
func (h knowledgeHost) AttendResume(*kb.Engine) {}

// DaySent is the knowledge base day p names, with the lines the user sent from Persona marked (kbsent): the core's,
// with or without the knowledge history import's module.
func (h knowledgeHost) DaySent(ctx context.Context, e *kb.Engine, p assistantwire.KBDayParams) (assistantwire.KBDayResult, error) {
	return kbsent.Day(ctx, h.s.store(), dayStart, e, p)
}
func (h knowledgeHost) EveningClock() (int, int) {
	ctx, cancel := context.WithTimeout(h.s.runCtx(), 5*time.Second)
	defer cancel()
	return h.s.schedule().EveningClock(ctx)
}
func (h knowledgeHost) FinalPasses(ctx context.Context) { h.s.finalPasses(ctx) }
func (h knowledgeHost) HubSweep(*kb.Engine)             {}
func (h knowledgeHost) MeetingRoomsSweep(ctx context.Context, e *kb.Engine) {
	h.s.RecordingRuntime().SweepRooms(ctx, e)
}
func (h knowledgeHost) MinutesDaysNow() int        { return h.s.minutesDaysNow() }
func (h knowledgeHost) RecordingAudioDaysNow() int { return h.s.recordingAudioDaysNow() }
func (h knowledgeHost) RecordingHook(e *kb.Engine) {
	if h.RecordingModuleOn() && e != nil {
		// Candidate mode owns minutes, titles, recaps and meeting events in its own process. The provider still keeps
		// Core summary/audio capabilities and gives KB a non-nil module-present state for retention semantics.
		runtime := h.s.RecordingRuntime()
		e.HookRecording(func(recordingwire.Core, recordingwire.WritersInCore, recordingwire.OtherDayRecaps) recordingwire.Hooks {
			return recordingwire.Hooks{Provider: meetingbook.NewCandidateEnhancement(e, runtime)}
		})
	}
}
func (h knowledgeHost) RecordingOn() bool           { return h.s.recordingModuleOn() }
func (h knowledgeHost) RecordingModuleOn() bool     { return h.s.RecordingRuntime().ModuleOn() }
func (h knowledgeHost) RecordingTextDaysNow() int   { return h.s.recordingTextDaysNow() }
func (h knowledgeHost) RecordingWait(time.Duration) {}
func (h knowledgeHost) TranscriptionReadyCached() bool {
	return h.s.transcriptionReady.CachedMeeting(h.s.transcriptionSource())
}
func (h knowledgeHost) TaskLessonRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	h.s.taskLessonRoutes(engine)
}

// HistoryNotice pushes the knowledge history import's notice to the owner (knowledgeuihost.Host's Notify), counted
// as the import's card.
func (h knowledgeHost) HistoryNotice(ctx context.Context, title, body string) {
	// Keep the request visible in the notification log even when the hub
	// holds the push or cannot accept it.
	id := "ntf_" + randomHex(8)
	res, err := h.s.pushResult(withCard(ctx, cardKBHistory), Notification{
		ID: id, Subtitle: "Persona", Title: title, Body: body, Level: "P1", Link: deeplink.Knowledge(""),
	})
	var reason string
	if err != nil {
		reason = err.Error()
	}
	h.s.recordNotification(ctx, notificationEntry{id: id, kind: assistantwire.NotificationKindNotifyUser,
		source: cardKBHistory, title: title, body: body, pushLevel: "P1", needsOwner: true,
		held: res.Held, heldReason: res.Reason, deliveryFailed: err != nil, deliveryReason: reason})
}
func (h knowledgeHost) OutageNotice(ctx context.Context, id, title, body string) error {
	return h.s.ownerNotice(ctx, cardKBOutage, id, title, body, "kb-outage:"+id, deeplink.Knowledge(""))
}

// ownerNotice pushes and records a P1 notice. An app that cannot open link opens the main conversation.
func (s *Service) ownerNotice(ctx context.Context, source, id, title, body, related, link string) error {
	cfg := s.settings(ctx)
	res, err := s.pushResult(withCard(ctx, source), Notification{
		ID: id, Subtitle: "Persona", DeviceID: cfg.MachineID, SessionID: cfg.Main,
		Title: title, Body: body, Level: "P1", RelatedKey: related, Link: link,
	})
	if err == nil {
		s.recordNotification(ctx, notificationEntry{id: id, pushLevel: "P1", kind: assistantwire.NotificationKindNotifyUser,
			source: source, title: title, body: body, machineID: cfg.MachineID, sessionID: cfg.Main,
			held: res.Held, heldReason: res.Reason})
	}
	return err
}
