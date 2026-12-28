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

func mwEqual[T any](t *testing.T, got, want T, label string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", label, got, want)
	}
}

func TestMinutesWireClosedSetValidators(t *testing.T) {
	statuses := map[DebateStatus]bool{
		DebateOpen:    true,
		DebateSettled: true,
		"":            false,
		"OPEN":        false,
		"settled ":    false,
		" open":       false,
		"undecided":   false,
		"settled\n":   false,
		"closed":      false,
	}
	for s, want := range statuses {
		if got := s.Valid(); got != want {
			t.Errorf("DebateStatus(%q).Valid() = %v, want %v", s, got, want)
		}
	}
	kinds := map[ArtifactKind]bool{
		ArtifactDoc:   true,
		ArtifactImage: true,
		ArtifactFile:  true,
		ArtifactLink:  true,
		"":            false,
		"DOC":         false,
		"doc ":        false,
		"photo":       false,
		"link/image":  false,
	}
	for k, want := range kinds {
		if got := k.Valid(); got != want {
			t.Errorf("ArtifactKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
}

func TestMinutesWireJSONRoundTrip(t *testing.T) {
	when := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	decision := 2
	values := []struct {
		name  string
		value any
	}{
		{"Line", Line{N: 1, Photo: 2, Artifact: 3, At: 1.5, End: 2.5, Text: "hello 世界", Speaker: "s2", Unsure: true, Persona: true, UnreliableTiming: true}},
		{"Citation", Citation{Line: 1, Photo: 2, Artifact: 3}},
		{"Point", Point{Text: "p", Citation: Citation{Line: 4}, Who: "Ann"}},
		{"Item", Item{Text: "d", Citation: Citation{Photo: 1}}},
		{"Action", Action{Who: "Ann", What: "ship", By: "Fri", DueDate: "2026-04-06", Citation: Citation{Artifact: 2}}},
		{"Topic", Topic{Title: "T", Group: "G", Icon: "design",
			Points: []Point{{Text: "p", Citation: Citation{Line: 1}}}, Decisions: []Item{{Text: "d", Citation: Citation{Line: 2}}}}},
		{"Conclusion", Conclusion{Text: "c", Citation: Citation{Line: 1}}},
		{"DebateAlso", DebateAlso{Line: 2, Holder: "S2"}},
		{"DebatePosition", DebatePosition{Stance: "keep", Line: 1, Who: "Ann", Holder: "S1", Also: []DebateAlso{{Line: 2}}}},
		{"DebateOutcome", DebateOutcome{Text: "decided", Line: 3}},
		{"DebateOpen", Debate{Question: "Q?", Topic: "T", Status: DebateOpen, Positions: []DebatePosition{{Stance: "a", Line: 1}}}},
		{"DebateSettled", Debate{Question: "Q?", Status: DebateSettled,
			Positions: []DebatePosition{{Stance: "a", Line: 1}}, Outcome: &DebateOutcome{Text: "done", Line: 2}}},
		{"Answer", Answer{Title: "T", Where: "R", Attendees: []string{"Ann", "Bo"}, Headline: "H",
			Conclusions: []Conclusion{{Text: "c", Citation: Citation{Line: 1}}},
			Topics:      []Topic{{Title: "T", Points: []Point{{Text: "p", Citation: Citation{Line: 1}}}}},
			Points:      []Point{{Text: "p", Citation: Citation{Line: 1}}},
			Decisions:   []Item{{Text: "d", Citation: Citation{Line: 1}}},
			Actions:     []Action{{What: "a", Citation: Citation{Line: 1}}},
			Open:        []Item{{Text: "o", Citation: Citation{Line: 1}}},
			Debates:     []Debate{{Question: "Q", Status: DebateOpen}}}},
		{"Part", Part{Lines: []Line{{N: 1, At: 0}}, Answer: Answer{Title: "P"}}},
		{"Gap", Gap{From: 1, To: 2, Items: 3}},
		{"PlacedPoint", PlacedPoint{Text: "p", At: 2, Photo: 1, Artifact: 2, Who: "Ann", Topic: 0, Strong: []string{"p"}}},
		{"PlacedItem", PlacedItem{Text: "d", At: 3, Photo: 1, Artifact: 2, Topic: 1, Strong: []string{"d"}}},
		{"CardBullet", CardBullet{Text: "b", Strong: []string{"b"}, At: 4, Photo: 1, Artifact: 2, Who: "Ann", Decision: true}},
		{"CardTopic", CardTopic{Title: "T", Icon: "design", Bullets: []CardBullet{{Text: "b", At: 1}}}},
		{"CardGroup", CardGroup{Title: "G", Topics: []CardTopic{{Title: "T"}}}},
		{"CardConclusion", CardConclusion{Text: "c", Strong: []string{"c"}, At: 1, Photo: 1, Artifact: 2}},
		{"Overview", Overview{Headline: "H", Conclusions: []CardConclusion{{Text: "c", At: 1}},
			Groups: []CardGroup{{Title: "G", Topics: []CardTopic{{Title: "T", Bullets: []CardBullet{{Text: "b"}}}}}}}},
		{"TopicDraft", TopicDraft{Topic: CardTopic{Title: "T"}, Group: "G"}},
		{"SpeakerID", SpeakerID("s2")},
		{"Span", Span{1.5, 2.5}},
		{"StoredAlso", StoredAlso{At: 1, Span: &Span{1, 2}, Est: true, Over: map[SpeakerID]float64{"s1": 0.5}, SaidBy: "s1", Speaker: "s1", SpeakerUnsure: true}},
		{"StoredPosition", StoredPosition{Stance: "s", At: 1, Span: &Span{1, 2}, Est: true,
			Over: map[SpeakerID]float64{"s1": 1}, SaidBy: "s1", Speaker: "s2", SpeakerUnsure: true,
			Also: []StoredAlso{{At: 2}}, Who: "Ann"}},
		{"StoredOutcome", StoredOutcome{Text: "o", At: 2, Decision: &decision}},
		{"StoredDebate", StoredDebate{Question: "Q", Topic: "T", Status: DebateSettled, At: 1,
			Positions: []StoredPosition{{Stance: "a", At: 1}}, Outcome: &StoredOutcome{Text: "o", At: 2, Decision: &decision}}},
		{"MergeNote", MergeNote{Line: 1, Photo: 2, Artifact: 3, Text: "t", Who: "w", By: "b", DueDate: "d", Topic: "tp", Speaker: "S1"}},
		{"MergePart", MergePart{Part: 1, From: "09:00", To: "09:10", Where: "R", Attendees: []string{"Ann"},
			Points: []MergeNote{{Text: "p"}}, Decisions: []MergeNote{{Text: "d"}}, Actions: []MergeNote{{Text: "a"}},
			Open: []MergeNote{{Text: "o"}}, Debates: []MergeDebate{{Question: "Q"}}}},
		{"BuiltPoint", BuiltPoint{Text: "p", At: 1, Photo: 2, Artifact: 3, Who: "Ann"}},
		{"BuiltItem", BuiltItem{Text: "o", At: 1, Photo: 2, Artifact: 3}},
		{"BuiltAction", BuiltAction{ID: ActionID("a1"), Who: "Ann", What: "w", By: "b", DueDate: "d", At: 1, Photo: 2, Artifact: 3}},
		{"ReferenceSource", ReferenceSource{N: 1, Kind: ArtifactDoc, Title: "t", URL: "https://e/x", Sharer: "Ann", At: 1, HasImage: true, UnreadableReason: "r"}},
		{"MinutesReference", MinutesReference{N: 1, Kind: ArtifactLink, Title: "t", URL: "https://e/x", Sharer: "Ann", At: 1, Cited: true, HasImage: true, UnreadableReason: "r"}},
		{"Minutes", Minutes{Title: "T", When: "W", Where: "R", Attendees: []string{"Ann"},
			Points: []BuiltPoint{{Text: "p", At: 1}}, Decisions: []BuiltPoint{{Text: "d", At: 2}},
			Actions: []BuiltAction{{ID: "a1", What: "w", At: 3}}, Open: []BuiltItem{{Text: "o", At: 4}},
			Overview:   &Overview{Headline: "H", Groups: []CardGroup{{Topics: []CardTopic{{Title: "T"}}}}},
			Debates:    []StoredDebate{{Question: "Q", Status: DebateOpen}},
			References: []MinutesReference{{N: 1, Kind: ArtifactDoc, Title: "t"}},
			Partial:    true, MaterialsTruncated: true, Language: "en", Markdown: "# md",
			Start: when, End: when.Add(time.Hour), ModelTitle: "MT"}},
		{"BuildInput", BuildInput{Answer: Answer{Title: "T"}, Read: []Line{{N: 1, At: 0}},
			Language: "en", Numbered: true, RecordingTitle: "R", CalendarTitle: "C", UntitledTitle: "U",
			ModelTitle: "M", When: "W", Start: when, End: when.Add(time.Hour), Day: "2026-04-05",
			CalendarLocation: "Room", People: []string{"Ann"}, Joined: true, CalendarAttendees: []string{"Bo"},
			StoreSpan: true}},
		{"MergeDebateAlso", MergeDebateAlso{Line: 2, Speaker: "S2", Holder: "S1"}},
		{"MergeDebatePosition", MergeDebatePosition{Line: 1, Stance: "s", Who: "Ann", Speaker: "S1", Holder: "S2", Also: []MergeDebateAlso{{Line: 2}}}},
		{"MergeDebate", MergeDebate{Question: "Q", Topic: "T", Settled: true, Positions: []MergeDebatePosition{{Line: 1}}, OutcomeText: "o", OutcomeLine: 2}},
		{"NotedCitation", NotedCitation{Line: 1, Photo: 2, Artifact: 3}},
		{"NotedAlso", NotedAlso{Line: 2}},
		{"NotedPosition", NotedPosition{Line: 1, Also: []NotedAlso{{Line: 2}}}},
		{"NotedDebate", NotedDebate{Positions: []NotedPosition{{Line: 1}}, OutcomeLine: 2}},
		{"NotedPart", NotedPart{Points: []NotedCitation{{Line: 1}}, Decisions: []NotedCitation{{Photo: 2}},
			Actions: []NotedCitation{{Artifact: 3}}, Open: []NotedCitation{{Line: 4}}, Debates: []NotedDebate{{OutcomeLine: 5}}}},
		{"CalendarItem", CalendarItem{At: when, EndAt: when.Add(time.Hour), Title: "E"}},
		{"CalendarWindow", CalendarWindow{Start: when, From: when.Add(-time.Minute), To: when.Add(time.Hour)}},
		{"PeopleInput", PeopleInput{CaptureParticipants: []string{"Ann"}, HasCalendar: true, CalendarAttendees: []string{"Bo"}}},
		{"TodoAction", TodoAction{Who: "Ann", What: "w", TodoID: TodoID("t1")}},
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

	// Embedded Citation fields flatten onto the item object.
	raw, err := json.Marshal(Point{Text: "p", Citation: Citation{Line: 3, Photo: 4, Artifact: 5}, Who: "Ann"})
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Text", "Line", "Photo", "Artifact", "Who"} {
		if _, ok := obj[key]; !ok {
			t.Errorf("flat JSON missing %q: %s", key, raw)
		}
	}
	if _, ok := obj["Citation"]; ok {
		t.Errorf("embedded Citation must not nest: %s", raw)
	}

	// A nil Outcome and a present Outcome stay distinct.
	var debate Debate
	if err := json.Unmarshal([]byte(`{"Question":"Q","Status":"open","Positions":null,"Outcome":null}`), &debate); err != nil {
		t.Fatal(err)
	}
	if debate.Outcome != nil || debate.Positions != nil {
		t.Errorf("null fields should decode nil: %+v", debate)
	}
	if err := json.Unmarshal([]byte(`{"Question":"Q","Status":"settled","Outcome":{"Text":"done","Line":2}}`), &debate); err != nil {
		t.Fatal(err)
	}
	if debate.Outcome == nil || debate.Outcome.Text != "done" || debate.Outcome.Line != 2 {
		t.Errorf("outcome decoded wrong: %+v", debate.Outcome)
	}
}

func TestMinutesWireJSONBoundaryValues(t *testing.T) {
	// Multi-byte UTF-8 and control characters survive intact.
	text := "标题 café 📝 \x00 \r\n\t\"\\"
	var line Line
	raw, err := json.Marshal(Line{N: 1, At: 1.25, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatal(err)
	}
	if line.Text != text || line.At != 1.25 {
		t.Errorf("text/float round trip lost data: %q %v", line.Text, line.At)
	}

	// Unknown enum words decode unchanged and stay invalid; unknown fields ignored.
	var answer Answer
	in := `{"Title":"T","ExtraField":{"nested":true},"Debates":[{"Question":"Q","Status":"settled-ish","Outcome":null}],"Topics":[{"Title":"T","Points":[{"Text":"p","Line":1,"Who":"Ann"}]}]}`
	if err := json.Unmarshal([]byte(in), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Title != "T" || len(answer.Debates) != 1 || answer.Debates[0].Status.Valid() {
		t.Errorf("unknown status should decode but not validate: %+v", answer)
	}
	if len(answer.Topics) != 1 || len(answer.Topics[0].Points) != 1 || answer.Topics[0].Points[0].Line != 1 {
		t.Errorf("nested flat citation decode wrong: %+v", answer.Topics)
	}

	// Missing fields decode to zero values rather than failing.
	var action Action
	if err := json.Unmarshal([]byte(`{"What":"ship"}`), &action); err != nil {
		t.Fatal(err)
	}
	if action.What != "ship" || action.Who != "" || action.Citation != (Citation{}) {
		t.Errorf("missing fields decoded wrong: %+v", action)
	}

	// Invalid JSON types and truncated documents fail closed.
	bad := []struct {
		in  string
		out any
	}{
		{`{"Line":"one"}`, new(Citation)},
		{`{"At":"soon"}`, new(Line)},
		{`{"Points":{"Text":"p"}}`, new(Topic)},
		{`{"Attendees":"Ann"}`, new(Answer)},
		{`{"Question":"Q","Outcome":"done"}`, new(Debate)},
		{`{"Groups":`, new(Overview)},
		{`not json`, new(Minutes)},
		{`{"Title":"T"} extra`, new(Minutes)},
	}
	for _, tc := range bad {
		if err := json.Unmarshal([]byte(tc.in), tc.out); err == nil {
			t.Errorf("Unmarshal(%s) into %T succeeded, want error", tc.in, tc.out)
		}
	}

	// nil and empty slices marshal distinctly and round-trip faithfully.
	rawNil, err := json.Marshal(Answer{Attendees: nil})
	if err != nil {
		t.Fatal(err)
	}
	rawEmpty, err := json.Marshal(Answer{Attendees: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNil), `"Attendees":null`) {
		t.Errorf("nil slice should marshal null: %s", rawNil)
	}
	if !strings.Contains(string(rawEmpty), `"Attendees":[]`) {
		t.Errorf("empty slice should marshal []: %s", rawEmpty)
	}
	var backNil, backEmpty Answer
	if err := json.Unmarshal(rawNil, &backNil); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawEmpty, &backEmpty); err != nil {
		t.Fatal(err)
	}
	if backNil.Attendees != nil || backEmpty.Attendees == nil || len(backEmpty.Attendees) != 0 {
		t.Errorf("nil/empty decode wrong: %#v / %#v", backNil.Attendees, backEmpty.Attendees)
	}

	// A large slice survives without truncation or reordering.
	big := make([]Line, 2000)
	for i := range big {
		big[i] = Line{N: i, At: float64(i) * 0.5, Text: "line"}
	}
	raw, err = json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []Line
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	mwEqual(t, decoded, big, "large line slice")
}

func TestMinutesWireConcurrentCodecRace(t *testing.T) {
	answer := Answer{
		Title: "并发", Attendees: []string{"Ann", "Bo"},
		Topics: []Topic{{Title: "T", Points: []Point{{Text: "p", Citation: Citation{Line: 1}}}}},
		Debates: []Debate{{Question: "Q?", Status: DebateSettled,
			Positions: []DebatePosition{{Stance: "a", Line: 1}}, Outcome: &DebateOutcome{Text: "done", Line: 2}}},
	}
	encoded, err := json.Marshal(answer)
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
				out, err := json.Marshal(answer)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(out, encoded) {
					errs <- errMWMismatch("marshal changed")
					return
				}
				var back Answer
				if err := json.Unmarshal(encoded, &back); err != nil {
					errs <- err
					return
				}
				if !reflect.DeepEqual(back, answer) {
					errs <- errMWMismatch("decode changed")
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

type errMWMismatch string

func (e errMWMismatch) Error() string { return string(e) }
