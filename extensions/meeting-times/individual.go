package main

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	individualTool         = "meetingtimes_individual"
	individualCalendarTool = "meetingtimes_individual_calendar"
	maxBetweenMinutes      = 120
)

var (
	errIndividual          = errors.New("individual")
	errIndividualSelection = errors.New("individual_selection")
)

type individualRules struct {
	Fixed    []fixedSession `json:"fixed_sessions,omitempty"`
	People   []participant  `json:"participants"`
	From     string         `json:"from"`
	Days     int            `json:"days,omitempty"`
	Step     int            `json:"step_minutes,omitempty"`
	Minutes  []int          `json:"session_minutes,omitempty"`
	Gap      int            `json:"gap_minutes,omitempty"`
	Priority []int          `json:"priority_participants,omitempty"`
}

type chosenSession struct {
	Guest int    `json:"participant"`
	Title string `json:"title"`
}

type individualRequest struct {
	individualRules
	Preview  string          `json:"preview,omitempty"`
	Selected []chosenSession `json:"selected,omitempty"`
}

func parseIndividuals(tool string, raw []byte) (individualRequest, error) {
	q := individualRequest{individualRules: individualRules{Days: 7, Step: 30}}
	keys, err := decodeInput(raw, &q)
	if err != nil || len(q.People) < 2 || len(q.People) > maxPeople {
		return individualRequest{}, errInput
	}
	from, valid := civil(q.From)
	if !valid || q.Days < 1 || q.Days > maxDates || from.AddDate(0, 0, q.Days).Year() >= 9999 ||
		q.Step != 15 && q.Step != 30 && q.Step != 60 || q.Gap < 0 || q.Gap > maxBetweenMinutes {
		return individualRequest{}, errIndividual
	}
	if !keys["session_minutes"] {
		for i := 1; i < len(q.People); i++ {
			q.Minutes = append(q.Minutes, 30)
		}
	}
	if len(q.Minutes) != len(q.People)-1 {
		return individualRequest{}, errIndividual
	}
	for _, length := range q.Minutes {
		if length < 1 || length > maxMinutes {
			return individualRequest{}, errIndividual
		}
	}
	if keys["priority_participants"] && len(q.Priority) == 0 {
		return individualRequest{}, errIndividual
	}
	for i, number := range q.Priority {
		if number < 2 || number > len(q.People) || slices.Contains(q.Priority[:i], number) {
			return individualRequest{}, errIndividual
		}
	}
	slices.Sort(q.Priority)
	if keys["fixed_sessions"] {
		if err := q.normalizeFixed(); err != nil {
			return individualRequest{}, err
		}
	}
	switch tool {
	case individualTool:
		if keys["preview"] || keys["selected"] {
			return individualRequest{}, errInput
		}
	case individualCalendarTool:
		if len(q.Preview) != 64 || len(q.Selected) < 1 || len(q.Selected) >= len(q.People) {
			return individualRequest{}, errIndividualSelection
		}
		seen := map[int]bool{}
		for _, entry := range q.Selected {
			if entry.Guest < 2 || entry.Guest > len(q.People) || seen[entry.Guest] ||
				entry.Title == "" || !labelOK(entry.Title, 100) {
				return individualRequest{}, errIndividualSelection
			}
			seen[entry.Guest] = true
		}
	default:
		return individualRequest{}, errInput
	}
	return q, nil
}

type individualPlanner struct {
	first  time.Time
	people []availability
	grid   agendaGrid
	report individualReport
}

func indexIndividuals(ctx context.Context, q individualRequest, schedules []schedule, now time.Time) (*individualPlanner, error) {
	from, _ := civil(q.From)
	until := from.AddDate(0, 0, q.Days)
	begin, stop := dayKey(from), dayKey(until)
	p := &individualPlanner{first: from.Add(-26*time.Hour - marginLimit*time.Minute)}
	p.grid.minutes = q.Minutes
	p.grid.starts = make([]int, len(q.Minutes))
	p.report = individualReport{
		Organizer: q.People[0].Zone, From: q.From, Through: until.AddDate(0, 0, -1).Format(time.DateOnly),
		Step: q.Step, Gap: q.Gap, Sessions: []individualSession{},
	}
	// Include both sides of the date line plus enough minutes for
	// the longest session and the margin on either side.
	longest := slices.Max(q.Minutes)
	size := q.Days*1440 + 52*60 + longest + 2*marginLimit
	for i, schedule := range schedules {
		grid, err := indexSchedule(ctx, schedule, p.first, size)
		if err != nil {
			return nil, err
		}
		p.people = append(p.people, grid)
		if i == 0 {
			continue
		}
		priority := slices.Contains(q.Priority, i+1)
		if priority {
			p.grid.priority |= 1 << (i - 1)
		}
		p.report.Guests = append(p.report.Guests, individualGuest{
			Guest: i + 1, Label: schedule.label, Zone: q.People[i].Zone, Minutes: q.Minutes[i-1], Priority: priority,
			HostCoverage: coverage{Person: 1}, GuestCoverage: coverage{Person: i + 1},
		})
	}
	for minute := marginLimit; minute < size-marginLimit-longest; minute++ {
		if minute%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		at := p.first.Add(time.Duration(minute) * time.Minute)
		if at.Before(now) {
			continue
		}
		local := at.In(p.people[0].person.zone)
		if (local.Hour()*60+local.Minute())%q.Step != 0 || dayKey(local) < begin || dayKey(local) >= stop {
			continue
		}
		p.addStart(minute)
	}
	return p, nil
}

func (p *individualPlanner) addStart(minute int) {
	slot := agendaSlot{minute: minute}
	usable := false
	p.report.Considered++
	for i, duration := range p.grid.minutes {
		host := p.people[0].check(minute, duration)
		guest := p.people[i+1].check(minute, duration)
		summary := &p.report.Guests[i]
		summary.HostCoverage.count(host.reason)
		summary.GuestCoverage.count(guest.reason)
		if host.reason != available || guest.reason != available {
			continue
		}
		slot.pairs[i] = pairOpening{fits: true, margin: min(host.margin, guest.margin)}
		usable = true
		summary.Starts++
		p.grid.starts[i]++
	}
	if usable {
		p.grid.slots = append(p.grid.slots, slot)
	}
}

func calculateIndividuals(ctx context.Context, tool string, raw []byte, now time.Time) (individualReport, error) {
	if err := ctx.Err(); err != nil {
		return individualReport{}, err
	}
	q, err := parseIndividuals(tool, raw)
	if err != nil {
		return individualReport{}, err
	}
	normalized, schedules, err := resolveSchedules(q.People)
	if err != nil {
		return individualReport{}, err
	}
	q.People = normalized
	plan, err := indexIndividuals(ctx, q, schedules, now)
	if err != nil {
		return individualReport{}, err
	}
	if err := plan.holdFixed(ctx, q, now); err != nil {
		return individualReport{}, err
	}
	if len(plan.report.Conflicts) > 0 {
		if tool == individualCalendarTool {
			return individualReport{}, errIndividualSelection
		}
		return plan.report, nil
	}
	table, err := solveAgenda(ctx, plan.grid, q.Gap)
	if err != nil {
		return individualReport{}, err
	}
	if err := plan.describe(&table); err != nil {
		return individualReport{}, err
	}
	if err := plan.report.prepare(tool, q, now); err != nil {
		return individualReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return individualReport{}, err
	}
	return plan.report, nil
}
