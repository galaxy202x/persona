package transcript

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

type transcriptRNG struct{ state uint64 }

func newTranscriptRNG(seed uint64) *transcriptRNG {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &transcriptRNG{state: seed}
}

func (r *transcriptRNG) next() uint64 {
	x := r.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	r.state = x
	return x
}

func (r *transcriptRNG) intn(n int) int { return int(r.next() % uint64(n)) }

var transcriptSeeds = []uint64{1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987, 1597}

func refTerminal(rs []rune, i int) bool {
	switch rs[i] {
	case '。', '！', '？', '!', '?', '；', ';', '…':
		return true
	case '.':
		return i == len(rs)-1 || unicode.IsSpace(rs[i+1])
	}
	return false
}

func refSentences(t string) int {
	rs := []rune(t)
	count, hasWord := 0, false
	for i, r := range rs {
		switch {
		case refTerminal(rs, i):
			if hasWord {
				count++
				hasWord = false
			}
		case !unicode.IsSpace(r):
			hasWord = true
		}
	}
	if hasWord {
		count++
	}
	return count
}

func refStructured(line string) bool {
	for _, p := range []string{"#", "- ", "* ", "+ ", "> ", "|", "```", "~~~", "**", "__", "（", "("} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	i := 0
	for i < len(line) {
		r, size := utf8.DecodeRuneInString(line[i:])
		if !unicode.IsDigit(r) {
			break
		}
		i += size
	}
	if i == 0 {
		return false
	}
	rest := line[i:]
	return strings.HasPrefix(rest, ". ") || strings.HasPrefix(rest, ") ")
}

func refPassingLine(text string, limit int) bool {
	if text == "" || utf8.RuneCountInString(text) > limit {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || refStructured(line) {
			return false
		}
	}
	return refSentences(text) <= 2
}

func refAnswerParts(parts []AnswerPart) []int {
	last := len(parts) - 1
	for last >= 0 && strings.TrimSpace(parts[last].Text) == "" {
		last--
	}
	if last < 0 {
		return nil
	}
	limit := 120
	final := parts[last]
	if !final.BeforeTool && !refPassingLine(strings.TrimSpace(final.Text), 48) {
		limit = 240
	}
	var keep []int
	for i := 0; i < last; i++ {
		text := strings.TrimSpace(parts[i].Text)
		if text != "" && (!parts[i].BeforeTool || !refPassingLine(text, limit)) {
			keep = append(keep, i)
		}
	}
	return append(keep, last)
}

func hasNonTerminalDot(t string) bool {
	rs := []rune(t)
	for i, r := range rs {
		if r == '.' && i != len(rs)-1 && !unicode.IsSpace(rs[i+1]) {
			return true
		}
	}
	return false
}

func TestSentencesBoundedReferenceModel(t *testing.T) {
	if len(transcriptSeeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(transcriptSeeds))
	}
	fragments := []string{"", "a", "b", "word", " ", "  ", "\t", "\n", ".", ". ", "。", "！", "?", ";", "…", "中", "日", "😀", "v1.2", "example.com", "A. ", "B。"}
	var total, zero, one, twoPlus, multiByte, dotNonTerminal, newlineCases int
	checkWithWant := func(s string, want int) {
		total++
		if got := sentences(s); got != want {
			t.Fatalf("sentences(%q) = %d, literal want %d", s, got, want)
		}
		if got := refSentences(s); got != want {
			t.Fatalf("refSentences(%q) = %d, literal want %d", s, got, want)
		}
		if sentences(s+" ") != sentences(s) {
			t.Fatalf("trailing space changed sentences(%q): %d vs %d", s, sentences(s+" "), sentences(s))
		}
		switch {
		case want == 0:
			zero++
		case want == 1:
			one++
		default:
			twoPlus++
		}
		if !isASCIIOnly(s) {
			multiByte++
		}
		if hasNonTerminalDot(s) {
			dotNonTerminal++
		}
		if strings.Contains(s, "\n") {
			newlineCases++
		}
	}
	check := func(s string) { checkWithWant(s, refSentences(s)) }
	for _, fixed := range []struct {
		s    string
		want int
	}{
		{"", 0}, {" ", 0}, {"。", 0}, {"!!", 0}, {"?", 0}, {"。！?", 0}, {" .", 0},
		{"v1.2", 1}, {"A. B.", 2}, {"A. B. C.", 3}, {"中。日。", 2}, {"😀。😀", 2},
		{"a\nb", 1}, {"a.b.c", 1}, {"a...b", 1}, {"a. .b", 2}, {"A！？B", 2},
		{"a；b", 2}, {"a…b", 2}, {"v1.2.3", 1}, {"a.\nb", 2}, {"a . b", 2},
	} {
		checkWithWant(fixed.s, fixed.want)
	}
	for _, seed := range transcriptSeeds {
		rng := newTranscriptRNG(seed)
		for iter := 0; iter < 150; iter++ {
			n := rng.intn(15)
			var b strings.Builder
			for i := 0; i < n; i++ {
				b.WriteString(fragments[rng.intn(len(fragments))])
			}
			check(b.String())
		}
	}
	if total < 2000 || zero < 10 || one < 200 || twoPlus < 200 || multiByte < 300 || dotNonTerminal < 100 || newlineCases < 100 {
		t.Fatalf("anti-vacuity gate failed: total=%d zero=%d one=%d twoPlus=%d multiByte=%d dotNonTerminal=%d newline=%d",
			total, zero, one, twoPlus, multiByte, dotNonTerminal, newlineCases)
	}
}

func isASCIIOnly(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func TestAnswerPartsBoundedReferenceModel(t *testing.T) {
	if len(transcriptSeeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(transcriptSeeds))
	}
	texts := []string{
		"", "  ", "\n", "short", "Working...", "Done.", "# Report", "- item",
		"One. Two.", "One. Two. Three.", "v1.2 ok",
		strings.Repeat("a", 48), strings.Repeat("a", 49),
		strings.Repeat("b", 120), strings.Repeat("b", 121),
		strings.Repeat("c", 240), strings.Repeat("c", 241),
		strings.Repeat("中", 49), strings.Repeat("😀", 121),
		"第一句。第二句。第三句。", "run `test`", "line1\nline2", "line1\n\nline2", "(1) item",
	}
	var total, nilCases, dropped, beforeToolKept, finalBeforeTool, limit240, limit120, multiByte, blankParts int
	check := func(parts []AnswerPart) {
		total++
		got := AnswerParts(parts)
		want := refAnswerParts(parts)
		if !slices.Equal(got, want) {
			t.Fatalf("AnswerParts(%+v) = %v, ref %v", parts, got, want)
		}
		if got == nil {
			nilCases++
		}
		last := len(parts) - 1
		for last >= 0 && strings.TrimSpace(parts[last].Text) == "" {
			last--
		}
		if last >= 0 {
			limit := 120
			final := parts[last]
			if !final.BeforeTool && !refPassingLine(strings.TrimSpace(final.Text), 48) {
				limit = 240
			}
			if limit == 240 {
				limit240++
			} else {
				limit120++
			}
			if final.BeforeTool {
				finalBeforeTool++
			}
			if len(got) > 0 && got[len(got)-1] != last {
				t.Fatalf("AnswerParts(%+v) last = %d, want %d", parts, got[len(got)-1], last)
			}
			if len(got) < last+1 && last > 0 {
				dropped++
			}
			for _, idx := range got {
				if idx >= 0 && idx < len(parts) && parts[idx].BeforeTool && idx != last {
					beforeToolKept++
				}
				if idx >= 0 && idx < len(parts) && !isASCIIOnly(parts[idx].Text) {
					multiByte++
				}
			}
			for i := 0; i < last; i++ {
				if strings.TrimSpace(parts[i].Text) == "" {
					blankParts++
				}
			}
		}
		if slices.Contains(got, -1) {
			t.Fatalf("AnswerParts returned negative index: %v", got)
		}
		for i := 1; i < len(got); i++ {
			if got[i] <= got[i-1] {
				t.Fatalf("AnswerParts indices not strictly increasing: %v", got)
			}
		}
		if got != nil && !slices.Equal(got, AnswerParts(parts)) {
			t.Fatalf("AnswerParts not deterministic for %+v", parts)
		}
	}
	literalParts := []struct {
		name  string
		parts []AnswerPart
		want  []int
	}{
		{"single", []AnswerPart{{Text: "a"}}, []int{0}},
		{"passing dropped", []AnswerPart{{Text: "Working...", BeforeTool: true}, {Text: "Done."}}, []int{1}},
		{"120 dropped", []AnswerPart{{Text: strings.Repeat("a", 120), BeforeTool: true}, {Text: "Done."}}, []int{1}},
		{"121 kept", []AnswerPart{{Text: strings.Repeat("a", 121), BeforeTool: true}, {Text: "Done."}}, []int{0, 1}},
		{"150 with 49 final dropped", []AnswerPart{{Text: strings.Repeat("a", 150), BeforeTool: true}, {Text: strings.Repeat("b", 49)}}, []int{1}},
		{"241 with 49 final kept", []AnswerPart{{Text: strings.Repeat("a", 241), BeforeTool: true}, {Text: strings.Repeat("b", 49)}}, []int{0, 1}},
		{"150 with 48 final kept", []AnswerPart{{Text: strings.Repeat("a", 150), BeforeTool: true}, {Text: strings.Repeat("b", 48)}}, []int{0, 1}},
		{"120 with 48 final dropped", []AnswerPart{{Text: strings.Repeat("a", 120), BeforeTool: true}, {Text: strings.Repeat("b", 48)}}, []int{1}},
		{"structured final", []AnswerPart{{Text: strings.Repeat("a", 150), BeforeTool: true}, {Text: "## F"}}, []int{1}},
		{"final before tool 120", []AnswerPart{{Text: strings.Repeat("a", 100), BeforeTool: true}, {Text: strings.Repeat("b", 100), BeforeTool: true}}, []int{1}},
		{"final before tool 121", []AnswerPart{{Text: strings.Repeat("a", 121), BeforeTool: true}, {Text: strings.Repeat("b", 100), BeforeTool: true}}, []int{0, 1}},
		{"trailing blank", []AnswerPart{{Text: "a"}, {Text: "  "}}, []int{0}},
		{"blank only", []AnswerPart{{Text: "  "}}, nil},
		{"three sentences kept", []AnswerPart{{Text: "One. Two. Three.", BeforeTool: true}, {Text: "Done."}}, []int{0, 1}},
		{"two sentences dropped", []AnswerPart{{Text: "One. Two.", BeforeTool: true}, {Text: "Done."}}, []int{1}},
	}
	literalChecked := 0
	for _, tc := range literalParts {
		literalChecked++
		if got := AnswerParts(tc.parts); !slices.Equal(got, tc.want) {
			t.Fatalf("literal %s: AnswerParts = %v, want %v", tc.name, got, tc.want)
		}
		if got := refAnswerParts(tc.parts); !slices.Equal(got, tc.want) {
			t.Fatalf("literal %s: refAnswerParts = %v, want %v", tc.name, got, tc.want)
		}
	}
	check(nil)
	check([]AnswerPart{})
	check([]AnswerPart{{Text: "  "}})
	check([]AnswerPart{{Text: strings.Repeat("a", 121), BeforeTool: true}, {Text: "Done."}})
	for _, seed := range transcriptSeeds {
		rng := newTranscriptRNG(seed)
		for iter := 0; iter < 100; iter++ {
			count := rng.intn(7)
			parts := make([]AnswerPart, count)
			for i := range parts {
				parts[i] = AnswerPart{Text: texts[rng.intn(len(texts))], BeforeTool: rng.intn(2) == 1}
			}
			check(parts)
		}
	}
	if literalChecked != len(literalParts) || literalChecked < 15 || total < 1600 || nilCases < 100 || dropped < 100 || beforeToolKept < 50 || finalBeforeTool < 100 || limit240 < 200 || limit120 < 100 || multiByte < 100 || blankParts < 100 {
		t.Fatalf("anti-vacuity gate failed: literals=%d total=%d nil=%d dropped=%d beforeToolKept=%d finalBeforeTool=%d limit240=%d limit120=%d multiByte=%d blankParts=%d",
			literalChecked, total, nilCases, dropped, beforeToolKept, finalBeforeTool, limit240, limit120, multiByte, blankParts)
	}
}

func TestTitleAndStripInjectedBoundedProperties(t *testing.T) {
	if len(transcriptSeeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(transcriptSeeds))
	}
	title := "Conversation continuity"
	instruction := "This is a new execution session of the same conversation. Use the following as background and continue with the current message."
	fragments := []string{
		"hello", "world", "  ", "\n", "中文", "😀", "v1.2",
		autoBlock("persona-context", title, instruction, "body"),
		autoBlock("jarvis-context", title, instruction, "body"),
		`<persona-context kind="context" title="Old" url="">body</persona-context>`,
		`<persona-context kind="context" title="T">body</persona-context>`,
		`<system-reminder>note</system-reminder>`,
		`<persona-view-errors kind="x">bad</persona-view-errors>`,
		`<pasted_content id="p">paste</pasted_content id="p">`,
		`<memory-index file="NOTES.md">index</memory-index>`,
		"<persona-con…", "<pers", "<",
		"<system-reminder>tail", "<persona-context kind=\"context\" title=\"X\">\nbody",
		". /tmp/agent-start-1.sh",
		`<a href="x">link</a>`,
		">", `"`, "&amp;",
	}
	var total, changed, titleNonEmpty, titleEmpty, multiByte, contextInputs, partialInputs, idempotentChecks int
	check := func(s string) {
		total++
		si := StripInjected(s)
		if !utf8.ValidString(si) {
			t.Fatalf("StripInjected(%q) produced invalid UTF-8 %q", s, si)
		}
		if si != strings.TrimSpace(si) {
			t.Fatalf("StripInjected(%q) not trimmed: %q", s, si)
		}
		if si != strings.TrimSpace(s) {
			changed++
		}
		if !strings.Contains(si, "<") {
			idempotentChecks++
			if again := StripInjected(si); again != si {
				t.Fatalf("StripInjected not idempotent for %q: %q then %q", s, si, again)
			}
		}
		gotTitle := Title(s)
		if !utf8.ValidString(gotTitle) {
			t.Fatalf("Title(%q) produced invalid UTF-8 %q", s, gotTitle)
		}
		if gotTitle != strings.TrimSpace(gotTitle) {
			t.Fatalf("Title(%q) not trimmed: %q", s, gotTitle)
		}
		if !strings.Contains(gotTitle, "<") {
			if again := Title(gotTitle); again != gotTitle {
				t.Fatalf("Title not idempotent for %q: %q then %q", s, gotTitle, again)
			}
		}
		if gotTitle == "" {
			titleEmpty++
		} else {
			titleNonEmpty++
		}
		if !isASCIIOnly(s) {
			multiByte++
		}
		if strings.Contains(s, `kind="context"`) {
			contextInputs++
		}
		if strings.Contains(s, "<pers") || strings.Contains(s, "<persona-con…") {
			partialInputs++
		}
	}
	for _, fixed := range []string{
		"", " ", "hello", autoBlock("persona-context", title, instruction, "body") + "\nreal",
		`<system-reminder>only</system-reminder>`, `<pasted_content id="a">hello</pasted_content id="a">`,
		`<persona-context kind="context" title="T" url=""></persona-context>`, ". /tmp/agent-start-1.sh",
	} {
		check(fixed)
	}
	for _, seed := range transcriptSeeds {
		rng := newTranscriptRNG(seed)
		for iter := 0; iter < 120; iter++ {
			n := rng.intn(7)
			var b strings.Builder
			for i := 0; i < n; i++ {
				b.WriteString(fragments[rng.intn(len(fragments))])
			}
			check(b.String())
		}
	}
	if total < 1800 || changed < 200 || titleNonEmpty < 300 || titleEmpty < 100 || multiByte < 300 || contextInputs < 100 || partialInputs < 100 || idempotentChecks < 300 {
		t.Fatalf("anti-vacuity gate failed: total=%d changed=%d titleNonEmpty=%d titleEmpty=%d multiByte=%d context=%d partial=%d idempotent=%d",
			total, changed, titleNonEmpty, titleEmpty, multiByte, contextInputs, partialInputs, idempotentChecks)
	}
}

func TestAnswerPartsUTF8BoundariesAndEmptyInputs(t *testing.T) {
	for _, family := range []struct {
		name string
		r    string
	}{
		{"ascii", "a"},
		{"2-byte", "é"},
		{"3-byte", "中"},
		{"4-byte", "😀"},
	} {
		t.Run(family.name, func(t *testing.T) {
			at120 := strings.Repeat(family.r, 120)
			at121 := strings.Repeat(family.r, 121)
			if got := AnswerParts([]AnswerPart{{Text: at120, BeforeTool: true}, {Text: "Done."}}); !slices.Equal(got, []int{1}) {
				t.Errorf("120-rune passing line kept: %v", got)
			}
			if got := AnswerParts([]AnswerPart{{Text: at121, BeforeTool: true}, {Text: "Done."}}); !slices.Equal(got, []int{0, 1}) {
				t.Errorf("121-rune passing line dropped: %v", got)
			}
			at150 := strings.Repeat(family.r, 150)
			at241 := strings.Repeat(family.r, 241)
			if got := AnswerParts([]AnswerPart{{Text: at150, BeforeTool: true}, {Text: strings.Repeat(family.r, 49)}}); !slices.Equal(got, []int{1}) {
				t.Errorf("150-rune line with substantive final kept: %v", got)
			}
			if got := AnswerParts([]AnswerPart{{Text: at241, BeforeTool: true}, {Text: strings.Repeat(family.r, 49)}}); !slices.Equal(got, []int{0, 1}) {
				t.Errorf("241-rune line with substantive final dropped: %v", got)
			}
			if got := AnswerParts([]AnswerPart{{Text: strings.Repeat(family.r, 120), BeforeTool: true}, {Text: strings.Repeat(family.r, 48)}}); !slices.Equal(got, []int{1}) {
				t.Errorf("48-rune final should keep 120 limit: %v", got)
			}
			if got := sentences(strings.Repeat(family.r, 3) + "。"); got != 1 {
				t.Errorf("sentences family %s = %d, want 1", family.name, got)
			}
			if got := sentences(strings.Repeat(family.r, 3) + ". " + strings.Repeat(family.r, 2)); got != 2 {
				t.Errorf("sentences dot family %s = %d, want 2", family.name, got)
			}
			if got := Title(strings.Repeat(family.r, 5)); got != strings.Repeat(family.r, 5) {
				t.Errorf("Title family %s = %q", family.name, got)
			}
			if got := StripInjected("  " + strings.Repeat(family.r, 5) + "  "); got != strings.Repeat(family.r, 5) {
				t.Errorf("StripInjected family %s = %q", family.name, got)
			}
			if ReplyPlaceholder(strings.Repeat(family.r, 5)) {
				t.Errorf("ReplyPlaceholder family %s = true", family.name)
			}
			if key, verb := ActivityKey(strings.Repeat(family.r, 5)); key != "" || verb {
				t.Errorf("ActivityKey family %s = (%q, %v)", family.name, key, verb)
			}
		})
	}
	t.Run("combining marks count as runes", func(t *testing.T) {
		combined120 := strings.Repeat("e\u0301", 60)
		combined121 := strings.Repeat("e\u0301", 60) + "x"
		if got := AnswerParts([]AnswerPart{{Text: combined120, BeforeTool: true}, {Text: "Done."}}); !slices.Equal(got, []int{1}) {
			t.Errorf("120-rune combining text kept: %v", got)
		}
		if got := AnswerParts([]AnswerPart{{Text: combined121, BeforeTool: true}, {Text: "Done."}}); !slices.Equal(got, []int{0, 1}) {
			t.Errorf("121-rune combining text dropped: %v", got)
		}
		if got := sentences("e\u0301. e\u0301"); got != 2 {
			t.Errorf("sentences combining = %d, want 2", got)
		}
	})
	t.Run("empty inputs", func(t *testing.T) {
		if got := DisplayUserPrompt(proto.Item{}); got != "" {
			t.Errorf("DisplayUserPrompt empty = %q", got)
		}
		if got := StripInjected(""); got != "" {
			t.Errorf("StripInjected empty = %q", got)
		}
		if got := Title(""); got != "" {
			t.Errorf("Title empty = %q", got)
		}
		if IsStartScriptTitle("") {
			t.Error("IsStartScriptTitle empty = true")
		}
		if ReplyPlaceholder("") {
			t.Error("ReplyPlaceholder empty = true")
		}
		if key, verb := ActivityKey(""); key != "" || verb {
			t.Errorf("ActivityKey empty = (%q, %v)", key, verb)
		}
		if got := AnswerParts(nil); got != nil {
			t.Errorf("AnswerParts nil = %v", got)
		}
		if got := AnswerParts([]AnswerPart{{}}); got != nil {
			t.Errorf("AnswerParts blank = %v", got)
		}
		if passingLine("", 120) {
			t.Error("passingLine empty = true")
		}
		if got := sentences(""); got != 0 {
			t.Errorf("sentences empty = %d", got)
		}
		if got := dropLeadingBlocks(""); got != "" {
			t.Errorf("dropLeadingBlocks empty = %q", got)
		}
		if got := cutPartialTag(""); got != "" {
			t.Errorf("cutPartialTag empty = %q", got)
		}
		if got := stripAutomaticPromptContext("", true); got != "" {
			t.Errorf("stripAutomaticPromptContext empty = %q", got)
		}
	})
	t.Run("invalid utf8 does not panic", func(t *testing.T) {
		bad := string([]byte{0xff, 0xfe, 'a', 0x80, '<', 0xc0, 0xaf})
		if got := sentences(bad); got < 0 {
			t.Errorf("sentences invalid utf8 = %d", got)
		}
		_ = passingLine(bad, 120)
		_ = StripInjected(bad)
		_ = Title(bad)
		_ = DisplayUserPrompt(proto.Item{Text: bad, FullSize: 1})
		_ = AnswerParts([]AnswerPart{{Text: bad, BeforeTool: true}, {Text: "Done."}})
		_, _ = ActivityKey(bad)
		_ = ReplyPlaceholder(bad)
	})
}
