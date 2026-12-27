package summarywriter_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// matchStart is when the recordings of these tests start; they last ten minutes.
var matchStart = time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)

func seedUnmatched(t *testing.T, st *fakeStore, kind string, mutate func(map[string]any)) {
	t.Helper()
	seedMeeting(t, st, testRecID, func(m map[string]any) {
		m["kind"], m["duration"], m["match_version"], m["title"] = kind, 600.0, 1, ""
		m["ended_at"] = matchStart.Add(10 * time.Minute).Format(time.RFC3339Nano)
		if mutate != nil {
			mutate(m)
		}
	})
}

func entry(kind, id string, at, lasts time.Duration) kbport.CalendarEntry {
	e := kbport.CalendarEntry{Kind: "events", ID: matwire.MeetingRefID(id), Title: "Title " + id, At: matchStart.Add(at)}
	if kind == "meetings" {
		e.Kind = "meetings"
	}
	if lasts > 0 {
		e.EndAt = e.At.Add(lasts)
	}
	return e
}

func matchedTo(st *fakeStore, field string) string {
	ref, _ := st.meta(kbdoc.DomainID(testRecID))[field].(map[string]any)
	id, _ := ref["id"].(string)
	return id
}

func TestMinutesMatchTheCalendar(t *testing.T) {
	m := time.Minute
	for _, tc := range []struct {
		name              string
		calendar          []kbport.CalendarEntry
		meeting, imported string
	}{
		{"nothing there", nil, "", ""},
		{"nothing overlaps", []kbport.CalendarEntry{entry("events", "before", -60*m, 60*m), entry("events", "after", 10*m, 30*m), entry("meetings", "early", -16*m, 0)}, "", ""},
		{"one event", []kbport.CalendarEntry{entry("events", "e", -30*m, 35*m)}, "e", ""},
		{"one imported meeting", []kbport.CalendarEntry{entry("meetings", "m", -15*m, 0)}, "m", "m"},
		{"an event before a closer meeting", []kbport.CalendarEntry{entry("meetings", "m", 0, 0), entry("events", "e", 9*m, 0)}, "e", "m"},
		{"the longest overlap", []kbport.CalendarEntry{entry("events", "ends", -30*m, 32*m), entry("events", "covers", -20*m, 60*m)}, "covers", ""},
		{"the closest start of equal overlaps", []kbport.CalendarEntry{entry("events", "day", -300*m, 600*m), entry("events", "slot", 0, 30*m)}, "slot", ""},
		{"no title", []kbport.CalendarEntry{{Kind: "events", ID: "blank", Title: " ", At: matchStart}}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, model := newFakeStore(), newFakeModel()
			model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
			seedUnmatched(t, st, "note", nil)
			st.calendar = tc.calendar
			svc := newTestService(t, st, model, nil)
			for range 2 {
				if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
					t.Fatal(err)
				}
			}
			if got, imported := matchedTo(st, "meeting"), matchedTo(st, "imported_meeting"); got != tc.meeting || imported != tc.imported {
				t.Fatalf("matched %q and %q, want %q and %q", got, imported, tc.meeting, tc.imported)
			}
			want := 0
			if tc.meeting != "" {
				want = 1
			}
			if got := len(model.Calls()); got != want {
				t.Fatalf("%d model calls, want %d", got, want)
			}
			if st.calendarReads != 1 { // fixedNow is weeks after the recording: one round settles it
				t.Fatalf("the calendar was read %d times, want once", st.calendarReads)
			}
		})
	}
}

// A calendar that can't be read holds nothing up, and is asked for no longer than an entry is waited for. What an
// earlier revision was matched to stays.
func TestMinutesWithoutACalendar(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	seedUnmatched(t, st, "meeting", func(m map[string]any) {
		m["revision"], m["matched_rev"] = 2, 1
		m["meeting"] = map[string]any{"kind": "events", "id": "earlier", "name": "Sync"}
	})
	st.calendar, st.calendarErr = []kbport.CalendarEntry{entry("events", "e", 0, 0)}, errors.New("no calendar")
	now := matchStart.Add(69 * time.Minute)
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }))
	round := func() {
		t.Helper()
		if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
	}
	round()
	if meta := st.meta(kbdoc.DomainID(testRecID)); meta["minutes_state"] != "ready" || meta["matched_rev"] != 1.0 {
		t.Fatalf("minutes %v, matched_rev %v; want them ready and the match still open", meta["minutes_state"], meta["matched_rev"])
	}
	now = matchStart.Add(70 * time.Minute)
	round()
	reads := st.calendarReads
	now = matchStart.Add(25 * time.Hour)
	round()
	if meta := st.meta(kbdoc.DomainID(testRecID)); meta["matched_rev"] != 2.0 || matchedTo(st, "meeting") != "earlier" || st.calendarReads != reads {
		t.Fatalf("matched_rev %v to %q, %d reads after %d", meta["matched_rev"], matchedTo(st, "meeting"), st.calendarReads, reads)
	}
	if len(model.Calls()) != 1 {
		t.Fatalf("%d model calls, want 1", len(model.Calls()))
	}
}

// Recordings that are not matched: the ones an earlier version stored, open and trimmed ones, and a day's.
func TestRecordingsLeftOutOfTheMatch(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"stored by an earlier version": func(m map[string]any) { delete(m, "match_version") },
		"still recording":              func(m map[string]any) { m["complete"] = false },
		"trimmed":                      func(m map[string]any) { m["trimmed_at"] = fixedNow.Format(time.RFC3339Nano) },
		"all day":                      func(m map[string]any) { m["kind"], m["day"] = "day", "2026-11-10" },
	} {
		st, model := newFakeStore(), newFakeModel()
		seedUnmatched(t, st, "note", change)
		st.calendar = []kbport.CalendarEntry{entry("events", "e", 0, 30*time.Minute)}
		commits := st.commitCount
		if _, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		if st.calendarReads != 0 || st.commitCount != commits || len(model.Calls()) != 0 {
			t.Errorf("%s: %d calendar reads, %d saves, %d model calls; want none", name, st.calendarReads, st.commitCount-commits, len(model.Calls()))
		}
	}
}
