package kernel

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// qpStats counts the work of the query reference-model property test.
type qpStats struct {
	queriesRun   int
	matchedRows  int
	nonEmpty     int
	empty        int
	groupsSeen   int
	multiGroup   int
	pagesChecked int
}

// qpSpace builds a checked space of goals, tasks and notes with deterministic random values for every stored kind.
func qpSpace(t *testing.T, seed uint64) *Space {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, seed*53+17))
	s := sampleSpace()
	s.Entities = nil
	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	const goals, tasks, notes = 5, 16, 6
	gid := func(i int) string { return "g" + strconv.Itoa(i) }
	tid := func(i int) string { return "t" + strconv.Itoa(i) }
	goalStatus := []string{"规划", "进行", "达成", "放弃"}
	taskStatus := []string{"待办", "进行", "完成", "取消"}
	summaries := []string{"alpha", "Beta", "gamma", "delta"}
	areas := []string{"工作", "生活"}
	updated := func(i int) time.Time { return base.Add(time.Duration((i*7+int(seed))%5) * time.Hour) }

	for i := 0; i < tasks; i++ {
		e := &Entity{ID: tid(i), Type: "task", Title: "任务" + strconv.Itoa(i),
			Status: taskStatus[r.IntN(len(taskStatus))], Created: base, Updated: updated(i)}
		vals := map[string]any{}
		if r.IntN(10) < 7 {
			vals["goal"] = gid(r.IntN(goals))
		}
		if r.IntN(10) < 7 {
			vals["effort"] = float64(r.IntN(9))
		}
		if i > 0 && r.IntN(10) < 3 {
			vals["blocked_by"] = []string{tid(r.IntN(i))}
		}
		if len(vals) > 0 {
			e.Values = vals
		}
		if i > 0 && r.IntN(4) == 0 {
			e.Origin = tid(r.IntN(i))
		}
		s.Entities = append(s.Entities, e)
	}
	for i := 0; i < goals; i++ {
		e := &Entity{ID: gid(i), Type: "goal", Title: "目标" + strconv.Itoa(i),
			Status: goalStatus[r.IntN(len(goalStatus))], Created: base, Updated: updated(i + 20)}
		vals := map[string]any{}
		if r.IntN(10) < 6 {
			vals["summary"] = summaries[r.IntN(len(summaries))]
		}
		if r.IntN(10) < 7 {
			vals["area"] = areas[r.IntN(len(areas))]
		}
		if r.IntN(10) < 6 {
			vals["due"] = base.AddDate(0, 0, r.IntN(20)-5).Format(time.DateOnly)
		}
		var picks []string
		for j := 0; j < tasks; j++ {
			if r.IntN(10) < 3 {
				picks = append(picks, tid(j))
			}
		}
		if len(picks) > 0 {
			vals["picks"] = picks
		}
		if len(vals) > 0 {
			e.Values = vals
		}
		s.Entities = append(s.Entities, e)
	}
	bodies := []string{"alpha note", "BETA body", "gamma"}
	for i := 0; i < notes; i++ {
		e := &Entity{ID: "n" + strconv.Itoa(i), Type: "note", Title: "记录" + strconv.Itoa(i),
			Created: base, Updated: updated(i + 30)}
		vals := map[string]any{}
		if r.IntN(10) < 6 {
			vals["about"] = gid(r.IntN(goals))
		}
		if r.IntN(10) < 7 {
			vals["body"] = bodies[r.IntN(len(bodies))]
		}
		if r.IntN(10) < 6 {
			vals["link"] = "https://example.com/n" + strconv.Itoa(i)
		}
		if r.IntN(2) == 0 {
			vals["read"] = r.IntN(2) == 0
		}
		if len(vals) > 0 {
			e.Values = vals
		}
		s.Entities = append(s.Entities, e)
	}
	b := &Base{Format: 1, Spaces: []*Space{s}}
	if err := b.Check(); err != nil {
		t.Fatalf("seed %d: query fixture invalid: %v", seed, err)
	}
	return s
}

// qpIDs flattens the page of a result into ids, group by group.
func qpIDs(res Result) []string {
	var out []string
	for _, g := range res.Groups {
		for _, e := range g.Items {
			out = append(out, e.ID)
		}
	}
	return out
}

// qpDefaultOrder orders entities by updated descending, then id ascending, the kernel's tie-break.
func qpDefaultOrder(list []*Entity) []*Entity {
	out := append([]*Entity(nil), list...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c < 0
		}
		return a.ID < b.ID
	})
	return out
}

// qpPage orders a set by a numeric stored field (unset first ascending, last descending), then the default tie-break,
// and returns the ids of one page.
func qpPage(list []*Entity, by string, desc bool, limit, offset int) []string {
	out := append([]*Entity(nil), list...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		c := 0
		if by != "" {
			av, aok := a.Values[by].(float64)
			bv, bok := b.Values[by].(float64)
			switch {
			case !aok && !bok:
				c = 0
			case !aok:
				c = -1
			case !bok:
				c = 1
			case av < bv:
				c = -1
			case av > bv:
				c = 1
			}
			if desc {
				c = -c
			}
		}
		if c != 0 {
			return c < 0
		}
		if u := b.Updated.Compare(a.Updated); u != 0 {
			return u < 0
		}
		return a.ID < b.ID
	})
	if offset > len(out) {
		return nil
	}
	out = out[offset:]
	if limit > len(out) {
		limit = len(out)
	}
	var ids []string
	for _, e := range out[:limit] {
		ids = append(ids, e.ID)
	}
	return ids
}

// qpFilter selects entities of a type (all types when typ is empty) that satisfy pred.
func qpFilter(s *Space, typ string, pred func(*Entity) bool) []*Entity {
	var out []*Entity
	for _, e := range s.Entities {
		if e == nil {
			continue
		}
		if typ != "" && e.Type != typ {
			continue
		}
		if pred(e) {
			out = append(out, e)
		}
	}
	return out
}

// qpCompareIDs compares ids exactly, reporting a readable diff on mismatch.
func qpCompareIDs(t *testing.T, seed uint64, name string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("seed %d query %s: ids = %v, want %v", seed, name, got, want)
	}
}

// TestQueryReferenceModelProperty checks filter, sort, paging, grouping and aggregate results against a simple
// reference model over sixteen generated spaces.
func TestQueryReferenceModelProperty(t *testing.T) {
	const seeds = 16
	var stats qpStats
	for seed := uint64(1); seed <= seeds; seed++ {
		s := qpSpace(t, seed)
		w := Open(s)
		r := rand.New(rand.NewPCG(seed, seed*71+3))
		run := func(name string, q Query) Result {
			t.Helper()
			res, err := w.Run(q)
			if err != nil {
				t.Fatalf("seed %d query %s: %v", seed, name, err)
			}
			stats.queriesRun++
			stats.matchedRows += res.Total
			if res.Total > 0 {
				stats.nonEmpty++
			} else {
				stats.empty++
			}
			stats.groupsSeen += len(res.Groups)
			if len(res.Groups) > 1 {
				stats.multiGroup++
			}
			return res
		}

		tasks := qpFilter(s, "task", func(*Entity) bool { return true })
		taskStages := []string{"待办", "进行", "完成", "取消"}
		goalOptions := []string{"工作", "生活"}

		// All tasks, in default order.
		res := run("all tasks", Query{Type: "task"})
		qpCompareIDs(t, seed, "all tasks", qpIDs(res), qpPage(tasks, "", false, DefaultLimit, 0))

		// Status eq / ne.
		stage := taskStages[r.IntN(len(taskStages))]
		res = run("status eq", Query{Type: "task", Lens: Lens{Where: []Cond{{Field: "status", Op: "eq", Value: stage}}}})
		want := qpFilter(s, "task", func(e *Entity) bool { return e.Status == stage })
		qpCompareIDs(t, seed, "status eq", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))
		if res.Total != len(want) {
			t.Fatalf("seed %d status eq: total %d, want %d", seed, res.Total, len(want))
		}
		res = run("status ne", Query{Type: "task", Lens: Lens{Where: []Cond{{Field: "status", Op: "ne", Value: stage}}}})
		want = qpFilter(s, "task", func(e *Entity) bool { return e.Status != stage })
		qpCompareIDs(t, seed, "status ne", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Numeric comparisons exclude unset values.
		threshold := r.IntN(9)
		res = run("effort ge", Query{Type: "task", Lens: Lens{Where: []Cond{{Field: "effort", Op: "ge", Value: float64(threshold)}}}})
		want = qpFilter(s, "task", func(e *Entity) bool {
			v, ok := e.Values["effort"].(float64)
			return ok && v >= float64(threshold)
		})
		qpCompareIDs(t, seed, "effort ge", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))
		res = run("effort lt", Query{Type: "task", Lens: Lens{Where: []Cond{{Field: "effort", Op: "lt", Value: float64(threshold)}}}})
		want = qpFilter(s, "task", func(e *Entity) bool {
			v, ok := e.Values["effort"].(float64)
			return ok && v < float64(threshold)
		})
		qpCompareIDs(t, seed, "effort lt", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Enum equality on goals, including unset.
		option := goalOptions[r.IntN(len(goalOptions))]
		res = run("area eq", Query{Type: "goal", Lens: Lens{Where: []Cond{{Field: "area", Op: "eq", Value: option}}}})
		want = qpFilter(s, "goal", func(e *Entity) bool { v, _ := e.Values["area"].(string); return v == option })
		qpCompareIDs(t, seed, "area eq", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Date comparison.
		cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, r.IntN(15)-5).Format(time.DateOnly)
		res = run("due lt", Query{Type: "goal", Lens: Lens{Where: []Cond{{Field: "due", Op: "lt", Value: cutoff}}}})
		want = qpFilter(s, "goal", func(e *Entity) bool {
			v, ok := e.Values["due"].(string)
			return ok && v < cutoff
		})
		qpCompareIDs(t, seed, "due lt", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Relation containment.
		target := "t" + strconv.Itoa(r.IntN(16))
		res = run("picks has", Query{Type: "goal", Lens: Lens{Where: []Cond{{Field: "picks", Op: "has", Value: target}}}})
		want = qpFilter(s, "goal", func(e *Entity) bool {
			ids, ok := e.Values["picks"].([]string)
			return ok && slices.Contains(ids, target)
		})
		qpCompareIDs(t, seed, "picks has", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Unset conditions.
		res = run("summary empty", Query{Type: "goal", Lens: Lens{Where: []Cond{{Field: "summary", Op: "empty"}}}})
		want = qpFilter(s, "goal", func(e *Entity) bool { _, ok := e.Values["summary"]; return !ok })
		qpCompareIDs(t, seed, "summary empty", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))
		res = run("summary set", Query{Type: "goal", Lens: Lens{Where: []Cond{{Field: "summary", Op: "empty", Value: false}}}})
		want = qpFilter(s, "goal", func(e *Entity) bool { _, ok := e.Values["summary"]; return ok })
		qpCompareIDs(t, seed, "summary set", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Text search is a case-insensitive substring of the title or of a text property.
		needle := []string{"alpha", "BETA", "目标", "no-such-text"}[r.IntN(4)]
		res = run("text search", Query{Type: "goal", Text: needle})
		low := strings.ToLower(needle)
		want = qpFilter(s, "goal", func(e *Entity) bool {
			if strings.Contains(strings.ToLower(e.Title), low) {
				return true
			}
			v, ok := e.Values["summary"].(string)
			return ok && strings.Contains(strings.ToLower(v), low)
		})
		qpCompareIDs(t, seed, "text search", qpIDs(res), qpPage(want, "", false, DefaultLimit, 0))

		// Sorting with paging, ascending and descending.
		for _, desc := range []bool{false, true} {
			name := "sort effort asc"
			if desc {
				name = "sort effort desc"
			}
			res = run(name, Query{Type: "task", Lens: Lens{Sort: []Order{{By: "effort", Desc: desc}}}, Limit: 5, Offset: 2})
			stats.pagesChecked++
			qpCompareIDs(t, seed, name, qpIDs(res), qpPage(tasks, "effort", desc, 5, 2))
			if res.Total != len(tasks) {
				t.Fatalf("seed %d %s: total %d, want %d", seed, name, res.Total, len(tasks))
			}
		}

		// Ungrouped paging keeps total and group count.
		res = run("page", Query{Type: "task", Limit: 3, Offset: 2})
		stats.pagesChecked++
		qpCompareIDs(t, seed, "page", qpIDs(res), qpPage(tasks, "", false, 3, 2))
		if res.Total != len(tasks) || len(res.Groups) != 1 || res.Groups[0].Count != len(tasks) {
			t.Fatalf("seed %d page: total %d groups %+v", seed, res.Total, res.Groups)
		}

		// A query that is guaranteed to match nothing still reports zero.
		res = run("empty result", Query{Type: "task", Lens: Lens{Where: []Cond{{Field: "effort", Op: "lt", Value: 0}}}})
		if res.Total != 0 || len(qpIDs(res)) != 0 || len(res.Groups) != 1 || res.Groups[0].Count != 0 {
			t.Fatalf("seed %d empty result: %+v", seed, res)
		}

		// Grouping by status follows the flow order and carries per-group sums.
		res = run("group status", Query{Type: "task", Lens: Lens{Group: "status", Agg: []Agg{{Op: "sum", Of: "effort"}}}})
		var wantKeys []string
		var wantCounts []int
		var wantSums []float64
		for _, st := range taskStages {
			members := qpFilter(s, "task", func(e *Entity) bool { return e.Status == st })
			if len(members) == 0 {
				continue
			}
			sum := 0.0
			for _, e := range members {
				if v, ok := e.Values["effort"].(float64); ok {
					sum += v
				}
			}
			wantKeys = append(wantKeys, st)
			wantCounts = append(wantCounts, len(members))
			wantSums = append(wantSums, sum)
		}
		if len(res.Groups) != len(wantKeys) {
			t.Fatalf("seed %d group status: %d groups, want %d", seed, len(res.Groups), len(wantKeys))
		}
		for i, g := range res.Groups {
			if g.Key != wantKeys[i] || g.Count != wantCounts[i] {
				t.Fatalf("seed %d group status[%d] = %q count %d, want %q count %d", seed, i, g.Key, g.Count, wantKeys[i], wantCounts[i])
			}
			if len(g.Aggs) != 1 || g.Aggs[0].Value == nil || *g.Aggs[0].Value != wantSums[i] {
				t.Fatalf("seed %d group status[%d] sum = %+v, want %v", seed, i, g.Aggs, wantSums[i])
			}
		}
		if res.Total != len(tasks) {
			t.Fatalf("seed %d group status: total %d, want %d", seed, res.Total, len(tasks))
		}

		// Grouping by an enum follows the option order, with unset last.
		res = run("group area", Query{Type: "goal", Lens: Lens{Group: "area", Agg: []Agg{{Op: "count"}}}})
		var areaKeys []string
		var areaCounts []int
		for _, opt := range goalOptions {
			n := len(qpFilter(s, "goal", func(e *Entity) bool { v, _ := e.Values["area"].(string); return v == opt }))
			if n > 0 {
				areaKeys = append(areaKeys, opt)
				areaCounts = append(areaCounts, n)
			}
		}
		if unset := len(qpFilter(s, "goal", func(e *Entity) bool { _, ok := e.Values["area"]; return !ok })); unset > 0 {
			areaKeys = append(areaKeys, "")
			areaCounts = append(areaCounts, unset)
		}
		if len(res.Groups) != len(areaKeys) {
			t.Fatalf("seed %d group area: %d groups, want %d", seed, len(res.Groups), len(areaKeys))
		}
		for i, g := range res.Groups {
			if g.Key != areaKeys[i] || g.Count != areaCounts[i] {
				t.Fatalf("seed %d group area[%d] = %q count %d, want %q count %d", seed, i, g.Key, g.Count, areaKeys[i], areaCounts[i])
			}
			if len(g.Aggs) != 1 || g.Aggs[0].Value == nil || *g.Aggs[0].Value != float64(areaCounts[i]) {
				t.Fatalf("seed %d group area[%d] count agg = %+v", seed, i, g.Aggs)
			}
		}

		// Cross-type phase filter.
		res = run("phase done", Query{Lens: Lens{Where: []Cond{{Field: "phase", Op: "eq", Value: "done"}}}})
		var done []*Entity
		for _, e := range s.Entities {
			if e == nil {
				continue
			}
			ty, ok := s.typeByKey(e.Type)
			if !ok {
				continue
			}
			if st, ok := ty.Stage(e.Status); ok && st.Phase == Done {
				done = append(done, e)
			}
		}
		qpCompareIDs(t, seed, "phase done", qpIDs(res), qpPage(done, "", false, DefaultLimit, 0))
		if res.Total != len(done) {
			t.Fatalf("seed %d phase done: total %d, want %d", seed, res.Total, len(done))
		}
	}

	if stats.queriesRun < 200 || stats.matchedRows < 300 || stats.nonEmpty < 80 || stats.empty < 10 ||
		stats.groupsSeen < 100 || stats.multiGroup < 5 || stats.pagesChecked < 32 {
		t.Fatalf("anti-vacuity gate failed: %+v", stats)
	}
}
