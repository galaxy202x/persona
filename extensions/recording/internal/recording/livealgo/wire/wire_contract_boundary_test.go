package wire

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func lwEqual[T any](t *testing.T, got, want T, label string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", label, got, want)
	}
}

func TestLiveWireClosedSetValidators(t *testing.T) {
	topics := map[TopicState]bool{
		TopicDone: true, TopicCurrent: true, TopicOpen: true,
		"": false, "DONE": false, "open ": false, "closed": false,
	}
	for s, want := range topics {
		if got := s.Valid(); got != want {
			t.Errorf("TopicState(%q).Valid() = %v, want %v", s, got, want)
		}
	}
	projects := map[ProjectStatus]bool{
		ProjectActive: true, ProjectPaused: true, ProjectDone: true,
		"": false, "ACTIVE": false, "archived": false, "done ": false,
	}
	for s, want := range projects {
		if got := s.Valid(); got != want {
			t.Errorf("ProjectStatus(%q).Valid() = %v, want %v", s, got, want)
		}
	}
	kinds := map[RecordingKind]bool{
		RecordingNote: true, RecordingMeeting: true, RecordingDay: true,
		"": false, "NOTE": false, "meeting ": false, "voice": false,
	}
	for k, want := range kinds {
		if got := k.Valid(); got != want {
			t.Errorf("RecordingKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
	sources := map[AskSourceKind]bool{
		AskSourceRecording: true, AskSourceProject: true,
		"": false, "recording": false, "RECORDINGS": false, "projects ": false,
	}
	for k, want := range sources {
		if got := k.Valid(); got != want {
			t.Errorf("AskSourceKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
	rooms := map[RoomState]bool{
		RoomNone: true, RoomStarting: true, RoomReady: true,
		RoomUnavailable: true, RoomEnded: true, RoomDeleted: true,
		"": false, "READY": false, "live": false, "ready ": false,
	}
	for s, want := range rooms {
		if got := s.Valid(); got != want {
			t.Errorf("RoomState(%q).Valid() = %v, want %v", s, got, want)
		}
	}
}

func TestLiveWireTitleSourceSettled(t *testing.T) {
	cases := map[TitleSource]bool{
		TitleSourceUnset:   false,
		TitleSourceLive:    false,
		TitleSourceSummary: true,
		TitleSourceMinutes: true,
		"summary ":         false,
		"SUMMARY":          false,
		"unknown":          false,
	}
	for s, want := range cases {
		if got := s.Settled(); got != want {
			t.Errorf("TitleSource(%q).Settled() = %v, want %v", s, got, want)
		}
	}
}

func TestLiveWireJSONRoundTrip(t *testing.T) {
	when := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := 12.5
	values := []struct {
		name  string
		value any
	}{
		{"Segment", Segment{Start: 0, End: 1.5, Text: "hello 世界", Source: "hub"}},
		{"TopicNilAt", Topic{Title: "T", State: TopicCurrent, At: nil, Note: "n"}},
		{"TopicAt", Topic{Title: "T", State: TopicDone, At: &at, Note: "n"}},
		{"HighlightSaid", HighlightSaid{Text: "h", SaidAt: "10:30", Malformed: true}},
		{"Highlight", Highlight{Text: "h", At: 1, End: 2}},
		{"Photo", Photo{N: 1, At: 2, Caption: "c", Text: "t", Note: "n"}},
		{"Calendar", Calendar{Title: "C", Attendees: []string{"Ann", "Bo"}, Location: "R"}},
		{"MinutesPoint", MinutesPoint{Text: "p", Who: "Ann"}},
		{"MinutesItem", MinutesItem{Text: "i"}},
		{"MinutesAction", MinutesAction{Who: "Ann", What: "w", By: "b", DueDate: "2026-05-07", TodoID: TodoID("t1")}},
		{"Minutes", Minutes{Title: "T", When: "W", Attendees: []string{"Ann"},
			Points: []MinutesPoint{{Text: "p"}}, Decisions: []MinutesItem{{Text: "d"}},
			Actions: []MinutesAction{{What: "a"}}, Open: []MinutesItem{{Text: "o"}}}},
		{"EarlierProject", EarlierProject{Slug: ProjectSlug("proj"), Name: "P", Status: ProjectActive}},
		{"EarlierMeeting", EarlierMeeting{ID: MeetingID("m1"), Name: "M", When: "W", Start: when, End: when.Add(time.Hour),
			Minutes: Minutes{Title: "T"}, Projects: []EarlierProject{{Slug: "p", Status: ProjectPaused}}}},
		{"TitleDueInput", TitleDueInput{Complete: true, Trimmed: true, Kind: RecordingDay, Renamed: "R",
			Title: "T", CalendarTitle: "C", AITitleFrom: TitleSourceSummary, Chars: 10, LiveTitles: 2,
			LiveTitleChars: 20, Updated: when, LiveTitleAt: when.Add(time.Minute)}},
		{"AskSource", AskSource{Kind: AskSourceRecording, ID: AskSourceID("r1"), Name: "N", When: "W", Start: when, End: when.Add(time.Hour)}},
		{"ExplainerCandidate", ExplainerCandidate{Term: "T", NormKey: "t", At: 1.5, Clock: "10:00", Explanation: "E"}},
		{"ExplainerRef", ExplainerRef{ID: ExplanationID("e1"), Term: "T", At: 1.5, Clock: "10:00", Explanation: "E"}},
		{"PrivateAskTurn", PrivateAskTurn{Question: "Q", Answer: "A", RefTerm: "T"}},
		{"FeedAsk", FeedAsk{ID: AskID("a1"), State: AskAnswered, Answer: "A", Fed: true}},
		{"FeedBatch", FeedBatch{Upto: 3, Lines: []Segment{{Start: 0, End: 1, Text: "x"}}, LeftOut: 2,
			Answers: []FeedAsk{{ID: "a1", State: AskAnswered, Answer: "A"}}, Asks: map[AskID]bool{"a1": true, "a2": false},
			SoFar: true, End: true}},
		{"TranscriptSegment", TranscriptSegment{Start: 0, End: 2, Text: "t", N: 1, Source: "hub", Echo: true,
			Speaker: SpeakerID("s2"), SpeakerUnsure: true}},
		{"FinalWindow", FinalWindow{From: 0, To: 60, Kept: true, Exact: true, Separated: true,
			Sentences: []TranscriptSegment{{Start: 0, End: 1, Text: "x", Speaker: "s1"}}}},
		{"LiveLine", LiveLine{N: 1, Start: 0, End: 1, Text: "t", Source: "device"}},
		{"MeetingEndInput", MeetingEndInput{Trimmed: true, EndedAtSet: true, Complete: true, LiveEndedAt: when, Updated: when}},
		{"MeetingRunningInput", MeetingRunningInput{Trimmed: true, EndedAtSet: true, Updated: when, RoomPresent: true, RoomState: RoomReady}},
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			first, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			decoded := reflect.New(reflect.TypeOf(tc.value)).Interface()
			if err := json.Unmarshal(first, decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", first, err)
			}
			second, err := json.Marshal(decoded)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}
			if !bytes.Equal(first, second) {
				t.Fatalf("round trip changed JSON:\n first %s\nsecond %s", first, second)
			}
		})
	}

	// A present pointer and a nil pointer stay distinct across JSON.
	rawNil, err := json.Marshal(Topic{Title: "T", At: nil})
	if err != nil {
		t.Fatal(err)
	}
	rawAt, err := json.Marshal(Topic{Title: "T", At: &at})
	if err != nil {
		t.Fatal(err)
	}
	var backNil, backAt Topic
	if err := json.Unmarshal(rawNil, &backNil); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawAt, &backAt); err != nil {
		t.Fatal(err)
	}
	if backNil.At != nil || backAt.At == nil || *backAt.At != at {
		t.Errorf("topic At pointer round trip wrong: %#v / %#v", backNil.At, backAt.At)
	}

	// The feed's ask id map keeps named keys and both values.
	var batch FeedBatch
	if err := json.Unmarshal([]byte(`{"Upto":2,"Asks":{"a1":true,"a2":false},"Lines":null,"Answers":[]}`), &batch); err != nil {
		t.Fatal(err)
	}
	if !batch.Asks[AskID("a1")] || batch.Asks[AskID("a2")] || len(batch.Asks) != 2 {
		t.Errorf("asks map decoded wrong: %#v", batch.Asks)
	}
	if batch.Lines != nil || batch.Answers == nil || len(batch.Answers) != 0 {
		t.Errorf("nil/empty slice distinction lost: %#v / %#v", batch.Lines, batch.Answers)
	}
}

func TestLiveWireJSONBoundaryValues(t *testing.T) {
	// Multi-byte UTF-8 and control characters survive intact.
	text := "会议纪要 café 📝 \x00 \r\n\t\"\\"
	var line LiveLine
	raw, err := json.Marshal(LiveLine{N: 1, Start: 0.5, End: 1.5, Text: text, Source: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatal(err)
	}
	if line.Text != text || line.Start != 0.5 || line.End != 1.5 {
		t.Errorf("line round trip lost data: %+v", line)
	}

	// Unknown enum words survive decoding unchanged and stay invalid.
	var input TitleDueInput
	if err := json.Unmarshal([]byte(`{"Kind":"voice","AITitleFrom":"manual","Extra":1}`), &input); err != nil {
		t.Fatal(err)
	}
	if input.Kind.Valid() || input.AITitleFrom.Settled() {
		t.Errorf("unknown enums must stay invalid/unsettled: %q %q", input.Kind, input.AITitleFrom)
	}

	var meeting EarlierMeeting
	if err := json.Unmarshal([]byte(`{"ID":"m1","Projects":[{"Slug":"p","Status":"archived"}]}`), &meeting); err != nil {
		t.Fatal(err)
	}
	if meeting.ID != "m1" || len(meeting.Projects) != 1 || meeting.Projects[0].Status.Valid() {
		t.Errorf("unknown project status should decode but not validate: %+v", meeting)
	}
	if meeting.Minutes.Attendees != nil || meeting.Projects[0].Name != "" || !meeting.Start.IsZero() {
		t.Errorf("missing fields should decode to zero values: %+v", meeting)
	}

	// Invalid JSON types and truncated documents fail closed.
	bad := []struct {
		in  string
		out any
	}{
		{`{"N":"one"}`, new(LiveLine)},
		{`{"Start":"soon"}`, new(Segment)},
		{`{"At":"noon"}`, new(Topic)},
		{`{"Asks":["a1"]}`, new(FeedBatch)},
		{`{"Attendees":"Ann"}`, new(Calendar)},
		{`{"Start":`, new(TranscriptSegment)},
		{`not json`, new(FeedBatch)},
		{`{"Upto":1} extra`, new(FeedBatch)},
	}
	for _, tc := range bad {
		if err := json.Unmarshal([]byte(tc.in), tc.out); err == nil {
			t.Errorf("Unmarshal(%s) into %T succeeded, want error", tc.in, tc.out)
		}
	}

	// nil and empty slices marshal distinctly.
	rawNil, err := json.Marshal(FeedBatch{Lines: nil})
	if err != nil {
		t.Fatal(err)
	}
	rawEmpty, err := json.Marshal(FeedBatch{Lines: []Segment{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNil), `"Lines":null`) || !strings.Contains(string(rawEmpty), `"Lines":[]`) {
		t.Errorf("nil/empty marshal wrong: %s / %s", rawNil, rawEmpty)
	}

	// A large slice survives without truncation or reordering.
	big := make([]Segment, 2000)
	for i := range big {
		big[i] = Segment{Start: float64(i), End: float64(i) + 0.5, Text: "line", Source: "hub"}
	}
	raw, err = json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []Segment
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	lwEqual(t, decoded, big, "large segment slice")
}

func TestLiveWireConcurrentCodecRace(t *testing.T) {
	batch := FeedBatch{
		Upto:    3,
		Lines:   []Segment{{Start: 0, End: 1, Text: "并发", Source: "hub"}},
		LeftOut: 1,
		Answers: []FeedAsk{{ID: "a1", State: AskAnswered, Answer: "A"}},
		Asks:    map[AskID]bool{"a1": true},
		SoFar:   true,
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}

	var once sync.Once
	start := make(chan struct{})
	release := func() { once.Do(func() { close(start) }) }
	t.Cleanup(release)

	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for n := 0; n < 20; n++ {
				out, err := json.Marshal(batch)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(out, encoded) {
					errs <- errLWMismatch("marshal changed")
					return
				}
				var back FeedBatch
				if err := json.Unmarshal(encoded, &back); err != nil {
					errs <- err
					return
				}
				if !reflect.DeepEqual(back, batch) {
					errs <- errLWMismatch("decode changed")
					return
				}
			}
		}()
	}
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

type errLWMismatch string

func (e errLWMismatch) Error() string { return string(e) }
