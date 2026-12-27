package capturelive

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// stopDocWriter is the existing durable close operation on *docwriter.Service.
type stopDocWriter interface {
	Stop(ctx context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error)
}

// The remaining narrow command operations are implemented by
// *docwriter.Service. Keeping them as optional assertions lets lightweight
// projection-only deployments omit document persistence, while a configured
// DocWriter that lacks an operation fails closed instead of silently keeping
// the state in memory.
type attendanceDocWriter interface {
	SetAttendance(ctx context.Context, id string, attendance string) error
}

type pageTokenDocWriter interface {
	UpdateCapturePageToken(ctx context.Context, id, pageToken string) error
}

type cardDocWriter interface {
	UpdateCaptureCard(ctx context.Context, id, messageID, chatID string) error
}

// liveLogDocWriter keeps a recording's live log and the hub's own sentences.
// Every write starts from what is stored, never from this process's memory,
// which is empty after a restart.
type liveLogDocWriter interface {
	ReadLiveDoc(ctx context.Context, id string) (docwriter.Live, error)
	UpdateLive(ctx context.Context, id string, fn func(*docwriter.Live) (bool, error)) (docwriter.Live, error)
	AppendHubLive(ctx context.Context, id string, sg docwriter.LiveSegment, exact bool) (l docwriter.Live, at int, back bool, err error)
	SetLiveProblem(ctx context.Context, id, code string) error
	StartLiveFallback(ctx context.Context, id string) (on bool, err error)
	FillLiveFromDevice(ctx context.Context, id string) (l docwriter.Live, added int, err error)
}

// liveDocs is the store of the live log, nil without a document writer (pure
// projection mode: tests and standalone snapshots).
func (s *Service) liveDocs() (liveLogDocWriter, error) {
	if s.docs == nil {
		return nil, nil
	}
	docs, ok := s.docs.(liveLogDocWriter)
	if !ok {
		return nil, newWireError(http.StatusNotImplemented, codeCapabilityDisabled, "live persistence is not configured")
	}
	return docs, nil
}

func commandNotConfigured(w http.ResponseWriter, operation string) {
	writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, operation+" persistence is not configured")
}

// handleStop implements POST /capture/recordings/{id}/stop.
func (s *Service) handleStop(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	unlock := s.lockRecording(id)
	defer unlock()
	now := time.Now().UTC()

	s.recMu.RLock()
	st := s.recs[id]
	existed := st != nil
	already := st != nil && (st.stopped || st.complete)
	s.recMu.RUnlock()

	var out *docwriter.WriteOutcome
	if s.docs != nil {
		sw, ok := s.docs.(stopDocWriter)
		if !ok {
			writeError(w, http.StatusNotImplemented, codeCapabilityDisabled, "durable stop is not configured")
			return
		}
		out, err = sw.Stop(r.Context(), docwriter.StopRequest{ID: docwriter.RecordID(id), At: now})
		if err != nil {
			// A failed stop changes no projection and is reported as an error;
			// the caller can retry the idempotent operation.
			writeWireError(w, mapDocError(err))
			return
		}
		if out != nil && !out.Changed && (out.Complete || out.Stopped) {
			already = true
		}
	} else if !existed {
		// The Core client falls back to registered wait stoppers on not_found;
		// this server has no wait registry, so 404 is the authoritative answer.
		writeError(w, http.StatusNotFound, codeNotFound, "no recording")
		return
	}

	s.recMu.Lock()
	st = s.getLocked(id, true, now)
	st.stopped = true
	st.complete = true
	if out != nil {
		if out.Stopped {
			st.stopped = true
		}
		if out.Complete {
			st.complete = true
		}
	}
	if st.endedAt.IsZero() {
		st.endedAt = now
	}
	st.updatedAt = now
	s.recMu.Unlock()

	// The answer does not wait for the last sentences, which need the document
	// lock held here. A drain finds the run and closes it.
	go func() { _ = s.CloseLiveTranscription(context.WithoutCancel(r.Context()), id) }()

	state := "ended"
	if !already && s.hasActiveFeed(id) {
		// A live feed still finishing may end itself; the projection reports
		// stopping only when a feed is attached. The Core End path waits for
		// the final lines, so the common answer is ended.
		state = "stopping"
	}
	writeJSON(w, http.StatusOK, stopResponse{State: state})
}

// handleAttendance implements PUT .../attendance.
func (s *Service) handleAttendance(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req attendanceRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	if s.docs != nil {
		dw, ok := s.docs.(attendanceDocWriter)
		if !ok {
			commandNotConfigured(w, "attendance")
			return
		}
		if err := dw.SetAttendance(r.Context(), id, req.Attendance); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	st.attendance = req.Attendance
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handlePageToken implements PUT .../page-token.
func (s *Service) handlePageToken(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req pageTokenRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	if s.docs != nil {
		dw, ok := s.docs.(pageTokenDocWriter)
		if !ok {
			commandNotConfigured(w, "page-token")
			return
		}
		if err := dw.UpdateCapturePageToken(r.Context(), id, req.PageToken); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	st.capture.PageToken = req.PageToken
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handleCard implements PUT .../card.
func (s *Service) handleCard(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req cardRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()
	messageID := strings.TrimSpace(req.MessageID)
	chatID := strings.TrimSpace(req.ChatID)
	if s.docs != nil {
		dw, ok := s.docs.(cardDocWriter)
		if !ok {
			commandNotConfigured(w, "card")
			return
		}
		if err := dw.UpdateCaptureCard(r.Context(), id, messageID, chatID); err != nil {
			writeWireError(w, mapDocError(err))
			return
		}
	}

	now := time.Now().UTC()
	s.recMu.Lock()
	st := s.getLocked(id, true, now)
	// Empty coordinates are left untouched by UpdateCaptureCard; publish the
	// same effective values so snapshot/active cannot diverge from disk.
	if messageID != "" {
		st.cardMessageID = messageID
		st.capture.CardMessageID = messageID
	}
	if chatID != "" {
		st.cardChatID = chatID
		st.capture.CardChatID = chatID
	}
	st.updatedAt = now
	s.recMu.Unlock()
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handleLive implements POST .../live (append live segments).
func (s *Service) handleLive(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	if s.rejectIfQuiescing(w) {
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	var req appendLiveRequest
	if err := decodeJSON(w, r, &req, s.jsonLimit()); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "bad request body")
		return
	}
	if req.From < 0 {
		writeError(w, http.StatusBadRequest, codeBadAudio, "from must be non-negative")
		return
	}

	unlock := s.lockRecording(id)
	defer unlock()

	lines, err := s.appendLive(r.Context(), id, req.From, req.Segs)
	if err != nil {
		writeWireError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, appendLiveResponse{Next: len(lines)})
}

// appendLive adds segs at position from of the stored live log and publishes
// what is stored then. A failed write leaves the readers' view as it was.
func (s *Service) appendLive(ctx context.Context, id string, from int, segs []liveSegment) ([]liveSegment, error) {
	docs, err := s.liveDocs()
	if err != nil {
		return nil, err
	}
	var l docwriter.Live
	if docs == nil {
		l.Segments = applyLiveAppend(toStored(s.liveLines(id)), from, toStored(segs))
	} else if l, err = docs.UpdateLive(ctx, id, func(l *docwriter.Live) (bool, error) {
		had := len(l.Segments)
		l.Segments = applyLiveAppend(l.Segments, from, toStored(segs))
		return len(l.Segments) > had, nil
	}); err != nil {
		return nil, mapDocError(err)
	}
	return s.publishLive(id, l), nil
}

// applyLiveAppend mirrors the Core positional live-log append: a gap before
// from is filled with empty placeholders, positions held already are kept (a
// replay stores nothing twice) and the rest extend the log.
func applyLiveAppend(current []docwriter.LiveSegment, from int, segs []docwriter.LiveSegment) []docwriter.LiveSegment {
	next := slices.Clone(current)
	for len(next) < from {
		next = append(next, docwriter.LiveSegment{})
	}
	return append(next, segs[min(len(next)-from, len(segs)):]...)
}

// sourceDevice marks a line of the live log that the phone's text filled.
const sourceDevice = "device"

func toStored(segs []liveSegment) []docwriter.LiveSegment {
	out := make([]docwriter.LiveSegment, len(segs))
	for i, sg := range segs {
		out[i] = docwriter.LiveSegment(sg)
	}
	return out
}

// publishLive makes l, the live log as it is stored, what readers see.
func (s *Service) publishLive(id string, l docwriter.Live) []liveSegment {
	lines := make([]liveSegment, len(l.Segments))
	for i, sg := range l.Segments {
		lines[i] = liveSegment(sg)
	}
	now := time.Now().UTC()
	s.recMu.Lock()
	defer s.recMu.Unlock()
	st := s.getLocked(id, true, now)
	st.live, st.updatedAt = lines, now
	return lines
}

// liveLines is the live log as this process last saw it.
func (s *Service) liveLines(id string) []liveSegment {
	s.recMu.RLock()
	defer s.recMu.RUnlock()
	if st := s.recs[id]; st != nil {
		return slices.Clone(st.live)
	}
	return nil
}

// storedLive is the live log as it is stored; what this process last saw when it
// cannot be read.
func (s *Service) storedLive(ctx context.Context, id string) []liveSegment {
	docs, err := s.liveDocs()
	if docs == nil || err != nil {
		return s.liveLines(id)
	}
	l, err := docs.ReadLiveDoc(ctx, id)
	if err != nil {
		return s.liveLines(id)
	}
	return s.publishLive(id, l)
}
