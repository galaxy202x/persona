package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func splitSession(t *testing.T, dir string) (*session, string, string) {
	t.Helper()
	s, id := travelSession(t, dir)
	plan := s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Tickets", "values": map[string]any{"trip": id, "cost": 30}}))
	return s, id, asStr(t, get(t, plan, "id"))
}

func previewSplit(t *testing.T, s *session, id string, change map[string]any) map[string]any {
	t.Helper()
	args := map[string]any{"trip_id": id, "change": change}
	result := s.done("trip_split_preview", rawArgs(t, args))
	args["preview"] = get(t, result, "preview")
	return args
}

func enableSplits(t *testing.T, s *session, id, plan string) {
	t.Helper()
	cfg := previewSplit(t, s, id, map[string]any{"setup": map[string]any{"names": []string{"A", "B", "C"}, "places": 2}})
	s.done("trip_split_apply", rawArgs(t, cfg))
	edit := previewSplit(t, s, id, map[string]any{"assignments": []map[string]any{{"plan_id": plan, "payer": 1, "method": "equal"}}})
	receipt := s.done("trip_split_apply", rawArgs(t, edit))
	if get(t, receipt, "account", "outstanding") != "20.00" || get(t, receipt, "visible_in_costs") != false {
		t.Fatal(receipt)
	}
}

func TestExpenseToolsPinConfirmationAndReceiptAcrossHandles(t *testing.T) {
	dir := t.TempDir()
	s, id, plan := splitSession(t, dir)
	enableSplits(t, s, id, plan)
	another := start(t, store.Open(dir))
	defer another.finish()
	payment := map[string]any{"repayment": map[string]any{"from": 2, "to": 1, "amount": "6.50"}}
	submit := previewSplit(t, s, id, payment)
	tampered := map[string]any{"trip_id": id, "change": map[string]any{"repayment": map[string]any{"from": 3, "to": 1, "amount": "6.50"}}, "preview": submit["preview"]}
	another.failed("trip_split_apply", rawArgs(t, tampered))
	got := another.done("trip_split_apply", rawArgs(t, submit))
	if get(t, got, "account", "outstanding") != "13.50" || get(t, got, "payments", 0, "number") != 1.0 {
		t.Fatal(got)
	}
	s.failed("trip_split_apply", rawArgs(t, submit))
	reversal := previewSplit(t, s, id, map[string]any{"void_payment": 1})
	another.done("trip_split_apply", rawArgs(t, reversal))
	out := s.done("trip_expenses", rawArgs(t, map[string]any{"trip_id": id}))
	if get(t, out, "account", "outstanding") != "20.00" || get(t, out, "payments", 0, "voided") != true {
		t.Fatal(out)
	}
	s.failed("trip_split_preview", rawArgs(t, map[string]any{"trip_id": id, "change": map[string]any{"void_payment": 1}}))
	for _, key := range []string{plan, id} {
		r := s.done("query", rawArgs(t, map[string]any{"id": key}))
		data := rawArgs(t, map[string]any{"response": r})
		if strings.Contains(data, "spaces-cost-v1/") || strings.Contains(data, "trip_cost_share") || strings.Contains(data, "trip_repayments") {
			t.Fatal("bookkeeping in general query")
		}
	}
	for _, field := range []string{"trip_split_group", "trip_repayments"} {
		s.failed("entity_write", rawArgs(t, map[string]any{"id": id, "values": map[string]any{field: "replace"}}))
	}
	s.failed("entity_write", rawArgs(t, map[string]any{"id": plan, "values": map[string]any{"trip_cost_share": nil}}))
}

func TestExpensePagingPreservesCompleteBalanceChecks(t *testing.T) {
	s, id, plan := splitSession(t, t.TempDir())
	enableSplits(t, s, id, plan)
	for i := range pageSize + 1 {
		s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": fmt.Sprintf("Plan %02d", i), "values": map[string]any{"trip": id}}))
	}
	first := s.done("trip_expenses", rawArgs(t, map[string]any{"trip_id": id}))
	if get(t, first, "needs_review") != float64(pageSize+1) || get(t, first, "ready") != false || len(asList(t, get(t, first, "entries"))) != pageSize {
		t.Fatal(first)
	}
	if _, ok := asMap(t, first)["account"]; ok {
		t.Fatal("provisional settlement")
	}
	next := map[string]any{"trip_id": id, "offset": get(t, first, "next_offset")}
	s.failed("trip_expenses", rawArgs(t, next))
	next["revision"] = get(t, first, "revision")
	last := s.done("trip_expenses", rawArgs(t, next))
	if len(asList(t, get(t, last, "entries"))) != 2 || get(t, last, "active_plans") != float64(pageSize+2) {
		t.Fatal(last)
	}
	s.done("entity_write", rawArgs(t, map[string]any{"id": plan, "values": map[string]any{"cost": 32}}))
	s.failed("trip_expenses", rawArgs(t, next))
}

func TestExpenseFieldsRejectAliasesDuplicatesAndMixedRequests(t *testing.T) {
	s, id, plan := splitSession(t, t.TempDir())
	enableSplits(t, s, id, plan)
	for _, change := range []string{
		`{"void_payment":0}`, `{"visible_in_costs":true,"visible_in_costs":false}`,
		`{"visible_in_costs":null}`, `{"visible_in_costs":1}`, `{"Visible_in_costs":true}`,
		`{"assignments":[]}`, `{"repayment":{"from":2,"to":1,"amount":"1","voided":true}}`,
		`{"repayment":{"from":2,"to":1,"amount":"1","amou\u006et":"2"}}`,
		`{"repayment":{"from":2,"to":1,"amount":1}}`,
		`{"repayment":{"from":2,"to":1,"amount":"10.01"}}`,
		`{"repayment":{"from":2,"to":1,"amount":"1"},"visible_in_costs":true}`,
		fmt.Sprintf(`{"assignments":[{"plan_id":%q,"method":"fixed","payer":2,"shares":[{"member":1,"amount":"30","member":3}]}]}`, plan),
	} {
		s.failed("trip_split_preview", fmt.Sprintf(`{"trip_id":%q,"change":%s}`, id, change))
	}
	for _, body := range []string{`{}`, `null`, `[]`, `{"trip_id":"x"}{}`, strings.Repeat(" ", 49<<10)} {
		if _, err := runExpenses(nil, clock()(), json.RawMessage(body)); err == nil {
			t.Fatal("accepted malformed query")
		}
	}
}

func TestRepaymentCanCommitOnceWithTwoWriters(t *testing.T) {
	dir := t.TempDir()
	s, id, plan := splitSession(t, dir)
	enableSplits(t, s, id, plan)
	submit := previewSplit(t, s, id, map[string]any{"repayment": map[string]any{"from": 2, "to": 1, "amount": "1"}})
	data := json.RawMessage(rawArgs(t, submit))
	tool, ok := find("trip_split_apply")
	if !ok || tool.Read {
		t.Fatal("missing write approval")
	}
	var start sync.WaitGroup
	start.Add(1)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			writer := server{st: store.Open(dir), now: clock()}
			start.Wait()
			_, err := writer.run(tool, data)
			results <- err
		}()
	}
	start.Done()
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatal(first, second)
	}
	got := s.done("trip_expenses", rawArgs(t, map[string]any{"trip_id": id}))
	if len(asList(t, get(t, got, "payments"))) != 1 || get(t, got, "account", "outstanding") != "19.00" {
		t.Fatal(got)
	}
}
