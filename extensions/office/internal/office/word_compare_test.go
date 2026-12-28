package office

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func versionRun(t *testing.T, code int, args ...string) string {
	t.Helper()
	var output, diagnostic bytes.Buffer
	got := Main(append([]string{"word-diff"}, args...), &output, &diagnostic)
	if got != code {
		t.Fatal("unexpected word comparison exit", got, diagnostic.String())
	}
	if code != 0 {
		if output.Len() != 0 || diagnostic.Len() == 0 {
			t.Fatal("partial comparison or missing error")
		}
		return diagnostic.String()
	}
	if !json.Valid(output.Bytes()) || diagnostic.Len() != 0 {
		t.Fatal(output.String(), diagnostic.String())
	}
	return output.String()
}

func wordVersion(t *testing.T, args ...string) (wordComparison, string) {
	t.Helper()
	text := versionRun(t, 0, args...)
	var out wordComparison
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out, text
}

func bodyP(text string) string { return "<w:p><w:r><w:t>" + esc(text) + "</w:t></w:r></w:p>" }

func TestWordVersionsAlignRunFragmentsAndAnInsertedParagraph(t *testing.T) {
	old := reviewDoc(t, wordParts(bodyP("First")+bodyP("Private text")+bodyP("Last")))
	next := reviewDoc(t, wordParts(bodyP("First")+bodyP("Private addition")+`<w:p><w:r><w:rPr><w:b/></w:rPr><w:t xml:space="preserve">Private </w:t></w:r><w:r><w:t>text</w:t></w:r></w:p>`+bodyP("Last")))
	r, data := wordVersion(t, old, next)
	if !r.Different || r.Totals.Added != 1 || r.Totals.Identical != 3 || r.Totals.Replaced != 0 || r.Matches != 1 ||
		r.Changes[0].After.Paragraph != 2 || r.Changes[0].Before != nil || r.Changes[0].After.Characters != 16 {
		t.Fatal(data)
	}
	for _, secret := range []string{old, next, "Private", "First", "Last", "<w:"} {
		if strings.Contains(data, secret) {
			t.Fatal("private text in result", secret)
		}
	}
	if equal, text := wordVersion(t, old, old); equal.Different || equal.Totals.Identical != 3 || len(equal.Changes) > 0 || equal.Changes == nil {
		t.Fatal(text)
	}
	reverse, raw := wordVersion(t, next, old, "--excerpts")
	if reverse.Totals.Removed != 1 || reverse.Changes[0].Before.Excerpt != "Private addition" || reverse.Changes[0].After != nil ||
		strings.Contains(raw, "Private text") {
		t.Fatal(raw)
	}
}

func TestWordDiffKeepsOriginalPositionsAndUsesCodePointRanges(t *testing.T) {
	prefix := strings.Repeat("é", 150)
	suffix := strings.Repeat("b", 100)
	old := reviewDoc(t, wordParts("<w:p/>"+bodyP(prefix+"☀"+suffix)+bodyP("fixed")+bodyP("end")))
	newer := reviewDoc(t, wordParts(bodyP(prefix+"🌤!"+suffix)+bodyP("fixed")+bodyP("end!")))
	r, data := wordVersion(t, old, newer, "--excerpts", "--section", "replaced")
	if r.Totals.Replaced != 2 || r.Before.Empty != 1 || r.Before.Compared != 3 || r.Matches != 2 {
		t.Fatal(data)
	}
	first := r.Changes[0]
	if first.Before.Paragraph != 2 || first.After.Paragraph != 1 || *first.Before.Changed != (changedSegment{151, 1}) ||
		*first.After.Changed != (changedSegment{151, 2}) || first.After.Characters != 252 || !first.Before.Clipped ||
		!first.After.Clipped || first.Before.ExcerptStart != 121 || len([]rune(first.After.Excerpt)) != maxReviewExcerpt ||
		!strings.Contains(first.After.Excerpt, "🌤!") {
		t.Fatal(data)
	}
	last := r.Changes[1]
	if *last.Before.Changed != (changedSegment{4, 0}) || *last.After.Changed != (changedSegment{4, 1}) || last.Before.Clipped {
		t.Fatal(data)
	}
	r, data = wordVersion(t, newer, old)
	if *r.Changes[1].After.Changed != (changedSegment{4, 0}) || r.Changes[0].After.ExcerptStart != 0 || strings.Contains(data, "🌤") {
		t.Fatal(data)
	}
}

func TestWordVersionsOnlyCallUniqueRelocationsMoves(t *testing.T) {
	run := func(lines ...string) string {
		var buf strings.Builder
		for _, p := range lines {
			buf.WriteString(bodyP(p))
		}
		return reviewDoc(t, wordParts(buf.String()))
	}
	before := run("A", "B", "C", "D", "E")
	after := run("B", "C", "D", "A", "E")
	r, data := wordVersion(t, before, after, "--section", "moved", "--excerpts")
	if r.Totals.Moved != 1 || r.Totals.Identical != 4 || r.Matches != 1 ||
		r.Changes[0].Before.Paragraph != 1 || r.Changes[0].After.Paragraph != 4 || r.Changes[0].After.Excerpt != "A" {
		t.Fatal(data)
	}
	before = run("A", "B", "C", "D", "A")
	after = run("B", "C", "D", "A", "A")
	r, data = wordVersion(t, before, after, "--section", "moved")
	if !r.Different || r.Totals.Moved != 0 || r.Totals.Added != 1 || r.Totals.Removed != 1 || r.Matches != 0 {
		t.Fatal(data)
	}
	r, data = wordVersion(t, run("K", "L", "M"), run("N", "O", "M"))
	if r.Totals.Replaced != 0 || r.Totals.Added != 2 || r.Totals.Removed != 2 {
		t.Fatal(data)
	}
}

func TestWordComparisonScopeAndNestedTableCoordinates(t *testing.T) {
	cell := func(content string) string { return "<w:tc>" + content + "</w:tc>" }
	row := func(content string) string { return "<w:tr>" + content + "</w:tr>" }
	table := func(content string) string { return "<w:tbl>" + content + "</w:tbl>" }
	doc := func(body, nested, tail string) string {
		inner := table(row(cell(bodyP(nested))))
		data := row(cell(bodyP("one")) + cell(bodyP("two")+inner+bodyP("after")+bodyP(tail)))
		return reviewDoc(t, wordParts(bodyP(body)+table(data)))
	}
	old, newer := doc("first", "small", "past"), doc("opening", "large", "future")
	r, data := wordVersion(t, old, newer, "--section", "tables")
	if r.Totals.Replaced != 3 || r.Matches != 2 || r.Before.Tables != 2 || r.Before.Rows != 2 || r.Before.Cells != 3 {
		t.Fatal(data)
	}
	if r.Changes[0].Before.paragraphPosition != (paragraphPosition{4, 2, 1, 1, 1}) ||
		r.Changes[1].After.paragraphPosition != (paragraphPosition{6, 1, 1, 2, 3}) {
		t.Fatal(data)
	}
	r, data = wordVersion(t, old, newer, "--section", "body")
	if r.Matches != 1 || r.Changes[0].After.Paragraph != 1 || r.Totals.Replaced != 3 {
		t.Fatal(data)
	}
	rows := func(values ...string) string {
		var entries string
		for _, v := range values {
			entries += row(cell(bodyP(v)))
		}
		return reviewDoc(t, wordParts(table(entries)))
	}
	r, data = wordVersion(t, rows("A", "B"), rows("new", "A", "B"))
	if r.Totals.Added != 1 || r.Totals.Identical != 2 || r.Changes[0].After.Row != 1 {
		t.Fatal(data)
	}
	x := reviewDoc(t, wordParts(table(row(cell(bodyP("A"))+cell("<w:p/>")))))
	y := reviewDoc(t, wordParts(table(row(cell("<w:p/>")+cell(bodyP("A"))))))
	r, data = wordVersion(t, x, y)
	if r.Totals.Moved != 0 || r.Totals.Replaced != 0 || r.Totals.Added != 1 || r.Totals.Removed != 1 {
		t.Fatal(data)
	}
}

func TestWordDiffBindsBothInputsSectionAndExcerptsAcrossPages(t *testing.T) {
	old := reviewDoc(t, wordParts(bodyP("anchor")))
	newer := reviewDoc(t, wordParts(bodyP("a")+bodyP("b")+bodyP("anchor")+bodyP("c")))
	inputs := []string{old, newer}
	var saved [][]byte
	for _, path := range inputs {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		saved = append(saved, b)
	}
	first, data := wordVersion(t, "--limit", "1", old, newer, "--section", "added")
	if first.Matches != 3 || first.Next != 1 || len(first.Changes) != 1 || first.Changes[0].After.Paragraph != 1 || len(first.Revision) != 64 {
		t.Fatal(data)
	}
	more := []string{"--section", "added", "--offset", "1", "--revision", first.Revision}
	second, data := wordVersion(t, append(inputs, more...)...)
	if len(second.Changes) != 2 || second.Next != 0 || second.Offset != 1 || second.Totals != first.Totals || second.Revision != first.Revision ||
		second.Changes[0].After.Paragraph != 2 || second.Changes[1].After.Paragraph != 4 {
		t.Fatal(data)
	}
	for _, args := range [][]string{
		append([]string{newer, old}, more...),
		append([]string{old, newer, "--excerpts"}, more...),
		append([]string{old, newer}, more[2:]...),
	} {
		if msg := versionRun(t, 1, args...); !strings.Contains(msg, "start again") {
			t.Fatal(msg)
		}
	}
	versionRun(t, 2, old, newer, "--section", "added", "--offset", "3", "--revision", first.Revision)
	for i, path := range inputs {
		b, err := os.ReadFile(path)
		if err != nil || !slices.Equal(b, saved[i]) {
			t.Fatal("input changed")
		}
		parts := wordParts(bodyP("anchor"))
		parts["unrelated.xml"] = "<extra/>"
		if err := os.WriteFile(path, makeZip(t, parts), 0600); err != nil {
			t.Fatal(err)
		}
		versionRun(t, 1, append(inputs, more...)...)
		if err := os.WriteFile(path, saved[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWordDiffValidatesEveryFlagBeforeReading(t *testing.T) {
	files := []string{"private-name.docx", "second.DOCX"}
	if _, ok := parseWordDiff(files); !ok {
		t.Fatal("uppercase extension")
	}
	for _, extra := range [][]string{
		{"third.docx"}, {"--section", "changes"}, {"--section"}, {"--section", "all", "--section", "body"},
		{"--limit", "101"}, {"--limit", "0"}, {"--limit", "-1"}, {"--offset", "1"}, {"--offset", "40001"},
		{"--revision", "bad"}, {"--revision", strings.Repeat("z", 64)}, {"--excerpts", "--excerpts"},
		{"--excerpts=true"}, {"--limit", "1", "--limit", "2"}, {"--output", "private-name.docx"},
	} {
		if msg := versionRun(t, 2, append(files, extra...)...); strings.Contains(msg, "private-name") {
			t.Fatal("private input in usage error")
		}
	}
	versionRun(t, 2, "a.docx")
	versionRun(t, 2, "a.doc", "b.docx")
	versionRun(t, 2, "a.docx", ".docx")
}
