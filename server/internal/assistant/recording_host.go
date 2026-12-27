package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

func (s *Service) attendeeMachine(ctx context.Context, machine string) (ours, online bool) {
	if s.devs == nil {
		d, ok := s.device(ctx, machine)
		return ok, d.Online && d.Reachable
	}
	for _, d := range s.devs.List() {
		if d.ID == machine {
			return true, d.Online && d.Reachable
		}
	}
	return false, false
}

func (s *Service) attendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error) {
	if s.fleetOn() {
		if _, ok := s.fleetMachine(machine); !ok {
			return proto.Session{}, false, nil
		}
		sess, ok := s.decoratedSession(machine, id)
		return sess, ok, nil
	}
	list, err := s.sessions(ctx, machine)
	if errors.Is(err, ErrNoDevice) {
		return proto.Session{}, false, nil
	}
	if err != nil {
		return proto.Session{}, false, err
	}
	for _, c := range list {
		if c.SessionID == id {
			return c, true, nil
		}
	}
	return proto.Session{}, false, nil
}

func (s *Service) turnSettling(machine, id string, now time.Time) bool {
	ended, ok := s.turnsBook().EndedAt(machine + "/" + id)
	return ok && now.Sub(ended) < s.notifyTimings().doneDelay()+15*time.Second
}

func (s *Service) kbOwnerLanguage() i18n.Lang { return s.lang(s.runCtx()) }

type recordingHost struct {
	s *Service
	meetingbook.Port
	Ports *meetingbook.Ports
}

var _ meetingbook.C5c2Base = recordingHost{}

func (h recordingHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h recordingHost) Handle(pattern string, fn http.HandlerFunc) {
	next := fn
	fn = func(w http.ResponseWriter, r *http.Request) {
		release, ok := h.s.enterRecordingWriter(w, r)
		if !ok {
			return
		}
		defer release()
		next(w, r)
	}
	if wrapped, handled := h.s.knowledge.ResidentRecordingRoute(pattern, fn); handled {
		if wrapped != nil {
			h.s.handle(pattern, wrapped)
		}
		return
	}
	h.s.handle(pattern, fn)
}
func (h recordingHost) RunCtx() context.Context                      { return h.s.runCtx() }
func (h recordingHost) Hello(ctx context.Context) Hello              { return h.s.hello(ctx) }
func (h recordingHost) Event(ctx context.Context, ev map[string]any) { h.s.event(ctx, ev) }
func (h recordingHost) Lang(ctx context.Context) i18n.Lang           { return h.s.lang(ctx) }
func (h recordingHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.s.appLang(ctx, lang)
}
func (h recordingHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h recordingHost) Owner(ctx context.Context) string            { return h.s.owner(ctx) }
func (h recordingHost) WebBase(ctx context.Context) string          { return h.s.webBase(ctx) }
func (h recordingHost) MainSession(ctx context.Context) (machine, session string) {
	set := h.s.settings(ctx)
	return set.MachineID, set.Main
}
func (h recordingHost) MeetingPolicy(ctx context.Context) recordingwire.MeetingPolicy {
	v := h.s.settings(ctx)
	return recordingwire.MeetingPolicy{
		Glossary:             meetingGlossaryOf(v),
		GuardQuiet:           time.Duration(meetingQuietMinutesOf(v)) * time.Minute,
		GuardLimit:           time.Duration(meetingLimitMinutesOf(v)) * time.Minute,
		GuardAutoEnd:         meetingQuietAutoEndOf(v),
		RoomWebRead:          meetingRoomWebReadOf(v),
		SpeakerTurnsImport:   h.s.speakerTurnsImport.Load(),
		LiveExplainerEnabled: settings.MeetingLiveExplainerOn(v.MeetingCompanionSettings),
		LiveExplainerContext: settings.MeetingLiveExplainerContext(v.MeetingCompanionSettings),
		PrivateAskEnabled:    settings.MeetingPrivateAskEnabled(v.MeetingCompanionSettings),
		PrivateAskMode:       settings.MeetingPrivateAskMode(v.MeetingCompanionSettings),
	}
}
func (h recordingHost) RoomWorkTools() []recordingwire.RoomWorkTool {
	return meetingtools.RoomWorkTools()
}
func (h recordingHost) MeetingStore(ctx context.Context) (recordingwire.MeetingStore, error) {
	e, err := h.s.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	return e, nil
}

func (h recordingHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if st := h.s.store(); st != nil {
		return st.Setting(ctx, key, out)
	}
	return false, nil
}
func (h recordingHost) PutSetting(ctx context.Context, key string, v any) error {
	if st := h.s.store(); st != nil {
		return st.PutSetting(ctx, key, v)
	}
	return nil
}
func (h recordingHost) Notify(ctx context.Context, n Notification) (NotifyResult, error) {
	if src := recordingwire.CardSource(ctx); src != "" {
		ctx = withCardLedger(ctx, src, n.SessionID)
	}
	return h.s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n})
}
func (h recordingHost) NoteCard(ctx context.Context, source string, n Notification, res NotifyResult) {
	h.s.noteCardResult(ctx, source, n, res)
}
func (h recordingHost) ChannelsPushed(machine, session, title, body string) {
	h.s.channelsPushed(machine, session, title, body)
}
func (h recordingHost) FeishuPushKeyed(ctx context.Context, machine, session, title, body, key string) error {
	return h.s.feishuPushKeyed(ctx, machine, session, title, body, key)
}
func (h recordingHost) ChannelPushTo(ctx context.Context, machine, session, title, body, ref string, took func(id string) bool) (map[string]error, error) {
	return h.s.channelPushTo(ctx, machine, session, title, body, ref, took)
}

func (h recordingHost) ApplyModel(ctx context.Context, purpose string, params map[string]any) error {
	return h.s.models().ApplyModel(ctx, purpose, params)
}
func (h recordingHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h recordingHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.s.sendOnce(ctx, machine, params)
}
func (h recordingHost) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return h.s.SendParams(ctx, p)
}
func (h recordingHost) Start(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.start(ctx, p)
}
func (h recordingHost) StartSignedIn(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.startSignedIn(ctx, p)
}
func (h recordingHost) UserSpoke(ctx context.Context, r SessionRef) { h.s.UserSpoke(ctx, r) }
func (h recordingHost) MissingAssistantMachine(ctx context.Context) error {
	return h.s.missingAssistantMachine(ctx)
}
func (h recordingHost) TitleFixed(machine, id string, started time.Time, kind, topic string) {
	h.s.titleFixed(machine, id, started, kind, topic)
}

func (h recordingHost) CanonicalMachine(machine string) string {
	if h.s.devs != nil {
		return h.s.devs.Canonical(machine)
	}
	return machine
}
func (h recordingHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }
func (h recordingHost) AttendeeMachine(ctx context.Context, machine string) (ours, online bool) {
	return h.s.attendeeMachine(ctx, machine)
}
func (h recordingHost) AttendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error) {
	return h.s.attendeeRow(ctx, machine, id)
}
func (h recordingHost) TurnSettling(machine, id string, now time.Time) bool {
	return h.s.turnSettling(machine, id, now)
}
func (h recordingHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}
func (h recordingHost) SessionsChanged(machine string) { h.s.sessionsChanged(machine) }
func (h recordingHost) IsMainOn(ctx context.Context, machine, session string) bool {
	return h.s.isMainOn(ctx, machine, session)
}
func (h recordingHost) LastSeq(ctx context.Context, machine, sid string) int {
	return h.s.lastSeq(ctx, machine, sid)
}
func (h recordingHost) ConversationOrigins() (map[string]recordingwire.ConversationOrigin, bool) {
	m, ok := h.s.conversationOrigins()
	if !ok {
		return nil, false
	}
	out := make(map[string]recordingwire.ConversationOrigin, len(m))
	for id, o := range m {
		out[id] = recordingwire.ConversationOrigin{Origin: o.origin, Ref: o.ref, Machine: o.machine, Ext: o.ext}
	}
	return out, true
}
func (h recordingHost) BeginRoomStart(machine string) func() {
	return h.s.beginAssistantStartSpace(machine, "", "")
}
func (h recordingHost) OriginSet(ctx context.Context, machine, id, origin, ref, ext string) {
	h.s.originSet(ctx, machine, id, origin, ref, ext)
}
func (h recordingHost) OriginDrop(ctx context.Context, id string) { h.s.originDrop(ctx, id) }
func (h recordingHost) TranscriptionTarget(ctx context.Context) (ref, choice string, err error) {
	return h.s.transcriptionTarget(ctx)
}

func (h recordingHost) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	if h.s.trans == nil {
		return extwire.TranscriptionInfo{}, transcribejob.ErrNoTranscribers
	}
	return h.s.trans.TranscriptionInfo(ctx, ref)
}
func (h recordingHost) DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error) {
	return h.s.extTranscribe().DialJob(ctx, ref)
}
func (h recordingHost) InSpaceRecording(ctx context.Context, rawID string) bool {
	return h.s.inSpaceRecording(ctx, rawID)
}
func (h recordingHost) PutSpaceRecordingRoute(w http.ResponseWriter, r *http.Request, u recordingwire.RecordingUpload, clean recordingwire.UploadCleaner) {
	h.s.putSpaceRecordingRoute(w, r, u, clean)
}

func (h recordingHost) DeleteSpaceRecording(w http.ResponseWriter, r *http.Request, id string) bool {
	row, ok := h.s.spaceRecordingOf(r.Context(), id)
	if !ok {
		return false
	}
	deleted, err := h.s.deleteSpaceRecording(r.Context(), row, time.Now())
	if err != nil {
		writeSpaceRecordingError(w, err)
		return true
	}
	apierr.WriteJSON(w, map[string]any{"deleted": deleted})
	return true
}
func (h recordingHost) SpaceRecordingStates(ctx context.Context) (kept []recordingwire.RecordingState, deleted []string) {
	return h.s.spaceRecordingStates(ctx)
}
