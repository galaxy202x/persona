package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSupplyRoundTripThroughTheHostAndRestart(t *testing.T) {
	dir := t.TempDir()
	var preview, change, receipt string
	var item string
	t.Run("confirm one planned addition", func(t *testing.T) {
		h := newMenuHost(t, dir)
		item = h.create(`{"type":"item","title":"Oats","values":{"qty":0.25,"daily":0.125,"unit":"kg","note":"private cupboard"}}`, "stock")
		var status struct{ Today string }
		if err := json.Unmarshal([]byte(h.read("household_status", "{}")), &status); err != nil || status.Today == "" {
			t.Fatal(err)
		}
		fields := fmt.Sprintf(`"days":4,"shop_on":%q,"items":[{"item_id":%q,"unit":"kg","pack_size":0.5,"reserve":0.25}]`, status.Today, item)
		preview = `{"supply":{` + fields + "}}"
		var report struct {
			Revision string
			Through  string
			Items    []struct {
				Opening  float64 `json:"estimated_today"`
				Daily    float64 `json:"routine_demand"`
				Proposal struct {
					Exact   float64 `json:"before_pack_rounding"`
					Add     float64 `json:"add_to_list"`
					Surplus float64 `json:"extra_from_rounding"`
				} `json:"shopping_scenario"`
			}
		}
		data := h.read("household_status", preview)
		if err := json.Unmarshal([]byte(data), &report); err != nil || len(report.Items) != 1 || strings.Contains(data, "private cupboard") {
			t.Fatal(err, data)
		}
		row := report.Items[0]
		if row.Opening != .25 || row.Daily != .375 || row.Proposal.Exact != .375 || row.Proposal.Add != .5 || row.Proposal.Surplus != .125 {
			t.Fatal(data)
		}
		change = fmt.Sprintf(`{"supply":{%s,"revision":%q,"selected_ids":[%q]}}`, fields, report.Revision, item)
		summary, result := h.approve("household_restock", change, "trip-1")
		if !strings.Contains(summary, "0.5 kg") || !strings.Contains(summary, "Oats") || !strings.Contains(summary, report.Through) ||
			strings.Contains(summary, "private cupboard") || strings.Contains(result, "private cupboard") {
			t.Fatal(summary, result)
		}
		receipt = result
	})
	if t.Failed() {
		return
	}
	t.Run("replay and check pending against unchanged stock", func(t *testing.T) {
		h := newMenuHost(t, dir)
		var out wire.MCPToolCallResult
		args := wire.MCPToolDoParams{Contribution: "household_restock", RequestID: "trip-1", Args: wire.MCPToolArguments(change)}
		if err := h.Call("mcp_tools.do", args, &out); err != nil || out.Text != receipt {
			t.Fatal(err, out)
		}
		var after struct {
			Addable int `json:"addable_items"`
			Items   []struct {
				ID        string  `json:"item_id"`
				Pending   float64 `json:"known_pending"`
				Count     int     `json:"open_purchases"`
				Remaining float64 `json:"estimated_today"`
			}
		}
		data := h.read("household_status", preview)
		if err := json.Unmarshal([]byte(data), &after); err != nil || after.Addable != 0 || len(after.Items) != 1 ||
			after.Items[0].ID != item || after.Items[0].Count != 1 || after.Items[0].Pending != .5 || after.Items[0].Remaining != .25 {
			t.Fatal(err, data)
		}
	})
}
