package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func defaultWorkday() []window {
	return []window{{Start: "09:00", End: "17:00", Weekdays: []int{1, 2, 3, 4, 5}}}
}

func TestIndividualExportAcceptsExplicitHoursAndWeekdayDefaults(t *testing.T) {
	q := individualRequest{individualRules: individualRules{
		From: "2028-03-06", Days: 1, People: []participant{
			{Zone: "Europe/Paris"}, {Zone: "UTC"}, {Zone: "Europe/Paris", Hours: []window{{Start: "10:00", End: "16:00"}}},
		},
	}}
	plan := oneDayAgenda(t, q)
	if !plan.Complete {
		t.Fatal(plan)
	}
	now := instant(t, "2028-02-26T00:00:00Z")
	q.Preview = plan.Preview
	q.Selected = []chosenSession{{2, "A"}, {3, "B"}}
	implicit, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now)
	if err != nil {
		t.Fatal(err)
	}
	q.People[0].Hours = defaultWorkday()
	q.People[1].Hours = []window{{Start: "09:00", End: "17:00"}}
	q.People[2].Hours[0].Weekdays = []int{5, 4, 3, 2, 1}
	q.Minutes = []int{30, 30}
	q.Step = 30
	explicit, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now)
	if err != nil || explicit.Calendar != implicit.Calendar || explicit.Preview != plan.Preview {
		t.Fatal(err, explicit)
	}
	// A real change remains stale even when the chosen times still fit.
	q.People[1].DaysOff = []string{"2028-08-01"}
	if r, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), now); !errors.Is(err, errIndividualSelection) || r.Calendar != "" {
		t.Fatal("accepted a changed constraint", err)
	}
}

func TestSharedMeetingPreviewSurvivesEquivalentParticipantDetails(t *testing.T) {
	now := instant(t, "2028-02-26T00:00:00Z")
	q := request{Start: "2028-03-06T10:30:00Z", People: []participant{
		{Zone: "UTC", DaysOff: []string{"2028-03-08", "2028-03-07"}, Busy: []busyPeriod{
			{"2028-03-06T16:00:00Z", "2028-03-06T17:00:00Z"},
			{"2028-03-06T11:00:00+01:00", "2028-03-06T11:15:00+01:00"},
		}},
		{Zone: "UTC", Hours: []window{{Start: "13:00", End: "18:00"}, {Start: "08:00", End: "12:00"}}},
	}}
	checked := readPlan(t, checkTool, q, now).Checked
	if !checked.Fits || checked.Preview == "" {
		t.Fatal(checked)
	}
	q.Preview = checked.Preview
	q.Title = "Review"
	first := readPlan(t, calendarTool, q, now)
	q.People[0].Hours = defaultWorkday()
	q.People[0].Busy[1] = busyPeriod{"2028-03-06T10:00:00Z", "2028-03-06T10:15:00Z"}
	slices.Reverse(q.People[0].Busy)
	slices.Reverse(q.People[0].DaysOff)
	slices.Reverse(q.People[1].Hours)
	q.People[1].Hours[0].Weekdays = []int{5, 4, 3, 2, 1}
	second := readPlan(t, calendarTool, q, now)
	if first.Calendar == "" || second.Calendar != first.Calendar || second.Checked.Preview != q.Preview {
		t.Fatal(first, second)
	}
}

func TestSeriesIdentityUsesEquivalentOrderAndInstantSpellings(t *testing.T) {
	q := weeklyFixture()
	q.People[0].DaysOff = []string{"2028-11-10", "2028-11-12"}
	q.People[0].Busy = []busyPeriod{
		{"2028-03-06T01:00:00Z", "2028-03-06T02:00:00Z"},
		{"2028-03-07T01:00:00Z", "2028-03-07T02:00:00Z"},
	}
	original := seriesPlan(t, q)
	if original.Preview == "" {
		t.Fatal(original)
	}
	q.People[0].Hours = defaultWorkday()
	slices.Reverse(q.People[0].DaysOff)
	slices.Reverse(q.People[0].Busy)
	q.People[0].Busy[0] = busyPeriod{"2028-03-07T03:00:00+02:00", "2028-03-07T04:00:00+02:00"}
	if current := seriesPlan(t, q); current.Preview != original.Preview {
		t.Fatal("equivalent weekly schedule was rejected")
	}
	q.People[1].Label = "Different group"
	if changed := seriesPlan(t, q); changed.Preview == original.Preview {
		t.Fatal("label change was ignored")
	}
}

func TestValidatedScheduleNormalizationPreservesItsCaller(t *testing.T) {
	people := []participant{
		{Zone: "UTC", Hours: []window{{Start: "11:00", End: "12:00", Weekdays: []int{7, 5, 3}}, {Start: "08:00", End: "09:00"}},
			Busy:    []busyPeriod{{"2028-03-07T12:00:00+05:00", "2028-03-07T13:00:00+05:00"}},
			DaysOff: []string{"2028-03-12", "2028-03-10"}},
		{Zone: "Europe/Paris"},
	}
	before, _ := json.Marshal(people)
	canonical, _, err := resolveSchedules(people)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(people)
	if string(before) != string(after) || !slices.Equal(canonical[0].Hours[1].Weekdays, []int{3, 5, 7}) ||
		canonical[0].Busy[0].Start != "2028-03-07T07:00:00Z" ||
		!reflect.DeepEqual(canonical[1].Hours, defaultWorkday()) {
		t.Fatal(people, canonical)
	}
	again, _, err := resolveSchedules(canonical)
	if err != nil || !reflect.DeepEqual(again, canonical) {
		t.Fatal("canonicalization is not idempotent", err)
	}
	for _, bad := range []participant{
		{Zone: "UTC", Hours: []window{}},
		{Zone: "UTC", Hours: []window{{Start: "09:00", End: "17:00", Weekdays: []int{}}}},
		{Zone: "UTC", Hours: []window{{Start: "09:00", End: "17:00", Weekdays: []int{2, 1, 2}}}},
		{Zone: "UTC", DaysOff: []string{"2028-03-10", "2028-03-10"}},
		{Zone: "UTC", Busy: []busyPeriod{{"2028-03-07T12:00:00Z", "2028-03-07T09:00:00Z"}}},
	} {
		if _, _, err := resolveSchedules([]participant{people[0], bad}); err == nil {
			t.Fatal("normalized an invalid schedule", bad)
		}
	}
}
