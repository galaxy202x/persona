package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func effortBar(label string, n int) reviewMeasure {
	return reviewMeasure{Label: label, Value: n, Unit: reviewUnitTodos}
}

// Keep the metadata, source and local window from a real saved review.
// Only the effort bars vary in these fixtures.
func projectReview(t *testing.T, at time.Time, bars ...reviewMeasure) reviewData {
	t.Helper()
	d := historyReview(at, "en", 0, 0)
	pageForReview(t, d, reviewPageKindEffort).Measures = bars
	for i := range d.Sources {
		if d.Sources[i].Source == reviewSourceTodos {
			for _, bar := range bars {
				d.Sources[i].Count += bar.Value
			}
		}
	}
	return d
}

func TestProjectBreakdownWithholdsAmbiguousLabelsAndRetainsTotals(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		d := projectReview(t, friday, effortBar("Included", 2), effortBar(textFor(lang, "no_project"), 3), effortBar(textFor(lang, "other_projects"), 4))
		data := extractPoint(d).projects
		if !data.grouped || data.total != observed(9) || data.withheld != 7 || len(data.labels) != 1 ||
			data.observe("Included") != (projectObservation{observed(2), observed(222)}) || data.count("Omitted") != omitted(notListed) {
			t.Fatalf("%s: %+v", lang, data)
		}
		// Unassigned tasks alone do not imply a truncated list.
		d = projectReview(t, friday, effortBar(textFor(lang, "no_project"), 8))
		data = extractPoint(d).projects
		if data.grouped || data.withheld != 8 || len(data.labels) != 0 || data.count("Absent") != observed(0) {
			t.Fatal(data)
		}
	}
	for _, bad := range []string{"", " padded", "padded ", "line\nbreak", "a\u202eb", "a\x7fb", strings.Repeat("x", 257)} {
		d := projectReview(t, friday, effortBar("Repeat", 1), effortBar(bad, 4), effortBar("Repeat", 3), effortBar("Exact", 5), effortBar("Repeat", 6))
		data := extractPoint(d).projects
		if !data.ambiguous || data.total != observed(19) || data.withheld != 14 || data.count("Repeat") != omitted(notListed) ||
			data.count("Exact") != observed(5) || len(data.labels) != 1 {
			t.Fatalf("%q: %+v", bad, data)
		}
	}
}

func TestProjectCountsRequireCompleteSourceAndConsistentPage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason coverage
		alter  func(*reviewData)
	}{
		{"absent", missing, func(d *reviewData) { d.Sources = nil }},
		{"duplicated", inconsistent, func(d *reviewData) { d.Sources = append(d.Sources, d.Sources...) }},
		{"partial", incomplete, func(d *reviewData) {
			for i := range d.Sources {
				d.Sources[i].Note = textFor("ja", "source_incomplete")
			}
		}},
		{"disabled", switchedOff, func(d *reviewData) {
			for i := range d.Sources {
				d.Sources[i].Used = false
				d.Sources[i].Note = textFor("zh-Hans", "source_off")
			}
		}},
		{"exceeds source", inconsistent, func(d *reviewData) { pageForReview(t, *d, reviewPageKindEffort).Measures[0].Value++ }},
		{"unrecognized unit", inconsistent, func(d *reviewData) { pageForReview(t, *d, reviewPageKindEffort).Measures[0].Unit = reviewUnitMessages }},
		{"overflow", inconsistent, func(d *reviewData) {
			pageForReview(t, *d, reviewPageKindEffort).Measures = []reviewMeasure{effortBar("One", maxCount), effortBar("Two", 1)}
		}},
		{"truncated", inconsistent, func(d *reviewData) { pageForReview(t, *d, reviewPageKindEffort).More = 2 }},
		{"invalid window", missing, func(d *reviewData) { d.From = "" }},
		{"preparing", missing, func(d *reviewData) { d.State = reviewStatePreparing }},
	} {
		d := projectReview(t, friday, effortBar("One", 1))
		tc.alter(&d)
		projects := extractPoint(d).projects
		if len(projects.labels) != 0 || projects.observe("One") != (projectObservation{omitted(tc.reason), omitted(tc.reason)}) {
			t.Fatalf("%s: %+v", tc.name, projects)
		}
	}
	empty := extractPoint(projectReview(t, friday)).projects
	if obs := empty.observe("One"); obs.count != observed(0) || obs.tenths.known() {
		t.Fatal(obs)
	}
	large := extractPoint(projectReview(t, friday, effortBar("One", maxCount-1), effortBar("Two", 1))).projects
	if large.observe("One").tenths != observed(1000) || large.observe("Two").tenths != observed(0) {
		t.Fatal(large)
	}
}

func TestProjectComparisonAccountsForEveryShareAndComparablePriorWeek(t *testing.T) {
	prior := func(weeks int, bars ...reviewMeasure) reviewPoint {
		return extractPoint(projectReview(t, friday.AddDate(0, 0, -7*weeks), bars...))
	}
	points := []reviewPoint{
		prior(5, effortBar("One", 1), effortBar("Lost", 3)),
		prior(4, effortBar("One", 7)),
		prior(3, effortBar("Other projects", 17)),
		extractPoint(projectReview(t, friday.AddDate(0, 0, -14).Add(time.Hour), effortBar("One", 92))),
		prior(1, effortBar("Mid", 1), effortBar("One", 4)),
		prior(0, effortBar("One", 3), effortBar("New", 2), effortBar(textFor("ja", "no_project"), 1)),
	}
	r := compareProjects(points)
	if r.alignment != aligned || r.measuredWeeks != 6 || r.incompleteWeeks != 1 || r.increasing != 2 || r.decreasing != 1 || r.steady != 1 || r.unknown != 0 || len(r.rows) != 4 {
		t.Fatalf("%+v", r)
	}
	one := r.rows[0]
	if one.name != "One" || one.samples != 3 || one.low != 1 || one.high != 7 || one.median != 4 || one.delta != observed(2) ||
		one.from.tenths != observed(250) || one.to.tenths != observed(500) || one.shareDelta != observed(250) {
		t.Fatal(one)
	}
	if r.rows[1].name != "New" || r.rows[1].to.tenths != observed(333) || r.rows[2].name != "Lost" || r.rows[2].shareDelta != observed(-750) || r.rows[3].name != "Mid" || r.rows[3].delta != observed(0) {
		t.Fatal(r.rows)
	}
	// A zero workload can support a count change but never a share change.
	empty := compareProjects([]reviewPoint{points[0], prior(0)})
	if empty.decreasing != 2 || empty.rows[0].to.count != observed(0) || empty.rows[0].shareDelta.known() {
		t.Fatal(empty)
	}
	// A missing or different cutoff never participates in an endpoint delta.
	for _, p := range []reviewPoint{points[3], {id: weekID("2026-W48"), state: "missing"}} {
		mismatch := compareProjects([]reviewPoint{p, points[5]})
		if mismatch.unknown != 2 || mismatch.alignment == aligned || mismatch.rows[0].delta.known() || mismatch.rows[0].shareDelta.known() {
			t.Fatal(mismatch)
		}
	}
	grouped := compareProjects([]reviewPoint{points[2], points[4], points[5]})
	if grouped.unknown != 3 || grouped.rows[0].from.count != omitted(notListed) || grouped.rows[0].samples != 1 {
		t.Fatal(grouped)
	}
}

func TestPrivateProjectsUseOnlyTheRequestedView(t *testing.T) {
	f := testService(t, friday)
	const name = "Private project label"
	for i := range 4 {
		d := projectReview(t, friday.AddDate(0, 0, -7*i), effortBar(name, 8-i), effortBar(textFor("ja", "no_project"), i+2))
		if err := f.saveReview(t.Context(), storedReview{reviewData: d}); err != nil {
			t.Fatal(err)
		}
	}
	transactions := len(f.storage.transactions)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, available := range []bool{false, true} {
			f.host.Answer("hub.context", func(json.RawMessage) (any, error) {
				info := wire.HubInfo{Locale: lang}
				if available {
					info.Capabilities = []string{"tool_views"}
				}
				return info, nil
			})
			for _, tc := range []struct {
				args       string
				named      bool
				from, pair string
			}{
				{`{}`, false, "2026-W48", "7 → 8"},
				{`{"show_projects":false,"weeks":4}`, false, "2026-W46", "5 → 8"},
				{`{"show_projects":true,"weeks":4}`, true, "2026-W46", "5 → 8"},
				{`{"show_projects":true,"end_week":"2026-W49","against":"2026-W47"}`, true, "2026-W47", "6 → 8"},
			} {
				r := callHistory(t, f, projectTool, tc.args)
				if strings.Contains(r.Text, name) || strings.Contains(r.Text, "{") || !strings.Contains(r.Text, textFor(lang, "history_project_heading")) ||
					!strings.Contains(r.Text, tc.from) || !strings.Contains(r.Text, tc.pair) || !strings.Contains(r.Text, "80%") {
					t.Fatalf("%s %s: %s", lang, tc.args, r.Text)
				}
				if !tc.named || !available {
					raw, err := json.Marshal(r)
					if err != nil || len(r.Views) != 0 || strings.Contains(string(raw), name) {
						t.Fatal("unexpected private view", err)
					}
					key := "history_project_hidden"
					if tc.named {
						key = "history_project_unavailable"
					}
					if !strings.Contains(r.Text, textFor(lang, key)) {
						t.Fatal(r.Text)
					}
					continue
				}
				if len(r.Views) != 1 {
					t.Fatal(r.Text)
				}
				v := r.Views[0]
				if wire.CheckAssistantView(&v) != nil || !v.NoCache || len(wire.Actions(&v)) != 0 || len(v.Sections) != 1 || len(v.Sections[0].Items) != 1 || strings.Contains(v.Fallback, name) {
					t.Fatal("unsafe card")
				}
				row := v.Sections[0].Items[0]
				if row.Title != name || row.Value != tc.pair || !strings.Contains(row.Subtitle, "80%") {
					t.Fatal(row)
				}
				raw, err := json.Marshal(v)
				if err != nil || strings.Count(string(raw), name) != 1 || !strings.Contains(string(raw), `"no_cache":true`) {
					t.Fatalf("unexpected wire encoding %s", raw)
				}
			}
		}
	}
	if len(f.storage.transactions) != transactions {
		t.Fatal("comparison changed review storage")
	}
}

func TestProjectReportHandlesEmptyAndUnavailableWeeks(t *testing.T) {
	empty := extractPoint(projectReview(t, friday))
	absent := reviewPoint{id: weekID("2026-W48"), state: "missing"}
	r := renderHistory("en", projectTool, []reviewPoint{absent, empty}, true, true)
	if len(r.Views) > 0 || !strings.Contains(r.Text, textFor("en", "history_project_empty")) {
		t.Fatal(r)
	}
	full := extractPoint(projectReview(t, friday, effortBar("One", 1)))
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		r = renderHistory(lang, projectTool, []reviewPoint{absent, full}, true, true)
		if !strings.Contains(r.Text, textFor(lang, "history_missing")+" → 1") || len(r.Views) != 1 || strings.Contains(r.Text, "0 → 1") {
			t.Fatal(r)
		}
	}
}

// Generate an independent population of tasks. After the actual builder
// collapses the tail, every displayed count must still equal the population.
// A hidden positive count must never turn into an observed zero.
func TestProjectWorkloadProperties(t *testing.T) {
	randSource := rand.New(rand.NewPCG(42467, 42449))
	languages := []string{"en", "ja", "zh-Hans"}
	var hadRemainder, hadZero, hadOverflow, hadTie bool
	for trial := range 96 {
		n := 2 + randSource.IntN(11)
		points := make([]reviewPoint, n)
		populations := make([]map[string]int, n)
		visible := map[string]bool{}
		for i := range n {
			lang := languages[randSource.IntN(len(languages))]
			existing := map[string]int{}
			var tasks []todo
			for range randSource.IntN(28) {
				name := fmt.Sprintf("Group %02d", randSource.IntN(36))
				if randSource.IntN(10) == 0 {
					name = ""
				}
				tasks = append(tasks, todo{Project: name})
				existing[name]++
			}
			populations[i] = existing
			page := effortPage(func(key string, a ...arguments) string { return textFor(lang, key, a...) }, tasks)
			p := extractPoint(projectReview(t, friday.AddDate(0, 0, 7*(i+1-n)), page.Measures...))
			points[i] = p
			got := p.projects
			total := got.withheld
			if got.grouped != (len(existing) > effortBars) || got.ambiguous {
				t.Fatalf("trial %d: %+v", trial, got)
			}
			for label, count := range got.labels {
				if label == "" || existing[label] != count {
					t.Fatalf("trial %d: %q = %d", trial, label, count)
				}
				total += count
				visible[label] = true
			}
			if total != len(tasks) || got.total != observed(len(tasks)) {
				t.Fatalf("trial %d: sum %d, population %d", trial, total, len(tasks))
			}
			hadRemainder = hadRemainder || got.grouped
			hadZero = hadZero || len(tasks) == 0
		}
		for i, p := range points {
			for label := range visible {
				o := p.projects.observe(label)
				truth := populations[i][label]
				if o.count.known() {
					if o.count.value != truth || o.tenths.known() != (p.projects.total.value > 0) || o.tenths.value < 0 || o.tenths.value > 1000 {
						t.Fatal(trial, label, o, truth)
					}
				} else if !p.projects.grouped || o.count.coverage != notListed || o.tenths.known() {
					t.Fatal(trial, label, o)
				}
			}
		}
		report := compareProjects(points)
		if report.increasing+report.decreasing+report.steady+report.unknown != len(visible) || len(report.rows) != min(projectRows, len(visible)) || report.more+len(report.rows) != len(visible) {
			t.Fatal(trial, report)
		}
		hadOverflow = hadOverflow || report.more > 0
		// Reverse the insertion order without changing the source population.
		for i := range points {
			entries := points[i].projects.labels
			names := make([]string, 0, len(entries))
			for name := range entries {
				names = append(names, name)
			}
			slices.Sort(names)
			slices.Reverse(names)
			points[i].projects.labels = map[string]int{}
			for _, key := range names {
				points[i].projects.labels[key] = entries[key]
			}
		}
		if !reflect.DeepEqual(report.rows, compareProjects(points).rows) {
			t.Fatalf("trial %d: unstable order", trial)
		}
		rank := func(m metric) int {
			if m.known() {
				return m.value
			}
			return -1
		}
		for i, row := range report.rows {
			if row.delta.known() != (row.from.count.known() && row.to.count.known()) || row.delta.known() && row.delta.value != populations[n-1][row.name]-populations[0][row.name] {
				t.Fatal(trial, row)
			}
			if i == 0 {
				continue
			}
			prior := report.rows[i-1]
			latest, earlier := rank(prior.to.count)-rank(row.to.count), rank(prior.from.count)-rank(row.from.count)
			if latest < 0 || latest == 0 && (earlier < 0 || earlier == 0 && prior.name >= row.name) {
				t.Fatal(trial, prior, row)
			}
			hadTie = hadTie || latest == 0 && earlier == 0
		}
	}
	if !hadRemainder || !hadZero || !hadOverflow || !hadTie {
		t.Fatal("insufficient generated coverage")
	}
}
