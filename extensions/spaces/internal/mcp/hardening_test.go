package mcp

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestHardeningServeRejectsOversizedLine(t *testing.T) {
	// Stream > 8 MiB without a newline; Serve must fail promptly instead of buffering unboundedly.
	big := io.LimitReader(strings.NewReader(strings.Repeat("x", (9<<20))), 9<<20)
	var out bytes.Buffer
	err := Serve(context.Background(), big, &out, store.Open(""), time.Now)
	if err == nil {
		t.Fatalf("expected Serve to reject oversized (>8 MiB) JSON-RPC line")
	}
}

func TestHardeningQueryHidesInternalTravelFields(t *testing.T) {
	s, tripID := travelSession(t, t.TempDir())

	// Import a calendar booking so booking_link and booking_calendar are populated.
	imp := map[string]any{"trip_id": tripID, "calendar": "OwnerCal", "icalendar": icsBookings(1)}
	prev := s.done("trip_import_preview", rawArgs(t, imp))
	imp["preview"] = get(t, prev, "preview")
	imp["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	applied := s.done("trip_import_apply", rawArgs(t, imp))
	planID := asStr(t, get(t, applied, "changed", 0, "plan_id"))
	s.done("entity_write", rawArgs(t, map[string]any{"id": planID, "values": map[string]any{"cost": 40}}))

	// Configure private shared costs (visible_in_costs defaults to false), assign expense, and record a repayment.
	setup := previewSplit(t, s, tripID, map[string]any{
		"setup": map[string]any{"names": []string{"Secret Alice", "Secret Bob"}, "places": 2},
	})
	s.done("trip_split_apply", rawArgs(t, setup))
	assign := previewSplit(t, s, tripID, map[string]any{
		"assignments": []map[string]any{{"plan_id": planID, "payer": 1, "method": "equal"}},
	})
	s.done("trip_split_apply", rawArgs(t, assign))
	repay := previewSplit(t, s, tripID, map[string]any{
		"repayment": map[string]any{"from": 2, "to": 1, "amount": "5.00"},
	})
	s.done("trip_split_apply", rawArgs(t, repay))

	// Group, where, and sort on internal bookkeeping fields must be refused so raw payloads never leak.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"group trip_split_group", map[string]any{"type": "trip", "group": "trip_split_group"}},
		{"group trip_repayments", map[string]any{"type": "trip", "group": "trip_repayments"}},
		{"group trip_cost_share", map[string]any{"type": "plan", "group": "trip_cost_share"}},
		{"group booking_link", map[string]any{"type": "plan", "group": "booking_link"}},
		{"where trip_split_group", map[string]any{"type": "trip", "where": []map[string]any{{"field": "trip_split_group", "op": "has", "value": "Secret Alice"}}}},
		{"where trip_repayments", map[string]any{"type": "trip", "where": []map[string]any{{"field": "trip_repayments", "op": "empty", "value": false}}}},
		{"where trip_cost_share", map[string]any{"type": "plan", "where": []map[string]any{{"field": "trip_cost_share", "op": "has", "value": "spaces-cost-v1/"}}}},
		{"where booking_link", map[string]any{"type": "plan", "where": []map[string]any{{"field": "booking_link", "op": "has", "value": "spaces-booking-v1/"}}}},
		{"sort trip_split_group", map[string]any{"type": "trip", "sort": []map[string]any{{"by": "trip_split_group"}}}},
		{"sort trip_repayments", map[string]any{"type": "trip", "sort": []map[string]any{{"by": "trip_repayments"}}}},
		{"sort trip_cost_share", map[string]any{"type": "plan", "sort": []map[string]any{{"by": "trip_cost_share"}}}},
		{"sort booking_link", map[string]any{"type": "plan", "sort": []map[string]any{{"by": "booking_link"}}}},
	} {
		msg := s.failed("query", rawArgs(t, tc.args))
		if msg == "" {
			t.Fatalf("%s: expected non-empty error message", tc.name)
		}
	}

	// Full-text search must never match private traveler names or internal serialization markers.
	for _, needle := range []string{"Secret Alice", "Secret Bob", "spaces-cost-v1/", "spaces-booking-v1/"} {
		for _, typ := range []string{"", "trip", "plan"} {
			args := map[string]any{"text": needle}
			if typ != "" {
				args["type"] = typ
			}
			res := s.done("query", rawArgs(t, args))
			if total := get(t, res, "total"); total != 0.0 {
				t.Fatalf("query text=%q type=%q leaked hidden field: %v", needle, typ, res)
			}
		}
	}

	// Owner-inspectable calendar source field remains queryable and visible.
	byCal := s.done("query", rawArgs(t, map[string]any{
		"type":  "plan",
		"where": []map[string]any{{"field": "booking_calendar", "op": "eq", "value": "OwnerCal"}},
	}))
	if get(t, byCal, "total") != 1.0 {
		t.Fatalf("expected booking_calendar query to find imported plan, got %v", byCal)
	}
	raw := rawArgs(t, map[string]any{"res": byCal})
	for _, secret := range []string{"spaces-cost-v1/", "spaces-booking-v1/", "Secret Alice", "Secret Bob"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("query response leaked %q: %s", secret, raw)
		}
	}
}

func TestHardeningQueryFailClosedAfterSchemaEdits(t *testing.T) {
	setupEdited := func(t *testing.T) (*session, string, string) {
		t.Helper()
		s, tripID := travelSession(t, t.TempDir())
		imp := map[string]any{"trip_id": tripID, "calendar": "OwnerCal", "icalendar": icsBookings(1)}
		prev := s.done("trip_import_preview", rawArgs(t, imp))
		imp["preview"] = get(t, prev, "preview")
		imp["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
		applied := s.done("trip_import_apply", rawArgs(t, imp))
		planID := asStr(t, get(t, applied, "changed", 0, "plan_id"))
		s.done("entity_write", rawArgs(t, map[string]any{"id": planID, "values": map[string]any{"cost": 40}}))
		setup := previewSplit(t, s, tripID, map[string]any{
			"setup": map[string]any{"names": []string{"Secret Alice", "Secret Bob"}, "places": 2},
		})
		s.done("trip_split_apply", rawArgs(t, setup))
		assign := previewSplit(t, s, tripID, map[string]any{
			"assignments": []map[string]any{{"plan_id": planID, "payer": 1, "method": "equal"}},
		})
		s.done("trip_split_apply", rawArgs(t, assign))
		repay := previewSplit(t, s, tripID, map[string]any{
			"repayment": map[string]any{"from": 2, "to": 1, "amount": "5.00"},
		})
		s.done("trip_split_apply", rawArgs(t, repay))
		return s, tripID, planID
	}

	dropPropViaTool := func(t *testing.T, s *session, typeKey, propKey string) {
		t.Helper()
		sc := s.done("schema", `{}`)
		var target map[string]any
		for _, item := range asList(t, get(t, sc, "types")) {
			m := asMap(t, item)
			if m["key"] == typeKey {
				target = m
				break
			}
		}
		if target == nil {
			t.Fatalf("type %s not found", typeKey)
		}
		var props []any
		removed := false
		for _, item := range asList(t, target["props"]) {
			pm := asMap(t, item)
			if pm["key"] == propKey {
				removed = true
				continue
			}
			props = append(props, pm)
		}
		if !removed {
			t.Fatalf("prop %s.%s not found", typeKey, propKey)
		}
		// Remove views/card references if any (e.g. budget in card/view) so type_write succeeds.
		typObj := map[string]any{
			"key":   typeKey,
			"name":  target["name"],
			"props": props,
		}
		if flow, ok := target["flow"]; ok && flow != nil {
			typObj["flow"] = flow
		}
		s.done("type_write", rawArgs(t, map[string]any{"type": typObj}))
	}

	assertProtected := func(t *testing.T, s *session, tripID, planID string, hiddenChecks []struct {
		typ   string
		field string
	}) {
		t.Helper()
		for _, hc := range hiddenChecks {
			for _, args := range []map[string]any{
				{"type": hc.typ, "group": hc.field},
				{"type": hc.typ, "where": []map[string]any{{"field": hc.field, "op": "empty", "value": false}}},
				{"type": hc.typ, "sort": []map[string]any{{"by": hc.field}}},
				{"type": hc.typ, "agg": []map[string]any{{"op": "count", "of": hc.field}}},
			} {
				if msg := s.failed("query", rawArgs(t, args)); msg == "" {
					t.Fatalf("query %v succeeded on hidden field after schema edit", args)
				}
			}
		}
		secrets := []string{"Secret Alice", "Secret Bob", "spaces-cost-v1/", "spaces-booking-v1/"}
		for _, needle := range secrets {
			for _, typ := range []string{"", "trip", "plan"} {
				args := map[string]any{"text": needle}
				if typ != "" {
					args["type"] = typ
				}
				res := s.done("query", rawArgs(t, args))
				if total := get(t, res, "total"); total != 0.0 {
					t.Fatalf("query text=%q type=%q leaked hidden field after schema edit: %v", needle, typ, res)
				}
			}
		}
		for _, args := range []map[string]any{
			{"id": tripID},
			{"id": planID},
			{"type": "trip"},
			{"type": "plan"},
		} {
			res := s.done("query", rawArgs(t, args))
			raw := rawArgs(t, map[string]any{"res": res})
			for _, secret := range secrets {
				if strings.Contains(raw, secret) {
					t.Fatalf("query %v leaked %q after schema edit: %s", args, secret, raw)
				}
			}
		}
	}

	// Case 1: Delete sibling cost field trip_repayments via type_write.
	s1, trip1, plan1 := setupEdited(t)
	dropPropViaTool(t, s1, "trip", "trip_repayments")
	assertProtected(t, s1, trip1, plan1, []struct{ typ, field string }{
		{"trip", "trip_split_group"},
		{"plan", "trip_cost_share"},
		{"plan", "booking_link"},
	})

	// Case 2: Delete base travel field budget and sibling calendar field booking_calendar via type_write.
	s2, trip2, plan2 := setupEdited(t)
	dropPropViaTool(t, s2, "trip", "budget")
	dropPropViaTool(t, s2, "plan", "booking_calendar")
	assertProtected(t, s2, trip2, plan2, []struct{ typ, field string }{
		{"trip", "trip_split_group"},
		{"trip", "trip_repayments"},
		{"plan", "trip_cost_share"},
		{"plan", "booking_link"},
	})

	// Case 3: Non-travel custom space with same-named plain text fields remains fully queryable.
	s3 := start(t, store.Open(t.TempDir()))
	defer s3.finish()
	s3.done("space_write", `{"name":"Custom","template":"blank"}`)
	s3.done("type_write", `{"type":{"key":"trip","name":"Trip","props":[{"key":"trip_split_group","name":"Group","kind":"text"}]}}`)
	s3.done("type_write", `{"type":{"key":"plan","name":"Plan","props":[{"key":"booking_link","name":"Link","kind":"text"}]}}`)
	s3.done("entity_write", `{"type":"trip","title":"Roadtrip","values":{"trip_split_group":"Friends"}}`)
	s3.done("entity_write", `{"type":"plan","title":"Stay","values":{"booking_link":"https://hotel.example/1"}}`)
	gotTrip := s3.done("query", `{"type":"trip","where":[{"field":"trip_split_group","op":"eq","value":"Friends"}]}`)
	if get(t, gotTrip, "total") != 1.0 {
		t.Fatalf("expected ordinary custom trip_split_group to stay queryable, got %v", gotTrip)
	}
	gotPlan := s3.done("query", `{"type":"plan","where":[{"field":"booking_link","op":"has","value":"hotel.example"}]}`)
	if get(t, gotPlan, "total") != 1.0 {
		t.Fatalf("expected ordinary custom booking_link to stay queryable, got %v", gotPlan)
	}
}
