package approvaldurable

import (
	"testing"
	"time"
)

func TestIsConsumedInline(t *testing.T) {
	const prefix = "approval-result-"
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	matches := func(digest string, _ time.Time) bool { return digest == "fp" }
	cases := []struct {
		name         string
		id, from     string
		continuation bool
		digest       string
		want         bool
	}{
		{"matching continuation", "id1", prefix + "id1", true, "fp", true},
		{"different grant", "id1", prefix + "id2", true, "fp", false},
		{"not a continuation", "id1", prefix + "id1", false, "fp", false},
		{"different digest", "id1", prefix + "id1", true, "other", false},
		{"unrelated from", "id1", "conversation_send", true, "fp", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsConsumedInline(prefix, tc.id, tc.from, tc.continuation, tc.digest, at, matches); got != tc.want {
				t.Fatalf("IsConsumedInline = %v, want %v", got, tc.want)
			}
		})
	}
}
