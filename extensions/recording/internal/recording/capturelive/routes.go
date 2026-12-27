package capturelive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// routes registers every /capture endpoint the Core CaptureBridge client
// calls. Patterns match Go 1.22+ method-pattern routing; the path shape is
// identical to the client's captureRecordingPath.
func (s *Service) routes() {
	mux := s.mux
	mux.HandleFunc("/capture/active", s.handleActive)
	mux.HandleFunc("/capture/recordings/", s.handleRecording)
	// The audio phone socket lives under /capture/audio and is also served on
	// the same authenticated mux so a single token protects both planes.
	mux.HandleFunc("/capture/audio/", s.handleAudioWS)
}

// recordingAction splits /capture/recordings/{id}/{action} or the bare
// /capture/recordings/{id} (Put). It rejects traversal characters exactly as
// the Core client's captureRecordingPath does.
func recordingAction(path string) (id, action string, ok bool) {
	const prefix = "/capture/recordings/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(path, prefix)
	if rest == "" {
		return "", "", false
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		id, action = rest[:i], rest[i+1:]
	} else {
		id, action = rest, ""
	}
	if !validID(id) {
		return "", "", false
	}
	return id, action, true
}

// validID mirrors the client's id guard: non-empty, not . or .. and no path
// separators or NUL.
func validID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, "/\\\x00")
}

// handleRecording dispatches the per-recording action endpoints.
func (s *Service) handleRecording(w http.ResponseWriter, r *http.Request) {
	id, action, ok := recordingAction(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "invalid recording path")
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	switch action {
	case "":
		s.handlePut(w, r, id)
	case "stop":
		s.handleStop(w, r, id)
	case "attendance":
		s.handleAttendance(w, r, id)
	case "page-token":
		s.handlePageToken(w, r, id)
	case "card":
		s.handleCard(w, r, id)
	case "live":
		s.handleLive(w, r, id)
	case "snapshot":
		s.handleSnapshot(w, r, id)
	case "artifacts":
		s.handleArtifacts(w, r, id)
	case "ask-from-captions":
		s.handleAskFromCaptions(w, r, id)
	case "owner-asked":
		s.handleOwnerAsked(w, r, id)
	case "feed":
		s.handleFeed(w, r, id)
	default:
		writeError(w, http.StatusNotFound, codeNotFound, "unknown capture action")
	}
}

// handleActive implements GET /capture/active?kind=.
func (s *Service) handleActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if !s.checkAuth(w, r) {
		return
	}
	kind := Kind(r.URL.Query().Get("kind"))
	stored, err := s.storedCaptures(r.Context())
	if err != nil {
		writeWireError(w, mapDocError(err)) // not read is not none: the bot asks again
		return
	}
	s.recMu.RLock()
	out := make([]activeCaptureWire, 0, len(s.recs)+len(stored))
	for _, ac := range stored {
		if kind == "" || ac.Capture.Kind == kind {
			out = append(out, ac)
		}
	}
	for _, st := range s.recs {
		if !st.active() || slices.ContainsFunc(stored, func(ac activeCaptureWire) bool { return ac.ID == st.id }) {
			continue
		}
		if kind != "" && st.capture.Kind != string(kind) {
			continue
		}
		out = append(out, activeCaptureWire{
			ID:            st.id,
			Revision:      st.uploadRevision,
			StartedAt:     st.startedAt,
			Duration:      st.duration,
			Title:         st.title,
			Language:      st.language,
			Device:        "lark",
			Calendar:      st.calendar,
			Attendance:    st.attendance,
			Transcription: st.transcription,
			Capture:       st.capture,
			Segments:      st.segments,
		})
	}
	s.recMu.RUnlock()
	writeJSON(w, http.StatusOK, activeResponse{Active: out})
}

// capturedDocs reads a recording back as its uploads left it.
type capturedDocs interface {
	ReadRecordingState(ctx context.Context, id string) (*docwriter.RecordingState, error)
	ReadSegments(ctx context.Context, id string) ([]docwriter.Segment, error)
}

// storedCaptures is the active captures this process has no upload of yet: after
// a restart a bot finds its meeting, and the text it goes on from, in them.
func (s *Service) storedCaptures(ctx context.Context) ([]activeCaptureWire, error) {
	docs, ok := s.docs.(capturedDocs)
	if s.openCaptures == nil || !ok {
		return nil, nil
	}
	ids, err := s.openCaptures(ctx)
	if err != nil {
		return nil, err
	}
	var out []activeCaptureWire
	for _, id := range ids {
		s.recMu.RLock()
		uploaded := s.recs[id] != nil && s.recs[id].capture.Kind != ""
		s.recMu.RUnlock()
		if uploaded {
			continue
		}
		st, err := docs.ReadRecordingState(ctx, id)
		if errors.Is(err, docwriter.ErrNotFound) || docwriter.IsRecordingDeleted(err) || err == nil && !st.OpenCapture() {
			continue
		}
		if err != nil {
			return nil, err
		}
		segs, err := docs.ReadSegments(ctx, id)
		if err != nil {
			return nil, err
		}
		ac := activeCaptureWire{
			ID: id, Revision: st.Meta.Revision, StartedAt: st.Meta.StartedAt, Duration: st.Meta.Duration,
			Title: st.Meta.Title, Language: st.Meta.Language, Device: st.Meta.Device, Calendar: st.Meta.Calendar,
			Attendance: st.AttendanceRole,
		}
		if st.Transcription != nil {
			ac.Transcription = st.Transcription.Mode
		}
		if json.Unmarshal(st.Capture, &ac.Capture) != nil {
			continue // damaged: the others are found all the same
		}
		for _, sg := range segs {
			ac.Segments = append(ac.Segments, segmentWire{Start: sg.Start, End: sg.End, Text: sg.Text, N: sg.N, Echo: sg.Echo})
		}
		out = append(out, ac)
	}
	return out, nil
}
