package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func TestImportedPlanKeepsCalendarMetadataOutOfItsEditor(t *testing.T) {
	a, source := travelStore(t, 0)
	ready := enableTravel(t, a, source)
	var planID string
	in := travel.Import{Calendar: "Bookings", Locale: "ja", Data: `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:weekend
SUMMARY:Weekend pass
DTSTART;VALUE=DATE:20270508
DTEND;VALUE=DATE:20270511
END:VEVENT
END:VCALENDAR
`}
	if err := a.st.Update(func(b *kernel.Base, at time.Time) error {
		trip, err := travel.Open(b.Spaces[0], source.E)
		if err != nil {
			return err
		}
		preview, err := trip.PreviewImport(in)
		if err != nil {
			return err
		}
		result, err := trip.ApplyImport(b, at, in, preview.Token, []travel.Selection{{Row: 1, Decision: travel.Accept}})
		if err != nil {
			return err
		}
		planID = result.Changed[0].PlanID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 6, 18} {
			days := tripView(t, a, ready, version, lang)
			body := viewText(days)
			if !strings.Contains(body, "Weekend pass") || !strings.Contains(body, "2027-05-08 – 2027-05-10") {
				t.Fatalf("missing inclusive date range on %s %d", lang, version)
			}
			edit := tripView(t, a, state{S: source.S, E: planID, F: "edit"}, version, lang)
			raw, err := json.Marshal(edit)
			if err != nil {
				t.Fatal(err)
			}
			for _, unexpected := range []string{"spaces-booking-v1/", "p_booking_link", "p_booking_calendar", "p_booking_canceled_for", "UID:weekend"} {
				if strings.Contains(string(raw), unexpected) {
					t.Fatalf("unexpected internal field %q", unexpected)
				}
			}
			if !strings.Contains(string(raw), "Bookings") {
				t.Fatal("source missing")
			}
		}
	}
	edit := state{S: source.S, E: planID, F: "edit"}
	response := act(t, a, edit, "update", map[string]string{"p_cost": "85", "p_note": "Saved", "p_booking_link": "bad"})
	if response.Toast == "" {
		t.Fatal("missing feedback")
	}
	if err := a.st.View(func(b *kernel.Base) error {
		trip, err := travel.Open(b.Spaces[0], source.E)
		if err != nil {
			return err
		}
		next, err := trip.PreviewImport(in)
		if err != nil {
			return err
		}
		if next.Counts[travel.Unchanged] != 1 {
			t.Fatal("lost the source revision")
		}
		_, item, err := b.Find(planID)
		if err != nil {
			return err
		}
		if item.Values["note"] != "Saved" || item.Values["cost"] != float64(85) {
			t.Fatal("lost manual edits")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
