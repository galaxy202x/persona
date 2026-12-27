package compaction

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestSummaryRejectsEmptyAndNonTextClaudeCompactSummary(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"empty string", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":""}}`},
		{"whitespace string", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"  \n\t  "}}`},
		{"null content", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":null}}`},
		{"object content", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":{}}}`},
		{"non-text blocks", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"image","source":"x"}]}}`},
		{"whitespace text block", `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"   \n  "}]}}`},
		{"empty codex compacted", `{"type":"compacted","payload":{"message":"   "}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if s, ok := Summary([]byte(tc.line)); ok || s != "" {
				t.Fatalf("Summary(%s) = (%q, %v), want (\"\", false)", tc.name, s, ok)
			}
		})
	}
}

func TestSummaryJoinsMultipleClaudeTextBlocksWithNewline(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "two plain text blocks",
			line: `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"Part one"},{"type":"text","text":"Part two"}]}}`,
			want: "Part one\nPart two",
		},
		{
			name: "interleaved empty and image blocks",
			line: `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"Part one"},{"type":"text","text":""},{"type":"image"},{"type":"text","text":"Part two"}]}}`,
			want: "Part one\nPart two",
		},
		{
			name: "existing trailing newline not doubled",
			line: `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"Part one\n"},{"type":"text","text":"Part two"}]}}`,
			want: "Part one\nPart two",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Summary([]byte(tc.line))
			if !ok || got != tc.want {
				t.Fatalf("Summary(%s) = (%q, %v), want (%q, true)", tc.name, got, ok, tc.want)
			}
		})
	}
}

func TestLastSummaryPreservesPriorSummaryWhenTrailingCompactSummaryIsEmpty(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"first question"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"Valid summary"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"   "}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"image"}]}}`,
		`{"type":"user","message":{"role":"user","content":"follow-up"}}`,
	}, "\n")
	summary, at := LastSummary(strings.NewReader(jsonl))
	if summary != "Valid summary" || at != 2 {
		t.Fatalf("LastSummary = (%q, %d), want (\"Valid summary\", 2)", summary, at)
	}
}

func TestLastSummarySkipsOversizedLinesAndPreservesLineNumbers(t *testing.T) {
	// Exercise both a line larger than maxLine (256) and larger than the 64 KiB reader buffer.
	hugeLine := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("A", 100<<10) + `"}}`
	jsonl := strings.Join([]string{
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"Earlier summary"}}`,
		hugeLine,
		`{"type":"compacted","payload":{"message":"Later summary after attachment"}}`,
	}, "\n")
	summary, at := lastSummary(strings.NewReader(jsonl), 256)
	if summary != "Later summary after attachment" || at != 3 {
		t.Fatalf("lastSummary = (%q, %d), want (\"Later summary after attachment\", 3)", summary, at)
	}
	// Oversized line at EOF without trailing newline must not disturb earlier summary.
	tailHuge := strings.Join([]string{
		`{"type":"compacted","payload":{"message":"Before huge tail"}}`,
		hugeLine,
	}, "\n")
	if summary, at := lastSummary(strings.NewReader(tailHuge), 256); summary != "Before huge tail" || at != 1 {
		t.Fatalf("lastSummary(tailHuge) = (%q, %d), want (\"Before huge tail\", 1)", summary, at)
	}
	// Nil reader returns zero.
	if summary, at := LastSummary(nil); summary != "" || at != 0 {
		t.Fatalf("LastSummary(nil) = (%q, %d), want (\"\", 0)", summary, at)
	}
}

func TestSummaryAndLastSummaryRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const maxLine = 256
		nLines := rapid.IntRange(0, 20).Draw(t, "nLines")
		var lines []string
		wantSummary := ""
		wantAt := 0
		for seq := 1; seq <= nLines; seq++ {
			kind := rapid.IntRange(0, 8).Draw(t, "kind")
			switch kind {
			case 0: // regular user line
				lines = append(lines, `{"type":"user","message":{"role":"user","content":"hello"}}`)
			case 1: // valid Claude string summary
				txt := rapid.StringMatching(`[a-zA-Z0-9]{1,12}`).Draw(t, "claudeStr")
				b, _ := json.Marshal("  " + txt + "  ")
				lines = append(lines, `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":`+string(b)+`}}`)
				wantSummary, wantAt = txt, seq
			case 2: // empty/whitespace Claude string summary
				ws := rapid.SampledFrom([]string{`""`, `"   "`, `"\n\t"`, `null`, `{}`}).Draw(t, "emptyContent")
				lines = append(lines, `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":`+ws+`}}`)
			case 3: // valid multi-block Claude summary
				p1 := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "p1")
				p2 := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "p2")
				lines = append(lines, `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"`+p1+`"},{"type":"image"},{"type":"text","text":"`+p2+`"}]}}`)
				wantSummary, wantAt = p1+"\n"+p2, seq
			case 4: // non-text or blank block Claude summary
				lines = append(lines, `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"image"},{"type":"text","text":"   "}]}}`)
			case 5: // valid Codex compacted
				txt := rapid.StringMatching(`[a-zA-Z0-9]{1,12}`).Draw(t, "codexStr")
				lines = append(lines, `{"type":"compacted","payload":{"message":" `+txt+` "}}`)
				wantSummary, wantAt = txt, seq
			case 6: // empty Codex compacted
				lines = append(lines, `{"type":"compacted","payload":{"message":"  "}}`)
			case 7: // oversized line skipped without disturbing line numbers
				lines = append(lines, `{"type":"user","message":{"role":"user","content":"`+strings.Repeat("x", maxLine+32)+`"}}`)
			default: // blank or malformed line
				lines = append(lines, rapid.SampledFrom([]string{"", "not-json"}).Draw(t, "junk"))
			}
			if s, ok := Summary([]byte(lines[len(lines)-1])); ok && strings.TrimSpace(s) == "" {
				t.Fatalf("Summary returned ok=true with blank text on line %q", lines[len(lines)-1])
			}
		}
		input := strings.Join(lines, "\n")
		if rapid.Bool().Draw(t, "trailingNL") && len(lines) > 0 {
			input += "\n"
		}
		gotSummary, gotAt := lastSummary(strings.NewReader(input), maxLine)
		if gotSummary != wantSummary || gotAt != wantAt {
			t.Fatalf("lastSummary = (%q, %d), want (%q, %d)", gotSummary, gotAt, wantSummary, wantAt)
		}
	})
}
