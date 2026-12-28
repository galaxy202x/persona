package travel

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func meeting(uid, title string, sequence int, details string) string {
	return fmt.Sprintf("BEGIN:VEVENT\nUID:%s\nSUMMARY:%s\nSEQUENCE:%d\n%s\nEND:VEVENT", uid, title, sequence, details)
}

func invitation(events ...string) Import {
	return Import{Calendar: "Tickets", Locale: "en", Data: "BEGIN:VCALENDAR\nVERSION:2.0\n" + strings.Join(events, "\n") + "\nEND:VCALENDAR"}
}

const trainTimes = "DTSTART;TZID=Europe/London:20260307T123000\nDTEND;TZID=Europe/Paris:20260307T160000"

func previewFile(t *testing.T, f *fixture, in Import) Preview {
	t.Helper()
	before := snapshot(t, f)
	preview, err := f.open(t).PreviewImport(in)
	if err != nil {
		t.Fatal(err)
	}
	if before != snapshot(t, f) {
		t.Fatal("read-only preview changed the space")
	}
	if preview.Token == "" {
		t.Fatal("missing guard")
	}
	return preview
}

func importFile(t *testing.T, f *fixture, in Import, choices ...Selection) ImportResult {
	t.Helper()
	preview := previewFile(t, f, in)
	if choices == nil {
		for _, row := range preview.Rows {
			choices = append(choices, Selection{Row: row.Row, Decision: Accept})
		}
	}
	result, err := f.open(t).ApplyImport(f.b, fixed, in, preview.Token, choices)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.Check(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCalendarPreviewGuardsAndPartialSelection(t *testing.T) {
	f := makeTrip(t, "Europe/Paris")
	in := invitation(
		meeting("rail", "Train", 1, trainTimes+"\nDESCRIPTION:Never copy this\nATTACH:https://example.com/reservation"),
		meeting("walk", "Town walk", 1, "DTSTART:20260307T161500\nDURATION:PT1H"),
		meeting("series", "Daily market", 1, "DTSTART;VALUE=DATE:20260307\nRRULE:FREQ=DAILY"),
		meeting("canceled", "Old visit", 4, "STATUS:CANCELLED"),
	)
	before := snapshot(t, f)
	p := previewFile(t, f, in)
	if !p.InstallsFields || p.Counts[Add] != 2 || p.Counts[Skipped] != 2 || p.Impact.IfAllAccepted.Tight != 1 ||
		p.Rows[2].Reason != "recurring_event" || p.Rows[3].Reason != "unknown_cancellation" {
		t.Fatalf("preview %+v", p)
	}
	for _, choices := range [][]Selection{
		{}, {{1, Accept}, {1, Accept}}, {{1, Accept}, {3, Accept}}, {{1, UseCalendar}}, {{0, Accept}}, {{5, Accept}}, {{2, Decision("drop")}},
	} {
		if _, err := f.open(t).ApplyImport(f.b, fixed, in, p.Token, choices); !errors.Is(err, ErrSelection) {
			t.Fatalf("accepted %+v: %v", choices, err)
		}
		if snapshot(t, f) != before {
			t.Fatal("failure modified a record, ID counter or type")
		}
	}
	pick := []Selection{{1, Accept}}
	for _, change := range []func(*Import){
		func(v *Import) { v.Calendar = "Work" },
		func(v *Import) { v.Locale = "ja" },
		func(v *Import) { v.Data = strings.Replace(v.Data, "Train", "Flight", 1) },
		func(v *Import) { v.FloatingZone = "America/New_York" },
	} {
		changed := in
		change(&changed)
		if _, err := f.open(t).ApplyImport(f.b, fixed, changed, p.Token, pick); !errors.Is(err, ErrStale) {
			t.Fatal("changed request", err)
		}
	}
	tr := f.open(t)
	saved, err := tr.ApplyImport(f.b, fixed, in, p.Token, pick)
	if err != nil || saved.LeftOut != 3 || len(saved.Changed) != 1 || saved.Totals.Plans != 1 || saved.Totals.Tight != 0 {
		t.Fatal(saved, err)
	}
	if _, err := tr.ApplyImport(f.b, fixed, in, p.Token, pick); !errors.Is(err, ErrStale) {
		t.Fatal("replayed an approval", err)
	}
	for _, s := range []string{"Never copy this", "https://example.com/reservation", "UID:rail"} {
		if strings.Contains(snapshot(t, f), s) {
			t.Fatalf("stored unexpected data %q", s)
		}
	}
	again := previewFile(t, f, in)
	if again.InstallsFields || again.Rows[0].Kind != Unchanged || again.Rows[1].Kind != Add {
		t.Fatalf("duplicates %+v", again)
	}
}

func TestCalendarThreeWayMergesAndLocalChoices(t *testing.T) {
	for _, choice := range []Decision{UseCalendar, KeepLocal} {
		t.Run(string(choice), func(t *testing.T) {
			f := makeTrip(t, "Europe/Paris")
			original := invitation(meeting("rail", "Train", 1, trainTimes+"\nLOCATION:Station"))
			id := importFile(t, f, original).Changed[0].PlanID
			f.edit(t, id, map[string]any{"cost": 103.45, "note": "Seat by the window", "place": "My meeting point", "allow_overlap": true})
			renamed := invitation(meeting("rail", "Express", 2, trainTimes+"\nLOCATION:Station"))
			c := previewFile(t, f, renamed).Rows[0]
			if c.Kind != Update || c.Proposed.Title != "Express" || c.Proposed.Place != "My meeting point" || !c.Proposed.Transparent {
				t.Fatal(c)
			}
			importFile(t, f, renamed)
			changed := invitation(meeting("rail", "Fast express", 3, trainTimes+"\nLOCATION:New station"))
			p := previewFile(t, f, changed)
			c = p.Rows[0]
			if c.Kind != Conflict || len(c.Conflicts) != 1 || c.Conflicts[0] != "place" {
				t.Fatal(c)
			}
			if _, err := f.open(t).ApplyImport(f.b, fixed, changed, p.Token, []Selection{{1, Accept}}); !errors.Is(err, ErrSelection) {
				t.Fatal("conflict accepted silently")
			}
			res := importFile(t, f, changed, Selection{1, choice})
			if res.Changed[0].PlanID != id {
				t.Fatal("assigned a new ID")
			}
			_, e, err := f.b.Find(id)
			want := "New station"
			if choice == KeepLocal {
				want = "My meeting point"
			}
			if err != nil || e.Title != "Fast express" || text(e, "place") != want || !fromPlan(e).Transparent ||
				text(e, "note") != "Seat by the window" || decimal(e, "cost") != "103.45" {
				t.Fatal(e, err)
			}
			if p := previewFile(t, f, changed); p.Rows[0].Kind != Unchanged {
				t.Fatalf("repeated conflict %+v", p)
			}
			if p := previewFile(t, f, original); p.Rows[0].Kind != Stale {
				t.Fatal("accepted an older revision")
			}
		})
	}
}

func TestExplicitCancellationAndRecoveryPreserveThePlan(t *testing.T) {
	f := makeTrip(t, "UTC")
	original := invitation(meeting("rail", "Train", 1, trainTimes))
	id := importFile(t, f, original).Changed[0].PlanID
	f.edit(t, id, map[string]any{"cost": 49.90, "note": "Keep the receipt"})
	cancel := invitation("BEGIN:VEVENT\nUID:rail\nSEQUENCE:2\nSTATUS:CANCELLED\nEND:VEVENT")
	preview := previewFile(t, f, cancel)
	if c := preview.Rows[0]; c.Kind != Cancel || !c.WillCancel || c.Before.Title != "Train" {
		t.Fatal(c)
	}
	if got := importFile(t, f, cancel); !got.Changed[0].Canceled || got.Totals.Plans != 0 {
		t.Fatal(got)
	}
	after := f.open(t)
	if len(after.Report().Plans) != 0 || after.Report().Spending.Recorded != "0" {
		t.Fatal("canceled item still in itinerary")
	}
	if got := kernel.Open(f.sp).Value(after.record, "stops"); got != float64(0) {
		t.Fatalf("rollup %v", got)
	}
	if p := previewFile(t, f, cancel); p.Counts[Unchanged] != 1 {
		t.Fatal("repeated cancellation")
	}
	if p := previewFile(t, f, original); p.Counts[Stale] != 1 {
		t.Fatal("old booking revived cancellation")
	}
	list, err := after.CanceledBookings()
	if err != nil || len(list) != 1 || list[0].PlanID != id || list[0].Cost != "49.9" {
		t.Fatal(list, err)
	}
	f.edit(t, id, map[string]any{"note": "Revised after cancellation"})
	if _, err := f.open(t).RestoreBooking(fixed, id, list[0].RestoreToken); !errors.Is(err, ErrStale) {
		t.Fatal("stale restore", err)
	}
	list, err = f.open(t).CanceledBookings()
	if err != nil {
		t.Fatal(err)
	}
	counts, err := f.open(t).RestoreBooking(fixed, id, list[0].RestoreToken)
	if err != nil || counts.Plans != 1 {
		t.Fatal(counts, err)
	}
	if _, err := f.open(t).RestoreBooking(fixed, id, list[0].RestoreToken); !errors.Is(err, ErrRestore) {
		t.Fatal("second restoration")
	}
	_, e, _ := f.b.Find(id)
	if e.Values["cost"] != 49.9 || text(e, "note") != "Revised after cancellation" {
		t.Fatal("lost private fields")
	}
	if p := previewFile(t, f, cancel); p.Rows[0].Kind != Conflict {
		t.Fatal("silent recancellation")
	}
}

func TestCalendarScopedIdentityAndRevisionComparison(t *testing.T) {
	f := makeTrip(t, "UTC")
	first := meeting("shared", "Rail", 1, trainTimes+"\nLAST-MODIFIED:20260101T110000Z")
	in := invitation(first)
	id := importFile(t, f, in).Changed[0].PlanID
	another := in
	another.Calendar = "Different"
	if p := previewFile(t, f, another); p.Counts[Add] != 1 {
		t.Fatal(p)
	}
	for _, tt := range []struct {
		text string
		kind ChangeKind
	}{
		{strings.Replace(first, "110000", "120000", 1), Refresh},
		{strings.Replace(first, "110000", "100000", 1), Stale},
		{strings.Replace(first, "Rail", "Amended", 1), Conflict},
		{strings.Replace(strings.Replace(first, "110000", "120000", 1), "Rail", "Amended", 1), Update},
	} {
		if c := previewFile(t, f, invitation(tt.text)).Rows[0]; c.Kind != tt.kind {
			t.Errorf("%s: %v", tt.text, c)
		}
	}
	other := f.add(t, "trip", "Another trip", map[string]any{"start": "2026-03-07"})
	original := f.id
	f.id = other
	if err := f.open(t).Configure(fixed, Setup{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if next := importFile(t, f, in).Changed[0].PlanID; next == id {
		t.Fatal("overwrote another trip")
	}
	f.id = original
	if c := previewFile(t, f, in).Rows[0]; c.PlanID != id || c.Kind != Unchanged {
		t.Fatal(c)
	}
	dup := previewFile(t, f, invitation(first, first))
	if dup.Counts[Skipped] != 2 || dup.Rows[0].Reason != "duplicate_uid" {
		t.Fatal(dup)
	}
}

func TestCalendarRoundTripDateRangesAndRepeatedHour(t *testing.T) {
	f := makeTrip(t, "UTC")
	in := invitation(
		meeting("hotel", "Hotel", 1, "DTSTART;VALUE=DATE:20260307\nDTEND;VALUE=DATE:20260310"),
		meeting("day", "Day trip", 1, "DTSTART;VALUE=DATE:20260309"),
		meeting("fold", "Return", 1, "DTSTART;TZID=America/New_York:20261101T003000\nDURATION:PT2H"),
	)
	result := importFile(t, f, in)
	if result.Totals.DateOnly != 2 || result.Totals.InvalidTimes != 0 {
		t.Fatal(result)
	}
	plans := f.open(t).Report().Plans
	if plans[0].EndDate != "2026-03-09" || plans[2].EndClock != "01:30-05:00" || plans[2].Duration != 120 {
		t.Fatal(plans)
	}
	part, err := f.open(t).Calendar(fixed, 0, "")
	if err != nil || !strings.Contains(part.Text, "DTEND;VALUE=DATE:20260310\r\n") || part.Events != 3 {
		t.Fatal(part, err)
	}
	check := previewFile(t, f, Import{Calendar: "Copy", Data: part.Text})
	if check.Counts[Unchanged] != 3 {
		t.Fatalf("self export reimport %+v", check)
	}
	exported, _ := json.Marshal(check)
	if strings.Contains(string(exported), "@spaces.invalid") {
		t.Fatal("leaked UID")
	}
	f.edit(t, result.Changed[0].PlanID, map[string]any{"end_date": "2026-03-11"})
	if c := previewFile(t, f, Import{Calendar: "Copy", Data: part.Text}).Rows[0]; c.Reason != "edited_spaces_export" {
		t.Fatal(c)
	}
}

func TestCalendarImportRejectsBrokenLinksAndNewerUserDates(t *testing.T) {
	f := makeTrip(t, "UTC")
	in := invitation(meeting("rail", "Train", 1, trainTimes))
	id := importFile(t, f, in).Changed[0].PlanID
	changed := invitation(meeting("rail", "Rail", 2, trainTimes))
	preview := previewFile(t, f, changed)
	f.edit(t, id, map[string]any{"cost": 99})
	if _, err := f.open(t).ApplyImport(f.b, fixed, changed, preview.Token, []Selection{{1, Accept}}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	f.edit(t, id, map[string]any{calendarLink: "foreign"})
	before := snapshot(t, f)
	if _, err := f.open(t).PreviewImport(changed); !errors.Is(err, ErrBookingLink) {
		t.Fatal(err)
	}
	if before != snapshot(t, f) {
		t.Fatal("damaged link was overwritten")
	}
}

func TestLocalDateShiftAndCalendarRescheduleAreOneConflict(t *testing.T) {
	f := makeTrip(t, "UTC")
	id := importFile(t, f, invitation(meeting("rail", "Train", 1, trainTimes))).Changed[0].PlanID
	shifted, err := f.open(t).Preview("2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.open(t).Apply(fixed.Add(time.Hour), shifted.To, shifted.Token); err != nil {
		t.Fatal(err)
	}
	updated := invitation(meeting("rail", "Train", 2, "DTSTART:20260311T140000Z\nDURATION:PT3H"))
	c := previewFile(t, f, updated).Rows[0]
	if len(c.Conflicts) != 1 || c.Conflicts[0] != "time" {
		t.Fatal(c)
	}
	importFile(t, f, updated, Selection{1, KeepLocal})
	_, e, _ := f.b.Find(id)
	if text(e, "date") != "2026-03-10" || text(e, "start_zone") != "Europe/London" || text(e, "end_zone") != "Europe/Paris" {
		t.Fatal("mixed local and remote times")
	}
}

func TestCancellationWithUnusedLongLocationStillCancels(t *testing.T) {
	f := makeTrip(t, "UTC")
	importFile(t, f, invitation(meeting("rail", "Train", 1, trainTimes)))
	cancel := invitation("BEGIN:VEVENT\nUID:rail\nSEQUENCE:2\nSTATUS:CANCELLED\nLOCATION:" + strings.Repeat("x", 2001) + "\nEND:VEVENT")
	preview := previewFile(t, f, cancel)
	if len(preview.Rows) != 1 || preview.Rows[0].Kind != Cancel || preview.Rows[0].Reason != "" {
		t.Fatalf("cancellation preview %+v", preview.Rows)
	}
	result := importFile(t, f, cancel)
	if len(result.Changed) != 1 || !result.Changed[0].Canceled || result.Totals.Plans != 0 {
		t.Fatalf("cancellation result %+v", result)
	}
}
