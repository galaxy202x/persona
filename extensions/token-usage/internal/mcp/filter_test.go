package mcp

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestFilteredUsageRanksWithinComputer(t *testing.T) {
	st, _ := fixture(t)
	if _, err := st.Merge("m-b", []store.Bucket{
		{Minute: nowAt().Unix(), Model: "beta", Input: 20, CacheRead: 100, Requests: 1},
		{Minute: nowAt().Unix(), Model: "alpha", Input: 100, Launcher: "cli", Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	all := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"today","dim":"model","n":1}}`)
	if all["top"].([]any)[0].(map[string]any)["name"] != "alpha" || all["filter"] != nil {
		t.Fatalf("unexpected unfiltered ranking: %v", all)
	}
	top := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"today","dim":"model","n":1,"filter":{"machine":"m-b"}}}`)
	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"today","group_by":"model","filter":{"machine":"m-b"}}}`)
	leaders, models := top["top"].([]any), summary["by_model"].([]any)
	if len(leaders) != 1 || len(models) != 2 || !reflect.DeepEqual(leaders[0], models[0]) ||
		models[0].(map[string]any)["name"] != "beta" || summary["by_machine"] != nil ||
		summary["total"].(map[string]any)["in"] != 120.0 {
		t.Fatalf("filter must precede grouping and truncation: %v %v", summary, top)
	}
	for _, r := range []map[string]any{summary, top} {
		if !reflect.DeepEqual(r["filter"], map[string]any{"machine": "m-b"}) || r["recorded_days"] != 1.0 {
			t.Errorf("wrong scope: %v", r)
		}
	}
}

func TestFilteredUsageTerminalAndHistory(t *testing.T) {
	st, _ := fixture(t)
	at := func(days int) int64 { return nowAt().AddDate(0, 0, -days).Unix() }
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: at(0), Model: "beta", Input: 50, Launcher: "cli"},
		{Minute: at(1), Model: "beta", Input: 20},
		{Minute: at(1), Model: "alpha", Input: 90},
		{Minute: at(14), Model: "beta", Input: 70},
		{Minute: at(15), Model: "beta", Input: 90, Launcher: "cli"},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("m-b", []store.Bucket{{Minute: at(14), Model: "beta", Input: 40}}, loc); err != nil {
		t.Fatal(err)
	}
	const filter = `"filter":{"machine":"m-a","model":"beta","launcher":""}`
	r := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"today",`+filter+`}}`)
	if r["before"].(map[string]any)["in"] != 20.0 || r["by_day"].([]any)[0].(map[string]any)["in"] != 300.0 ||
		r["filter"].(map[string]any)["launcher"] != "" {
		t.Fatalf("terminal scope lost: %v", r)
	}
	month := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"last_month",`+filter+`}}`)
	if month["token_count"] != 70.0 || month["recorded_days"] != 1.0 || month["before"] != nil {
		t.Fatalf("wrong filtered month: %v", month)
	}
	empty := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"7d","dim":"machine","filter":{"model":"BETA"}}}`)
	if empty["recorded_days"] != 0.0 || !reflect.DeepEqual(empty["top"], []any{}) {
		t.Fatalf("expected no matches: %v", empty)
	}
}

func TestFilteredUsageRejectsInvalidScope(t *testing.T) {
	st, bf := fixture(t)
	for _, bad := range []string{`null`, `[]`, `{}`, `{"Machine":"m-a"}`, `{"computer":"m-a"}`,
		`{"launcher":null}`, `{"model":12}`, `{"model":""}`, `{"machine":" "}`, `{"launcher":"\t"}`,
		`{"model":"` + strings.Repeat("a", 513) + `"}`} {
		for _, params := range []string{`"name":"usage_summary","arguments":{`, `"name":"usage_top","arguments":{"dim":"model",`} {
			res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{`+params+`"range":"today","filter":`+bad+"}}}\n")
			if res["result"].(map[string]any)["isError"] != true {
				t.Errorf("accepted invalid filter %s: %v", bad, res)
			}
		}
	}
}

func TestFilteredUsageDiscovery(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	var names []string
	for _, row := range res["result"].(map[string]any)["tools"].([]any) {
		tool := row.(map[string]any)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if filter, ok := props["filter"].(map[string]any); ok {
			names = append(names, tool["name"].(string))
			fields := filter["properties"].(map[string]any)
			if filter["additionalProperties"] != false || filter["minProperties"] != 1.0 ||
				len(fields) != 3 || fields["model"] == nil || fields["machine"] == nil || fields["launcher"] == nil {
				t.Errorf("wrong filter schema: %v", filter)
			}
		}
	}
	if !reflect.DeepEqual(names, []string{"usage_summary", "usage_top"}) {
		t.Errorf("unexpected tools with filters: %v", names)
	}
}
