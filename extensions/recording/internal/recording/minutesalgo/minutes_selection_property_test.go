package minutesalgo

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

const mpSeeds = 16

func mpInt(r *rand.Rand, lo, hi int) int { return lo + r.Intn(hi-lo+1) }

func mpPick(r *rand.Rand, pool []string) string { return pool[r.Intn(len(pool))] }

// mpRefLineWeight is an independent rune budget for a minutes line.
func mpRefLineWeight(l Line) int {
	w := utf8.RuneCountInString(l.Text) + 16
	if l.Persona {
		w += len("Persona") + 3
	} else if l.Speaker != "" {
		tag := strings.ToUpper(l.Speaker)
		if l.Unsure {
			tag += "?"
		}
		w += len(tag) + 3
	}
	return w
}

func TestSpreadNMatchesReferenceModel(t *testing.T) {
	var capped, uncapped, nilOut, firstOnly int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		length := r.Intn(31)
		items := make([]int, length)
		for i := range items {
			items[i] = i
		}
		ns := []int{-2, 0, 1, 2, 3, 5, length - 1, length, length + 1, 35, mpInt(r, -2, 35)}
		for _, n := range ns {
			var want []int
			switch {
			case length <= n:
				want = items
				uncapped++
			case n <= 0:
				want = nil
				nilOut++
			case n == 1:
				want = items[:1]
				firstOnly++
			default:
				want = make([]int, 0, n)
				for i := 0; i < n; i++ {
					want = append(want, items[i*(length-1)/(n-1)])
				}
				capped++
			}
			got := SpreadN(items, n)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d len=%d n=%d: got %v want %v", seed, length, n, got, want)
			}
			if length > n && n >= 2 {
				if got[0] != 0 || got[len(got)-1] != length-1 {
					t.Fatalf("seed %d: endpoints lost: %v", seed, got)
				}
				for i := 1; i < len(got); i++ {
					if got[i] <= got[i-1] {
						t.Fatalf("seed %d: indices not strictly increasing: %v", seed, got)
					}
				}
			}
		}
	}
	if capped == 0 || uncapped == 0 || nilOut == 0 || firstOnly == 0 {
		t.Fatalf("vacuous property: capped=%d uncapped=%d nil=%d first=%d", capped, uncapped, nilOut, firstOnly)
	}
}

func TestChunkLinesMatchesReferenceModel(t *testing.T) {
	texts := []string{"", "a", "hello world", strings.Repeat("x", 40)}
	var single, multi, partials int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		n := r.Intn(8)
		lines := make([]Line, n)
		for i := range lines {
			lines[i] = Line{N: i + 1, Text: texts[r.Intn(len(texts))]}
			if r.Intn(3) == 0 {
				lines[i].Speaker = "s1"
			}
			if r.Intn(4) == 0 {
				lines[i].Persona = true
			}
		}
		one := mpInt(r, 0, 120)
		size := mpInt(r, 20, 120)
		max := mpInt(r, 1, 4)
		original := make([]Line, len(lines))
		copy(original, lines)

		// Independent reference of the documented chunking rule.
		total := 0
		for _, l := range lines {
			total += mpRefLineWeight(l)
		}
		var want [][]Line
		wantPartial := false
		if total <= one {
			if len(lines) > 0 {
				want = [][]Line{lines}
			}
		} else {
			var cur []Line
			w := 0
			for i, l := range lines {
				lw := mpRefLineWeight(l)
				if w > 0 && w+lw > size {
					want = append(want, cur)
					cur, w = nil, 0
					if len(want) == max {
						wantPartial = i < len(lines)
						break
					}
				}
				cur = append(cur, l)
				w += lw
			}
			if !wantPartial && len(cur) > 0 {
				want = append(want, cur)
			}
		}

		got, gotPartial := ChunkLines(lines, one, size, max)
		if gotPartial != wantPartial || !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d params one=%d size=%d max=%d: got %v partial=%v, want %v partial=%v",
				seed, one, size, max, got, gotPartial, want, wantPartial)
		}
		if len(got) > max {
			t.Fatalf("seed %d: chunks %d exceed max %d", seed, len(got), max)
		}
		if !reflect.DeepEqual(lines, original) {
			t.Fatalf("seed %d: input lines mutated", seed)
		}
		if len(got) == 1 && !gotPartial {
			single++
		}
		if len(got) > 1 {
			multi++
		}
		if gotPartial {
			partials++
		}
	}
	if single == 0 || multi == 0 || partials == 0 {
		t.Fatalf("vacuous property: single=%d multi=%d partial=%d", single, multi, partials)
	}
}

func TestStrongTextProperty(t *testing.T) {
	pieces := []string{"alpha", "beta", "42", "世界", "x", "**", "***", " ", "  ", "!", ",", "%", "#", "@", "-", "〔S2〕", "é",
		"**alpha**", "**42**", "**hello world**", "**x y**", "**a**", " tail"}
	var nonEmpty, found, cut, noStrong int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		parts := r.Intn(8)
		var b strings.Builder
		for i := 0; i < parts; i++ {
			b.WriteString(pieces[r.Intn(len(pieces))])
		}
		in := b.String()
		n := mpInt(r, 1, 30)
		text, strong := StrongText(in, n)
		if got := utf8.RuneCountInString(text); got > n {
			t.Fatalf("seed %d: %q longer than %d runes", seed, text, n)
		}
		if strings.Contains(text, "**") {
			t.Fatalf("seed %d: marks left in %q", seed, text)
		}
		if StripSpeakerMarkers(text) != text {
			t.Fatalf("seed %d: speaker marker left in %q", seed, text)
		}
		if strings.HasPrefix(text, " ") || strings.HasSuffix(text, " ") || strings.Contains(text, "  ") {
			t.Fatalf("seed %d: whitespace not folded in %q", seed, text)
		}
		if len(strong) > StrongMax {
			t.Fatalf("seed %d: too many strong entries: %v", seed, strong)
		}
		whole := strings.TrimFunc(text, StrongEdge)
		for _, entry := range strong {
			if entry == "" || utf8.RuneCountInString(entry) > StrongRunes || entry == whole {
				t.Fatalf("seed %d: invalid strong entry %q in %q", seed, entry, text)
			}
		}
		if len(StrongSpans(text, strong)) != len(strong) {
			t.Fatalf("seed %d: strong entries not all found in order: %q %v", seed, text, strong)
		}
		// CardMarkdown must bold exactly the strong spans and escape every other star.
		md := CardMarkdown(text, strong)
		stripped := strings.ReplaceAll(md, "**", "")
		if unescaped := strings.ReplaceAll(stripped, `\*`, "*"); unescaped != text {
			t.Fatalf("seed %d: CardMarkdown(%q,%v) = %q, unescaped %q", seed, text, strong, md, unescaped)
		}
		if text != "" {
			nonEmpty++
		}
		if len(strong) > 0 {
			found++
		} else {
			noStrong++
		}
		if strings.HasSuffix(text, "…") {
			cut++
		}
	}
	if nonEmpty == 0 || found == 0 || cut == 0 || noStrong == 0 {
		t.Fatalf("vacuous property: nonEmpty=%d found=%d cut=%d noStrong=%d", nonEmpty, found, cut, noStrong)
	}
}

func mpNormalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.ReplaceAll(s, "**", "")) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestSameTextProperty(t *testing.T) {
	words := []string{"ship", "the", "release", "1", "2", "发货", "计划", "!", " ", "**", "Café"}
	var ones, zeros, figureMismatch int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		mk := func() string {
			var b strings.Builder
			for i := 0; i < r.Intn(5)+1; i++ {
				b.WriteString(words[r.Intn(len(words))])
			}
			return b.String()
		}
		a, b := mk(), mk()
		got := SameText(a, b)
		if got < 0 || got > 1 {
			t.Fatalf("seed %d: SameText out of range: %v", seed, got)
		}
		if rev := SameText(b, a); rev != got {
			t.Fatalf("seed %d: asymmetric %v vs %v", seed, got, rev)
		}
		fa, fb := FiguresOf(a), FiguresOf(b)
		if !reflect.DeepEqual(fa, fb) {
			figureMismatch++
			if got != 0 {
				t.Fatalf("seed %d: figure mismatch should be 0, got %v (%q vs %q)", seed, got, a, b)
			}
		}
		na, nb := []rune(mpNormalize(a)), []rune(mpNormalize(b))
		if len(na) >= 2 && string(na) == string(nb) {
			if got < 0.999 {
				t.Fatalf("seed %d: identical normalized text %q got %v", seed, string(na), got)
			}
		}
		if len(na) < 2 || len(nb) < 2 {
			if got != 0 {
				t.Fatalf("seed %d: text without bigrams should be 0, got %v", seed, got)
			}
		}
		if got >= 0.999 {
			ones++
		} else if got == 0 {
			zeros++
		}
	}
	if ones == 0 || zeros == 0 || figureMismatch == 0 {
		t.Fatalf("vacuous property: ones=%d zeros=%d figureMismatch=%d", ones, zeros, figureMismatch)
	}
}

func TestDueDateReferenceModel(t *testing.T) {
	days := []string{"2024-02-29", "2026-01-01", "2026-12-31", "2027-06-15"}
	offsets := []int{-10, -1, 0, 1, 364, 365, 366, 367, 400}
	invalidDates := []string{"", "not-a-date", "2026-13-01", "2026-02-30"}
	var accepted, before, after, invalid int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		day := days[r.Intn(len(days))]
		fromDay, _ := time.Parse("2006-01-02", day)
		var candidates []string
		for _, off := range offsets {
			candidates = append(candidates, fromDay.AddDate(0, 0, off).Format("2006-01-02"))
		}
		candidates = append(candidates, fromDay.AddDate(0, 0, mpInt(r, -10, 400)).Format("2006-01-02"))
		candidates = append(candidates, invalidDates...)
		for _, candidate := range candidates {
			want := ""
			if d, err := time.Parse("2006-01-02", strings.TrimSpace(candidate)); err == nil &&
				!d.Before(fromDay) && !d.After(fromDay.AddDate(1, 0, 0)) {
				want = d.Format("2006-01-02")
			}
			got := DueDate(candidate, day)
			if got != want {
				t.Fatalf("seed %d: DueDate(%q,%q) = %q, want %q", seed, candidate, day, got, want)
			}
			switch {
			case want != "":
				accepted++
			case candidate == "" || candidate == "not-a-date" || candidate == "2026-13-01" || candidate == "2026-02-30":
				invalid++
			default:
				d, _ := time.Parse("2006-01-02", candidate)
				if d.Before(fromDay) {
					before++
				} else {
					after++
				}
			}
		}
	}
	if accepted == 0 || before == 0 || after == 0 || invalid == 0 {
		t.Fatalf("vacuous property: accepted=%d before=%d after=%d invalid=%d", accepted, before, after, invalid)
	}
}

func mpHolderValid(raw string) bool {
	s := strings.TrimSpace(raw)
	s = strings.TrimSpace(strings.TrimSuffix(s, "?"))
	if len(s) < 2 || len(s) > 10 {
		return false
	}
	if s[0] != 'S' && s[0] != 's' {
		return false
	}
	if s[1] < '1' || s[1] > '9' {
		return false
	}
	for i := 2; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func TestModelHolderProperty(t *testing.T) {
	var valid, invalid, unsure int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		id := "s" + fmt.Sprint(mpInt(r, 1, 9))
		for i := 0; i < r.Intn(8); i++ {
			id += fmt.Sprint(r.Intn(10))
		}
		isUnsure := r.Intn(2) == 0
		tag := FormatPromptSpeaker(id, isUnsure)
		if tag != strings.ToUpper(id)+map[bool]string{true: "?", false: ""}[isUnsure] {
			t.Fatalf("seed %d: FormatPromptSpeaker(%q,%v) = %q", seed, id, isUnsure, tag)
		}
		if got := ParseModelHolder(tag); got != SpeakerID(id) {
			t.Fatalf("seed %d: ParseModelHolder(%q) = %q, want %q", seed, tag, got, id)
		}
		if got := ParseModelHolder(" " + strings.ToLower(tag) + " "); got != SpeakerID(id) {
			t.Fatalf("seed %d: lowercase parse = %q, want %q", seed, got, id)
		}
		if isUnsure {
			unsure++
		}
		valid++
	}
	invalidInputs := []string{
		"", " ", "?", "S", "s", "S0", "s0", "S 2", "S1??", "?S1", "SS", "1S", "S1a",
		"S1234567890", "s1234567890", "S-1", "S１", " x1", "S1 2",
	}
	for _, in := range invalidInputs {
		if mpHolderValid(in) {
			t.Fatalf("fixture %q should be invalid", in)
		}
		if got := ParseModelHolder(in); got != "" {
			t.Errorf("ParseModelHolder(%q) = %q, want empty", in, got)
		}
		invalid++
	}
	if valid == 0 || invalid == 0 || unsure == 0 {
		t.Fatalf("vacuous property: valid=%d invalid=%d unsure=%d", valid, invalid, unsure)
	}
}

type mpCand struct {
	overlap time.Duration
	gap     time.Duration
	span    time.Duration
}

func mpScore(w CalendarWindow, it CalendarItem) (mpCand, bool) {
	gap := it.At.Sub(w.Start)
	if gap < 0 {
		gap = -gap
	}
	if !it.EndAt.IsZero() && it.EndAt.After(it.At) && !w.To.IsZero() && w.To.After(w.Start) {
		if !it.At.Before(w.To) || !it.EndAt.After(w.Start) {
			return mpCand{}, false
		}
		start := w.Start
		if it.At.After(start) {
			start = it.At
		}
		end := w.To
		if it.EndAt.Before(end) {
			end = it.EndAt
		}
		return mpCand{overlap: end.Sub(start), gap: gap, span: it.EndAt.Sub(it.At)}, true
	}
	if it.At.Before(w.From) || !it.At.Before(w.To) {
		return mpCand{}, false
	}
	return mpCand{gap: gap}, true
}

func mpBetter(a, b mpCand) bool {
	if a.overlap != b.overlap {
		return a.overlap > b.overlap
	}
	if a.gap != b.gap {
		return a.gap < b.gap
	}
	if a.span > 0 && b.span > 0 && a.span != b.span {
		return a.span < b.span
	}
	return false
}

func mpRefMatch(w CalendarWindow, kinds [][]CalendarItem) (int, int) {
	if w.Start.IsZero() {
		return -1, -1
	}
	for ki, items := range kinds {
		best := -1
		var bestCand mpCand
		for ii, it := range items {
			if it.At.IsZero() || strings.TrimSpace(it.Title) == "" {
				continue
			}
			c, ok := mpScore(w, it)
			if !ok {
				continue
			}
			if best == -1 || mpBetter(c, bestCand) {
				best, bestCand = ii, c
			}
		}
		if best != -1 {
			return ki, best
		}
	}
	return -1, -1
}

func TestMatchCalendarProperty(t *testing.T) {
	base := time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)
	var matched, unmatched, spanCandidates, windowCandidates int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		start := base.Add(time.Duration(mpInt(r, -60, 60)) * time.Minute)
		w := CalendarWindow{
			Start: start,
			From:  start.Add(-time.Duration(mpInt(r, 0, 30)) * time.Minute),
			To:    start.Add(time.Duration(mpInt(r, 0, 90)) * time.Minute),
		}
		if r.Intn(6) == 0 {
			w.To = time.Time{}
		}
		var kinds [][]CalendarItem
		for k := 0; k < 2; k++ {
			items := make([]CalendarItem, r.Intn(6))
			for i := range items {
				at := base.Add(time.Duration(mpInt(r, -120, 180)) * time.Minute)
				if r.Intn(8) == 0 {
					at = time.Time{}
				}
				it := CalendarItem{At: at, Title: []string{"", "  ", "Event", "Meeting"}[r.Intn(4)]}
				switch r.Intn(3) {
				case 0:
					it.EndAt = at.Add(time.Duration(mpInt(r, 0, 120)) * time.Minute)
				case 1:
					it.EndAt = at.Add(-time.Duration(mpInt(r, 1, 30)) * time.Minute)
				}
				if !it.EndAt.IsZero() && it.EndAt.After(it.At) {
					spanCandidates++
				} else {
					windowCandidates++
				}
				items[i] = it
			}
			kinds = append(kinds, items)
		}
		wantK, wantI := mpRefMatch(w, kinds)
		gotK, gotI := MatchCalendar(w, kinds...)
		if gotK != wantK || gotI != wantI {
			t.Fatalf("seed %d: MatchCalendar = %d,%d, want %d,%d", seed, gotK, gotI, wantK, wantI)
		}
		if againK, againI := MatchCalendar(w, kinds...); againK != gotK || againI != gotI {
			t.Fatalf("seed %d: MatchCalendar not deterministic", seed)
		}
		if gotK < 0 {
			unmatched++
		} else {
			matched++
			it := kinds[gotK][gotI]
			if it.At.IsZero() || strings.TrimSpace(it.Title) == "" {
				t.Fatalf("seed %d: selected invalid item %+v", seed, it)
			}
		}
	}
	if matched == 0 || unmatched == 0 || spanCandidates == 0 || windowCandidates == 0 {
		t.Fatalf("vacuous property: matched=%d unmatched=%d span=%d window=%d", matched, unmatched, spanCandidates, windowCandidates)
	}
}

func mpWordByte(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func TestSpokenProperty(t *testing.T) {
	names := []string{"Ann", "Bo", "Will", "O'Neil", "张三", "café"}
	tokens := []string{"Ann", "ann", "Bo", "bob", "Will", "will", "张三", "CAFÉ", "x", "1", ",", ".", " ", "_", "'"}
	var hits, misses int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		var b strings.Builder
		name := names[r.Intn(len(names))]
		switch seed % 4 {
		case 0:
			b.WriteString("start " + name + " end")
		case 1:
			b.WriteString("no match here")
		default:
			for i := 0; i < r.Intn(8); i++ {
				b.WriteString(tokens[r.Intn(len(tokens))])
			}
		}
		text := b.String()
		latin := true
		for _, c := range name {
			if c > unicode.MaxASCII {
				latin = false
			}
		}
		var want bool
		if !latin {
			want = strings.Contains(strings.ToLower(text), strings.ToLower(name))
		} else {
			for i := 0; i+len(name) <= len(text); i++ {
				if text[i:i+len(name)] == name && !mpWordByte(text, i-1) && !mpWordByte(text, i+len(name)) {
					want = true
					break
				}
			}
		}
		if got := Spoken(text, name); got != want {
			t.Fatalf("seed %d: Spoken(%q,%q) = %v, want %v", seed, text, name, got, want)
		}
		if want {
			hits++
		} else {
			misses++
		}
	}
	if hits == 0 || misses == 0 {
		t.Fatalf("vacuous property: hits=%d misses=%d", hits, misses)
	}
}

func TestBuildMinutesInvariants(t *testing.T) {
	day := "2026-08-09"
	whos := []string{"Ada", "Bo", "Ghost", ""}
	var built, unusable, points, actions, overviews, reasons int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		readN := mpInt(r, 1, 6)
		read := make([]Line, 0, readN+2)
		for i := 0; i < readN; i++ {
			who := []string{"Ada", "Bo"}[r.Intn(2)]
			read = append(read, Line{N: i + 1, At: float64(mpInt(r, 0, 300)), Text: who + " says item " + fmt.Sprint(i)})
		}
		if r.Intn(2) == 0 {
			read = append(read, Line{Photo: 1, At: float64(mpInt(r, 0, 300)), Text: "photo words"})
		}
		if r.Intn(2) == 0 {
			read = append(read, Line{Artifact: 1, At: float64(mpInt(r, 0, 300)), Text: "artifact words"})
		}
		if r.Intn(3) == 0 {
			read = append(read, Line{N: readN + 1, At: float64(mpInt(r, 0, 300)), Text: "Persona notes", Persona: true})
		}
		forceUnusable := seed%5 == 0
		clean := !forceUnusable && seed%2 == 0
		if forceUnusable {
			in := BuildInput{
				Day: day, Read: read, UntitledTitle: "Untitled",
				Answer: Answer{
					Points:  []Point{{Text: "orphan", Citation: Citation{Line: 999, Photo: 999, Artifact: 999}}},
					Actions: []Action{{What: "orphan", Citation: Citation{Line: 999, Photo: 999, Artifact: 999}}},
				},
			}
			if m, _, err := BuildMinutes(in); !errors.Is(err, ErrMinutesUnusable) || m != nil {
				t.Fatalf("seed %d: expected ErrMinutesUnusable, got %v", seed, err)
			}
			unusable++
			continue
		}
		cite := func() Citation {
			if clean {
				return Citation{Line: mpInt(r, 1, readN)}
			}
			return Citation{Line: mpInt(r, 0, readN+2), Photo: mpInt(r, 0, 2), Artifact: mpInt(r, 0, 2)}
		}
		var topics []Topic
		topicCount := r.Intn(3)
		if clean {
			topicCount = mpInt(r, 1, 2)
		}
		for t := 0; t < topicCount; t++ {
			title := mpPick(r, []string{"", "Design", "  ", "**Plan**", strings.Repeat("T", 45)})
			if clean {
				title = mpPick(r, []string{"Design", "**Plan**", "Plan"})
			}
			topic := Topic{Title: title, Icon: mpPick(r, []string{"design", "unknown", ""})}
			pointCount := r.Intn(4)
			if clean {
				pointCount = mpInt(r, 1, 3)
			}
			for j := 0; j < pointCount; j++ {
				topic.Points = append(topic.Points, Point{Text: mpPick(r, []string{"", "p " + fmt.Sprint(j), "**p " + fmt.Sprint(j) + "**", strings.Repeat("q", MinutesTextRunes)}),
					Citation: cite(), Who: mpPick(r, whos)})
			}
			decisionCount := r.Intn(2)
			if clean {
				decisionCount = mpInt(r, 0, 2)
			}
			for j := 0; j < decisionCount; j++ {
				topic.Decisions = append(topic.Decisions, Item{Text: "d " + fmt.Sprint(j), Citation: cite()})
			}
			topics = append(topics, topic)
		}
		var pts []Point
		var decItems []Item
		if !clean && r.Intn(2) == 0 {
			for i := 0; i < r.Intn(3); i++ {
				pts = append(pts, Point{Text: "outside " + fmt.Sprint(i), Citation: cite()})
			}
		}
		if !clean && r.Intn(2) == 0 {
			for i := 0; i < r.Intn(2); i++ {
				decItems = append(decItems, Item{Text: "dec " + fmt.Sprint(i), Citation: cite()})
			}
		}
		var acts []Action
		actionCount := r.Intn(4)
		if clean {
			actionCount = mpInt(r, 1, 3)
		}
		for i := 0; i < actionCount; i++ {
			by := mpPick(r, []string{"", "tomorrow", "**Friday**"})
			due := mpPick(r, []string{"", "2026-08-10", "2027-08-09", "2027-08-10", "2026-08-08", "bad"})
			acts = append(acts, Action{
				What: mpPick(r, []string{"", "Ship", "ship", "Plan", strings.Repeat("w", MinutesTextRunes)}),
				Who:  mpPick(r, whos), By: by, DueDate: due, Citation: cite(),
			})
		}
		var openItems []Item
		for i := 0; i < r.Intn(3); i++ {
			openItems = append(openItems, Item{Text: "openq " + fmt.Sprint(i), Citation: cite()})
		}
		in := BuildInput{
			Day: day, Read: read, UntitledTitle: "Untitled",
			Answer: Answer{
				Title: mpPick(r, []string{"", "Model title"}), Where: mpPick(r, []string{"", "Room"}),
				Attendees: []string{mpPick(r, whos), mpPick(r, whos)},
				Topics:    topics, Points: pts, Decisions: decItems, Actions: acts, Open: openItems,
				Conclusions: []Conclusion{{Text: "c", Citation: cite()}},
			},
		}
		m, why, err := BuildMinutes(in)
		if err == ErrMinutesUnusable {
			unusable++
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: unexpected error %v", seed, err)
		}
		built++
		if m.Title == "" {
			t.Fatalf("seed %d: empty title", seed)
		}
		if len(m.Points) > MaxItems || len(m.Decisions) > MaxItems || len(m.Actions) > MaxItems || len(m.Open) > MaxItems {
			t.Fatalf("seed %d: cap exceeded", seed)
		}
		times := map[float64]bool{}
		for _, l := range read {
			times[l.At] = true
		}
		for name, list := range map[string][]BuiltPoint{"points": m.Points, "decisions": m.Decisions} {
			seen := map[string]bool{}
			for i, p := range list {
				points++
				if !times[p.At] {
					t.Fatalf("seed %d: %s item cites unknown time %v", seed, name, p.At)
				}
				if p.Text == "" || seen[p.Text] {
					t.Fatalf("seed %d: %s duplicate/empty text %q", seed, name, p.Text)
				}
				seen[p.Text] = true
				if i > 0 && p.At < list[i-1].At {
					t.Fatalf("seed %d: %s not sorted", seed, name)
				}
			}
		}
		for i, a := range m.Actions {
			actions++
			if a.ID != ActionID(fmt.Sprintf("a%d", i+1)) {
				t.Fatalf("seed %d: action id %q at %d", seed, a.ID, i)
			}
			if !times[a.At] {
				t.Fatalf("seed %d: action cites unknown time %v", seed, a.At)
			}
			if i > 0 && a.At < m.Actions[i-1].At {
				t.Fatalf("seed %d: actions not sorted", seed)
			}
			if a.DueDate != "" {
				if a.By == "" {
					t.Fatalf("seed %d: due date without By: %+v", seed, a)
				}
				d, perr := time.Parse("2006-01-02", a.DueDate)
				fromDay, _ := time.Parse("2006-01-02", day)
				if perr != nil || d.Before(fromDay) || d.After(fromDay.AddDate(1, 0, 0)) {
					t.Fatalf("seed %d: invalid due date %q", seed, a.DueDate)
				}
			}
		}
		for i, o := range m.Open {
			if o.Text == "" || (i > 0 && o.At < m.Open[i-1].At) {
				t.Fatalf("seed %d: open item invalid: %+v", seed, m.Open)
			}
		}
		if (m.Overview != nil) != (why == "") {
			t.Fatalf("seed %d: overview=%v why=%q", seed, m.Overview != nil, why)
		}
		if m.Overview != nil {
			overviews++
			bullets := 0
			for _, g := range m.Overview.Groups {
				for _, tp := range g.Topics {
					bullets += len(tp.Bullets)
				}
			}
			if bullets != len(m.Points)+len(m.Decisions) {
				t.Fatalf("seed %d: overview bullets %d != points+decisions %d", seed, bullets, len(m.Points)+len(m.Decisions))
			}
		} else {
			reasons++
		}
	}
	if built == 0 || unusable == 0 || points == 0 || actions == 0 || overviews == 0 || reasons == 0 {
		t.Fatalf("vacuous property: built=%d unusable=%d points=%d actions=%d overviews=%d reasons=%d",
			built, unusable, points, actions, overviews, reasons)
	}
}

func TestCoverPartsInvariants(t *testing.T) {
	var keptRuns, noKeptRuns, extendedRead int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		readN := mpInt(r, 1, 4)
		read := make([]Line, readN)
		for i := range read {
			read[i] = Line{N: i + 1, At: float64(i * 60), Text: "read line"}
		}
		merged := Answer{Title: "M", Attendees: []string{"Ada"}}
		if readN >= 1 && r.Intn(2) == 0 {
			merged.Points = append(merged.Points, Point{Text: "merged point", Citation: Citation{Line: 1}})
		}
		partCount := r.Intn(4)
		parts := make([]Part, partCount)
		for p := range parts {
			pLines := []Line{{N: 100 + p*10, At: float64(1000 + p*700), Text: "part line"}}
			a := Answer{Title: "P"}
			for j := 0; j < r.Intn(3); j++ {
				text := []string{"new point", "merged point", "another point", "发货计划"}[r.Intn(4)]
				a.Points = append(a.Points, Point{Text: text, Citation: Citation{Line: pLines[0].N}})
			}
			for j := 0; j < r.Intn(2); j++ {
				a.Actions = append(a.Actions, Action{Who: mpPick(r, []string{"", "Ada", "Bo"}), What: "ship", Citation: Citation{Line: pLines[0].N}})
			}
			parts[p] = Part{Lines: pLines, Answer: a}
		}
		origRead := append([]Line(nil), read...)
		got, readOut, gaps := CoverParts(merged, read, parts)
		if !reflect.DeepEqual(read, origRead) {
			t.Fatalf("seed %d: caller read slice mutated", seed)
		}
		for i := 1; i < len(readOut); i++ {
			if readOut[i].At < readOut[i-1].At {
				t.Fatalf("seed %d: read output not sorted by At", seed)
			}
		}
		// Every citation in the returned answer resolves in the returned read.
		lineAt, photoAt, artifactAt := map[int]bool{}, map[int]bool{}, map[int]bool{}
		for _, l := range readOut {
			switch {
			case l.Photo > 0:
				photoAt[l.Photo] = true
			case l.Artifact > 0:
				artifactAt[l.Artifact] = true
			default:
				lineAt[l.N] = true
			}
		}
		checkCites := func(label string, c Citation) {
			ok := false
			switch {
			case c.Photo > 0 && photoAt[c.Photo]:
				ok = true
			case c.Line > 0 && lineAt[c.Line]:
				ok = true
			case c.Artifact > 0 && artifactAt[c.Artifact]:
				ok = true
			}
			if !ok {
				t.Fatalf("seed %d: %s citation %+v missing from read", seed, label, c)
			}
		}
		for _, tp := range got.Topics {
			for _, x := range tp.Points {
				checkCites("topic point", x.Citation)
			}
			for _, x := range tp.Decisions {
				checkCites("topic decision", x.Citation)
			}
		}
		for _, x := range got.Points {
			checkCites("point", x.Citation)
		}
		for _, x := range got.Decisions {
			checkCites("decision", x.Citation)
		}
		for _, x := range got.Actions {
			checkCites("action", x.Citation)
		}
		for _, x := range got.Open {
			checkCites("open", x.Citation)
		}
		if len(readOut) > len(read) {
			extendedRead++
		}
		if len(gaps) > 0 {
			keptRuns++
			prevSlot := -2
			for _, g := range gaps {
				if g.Items <= 0 || g.From > g.To {
					t.Fatalf("seed %d: invalid gap %+v", seed, g)
				}
				slot := CoverSlot(g.From)
				if slot <= prevSlot+1 {
					t.Fatalf("seed %d: gaps not separated by at least one bare window: %+v", seed, gaps)
				}
				prevSlot = CoverSlot(g.To)
			}
		} else {
			noKeptRuns++
		}
	}
	if keptRuns == 0 || noKeptRuns == 0 || extendedRead == 0 {
		t.Fatalf("vacuous property: kept=%d none=%d extended=%d", keptRuns, noKeptRuns, extendedRead)
	}
}

func TestBuildDebatesInvariants(t *testing.T) {
	var kept, dropped, settled, open, alsoKept int
	for seed := 1; seed <= mpSeeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		lines := map[int]Line{}
		nLines := mpInt(r, 2, 8)
		for i := 1; i <= nLines; i++ {
			lines[i] = Line{N: i, At: float64(i * 10), End: float64(i*10 + mpInt(r, -5, 10)), UnreliableTiming: r.Intn(2) == 0}
		}
		decisionLines := make([]int, r.Intn(4))
		for i := range decisionLines {
			decisionLines[i] = mpInt(r, 0, nLines+1)
		}
		var raw []Debate
		for d := 0; d < r.Intn(8); d++ {
			deb := Debate{Question: mpPick(r, []string{"", "Q1", "q1", "**Q2**", "Q3", "Q4", "Q5", "Q6", "Q7"}),
				Status: DebateStatus(mpPick(r, []string{"open", "settled", " **SETTLED** ", "other", ""}))}
			for p := 0; p < r.Intn(6); p++ {
				deb.Positions = append(deb.Positions, DebatePosition{
					Stance: mpPick(r, []string{"", "A", "B", "C", "D", "E"}),
					Line:   mpInt(r, 0, nLines+1),
					Who:    mpPick(r, []string{"Ada", "Bo", ""}),
					Holder: mpPick(r, []string{"S1", "s2?", "bad", ""}),
					Also:   []DebateAlso{{Line: mpInt(r, 0, nLines+1), Holder: "S3"}},
				})
			}
			if r.Intn(2) == 0 {
				deb.Outcome = &DebateOutcome{Text: mpPick(r, []string{"", "done", "**done**"}), Line: mpInt(r, 0, nLines+1)}
			}
			raw = append(raw, deb)
		}
		storeSpan := r.Intn(2) == 0
		numbered := r.Intn(2) == 0
		got := BuildDebates(raw, lines, decisionLines, func(w string) string { return w }, storeSpan, numbered)
		if len(got) > DebatesMax {
			t.Fatalf("seed %d: debates %d over cap", seed, len(got))
		}
		seenQ := map[string]bool{}
		for i, d := range got {
			kept++
			if d.Question == "" || seenQ[strings.ToLower(d.Question)] {
				t.Fatalf("seed %d: duplicate/empty question %q", seed, d.Question)
			}
			seenQ[strings.ToLower(d.Question)] = true
			if d.Status != DebateOpen && d.Status != DebateSettled {
				t.Fatalf("seed %d: invalid status %q", seed, d.Status)
			}
			if len(d.Positions) < DebatePosMin || len(d.Positions) > DebatePosMax {
				t.Fatalf("seed %d: positions %d out of range", seed, len(d.Positions))
			}
			if d.At != d.Positions[0].At {
				t.Fatalf("seed %d: debate At %v != first position At %v", seed, d.At, d.Positions[0].At)
			}
			if i > 0 && d.At < got[i-1].At {
				t.Fatalf("seed %d: debates not sorted by At", seed)
			}
			seenStance := map[string]bool{}
			for j, p := range d.Positions {
				if p.Stance == "" || seenStance[p.Stance] {
					t.Fatalf("seed %d: duplicate/empty stance %q", seed, p.Stance)
				}
				seenStance[p.Stance] = true
				if j > 0 && p.At < d.Positions[j-1].At {
					t.Fatalf("seed %d: positions not sorted", seed)
				}
				if storeSpan {
					if p.Span == nil || p.Span[0] > p.Span[1] {
						t.Fatalf("seed %d: bad span %+v", seed, p.Span)
					}
				} else if p.Span != nil {
					t.Fatalf("seed %d: span stored with storeSpan=false", seed)
				}
				if !numbered && (p.SaidBy != "" || len(p.Also) > 0) {
					t.Fatalf("seed %d: holder/also stored with numbered=false: %+v", seed, p)
				}
				if numbered {
					for _, al := range p.Also {
						alsoKept++
						if storeSpan && (al.Span == nil || al.Span[0] > al.Span[1]) {
							t.Fatalf("seed %d: bad also span %+v", seed, al.Span)
						}
					}
				}
			}
			switch d.Status {
			case DebateSettled:
				settled++
				if d.Outcome == nil || d.Outcome.Text == "" {
					t.Fatalf("seed %d: settled debate without outcome: %+v", seed, d)
				}
			default:
				open++
				if d.Outcome != nil {
					t.Fatalf("seed %d: open debate with outcome: %+v", seed, d)
				}
			}
		}
		dropped += len(raw) - len(got)
	}
	if kept == 0 || dropped == 0 || settled == 0 || open == 0 || alsoKept == 0 {
		t.Fatalf("vacuous property: kept=%d dropped=%d settled=%d open=%d also=%d", kept, dropped, settled, open, alsoKept)
	}
}
