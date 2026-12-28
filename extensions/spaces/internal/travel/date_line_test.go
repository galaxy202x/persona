package travel

import (
	"testing"
	"time"
)

func TestCrossDateLinePlansUseTripZoneDates(t *testing.T) {
	t.Run("westbound arrival on the previous local date", func(t *testing.T) {
		f := makeTrip(t, "Asia/Tokyo")
		f.edit(t, f.id, map[string]any{"start": "2026-03-09", "end": "2026-03-15"})
		west := f.add(t, "plan", "Westbound", map[string]any{
			"date": "2026-03-09", "start_time": "01:00", "start_zone": "Asia/Tokyo",
			"end_date": "2026-03-08", "end_time": "19:00", "end_zone": "America/Los_Angeles",
		})
		r := f.open(t).Report()
		if len(r.Plans) != 1 || !r.Plans[0].Timed() || r.Plans[0].Duration != 600 || r.Plans[0].Outside ||
			r.Totals.Outside != 0 || r.Plans[0].NeedsReview() {
			t.Fatalf("westbound plan %+v totals %+v", r.Plans, r.Totals)
		}
		q := DelayRequest{PlanID: west, Minutes: 30}
		trip := f.open(t)
		out, err := trip.Delay(q)
		if err != nil || !out.CanApply || out.Outside != 0 || len(out.Effects) != 1 || out.Effects[0].Outside {
			t.Fatalf("delay report %+v err %v", out, err)
		}
		if _, err := trip.ApplyDelay(f.b, fixed, q, out.Revision, out.Preview); err != nil {
			t.Fatal(err)
		}
		saved := f.open(t).Report().Plans[0]
		if saved.Outside || saved.TimeProblem != "" || saved.End.Format(time.RFC3339) != "2026-03-08T19:30:00-07:00" ||
			saved.Start.Format(time.RFC3339) != "2026-03-09T01:00:00+09:00" {
			t.Fatalf("saved plan %+v", saved)
		}
	})
	t.Run("eastbound departure on the previous local date", func(t *testing.T) {
		f := makeTrip(t, "Asia/Tokyo")
		f.edit(t, f.id, map[string]any{"start": "2026-03-09", "end": "2026-03-15"})
		f.add(t, "plan", "Eastbound", map[string]any{
			"date": "2026-03-08", "start_time": "10:00", "start_zone": "America/Los_Angeles",
			"end_date": "2026-03-09", "end_time": "14:00", "end_zone": "Asia/Tokyo",
		})
		r := f.open(t).Report()
		if len(r.Plans) != 1 || !r.Plans[0].Timed() || r.Plans[0].Duration != 720 || r.Plans[0].Outside || r.Totals.Outside != 0 {
			t.Fatalf("eastbound plan %+v totals %+v", r.Plans, r.Totals)
		}
	})
	t.Run("arrival after the trip ends in the trip zone", func(t *testing.T) {
		f := makeTrip(t, "Asia/Tokyo")
		f.edit(t, f.id, map[string]any{"start": "2026-03-09", "end": "2026-03-15"})
		f.add(t, "plan", "Late", map[string]any{
			"date": "2026-03-15", "start_time": "22:00", "end_date": "2026-03-16", "end_time": "01:00",
		})
		r := f.open(t).Report()
		if len(r.Plans) != 1 || !r.Plans[0].Outside || r.Totals.Outside != 1 {
			t.Fatalf("late plan %+v totals %+v", r.Plans, r.Totals)
		}
	})
}
