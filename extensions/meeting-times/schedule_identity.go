package main

import (
	"cmp"
	"slices"
	"time"
)

// Preview and calendar handoffs must describe the same constraints
// used by the planner. Validate the submitted shape first so a supplied
// empty window, repeated weekday or invalid interval cannot be repaired
// into a different schedule. Participant order and labels retain meaning.
func resolveSchedules(input []participant) ([]participant, []schedule, error) {
	canonical := slices.Clone(input)
	compiled := make([]schedule, len(input))
	for i, person := range input {
		checked, err := compile(person)
		if err != nil {
			return nil, nil, err
		}
		compiled[i] = checked
		person.Hours = effectiveHours(person.Hours)
		for j := range person.Hours {
			days := slices.Clone(person.Hours[j].Weekdays)
			slices.Sort(days)
			person.Hours[j].Weekdays = days
		}
		slices.SortFunc(person.Hours, func(a, b window) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End), slices.Compare(a.Weekdays, b.Weekdays))
		})
		person.DaysOff = slices.Clone(person.DaysOff)
		slices.Sort(person.DaysOff)
		person.Busy = make([]busyPeriod, len(checked.busy))
		for j, span := range checked.busy {
			person.Busy[j] = busyPeriod{
				Start: time.Unix(span.start, 0).UTC().Format(time.RFC3339),
				End:   time.Unix(span.end, 0).UTC().Format(time.RFC3339),
			}
		}
		slices.SortFunc(person.Busy, func(a, b busyPeriod) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End))
		})
		canonical[i] = person
	}
	return canonical, compiled, nil
}
