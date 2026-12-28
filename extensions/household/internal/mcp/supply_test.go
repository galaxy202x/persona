package mcp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona/sdk/go/wire"
)

func supplyArgs(t *testing.T, q rules.SupplyRequest, revision string, ids ...string) wire.MCPToolArguments {
	t.Helper()
	data := map[string]any{"items": q.Items, "days": q.Days, "shop_on": q.ShopOn}
	if revision != "" {
		data["revision"], data["selected_ids"] = revision, ids
	}
	raw, err := json.Marshal(map[string]any{"supply": data})
	if err != nil {
		t.Fatal(err)
	}
	return wire.MCPToolArguments(raw)
}

func supplyRequest(t *testing.T, h *ExtHandler, n int, prefix string) rules.SupplyRequest {
	t.Helper()
	now := model.DayOf(time.Now(), h.loc)
	q := rules.SupplyRequest{Days: 3, ShopOn: now.Add(2)}
	qty := .2
	for i := range n {
		id := countItem(t, h, prefix+strconv.Itoa(i), &qty)
		q.Items = append(q.Items, rules.SupplyItem{ID: id, Unit: "kg", Pack: .25, Reserve: .2})
	}
	return q
}

func previewSupply(t *testing.T, h *ExtHandler, q rules.SupplyRequest) string {
	t.Helper()
	out, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_status", Args: supplyArgs(t, q, "")})
	if err != nil {
		t.Fatal(err)
	}
	text := out.(wire.MCPToolCallResult).Text
	var result struct{ Revision string }
	if err := json.Unmarshal([]byte(text), &result); err != nil || len(result.Revision) != 64 || strings.Contains(text, "private note") {
		t.Fatal(text, err)
	}
	return result.Revision
}

func TestSupplyApprovalShowsSelectedPacksAndUncoveredDemand(t *testing.T) {
	h, _, changes := newTestHandler(t, false)
	q := supplyRequest(t, h, 2, "Flour ")
	rev := previewSupply(t, h, q)
	first := q.Items[0].ID
	args := supplyArgs(t, q, rev, first)
	req := wire.MCPToolCallParams{Contribution: "household_restock", Args: args}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		h.WithLocale(lang)
		out, err := callExt(t, h, "describe", req)
		if err != nil {
			t.Fatal(err)
		}
		summary := out.(wire.MCPToolDescribeResult).Summary
		for _, term := range []string{first, "Flour 0", "+0.5 kg", "2 × 0.25 kg", string(q.ShopOn),
			model.MealText(lang, "supply_early", "{amount}", "0.1 kg"), model.MealText(lang, "supply_effect")} {
			if !strings.Contains(summary, term) {
				t.Fatal(lang, term, summary)
			}
		}
		if strings.Contains(summary, "Flour 1") || strings.Contains(summary, "private note") ||
			utf8.RuneCountInString(summary) > assistantSummaryLimit {
			t.Fatal(summary)
		}
	}
	if changes.Load() != 0 || previewSupply(t, h, q) != rev {
		t.Fatal("description changed records")
	}
	params := wire.MCPToolDoParams{RequestID: "add-supply", Contribution: req.Contribution, Args: args}
	result, err := callExt(t, h, "do", params)
	if err != nil || changes.Load() != 1 {
		t.Fatal(err)
	}
	if replay, err := callExt(t, h, "do", params); err != nil || replay.(wire.MCPToolCallResult).Text != result.(wire.MCPToolCallResult).Text ||
		changes.Load() != 1 {
		t.Fatal("inexact replay", err)
	}
	duplicate := strings.Replace(string(args), `"reserve":0.2`, `"reserve":3,"reserve":0.2`, 1)
	if string(args) == duplicate {
		t.Fatal("bad fixture")
	}
	params.Args = wire.MCPToolArguments(duplicate)
	if _, err := callExt(t, h, "do", params); err == nil {
		t.Fatal("duplicate input reused a receipt")
	}
	params.Args = supplyArgs(t, q, rev, q.Items[1].ID)
	if _, err := callExt(t, h, "do", params); err == nil {
		t.Fatal("changed selection reused a receipt")
	}
	params.RequestID = "different"
	if _, err := callExt(t, h, "do", params); err == nil || changes.Load() != 1 {
		t.Fatal("stale plan applied")
	}
}

func TestSupplyCannotSilentlyFallBackToRestockingEverything(t *testing.T) {
	h, _, changes := newTestHandler(t, false)
	q := supplyRequest(t, h, 1, "Item ")
	rev := previewSupply(t, h, q)
	good := string(supplyArgs(t, q, rev, q.Items[0].ID))
	for i, bad := range []string{
		strings.Replace(good, `"supply"`, `"Supply"`, 1),
		strings.Replace(good, `"supply"`, `"checkout":{},"supply"`, 1),
		strings.Replace(good, `"supply"`, `"supply":null,"supply"`, 1),
		strings.Replace(good, `"pack_size":0.25`, `"pack_size":0`, 1),
		strings.Replace(good, `"pack_size":0.25`, `"pack_size":0.0001`, 1),
		strings.Replace(good, `"pack_size":0.25`, `"pack_size":1e-50`, 1),
		strings.Replace(good, `"pack_size":0.25`, `"pack_size":null`, 1),
		strings.Replace(good, `"reserve":0.2`, `"reserve":-1`, 1),
		strings.Replace(good, `"reserve":0.2`, `"reserve":"2"`, 1),
		strings.Replace(good, `"reserve":0.2`, `"reserve":1000001`, 1),
		strings.Replace(good, `"reserve":0.2`, `"reserve":1,"reserve":0.2`, 1),
		strings.Replace(good, `"unit":"kg"`, `"unit":"L"`, 1),
		strings.Replace(good, `"days":3`, `"days":15`, 1),
		strings.Replace(good, `"days":3`, `"Days":3`, 1),
		strings.Replace(good, string(q.ShopOn), "2027-02-29", 1),
		string(supplyArgs(t, q, "")), string(supplyArgs(t, q, rev, "unknown")),
		string(supplyArgs(t, q, rev, q.Items[0].ID, q.Items[0].ID)),
	} {
		if bad == good {
			t.Fatal("unmodified fixture", i)
		}
		params := wire.MCPToolCallParams{Contribution: "household_restock", Args: wire.MCPToolArguments(bad)}
		if _, err := callExt(t, h, "describe", params); err == nil {
			t.Fatal("invalid description", i)
		}
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: params.Contribution, RequestID: "reuse", Args: params.Args}); err == nil {
			t.Fatal("invalid purchase", i)
		}
	}
	if changes.Load() != 0 || previewSupply(t, h, q) != rev {
		t.Fatal("rejected call changed data")
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_restock", RequestID: "reuse", Args: wire.MCPToolArguments(good)}); err != nil {
		t.Fatal("rejected input poisoned request ID", err)
	}
}

func TestSupplyDescriptionAndApplicationEnforceTheSameCardLimit(t *testing.T) {
	h, _, changes := newTestHandler(t, false)
	q := supplyRequest(t, h, 4, strings.Repeat("a", 180))
	revision := previewSupply(t, h, q)
	var ids []string
	for _, item := range q.Items {
		ids = append(ids, item.ID)
	}
	req := wire.MCPToolCallParams{Contribution: "household_restock", Args: supplyArgs(t, q, revision, ids...)}
	if _, err := callExt(t, h, "describe", req); extCode(err) != "conflict" {
		t.Fatal("truncated approval", err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: req.Contribution, Args: req.Args, RequestID: "overlong"}); extCode(err) != "conflict" {
		t.Fatal("truncated mutation", err)
	}
	if changes.Load() != 0 || previewSupply(t, h, q) != revision {
		t.Fatal("oversized write persisted")
	}
	req.Args = supplyArgs(t, q, revision, ids[0])
	if _, err := callExt(t, h, "describe", req); err != nil {
		t.Fatal(err)
	}
}

func TestSupplyRequiresExplicitAndSeparatedModes(t *testing.T) {
	full := `{"days":1,"shop_on":"2028-02-29","items":[{"item_id":"e1","unit":"kg","reserve":0}]}`
	for _, format := range []string{
		`{"supply":%s,"roster":{}}`, `{"supply":%s,"stocktake":{}}`,
		`{"supply":%s,"selected_ids":["e1"]}`, `{"supply":%s,"checkout":{}}`,
	} {
		if _, err := parseSupply(json.RawMessage(fmt.Sprintf(format, full)), false); err == nil {
			t.Fatal(format)
		}
	}
	if _, err := parseSupply(json.RawMessage(`{"supply":`+full+"}"), false); err != nil {
		t.Fatal(err)
	}
}
