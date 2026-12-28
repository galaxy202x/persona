package sessioncache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDeltaRestart(t *testing.T) {
	const refused = `{"delivered":"none"}`
	warm := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name, extra, data   string
		until               time.Time
		successAt, attempts int
		cancel              bool
	}{
		{"attaches after two refusals", "", refused, warm, 3, 3, false},
		{"still offline", "", refused, warm, 0, 4, false},
		{"latest", "latest", refused, warm, 0, 1, false},
		{"strict", "strict_read", refused, warm, 0, 1, false},
		{"history", "before_seq", refused, warm, 0, 1, false},
		{"fold", "through_seq", refused, warm, 0, 1, false},
		{"cold machine", "", refused, time.Time{}, 0, 1, false},
		{"expired", "", refused, time.Now().Add(-time.Minute), 0, 1, false},
		{"unknown delivery", "", "{}", warm, 0, 1, false},
		{"delivered", "", "{\"delivered\":\"yes\"}", warm, 0, 1, false},
		{"quarantine", "", `{"delivered":"none","reason":"runtime_quarantined"}`, warm, 0, 1, false},
		{"cancelled", "", refused, warm, 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			params := map[string]any{"session_id": "s1", "after_seq": 7, "lazy_images": true}
			if tc.extra == "latest" {
				delete(params, "after_seq")
			} else if tc.extra != "" {
				params[tc.extra] = true
			}
			away := &rpc.Error{Code: "runtime_away", Data: json.RawMessage(tc.data)}
			calls := 0
			page, err := ReadItemsPage(ctx, params, tc.until, func(c context.Context, method string, in, out any) error {
				calls++
				if method != "session.items" || c != ctx || in.(map[string]any)["session_id"] != "s1" || tc.extra != "latest" && in.(map[string]any)["after_seq"] != 7 {
					t.Fatal("changed delta request")
				}
				p := out.(*Page)
				if p.fallback {
					t.Fatal("reused partial reply")
				}
				if tc.cancel {
					cancel()
				}
				if calls == tc.successAt {
					p.moreAfter = true
					return nil
				}
				p.fallback = true
				return away
			})
			if calls != tc.attempts {
				t.Fatalf("attempts: got %d, want %d", calls, tc.attempts)
			}
			if tc.successAt > 0 {
				if err != nil || !page.MoreAfter() {
					t.Fatalf("missing recovered page: %v", err)
				}
			} else if err != away {
				t.Fatalf("lost refusal: %v", err)
			}
		})
	}
}
