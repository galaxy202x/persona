package db

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"
)

// Read the manager's JSON in the node's shape, including snapshots from peers that omit the binding.
type readonlyState struct {
	Dispatch bool   `json:"dispatch_readonly,omitempty"`
	Runtime  string `json:"enforce_readonly_runtime,omitempty"`
	Sandbox  bool   `json:"enforce_readonly_os_sandbox,omitempty"`
}

func TestNodeReadonlyPersistsAndLatches(t *testing.T) {
	d, ctx := open(t), t.Context()
	put := func(id, raw string, want readonlyState) {
		t.Helper()
		var s NodeSession
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		if err := d.PutNodeSession(ctx, "box", id, s); err != nil {
			t.Fatal(err)
		}
		rows, err := d.NodeSessions(ctx, "box")
		if err != nil {
			t.Fatal(err)
		}
		row, ok := rows[id]
		var got readonlyState
		if err := json.Unmarshal(sessionProjectionJSON(t, row), &got); err != nil || !ok || got != want {
			t.Errorf("%s after %s: got %+v (found %v, error %v), want %+v", id, raw, got, ok, err, want)
		}
	}
	const legacy = `{"launcher":"claude","app_mode":"plan"}`
	locked := readonlyState{Dispatch: true}
	put("builtin", legacy, readonlyState{})
	put("builtin", `{"dispatch_readonly":true}`, locked)
	put("builtin", legacy, locked)
	put("builtin", `{"dispatch_readonly":false}`, locked)
	bound := readonlyState{Dispatch: true, Runtime: "agy", Sandbox: true}
	put("external", `{"dispatch_readonly":true,"enforce_readonly_runtime":"agy","enforce_readonly_os_sandbox":true}`, bound)
	put("external", legacy, bound)
	put("external", `{"enforce_readonly_runtime":"other"}`, bound)
	bound.Sandbox = false
	put("external", `{"enforce_readonly_runtime":"agy"}`, bound)
	put("external", `{"enforce_readonly_runtime":"agy","enforce_readonly_os_sandbox":true}`, bound)
	put("ordinary", legacy, readonlyState{})
}

func TestMergeNodeReadonly(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var merged NodeSession
		var want readonlyState
		for range rapid.IntRange(1, 8).Draw(rt, "puts") {
			next := readonlyState{
				Dispatch: rapid.Bool().Draw(rt, "dispatch"),
				Runtime:  rapid.SampledFrom([]string{"", "agy", "external"}).Draw(rt, "runtime"),
			}
			next.Sandbox = next.Runtime != "" && rapid.Bool().Draw(rt, "sandbox")
			want.Dispatch = want.Dispatch || next.Dispatch
			if want.Runtime == "" {
				want.Runtime, want.Sandbox = next.Runtime, next.Sandbox
			} else if next.Runtime == want.Runtime && !next.Sandbox {
				want.Sandbox = false
			}
			raw, _ := json.Marshal(next)
			var newer NodeSession
			if err := json.Unmarshal(raw, &newer); err != nil {
				rt.Fatal(err)
			}
			MergeNodeSession(&newer, merged)
			merged = newer
			raw, _ = json.Marshal(merged)
			var got readonlyState
			if err := json.Unmarshal(raw, &got); err != nil || got != want {
				rt.Fatalf("merged %+v, want %+v (error %v)", got, want, err)
			}
		}
	})
}
