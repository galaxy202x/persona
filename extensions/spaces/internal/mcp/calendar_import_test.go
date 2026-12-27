package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func rawArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func icsBookings(n int) string {
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\nVERSION:2.0\n")
	for i := range n {
		fmt.Fprintf(&b, "BEGIN:VEVENT\nUID:event-%d\nSUMMARY:Event %d\nSEQUENCE:1\nDTSTART;VALUE=DATE:20260401\nEND:VEVENT\n", i, i)
	}
	b.WriteString("END:VCALENDAR\n")
	return b.String()
}

func TestCalendarImportToolsPageAndRecover(t *testing.T) {
	s, id := travelSession(t, "")
	rows := map[string]any{"trip_id": id, "calendar": "Main", "icalendar": icsBookings(pageSize + 1)}
	first := s.done("trip_import_preview", rawArgs(t, rows))
	if get(t, first, "counts", "add") != float64(pageSize+1) || len(asList(t, get(t, first, "rows"))) != pageSize {
		t.Fatal("wrong count")
	}
	rows["offset"] = get(t, first, "next_offset")
	s.failed("trip_import_preview", rawArgs(t, rows))
	rows["preview"] = get(t, first, "preview")
	final := s.done("trip_import_preview", rawArgs(t, rows))
	if get(t, final, "rows", 0, "row") != float64(pageSize+1) {
		t.Fatal("lost source row number")
	}
	delete(rows, "offset")
	rows["selections"] = []any{map[string]any{"row": 1, "decision": "accept", "title": "Injected"}}
	s.failed("trip_import_apply", rawArgs(t, rows))
	rows["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	saved := s.done("trip_import_apply", rawArgs(t, rows))
	if get(t, saved, "left_out") != float64(pageSize) {
		t.Fatal(saved)
	}
	s.failed("trip_import_apply", rawArgs(t, rows))
	delete(rows, "preview")
	delete(rows, "selections")
	rows["icalendar"] = strings.Replace(icsBookings(1), "SEQUENCE:1", "SEQUENCE:2\nSTATUS:CANCELLED", 1)
	cancel := s.done("trip_import_preview", rawArgs(t, rows))
	rows["preview"] = get(t, cancel, "preview")
	rows["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	s.done("trip_import_apply", rawArgs(t, rows))
	q := fmt.Sprintf(`{"trip_id":%q}`, id)
	list := s.done("trip_canceled", q)
	if get(t, list, "count") != 1.0 {
		t.Fatal(list)
	}
	plan := get(t, list, "bookings", 0, "plan_id")
	restore := rawArgs(t, map[string]any{"trip_id": id, "plan_id": plan, "restore_preview": get(t, list, "bookings", 0, "restore_preview")})
	if v := s.done("trip_restore_booking", restore); get(t, v, "restored_plan") != plan {
		t.Fatal(v)
	}
	s.failed("trip_restore_booking", restore)
	if got := s.done("trip_report", q); get(t, got, "totals", "plans") != 1.0 {
		t.Fatal(got)
	}
}

func TestImportedBookingsKeepOneOwnerWhenCopiedOrMoved(t *testing.T) {
	s, id := travelSession(t, "")
	args := map[string]any{"trip_id": id, "calendar": "Main", "icalendar": icsBookings(1)}
	p := s.done("trip_import_preview", rawArgs(t, args))
	args["preview"] = get(t, p, "preview")
	args["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	plan := asStr(t, get(t, s.done("trip_import_apply", rawArgs(t, args)), "changed", 0, "plan_id"))
	delete(args, "preview")
	delete(args, "selections")
	read := func(id string) map[string]any {
		row := s.done("query", rawArgs(t, map[string]any{"id": id}))
		raw := rawArgs(t, map[string]any{"row": row})
		if strings.Contains(raw, "spaces-booking-v1/") || strings.Contains(raw, "booking_link") {
			t.Fatal("exposed import bookkeeping")
		}
		return asMap(t, get(t, row, "entities", 0, "values"))
	}
	if v := read(plan); v["booking_calendar"] != "Main" {
		t.Fatal(v)
	}
	s.failed("entity_write", rawArgs(t, map[string]any{"id": plan, "values": map[string]any{"booking_link": "replace"}}))
	copy := s.done("entity_derive", rawArgs(t, map[string]any{"id": plan, "type": "plan", "title": "Another plan"}))
	v := asMap(t, get(t, copy, "entity", "values"))
	if _, ok := v["booking_calendar"]; ok {
		t.Fatal("copy stole booking")
	}
	if k := get(t, s.done("trip_import_preview", rawArgs(t, args)), "rows", 0, "kind"); k != "unchanged" {
		t.Fatal(k)
	}
	second := get(t, s.done("entity_write", `{"type":"trip","title":"Other trip"}`), "id")
	s.done("entity_write", rawArgs(t, map[string]any{"id": plan, "values": map[string]any{"trip": second}}))
	if _, ok := read(plan)["booking_calendar"]; ok {
		t.Fatal("moved record retained source")
	}
	if k := get(t, s.done("trip_import_preview", rawArgs(t, args)), "rows", 0, "kind"); k != "add" {
		t.Fatal(k)
	}
}

func TestConcurrentCalendarImportsOnSeparateHandles(t *testing.T) {
	dir := t.TempDir()
	s, id := travelSession(t, dir)
	args := map[string]any{"trip_id": id, "calendar": "Inbox", "icalendar": icsBookings(1)}
	preview := s.done("trip_import_preview", rawArgs(t, args))
	args["preview"] = get(t, preview, "preview")
	args["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	data := json.RawMessage(rawArgs(t, args))
	tool, ok := find("trip_import_apply")
	if !ok || tool.Read {
		t.Fatal("no write confirmation")
	}
	start := sync.WaitGroup{}
	start.Add(1)
	errors := make(chan error, 2)
	for range 2 {
		go func() {
			writer := server{st: store.Open(dir), now: clock()}
			start.Wait()
			_, err := writer.run(tool, data)
			errors <- err
		}()
	}
	start.Done()
	a, b := <-errors, <-errors
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one commit, got %v, %v", a, b)
	}
	trip := s.done("trip_report", rawArgs(t, map[string]any{"trip_id": id}))
	if get(t, trip, "totals", "plans") != 1.0 {
		t.Fatal(trip)
	}
}
