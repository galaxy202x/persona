package recordingext

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// roomHost is the assistant as a meeting's room meets it: it makes a recording's room once, sends a message id once,
// and goes by the stored meeting.json (server/internal/assistant/meetingbook room_start.go, room_port.go).
type roomHost struct {
	*captureHost
	now func() time.Time

	mu        sync.Mutex
	machine   string // the assistant's computer now
	missing   bool   // an older host: no room ports
	early     bool   // its assistant is not there yet
	offline   bool
	problem   string              // why no room can be made
	lose      bool                // the next answer but a status is lost after the work was done
	probes    int                 // how often the room's status was asked for
	outcome   string              // of the next message: "" sent, not_sent, unknown (it went), lost (unknown, it did not)
	rooms     map[string]roomMade // by recording
	ids       map[string]string   // what became of each message id
	busy      bool
	updated   time.Time
	compact   *sessionport.RoomCompaction
	refuse    string // what the next compaction is answered
	asked     []roomCall
	storeDown bool // the knowledge base takes no writes
	downAfter bool // … from the next message on: the program dies with the message sent and nothing noted
	reply     string
}

type roomMade struct{ machine, session string }

// roomCall is one thing the program asked for that starts, or would start, a turn of the room.
type roomCall struct {
	kind, id, text, source string // kind: ensure, send, compact
	images                 int
	at                     time.Time
	went                   bool // the model ran for it
	noted                  bool // meeting.json or live.json says it was asked for
	busy                   bool // the room was working
	lost                   bool // the program was told nobody knows, and it did not go
}

func newRoomHost(t *testing.T) *roomHost {
	t.Helper()
	h := &roomHost{captureHost: newCaptureHost(t), now: time.Now, machine: "m1", rooms: map[string]roomMade{}, ids: map[string]string{}, reply: "The answer."}
	h.captureHost.room = h
	return h
}

func (h *roomHost) serve(w http.ResponseWriter, r *http.Request) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	path := r.URL.Path
	if h.storeDown && (strings.HasSuffix(path, "/commit") || strings.HasSuffix(path, "/aux/write")) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": kbdoc.CodeUnavailable, "message": "down"})
		return true
	}
	if !strings.HasPrefix(path, "/session/room/") && path != "/session/bound/send" {
		return false
	}
	answer := func(status int, v any) bool {
		if h.lose && path != "/session/room/status" {
			h.lose, status, v = false, http.StatusBadGateway, map[string]string{"error": "upstream"}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
		return true
	}
	if path == "/session/room/status" {
		h.probes++
	}
	if h.missing {
		http.NotFound(w, r)
		return true
	}
	if h.early {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "unsupported"})
		return true
	}
	var in struct {
		sessionport.SendBoundRequest
		RecordingID string `json:"recording_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	recording := in.RecordingID + in.DomainRef.RecordingID
	made := h.rooms[recording]
	meeting := h.stored(recording)
	if path != "/session/room/ensure" && (made.session == "" || made.session != in.Target.SessionID) {
		return answer(http.StatusForbidden, map[string]string{"error": "forbidden"})
	}
	call := roomCall{id: in.ClientMessageID, text: in.Text, source: in.Source, images: len(in.Images), at: h.now(), busy: h.busy}
	switch path {
	case "/session/room/ensure":
		call.kind, call.noted = "ensure", meeting.room.Pending && meeting.room.SessionID != ""
		defer func() { h.asked = append(h.asked, call) }()
		if !meeting.attended() || meeting.over() {
			return answer(http.StatusConflict, map[string]string{"error": "room_closed"})
		}
		if h.offline || h.problem != "" {
			return answer(http.StatusOK, map[string]string{"state": "unavailable", "problem": orDefault(h.problem, "machine_offline")})
		}
		if made.session == "" {
			made = roomMade{h.machine, "room-" + recording}
			h.rooms[recording] = made
			call.went, h.busy, h.updated = true, true, h.now()
		}
		return answer(http.StatusOK, map[string]any{"state": "ready", "session": map[string]string{"machine_id": made.machine, "session_id": made.session}})
	case "/session/room/status":
		st := sessionport.RoomStatusResult{State: "idle", Running: true, UpdatedAt: h.updated, Compaction: h.compact}
		if h.offline {
			st = sessionport.RoomStatusResult{State: "offline"}
		} else if h.busy {
			st.State = "busy"
		}
		return answer(http.StatusOK, st)
	case "/session/room/compact":
		call.kind = "compact"
		defer func() { h.asked = append(h.asked, call) }()
		if !meeting.attended() || meeting.over() || meeting.meta.EndedAt != nil {
			return answer(http.StatusConflict, map[string]string{"error": "room_closed"})
		}
		if h.refuse != "" {
			return answer(http.StatusOK, map[string]string{"state": h.refuse})
		}
		call.went = true
		h.compact = &sessionport.RoomCompaction{State: "running", StartedAt: h.now()}
		return answer(http.StatusOK, map[string]string{"state": "started"})
	case "/session/room/turn/result":
		if h.ids[in.ClientMessageID] != "sent" {
			return answer(http.StatusConflict, map[string]string{"error": "turn_evidence_missing"})
		}
		h.busy, h.updated = false, h.now()
		return answer(http.StatusOK, map[string]string{"text": h.reply})
	}
	call.kind = "send"
	if b := h.live(recording).Feeding; b != nil {
		call.noted = b.MsgID == call.id
	}
	defer func() { h.asked = append(h.asked, call) }()
	if closing := meeting.room.EndingAt; meeting.room.SessionID != made.session || !meeting.attended() ||
		meeting.over() && (closing.IsZero() || !h.now().Before(closing.Add(3*time.Minute))) {
		return answer(http.StatusConflict, map[string]string{"error": "room_closed"})
	}
	if state := h.ids[in.ClientMessageID]; state != "" {
		return answer(http.StatusOK, map[string]string{"state": state})
	}
	outcome := orDefault(h.outcome, "sent")
	h.outcome = ""
	switch outcome {
	case "not_sent":
		return answer(http.StatusOK, map[string]string{"state": "not_sent"})
	case "lost":
		call.lost = true
		h.ids[in.ClientMessageID] = "unknown"
		return answer(http.StatusOK, map[string]string{"state": "unknown"})
	}
	h.ids[in.ClientMessageID] = outcome
	call.went, h.busy, h.updated = true, true, h.now()
	h.storeDown = h.storeDown || h.downAfter
	return answer(http.StatusOK, map[string]string{"state": outcome})
}

func orDefault(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// hostMeeting is what the host reads of a meeting before it lets anything into its room.
type hostMeeting struct {
	found bool
	room  docwriter.RoomInfo
	meta  struct {
		EndedAt  *time.Time `json:"ended_at"`
		Complete bool       `json:"complete"`
	}
}

func (m hostMeeting) attended() bool {
	return m.found && m.room.Attendance != "" && m.room.Attendance != "off" && m.room.State != "ended" && m.room.State != "deleted"
}

func (m hostMeeting) over() bool {
	return !m.room.EndingAt.IsZero() || m.meta.EndedAt != nil && m.meta.Complete
}

func (h *roomHost) stored(id string) (m hostMeeting) {
	h.captureHost.mu.Lock()
	defer h.captureHost.mu.Unlock()
	rec := h.recs[kbdoc.DomainID(id)]
	if rec == nil {
		return m
	}
	m.found = true
	var doc struct {
		Room docwriter.RoomInfo `json:"room"`
	}
	_ = json.Unmarshal(rec.parts[kbdoc.DocMeeting], &doc)
	_ = json.Unmarshal(rec.parts[kbdoc.DocMeta], &m.meta)
	m.room = doc.Room
	return m
}

func (h *roomHost) live(id string) (l docwriter.Live) {
	h.captureHost.mu.Lock()
	defer h.captureHost.mu.Unlock()
	if rec := h.recs[kbdoc.DomainID(id)]; rec != nil {
		_ = json.Unmarshal(rec.files["live.json"], &l)
	}
	return l
}

func (h *roomHost) calls(kind string) (out []roomCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.asked {
		if kind == "" || c.kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func (h *roomHost) set(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

// turnEnds has the room's running turn end.
func (h *roomHost) turnEnds() { h.set(func() { h.busy, h.updated = false, h.now() }) }

// roomTest is one meeting with a clock of its own.
type roomTest struct {
	t     *testing.T
	host  *roomHost
	app   *runtimeApp
	at    time.Time
	atMu  sync.Mutex
	rev   int
	lines int
}

func newRoomTest(t *testing.T, attendance string) *roomTest {
	t.Helper()
	x := &roomTest{t: t, host: newRoomHost(t), at: time.Now().Truncate(time.Second)}
	x.host.now = x.now
	x.restart()
	x.upload(attendance, nil)
	return x
}

func (x *roomTest) now() time.Time { x.atMu.Lock(); defer x.atMu.Unlock(); return x.at }

func (x *roomTest) restart() {
	x.app = x.host.start(x.t)
	x.app.roomNow = x.now
	x.app.askLivePoll, x.app.askLiveWait = 2*time.Millisecond, 10*time.Millisecond
}

func (x *roomTest) upload(attendance string, more map[string]any) {
	x.t.Helper()
	x.rev++
	u := botUpload(x.rev, attendance, map[string]any{"transcription": "device"})
	for k, v := range more {
		u[k] = v
	}
	upload(x.t, x.app, botMeeting, u)
}

// say adds n lines to the live log.
func (x *roomTest) say(n int) {
	x.t.Helper()
	x.sayText(n, "", 5)
}

func (x *roomTest) sayText(n int, words string, seconds float64) {
	x.t.Helper()
	if _, err := x.app.updateLive(context.Background(), botMeeting, func(l *docwriter.Live) bool {
		for range n {
			at := float64(x.lines) * seconds
			l.Segments = append(l.Segments, docwriter.LiveSegment{Start: at, End: at + seconds, Text: fmt.Sprintf("<line %d>%s", x.lines, words)})
			x.lines++
		}
		return true
	}); err != nil {
		x.t.Fatal(err)
	}
	x.app.roomLinesCame(botMeeting)
}

// wait lets d pass and has the looks that are due then made.
func (x *roomTest) wait(d time.Duration) {
	x.t.Helper()
	x.atMu.Lock()
	x.at = x.at.Add(d)
	x.atMu.Unlock()
	x.looks()
}

func (x *roomTest) looks() {
	x.t.Helper()
	x.app.runRoomLooks(context.Background())
	if err := x.app.gate.drain(context.Background()); err != nil {
		x.t.Fatal(err)
	}
}

// ready brings the room up, its first turn over.
func (x *roomTest) ready() {
	x.t.Helper()
	x.looks()
	x.host.turnEnds()
	if got := x.host.stored(botMeeting).room; got.State != "ready" {
		x.t.Fatalf("room = %+v, want ready", got)
	}
}

func (x *roomTest) room() docwriter.RoomInfo { return x.host.stored(botMeeting).room }

// told is the messages the room's model ran for, by id prefix.
func (x *roomTest) told(prefix string) (out []roomCall) {
	for _, c := range x.host.calls("send") {
		if c.went && strings.HasPrefix(c.id, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func linesIn(text string) (out []int) {
	for part := range strings.SplitSeq(text, "<line ") {
		var n int
		if _, err := fmt.Sscanf(part, "%d>", &n); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func jsonOf(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
