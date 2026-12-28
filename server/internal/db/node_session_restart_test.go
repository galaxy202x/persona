package db

import (
	"encoding/json"
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// The manager coalesces pending puts and separately merges against the saved row.
// On both paths a key that an older node omitted is a cleared value, except that a segment epoch never moves back.
func TestNodeSessionRestartFields(t *testing.T) {
	d, ctx := open(t), t.Context()
	for _, tc := range []struct{ key, initial, omitted, update, want, final string }{
		{"is_main", "true", "false", "false", "false", "true"},
		{"plan_then", `"default"`, `""`, `""`, `""`, `"acceptEdits"`},
		{"task_execution", "true", "false", "false", "false", "true"},
		{"desktop_import_plan", "true", "false", "false", "false", "true"},
		{"retired_at_epoch", "10", "10", "4", "10", "30"},
		{"min_segment_epoch", "20", "20", "6", "20", "40"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var pending NodeSession
			put := func(value, want string) {
				t.Helper()
				var next NodeSession
				if value != "" {
					raw := fmt.Sprintf(`{%q:%s}`, tc.key, value)
					if err := json.Unmarshal([]byte(raw), &next); err != nil {
						t.Fatal(err)
					}
				}
				if err := d.PutNodeSession(ctx, "box", tc.key, next); err != nil {
					t.Fatal(err)
				}
				rows, err := d.NodeSessions(ctx, "box")
				if err != nil {
					t.Fatal(err)
				}
				MergeNodeSession(&next, pending)
				pending = next
				for path, state := range map[string]NodeSession{"stored": rows[tc.key], "pending": pending} {
					var got map[string]json.RawMessage
					if err := json.Unmarshal(sessionProjectionJSON(t, state), &got); err != nil {
						t.Fatal(err)
					}
					if string(got[tc.key]) != want {
						t.Fatalf("%s %s after put %q: got %s, want %s", path, tc.key, value, got[tc.key], want)
					}
				}
			}
			put(tc.initial, tc.initial)
			put("", tc.omitted) // an older node cleared it
			put(tc.initial, tc.initial)
			put(tc.update, tc.want)
			put("", tc.want)
			put(tc.final, tc.final)
		})
	}
}

// Generate independently omitted fields, including snapshots that interleave
// newer segment epochs with clears of another field.
func TestMergeNodeSessionRestartFields(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var pending NodeSession
		want := make(map[string]any)
		for range rapid.IntRange(1, 10).Draw(t, "puts") {
			put := make(map[string]any)
			for _, key := range []string{"is_main", "task_execution", "desktop_import_plan", "plan_then", "retired_at_epoch", "min_segment_epoch"} {
				if !rapid.Bool().Draw(t, "include "+key) {
					switch key {
					case "retired_at_epoch", "min_segment_epoch":
					case "plan_then":
						want[key] = ""
					default:
						want[key] = false
					}
					continue
				}
				switch key {
				case "retired_at_epoch", "min_segment_epoch":
					epoch := rapid.Int64Range(1, 100).Draw(t, key)
					put[key] = epoch
					old, _ := want[key].(int64)
					want[key] = max(old, epoch)
				case "plan_then":
					put[key] = rapid.SampledFrom([]string{"", "default", "acceptEdits"}).Draw(t, key)
					want[key] = put[key]
				default:
					put[key] = rapid.Bool().Draw(t, key)
					want[key] = put[key]
				}
			}
			var next NodeSession
			raw, _ := json.Marshal(put)
			if err := json.Unmarshal(raw, &next); err != nil {
				t.Fatal(err)
			}
			MergeNodeSession(&next, pending)
			pending = next
			raw, _ = json.Marshal(pending)
			var got map[string]json.RawMessage
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			for key, value := range want {
				expected, _ := json.Marshal(value)
				if string(got[key]) != string(expected) {
					t.Fatalf("after %v: %s=%s, want %s", put, key, got[key], expected)
				}
			}
		}
	})
}
