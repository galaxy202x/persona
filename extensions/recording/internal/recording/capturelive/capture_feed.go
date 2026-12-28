package capturelive

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// speakRealtimeRefused is a bot's word that the meeting's live audio was refused
// to it: none will come.
const speakRealtimeRefused = "realtime_refused"

// feedConn is one OpenFeed WebSocket connection: the extension-side server
// counterpart of meetingbook.captureBridgeFeed. It speaks the same JSON event
// frame protocol the Core client's readLoop dispatches.
type feedConn struct {
	s    *Service
	id   string
	conn *websocket.Conn
	ctx  context.Context

	writeMu     sync.Mutex
	writeClosed bool
	closed      chan struct{}
	closeOnce   sync.Once

	audioMu sync.Mutex // serializes acceptFeedAudio with EndFeeds

	stopping bool // guarded by s.feedMu: set when EndFeeds begins stopping this feed

	mu      sync.Mutex
	started bool
	ended   bool
	stopped string
	pos     int64
	// lineNext is the live log position after the last one this feed knows: the
	// ready frame's next, or a line it was sent. End flushes only what follows.
	lineNext int
	speech   feedSpeech
}

func (f *feedConn) isStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped != ""
}

// handleFeed implements GET /capture/recordings/{id}/feed.
func (s *Service) handleFeed(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	// Auth runs in handleRecording before dispatch; keep the token check here
	// for direct mux registration symmetry.
	if !s.checkAuth(w, r) {
		return
	}
	if s.Quiescing() {
		writeError(w, http.StatusServiceUnavailable, codeQuiescing, "capture is draining")
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(maxFeedRead)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	f := &feedConn{
		s:      s,
		id:     id,
		conn:   conn,
		ctx:    ctx,
		closed: make(chan struct{}),
	}
	s.feedMu.Lock()
	s.feeds[f] = struct{}{}
	s.feedMu.Unlock()
	defer func() {
		s.feedMu.Lock()
		delete(s.feeds, f)
		s.feedMu.Unlock()
		s.SpeakerGone(id, f)
		f.saySpeech(func(sp *feedSpeech) { *sp = feedSpeech{} })
	}()
	// Asked once EndFeeds knows this feed: a stop stored before is seen here, and a later one tells the feed itself.
	if s.stopped != nil && s.stopped(ctx, id) {
		_ = f.writeFatalEvent(feedEvent{Type: "error", Code: codeRecordingStopped, Fatal: true})
		_ = conn.Close(websocket.StatusNormalClosure, codeRecordingStopped)
		return
	}

	// The feed starts with the ready frame carrying the resume offset. The
	// Core client treats "ready" as the first event and updates its position.
	// Seed pos from the same sample offset so the first resumed binary frame
	// is appended at N rather than at zero. Keeping the sample offset separate
	// avoids a seconds→samples round trip after feedResumePosition divides by
	// audioRate; the Core readLoop rounds ev.From*AudioRate to the same N.
	resumePos, from, gaps, err := s.feedReadyState(ctx, id)
	if err != nil {
		// No ready frame is sent when durable coverage cannot be confirmed.
		_ = f.writeJSONFrame(feedEvent{Type: "error", Code: codeUnavailable, Fatal: true})
		_ = conn.Close(websocket.StatusInternalError, codeUnavailable)
		return
	}
	f.mu.Lock()
	f.pos = resumePos
	f.mu.Unlock()
	if gaps == nil {
		gaps = [][2]float64{}
	}
	next := len(s.storedLive(ctx, id))
	f.mu.Lock()
	f.lineNext = max(f.lineNext, next)
	f.mu.Unlock()
	// Ready uses the explicit non-omitempty shape the Core client's fake and
	// the Wave C1a contract freeze (from/gaps/next always present).
	if err := f.writeJSONFrame(feedReadyWire{Type: "ready", From: from, Gaps: gaps, Next: next}); err != nil {
		_ = conn.CloseNow()
		return
	}

	// Read client frames until end/close. Binary audio on the feed is accepted
	// and persisted through AudioStore; the Core bridge's Audio() sends binary.
	for {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if !s.acceptFeedAudio(f, raw) {
				return
			}
		case websocket.MessageText:
			if f.isStopped() {
				return
			}
			var frame feedFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				_ = f.failBadFrame()
				return
			}
			if !f.handleFrame(frame) {
				return
			}
		}
	}
}

// handleFrame applies one client control frame. It returns false when the
// connection should terminate.
func (f *feedConn) handleFrame(frame feedFrame) bool {
	switch frame.Type {
	case "start":
		f.mu.Lock()
		f.started = true
		f.mu.Unlock()
		// No frame is required in reply beyond ready.
		if tl, ok := docwriter.ParseTimeline(frame.Timeline); ok {
			f.s.joinTimeline(f.ctx, f.id, tl)
			f.s.TimelineTold(f.ctx, f.id, tl, false)
		}
		return true
	case "seek":
		if frame.At == nil || !finiteTime(*frame.At) {
			_ = f.failBadFrame()
			return false
		}
		f.mu.Lock()
		f.pos = int64(mathRound(*frame.At * audioRate))
		f.mu.Unlock()
		return true
	case "role":
		if frame.At != nil && finiteTime(*frame.At) {
			f.s.recMu.Lock()
			if st := f.s.recs[f.id]; st != nil {
				st.attendance = frame.Attendance
			}
			f.s.recMu.Unlock()
			f.s.joinTimeline(f.ctx, f.id, docwriter.MeetingTimeline{Roles: []docwriter.TimelineRole{{At: *frame.At, Attendance: frame.Attendance}}})
			if frame.Attendance == "off" {
				f.s.ClearInterim(f.id)
			}
		}
		return true
	case "speaking":
		// Acknowledgement is not part of the feed protocol (the client never
		// waits on it).
		if frame.At != nil && finiteTime(*frame.At) && frame.On != nil {
			f.s.Speaking(f.ctx, f.id, f, *frame.On, *frame.At, frame.Text)
		}
		return true
	case "speak_unavailable":
		f.saySpeech(func(sp *feedSpeech) { sp.why = frame.Reason })
		if frame.Reason == speakRealtimeRefused {
			f.s.fallBackNow(f.id)
		}
		return true
	case "can_speak":
		f.saySpeech(func(sp *feedSpeech) { sp.can = frame.On != nil && *frame.On })
		return true
	case "end":
		return f.handleEnd(frame)
	default:
		// Unknown frame types are ignored for forward compatibility.
		return true
	}
}

// handleEnd flushes final lines and closes with 1000 after the end ack. The
// Core End() waits for the server close after writing the end frame.
func (f *feedConn) handleEnd(frame feedFrame) bool {
	at := 0.0
	if frame.At != nil && finiteTime(*frame.At) {
		at = *frame.At
	} else {
		f.mu.Lock()
		at = float64(f.pos) / audioRate
		f.mu.Unlock()
	}
	f.mu.Lock()
	f.ended = true
	f.mu.Unlock()

	// Flush only lines this feed does not know yet, so End never duplicates an
	// earlier line. What the phone's text filled is no line of the hub's.
	f.mu.Lock()
	next := f.lineNext
	f.mu.Unlock()
	for i, line := range f.s.storedLive(f.ctx, f.id) {
		if i < next || line.Source == sourceDevice {
			continue
		}
		ev := feedEvent{Type: "line", N: i, Start: line.Start, End: line.End, Text: line.Text}
		if err := f.writeEvent(ev); err != nil {
			return false
		}
	}
	_ = f.s.CloseLiveTranscription(context.WithoutCancel(f.ctx), f.id)
	// Terminal end ack carries the end timestamp (Wave C1a ordering).
	if err := f.writeEvent(feedEvent{Type: "ack", At: at}); err != nil {
		return false
	}
	_ = f.conn.Close(websocket.StatusNormalClosure, "done")
	f.closeOnce.Do(func() { close(f.closed) })
	return false
}

// acceptFeedAudio validates and persists one binary PCM frame. It acks only
// after a successful durable append/sync through AudioStore.
func (s *Service) acceptFeedAudio(f *feedConn, pcm []byte) bool {
	if len(pcm)%2 != 0 || len(pcm) > maxAudioFrame {
		_ = f.failBadFrame()
		return false
	}
	if len(pcm) == 0 {
		return true
	}
	f.audioMu.Lock()
	if f.isStopped() {
		f.audioMu.Unlock()
		return false
	}
	f.mu.Lock()
	from := f.pos
	f.mu.Unlock()
	if s.audio != nil {
		if _, err := s.audio.Append(f.ctx, f.id, from, pcm); err != nil {
			f.audioMu.Unlock()
			we, ok := asWireError(err)
			if !ok {
				we = classify(err)
			}
			code := codeBadAudio
			if we != nil {
				code = we.Code()
			}
			_ = f.writeFatalEvent(feedEvent{Type: "error", Code: code, Fatal: true})
			_ = f.conn.Close(websocket.StatusPolicyViolation, code)
			return false
		}
		if _, err := s.audio.Sync(f.ctx, f.id); err != nil {
			f.audioMu.Unlock()
			_ = f.writeFatalEvent(feedEvent{Type: "error", Code: codeUnavailable, Fatal: true})
			_ = f.conn.Close(websocket.StatusInternalError, "sync failed")
			return false
		}
	}
	f.mu.Lock()
	f.pos += int64(len(pcm) / 2)
	pos := f.pos
	f.mu.Unlock()
	s.bumpAudioPos(f.id, pos)
	s.writeLiveAudio(f.ctx, f.id, from, pcm)
	f.audioMu.Unlock()
	_ = f.writeEvent(feedEvent{Type: "ack", At: float64(pos) / audioRate})
	return true
}

func (f *feedConn) failBadFrame() error {
	_ = f.writeFatalEvent(feedEvent{Type: "error", Code: codeBadFrame, Fatal: true})
	return f.conn.Close(websocket.StatusPolicyViolation, codeBadFrame)
}

func (f *feedConn) writeJSONFrame(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if f.writeClosed {
		return io.ErrClosedPipe
	}
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	if err := f.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		return err
	}
	if ev, ok := v.(feedEvent); ok && ev.Type == "line" {
		f.mu.Lock()
		f.lineNext = max(f.lineNext, ev.N+1)
		f.mu.Unlock()
	}
	return nil
}

// writeFatalEvent sends a terminal error frame at most once and blocks any
// subsequent frames from being written after it.
func (f *feedConn) writeFatalEvent(ev feedEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	f.writeMu.Lock()
	if f.writeClosed {
		f.writeMu.Unlock()
		return io.ErrClosedPipe
	}
	f.writeClosed = true
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	err = f.conn.Write(ctx, websocket.MessageText, raw)
	cancel()
	f.writeMu.Unlock()
	if err != nil {
		return err
	}
	f.s.emitEventSink(f.id, ev)
	return nil
}

// writeEvent sends one unicast feed event and reports it exactly once to the
// sink. Broadcasts write through writeJSONFrame directly and emit once for the
// whole fan-out, so k connections never cause k+1 sink callbacks.
func (f *feedConn) writeEvent(ev feedEvent) error {
	if err := f.writeJSONFrame(ev); err != nil {
		return err
	}
	f.s.emitEventSink(f.id, ev)
	return nil
}

func (s *Service) emitEventSink(id string, ev feedEvent) {
	if s.eventSink != nil {
		s.eventSink(id, ev)
	}
}

// EndFeeds tells recording id's open feeds that they are over for code (recording_stopped: the hub ended it, so the
// bot leaves) and closes them. No audio is taken from them after it.
// Matched feeds stay in s.feeds until their in-flight acceptFeedAudio finishes and f.stopped is set so concurrent
// EndFeeds callers (for example stopIfGone racing stopPhoneAudio) also wait before calling CloseLiveTranscription.
func (s *Service) EndFeeds(id, code string) {
	s.feedMu.Lock()
	var feeds []*feedConn
	for f := range s.feeds {
		if f.id == id {
			f.stopping = true
			feeds = append(feeds, f)
		}
	}
	s.feedMu.Unlock()
	for _, f := range feeds {
		f.audioMu.Lock()
		f.mu.Lock()
		if f.stopped == "" {
			f.stopped = code
		}
		f.ended = true
		f.mu.Unlock()
		f.audioMu.Unlock()
		s.feedMu.Lock()
		delete(s.feeds, f)
		s.feedMu.Unlock()
		if err := f.writeFatalEvent(feedEvent{Type: "error", Code: code, Fatal: true}); err != io.ErrClosedPipe {
			go func() { _ = f.conn.Close(websocket.StatusNormalClosure, code) }() // waits for the peer's close
		}
	}
}

// hasActiveFeed reports whether id has an open feed connection that is not already stopping.
func (s *Service) hasActiveFeed(id string) bool {
	s.feedMu.Lock()
	defer s.feedMu.Unlock()
	for f := range s.feeds {
		if f.id == id && !f.stopping {
			return true
		}
	}
	return false
}

// feedReadyState durably confirms and returns the next sample offset, its
// seconds representation and known gaps. Like the phone path, a real store is
// synced before ready and any state/sync error fails closed instead of
// resuming at zero. Without a store the in-memory projection is authoritative.
func (s *Service) feedReadyState(ctx context.Context, id string) (int64, float64, [][2]float64, error) {
	pos, gapPairs, err := s.audioResume(ctx, id)
	if err != nil {
		return 0, 0, nil, err
	}
	return pos, float64(pos) / audioRate, gapPairs, nil
}

// mathRound rounds seconds to whole samples.
func mathRound(v float64) int64 { return int64(math.Round(v)) }
