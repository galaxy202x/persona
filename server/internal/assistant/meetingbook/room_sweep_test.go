package meetingbook

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"pgregory.net/rapid"
)

// sweepHost is the host's side of a sweep: its origin records and the node that is asked to delete rooms.
type sweepHost struct {
	MeetingRoomHost
	book       Port // the real guest book: what is linked goes together
	origins    map[string]recordingwire.ConversationOrigin
	unreadable bool
	offline    bool
	asked      []string // session ids
	dirs       []string
	guests     []string // dropped
	during     func()   // what happens while the computer deletes a room
}

func (h *sweepHost) ConversationOrigins() (map[string]recordingwire.ConversationOrigin, bool) {
	return h.origins, !h.unreadable
}
func (h *sweepHost) Call(_ context.Context, machine, method string, params, _ any) error {
	p := params.(map[string]any)
	if machine != "m1" && machine != "m2" || method != assistantwire.DeviceAssistantGuestDelete {
		return errors.New("unexpected call")
	}
	h.asked = append(h.asked, p["session_id"].(string))
	h.dirs = append(h.dirs, p["dir"].(string))
	if h.offline {
		return errors.New("offline")
	}
	if h.during != nil {
		h.during()
	}
	return nil
}
func (h *sweepHost) GuestDrop(ctx context.Context, id string) error {
	h.guests = append(h.guests, id)
	return h.book.GuestDrop(ctx, id)
}
func (h *sweepHost) SameMachine(a, b string) bool            { return a == b }
func (h *sweepHost) OriginDrop(_ context.Context, id string) { delete(h.origins, id) }
func (h *sweepHost) SessionsChanged(string)                  {}
func (h *sweepHost) Logf(string, ...any)                     {}

type sweepBench struct {
	engine  *kb.Engine
	host    *sweepHost
	runtime *RecordingRuntime
}

func newSweepBench(t *testing.T) *sweepBench {
	t.Helper()
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	book, _ := newGuestPort(nil)
	host := &sweepHost{book: book, origins: map[string]recordingwire.ConversationOrigin{}}
	ports := (&Ports{}).WithC5c2Assistant(NewC5c2Assistant(host, C5c2Deps{RoomHost: host}))
	runtime := NewRecordingRuntime(true, WriterCandidate, ports)
	runtime.BindCandidateRun("run-1", 1)
	runtime.SetCandidateReady("run-1", 1, true)
	return &sweepBench{engine: &kb.Engine{Store: store}, host: host, runtime: runtime}
}

func (b *sweepBench) origin(session, recording string) { b.originOn("m1", session, recording) }

func (b *sweepBench) originOn(machine, session, recording string) {
	b.host.origins[session] = recordingwire.ConversationOrigin{Machine: machine, Origin: c5c2OriginMeeting, Ref: recording}
}

const sweepRecID = "33333333-3333-4333-8333-333333333333"

func (b *sweepBench) recording(t *testing.T, change func(*recordingwire.Recording), room *recordingwire.MeetingRoom) {
	t.Helper()
	now := time.Now().UTC()
	rec := recordingwire.Recording{ID: sweepRecID, Kind: kb.RecordingMeeting, StartedAt: now.Add(-time.Hour), Updated: now}
	if change != nil {
		change(&rec)
	}
	writeRecordingFile(t, b.engine.Store, sweepRecID, "meta.json", rec)
	writeRecordingFile(t, b.engine.Store, sweepRecID, "meeting.json", recordingwire.Meeting{Room: room})
}

func ended(r *recordingwire.Recording) { at := time.Now().UTC(); r.EndedAt, r.Complete = &at, true }
func trimmed(r *recordingwire.Recording) {
	ended(r)
	at := time.Now().UTC()
	r.TrimmedAt = &at
}

func namedRoom(session string) *recordingwire.MeetingRoom {
	return &recordingwire.MeetingRoom{Attendance: recordingwire.AttendanceListener, State: recordingwire.RoomReady, Started: true, MachineID: "m1", SessionID: session}
}

func TestSweepRoomsDeletesOnlyRoomsLeftBehind(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *sweepBench)
		want  []string
	}{
		{"deleted recording", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, namedRoom("room"))
			if _, err := b.engine.DeleteRecording(sweepRecID, time.Now()); err != nil {
				t.Fatal(err)
			}
			b.origin("room", sweepRecID)
		}, []string{"room"}},
		{"recording gone with its retention", func(_ *testing.T, b *sweepBench) { b.origin("room", sweepRecID) }, []string{"room"}},
		{"trimmed", func(t *testing.T, b *sweepBench) {
			b.recording(t, trimmed, namedRoom("room"))
			b.origin("room", sweepRecID)
		}, []string{"room"}},
		{"trimmed, without an origin record", func(t *testing.T, b *sweepBench) { b.recording(t, trimmed, namedRoom("room")) }, []string{"room"}},
		{"trimmed, room not named", func(t *testing.T, b *sweepBench) {
			b.recording(t, trimmed, nil)
			b.origin("room", sweepRecID)
		}, []string{"room"}},
		{"over, another room named on another computer", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, namedRoom("room"))
			b.origin("room", sweepRecID)
			b.originOn("m2", "stray", sweepRecID)
		}, []string{"stray"}},
		{"trimmed, with an extra room beside it", func(t *testing.T, b *sweepBench) {
			b.recording(t, trimmed, namedRoom("room"))
			b.origin("room", sweepRecID)
			b.origin("stray", sweepRecID)
		}, []string{"room", "stray"}},

		{"over, another room named on the same computer: they share its directory", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, namedRoom("room"))
			b.origin("room", sweepRecID)
			b.origin("stray", sweepRecID)
		}, nil},
		{"over, the derived id left beside the runtime's", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, namedRoom("room"))
			b.origin("room", sweepRecID)
			b.originOn("m2", MeetingRoomSessionID(sweepRecID), sweepRecID)
		}, nil},
		{"in progress", func(t *testing.T, b *sweepBench) {
			b.recording(t, nil, namedRoom("room"))
			b.origin("room", sweepRecID)
		}, nil},
		{"in progress, room not named", func(t *testing.T, b *sweepBench) {
			b.recording(t, nil, nil)
			b.origin("room", sweepRecID)
		}, nil},
		{"in progress, another room named", func(t *testing.T, b *sweepBench) {
			b.recording(t, nil, namedRoom("other"))
			b.origin("room", sweepRecID)
		}, nil},
		{"over, within its days", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, namedRoom("room"))
			b.origin("room", sweepRecID)
		}, nil},
		{"over, room not named", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, nil)
			b.origin("room", sweepRecID)
		}, nil},
		{"over, a role but no room named", func(t *testing.T, b *sweepBench) {
			b.recording(t, ended, &recordingwire.MeetingRoom{Attendance: recordingwire.AttendanceNotes, State: recordingwire.RoomNone})
			b.origin("room", sweepRecID)
		}, nil},
		{"unreadable recording", func(t *testing.T, b *sweepBench) {
			b.recording(t, nil, nil)
			if err := os.WriteFile(filepath.Join(b.engine.Store.Dir, kb.KindRecording, sweepRecID, "meta.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			b.origin("room", sweepRecID)
		}, nil},
		{"not a room", func(_ *testing.T, b *sweepBench) {
			b.host.origins["followup"] = recordingwire.ConversationOrigin{Machine: "m1", Origin: c5c2OriginFollowup, Ref: sweepRecID}
		}, nil},
		{"unreadable origin records", func(t *testing.T, b *sweepBench) {
			b.recording(t, trimmed, namedRoom("room"))
			b.host.unreadable = true
		}, nil},
		{"recording not ready", func(t *testing.T, b *sweepBench) {
			b.recording(t, trimmed, namedRoom("room"))
			b.runtime.SetCandidateReady("run-1", 1, false)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newSweepBench(t)
			tc.setup(t, b)
			b.runtime.SweepRooms(t.Context(), b.engine)
			if !slices.Equal(b.host.asked, tc.want) {
				t.Fatalf("rooms deleted = %v, want %v", b.host.asked, tc.want)
			}
			if len(tc.want) == 0 {
				return
			}
			if want := meetingRoomDir + "/" + sweepRecID; b.host.dirs[0] != want {
				t.Fatalf("directory = %q, want %q", b.host.dirs[0], want)
			}
			b.runtime.SweepRooms(t.Context(), b.engine) // forgotten: the next pass has nothing to ask
			if !slices.Equal(b.host.asked, tc.want) {
				t.Fatalf("after another pass = %v, want %v", b.host.asked, tc.want)
			}
		})
	}
}

// An offline computer is asked again at the next pass, and the room is shown as ended until then.
func TestSweepRoomsAsksAnOfflineComputerAgain(t *testing.T) {
	b := newSweepBench(t)
	b.recording(t, trimmed, namedRoom("room"))
	b.origin("room", sweepRecID)
	state := func() recordingwire.MeetingRoom {
		m, _, err := b.engine.MeetingRead(sweepRecID)
		if err != nil || m.Room == nil {
			t.Fatalf("meeting = %+v, %v", m, err)
		}
		return *m.Room
	}
	b.host.offline = true
	b.runtime.SweepRooms(t.Context(), b.engine)
	if rm := state(); rm.State != recordingwire.RoomEnded || rm.SessionID != "room" || len(b.host.origins) != 1 || len(b.host.guests) != 0 {
		t.Fatalf("after a failed delete: room %+v, origins %v, guests dropped %v", rm, b.host.origins, b.host.guests)
	}
	b.host.offline = false
	b.runtime.SweepRooms(t.Context(), b.engine)
	if rm := state(); rm.State != recordingwire.RoomDeleted || rm.SessionID != "" || len(b.host.origins) != 0 {
		t.Fatalf("after the delete: room %+v, origins %v", rm, b.host.origins)
	}
	if want := []string{"room", MeetingRoomSessionID(sweepRecID)}; !slices.Equal(b.host.guests, want) {
		t.Fatalf("guests dropped = %v, want %v", b.host.guests, want)
	}
}

// The room meeting.json names has the id its runtime gave it, linked in the guest book to the id derived for the
// recording: deleting an extra room leaves both records, and with them the room's restrictions.
func TestSweepRoomsKeepsTheRecordsOfTheNamedRoom(t *testing.T) {
	derived := MeetingRoomSessionID(sweepRecID)
	for _, runtime := range []string{"", "rt-room"} {
		b := newSweepBench(t)
		named := derived
		if err := b.host.book.GuestSetRoom(t.Context(), "m1", derived, sweepRecID, "meeting_lines"); err != nil {
			t.Fatal(err)
		}
		if runtime != "" {
			named = runtime
			if err := b.host.book.GuestAdoptRuntime(t.Context(), "m1", derived, runtime); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.host.book.GuestSetRoom(t.Context(), "m2", "stray", sweepRecID, "meeting_lines"); err != nil {
			t.Fatal(err)
		}
		b.recording(t, ended, namedRoom(named))
		b.origin(named, sweepRecID)
		b.originOn("m2", "stray", sweepRecID)
		b.runtime.SweepRooms(t.Context(), b.engine)
		if want := []string{"stray"}; !slices.Equal(b.host.asked, want) {
			t.Fatalf("named %s: rooms deleted = %v, want %v", named, b.host.asked, want)
		}
		if tools, guest, _ := b.host.book.GuestOf(t.Context(), "m1", named); !guest || !slices.Equal(tools, []string{"meeting_lines"}) || !b.host.book.IsRoom(derived) {
			t.Fatalf("named %s: its guest record is gone", named)
		}
		if _, ok := b.host.origins[named]; !ok || len(b.host.origins) != 1 || b.host.book.IsRoom("stray") {
			t.Fatalf("named %s: origin records left = %v", named, b.host.origins)
		}
	}
}

// Whether the records under the derived id go is decided by the recording as it is once the room is deleted.
func TestSweepRoomsReadsTheRecordingAfterTheDelete(t *testing.T) {
	derived := MeetingRoomSessionID(sweepRecID)
	for _, tc := range []struct {
		name   string
		during func(t *testing.T, b *sweepBench, dir string)
		keeps  bool
	}{
		{"still names another room", func(*testing.T, *sweepBench, string) {}, true},
		{"now names the derived id", func(t *testing.T, b *sweepBench, _ string) { b.recording(t, ended, namedRoom(derived)) }, true},
		{"unreadable meta.json", func(t *testing.T, _ *sweepBench, dir string) { breakFile(t, dir, "meta.json") }, true},
		{"unreadable meeting.json", func(t *testing.T, _ *sweepBench, dir string) { breakFile(t, dir, "meeting.json") }, true},
		{"trimmed", func(t *testing.T, b *sweepBench, _ string) { b.recording(t, trimmed, namedRoom(derived)) }, false},
		{"deleted", func(t *testing.T, b *sweepBench, _ string) {
			if _, err := b.engine.DeleteRecording(sweepRecID, time.Now()); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"gone", func(t *testing.T, _ *sweepBench, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newSweepBench(t)
			b.recording(t, ended, namedRoom("room"))
			b.originOn("m2", "stray", sweepRecID)
			b.host.during = func() { tc.during(t, b, filepath.Join(b.engine.Store.Dir, kb.KindRecording, sweepRecID)) }
			b.runtime.SweepRooms(t.Context(), b.engine)
			want := []string{"stray"}
			if !tc.keeps {
				want = append(want, derived)
			}
			if !slices.Equal(b.host.asked, []string{"stray"}) || !slices.Equal(b.host.guests, want) {
				t.Fatalf("rooms deleted = %v, guests dropped = %v, want [stray] and %v", b.host.asked, b.host.guests, want)
			}
		})
	}
}

func breakFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The same rule as a property over recordings, the room meeting.json names, the records of it and of others, linked as
// a runtime with ids of its own links them, and the computers: what a pass deletes is what the plain rule below says; a
// room the recording keeps keeps its files and its guest record; an offline computer is asked again; and a room once
// deleted is not asked for again.
func TestSweepRoomsProperty(t *testing.T) {
	derived := MeetingRoomSessionID(sweepRecID)
	rapid.Check(t, func(rt *rapid.T) {
		state := rapid.SampledFrom([]string{"in progress", "over", "trimmed", "deleted", "gone", "unreadable meta.json", "unreadable meeting.json"}).Draw(rt, "recording")
		named := rapid.SampledFrom([]string{"", derived, "runtime", "stray"}).Draw(rt, "named room")
		bookReadable := rapid.Bool().Draw(rt, "origin records readable")
		offline := rapid.Bool().Draw(rt, "offline")

		b := newSweepBench(t)
		b.host.unreadable, b.host.offline = !bookReadable, offline
		on := map[string]string{}
		for _, session := range []string{derived, "runtime", "stray"} {
			on[session] = rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "computer of "+session)
		}
		linked := rapid.Bool().Draw(rt, "the runtime's id is linked to the derived one")
		if linked {
			on["runtime"] = on[derived]
		}
		put := func(session string) {
			if err := b.host.book.GuestSetRoom(t.Context(), on[session], session, sweepRecID, "meeting_lines"); err != nil {
				rt.Fatal(err)
			}
		}
		put(derived)
		put("stray")
		if !linked {
			put("runtime")
		} else if err := b.host.book.GuestAdoptRuntime(t.Context(), on[derived], derived, "runtime"); err != nil {
			rt.Fatal(err)
		}
		for session, machine := range on {
			if rapid.Bool().Draw(rt, "origin record of "+session) {
				b.originOn(machine, session, sweepRecID)
			}
		}
		var room *recordingwire.MeetingRoom
		if named != "" {
			room = namedRoom(named)
			room.MachineID = on[named]
		} else if rapid.Bool().Draw(rt, "a role without a room") {
			room = &recordingwire.MeetingRoom{Attendance: recordingwire.AttendanceNotes, State: recordingwire.RoomNone}
		}
		switch state {
		case "in progress":
			b.recording(t, nil, room)
		case "trimmed":
			b.recording(t, trimmed, room)
		case "gone":
		default:
			endedAt := rapid.Bool().Draw(rt, "ended_at") // either mark says the meeting is over
			b.recording(t, func(r *recordingwire.Recording) {
				ended(r)
				if endedAt {
					r.Complete = false
				} else {
					r.EndedAt = nil
				}
			}, room)
		}
		dir := filepath.Join(b.engine.Store.Dir, kb.KindRecording, sweepRecID)
		switch state {
		case "deleted":
			if _, err := b.engine.DeleteRecording(sweepRecID, time.Now()); err != nil {
				rt.Fatal(err)
			}
		case "unreadable meta.json", "unreadable meeting.json":
			if err := os.WriteFile(filepath.Join(dir, state[len("unreadable "):]), []byte("{"), 0o600); err != nil {
				rt.Fatal(err)
			}
		}

		origins := maps.Clone(b.host.origins)
		var want []string
		goes := state == "deleted" || state == "gone" || state == "trimmed" // the recording keeps nothing
		for session := range origins {
			extra := state == "over" && named != "" && session != named && session != derived && on[session] != on[named]
			if bookReadable && (goes || extra) {
				want = append(want, session)
			}
		}
		if bookReadable && state == "trimmed" && named != "" && !slices.Contains(want, named) {
			want = append(want, named)
		}
		slices.Sort(want)
		kept := maps.Clone(origins)
		for _, session := range want {
			delete(kept, session)
		}
		pass := func() []string {
			b.host.asked, b.host.dirs = nil, nil
			b.runtime.SweepRooms(t.Context(), b.engine)
			slices.Sort(b.host.asked)
			return b.host.asked
		}

		if got := pass(); !slices.Equal(got, want) {
			rt.Fatalf("rooms asked to be deleted = %v, want %v", got, want)
		}
		if offline {
			if !maps.Equal(b.host.origins, origins) || len(b.host.guests) != 0 {
				rt.Fatalf("offline: origin records %v, want %v; guests dropped %v, want none", b.host.origins, origins, b.host.guests)
			}
			b.host.offline = false
			if got := pass(); !slices.Equal(got, want) {
				rt.Fatalf("back online: rooms asked to be deleted = %v, want %v", got, want)
			}
		}
		if !maps.Equal(b.host.origins, kept) {
			rt.Fatalf("origin records left = %v, want %v", b.host.origins, kept)
		}
		for _, session := range want {
			if b.host.book.IsRoom(session) {
				rt.Fatalf("%s is deleted and still in the guest book", session)
			}
			if !goes && named != "" && on[session] == on[named] {
				rt.Fatalf("%s was deleted with the directory of the room %s", session, named)
			}
		}
		if !goes && named != "" && !b.host.book.IsRoom(named) {
			rt.Fatalf("the guest record of the recording's room %s is gone: deleted %v, dropped %v", named, want, b.host.guests)
		}
		if goes && len(want) > 0 && b.host.book.IsRoom(derived) {
			rt.Fatalf("the derived id outlives the recording: deleted %v, dropped %v", want, b.host.guests)
		}
		if got := pass(); len(got) != 0 {
			rt.Fatalf("a further pass asked for %v again", got)
		}
	})
}
