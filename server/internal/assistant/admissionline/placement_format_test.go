package admissionline

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPlacementFormatHelpers(t *testing.T) {
	cands := []PlacementCandidateView{
		NewPlacementCandidateView("worker-offline", "OfflineBox", []PlacementHitView{NewPlacementHitView("offline", nil)}),
		NewPlacementCandidateView("worker-online", "OnlineBox", []PlacementHitView{
			NewPlacementHitView("os_mismatch", i18n.Args{"actual": "linux", "required": "darwin"}),
			NewPlacementHitView("launcher_missing", i18n.Args{"launcher": "codex"}),
			NewPlacementHitView(DedicatedHitKey, i18n.Args{"capabilities": "gpu"}),
			NewPlacementHitView(FreeDiskUnknownKey, i18n.Args{"limit": "20.0 GiB"}),
			NewPlacementHitView("pipeline_stage_incompatible", i18n.Args{"stage": 2, "role": "@review", "reason": "loopback only"}),
		}),
	}

	msg := FormatPlacementNoMatch(i18n.En, cands)
	if !strings.HasPrefix(msg, "OnlineBox:") || !strings.Contains(msg, "OfflineBox:") || !strings.Contains(msg, "dedicated to capabilities (gpu)") || !strings.Contains(msg, "20.0 GiB") || !strings.Contains(msg, "pipeline stage 2 (@review) unavailable: loopback only") {
		t.Fatalf("FormatPlacementNoMatch = %q, want online before offline with dedicated, unknown-disk, and pipeline stage reasons", msg)
	}

	diag := FormatPlacementDiagnosticLog(cands)
	wantDiag := "worker-offline[offline] worker-online[os_mismatch(actual=linux,required=darwin),launcher_missing(launcher=codex),dedicated_machine(capabilities=gpu),assistant-tasks.admission_disk_unknown(limit=20.0 GiB),pipeline_stage_incompatible(reason=loopback only,role=@review,stage=2)]"
	if diag != wantDiag {
		t.Fatalf("FormatPlacementDiagnosticLog = %q, want %q", diag, wantDiag)
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text := PlacementHitText(lang, NewPlacementHitView("pipeline_stage_incompatible", i18n.Args{"stage": 3, "role": "@audit", "reason": "http://127.0.0.1:8088"}))
		if !strings.Contains(text, "3") || !strings.Contains(text, "@audit") || !strings.Contains(text, "http://127.0.0.1:8088") {
			t.Errorf("PlacementHitText(%s) = %q, want stage, role, and reason", lang, text)
		}
		for _, key := range []string{"candidate_cooldown", "workspace_prepared"} {
			got := PlacementHitText(lang, NewPlacementHitView(key, nil))
			if got == "" || got == key || strings.Contains(got, "assistant-tasks.") || strings.ContainsAny(got, "{}") {
				t.Errorf("PlacementHitText(%s, %q) = %q, want localized text", lang, key, got)
			}
		}
	}
}
