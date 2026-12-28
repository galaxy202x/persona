package recapalgo

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func rbLines() []Line {
	return []Line{
		{N: 1, At: 0, Text: "Ann: ship the release"},
		{N: 2, At: 60, Text: "Bo: review the patch"},
		{N: 3, At: 120, Text: "Ann: done"},
	}
}

func TestRecapLinesOrderingBoundariesAndNoMutation(t *testing.T) {
	// Equal starts order by N; the caller's slice stays untouched.
	segs := []Segment{
		{Start: 10, End: 20, N: 9, Text: "  second\tby N "},
		{Start: 10, End: 15, N: 2, Text: "first by N"},
		{Start: 0, End: 0, Text: "at zero"},
		{Start: 30, End: 25, Text: "end below start"},
	}
	before := append([]Segment(nil), segs...)
	lines, to := RecapLines(segs, 30, true)
	if to != 30 {
		t.Fatalf("to = %v, want 30", to)
	}
	if len(lines) != 4 {
		t.Fatalf("lines = %+v, want 4", lines)
	}
	// Start 0 first; the two at Start 10 sorted by N (2 then 9); Start 30 kept at the boundary.
	if lines[0].N != 1 || lines[0].Text != "at zero" {
		t.Errorf("line0 = %+v", lines[0])
	}
	if lines[1].N != 2 || lines[1].Text != "first by N" {
		t.Errorf("line1 = %+v", lines[1])
	}
	if lines[2].N != 9 || lines[2].Text != "second by N" {
		t.Errorf("line2 = %+v", lines[2])
	}
	if lines[3].N != 4 || lines[3].End != 30 {
		t.Errorf("line3 = %+v, want fallback N=4 and clamped End=30", lines[3])
	}
	for i := range segs {
		if segs[i] != before[i] {
			t.Fatalf("input segment %d mutated: %+v vs %+v", i, segs[i], before[i])
		}
	}

	// Without coverage, to extends to the furthest start/end, including past baseTo.
	_, to = RecapLines([]Segment{{Start: 5, End: 100}, {Start: 200, End: 150}}, 10, false)
	if to != 200 {
		t.Errorf("uncovered to = %v, want 200", to)
	}
	// With coverage, to never extends beyond baseTo.
	_, to = RecapLines([]Segment{{Start: 500, End: 600}}, 10, true)
	if to != 10 {
		t.Errorf("covered to = %v, want baseTo 10", to)
	}
	// Empty input returns nil lines.
	if ls, to := RecapLines(nil, 5, true); ls != nil || to != 5 {
		t.Errorf("empty = %v,%v", ls, to)
	}
}

func TestDayChunksHeldGapBoundariesAndHashFields(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	// Empty input produces no chunks.
	if cs := DayChunks(nil, start, time.UTC, 3600, nil); cs != nil {
		t.Fatalf("empty lines produced %+v", cs)
	}

	// A held gap touching the chunk end (From == until) does not hold it.
	lines := []Line{{N: 1, At: 60, Text: "one"}}
	if cs := DayChunks(lines, start, time.UTC, 3600, []Gap{{From: 3600, To: 4000}}); !cs[0].Finished {
		t.Error("gap starting at the chunk end must not hold the chunk")
	}
	// A held gap ending at the chunk start (To == from) does not hold it either.
	if cs := DayChunks(lines, start, time.UTC, 3600, []Gap{{From: -100, To: 0}}); !cs[0].Finished {
		t.Error("gap ending at the chunk start must not hold the chunk")
	}
	// A held gap overlapping inside holds it.
	if cs := DayChunks(lines, start, time.UTC, 3600, []Gap{{From: -10, To: 1}}); cs[0].Finished {
		t.Error("gap overlapping the chunk start must hold it")
	}
	// Coverage ending before the hour end leaves it unfinished.
	if cs := DayChunks(lines, start, time.UTC, 1800, nil); cs[0].Finished {
		t.Error("coverage short of the hour end must leave the chunk unfinished")
	}
	if cs := DayChunks(lines, start, time.UTC, 1800, nil); cs[0].End != 1800 {
		t.Errorf("End = %v, want min(to, hour end) = 1800", cs[0].End)
	}

	// The hash covers N, At and Text only; speaker, unsure and End do not change it.
	base := []Line{{N: 1, At: 60, End: 90, Text: "hello", Speaker: "s1", Unsure: true}}
	h0 := DayChunks(base, start, time.UTC, 3600, nil)[0].Hash
	changedMeta := []Line{{N: 1, At: 60, End: 120, Text: "hello", Speaker: "s9", Unsure: false}}
	if got := DayChunks(changedMeta, start, time.UTC, 3600, nil)[0].Hash; got != h0 {
		t.Errorf("hash changed on speaker/end only: %q vs %q", got, h0)
	}
	for label, line := range map[string]Line{
		"N":    {N: 2, At: 60, Text: "hello"},
		"At":   {N: 1, At: 61, Text: "hello"},
		"Text": {N: 1, At: 60, Text: "hellO"},
	} {
		got := DayChunks([]Line{line}, start, time.UTC, 3600, nil)[0].Hash
		if got == h0 {
			t.Errorf("hash must change when %s changes", label)
		}
		if len(got) != 32 {
			t.Errorf("hash length = %d, want 32", len(got))
		}
	}

	// Same-hour split End is the next chunk's first line At, even past coverage.to.
	big := strings.Repeat("a", 6000)
	two := []Line{{N: 1, At: 10, Text: big}, {N: 2, At: 20, Text: big}}
	cs := DayChunks(two, start, time.UTC, 15, nil)
	if len(cs) != 2 {
		t.Fatalf("chunks = %d, want 2", len(cs))
	}
	if cs[0].End != 20 {
		t.Errorf("same-hour continuation End = %v, want next line At 20", cs[0].End)
	}
	if cs[1].End != 15 {
		t.Errorf("last chunk End = %v, want min(to, hour end) = 15", cs[1].End)
	}
}

func TestSelectChunksBoundaryAndNoMutation(t *testing.T) {
	mk := func(n int) []Chunk {
		out := make([]Chunk, n)
		for i := range out {
			out[i] = Chunk{Hash: fmt.Sprintf("h%03d", i)}
		}
		return out
	}
	// At the cap the input slice is returned as is and not partial.
	exact := mk(MaxChunks)
	got, partial := SelectChunks(exact)
	if partial || len(got) != MaxChunks {
		t.Fatalf("exact cap: partial=%v len=%d", partial, len(got))
	}
	// One over the cap: first KeepFirst and the newest (MaxChunks-KeepFirst), order kept.
	over := mk(MaxChunks + 1)
	before := append([]Chunk(nil), over...)
	got, partial = SelectChunks(over)
	if !partial || len(got) != MaxChunks {
		t.Fatalf("over cap: partial=%v len=%d", partial, len(got))
	}
	wantIdx := func(i int) int {
		if i < KeepFirst {
			return i
		}
		return len(over) - (MaxChunks - KeepFirst) + (i - KeepFirst)
	}
	for i, c := range got {
		if c.Hash != over[wantIdx(i)].Hash {
			t.Errorf("kept[%d] = %s, want %s", i, c.Hash, over[wantIdx(i)].Hash)
		}
	}
	for i := range over {
		if over[i].Hash != before[i].Hash {
			t.Fatalf("input chunk %d mutated", i)
		}
	}
	// Empty input returns empty and not partial.
	if got, partial := SelectChunks(nil); partial || len(got) != 0 {
		t.Errorf("empty select = %v,%v", got, partial)
	}
}

func TestGapsWithinAndPendingBoundaries(t *testing.T) {
	gaps := []Gap{
		{From: 0, To: 10, Reason: GapPaused},
		{From: 5, To: 5, Reason: GapLost}, // zero width inside the window is kept
		{From: 10, To: 20, Reason: GapInterrupted},
		{From: 20, To: 30, Reason: GapPending},
	}
	before := append([]Gap(nil), gaps...)
	got := GapsWithin(gaps, 10, 20)
	// Touching edges are excluded; the zero-width gap at 5 is outside [10,20).
	if len(got) != 1 || got[0].From != 10 || got[0].To != 20 || got[0].Reason != GapInterrupted {
		t.Fatalf("GapsWithin(10,20) = %+v", got)
	}
	for i := range gaps {
		if gaps[i] != before[i] {
			t.Fatalf("input gap %d mutated", i)
		}
	}
	// A zero-width gap strictly inside the window survives.
	got = GapsWithin([]Gap{{From: 5, To: 5, Reason: GapLost}}, 0, 10)
	if len(got) != 1 || got[0].From != 5 || got[0].To != 5 {
		t.Errorf("zero-width gap inside window = %+v", got)
	}
	// Equal window bounds include nothing.
	if got := GapsWithin(gaps, 10, 10); len(got) != 0 {
		t.Errorf("empty window = %+v", got)
	}

	if p := PendingGaps([]Gap{{From: 0, To: 1, Reason: GapPaused}}, true); p != nil {
		t.Errorf("no pending gaps = %+v, want nil", p)
	}
	p := PendingGaps(gaps, true)
	if len(p) != 1 || p[0].From != 20 || p[0].To != 30 {
		t.Errorf("pending = %+v", p)
	}
	if p := PendingGaps(nil, true); p != nil {
		t.Errorf("nil gaps = %+v", p)
	}
}

func TestChunkNotesLimitsAndBounds(t *testing.T) {
	c := Chunk{Hash: "h", Lines: []Line{
		{N: 1, At: 10, Text: "one", Speaker: "s1"},
		{N: 2, At: 10, Text: "two", Speaker: "s2"},
		{N: 3, At: 30, Text: "three"},
	}}
	// Entries and actions are capped after filtering.
	var entries []AnswerEntry
	for i := 0; i < NoteEntries+4; i++ {
		entries = append(entries, AnswerEntry{
			FromLine: 2, ToLine: 2, Kind: EntryKind("outside"),
			Points: []AnswerPoint{{Line: 1, Text: fmt.Sprintf("p%d", i)}},
		})
	}
	var actions []AnswerAction
	for i := 0; i < NoteActions+4; i++ {
		actions = append(actions, AnswerAction{Line: 1, What: fmt.Sprintf("a%d", i), Who: " Ann ", By: " Fri ", DueDate: " 2026-01-16 "})
	}
	n := ChunkNotes(Answer{Summary: strings.Repeat("s", NoteSummaryRunes+20), Entries: entries, Actions: actions}, c)
	if len(n.Entries) != NoteEntries {
		t.Errorf("entries = %d, want cap %d", len(n.Entries), NoteEntries)
	}
	if len(n.Actions) != NoteActions {
		t.Errorf("actions = %d, want cap %d", len(n.Actions), NoteActions)
	}
	if got := utf8.RuneCountInString(n.Summary); got != NoteSummaryRunes+1 {
		t.Errorf("summary runes = %d, want %d (limit + ellipsis)", got, NoteSummaryRunes+1)
	}
	if n.Actions[0].Who != "Ann" || n.Actions[0].By != "Fri" || n.Actions[0].DueDate != "2026-01-16" {
		t.Errorf("action trimming = %+v", n.Actions[0])
	}

	// Bounds: equal-time FromLine is accepted (<=), equal-time ToLine is accepted (>=);
	// a later FromLine and an earlier ToLine are ignored.
	a := Answer{Entries: []AnswerEntry{{
		FromLine: 2, ToLine: 1, Kind: EntryMeeting, Title: "T",
		Points: []AnswerPoint{{Line: 1, Text: "first"}, {Line: 2, Text: "second"}},
	}}}
	n = ChunkNotes(a, c)
	if len(n.Entries) != 1 {
		t.Fatalf("entries = %+v", n.Entries)
	}
	en := n.Entries[0]
	if en.FromLine != 2 || en.ToLine != 1 {
		t.Errorf("bounds = %d..%d, want 2..1 from answer bounds at equal time", en.FromLine, en.ToLine)
	}
	// Answer bounds moving inward are ignored; an equal FromLine is accepted.
	a.Entries[0].FromLine = 3 // equal to the only point's time 30: accepted
	a.Entries[0].ToLine = 1   // earlier than the point's time 30: ignored
	a.Entries[0].Points = []AnswerPoint{{Line: 3, Text: "only"}}
	n = ChunkNotes(a, c)
	en = n.Entries[0]
	if en.FromLine != 3 || en.ToLine != 3 {
		t.Errorf("bounds = %d..%d, want 3..3", en.FromLine, en.ToLine)
	}

	// Point text is clipped to NoteRunes (+ ellipsis) and empty text is dropped.
	long := strings.Repeat("p", NoteRunes+5)
	n = ChunkNotes(Answer{Entries: []AnswerEntry{{Points: []AnswerPoint{{Line: 1, Text: long}, {Line: 1, Text: "   "}}}}}, c)
	if len(n.Entries[0].Points) != 1 {
		t.Fatalf("points = %+v", n.Entries[0].Points)
	}
	if got := utf8.RuneCountInString(n.Entries[0].Points[0].Text); got != NoteRunes+1 {
		t.Errorf("point runes = %d, want %d", got, NoteRunes+1)
	}
}

func TestNotesForDayQuotaBoundaries(t *testing.T) {
	cn := ChunkNote{Summary: "sum", Entries: []NoteEntry{
		{Title: "a", Points: []NoteItem{{Line: 1, Text: "p1"}, {Line: 2, Text: "p2"}}},
		{Title: "b", Points: []NoteItem{{Line: 3, Text: "p3"}, {Line: 4, Text: "p4"}}},
		{Title: "c", Points: []NoteItem{{Line: 5, Text: "p5"}}},
	}, Actions: []NoteItem{{Line: 6, Text: "a1", By: "Fri", DueDate: "2026-01-16", Speaker: "S6"}}}

	part := NotesForDay(cn, 3, 1)
	if part.Summary != "sum" {
		t.Errorf("summary = %q", part.Summary)
	}
	if len(part.Entries) != 2 || len(part.Entries[0].Points) != 2 || len(part.Entries[1].Points) != 1 {
		t.Fatalf("entries quota = %+v", part.Entries)
	}
	if part.Entries[1].Points[0].Text != "p3" {
		t.Errorf("second entry first point = %+v", part.Entries[1].Points[0])
	}
	if len(part.Actions) != 1 || part.Actions[0].By != "Fri" || part.Actions[0].DueDate != "2026-01-16" || part.Actions[0].Speaker != "S6" {
		t.Errorf("actions = %+v", part.Actions)
	}
	// Zero points quota leaves entries out; zero actions quota leaves actions out.
	part = NotesForDay(cn, 0, 0)
	if len(part.Entries) != 0 || len(part.Actions) != 0 {
		t.Errorf("zero quotas = %+v", part)
	}
}

func TestTaskKeyCaseFoldingAndWhitespace(t *testing.T) {
	a := TaskKey("  Ann\tSmith ", "Ship\n the   release ")
	b := TaskKey("ann smith", "ship the release")
	if a != b {
		t.Errorf("TaskKey normalization mismatch: %s vs %s", a, b)
	}
	if len(a) != 24 {
		t.Errorf("TaskKey length = %d, want 24", len(a))
	}
	if TaskKey("Änna", "x") != TaskKey("änna", "x") {
		t.Error("TaskKey should case-fold non-ASCII letters")
	}
	if TaskKey("Ann", "ship") == TaskKey("Bo", "ship") {
		t.Error("different who must differ")
	}
	if TaskKey("Ann", "ship") == TaskKey("Ann", "review") {
		t.Error("different what must differ")
	}
}

func TestKeepRecapTodosBoundaries(t *testing.T) {
	key := TaskKey("Ann", "Ship it")

	// Exact window edge is inclusive; one second beyond is not.
	actions := []Action{{Who: "Ann", What: "Ship it", At: 100}}
	if !KeepRecapTodos(actions, []Todo{{Task: key, At: 100 + TodoNearSeconds, Todo: "edge"}}) {
		t.Error("todo at the exact window edge must match")
	}
	actions = []Action{{Who: "Ann", What: "Ship it", At: 100}}
	if KeepRecapTodos(actions, []Todo{{Task: key, At: 100 + TodoNearSeconds + 1, Todo: "far"}}) || actions[0].TodoID != "" {
		t.Error("todo one second beyond the window must not match")
	}

	// Equal distance ties go to the first todo in slice order.
	actions = []Action{{Who: "Ann", What: "Ship it", At: 100}}
	todos := []Todo{
		{Task: key, At: 150, Todo: "first"},
		{Task: key, At: 50, Todo: "second"},
	}
	if !KeepRecapTodos(actions, todos) || actions[0].TodoID != "first" {
		t.Errorf("equal-distance tie picked %q, want first", actions[0].TodoID)
	}

	// Two actions competing for one todo: the earlier action takes it.
	actions = []Action{
		{Who: "Ann", What: "Ship it", At: 100},
		{Who: "Ann", What: "Ship it", At: 110},
	}
	if !KeepRecapTodos(actions, []Todo{{Task: key, At: 105, Todo: "only"}}) {
		t.Fatal("expected a match")
	}
	if actions[0].TodoID != "only" || actions[1].TodoID != "" {
		t.Errorf("competition = %+v", actions)
	}

	// A todo with no id is never assigned.
	actions = []Action{{Who: "Ann", What: "Ship it", At: 100}}
	if KeepRecapTodos(actions, []Todo{{Task: key, At: 100, Todo: ""}}) || actions[0].TodoID != "" {
		t.Errorf("empty todo id must not be assigned: %+v", actions)
	}
	// A nearer empty-id todo shadows a farther valid one (the nearest candidate wins first).
	actions = []Action{{Who: "Ann", What: "Ship it", At: 100}}
	todos = []Todo{{Task: key, At: 100, Todo: ""}, {Task: key, At: 200, Todo: "valid"}}
	if KeepRecapTodos(actions, todos) || actions[0].TodoID != "" {
		t.Errorf("empty-id shadowing = %+v, want no assignment", actions)
	}

	// Pre-assigned actions consume their todo and are not re-granted.
	actions = []Action{{Who: "Ann", What: "Ship it", At: 100, TodoID: "used"}}
	if KeepRecapTodos(actions, []Todo{{Task: key, At: 100, Todo: "used"}}) {
		t.Error("pre-assigned action must not be re-granted")
	}
}

func TestMeetingNearBoundaries(t *testing.T) {
	from := utc(2026, 1, 15, 10, 0)
	to := from.Add(time.Hour)
	span := Meeting{Ref: MeetingRef{Kind: RefRecording}, From: from, To: to}
	// Inclusive overlap boundaries.
	if !MeetingNear(span, from.Add(time.Hour), from.Add(2*time.Hour)) {
		t.Error("span ending at entry start counts as near")
	}
	if !MeetingNear(span, from.Add(-time.Hour), from) {
		t.Error("span starting at entry end counts as near")
	}
	if MeetingNear(span, to.Add(time.Nanosecond), to.Add(time.Hour)) {
		t.Error("span ending before entry start must not match")
	}
	if MeetingNear(span, from.Add(-time.Hour), from.Add(-time.Nanosecond)) {
		t.Error("span starting after entry end must not match")
	}

	// Zero To is a calendar item: start within [from-window, to+window] inclusive.
	cal := Meeting{Ref: MeetingRef{Kind: RefEvent}, From: from}
	if !MeetingNear(cal, from.Add(MeetingNearWindow), to.Add(time.Hour)) {
		t.Error("calendar start exactly at from-window must match")
	}
	if !MeetingNear(cal, from.Add(-time.Hour), to.Add(MeetingNearWindow)) {
		t.Error("calendar start exactly at to+window must match")
	}
	if MeetingNear(cal, from.Add(MeetingNearWindow+time.Nanosecond), to.Add(time.Hour)) {
		t.Error("calendar start before from-window must not match")
	}
	after := Meeting{Ref: MeetingRef{Kind: RefEvent}, From: to.Add(MeetingNearWindow + time.Nanosecond)}
	if MeetingNear(after, from, to) {
		t.Error("calendar start after to+window must not match")
	}
	before := Meeting{Ref: MeetingRef{Kind: RefEvent}, From: from.Add(-MeetingNearWindow - time.Nanosecond)}
	if MeetingNear(before, from, to) {
		t.Error("calendar start before from-window must not match")
	}
}

func TestWithdrawRepairedBoundaries(t *testing.T) {
	covers := Span{From: 0, To: 3600}

	// A summary alone is a change and is cleared.
	rc := &Recap{Covers: covers, Summary: "quote"}
	if !WithdrawRepaired(rc, map[float64]bool{}, nil) || rc.Summary != "" {
		t.Errorf("summary-only repair: changed=%v summary=%q", true, rc.Summary)
	}
	// Clean recap with no summary and no gaps is unchanged.
	rc = &Recap{Covers: covers, Timeline: []Entry{{From: 0, To: 10, Points: []Point{{At: 10, Text: "keep"}}}},
		Actions: []Action{{At: 10, What: "keep"}}}
	if WithdrawRepaired(rc, map[float64]bool{10: true}, nil) {
		t.Error("clean recap must report no change")
	}
	// Existing gaps are cleared when the upload reports no coverage gaps.
	rc = &Recap{Covers: covers, Gaps: []Gap{{From: 1, To: 2, Reason: GapLost}},
		Timeline: []Entry{{From: 0, To: 10, Points: []Point{{At: 10, Text: "keep"}}}}}
	if !WithdrawRepaired(rc, map[float64]bool{10: true}, nil) {
		t.Error("clearing old gaps must count as a change")
	}
	if len(rc.Gaps) != 0 {
		t.Errorf("gaps after repair = %+v, want none", rc.Gaps)
	}
	// An entry whose points all vanish is dropped; erased gaps remove boundary points and actions.
	rc = &Recap{Covers: covers, Timeline: []Entry{
		{From: 100, To: 200, Points: []Point{{At: 150, Text: "gone"}}},
		{From: 0, To: 99, Points: []Point{{At: 100, Text: "edge"}, {At: 99, Text: "kept"}}},
	}, Actions: []Action{{At: 200, What: "edge"}, {At: 201, What: "kept"}}}
	coverage := []Gap{{From: 100, To: 200, Reason: GapErased}, {From: 3000, To: 4000, Reason: GapPaused}}
	starts := map[float64]bool{99: true, 100: true, 150: true, 201: true}
	if !WithdrawRepaired(rc, starts, coverage) {
		t.Fatal("expected a change")
	}
	if len(rc.Timeline) != 1 || len(rc.Timeline[0].Points) != 1 || rc.Timeline[0].Points[0].Text != "kept" {
		t.Errorf("timeline = %+v", rc.Timeline)
	}
	if len(rc.Actions) != 1 || rc.Actions[0].What != "kept" {
		t.Errorf("actions = %+v", rc.Actions)
	}
	// Gaps are clipped to the recap's covers, not copied raw.
	if len(rc.Gaps) != 2 || rc.Gaps[0].From != 100 || rc.Gaps[0].To != 200 ||
		rc.Gaps[1].From != 3000 || rc.Gaps[1].To != 3600 {
		t.Errorf("clipped gaps = %+v", rc.Gaps)
	}
}

func TestBuildDayRecapUsableAndCitationRules(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	// Summary alone is usable, with no timeline or actions.
	rc, err := BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 60, Read: rbLines(),
		Answer: Answer{Summary: "  a   quiet day "}})
	if err != nil {
		t.Fatal(err)
	}
	if rc.Summary != "a quiet day" || len(rc.Timeline) != 0 || len(rc.Actions) != 0 {
		t.Errorf("summary-only recap = %+v", rc)
	}
	// Whitespace-only summary with no citations is unusable.
	if _, err := BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 60, Read: rbLines(),
		Answer: Answer{Summary: " \t\n "}}); err != ErrUnusable {
		t.Errorf("whitespace summary err = %v, want ErrUnusable", err)
	}
	// An action citation alone makes the answer usable; unnoted lines do not count.
	rc, err = BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 60, Read: rbLines(),
		Noted: map[int]bool{2: true},
		Answer: Answer{Actions: []AnswerAction{
			{Line: 2, What: "review the patch", Who: "Bo"},
			{Line: 1, What: "not noted", Who: "Ann"},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Actions) != 1 || rc.Actions[0].What != "review the patch" {
		t.Errorf("actions = %+v", rc.Actions)
	}
	if _, err := BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 60, Read: rbLines(),
		Noted: map[int]bool{}, Answer: Answer{Timeline: []AnswerEntry{{Points: []AnswerPoint{{Line: 1, Text: "x"}}}}}}); err != ErrUnusable {
		t.Errorf("unnoted citation err = %v, want ErrUnusable", err)
	}
}

func TestBuildDayRecapSpansTitlesAndCaps(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	read := []Line{
		{N: 1, At: 0, Text: "Ann starts"},
		{N: 2, At: 10, Text: "Bo replies"},
		{N: 3, At: 20, Text: "Ann ends"},
		{N: 4, At: 30, Text: "wrap"},
	}
	in := BuildInput{
		Day: "2026-01-15", StartedAt: start, CoverTo: 100, Read: read,
		Noted:  map[int]bool{2: true, 3: true, 4: true},
		Bounds: map[int]bool{1: true},
		Answer: Answer{Timeline: []AnswerEntry{{
			FromLine: 1, ToLine: 4, Kind: EntryOutside, Title: "",
			Points: []AnswerPoint{
				{Line: 3, Text: "later point", Who: "Ann"},
				{Line: 2, Text: "earlier point", Who: "Bo"},
				{Line: 2, Text: "earlier point", Who: "Bo"}, // duplicate text dropped
				{Line: 99, Text: "missing line"},
			},
		}}},
	}
	rc, err := BuildDayRecap(in)
	if err != nil {
		t.Fatal(err)
	}
	en := rc.Timeline[0]
	if len(en.Points) != 2 || en.Points[0].Text != "earlier point" || en.Points[1].Text != "later point" {
		t.Fatalf("points = %+v", en.Points)
	}
	// From expands to the earlier Bounds line 1 (0s); To expands to line 4 (30s).
	if en.From != 0 || en.To != 30 {
		t.Errorf("span = %v..%v, want 0..30", en.From, en.To)
	}
	// Empty title falls back to the first point text clipped to 40 runes.
	if en.Title != "earlier point" {
		t.Errorf("title = %q", en.Title)
	}
	// A meeting name replaces a missing title.
	in.Meetings = []Meeting{{Ref: MeetingRef{Kind: RefMeeting, ID: "m1", Name: "Named"}, From: start}}
	in.Answer.Timeline[0].Meeting = 1
	rc, err = BuildDayRecap(in)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Timeline[0].Title != "Named" || rc.Timeline[0].Meeting == nil || rc.Timeline[0].Meeting.ID != "m1" {
		t.Errorf("meeting title = %+v", rc.Timeline[0])
	}

	// Entry point cap: 25 points keep 20, sorted by time.
	var pts []AnswerPoint
	for i := 0; i < EntryPoints+5; i++ {
		pts = append(pts, AnswerPoint{Line: 1, Text: fmt.Sprintf("p%02d", i)})
	}
	rc, err = BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 10, Read: read,
		Noted:  map[int]bool{1: true},
		Answer: Answer{Timeline: []AnswerEntry{{Points: pts}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Timeline[0].Points) != EntryPoints {
		t.Errorf("entry points = %d, want %d", len(rc.Timeline[0].Points), EntryPoints)
	}
	// Long point title fallback is clipped to 40 runes plus ellipsis.
	long := strings.Repeat("t", 50)
	rc, err = BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 10, Read: read,
		Noted:  map[int]bool{1: true},
		Answer: Answer{Timeline: []AnswerEntry{{Points: []AnswerPoint{{Line: 1, Text: long}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := utf8.RuneCountInString(rc.Timeline[0].Title); got != 41 {
		t.Errorf("fallback title runes = %d, want 41 (40 + ellipsis)", got)
	}
}

func TestBuildDayRecapMeetingResolutionFallbacks(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	read := []Line{{N: 1, At: 60, Text: "inside"}}
	base := func(meetings []Meeting, kind EntryKind, idx int) BuildInput {
		return BuildInput{
			Day: "2026-01-15", StartedAt: start, CoverTo: 120, Read: read,
			Noted:    map[int]bool{1: true},
			Meetings: meetings,
			Answer:   Answer{Timeline: []AnswerEntry{{Kind: kind, Meeting: idx, Points: []AnswerPoint{{Line: 1, Text: "p"}}}}},
		}
	}

	// Midpoint exactly at the recording meeting's start counts as inside.
	rec := Meeting{Ref: MeetingRef{Kind: RefRecording, ID: "r1", Name: "Rec"}, From: start.Add(60 * time.Second), To: start.Add(time.Hour)}
	rc, err := BuildDayRecap(base([]Meeting{rec}, EntryOutside, 0))
	if err != nil {
		t.Fatal(err)
	}
	if rc.Timeline[0].Meeting == nil || rc.Timeline[0].Meeting.ID != "r1" || rc.Timeline[0].Kind != EntryMeeting {
		t.Errorf("boundary recording match = %+v", rc.Timeline[0])
	}

	// Out-of-range meeting index falls through to a calendar item starting in the span.
	cal := Meeting{Ref: MeetingRef{Kind: RefEvent, ID: "e1", Name: "Cal"}, From: start.Add(60 * time.Second)}
	for _, idx := range []int{-1, 0, 2, 99} {
		rc, err = BuildDayRecap(base([]Meeting{cal}, EntryOutside, idx))
		if err != nil {
			t.Fatal(err)
		}
		if rc.Timeline[0].Meeting == nil || rc.Timeline[0].Meeting.ID != "e1" {
			t.Errorf("index %d should fall through to startsIn: %+v", idx, rc.Timeline[0].Meeting)
		}
	}

	// A valid index whose meeting is not near falls through; with no match the model's kind stays.
	far := Meeting{Ref: MeetingRef{Kind: RefEvent, ID: "far", Name: "Far"}, From: start.Add(3 * time.Hour)}
	rc, err = BuildDayRecap(base([]Meeting{far}, EntryMeeting, 1))
	if err != nil {
		t.Fatal(err)
	}
	if rc.Timeline[0].Meeting != nil || rc.Timeline[0].Kind != EntryMeeting {
		t.Errorf("unmatched kind should stay meeting with nil ref: %+v", rc.Timeline[0])
	}
	// A recording meeting starting in the span does not match through startsIn.
	rc, err = BuildDayRecap(base([]Meeting{
		{Ref: MeetingRef{Kind: RefRecording, ID: "other", Name: "Other"}, From: start.Add(90 * time.Second), To: start.Add(100 * time.Second)},
	}, EntryOutside, 0))
	if err != nil {
		t.Fatal(err)
	}
	if rc.Timeline[0].Meeting != nil {
		t.Errorf("recording meeting must not resolve through startsIn: %+v", rc.Timeline[0].Meeting)
	}
}

func TestBuildDayRecapActionDedupDatesAndSpread(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	read := []Line{
		{N: 1, At: 0, Text: "Ann and Bo"},
		{N: 2, At: 1000, Text: "Ann later"},
	}
	in := BuildInput{
		Day: "2026-01-15", StartedAt: start, CoverTo: 1200, Read: read,
		Noted: map[int]bool{1: true, 2: true},
		Answer: Answer{Actions: []AnswerAction{
			{Line: 1, What: "Ship", Who: "Ann", By: "tomorrow", DueDate: "2026-01-16"},
			{Line: 1, What: "ship", Who: " Ann ", By: "tomorrow", DueDate: "2026-01-16"}, // same task, near
			{Line: 1, What: "Ship", Who: "Bo"},                                           // same what, other person
			{Line: 1, What: "Plan", Who: "Cara", DueDate: "2026-01-17"},                  // due date without By -> dropped
			{Line: 2, What: "Ship", Who: "Ann", By: "later", DueDate: "2027-02-01"},      // later than a year -> dropped date
			{Line: 2, What: "Ship", Who: "Ghost", By: "later"},                           // unnamed person -> Who ""
		}},
	}
	rc, err := BuildDayRecap(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Actions) != 5 {
		t.Fatalf("actions = %d, want 5: %+v", len(rc.Actions), rc.Actions)
	}
	// Sorted by At stable; near duplicate at At 0 removed.
	if rc.Actions[0].What != "Ship" || rc.Actions[0].Who != "Ann" || rc.Actions[0].DueDate != "2026-01-16" {
		t.Errorf("action0 = %+v", rc.Actions[0])
	}
	if rc.Actions[1].What != "Ship" || rc.Actions[1].Who != "Bo" {
		t.Errorf("action1 = %+v", rc.Actions[1])
	}
	if rc.Actions[2].What != "Plan" || rc.Actions[2].Who != "" || rc.Actions[2].DueDate != "" {
		t.Errorf("action2 = %+v (Cara unnamed, due without By)", rc.Actions[2])
	}
	if rc.Actions[3].What != "Ship" || rc.Actions[3].Who != "Ann" || rc.Actions[3].DueDate != "" {
		t.Errorf("action3 = %+v", rc.Actions[3])
	}
	if rc.Actions[4].What != "Ship" || rc.Actions[4].Who != "" || rc.Actions[4].DueDate != "" {
		t.Errorf("action4 = %+v", rc.Actions[4])
	}
	for i, a := range rc.Actions {
		if a.ID != ActionID(fmt.Sprintf("a%d", i+1)) {
			t.Errorf("action %d id = %q", i, a.ID)
		}
	}

	// Same task exactly at the dedup window boundary is dropped; one second past is kept.
	readBoundary := []Line{
		{N: 1, At: 0, Text: "Ann"},
		{N: 2, At: TodoNearSeconds, Text: "Ann again"},
		{N: 3, At: TodoNearSeconds + 1, Text: "Ann later"},
	}
	rc, err = BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 2000, Read: readBoundary,
		Noted: map[int]bool{1: true, 2: true, 3: true},
		Answer: Answer{Actions: []AnswerAction{
			{Line: 1, What: "Task", Who: "Ann"},
			{Line: 2, What: "Task", Who: "Ann"}, // exactly at the window edge -> duplicate
			{Line: 3, What: "Task", Who: "Ann"}, // one second later -> kept
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Actions) != 2 || rc.Actions[0].At != 0 || rc.Actions[1].At != TodoNearSeconds+1 {
		t.Errorf("window edge actions = %+v", rc.Actions)
	}
	// Timeline sorted by From then To; actions spread to ActionMax with sequential ids.
	var entries []AnswerEntry
	for i := 0; i < MaxEntries+10; i++ {
		entries = append(entries, AnswerEntry{Points: []AnswerPoint{{Line: 1, Text: fmt.Sprintf("e%03d", i)}}})
	}
	rc, err = BuildDayRecap(BuildInput{Day: "2026-01-15", StartedAt: start, CoverTo: 10,
		Read: []Line{{N: 1, At: 0, Text: "x"}}, Noted: map[int]bool{1: true},
		Answer: Answer{Timeline: entries}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Timeline) != MaxEntries {
		t.Errorf("timeline cap = %d, want %d", len(rc.Timeline), MaxEntries)
	}
}

func TestRenderDayRecapBoundaries(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	rc := &Recap{
		Day: "2026-01-15", Covers: Span{From: 0, To: 3600}, Final: true,
		Gaps: []Gap{{From: 10, To: 20, Reason: GapPaused}, {From: 30, To: 40, Reason: "custom"}},
		Timeline: []Entry{
			{From: 0, To: 60, Kind: EntryKind("weird"), Title: "not shown", Points: []Point{{At: 1, Text: "p"}}},
			{From: 60, To: 120, Kind: EntryOutside, Title: "Chat", Meeting: &MeetingRef{Name: ""},
				Points: []Point{{At: 70, Text: "p", Who: ""}}},
			{From: 120, To: 180, Kind: EntryMeeting, Title: "Sync", Meeting: &MeetingRef{Name: "Sync"}},
		},
		Actions: []Action{
			{At: 10, Who: "Ann", What: "one", By: "Fri", DueDate: "2026-01-16"},
			{At: 20, Who: "", What: "two", By: "", DueDate: "2026-01-16"},
		},
	}
	got := RenderDayRecap(rc, RenderOptions{Labels: testLabels(), Clock: renderClock(start)})
	if !strings.Contains(got, "- not recorded: gap 09:00-09:00 reason:paused, gap 09:00-09:00 reason:custom") {
		t.Errorf("gap list wrong:\n%s", got)
	}
	if strings.Contains(got, "not shown") {
		t.Errorf("unknown entry kind must not render:\n%s", got)
	}
	if strings.Contains(got, "Sync (Sync)") {
		t.Errorf("meeting name equal to title must not repeat:\n%s", got)
	}
	if !strings.Contains(got, "- [09:00] @Ann: one (Fri)") {
		t.Errorf("By should win over DueDate:\n%s", got)
	}
	if !strings.Contains(got, "- [09:00] two (2026-01-16)") {
		t.Errorf("DueDate should be used when By is empty and no owner prefix when Who empty:\n%s", got)
	}
	if strings.HasSuffix(got, "\n") {
		t.Error("render must trim trailing newline")
	}

	// Partial adds the note; non-final adds the suffix.
	rc.Partial = true
	rc.Final = false
	got = RenderDayRecap(rc, RenderOptions{Labels: testLabels(), Clock: renderClock(start)})
	if !strings.Contains(got, " (so far)\n") || !strings.HasSuffix(got, "> The day was too long.") {
		t.Errorf("partial/so-far render:\n%s", got)
	}
}

func TestHourStartFixedOffsetZones(t *testing.T) {
	plus := time.FixedZone("plus-half", 5*3600+30*60)
	tm := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	got := HourStart(tm, plus)
	if got.Format("15:04") != "05:00" {
		t.Errorf("+05:30 hour start local = %s, want 05:00", got.Format("15:04"))
	}
	if !got.Equal(time.Date(2026, 1, 14, 23, 30, 0, 0, time.UTC)) {
		t.Errorf("+05:30 hour start absolute = %s", got.UTC())
	}
	minus := time.FixedZone("minus-half", -(3*3600 + 30*60))
	tm = time.Date(2026, 1, 15, 3, 0, 0, 0, time.UTC) // 23:30 the previous day local
	got = HourStart(tm, minus)
	if got.Format("15:04") != "23:00" {
		t.Errorf("-03:30 hour start local = %s, want 23:00", got.Format("15:04"))
	}
	if !got.Equal(time.Date(2026, 1, 15, 2, 30, 0, 0, time.UTC)) {
		t.Errorf("-03:30 hour start absolute = %s", got.UTC())
	}
}

func TestSpeakerContextHashSensitivity(t *testing.T) {
	base := &SpeakerContext{
		State: SpeakerStateReady, Quality: SpeakerQualityOK,
		People:  []SpeakerPerson{{ID: "s1", Me: true}, {ID: "s2", MergedInto: "s1", Minor: true}},
		Turns:   []SpeakerTurn{{Start: 0, End: 1, Speaker: "s1"}, {Start: 2, End: 3, Speaker: "s2"}},
		Covered: [][2]float64{{0, 1}, {2, 3}},
	}
	h := SpeakerContextHash(base)
	if len(h) != 32 {
		t.Fatalf("hash length = %d, want 32", len(h))
	}
	if empty := SpeakerContextHash(&SpeakerContext{}); len(empty) != 32 || empty == "" {
		t.Errorf("empty context hash = %q, want 32 hex", empty)
	}
	if SpeakerContextHash(nil) != "" {
		t.Error("nil context must hash to empty")
	}

	mutate := map[string]func(c *SpeakerContext){
		"state":     func(c *SpeakerContext) { c.State = SpeakerStateFailed },
		"quality":   func(c *SpeakerContext) { c.Quality = SpeakerQualityLow },
		"person id": func(c *SpeakerContext) { c.People[0].ID = "s9" },
		"merged":    func(c *SpeakerContext) { c.People[0].MergedInto = "s0" },
		"minor":     func(c *SpeakerContext) { c.People[0].Minor = true },
		"me":        func(c *SpeakerContext) { c.People[0].Me = false },
		"turn":      func(c *SpeakerContext) { c.Turns[0].Speaker = "s9" },
		"turn end":  func(c *SpeakerContext) { c.Turns[0].End = 1.5 },
		"covered":   func(c *SpeakerContext) { c.Covered[0][1] = 2 },
		"order":     func(c *SpeakerContext) { c.Turns[0], c.Turns[1] = c.Turns[1], c.Turns[0] },
	}
	for label, fn := range mutate {
		c := &SpeakerContext{
			State: base.State, Quality: base.Quality,
			People:  append([]SpeakerPerson(nil), base.People...),
			Turns:   append([]SpeakerTurn(nil), base.Turns...),
			Covered: append([][2]float64(nil), base.Covered...),
		}
		fn(c)
		if got := SpeakerContextHash(c); got == h {
			t.Errorf("%s change did not change the hash", label)
		}
	}
	// A second identical call is deterministic.
	if SpeakerContextHash(base) != h {
		t.Error("hash is not deterministic")
	}
}

func TestTookPushAliasingAndDuplicates(t *testing.T) {
	kept := []string{"b", "a"}
	before := append([]string(nil), kept...)
	got := TookPush(kept, []string{"a", "c", "", "b"})
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("TookPush = %v, want [a b c]", got)
	}
	for i := range kept {
		if kept[i] != before[i] {
			t.Fatalf("kept mutated: %v vs %v", kept, before)
		}
	}
	// Existing duplicates in kept are preserved (only now is deduped against kept).
	if got := TookPush([]string{"a", "a"}, []string{"a"}); strings.Join(got, ",") != "a,a" {
		t.Errorf("duplicate kept = %v, want [a a]", got)
	}
	if got := TookPush([]string{"b", "a"}, nil); strings.Join(got, ",") != "a,b" {
		t.Errorf("sorted clone = %v", got)
	}
}

func TestRenderDayLinesBoundaries(t *testing.T) {
	start := utc(2026, 1, 15, 9, 0)
	if got := RenderDayLines(nil, start, time.UTC); got != "" {
		t.Errorf("empty render = %q", got)
	}
	lines := []Line{
		{N: 1, At: 0, Text: "plain 世界"},
		{N: 2, At: 3600, Text: "tagged", Speaker: "s10"},
		{N: 3, At: 60, Text: "unsure", Speaker: "s1", Unsure: true},
	}
	got := RenderDayLines(lines, start, time.UTC)
	want := "[1] 09:00 plain 世界\n[2] 10:00 〔S10〕 tagged\n[3] 09:01 〔S1?〕 unsure"
	if got != want {
		t.Errorf("render:\n got %q\nwant %q", got, want)
	}
}

func TestRecapClockAndNormalizeBoundaries(t *testing.T) {
	start := utc(2026, 1, 15, 23, 30)
	if got := RecapClock(start, 3600, time.UTC); got != "00:30" {
		t.Errorf("clock across midnight = %q, want 00:30", got)
	}
	zone := time.FixedZone("plus", 2*3600)
	if got := RecapClock(start, 0, zone); got != "01:30" {
		t.Errorf("clock in +02 = %q, want 01:30", got)
	}
	for raw, want := range map[string]EntryKind{
		"meeting":     EntryMeeting,
		" MEETING\t":  EntryMeeting,
		"\nMeEtInG\n": EntryMeeting,
		"outside":     EntryOutside,
		"":            EntryOutside,
		"meeting?":    EntryOutside,
	} {
		if got := NormalizeEntryKind(EntryKind(raw)); got != want {
			t.Errorf("NormalizeEntryKind(%q) = %q, want %q", raw, got, want)
		}
	}
}
