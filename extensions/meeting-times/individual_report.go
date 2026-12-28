package main

import "time"

type individualTradeoff struct {
	Scheduled         int       `json:"scheduled"`
	PriorityScheduled int       `json:"priority_scheduled"`
	Start             time.Time `json:"example_start"`
	End               time.Time `json:"example_end"`
	Displaced         []int     `json:"displaced_participants"`
	Rescheduled       []int     `json:"rescheduled_participants,omitempty"`
	Added             []int     `json:"added_participants"`
}

type individualGuest struct {
	Fixed         bool                `json:"fixed,omitempty"`
	Compatible    int                 `json:"compatible_starts"`
	BlockedBy     []int               `json:"blocked_by_fixed_participants,omitempty"`
	Guest         int                 `json:"participant"`
	Label         string              `json:"label,omitempty"`
	Zone          string              `json:"zone"`
	Minutes       int                 `json:"session_minutes"`
	Priority      bool                `json:"priority"`
	Starts        int                 `json:"shared_starts"`
	HostCoverage  coverage            `json:"organizer_coverage"`
	GuestCoverage coverage            `json:"guest_coverage"`
	Scheduled     bool                `json:"scheduled"`
	Reason        string              `json:"not_scheduled_reason,omitempty"`
	Tradeoff      *individualTradeoff `json:"if_included,omitempty"`
}

type individualSession struct {
	Fixed   bool         `json:"fixed,omitempty"`
	Guest   int          `json:"participant"`
	Start   time.Time    `json:"start"`
	End     time.Time    `json:"end"`
	Minutes int          `json:"session_minutes"`
	Margin  int          `json:"pair_margin_minutes"`
	Local   [2]localTime `json:"local"`
}

type individualReport struct {
	Fixed             int                 `json:"fixed_sessions,omitempty"`
	Conflicts         []fixedConflict     `json:"fixed_conflicts,omitempty"`
	Organizer         string              `json:"organizer_zone"`
	From              string              `json:"from"`
	Through           string              `json:"through"`
	Step              int                 `json:"step_minutes"`
	Gap               int                 `json:"gap_minutes"`
	Considered        int                 `json:"starts_considered"`
	Complete          bool                `json:"complete"`
	Scheduled         int                 `json:"scheduled"`
	PriorityScheduled int                 `json:"priority_scheduled"`
	Missing           int                 `json:"not_scheduled"`
	TotalMinutes      int                 `json:"total_meeting_minutes"`
	Guests            []individualGuest   `json:"guests"`
	Sessions          []individualSession `json:"sessions"`
	Preview           string              `json:"preview,omitempty"`
	Exported          []int               `json:"exported_participants,omitempty"`
	Calendar          string              `json:"icalendar,omitempty"`
}

func (p *individualPlanner) session(pair scheduledPair) individualSession {
	row := p.grid.slots[pair.slot]
	duration := p.grid.minutes[pair.guest]
	start := p.first.Add(time.Duration(row.minute) * time.Minute)
	end := start.Add(time.Duration(duration) * time.Minute)
	session := individualSession{
		Fixed: p.grid.required&(1<<pair.guest) != 0,
		Guest: pair.guest + 2, Minutes: duration, Start: start, End: end,
		Margin: row.pairs[pair.guest].margin,
	}
	for i, index := range []int{0, pair.guest + 1} {
		a := p.people[index]
		zone := a.person.zone
		session.Local[i] = localTime{
			Person: index + 1, Label: a.person.label, Zone: zone.String(),
			Start: start.In(zone), End: end.In(zone), Available: true,
			Margin: a.check(row.minute, duration).margin,
		}
	}
	return session
}

// Counterfactuals are explanations only. They have no export token and
// may require moving several other appointments.
func (p *individualPlanner) tradeoff(t *agendaTable, chosen map[int]int, guest int) (*individualTradeoff, error) {
	alternative, ok := t.best(1 << guest)
	if !ok {
		return nil, errScope
	}
	other := individualTradeoff{Scheduled: alternative.count, PriorityScheduled: alternative.priority}
	changes := t.assignments(alternative.mask)
	if len(changes) != alternative.count {
		return nil, errScope
	}
	for _, pair := range changes {
		if pair.guest == guest {
			appointment := p.session(pair)
			other.Start, other.End = appointment.Start, appointment.End
		}
		if original, found := chosen[pair.guest]; !found {
			other.Added = append(other.Added, pair.guest+2)
		} else if original != pair.slot {
			other.Rescheduled = append(other.Rescheduled, pair.guest+2)
		}
	}
	for i := range p.grid.minutes {
		if _, wasChosen := chosen[i]; wasChosen && alternative.mask&(1<<i) == 0 {
			other.Displaced = append(other.Displaced, i+2)
		}
	}
	return &other, nil
}

func (p *individualPlanner) describe(t *agendaTable) error {
	best, ok := t.best(0)
	if !ok {
		return errScope
	}
	selected := t.assignments(best.mask)
	if len(selected) != best.count {
		return errScope
	}
	r := &p.report
	r.Scheduled, r.PriorityScheduled = best.count, best.priority
	r.Missing = len(r.Guests) - best.count
	r.Complete = r.Missing == 0
	chosen := make(map[int]int, len(selected))
	for _, pair := range selected {
		chosen[pair.guest] = pair.slot
		meeting := p.session(pair)
		r.Sessions = append(r.Sessions, meeting)
		r.TotalMinutes += meeting.Minutes
		r.Guests[pair.guest].Scheduled = true
	}
	for i := range r.Guests {
		row := &r.Guests[i]
		switch {
		case row.Scheduled:
			continue
		case r.Considered == 0:
			row.Reason = "no_upcoming_starts"
		case row.Starts == 0:
			row.Reason = "no_shared_opening"
		case row.Compatible == 0:
			row.Reason = "fixed_sessions"
		default:
			other, err := p.tradeoff(t, chosen, i)
			if err != nil {
				return err
			}
			row.Reason = "competing_sessions"
			row.Tradeoff = other
		}
	}
	return nil
}
