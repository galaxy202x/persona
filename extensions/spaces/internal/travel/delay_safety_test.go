package travel

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestDelayAcrossSpringGapAndMidnight(t *testing.T) {
	for _, tc := range []struct{ day, start, end, expectedDay, expectedEnd string }{
		{travelDay, "01:00", "01:30", travelDay, "03:30"},
		{travelDay, "22:00", "23:45", "2026-03-09", "00:45"},
	} {
		f := makeTrip(t, "America/New_York")
		source := addBlock(t, f, "Arrival", tc.day, tc.start, tc.end)
		q := DelayRequest{PlanID: source, Minutes: 60}
		r := mustDelay(t, f, q)
		if !r.CanApply || r.Headroom != nil {
			t.Fatal(r)
		}
		if _, err := f.open(t).ApplyDelay(f.b, fixed, q, r.Revision, r.Preview); err != nil {
			t.Fatal(err)
		}
		p := f.open(t).Report().Plans[0]
		if p.EndDate != tc.expectedDay || p.EndClock != tc.expectedEnd || p.StartClock != tc.start ||
			p.End.Sub(r.Effects[0].Before.End) != time.Hour {
			t.Fatal(p)
		}
	}
}

func TestDelayCannotChangeImportedPlansOrMoveTheTripBoundary(t *testing.T) {
	f := makeTrip(t, "Europe/Paris")
	importFile(t, f, invitation(meeting("train", "Linked train", 1, trainTimes)))
	id := f.open(t).Report().Plans[0].ID
	q := DelayRequest{PlanID: id, Minutes: 45}
	before := snapshot(t, f)
	r := mustDelay(t, f, q)
	if r.CanApply || r.Preview != "" || r.LinkedChanges != 1 || !r.Effects[0].Linked ||
		!slices.Contains(r.Blocks, "linked_booking") {
		t.Fatal(r)
	}
	if _, err := f.open(t).ApplyDelay(f.b, fixed, q, r.Revision, "pretend"); !errors.Is(err, ErrDelayApply) || before != snapshot(t, f) {
		t.Fatal(err)
	}
	manual := addBlock(t, f, "Late", "2026-03-10", "21:00", "23:45")
	q.PlanID = manual
	over := mustDelay(t, f, q)
	if over.CanApply || over.Outside != 1 || !slices.Contains(over.Blocks, "outside_trip") || over.Effects[0].After.End.Day() != 11 {
		t.Fatal(over)
	}
}

func TestOnlyChangedCalendarLinksBlockAProposedEdit(t *testing.T) {
	f := makeTrip(t, "Europe/London")
	first := addBlock(t, f, "Breakfast", "2026-03-07", "10:00", "11:00")
	importFile(t, f, invitation(meeting("train", "Linked train", 1, trainTimes)))
	var booking Plan
	for _, row := range f.open(t).Report().Plans {
		if row.ID != first {
			booking = row
		}
	}
	_, e, err := f.b.Find(booking.ID)
	if err != nil {
		t.Fatal(err)
	}
	link := text(e, calendarLink)
	q := DelayRequest{PlanID: first, Minutes: 60, Flexible: []DelayLimit{{booking.ID, 60}}}
	r := mustDelay(t, f, q)
	if r.CanApply || !r.Effects[1].Linked || r.Effects[1].Pushed != 15 || r.LinkedChanges != 1 {
		t.Fatal(r)
	}
	q.Minutes = 20
	ok := mustDelay(t, f, q)
	if !ok.CanApply || ok.LinkedChanges != 0 || ok.Effects[1].Pushed != 0 || ok.RecoveredAt != booking.ID {
		t.Fatal(ok)
	}
	if _, err := f.open(t).ApplyDelay(f.b, fixed.Add(time.Hour), q, ok.Revision, ok.Preview); err != nil {
		t.Fatal(err)
	}
	_, saved, err := f.b.Find(booking.ID)
	if err != nil || link == "" || text(saved, calendarLink) != link || text(saved, "start_time") != booking.StartClock {
		t.Fatal(err)
	}
}

func TestDelayReviewPinsBoundsInputsAndCurrentSpace(t *testing.T) {
	for _, kind := range []string{"mode", "minutes", "limit", "removed_limit", "preview", "revision", "new_stop", "note", "trip_end", "other_trip"} {
		t.Run(kind, func(t *testing.T) {
			f, q, walk, _ := delayItinerary(t)
			original := f.open(t)
			out := mustDelay(t, f, q)
			switch kind {
			case "mode":
				q.Mode = "whole"
			case "minutes":
				q.Minutes--
			case "limit":
				q.Flexible[0].Minutes--
			case "removed_limit":
				q.Flexible = nil
			case "preview":
				out.Preview = ""
			case "revision":
				out.Revision = "wrong"
			case "new_stop":
				addBlock(t, f, "Another", travelDay, "16:00", "17:00")
			case "note":
				f.edit(t, walk, map[string]any{"note": "modified"})
			case "trip_end":
				f.edit(t, f.id, map[string]any{"end": "2026-03-09"})
			case "other_trip":
				q.PlanID = f.add(t, "trip", "Other", map[string]any{})
			}
			before := snapshot(t, f)
			if _, err := original.ApplyDelay(f.b, fixed, q, out.Revision, out.Preview); err == nil || before != snapshot(t, f) {
				t.Fatal("changed the trip", err)
			}
		})
	}
}

// An independent minute enumeration checks the maximum feasible delay
// and the selected shifts for small two-transfer itineraries.
func TestDelayHeadroomAgainstEverySmallRetiming(t *testing.T) {
	start := fixed
	for a := 0; a <= 3; a++ {
		for b := 0; b <= 3; b++ {
			for x := 0; x <= 3; x++ {
				for y := 0; y <= 3; y++ {
					first := &Plan{ID: "first", Start: start, End: start.Add(time.Hour)}
					second := &Plan{ID: "second", Start: first.End.Add(time.Duration(5+a) * time.Minute)}
					second.End = second.Start.Add(time.Hour)
					third := &Plan{ID: "third", Start: second.End.Add(time.Duration(5+b) * time.Minute)}
					third.End = third.Start.Add(time.Hour)
					seq := delaySequence{
						report: Report{Summary: Summary{Buffer: 5, Start: "2026-01-01", End: "2026-01-01"}},
						stops:  []*Plan{first, second, third}, limits: map[string]int{"second": x, "third": y},
					}
					best := 0
					for late := 1; late <= 10; late++ {
						valid := false
						for dx := 0; dx <= x; dx++ {
							for dy := 0; dy <= y; dy++ {
								if a+dx >= late && b+dy >= dx {
									valid = true
								}
							}
						}
						if valid {
							best = late
						}
						r, err := seq.project(DelayRequest{PlanID: "first", Mode: "arrival", Minutes: late})
						if err != nil || (r.NewRisks == 0) != valid {
							t.Fatal(a, b, x, y, late, r, err)
						}
					}
					if got := seq.headroom(); got.Flexible != int64(best) || got.Unchanged != int64(a) {
						t.Fatal(a, b, x, y, best, got)
					}
				}
			}
		}
	}
}
