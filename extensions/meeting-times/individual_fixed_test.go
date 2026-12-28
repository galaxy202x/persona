package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixedAgenda() individualRequest {
	q := interviews()
	q.People[0].Hours = allWeek("09:00", "12:00")
	q.People[1].Hours = allWeek("09:00", "12:00")
	q.People[2].Hours = allWeek("09:00", "12:00")
	q.People = append(q.People, participant{Zone: "UTC", Hours: allWeek("09:00", "12:00")})
	q.Minutes = []int{20, 30, 45}
	q.Gap = 10
	q.Fixed = []fixedSession{{2, "2028-02-28T10:10:00Z"}}
	return q
}

func TestIndividualFixedOffGridTimeRespectsBothBreaks(t *testing.T) {
	q := fixedAgenda()
	out := oneDayAgenda(t, q)
	if !out.Complete || out.Fixed != 1 || len(out.Conflicts) != 0 || out.Scheduled != 3 || len(out.Preview) != 64 {
		t.Fatal(out)
	}
	held := out.Sessions[1]
	if held.Guest != 2 || !held.Fixed || !held.Start.Equal(instant(t, q.Fixed[0].Start)) || !out.Guests[0].Fixed ||
		out.Guests[0].Compatible != 1 || out.Guests[0].Starts != 6 || held.End.Sub(held.Start) != 20*time.Minute {
		t.Fatal(out)
	}
	for i, s := range out.Sessions {
		if i > 0 && s.Start.Sub(out.Sessions[i-1].End) < 10*time.Minute {
			t.Fatal(out.Sessions)
		}
		if !s.Fixed && s.Local[0].Start.Minute()%30 != 0 {
			t.Fatal("flexible time left the organizer grid")
		}
	}
	if !slices.Contains(out.Guests[1].BlockedBy, 2) || out.Guests[1].Compatible >= out.Guests[1].Starts {
		t.Fatal(out.Guests)
	}
}

func TestAgreedSessionCanTakePriorityGuestsOnlyOpening(t *testing.T) {
	q := interviews()
	q.Fixed = []fixedSession{{2, "2028-02-28T09:00:00Z"}}
	q.Priority = []int{3}
	out := oneDayAgenda(t, q)
	if out.Scheduled != 1 || out.Sessions[0].Guest != 2 || !out.Sessions[0].Fixed || out.PriorityScheduled != 0 ||
		out.Guests[1].Starts != 1 || out.Guests[1].Compatible != 0 || !slices.Equal(out.Guests[1].BlockedBy, []int{2}) ||
		out.Guests[1].Tradeoff != nil || out.Guests[1].Reason != "fixed_sessions" {
		t.Fatal(out)
	}
	q.Fixed[0].Start = "2028-02-28T09:30:00Z"
	if better := oneDayAgenda(t, q); !better.Complete || better.PriorityScheduled != 1 ||
		better.Sessions[0].Guest != 3 || !better.Sessions[1].Fixed || better.Preview == out.Preview {
		t.Fatal(better)
	}
}

func TestAlternativesKeepFixedAppointments(t *testing.T) {
	q := interviews()
	for i := range q.People {
		q.People[i].Hours = allWeek("09:00", "10:00")
	}
	q.People = append(q.People, participant{Zone: "UTC", Hours: allWeek("09:00", "10:00")})
	q.Minutes = []int{30, 30, 30}
	q.Fixed = []fixedSession{{4, "2028-02-28T09:30:00Z"}}
	plan := oneDayAgenda(t, q)
	if plan.Scheduled != 2 || plan.Sessions[1].Guest != 4 || !plan.Sessions[1].Fixed {
		t.Fatal(plan)
	}
	other := plan.Guests[1].Tradeoff
	if other == nil || !slices.Equal(other.Displaced, []int{2}) || !slices.Equal(other.Added, []int{3}) ||
		len(other.Rescheduled) > 0 || !other.Start.Equal(plan.Sessions[0].Start) {
		t.Fatal(plan.Guests)
	}
}

func TestMultipleFixedConflictsDoNotProduceAPartialPlan(t *testing.T) {
	q := fixedAgenda()
	q.Minutes = []int{90, 30, 30}
	q.Fixed = []fixedSession{{4, "2028-02-28T10:05:00Z"}, {3, "2028-02-28T09:30:00Z"}, {2, "2028-02-28T09:00:00Z"}}
	plan := oneDayAgenda(t, q)
	if plan.Complete || plan.Preview != "" || len(plan.Sessions) != 0 || len(plan.Conflicts) != 3 ||
		plan.Scheduled != 0 || plan.Missing != 3 || plan.TotalMinutes != 0 {
		t.Fatal(plan)
	}
	for i, want := range []struct {
		guest, earlier int
		why            string
		gap            int
	}{
		{3, 2, "overlap", -60}, {4, 2, "overlap", -25}, {4, 3, "insufficient_gap", 5},
	} {
		issue := plan.Conflicts[i]
		if issue.Guest != want.guest || issue.Earlier != want.earlier || issue.Reason != want.why ||
			issue.Gap == nil || *issue.Gap != want.gap {
			t.Fatal(i, issue)
		}
	}
	for _, guest := range plan.Guests {
		if guest.Scheduled || guest.Reason != "fixed_plan_conflict" || guest.Tradeoff != nil {
			t.Fatal(guest)
		}
	}
	q.Preview = strings.Repeat("a", 64)
	q.Selected = []chosenSession{{2, "Private"}}
	out, err := calculateIndividuals(t.Context(), individualCalendarTool, individualJSON(t, q), instant(t, "2028-02-26T00:00:00Z"))
	if err != errIndividualSelection || out.Calendar != "" {
		t.Fatal(out, err)
	}
}

func TestFixedChecksEveryElapsedMinuteForBothPeople(t *testing.T) {
	q := fixedAgenda()
	q.People[0].Busy = []busyPeriod{{"2028-02-28T10:29:00Z", "2028-02-28T11:00:00Z"}}
	q.People[1].DaysOff = []string{q.From}
	plan := oneDayAgenda(t, q)
	if len(plan.Conflicts) != 2 || plan.Conflicts[0].Reason != "busy" || plan.Conflicts[0].Person != 1 ||
		plan.Conflicts[0].At == nil || !plan.Conflicts[0].At.Equal(instant(t, "2028-02-28T10:29:00Z")) ||
		plan.Conflicts[1].Reason != "day_off" || plan.Conflicts[1].Person != 2 || plan.Preview != "" {
		t.Fatal(plan)
	}
	q.People[0].Busy = nil
	q.People[1].DaysOff = nil
	q.People[1].Hours = allWeek("10:15", "12:00")
	if outside := oneDayAgenda(t, q); len(outside.Conflicts) != 1 || outside.Conflicts[0].Reason != "outside_hours" {
		t.Fatal(outside)
	}
}

func TestFixedStartMustBeUpcomingAndOnAnOrganizerDate(t *testing.T) {
	q := interviews()
	q.People[0] = participant{Zone: "Asia/Tokyo", Hours: allWeek("00:00", "24:00")}
	q.People[1] = participant{Zone: "UTC", Hours: allWeek("00:00", "24:00")}
	q.Fixed = []fixedSession{{2, "2028-02-27T15:10:00Z"}}
	now := instant(t, "2028-02-27T15:00:00Z")
	out, err := calculateIndividuals(t.Context(), individualTool, individualJSON(t, q), now)
	if err != nil || len(out.Conflicts) != 0 || !out.Sessions[0].Fixed ||
		out.Sessions[0].Local[0].Start.Format(time.DateOnly) != q.From {
		t.Fatal(out, err)
	}
	now = instant(t, "2028-02-27T15:10:01Z")
	expired, err := calculateIndividuals(t.Context(), individualTool, individualJSON(t, q), now)
	if err != nil || len(expired.Conflicts) != 1 || expired.Conflicts[0].Reason != "already_started" || expired.Preview != "" {
		t.Fatal(expired, err)
	}
	q.Fixed[0].Start = "2028-02-28T15:00:00Z"
	outside := oneDayAgenda(t, q)
	if len(outside.Conflicts) != 1 || outside.Conflicts[0].Reason != "outside_dates" || outside.Preview != "" {
		t.Fatal(outside)
	}
}

func TestFixedSecondOccurrenceIsNotRescheduledToTheFirst(t *testing.T) {
	q := interviews()
	q.From = "2028-11-05"
	q.People[0] = participant{Zone: "America/New_York", Hours: allWeek("01:00", "01:30")}
	for i := 1; i < len(q.People); i++ {
		q.People[i] = participant{Zone: "UTC", Hours: allWeek("00:00", "24:00")}
	}
	q.Fixed = []fixedSession{{2, "2028-11-05T01:00:00-05:00"}}
	out := oneDayAgenda(t, q)
	if !out.Complete || !out.Sessions[1].Fixed || out.Sessions[1].Guest != 2 ||
		out.Sessions[1].Start.Format(time.RFC3339) != "2028-11-05T06:00:00Z" || !out.Sessions[0].Start.Equal(out.Sessions[1].Start.Add(-time.Hour)) {
		t.Fatal(out)
	}
	q.Fixed[0].Start = "2028-11-05T06:00:00Z"
	if equivalent := oneDayAgenda(t, q); !reflect.DeepEqual(out, equivalent) {
		t.Fatal("offset changed the plan")
	}
	q.Fixed[0].Start = "2028-11-05T01:00:00-04:00"
	if first := oneDayAgenda(t, q); first.Preview == out.Preview || first.Sessions[0].Guest != 2 || !first.Sessions[0].Fixed {
		t.Fatal(first)
	}
}

func TestFixedInputRefusesAmbiguityAndCancellation(t *testing.T) {
	q := fixedAgenda()
	for _, invalid := range [][]fixedSession{
		{{1, q.Fixed[0].Start}}, {{5, q.Fixed[0].Start}}, {{2, "2028-02-28T10:10:10Z"}},
		{{2, "2028-02-28T10:10:00"}}, {{2, ""}}, {{2, q.Fixed[0].Start}, {2, "2028-02-28T10:30:00Z"}},
	} {
		bad := q
		bad.Fixed = invalid
		if _, err := parseIndividuals(individualTool, individualJSON(t, bad)); !errors.Is(err, errFixedSession) {
			t.Fatal(invalid, err)
		}
	}
	for _, value := range []string{
		`[]`, `[null]`, `[{"participant":2,"participant":3,"start":"2028-02-28T10:10:00Z"}]`,
		`[{"Participant":2,"start":"2028-02-28T10:10:00Z"}]`,
		`[{"participant":2,"start":"2028-02-28T10:10:00Z","extra":true}]`,
	} {
		raw := `{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"2028-02-28","fixed_sessions":` + value + "}"
		if !json.Valid([]byte(raw)) {
			t.Fatal("bad fixture")
		}
		if _, err := parseIndividuals(individualTool, []byte(raw)); err == nil {
			t.Fatal(value)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (&individualPlanner{}).holdFixed(ctx, q, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
