package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleReceiptNudgeGoldens(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			got := RenderRoleReceiptNudge(RoleReceiptNudgePrompt{Language: lang, Index: 2, Total: 3, Role: "@dev", Kind: "implement",
				Attempt: 1, Max: 2, Commit: true, Summary: true})
			path := filepath.Join("testdata", "role_receipt_nudge."+lang+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("%s differs from golden:\n%s", lang, got)
			}
			for _, required := range []string{"stage 2/3", "@dev", "implement", "reminder 1 of 2", "report_to_supervisor", "commit SHA"} {
				if !strings.Contains(got, required) {
					t.Fatalf("missing %q in %q", required, got)
				}
			}
		})
	}
}

func TestRoleSupervisorHandoffGoldens(t *testing.T) {
	for _, locale := range directLanguages {
		t.Run(locale.name, func(t *testing.T) {
			got := RenderRoleSupervisorHandoff(RoleSupervisorHandoffPrompt{
				Language: locale.lang, TaskID: "task_booking", Title: "Check the itinerary", Index: 1, Number: 2, Total: 3,
				StageID: "check_dates", Role: "@review", Note: "Check the return date.", Round: 1, Verdict: true, Commit: true,
				Head: "0123456789abcdef0123456789abcdef01234567",
			})
			checkDirectGolden(t, "role_supervisor_handoff."+locale.name, got)
			checkDirectGolden(t, "role_supervisor_handoff_not_started."+locale.name, RenderRoleSupervisorHandoff(RoleSupervisorHandoffPrompt{
				Language: locale.lang, TaskID: "task_booking", Title: "Check the itinerary", Index: 1, Number: 2, Total: 3,
				StageID: "check_dates", Role: "@review", Round: 1, Verdict: true, Commit: true, NotStarted: true, Why: "No Agent on this computer can be held to read-only work.",
				Head: "0123456789abcdef0123456789abcdef01234567",
			}))
		})
	}
}
