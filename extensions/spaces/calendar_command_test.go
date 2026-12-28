package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/ical"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

const fileText = `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:boat
SEQUENCE:3
SUMMARY:Night ferry
DTSTART:20270320T233000Z
DURATION:PT2H
END:VEVENT
END:VCALENDAR
`

func setupCalendarCLI(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	var tripID string
	err := store.Open(dir).Update(func(b *kernel.Base, now time.Time) error {
		sp, err := templates.Apply(b, "travel", "Weekend", false, now)
		if err != nil {
			return err
		}
		title := "Coast"
		e, err := sp.PutEntity(b, kernel.EntityInput{Type: "trip", Title: &title}, now)
		if err != nil {
			return err
		}
		tripID = e.ID
		trip, err := travel.Open(sp, e.ID)
		if err != nil {
			return err
		}
		return trip.Configure(now, travel.Setup{Enabled: true})
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir, tripID
}

func invokeCalendar(t *testing.T, dir, id, action, body string, result any, options ...string) {
	t.Helper()
	args := append([]string{"calendar", action, "--data", dir, "--trip", id}, options...)
	var out bytes.Buffer
	handled, err := dispatch(args, strings.NewReader(body), &out)
	if !handled || err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	if err := json.Unmarshal(out.Bytes(), result); err != nil {
		t.Fatal(err)
	}
}

func TestCalendarCLIApplyCancelAndRestore(t *testing.T) {
	dir, id := setupCalendarCLI(t)
	file := filepath.Join(dir, "spaces.json")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var preview travel.Preview
	invokeCalendar(t, dir, id, "preview", fileText, &preview, "--calendar", "Tickets")
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("preview wrote data", err)
	}
	if len(preview.Rows) != 1 || preview.Rows[0].Proposed.Time.EndDate != "2027-03-21" {
		t.Fatal(preview)
	}
	var applied travel.ImportResult
	invokeCalendar(t, dir, id, "apply", fileText, &applied, "--calendar", "Tickets", "--preview", preview.Token, "--select", "1")
	if applied.Totals.Plans != 1 || applied.Changed[0].Canceled {
		t.Fatal(applied)
	}
	plan := applied.Changed[0].PlanID
	cancel := strings.Replace(fileText, "SEQUENCE:3", "SEQUENCE:4\nSTATUS:CANCELLED", 1)
	invokeCalendar(t, dir, id, "preview", cancel, &preview, "--calendar", "Tickets")
	if preview.Rows[0].Kind != travel.Cancel {
		t.Fatal(preview)
	}
	invokeCalendar(t, dir, id, "apply", cancel, &applied, "--calendar", "Tickets", "--preview", preview.Token, "--select", "1")
	if applied.Totals.Plans != 0 || !applied.Changed[0].Canceled {
		t.Fatal(applied)
	}
	var list []travel.CanceledBooking
	invokeCalendar(t, dir, id, "canceled", "", &list)
	if len(list) != 1 || list[0].PlanID != plan {
		t.Fatal(list)
	}
	var totals travel.Totals
	invokeCalendar(t, dir, id, "restore", "", &totals, "--plan", plan, "--preview", list[0].RestoreToken)
	if totals.Plans != 1 {
		t.Fatal(totals)
	}
}

func TestCalendarCLIRefusesMissingAndInapplicableFlags(t *testing.T) {
	for _, args := range [][]string{
		{"import"}, {"preview", "--trip", "x", "--select", "1"}, {"preview", "--trip", "x", "unexpected"},
		{"apply", "--trip", "x", "--select", "1"}, {"canceled", "--trip", "x", "--preview", "stray"},
		{"restore", "--trip", "x", "--preview", "token"}, {"restore", "--trip", "x", "--plan", "p"},
	} {
		if _, err := parseCalendarCommand(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, arg := range []string{"", "0", "-1", "1,", "101", "all"} {
		if _, err := (calendarCommand{accept: arg}).selected(); !errors.Is(err, travel.ErrSelection) {
			t.Errorf("accepted %q", arg)
		}
	}
	if err := runCalendar([]string{"preview", "--trip", "x", "--calendar", "Inbox"}, strings.NewReader(strings.Repeat(" ", ical.MaxBytes+1)), io.Discard); !errors.Is(err, ical.ErrSize) {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runCalendar([]string{"help"}, nil, &buf); err != nil || !strings.Contains(buf.String(), "calendar restore") {
		t.Fatal(err)
	}
}

type failingOutput struct{}

func (failingOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCalendarCLILostReceiptCannotDuplicateAReservation(t *testing.T) {
	dir, id := setupCalendarCLI(t)
	var preview travel.Preview
	invokeCalendar(t, dir, id, "preview", fileText, &preview, "--calendar", "Tickets")
	args := []string{"apply", "--data", dir, "--trip", id, "--calendar", "Tickets", "--select", "1", "--preview", preview.Token}
	if err := runCalendar(args, strings.NewReader(fileText), failingOutput{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := runCalendar(args, strings.NewReader(fileText), io.Discard); !errors.Is(err, travel.ErrStale) {
		t.Fatal(err)
	}
	var fresh travel.Preview
	invokeCalendar(t, dir, id, "preview", fileText, &fresh, "--calendar", "Tickets")
	if fresh.Impact.Before.Plans != 1 || fresh.Counts[travel.Unchanged] != 1 {
		t.Fatal(fresh)
	}
}

func TestCalendarCLIRefusesRepeatedFlags(t *testing.T) {
	for _, args := range [][]string{
		{"preview", "--trip", "x", "--calendar", "a", "--calendar", "b"},
		{"preview", "--trip", "x", "--calendar=a", "--calendar=b"},
		{"preview", "--trip", "x", "--trip", "y", "--calendar", "a"},
		{"apply", "--trip", "x", "--calendar", "a", "--preview", "p", "--select", "1", "--select", "2"},
		{"apply", "--trip", "x", "--calendar", "a", "--preview", "p", "--select=1", "--select=2"},
		{"restore", "--trip", "x", "--plan", "p", "--preview", "t", "--preview", "u"},
	} {
		if _, err := parseCalendarCommand(args); err == nil {
			t.Errorf("accepted repeated flag: %v", args)
		}
	}
	if c, err := parseCalendarCommand([]string{"apply", "--trip", "x", "--calendar=a", "--preview=p", "--select=1,2"}); err != nil || c.input.Calendar != "a" || c.token != "p" {
		t.Fatalf("valid flags refused: %+v %v", c, err)
	}
}
