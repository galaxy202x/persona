package travel

import (
	"cmp"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// delayProbeTrip builds an in-memory trip from civil times so the delay
// planner is exercised through Report resolution without storage overhead.
func delayProbeTrip(t *testing.T, rng *rand.Rand, zone, day string, buffer int) (*Trip, string) {
	t.Helper()
	z := zones{}
	startDay, _ := civil(day)
	tripStart := startDay.AddDate(0, 0, -1).Format(time.DateOnly)
	tripEnd := startDay.AddDate(0, 0, 2).Format(time.DateOnly)
	if rng.IntN(4) == 0 {
		tripEnd = startDay.Format(time.DateOnly)
	}
	record := &kernel.Entity{
		ID: "trip", Type: "trip", Title: "Probe",
		Values: map[string]any{
			"show_itinerary": true, "start": tripStart, "end": tripEnd,
			"trip_zone": zone, "connection_min": float64(buffer),
		},
	}
	clocks := []string{"00:30", "01:30", "02:30", "03:30", "08:00", "09:00", "10:30", "12:00", "14:00", "18:00", "22:00", "23:00"}
	var plans []*kernel.Entity
	n := 2 + rng.IntN(5)
	for i := 0; i < n; i++ {
		var startAt time.Time
		var startClock string
		for tries := 0; tries < 12; tries++ {
			clock := clocks[rng.IntN(len(clocks))]
			at, problem := z.instant(day, clock, zone)
			if problem == "" {
				startAt, startClock = at, clock
				break
			}
		}
		if startClock == "" {
			continue
		}
		dur := time.Duration(15*(1+rng.IntN(10))) * time.Minute
		endAt := startAt.Add(dur)
		endClock := endAt.Format("15:04")
		if _, problem := z.instant(endAt.Format(time.DateOnly), endClock, zone); problem != "" {
			endClock = endAt.Format("15:04-07:00")
		}
		values := map[string]any{
			"date": day, "start_time": startClock, "end_time": endClock,
		}
		if endAt.Format(time.DateOnly) != day {
			values["end_date"] = endAt.Format(time.DateOnly)
		}
		if rng.IntN(6) == 0 && i > 0 {
			values["allow_overlap"] = true
		}
		plans = append(plans, &kernel.Entity{
			ID: "p" + string(rune('a'+i)), Type: "plan", Title: "Stop " + string(rune('A'+i)),
			Values: values, Created: fixed, Updated: fixed,
		})
	}
	if rng.IntN(5) == 0 {
		values := map[string]any{}
		if rng.IntN(2) == 0 {
			values["date"] = day
		}
		if rng.IntN(3) == 0 {
			values["allow_overlap"] = true
		}
		plans = append(plans, &kernel.Entity{
			ID: "pu", Type: "plan", Title: "Unresolved", Values: values, Created: fixed, Updated: fixed,
		})
	}
	trip := &Trip{
		space:  &kernel.Space{ID: "s1", Types: []*kernel.Type{}, Entities: []*kernel.Entity{record}},
		record: record, plans: plans, types: map[string]*kernel.Type{}, extended: true,
	}
	return trip, day
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDelayPlannerMatchesIndependentProjection(t *testing.T) {
	coverage := map[string]int{}
	seeds := []uint64{3, 11, 29, 53, 101, 257, 509, 1021, 2053, 4099, 8209, 16411}
	days := []struct{ zone, day string }{
		{"UTC", "2026-03-08"},
		{"America/New_York", "2026-03-08"},
		{"America/New_York", "2026-11-01"},
		{"Europe/Paris", "2026-03-29"},
		{"Europe/Paris", "2026-10-25"},
		{"Asia/Tokyo", "2026-03-08"},
		{"Australia/Lord_Howe", "2026-04-05"},
		{"Australia/Lord_Howe", "2026-10-04"},
	}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed+17))
		for iter := 0; iter < 30; iter++ {
			pick := days[rng.IntN(len(days))]
			buffer := 15 * rng.IntN(5)
			trip, _ := delayProbeTrip(t, rng, pick.zone, pick.day, buffer)
			r := trip.Report()
			tripStart, tripEnd := text(trip.record, "start"), text(trip.record, "end")
			tripLoc, err := time.LoadLocation(pick.zone)
			if err != nil {
				t.Fatal(err)
			}
			outsideLocal := func(day string) bool { return day < tripStart || day > tripEnd }
			outsideAt := func(at time.Time) bool { return outsideLocal(at.In(tripLoc).Format(time.DateOnly)) }
			outsideInterval := func(start, end time.Time) bool {
				return outsideLocal(start.Format(time.DateOnly)) && outsideAt(start) ||
					outsideLocal(end.Format(time.DateOnly)) && outsideAt(end)
			}
			var stops []*Plan
			for i := range r.Plans {
				p := &r.Plans[i]
				if p.Timed() && !p.AllowOverlap {
					stops = append(stops, p)
				}
			}
			slices.SortFunc(stops, func(a, b *Plan) int {
				return cmp.Or(a.Start.Compare(b.Start), b.End.Compare(a.End), strings.Compare(a.ID, b.ID))
			})
			if len(stops) == 0 {
				continue
			}
			source := rng.IntN(len(stops))
			q := DelayRequest{PlanID: stops[source].ID, Mode: []string{"arrival", "whole"}[rng.IntN(2)], Minutes: 1 + rng.IntN(180)}
			limits := map[string]int{}
			for i := source + 1; i < len(stops); i++ {
				if rng.IntN(2) == 0 {
					limit := 1 + rng.IntN(120)
					q.Flexible = append(q.Flexible, DelayLimit{PlanID: stops[i].ID, Minutes: limit})
					limits[stops[i].ID] = limit
				}
			}
			got, err := trip.Delay(q)
			if err != nil {
				t.Fatalf("seed %d iter %d: %v", seed, iter, err)
			}
			// Independent greedy simulation from the documented rules.
			n := len(stops)
			projStart := make([]time.Time, n)
			projEnd := make([]time.Time, n)
			pushes := make([]int, n)
			for i, p := range stops {
				projStart[i], projEnd[i] = p.Start, p.End
			}
			if q.Mode == "whole" {
				projStart[source] = projStart[source].Add(time.Duration(q.Minutes) * time.Minute)
				pushes[source] = q.Minutes
			}
			projEnd[source] = projEnd[source].Add(time.Duration(q.Minutes) * time.Minute)
			var origTail, projTail time.Time
			for i := 0; i < n; i++ {
				if i > source {
					if lim := limits[stops[i].ID]; lim > 0 {
						before := int64(stops[i].Start.Sub(origTail) / time.Minute)
						now := int64(stops[i].Start.Sub(projTail) / time.Minute)
						required := min(int64(buffer), before) - now
						push := int(min(int64(lim), max(0, required)))
						pushes[i] = push
						projStart[i] = stops[i].Start.Add(time.Duration(push) * time.Minute)
						projEnd[i] = stops[i].End.Add(time.Duration(push) * time.Minute)
					}
				}
				if origTail.IsZero() || stops[i].End.After(origTail) {
					origTail = stops[i].End
				}
				if projTail.IsZero() || projEnd[i].After(projTail) {
					projTail = projEnd[i]
				}
			}
			unknown, parallel, expTripOutside := 0, 0, 0
			for _, p := range r.Plans {
				if p.AllowOverlap {
					parallel++
				} else if !p.Timed() {
					unknown++
				}
				switch {
				case p.Timed():
					if outsideInterval(p.Start, p.End) {
						expTripOutside++
					}
				case p.Date != "":
					if outsideLocal(p.Date) || p.EndDate != "" && outsideLocal(p.EndDate) {
						expTripOutside++
					}
				}
			}
			var existing int
			var latestEnd time.Time
			for i, p := range stops {
				if i > 0 {
					seconds := p.Start.Unix() - latestEnd.Unix()
					if seconds < 0 || seconds < int64(buffer)*60 {
						existing++
					}
				}
				if i == 0 || p.End.After(latestEnd) {
					latestEnd = p.End
				}
			}
			if r.Totals.Overlaps+r.Totals.Tight != existing || r.Totals.Outside != expTripOutside {
				t.Fatalf("seed %d iter %d report totals %+v want existing=%d outside=%d", seed, iter, r.Totals, existing, expTripOutside)
			}
			var expEffects []DelayEffect
			expNewRisks, expMoved, expOutside, expFirstRisk, expRecovered := 0, 0, 0, "", ""
			var pOrigID, pProjID string
			var pOrigEnd, pProjEnd time.Time
			for i := 0; i < n; i++ {
				if i < source {
					if pOrigEnd.IsZero() || stops[i].End.After(pOrigEnd) {
						pOrigID, pOrigEnd = stops[i].ID, stops[i].End
					}
					if pProjEnd.IsZero() || stops[i].End.After(pProjEnd) {
						pProjID, pProjEnd = stops[i].ID, stops[i].End
					}
					continue
				}
				eff := DelayEffect{ID: stops[i].ID, Title: stops[i].Title, StartZone: stops[i].StartZone, EndZone: stops[i].EndZone,
					Before: DelayInterval{stops[i].Start, stops[i].End}, After: DelayInterval{projStart[i], projEnd[i]},
					Limit: limits[stops[i].ID], Conditional: expNewRisks > 0}
				if i == source {
					eff.Late = q.Minutes
					if q.Mode == "whole" {
						eff.Pushed = q.Minutes
					}
				} else {
					eff.Pushed = pushes[i]
					eff.Late = pushes[i]
				}
				if pOrigID != "" {
					before := int64(stops[i].Start.Sub(pOrigEnd) / time.Minute)
					after := int64(projStart[i].Sub(pProjEnd) / time.Minute)
					buf := int64(buffer)
					short := max(0, buf-after)
					origShort := max(0, buf-before)
					eff.Transfer = &DelayTransfer{BeforeID: pOrigID, AfterID: pProjID, Before: before, After: after,
						OriginalShort: origShort, Short: short, Spare: max(0, after-buf), Worse: short > origShort}
					if eff.Transfer.Worse {
						expNewRisks++
						if expFirstRisk == "" {
							expFirstRisk = stops[i].ID
						}
					}
				}
				eff.Outside = outsideInterval(projStart[i], projEnd[i])
				if eff.Late > 0 {
					expMoved++
				}
				if eff.Outside {
					expOutside++
				}
				expEffects = append(expEffects, eff)
				if pOrigEnd.IsZero() || stops[i].End.After(pOrigEnd) {
					pOrigID, pOrigEnd = stops[i].ID, stops[i].End
				}
				if pProjEnd.IsZero() || projEnd[i].After(pProjEnd) {
					pProjID, pProjEnd = stops[i].ID, projEnd[i]
				}
				if pOrigEnd.Equal(pProjEnd) {
					if expNewRisks == 0 && existing == 0 && unknown == 0 {
						expRecovered = stops[i].ID
					}
					break
				}
			}
			expBlocks := []string{}
			if unknown > 0 {
				expBlocks = append(expBlocks, "unknown_times")
			}
			if existing > 0 {
				expBlocks = append(expBlocks, "existing_connections")
			}
			if expNewRisks > 0 {
				expBlocks = append(expBlocks, "unresolved_connections")
			}
			if expTripOutside > 0 || expOutside > 0 {
				expBlocks = append(expBlocks, "outside_trip")
			}
			if got.TripID != r.ID || got.Mode != q.Mode || got.Minutes != q.Minutes || got.Buffer != buffer ||
				got.Parallel != parallel || got.Incomplete != unknown || got.Existing != existing || got.NewRisks != expNewRisks ||
				got.FirstRisk != expFirstRisk || got.RecoveredAt != expRecovered || got.Moved != expMoved || got.Outside != expOutside ||
				!slices.Equal(got.Blocks, expBlocks) || string(mustJSONBytes(t, got.Effects)) != string(mustJSONBytes(t, expEffects)) {
				t.Fatalf("seed %d iter %d mismatch\n got %+v\nwant effects %+v blocks %v risks %d moved %d outside %d recovered %q",
					seed, iter, got, expEffects, expBlocks, expNewRisks, expMoved, expOutside, expRecovered)
			}
			// Headroom oracle.
			var expHead *DelayHeadroom
			if source+1 < n && unknown == 0 && existing == 0 {
				var spare int64
				for i := source + 1; i < n; i++ {
					gap := (stops[i].Start.Unix() - stops[i-1].End.Unix()) / 60
					spare += gap - int64(buffer)
					bound := spare + int64(limits[stops[i].ID])
					if i == source+1 {
						expHead = &DelayHeadroom{Unchanged: spare}
					}
					if expHead.LimitID == "" || bound < expHead.Flexible {
						expHead.Flexible, expHead.LimitID = bound, stops[i].ID
					}
				}
			}
			if (expHead == nil) != (got.Headroom == nil) || expHead != nil && *expHead != *got.Headroom {
				t.Fatalf("seed %d iter %d headroom got %+v want %+v", seed, iter, got.Headroom, expHead)
			}
			canApply := len(expBlocks) == 0
			if got.CanApply != canApply || (canApply != (got.Preview != "")) || (canApply != (len(got.Preview) == 64)) {
				t.Fatalf("seed %d iter %d can_apply=%v preview=%q blocks=%v", seed, iter, got.CanApply, got.Preview, got.Blocks)
			}
			coverage["scenarios"]++
			coverage["effects"] += len(got.Effects)
			if canApply {
				coverage["can_apply"]++
			}
			if expNewRisks > 0 {
				coverage["new_risks"]++
			}
			if existing > 0 {
				coverage["existing_connections"]++
			}
			if unknown > 0 {
				coverage["unknown_times"]++
			}
			if expRecovered != "" {
				coverage["recovered"]++
			}
			if got.Headroom != nil {
				coverage["headroom"]++
			}
			if q.Mode == "whole" {
				coverage["whole"]++
			} else {
				coverage["arrival"]++
			}
			for _, e := range got.Effects {
				if e.Pushed > 0 && e.ID != q.PlanID {
					coverage["flexible_moved"]++
				}
				if e.Outside {
					coverage["outside"]++
				}
			}
		}
	}
	for _, key := range []string{"scenarios", "effects", "can_apply", "new_risks", "existing_connections", "unknown_times", "recovered", "headroom", "whole", "arrival", "flexible_moved", "outside"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage: %v", coverage)
		}
	}
	if coverage["scenarios"] < 200 {
		t.Fatalf("too few scenarios: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}

func TestDelayApplyModelRoundTripsAndRejectsReplay(t *testing.T) {
	coverage := map[string]int{}
	for seed := uint64(0); seed < 12; seed++ {
		rng := rand.New(rand.NewPCG(9001, seed+1))
		zone := []string{"UTC", "America/New_York", "Europe/Paris", "Australia/Lord_Howe"}[int(seed)%4]
		day := "2026-03-08"
		if zone == "America/New_York" {
			day = []string{"2026-03-08", "2026-11-01"}[int(seed/4)%2]
		} else if zone == "Europe/Paris" {
			day = []string{"2026-03-29", "2026-10-25"}[int(seed/4)%2]
		} else if zone == "Australia/Lord_Howe" {
			day = []string{"2026-04-05", "2026-10-04"}[int(seed/4)%2]
		}
		for iter := 0; iter < 4; iter++ {
			f := makeTrip(t, zone)
			dayTime, _ := civil(day)
			f.edit(t, f.id, map[string]any{"start": dayTime.AddDate(0, 0, -1).Format(time.DateOnly), "end": dayTime.AddDate(0, 0, 2).Format(time.DateOnly)})
			source := addBlock(t, f, "Source", day, "08:00", "09:00")
			flexible := addBlock(t, f, "Flexible", day, "10:00", "11:00")
			reserved := addBlock(t, f, "Fixed", day, "14:00", "15:00")
			bag := f.add(t, "pack", "Passport", map[string]any{"packed": true})
			delay := 1 + rng.IntN(180)
			limit := 1 + rng.IntN(180)
			if iter%2 == 1 {
				delay = 200 + rng.IntN(120)
				limit = 10 + rng.IntN(30)
			}
			q := DelayRequest{PlanID: source, Mode: []string{"arrival", "whole"}[rng.IntN(2)], Minutes: delay,
				Flexible: []DelayLimit{{PlanID: flexible, Minutes: limit}}}
			trip := f.open(t)
			out, err := trip.Delay(q)
			if err != nil {
				t.Fatal(seed, iter, err)
			}
			before := snapshot(t, f)
			if !out.CanApply {
				if _, err := trip.ApplyDelay(f.b, fixed.Add(time.Duration(seed+1)*time.Hour), q, out.Revision, out.Preview); err == nil || snapshot(t, f) != before {
					t.Fatalf("seed %d iter %d blocked delay applied: %v", seed, iter, err)
				}
				coverage["blocked"]++
				continue
			}
			now := fixed.Add(time.Duration(seed+1)*time.Hour + time.Duration(iter)*time.Minute)
			receipt, err := trip.ApplyDelay(f.b, now, q, out.Revision, out.Preview)
			if err != nil {
				t.Fatal(seed, iter, err)
			}
			if len(receipt.Changed) == 0 || receipt.Revision == out.Revision {
				t.Fatal(seed, iter, receipt)
			}
			after := snapshot(t, f)
			if _, err := f.open(t).ApplyDelay(f.b, now, q, out.Revision, out.Preview); !errors.Is(err, ErrStale) || snapshot(t, f) != after {
				t.Fatalf("seed %d iter %d replay applied: %v", seed, iter, err)
			}
			// Simulate a storage round trip and verify the saved clocks equal the proposed instants.
			var reloaded kernel.Base
			if err := json.Unmarshal([]byte(after), &reloaded); err != nil {
				t.Fatal(err)
			}
			if err := reloaded.Check(); err != nil {
				t.Fatal(err)
			}
			f.b, f.sp = &reloaded, reloaded.Spaces[0]
			report := f.open(t).Report()
			byID := map[string]Plan{}
			for _, p := range report.Plans {
				byID[p.ID] = p
			}
			for _, eff := range out.Effects {
				if eff.Late == 0 {
					continue
				}
				p, ok := byID[eff.ID]
				if !ok || !p.Timed() || !p.Start.Equal(eff.After.Start) || !p.End.Equal(eff.After.End) {
					t.Fatalf("seed %d iter %d effect %s not saved: %+v", seed, iter, eff.ID, p)
				}
			}
			if report.Totals.Tight != 0 || report.Totals.Overlaps != 0 {
				t.Fatalf("seed %d iter %d saved conflicts %+v", seed, iter, report.Totals)
			}
			var priorEnd time.Time
			for _, p := range report.Plans {
				if !p.Timed() || p.AllowOverlap {
					continue
				}
				if !priorEnd.IsZero() && p.Start.Unix()-priorEnd.Unix() < int64(report.Buffer)*60 {
					t.Fatalf("seed %d iter %d saved gap under buffer: %+v", seed, iter, report.Plans)
				}
				if priorEnd.IsZero() || p.End.After(priorEnd) {
					priorEnd = p.End
				}
			}
			_, savedBag, err := f.b.Find(bag)
			if err != nil || savedBag.Values["packed"] != true {
				t.Fatal(seed, iter, err)
			}
			// A fresh preview cannot reuse the old guard once the trip changed.
			if _, err := f.open(t).Delay(q); err != nil {
				t.Fatal(err)
			}
			coverage["applied"]++
			if q.Mode == "whole" {
				coverage["whole_applied"]++
			} else {
				coverage["arrival_applied"]++
			}
			if out.RecoveredAt == reserved {
				coverage["recovered_fixed"]++
			}
			if out.RecoveredAt != "" {
				coverage["recovered"]++
			}
			if out.Headroom != nil {
				coverage["headroom"]++
			}
		}
	}
	for _, key := range []string{"applied", "blocked", "whole_applied", "arrival_applied", "recovered", "recovered_fixed", "headroom"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage: %v", coverage)
		}
	}
	t.Logf("coverage %v", coverage)
}

// Enumerate every permitted combination of pushes for a small four-stop
// itinerary and compare feasibility with the greedy projection.
func TestDelayGreedyMatchesFeasibleRetimings(t *testing.T) {
	start := fixed
	checked := 0
	for a := 0; a <= 2; a++ {
		for b := 0; b <= 2; b++ {
			for c := 0; c <= 2; c++ {
				for x := 0; x <= 2; x++ {
					for y := 0; y <= 2; y++ {
						for z := 0; z <= 2; z++ {
							p1 := &Plan{ID: "p1", Start: start, End: start.Add(time.Hour)}
							p2 := &Plan{ID: "p2", Start: p1.End.Add(time.Duration(5+a) * time.Minute)}
							p2.End = p2.Start.Add(time.Hour)
							p3 := &Plan{ID: "p3", Start: p2.End.Add(time.Duration(5+b) * time.Minute)}
							p3.End = p3.Start.Add(time.Hour)
							p4 := &Plan{ID: "p4", Start: p3.End.Add(time.Duration(5+c) * time.Minute)}
							p4.End = p4.Start.Add(time.Hour)
							seq := delaySequence{
								report: Report{Summary: Summary{Buffer: 5, Start: "2026-01-01", End: "2026-01-01"}},
								stops:  []*Plan{p1, p2, p3, p4}, source: 0,
								limits: map[string]int{"p2": x, "p3": y, "p4": z}, linked: map[string]bool{},
							}
							for late := 1; late <= 10; late++ {
								feasible := false
								for d2 := 0; d2 <= x && !feasible; d2++ {
									for d3 := 0; d3 <= y && !feasible; d3++ {
										for d4 := 0; d4 <= z; d4++ {
											if a+d2 >= late && b+d3 >= d2 && c+d4 >= d3 {
												feasible = true
												break
											}
										}
									}
								}
								got, err := seq.project(DelayRequest{PlanID: "p1", Mode: "arrival", Minutes: late})
								if err != nil || (got.NewRisks == 0) != feasible {
									t.Fatalf("a=%d b=%d c=%d limits=%d/%d/%d late=%d: got %+v err %v feasible %v",
										a, b, c, x, y, z, late, got, err, feasible)
								}
								checked++
							}
						}
					}
				}
			}
		}
	}
	if checked != 3*3*3*3*3*3*10 {
		t.Fatalf("checked %d", checked)
	}
}
