package recording

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Recordings is the recording module's state in one manager: what the assistant's Service held of it before.
type Recordings struct {
	h Host
	// knobs are the core's time overrides and feeder clock, injected at construction (nil: defaults and the real
	// clock); the core's tests may change them through the same pointer while the module runs.
	knobs *recordingwire.Knobs

	// minutesMu is held while confirmed action items of meeting minutes become to-dos (kb_minutes.go): one
	// confirmation at a time reads and records what the others made.
	minutesMu sync.Mutex
	attend    attendState       // meeting_feed.go: feeding the meetings Persona attends, and their turns
	room      roomState         // meeting_room_tools.go: the meetings' rooms, their asks and sources
	meetLive  meetingLiveEvents // meeting_events.go: the meeting_live events, at most one a second per recording
	meetLocks meetingLocks      // meeting_followup.go: one creation at a time per recording
	// asks are the questions of attended meetings being answered (meeting_ask.go).
	asks meetingAsks
	// hubTr is the meetings transcribed on the hub (meeting_transcribe.go); sockets makes socketMux, ServeSocket's
	// (meeting_audio.go).
	hubTr             hubRuns
	sockets           sync.Once
	socketMux         *http.ServeMux
	minutesHandlersMu sync.RWMutex
	minutesHandlers   map[recordingwire.CaptureKind]func(context.Context, recordingwire.Recording, recordingwire.Minutes) bool
	docReadersMu      sync.RWMutex
	docReaders        map[recordingwire.CaptureKind]recordingwire.CaptureDocReader
	waitStoppersMu    sync.RWMutex
	waitStoppers      map[recordingwire.CaptureKind]recordingwire.CaptureWaitStopper
}

// New is the module's state, reaching the core through h, with the core's timing and clock knobs (nil: defaults and
// the real clock).
func New(h Host, knobs *recordingwire.Knobs) *Recordings {
	s := &Recordings{h: h, knobs: knobs}
	if h != nil {
		one, lists := knobs.Timings()
		timingsWith(one, lists, h.Logf) // says once what it does not know
	}
	return s
}

// Meetings being recorded now (docs/protocol/protocol.md "Recording sync", `GET /api/v1/recordings?now=1`): what some
// device records at this moment, so a computer's Meetings page can show a phone's meeting and ask before it records a
// second copy (docs/web/web.md "Meetings", Recorded elsewhere). The hub says it, not each client: a meeting records now
// while it has no end, is not trimmed, and its device is still heard from.

// nowQuiet: a meeting with no end whose device has sent nothing for this long (no upload, no audio socket open) is not
// said to record now. A phone uploads each new revision while it records, hub transcription keeps its socket open; a
// device gone mid-meeting drops out of the list after this, while the hub still waits feedStale for its end.
const nowQuiet = 10 * time.Minute

// recordingNow is one meeting being recorded now, as GET /api/v1/recordings?now=1 lists it.
type recordingNow struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Device    string    `json:"device"`
	StartedAt time.Time `json:"started_at"`
}

type currentMeetingReader interface {
	RecordingStates() ([]recordingwire.RecordingState, []string)
	MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error)
}

// recordingsNow is the meetings recorded at now, newest first: of kind meeting, with no end, not trimmed, started
// within feedStale, and with their audio socket open or their last upload under nowQuiet old.
func (s *Recordings) recordingsNow(reader currentMeetingReader, now time.Time) []recordingNow {
	out := []recordingNow{}
	kept, _ := reader.RecordingStates() // newest first
	for _, st := range kept {
		if st.Complete || st.TrimmedAt != nil || now.Sub(st.StartedAt) > feedStale {
			continue
		}
		_, rec, err := reader.MeetingRead(string(st.ID))
		if err != nil || rec.Kind != recordingwire.RecordingMeeting || rec.EndedAt != nil || rec.Trimmed() {
			continue
		}
		run := s.hubRunOf(string(st.ID))
		if (run == nil || !run.socketOpen()) && now.Sub(rec.Updated) >= nowQuiet {
			continue
		}
		out = append(out, recordingNow{ID: string(rec.ID), Name: rec.Name, Device: rec.Device, StartedAt: rec.StartedAt})
	}
	return out
}
