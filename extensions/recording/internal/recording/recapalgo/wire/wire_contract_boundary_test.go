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

func rwEqual[T any](t *testing.T, got, want T, label string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", label, got, want)
	}
}

func TestRecapWireClosedSetValidators(t *testing.T) {
	entryCases := map[EntryKind]bool{
		EntryMeeting: true,
		EntryOutside: true,
		"":           false,
		"MEETING":    false,
		" meeting":   false,
		"meeting ":   false,
		"call":       false,
		"外部":         false,
	}
	for k, want := range entryCases {
		if got := k.Valid(); got != want {
			t.Errorf("EntryKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
	refCases := map[MeetingRefKind]bool{
		RefRecording:  true,
		RefMeeting:    true,
		RefEvent:      true,
		"":            false,
		"RECORDINGS":  false,
		"calendar":    false,
		"recordings ": false,
	}
	for k, want := range refCases {
		if got := k.Valid(); got != want {
			t.Errorf("MeetingRefKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
	stateCases := map[SpeakerState]bool{
		SpeakerStateWaiting: true,
		SpeakerStateReady:   true,
		SpeakerStateFailed:  true,
		SpeakerStateCleared: true,
		"":                  false,
		"READY":             false,
		"done":              false,
		" ready":            false,
	}
	for s, want := range stateCases {
		if got := s.Valid(); got != want {
			t.Errorf("SpeakerState(%q).Valid() = %v, want %v", s, got, want)
		}
	}
	qualityCases := map[SpeakerQuality]bool{
		SpeakerQualityOK:  true,
		SpeakerQualityLow: true,
		"":                false,
		"OK":              false,
		"high":            false,
		"low ":            false,
	}
	for q, want := range qualityCases {
		if got := q.Valid(); got != want {
			t.Errorf("SpeakerQuality(%q).Valid() = %v, want %v", q, got, want)
		}
	}
}

func TestRecapWireGapReasonStaysOpen(t *testing.T) {
	known := []GapReason{GapPaused, GapInterrupted, GapStopped, GapPending, GapLost, GapErased}
	wantValues := []string{"paused", "interrupted", "stopped", "pending", "lost", "erased"}
	for i, r := range known {
		if string(r) != wantValues[i] {
			t.Errorf("known gap reason %d = %q, want %q", i, r, wantValues[i])
		}
	}
	// The vocabulary is open: an unknown reason is carried verbatim.
	unknown := GapReason("custom-reason")
	if string(unknown) != "custom-reason" {
		t.Errorf("unknown gap reason degraded to %q", unknown)
	}
}

func TestRecapWireChunkNoteRetryBoundaries(t *testing.T) {
	var nilNote *ChunkNote
	if f, to := nilNote.Tries(5); f != 0 || to != 0 {
		t.Errorf("nil Tries = %d,%d, want 0,0", f, to)
	}
	if nilNote.GaveUp(5, 1, 1) {
		t.Error("nil note must never give up")
	}
	if nilNote.Waiting(5, time.Time{}) {
		t.Error("nil note must never wait")
	}

	base := int64(42)
	retryAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	n := &ChunkNote{Base: base, Fails: 2, Timeouts: 1, RetryAt: retryAt}

	if f, to := n.Tries(base); f != 2 || to != 1 {
		t.Errorf("Tries(base) = %d,%d, want 2,1", f, to)
	}
	for _, other := range []int64{0, base - 1, base + 1} {
		if f, to := n.Tries(other); f != 0 || to != 0 {
			t.Errorf("Tries(%d) = %d,%d, want 0,0", other, f, to)
		}
		if n.Waiting(other, retryAt.Add(-time.Second)) {
			t.Errorf("Waiting(%d) must be false for another base", other)
		}
	}

	// Fail/timeout limits are inclusive lower bounds.
	if n.GaveUp(base, 3, 2) {
		t.Error("2 fails and 1 timeout are below limits 3 and 2")
	}
	if !n.GaveUp(base, 2, 2) {
		t.Error("fails equal to the limit must give up")
	}
	if !n.GaveUp(base, 3, 1) {
		t.Error("timeouts equal to the limit must give up")
	}
	if n.GaveUp(base+1, 1, 1) {
		t.Error("another base has no tries and must not give up")
	}
	if (&ChunkNote{Base: base}).GaveUp(base, 1, 1) {
		t.Error("zero tries must not give up under positive limits")
	}

	// Waiting is strictly before RetryAt; the exact instant is no longer waiting.
	if !n.Waiting(base, retryAt.Add(-time.Nanosecond)) {
		t.Error("one nanosecond before RetryAt must wait")
	}
	if n.Waiting(base, retryAt) {
		t.Error("the RetryAt instant itself must not wait")
	}
	if n.Waiting(base, retryAt.Add(time.Nanosecond)) {
		t.Error("after RetryAt must not wait")
	}
	if (&ChunkNote{Base: base}).Waiting(base, retryAt.Add(-time.Hour)) {
		t.Error("zero RetryAt must not wait")
	}
}

func TestRecapWireNotesChunkLookup(t *testing.T) {
	var empty Notes
	if got := empty.Chunk("anything"); got != nil {
		t.Errorf("empty Notes.Chunk = %+v, want nil", got)
	}
	notes := &Notes{Base: 3, Chunks: []ChunkNote{
		{Hash: "dup", FromN: 1, ToN: 2},
		{Hash: "dup", FromN: 3, ToN: 4},
		{Hash: ""},
	}}
	if got := notes.Chunk("dup"); got == nil || got.FromN != 1 {
		t.Errorf("duplicate hash should return first entry, got %+v", got)
	}
	if got := notes.Chunk("missing"); got != nil {
		t.Errorf("missing hash = %+v, want nil", got)
	}
	if got := notes.Chunk(""); got == nil || got.FromN != 0 || got.ToN != 0 {
		t.Errorf("empty hash lookup = %+v", got)
	}
}

func TestRecapWireJSONRoundTrip(t *testing.T) {
	when := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	speaker := SpeakerID("s2")
	values := []struct {
		name  string
		value any
	}{
		{"Line", Line{N: 1, At: 1.5, End: 2.5, Text: "hello 世界", Speaker: speaker, Unsure: true}},
		{"Segment", Segment{N: 2, Start: 0, End: 3, Text: "seg"}},
		{"Gap", Gap{From: 1, To: 2, Reason: GapLost}},
		{"Span", Span{From: 0.25, To: 99.75}},
		{"Chunk", Chunk{Lines: []Line{{N: 1, At: 0, Text: "x"}}, Hour: when, End: 60, Finished: true, Hash: "abc"}},
		{"MeetingRef", MeetingRef{Kind: RefMeeting, ID: RefID("m1"), Name: "Sync"}},
		{"Meeting", Meeting{Ref: MeetingRef{Kind: RefEvent, ID: "e1"}, From: when, To: when.Add(time.Hour)}},
		{"Point", Point{Text: "p", At: 12.5, Who: "Ann"}},
		{"Action", Action{ID: ActionID("a1"), Who: "Ann", What: "ship", By: "Fri", DueDate: "2026-03-06", At: 3, TodoID: TodoID("t1")}},
		{"EntryMeeting", Entry{From: 0, To: 60, Kind: EntryMeeting, Title: "T",
			Meeting: &MeetingRef{Kind: RefRecording, ID: "r1", Name: "Rec"}, Points: []Point{{Text: "p", At: 1}}}},
		{"EntryNilMeeting", Entry{From: 0, To: 1, Kind: EntryOutside, Title: "O", Points: nil}},
		{"Recap", Recap{Day: "2026-03-04", Covers: Span{From: 0, To: 3600}, Summary: "sum",
			Gaps: []Gap{{From: 10, To: 20, Reason: GapPaused}}, Timeline: []Entry{{From: 0, To: 5, Kind: EntryOutside, Title: "x"}},
			Actions: []Action{{ID: "a1", What: "w", At: 2}}, Final: true, Partial: true}},
		{"Todo", Todo{Task: "k", At: 5, Todo: TodoID("t2")}},
		{"SpeakerPerson", SpeakerPerson{ID: "s1", MergedInto: "s0", Minor: true, Me: true}},
		{"SpeakerTurn", SpeakerTurn{Start: 0, End: 4.5, Speaker: "s1"}},
		{"SpeakerContext", SpeakerContext{State: SpeakerStateReady, Quality: SpeakerQualityOK,
			People: []SpeakerPerson{{ID: "s1", Me: true}}, Turns: []SpeakerTurn{{Start: 0, End: 1, Speaker: "s1"}},
			Covered: [][2]float64{{0, 1}, {2, 3}}}},
		{"NoteItem", NoteItem{Line: 4, Text: "t", Who: "W", By: "B", DueDate: "D", Speaker: "S4?"}},
		{"NoteEntry", NoteEntry{FromLine: 1, ToLine: 4, Kind: EntryMeeting, Title: "E",
			Points: []NoteItem{{Line: 1, Text: "p"}}}},
		{"ChunkNote", ChunkNote{Hash: "h", FromN: 1, ToN: 9, Noted: true, Summary: "s",
			Entries: []NoteEntry{{Kind: EntryOutside, Title: "t"}}, Actions: []NoteItem{{Line: 2, Text: "a"}},
			Base: 7, Fails: 2, Timeouts: 1, RetryAt: when}},
		{"Notes", Notes{Base: 7, SpeakersHash: "abc", Chunks: []ChunkNote{{Hash: "h1"}, {Hash: "h2"}}}},
		{"AnswerPoint", AnswerPoint{Text: "p", Line: 3, Who: "W"}},
		{"AnswerEntry", AnswerEntry{FromLine: 1, ToLine: 3, Kind: EntryMeeting, Title: "T", Meeting: 2,
			Points: []AnswerPoint{{Text: "p", Line: 2}}}},
		{"AnswerAction", AnswerAction{Who: "W", What: "A", By: "B", DueDate: "D", Line: 5}},
		{"Answer", Answer{Summary: "s", Entries: []AnswerEntry{{Kind: EntryOutside}},
			Timeline: []AnswerEntry{{Kind: EntryMeeting, Meeting: 1}}, Actions: []AnswerAction{{What: "w", Line: 1}}}},
		{"NotePart", NotePart{Summary: "s", Entries: []NoteEntry{{Title: "t"}}, Actions: []NoteItem{{Text: "a"}}}},
		{"BuildInput", BuildInput{Day: "2026-03-04", StartedAt: when,
			CoverageGaps: []Gap{{From: 1, To: 2, Reason: GapPending}}, CoverTo: 300,
			Answer: Answer{Summary: "s", Timeline: []AnswerEntry{{Kind: EntryMeeting, Points: []AnswerPoint{{Text: "p", Line: 1}}}}},
			Read:   []Line{{N: 1, At: 0, Text: "hello", Speaker: "s1"}},
			Noted:  map[int]bool{1: true, 2: false}, Bounds: map[int]bool{3: true},
			Meetings: []Meeting{{Ref: MeetingRef{Kind: RefEvent, ID: "e1", Name: "E"}, From: when}}}},
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			first, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var decoded any
			switch tc.value.(type) {
			case Line:
				decoded = new(Line)
			case Segment:
				decoded = new(Segment)
			case Gap:
				decoded = new(Gap)
			case Span:
				decoded = new(Span)
			case Chunk:
				decoded = new(Chunk)
			case MeetingRef:
				decoded = new(MeetingRef)
			case Meeting:
				decoded = new(Meeting)
			case Point:
				decoded = new(Point)
			case Action:
				decoded = new(Action)
			case Entry:
				decoded = new(Entry)
			case Recap:
				decoded = new(Recap)
			case Todo:
				decoded = new(Todo)
			case SpeakerPerson:
				decoded = new(SpeakerPerson)
			case SpeakerTurn:
				decoded = new(SpeakerTurn)
			case SpeakerContext:
				decoded = new(SpeakerContext)
			case NoteItem:
				decoded = new(NoteItem)
			case NoteEntry:
				decoded = new(NoteEntry)
			case ChunkNote:
				decoded = new(ChunkNote)
			case Notes:
				decoded = new(Notes)
			case AnswerPoint:
				decoded = new(AnswerPoint)
			case AnswerEntry:
				decoded = new(AnswerEntry)
			case AnswerAction:
				decoded = new(AnswerAction)
			case Answer:
				decoded = new(Answer)
			case NotePart:
				decoded = new(NotePart)
			case BuildInput:
				decoded = new(BuildInput)
			}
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

	// Spot-check values that are easy to lose in a codec round trip.
	rc := Recap{Day: "2026-03-04", Covers: Span{From: 0, To: 3600}, Summary: "sum",
		Gaps: []Gap{{From: 10, To: 20, Reason: GapPaused}},
		Timeline: []Entry{{From: 1, To: 2, Kind: EntryMeeting, Title: "T",
			Meeting: &MeetingRef{Kind: RefMeeting, ID: "m1", Name: "M"}, Points: []Point{{Text: "p", At: 1.5, Who: "Ann"}}}},
		Actions: []Action{{ID: "a1", Who: "Ann", What: "w", By: "b", DueDate: "2026-03-05", At: 2.5, TodoID: "t1"}},
		Final:   true, Partial: true}
	raw, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	var back Recap
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	rwEqual(t, back, rc, "Recap round trip")
}

func TestRecapWireJSONBoundaryValues(t *testing.T) {
	// Unknown enum words survive decoding unchanged and stay invalid.
	var line Line
	if err := json.Unmarshal([]byte(`{"N":7,"At":1.5,"End":2.5,"Text":"multi 世界 📝 \u0000 \n\t\"\\","Speaker":"s9","Unsure":true,"Extra":"ignored"}`), &line); err != nil {
		t.Fatal(err)
	}
	if line.N != 7 || line.At != 1.5 || line.End != 2.5 || line.Speaker != "s9" || !line.Unsure {
		t.Errorf("line decoded wrong: %+v", line)
	}
	if line.Text != "multi 世界 📝 \x00 \n\t\"\\" {
		t.Errorf("text did not round-trip: %q", line.Text)
	}

	var ctx SpeakerContext
	if err := json.Unmarshal([]byte(`{"State":"mystery","Quality":"excellent","People":null,"Turns":[],"Covered":[]}`), &ctx); err != nil {
		t.Fatal(err)
	}
	if ctx.State.Valid() || ctx.Quality.Valid() {
		t.Errorf("unknown speaker enums must remain invalid: %q %q", ctx.State, ctx.Quality)
	}
	if ctx.People != nil || ctx.Turns == nil || len(ctx.Turns) != 0 || ctx.Covered == nil || len(ctx.Covered) != 0 {
		t.Errorf("nil/empty slice distinction lost: %+v", ctx)
	}

	var entry Entry
	if err := json.Unmarshal([]byte(`{"Kind":"MEETING","Title":"missing fields"}`), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Kind.Valid() {
		t.Error("raw model word MEETING must not validate before normalization")
	}
	if entry.Meeting != nil || entry.Points != nil || entry.From != 0 || entry.To != 0 {
		t.Errorf("missing fields should decode to zero values: %+v", entry)
	}

	// Missing fields in a whole recap are not an error; they become zero values.
	var partial Recap
	if err := json.Unmarshal([]byte(`{"Day":"2026-03-04"}`), &partial); err != nil {
		t.Fatal(err)
	}
	if partial.Day != "2026-03-04" || partial.Covers != (Span{}) || partial.Timeline != nil || partial.Final {
		t.Errorf("partial recap decoded wrong: %+v", partial)
	}
}

func TestRecapWireJSONRejectsWrongTypesAndGarbage(t *testing.T) {
	bad := []string{
		`{"N":"one"}`,
		`{"At":"soon"}`,
		`{"Covered":[[0,"x"]]}`,
		`{"Chunks":{"Hash":"x"}}`,
		`{"Noted":{"a":true}}`,
		`{"Day":`,
		`not json`,
		`{"N":1} trailing`,
	}
	for _, in := range bad {
		var v any
		switch {
		case strings.HasPrefix(in, `{"N"`):
			v = new(Line)
		case strings.HasPrefix(in, `{"At"`):
			v = new(Line)
		case strings.HasPrefix(in, `{"Covered"`):
			v = new(SpeakerContext)
		case strings.HasPrefix(in, `{"Chunks"`):
			v = new(Notes)
		case strings.HasPrefix(in, `{"Noted"`):
			v = new(BuildInput)
		default:
			v = new(Recap)
		}
		if err := json.Unmarshal([]byte(in), v); err == nil {
			t.Errorf("Unmarshal(%s) succeeded, want error", in)
		}
	}
}

func TestRecapWireJSONEmptyAndLargeSlices(t *testing.T) {
	// nil and empty slices marshal differently and round-trip to the same kind.
	nilEntry := Entry{Points: nil}
	rawNil, err := json.Marshal(nilEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNil), `"Points":null`) {
		t.Errorf("nil slice should marshal as null, got %s", rawNil)
	}
	emptyEntry := Entry{Points: []Point{}}
	rawEmpty, err := json.Marshal(emptyEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawEmpty), `"Points":[]`) {
		t.Errorf("empty slice should marshal as [], got %s", rawEmpty)
	}
	var backNil, backEmpty Entry
	if err := json.Unmarshal(rawNil, &backNil); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawEmpty, &backEmpty); err != nil {
		t.Fatal(err)
	}
	if backNil.Points != nil || backEmpty.Points == nil || len(backEmpty.Points) != 0 {
		t.Errorf("nil/empty decode wrong: %#v / %#v", backNil.Points, backEmpty.Points)
	}

	// A large slice survives without truncation or reordering.
	big := make([]Point, 2500)
	for i := range big {
		big[i] = Point{Text: "point", At: float64(i)}
	}
	raw, err := json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []Point
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	rwEqual(t, decoded, big, "large point slice")
}

func TestRecapWireConcurrentCodecRace(t *testing.T) {
	rc := Recap{
		Day: "2026-03-04", Covers: Span{From: 0, To: 3600}, Summary: "并发",
		Gaps:     []Gap{{From: 5, To: 10, Reason: GapInterrupted}},
		Timeline: []Entry{{From: 0, To: 60, Kind: EntryMeeting, Title: "Sync", Points: []Point{{Text: "p", At: 1, Who: "Ann"}}}},
		Actions:  []Action{{ID: "a1", Who: "Ann", What: "ship", At: 2}},
	}
	encoded, err := json.Marshal(rc)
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
				out, err := json.Marshal(rc)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(out, encoded) {
					errs <- errMismatch("marshal changed")
					return
				}
				var back Recap
				if err := json.Unmarshal(encoded, &back); err != nil {
					errs <- err
					return
				}
				if !reflect.DeepEqual(back, rc) {
					errs <- errMismatch("decode changed")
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

type errMismatch string

func (e errMismatch) Error() string { return string(e) }
