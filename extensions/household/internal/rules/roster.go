package rules

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const (
	MaxRosterDays   = 14
	MaxPeople       = 8
	MaxChores       = 48
	MaxAssignments  = 12
	MaxDailyMinutes = 720
	MaxPersonName   = 32
)

type Participant struct {
	Name  string      `json:"name"`
	Daily int         `json:"daily_minutes"`
	Away  []model.Day `json:"days_off,omitempty"`
}

type RosterRequest struct {
	Days   int           `json:"days"`
	People []Participant `json:"people"`
}

type ChoreLine struct {
	ID       string      `json:"chore_id"`
	Name     string      `json:"name"`
	Owner    string      `json:"current_owner,omitempty"`
	Proposed string      `json:"suggested_owner,omitempty"`
	Minutes  int         `json:"minutes_each,omitempty"`
	Dates    []model.Day `json:"dates"`
	Overdue  int         `json:"days_overdue,omitempty"`
	Issue    string      `json:"issue,omitempty"`
}

type DailyLoad struct {
	Date      model.Day `json:"date"`
	Available int       `json:"available_minutes"`
	Existing  int       `json:"assigned_minutes"`
	Proposed  int       `json:"proposed_minutes"`
	Remaining int       `json:"remaining_minutes"`
	Unknown   int       `json:"missing_durations,omitempty"`
	Over      int       `json:"over_minutes,omitempty"`
}

type PersonLoad struct {
	Name            string      `json:"name"`
	Days            []DailyLoad `json:"days"`
	ExistingMinutes int         `json:"assigned_minutes"`
	ProposedMinutes int         `json:"proposed_minutes"`
}

type Roster struct {
	SearchLimited bool         `json:"search_limited"`
	Today         model.Day    `json:"today"`
	Through       model.Day    `json:"through"`
	Scheduled     int          `json:"scheduled_chores"`
	Occurrences   int          `json:"occurrences"`
	Minutes       int          `json:"known_minutes"`
	Proposed      int          `json:"proposed_chores"`
	Undated       int          `json:"undated"`
	People        []PersonLoad `json:"people"`
	Chores        []ChoreLine  `json:"chores"`
	CanAssign     bool         `json:"can_assign"`
	Complete      bool         `json:"complete"`
	Revision      string       `json:"revision,omitempty"`
}

func validPerson(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= MaxPersonName && s == strings.TrimSpace(s) &&
		strings.IndexFunc(s, func(r rune) bool {
			return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}) < 0
}

func makeRoster(today model.Day, req RosterRequest) (Roster, error) {
	invalid := model.InvalidParams(model.MealProblem("invalid_roster"))
	if _, ok := model.ParseDay(string(today)); !ok || req.Days < 1 || req.Days > MaxRosterDays || len(req.People) < 1 || len(req.People) > MaxPeople {
		return Roster{}, invalid
	}
	r := Roster{Today: today, Through: today.Add(req.Days - 1), Chores: []ChoreLine{}, Complete: true}
	for i, p := range req.People {
		if !validPerson(p.Name) || p.Daily < 1 || p.Daily > MaxDailyMinutes || len(p.Away) > req.Days {
			return Roster{}, invalid
		}
		for _, other := range req.People[:i] {
			if strings.EqualFold(other.Name, p.Name) {
				return Roster{}, invalid
			}
		}
		for j, date := range p.Away {
			if _, ok := model.ParseDay(string(date)); !ok || date < today || date > r.Through || slices.Contains(p.Away[:j], date) {
				return Roster{}, invalid
			}
		}
		member := PersonLoad{Name: p.Name}
		for d := range req.Days {
			day := today.Add(d)
			budget := p.Daily
			if slices.Contains(p.Away, day) {
				budget = 0
			}
			member.Days = append(member.Days, DailyLoad{Date: day, Available: budget, Remaining: budget})
		}
		r.People = append(r.People, member)
	}
	return r, nil
}

// Chores recur from the day they are actually completed. Treat overdue
// work as one occurrence today and use that as the next interval anchor.
func choreSeries(c model.Chore, today, through model.Day) ChoreLine {
	row := ChoreLine{ID: c.ID, Name: c.Title, Overdue: max(0, today.Sub(c.Next))}
	on := max(c.Next, today)
	for on <= through {
		row.Dates = append(row.Dates, on)
		if !(c.Every > 0) || c.Every > MaxRosterDays {
			break
		}
		on = on.Add(int(math.Ceil(c.Every)))
	}
	if c.Minutes > 0 && c.Minutes <= 1440 {
		row.Minutes = int(math.Ceil(c.Minutes))
	} else {
		row.Issue = "unknown_duration"
	}
	return row
}

func (r *Roster) reserve(row *ChoreLine, who string) {
	i := slices.IndexFunc(r.People, func(m PersonLoad) bool { return strings.EqualFold(m.Name, who) })
	if i < 0 {
		row.Issue = "outside_roster"
		return
	}
	person := &r.People[i]
	row.Owner = person.Name
	for _, date := range row.Dates {
		day := &person.Days[date.Sub(r.Today)]
		if row.Minutes == 0 {
			day.Unknown++
			day.Remaining = 0
			continue
		}
		day.Existing += row.Minutes
		person.ExistingMinutes += row.Minutes
		day.Remaining = max(0, day.Remaining-row.Minutes)
		day.Over = max(0, day.Existing-day.Available)
	}
}

func PlanRoster(h *model.Home, today model.Day, req RosterRequest) (Roster, error) {
	r, err := makeRoster(today, req)
	if err != nil {
		return Roster{}, err
	}
	for _, c := range h.Chores {
		if c.Next == "" {
			r.Undated++
			continue
		}
		if c.Next > r.Through {
			continue
		}
		if len(r.Chores) == MaxChores {
			return Roster{}, model.Conflict(model.MealProblem("roster_limit"))
		}
		row := choreSeries(c, today, r.Through)
		r.Occurrences += len(row.Dates)
		r.Minutes += len(row.Dates) * row.Minutes
		if c.Who != "" {
			r.reserve(&row, c.Who)
		}
		r.Chores = append(r.Chores, row)
	}
	slices.SortFunc(r.Chores, func(a, b ChoreLine) int {
		return cmp.Or(cmp.Compare(a.Dates[0], b.Dates[0]), cmp.Compare(b.Overdue, a.Overdue), cmp.Compare(a.ID, b.ID))
	})
	r.Scheduled = len(r.Chores)
	r.suggest()
	r.CanAssign = r.Proposed > 0
	for _, c := range r.Chores {
		if c.Issue != "" {
			r.Complete = false
		}
	}
	for _, p := range r.People {
		for _, day := range p.Days {
			if day.Over > 0 {
				r.Complete = false
			}
		}
	}
	if text, err := json.Marshal(r); err != nil || len(text) > 60<<10 {
		return Roster{}, model.Conflict(model.MealProblem("roster_limit"))
	}
	r.Revision, err = planRevision("chore-roster-v1", r)
	return r, err
}
