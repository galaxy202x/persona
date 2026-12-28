package recapalgo

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestRecapAlgorithmsConcurrentBarrierDeterministic(t *testing.T) {
	start := time.Date(2026, 5, 6, 9, 0, 0, 0, time.UTC)
	lines := []Line{
		{N: 1, At: 0, Text: "Ann starts", Speaker: "s1"},
		{N: 2, At: 120, Text: "Bo replies", Speaker: "s2", Unsure: true},
		{N: 3, At: 3700, Text: "Ann wraps"},
	}
	segs := []Segment{
		{Start: 0, End: 60, Text: " first "},
		{Start: 120, End: 180, Text: "second"},
		{Start: 3700, End: 3800, Text: "third"},
	}
	answer := Answer{
		Summary: "day summary",
		Entries: []AnswerEntry{{
			Kind: EntryMeeting, Title: "Sync",
			Points: []AnswerPoint{{Line: 1, Text: "starts", Who: "Ann"}, {Line: 2, Text: "replies", Who: "Bo"}},
		}},
		Actions: []AnswerAction{{Line: 2, What: "review", Who: "Bo", By: "Fri", DueDate: "2026-05-07"}},
	}
	in := BuildInput{
		Day: "2026-05-06", StartedAt: start, CoverTo: 7200,
		CoverageGaps: []Gap{{From: 100, To: 200, Reason: GapPaused}},
		Read:         lines, Noted: map[int]bool{1: true, 2: true, 3: true}, Bounds: map[int]bool{},
		Answer:   answer,
		Meetings: []Meeting{{Ref: MeetingRef{Kind: RefMeeting, ID: "m1", Name: "Sync"}, From: start}},
	}
	chunks := DayChunks(lines, start, time.UTC, 7200, nil)
	rc, err := BuildDayRecap(in)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &SpeakerContext{
		State: SpeakerStateReady, Quality: SpeakerQualityOK,
		People: []SpeakerPerson{{ID: "s1", Me: true}},
		Turns:  []SpeakerTurn{{Start: 0, End: 60, Speaker: "s1"}},
	}
	labels := Labels{
		SoFar: " (so far)", ListSep: ", ", Meetings: "Meetings", Outside: "Outside",
		Actions: "Actions", Partial: "partial",
		Title:       func(d string) string { return d },
		Covers:      func(f, t string) string { return f + "–" + t },
		Gap:         func(f, t, r string) string { return f + "-" + t + " " + r },
		NotRecorded: func(s string) string { return "not recorded: " + s },
		Aside:       func(s string) string { return " (" + s + ")" },
		Owner:       func(w string) string { return "@" + w + ": " },
		GapReason:   func(r GapReason) string { return string(r) },
	}
	opts := RenderOptions{Labels: labels, Clock: func(s float64) string { return RecapClock(start, s, time.UTC) }}

	// Sequential baselines.
	baseLines, baseTo := RecapLines(segs, 7200, true)
	baseSelected, basePartial := SelectChunks(chunks)
	baseNote := ChunkNotes(answer, chunks[0])
	basePart := NotesForDay(baseNote, 4, 2)
	baseKey := TaskKey("Ann", "Ship")
	baseTodos := []Action{{Who: "Ann", What: "Ship", At: 10}}
	KeepRecapTodos(baseTodos, []Todo{{Task: baseKey, At: 20, Todo: "t1"}})
	baseHash := SpeakerContextHash(ctx)
	baseRender := RenderDayRecap(rc, opts)
	baseDayLines := RenderDayLines(lines, start, time.UTC)

	var once sync.Once
	gate := make(chan struct{})
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)

	const workers = 12
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			for iter := 0; iter < 10; iter++ {
				gotLines, gotTo := RecapLines(segs, 7200, true)
				if gotTo != baseTo || !reflect.DeepEqual(gotLines, baseLines) {
					errs <- fmt.Errorf("RecapLines mismatch")
					return
				}
				gotSelected, gotPartial := SelectChunks(chunks)
				if gotPartial != basePartial || !reflect.DeepEqual(gotSelected, baseSelected) {
					errs <- fmt.Errorf("SelectChunks mismatch")
					return
				}
				gotNote := ChunkNotes(answer, chunks[0])
				if !reflect.DeepEqual(gotNote, baseNote) {
					errs <- fmt.Errorf("ChunkNotes mismatch")
					return
				}
				if !reflect.DeepEqual(NotesForDay(gotNote, 4, 2), basePart) {
					errs <- fmt.Errorf("NotesForDay mismatch")
					return
				}
				if TaskKey("Ann", "Ship") != baseKey {
					errs <- fmt.Errorf("TaskKey mismatch")
					return
				}
				acts := []Action{{Who: "Ann", What: "Ship", At: 10}}
				KeepRecapTodos(acts, []Todo{{Task: baseKey, At: 20, Todo: "t1"}})
				if !reflect.DeepEqual(acts, baseTodos) {
					errs <- fmt.Errorf("KeepRecapTodos mismatch")
					return
				}
				if SpeakerContextHash(ctx) != baseHash {
					errs <- fmt.Errorf("SpeakerContextHash mismatch")
					return
				}
				gotRC, err := BuildDayRecap(in)
				if err != nil || !reflect.DeepEqual(gotRC, rc) {
					errs <- fmt.Errorf("BuildDayRecap mismatch: %v", err)
					return
				}
				if got := RenderDayRecap(gotRC, opts); got != baseRender {
					errs <- fmt.Errorf("RenderDayRecap mismatch")
					return
				}
				if got := RenderDayLines(lines, start, time.UTC); got != baseDayLines {
					errs <- fmt.Errorf("RenderDayLines mismatch")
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

func TestRecapAlgorithmsConcurrentIsolatedInputs(t *testing.T) {
	start := time.Date(2026, 5, 6, 9, 0, 0, 0, time.UTC)
	var once sync.Once
	gate := make(chan struct{})
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)

	const workers = 12
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-gate
			lines := []Line{{N: 1, At: float64(id), Text: fmt.Sprintf("line %d", id)}}
			chunks := DayChunks(lines, start, time.UTC, float64(id+1), nil)
			if len(chunks) != 1 || len(chunks[0].Lines) != 1 || chunks[0].Lines[0].Text != fmt.Sprintf("line %d", id) {
				errs <- fmt.Errorf("worker %d: DayChunks leaked state", id)
				return
			}
			rc := &Recap{Covers: Span{From: 0, To: float64(id + 1)}, Summary: fmt.Sprintf("s%d", id),
				Timeline: []Entry{{From: 0, To: 1, Kind: EntryOutside, Title: fmt.Sprintf("t%d", id), Points: []Point{{At: float64(id), Text: "p"}}}}}
			if !WithdrawRepaired(rc, map[float64]bool{}, nil) {
				errs <- fmt.Errorf("worker %d: WithdrawRepaired missed summary", id)
				return
			}
			if rc.Summary != "" || len(rc.Timeline) != 0 {
				errs <- fmt.Errorf("worker %d: WithdrawRepaired output wrong", id)
				return
			}
			key := TaskKey(fmt.Sprintf("who%d", id), "task")
			acts := []Action{{Who: fmt.Sprintf("who%d", id), What: "task", At: float64(id)}}
			if !KeepRecapTodos(acts, []Todo{{Task: key, At: float64(id + 1), Todo: TodoID(fmt.Sprintf("todo%d", id))}}) {
				errs <- fmt.Errorf("worker %d: KeepRecapTodos missed", id)
				return
			}
			if acts[0].TodoID != TodoID(fmt.Sprintf("todo%d", id)) {
				errs <- fmt.Errorf("worker %d: todo id crossed %q", id, acts[0].TodoID)
				return
			}
		}(w)
	}
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
