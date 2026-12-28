package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"
)

var errFixedSession = errors.New("fixed_session")

type fixedSession struct {
	Guest int    `json:"participant"`
	Start string `json:"start"`
}

type fixedConflict struct {
	Guest   int        `json:"participant"`
	Start   time.Time  `json:"start"`
	Reason  string     `json:"reason"`
	Person  int        `json:"unavailable_participant,omitempty"`
	At      *time.Time `json:"first_conflict,omitempty"`
	Earlier int        `json:"earlier_participant,omitempty"`
	Gap     *int       `json:"elapsed_gap_minutes,omitempty"`
}

func (q *individualRequest) normalizeFixed() error {
	if len(q.Fixed) < 1 || len(q.Fixed) >= len(q.People) {
		return errFixedSession
	}
	seen := map[int]bool{}
	for i, entry := range q.Fixed {
		at, ok := parseInstant(entry.Start)
		if !ok || entry.Guest < 2 || entry.Guest > len(q.People) || seen[entry.Guest] {
			return errFixedSession
		}
		seen[entry.Guest] = true
		q.Fixed[i].Start = at.UTC().Format(time.RFC3339)
	}
	slices.SortFunc(q.Fixed, func(a, b fixedSession) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.Guest, b.Guest))
	})
	return nil
}

type fixedOpening struct {
	guest, minute, end, margin int
}

// Resolve the supplied instant directly. It may be off-grid, or the
// second reading of a repeated local minute. No rounding is permitted.
func (p *individualPlanner) validateFixed(q individualRequest, now time.Time) ([]fixedOpening, error) {
	r := &p.report
	r.Fixed = len(q.Fixed)
	var fixed []fixedOpening
	for _, entry := range q.Fixed {
		index := entry.Guest - 2
		r.Guests[index].Fixed = true
		p.grid.required |= 1 << index
		start, ok := parseInstant(entry.Start)
		if !ok {
			return nil, errFixedSession
		}
		date := start.In(p.people[0].person.zone).Format(time.DateOnly)
		conflict := fixedConflict{Guest: entry.Guest, Start: start}
		switch {
		case date < r.From || date > r.Through:
			conflict.Reason = "outside_dates"
			r.Conflicts = append(r.Conflicts, conflict)
			continue
		case start.Before(now):
			conflict.Reason = "already_started"
			r.Conflicts = append(r.Conflicts, conflict)
			continue
		}
		minute := int(start.Sub(p.first) / time.Minute)
		length := q.Minutes[index]
		held := fixedOpening{guest: index, minute: minute, end: minute + length, margin: marginLimit}
		if minute < 0 || held.end >= len(p.people[0].minutes) {
			return nil, errScope
		}
		for _, person := range []int{0, index + 1} {
			who := p.people[person]
			result := who.check(minute, length)
			if result.reason == available {
				held.margin = min(held.margin, result.margin)
				continue
			}
			at := p.first.Add(time.Duration(result.conflict) * time.Minute).In(who.person.zone)
			r.Conflicts = append(r.Conflicts, fixedConflict{
				Guest: entry.Guest, Start: start, Person: person + 1, Reason: result.reason.String(), At: &at,
			})
		}
		// A long early appointment can conflict with more than its
		// immediate neighbor. Check all earlier fixed intervals.
		for _, before := range fixed {
			gap := minute - before.end
			if gap >= q.Gap {
				continue
			}
			reason := "insufficient_gap"
			if gap < 0 {
				reason = "overlap"
			}
			r.Conflicts = append(r.Conflicts, fixedConflict{
				Guest: entry.Guest, Start: start, Reason: reason, Earlier: before.guest + 2, Gap: &gap,
			})
		}
		fixed = append(fixed, held)
	}
	return fixed, nil
}

func (p *individualPlanner) restrictFlexible(ctx context.Context, fixed []fixedOpening, gap int) error {
	// Drop starts that would overlap a fixed session or consume its
	// required break. Retain raw pair availability for the explanation.
	clear(p.grid.starts)
	rows := p.grid.slots[:0]
	for i, slot := range p.grid.slots {
		if i%64 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		usable := false
		for index, duration := range p.grid.minutes {
			pair := &slot.pairs[index]
			if !pair.fits {
				continue
			}
			guest := &p.report.Guests[index]
			if guest.Fixed {
				pair.fits = false
				continue
			}
			for _, held := range fixed {
				if slot.minute >= held.end+gap || slot.minute+duration+gap <= held.minute {
					continue
				}
				pair.fits = false
				number := held.guest + 2
				if !slices.Contains(guest.BlockedBy, number) {
					guest.BlockedBy = append(guest.BlockedBy, number)
				}
			}
			if pair.fits {
				usable = true
				p.grid.starts[index]++
				guest.Compatible++
			}
		}
		if usable {
			rows = append(rows, slot)
		}
	}
	// Only the owner of a fixed appointment may use its row, even
	// if it happens to fall between two ordinary candidate starts.
	for _, held := range fixed {
		slot := agendaSlot{minute: held.minute}
		slot.pairs[held.guest] = pairOpening{fits: true, margin: held.margin}
		rows = append(rows, slot)
		p.grid.starts[held.guest] = 1
		p.report.Guests[held.guest].Compatible = 1
	}
	slices.SortFunc(rows, func(a, b agendaSlot) int { return cmp.Compare(a.minute, b.minute) })
	p.grid.slots = rows
	return nil
}

func (p *individualPlanner) holdFixed(ctx context.Context, q individualRequest, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(q.Fixed) == 0 {
		for i := range p.report.Guests {
			row := &p.report.Guests[i]
			row.Compatible = row.Starts
		}
		return nil
	}
	fixed, err := p.validateFixed(q, now)
	if err != nil {
		return err
	}
	if len(p.report.Conflicts) > 0 {
		// Do not imply that the unconstrained portion is a safe plan.
		p.report.Missing = len(p.report.Guests)
		for i := range p.report.Guests {
			p.report.Guests[i].Reason = "fixed_plan_conflict"
		}
		return nil
	}
	return p.restrictFlexible(ctx, fixed, q.Gap)
}
