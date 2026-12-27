package meetingbook

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

var roomAt = SessionRef{MachineID: "m1", SessionID: "room"}

func roomSend(source, id string) SendBoundRequest {
	return SendBoundRequest{DomainRef: DomainRef{RecordingID: sweepRecID}, Target: roomAt, Mode: BoundModeRoom, Source: source,
		ClientMessageID: id, Text: "words"}
}

func withRoom(h *roomHostFake) *roomHostFake {
	h.origins["room"] = recordingwire.ConversationOrigin{Machine: "m1", Origin: c5c2OriginMeeting, Ref: sweepRecID}
	return h
}

// The meeting's words never pass for the owner's: none of what the host does for a message of theirs happens.
func TestAMessageFromTheMeetingIsNotTheOwners(t *testing.T) {
	for source, owners := range map[string]int{BoundSourceMeeting: 0, "": 1} {
		h := withRoom(newRoomHost("m1"))
		out, err := h.backend(roomKnowledge(t, sweepRecID, nil, namedRoom("room"))).SendBound(t.Context(), roomSend(source, "b1"))
		if err != nil || out.State != BoundDeliverySent || len(h.sent) != 1 {
			t.Fatalf("source %q: %+v, %v, sent %v", source, out, err, h.sent)
		}
		if h.owners != owners || h.spoke != owners {
			t.Errorf("source %q: taken for the owner's %d times, told as theirs %d times, want %d", source, h.owners, h.spoke, owners)
		}
		src, _ := h.sent[0]["message_source"].(*proto.MessageSource)
		if from := src != nil && src.Kind == proto.SourceMeeting && src.Title == "Weekly"; from != (source == BoundSourceMeeting) {
			t.Errorf("source %q went as %+v", source, src)
		}
		if h.sent[0]["client_msg_id"] != "b1" || h.sent[0]["session_id"] != "room" {
			t.Errorf("sent %v", h.sent[0])
		}
	}
}

// A room takes the extension's messages while its meeting records and Persona attends, and for three minutes from
// where its end began to be told; the owner's own go in only while it records.
func TestRoomTakesMessagesProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(name string, of ...string) string { return rapid.SampledFrom(of).Draw(rt, name) }
		recording := pick("recording", "recording", "ended", "complete", "both", "trimmed", "deleted")
		role := pick("role", "", "notes", "listener", "participant")
		state := pick("state", recordingwire.RoomReady, recordingwire.RoomEnded, recordingwire.RoomDeleted)
		named := pick("named", "room", "other", "")
		ending := rapid.SampledFrom([]time.Duration{0, time.Second, 2 * time.Minute, 3*time.Minute + time.Second, time.Hour}).Draw(rt, "ending for")

		room := namedRoom(named)
		room.Attendance, room.State = role, state
		if ending > 0 {
			room.EndingAt = time.Now().Add(-ending)
		}
		k := roomKnowledge(t, sweepRecID, func(r *recordingwire.Recording) {
			at := time.Now().UTC()
			switch recording {
			case "ended":
				r.EndedAt = &at
			case "complete":
				r.Complete = true
			case "both":
				ended(r)
			case "trimmed":
				trimmed(r)
			}
		}, room)
		if recording == "deleted" {
			if _, err := k.e.DeleteRecording(sweepRecID, time.Now()); err != nil {
				rt.Fatal(err)
			}
		}
		its := named == "room" && state == recordingwire.RoomReady && recording != "trimmed" && recording != "deleted"
		records := its && recording != "both" && ending == 0
		closing := its && ending > 0 && ending < 3*time.Minute

		for _, source := range []string{BoundSourceMeeting, ""} {
			h := withRoom(newRoomHost("m1"))
			_, err := h.backend(k).SendBound(t.Context(), roomSend(source, "b1"))
			if goes := role != "" && (records || closing); goes != (len(h.sent) == 1) || !goes && !errors.Is(err, ErrRoomClosed) {
				rt.Fatalf("source %q: sent %d, %v; want it to go: %v", source, len(h.sent), err, goes)
			}
		}
		h := withRoom(newRoomHost("m1"))
		_, err := h.backend(k).CompactRoom(t.Context(), RoomRequest{DomainRef: DomainRef{RecordingID: sweepRecID}, Target: roomAt})
		if goes := role != "" && records && recording != "ended"; goes != slices.Contains(h.calls, assistantwire.DeviceAssistantCompact) {
			rt.Fatalf("compacted: %v, %v; want %v", h.calls, err, goes)
		}
		if err := h.GuestSetRoom(t.Context(), "m1", "room", sweepRecID, "meeting_lines"); err != nil {
			rt.Fatal(err)
		}
		err = CandidateRoomSendError(t.Context(), h.Port, true, "m1", "room", i18n.En, nil, k)
		var refused *rpc.Error
		if records != (err == nil) || !records && (!errors.As(err, &refused) || refused.Code != assistantwire.CodeMeetingEnded) {
			rt.Fatalf("the owner's message: %v; want it to go: %v", err, records)
		}
	})
}

// The end batch goes in within three minutes from where the end began to be told, and nothing after them.
func TestTheEndBatchGoesInWithinItsTime(t *testing.T) {
	for since, goes := range map[time.Duration]bool{0: true, 3*time.Minute - 5*time.Second: true, 3*time.Minute + time.Second: false} {
		room := namedRoom("room")
		room.EndingAt = time.Now().Add(-since)
		h := withRoom(newRoomHost("m1"))
		_, err := h.backend(roomKnowledge(t, sweepRecID, ended, room)).SendBound(t.Context(), roomSend(BoundSourceMeeting, "end"))
		if goes != (len(h.sent) == 1) || !goes && !errors.Is(err, ErrRoomClosed) {
			t.Errorf("%v after: sent %d, %v; want it to go: %v", since, len(h.sent), err, goes)
		}
	}
}

func TestRoomStatus(t *testing.T) {
	at := time.Now().UTC()
	idle := proto.Session{SessionID: "room", Status: proto.StatusIdle, UpdatedAt: at, ContextTokens: 900}
	with := func(change func(*proto.Session)) proto.Session { s := idle; change(&s); return s }
	compaction := func(state string) *proto.Compaction { return &proto.Compaction{State: state, StartedAt: at} }
	for name, tc := range map[string]struct {
		row     proto.Session
		state   string
		running bool
	}{
		"idle":                {idle, RoomStateIdle, true},
		"its process stopped": {with(func(s *proto.Session) { s.Status = proto.StatusOffline }), RoomStateIdle, false},
		"a turn runs":         {with(func(s *proto.Session) { s.Status = proto.StatusWorking }), RoomStateBusy, true},
		"starting":            {with(func(s *proto.Session) { s.Starting = true }), RoomStateBusy, true},
		"waits on a card":     {with(func(s *proto.Session) { s.PendingInteractions = 1 }), RoomStateBusy, true},
		"compacting":          {with(func(s *proto.Session) { s.Compaction = compaction(proto.CompactionRunning) }), RoomStateBusy, true},
		"compacted":           {with(func(s *proto.Session) { s.Compaction = compaction(proto.CompactionDone) }), RoomStateIdle, true},
		"not listed":          {proto.Session{}, RoomStateGone, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := withRoom(newRoomHost("m1"))
			h.row = tc.row
			req := RoomRequest{DomainRef: DomainRef{RecordingID: sweepRecID}, Target: roomAt}
			out, err := h.backend(testKnowledge{}).RoomStatus(t.Context(), req)
			if err != nil || out.State != tc.state || out.Running != tc.running || out.ContextTokens != tc.row.ContextTokens {
				t.Fatalf("status = %+v, %v", out, err)
			}
			if c := tc.row.Compaction; (c != nil) != (out.Compaction != nil) || c != nil && (out.Compaction.State != c.State || !out.Compaction.StartedAt.Equal(at)) {
				t.Errorf("compaction = %+v, want %+v", out.Compaction, c)
			}
			h.computers["m1"].online = false
			if out, err := h.backend(testKnowledge{}).RoomStatus(t.Context(), req); err != nil || out.State != RoomStateOffline {
				t.Errorf("its computer away: %+v, %v", out, err)
			}
			req.Target.SessionID = "another"
			if _, err := h.backend(testKnowledge{}).RoomStatus(t.Context(), req); !errors.Is(err, ErrBoundTargetForbidden) {
				t.Errorf("another session: %v", err)
			}
		})
	}
}

func TestCompactRoomSaysWhatCameOfIt(t *testing.T) {
	for want, err := range map[string]error{
		RoomCompactStarted:     nil,
		RoomCompactNotRunning:  &rpc.Error{Code: "not_running", Message: "its process exited"},
		RoomCompactUnsupported: errors.New("unknown method assistant.compact"),
		RoomCompactUnknown:     rpc.ErrDropped,
		RoomCompactRefused:     &rpc.Error{Code: "busy", Message: "a turn runs"},
	} {
		h := withRoom(newRoomHost("m1"))
		h.compact = err
		out, cerr := h.backend(roomKnowledge(t, sweepRecID, nil, namedRoom("room"))).CompactRoom(t.Context(),
			RoomRequest{DomainRef: DomainRef{RecordingID: sweepRecID}, Target: roomAt})
		if cerr != nil || out.State != want {
			t.Errorf("%v: %+v, %v, want %s", err, out, cerr, want)
		}
	}
}
