package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// earlierHost is a host whose reader has one earlier meeting, and whose model names what it read.
type earlierHost struct {
	c5eRoomDataFake
	reply   sessionport.RoomToolResult
	err     error
	queries []string

	mu     sync.Mutex
	system string
	user   string
	sent   int // messages into the room
}

func (h *earlierHost) RoomEarlier(_ context.Context, id string, args json.RawMessage) (sessionport.RoomToolResult, error) {
	h.queries = append(h.queries, id+" "+string(args))
	return h.reply, h.err
}

func (h *earlierHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.URL.Path == "/session/bound/send" {
		h.sent++
		_, _ = w.Write([]byte(`{"state":"sent"}`))
		return
	}
	var req struct {
		Input sessionport.ModelCompleteInput `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	h.system, h.user = req.Input.System, req.Input.Messages[0].Content
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "stop_reason": "end_turn",
		"text": `{"question":"What was the cap?","answer":"The cap stays at 40.","sources":["rec-old","budget","rec-unknown"]}`})
}

// What meetingbook's EarlierRoomTool answers; TestC5eEarlierRoomToolShowsTodoStateAndSources pins the same words there.
const earlierReply = `{"earlier_meetings":[{"ID":"rec-old","Title":"Budget review","When":"2026-12-20","Attendees":["Ada"],` +
	`"Points":[{"Text":"Costs are up","Who":"Ada"}],"Decisions":["Keep the cap at 40"],"Open":["Who signs?"],` +
	`"Actions":[{"Who":"Ada","What":"Tell finance","By":"","DueDate":"2026-12-29","Todo":"open"}],` +
	`"Projects":[{"Slug":"budget","Name":"Budget","Status":"active"}]}]}`

// askEarlier answers ask in a running meeting whose earlier questions are asks.
func askEarlier(t *testing.T, h *earlierHost, room *docwriter.RoomInfo, ask docwriter.LiveAsk, asks ...docwriter.LiveAsk) docwriter.LiveAsk {
	t.Helper()
	docs := &fakeStateDocs{attendanceRole: "listener", room: room, meta: &docwriter.Meta{
		ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute),
	}, live: docwriter.Live{
		Segments: []docwriter.LiveSegment{{Start: 1, End: 2, Text: "Persona, what was the cap?"}},
		Asks:     append(asks, ask),
	}}
	app := &runtimeApp{docs: docs, sessions: modelHost(t, time.Second, h.ServeHTTP).sessions, roomData: h, zone: time.UTC}
	state, err := docs.ReadRecordingState(t.Context(), httpContractID)
	if err != nil {
		t.Fatal(err)
	}
	return (&recordingAPI{app: app}).answerOneAsk(t.Context(), httpContractID, ask, state)
}

func TestAnAnswerDrawsOnEarlierMeetings(t *testing.T) {
	at := 3.0
	for name, ask := range map[string]docwriter.LiveAsk{
		"typed": {ID: "a", QuestionSource: "typed", Question: "What was the cap?", State: "pending"},
		"heard": {ID: "a", QuestionSource: "heard", At: &at, State: "pending"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			h := &earlierHost{reply: sessionport.RoomToolResult{Text: earlierReply, Sources: json.RawMessage(`[{"kind":"recordings","id":"rec-old",` +
				`"name":"Budget review","when":"2026-12-20","start":"2026-12-20T10:00:00Z","end":"2026-12-20T11:00:00Z"},` +
				`{"kind":"projects","id":"budget","name":"Budget"}]`)}}
			out := askEarlier(t, h, nil, ask)
			if out.State != "answered" {
				t.Fatalf("answer = %+v", out)
			}
			if len(h.queries) != 1 || !strings.HasPrefix(h.queries[0], httpContractID+" ") || !strings.Contains(h.queries[0], "what was the cap?") &&
				!strings.Contains(h.queries[0], "What was the cap?") {
				t.Errorf("the host was asked %q", h.queries)
			}
			for _, want := range []string{`<earlier_meeting id="rec-old">`, "Title: Budget review", "Attendees: Ada", "- Costs are up (Ada)",
				"- Keep the cap at 40", "- Ada: Tell finance (due 2026-12-29) [to-do open]", "- Who signs?", `<project slug="budget">Budget</project> (active)`} {
				if !strings.Contains(h.user, want) {
					t.Errorf("the model did not read %q in\n%s", want, h.user)
				}
			}
			if strings.Contains(h.system, "Earlier meetings are not available") {
				t.Error("the model was told that earlier meetings are not available")
			}
			want := []docwriter.AskSource{{Kind: "recordings", ID: "rec-old", Name: "Budget review", When: "2026-12-20", Start: start, End: start.Add(time.Hour)},
				{Kind: "projects", ID: "budget", Name: "Budget"}}
			if !slices.Equal(out.Sources, want) {
				t.Errorf("sources = %+v, want %+v", out.Sources, want)
			}
		})
	}
}

// A host that says no times for its sources: the apps show when.
func TestAnAnswersSourcesWithoutTimes(t *testing.T) {
	h := &earlierHost{reply: sessionport.RoomToolResult{Text: earlierReply, Sources: json.RawMessage(`[{"kind":"recordings","id":"rec-old","name":"Budget review","when":"2026-12-20"}]`)}}
	out := askEarlier(t, h, nil, docwriter.LiveAsk{ID: "a", QuestionSource: "typed", Question: "What was the cap?", State: "pending"})
	if want := (docwriter.AskSource{Kind: "recordings", ID: "rec-old", Name: "Budget review", When: "2026-12-20"}); len(out.Sources) != 2 || out.Sources[0] != want {
		t.Errorf("sources = %+v, want %+v first", out.Sources, want)
	}
}

// Without the reader's answer the question is answered from this meeting, and the model is told so.
func TestAnAnswerGoesOnWithoutEarlierMeetings(t *testing.T) {
	for name, h := range map[string]*earlierHost{
		"out of reach": {err: errors.New("no host")},
		"refused":      {reply: sessionport.RoomToolResult{Text: earlierReply, Failed: true}},
		"not its JSON": {reply: sessionport.RoomToolResult{Text: "earlier"}},
	} {
		t.Run(name, func(t *testing.T) {
			out := askEarlier(t, h, nil, docwriter.LiveAsk{ID: "a", QuestionSource: "typed", Question: "What was the cap?", State: "pending"})
			if out.State != "answered" || len(out.Sources) != 0 {
				t.Errorf("answer = %+v", out)
			}
			if !strings.Contains(h.system, "Earlier meetings are not available") || strings.Contains(h.user, "Earlier meetings, by their minutes") {
				t.Error("the model was not told that earlier meetings are not available")
			}
		})
	}
}

// Anyone in an online meeting can ask through its captions: nothing of the owner's history is in reach of the answer,
// not from the reader, not from the room (whose conversation may hold it), not from what the owner was answered.
func TestACaptionQuestionNeverReachesEarlierMeetings(t *testing.T) {
	at := 3.0
	answered := func(id, q string, captions bool) docwriter.LiveAsk {
		return docwriter.LiveAsk{ID: id, Question: q, Answer: "Answer to " + q, State: "answered", Captions: captions}
	}
	for name, room := range map[string]*docwriter.RoomInfo{
		"no room":    nil,
		"room ready": {State: "ready", MachineID: "m1", SessionID: "room"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &earlierHost{reply: sessionport.RoomToolResult{Text: earlierReply}}
			out := askEarlier(t, h, room, docwriter.LiveAsk{ID: "c", QuestionSource: "heard", Captions: true, At: &at, State: "pending",
				Via: "room"}, // asked again after an older version sent it there

				answered("o", "Owner's own", false), answered("p", "From the captions", true))
			if out.State != "answered" || len(out.Sources) != 0 {
				t.Errorf("answer = %+v", out)
			}
			if len(h.queries) != 0 || h.sent != 0 {
				t.Errorf("reader asked %d times, room sent %d messages; want neither", len(h.queries), h.sent)
			}
			if strings.Contains(h.user, "Owner's own") || !strings.Contains(h.user, "From the captions") {
				t.Errorf("the model read\n%s", h.user)
			}
			if !strings.Contains(h.system, "Earlier meetings are not available") {
				t.Error("the model was not told that earlier meetings are not available")
			}
			if room != nil && out.Via != "material" {
				t.Errorf("via = %q", out.Via)
			}
		})
	}
}
