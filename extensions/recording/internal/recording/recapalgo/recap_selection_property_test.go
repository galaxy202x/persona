package recapalgo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const rcpSeeds = 16

// rcpRefWeight is an independent rune budget for a recap line.
func rcpRefWeight(l Line) int {
	w := utf8.RuneCountInString(l.Text) + 16
	if l.Speaker != "" {
		tag := strings.ToUpper(string(l.Speaker))
		if l.Unsure {
			tag += "?"
		}
		w += len(tag) + 3
	}
	return w
}

// rcpRefTaskKey is an independent copy of the task-key normalization.
func rcpRefTaskKey(who, what string) string {
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	sum := sha256.Sum256([]byte(norm(who) + "\x00" + norm(what)))
	return hex.EncodeToString(sum[:12])
}

// rcpClip is an independent rune clip matching the contract: at most n runes
// plus an ellipsis when the text was cut.
func rcpClip(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

func rcpFields(s string) string { return strings.Join(strings.Fields(s), " ") }

func rcpInt(r *rand.Rand, lo, hi int) int { return lo + r.Intn(hi-lo+1) }

func rcpPick(r *rand.Rand, pool []string) string { return pool[r.Intn(len(pool))] }

func TestRecapLinesMatchesReferenceModel(t *testing.T) {
	texts := []string{"", "   ", "hello world", "  multi\tword  ", strings.Repeat("x", LineRunes+5), "世界 你好", "a"}
	starts := []float64{-5, 0, 1, 5, 10, 20, 30, 40}
	var emitted, skippedEmpty, skippedPast, clipped, fallbackN, extended int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := r.Intn(9)
		segs := make([]Segment, n)
		for i := range segs {
			start := starts[r.Intn(len(starts))]
			end := start + float64(rcpInt(r, -2, 5))
			segs[i] = Segment{Start: start, End: end, N: r.Intn(4), Text: texts[r.Intn(len(texts))]}
		}
		baseTo := float64(rcpInt(r, 0, 35))
		hasCoverage := r.Intn(2) == 0
		original := make([]Segment, len(segs))
		copy(original, segs)

		// Independent reference: stable sort by (Start, N), extend to when uncovered,
		// drop empty text and starts past coverage, number by sorted position.
		ref := append([]Segment(nil), segs...)
		for i := 1; i < len(ref); i++ {
			for j := i; j > 0; j-- {
				if ref[j].Start < ref[j-1].Start || (ref[j].Start == ref[j-1].Start && ref[j].N < ref[j-1].N) {
					ref[j], ref[j-1] = ref[j-1], ref[j]
				} else {
					break
				}
			}
		}
		to := baseTo
		if !hasCoverage {
			for _, sg := range ref {
				if sg.Start > to {
					to = sg.Start
				}
				if sg.End > to {
					to = sg.End
				}
			}
			if to > baseTo {
				extended++
			}
		}
		var want []Line
		for i, sg := range ref {
			joined := rcpFields(sg.Text)
			if joined == "" {
				skippedEmpty++
				continue
			}
			if sg.Start > to {
				skippedPast++
				continue
			}
			num := sg.N
			if num == 0 {
				num = i + 1
				fallbackN++
			}
			end := sg.End
			if end < sg.Start {
				end = sg.Start
			}
			text := rcpClip(joined, LineRunes)
			if text != joined {
				clipped++
			}
			want = append(want, Line{N: num, At: sg.Start, End: end, Text: text})
		}

		got, gotTo := RecapLines(segs, baseTo, hasCoverage)
		if gotTo != to {
			t.Fatalf("seed %d: to = %v, want %v", seed, gotTo, to)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: lines mismatch\n got %+v\nwant %+v", seed, got, want)
		}
		if !reflect.DeepEqual(segs, original) {
			t.Fatalf("seed %d: input segments mutated", seed)
		}
		emitted += len(got)
	}
	if emitted == 0 || skippedEmpty == 0 || skippedPast == 0 || clipped == 0 || fallbackN == 0 || extended == 0 {
		t.Fatalf("vacuous property: emitted=%d empty=%d past=%d clipped=%d fallbackN=%d extended=%d",
			emitted, skippedEmpty, skippedPast, clipped, fallbackN, extended)
	}
}

func TestGapsWithinMatchesReferenceModel(t *testing.T) {
	var kept, dropped, clipped int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := r.Intn(7)
		gaps := make([]Gap, n)
		for i := range gaps {
			a := float64(rcpInt(r, 0, 20))
			b := a + float64(rcpInt(r, 0, 6))
			gaps[i] = Gap{From: a, To: b, Reason: GapReason(fmt.Sprintf("r%d", i))}
		}
		from := float64(rcpInt(r, 0, 15))
		to := from + float64(rcpInt(r, 0, 10))
		original := make([]Gap, len(gaps))
		copy(original, gaps)

		var want []Gap
		for _, g := range gaps {
			if g.To <= from || g.From >= to {
				dropped++
				continue
			}
			clippedFrom, clippedTo := g.From, g.To
			if clippedFrom < from {
				clippedFrom = from
			}
			if clippedTo > to {
				clippedTo = to
			}
			if clippedFrom != g.From || clippedTo != g.To {
				clipped++
			}
			want = append(want, Gap{From: clippedFrom, To: clippedTo, Reason: g.Reason})
			kept++
		}
		got := GapsWithin(gaps, from, to)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d window %v..%v: got %+v want %+v", seed, from, to, got, want)
		}
		for _, g := range got {
			if g.From < from || g.To > to || g.From > g.To {
				t.Fatalf("seed %d: gap %+v outside window %v..%v", seed, g, from, to)
			}
		}
		if !reflect.DeepEqual(gaps, original) {
			t.Fatalf("seed %d: input gaps mutated", seed)
		}
	}
	if kept == 0 || dropped == 0 || clipped == 0 {
		t.Fatalf("vacuous property: kept=%d dropped=%d clipped=%d", kept, dropped, clipped)
	}
}

func TestSelectChunksMatchesReferenceModel(t *testing.T) {
	var partials, exacts, dropped int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := r.Intn(MaxChunks + 25)
		chunks := make([]Chunk, n)
		for i := range chunks {
			chunks[i] = Chunk{Hash: fmt.Sprintf("h%03d", i)}
		}
		original := append([]Chunk(nil), chunks...)

		got, partial := SelectChunks(chunks)
		if n <= MaxChunks {
			exacts++
			if partial || !reflect.DeepEqual(got, chunks) {
				t.Fatalf("seed %d: n=%d exact select wrong: partial=%v len=%d", seed, n, partial, len(got))
			}
		} else {
			partials++
			dropped += n - MaxChunks
			want := append(append([]Chunk(nil), chunks[:KeepFirst]...), chunks[n-(MaxChunks-KeepFirst):]...)
			if !partial || !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d: n=%d partial select wrong: partial=%v got %v want %v", seed, n, partial, got, want)
			}
		}
		if !reflect.DeepEqual(chunks, original) {
			t.Fatalf("seed %d: input chunks mutated", seed)
		}
	}
	if partials == 0 || exacts == 0 || dropped == 0 {
		t.Fatalf("vacuous property: partials=%d exacts=%d dropped=%d", partials, exacts, dropped)
	}
}

func TestDayChunksInvariants(t *testing.T) {
	texts := []string{"a", "hello", strings.Repeat("b", 100), strings.Repeat("c", 6000), strings.Repeat("d", 6500)}
	start := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	var totalChunks, sameHourSplits, multiHour, heldChunks, finishedChunks int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := r.Intn(13)
		lines := make([]Line, n)
		for i := range lines {
			lines[i] = Line{N: i + 1, At: float64(rcpInt(r, 0, 10800)), Text: texts[r.Intn(len(texts))]}
			if r.Intn(3) == 0 {
				lines[i].Speaker = "s1"
				lines[i].Unsure = r.Intn(2) == 0
			}
		}
		to := float64(rcpInt(r, 0, 11000))
		var held []Gap
		for i := 0; i < r.Intn(3); i++ {
			a := float64(rcpInt(r, 0, 11000))
			held = append(held, Gap{From: a, To: a + float64(rcpInt(r, 0, 500)), Reason: GapPending})
		}
		chunks := DayChunks(lines, start, time.UTC, to, held)
		again := DayChunks(lines, start, time.UTC, to, held)
		if !reflect.DeepEqual(chunks, again) {
			t.Fatalf("seed %d: DayChunks not deterministic", seed)
		}
		// Every input line appears once, in order, in one chunk whose Hour matches it.
		var flat []Line
		seenHash := map[string]bool{}
		for ci, c := range chunks {
			totalChunks++
			if len(c.Lines) == 0 {
				t.Fatalf("seed %d chunk %d has no lines", seed, ci)
			}
			weight := 0
			for _, l := range c.Lines {
				flat = append(flat, l)
				weight += rcpRefWeight(l)
				if !HourStart(start.Add(seconds(l.At)), time.UTC).Equal(c.Hour) {
					t.Fatalf("seed %d chunk %d holds a line from another hour", seed, ci)
				}
			}
			if len(c.Lines) > 1 && weight > ChunkRunes {
				t.Fatalf("seed %d chunk %d weight %d exceeds ChunkRunes %d", seed, ci, weight, ChunkRunes)
			}
			if len(c.Hash) != 32 || strings.Trim(c.Hash, "0123456789abcdef") != "" {
				t.Fatalf("seed %d chunk %d bad hash %q", seed, ci, c.Hash)
			}
			if seenHash[c.Hash] {
				t.Fatalf("seed %d chunk %d duplicate hash %q", seed, ci, c.Hash)
			}
			seenHash[c.Hash] = true

			until := c.Hour.Sub(start).Seconds() + 3600
			from := c.Hour.Sub(start).Seconds()
			wantEnd := min(to, until)
			sameHourNext := ci+1 < len(chunks) && chunks[ci+1].Hour.Equal(c.Hour)
			if sameHourNext {
				wantEnd = chunks[ci+1].Lines[0].At
				sameHourSplits++
			}
			if c.End != wantEnd {
				t.Fatalf("seed %d chunk %d End = %v, want %v", seed, ci, c.End, wantEnd)
			}
			reached := start.Add(seconds(to))
			heldOverlap := false
			for _, g := range held {
				if g.From < until && g.To > from {
					heldOverlap = true
				}
			}
			if heldOverlap {
				heldChunks++
			}
			wantFinished := (sameHourNext || !reached.Before(c.Hour.Add(time.Hour))) && !heldOverlap
			if c.Finished != wantFinished {
				t.Fatalf("seed %d chunk %d Finished = %v, want %v", seed, ci, c.Finished, wantFinished)
			}
			if c.Finished {
				finishedChunks++
			}
		}
		if len(flat) != len(lines) {
			t.Fatalf("seed %d: flattened lines count %d, want %d", seed, len(flat), len(lines))
		}
		for i := range lines {
			if flat[i] != lines[i] {
				t.Fatalf("seed %d: flattened line %d differs from input", seed, i)
			}
		}
		if len(seenHash) > 1 {
			multiHour++
		}
	}
	if totalChunks == 0 || sameHourSplits == 0 || multiHour == 0 || heldChunks == 0 || finishedChunks == 0 {
		t.Fatalf("vacuous property: chunks=%d splits=%d multi=%d held=%d finished=%d",
			totalChunks, sameHourSplits, multiHour, heldChunks, finishedChunks)
	}
}

func TestKeepRecapTodosMatchesReferenceModel(t *testing.T) {
	whos := []string{"Ann", "Bo", ""}
	whats := []string{"Ship", "Review", "Plan"}
	var assigned, preAssigned, noMatch int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		actions := make([]Action, r.Intn(7))
		for i := range actions {
			actions[i] = Action{Who: rcpPick(r, whos), What: rcpPick(r, whats), At: float64(rcpInt(r, 0, 2000))}
			if r.Intn(5) == 0 {
				actions[i].TodoID = TodoID(fmt.Sprintf("pre%d", i))
			}
		}
		todos := make([]Todo, r.Intn(9))
		for i := range todos {
			todos[i] = Todo{
				Task: rcpRefTaskKey(rcpPick(r, whos), rcpPick(r, whats)),
				At:   float64(rcpInt(r, 0, 2000)),
				Todo: TodoID(fmt.Sprintf("t%d", i+1)),
			}
			if r.Intn(6) == 0 {
				todos[i].Todo = ""
			}
		}
		originalActions := append([]Action(nil), actions...)

		// Independent greedy reference.
		used := map[TodoID]bool{}
		for _, a := range actions {
			if a.TodoID != "" {
				used[a.TodoID] = true
			}
		}
		want := make([]Action, len(actions))
		copy(want, actions)
		gave := false
		for i := range want {
			if want[i].TodoID != "" {
				continue
			}
			key := rcpRefTaskKey(want[i].Who, want[i].What)
			best, bestDist := TodoID(""), float64(1<<40)
			for _, td := range todos {
				dist := td.At - want[i].At
				if dist < 0 {
					dist = -dist
				}
				// The implementation scans todos by distance first and only then checks
				// that the winning id is non-empty; an empty id can shadow a farther one.
				if td.Task == key && !used[td.Todo] && dist <= TodoNearSeconds && dist < bestDist {
					best, bestDist = td.Todo, dist
				}
			}
			if best != "" {
				want[i].TodoID = best
				used[best] = true
				gave = true
			}
		}

		gotGave := KeepRecapTodos(actions, todos)
		if gotGave != gave || !reflect.DeepEqual(actions, want) {
			t.Fatalf("seed %d: got gave=%v %+v\nwant gave=%v %+v", seed, gotGave, actions, gave, want)
		}
		for i := range originalActions {
			if originalActions[i].TodoID != "" {
				preAssigned++
			}
		}
		for _, a := range actions {
			if a.TodoID != "" {
				assigned++
			} else {
				noMatch++
			}
		}
	}
	if assigned == 0 || preAssigned == 0 || noMatch == 0 {
		t.Fatalf("vacuous property: assigned=%d preAssigned=%d noMatch=%d", assigned, preAssigned, noMatch)
	}
}

func TestMeetingNearMatchesReferenceModel(t *testing.T) {
	base := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	var spanTrue, spanFalse, calTrue, calFalse int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		for i := 0; i < 12; i++ {
			from := base.Add(time.Duration(rcpInt(r, -60, 120)) * time.Minute)
			to := from.Add(time.Duration(rcpInt(r, 0, 90)) * time.Minute)
			mFrom := base.Add(time.Duration(rcpInt(r, -90, 180)) * time.Minute)
			var m Meeting
			if i%2 == 0 {
				m = Meeting{Ref: MeetingRef{Kind: RefRecording}, From: mFrom, To: mFrom.Add(time.Duration(rcpInt(r, 0, 90)) * time.Minute)}
				want := !m.From.After(to) && !m.To.Before(from)
				got := MeetingNear(m, from, to)
				if got != want {
					t.Fatalf("seed %d span %d: got %v want %v (m %v..%v entry %v..%v)", seed, i, got, want, m.From, m.To, from, to)
				}
				if got {
					spanTrue++
				} else {
					spanFalse++
				}
			} else {
				m = Meeting{Ref: MeetingRef{Kind: RefEvent}, From: mFrom}
				want := !m.From.Before(from.Add(-MeetingNearWindow)) && !m.From.After(to.Add(MeetingNearWindow))
				got := MeetingNear(m, from, to)
				if got != want {
					t.Fatalf("seed %d cal %d: got %v want %v", seed, i, got, want)
				}
				if got {
					calTrue++
				} else {
					calFalse++
				}
			}
		}
	}
	if spanTrue == 0 || spanFalse == 0 || calTrue == 0 || calFalse == 0 {
		t.Fatalf("vacuous property: span %d/%d cal %d/%d", spanTrue, spanFalse, calTrue, calFalse)
	}
}

func TestBuildDayRecapInvariants(t *testing.T) {
	start := time.Date(2026, 4, 5, 9, 0, 0, 0, time.UTC)
	day := "2026-04-05"
	whos := []string{"Ann", "Bo", "Ghost", ""}
	kinds := []string{"meeting", "outside", "other", ""}
	var built, unusable, entries, points, actions int
	for seed := 1; seed <= rcpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		readN := rcpInt(r, 1, 6)
		read := make([]Line, readN)
		for i := range read {
			who := []string{"Ann", "Bo"}[r.Intn(2)]
			read[i] = Line{N: i + 1, At: float64(rcpInt(r, 0, 600)), Text: who + " talks about item " + fmt.Sprint(i)}
		}
		noted := map[int]bool{}
		for i := range read {
			if r.Intn(4) != 0 {
				noted[read[i].N] = true
			}
		}
		coverTo := float64(rcpInt(r, 0, 700))
		var timeline []AnswerEntry
		for i := 0; i < r.Intn(5); i++ {
			var pts []AnswerPoint
			for j := 0; j < r.Intn(5); j++ {
				line := rcpInt(r, 0, readN+1)
				text := []string{"", "point " + fmt.Sprint(j), "point " + fmt.Sprint(j), strings.Repeat("q", TextRunes)}[r.Intn(4)]
				pts = append(pts, AnswerPoint{Line: line, Text: text, Who: rcpPick(r, whos)})
			}
			timeline = append(timeline, AnswerEntry{
				FromLine: rcpInt(r, 0, readN+1), ToLine: rcpInt(r, 0, readN+1),
				Kind: EntryKind(rcpPick(r, kinds)), Title: rcpPick(r, []string{"", "Title", "  spaced  "}),
				Points: pts,
			})
		}
		var acts []AnswerAction
		for i := 0; i < r.Intn(7); i++ {
			due := []string{"", "2026-04-06", "2027-04-05", "2027-04-06", "2026-04-04", "bad"}[r.Intn(6)]
			by := []string{"", "tomorrow", "Friday"}[r.Intn(3)]
			acts = append(acts, AnswerAction{
				Line: rcpInt(r, 0, readN+1), What: rcpPick(r, []string{"", "Ship", "ship", "Plan"}),
				Who: rcpPick(r, whos), By: by, DueDate: due,
			})
		}
		summary := []string{"", " ", "summary"}[r.Intn(3)]
		in := BuildInput{
			Day: day, StartedAt: start, CoverTo: coverTo, Read: read, Noted: noted,
			Answer: Answer{Summary: summary, Timeline: timeline, Actions: acts},
		}
		rc, err := BuildDayRecap(in)
		if err == ErrUnusable {
			unusable++
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: unexpected error %v", seed, err)
		}
		built++
		if rc.Day != day || rc.Covers.From != 0 || rc.Covers.To != coverTo {
			t.Fatalf("seed %d: header %+v", seed, rc)
		}
		if len(rc.Timeline) > MaxEntries || len(rc.Actions) > ActionMax {
			t.Fatalf("seed %d: caps exceeded: %d/%d", seed, len(rc.Timeline), len(rc.Actions))
		}
		notedTimes := map[float64]bool{}
		for _, l := range read {
			if noted[l.N] {
				notedTimes[l.At] = true
			}
		}
		for i, en := range rc.Timeline {
			entries++
			if i > 0 {
				prev := rc.Timeline[i-1]
				if en.From < prev.From || (en.From == prev.From && en.To < prev.To) {
					t.Fatalf("seed %d: timeline not sorted at %d", seed, i)
				}
			}
			if en.Title == "" || en.From > en.To {
				t.Fatalf("seed %d: entry invalid %+v", seed, en)
			}
			seenText := map[string]bool{}
			for j, p := range en.Points {
				points++
				if !notedTimes[p.At] {
					t.Fatalf("seed %d: point cites un-noted time %v", seed, p.At)
				}
				if p.Text == "" || seenText[p.Text] {
					t.Fatalf("seed %d: duplicate/empty point text %q", seed, p.Text)
				}
				seenText[p.Text] = true
				if j > 0 && p.At < en.Points[j-1].At {
					t.Fatalf("seed %d: points not sorted", seed)
				}
				if p.At < en.From || p.At > en.To {
					t.Fatalf("seed %d: point %v outside span %v..%v", seed, p.At, en.From, en.To)
				}
			}
			if len(en.Points) > EntryPoints {
				t.Fatalf("seed %d: entry points %d over cap", seed, len(en.Points))
			}
		}
		for i, a := range rc.Actions {
			actions++
			if a.ID != ActionID(fmt.Sprintf("a%d", i+1)) {
				t.Fatalf("seed %d: action id %q at %d", seed, a.ID, i)
			}
			if !notedTimes[a.At] {
				t.Fatalf("seed %d: action cites un-noted time %v", seed, a.At)
			}
			if i > 0 && a.At < rc.Actions[i-1].At {
				t.Fatalf("seed %d: actions not sorted", seed)
			}
			if a.DueDate != "" {
				if a.By == "" {
					t.Fatalf("seed %d: due date without By: %+v", seed, a)
				}
				d, perr := time.Parse("2006-01-02", a.DueDate)
				fromDay, _ := time.Parse("2006-01-02", day)
				if perr != nil || d.Before(fromDay) || d.After(fromDay.AddDate(1, 0, 0)) {
					t.Fatalf("seed %d: invalid kept due date %q", seed, a.DueDate)
				}
			}
			for j := 0; j < i; j++ {
				prev := rc.Actions[j]
				if rcpRefTaskKey(prev.Who, prev.What) == rcpRefTaskKey(a.Who, a.What) {
					diff := a.At - prev.At
					if diff < 0 {
						diff = -diff
					}
					if diff <= TodoNearSeconds {
						t.Fatalf("seed %d: duplicate task actions %+v and %+v", seed, prev, a)
					}
				}
			}
		}
	}
	if built == 0 || unusable == 0 || entries == 0 || points == 0 || actions == 0 {
		t.Fatalf("vacuous property: built=%d unusable=%d entries=%d points=%d actions=%d",
			built, unusable, entries, points, actions)
	}
}

func TestRcpTextClipMatchesRuneLimit(t *testing.T) {
	// Guard the reference clip helper against the production contract.
	for _, s := range []string{"", "abc", "世界你好", strings.Repeat("é", 10)} {
		for _, n := range []int{0, 1, 2, 5, 10} {
			got := clipRunes(s, n)
			want := rcpClip(rcpFields(s), n)
			if got != want {
				t.Errorf("clipRunes(%q,%d) = %q, want %q", s, n, got, want)
			}
			if n > 0 && utf8.RuneCountInString(want) > n+1 {
				t.Errorf("reference clip too long: %q for n=%d", want, n)
			}
		}
	}
}
