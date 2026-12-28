package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func randomSchedule(r *rand.Rand) localHours {
	start := r.IntN(24)
	end := 1 + r.IntN(24)
	if end == start {
		end = (end % 24) + 1
		if end == start {
			end = 24
		}
	}
	var days [7]bool
	for {
		for d := range 7 {
			days[d] = r.IntN(2) == 0
		}
		if days[0] || days[1] || days[2] || days[3] || days[4] || days[5] || days[6] {
			return localHours{start: start, end: end, weekdays: days}
		}
	}
}

// expectedScheduleGrid builds the classification from each shift's covered hours instead
// of testing a date and hour directly. Overnight shifts spill into the next weekday, and
// Sunday's spill wraps onto the first Monday of the review.
func expectedScheduleGrid(s localHours) [7][24]bool {
	var grid [7][24]bool
	for day := range 7 {
		if !s.weekdays[day] {
			continue
		}
		if s.start < s.end {
			for hour := s.start; hour < s.end; hour++ {
				grid[day][hour] = true
			}
			continue
		}
		for hour := s.start; hour < 24; hour++ {
			grid[day][hour] = true
		}
		next := (day + 1) % 7
		for hour := 0; hour < s.end; hour++ {
			grid[next][hour] = true
		}
	}
	return grid
}

func TestHoursScheduleClassificationProperties(t *testing.T) {
	const seeds = 16
	var mixed, overnight, alternateMoved, outsidePeak, multiDay int
	for seed := range seeds {
		r := rand.New(rand.NewPCG(uint64(9101+seed), uint64(7301+seed)))
		primary := randomSchedule(r)
		alternate := randomSchedule(r)
		for alternate == primary {
			alternate = randomSchedule(r)
		}
		var slots []messageSlot
		counts := [7][24]int{}
		total := 0
		for day := range 7 {
			for hour := range 24 {
				n := 1 + r.IntN(5)
				counts[day][hour] = n
				total += n
				slots = append(slots, messageSlot{day, hour, n})
			}
		}
		point := extractPoint(savedActivity(t, hoursEnd, slots...))
		opts := hourOptions{primary: primary, alternate: &alternate}
		got := classifyWeek(point, opts)
		if got.quality != measured || got.total != total || got.active != 7 {
			t.Fatalf("seed %d: totals %+v", seed, got)
		}
		check := func(name string, s localHours, actual hoursCount) {
			grid := expectedScheduleGrid(s)
			var inside, outside, outsideDays, peakHour, peakCount, longest, run int
			var byHour [24]int
			for day := range 7 {
				dayOutside := 0
				for hour := range 24 {
					n := counts[day][hour]
					if grid[day][hour] {
						inside += n
					} else {
						outside += n
						dayOutside += n
						byHour[hour] += n
					}
				}
				if dayOutside > 0 {
					outsideDays++
					run++
					if run > longest {
						longest = run
					}
				} else {
					run = 0
				}
			}
			peakHour = -1
			for hour, n := range byHour {
				if n > peakCount {
					peakHour, peakCount = hour, n
				}
			}
			if actual.inside != inside || actual.outside != outside || actual.outsideDays != outsideDays ||
				actual.peakHour != peakHour || actual.peakCount != peakCount || actual.longest != longest {
				t.Fatalf("seed %d %s: got %+v, want inside=%d outside=%d days=%d peak=%d/%d longest=%d",
					seed, name, actual, inside, outside, outsideDays, peakHour, peakCount, longest)
			}
			if actual.inside+actual.outside != total {
				t.Fatalf("seed %d %s: lost messages", seed, name)
			}
		}
		check("primary", primary, got.primary)
		check("alternate", alternate, got.alternate)
		gridPrimary := expectedScheduleGrid(primary)
		gridAlternate := expectedScheduleGrid(alternate)
		var enter, leave int
		for day := range 7 {
			for hour := range 24 {
				n := counts[day][hour]
				if !gridPrimary[day][hour] && gridAlternate[day][hour] {
					enter += n
				}
				if gridPrimary[day][hour] && !gridAlternate[day][hour] {
					leave += n
				}
				if row := got.days[day]; row.total != sumRow(counts[day]) {
					t.Fatalf("seed %d day %d total %d", seed, day, row.total)
				}
			}
			row := got.days[day]
			var dayOutside, dayOther int
			for hour := range 24 {
				n := counts[day][hour]
				if !gridPrimary[day][hour] {
					dayOutside += n
				}
				if !gridAlternate[day][hour] {
					dayOther += n
				}
			}
			if row.outside != dayOutside || row.otherOutside != dayOther {
				t.Fatalf("seed %d day %d: outside %+v, want %d/%d", seed, day, row, dayOutside, dayOther)
			}
		}
		if got.enter != enter || got.leave != leave {
			t.Fatalf("seed %d: moved %d/%d, want %d/%d", seed, got.enter, got.leave, enter, leave)
		}
		if got.alternate.inside != got.primary.inside-got.leave+got.enter {
			t.Fatalf("seed %d: reclassification lost messages", seed)
		}
		if got.primary.inside > 0 && got.primary.outside > 0 {
			mixed++
		}
		if primary.start > primary.end {
			overnight++
		}
		if got.enter > 0 || got.leave > 0 {
			alternateMoved++
		}
		if got.primary.peakCount > 0 {
			outsidePeak++
		}
		if got.primary.outsideDays >= 2 {
			multiDay++
		}
	}
	if mixed < seeds/2 || overnight < 2 || alternateMoved != seeds || outsidePeak < seeds/2 || multiDay < seeds/2 {
		t.Fatalf("insufficient generated coverage: mixed=%d overnight=%d moved=%d peak=%d multi=%d",
			mixed, overnight, alternateMoved, outsidePeak, multiDay)
	}
}

func sumRow(row [24]int) int {
	total := 0
	for _, n := range row {
		total += n
	}
	return total
}

func findMidnightGap(loc *time.Location, year int) (time.Time, bool) {
	for month := time.January; month <= time.December; month++ {
		for day := 1; day <= 31; day++ {
			civil := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
			if civil.Month() != month {
				break
			}
			ds := dayStart(year, month, day, loc)
			if ds.Day() == day && ds.Month() == month && ds.Hour() != 0 {
				return civil, true
			}
		}
	}
	return time.Time{}, false
}

func findOffsetChange(loc *time.Location, year int) (time.Time, bool) {
	_, previousOffset := time.Date(year, time.January, 1, 0, 0, 0, 0, loc).Zone()
	for day := 1; day <= 366; day++ {
		at := time.Date(year, time.January, 1, 0, 0, 0, 0, loc).AddDate(0, 0, day)
		_, offset := at.Zone()
		if offset != previousOffset {
			return at, true
		}
		previousOffset = offset
	}
	return time.Time{}, false
}

func TestWeeklyWindowPropertiesAcrossZonesAndDST(t *testing.T) {
	const seeds = 16
	gapZones := []string{"America/Havana", "America/Santiago", "Asia/Beirut", "Africa/Cairo", "Atlantic/Azores"}
	dstZones := []string{"America/New_York", "Europe/Berlin", "America/Havana", "America/Santiago", "Australia/Lord_Howe", "Pacific/Chatham"}
	zones := []string{"UTC", "Asia/Shanghai", "Asia/Kathmandu", "America/New_York", "Europe/Berlin", "Australia/Lord_Howe"}
	var midnightGaps, dstCrossings, overnightMixed, reclassified int
	for seed := range seeds {
		r := rand.New(rand.NewPCG(uint64(4201+seed), uint64(8801+seed)))
		var loc *time.Location
		var end time.Time
		switch seed % 3 {
		case 0:
			var err error
			loc, err = time.LoadLocation(gapZones[(seed/3)%len(gapZones)])
			must(t, err)
			gap, ok := findMidnightGap(loc, 2025+seed%4)
			if !ok {
				t.Fatalf("seed %d: no midnight gap in %s", seed, loc)
			}
			end = time.Date(gap.Year(), gap.Month(), gap.Day(), 17+seed%5, 0, 0, 0, loc).AddDate(0, 0, 6)
		case 1:
			var err error
			loc, err = time.LoadLocation(dstZones[(seed/3)%len(dstZones)])
			must(t, err)
			change, ok := findOffsetChange(loc, 2025+seed%4)
			if !ok {
				t.Fatalf("seed %d: no offset change in %s", seed, loc)
			}
			end = time.Date(change.Year(), change.Month(), change.Day(), 15+seed%8, 0, 0, 0, loc).AddDate(0, 0, 3)
		default:
			var err error
			loc, err = time.LoadLocation(zones[seed%len(zones)])
			must(t, err)
			end = time.Date(2025+seed%4, time.Month(1+seed%12), 1+seed%28, 12+r.IntN(12), r.IntN(60), 0, 0, loc)
		}
		from, to, id, _ := windowAt(end, loc)
		if from.In(loc).Hour() == 1 {
			midnightGaps++
		}
		_, fromOffset := from.Zone()
		_, toOffset := to.Zone()
		if fromOffset != toOffset {
			dstCrossings++
		}
		var messages []wire.ActivityHour
		total := 0
		weekend := 0
		for day := range windowDays {
			date := civilDate(from).AddDate(0, 0, day)
			morning := 1 + r.IntN(4)
			messages = append(messages, wire.ActivityHour{Date: date.Format(time.DateOnly), Hour: 9, Count: morning})
			total += morning
			if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
				weekend += morning
			}
			if day < windowDays-1 {
				evening := 1 + r.IntN(4)
				messages = append(messages, wire.ActivityHour{Date: date.Format(time.DateOnly), Hour: 22, Count: evening})
				total += evening
				if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
					weekend += evening
				}
			}
		}
		inputs := facts{assistantOn: true, messages: messages}
		pages, sources := pagesOf("en", loc, from, to, inputs)
		rev := reviewData{ID: id, State: reviewStateReady, Version: 1, From: stamp(from, loc), To: stamp(to, loc), Title: "Week", UpdatedAt: stamp(to, loc), Pages: pages, Sources: sources}
		if _, ok := savedWindow(rev); !ok {
			t.Fatalf("seed %d %s: window %s..%s rejected", seed, loc, rev.From, rev.To)
		}
		point := extractPoint(rev)
		if point.state != "ready" || point.value(activeDays) != observed(7) || point.value(ownerMessages) != observed(total) ||
			point.value(weekendMessages) != observed(weekend) {
			t.Fatalf("seed %d %s: metrics state=%s active=%v messages=%v weekend=%v want %d/%d",
				seed, loc, point.state, point.value(activeDays), point.value(ownerMessages), point.value(weekendMessages), total, weekend)
		}
		if point.hours == nil {
			t.Fatalf("seed %d: no hourly grid", seed)
		}
		gridTotal := 0
		for day := range windowDays {
			for hour := range 24 {
				gridTotal += point.hours[day][hour]
			}
		}
		if gridTotal != total {
			t.Fatalf("seed %d: grid total %d, want %d", seed, gridTotal, total)
		}
		primary := localHours{start: 22, end: 6, weekdays: [7]bool{true, true, true, true, true, true, true}}
		alternate := localHours{start: 9, end: 18, weekdays: [7]bool{true, true, true, true, true, true, true}}
		classified := classifyWeek(point, hourOptions{primary: primary, alternate: &alternate})
		if classified.quality != measured || classified.total != total || classified.primary.inside+classified.primary.outside != total ||
			classified.alternate.inside+classified.alternate.outside != total ||
			classified.alternate.inside != classified.primary.inside-classified.leave+classified.enter {
			t.Fatalf("seed %d: classification %+v", seed, classified)
		}
		if classified.primary.inside > 0 && classified.primary.outside > 0 {
			overnightMixed++
		}
		if classified.enter > 0 && classified.leave > 0 {
			reclassified++
		}
		mondayOf, err := monday(id)
		must(t, err)
		if mondayOf.Weekday() != time.Monday || isoWeek(mondayOf) != id {
			t.Fatalf("seed %d: monday(%s) = %s", seed, id, mondayOf)
		}
		weeks, err := weeksEnding(id, 2+r.IntN(11))
		must(t, err)
		for i, week := range weeks {
			if !validWeek(week.String()) {
				t.Fatalf("seed %d: invalid week %s", seed, week)
			}
			if i > 0 {
				prior, err := monday(weeks[i-1])
				must(t, err)
				current, err := monday(week)
				must(t, err)
				if current.Sub(prior) != 7*24*time.Hour {
					t.Fatalf("seed %d: weeks not consecutive: %v", seed, weeks)
				}
			}
		}
	}
	if midnightGaps == 0 || dstCrossings == 0 || overnightMixed != seeds || reclassified != seeds {
		t.Fatalf("insufficient generated coverage: gaps=%d crossings=%d overnight=%d reclassified=%d", midnightGaps, dstCrossings, overnightMixed, reclassified)
	}
}
