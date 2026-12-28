package office

import (
	"reflect"
	"testing"
)

func contentLines(text string) wordContent {
	var out wordContent
	for _, r := range text {
		out.summary.Paragraphs++
		out.summary.Compared++
		out.summary.Characters++
		out.paragraphs = append(out.paragraphs, bodyParagraph{at: paragraphPosition{Paragraph: out.summary.Paragraphs}, value: string(r)})
	}
	return out
}

func verifyPartition(t *testing.T, w wordAlignment, report wordComparison) {
	t.Helper()
	x, y := 0, 0
	for _, s := range w.spans {
		if x != s.a || s.a > s.endA || s.endA > len(w.before) || y != s.b || s.b > s.endB || s.endB > len(w.after) || s.a == s.endA && s.b == s.endB {
			t.Fatal("non-contiguous alignment", w.spans)
		}
		if s.kind == alignedSpan {
			if s.endA-s.a != s.endB-s.b {
				t.Fatal("different lengths")
			}
			for i := 0; i < s.endA-s.a; i++ {
				if w.before[s.a+i] != w.after[s.b+i] {
					t.Fatal("different matched lines")
				}
			}
		}
		x, y = s.endA, s.endB
	}
	counts := report.Totals
	common := counts.Identical + counts.Replaced + counts.Moved
	if x != len(w.before) || y != len(w.after) || common+counts.Removed+counts.UnresolvedBefore != x ||
		common+counts.Added+counts.UnresolvedAfter != y || report.Matches != counts.Removed+counts.Added+counts.Replaced+counts.Moved+counts.Unresolved ||
		report.Limited != (counts.Unresolved > 0) || report.Different != (report.Matches > 0) {
		t.Fatal(w, report)
	}
}

func TestWordAlignmentSmallInputsMatchExhaustiveReference(t *testing.T) {
	// A tiny independent enumeration avoids relying on the production
	// alignment rule to verify repeated paragraphs and tie cases.
	var lcs func(a, b string) int
	lcs = func(a, b string) int {
		if a == "" || b == "" {
			return 0
		}
		best := max(lcs(a[1:], b), lcs(a, b[1:]))
		if a[0] == b[0] {
			best = max(best, 1+lcs(a[1:], b[1:]))
		}
		return best
	}
	fixtures := []string{"", "a", "b", "aa", "ab", "ba", "bb", "aaa", "aab", "aba", "abb", "baa", "bab", "bba", "bbb"}
	opt := wordDiffOptions{section: "all", limit: 100}
	budget := standardAlignmentBudget()
	for _, x := range fixtures {
		for _, y := range fixtures {
			a, b := contentLines(x), contentLines(y)
			w := alignParagraphs(a.paragraphs, b.paragraphs, budget)
			result := wordChanges(a, b, opt, budget)
			verifyPartition(t, w, result)
			if result.Totals.Identical != lcs(x, y) || result.Different != (x != y) || result.Limited {
				t.Fatal(x, y, result)
			}
		}
	}
}

func TestWordAnchorsAndAmbiguousRangesUseSeparateBudgets(t *testing.T) {
	opt := wordDiffOptions{section: "all", limit: 100, excerpts: true}
	budget := alignmentBudget{levels: 3, matrix: 4, remaining: 4}
	a, b := contentLines("1x2y3z4"), contentLines("1X2Y3Z4")
	w := alignParagraphs(a.paragraphs, b.paragraphs, budget)
	result := wordChanges(a, b, opt, budget)
	verifyPartition(t, w, result)
	if result.Limited || result.Totals.Identical != 4 || result.Totals.Replaced != 3 || w.budget.remaining != 0 {
		t.Fatal(w, result)
	}

	a, b = contentLines("pababq"), contentLines("pbabaq")
	w = alignParagraphs(a.paragraphs, b.paragraphs, budget)
	result = wordChanges(a, b, opt, budget)
	verifyPartition(t, w, result)
	if !result.Limited || result.Totals.Identical != 2 || result.Totals.UnresolvedBefore != 4 || result.Totals.UnresolvedAfter != 4 ||
		result.Matches != 1 || result.Changes[0].Kind != "unresolved" || result.Changes[0].Before != nil || result.Changes[0].After != nil ||
		result.Changes[0].BeforeRange.First.Paragraph != 2 || result.Changes[0].BeforeRange.Last.Paragraph != 5 ||
		result.Changes[0].AfterRange.Count != 4 {
		t.Fatal(result)
	}
	opt.section = "added"
	if filtered := wordChanges(a, b, opt, budget); filtered.Matches != 0 || !filtered.Limited || !filtered.Different {
		t.Fatal(filtered)
	}
	opt.section = "unresolved"
	if filtered := wordChanges(a, b, opt, budget); !reflect.DeepEqual(result.Changes, filtered.Changes) {
		t.Fatal(filtered)
	}
}

func TestWordAnchorsRespectOrderAndNeverGuessAcrossUncertainRanges(t *testing.T) {
	opt := wordDiffOptions{section: "all", limit: 100}
	budget := alignmentBudget{levels: 4}
	for _, tc := range []struct {
		a, b                         string
		identical, moved, unresolved int
	}{
		{"abcd", "bdac", 2, 2, 0},
		{"xAababB", "AbabaBx", 2, 0, 1},
		{"oaapbbz", "occpddz", 3, 0, 0},
	} {
		a, b := contentLines(tc.a), contentLines(tc.b)
		r := wordChanges(a, b, opt, budget)
		verifyPartition(t, alignParagraphs(a.paragraphs, b.paragraphs, budget), r)
		if r.Totals.Identical != tc.identical || r.Totals.Moved != tc.moved || r.Totals.Unresolved != tc.unresolved {
			t.Fatal(tc, r)
		}
	}
	a, b := contentLines("abcd"), contentLines("bacd")
	if r := wordChanges(a, b, opt, alignmentBudget{}); !r.Limited || r.Totals.Identical != 2 || r.Totals.UnresolvedBefore != 2 {
		t.Fatal(r)
	}
}
