package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func delayTestStop(t *testing.T, s *session, trip, title, start, end string) string {
	t.Helper()
	row := s.done("entity_write", rawArgs(t, map[string]any{
		"type": "plan", "title": title, "values": map[string]any{
			"trip": trip, "date": "2026-04-01", "start_time": start, "end_time": end, "note": "private address", "cost": 12.5,
		},
	}))
	return asStr(t, get(t, row, "id"))
}

func TestTripDelayAcrossHandlesAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, id := travelSession(t, dir)
	other := start(t, store.Open(dir))
	defer other.finish()
	train := delayTestStop(t, s, id, "Train", "08:00", "10:00")
	walk := delayTestStop(t, s, id, "Walk", "11:00", "12:00")
	ticket := delayTestStop(t, s, id, "Ticket", "13:30", "14:00")
	read := func() []byte {
		raw, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := read()
	fields := map[string]any{"trip_id": id, "plan_id": train, "delay_minutes": 45}
	fixed := s.done("trip_delay", rawArgs(t, fields))
	if get(t, fixed, "can_apply") != false || get(t, fixed, "first_new_or_worse_id") != walk {
		t.Fatal(fixed)
	}
	fields["flexible"] = []any{map[string]any{"plan_id": walk, "max_delay_minutes": 30}}
	preview := other.done("trip_delay", rawArgs(t, fields))
	data, err := json.Marshal(preview)
	if err != nil || !bytes.Equal(before, read()) || strings.Contains(string(data), "private address") ||
		get(t, preview, "can_apply") != true || get(t, preview, "delay_absorbed_at") != ticket ||
		get(t, preview, "connection_headroom", "fixed_minutes") != 25.0 ||
		get(t, preview, "connection_headroom", "flexible_minutes") != 55.0 ||
		get(t, preview, "effects", 1, "start_delay_minutes") != 20.0 {
		t.Fatal(preview, err)
	}
	fields["preview"] = get(t, preview, "preview")
	fields["revision"] = get(t, preview, "revision")
	fields["delay_minutes"] = 46
	other.failed("trip_delay_apply", rawArgs(t, fields))
	if !bytes.Equal(before, read()) {
		t.Fatal("tampered selection was applied")
	}
	fields["delay_minutes"] = 45
	result := s.done("trip_delay_apply", rawArgs(t, fields))
	if len(asList(t, get(t, result, "changed"))) != 2 || get(t, result, "revision") == fields["revision"] {
		t.Fatal(result)
	}
	stored := read()
	other.failed("trip_delay_apply", rawArgs(t, fields))
	if !bytes.Equal(stored, read()) || bytes.Equal(before, stored) {
		t.Fatal("duplicate write or missing result")
	}
	reopened := start(t, store.Open(dir))
	defer reopened.finish()
	report := reopened.done("trip_report", rawArgs(t, map[string]any{"trip_id": id}))
	if get(t, report, "plans", 0, "end_time") != "10:45" || get(t, report, "plans", 1, "start_time") != "11:20" ||
		get(t, report, "plans", 1, "end_time") != "12:20" || get(t, report, "plans", 2, "start_time") != "13:30" ||
		get(t, report, "totals", "short_connections") != 0.0 || get(t, report, "spending", "remaining") != "362.5" ||
		get(t, report, "revision") != get(t, result, "revision") {
		t.Fatal(report)
	}
}

func TestTripDelayRefusesUnreviewedOrAmbiguousArguments(t *testing.T) {
	s, id := travelSession(t, "")
	train := delayTestStop(t, s, id, "Train", "08:00", "10:00")
	walk := delayTestStop(t, s, id, "Walk", "11:00", "12:00")
	base := fmt.Sprintf(`"trip_id":%q,"plan_id":%q,"delay_minutes":10`, id, train)
	preview := s.done("trip_delay", "{"+base+"}")
	for _, extra := range []string{
		`"mode":"invalid"`, `"delay_minutes":20`, `"Delay_minutes":2`,
		`"mode":null`, `"start_time":"new"`, `"flexible":null`, `"flexible":[]`,
		fmt.Sprintf(`"flexible":[{"plan_id":%q,"max_delay_minutes":15,"max_delay_minutes":10}]`, walk),
		fmt.Sprintf(`"flexible":[{"plan_id":%q,"max_delay_minutes":1.0}]`, walk),
		fmt.Sprintf(`"flexible":[{"plan_id":%q,"max_delay_minutes":0}]`, walk),
		fmt.Sprintf(`"flexible":[{"plan_id":%q,"max_delay_minutes":2,"title":"edit"}]`, walk),
		fmt.Sprintf(`"flexible":[{"plan_id":%q,"max_delay_minutes":10}]`, train),
		`"preview":"other"`,
	} {
		s.failed("trip_delay", "{"+base+","+extra+"}")
	}
	s.failed("trip_delay_apply", "{"+base+"}")
	args := fmt.Sprintf(`{%s,"revision":%q,"preview":%q}`, base, get(t, preview, "revision"), get(t, preview, "preview"))
	s.failed("trip_delay_apply", strings.Replace(args, `"plan_id"`, `"plan_id":"other","plan_id"`, 1))
	s.failed("trip_delay_apply", strings.Replace(args, `"preview"`, `"values":{},"preview"`, 1))
	s.done("trip_delay_apply", args)
}
