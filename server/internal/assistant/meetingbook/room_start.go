package meetingbook

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// MeetingRoomHost is what starting, asking about and deleting a meeting's room takes of the assistant. The extension
// supplies none of it: the computer, the ids, the profile, the model, the tools and the title are the host's.
type MeetingRoomHost interface {
	C5c2Base
	GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error
	GuestAdoptRuntime(ctx context.Context, machine, placeholderID, runtimeID string) error
	GuestDrop(ctx context.Context, id string) error
	RoomOf(ctx context.Context, machine, session string) (string, bool, error)
	OriginSet(ctx context.Context, machine, id, origin, ref, ext string)
	OriginDrop(ctx context.Context, id string)
	Call(ctx context.Context, device, method string, params, out any) error
	ApplyModel(ctx context.Context, purpose string, params map[string]any) error
	BeginRoomStart(machine string) func()
	RoomWorkTools() []recordingwire.RoomWorkTool
	SessionsChanged(machine string)
	Logf(format string, args ...any)
	TitleFixed(machine, id string, started time.Time, kind, topic string)
	Hello(ctx context.Context) assistantwire.Hello
	Owner(ctx context.Context) string
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
}

const (
	roomGuestKind = "meeting" // the node's guest kind of a meeting's room
	roomProfile   = "legacy"  // the profile the assistant's conversations sign in with: a private one has no login in it
	roomTitleKind = "会议"      // i18n-ignore: a title's kind, stored as every room's is
	roomToolsMost = 8         // what a node takes that does not say how many
	roomNameRunes = 100
)

// roomPlace is a room asked for: on its machine, under the id derived for its recording.
type roomPlace struct {
	machine, session string
	made             bool // an earlier call asked for it already
}

// EnsureRoom makes the recording's one room, or finds the one made: under an id derived from the recording, which the
// node starts once, so asking again after a lost answer or a restart never makes a second one. A room stays on the
// computer it was asked for on. Unavailable is why there is none now; an error, that it is not known.
func (b *c5c2Backend) EnsureRoom(ctx context.Context, ref DomainRef) (EnsureRoomResult, error) {
	host, err := b.roomHost()
	if err != nil {
		return EnsureRoomResult{}, err
	}
	rec, err := b.meetingToAttend(ctx, ref.RecordingID)
	if err != nil {
		return EnsureRoomResult{}, err
	}
	at, err := roomPlaceOf(ctx, host, rec.ID)
	if err != nil {
		return EnsureRoomResult{}, err
	}
	unavailable := EnsureRoomResult{State: RoomUnavailable, Problem: recordingwire.RoomMachineOffline}
	if ours, online := host.AttendeeMachine(ctx, at.machine); !ours || !online {
		return unavailable, nil
	}
	session, err := startRoom(ctx, host, rec, at)
	if err != nil {
		host.Logf("meeting %s: start its room: %v", rec.ID, err)
		if unavailable.Problem = roomProblem(err); unavailable.Problem == "" {
			return EnsureRoomResult{}, err
		}
		if !at.made { // nothing was started: the next try may be on another computer
			if err := host.GuestDrop(ctx, at.session); err != nil {
				host.Logf("meeting %s: forget its room: %v", rec.ID, err)
			}
			host.OriginDrop(ctx, at.session)
		}
		return unavailable, nil
	}
	host.SessionsChanged(at.machine)
	return EnsureRoomResult{State: RoomReady, Session: &SessionRef{MachineID: at.machine, SessionID: session}}, nil
}

func (b *c5c2Backend) roomHost() (MeetingRoomHost, error) {
	a, err := b.assistant()
	if err != nil {
		return nil, err
	}
	if adapter, ok := a.(*c5c2Assistant); ok && adapter.deps.RoomHost != nil {
		return adapter.deps.RoomHost, nil
	}
	return nil, ErrHostPortUnavailable
}

// roomPlaceOf is where recording's room was asked for, else where a new one goes: the assistant's computer.
func roomPlaceOf(ctx context.Context, host MeetingRoomHost, recording recordingwire.ID) (roomPlace, error) {
	at := roomPlace{session: MeetingRoomSessionID(string(recording))}
	origins, ok := host.ConversationOrigins()
	if !ok {
		return at, ErrHostPortUnavailable
	}
	for _, o := range origins {
		if o.Origin == c5c2OriginMeeting && o.Ref == string(recording) {
			at.machine, at.made = o.Machine, true
			return at, nil
		}
	}
	at.machine, _ = host.MainSession(ctx)
	return at, nil
}

var errRoomNodeTooOld = errors.New("the computer's node cannot run a meeting's room")

// startRoom starts rec's room at at, or finds it there; the session id it has. Its guest and origin records are written
// before the node is asked: its first tool calls come before the start answers.
func startRoom(ctx context.Context, host MeetingRoomHost, rec recordingwire.Recording, at roomPlace) (string, error) {
	lang := cmp.Or(strings.TrimSpace(rec.Language), string(host.Lang(ctx)))
	prep, err := prepareRoom(ctx, host, rec.ID, at.machine, lang)
	if err != nil {
		return "", err
	}
	tools := roomTools(prep.MaxTools, host.RoomWorkTools())
	id, name := string(rec.ID), roomMeetingName(rec, host.Location(ctx))
	// A record written before stays: it may be linked to the id the room's runtime gave it.
	if _, known, err := host.RoomOf(ctx, at.machine, at.session); err != nil {
		return "", err
	} else if !known {
		if err := host.GuestSetRoom(ctx, at.machine, at.session, id, tools...); err != nil {
			return "", err
		}
	}
	if !at.made {
		host.OriginSet(ctx, at.machine, at.session, c5c2OriginMeeting, id, "")
		host.TitleFixed(at.machine, at.session, rec.StartedAt, roomTitleKind, name)
	}
	params := map[string]any{
		"cwd": prep.Cwd, "text": roomHeader(rec, name, lang, host.Location(ctx)), "new_session_id": at.session, "is_main": false,
		"guest":          map[string]any{"tools": tools, "kind": roomGuestKind, "web_read": prep.WebRead},
		"message_source": &proto.MessageSource{Kind: proto.SourceMeeting, Title: name},
		"client_msg_id":  "meeting-" + id, "config_dir": roomProfile,
	}
	if err := host.ApplyModel(models.WithPoolMachine(ctx, at.machine), recordingwire.PurposeMeetingRoom, params); err != nil {
		return "", err
	}
	delete(params, "permission_mode") // a guest's is its own
	defer host.BeginRoomStart(at.machine)()
	var res struct {
		SessionID    string `json:"session_id"`
		GuestRuntime bool   `json:"guest_runtime"`
	}
	if err := host.Call(ctx, at.machine, assistantwire.DeviceAssistantSend, params, &res); err != nil {
		return "", err
	}
	if res.SessionID == "" || res.SessionID == at.session {
		return at.session, nil
	}
	if !res.GuestRuntime {
		return "", errRoomNodeTooOld // it did not start under the id: it could make a second one
	}
	// The runtime has ids of its own: the room is that session, linked to the id its tools call under.
	if err := host.GuestAdoptRuntime(ctx, at.machine, at.session, res.SessionID); err != nil {
		return "", err
	}
	host.OriginSet(ctx, at.machine, res.SessionID, c5c2OriginMeeting, id, "")
	host.OriginDrop(ctx, at.session)
	host.TitleFixed(at.machine, res.SessionID, rec.StartedAt, roomTitleKind, name)
	return res.SessionID, nil
}

// roomPrep is what assistant.guest_prepare answers for a room.
type roomPrep struct {
	Cwd      string `json:"cwd"`
	Kind     string `json:"kind"`
	StartIDs bool   `json:"start_ids"`
	MaxTools int    `json:"max_tools"`
	WebRead  bool   `json:"web_read"` // once prepared: and the owner allows it
}

// prepareRoom makes the room's own directory with its instructions, which say what the node lets it look up.
func prepareRoom(ctx context.Context, host MeetingRoomHost, recording recordingwire.ID, machine, lang string) (roomPrep, error) {
	prepare := func(webSearch, webRead bool) (prep roomPrep, err error) {
		err = host.Call(ctx, machine, assistantwire.DeviceAssistantGuestPrepare, map[string]any{
			"dir": path.Join(meetingRoomDir, string(recording)), "kind": roomGuestKind,
			"claude_md": prompts.RenderMeetingRoomClaudeMD(prompts.MeetingRoomClaudeMD{Owner: host.Owner(ctx),
				Assistant: host.Hello(ctx).AssistantName, Language: lang, Lean: true, WebSearch: webSearch, WebRead: webRead}),
		}, &prep)
		return prep, err
	}
	prep, err := prepare(false, false)
	switch {
	case err != nil && models.IsUnknownMethod(err):
		return roomPrep{}, errRoomNodeTooOld
	case err != nil:
		return roomPrep{}, err
	case prep.Kind != roomGuestKind || !prep.StartIDs || prep.Cwd == "":
		return roomPrep{}, errRoomNodeTooOld // it would start an ordinary guest
	}
	if prep.WebRead {
		prep.WebRead = host.MeetingPolicy(ctx).RoomWebRead
		if _, err := prepare(true, prep.WebRead); err != nil {
			return roomPrep{}, err
		}
	}
	return prep, nil
}

// roomTools are a new room's tools: the meeting's, then the work tools the node has room for, those that write last.
func roomTools(most int, work []recordingwire.RoomWorkTool) []string {
	tools := MeetingRoomToolNames()
	for _, writes := range []bool{false, true} {
		for _, t := range work {
			if t.Write == writes {
				tools = append(tools, t.Name)
			}
		}
	}
	return slices.Clip(tools[:min(len(tools), cmp.Or(max(most, 0), roomToolsMost))])
}

// roomMeetingName is how a room's messages and title name meeting rec: its upload's title, else its calendar hint's
// (never the knowledge base's calendar match), else when it started.
func roomMeetingName(rec recordingwire.Recording, loc *time.Location) string {
	name := textfmt.OneLine(rec.Title)
	if name == "" && rec.Calendar != nil {
		name = textfmt.OneLine(rec.Calendar.Title)
	}
	return textfmt.Cut(cmp.Or(name, rec.StartLabel(loc)), roomNameRunes)
}

func roomHeader(rec recordingwire.Recording, name, lang string, loc *time.Location) string {
	h := prompts.MeetingRoomHeader{Title: name, Started: rec.StartedAt.In(loc).Format("2006-01-02 15:04 MST"),
		Language: lang, Role: rec.AttendanceRole()}
	if c := rec.Calendar; c != nil {
		h.Calendar = &prompts.MeetingCalendar{Title: textfmt.OneLine(c.Title), Location: textfmt.OneLine(c.Location)}
		for _, a := range c.Attendees {
			if a = textfmt.OneLine(a); a != "" {
				h.Calendar.Attendees = append(h.Calendar.Attendees, a)
			}
		}
	}
	return prompts.RenderMeetingRoomHeader(h)
}

// roomProblem is why err means no room was started ("" when it may have been).
func roomProblem(err error) string {
	var refused *rpc.Error
	switch msg := err.Error(); {
	case errors.Is(err, errRoomNodeTooOld):
		return recordingwire.RoomNodeTooOld
	case strings.Contains(msg, "guest conversation runs on Claude Code only"), strings.Contains(msg, proto.CodeClaudeMissing):
		return recordingwire.RoomRuntimeUnsupported
	case errors.Is(err, rpc.ErrNotSent), errors.Is(err, assistantwire.ErrNoDevice), errors.As(err, &refused) && refused.Code == assistantwire.CodeMachineOffline:
		return recordingwire.RoomMachineOffline
	}
	return ""
}
