package travel

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const travelDay = "2026-03-08"

func delayItinerary(t *testing.T) (*fixture, DelayRequest, string, string) {
	t.Helper()
	f := makeTrip(t, "Europe/Paris")
	train := addBlock(t, f, "Train", travelDay, "08:00", "10:00")
	stop := addBlock(t, f, "Walk", travelDay, "11:00", "12:00")
	fixedStop := addBlock(t, f, "Reserved entry", travelDay, "13:30", "14:00")
	f.add(t, "plan", "Stay", map[string]any{"date": travelDay, "start_time": "07:00", "end_time": "23:00", "allow_overlap": true})
	q := DelayRequest{PlanID: train, Minutes: 50, Flexible: []DelayLimit{{PlanID: stop, Minutes: 45}}}
	return f, q, stop, fixedStop
}

func mustDelay(t *testing.T, f *fixture, q DelayRequest) DelayReport {
	t.Helper()
	data, err := f.open(t).Delay(q)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDelayMovesOnlyTheAuthorizedWalkAndPreservesTheNextBooking(t *testing.T) {
	f, q, walk, reserved := delayItinerary(t)
	before := snapshot(t, f)
	r := mustDelay(t, f, q)
	if r.Mode != "arrival" || !r.CanApply || len(r.Preview) != 64 || len(r.Revision) != 64 || r.Moved != 2 || r.Parallel != 1 ||
		r.NewRisks != 0 || r.RecoveredAt != reserved || r.Headroom == nil || r.Headroom.Unchanged != 15 || r.Headroom.Flexible != 60 ||
		len(r.Effects) != 3 || snapshot(t, f) != before {
		t.Fatal(r)
	}
	source, second, third := r.Effects[0], r.Effects[1], r.Effects[2]
	if source.After.Start.Hour() != 8 || source.After.End.Format("15:04") != "10:50" ||
		second.ID != walk || second.Pushed != 35 || second.After.Start.Format("15:04") != "11:35" ||
		second.After.End.Format("15:04") != "12:35" || second.Transfer.Before != 60 || second.Transfer.After != 45 ||
		third.ID != reserved || third.Pushed != 0 || third.Transfer.After != 55 || third.Transfer.Spare != 10 {
		t.Fatal(r.Effects)
	}
}

func TestFixedTransferAndLimitedFlexibilityExposeTheFirstRisk(t *testing.T) {
	f, q, walk, reserved := delayItinerary(t)
	q.Minutes = 61
	r := mustDelay(t, f, q)
	if r.CanApply || r.Preview != "" || r.NewRisks != 1 || r.FirstRisk != walk ||
		r.Effects[1].Pushed != 45 || r.Effects[1].Transfer.Short != 1 || !r.Effects[2].Conditional ||
		r.RecoveredAt != "" || !slices.Contains(r.Blocks, "unresolved_connections") {
		t.Fatal(r)
	}
	q.Minutes = 60
	edge := mustDelay(t, f, q)
	if !edge.CanApply || edge.NewRisks != 0 || edge.Effects[2].Transfer.After != 45 ||
		edge.Effects[1].Transfer.After != 45 || edge.RecoveredAt != reserved {
		t.Fatal(edge)
	}
	q.Flexible = nil
	locked := mustDelay(t, f, q)
	if locked.CanApply || locked.FirstRisk != walk || locked.Effects[1].Transfer.Short != 45 ||
		locked.Effects[1].Pushed != 0 || locked.Headroom.Flexible != 15 || locked.Moved != 1 {
		t.Fatal(locked)
	}
}

func TestDelayModesAndProjectedTransferAcrossDateLine(t *testing.T) {
	f := makeTrip(t, "Asia/Tokyo")
	// The second departure has an earlier local date, but is later in
	// absolute time. Its own zone must determine both proposed clocks.
	train := addBlock(t, f, "Morning", travelDay, "08:00", "09:00")
	stop := f.add(t, "plan", "Next", map[string]any{
		"date": "2026-03-07", "start_time": "17:00", "end_time": "18:00", "start_zone": "America/Los_Angeles",
	})
	q := DelayRequest{PlanID: train, Minutes: 30, Mode: "whole", Flexible: []DelayLimit{{stop, 30}}}
	r := mustDelay(t, f, q)
	if !r.CanApply || r.Effects[0].After.Start.Format("15:04") != "08:30" ||
		r.Effects[0].After.End.Sub(r.Effects[0].After.Start) != time.Hour ||
		r.Effects[1].Transfer.Before != 60 || r.Effects[1].Pushed != 15 ||
		r.Effects[1].After.Start.Format(time.RFC3339) != "2026-03-07T17:15:00-08:00" {
		t.Fatal(r)
	}
	q.Mode = "arrival"
	later := mustDelay(t, f, q)
	if later.Preview == r.Preview || later.Effects[0].After.End.Sub(later.Effects[0].After.Start) != 90*time.Minute {
		t.Fatal(later)
	}
}

func TestDelayPreservesExistingPressureAndTracksLatestFinish(t *testing.T) {
	f := makeTrip(t, "UTC")
	outer := addBlock(t, f, "Long event", travelDay, "08:00", "13:00")
	inner := addBlock(t, f, "Inside", travelDay, "09:00", "10:00")
	target := addBlock(t, f, "Next", travelDay, "13:20", "14:00")
	inside := mustDelay(t, f, DelayRequest{PlanID: inner, Minutes: 30})
	if inside.CanApply || inside.Existing != 2 || inside.NewRisks != 0 || len(inside.Effects) != 1 || inside.Headroom != nil {
		t.Fatal(inside)
	}
	later := mustDelay(t, f, DelayRequest{PlanID: outer, Minutes: 30, Flexible: []DelayLimit{{target, 60}}})
	if later.CanApply || later.FirstRisk != inner || later.Effects[2].Transfer.AfterID != outer ||
		later.Effects[2].Transfer.OriginalShort != 25 || later.Effects[2].Pushed != 30 || later.Effects[2].Transfer.Short != 25 ||
		later.Effects[2].Transfer.Worse || !later.Effects[2].Conditional {
		t.Fatal(later)
	}
}

func TestDelayRequiresRealStopsAndCompleteTimeEvidenceBeforeSaving(t *testing.T) {
	f, q, walk, _ := delayItinerary(t)
	undated := f.add(t, "plan", "Later", map[string]any{})
	dayOnly := f.add(t, "plan", "No time", map[string]any{"date": travelDay})
	earlier := addBlock(t, f, "Early", travelDay, "06:00", "07:00")
	r := mustDelay(t, f, q)
	if r.Incomplete != 2 || r.Parallel != 1 || r.Headroom != nil || r.CanApply || !slices.Contains(r.Blocks, "unknown_times") {
		t.Fatal(r)
	}
	for _, bad := range []DelayRequest{
		{PlanID: dayOnly, Minutes: 10}, {PlanID: undated, Minutes: 10}, {PlanID: "missing", Minutes: 1},
		{PlanID: q.PlanID, Minutes: 0}, {PlanID: q.PlanID, Minutes: MaxDelayMinutes + 1},
		{PlanID: q.PlanID, Mode: "both", Minutes: 3}, {PlanID: q.PlanID, Minutes: 2, Flexible: []DelayLimit{{walk, 1}, {walk, 2}}},
		{PlanID: q.PlanID, Minutes: 2, Flexible: []DelayLimit{{q.PlanID, 1}}},
		{PlanID: q.PlanID, Minutes: 2, Flexible: []DelayLimit{{earlier, 1}}},
		{PlanID: q.PlanID, Minutes: 2, Flexible: []DelayLimit{{walk, 0}}},
	} {
		if _, err := f.open(t).Delay(bad); !errors.Is(err, ErrDelay) {
			t.Fatal(bad, err)
		}
	}
	plain := makeTrip(t, "")
	if _, err := plain.open(t).Delay(q); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
}

func TestDelayWritesOnlyTheReviewedManualClocks(t *testing.T) {
	f, q, walk, reserved := delayItinerary(t)
	bag := f.add(t, "pack", "Passport", map[string]any{"packed": true})
	f.edit(t, walk, map[string]any{"place": "Square", "note": "private reservation", "cost": 12.25})
	original := f.open(t)
	before := original.Report()
	r := mustDelay(t, f, q)
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "private reservation") || strings.Contains(string(raw), "Square") ||
		strings.Contains(string(raw), "Passport") {
		t.Fatal("private field escaped", err)
	}
	receipt, err := original.ApplyDelay(f.b, fixed.Add(2*time.Hour), q, r.Revision, r.Preview)
	if err != nil || receipt.Revision == r.Revision || len(receipt.Changed) != 2 || receipt.Changed[0].ID != q.PlanID ||
		receipt.Changed[1].ID != walk {
		t.Fatal(receipt, err)
	}
	after := f.open(t).Report()
	if !reflect.DeepEqual(before.Spending, after.Spending) || !reflect.DeepEqual(before.Bags, after.Bags) ||
		before.Start != after.Start || before.End != after.End || after.Totals.Tight != 0 || after.Totals.Overlaps != 0 {
		t.Fatal(before, after)
	}
	for _, id := range []string{walk, q.PlanID, reserved, bag} {
		_, saved, err := f.b.Find(id)
		if err != nil {
			t.Fatal(err)
		}
		switch id {
		case walk:
			if text(saved, "start_time") != "11:35" || text(saved, "end_time") != "12:35" || text(saved, "note") != "private reservation" ||
				text(saved, "place") != "Square" || saved.Values["cost"] != 12.25 {
				t.Fatal(saved)
			}
		case q.PlanID:
			if text(saved, "start_time") != "08:00" || text(saved, "end_time") != "10:50" || text(saved, "end_date") != "" {
				t.Fatal(saved)
			}
		case reserved, bag:
			if !saved.Updated.Equal(fixed) {
				t.Fatal("unrelated timestamp changed", saved)
			}
		}
	}
	stable := snapshot(t, f)
	if _, err := original.ApplyDelay(f.b, fixed, q, r.Revision, r.Preview); !errors.Is(err, ErrStale) || snapshot(t, f) != stable {
		t.Fatal("retained handle applied a second time", err)
	}
}

func TestDelayedArrivalKeepsTheCorrectRepeatedHour(t *testing.T) {
	f := makeTrip(t, "America/New_York")
	f.edit(t, f.id, map[string]any{"start": "2026-10-31", "end": "2026-11-02"})
	id := addBlock(t, f, "Bus", "2026-11-01", "00:45", "01:15-04:00")
	q := DelayRequest{PlanID: id, Minutes: 60}
	r := mustDelay(t, f, q)
	if !r.CanApply || r.Effects[0].After.End.Format(time.RFC3339) != "2026-11-01T01:15:00-05:00" {
		t.Fatal(r)
	}
	if _, err := f.open(t).ApplyDelay(f.b, fixed, q, r.Revision, r.Preview); err != nil {
		t.Fatal(err)
	}
	p := f.open(t).Report().Plans[0]
	if p.EndClock != "01:15-05:00" || p.Duration != 90 || p.TimeProblem != "" {
		t.Fatal(p)
	}
}
