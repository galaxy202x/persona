package main

import (
	"cmp"
	"slices"
	"strings"
)

// The archive contains up to six effort bars, never the complete set of
// task IDs. A bar can combine several projects. Count it in the workload,
// but never use its value to infer a number for a single project.
type projectBreakdown struct {
	total     metric
	labels    map[string]int
	withheld  int
	grouped   bool
	ambiguous bool
}

// A usable workload page can still omit individual labels. Keep that
// distinct from a partial source, which has no reliable workload at all.
const notListed coverage = "project_unlisted"

func projectCounts(page *reviewPage, total metric) projectBreakdown {
	b := projectBreakdown{total: total}
	if !total.known() {
		return b
	}
	if page == nil || effortTotal(page) != total {
		return projectBreakdown{total: omitted(inconsistent)}
	}
	b.labels = make(map[string]int)
	duplicates := make(map[string]bool)
	for _, m := range page.Measures {
		// Labels are stored in the review's original language. A real
		// project can have the same name as a localized remainder, so hide
		// reserved strings and make missing-name inference conservative.
		switch {
		case recognizes(m.Label, "other_projects"):
			b.grouped = true
			b.withheld += m.Value
		case recognizes(m.Label, "no_project"):
			b.withheld += m.Value
		case !validLabel(m.Label) || strings.TrimSpace(m.Label) != m.Label:
			b.ambiguous = true
			b.withheld += m.Value
		case duplicates[m.Label]:
			b.withheld += m.Value
		default:
			if prior, exists := b.labels[m.Label]; exists {
				b.withheld += prior + m.Value
				b.ambiguous = true
				delete(b.labels, m.Label)
				duplicates[m.Label] = true
				continue
			}
			b.labels[m.Label] = m.Value
		}
	}
	return b
}

func (b projectBreakdown) count(name string) metric {
	if b.total.coverage == "" {
		return omitted(missing)
	}
	if !b.total.known() {
		return b.total
	}
	if value, ok := b.labels[name]; ok {
		return observed(value)
	}
	if b.grouped || b.ambiguous {
		return omitted(notListed)
	}
	return observed(0)
}

type projectObservation struct {
	count metric
	// Tenths of one percentage point. Empty workload has no defined share.
	tenths metric
}

func (b projectBreakdown) observe(name string) projectObservation {
	n := b.count(name)
	row := projectObservation{count: n, tenths: omitted(n.coverage)}
	if !n.known() {
		return row
	}
	if b.total.value == 0 {
		row.tenths = omitted(missing)
		return row
	}
	total := int64(b.total.value)
	row.tenths = observed(int((int64(n.value)*1000 + total/2) / total))
	return row
}

type projectChange struct {
	name       string
	from, to   projectObservation
	delta      metric
	shareDelta metric
	samples    int
	low, high  int
	median     float64
}

type projectReport struct {
	earlier, later  reviewPoint
	alignment       comparability
	rows            []projectChange
	measuredWeeks   int
	incompleteWeeks int
	more            int
	increasing      int
	decreasing      int
	steady          int
	unknown         int
}

const projectRows = 12

// Rank by measurements first, with a deterministic label tie-breaker. Keep
// projects that disappear from the latest complete week so declines are
// visible too. A name seen only in a middle week is still useful for the
// historical baseline, even when both endpoints are zero.
func compareProjects(points []reviewPoint) projectReport {
	if len(points) < 2 {
		return projectReport{alignment: unavailableWindow}
	}
	before, after := points[0], points[len(points)-1]
	out := projectReport{earlier: before, later: after, alignment: compareWindows(before.window, after.window)}
	names := make(map[string]bool)
	for _, p := range points {
		if p.projects.total.known() {
			out.measuredWeeks++
			if p.projects.ambiguous || p.projects.grouped {
				out.incompleteWeeks++
			}
		}
		for name := range p.projects.labels {
			names[name] = true
		}
	}
	for name := range names {
		entry := projectChange{name: name, from: before.projects.observe(name), to: after.projects.observe(name),
			delta: omitted(missing), shareDelta: omitted(missing)}
		if out.alignment == aligned && entry.from.count.known() && entry.to.count.known() {
			entry.delta = observed(entry.to.count.value - entry.from.count.value)
			if entry.from.tenths.known() && entry.to.tenths.known() {
				entry.shareDelta = observed(entry.to.tenths.value - entry.from.tenths.value)
			}
		}
		prior := make([]int, 0, len(points)-1)
		for _, p := range points[:len(points)-1] {
			if compareWindows(p.window, after.window) != aligned {
				continue
			}
			if n := p.projects.count(name); n.known() {
				prior = append(prior, n.value)
			}
		}
		entry.samples = len(prior)
		if entry.samples >= 2 {
			slices.Sort(prior)
			entry.low, entry.high = prior[0], prior[len(prior)-1]
			entry.median = (float64(prior[(len(prior)-1)/2]) + float64(prior[len(prior)/2])) / 2
		}
		switch {
		case !entry.delta.known():
			out.unknown++
		case entry.delta.value > 0:
			out.increasing++
		case entry.delta.value < 0:
			out.decreasing++
		default:
			out.steady++
		}
		out.rows = append(out.rows, entry)
	}
	slices.SortFunc(out.rows, func(a, b projectChange) int {
		rank := func(m metric) int {
			if !m.known() {
				return -1
			}
			return m.value
		}
		return cmp.Or(cmp.Compare(rank(b.to.count), rank(a.to.count)), cmp.Compare(rank(b.from.count), rank(a.from.count)), strings.Compare(a.name, b.name))
	})
	if len(out.rows) > projectRows {
		out.more = len(out.rows) - projectRows
		out.rows = out.rows[:projectRows]
	}
	return out
}
