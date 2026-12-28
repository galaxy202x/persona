package main

import (
	"slices"
	"testing"
	"time"
)

// Enumerate guest choices and starts directly for a two-hour morning.
// Skip is an option only for flexible guests. This independent check
// compares the planner's attendance and each advertised trade-off.
func morningCoverage(lengths []int, held, start, gap, priority, require int) (int, int) {
	begins := make([]int, len(lengths))
	bestPriority, bestCount := -1, -1
	var visit func(index, high, total int)
	visit = func(index, high, total int) {
		if index == len(lengths) {
			if high > bestPriority || high == bestPriority && total > bestCount {
				bestPriority, bestCount = high, total
			}
			return
		}
		if index != held && index != require {
			begins[index] = -1
			visit(index+1, high, total)
		}
		choices := []int{0, 30, 60, 90}
		if index == held {
			choices = []int{start}
		}
		for _, at := range choices {
			if at+lengths[index] > 120 {
				continue
			}
			fits := true
			for earlier, other := range begins[:index] {
				if other < 0 {
					continue
				}
				if at < other+lengths[earlier]+gap && other < at+lengths[index]+gap {
					fits = false
					break
				}
			}
			if !fits {
				continue
			}
			begins[index] = at
			increment := 0
			if index == priority {
				increment = 1
			}
			visit(index+1, high+increment, total+1)
		}
	}
	visit(0, 0, 0)
	return bestPriority, bestCount
}

func TestIndividualFixedCoverageMatchesIndependentMorningChoices(t *testing.T) {
	morning := instant(t, "2028-02-28T09:00:00Z")
	for _, start := range []int{0, 10, 30, 55, 60, 75} {
		for _, gap := range []int{0, 10, 15} {
			q := fixedAgenda()
			for i := range q.People {
				q.People[i].Hours = allWeek("09:00", "11:00")
			}
			q.Gap = gap
			q.Priority = []int{4}
			at := morning.Add(time.Duration(start) * time.Minute)
			q.Fixed = []fixedSession{{2, at.Format(time.RFC3339)}}
			result := oneDayAgenda(t, q)
			p, n := morningCoverage(q.Minutes, 0, start, gap, 2, -1)
			if result.Scheduled != n || result.PriorityScheduled != p || len(result.Conflicts) != 0 ||
				!slices.ContainsFunc(result.Sessions, func(s individualSession) bool { return s.Fixed && s.Guest == 2 && s.Start.Equal(at) }) {
				t.Fatal("attendance differs", start, gap, result, n, p)
			}
			for _, guest := range result.Guests {
				if guest.Scheduled {
					continue
				}
				p, n := morningCoverage(q.Minutes, 0, start, gap, 2, guest.Guest-2)
				other := guest.Tradeoff
				if n < 0 {
					if other != nil || guest.Reason != "fixed_sessions" || !slices.Contains(guest.BlockedBy, 2) {
						t.Fatal(start, gap, guest)
					}
				} else if other == nil || other.Scheduled != n || other.PriorityScheduled != p ||
					slices.Contains(other.Displaced, 2) || slices.Contains(other.Rescheduled, 2) {
					t.Fatal("incorrect constrained trade-off", start, gap, guest, n, p)
				}
			}
		}
	}
}
