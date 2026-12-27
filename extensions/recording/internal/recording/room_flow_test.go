package recordingext

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

const roomAskID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

func (x *roomTest) ask(body string) {
	x.t.Helper()
	x.app.askHold = time.Millisecond
	if rec := x.post("/ask", body); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		x.t.Fatalf("ask = %d %s", rec.Code, rec.Body)
	}
}

func (x *roomTest) post(path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	x.app.api.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+botMeeting+path, strings.NewReader(body)))
	return rec
}

// answered waits for the question's end, the room's turns ending and its looks being made meanwhile.
func (x *roomTest) answered(turns bool) docwriter.LiveAsk {
	x.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); <-time.After(2 * time.Millisecond) {
		if q := findLiveAsk(x.host.live(botMeeting).Asks, roomAskID); q != nil && q.State != "pending" {
			_ = x.app.gate.drain(x.t.Context())
			return *q
		}
		if x.app.runRoomLooks(x.t.Context()); turns {
			x.host.turnEnds()
		}
	}
	x.t.Fatal("the question was never answered")
	return docwriter.LiveAsk{}
}

func TestAHostWithoutRoomsIsLeftAlone(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.host.set(func() { x.host.missing = true })
	x.host.answers = func(string) string { return `{"answer":"From the material."}` }
	before := x.host.doc(t, botMeeting, "meeting")["revs"]
	x.say(2)
	for range 20 {
		x.app.kickRoom(botMeeting)
		x.wait(20 * time.Second)
	}
	if x.host.probes != 1 {
		t.Errorf("asked %d times in seven minutes", x.host.probes)
	}
	if room := x.room(); room.State != "none" || room.Problem != "" || room.Pending {
		t.Fatalf("room = %+v, want none started", room)
	}
	if after := x.host.doc(t, botMeeting, "meeting")["revs"]; !sameValue(before, after) {
		t.Errorf("the apps were told of changes: %v, then %v", before, after)
	}
	x.ask(`{"id":"` + roomAskID + `","question":"What now?","at":5}`)
	if q := x.answered(false); q.Answer != "From the material." || q.Via != "material" {
		t.Errorf("ask = %+v", q)
	}
	x.host.set(func() { x.host.missing = false }) // the host was updated
	for range 40 {
		x.wait(20 * time.Second)
	}
	if room := x.room(); room.State != "ready" {
		t.Errorf("once the host can, room = %+v", room)
	}
}

func TestAHostThatIsNotReadyYetIsAskedAgainSoon(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.host.set(func() { x.host.early = true })
	x.looks()
	if room := x.room(); room.State != "none" {
		t.Fatalf("room = %+v", room)
	}
	x.host.set(func() { x.host.early = false })
	x.wait(time.Minute)
	if room := x.room(); room.State != "ready" {
		t.Errorf("a minute later: %+v", room)
	}
}

func sameValue(a, b any) bool { return slices.Equal(jsonOf(a), jsonOf(b)) }

func TestARoomThatCannotStart(t *testing.T) {
	for problem, again := range map[string]bool{"machine_offline": true, "node_too_old": false, "runtime_unsupported": false} {
		t.Run(problem, func(t *testing.T) {
			x := newRoomTest(t, "notes")
			x.host.set(func() { x.host.problem = problem })
			x.looks()
			if room := x.room(); room.State != "unavailable" || room.Problem != problem {
				t.Fatalf("room = %+v", room)
			}
			x.app.kickRoom(botMeeting)
			x.wait(30 * time.Second)
			if n := len(x.host.calls("ensure")); n != 1 {
				t.Fatalf("asked %d times within a minute", n)
			}
			x.host.set(func() { x.host.problem = "" })
			x.wait(time.Minute)
			if got := x.room().State == "ready"; got != again {
				t.Errorf("tried again: %v, want %v", got, again)
			}
		})
	}
	t.Run("not tried while the role is off", func(t *testing.T) {
		x := newRoomTest(t, "notes")
		x.host.set(func() { x.host.offline = true })
		x.looks()
		x.upload("off", nil)
		x.wait(5 * time.Minute)
		if n := len(x.host.calls("ensure")); n != 1 {
			t.Errorf("asked %d times", n)
		}
		x.host.set(func() { x.host.offline = false })
		x.upload("notes", nil)
		x.wait(time.Second)
		if room := x.room(); room.State != "ready" {
			t.Errorf("turned on again: %+v", room)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		x := newRoomTest(t, "notes")
		x.host.set(func() { x.host.lose = true })
		x.looks()
		if room := x.room(); room.State != "starting" || len(x.host.rooms) != 1 {
			t.Fatalf("room = %+v", room)
		}
		x.restart()
		x.wait(20 * time.Second)
		if room := x.room(); room.State != "ready" || len(x.host.rooms) != 1 {
			t.Errorf("room = %+v", room)
		}
	})
	t.Run("no answer for two minutes", func(t *testing.T) {
		x := newRoomTest(t, "notes")
		for range 7 {
			x.host.set(func() { x.host.lose = true })
			x.wait(20 * time.Second)
		}
		if room := x.room(); room.State != "unavailable" || room.Problem != "start_failed" {
			t.Errorf("room = %+v", room)
		}
	})
}

func TestBatchesTellWhatIsNew(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.say(2)
	x.ready()
	x.looks()
	x.host.turnEnds()
	x.say(1)
	x.wait(time.Minute)
	if n := len(x.told("feed-")); n != 1 {
		t.Fatalf("%d batches within two minutes", n)
	}
	x.wait(time.Minute)
	x.host.turnEnds()
	x.say(1)
	x.wait(31 * time.Minute)
	got := x.told("feed-")
	if len(got) != 3 {
		t.Fatalf("batches = %+v", got)
	}
	for i, want := range []struct {
		lines []int
		lists bool
	}{{[]int{0, 1}, true}, {[]int{2}, false}, {[]int{3}, true}} {
		c := got[i]
		if !slices.Equal(linesIn(c.text), want.lines) || strings.Contains(c.text, "これまでの議題") != want.lists || c.source != "meeting" {
			t.Errorf("batch %d (source %q), want lines %v, lists %v:\n%s", i, c.source, want.lines, want.lists, c.text)
		}
	}
	if !strings.Contains(got[0].text, "これまでの発言") || strings.Contains(got[1].text, "これまでの発言") {
		t.Error("only the first batch is the meeting so far")
	}
}

func TestABatchNobodyCanAccountForIsNotRepeated(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.say(3)
	x.ready()
	x.host.set(func() { x.host.outcome = "lost" })
	x.looks()
	x.say(1)
	for range 12 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	var ids []string
	for _, c := range x.host.calls("send") {
		if !slices.Contains(ids, c.id) {
			ids = append(ids, c.id)
		}
	}
	got := x.told("feed-")
	if len(ids) != 2 || len(got) != 1 || !slices.Equal(linesIn(got[0].text), []int{3}) || !strings.Contains(got[0].text, "それより前の 3 行") {
		t.Fatalf("ids %v, given %+v; want the next lines and that 3 may be missing", ids, got)
	}
}

func TestARoomIsToldItsRoleOnce(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.say(1)
	x.upload("notes", nil)
	for range 6 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	sent := x.host.calls("send")
	if len(sent) != 2 || !strings.HasPrefix(sent[0].id, "role-") || !strings.Contains(sent[0].text, "Role: notes") || sent[0].source != "meeting" ||
		!strings.HasPrefix(sent[1].id, "feed-") {
		t.Fatalf("sent %+v, want the role, then the batch", sent)
	}
	x.ask3xx(http.StatusConflict) // notes answer nothing
}

func (x *roomTest) ask3xx(want int) {
	x.t.Helper()
	if rec := x.post("/ask", `{"id":"`+roomAskID+`","question":"What now?","at":5}`); rec.Code != want {
		x.t.Errorf("ask = %d %s, want %d", rec.Code, rec.Body, want)
	}
}

func TestQuestionsForTheRoom(t *testing.T) {
	t.Run("typed, before the batch", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.ready()
		x.host.set(func() { x.host.busy = true })
		x.say(1)
		x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
		x.app.runRoomLooks(t.Context())
		if q := x.answered(true); q.Answer != "The answer." || q.Via != "room" {
			t.Fatalf("ask = %+v", q)
		}
		sent := x.host.calls("send")
		if len(sent) == 0 || sent[0].text != "Who signs off?" || sent[0].source != "" {
			t.Fatalf("sent %+v, want the owner's words as they are", sent)
		}
		x.wait(20 * time.Second)
		if got := x.told("feed-"); len(got) != 1 || strings.Contains(got[0].text, "The answer.") {
			t.Errorf("after the answer: %+v, want the batch, without what the room said itself", got)
		}
	})
	t.Run("heard", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.say(3)
		x.ready()
		x.ask(`{"id":"` + roomAskID + `","at":14}`)
		if q := x.answered(true); q.Via != "room" || len(q.Heard) == 0 {
			t.Fatalf("ask = %+v", q)
		}
		c := x.told("ask-")[0]
		if c.source != "meeting" || !strings.Contains(c.text, "<persona-context") || !strings.Contains(c.text, "Someone in the room just asked") {
			t.Errorf("a heard question went as %q:\n%s", c.source, c.text)
		}
	})
	t.Run("captions stay out", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.host.answers = func(string) string { return `{"question":"q","answer":"From the material."}` }
		x.say(3)
		x.ready()
		if _, err := x.app.captionAsk(t.Context(), botMeeting, roomAskID, 14); err != nil {
			t.Fatal(err)
		}
		if q := x.answered(true); q.Via != "material" || len(x.told("ask-")) != 0 {
			t.Errorf("ask = %+v, sent %+v", q, x.told("ask-"))
		}
	})
	t.Run("waits for a room that starts", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
		if q := x.answered(true); q.Via != "room" || q.State != "answered" {
			t.Errorf("ask = %+v", q)
		}
	})
	t.Run("turned off while it waits", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.host.answers = func(string) string { t.Error("a model ran"); return `{"answer":"x"}` }
		x.ready()
		x.host.set(func() { x.host.busy = true })
		x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
		x.upload("", nil)
		if q := x.answered(false); q.State != "failed" || q.Error != "room_unavailable" || len(x.host.calls("send")) != 0 {
			t.Errorf("ask = %+v", q)
		}
	})
	t.Run("no room now", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.host.answers = func(string) string { return `{"answer":"From the material."}` }
		x.host.set(func() { x.host.problem = "node_too_old" })
		x.looks()
		x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
		if q := x.answered(false); q.Via != "material" || q.State != "answered" {
			t.Errorf("ask = %+v", q)
		}
	})
}

// A question can wait minutes for the room. It asks how the room is once an interval, not all the time.
func TestAWaitingQuestionAsksAtItsInterval(t *testing.T) {
	const poll = 20 * time.Millisecond
	for name, set := range map[string]struct{ wait, over func(*roomHost) }{
		"busy": {func(h *roomHost) { h.busy = true }, func(h *roomHost) { h.busy = false }},
		"compacted": {func(h *roomHost) { h.compact = &sessionport.RoomCompaction{State: "running", StartedAt: h.now()} },
			func(h *roomHost) { h.compact.State = "done" }},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRoomTest(t, "listener")
			x.ready()
			x.app.askLivePoll = poll
			x.host.set(func() { set.wait(x.host); x.host.probes = 0 })
			began := time.Now()
			x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
			<-time.After(15 * poll)
			var asked int
			x.host.set(func() { asked = x.host.probes })
			if most := int(time.Since(began)/poll) + 1; asked > most {
				t.Errorf("asked %d times, want at most %d", asked, most)
			}
			if n := len(x.host.calls("send")); n != 0 {
				t.Errorf("%d messages went into the room meanwhile", n)
			}
			x.host.set(func() { set.over(x.host) })
			if q := x.answered(false); q.Answer != "The answer." || q.Via != "room" {
				t.Errorf("ask = %+v", q)
			}
		})
	}
	t.Run("taken by another", func(t *testing.T) {
		x := newRoomTest(t, "listener")
		x.ready()
		x.app.askLivePoll = time.Hour // only the release can wake it
		release, _, ok := x.app.takeRoom(botMeeting)
		if !ok {
			t.Fatal("the room is taken")
		}
		x.ask(`{"id":"` + roomAskID + `","question":"Who signs off?","at":5}`)
		<-time.After(5 * poll)
		if n := len(x.host.calls("send")); n != 0 {
			t.Errorf("%d messages went into the taken room", n)
		}
		release()
		if q := x.answered(false); q.Answer != "The answer." || q.Via != "room" {
			t.Errorf("ask = %+v", q)
		}
	})
}

func TestPhotosForTheRoom(t *testing.T) {
	photo := func(x *roomTest, id string) {
		x.t.Helper()
		var raw bytes.Buffer
		if err := jpeg.Encode(&raw, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
			x.t.Fatal(err)
		}
		img := base64.StdEncoding.EncodeToString(raw.Bytes())
		if rec := x.post("/photos", `{"id":"`+id+`","at":3,"caption":"board","mime":"image/jpeg","data":"`+img+`"}`); rec.Code != http.StatusOK {
			x.t.Fatalf("photo = %d %s", rec.Code, rec.Body)
		}
	}
	const first = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	x := newRoomTest(t, "listener")
	x.ready()
	photo(x, first)
	x.host.set(func() { x.host.outcome = "unknown" })
	x.say(1)
	for range 4 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	sent := x.host.calls("send")
	if len(sent) != 2 || sent[0].id != "photo-"+first || sent[0].source != "meeting" || sent[0].images != 1 ||
		!strings.Contains(sent[0].text, "meeting_photo_note") || !strings.HasPrefix(sent[1].id, "feed-") {
		t.Fatalf("sent %+v, want the photo once, then the batch", sent)
	}
	x.upload("off", nil)
	req := httptest.NewRequest(http.MethodDelete, recordingAPIPrefix+"/"+botMeeting+"/photos/1", nil)
	rec := httptest.NewRecorder()
	if x.app.api.ServeHTTP(rec, req); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	x.wait(5 * time.Minute)
	if n := len(x.host.calls("send")); n != 2 {
		t.Fatal("something was sent while Persona does not attend")
	}
	x.upload("listener", nil)
	x.wait(20 * time.Second)
	if got := x.told("photo-withdrawn-"); len(got) != 1 || !strings.Contains(got[0].text, "Photo 1 was withdrawn") {
		t.Errorf("turned on again: %+v, want the withdrawal", got)
	}
	photo(x, roomAskID)
	x.upload("listener", map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339), "complete": true})
	for range 6 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	if got := x.told("photo-" + roomAskID); len(got) != 0 {
		t.Error("a photo went in after the meeting's end")
	}
}

func TestALongMeetingIsCompacted(t *testing.T) {
	long := func(t *testing.T) *roomTest {
		x := newRoomTest(t, "listener")
		x.ready()
		x.sayText(60, strings.Repeat("w", 190), 50) // 50 minutes and more than 10,000 characters
		x.looks()
		x.host.turnEnds()
		return x
	}
	t.Run("once, and nothing goes meanwhile", func(t *testing.T) {
		x := long(t)
		x.wait(20 * time.Second)
		if n := len(x.host.calls("compact")); n != 1 {
			t.Fatalf("asked %d times", n)
		}
		x.say(1)
		x.restart()
		x.wait(3 * time.Minute)
		if len(x.host.calls("compact")) != 1 || len(x.told("feed-")) != 1 {
			t.Fatalf("while it runs: %+v", x.host.calls(""))
		}
		x.host.set(func() { x.host.compact.State = "done" })
		x.wait(20 * time.Second)
		x.host.turnEnds()
		x.wait(20 * time.Minute)
		got := x.told("feed-")
		if len(got) != 2 || !strings.Contains(got[1].text, "これまでの議題") || len(x.host.calls("compact")) != 1 {
			t.Fatalf("after it: %+v, want a batch with the topics and no second compaction", got)
		}
		if ln := x.room().Lean; ln.Compactions != 1 || !ln.CompactStartedAt.IsZero() {
			t.Errorf("kept %+v", ln)
		}
	})
	t.Run("refused", func(t *testing.T) {
		x := long(t)
		x.host.set(func() { x.host.refuse = "refused" })
		for range 90 {
			x.wait(20 * time.Second)
		}
		if n := len(x.host.calls("compact")); n != 3 {
			t.Errorf("asked %d times in half an hour, want 3", n)
		}
	})
	t.Run("cannot", func(t *testing.T) {
		x := long(t)
		x.host.set(func() { x.host.refuse = "unsupported" })
		for range 90 {
			x.say(1)
			x.host.turnEnds()
			x.wait(20 * time.Second)
		}
		if n := len(x.host.calls("compact")); n != 1 {
			t.Errorf("asked %d times", n)
		}
	})
	t.Run("not after the end", func(t *testing.T) {
		x := long(t)
		x.upload("listener", map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339)})
		x.wait(20 * time.Second)
		if n := len(x.host.calls("compact")); n != 0 {
			t.Error("compacted a meeting that ended")
		}
	})
}

func TestCompactionsTheRoomMadeOnItsOwn(t *testing.T) {
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ln, held := compactionSeen(docwriter.RoomLean{Tokens: 90_000}, sessionport.RoomStatusResult{State: "idle", ContextTokens: 20_000}, 7, at)
	if held || !ln.ListsDue || ln.SpanAt != 7 || ln.Tokens != 20_000 {
		t.Errorf("its context fell: %+v", ln)
	}
	asked := docwriter.RoomLean{CompactStartedAt: at.Add(-time.Minute), CompactFed: 3}
	if ln, held = compactionSeen(asked, sessionport.RoomStatusResult{State: "idle"}, 7, at); !held || ln != asked {
		t.Errorf("one just asked for: %+v, held %v", ln, held)
	}
	lost := docwriter.RoomLean{CompactStartedAt: at.Add(-10 * time.Minute), CompactFed: 3}
	if ln, held = compactionSeen(lost, sessionport.RoomStatusResult{State: "idle"}, 7, at); held || !ln.CompactStartedAt.IsZero() || !ln.ListsDue {
		t.Errorf("one never heard of again: %+v, held %v", ln, held)
	}
}

func TestTheEndOfARoom(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.say(1)
	x.ready()
	x.looks()
	x.host.turnEnds()
	x.say(1)
	x.upload("listener", map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339), "complete": true})
	x.looks()
	got := x.told("feed-")
	if len(got) != 2 || !strings.HasSuffix(got[1].id, "-end") || !slices.Equal(linesIn(got[1].text), []int{1}) || !strings.Contains(got[1].text, "会議は終わりました") {
		t.Fatalf("batches = %+v", got)
	}
	x.wait(20 * time.Second)
	if room := x.room(); room.State != "ready" {
		t.Fatalf("the room ended before its last turn: %+v", room)
	}
	x.host.turnEnds()
	x.wait(20 * time.Second)
	if room := x.room(); room.State != "ended" {
		t.Fatalf("room = %+v", room)
	}
	n := len(x.host.calls(""))
	x.restart()
	x.wait(time.Hour)
	if len(x.host.calls("")) != n {
		t.Error("something was asked of an ended room")
	}
	x.ask3xx(http.StatusConflict)
}

func TestARoomNobodyAttendsEndsAtOnce(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.say(1)
	x.ready()
	x.looks()
	x.upload("off", nil)
	x.upload("off", map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339), "complete": true})
	n := len(x.host.calls(""))
	x.looks()
	if room := x.room(); room.State != "ended" || len(x.host.calls("")) != n {
		t.Errorf("room = %+v", room)
	}
}

// What goes into the room goes by what is stored, not by what a look read before.
func TestWhatGoesFirst(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.say(1)
	x.app.askRunning = map[askRunKey]chan struct{}{{recordingID: botMeeting, askID: roomAskID}: make(chan struct{})}
	if _, err := x.app.replaceAsk(t.Context(), botMeeting, docwriter.LiveAsk{ID: roomAskID, State: "pending", Question: "q"}); err != nil {
		t.Fatal(err)
	}
	x.wait(3 * time.Minute)
	if n := len(x.host.calls("send")); n != 0 {
		t.Fatal("a batch went before the question")
	}
	x.app.askRunning = nil // a restart lost it: it is settled, and holds nothing up
	x.wait(20 * time.Second)
	if n := len(x.told("feed-")); n != 1 {
		t.Fatalf("%d batches after it", n)
	}

	x.host.turnEnds()
	state, err := x.app.recordingState(t.Context(), botMeeting)
	if err != nil {
		t.Fatal(err)
	}
	stale := roomMeeting{id: botMeeting, state: state, live: x.host.live(botMeeting), room: *state.Room, now: x.now()}
	x.say(1)
	x.host.set(func() { x.host.outcome = "not_sent" })
	x.app.sendBatch(t.Context(), stale, false)
	x.say(1)
	x.app.sendBatch(t.Context(), stale, false)
	if got := x.told("feed-"); len(got) != 2 || !slices.Equal(linesIn(got[1].text), []int{1}) {
		t.Errorf("batches %+v, want the one on its way", got)
	}
}

// A meeting bot dials a realtime voice call into a room it is given the place of. Anyone in the meeting may speak
// there, so it is not given it.
func TestAMeetingBotIsNotToldWhereTheRoomIs(t *testing.T) {
	x := newRoomTest(t, "participant")
	x.ready()
	got := send(t, x.app.capture.Handler(), http.MethodGet, "/capture/recordings/"+botMeeting+"/snapshot", nil)
	room, _ := got["room"].(map[string]any)
	if room == nil || room["session_id"] != nil || room["machine_id"] != nil {
		t.Errorf("room = %v", got["room"])
	}
}

func TestABatchFitsTheHost(t *testing.T) {
	x := newRoomTest(t, "listener")
	l := docwriter.Live{}
	for i := range 12_000 {
		l.Segments = append(l.Segments, docwriter.LiveSegment{Start: float64(i), End: float64(i), Text: "a"})
	}
	state, err := x.app.recordingState(t.Context(), botMeeting)
	if err != nil {
		t.Fatal(err)
	}
	text := x.app.batchText(roomMeeting{id: botMeeting, state: state, live: l, room: *state.Room}, docwriter.LiveBatch{Upto: len(l.Segments), SoFar: true}, false)
	if len(text) > roomTextMost || !strings.Contains(text, "句没有放进来") {
		t.Errorf("%d bytes", len(text))
	}
}
