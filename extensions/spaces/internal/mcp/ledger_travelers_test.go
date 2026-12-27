package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func statementArgs(t *testing.T, id string, member int) string {
	t.Helper()
	return rawArgs(t, map[string]any{"trip_id": id, "member": member})
}

func TestTravelerStatementsAreScopedAcrossPagesAndOneRosterChange(t *testing.T) {
	dir := t.TempDir()
	s, id, plan := splitSession(t, dir)
	enableSplits(t, s, id, plan)
	second := start(t, store.Open(dir))
	defer second.finish()
	// Create enough rows to require a continuation. One unrelated expense
	// and an unreviewed record must not appear on any personal page.
	var edits []map[string]any
	for i := range pageSize {
		entry := s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": fmt.Sprintf("Ticket %02d", i),
			"values": map[string]any{"trip": id, "cost": 6, "note": "Excluded private note"}}))
		edits = append(edits, map[string]any{"plan_id": get(t, entry, "id"), "payer": 1, "method": "equal"})
	}
	s.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, map[string]any{"assignments": edits})))
	first := second.done("trip_statement", statementArgs(t, id, 2))
	if get(t, first, "count") != float64(pageSize+1) || get(t, first, "net") != "-50.00" || len(asList(t, get(t, first, "rows"))) != pageSize {
		t.Fatal(first)
	}
	next := map[string]any{"trip_id": id, "member": 2, "offset": get(t, first, "next_offset")}
	s.failed("trip_statement", rawArgs(t, next))
	next["revision"] = get(t, first, "revision")
	last := s.done("trip_statement", rawArgs(t, next))
	if len(asList(t, get(t, last, "rows"))) != 1 {
		t.Fatal(last)
	}
	next["member"] = 1
	s.failed("trip_statement", rawArgs(t, next))
	next["member"] = 2
	join := map[string]any{"travelers": map[string]any{"append": []string{"Private traveler"}}}
	args := previewSplit(t, s, id, join)
	result := second.done("trip_split_apply", rawArgs(t, args))
	if get(t, result, "roster_impact", "current_members") != 3.0 || get(t, result, "roster_impact", "proposed_members") != 4.0 {
		t.Fatal(result)
	}
	s.failed("trip_statement", rawArgs(t, next))
	s.failed("trip_split_apply", rawArgs(t, args))
	joined := s.done("trip_statement", statementArgs(t, id, 4))
	if get(t, joined, "net") != "0.00" || get(t, joined, "count") != 0.0 {
		t.Fatal(joined)
	}
	rename := map[string]any{"travelers": map[string]any{"rename": map[string]any{"member": 2, "name": "Selected traveler"}}}
	second.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, rename)))
	another := s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Unrelated record", "values": map[string]any{"trip": id, "cost": 8}}))
	incomplete := s.done("trip_statement", statementArgs(t, id, 2))
	if get(t, incomplete, "ready") != false || get(t, incomplete, "plans_needing_review") != 1.0 {
		t.Fatal(incomplete)
	}
	if _, ok := asMap(t, incomplete)["net"]; ok {
		t.Fatal("partial amount presented as final")
	}
	personal := []map[string]any{{"plan_id": get(t, another, "id"), "method": "equal", "payer": 1, "shares": []map[string]any{{"member": 1}, {"member": 4}}}}
	s.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, map[string]any{"assignments": personal})))
	checked := second.done("trip_statement", statementArgs(t, id, 2))
	if get(t, checked, "net") != "-50.00" || get(t, checked, "name") != "Selected traveler" || get(t, checked, "count") != float64(pageSize+1) {
		t.Fatal(checked)
	}
	for _, obj := range []any{first, last, incomplete, checked} {
		data, _ := json.Marshal(obj)
		for _, secret := range []string{"Unrelated record", "Private traveler", "Excluded private note", "suggestions", "balances", "trip_cost_share"} {
			if strings.Contains(string(data), secret) {
				t.Fatalf("unexpected field %q", secret)
			}
		}
	}
}

func TestStatementReceiptsAndRefundSigns(t *testing.T) {
	s, id, plan := splitSession(t, t.TempDir())
	enableSplits(t, s, id, plan)
	refund := s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Refund", "values": map[string]any{"trip": id, "cost": -6.0}}))
	row := map[string]any{"plan_id": get(t, refund, "id"), "method": "equal", "payer": 1}
	s.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, map[string]any{"assignments": []any{row}})))
	for _, member := range []int{2, 3} {
		payment := map[string]any{"from": member, "to": 1, "amount": "2"}
		s.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, map[string]any{"repayment": payment})))
	}
	s.done("trip_split_apply", rawArgs(t, previewSplit(t, s, id, map[string]any{"void_payment": 2})))
	for member, want := range map[int]string{1: "14.00", 2: "-6.00", 3: "-8.00"} {
		got := s.done("trip_statement", statementArgs(t, id, member))
		if get(t, got, "net") != want {
			t.Fatal(got)
		}
		rows := asList(t, get(t, got, "rows"))
		kinds := map[string]bool{}
		for _, v := range rows {
			line := asMap(t, v)
			kinds[asStr(t, line["kind"])] = true
			if line["voided"] == true && line["balance_change"] != "0.00" {
				t.Fatal(line)
			}
			if member == 2 && line["receipt"] == 2.0 || member == 3 && line["receipt"] == 1.0 {
				t.Fatal("unrelated receipt")
			}
			if member == 1 && line["kind"] == "received" && line["voided"] == nil && line["balance_change"] != "-2.00" {
				t.Fatal(line)
			}
			if member == 2 && line["kind"] == "refund" && line["balance_change"] != "2.00" {
				t.Fatal(line)
			}
		}
		if !kinds["refund"] || !kinds["expense"] || member == 1 && !kinds["received"] || member != 1 && !kinds["sent"] {
			t.Fatal(kinds)
		}
	}
}

func TestTravelerRequestsRejectBadNamesUnknownFieldsAndMixedActions(t *testing.T) {
	s, id, plan := splitSession(t, t.TempDir())
	enableSplits(t, s, id, plan)
	for _, member := range []int{-1, 0, 4, 13} {
		s.failed("trip_statement", statementArgs(t, id, member))
	}
	for _, payload := range []string{
		`{"travelers":{}}`, `{"travelers":{"append":[]}}`, `{"travelers":{"append":["B"]}}`,
		`{"travelers":{"append":["D"],"rename":{"member":1,"name":"X"}}}`,
		`{"travelers":{"rename":{"member":1,"name":"X","name":"Y"}}}`,
		`{"travelers":{"append":["D"]},"visible_in_costs":true}`,
		`{"travelers":{"remove":1}}`, `{"travelers":{"rename":{"member":4,"name":"X"}}}`,
		`{"travelers":{"rename":{"member":1,"name":"C"}}}`,
	} {
		s.failed("trip_split_preview", fmt.Sprintf(`{"trip_id":%q,"change":%s}`, id, payload))
	}
}

func TestRosterAndRepaymentCannotCommitAgainstOneStaleSnapshot(t *testing.T) {
	dir := t.TempDir()
	s, id, plan := splitSession(t, dir)
	enableSplits(t, s, id, plan)
	actions := []map[string]any{
		{"travelers": map[string]any{"append": []string{"D"}}},
		{"repayment": map[string]any{"from": 2, "to": 1, "amount": "1"}},
	}
	tool, ok := find("trip_split_apply")
	if !ok || tool.Read {
		t.Fatal("approval required")
	}
	var gate sync.WaitGroup
	gate.Add(1)
	results := make(chan error, 2)
	for _, change := range actions {
		data := json.RawMessage(rawArgs(t, previewSplit(t, s, id, change)))
		go func() {
			writer := server{st: store.Open(dir), now: clock()}
			gate.Wait()
			_, err := writer.run(tool, data)
			results <- err
		}()
	}
	gate.Done()
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatal("expected exactly one approved change to commit", a, b)
	}
	out := s.done("trip_expenses", rawArgs(t, map[string]any{"trip_id": id}))
	members := len(asList(t, get(t, out, "group", "names")))
	outstanding := get(t, out, "account", "outstanding")
	if !(members == 4 && outstanding == "20.00" || members == 3 && outstanding == "19.00") {
		t.Fatal(out)
	}
}
