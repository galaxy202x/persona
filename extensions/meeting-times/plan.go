package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

type localTime struct {
	Person    int        `json:"participant"`
	Label     string     `json:"label,omitempty"`
	Zone      string     `json:"zone"`
	Start     time.Time  `json:"start"`
	End       time.Time  `json:"end"`
	Available bool       `json:"available"`
	Margin    int        `json:"margin_minutes"`
	Reason    string     `json:"reason,omitempty"`
	Conflict  *time.Time `json:"first_conflict,omitempty"`
}

type option struct {
	Start   time.Time   `json:"start"`
	End     time.Time   `json:"end"`
	Local   []localTime `json:"local"`
	Fits    bool        `json:"fits"`
	Past    bool        `json:"already_started,omitempty"`
	Margin  int         `json:"minimum_margin_minutes"`
	Preview string      `json:"preview,omitempty"`
}

type report struct {
	Organizer  string     `json:"organizer_zone"`
	Minutes    int        `json:"duration_minutes"`
	From       string     `json:"from,omitempty"`
	Through    string     `json:"through,omitempty"`
	Step       int        `json:"step_minutes,omitempty"`
	Considered int        `json:"starts_considered"`
	Matches    int        `json:"matching_starts"`
	Coverage   []coverage `json:"coverage"`
	Choices    []option   `json:"choices,omitempty"`
	Closest    *option    `json:"conflict_example,omitempty"`
	Checked    *option    `json:"checked,omitempty"`
	Calendar   string     `json:"icalendar,omitempty"`
}

type planner struct {
	req    request
	first  time.Time
	people []availability
	now    time.Time
	result report
}

type candidate struct {
	index, day         int
	fit, margin, total int
}

// Favor the person with the least space around the meeting. Once that
// margin is tied, prefer more total room and then the earlier instant.
func rank(a, b candidate) int {
	return cmp.Or(cmp.Compare(b.fit, a.fit), cmp.Compare(b.margin, a.margin),
		cmp.Compare(b.total, a.total), cmp.Compare(a.index, b.index))
}

func (p *planner) score(index, day int) candidate {
	c := candidate{index: index, day: day, margin: marginLimit}
	p.result.Considered++
	for i, person := range p.people {
		seen := person.check(index, p.req.Minutes)
		p.result.Coverage[i].count(seen.reason)
		if seen.reason == available {
			c.fit++
			c.total += seen.margin
			c.margin = min(c.margin, seen.margin)
		}
	}
	if c.fit == len(p.people) {
		p.result.Matches++
	}
	if c.fit == 0 {
		c.margin = 0
	}
	return c
}

func (p *planner) describe(c candidate) option {
	at := p.first.Add(time.Duration(c.index) * time.Minute)
	choice := option{Start: at, End: at.Add(time.Duration(p.req.Minutes) * time.Minute),
		Fits: c.fit == len(p.people), Past: at.Before(p.now)}
	if choice.Fits {
		choice.Margin = c.margin
	}
	for i, a := range p.people {
		detail := a.check(c.index, p.req.Minutes)
		loc := a.person.zone
		row := localTime{Person: i + 1, Label: a.person.label, Zone: loc.String(), Start: at.In(loc), End: choice.End.In(loc),
			Available: detail.reason == available, Reason: detail.reason.String(), Margin: detail.margin}
		if !row.Available {
			conflict := p.first.Add(time.Duration(detail.conflict) * time.Minute).In(loc)
			row.Conflict = &conflict
		}
		choice.Local = append(choice.Local, row)
	}
	return choice
}

func (p *planner) option(c candidate) option {
	choice := p.describe(c)
	if choice.Fits && !choice.Past {
		// The token covers the complete schedule and resolved times but no
		// personal information needs to be persisted to check it later.
		raw, err := json.Marshal([]any{"meeting-times-v1", p.req.People, p.req.Minutes, choice})
		if err == nil {
			sum := sha256.Sum256(raw)
			choice.Preview = hex.EncodeToString(sum[:])
		}
	}
	return choice
}

// Show one option per organizer date before filling spare places with
// non-overlapping alternatives. Counts still describe the whole grid.
func (p *planner) pick(matches []candidate) {
	slices.SortFunc(matches, rank)
	var chosen []candidate
	days := map[int]bool{}
	for pass := 0; pass < 2; pass++ {
		for _, c := range matches {
			if pass == 0 && days[c.day] {
				continue
			}
			if slices.ContainsFunc(chosen, func(prev candidate) bool {
				return c.index < prev.index+p.req.Minutes && prev.index < c.index+p.req.Minutes
			}) {
				continue
			}
			chosen = append(chosen, c)
			days[c.day] = true
			p.result.Choices = append(p.result.Choices, p.option(c))
			if len(chosen) == p.req.Limit {
				return
			}
		}
	}
}

func (p *planner) search(ctx context.Context, from, until time.Time, size int) error {
	loc := p.people[0].person.zone
	first, last := dayKey(from), dayKey(until)
	p.result.From, p.result.Through = from.Format(time.DateOnly), until.AddDate(0, 0, -1).Format(time.DateOnly)
	p.result.Step = p.req.Step
	var matches []candidate
	var closest candidate
	for i := marginLimit; i < size-marginLimit-p.req.Minutes; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		at := p.first.Add(time.Duration(i) * time.Minute)
		if at.Before(p.now) {
			continue
		}
		local := at.In(loc)
		day := dayKey(local)
		if day < first || day >= last || (local.Hour()*60+local.Minute())%p.req.Step != 0 {
			continue
		}
		c := p.score(i, day)
		if c.fit == len(p.people) {
			matches = append(matches, c)
		} else if p.result.Considered == 1 || rank(c, closest) < 0 {
			closest = c
		}
	}
	if len(matches) == 0 && p.result.Considered > 0 {
		example := p.option(closest)
		p.result.Closest = &example
	}
	p.pick(matches)
	return nil
}

func calculate(ctx context.Context, tool string, raw []byte, now time.Time) (report, error) {
	if err := ctx.Err(); err != nil {
		return report{}, err
	}
	q, err := parseRequest(tool, raw)
	if err != nil {
		return report{}, err
	}
	normalized, schedules, err := resolveSchedules(q.People)
	if err != nil {
		return report{}, err
	}
	q.People = normalized
	p := planner{req: q, now: now}
	p.result.Organizer, p.result.Minutes = q.People[0].Zone, q.Minutes
	var from, until time.Time
	size := 2*marginLimit + q.Minutes
	if tool == findTool {
		from, _ = civil(q.From)
		until = from.AddDate(0, 0, q.Days)
		if until.Year() >= 9999 {
			return report{}, errInput
		}
		// A local date can occur on either side of the UTC date line.
		// Filter by real local dates instead of inventing a local midnight.
		p.first = from.Add(-26*time.Hour - marginLimit*time.Minute)
		size += q.Days*1440 + 52*60
	} else {
		at, _ := parseInstant(q.Start)
		p.first = at.Add(-marginLimit * time.Minute)
	}
	for i, schedule := range schedules {
		grid, err := indexSchedule(ctx, schedule, p.first, size)
		if err != nil {
			return report{}, err
		}
		p.people = append(p.people, grid)
		p.result.Coverage = append(p.result.Coverage, coverage{Person: i + 1})
	}
	if tool == findTool {
		if err := p.search(ctx, from, until, size); err != nil {
			return report{}, err
		}
	} else {
		choice := p.option(p.score(marginLimit, 0))
		p.result.Checked = &choice
		if tool == calendarTool {
			if q.Preview == "" || choice.Preview != q.Preview {
				return report{}, errSelection
			}
			p.result.Calendar = calendar(choice, q.Title, now)
		}
	}
	if err := ctx.Err(); err != nil {
		return report{}, err
	}
	return p.result, nil
}
