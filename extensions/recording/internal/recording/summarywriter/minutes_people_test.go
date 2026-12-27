package summarywriter_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

func seedMeetingDoc(t *testing.T, st *fakeStore, doc map[string]any) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.domains[testRecID].parts[kbdoc.DocMeeting] = mustJSON(t, doc)
}

type writtenMinutes struct {
	Attendees []string `json:"attendees"`
	Points    []struct {
		Text string  `json:"text"`
		At   float64 `json:"at"`
		Who  string  `json:"who"`
	} `json:"points"`
	Actions []struct {
		Who string `json:"who"`
	} `json:"actions"`
	Markdown string `json:"markdown"`
}

func readWritten(t *testing.T, st *fakeStore) (doc writtenMinutes) {
	t.Helper()
	if err := json.Unmarshal(st.partBytes(testRecID, kbdoc.DocMinutes), &doc); err != nil {
		t.Fatalf("no minutes: %v", err)
	}
	return doc
}

// Who attended is who the meeting platform says joined, when it says: not the invitation's rooms and people who never
// came, nor somebody the model only heard named. The model is told the same people. Without that list the calendar's
// and those the transcript names are used.
func TestMinutesNameWhoJoined(t *testing.T) {
	for name, tc := range map[string]struct {
		capture    map[string]any
		told, none string
		attendees  []string
	}{
		"the platform says": {map[string]any{"kind": "lark", "participants": []string{"Ada", "Dana"}},
			"实际参会的人（会议记录）：Ada、Dana\n", "日历上的参会人", []string{"Ada", "Dana"}},
		"it does not say": {map[string]any{"kind": "lark"},
			"日历上的参会人：Ada、Room 4F-12、Cy\n", "实际参会的人", []string{"Ada", "Room 4F-12", "Cy", "Bo"}},
		"no bot": {nil, "日历上的参会人：Ada、Room 4F-12、Cy\n", "实际参会的人", []string{"Ada", "Room 4F-12", "Cy", "Bo"}},
	} {
		st, model := newFakeStore(), newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
		seedMeeting(t, st, testRecID, func(m map[string]any) {
			m["calendar"] = map[string]any{"title": "发布评审", "attendees": []string{"Ada", "Room 4F-12", "Cy"}}
		})
		if tc.capture != nil {
			seedMeetingDoc(t, st, map[string]any{"capture": tc.capture})
		}
		if n, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 1); err != nil || n != 1 {
			t.Fatalf("%s: WriteMinutes = %d, %v", name, n, err)
		}
		if user := model.Calls()[0].User; !strings.Contains(user, tc.told) || strings.Contains(user, tc.none) {
			t.Errorf("%s: the model was told:\n%s", name, user)
		}
		doc := readWritten(t, st)
		if !slices.Equal(doc.Attendees, tc.attendees) {
			t.Errorf("%s: attendees %q, want %q", name, doc.Attendees, tc.attendees)
		}
		if len(doc.Actions) != 1 || doc.Actions[0].Who != "Bo" { // still named from the transcript
			t.Errorf("%s: actions %+v", name, doc.Actions)
		}
	}
}

// personaMeeting is a meeting in which Persona answered at second 12. The microphone heard that too, as line 2.
func personaMeeting(t *testing.T, st *fakeStore, device string) {
	t.Helper()
	seedMeeting(t, st, testRecID, func(m map[string]any) { m["device"], m["language"] = device, "en-US" })
	hub := map[string]any{"rev": 1, "pass": "final", "timing": "exact", "segments": []map[string]any{
		{"start": 2, "end": 9, "text": "Ada: Persona, when does the rollout start?", "source": "hub"},
		{"start": 12.2, "end": 17.8, "text": "the roll out is friday at two", "source": "hub", "echo": true},
		{"start": 22, "end": 28, "text": "Ada: Great, keep Friday.", "source": "hub"},
	}}
	seedMeetingDoc(t, st, map[string]any{"transcription": map[string]any{"mode": "hub", "state": "final",
		"timeline": map[string]any{"speaking": []map[string]any{
			{"start": 12, "end": 18, "text": "The rollout is on\nFriday at 2 PM."}, {"start": 30, "end": 31, "text": "  "}}}}})
	st.mu.Lock()
	st.aux = map[string][]byte{testRecID + "/hub_segments.json": mustJSON(t, hub)}
	st.domains[testRecID].parts[kbdoc.DocSegments] = []byte("[]")
	st.mu.Unlock()
}

// What Persona said is in the minutes as its own words, at its time and marked as Persona's; what the microphone heard
// of it is not. Persona is no attendee.
func TestMinutesHaveWhatPersonaSaid(t *testing.T) {
	const answer = `{"title":"Rollout","attendees":["Ada","Persona"],"points":[
		{"text":"Ada asked when the rollout starts.","line":1,"who":"Ada"},
		{"text":"The rollout is on Friday at 2 PM.","line":4,"who":"Persona"},
		{"text":"Friday was confirmed.","line":4}]}`
	for _, device := range []string{"phone", "lark"} {
		st, model := newFakeStore(), newFakeModel()
		model.setResponse(sw.PurposeMeetingMinutes, answer)
		personaMeeting(t, st, device)
		if n, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 1); err != nil || n != 1 {
			t.Fatalf("%s: WriteMinutes = %d, %v", device, n, err)
		}
		call := model.Calls()[0]
		if !strings.Contains(call.System, "〔Persona〕") {
			t.Errorf("%s: the model is not told what the mark means", device)
		}
		_, transcript, _ := strings.Cut(call.User, "Transcript:\n")
		want := "[1] 14:00:02 Ada: Persona, when does the rollout start?\n" +
			"[4] 14:00:12 〔Persona〕 The rollout is on Friday at 2 PM.\n" +
			"[3] 14:00:22 Ada: Great, keep Friday."
		if transcript != want {
			t.Errorf("%s: the model read:\n%s\nwant:\n%s", device, transcript, want)
		}
		doc := readWritten(t, st)
		if len(doc.Points) != 3 || doc.Points[1].Who != "Persona" || doc.Points[2].Who != "Persona" || doc.Points[1].At != 12 {
			t.Errorf("%s: points %+v", device, doc.Points)
		}
		if !slices.Equal(doc.Attendees, []string{"Ada"}) || !strings.Contains(doc.Markdown, "(Persona)") {
			t.Errorf("%s: attendees %q in\n%s", device, doc.Attendees, doc.Markdown)
		}
	}
}

// A meeting in which Persona said nothing is asked for as before.
func TestMinutesWithoutPersonaDoNotMentionIt(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	seedMeeting(t, st, testRecID, nil)
	if n, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("WriteMinutes = %d, %v", n, err)
	}
	if call := model.Calls()[0]; strings.Contains(call.System+call.User, "〔Persona〕") {
		t.Errorf("the model was told of Persona:\n%s\n%s", call.System, call.User)
	}
}

// In a long meeting the merging call reads whose words they are too.
func TestTheMergeReadsWhatPersonaSaid(t *testing.T) {
	st, model := newFakeStore(), &tailModel{stop: func(part int, _ []string) string {
		return map[int]string{1: "40", 2: "121"}[part] // Persona's line comes after the 120 of the transcript
	}}
	seedLines(t, st, 120, 40)
	seedMeetingDoc(t, st, map[string]any{"transcription": map[string]any{"mode": "device",
		"timeline": map[string]any{"speaking": []map[string]any{{"start": 1185, "end": 1188, "text": "All checks are green."}}}}})
	if n, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 1); err != nil || n != 1 || len(model.users) != 3 {
		t.Fatalf("WriteMinutes = %d, %v after %d calls", n, err, len(model.users))
	}
	if !strings.Contains(model.users[2], "- [121] 〔Persona〕") || !strings.Contains(model.systems[2], "〔Persona〕") {
		t.Fatalf("the merging call read:\n%s", model.users[2])
	}
}
