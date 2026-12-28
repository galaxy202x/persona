package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestAllToolsRedactHostPathsOnStorageErrors(t *testing.T) {
	dir := t.TempDir()
	secretSnippet := "private_field_payload_leak_marker"
	if err := os.WriteFile(filepath.Join(dir, "usage.json"), []byte(`{"format":2,"`+secretSnippet+`":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "budgets.json"), []byte(`{"format":1,"`+secretSnippet+`":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	st := store.Open(dir)
	bf := budget.Open(dir)

	cases := []struct {
		name string
		req  string
	}{
		{"usage_summary", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_summary","arguments":{"range":"today"}}}` + "\n"},
		{"usage_top", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"today","dim":"model"}}}` + "\n"},
		{"usage_changes", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"usage_changes","arguments":{"dim":"model"}}}` + "\n"},
		{"budget_status_usage_err", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}` + "\n"},
		{"budget_set", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","limit":1000}}}` + "\n"},
		{"budget_delete", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"budget_delete","arguments":{"span":"day"}}}` + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := call(t, st, bf, tc.req)
			result := res["result"].(map[string]any)
			if result["isError"] != true {
				t.Fatalf("expected isError=true, got %+v", res)
			}
			msg := toolText(t, res)
			if strings.Contains(msg, dir) {
				t.Errorf("%s leaked host directory %q in error: %q", tc.name, dir, msg)
			}
			if strings.Contains(msg, secretSnippet) {
				t.Errorf("%s leaked raw file content in error: %q", tc.name, msg)
			}
		})
	}

	// Verify budget_status when usage.json is valid and budgets.json is corrupt.
	t.Run("budget_status_budget_err", func(t *testing.T) {
		res := call(t, store.Open(""), bf, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
		result := res["result"].(map[string]any)
		if result["isError"] != true {
			t.Fatalf("expected isError=true, got %+v", res)
		}
		msg := toolText(t, res)
		if strings.Contains(msg, dir) || strings.Contains(msg, secretSnippet) {
			t.Errorf("budget_status leaked host path or file content: %q", msg)
		}
	})

	// Safe validation errors for budget_set and budget_delete must remain intact.
	t.Run("validation_errors_preserved", func(t *testing.T) {
		resSpan := call(t, st, bf, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"month","limit":100}}}`+"\n")
		if toolText(t, resSpan) != budget.ErrInvalidSpan.Error() {
			t.Errorf("budget_set invalid span = %q, want %q", toolText(t, resSpan), budget.ErrInvalidSpan.Error())
		}
		resLimit := call(t, st, bf, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","limit":0}}}`+"\n")
		if toolText(t, resLimit) != budget.ErrInvalidLimit.Error() {
			t.Errorf("budget_set invalid limit = %q, want %q", toolText(t, resLimit), budget.ErrInvalidLimit.Error())
		}
	})
}

func TestServeConcurrentToolCallsNoRace(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(dir)
	bf := budget.Open(dir)
	if _, err := st.Merge("m-a", []store.Bucket{
		{Minute: nowAt().Unix(), Model: "alpha", Launcher: "cli", Input: 500, Requests: 2},
	}, loc); err != nil {
		t.Fatal(err)
	}

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_summary","arguments":{"range":"today"}}}` + "\n",
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"budget_set","arguments":{"span":"day","model":"alpha","limit":1000}}}` + "\n",
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}` + "\n",
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"7d","dim":"model","n":3}}}` + "\n",
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		g := g
		wg.Go(func() {
			<-start
			for i := 0; i < 8; i++ {
				var out strings.Builder
				req := reqs[(g+i)%len(reqs)]
				if err := Serve(context.Background(), strings.NewReader(req), &out, st, bf, loc, nowAt); err != nil {
					t.Errorf("worker %d iter %d Serve: %v", g, i, err)
					return
				}
				var decoded map[string]any
				if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
					t.Errorf("worker %d iter %d invalid JSON %q: %v", g, i, out.String(), err)
				}
			}
		})
	}
	close(start)
	wg.Wait()
}
