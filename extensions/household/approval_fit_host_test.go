package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type fitView struct {
	Revision string   `json:"revision"`
	IDs      []string `json:"ids"`
	Approval struct {
		Limit      int  `json:"limit"`
		Characters int  `json:"characters"`
		Fits       bool `json:"fits"`
		Prefix     int  `json:"fitting_prefix_lines"`
	} `json:"approval"`
}

func TestOversizedDeliveryAtTheHostBoundaryRequiresAFreshShorterPreview(t *testing.T) {
	h := newMenuHost(t, t.TempDir())
	var lines []string
	for i := range 3 {
		label := strings.Repeat("麦", 140) + fmt.Sprint(i)
		item := h.create(fmt.Sprintf(`{"type":"item","title":%q,"values":{"qty":2,"unit":"kg"}}`, "Stock "+label), fmt.Sprintf("stock-%d", i))
		buy := h.create(fmt.Sprintf(`{"type":"buy","title":%q,"values":{"item":%q,"amount":3,"unit":"kg"}}`, "Line "+label, item), fmt.Sprintf("buy-%d", i))
		lines = append(lines, fmt.Sprintf(`{"buy_id":%q,"received":1,"unit":"kg","close_remainder":true}`, buy))
	}
	preview := func(n int) (fitView, string) {
		selected := "[" + strings.Join(lines[:n], ",") + "]"
		raw := h.read("household_status", `{"checkout":{"lines":`+selected+`}}`)
		var p fitView
		if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.IDs) != n || p.Approval.Limit != 500 {
			t.Fatal(raw, err)
		}
		ids, err := json.Marshal(p.IDs)
		if err != nil {
			t.Fatal(err)
		}
		args := fmt.Sprintf(`{"ids":%s,"checkout":{"lines":%s,"revision":%q}}`, ids, selected, p.Revision)
		return p, args
	}
	full, raw := preview(3)
	if full.Approval.Fits || full.Approval.Characters <= 500 || full.Approval.Characters >= 2000 || full.Approval.Prefix != 1 {
		t.Fatal(full)
	}
	call := wire.MCPToolCallParams{Contribution: "household_purchase", Args: wire.MCPToolArguments(raw)}
	var approval wire.MCPToolDescribeResult
	if err := h.Call("mcp_tools.describe", call, &approval); err == nil || approval.Summary != "" {
		t.Fatal("partial summary reached host", approval, err)
	}
	// Even direct execution cannot commit a batch the description would
	// have refused. Verify the records by rereading the same revision.
	var receipt wire.MCPToolCallResult
	blocked := wire.MCPToolDoParams{Contribution: "household_purchase", RequestID: "oversized", Args: call.Args}
	if err := h.Call("mcp_tools.do", blocked, &receipt); err == nil || receipt.Text != "" {
		t.Fatal("oversize mutation committed", receipt, err)
	}
	again, _ := preview(3)
	if again.Revision != full.Revision {
		t.Fatal("failed request changed records")
	}
	short, request := preview(full.Approval.Prefix)
	if !short.Approval.Fits || short.Approval.Prefix != 1 || short.Revision == full.Revision {
		t.Fatal(short)
	}
	summary, result := h.approve("household_purchase", request, "short-review")
	if n := utf8.RuneCountInString(summary); n != short.Approval.Characters || n > 500 || !strings.Contains(summary, "2 kg") || !strings.Contains(summary, "3 kg") {
		t.Fatal(n, short, summary)
	}
	retry := wire.MCPToolDoParams{Contribution: "household_purchase", RequestID: "short-review", Args: wire.MCPToolArguments(request)}
	if err := h.Call("mcp_tools.do", retry, &receipt); err != nil || receipt.Text != result {
		t.Fatal("receipt replay failed", err)
	}
}
