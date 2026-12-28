package office

import "slices"

// Ignore shifts from a new row or an earlier paragraph. Moving a value
// into another surviving column or table changes what the value describes.
type paragraphKey struct {
	table, column int
	value         string
}

func paragraphIDs(before, after []bodyParagraph) ([]int, []int) {
	codes := make(map[paragraphKey]int, len(before))
	intern := func(lines []bodyParagraph) []int {
		result := make([]int, len(lines))
		for i, p := range lines {
			k := paragraphKey{table: p.projected.table, column: p.projected.column, value: p.value}
			if codes[k] == 0 {
				codes[k] = len(codes) + 1
			}
			result[i] = codes[k]
		}
		return result
	}
	return intern(before), intern(after)
}

type spanKind int

const (
	gapSpan spanKind = iota
	alignedSpan
	uncertainSpan
)

// Half-open ranges refer to the streams of nonempty paragraphs.
type paragraphSpan struct {
	a, endA, b, endB int
	kind             spanKind
}

type alignmentBudget struct {
	matrix, remaining, levels int
}

func standardAlignmentBudget() alignmentBudget {
	return alignmentBudget{matrix: 65536, remaining: 1000000, levels: 8}
}

type wordAlignment struct {
	before, after []int
	budget        alignmentBudget
	spans         []paragraphSpan
}

func (w *wordAlignment) appendSpan(a, endA, b, endB int, kind spanKind) {
	if a == endA && b == endB {
		return
	}
	if n := len(w.spans); n > 0 && w.spans[n-1].kind == kind {
		last := &w.spans[n-1]
		last.endA, last.endB = endA, endB
		return
	}
	w.spans = append(w.spans, paragraphSpan{a: a, endA: endA, b: b, endB: endB, kind: kind})
}

// For small gaps an exact longest common subsequence retains repeated
// lines. On ties, prefer a deletion so the same inputs always paginate
// in the same order. Matrix allocation and cumulative work are bounded.
func (w *wordAlignment) exact(a, endA, b, endB int) {
	rows, cols := endA-a+1, endB-b+1
	cost := rows * cols
	w.budget.remaining -= cost
	score := make([]uint16, cost)
	for i := rows - 2; i >= 0; i-- {
		for j := cols - 2; j >= 0; j-- {
			pos := i*cols + j
			if w.before[a+i] == w.after[b+j] {
				score[pos] = score[pos+cols+1] + 1
			} else {
				score[pos] = max(score[pos+1], score[pos+cols])
			}
		}
	}
	i, j := a, b
	for i < endA && j < endB {
		pos := (i-a)*cols + j - b
		switch {
		case w.before[i] == w.after[j]:
			w.appendSpan(i, i+1, j, j+1, alignedSpan)
			i++
			j++
		case score[pos+cols] >= score[pos+1]:
			w.appendSpan(i, i+1, j, j, gapSpan)
			i++
		default:
			w.appendSpan(i, i, j, j+1, gapSpan)
			j++
		}
	}
	w.appendSpan(i, endA, j, endB, gapSpan)
}

type wordAnchor struct{ a, b int }

// Return a longest increasing sequence of lines unique on both sides
// and whether there was any overlap at all. Traverse in source order,
// never map order. Duplicate-only matches are left for smaller gaps.
func (w *wordAlignment) anchors(a, endA, b, endB int) ([]wordAnchor, bool) {
	unique := func(values []int, start, end int) map[int]int {
		m := make(map[int]int, end-start)
		for i := start; i < end; i++ {
			id := values[i]
			if _, ok := m[id]; ok {
				m[id] = -1
			} else {
				m[id] = i
			}
		}
		return m
	}
	left := unique(w.before, a, endA)
	right := unique(w.after, b, endB)
	overlap := false
	var candidates []wordAnchor
	var previous, tails, last []int
	for i := a; i < endA; i++ {
		id := w.before[i]
		j, ok := right[id]
		if !ok {
			continue
		}
		overlap = true
		if j < 0 || left[id] < 0 {
			continue
		}
		at, _ := slices.BinarySearch(tails, j)
		prev := -1
		if at > 0 {
			prev = last[at-1]
		}
		previous = append(previous, prev)
		index := len(candidates)
		candidates = append(candidates, wordAnchor{i, j})
		if at == len(tails) {
			tails = append(tails, j)
			last = append(last, index)
		} else {
			tails[at], last[at] = j, index
		}
	}
	if len(last) == 0 {
		return nil, overlap
	}
	result := make([]wordAnchor, len(last))
	k := last[len(last)-1]
	for i := len(result) - 1; i >= 0; i-- {
		result[i] = candidates[k]
		k = previous[k]
	}
	return result, true
}

func (w *wordAlignment) align(a, endA, b, endB, level int) {
	startA, startB := a, b
	for a < endA && b < endB && w.before[a] == w.after[b] {
		a++
		b++
	}
	w.appendSpan(startA, a, startB, b, alignedSpan)
	stopA, stopB := endA, endB
	for a < endA && b < endB && w.before[endA-1] == w.after[endB-1] {
		endA--
		endB--
	}
	rows, cols := endA-a+1, endB-b+1
	switch {
	case a == endA || b == endB:
		w.appendSpan(a, endA, b, endB, gapSpan)
	case rows <= min(w.budget.matrix, w.budget.remaining)/cols:
		w.exact(a, endA, b, endB)
	case level >= w.budget.levels:
		w.appendSpan(a, endA, b, endB, uncertainSpan)
	default:
		anchors, overlap := w.anchors(a, endA, b, endB)
		if !overlap {
			w.appendSpan(a, endA, b, endB, gapSpan)
		} else if len(anchors) == 0 {
			w.appendSpan(a, endA, b, endB, uncertainSpan)
		} else {
			for _, pair := range anchors {
				w.align(a, pair.a, b, pair.b, level+1)
				w.appendSpan(pair.a, pair.a+1, pair.b, pair.b+1, alignedSpan)
				a, b = pair.a+1, pair.b+1
			}
			w.align(a, endA, b, endB, level+1)
		}
	}
	w.appendSpan(endA, stopA, endB, stopB, alignedSpan)
}

func alignParagraphs(before, after []bodyParagraph, budget alignmentBudget) wordAlignment {
	left, right := paragraphIDs(before, after)
	w := wordAlignment{before: left, after: right, budget: budget}
	w.align(0, len(left), 0, len(right), 0)
	return w
}
