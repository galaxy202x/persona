package minutesalgo

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestMinutesAlgorithmsConcurrentBarrierDeterministic(t *testing.T) {
	start := time.Date(2026, 9, 10, 9, 0, 0, 0, time.UTC)
	lines := []Line{
		{N: 1, At: 0, Text: "Ada says keep the cap", Speaker: "s1"},
		{N: 2, At: 20, Text: "Bo says raise the cap", Speaker: "s2", Unsure: true},
		{N: 3, At: 40, Text: "Decided to keep"},
		{Photo: 1, At: 50, Text: "whiteboard"},
	}
	answer := Answer{
		Title: "Sync", Where: "Room 3", Attendees: []string{"Ada", "Bo"},
		Topics: []Topic{{Title: "Cap", Icon: "design", Points: []Point{{Text: "keep the **cap**", Citation: Citation{Line: 1}, Who: "Ada"}},
			Decisions: []Item{{Text: "keep cap", Citation: Citation{Line: 3}}}}},
		Actions: []Action{{What: "write notes", Who: "Ada", By: "Fri", DueDate: "2026-09-11", Citation: Citation{Line: 1}}},
		Debates: []Debate{{Question: "Cap?", Status: DebateOpen, Positions: []DebatePosition{
			{Stance: "keep", Line: 1, Who: "Ada"}, {Stance: "raise", Line: 2, Who: "Bo"},
		}}},
	}
	in := BuildInput{
		Answer: answer, Read: lines, Day: "2026-09-10", Language: "en", Numbered: true, StoreSpan: true,
		Start: start, End: start.Add(time.Hour), When: "2026-09-10 09:00–10:00",
		People: []string{"Ada", "Bo"}, UntitledTitle: "Untitled",
	}
	// Sequential baselines.
	baseMinutes, baseWhy, baseErr := BuildMinutes(in)
	if baseErr != nil {
		t.Fatal(baseErr)
	}
	baseChunks, basePartial := ChunkLines(lines, 100, 120, 3)
	baseRender := RenderMinutes(baseMinutes, b24bOpts(nil))
	baseOverview := RenderOverview(baseMinutes, b24bOpts(EscapeStars))
	basePart := NotesForMerge(1, answer, lines, start, time.UTC, 5)
	baseTail := PartTail(lines, answer)
	baseStrongText, baseStrong := StrongText("**keep** the cap", 100)
	baseSame := SameText("keep the cap", "keep cap!")
	baseMatchKind, baseMatchIdx := MatchCalendar(CalendarWindow{
		Start: start, From: start.Add(-15 * time.Minute), To: start.Add(time.Hour),
	}, []CalendarItem{{At: start, EndAt: start.Add(time.Hour), Title: "Sync"}})
	baseWhen := MinutesWhen(start, start.Add(time.Hour), time.UTC)
	baseDebates := BuildDebates(answer.Debates, map[int]Line{1: lines[0], 2: lines[1]}, []int{3}, func(w string) string { return w }, true, true)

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
				m, why, err := BuildMinutes(in)
				if err != nil || why != baseWhy || !reflect.DeepEqual(m, baseMinutes) {
					errs <- fmt.Errorf("BuildMinutes mismatch: why=%q err=%v", why, err)
					return
				}
				chunks, partial := ChunkLines(lines, 100, 120, 3)
				if partial != basePartial || !reflect.DeepEqual(chunks, baseChunks) {
					errs <- fmt.Errorf("ChunkLines mismatch")
					return
				}
				if got := RenderMinutes(m, b24bOpts(nil)); got != baseRender {
					errs <- fmt.Errorf("RenderMinutes mismatch")
					return
				}
				if got := RenderOverview(m, b24bOpts(EscapeStars)); got != baseOverview {
					errs <- fmt.Errorf("RenderOverview mismatch")
					return
				}
				if got := NotesForMerge(1, answer, lines, start, time.UTC, 5); !reflect.DeepEqual(got, basePart) {
					errs <- fmt.Errorf("NotesForMerge mismatch")
					return
				}
				if got := PartTail(lines, answer); !reflect.DeepEqual(got, baseTail) {
					errs <- fmt.Errorf("PartTail mismatch")
					return
				}
				text, strong := StrongText("**keep** the cap", 100)
				if text != baseStrongText || !reflect.DeepEqual(strong, baseStrong) {
					errs <- fmt.Errorf("StrongText mismatch")
					return
				}
				if got := SameText("keep the cap", "keep cap!"); got != baseSame {
					errs <- fmt.Errorf("SameText mismatch")
					return
				}
				kind, idx := MatchCalendar(CalendarWindow{
					Start: start, From: start.Add(-15 * time.Minute), To: start.Add(time.Hour),
				}, []CalendarItem{{At: start, EndAt: start.Add(time.Hour), Title: "Sync"}})
				if kind != baseMatchKind || idx != baseMatchIdx {
					errs <- fmt.Errorf("MatchCalendar mismatch")
					return
				}
				if got := MinutesWhen(start, start.Add(time.Hour), time.UTC); got != baseWhen {
					errs <- fmt.Errorf("MinutesWhen mismatch")
					return
				}
				if got := BuildDebates(answer.Debates, map[int]Line{1: lines[0], 2: lines[1]}, []int{3},
					func(w string) string { return w }, true, true); !reflect.DeepEqual(got, baseDebates) {
					errs <- fmt.Errorf("BuildDebates mismatch")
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

func TestMinutesAlgorithmsConcurrentIsolatedInputs(t *testing.T) {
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
			line := Line{N: 1, At: float64(id), Text: fmt.Sprintf("speaker%d says plan %d", id, id)}
			in := BuildInput{
				Day: "2026-09-10", Read: []Line{line}, UntitledTitle: "Untitled",
				Answer: Answer{Topics: []Topic{{Title: fmt.Sprintf("T%d", id), Points: []Point{
					{Text: fmt.Sprintf("point %d", id), Citation: Citation{Line: 1}},
				}}}},
			}
			m, why, err := BuildMinutes(in)
			if err != nil || why != "" || m == nil {
				errs <- fmt.Errorf("worker %d: BuildMinutes err=%v why=%q", id, err, why)
				return
			}
			if m.Title != "Untitled" || len(m.Points) != 1 || m.Points[0].Text != fmt.Sprintf("point %d", id) {
				errs <- fmt.Errorf("worker %d: minutes leaked state: %+v", id, m.Points)
				return
			}
			chunks, partial := ChunkLines([]Line{line}, 0, 100, 2)
			if partial || len(chunks) != 1 || len(chunks[0]) != 1 || chunks[0][0].Text != line.Text {
				errs <- fmt.Errorf("worker %d: ChunkLines leaked state", id)
				return
			}
			if got := DueDate("2026-09-11", "2026-09-10"); got != "2026-09-11" {
				errs <- fmt.Errorf("worker %d: DueDate = %q", id, got)
				return
			}
			if got := FormatPromptSpeaker(fmt.Sprintf("s%d", id), false); got != fmt.Sprintf("S%d", id) {
				errs <- fmt.Errorf("worker %d: speaker = %q", id, got)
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
