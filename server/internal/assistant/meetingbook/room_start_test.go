package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type testKnowledge struct{ e *kb.Engine }

func (k testKnowledge) Get(context.Context) (*kb.Engine, error) { return k.e, nil }

// roomKnowledge has one meeting, as change says (nil: under way), whose meeting.json holds room.
func roomKnowledge(t *testing.T, id string, change func(*recordingwire.Recording), room *recordingwire.MeetingRoom) testKnowledge {
	t.Helper()
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k := testKnowledge{&kb.Engine{Store: store}}
	k.put(t, id, change, room)
	return k
}

func (k testKnowledge) put(t *testing.T, id string, change func(*recordingwire.Recording), room *recordingwire.MeetingRoom) {
	t.Helper()
	now := time.Now().UTC()
	rec := recordingwire.Recording{ID: recordingwire.ID(id), Kind: kb.RecordingMeeting, Title: "Weekly", StartedAt: now.Add(-time.Hour), Updated: now}
	if change != nil {
		change(&rec)
	}
	writeRecordingFile(t, k.e.Store, id, "meta.json", rec)
	writeRecordingFile(t, k.e.Store, id, "meeting.json", recordingwire.Meeting{Room: room})
}

// computer is a node as far as rooms go: it starts a conversation once under an id, its own runtime's when it has one.
type computer struct {
	online   bool
	old      bool              // from before rooms
	runtime  bool              // its sessions have ids of their own
	maxTools int               // 0: it does not say
	rooms    map[string]string // by the id asked for: the session it is
	dirs     map[string]string // instructions, by directory
	lose     bool              // the next answer is lost
}

// roomHostFake is the host over computers, with the real guest book.
type roomHostFake struct {
	MeetingRoomHost
	Port
	main      string
	computers map[string]*computer
	origins   map[string]recordingwire.ConversationOrigin
	starts    []map[string]any
	sent      []map[string]any
	calls     []string
	spoke     int
	owners    int // SendParams: what is taken for the owner's words
	row       proto.Session
	compact   error
	webRead   bool
}

func newRoomHost(machines ...string) *roomHostFake {
	port, _ := newGuestPort(nil)
	h := &roomHostFake{Port: port, main: machines[0], computers: map[string]*computer{}, origins: map[string]recordingwire.ConversationOrigin{}}
	for _, m := range machines {
		h.computers[m] = &computer{online: true, maxTools: 24, rooms: map[string]string{}, dirs: map[string]string{}}
	}
	return h
}

func (h *roomHostFake) backend(k testKnowledge) *c5c2Backend {
	return &c5c2Backend{ports: (&Ports{knowledge: k}).WithC5c2Assistant(NewC5c2Assistant(h, C5c2Deps{RoomHost: h}))}
}

func (h *roomHostFake) GuestSetRoom(ctx context.Context, m, id, rec string, tools ...string) error {
	return h.Port.GuestSetRoom(ctx, m, id, rec, tools...)
}
func (h *roomHostFake) GuestAdoptRuntime(ctx context.Context, m, id, runtime string) error {
	return h.Port.GuestAdoptRuntime(ctx, m, id, runtime)
}
func (h *roomHostFake) GuestDrop(ctx context.Context, id string) error {
	return h.Port.GuestDrop(ctx, id)
}
func (h *roomHostFake) RoomOf(ctx context.Context, m, s string) (string, bool, error) {
	return h.Port.RoomOf(ctx, m, s)
}
func (h *roomHostFake) MainSession(context.Context) (string, string) { return h.main, "main" }
func (h *roomHostFake) SameMachine(a, b string) bool                 { return a == b }
func (h *roomHostFake) CanonicalMachine(m string) string             { return m }
func (h *roomHostFake) AttendeeMachine(_ context.Context, m string) (bool, bool) {
	c := h.computers[m]
	return c != nil, c != nil && c.online
}
func (h *roomHostFake) AttendeeRow(context.Context, string, string) (proto.Session, bool, error) {
	return h.row, h.row.SessionID != "", nil
}
func (h *roomHostFake) ConversationOrigins() (map[string]recordingwire.ConversationOrigin, bool) {
	return maps.Clone(h.origins), true
}
func (h *roomHostFake) OriginSet(_ context.Context, m, id, origin, ref, _ string) {
	h.origins[id] = recordingwire.ConversationOrigin{Machine: m, Origin: origin, Ref: ref}
}
func (h *roomHostFake) OriginDrop(_ context.Context, id string) { delete(h.origins, id) }
func (h *roomHostFake) ApplyModel(_ context.Context, purpose string, p map[string]any) error {
	p["model"], p["permission_mode"] = "model of "+purpose, proto.ModeBypass
	return nil
}
func (h *roomHostFake) BeginRoomStart(string) func() { return func() {} }
func (h *roomHostFake) RoomWorkTools() []recordingwire.RoomWorkTool {
	return []recordingwire.RoomWorkTool{{Name: "calendar_write", Write: true}, {Name: "kb_search"}, {Name: "kb_get"}}
}
func (h *roomHostFake) SessionsChanged(string)                               {}
func (h *roomHostFake) Logf(string, ...any)                                  {}
func (h *roomHostFake) TitleFixed(string, string, time.Time, string, string) {}
func (h *roomHostFake) Hello(context.Context) assistantwire.Hello            { return assistantwire.Hello{} }
func (h *roomHostFake) Owner(context.Context) string                         { return "Alex Example" }
func (h *roomHostFake) Lang(context.Context) i18n.Lang                       { return i18n.En }
func (h *roomHostFake) Location(context.Context) *time.Location              { return time.UTC }
func (h *roomHostFake) LastSeq(context.Context, string, string) int          { return 0 }
func (h *roomHostFake) UserSpoke(context.Context, assistantwire.SessionRef)  { h.spoke++ }
func (h *roomHostFake) MeetingPolicy(context.Context) recordingwire.MeetingPolicy {
	return recordingwire.MeetingPolicy{RoomWebRead: h.webRead}
}
func (h *roomHostFake) SendParams(_ context.Context, p assistantwire.SendParams) (map[string]any, error) {
	h.owners++
	return p.Params, nil
}
func (h *roomHostFake) SendOnce(_ context.Context, _ string, p map[string]any) error {
	h.sent = append(h.sent, p)
	return nil
}

func (h *roomHostFake) Call(_ context.Context, machine, method string, params, out any) error {
	c, p := h.computers[machine], params.(map[string]any)
	h.calls = append(h.calls, method)
	answer := map[string]any{}
	switch {
	case !c.online:
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "offline"}
	case method == assistantwire.DeviceAssistantCompact:
		if p["only_running"] != true {
			return errors.New("it would start the room's process")
		}
		return h.compact
	case method == assistantwire.DeviceAssistantGuestPrepare && c.old:
		return errors.New("unknown method assistant.guest_prepare")
	case method == assistantwire.DeviceAssistantGuestPrepare:
		c.dirs[p["dir"].(string)] = p["claude_md"].(string)
		answer = map[string]any{"cwd": "/home/a/" + p["dir"].(string), "kind": p["kind"], "start_ids": true, "web_read": true}
		if c.maxTools > 0 {
			answer["max_tools"] = c.maxTools
		}
	case method == assistantwire.DeviceAssistantSend:
		id := p["new_session_id"].(string)
		if _, there := c.rooms[id]; !there {
			h.starts = append(h.starts, p)
			c.rooms[id] = id
			if c.runtime {
				c.rooms[id] = fmt.Sprintf("rt-%s-%d", machine, len(h.starts))
			}
		}
		answer = map[string]any{"session_id": c.rooms[id], "guest_runtime": c.runtime}
	default:
		return fmt.Errorf("unexpected %s", method)
	}
	if c.lose {
		c.lose = false
		return rpc.ErrDropped
	}
	raw, _ := json.Marshal(answer)
	return json.Unmarshal(raw, out)
}

func attending(role string) *recordingwire.MeetingRoom {
	return &recordingwire.MeetingRoom{Attendance: role, State: recordingwire.RoomStarting}
}

func TestEnsureRoomStartsARestrictedRoomInItsOwnDirectory(t *testing.T) {
	h := newRoomHost("m1")
	k := roomKnowledge(t, sweepRecID, nil, attending(recordingwire.AttendanceNotes))
	out, err := h.backend(k).EnsureRoom(t.Context(), DomainRef{RecordingID: sweepRecID})
	id := MeetingRoomSessionID(sweepRecID)
	if err != nil || out.State != RoomReady || out.Session == nil || *out.Session != (SessionRef{MachineID: "m1", SessionID: id}) {
		t.Fatalf("EnsureRoom = %+v, %v", out, err)
	}
	p := h.starts[0]
	dir := path.Join(meetingRoomDir, sweepRecID) // the one the sweep deletes
	guest := p["guest"].(map[string]any)
	if p["cwd"] != "/home/a/"+dir || guest["kind"] != "meeting" || guest["web_read"] != false || p["config_dir"] != "legacy" ||
		p["client_msg_id"] != "meeting-"+sweepRecID || p["model"] != "model of "+recordingwire.PurposeMeetingRoom || p["permission_mode"] != nil {
		t.Errorf("started with %v", p)
	}
	if src, _ := p["message_source"].(*proto.MessageSource); src == nil || src.Kind != proto.SourceMeeting || src.Title != "Weekly" {
		t.Errorf("header source = %+v, want the meeting's", src)
	}
	if text := p["text"].(string); !strings.Contains(text, "Role: notes") {
		t.Errorf("header = %q", text)
	}
	if md := h.computers["m1"].dirs[dir]; !strings.Contains(md, "Alex Example") || !strings.Contains(md, "every two minutes") {
		t.Errorf("instructions = %q", md)
	}
	want := append(MeetingRoomToolNames(), "kb_search", "kb_get", "calendar_write")
	if tools, _, _ := h.GuestOf(t.Context(), "m1", id); !slices.Equal(tools, want) || !slices.Equal(guest["tools"].([]string), want) {
		t.Errorf("tools = %v, started with %v, want %v", tools, guest["tools"], want)
	}
	if rec, room, _ := h.RoomOf(t.Context(), "m1", id); !room || rec != sweepRecID || h.origins[id].Ref != sweepRecID {
		t.Errorf("room of %q (%v), origins %v", rec, room, h.origins)
	}
}

func TestRoomToolsFitTheNode(t *testing.T) {
	work := []recordingwire.RoomWorkTool{{Name: "w", Write: true}, {Name: "r1"}, {Name: "r2"}}
	for most, want := range map[int][]string{
		0: append(MeetingRoomToolNames(), "r1"), 9: append(MeetingRoomToolNames(), "r1", "r2"), 24: append(MeetingRoomToolNames(), "r1", "r2", "w"),
	} {
		if got := roomTools(most, work); !slices.Equal(got, want) {
			t.Errorf("a node that takes %d: %v, want %v", most, got, want)
		}
	}
}

func TestEnsureRoomSaysWhyThereIsNone(t *testing.T) {
	for name, tc := range map[string]struct {
		set     func(*roomHostFake)
		problem string
	}{
		"computer away": {func(h *roomHostFake) { h.computers["m1"].online = false }, recordingwire.RoomMachineOffline},
		"no computer":   {func(h *roomHostFake) { h.main = "" }, recordingwire.RoomMachineOffline},
		"node too old":  {func(h *roomHostFake) { h.computers["m1"].old = true }, recordingwire.RoomNodeTooOld},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRoomHost("m1")
			tc.set(h)
			out, err := h.backend(roomKnowledge(t, sweepRecID, nil, attending("listener"))).EnsureRoom(t.Context(), DomainRef{RecordingID: sweepRecID})
			if err != nil || out.State != RoomUnavailable || out.Problem != tc.problem || out.Session != nil {
				t.Fatalf("EnsureRoom = %+v, %v, want %s", out, err, tc.problem)
			}
			if len(h.origins) != 0 || h.IsRoom(MeetingRoomSessionID(sweepRecID)) {
				t.Errorf("records left of a room never started: %v", h.origins)
			}
		})
	}
	if got := roomProblem(errors.New("a guest conversation runs on Claude Code only (…)")); got != recordingwire.RoomRuntimeUnsupported {
		t.Errorf("another runtime: %q", got)
	}
	if got := roomProblem(rpc.ErrDropped); got != "" {
		t.Errorf("a lost answer: %q, want none: the room may have started", got)
	}
}

// Over calls of EnsureRoom whose answers are lost, computers that go away, the assistant moving to another computer,
// a role turned off and the meeting's end: one conversation at most is ever started for the meeting, each answer names
// it, its tools are known to be a room's, and nothing starts while Persona does not attend or once the meeting is over.
func TestEnsureRoomProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := newRoomHost("m1", "m2")
		for _, m := range []string{"m1", "m2"} {
			h.computers[m].runtime = rapid.Bool().Draw(rt, m+" has ids of its own")
		}
		k := roomKnowledge(t, sweepRecID, nil, attending("listener"))
		role, over := "listener", false
		where := "" // the computer the room was started on, by this test's count
		rt.Repeat(map[string]func(*rapid.T){
			"role": func(rt *rapid.T) {
				role = rapid.SampledFrom([]string{"", "notes", "listener", "participant"}).Draw(rt, "role")
			},
			"end":  func(*rapid.T) { over = true },
			"move": func(rt *rapid.T) { h.main = rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "to") },
			"network": func(rt *rapid.T) {
				h.computers[rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "computer")].online = rapid.Bool().Draw(rt, "online")
			},
			"lose": func(rt *rapid.T) {
				h.computers[rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "computer")].lose = true
			},
			"ensure": func(rt *rapid.T) {
				k.put(t, sweepRecID, func(r *recordingwire.Recording) {
					if over {
						ended(r)
					}
				}, attending(role))
				before := len(h.starts)
				place := h.main
				if where != "" {
					place = where
				}
				reached := h.computers[place].online && !h.computers[place].lose
				out, err := h.backend(k).EnsureRoom(t.Context(), DomainRef{RecordingID: sweepRecID}) // a new process each time
				if len(h.starts) > before {
					for m, c := range h.computers {
						if len(c.rooms) > 0 {
							where = m
						}
					}
				}
				if role == "" || over {
					if !errors.Is(err, ErrRoomClosed) || len(h.starts) != before {
						rt.Fatalf("role %q, over %v: %+v, %v, started %d", role, over, out, err, len(h.starts)-before)
					}
					return
				}
				if (err == nil && out.State == RoomReady) != reached {
					rt.Fatalf("%+v, %v; its computer %s answers: %v", out, err, place, reached)
				}
				if !reached {
					return
				}
				s := *out.Session
				if s.MachineID != where || s.SessionID != h.computers[where].rooms[MeetingRoomSessionID(sweepRecID)] {
					rt.Fatalf("answered %+v, the room is on %s: %v", s, where, h.computers[where].rooms)
				}
				if rec, room, err := h.RoomOf(t.Context(), s.MachineID, s.SessionID); err != nil || !room || rec != sweepRecID {
					rt.Fatalf("%+v is not known as the meeting's room: %q, %v, %v", s, rec, room, err)
				}
				if len(h.origins) != 1 || h.origins[s.SessionID].Ref != sweepRecID {
					rt.Fatalf("origin records %v, want the room's only", h.origins)
				}
			},
			"": func(rt *rapid.T) {
				if len(h.starts) > 1 {
					rt.Fatalf("%d conversations started for one meeting", len(h.starts))
				}
			},
		})
	})
}
