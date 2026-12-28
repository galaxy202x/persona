package minutesalgo

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestChunkLinesExactBoundariesAndHeavyLine(t *testing.T) {
	// total == one fits in a single chunk even when the chunk size is smaller.
	lines := []Line{{N: 1, Text: "a"}, {N: 2, Text: "b"}}
	total := LineWeight(lines[0]) + LineWeight(lines[1])
	chunks, partial := ChunkLines(lines, total, 1, 1)
	if partial || len(chunks) != 1 || len(chunks[0]) != 2 {
		t.Fatalf("total==one: chunks=%d partial=%v", len(chunks), partial)
	}
	// A single line heavier than size stays alone; following lines start new chunks.
	heavy := Line{Text: strings.Repeat("h", 50)}
	rest := []Line{heavy, {N: 2, Text: "b"}, {N: 3, Text: "c"}}
	chunks, partial = ChunkLines(rest, 1, 20, 5)
	if partial || len(chunks) != 3 || len(chunks[0]) != 1 || len(chunks[1]) != 1 || len(chunks[2]) != 1 {
		t.Fatalf("heavy line split: chunks=%d partial=%v", len(chunks), partial)
	}
	// Exactly max chunks without leftovers is not partial.
	three := []Line{{N: 1, Text: "a"}, {N: 2, Text: "b"}, {N: 3, Text: "c"}}
	chunks, partial = ChunkLines(three, 1, 17, 3)
	if partial || len(chunks) != 3 {
		t.Fatalf("exact max: chunks=%d partial=%v", len(chunks), partial)
	}
	// One chunk more than max stops early and reports partial; the overflow line is left out.
	chunks, partial = ChunkLines(three, 1, 17, 2)
	if !partial || len(chunks) != 2 || len(chunks[1]) != 1 {
		t.Fatalf("over max: chunks=%d partial=%v", len(chunks), partial)
	}
	// max 1 leaves the remaining lines out.
	chunks, partial = ChunkLines(three, 1, 17, 1)
	if !partial || len(chunks) != 1 || len(chunks[0]) != 1 {
		t.Fatalf("max 1: chunks=%d partial=%v", len(chunks), partial)
	}
}

func TestRenderMinutesLinesEdges(t *testing.T) {
	start := time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC)
	if got := RenderMinutesLines(nil, start, time.UTC); got != "" {
		t.Errorf("empty render = %q", got)
	}
	zone := time.FixedZone("plus2", 2*3600)
	lines := []Line{
		{Photo: 1, At: 0, Text: ""},
		{Artifact: 2, At: 3600, Text: "doc"},
		{N: 3, At: 60, Text: "bot", Persona: true, Speaker: "s1"}, // Persona wins over Speaker
	}
	got := RenderMinutesLines(lines, start, zone)
	want := "[P1] 11:00:00 photo:\n[M2] 12:00:00 doc\n[3] 11:01:00 〔Persona〕 bot"
	if got != want {
		t.Errorf("render:\n got %q\nwant %q", got, want)
	}
}

func TestNotedLinesCitationPrecedence(t *testing.T) {
	read := []Line{
		{N: 1},
		{Photo: 2},
		{Artifact: 3},
		{Photo: 4, Artifact: 5},
	}
	parts := []NotedPart{{
		Points: []NotedCitation{
			{Line: 1, Photo: 2},    // photo wins: line 1 is not cited
			{Line: 1, Artifact: 3}, // both artifact and line are cited
			{Photo: 4, Artifact: 5},
			{},
		},
	}}
	got := NotedLines(read, parts)
	var keys []string
	for _, l := range got {
		switch {
		case l.Photo > 0 && l.Artifact > 0:
			keys = append(keys, fmt.Sprintf("P%d+M%d", l.Photo, l.Artifact))
		case l.Photo > 0:
			keys = append(keys, fmt.Sprintf("P%d", l.Photo))
		case l.Artifact > 0:
			keys = append(keys, fmt.Sprintf("M%d", l.Artifact))
		default:
			keys = append(keys, fmt.Sprintf("L%d", l.N))
		}
	}
	// Line 1 is not cited by the photo citation; it is cited by the artifact citation.
	want := "L1,P2,M3,P4+M5"
	if strings.Join(keys, ",") != want {
		t.Errorf("kept = %v, want %s", keys, want)
	}
	// Empty citations and empty read return nothing.
	if got := NotedLines(read, nil); len(got) != 0 {
		t.Errorf("no parts = %+v", got)
	}
	if got := NotedLines(nil, parts); len(got) != 0 {
		t.Errorf("no read = %+v", got)
	}
}

func TestMatchCalendarBoundaryEdges(t *testing.T) {
	start := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	w := CalendarWindow{Start: start, From: start.Add(-15 * time.Minute), To: start.Add(30 * time.Minute)}
	// Touching EndAt boundaries do not overlap.
	touchStart := []CalendarItem{{At: start.Add(-30 * time.Minute), EndAt: start, Title: "ends at start"}}
	if ki, ii := MatchCalendar(w, touchStart); ki != -1 || ii != -1 {
		t.Errorf("event ending at recording start matched: %d,%d", ki, ii)
	}
	touchEnd := []CalendarItem{{At: start.Add(30 * time.Minute), EndAt: start.Add(60 * time.Minute), Title: "starts at end"}}
	if ki, ii := MatchCalendar(w, touchEnd); ki != -1 || ii != -1 {
		t.Errorf("event starting at recording end matched: %d,%d", ki, ii)
	}
	// A zero-length or reversed span falls back to the start-only window.
	for _, bad := range []CalendarItem{
		{At: start, EndAt: start, Title: "zero"},
		{At: start.Add(10 * time.Minute), EndAt: start.Add(5 * time.Minute), Title: "reversed"},
	} {
		if ki, ii := MatchCalendar(w, []CalendarItem{bad}); ki != 0 || ii != 0 {
			t.Errorf("fallback for %q = %d,%d, want 0,0", bad.Title, ki, ii)
		}
	}
	// A zero recording end falls back to the window rule, whose exclusive end is the zero time.
	noEnd := CalendarWindow{Start: start, From: start.Add(-15 * time.Minute), To: time.Time{}}
	if ki, ii := MatchCalendar(noEnd, []CalendarItem{{At: start.Add(-10 * time.Minute), EndAt: start.Add(time.Hour), Title: "E"}}); ki != -1 || ii != -1 {
		t.Errorf("zero recording end = %d,%d, want -1,-1", ki, ii)
	}
	// Window boundaries: At == From is included; At == To is excluded.
	edge := CalendarWindow{Start: start, From: start.Add(-10 * time.Minute), To: start.Add(10 * time.Minute)}
	if ki, _ := MatchCalendar(edge, []CalendarItem{{At: start.Add(-10 * time.Minute), Title: "from edge"}}); ki != 0 {
		t.Error("At == From must match")
	}
	if ki, _ := MatchCalendar(edge, []CalendarItem{{At: start.Add(10 * time.Minute), Title: "to edge"}}); ki != -1 {
		t.Error("At == To must not match")
	}
	// No kind slices at all.
	if ki, ii := MatchCalendar(w); ki != -1 || ii != -1 {
		t.Errorf("no kinds = %d,%d", ki, ii)
	}
	// Earlier kind with no valid candidates falls through to the next kind.
	if ki, ii := MatchCalendar(w, []CalendarItem{{At: time.Time{}, Title: "no time"}},
		[]CalendarItem{{At: start, Title: "meeting"}}); ki != 1 || ii != 0 {
		t.Errorf("fallthrough = %d,%d, want 1,0", ki, ii)
	}
	// Absolute distance from Start is used for ties (one before, one after).
	near := []CalendarItem{
		{At: start.Add(-5 * time.Minute), Title: "before"},
		{At: start.Add(5 * time.Minute), Title: "after"},
	}
	if _, ii := MatchCalendar(w, near); ii != 0 {
		t.Errorf("equal distance tie = %d, want 0", ii)
	}
}

func TestMinutesPeopleEdges(t *testing.T) {
	if p, joined := MinutesPeople(PeopleInput{HasCalendar: true}); joined || p != nil {
		t.Errorf("calendar with no attendees = %v,%v", p, joined)
	}
	if p, joined := MinutesPeople(PeopleInput{CaptureParticipants: []string{"Ann"}, HasCalendar: true, CalendarAttendees: []string{"Bo"}}); !joined || len(p) != 1 || p[0] != "Ann" {
		t.Errorf("capture should beat calendar: %v,%v", p, joined)
	}
}

func TestDueDateLeapYearAndInvalidDay(t *testing.T) {
	if got := DueDate("2025-03-01", "2024-02-29"); got != "2025-03-01" {
		t.Errorf("leap day + 1 year = %q, want 2025-03-01", got)
	}
	if got := DueDate("2025-03-02", "2024-02-29"); got != "" {
		t.Errorf("day past leap-year bound = %q, want empty", got)
	}
	if got := DueDate("2026-01-02", "not-a-day"); got != "" {
		t.Errorf("invalid day arg = %q, want empty", got)
	}
	if got := DueDate("2026-02-30", "2026-01-01"); got != "" {
		t.Errorf("impossible calendar date = %q, want empty", got)
	}
}

func TestSpokenOverlapsAndNonLatin(t *testing.T) {
	cases := []struct {
		text, name string
		want       bool
	}{
		{"aaa", "aa", false},        // overlapping occurrences still touch word bytes
		{"aaab", "aa", false},       // every overlapping occurrence touches a word byte
		{"Ann_x", "Ann", true},      // underscore is not a word byte
		{"1Ann", "Ann", false},      // digit before is a word byte
		{"Ann1", "Ann", false},      // digit after is a word byte
		{"CAFÉ time", "café", true}, // non-Latin branch is case-insensitive substring
		{"张三Ann", "张三", true},
		{"", "张三", false},
		{"a", "longname", false},
	}
	for _, tc := range cases {
		if got := Spoken(tc.text, tc.name); got != tc.want {
			t.Errorf("Spoken(%q,%q) = %v, want %v", tc.text, tc.name, got, tc.want)
		}
	}
	if WordByte("aé", 1) {
		t.Error("multi-byte continuation byte is not a word byte")
	}
	if WordByte("a_", 1) {
		t.Error("underscore is not a word byte")
	}
}

func TestMinutesWhenZoneDateBoundary(t *testing.T) {
	start := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 2, 0, 30, 0, 0, time.UTC)
	if got := MinutesWhen(start, end, time.UTC); got != "2026-01-01 23:00–2026-01-02 00:30" {
		t.Errorf("UTC across midnight = %q", got)
	}
	zone := time.FixedZone("plus14", 14*3600)
	// Both instants land on 2026-01-02 in UTC+14.
	if got := MinutesWhen(start, end, zone); got != "2026-01-02 13:00–14:30" {
		t.Errorf("UTC+14 same day = %q", got)
	}
}

func TestKeepTodosLastWinsAndOverwrite(t *testing.T) {
	newActions := []TodoAction{
		{Who: "Ann", What: "Ship", TodoID: "stale"},
		{Who: "", What: "", TodoID: ""},
	}
	oldActions := []TodoAction{
		{Who: "Ann", What: "Ship", TodoID: "first"},
		{Who: "Ann", What: "Ship", TodoID: "second"},
		{Who: "Ann", What: "Ship", TodoID: ""},
		{Who: "", What: "", TodoID: "empty-task"},
	}
	KeepTodos(newActions, oldActions)
	if newActions[0].TodoID != "second" {
		t.Errorf("duplicate old keys: got %q, want second", newActions[0].TodoID)
	}
	if newActions[1].TodoID != "empty-task" {
		t.Errorf("empty task key: got %q", newActions[1].TodoID)
	}
	if TodoKey("a", "bc") == TodoKey("ab", "c") {
		t.Error("TodoKey must separate who and what")
	}
}

func TestNotesForMergeCitationsAndQuotas(t *testing.T) {
	start := time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC)
	chunk := []Line{
		{N: 5, At: 0, Text: "first", Speaker: "s1"},
		{N: 6, At: 10, Text: "second", Speaker: "s2", Unsure: true},
		{Photo: 2, At: 20, Text: "photo"},
		{Artifact: 3, At: 30, Text: "artifact"},
		{N: 8, At: 40, Text: "persona", Persona: true},
	}
	a := Answer{
		Where:     "**Room**",
		Attendees: []string{"**Ann**", "Bo"},
		Topics: []Topic{{Title: "**Topic**", Points: []Point{
			{Text: "t1", Citation: Citation{Line: 6, Artifact: 3}}, // both line and artifact
		}}},
		Points: []Point{
			{Text: "photo wins", Citation: Citation{Line: 5, Photo: 2}}, // photo beats line
			{Text: "artifact only", Citation: Citation{Artifact: 3}},
			{Text: "missing citation", Citation: Citation{Line: 99}},
			{Text: "**  **", Citation: Citation{Line: 5}}, // empty after marks
		},
		Actions: []Action{{What: "act", Who: "**Ann**", By: "**Fri**", DueDate: " **2026-01-16** ", Citation: Citation{Line: 8}}},
	}
	p := NotesForMerge(1, a, chunk, start, time.UTC, 10)
	if p.Where != "Room" || len(p.Attendees) != 2 || p.Attendees[0] != "Ann" || p.Attendees[1] != "Bo" {
		t.Errorf("where/attendees = %q %v", p.Where, p.Attendees)
	}
	if p.From != "09:00:00" || p.To != "09:00:40" {
		t.Errorf("part window = %s..%s", p.From, p.To)
	}
	if len(p.Points) != 3 {
		t.Fatalf("points = %+v", p.Points)
	}
	// Sorted by chunk position: line 6 (place 1), photo 2 (place 2), artifact 3 (place 3).
	if p.Points[0].Text != "t1" || p.Points[0].Line != 6 || p.Points[0].Artifact != 3 || p.Points[0].Topic != "Topic" || p.Points[0].Speaker != "S2?" {
		t.Errorf("point0 = %+v", p.Points[0])
	}
	if p.Points[1].Text != "photo wins" || p.Points[1].Photo != 2 || p.Points[1].Line != 0 {
		t.Errorf("point1 = %+v", p.Points[1])
	}
	if p.Points[2].Text != "artifact only" || p.Points[2].Artifact != 3 || p.Points[2].Line != 0 {
		t.Errorf("point2 = %+v", p.Points[2])
	}
	if len(p.Actions) != 1 || p.Actions[0].Who != "Ann" || p.Actions[0].By != "Fri" || p.Actions[0].DueDate != "2026-01-16" || p.Actions[0].Speaker != "Persona" {
		t.Errorf("actions = %+v", p.Actions)
	}

	// each=0 drops all sections for non-empty lists.
	zero := NotesForMerge(1, a, chunk, start, time.UTC, 0)
	if len(zero.Points) != 0 || len(zero.Actions) != 0 {
		t.Errorf("each=0 = %+v", zero)
	}
	// each=1 keeps the earliest item of each section.
	one := NotesForMerge(1, a, chunk, start, time.UTC, 1)
	if len(one.Points) != 1 || one.Points[0].Text != "t1" {
		t.Errorf("each=1 points = %+v", one.Points)
	}
}

func TestBuildMinutesTitleWhereAttendees(t *testing.T) {
	read := []Line{
		{N: 1, At: 0, Text: "Ada and Bo joined Room 3"},
		{N: 2, At: 10, Text: "Persona summarized", Persona: true},
	}
	base := BuildInput{Day: "2026-01-15", Read: read, Language: "en", When: "W",
		Start: time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC), End: time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC),
		Answer: Answer{Title: "**Model** Title", Where: "**Room 3**",
			Attendees: []string{"ada", "Bo", "Ghost", "Persona"},
			Points:    []Point{{Text: "p", Citation: Citation{Line: 1}, Who: "Ada"}},
			Actions:   []Action{{What: "a", Citation: Citation{Line: 2}, Who: "Persona"}}}}

	// Fallback chain: Recording > Calendar > model Title > Untitled.
	in := base
	in.UntitledTitle = "Untitled"
	in.Answer = base.Answer
	m, _, err := BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Model Title" {
		t.Errorf("title fallback = %q", m.Title)
	}
	in.RecordingTitle = "Rec"
	if m, _, err = BuildMinutes(in); err != nil || m.Title != "Rec" {
		t.Errorf("recording title = %v %v", m.Title, err)
	}
	in.CalendarTitle = "Cal"
	if m, _, err = BuildMinutes(in); err != nil || m.Title != "Rec" {
		t.Errorf("recording title should beat calendar: %q", m.Title)
	}
	in.RecordingTitle = ""
	if m, _, err = BuildMinutes(in); err != nil || m.Title != "Cal" {
		t.Errorf("calendar title = %q", m.Title)
	}

	// Where: calendar location wins; otherwise only when said in the read lines.
	in = base
	in.CalendarLocation = "Cal Room"
	if m, _, err = BuildMinutes(in); err != nil || m.Where != "Cal Room" {
		t.Errorf("calendar location = %q", m.Where)
	}
	in.CalendarLocation = ""
	if m, _, err = BuildMinutes(in); err != nil || m.Where != "Room 3" {
		t.Errorf("spoken where = %q", m.Where)
	}
	in.Answer.Where = "Unspoken"
	if m, _, err = BuildMinutes(in); err != nil || m.Where != "" {
		t.Errorf("unspoken where = %q, want empty", m.Where)
	}

	// Attendees when not joined: calendar matches keep their spelling, spoken names kept,
	// unspoken names dropped, Persona excluded when a Persona line exists.
	in = base
	in.CalendarAttendees = []string{"Ada", "Cy"}
	in.Answer.Where = ""
	m, _, err = BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.Attendees, ",") != "Ada,Bo" {
		t.Errorf("attendees = %v, want [Ada Bo]", m.Attendees)
	}
	// Persona point who and Persona line attribution.
	if len(m.Points) != 1 || m.Points[0].Who != "Ada" {
		t.Errorf("point who = %+v", m.Points)
	}
	if len(m.Actions) != 1 || m.Actions[0].Who != "Persona" {
		t.Errorf("persona action who = %+v", m.Actions)
	}
	// Joined: only the platform participants, model attendees ignored.
	in.Joined = true
	in.People = []string{"Zed"}
	m, _, err = BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.Attendees, ",") != "Zed" {
		t.Errorf("joined attendees = %v, want [Zed]", m.Attendees)
	}
	if m.Language != "en" || m.When != "W" || !m.Start.Equal(base.Start) || !m.End.Equal(base.End) {
		t.Errorf("metadata not copied: %+v", m)
	}
}

func TestBuildMinutesCitationResolutionAndDedup(t *testing.T) {
	read := []Line{
		{N: 1, At: 10, Text: "first line from Ann and Bo"},
		{Photo: 2, At: 20, Text: "photo words"},
		{Artifact: 3, At: 30, Text: "artifact words"},
	}
	in := BuildInput{Day: "2026-01-15", Read: read,
		Answer: Answer{
			Points: []Point{
				{Text: "photo beats line", Citation: Citation{Line: 1, Photo: 2, Artifact: 3}},
				{Text: "artifact only", Citation: Citation{Artifact: 3}},
				{Text: "photo beats line", Citation: Citation{Line: 1}}, // duplicate text dropped after citation check
				{Text: "photo beats line", Citation: Citation{Line: 99}},
			},
			Decisions: []Item{
				{Text: "photo beats line", Citation: Citation{Line: 1}}, // separate section namespace
			},
			Open: []Item{
				{Text: "open q", Citation: Citation{Line: 1}},
				{Text: "open q", Citation: Citation{Line: 1}}, // duplicate open dropped
			},
			Actions: []Action{
				{Who: "Ann", What: "Task", Citation: Citation{Line: 1}},
				{Who: " Ann ", What: "Task", Citation: Citation{Line: 1}},                                 // same normalized who + what -> dropped
				{Who: "Bo", What: "Task", Citation: Citation{Line: 1}},                                    // different who -> kept
				{Who: "Ann", What: "Task", By: "Fri", DueDate: "2026-01-16", Citation: Citation{Line: 1}}, // later? same At but same key as first -> dropped
			},
			Conclusions: []Conclusion{{Text: "conclusion", Citation: Citation{Line: 1}}},
		}}
	m, _, err := BuildMinutes(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Points) != 2 {
		t.Fatalf("points = %+v", m.Points)
	}
	if m.Points[0].Text != "photo beats line" || m.Points[0].At != 20 || m.Points[0].Photo != 2 || m.Points[0].Artifact != 3 {
		t.Errorf("photo point = %+v", m.Points[0])
	}
	if m.Points[1].Text != "artifact only" || m.Points[1].At != 30 || m.Points[1].Photo != 0 || m.Points[1].Artifact != 3 {
		t.Errorf("artifact point = %+v", m.Points[1])
	}
	if len(m.Decisions) != 1 || m.Decisions[0].Text != "photo beats line" || m.Decisions[0].At != 10 {
		t.Errorf("decisions = %+v", m.Decisions)
	}
	if len(m.Open) != 1 || m.Open[0].Text != "open q" {
		t.Errorf("open = %+v", m.Open)
	}
	if len(m.Actions) != 2 {
		t.Fatalf("actions = %+v", m.Actions)
	}
	// Stable sort by At keeps Ann before Bo.
	if m.Actions[0].Who != "Ann" || m.Actions[1].Who != "Bo" {
		t.Errorf("actions order = %+v", m.Actions)
	}
	for i, a := range m.Actions {
		if a.ID != ActionID(fmt.Sprintf("a%d", i+1)) {
			t.Errorf("action id %d = %q", i, a.ID)
		}
	}

	// Conclusions never make an answer usable.
	_, _, err = BuildMinutes(BuildInput{Day: "2026-01-15", Read: read,
		Answer: Answer{Conclusions: []Conclusion{{Text: "c", Citation: Citation{Line: 1}}}}})
	if !errors.Is(err, ErrMinutesUnusable) {
		t.Errorf("conclusions-only err = %v, want ErrMinutesUnusable", err)
	}

	// Actions: due date only with By, marks stripped, invalid dropped.
	m, _, err = BuildMinutes(BuildInput{Day: "2026-01-15", Read: read,
		Answer: Answer{Actions: []Action{
			{What: "no by", DueDate: "2026-01-16", Citation: Citation{Line: 1}},
			{What: "with by", By: "**tomorrow**", DueDate: " **2026-01-16** ", Citation: Citation{Line: 1}},
			{What: "bad due", By: "soon", DueDate: "2020-01-01", Citation: Citation{Line: 1}},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Actions) != 3 {
		t.Fatalf("actions = %+v", m.Actions)
	}
	if m.Actions[0].DueDate != "" || m.Actions[0].By != "" {
		t.Errorf("action without By = %+v", m.Actions[0])
	}
	if m.Actions[1].By != "tomorrow" || m.Actions[1].DueDate != "2026-01-16" {
		t.Errorf("action with By = %+v", m.Actions[1])
	}
	if m.Actions[2].DueDate != "" || m.Actions[2].By != "soon" {
		t.Errorf("action bad due = %+v", m.Actions[2])
	}
}

func TestBuildMinutesCapsOverviewReasonAndDebates(t *testing.T) {
	read := []Line{
		{N: 1, At: 0, Text: "Ada says keep"},
		{N: 2, At: 10, Text: "Bo says raise"},
		{N: 3, At: 20, Text: "decided"},
	}
	var pts []Point
	for i := 0; i < MaxItems+5; i++ {
		pts = append(pts, Point{Text: fmt.Sprintf("p%03d", i), Citation: Citation{Line: 1}})
	}
	m, why, err := BuildMinutes(BuildInput{Day: "2026-01-15", Read: read,
		Answer: Answer{
			Topics: []Topic{{Title: "T", Points: pts, Decisions: []Item{{Text: "Keep", Citation: Citation{Line: 3}}}}},
			Debates: []Debate{{
				Question: "Cap?", Status: DebateSettled,
				Positions: []DebatePosition{{Stance: "keep", Line: 1, Who: "Ada"}, {Stance: "raise", Line: 2, Who: "Bo"}},
				Outcome:   &DebateOutcome{Text: "decided", Line: 3},
			}},
		}, People: []string{"Ada", "Bo"}})
	if err != nil {
		t.Fatal(err)
	}
	if why != "" || m.Overview == nil {
		t.Fatalf("overview why=%q overview=%+v", why, m.Overview)
	}
	if len(m.Points) != MaxItems {
		t.Errorf("points cap = %d, want %d", len(m.Points), MaxItems)
	}
	if len(m.Debates) != 1 || m.Debates[0].Status != DebateSettled {
		t.Fatalf("debates = %+v", m.Debates)
	}
	if m.Debates[0].Outcome == nil || m.Debates[0].Outcome.Decision == nil || *m.Debates[0].Outcome.Decision != 0 {
		t.Errorf("outcome decision link = %+v", m.Debates[0].Outcome)
	}

	// A decision citing a photo has no transcript line to link.
	m, _, err = BuildMinutes(BuildInput{Day: "2026-01-15", Read: append(read, Line{Photo: 4, At: 30}),
		Answer: Answer{
			Decisions: []Item{{Text: "photo decision", Citation: Citation{Photo: 4}}},
			Debates: []Debate{{
				Question: "Q", Status: DebateSettled,
				Positions: []DebatePosition{{Stance: "a", Line: 1}, {Stance: "b", Line: 2}},
				Outcome:   &DebateOutcome{Text: "o", Line: 1},
			}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Debates[0].Outcome == nil || m.Debates[0].Outcome.Decision != nil {
		t.Errorf("photo decision must not link outcome: %+v", m.Debates[0].Outcome)
	}

	// Points outside topics produce a reason and no overview, while minutes still build.
	m, why, err = BuildMinutes(BuildInput{Day: "2026-01-15", Read: read,
		Answer: Answer{Points: []Point{{Text: "outside", Citation: Citation{Line: 1}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Overview != nil || why == "" {
		t.Errorf("outside topics overview=%+v why=%q", m.Overview, why)
	}
}

func TestBuildOverviewBoundaryRules(t *testing.T) {
	// Decisions outside topics reject the overview.
	a := Answer{Topics: []Topic{{Title: "T"}}}
	if o, why := BuildOverview(a, []PlacedPoint{{Text: "p", Topic: 0}}, []PlacedItem{{Text: "d", Topic: -1}}, nil, nil, nil, "T"); o != nil || why != "points or decisions outside topics" {
		t.Errorf("decision outside topic = %v,%q", o, why)
	}
	// A topic title that strips to empty rejects the overview.
	blank := Answer{Topics: []Topic{{Title: "   "}}}
	if o, why := BuildOverview(blank, []PlacedPoint{{Text: "p", Topic: 0}}, nil, nil, nil, nil, "T"); o != nil || why != "a topic with items has no title" {
		t.Errorf("blank title = %v,%q", o, why)
	}
	// Exactly Topics distinct topics are allowed; merging duplicates keeps the count down.
	topics := make([]Topic, 13)
	points := make([]PlacedPoint, 13)
	for i := range topics {
		topics[i] = Topic{Title: fmt.Sprintf("T%02d", i), Icon: "design"}
		points[i] = PlacedPoint{Text: "p", Topic: i}
	}
	if o, why := BuildOverview(Answer{Topics: topics}, points, nil, nil, nil, nil, "T"); o != nil || why != "more than 12 topics" {
		t.Errorf("13 topics = %v,%q", o, why)
	}
	topics[12].Title = "t00" // merges with topic 0
	o, why := BuildOverview(Answer{Topics: topics}, points, nil, nil, nil, nil, "T")
	if why != "" || o == nil || len(o.Groups) != 1 || len(o.Groups[0].Topics) != Topics {
		t.Fatalf("merged 13 = %v,%q", o, why)
	}
	// Bullets with equal times keep their source order (stable sort).
	o, _ = BuildOverview(Answer{Topics: []Topic{{Title: "T"}, {Title: "T"}}},
		[]PlacedPoint{{Text: "first", Topic: 0, At: 5}, {Text: "second", Topic: 1, At: 5}},
		nil, nil, nil, nil, "T")
	if len(o.Groups[0].Topics[0].Bullets) != 2 || o.Groups[0].Topics[0].Bullets[0].Text != "first" {
		t.Errorf("stable bullet order = %+v", o.Groups[0].Topics[0].Bullets)
	}

	// Headline is clipped and dropped when equal to the title ignoring case/space.
	a = Answer{Topics: []Topic{{Title: "T"}}, Headline: "  " + strings.Repeat("h", HeadlineRunes+10) + "  "}
	o, _ = BuildOverview(a, []PlacedPoint{{Text: "p", Topic: 0}}, nil, nil, nil, nil, "T")
	if got := utf8.RuneCountInString(o.Headline); got != HeadlineRunes {
		t.Errorf("headline runes = %d, want %d (CardLine cuts to n total)", got, HeadlineRunes)
	}
	a.Headline = "  t "
	if o, _ = BuildOverview(a, []PlacedPoint{{Text: "p", Topic: 0}}, nil, nil, nil, nil, "T"); o.Headline != "" {
		t.Errorf("headline equal to title = %q, want empty", o.Headline)
	}

	// Conclusions: artifact-only anchors at artifact time; line+artifact keeps artifact;
	// uncited photo falls back to the line; uncited photo with no line or artifact is dropped.
	lineAt := map[int]float64{1: 11}
	photoAt := map[int]float64{2: 22}
	artifactAt := map[int]float64{3: 33}
	a = Answer{Topics: []Topic{{Title: "T"}}, Conclusions: []Conclusion{
		{Text: "art only", Citation: Citation{Artifact: 3}},
		{Text: "line and art", Citation: Citation{Line: 1, Artifact: 3}},
		{Text: "uncited photo with line", Citation: Citation{Line: 1, Photo: 2}},
		{Text: "uncited photo alone", Citation: Citation{Photo: 2}},
		{Text: "** **", Citation: Citation{Line: 1}},
	}}
	o, _ = BuildOverview(a, []PlacedPoint{{Text: "p", Topic: 0}}, nil, lineAt, photoAt, artifactAt, "T")
	if len(o.Conclusions) != 3 {
		t.Fatalf("conclusions = %+v", o.Conclusions)
	}
	if o.Conclusions[0].At != 33 || o.Conclusions[0].Artifact != 3 || o.Conclusions[0].Photo != 0 {
		t.Errorf("artifact conclusion = %+v", o.Conclusions[0])
	}
	if o.Conclusions[1].At != 11 || o.Conclusions[1].Artifact != 3 {
		t.Errorf("line+artifact conclusion = %+v", o.Conclusions[1])
	}
	if o.Conclusions[2].At != 11 || o.Conclusions[2].Photo != 0 {
		t.Errorf("uncited photo falls back to line = %+v", o.Conclusions[2])
	}
}

func TestArrangeTopicsEmptyAndBoundaryGroups(t *testing.T) {
	if got := ArrangeTopics(nil); len(got) != 1 || got[0].Title != "" || len(got[0].Topics) != 0 {
		t.Errorf("empty drafts = %+v", got)
	}
	// Exactly GroupedTopics named topics in two groups get named groups.
	drafts := []TopicDraft{
		draft("t1", "Beta", 10),
		draft("t2", "Alpha", 1),
		draft("t3", "beta", 5),
		draft("t4", "Alpha", 20),
	}
	g := ArrangeTopics(drafts)
	if len(g) != 2 || g[0].Title != "Alpha" || g[1].Title != "Beta" {
		t.Fatalf("grouped = %+v", g)
	}
	if g[1].Topics[0].Title != "t3" || g[1].Topics[1].Title != "t1" {
		t.Errorf("beta group topic order = %+v", g[1].Topics)
	}
	// One distinct group name disables grouping.
	one := []TopicDraft{draft("a", "G", 1), draft("b", "g", 2), draft("c", "G", 3), draft("d", "g", 4)}
	if g := ArrangeTopics(one); len(g) != 1 || g[0].Title != "" {
		t.Errorf("single distinct group = %+v", g)
	}
	// GroupsMax distinct names are kept; one more collapses to one group.
	four := []TopicDraft{draft("a", "A", 1), draft("b", "B", 2), draft("c", "C", 3), draft("d", "D", 4)}
	if g := ArrangeTopics(four); len(g) != GroupsMax {
		t.Errorf("four groups = %d, want %d", len(g), GroupsMax)
	}
	five := append(four, draft("e", "E", 5))
	if g := ArrangeTopics(five); len(g) != 1 || g[0].Title != "" {
		t.Errorf("five groups = %+v, want one untitled group", g)
	}
	// A topic with no bullets sorts first at 0.
	mixed := []TopicDraft{
		{Topic: CardTopic{Title: "empty"}, Group: ""},
		draft("late", "", 10),
	}
	if g := ArrangeTopics(mixed); g[0].Topics[0].Title != "empty" || g[0].Topics[1].Title != "late" {
		t.Errorf("empty-bullet topic order = %+v", g[0].Topics)
	}
	if FirstAt(CardTopic{}) != 0 {
		t.Error("FirstAt of empty topic must be 0")
	}
}

func TestNormalizeOverviewRegroupAndConclusions(t *testing.T) {
	o := &Overview{
		Conclusions: []CardConclusion{{Text: "c", At: 1}},
		Groups: []CardGroup{
			{Title: "G1", Topics: []CardTopic{{Title: "empty"}, {Title: "t1", Bullets: []CardBullet{{Text: "b1", At: 2}}}}},
			{Title: "G2", Topics: []CardTopic{{Title: "empty2"}}},
		},
	}
	out := NormalizeOverview(o)
	if out == nil || len(out.Groups) != 1 || out.Groups[0].Title != "" || len(out.Groups[0].Topics) != 1 {
		t.Fatalf("normalized = %+v", out)
	}
	if len(out.Conclusions) != 1 {
		t.Errorf("conclusions should be kept: %+v", out.Conclusions)
	}
	// Empty conclusions become nil.
	o = &Overview{
		Conclusions: []CardConclusion{},
		Groups:      []CardGroup{{Title: "G", Topics: []CardTopic{{Title: "t", Bullets: []CardBullet{{Text: "b"}}}}}},
	}
	out = NormalizeOverview(o)
	if out == nil || out.Conclusions != nil {
		t.Errorf("empty conclusions = %#v", out)
	}
	// Topics left with no bullets normalize to nil even with conclusions present.
	empty := &Overview{Conclusions: []CardConclusion{{Text: "c"}}, Groups: []CardGroup{{Topics: []CardTopic{{Title: "x"}}}}}
	if NormalizeOverview(empty) != nil {
		t.Error("overview without bullets must normalize to nil")
	}
	// Four surviving named-group topics regroup into two named groups again.
	o = &Overview{Groups: []CardGroup{
		{Title: "Alpha", Topics: []CardTopic{{Title: "a1", Bullets: []CardBullet{{At: 3}}}, {Title: "empty"}}},
		{Title: "Beta", Topics: []CardTopic{{Title: "b1", Bullets: []CardBullet{{At: 1}}}}},
		{Title: "alpha", Topics: []CardTopic{{Title: "a2", Bullets: []CardBullet{{At: 2}}}}},
		{Title: "Beta", Topics: []CardTopic{{Title: "b2", Bullets: []CardBullet{{At: 4}}}}},
	}}
	out = NormalizeOverview(o)
	if len(out.Groups) != 2 || out.Groups[0].Title != "Beta" || out.Groups[1].Title != "Alpha" {
		t.Errorf("regrouped = %+v", out.Groups)
	}
	if out.Groups[0].Topics[0].Title != "b1" || out.Groups[1].Topics[0].Title != "a2" {
		t.Errorf("regrouped topics = %+v", out.Groups)
	}
}

func TestTextHelpersBoundaries(t *testing.T) {
	// Speaker markers: spaces and optional ? allowed; multiple ? or non-digit rejected.
	cases := map[string]string{
		"〔S2〕":      "",
		"〔 s2 ? 〕":  "",
		"〔S12〕":     "",
		"〔S2??〕":    "〔S2??〕",
		"〔Persona〕": "〔Persona〕",
		"〔S0〕":      "",
		"a〔S1?〕b":   "ab",
	}
	for in, want := range cases {
		if got := StripSpeakerMarkers(in); got != want {
			t.Errorf("StripSpeakerMarkers(%q) = %q, want %q", in, got, want)
		}
	}
	if got := StripMarks("**a**〔S1〕**b**"); got != "ab" {
		t.Errorf("StripMarks = %q", got)
	}
	// ClipAtMost: at most n runes including the ellipsis; n==1 yields just the ellipsis.
	if got := ClipAtMost("abc", 3); got != "abc" {
		t.Errorf("ClipAtMost at limit = %q", got)
	}
	if got := ClipAtMost("abcd", 3); got != "ab…" {
		t.Errorf("ClipAtMost cut = %q, want ab…", got)
	}
	if got := ClipAtMost("abc", 1); got != "…" {
		t.Errorf("ClipAtMost n=1 = %q, want …", got)
	}
	// CardLine strips marks before clipping.
	if got := CardLine(" **ab** cd ", 4); got != "ab …" {
		t.Errorf("CardLine = %q, want %q", got, "ab …")
	}
	// TopicIcon accepts every listed icon and falls back to general.
	for _, icon := range TopicIcons {
		if got := TopicIcon(" " + strings.ToUpper(icon) + " "); got != icon {
			t.Errorf("TopicIcon(%q) = %q", icon, got)
		}
	}
	if got := TopicIcon(""); got != "general" {
		t.Errorf("TopicIcon empty = %q", got)
	}
}

func TestStrongTextEdges(t *testing.T) {
	// Unclosed mark is dropped, words kept.
	if text, strong := StrongText("a **b", 100); text != "a b" || len(strong) != 0 {
		t.Errorf("unclosed mark = %q %v", text, strong)
	}
	// Punctuation edges move outside; allowed figure/name punctuation stays inside.
	if text, strong := StrongText("**hello!** tail", 100); text != "hello! tail" || len(strong) != 1 || strong[0] != "hello" {
		t.Errorf("punct edge = %q %v", text, strong)
	}
	for _, in := range []string{"40%", "#3", "@Ada", "-5", "a&b"} {
		_, strong := StrongText("**"+in+"** tail", 100)
		if len(strong) != 1 || strong[0] != in {
			t.Errorf("allowed edge %q strong = %v", in, strong)
		}
	}
	// A mark equal to the whole text is not bolded.
	if text, strong := StrongText("**hello**", 100); text != "hello" || len(strong) != 0 {
		t.Errorf("whole-text mark = %q %v", text, strong)
	}
	// A mark longer than StrongRunes is dropped; exactly StrongRunes is kept.
	long := strings.Repeat("x", StrongRunes+1)
	if _, strong := StrongText("**"+long+"**", 100); len(strong) != 0 {
		t.Errorf("long mark = %v", strong)
	}
	exact := strings.Repeat("y", StrongRunes)
	if _, strong := StrongText("**"+exact+"** tail", 100); len(strong) != 1 || strong[0] != exact {
		t.Errorf("exact-length mark = %v", strong)
	}
	// At most StrongMax marks are kept.
	if _, strong := StrongText("**a** **b** **c**", 100); len(strong) != StrongMax {
		t.Errorf("max marks = %v", strong)
	}
	// An earlier copy of the same figure makes the later mark ambiguous.
	if _, strong := StrongText("42 then **42**", 100); len(strong) != 0 {
		t.Errorf("earlier copy mark = %v", strong)
	}
	if _, strong := StrongText("**42** then 42", 100); len(strong) != 1 || strong[0] != "42" {
		t.Errorf("first copy mark = %v", strong)
	}
	// A cut reaching a mark drops the mark; text is cut to n runes with ellipsis.
	text, strong := StrongText("**abcdef**", 4)
	if text != "abc…" || len(strong) != 0 {
		t.Errorf("cut mark = %q %v", text, strong)
	}
	// Spaces inside a mark are normalized and stay bolded.
	text, strong = StrongText("** hello   world ** tail", 100)
	if text != "hello world tail" || len(strong) != 1 || strong[0] != "hello world" {
		t.Errorf("spaced mark = %q %v", text, strong)
	}
	// StrongEdge classification.
	for _, r := range []rune{' ', '\t', '!', ',', '.', '_'} {
		if !StrongEdge(r) {
			t.Errorf("StrongEdge(%q) = false, want true", r)
		}
	}
	for _, r := range []rune{'a', '9', '%', '‰', '‱', '#', '@', '&', '-'} {
		if StrongEdge(r) {
			t.Errorf("StrongEdge(%q) = true, want false", r)
		}
	}
	// StrongSpans skips empty and missing entries and advances past each match.
	spans := StrongSpans("abc abc", []string{"", "zzz", "abc", "abc"})
	if len(spans) != 2 || spans[0] != [2]int{0, 3} || spans[1] != [2]int{4, 7} {
		t.Errorf("spans = %v", spans)
	}
	if spans := StrongSpans("abc", nil); len(spans) != 0 {
		t.Errorf("no strong spans = %v", spans)
	}
	// CardMarkdown bolds found spans and escapes stars everywhere.
	if got := CardMarkdown("a*b c*d", []string{"c"}); got != `a\*b **c**\*d` {
		t.Errorf("CardMarkdown = %q", got)
	}
	if got := EscapeStars("**x*"); got != `\*\*x\*` {
		t.Errorf("EscapeStars = %q", got)
	}
}

func TestSameTextAndFiguresEdges(t *testing.T) {
	if got := SameText("ship 1", "ship 2"); got != 0 {
		t.Errorf("figure mismatch = %v", got)
	}
	if got := SameText("1 then 2", "2 then 1"); got != 0 {
		t.Errorf("figure order mismatch = %v", got)
	}
	if got := SameText("**ship** it", "ship it"); got < 0.99 {
		t.Errorf("marks should not matter: %v", got)
	}
	if got := SameText("发货", "发货"); got < 0.99 {
		t.Errorf("CJK identical = %v", got)
	}
	if got := SameText("a", "a"); got != 0 {
		t.Errorf("single-letter text has no bigrams: %v", got)
	}
	if got := SameText("ship", ""); got != 0 {
		t.Errorf("one empty = %v", got)
	}
	if SameText("the quick brown fox", "the quick red fox") != SameText("the quick red fox", "the quick brown fox") {
		t.Error("SameText must be symmetric")
	}
	for _, pair := range [][2]string{
		{"the quick brown fox", "the quick red fox"},
		{"alpha beta gamma", "alpha beta delta"},
		{"same", "same"},
	} {
		if got := SameText(pair[0], pair[1]); got < 0 || got > 1 {
			t.Errorf("SameText(%q,%q) = %v out of [0,1]", pair[0], pair[1], got)
		}
	}
	if got := FiguresOf(""); len(got) != 0 {
		t.Errorf("FiguresOf empty = %v", got)
	}
	if got := FiguresOf("v1.2.3"); strings.Join(got, ",") != "1,2,3" {
		t.Errorf("FiguresOf version = %v", got)
	}
	if got := FiguresOf("a١٢b"); len(got) != 1 || got[0] != "١٢" {
		t.Errorf("FiguresOf unicode digits = %v", got)
	}
}

func TestSpreadNSmallCaps(t *testing.T) {
	if got := SpreadN([]int{1, 2, 3}, -1); got != nil {
		t.Errorf("negative cap = %v, want nil", got)
	}
	if got := SpreadN([]int{1, 2, 3}, 3); len(got) != 3 || got[0] != 1 || got[2] != 3 {
		t.Errorf("cap at length = %v", got)
	}
	if got := SpreadN([]int{1, 2, 3, 4}, 2); len(got) != 2 || got[0] != 1 || got[1] != 4 {
		t.Errorf("cap 2 = %v, want endpoints", got)
	}
	// Index 0 for an empty slice stays empty.
	if got := SpreadN([]int{}, 3); len(got) != 0 {
		t.Errorf("empty spread = %v", got)
	}
}

func TestLineWeightPersonaAndSpeaker(t *testing.T) {
	plain := Line{Text: "abc"}
	if got := LineWeight(plain); got != 19 {
		t.Errorf("plain weight = %d, want 19", got)
	}
	speaker := Line{Text: "abc", Speaker: "s12", Unsure: true}
	if got := LineWeight(speaker); got != 19+len("S12?")+3 {
		t.Errorf("speaker weight = %d", got)
	}
	both := Line{Text: "abc", Speaker: "s1", Persona: true}
	if got := LineWeight(both); got != 19+len("Persona")+3 {
		t.Errorf("persona weight = %d, Persona must win", got)
	}
	if got := SpeakerTag("s2", false); got != "S2" {
		t.Errorf("SpeakerTag = %q", got)
	}
}

func TestBuildReferencesAndRenderReferenceEdges(t *testing.T) {
	refs := BuildReferences([]ReferenceSource{
		{N: 1, Kind: ArtifactLink, URL: "https://e/x", Sharer: "Ann", At: 5, UnreadableReason: "bad"},
		{N: 2, Kind: ArtifactImage, Title: "Shot", HasImage: true, At: 6},
	}, map[int]bool{1: true})
	if len(refs) != 2 || refs[0].Title != "https://e/x" || !refs[0].Cited || refs[1].Cited || !refs[1].HasImage {
		t.Fatalf("refs = %+v", refs)
	}
	m := &Minutes{Title: "T", When: "W",
		References: []MinutesReference{
			{N: 1, Kind: ArtifactLink, Title: "Spec [v2]", URL: "https://e/x", Sharer: "Ann", UnreadableReason: "bad"},
			{N: 2, Kind: ArtifactImage, Title: "Shot"},
			{N: 3, Kind: ArtifactDoc},
		}}
	got := RenderMinutes(m, b24bOpts(nil))
	for _, want := range []string{
		"- [M1] [Spec \\[v2\\]](https://e/x) (Ann) — unreadable: bad",
		"- [M2] Shot",
		"- [M3]  [M3]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("render missing %q\n%s", want, got)
		}
	}
	// Named material reference inside an item when the reference has a title.
	m2 := &Minutes{Title: "T", When: "W", Points: []BuiltPoint{{Text: "p", At: 1, Photo: 2, Artifact: 1}},
		References: []MinutesReference{{N: 1, Kind: ArtifactDoc, Title: "Spec"}}}
	got = RenderMinutes(m2, b24bOpts(nil))
	if !strings.Contains(got, "p [P2] [M1] Spec") {
		t.Errorf("photo+artifact suffix wrong:\n%s", got)
	}
}

func TestRenderOverviewAndDebatesBoundaries(t *testing.T) {
	// Unknown debate status renders no status suffix; settled without outcome renders no outcome.
	list := []StoredDebate{
		{Question: "Open Q", Status: DebateOpen, Positions: []StoredPosition{{Stance: "a", At: 1}}},
		{Question: "Settled no outcome", Status: DebateSettled, Positions: []StoredPosition{{Stance: "b", At: 2}}},
		{Question: "Odd", Status: DebateStatus("odd"), Positions: []StoredPosition{{Stance: "c", At: 3}},
			Outcome: &StoredOutcome{Text: "x", At: 4}},
	}
	var b strings.Builder
	opts := DebateRenderOptions{
		Labels: DebateLabels{Heading: "Disagreements", StatusOpen: " (open)", StatusSettled: " (settled)", Outcome: "Outcome: "},
		Clock:  func(s float64) string { return fmt.Sprintf("[%02d] ", int(s)) },
		Esc:    func(s string) string { return strings.ToUpper(s) },
		Who:    func(p StoredPosition) string { return " by " + p.Stance },
	}
	RenderDebatesMarkdown(&b, list, opts)
	got := b.String()
	if !strings.Contains(got, "### OPEN Q (open)\n") || !strings.Contains(got, "### SETTLED NO OUTCOME (settled)\n") {
		t.Errorf("debates render:\n%s", got)
	}
	if strings.Contains(got, "Outcome:") {
		t.Errorf("outcome must not render without settled outcome text:\n%s", got)
	}
	if !strings.Contains(got, "### ODD\n") {
		t.Errorf("unknown status must have no suffix:\n%s", got)
	}
	var empty strings.Builder
	RenderDebatesMarkdown(&empty, nil, opts)
	if empty.Len() != 0 {
		t.Errorf("empty debates wrote %q", empty.String())
	}

	// Overview: single group uses ## for the topic; debates before topics; AI note last.
	m := &Minutes{
		Title: "T", When: "W",
		Overview: &Overview{
			Headline:    "H",
			Conclusions: []CardConclusion{{Text: "c*1", Strong: []string{"c*1"}, At: 1}},
			Groups: []CardGroup{{Title: "", Topics: []CardTopic{{Title: "Topic", Bullets: []CardBullet{
				{Text: "b", At: 2, Who: "Ann"}, {Text: "d", At: 3, Decision: true},
			}}}}},
		},
		Debates: []StoredDebate{{Question: "Q", Status: DebateOpen, Positions: []StoredPosition{{Stance: "s", At: 1}}}},
		Partial: true, MaterialsTruncated: true,
	}
	opts2 := b24bOpts(EscapeStars)
	got = RenderOverview(m, opts2)
	for _, want := range []string{"\n## Topic\n", "\n## Debates\n", "(Ann)", "Decided: d", "> Partial", "> Materials truncated", "*AI note*"} {
		if !strings.Contains(got, want) {
			t.Errorf("overview missing %q\n%s", want, got)
		}
	}
	if strings.HasSuffix(got, "\n") {
		t.Error("overview must trim trailing newline")
	}
	if strings.Index(got, "## Debates") > strings.Index(got, "## Topic") {
		t.Errorf("debates must come before topics:\n%s", got)
	}
	if !strings.HasSuffix(got, "*AI note*") {
		t.Errorf("AI note must be last:\n%s", got)
	}
}

func TestBuildDebatesEdgeBranches(t *testing.T) {
	lines := map[int]Line{
		1: {N: 1, At: 10, End: 5, Text: "short", UnreliableTiming: true},
		2: {N: 2, At: 20, End: 25, Text: "b"},
		3: {N: 3, At: 30, End: 35, Text: "c"},
		4: {N: 4, At: 40, End: 45, Text: "d"},
		5: {N: 5, At: 50, End: 55, Text: "e"},
	}
	raw := []Debate{
		// Blank question dropped; duplicate question (case-insensitive after strip) kept once.
		{Question: "**  **", Positions: []DebatePosition{{Stance: "a", Line: 1}, {Stance: "b", Line: 2}}},
		{Question: "**Q?**", Positions: []DebatePosition{
			{Stance: "A", Line: 1}, {Stance: "A", Line: 2}, // duplicate stance
			{Stance: " ", Line: 3},                                                                         // blank stance
			{Stance: "B", Line: 2}, {Stance: "C", Line: 3}, {Stance: "D", Line: 4}, {Stance: "E", Line: 5}, // over cap
		}, Status: DebateStatus(" **SETTLED** "), Outcome: &DebateOutcome{Text: " **done** ", Line: 2}},
		{Question: "q?", Positions: []DebatePosition{{Stance: "x", Line: 1}, {Stance: "y", Line: 2}}},
		// Settled with blank outcome text downgrades to open.
		{Question: "blank outcome", Status: DebateSettled, Positions: []DebatePosition{{Stance: "x", Line: 1}, {Stance: "y", Line: 2}},
			Outcome: &DebateOutcome{Text: "** **", Line: 1}},
		// Settled with nil outcome downgrades to open.
		{Question: "nil outcome", Status: DebateSettled, Positions: []DebatePosition{{Stance: "x", Line: 1}, {Stance: "y", Line: 2}}},
	}
	got := BuildDebates(raw, lines, []int{2, 2, 1}, func(w string) string { return w }, true, false)
	// First question has 2 valid positions (lines 1, 2) -> kept; duplicate q? dropped; blank/nil outcome kept as open.
	if len(got) != 3 {
		t.Fatalf("debates = %d, want 3: %+v", len(got), got)
	}
	byQ := map[string]StoredDebate{}
	for _, d := range got {
		byQ[d.Question] = d
	}
	q := byQ["Q?"]
	if q.Status != DebateSettled || q.Outcome == nil || q.Outcome.Text != "done" || q.Outcome.At != 20 {
		t.Errorf("settled debate = %+v outcome=%+v", q, q.Outcome)
	}
	// decisionLines has duplicate line 2: first index 0 wins; line 2 -> index 0.
	if q.Outcome.Decision == nil || *q.Outcome.Decision != 0 {
		t.Errorf("decision link = %+v, want 0", q.Outcome.Decision)
	}
	if len(q.Positions) != DebatePosMax {
		t.Errorf("positions = %d, want cap %d", len(q.Positions), DebatePosMax)
	}
	// Positions sorted by At: line 1 (10s) then line 2 (20s); End<At clamped to At; Est set.
	if q.Positions[0].Stance != "A" || q.Positions[0].At != 10 || q.Positions[1].Stance != "B" {
		t.Errorf("positions = %+v", q.Positions)
	}
	if q.Positions[0].Span == nil || *q.Positions[0].Span != (Span{10, 10}) || !q.Positions[0].Est {
		t.Errorf("clamped span/est = %+v %v", q.Positions[0].Span, q.Positions[0].Est)
	}
	// numbered=false leaves holder and supporting lines out.
	if q.Positions[0].SaidBy != "" || q.Positions[0].Also != nil {
		t.Errorf("numbered=false filled holder/also: %+v", q.Positions[0])
	}
	if byQ["blank outcome"].Status != DebateOpen || byQ["blank outcome"].Outcome != nil {
		t.Errorf("blank outcome = %+v", byQ["blank outcome"])
	}
	if byQ["nil outcome"].Status != DebateOpen || byQ["nil outcome"].Outcome != nil {
		t.Errorf("nil outcome = %+v", byQ["nil outcome"])
	}
}

func TestDebateNotesForMergeEdges(t *testing.T) {
	if got := DebateNotesForMerge(Answer{Debates: []Debate{{Question: "Q"}}}, nil, nil, 0); got != nil {
		t.Errorf("limit 0 = %+v", got)
	}
	if got := DebateNotesForMerge(Answer{}, nil, nil, 3); got != nil {
		t.Errorf("empty = %+v", got)
	}
	lines := map[int]int{1: 0, 2: 1, 3: 2}
	lineByN := map[int]Line{
		1: {N: 1, At: 0, Speaker: "s1"},
		2: {N: 2, At: 10, Speaker: "s2", Unsure: true},
		3: {N: 3, At: 20},
	}
	raw := Answer{Debates: []Debate{
		{Question: " **Q1** ", Topic: " **T** ", Status: DebateSettled,
			Positions: []DebatePosition{
				{Stance: " **A** ", Line: 1, Who: " **Ann** ", Holder: " s1 ", Also: []DebateAlso{
					{Line: 1}, {Line: 99}, {Line: 2, Holder: "s2?"}, {Line: 2}, {Line: 3, Holder: "S9"},
				}},
				{Stance: "B", Line: 2, Holder: "x"},
				{Stance: "C", Line: 3},
				{Stance: "D", Line: 3},
				{Stance: "E", Line: 3}, // over DebatePosMax
			},
			Outcome: &DebateOutcome{Text: " **done** ", Line: 2}},
		{Question: "", Positions: []DebatePosition{{Stance: "x", Line: 1}}},
		{Question: "No positions", Positions: []DebatePosition{{Stance: "x", Line: 99}}},
		{Question: "Open outcome", Status: DebateSettled, Outcome: &DebateOutcome{Text: "o", Line: 99},
			Positions: []DebatePosition{{Stance: "x", Line: 1}}},
	}}
	got := DebateNotesForMerge(raw, lines, lineByN, 2)
	if len(got) != 2 {
		t.Fatalf("debates = %d, want 2: %+v", len(got), got)
	}
	d := got[0]
	if d.Question != "Q1" || d.Topic != "T" || !d.Settled || d.OutcomeText != "done" || d.OutcomeLine != 2 {
		t.Errorf("debate0 = %+v", d)
	}
	if len(d.Positions) != DebatePosMax {
		t.Errorf("positions = %d, want cap %d", len(d.Positions), DebatePosMax)
	}
	p0 := d.Positions[0]
	if p0.Stance != "A" || p0.Who != "Ann" || p0.Speaker != "S1" || p0.Holder != "S1" {
		t.Errorf("position0 = %+v", p0)
	}
	if len(p0.Also) != DebateAlsoMax || p0.Also[0].Line != 2 || p0.Also[0].Speaker != "S2?" || p0.Also[0].Holder != "S2" || p0.Also[1].Line != 3 {
		t.Errorf("also = %+v", p0.Also)
	}
	// Invalid holder parses to empty.
	if got[1].Question != "Open outcome" || got[1].Settled || got[1].OutcomeText != "" {
		t.Errorf("open outcome = %+v", got[1])
	}
	// limit=1 keeps the earliest by chunk position.
	if one := DebateNotesForMerge(raw, lines, lineByN, 1); len(one) != 1 || one[0].Question != "Q1" {
		t.Errorf("limit 1 = %+v", one)
	}
}

func TestDebateHelpersEdges(t *testing.T) {
	// ParseModelHolder boundaries.
	holderCases := map[string]SpeakerID{
		"S2": "s2", "s2?": "s2", " S2 ? ": "s2", "S10": "s10", "S123456789": "s123456789",
		"S1234567890": "", "S0": "", "S": "", "S 2": "", "s1a": "", "?S1": "", "S1??": "", "SS": "", "1S": "", "S1?": "s1",
	}
	for raw, want := range holderCases {
		if got := ParseModelHolder(raw); got != want {
			t.Errorf("ParseModelHolder(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := FormatPromptSpeaker("", true); got != "" {
		t.Errorf("empty speaker unsure = %q, want empty", got)
	}
	if got := FormatPromptSpeaker("s3", true); got != "S3?" {
		t.Errorf("unsure speaker = %q", got)
	}

	// ClearDebateAttribution keeps span/est/saidBy/also/who and clears attribution.
	list := []StoredDebate{{Positions: []StoredPosition{{
		Stance: "s", At: 1, Span: &Span{1, 2}, Est: true, Over: map[SpeakerID]float64{"s1": 1},
		SaidBy: "s1", Speaker: "s2", SpeakerUnsure: true, Who: "Ann",
		Also: []StoredAlso{{At: 2, Span: &Span{2, 3}, Est: true, Over: map[SpeakerID]float64{"s1": 1}, SaidBy: "s2", Speaker: "s1", SpeakerUnsure: true}},
	}}}}
	ClearDebateAttribution(list)
	p := list[0].Positions[0]
	if p.Over != nil || p.Speaker != "" || p.SpeakerUnsure || p.Span == nil || !p.Est || p.SaidBy != "s1" || p.Who != "Ann" {
		t.Errorf("position after attribution clear = %+v", p)
	}
	if len(p.Also) != 1 || p.Also[0].Over != nil || p.Also[0].Speaker != "" || p.Also[0].SpeakerUnsure || p.Also[0].Span == nil || p.Also[0].SaidBy != "s2" {
		t.Errorf("also after attribution clear = %+v", p.Also)
	}
	ClearDebateSpeakerData(list)
	p = list[0].Positions[0]
	if p.Span != nil || p.Est || p.Over != nil || p.SaidBy != "" || p.Speaker != "" || p.SpeakerUnsure || p.Also != nil || p.Stance != "s" || p.Who != "Ann" {
		t.Errorf("position after speaker clear = %+v", p)
	}

	// RemapDebateDecisions: negative/out-of-range/removed links become nil; others move.
	idx := func(v int) *int { return &v }
	debates := []StoredDebate{
		{Outcome: nil},
		{Outcome: &StoredOutcome{Text: "no link"}},
		{Outcome: &StoredOutcome{Text: "move", Decision: idx(0)}},
		{Outcome: &StoredOutcome{Text: "removed", Decision: idx(1)}},
		{Outcome: &StoredOutcome{Text: "oob", Decision: idx(9)}},
		{Outcome: &StoredOutcome{Text: "neg", Decision: idx(-1)}},
	}
	RemapDebateDecisions(debates, []int{2, -1})
	if debates[0].Outcome != nil || debates[1].Outcome.Decision != nil {
		t.Error("nil outcomes must stay untouched")
	}
	if debates[2].Outcome.Decision == nil || *debates[2].Outcome.Decision != 2 {
		t.Errorf("remapped decision = %v, want 2", debates[2].Outcome.Decision)
	}
	for i := 3; i < len(debates); i++ {
		if debates[i].Outcome.Decision != nil {
			t.Errorf("debate %d decision should be nil, got %d", i, *debates[i].Outcome.Decision)
		}
	}

	// Stable sorts keep equal keys in order.
	positions := []StoredPosition{{Stance: "a", At: 5}, {Stance: "b", At: 1}, {Stance: "c", At: 5}}
	SortPositionsByAt(positions)
	if positions[0].Stance != "b" || positions[1].Stance != "a" || positions[2].Stance != "c" {
		t.Errorf("sorted positions = %+v", positions)
	}
	ds := []StoredDebate{{Question: "a", At: 5}, {Question: "b", At: 1}, {Question: "c", At: 5}}
	SortDebatesByAt(ds)
	if ds[0].Question != "b" || ds[1].Question != "a" || ds[2].Question != "c" {
		t.Errorf("sorted debates = %+v", ds)
	}
}
