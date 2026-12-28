package office

import (
	"slices"
	"unicode/utf8"
)

type wordDifferences struct {
	Identical        int `json:"identical"`
	Added            int `json:"added"`
	Removed          int `json:"removed"`
	Moved            int `json:"moved"`
	Replaced         int `json:"replaced"`
	Unresolved       int `json:"unresolved_ranges"`
	UnresolvedBefore int `json:"unresolved_before"`
	UnresolvedAfter  int `json:"unresolved_after"`
}

type changedSegment struct {
	Start  int `json:"start"`
	Length int `json:"length"`
}

type paragraphSide struct {
	paragraphPosition
	Characters   int             `json:"characters"`
	Changed      *changedSegment `json:"changed,omitempty"`
	Excerpt      string          `json:"excerpt,omitempty"`
	ExcerptStart int             `json:"excerpt_start,omitempty"`
	Clipped      bool            `json:"clipped,omitempty"`
}

type uncertainRange struct {
	First paragraphPosition `json:"first"`
	Last  paragraphPosition `json:"last"`
	Count int               `json:"compared_paragraphs"`
}

type paragraphChange struct {
	Kind        string          `json:"kind"`
	Before      *paragraphSide  `json:"before,omitempty"`
	After       *paragraphSide  `json:"after,omitempty"`
	BeforeRange *uncertainRange `json:"before_range,omitempty"`
	AfterRange  *uncertainRange `json:"after_range,omitempty"`
}

type wordComparison struct {
	Basis     string            `json:"basis"`
	Excludes  []string          `json:"excludes"`
	Before    bodySummary       `json:"before"`
	After     bodySummary       `json:"after"`
	Totals    wordDifferences   `json:"totals"`
	Different bool              `json:"different"`
	Limited   bool              `json:"alignment_limited"`
	Revision  string            `json:"revision"`
	Section   string            `json:"section"`
	Matches   int               `json:"matches"`
	Offset    int               `json:"offset"`
	Next      int               `json:"next_offset,omitempty"`
	Changes   []paragraphChange `json:"changes"`
}

// Ranges are one-based Unicode code points. A zero length describes
// where text was inserted or deleted, including at the end of a line.
func paragraphSegments(a, b string) (*changedSegment, *changedSegment) {
	old, newer := []rune(a), []rune(b)
	prefix := 0
	for prefix < min(len(old), len(newer)) && old[prefix] == newer[prefix] {
		prefix++
	}
	i, j := len(old), len(newer)
	for i > prefix && j > prefix && old[i-1] == newer[j-1] {
		i--
		j--
	}
	return &changedSegment{prefix + 1, i - prefix}, &changedSegment{prefix + 1, j - prefix}
}

func paragraphDetails(p bodyParagraph, changed *changedSegment, excerpts bool) *paragraphSide {
	side := &paragraphSide{paragraphPosition: p.at, Characters: utf8.RuneCountInString(p.value), Changed: changed}
	if excerpts {
		runes := []rune(p.value)
		start := 0
		if changed != nil {
			start = max(0, min(changed.Start-1-maxReviewExcerpt/4, len(runes)-maxReviewExcerpt))
		}
		end := min(len(runes), start+maxReviewExcerpt)
		side.Excerpt = string(runes[start:end])
		side.ExcerptStart = start + 1
		side.Clipped = start != 0 || end != len(runes)
	}
	return side
}

// A move requires an exact, globally unique paragraph in the same
// context, unmatched on both sides and separated by retained text.
// Never infer moves across an unresolved pair of ranges.
func (w *wordAlignment) movedParagraphs(before, after []bodyParagraph) (map[int]int, map[int]bool) {
	occurrences := func(lines []bodyParagraph) map[string]int {
		count := make(map[string]int, len(lines))
		for _, p := range lines {
			count[p.value]++
		}
		return count
	}
	oldCount, newCount := occurrences(before), occurrences(after)
	type target struct{ index, span, region int }
	available := map[int]target{}
	region := 0
	for i, g := range w.spans {
		if g.kind == uncertainSpan {
			region++
		}
		if g.kind != gapSpan {
			continue
		}
		for j := g.b; j < g.endB; j++ {
			if newCount[after[j].value] == 1 {
				available[w.after[j]] = target{j, i, region}
			}
		}
	}
	sources, destinations := map[int]int{}, map[int]bool{}
	region = 0
	for i, g := range w.spans {
		if g.kind == uncertainSpan {
			region++
		}
		if g.kind != gapSpan {
			continue
		}
		for j := g.a; j < g.endA; j++ {
			end, ok := available[w.before[j]]
			if ok && end.span != i && end.region == region && oldCount[before[j].value] == 1 {
				sources[j] = end.index
				destinations[end.index] = true
			}
		}
	}
	return sources, destinations
}

func sectionIncludes(section, kind string, before, after []bodyParagraph) bool {
	switch section {
	case "all":
		return true
	case "body", "tables":
		matches := func(p bodyParagraph) bool { return (p.at.Table != 0) == (section == "tables") }
		return slices.ContainsFunc(before, matches) || slices.ContainsFunc(after, matches)
	default:
		return section == kind
	}
}

func wordChanges(before, after wordContent, opt wordDiffOptions, budget alignmentBudget) wordComparison {
	a, b := before.paragraphs, after.paragraphs
	w := alignParagraphs(a, b, budget)
	moves, movedTo := w.movedParagraphs(a, b)
	out := wordComparison{
		Basis:    "stored_main_body_and_table_paragraphs",
		Excludes: []string{"formatting_and_styles", "other_parts", "drawings_and_math", "field_instructions", "deleted_and_move_source_content", "deleted_table_rows_and_cells", "directly_hidden_runs", "empty_paragraphs"},
		Before:   before.summary, After: after.summary, Section: opt.section, Offset: opt.offset, Changes: []paragraphChange{},
	}
	totals := &out.Totals
	emit := func(kind string, left, right []bodyParagraph) {
		out.Different = true
		if !sectionIncludes(opt.section, kind, left, right) {
			return
		}
		out.Matches++
		if out.Matches <= opt.offset || len(out.Changes) >= opt.limit {
			return
		}
		change := paragraphChange{Kind: kind}
		if kind == "unresolved" {
			span := func(items []bodyParagraph) *uncertainRange {
				return &uncertainRange{items[0].at, items[len(items)-1].at, len(items)}
			}
			change.BeforeRange, change.AfterRange = span(left), span(right)
		} else {
			var x, y *changedSegment
			if kind == "replaced" {
				x, y = paragraphSegments(left[0].value, right[0].value)
			}
			if len(left) > 0 {
				change.Before = paragraphDetails(left[0], x, opt.excerpts)
			}
			if len(right) > 0 {
				change.After = paragraphDetails(right[0], y, opt.excerpts)
			}
		}
		out.Changes = append(out.Changes, change)
	}
	for _, g := range w.spans {
		switch g.kind {
		case alignedSpan:
			totals.Identical += g.endA - g.a
		case uncertainSpan:
			totals.Unresolved++
			totals.UnresolvedBefore += g.endA - g.a
			totals.UnresolvedAfter += g.endB - g.b
			out.Limited = true
			emit("unresolved", a[g.a:g.endA], b[g.b:g.endB])
		case gapSpan:
			_, moved := moves[g.a]
			if g.endA-g.a == 1 && g.endB-g.b == 1 && !moved && !movedTo[g.b] {
				if a[g.a].projected == b[g.b].projected {
					totals.Replaced++
					emit("replaced", a[g.a:g.endA], b[g.b:g.endB])
					continue
				}
			}
			for i := g.a; i < g.endA; i++ {
				if j, ok := moves[i]; ok {
					totals.Moved++
					emit("moved", a[i:i+1], b[j:j+1])
				} else {
					totals.Removed++
					emit("removed", a[i:i+1], nil)
				}
			}
			for j := g.b; j < g.endB; j++ {
				if movedTo[j] {
					continue
				}
				totals.Added++
				emit("added", nil, b[j:j+1])
			}
		}
	}
	if end := out.Offset + len(out.Changes); end < out.Matches {
		out.Next = end
	}
	return out
}
