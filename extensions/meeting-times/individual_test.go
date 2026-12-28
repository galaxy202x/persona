package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func interviews() individualRequest {
	return individualRequest{individualRules: individualRules{
		From: "2028-02-28", Days: 1, Step: 30, Minutes: []int{30, 30},
		People: []participant{
			{Zone: "UTC", Hours: allWeek("09:00", "10:00")},
			{Zone: "UTC", Hours: allWeek("09:00", "10:00")},
			{Zone: "UTC", Hours: allWeek("09:00", "09:30")},
		},
	}}
}

func individualJSON(t *testing.T, q individualRequest) []byte {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func oneDayAgenda(t *testing.T, q individualRequest) individualReport {
	t.Helper()
	now := instant(t, "2028-02-26T00:00:00Z")
	out, err := calculateIndividuals(t.Context(), individualTool, individualJSON(t, q), now)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSeparateCallsKeepTheOnlySlotForAConstrainedGuest(t *testing.T) {
	q := interviews()
	out := oneDayAgenda(t, q)
	if !out.Complete || out.Scheduled != 2 || out.Missing != 0 || len(out.Preview) != 64 || out.Calendar != "" ||
		len(out.Sessions) != 2 || out.Sessions[0].Guest != 3 || out.Sessions[1].Guest != 2 ||
		out.Guests[0].Starts != 2 || out.Guests[1].Starts != 1 || out.Considered != 48 {
		t.Fatal(out)
	}
	if !out.Sessions[0].Start.Equal(instant(t, "2028-02-28T09:00:00Z")) ||
		!out.Sessions[1].Start.Equal(out.Sessions[0].End) ||
		out.Sessions[0].Local[0].Person != 1 || out.Sessions[0].Local[1].Person != 3 {
		t.Fatal(out.Sessions)
	}
	// No simultaneous thirty-minute call fits after removing the first
	// guest's early opening. The organizer can still see both guests.
	q.People[1].Hours = allWeek("09:30", "10:00")
	if r := oneDayAgenda(t, q); !r.Complete || r.Guests[0].Starts != 1 {
		t.Fatal(r)
	}
}

func TestIndividualAgendaExplainsCompetitionAndPriority(t *testing.T) {
	q := interviews()
	q.Gap = 1
	out := oneDayAgenda(t, q)
	if out.Complete || out.Scheduled != 1 || out.Sessions[0].Guest != 3 || out.Guests[0].Reason != "competing_sessions" {
		t.Fatal(out)
	}
	alt := out.Guests[0].Tradeoff
	if alt == nil || !slices.Equal(alt.Displaced, []int{3}) || alt.Scheduled != 1 || alt.Start.IsZero() {
		t.Fatal(alt)
	}
	q.Priority = []int{2}
	prioritized := oneDayAgenda(t, q)
	if prioritized.Sessions[0].Guest != 2 || prioritized.PriorityScheduled != 1 || prioritized.Preview == out.Preview ||
		!slices.Equal(prioritized.Guests[1].Tradeoff.Displaced, []int{2}) {
		t.Fatal(prioritized)
	}
	q.People[1].DaysOff = []string{q.From}
	absent := oneDayAgenda(t, q)
	if absent.Sessions[0].Guest != 3 || absent.Guests[0].Reason != "no_shared_opening" || absent.Guests[0].Tradeoff != nil ||
		absent.Guests[0].GuestCoverage.Off != 48 || absent.PriorityScheduled != 0 {
		t.Fatal(absent)
	}
}

func TestIndividualMeetingsAcceptUnequalDurationsAndExactBreaks(t *testing.T) {
	q := interviews()
	q.Step, q.Gap = 15, 15
	q.People[0].Hours = allWeek("09:00", "10:30")
	q.People[1].Hours = allWeek("09:45", "10:30")
	q.Minutes = []int{45, 30}
	out := oneDayAgenda(t, q)
	if !out.Complete || out.TotalMinutes != 75 || out.Sessions[1].Minutes != 45 ||
		out.Sessions[1].Start.Sub(out.Sessions[0].End) != 15*time.Minute {
		t.Fatal(out)
	}
	q.Gap++
	if r := oneDayAgenda(t, q); r.Complete || r.Scheduled != 1 {
		t.Fatal(r)
	}
	q.Gap = 0
	q.People[0].Busy = []busyPeriod{{Start: "2028-02-28T09:29:00Z", End: "2028-02-28T09:45:00Z"}}
	blocked := oneDayAgenda(t, q)
	if blocked.Complete || blocked.Scheduled != 1 || blocked.Sessions[0].Guest != 2 ||
		blocked.Guests[1].HostCoverage.Busy == 0 || blocked.Guests[1].Starts != 0 {
		t.Fatal(blocked)
	}
}

func TestPriorityCanOutweighCountAndTradeoffsExposeTheCost(t *testing.T) {
	q := interviews()
	q.People = append(q.People, participant{Zone: "UTC", Hours: allWeek("09:30", "10:00")})
	q.Minutes = []int{60, 30, 30}
	r := oneDayAgenda(t, q)
	if r.Scheduled != 2 || r.Guests[0].Reason != "competing_sessions" || r.Guests[0].Tradeoff.Scheduled != 1 ||
		!slices.Equal(r.Guests[0].Tradeoff.Displaced, []int{3, 4}) {
		t.Fatal(r)
	}
	q.Priority = []int{2}
	other := oneDayAgenda(t, q)
	if other.Scheduled != 1 || other.Sessions[0].Guest != 2 || other.PriorityScheduled != 1 ||
		!slices.Equal(other.Guests[2].Tradeoff.Added, []int{3, 4}) || other.Guests[2].Tradeoff.PriorityScheduled != 0 {
		t.Fatal(other)
	}
}

func TestIndividualAgendaIndexesBothOccurrencesOfTheSameHour(t *testing.T) {
	q := interviews()
	q.From = "2028-11-05"
	q.People[0] = participant{Zone: "America/New_York", Hours: allWeek("01:00", "01:30")}
	q.People[1] = participant{Zone: "UTC", Hours: allWeek("05:00", "05:30")}
	q.People[2] = participant{Zone: "UTC", Hours: allWeek("06:00", "06:30")}
	q.Gap = 30
	out := oneDayAgenda(t, q)
	if !out.Complete || out.Considered != 50 ||
		out.Sessions[0].Local[0].Start.Format(time.RFC3339) != "2028-11-05T01:00:00-04:00" ||
		out.Sessions[1].Local[0].Start.Format(time.RFC3339) != "2028-11-05T01:00:00-05:00" ||
		out.Sessions[1].Start.Sub(out.Sessions[0].End) != 30*time.Minute {
		t.Fatal(out)
	}
	q.From = "2028-03-12"
	q.People[0].Hours = allWeek("02:00", "03:00")
	spring := oneDayAgenda(t, q)
	if spring.Considered != 46 || spring.Scheduled != 0 || spring.Preview != "" ||
		spring.Guests[0].Reason != "no_shared_opening" {
		t.Fatal(spring)
	}
}

func TestIndividualOvernightAndParticipantDaysOff(t *testing.T) {
	q := interviews()
	q.Minutes = []int{60, 30}
	q.People[0] = participant{Zone: "UTC", Hours: allWeek("23:30", "01:00")}
	q.People[1] = participant{Zone: "Asia/Tokyo", Hours: allWeek("08:30", "09:30")}
	q.People[2] = participant{Zone: "Asia/Tokyo", Hours: allWeek("09:30", "10:00")}
	out := oneDayAgenda(t, q)
	if !out.Complete || out.Sessions[0].Guest != 3 || out.Sessions[1].Guest != 2 ||
		out.Sessions[1].End.Format(time.DateOnly) != "2028-02-29" ||
		out.Sessions[1].Local[1].Start.Format(time.DateOnly) != "2028-02-29" {
		t.Fatal(out)
	}
	q.People[1].DaysOff = []string{"2028-02-29"}
	if r := oneDayAgenda(t, q); r.Scheduled != 1 || r.Guests[0].Starts != 0 || r.Sessions[0].Guest != 3 {
		t.Fatal(r)
	}
}

func TestIndividualDefaultsNoFutureStartsAndCancellation(t *testing.T) {
	raw := []byte(`{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"2028-02-28"}`)
	q, err := parseIndividuals(individualTool, raw)
	if err != nil || q.Step != 30 || q.Days != 7 || !slices.Equal(q.Minutes, []int{30}) || q.Gap != 0 {
		t.Fatal(q, err)
	}
	now := instant(t, "2028-03-08T00:00:00Z")
	out, err := calculateIndividuals(t.Context(), individualTool, raw, now)
	if err != nil || out.Preview != "" || out.Considered != 0 || out.Guests[0].Reason != "no_upcoming_starts" || len(out.Sessions) != 0 {
		t.Fatal(err, out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := calculateIndividuals(ctx, individualTool, raw, now); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestIndividualInputsDoNotSilentlyLoseConstraints(t *testing.T) {
	raw := `{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"2028-02-28",`
	for _, field := range []string{
		`"session_minutes":[]`, `"session_minutes":[1,2]`, `"session_minutes":[0]`, `"session_minutes":[241]`,
		`"priority_participants":[]`, `"priority_participants":[2,2]`, `"priority_participants":[1]`, `"priority_participants":[3]`,
		`"days":0`, `"days":15`, `"step_minutes":1`, `"gap_minutes":121`, `"gap_minutes":-1`,
		`"gap_minutes":5,"gap_minutes":0`, `"Gap_minutes":1`, `"gap_minutes":null`, `"duration_minutes":60`,
		`"preview":""`, `"selected":[]`, `"start":"private"`,
	} {
		if _, err := parseIndividuals(individualTool, []byte(raw+field+"}")); err == nil {
			t.Fatal(field)
		}
	}
	for _, body := range []string{
		`{"participants":[{"zone":"UTC"}],"from":"2028-02-28"}`,
		`{"participants":[{"zone":"UTC"},{"zone":"UTC","zone":"UTC"}],"from":"2028-02-28"}`,
		`{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"2028-02-30"}`,
		`{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"9998-12-31"}`,
		strings.Repeat(" ", maxArguments+1),
	} {
		if _, err := parseIndividuals(individualTool, []byte(body)); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestCompetingGuestMayNeedAnExistingAppointmentToMove(t *testing.T) {
	q := interviews()
	q.People = append(q.People, participant{Zone: "UTC", Hours: allWeek("09:30", "10:00")})
	q.Minutes = []int{30, 30, 30}
	q.Priority = []int{2}
	r := oneDayAgenda(t, q)
	if r.Scheduled != 2 || r.Sessions[0].Guest != 3 || r.Sessions[1].Guest != 2 {
		t.Fatal(r)
	}
	alternative := r.Guests[2].Tradeoff
	if alternative == nil || !slices.Equal(alternative.Rescheduled, []int{2}) ||
		!slices.Equal(alternative.Displaced, []int{3}) || !slices.Equal(alternative.Added, []int{4}) ||
		!alternative.Start.Equal(r.Sessions[1].Start) {
		t.Fatal(alternative)
	}
}
