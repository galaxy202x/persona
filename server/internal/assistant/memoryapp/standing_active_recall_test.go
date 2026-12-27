package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingRespectsActiveRecallSwitchAndBudget(t *testing.T) {
	entries := []proto.AssistantEntry{
		{ID: ExtensionEntryIDPrefix + "s-1", Text: "Always keep deployment notes concise"},
		{ID: ExtensionEntryIDPrefix + "s-2", Text: "Verify rollback readiness before release"},
	}

	cases := []struct {
		name         string
		recallEnv    string
		activeEnv    string
		wantActiveOn bool
	}{
		{name: "both unset", recallEnv: "", activeEnv: "", wantActiveOn: false},
		{name: "recall false active unset", recallEnv: "false", activeEnv: "", wantActiveOn: false},
		{name: "recall true active false", recallEnv: "true", activeEnv: "false", wantActiveOn: false},
		{name: "recall 1 active 0", recallEnv: "1", activeEnv: "0", wantActiveOn: false},
		{name: "recall true active unset", recallEnv: "true", activeEnv: "", wantActiveOn: true},
		{name: "recall false active true", recallEnv: "false", activeEnv: "true", wantActiveOn: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(memrecall.EnvMemoryRecall, tc.recallEnv)
			t.Setenv(memrecall.EnvMemoryActiveRecall, tc.activeEnv)

			for _, lang := range []string{"", "English", "日本語"} {
				section, kept := Standing(entries, lang, 2048)
				if len(kept) != len(entries) {
					t.Fatalf("lang=%q kept = %d, want %d", lang, len(kept), len(entries))
				}
				if tc.wantActiveOn {
					if !strings.Contains(section, "decisions_query") || !strings.Contains(section, "query") {
						t.Fatalf("lang=%q active-on section missing decisions_query/query: %q", lang, section)
					}
					if strings.Contains(section, "kb_search") {
						t.Fatalf("lang=%q active-on section unexpectedly points to kb_search: %q", lang, section)
					}
				} else {
					if !strings.Contains(section, "kb_search") || !strings.Contains(section, "kb_get") {
						t.Fatalf("lang=%q active-off section missing kb_search/kb_get: %q", lang, section)
					}
					if strings.Contains(strings.ToLower(section), "decisions_query") || strings.Contains(strings.ToLower(section), "query") {
						t.Fatalf("lang=%q active-off section must not mention decisions_query/query: %q", lang, section)
					}
				}

				// Tight budget must still fit strictly within the limit after accounting for the active-state header.
				tightLimit := len(section) - 5
				tightSection, tightKept := Standing(entries, lang, tightLimit)
				if len(tightSection) > tightLimit {
					t.Fatalf("lang=%q len(tightSection)=%d exceeded limit %d", lang, len(tightSection), tightLimit)
				}
				if len(tightKept) != 1 {
					t.Fatalf("lang=%q tightKept = %d, want 1", lang, len(tightKept))
				}
			}
		})
	}
}
