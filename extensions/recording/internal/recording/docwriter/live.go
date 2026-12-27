package docwriter

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/echo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Live logging limits, mirrored from the legacy writers.
const (
	MaxLiveRequest   = 200
	MaxLiveText      = 4000
	maxLivePositions = 20000
	maxLiveBytes     = 4 << 20
	liveProjection   = "live.json"

	sourceHub    = "hub"
	sourceDevice = "device"
)

// liveSegment is one finished live sentence kept by position.
type liveSegment struct {
	Start  float64 `json:"start"`
	End    float64 `json:"end"`
	Text   string  `json:"text"`
	Source string  `json:"source,omitempty"`
}

// LiveSegment is the exported alias of one live sentence.
type LiveSegment = liveSegment

type askSource struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	When  string    `json:"when,omitempty"`
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
}

// AskSource is the exported alias of a source an answer drew on.
type AskSource = askSource

// AskAttempt is the exported alias of one room ask attempt.
type AskAttempt = askAttempt

type askAttempt struct {
	K      int       `json:"k"`
	MsgID  string    `json:"msg_id"`
	Base   int       `json:"base"`
	SentAt time.Time `json:"sent_at,omitzero"`
}

// liveAsk mirrors recordingwire.LiveAsk.
type liveAsk struct {
	ID             string        `json:"id"`
	Question       string        `json:"question"`
	QuestionSent   string        `json:"question_sent,omitempty"`
	QuestionSource string        `json:"question_source"`
	At             *float64      `json:"at,omitempty"`
	LiveNext       *int          `json:"live_next,omitempty"`
	State          string        `json:"state"`
	Answer         string        `json:"answer"`
	Lang           string        `json:"lang"`
	Speak          bool          `json:"speak"`
	Sources        []askSource   `json:"sources"`
	Error          string        `json:"error,omitempty"`
	AskedAt        time.Time     `json:"asked_at"`
	AnsweredAt     *time.Time    `json:"answered_at,omitempty"`
	Fed            bool          `json:"fed,omitempty"`
	Via            string        `json:"via,omitempty"`
	Spoken         bool          `json:"spoken,omitempty"`
	Heard          []liveSegment `json:"heard,omitempty"`
	Attempts       []askAttempt  `json:"attempts,omitempty"`
	Captions       bool          `json:"captions,omitempty"`
}

// LiveAsk is the exported alias of a persisted live ask.
type LiveAsk = liveAsk

type liveTopic struct {
	Title string   `json:"title"`
	State string   `json:"state"`
	At    *float64 `json:"at,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// LiveTopic is the exported alias of a meeting topic.
type LiveTopic = liveTopic

type liveHighlight struct {
	Text string  `json:"text"`
	At   float64 `json:"at"`
	End  float64 `json:"end"`
}

// LiveHighlight is the exported alias of a resolved highlight.
type LiveHighlight = liveHighlight

type explainerConfig struct {
	Enabled    *bool     `json:"enabled,omitempty"`
	Context    string    `json:"context,omitempty"`
	ContextSet bool      `json:"context_set,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
}

// ExplainerConfig is the exported alias of per-meeting auto-explainer overrides.
type ExplainerConfig = explainerConfig

type liveExplanation struct {
	ID          string    `json:"id"`
	Term        string    `json:"term"`
	NormKey     string    `json:"norm_key,omitempty"`
	At          float64   `json:"at"`
	Clock       string    `json:"clock,omitempty"`
	Explanation string    `json:"explanation"`
	CreatedAt   time.Time `json:"created_at,omitzero"`
}

// LiveExplanation is the exported alias of one real-time concept explanation.
type LiveExplanation = liveExplanation

type privateAsk struct {
	ID               string      `json:"id"`
	Question         string      `json:"question"`
	Mode             string      `json:"mode"`
	State            string      `json:"state"`
	Answer           string      `json:"answer,omitempty"`
	Error            string      `json:"error,omitempty"`
	Model            string      `json:"model,omitempty"`
	Conversation     *SessionRef `json:"conversation,omitempty"`
	ClientMsgID      string      `json:"client_msg_id,omitempty"`
	RefExplanationID string      `json:"ref_explanation_id,omitempty"`
	RefTerm          string      `json:"ref_term,omitempty"`
	RefAt            *float64    `json:"ref_at,omitempty"`
	AskedAt          time.Time   `json:"asked_at,omitzero"`
	AnsweredAt       time.Time   `json:"answered_at,omitzero"`
}

// PrivateAsk is the exported alias of one owner-private in-meeting Q&A record.
type PrivateAsk = privateAsk

// liveBatch is a batch on its way to the meeting's room: noted before it is sent, so that asking again after a lost
// answer or a restart sends the same lines under the same message id.
type liveBatch struct {
	MsgID   string    `json:"msg_id"`
	From    int       `json:"from"`
	Upto    int       `json:"upto"`
	SoFar   bool      `json:"so_far,omitempty"`
	End     bool      `json:"end,omitempty"`
	Asks    []string  `json:"asks,omitempty"`
	DoubtAt time.Time `json:"doubt_at,omitzero"` // when it was first unknown whether it went
}

// LiveBatch is the exported alias of a batch on its way.
type LiveBatch = liveBatch

// liveDoc is live.json: the live log of an attended meeting and what became of it.
type liveDoc struct {
	Segments           []liveSegment     `json:"segments"`
	Bytes              int               `json:"bytes"`
	Fed                int               `json:"fed"`
	FedTo              *SessionRef       `json:"fed_to,omitempty"`
	FedAt              time.Time         `json:"fed_at,omitzero"`
	EndedAt            time.Time         `json:"ended_at,omitzero"`
	EndFed             bool              `json:"end_fed,omitempty"`
	Feeding            *liveBatch        `json:"feeding,omitempty"`
	Doubt              int               `json:"doubt,omitempty"` // lines in batches nobody knows the room got
	Problem            string            `json:"problem,omitempty"`
	Full               bool              `json:"full,omitempty"`
	Asks               []liveAsk         `json:"asks,omitempty"`
	AsksRev            int64             `json:"asks_rev,omitempty"`
	Topics             []liveTopic       `json:"topics,omitempty"`
	TopicsAt           time.Time         `json:"topics_at,omitzero"`
	TopicsRev          int64             `json:"topics_rev,omitempty"`
	Highlights         []liveHighlight   `json:"highlights,omitempty"`
	HighlightsAt       time.Time         `json:"highlights_at,omitzero"`
	HighlightsRev      int64             `json:"highlights_rev,omitempty"`
	Explainer          *explainerConfig  `json:"explainer,omitempty"`
	ExplainerRev       int64             `json:"explainer_rev,omitempty"`
	Explanations       []liveExplanation `json:"explanations,omitempty"`
	ExplanationsRev    int64             `json:"explanations_rev,omitempty"`
	ExplanationsCursor int               `json:"explanations_cursor,omitempty"`
	ExplanationsAt     time.Time         `json:"explanations_at,omitzero"`
	PrivateAsks        []privateAsk      `json:"private_asks,omitempty"`
	PrivateAsksRev     int64             `json:"private_asks_rev,omitempty"`
}

// Live is the exported alias of the live.json document.
type Live = liveDoc

// LiveContext is one consistent read of the inputs the live view needs.
type liveContext struct {
	Meta          *Meta
	HasMeeting    bool
	Room          *roomInfo
	Private       *bool
	Followup      *followupInfo
	Transcription *transcriptionInfo
	Revs          map[string]int64
	Live          Live
}

// LiveContext is the exported alias of the live view's read model.
type LiveContext = liveContext

// LiveView is the derived view fields shared by POST/GET …/live.
type liveViewInfo struct {
	Attendance       string
	AttendingSession *SessionRef
	Fed              int
	Problem          string
	Private          *bool
	Room             *roomView
	Followup         *followupView
	Revs             map[string]int64
	Transcription    *transcriptionView
	Full             bool
	HasConv          bool
	RoomMeeting      bool
	Attending        bool
	Complete         bool
	Stopped          bool
}

// LiveViewInfo is the exported alias of the derived live view.
type LiveViewInfo = liveViewInfo

type roomView struct {
	State     string `json:"state"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Problem   string `json:"problem,omitempty"`
}

// RoomView is the exported alias of the room view.
type RoomView = roomView

type followupView struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// FollowupView is the exported alias of the follow-up view.
type FollowupView = followupView

type transcriptionView struct {
	Mode      string        `json:"mode"`
	State     string        `json:"state,omitempty"`
	Gaps      *[][2]float64 `json:"gaps,omitempty"`
	Problem   string        `json:"problem,omitempty"`
	Fallback  bool          `json:"fallback,omitempty"`
	FinalDone *float64      `json:"final_done,omitempty"`
	End       *float64      `json:"end,omitempty"`
}

// TranscriptionView is the exported alias of the transcription view.
type TranscriptionView = transcriptionView

func (r *rawMeeting) roomView() *roomView {
	rm, _ := r.room()
	if rm == nil {
		return nil
	}
	v := &roomView{State: rm.State}
	if v.State == "" {
		v.State = "none"
	}
	if v.State == "unavailable" {
		v.Problem = rm.Problem
	}
	if v.State != "none" && v.State != "deleted" && rm.Started && rm.SessionID != "" {
		v.MachineID, v.SessionID = rm.MachineID, rm.SessionID
	}
	return v
}

func (r *rawMeeting) followupView() *followupView {
	f, _ := r.followup()
	if f == nil || f.Pending || f.SessionID == "" {
		return nil
	}
	return &followupView{MachineID: f.MachineID, SessionID: f.SessionID}
}

func (r *rawMeeting) transcriptionView() *transcriptionView {
	t, _ := r.transcription()
	if t == nil || t.Mode == "" {
		return nil
	}
	if !t.hub() {
		return &transcriptionView{Mode: t.Mode}
	}
	gaps := append([][2]float64{}, t.Gaps...)
	state := t.State
	if state == "" {
		state = "live"
	}
	v := &transcriptionView{Mode: t.Mode, State: state, Gaps: &gaps, Problem: t.Problem, Fallback: t.Fallback}
	if t.State == "finishing" && !t.FinalFrom.IsZero() && t.End > 0 {
		done := min(max(t.FinalDone, 0), t.End)
		end := t.End
		v.FinalDone, v.End = &done, &end
	}
	return v
}

// NewLiveContext derives the live view fields from a read model.
func (c *LiveContext) ViewInfo() LiveViewInfo {
	r := &rawMeeting{meta: c.Meta, meeting: map[string]json.RawMessage{}}
	if c.Room != nil {
		if raw, err := json.Marshal(c.Room); err == nil {
			r.meeting["room"] = raw
		}
	}
	if c.Followup != nil {
		if raw, err := json.Marshal(c.Followup); err == nil {
			r.meeting["followup"] = raw
		}
	}
	if c.Transcription != nil {
		if raw, err := json.Marshal(c.Transcription); err == nil {
			r.meeting["transcription"] = raw
		}
	}
	out := liveViewInfo{
		Attendance:    r.attendanceRole(),
		Fed:           min(c.Live.Fed, len(c.Live.Segments)),
		Private:       c.Private,
		Room:          r.roomView(),
		Followup:      r.followupView(),
		Transcription: r.transcriptionView(),
		Revs:          map[string]int64{},
		RoomMeeting:   r.roomMeeting(),
		Attending:     r.attending(),
		Complete:      c.Meta != nil && c.Meta.Complete,
		Stopped:       c.Meta != nil && c.Meta.Stopped(),
		Full:          c.Live.Full,
		HasConv:       c.HasMeeting,
	}
	for k, v := range c.Revs {
		out.Revs[k] = v
	}
	out.Revs["asks"] = c.Live.AsksRev
	out.Revs["lines"] = int64(len(c.Live.Segments))
	out.Revs["topics"] = c.Live.TopicsRev
	out.Revs["highlights"] = c.Live.HighlightsRev
	out.Revs["explainer"] = c.Live.ExplainerRev
	out.Revs["explanations"] = c.Live.ExplanationsRev
	out.Revs["private_asks"] = c.Live.PrivateAsksRev
	if c.Transcription != nil && c.Transcription.End != 0 {
		// no-op: revision comes from meeting.json revs
	}
	if out.RoomMeeting {
		if c.Live.Full {
			out.Problem = "live_full"
		}
		return out
	}
	if !out.Attending {
		return out
	}
	if c.Meta != nil && c.Meta.AttendingSession != nil {
		m := SessionRef{MachineID: c.Meta.AttendingSession.MachineID, SessionID: c.Meta.AttendingSession.SessionID}
		out.AttendingSession = &m
	}
	switch {
	case c.Live.Full:
		out.Problem = "live_full"
	default:
		out.Problem = c.Live.Problem
	}
	return out
}

// ReadLiveContext reads meta.json, meeting.json and live.json together.
func (s *Service) ReadLiveContext(ctx context.Context, id string) (*LiveContext, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		return nil, err
	}
	if !rec.hasMeta {
		return nil, ErrNotFound
	}
	out, err := rec.liveContext()
	if err != nil {
		return nil, err
	}
	l, _, err := s.readLive(ctx, did)
	if err != nil {
		return nil, err
	}
	out.Live = l
	return out, nil
}

func (r *rawMeeting) liveContext() (*LiveContext, error) {
	rm, err := r.room()
	if err != nil {
		return nil, err
	}
	priv, err := r.private()
	if err != nil {
		return nil, err
	}
	fu, err := r.followup()
	if err != nil {
		return nil, err
	}
	tr, err := r.transcription()
	if err != nil {
		return nil, err
	}
	return &liveContext{
		Meta: r.meta, HasMeeting: r.hasMeet || len(r.meeting) > 0,
		Room: rm, Private: priv, Followup: fu, Transcription: tr,
		Revs: r.revs(),
	}, nil
}

func (s *Service) readLive(ctx context.Context, did kbdoc.DomainID) (Live, bool, error) {
	st, err := s.aux()
	if err != nil {
		return Live{}, false, err
	}
	found, raw, _, err := st.AuxRead(ctx, string(did), liveProjection)
	if err != nil {
		return Live{}, false, err
	}
	if !found || len(raw) == 0 {
		return Live{}, false, nil
	}
	var l Live
	if err := json.Unmarshal(raw, &l); err != nil {
		return Live{}, false, fmt.Errorf("live log of %s: %w", did, err)
	}
	return l, true, nil
}

func (s *Service) readLiveRaw(ctx context.Context, did kbdoc.DomainID) (Live, bool, string, error) {
	st, err := s.aux()
	if err != nil {
		return Live{}, false, "", err
	}
	found, raw, sha, err := st.AuxRead(ctx, string(did), liveProjection)
	if err != nil {
		return Live{}, false, "", err
	}
	if !found || len(raw) == 0 {
		return Live{}, false, "", nil
	}
	var l Live
	if err := json.Unmarshal(raw, &l); err != nil {
		return Live{}, false, "", fmt.Errorf("live log of %s: %w", did, err)
	}
	return l, true, sha, nil
}

func cleanLive(sg LiveSegment) LiveSegment {
	if math.IsNaN(sg.Start) || math.IsInf(sg.Start, 0) || sg.Start < 0 {
		sg.Start = 0
	}
	if math.IsNaN(sg.End) || math.IsInf(sg.End, 0) || sg.End < sg.Start {
		sg.End = sg.Start
	}
	sg.Text = cutBytes(strings.Join(strings.Fields(strings.ToValidUTF8(sg.Text, "\uFFFD")), " "), MaxLiveText)
	return sg
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isLiveCASConflict(err error) bool {
	switch kbdoc.ErrorCodeOf(err) {
	case kbdoc.CodeConflict:
		return conflictField(err) != "idempotency_key"
	}
	return false
}

// LiveAppend stores sentences of recording id's live log, segs[0] at position
// from. Positions already held are skipped; the rest appended through an
// atomic AuxWrite SHA CAS and re-read/merge retry. It mirrors the legacy
// writers' error order.
func (s *Service) LiveAppend(ctx context.Context, id string, from int, segs []LiveSegment) (Live, error) {
	did, err := domainID(id)
	if err != nil {
		return Live{}, ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Live{}, ErrNotFound
		}
		return Live{}, err
	}
	if !rec.hasMeta {
		return Live{}, ErrNotFound
	}
	if from < 0 {
		return Live{}, fmt.Errorf("%w: from must be 0 or more", ErrBadLive)
	}
	if len(segs) > MaxLiveRequest {
		return Live{}, fmt.Errorf("%w: at most %d sentences a request", ErrBadLive, MaxLiveRequest)
	}
	if !rec.attending() {
		return Live{}, ErrNotAttending
	}
	if rec.hubTranscribed() {
		return Live{}, ErrHubTranscribes
	}
	st, err := s.aux()
	if err != nil {
		return Live{}, err
	}
	var lastErr error
	for attempt := 1; attempt <= s.casAttempts; attempt++ {
		l, found, sha, err := s.readLiveRaw(ctx, did)
		if err != nil {
			return Live{}, err
		}
		if from > len(l.Segments) {
			return l, LiveGapError{Next: len(l.Segments)}
		}
		skip := min(len(l.Segments)-from, len(segs))
		fresh := segs[skip:]
		if len(fresh) == 0 {
			return l, nil
		}
		add := make([]LiveSegment, len(fresh))
		size := 0
		for i, sg := range fresh {
			add[i] = cleanLive(sg)
			size += len(add[i].Text)
		}
		if len(l.Segments)+len(add) > maxLivePositions || l.Bytes+size > maxLiveBytes {
			if !l.Full {
				l.Full = true
				if raw, err := json.Marshal(l); err == nil {
					_, _, _ = st.AuxWrite(ctx, string(did), liveProjection, append(raw, '\n'), sha, !found)
				}
			}
			return l, ErrLiveFull
		}
		next := l
		next.Segments = append(append(make([]LiveSegment, 0, len(l.Segments)+len(add)), l.Segments...), add...)
		next.Bytes += size
		raw, err := json.Marshal(next)
		if err != nil {
			return Live{}, err
		}
		_, _, err = st.AuxWrite(ctx, string(did), liveProjection, append(raw, '\n'), sha, !found)
		if err == nil {
			return next, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return Live{}, ctx.Err()
		}
		if isLiveCASConflict(err) || kbdoc.ErrorCodeOf(err) == kbdoc.CodeUnavailable {
			if ae := kbport.AsError(err); ae != nil {
				if ae.Code() == "kb_read_only" || strings.Contains(strings.ToLower(ae.Error()), "read-only") {
					return Live{}, ErrReadOnly
				}
				// The host rejects a trimmed/deleted recording with a domain
				// conflict; distinguish it from an ordinary SHA CAS race.
				if ae.Field() == "domain_id" {
					return Live{}, ErrNotAttending
				}
			}
			continue
		}
		return Live{}, err
	}
	return Live{}, errors.Join(ErrConflictExhausted, lastErr)
}

// AppendHubLive takes one sentence of recording id's live transcription. It
// joins the hub's own transcript and, unless the phone's text filled its time,
// the end of the live log; at is its position there, -1 without one. The hub's
// sentences are back with it: back says that this ended a standing problem or
// the fallback. exact says the sentence carries the service's own times.
func (s *Service) AppendHubLive(ctx context.Context, id string, sg LiveSegment, exact bool) (l Live, at int, back bool, err error) {
	did, err := domainID(id)
	if err != nil {
		return Live{}, -1, false, ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		return Live{}, -1, false, err
	}
	t, err := rec.transcription()
	if err != nil {
		return Live{}, -1, false, err
	}
	sg = cleanLive(sg)
	sg.Source = sourceHub
	var hubErr error
	if t.hub() {
		hubErr = s.appendHubTranscript(ctx, did, sg, exact)
	}
	l, at, err = s.extendLive(ctx, id, func(l Live) []LiveSegment {
		var filled [][2]float64
		for _, have := range l.Segments {
			if have.Source == sourceDevice {
				filled = append(filled, [2]float64{have.Start, have.End})
			}
		}
		if coveredByFloatUnion(sg.Start, sg.End, unionFloatSpans(filled)) > 0.5 {
			return nil
		}
		return []LiveSegment{sg}
	})
	if err = errors.Join(hubErr, err); err != nil {
		return l, at, false, err
	}
	if t.hub() && (t.Fallback || t.Problem != "") {
		err = s.UpdateTranscription(ctx, id, func(t *transcriptionInfo) (bool, error) {
			back = t.Fallback || t.Problem != ""
			t.Fallback, t.Problem = false, ""
			return back, nil
		})
	}
	return l, at, back, err
}

// appendHubTranscript adds sg to the live pass of hub_segments.json, never to a
// final one. A meeting that began before the live pass was kept there starts it
// with what its live log has of the hub.
func (s *Service) appendHubTranscript(ctx context.Context, did kbdoc.DomainID, sg LiveSegment, exact bool) error {
	l, _, err := s.readLive(ctx, did)
	if err != nil {
		return err
	}
	_, err = s.updateHubTranscript(ctx, string(did), func(cur HubTranscript) HubTranscript {
		if cur.Pass == HubPassFinal {
			return cur
		}
		if len(cur.Segments) == 0 {
			cur.Timing = timingExact
			for _, have := range l.Segments {
				if have.Source != sourceDevice && have.Text != "" {
					cur.Segments, cur.Timing = append(cur.Segments, hubSegment{Start: have.Start, End: have.End, Text: have.Text, Source: sourceHub}), timingSpread
				}
			}
		}
		if !exact {
			cur.Timing = timingSpread
		}
		cur.Rev, cur.Pass = cur.Rev+1, HubPassLive
		cur.Segments = append(cur.Segments, hubSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sourceHub})
		slices.SortStableFunc(cur.Segments, func(a, b hubSegment) int { return cmp.Compare(a.Start, b.Start) })
		return cur
	})
	return err
}

// extendLive appends what more picks for the stored live log at its end; at is
// where that begins, -1 when nothing was added. A log that would pass its limits
// is marked full and takes nothing.
func (s *Service) extendLive(ctx context.Context, id string, more func(Live) []LiveSegment) (l Live, at int, err error) {
	l, err = s.UpdateLive(ctx, id, func(l *Live) (bool, error) {
		at = -1
		add := more(*l)
		if len(add) == 0 {
			return false, nil
		}
		size := l.Bytes
		for _, sg := range add {
			size += len(sg.Text)
		}
		if len(l.Segments)+len(add) > maxLivePositions || size > maxLiveBytes {
			was := l.Full
			l.Full = true
			return !was, nil
		}
		at = len(l.Segments)
		l.Segments = append(l.Segments, add...)
		return true, nil
	})
	if err != nil {
		return l, -1, err
	}
	return l, at, nil
}

// SetLiveProblem keeps the standing problem of recording id's live
// transcription: a socket that opens later is told it, also after a restart.
func (s *Service) SetLiveProblem(ctx context.Context, id, code string) error {
	return s.UpdateTranscription(ctx, id, func(t *transcriptionInfo) (bool, error) {
		if !t.hub() || t.audioClosed() || t.Problem == code {
			return false, nil
		}
		t.Problem = code
		return true, nil
	})
}

// StartLiveFallback has the phone's text fill recording id's live log until the
// hub's sentences come again. on is false when the recording has no live
// transcription to stand in for: another mode, or it is over or gone.
func (s *Service) StartLiveFallback(ctx context.Context, id string) (on bool, err error) {
	did, err := domainID(id)
	if err != nil {
		return false, ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if errors.Is(err, ErrNotFound) || IsRecordingDeleted(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if m := rec.meta; m.Complete || !m.EndedAt.IsZero() || m.Stopped() || m.Trimmed() {
		return false, nil
	}
	err = s.UpdateTranscription(ctx, id, func(t *transcriptionInfo) (bool, error) {
		on = t.hub() && !t.audioClosed() && t.End == 0
		changed := on && !t.Fallback
		t.Fallback = t.Fallback || on
		return changed, nil
	})
	return on, err
}

// FillLiveFromDevice adds to recording id's live log, while the fallback is on,
// the sentences of the phone's latest upload that the hub has none for: those
// that end after everything in the log, that the hub's sentences together cover
// no more than half of, that were said while the role was not off and that are
// not Persona's echo. added is how many joined.
func (s *Service) FillLiveFromDevice(ctx context.Context, id string) (l Live, added int, err error) {
	did, err := domainID(id)
	if err != nil {
		return Live{}, 0, ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		return Live{}, 0, err
	}
	t, err := rec.transcription()
	if err != nil || !t.hub() || !t.Fallback || t.audioClosed() || rec.meta.Trimmed() {
		return Live{}, 0, err
	}
	device, err := s.loadSegments(ctx, did)
	if err != nil {
		return Live{}, 0, err
	}
	doc, err := s.ReadHubTranscript(ctx, id)
	if err != nil {
		return Live{}, 0, err
	}
	var said echo.Timeline
	if t.Timeline != nil {
		for _, sp := range t.Timeline.Speaking {
			said.Speaking = append(said.Speaking, echo.Span{Start: sp.Start, End: sp.End, Text: sp.Text})
		}
	}
	l, at, err := s.extendLive(ctx, id, func(l Live) (add []LiveSegment) {
		var hub [][2]float64
		after := 0.0
		for _, sg := range doc.Segments {
			hub, after = append(hub, [2]float64{sg.Start, sg.End}), max(after, sg.End)
		}
		for _, sg := range l.Segments {
			if sg.Source != sourceDevice {
				hub = append(hub, [2]float64{sg.Start, sg.End})
			}
			after = max(after, sg.End)
		}
		union := unionFloatSpans(hub)
		for _, sg := range device {
			if sg.End <= after || sg.Text == "" || sg.Echo || coveredByFloatUnion(sg.Start, sg.End, union) > 0.5 ||
				t.Timeline.roleAt(sg.End, rec.attendanceRole()) == "off" || echo.Of(said, sg.Start, sg.End, sg.Text) {
				continue
			}
			add = append(add, cleanLive(LiveSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sourceDevice}))
		}
		slices.SortStableFunc(add, func(a, b LiveSegment) int { return cmp.Compare(a.Start, b.Start) })
		return add
	})
	if at >= 0 {
		added = len(l.Segments) - at
	}
	return l, added, err
}

// roleAt is the role at recording second at: the last change at or before it,
// else otherwise, the meeting's own.
func (t *timelineInfo) roleAt(at float64, otherwise string) string {
	if t == nil {
		return otherwise
	}
	role, found := otherwise, -1.0
	for _, r := range t.Roles {
		if r.At <= at && r.At >= found {
			role, found = r.Attendance, r.At
		}
	}
	return role
}
