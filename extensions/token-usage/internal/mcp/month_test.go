package mcp

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

// Check both representations since some assistants only read the text.
func usageReply(t *testing.T, st *store.Store, params string) map[string]any {
	t.Helper()
	res := call(t, st, budget.Open(""), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+"}\n")
	text := toolText(t, res)
	var fields map[string]any
	if json.Unmarshal([]byte(text), &fields) != nil || !reflect.DeepEqual(fields, res["result"].(map[string]any)["structuredContent"]) {
		t.Fatalf("%s: unexpected response %v", params, res)
	}
	return fields
}

func TestMonthToDateRanking(t *testing.T) {
	st := store.Open("")
	at := func(days int) int64 { return nowAt().AddDate(0, 0, -days).Unix() }
	// November 13. Alpha leads over 30 days. Beta leads since November 1, including cache reads.
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: at(13), Model: "alpha", Input: 1000, Requests: 1},
		{Minute: at(12), Model: "beta", Input: 10, CacheWrite: 20, CacheRead: 900, Output: 70, Requests: 2},
		{Minute: at(0), Model: "alpha", Input: 500, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}

	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"month_to_date","group_by":"model"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"month_to_date","dim":"model","n":1}}`)
	for _, result := range []map[string]any{summary, top} {
		if result["range"] != "month_to_date" || result["time_zone"] != loc.String() ||
			result["start_date"] != "2026-11-01" || result["end_date"] != "2026-11-13" {
			t.Fatalf("wrong calendar window: %v", result)
		}
	}
	if summary["token_count"] != 1500.0 || summary["before"] != nil || summary["by_day"] != nil {
		t.Fatalf("unexpected summary: %v", summary)
	}
	models := summary["by_model"].([]any)
	if len(models) != 2 || !reflect.DeepEqual(top["top"], models[:1]) {
		t.Fatalf("inconsistent rankings: %v, %v", models, top)
	}
	leader := models[0].(map[string]any)
	if leader["name"] != "beta" || leader["token_count"] != 1000.0 {
		t.Fatalf("month leader: %v", leader)
	}
	rolling := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"30d","group_by":"model"}}`)
	first := rolling["by_model"].([]any)[0].(map[string]any)
	if first["name"] != "alpha" || rolling["before"] == nil || len(rolling) != 4 || first["token_count"] != nil {
		t.Fatalf("changed rolling summary: %v", rolling)
	}
}

func TestMonthToDateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		utc, start, end string
		days            int
	}{
		{"2024-02-29T15:59:00Z", "2024-02-01", "2024-02-29", 29},
		{"2024-02-29T16:00:00Z", "2024-03-01", "2024-03-01", 1},
		{"2024-03-31T15:59:00Z", "2024-03-01", "2024-03-31", 31},
	} {
		checkMonthWindow(t, "month_to_date", tc.utc, tc.start, tc.end, tc.days)
	}
}

func checkMonthWindow(t *testing.T, name, utc, start, end string, days int) {
	t.Helper()
	t.Run(utc, func(t *testing.T) {
		now, err := time.Parse(time.RFC3339, utc)
		if err != nil {
			t.Fatal(err)
		}
		reads := 0
		s := server{st: store.Open(""), loc: loc, now: func() time.Time {
			reads++
			return now
		}}
		r, err := s.readUsage(name, nil)
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 || len(r.Trend) != days || r.Trend[0].Date != start || r.Trend[days-1].Date != end {
			t.Fatalf("clock reads %d, wrong trend %v", reads, r.Trend)
		}
	})
}

func TestMonthToDateEmptyAndTiedLeaders(t *testing.T) {
	const query = `{"name":"usage_summary","arguments":{"range":"month_to_date","group_by":"model"}}`
	empty := usageReply(t, store.Open(""), query)
	if empty["token_count"] != 0.0 || !reflect.DeepEqual(empty["by_model"], []any{}) {
		t.Fatalf("unexpected empty result: %v", empty)
	}
	st, _ := fixture(t)
	if _, err := st.Merge("m-a", []store.Bucket{{Minute: nowAt().Unix(), Model: "beta", Output: 700, Requests: 1}}, loc); err != nil {
		t.Fatal(err)
	}
	reply := usageReply(t, st, query)
	rows := reply["by_model"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["token_count"] != 1000.0 || rows[1].(map[string]any)["token_count"] != 1000.0 {
		t.Fatalf("missing tied leaders: %v", rows)
	}
}

func TestLastMonthRanking(t *testing.T) {
	// The test clock is November 13. The rolling leader has no October usage.
	st := store.Open("")
	at := func(day, hour int) int64 {
		return time.Date(2026, time.October, day, hour, 0, 0, 0, loc).Unix()
	}
	if _, err := st.Merge("a", []store.Bucket{
		{Minute: at(0, 23), Model: "earlier", Input: 9000, Requests: 1},
		{Minute: at(1, 0), Model: "alpha", CacheRead: 2000, Requests: 1},
		{Minute: at(31, 23), Model: "alpha", Output: 40, Requests: 1},
		{Minute: at(32, 0), Model: "later", Input: 7000, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("b", []store.Bucket{
		{Minute: at(31, 15), Model: "beta", CacheWrite: 300, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"last_month"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"last_month","dim":"model","n":1}}`)
	for _, result := range []map[string]any{summary, top} {
		if result["range"] != "last_month" || result["time_zone"] != loc.String() ||
			result["start_date"] != "2026-10-01" || result["end_date"] != "2026-10-31" || result["recorded_days"] != 2.0 {
			t.Fatalf("wrong period or duplicate dates: %v", result)
		}
	}
	if _, ok := summary["before"]; ok || summary["token_count"] != 2340.0 || len(summary["by_day"].([]any)) != 31 {
		t.Fatalf("wrong monthly totals: %v", summary)
	}
	models := summary["by_model"].([]any)
	if len(models) != 2 || !reflect.DeepEqual(top["top"], models[:1]) ||
		models[0].(map[string]any)["name"] != "alpha" || models[0].(map[string]any)["token_count"] != 2040.0 {
		t.Fatalf("wrong ranking: %v, %v", models, top)
	}
}

func TestLastMonthEmpty(t *testing.T) {
	r := usageReply(t, store.Open(""), `{"name":"usage_summary","arguments":{"range":"last_month","group_by":"model"}}`)
	if r["recorded_days"] != 0.0 || r["token_count"] != 0.0 || !reflect.DeepEqual(r["by_model"], []any{}) || r["by_day"] != nil {
		t.Fatalf("unexpected empty history: %v", r)
	}
}

func TestLastMonthBoundaries(t *testing.T) {
	checkMonthWindow(t, "last_month", "2024-02-29T15:59:59Z", "2024-01-01", "2024-01-31", 31)
	checkMonthWindow(t, "last_month", "2024-02-29T16:00:00Z", "2024-02-01", "2024-02-29", 29)
	checkMonthWindow(t, "last_month", "2025-03-31T01:00:00Z", "2025-02-01", "2025-02-28", 28)
	checkMonthWindow(t, "last_month", "2025-12-31T16:00:00Z", "2025-12-01", "2025-12-31", 31)
}

func TestMonthToDateDiscovery(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`+"\n")
	var found []string
	for _, entry := range res["result"].(map[string]any)["tools"].([]any) {
		tool := entry.(map[string]any)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if field, ok := props["range"].(map[string]any); ok && slices.Contains(field["enum"].([]any), "month_to_date") {
			if !slices.Contains(field["enum"].([]any), "last_month") {
				t.Errorf("%s missing last_month", tool["name"])
			}
			found = append(found, tool["name"].(string))
		}
	}
	if !slices.Equal(found, []string{"usage_summary", "usage_top"}) {
		t.Fatalf("month_to_date tools: %v", found)
	}
}
