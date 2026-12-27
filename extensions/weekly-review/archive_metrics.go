package main

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// These are measurements found in a review, not a second task or activity
// query. A valid zero is distinct from the absence of a source or page.
type coverage string

const (
	measured     coverage = "measured"
	missing      coverage = "missing"
	switchedOff  coverage = "off"
	incomplete   coverage = "partial"
	unavailable  coverage = "unavailable"
	inconsistent coverage = "inconsistent"
)

type metric struct {
	value    int
	coverage coverage
}

func observed(n int) metric          { return metric{value: n, coverage: measured} }
func omitted(reason coverage) metric { return metric{coverage: reason} }
func (m metric) known() bool         { return m.coverage == measured }

type measureName string

const (
	completed       measureName = "completed"
	opened          measureName = "opened"
	stalled         measureName = "stalled"
	workedOn        measureName = "worked"
	ownerMessages   measureName = "messages"
	activeDays      measureName = "active_days"
	weekendMessages measureName = "weekend"
)

var trendMeasures = []measureName{completed, opened, stalled, workedOn, ownerMessages, activeDays, weekendMessages}

type reviewPoint struct {
	id       reviewID
	version  int
	state    string
	window   weekWindow
	measures map[measureName]metric
	peak     *hourPeak
	visible  []labelPair
	hidden   int
	projects projectBreakdown
}

type labelPair struct{ title, project string }
type hourPeak struct{ start, count int }

func (p reviewPoint) value(key measureName) metric {
	if m, ok := p.measures[key]; ok {
		return m
	}
	return omitted(missing)
}

func (p *reviewPoint) omit(keys []measureName, why coverage) {
	for _, key := range keys {
		p.measures[key] = omitted(why)
	}
}

func recognizes(label, key string) bool {
	if label == "" {
		return false
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if label == textFor(lang, key) {
			return true
		}
	}
	return false
}

func sourceCoverage(sources []reviewSourceUse, kind reviewSource) (coverage, int) {
	var got *reviewSourceUse
	for i := range sources {
		if sources[i].Source != kind {
			continue
		}
		if got != nil {
			return inconsistent, 0
		}
		got = &sources[i]
	}
	switch {
	case got == nil:
		return missing, 0
	case got.Count < 0 || got.Count > maxCount:
		return inconsistent, 0
	case !got.Used && recognizes(got.Note, "source_off"):
		return switchedOff, 0
	case recognizes(got.Note, "source_incomplete"):
		return incomplete, 0
	case !got.Used:
		return unavailable, 0
	case got.Note != "":
		return incomplete, 0
	}
	return measured, got.Count
}

const maxCount = 1_000_000_000

// Keep only numeric fields and the explicitly displayed stalled titles.
// Narrative pages, model scripts and appointment data never enter analysis.
func extractPoint(d reviewData) reviewPoint {
	p := reviewPoint{id: d.ID, version: d.Version, state: d.State.String(), measures: make(map[measureName]metric)}
	if d.State != reviewStateReady {
		if d.State != reviewStatePreparing && d.State != reviewStateFailed {
			p.state = "unavailable"
		}
		return p
	}
	window, ok := savedWindow(d)
	if !ok || d.Version <= 0 {
		p.state = "invalid"
		return p
	}
	p.window = window
	pages := map[reviewPageKind]*reviewPage{}
	for i := range d.Pages {
		k := d.Pages[i].Kind
		if _, exists := pages[k]; exists {
			pages[k] = nil
		} else {
			pages[k] = &d.Pages[i]
		}
	}
	p.readTasks(d.Sources, pages)
	p.projects = projectCounts(pages[reviewPageKindEffort], p.value(workedOn))
	p.readActivity(d.Sources, pages)
	return p
}

// A summary label on an older review can be in a different language from
// the current request. Never assign an unknown or duplicated label by order.
func summaryCount(page *reviewPage, key string, unit reviewUnit) metric {
	if page == nil {
		return omitted(missing)
	}
	result := omitted(missing)
	for _, m := range page.Measures {
		if !recognizes(m.Label, key) {
			continue
		}
		if result.known() || m.Unit != unit || m.Value < 0 || m.Value > maxCount {
			return omitted(inconsistent)
		}
		result = observed(m.Value)
	}
	return result
}

func itemCount(page *reviewPage, cap int) metric {
	if page == nil {
		return omitted(missing)
	}
	n := len(page.Items)
	if page.More < 0 || n > cap || page.More > maxCount-n || page.More > 0 && n != cap {
		return omitted(inconsistent)
	}
	return observed(n + page.More)
}

func effortTotal(page *reviewPage) metric {
	if page == nil {
		return omitted(missing)
	}
	if len(page.Measures) > effortBars || page.More != 0 {
		return omitted(inconsistent)
	}
	total := 0
	for _, m := range page.Measures {
		if m.Unit != reviewUnitTodos || m.Value < 0 || total > maxCount-m.Value {
			return omitted(inconsistent)
		}
		total += m.Value
	}
	return observed(total)
}

func (p *reviewPoint) readTasks(sources []reviewSourceUse, pages map[reviewPageKind]*reviewPage) {
	taskKeys := []measureName{completed, opened, stalled, workedOn}
	quality, total := sourceCoverage(sources, reviewSourceTodos)
	if quality != measured {
		p.omit(taskKeys, quality)
		return
	}
	summary := pages[reviewPageKindSummary]
	done := summaryCount(summary, "measure_done", reviewUnitTodos)
	detail := itemCount(pages[reviewPageKindDone], doneItems)
	switch {
	case detail.coverage == inconsistent || done.known() && detail.known() && done.value != detail.value:
		done = omitted(inconsistent)
	case done.coverage == missing && detail.known():
		done = detail
	}
	p.measures[completed] = done
	p.measures[opened] = summaryCount(summary, "measure_new", reviewUnitTodos)
	p.measures[workedOn] = effortTotal(pages[reviewPageKindEffort])
	stuck := pages[reviewPageKindStuck]
	p.measures[stalled] = itemCount(stuck, stuckItems)
	for _, key := range taskKeys {
		if m := p.value(key); m.known() && m.value > total {
			p.measures[key] = omitted(inconsistent)
		}
	}
	if !p.value(stalled).known() {
		return
	}
	p.hidden = stuck.More
	for _, item := range stuck.Items {
		title := strings.TrimSpace(item.Text)
		project := strings.TrimSpace(item.Project)
		if !validLabel(title) || project != "" && !validLabel(project) {
			p.hidden++
			continue
		}
		p.visible = append(p.visible, labelPair{title: title, project: project})
	}
}

func validLabel(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 256 &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func (p *reviewPoint) readActivity(sources []reviewSourceUse, pages map[reviewPageKind]*reviewPage) {
	activityKeys := []measureName{ownerMessages, activeDays, weekendMessages}
	quality, total := sourceCoverage(sources, reviewSourceAssistant)
	if quality != measured {
		p.omit(activityKeys, quality)
		return
	}
	summary := summaryCount(pages[reviewPageKindSummary], "measure_messages", reviewUnitMessages)
	if summary.coverage == inconsistent || summary.known() && summary.value != total {
		p.omit(activityKeys, inconsistent)
		return
	}
	p.measures[ownerMessages] = observed(total)
	page := pages[reviewPageKindRhythm]
	if page == nil {
		p.omit(activityKeys[1:], missing)
		return
	}
	n, weekends, peak, valid := rhythmOf(page.Days, p.window, total)
	if !valid {
		p.omit(activityKeys[1:], inconsistent)
		return
	}
	p.measures[activeDays] = observed(n)
	p.measures[weekendMessages] = observed(weekends)
	p.peak = peak
}

// A peak is one non-wrapping three-hour local interval. Match the original
// review's tie break by considering earlier hours first. Never report a
// "peak at midnight" when there were no messages.
func rhythmOf(days []reviewDay, w weekWindow, total int) (active, weekend int, peak *hourPeak, valid bool) {
	if len(days) != windowDays {
		return
	}
	var byHour [24]int
	observedTotal := 0
	for i, day := range days {
		at := w.first.AddDate(0, 0, i)
		if day.Date != at.Format(time.DateOnly) || len(day.Hours) != 24 {
			return
		}
		perDay := 0
		for hour, count := range day.Hours {
			if count < 0 || count > total-observedTotal {
				return
			}
			if i == windowDays-1 && hour*60 >= w.cutoff && count > 0 {
				return
			}
			byHour[hour] += count
			perDay += count
			observedTotal += count
		}
		if perDay > 0 {
			active++
		}
		if at.Weekday() == time.Saturday || at.Weekday() == time.Sunday {
			weekend += perDay
		}
	}
	if observedTotal != total {
		return
	}
	for start := 0; start+rhythmWindow <= 24; start++ {
		count := 0
		for _, n := range byHour[start : start+rhythmWindow] {
			count += n
		}
		if count > 0 && (peak == nil || count > peak.count) {
			peak = &hourPeak{start: start, count: count}
		}
	}
	valid = true
	return
}

type recurring struct {
	label labelPair
	weeks []reviewID
}

type followups struct {
	recurring []recurring
	ambiguous int
	partial   bool
}

// Only titles visible in the selected week can appear. Equal labels are
// hints, never evidence that two tasks have the same identity. Duplicate
// labels within any one review make that pair ambiguous across the series.
func recurringLabels(points []reviewPoint) followups {
	if len(points) == 0 {
		return followups{}
	}
	newest := points[len(points)-1]
	var out followups
	if !newest.value(stalled).known() {
		out.partial = true
		return out
	}
	history := make(map[labelPair][]reviewID)
	ambiguous := make(map[labelPair]bool)
	for _, key := range newest.visible {
		history[key] = nil
	}
	for _, p := range points {
		if p.hidden > 0 || !p.value(stalled).known() {
			out.partial = true
		}
		seen := make(map[labelPair]bool)
		for _, key := range p.visible {
			if _, ok := history[key]; !ok {
				continue
			}
			if seen[key] {
				ambiguous[key] = true
				continue
			}
			seen[key] = true
			history[key] = append(history[key], p.id)
		}
	}
	for key, weeks := range history {
		if ambiguous[key] {
			out.ambiguous++
			continue
		}
		if len(weeks) >= 2 {
			out.recurring = append(out.recurring, recurring{label: key, weeks: weeks})
		}
	}
	slices.SortFunc(out.recurring, func(a, b recurring) int {
		return cmp.Or(cmp.Compare(len(b.weeks), len(a.weeks)), strings.Compare(a.label.project, b.label.project), strings.Compare(a.label.title, b.label.title))
	})
	return out
}
