package travel

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// openingOracle resolves the saved plans into occupied periods and scans
// each minute of the requested local window independently of day.find.
func openingOracle(t *testing.T, r Report, q ActivitySearch) ([]OpeningDay, []Opening) {
	t.Helper()
	z := zones{}
	first, _ := civil(q.From)
	last, _ := civil(q.Through)
	count := int((last.Unix()-first.Unix())/86400) + 1
	type span struct {
		start, end  time.Time
		first, last string
	}
	var spans []span
	dayBlocks := make([]int, count)
	for _, p := range r.Plans {
		switch {
		case p.AllowOverlap:
		case p.Timed():
			padding := time.Duration(r.Buffer) * time.Minute
			spans = append(spans, span{p.Start.Add(-padding), p.End.Add(padding), p.ID, p.ID})
		default:
			for i := range dayBlocks {
				day := first.AddDate(0, 0, i).Format(time.DateOnly)
				if day >= p.Date && day <= cmp.Or(p.EndDate, p.Date) {
					dayBlocks[i]++
				}
			}
		}
	}
	slices.SortFunc(spans, func(a, b span) int {
		return cmp.Or(a.start.Compare(b.start), b.end.Compare(a.end), cmp.Compare(a.first, b.first))
	})
	var merged []span
	for _, sp := range spans {
		if len(merged) == 0 || sp.start.After(merged[len(merged)-1].end) {
			merged = append(merged, sp)
			continue
		}
		cur := &merged[len(merged)-1]
		if sp.end.After(cur.end) {
			cur.end, cur.last = sp.end, sp.last
		}
	}
	days := make([]OpeningDay, 0, count)
	var options []Opening
	for i, blocks := range dayBlocks {
		day := OpeningDay{Date: first.AddDate(0, 0, i).Format(time.DateOnly), AllDay: blocks}
		if blocks == 0 {
			start, p1 := z.instant(day.Date, q.Earliest, q.Zone)
			end, p2 := z.instant(day.Date, q.Latest, q.Zone)
			if p1 != "" || p2 != "" || !end.After(start) {
				t.Fatalf("oracle window %s: %s %s", day.Date, p1, p2)
			}
			var pref time.Time
			if q.Preferred != "" {
				var pp Problem
				pref, pp = z.instant(day.Date, q.Preferred, q.Zone)
				if pp != "" {
					t.Fatalf("oracle preferred %s: %s", day.Date, pp)
				}
			}
			total := int(end.Sub(start) / time.Minute)
			busy := make([]bool, total)
			for m := 0; m < total; m++ {
				at := start.Add(time.Duration(m) * time.Minute)
				for _, sp := range merged {
					if !at.Before(sp.start) && at.Before(sp.end) {
						busy[m] = true
						break
					}
				}
			}
			for m := 0; m < total; {
				if busy[m] {
					m++
					continue
				}
				j := m
				for j < total && !busy[j] {
					j++
				}
				length := j - m
				day.FreeMinutes += length
				day.LongestMinutes = max(day.LongestMinutes, length)
				if length >= q.Minutes {
					open := start.Add(time.Duration(m) * time.Minute)
					close := start.Add(time.Duration(j) * time.Minute)
					slot := Opening{Date: day.Date, Opens: open, Closes: close, Start: open}
					for _, sp := range merged {
						if sp.end.Equal(open) {
							slot.AfterID = sp.last
						}
						if close.Before(end) && sp.start.Equal(close) {
							slot.BeforeID = sp.first
						}
					}
					if !pref.IsZero() {
						latest := close.Add(-time.Duration(q.Minutes) * time.Minute)
						switch {
						case pref.After(latest):
							slot.Start = latest
						case pref.After(open):
							slot.Start = pref
						}
						slot.Distance = int(pref.Sub(slot.Start).Abs() / time.Minute)
					}
					slot.End = slot.Start.Add(time.Duration(q.Minutes) * time.Minute)
					options = append(options, slot)
					day.Matches++
				}
				m = j
			}
		}
		days = append(days, day)
	}
	slices.SortFunc(options, func(a, b Opening) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), a.Start.Compare(b.Start), cmp.Compare(a.Date, b.Date))
	})
	return days, options
}

func TestOpeningsMatchesMinuteAvailabilityModel(t *testing.T) {
	coverage := map[string]int{}
	seeds := []uint64{5, 17, 31, 47, 83, 131, 277, 521, 1039, 2081, 4127, 8219}
	places := []struct{ zone, day string }{
		{"UTC", "2026-03-08"},
		{"America/New_York", "2026-03-08"},
		{"America/New_York", "2026-11-01"},
		{"Europe/Paris", "2026-03-29"},
		{"Europe/Paris", "2026-10-25"},
		{"Australia/Lord_Howe", "2026-04-05"},
		{"Australia/Lord_Howe", "2026-10-04"},
	}
	clocks := []string{"00:00", "03:30", "04:00", "06:00", "09:00", "12:00", "15:00", "18:00", "21:00", "23:00"}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed+23))
		pick := places[rng.IntN(len(places))]
		zone, day := pick.zone, pick.day
		z := zones{}
		dayTime, _ := civil(day)
		f := makeTrip(t, zone)
		f.edit(t, f.id, map[string]any{
			"start": dayTime.AddDate(0, 0, -1).Format(time.DateOnly),
			"end":   dayTime.AddDate(0, 0, 2).Format(time.DateOnly),
		})
		buffer := 15 * rng.IntN(5)
		f.edit(t, f.id, map[string]any{"connection_min": float64(buffer)})
		plans := 1 + rng.IntN(6)
		for i := 0; i < plans; i++ {
			values := map[string]any{}
			kind := rng.IntN(10)
			if kind == 0 {
				// A date-only block covering one or two days.
				start := dayTime.AddDate(0, 0, rng.IntN(2)).Format(time.DateOnly)
				values["date"] = start
				if rng.IntN(2) == 0 {
					values["end_date"] = dayTime.AddDate(0, 0, 1+rng.IntN(2)).Format(time.DateOnly)
				}
			} else {
				planDay := dayTime.AddDate(0, 0, rng.IntN(2))
				var startAt time.Time
				var clock string
				for tries := 0; tries < 12; tries++ {
					c := clocks[rng.IntN(len(clocks))]
					at, problem := z.instant(planDay.Format(time.DateOnly), c, zone)
					if problem == "" {
						startAt, clock = at, c
						break
					}
				}
				if clock == "" {
					continue
				}
				dur := time.Duration(15*(1+rng.IntN(10))) * time.Minute
				endAt := startAt.Add(dur)
				endClock := endAt.Format("15:04")
				if _, problem := z.instant(endAt.Format(time.DateOnly), endClock, zone); problem != "" {
					endClock = endAt.Format("15:04-07:00")
				}
				values["date"] = planDay.Format(time.DateOnly)
				values["start_time"] = clock
				values["end_time"] = endClock
				if endAt.Format(time.DateOnly) != planDay.Format(time.DateOnly) {
					values["end_date"] = endAt.Format(time.DateOnly)
				}
				if kind == 1 || kind == 2 {
					values["allow_overlap"] = true
				}
			}
			f.add(t, "plan", "Block "+string(rune('A'+i)), values)
		}
		for query := 0; query < 10; query++ {
			from := dayTime.AddDate(0, 0, rng.IntN(2))
			through := from.AddDate(0, 0, rng.IntN(2))
			q := ActivitySearch{
				From: from.Format(time.DateOnly), Through: through.Format(time.DateOnly),
				Zone: zone, Earliest: clocks[rng.IntN(len(clocks))], Latest: clocks[rng.IntN(len(clocks))],
				Minutes: 15 * (1 + rng.IntN(8)),
			}
			if q.Earliest >= q.Latest {
				q.Earliest, q.Latest = q.Latest, q.Earliest
				if q.Earliest == q.Latest {
					q.Latest = "23:59"
					q.Earliest = "00:00"
				}
			}
			if rng.IntN(2) == 0 {
				q.Preferred = clocks[rng.IntN(len(clocks))]
			}
			if rng.IntN(3) == 0 {
				q.Title = "Museum"
			}
			if rng.IntN(3) == 0 && q.Zone != "UTC" {
				q.Zone = "UTC"
			}
			got, err := f.open(t).Openings(q)
			if err != nil {
				t.Fatal(seed, query, err)
			}
			r := f.open(t).Report()
			days, options := openingOracle(t, r, q)
			expParallel := 0
			for _, p := range r.Plans {
				if p.AllowOverlap {
					expParallel++
				}
			}
			if got.Matches != len(options) || len(got.Options) != len(options) || len(got.Days) != len(days) ||
				got.Buffer != buffer || got.TripID != r.ID || got.Parallel != expParallel || got.Unresolved != 0 || len(got.ReviewIDs) != 0 {
				t.Fatalf("seed %d query %d summary: got %+v want %d options %d days parallel %d", seed, query, got, len(options), len(days), expParallel)
			}
			for i := range days {
				g, e := got.Days[i], days[i]
				if g.Date != e.Date || g.AllDay != e.AllDay || g.FreeMinutes != e.FreeMinutes || g.LongestMinutes != e.LongestMinutes || g.Matches != e.Matches || g.Problem != "" {
					t.Fatalf("seed %d query %d day %d: got %+v want %+v", seed, query, i, g, e)
				}
			}
			for i := range options {
				g, e := got.Options[i], options[i]
				if g.Date != e.Date || !g.Opens.Equal(e.Opens) || !g.Closes.Equal(e.Closes) || !g.Start.Equal(e.Start) ||
					!g.End.Equal(e.End) || g.Distance != e.Distance || g.AfterID != e.AfterID || g.BeforeID != e.BeforeID {
					t.Fatalf("seed %d query %d option %d: got %+v want %+v", seed, query, i, g, e)
				}
				if (q.Title != "") != (g.Preview != "") {
					t.Fatalf("seed %d query %d preview: %+v", seed, query, g)
				}
			}
			if len(got.Revision) != 64 {
				t.Fatalf("seed %d query %d revision %q", seed, query, got.Revision)
			}
			coverage["queries"]++
			padding := time.Duration(buffer) * time.Minute
			for _, p := range r.Plans {
				if p.AllowOverlap {
					coverage["parallel"]++
				}
				if padding > 0 && p.Timed() {
					windowStart, _ := z.instant(days[0].Date, q.Earliest, q.Zone)
					windowEnd, _ := z.instant(days[len(days)-1].Date, q.Latest, q.Zone)
					if (p.End.Add(padding).After(windowStart) && p.Date < days[0].Date) ||
						(p.Start.Add(-padding).Before(windowEnd) && p.EndDate > days[len(days)-1].Date) {
						coverage["buffer_spill"]++
					}
				}
			}
			coverage["options"] += len(got.Options)
			if q.Preferred != "" {
				coverage["preferred"]++
			}
			if q.Zone != zone {
				coverage["cross_zone"]++
			}
			if q.From != q.Through {
				coverage["multi_day"]++
			}
			if len(got.Options) == 0 {
				coverage["no_match"]++
			}
			if q.Title != "" {
				coverage["titled"]++
			}
			for _, d := range got.Days {
				if d.AllDay > 0 {
					coverage["date_only_blocks"]++
				}
			}
		}
		// An incomplete plan blocks availability until the owner repairs it.
		incomplete := f.add(t, "plan", "Incomplete", map[string]any{"date": day, "start_time": "09:00"})
		blocked, err := f.open(t).Openings(ActivitySearch{From: day, Zone: zone, Minutes: 30})
		if err != nil || blocked.Unresolved != 1 || len(blocked.ReviewIDs) != 1 || blocked.ReviewIDs[0] != incomplete ||
			blocked.Matches != 0 || len(blocked.Days) != 0 || len(blocked.Options) != 0 {
			t.Fatalf("seed %d unresolved: %+v %v", seed, blocked, err)
		}
		coverage["unresolved"]++
		coverage["seeds"]++
	}
	for _, key := range []string{"seeds", "queries", "options", "preferred", "cross_zone", "multi_day", "no_match", "titled", "date_only_blocks", "parallel", "buffer_spill", "unresolved"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage: %v", coverage)
		}
	}
	if coverage["queries"] < 100 {
		t.Fatalf("too few queries: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}
