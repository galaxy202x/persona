package sessioncache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestInputIndexRestart(t *testing.T) {
	const refused = `{"delivered":"none"}`
	warm := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name, data               string
		until                    time.Time
		full, strict, persistent bool
		calls                    int
	}{
		{"attached", refused, warm, false, false, false, 2},
		{"still away", refused, warm, false, false, true, 2},
		{"first install", refused, time.Time{}, false, false, false, 1},
		{"expired", refused, time.Now().Add(-time.Minute), false, false, false, 1},
		{"strict", refused, warm, false, true, false, 1},
		{"with excerpts", refused, warm, true, false, false, 1},
		{"unspecified", `{}`, warm, false, false, false, 1},
		{"quarantined", `{"delivered":"none","reason":"runtime_quarantined"}`, warm, false, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"session_id": "s1", "user_inputs": true, "meta_only": !tc.full, "strict_read": tc.strict}
			calls := 0
			away := &rpc.Error{Code: "runtime_away", Message: "reconnecting", Data: json.RawMessage(tc.data)}
			index, err := ReadInputIndex(t.Context(), params, tc.until, func(_ context.Context, method string, p, out any) error {
				calls++
				if method != "session.items" || p.(map[string]any)["session_id"] != "s1" {
					t.Fatal("wrong request")
				}
				if calls == 1 || tc.persistent {
					return away
				}
				return json.Unmarshal([]byte(`{"total":1,"inputs":[{"id":"input-1#0","seq":7,"preview":"excerpt"}]}`), out)
			})
			if calls != tc.calls {
				t.Fatalf("got %d calls, want %d", calls, tc.calls)
			}
			if tc.calls == 2 && !tc.persistent {
				if err != nil || len(index.Inputs) != 1 || index.Inputs[0].Preview != "" {
					t.Fatalf("metadata: %#v, %v", index, err)
				}
			} else if err != away {
				t.Fatalf("lost refusal: %v", err)
			}
		})
	}
}

func TestInputIndexRestartCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	_, err := ReadInputIndex(ctx, map[string]any{"meta_only": true}, time.Now().Add(time.Minute), func(_ context.Context, _ string, _, _ any) error {
		calls++
		cancel()
		return &rpc.Error{Code: "runtime_away", Data: json.RawMessage(`{"delivered":"none"}`)}
	})
	if err == nil || calls != 1 {
		t.Fatalf("canceled read: %d attempts, %v", calls, err)
	}
}
