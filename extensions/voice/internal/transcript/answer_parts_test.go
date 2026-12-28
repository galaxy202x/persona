package transcript

import (
	"slices"
	"strings"
	"testing"
)

func TestAnswerPartsBoundaries(t *testing.T) {
	partsOf := func(texts ...string) []AnswerPart {
		out := make([]AnswerPart, len(texts))
		for i, text := range texts {
			out[i] = AnswerPart{Text: text}
		}
		return out
	}
	withTool := func(p AnswerPart) AnswerPart {
		p.BeforeTool = true
		return p
	}
	plain := func(n int) string { return strings.Repeat("x", n) }
	cases := []struct {
		name  string
		parts []AnswerPart
		want  []int
	}{
		{"nil", nil, nil},
		{"empty", []AnswerPart{}, nil},
		{"all blank", partsOf("", "  \n"), nil},
		{"single", partsOf("hello"), []int{0}},
		{"trailing blank skipped", partsOf("hello", "  "), []int{0}},
		{"leading blank dropped", partsOf("  ", "hello"), []int{1}},
		{"earlier normal kept", partsOf("one", "two"), []int{0, 1}},
		{"earlier passing before tool dropped", []AnswerPart{withTool(AnswerPart{Text: "Checking..."}), {Text: "Done."}}, []int{1}},
		{"earlier blank skipped", []AnswerPart{{Text: "  "}, {Text: "Done."}}, []int{1}},
		{"passing at limit 120 dropped", []AnswerPart{withTool(AnswerPart{Text: plain(120)}), {Text: "Done."}}, []int{1}},
		{"over limit 120 kept", []AnswerPart{withTool(AnswerPart{Text: plain(121)}), {Text: "Done."}}, []int{0, 1}},
		{"substantive final widens to 240", []AnswerPart{withTool(AnswerPart{Text: plain(150)}), {Text: plain(49)}}, []int{1}},
		{"over 240 kept", []AnswerPart{withTool(AnswerPart{Text: plain(241)}), {Text: plain(49)}}, []int{0, 1}},
		{"structured final widens to 240", []AnswerPart{withTool(AnswerPart{Text: plain(150)}), {Text: "## Final"}}, []int{1}},
		{"final before tool keeps 120", []AnswerPart{withTool(AnswerPart{Text: plain(100)}), withTool(AnswerPart{Text: plain(100)})}, []int{1}},
		{"final before tool keeps 121", []AnswerPart{withTool(AnswerPart{Text: plain(121)}), withTool(AnswerPart{Text: plain(100)})}, []int{0, 1}},
		{"final 48 stays 120 drops 120", []AnswerPart{withTool(AnswerPart{Text: plain(120)}), {Text: plain(48)}}, []int{1}},
		{"final 48 stays 120 keeps 121", []AnswerPart{withTool(AnswerPart{Text: plain(121)}), {Text: plain(48)}}, []int{0, 1}},
		{"final 49 widens 240", []AnswerPart{withTool(AnswerPart{Text: plain(150)}), {Text: plain(49)}}, []int{1}},
		{"structured earlier kept", []AnswerPart{withTool(AnswerPart{Text: "# Report"}), {Text: "Done."}}, []int{0, 1}},
		{"three sentence earlier kept", []AnswerPart{withTool(AnswerPart{Text: "One. Two. Three."}), {Text: "Done."}}, []int{0, 1}},
		{"two sentence earlier dropped", []AnswerPart{withTool(AnswerPart{Text: "One. Two."}), {Text: "Done."}}, []int{1}},
		{"trailing blank uses previous final", []AnswerPart{withTool(AnswerPart{Text: plain(121)}), withTool(AnswerPart{Text: plain(100)}), {Text: "  "}}, []int{0, 1}},
		{"mixed earlier", []AnswerPart{
			{Text: "intro"},
			withTool(AnswerPart{Text: "working"}),
			withTool(AnswerPart{Text: "## Report"}),
			{Text: ""},
			{Text: "final"},
		}, []int{0, 2, 4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnswerParts(tc.parts)
			if !slices.Equal(got, tc.want) {
				t.Errorf("AnswerParts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStructuredAndPassingLine(t *testing.T) {
	structuredCases := []struct {
		line string
		want bool
	}{
		{"# heading", true},
		{"- item", true},
		{"* item", true},
		{"+ item", true},
		{"> quote", true},
		{"| a | b |", true},
		{"```go", true},
		{"~~~", true},
		{"**bold** lead", true},
		{"__bold__ lead", true},
		{"（note）", true},
		{"(note)", true},
		{"1. item", true},
		{"123) item", true},
		{"1.no space", false},
		{"1)", false},
		{"plain", false},
		{"-no space", false},
		{"a1. item", false},
		{"", false},
	}
	for _, tc := range structuredCases {
		if got := structured(tc.line); got != tc.want {
			t.Errorf("structured(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
	passingCases := []struct {
		name  string
		text  string
		limit int
		want  bool
	}{
		{"empty", "", 120, false},
		{"whitespace", "  \n", 120, false},
		{"plain", "hello", 120, true},
		{"exact limit", strings.Repeat("x", 120), 120, true},
		{"over limit", strings.Repeat("x", 121), 120, false},
		{"cjk exact", strings.Repeat("中", 120), 120, true},
		{"cjk over", strings.Repeat("中", 121), 120, false},
		{"two sentences", "One. Two.", 120, true},
		{"three sentences", "One. Two. Three.", 120, false},
		{"version dot not sentence", "v1.2 works", 120, true},
		{"domain dot not sentence", "example.com ok", 120, true},
		{"two lines", "first line\nsecond line", 120, true},
		{"blank line", "first\n\nsecond", 120, false},
		{"trailing spaces line", "  hello  ", 120, true},
		{"heading", "# title", 120, false},
		{"list", "- item", 120, false},
		{"quote", "> quote", 120, false},
		{"table", "| a |", 120, false},
		{"fence", "```", 120, false},
		{"bold", "**lead**", 120, false},
		{"paren item", "(1) item", 120, false},
		{"numbered item", "1. item", 120, false},
		{"inline code", "run `go test`", 120, true},
		{"japanese sentence", "完了しました。次へ", 120, true},
		{"three japanese sentences", "一。二。三。", 120, false},
	}
	for _, tc := range passingCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := passingLine(tc.text, tc.limit); got != tc.want {
				t.Errorf("passingLine(%q, %d) = %v, want %v", tc.text, tc.limit, got, tc.want)
			}
		})
	}
}

func TestSentencesCounting(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"", 0},
		{"   ", 0},
		{"hello", 1},
		{"hello.", 1},
		{"hello. world.", 2},
		{"Hello.  World", 2},
		{"Hello.\nWorld", 2},
		{"A.B", 1},
		{"A. B", 2},
		{"v1.2", 1},
		{"example.com", 1},
		{"A。B", 2},
		{"A！！B", 2},
		{"。A", 1},
		{"。", 0},
		{"!?", 0},
		{"...", 1},
		{"好…", 1},
		{"好…坏", 2},
		{"A;B", 2},
		{"A;B。", 2},
		{"hello. ", 1},
		{"中。日。", 2},
		{"😀。😀", 2},
	}
	for _, tc := range cases {
		if got := sentences(tc.text); got != tc.want {
			t.Errorf("sentences(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

func TestReplyPlaceholder(t *testing.T) {
	valid := []string{
		"no response requested",
		"No Response Requested.",
		"  (no content) ",
		"(NO CONTENT)!!!",
		"no content",
		"[no content]",
		"no response requested...",
		"(no content)。",
	}
	for _, s := range valid {
		if !ReplyPlaceholder(s) {
			t.Errorf("ReplyPlaceholder(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"",
		"content",
		"no content?",
		"no content,",
		"no content…",
		"no content ?",
		"「no content」",
		"the no content message",
	}
	for _, s := range invalid {
		if ReplyPlaceholder(s) {
			t.Errorf("ReplyPlaceholder(%q) = true, want false", s)
		}
	}
}

func TestTranscriptWireConstants(t *testing.T) {
	if APIRetrying != "（正在重试）" || InterruptedNotice != "已中断" || APIErrorPrefix != "API 错误：" ||
		CompactedNotice != "上下文已压缩" || CompactSummaryNotice != "已从压缩的上下文继续" || CompactNotice != "压缩上下文" ||
		AutoResumeClientIDPrefix != "turn-resume:" {
		t.Fatalf("wire constants changed: retry=%q interrupted=%q prefix=%q compact=%q summary=%q command=%q resume=%q",
			APIRetrying, InterruptedNotice, APIErrorPrefix, CompactedNotice, CompactSummaryNotice, CompactNotice, AutoResumeClientIDPrefix)
	}
}
