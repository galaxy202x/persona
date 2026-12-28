package nodekit

import (
	"encoding/json"
	"os/exec"
	"testing"
)

// A child of the shell that keeps the output open does not hide the version the shell printed.
func TestClaudeProbeResultReadsPastAChildHoldingTheOutput(t *testing.T) {
	missing := func([]string, bool) string { t.Error("asked whether claude is missing"); return "" }
	if v, gone := ClaudeProbeResult([]byte("2.1.322 (Claude Code)\n"), exec.ErrWaitDelay, false, missing); v != "2.1.322" || gone {
		t.Errorf("(%q, %v), want 2.1.322 and not missing", v, gone)
	}
}

func TestClearContentTaintExact(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"exact true", `{"session_id":"s","clear_content_taint":true}`, true},
		{"exact false", `{"session_id":"s","clear_content_taint":false}`, false},
		{"uppercase spoof", `{"session_id":"s","CLEAR_CONTENT_TAINT":true}`, false},
		{"mixed case spoof", `{"session_id":"s","Clear_Content_Taint":true}`, false},
		{"duplicate key spoof", `{"clear_content_taint":true,"CLEAR_CONTENT_TAINT":true}`, false},
		{"duplicate exact key", `{"clear_content_taint":true,"clear_content_taint":true}`, false},
		{"nested does not count", `{"nested":{"clear_content_taint":true}}`, false},
		{"empty", ``, false},
		{"malformed", `{`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClearContentTaintExact(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("ClearContentTaintExact(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
