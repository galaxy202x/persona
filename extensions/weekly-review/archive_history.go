package main

import (
	"context"
	"errors"
	"slices"
)

// Only indexed records may be inspected. The existing review transaction
// updates the index and the corresponding record together. Check the index
// revision again after the last read to avoid joining two archive versions.
type archiveReader interface {
	list(context.Context) (reviewList, string, error)
	review(context.Context, reviewID) (storedReview, error)
}

type historyQuery struct {
	end     reviewID
	against reviewID
	length  int
}

func (q historyQuery) selectIDs(index reviewList) ([]reviewID, map[reviewID]reviewSummary, error) {
	if len(index.Reviews) > keptReviews {
		return nil, nil, errInvalidArchive
	}
	byID := make(map[reviewID]reviewSummary, len(index.Reviews))
	var newest reviewID
	for _, line := range index.Reviews {
		if !validWeek(line.ID.String()) {
			return nil, nil, errInvalidArchive
		}
		if _, found := byID[line.ID]; found {
			return nil, nil, errInvalidArchive
		}
		byID[line.ID] = line
		if line.ID.String() > newest.String() {
			newest = line.ID
		}
	}
	if q.end.String() == "" {
		q.end = newest
	}
	if q.end.String() == "" {
		return nil, nil, errNoHistory
	}
	var ids []reviewID
	if q.against.String() != "" {
		if !validWeek(q.end.String()) || !validWeek(q.against.String()) || q.against.String() >= q.end.String() {
			return nil, nil, errBadPeriod
		}
		ids = []reviewID{q.against, q.end}
	} else {
		var err error
		ids, err = weeksEnding(q.end, q.length)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(byID) == 0 {
		return nil, nil, errNoHistory
	}
	return ids, byID, nil
}

func loadHistory(ctx context.Context, reader archiveReader, q historyQuery) ([]reviewPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	for range 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		index, rev, err := reader.list(ctx)
		if err != nil {
			return nil, errArchiveUnavailable
		}
		ids, byID, err := q.selectIDs(index)
		if err != nil {
			return nil, err
		}
		if rev == "" {
			return nil, errInvalidArchive
		}
		points, problem := readPoints(ctx, reader, ids, byID)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		_, after, err := reader.list(ctx)
		if err != nil {
			return nil, errArchiveUnavailable
		}
		if rev != after {
			continue
		}
		if problem != nil {
			return nil, problem
		}
		return points, nil
	}
	return nil, errArchiveChanged
}

func readPoints(ctx context.Context, reader archiveReader, ids []reviewID, index map[reviewID]reviewSummary) ([]reviewPoint, error) {
	points := make([]reviewPoint, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, found := index[id]
		if !found {
			points = append(points, reviewPoint{id: id, state: "missing"})
			continue
		}
		if line.State != reviewStateReady {
			state := "unavailable"
			if line.State == reviewStateFailed || line.State == reviewStatePreparing {
				state = line.State.String()
			}
			points = append(points, reviewPoint{id: id, state: state})
			continue
		}
		saved, err := reader.review(ctx, id)
		if err != nil {
			return nil, errArchiveUnavailable
		}
		if saved.revision == "" || summaryOf(saved.reviewData) != line {
			return nil, errInvalidArchive
		}
		points = append(points, extractPoint(saved.reviewData))
	}
	return points, nil
}

type comparison struct {
	earlier, later reviewPoint
	alignment      comparability
	differences    map[measureName]int
}

func comparePoints(a, b reviewPoint) comparison {
	result := comparison{earlier: a, later: b, alignment: compareWindows(a.window, b.window), differences: map[measureName]int{}}
	if result.alignment != aligned {
		return result
	}
	for _, key := range trendMeasures {
		left, right := a.value(key), b.value(key)
		if left.known() && right.known() {
			result.differences[key] = right.value - left.value
		}
	}
	return result
}

// A baseline uses the prior measured, aligned windows only. Compare the
// latest week against their median, never a sum of potentially overlapping
// rolling reviews. Each metric tracks its own sample size.
type baseline struct {
	samples    int
	min, max   int
	median     float64
	difference float64
}

func priorBaseline(points []reviewPoint, key measureName) (baseline, bool) {
	if len(points) < 3 {
		return baseline{}, false
	}
	latest := points[len(points)-1]
	current := latest.value(key)
	if !current.known() {
		return baseline{}, false
	}
	values := make([]int, 0, len(points)-1)
	for _, p := range points[:len(points)-1] {
		m := p.value(key)
		if compareWindows(p.window, latest.window) == aligned && m.known() {
			values = append(values, m.value)
		}
	}
	n := len(values)
	if n < 2 {
		return baseline{}, false
	}
	slices.Sort(values)
	median := (float64(values[(n-1)/2]) + float64(values[n/2])) / 2
	return baseline{samples: n, min: values[0], max: values[n-1], median: median, difference: float64(current.value) - median}, true
}

type historyStats struct {
	ready       int
	unavailable int
	unaligned   int
	coverage    map[measureName]int
}

func describeHistory(points []reviewPoint) historyStats {
	out := historyStats{coverage: make(map[measureName]int)}
	if len(points) == 0 {
		return out
	}
	last := points[len(points)-1]
	for i, p := range points {
		if p.state != "ready" {
			out.unavailable++
			continue
		}
		out.ready++
		if i < len(points)-1 && compareWindows(p.window, last.window) != aligned {
			out.unaligned++
		}
		for _, key := range trendMeasures {
			if p.value(key).known() {
				out.coverage[key]++
			}
		}
	}
	return out
}

func historyFailure(err error) string {
	switch {
	case errors.Is(err, errBadPeriod):
		return "bad_period"
	case errors.Is(err, errNoHistory):
		return "empty"
	case errors.Is(err, errArchiveChanged):
		return "changed"
	case errors.Is(err, errInvalidArchive):
		return "inconsistent"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	default:
		return "unavailable"
	}
}
