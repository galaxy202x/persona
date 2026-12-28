package entry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Required test #4: when local session-provenance-rules.json is missing or invalid,
// loader fails closed (returns nil and logs a line) and unknown sessions never count as owner.
func TestProvenanceRulesMissingOrInvalidFailClosed(t *testing.T) {
	dir := t.TempDir()
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if got := LoadSessionProvenanceRules(dir, "", logf); got != nil {
		t.Fatalf("expected nil rules when file is missing, got %+v", got)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "fail-closed") {
		t.Fatalf("expected 1 fail-closed log on missing rules file, got %v", logs)
	}

	cls, reason := ClassifySessionStructural(SessionStructuralInput{
		SessionID: "host-a/ses-unknown",
		Title:     "Unmapped project discussion",
		Project:   "/custom/unmapped/folder",
	}, nil)
	if cls != "" || reason != "revoked_unverified_legacy" {
		t.Fatalf("unknown session without local rules = (%q, %q), want (\"\", \"revoked_unverified_legacy\")", cls, reason)
	}

	ev := Evidence{Source: SrcAgent, Ref: "agents/host-a/ses-unknown", Who: WhoSelf, Role: "user", Quote: "Keep builds clean"}
	if got := ClassifyOwnerQuote(ev, SessionQuoteHint{SessionClass: cls, StickyBy: reason}, ProfileDefault); got == OwnerQuoteDirect {
		t.Fatalf("unknown session without local rules must not classify as OwnerQuoteDirect: got %q", got)
	}

	// Corrupt JSON must also fail closed and log once.
	rulesPath := filepath.Join(dir, SessionProvenanceRulesFilename)
	if err := os.WriteFile(rulesPath, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs = nil
	if got := LoadSessionProvenanceRules(dir, "", logf); got != nil {
		t.Fatalf("expected nil rules on invalid JSON, got %+v", got)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "invalid_json") {
		t.Fatalf("expected invalid_json log, got %v", logs)
	}

	// Valid local rules file applies custom patterns and hot-reloads via loader.
	validJSON := `{"version":1,"worktree_ops_path_patterns":["/custom-ops/"],"dev_repo_path_patterns":["/custom-ws/"]}`
	if err := os.WriteFile(rulesPath, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := NewSessionProvenanceRulesLoader(dir, logf)
	rules := loader.Current()
	if rules == nil {
		t.Fatal("expected valid rules to load")
	}
	if c, r := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s1", Cwd: "/custom-ops/job"}, rules); c != SessionDispatchedTask || r != "worktree_ops_path" {
		t.Fatalf("custom ops rule = (%q, %q), want (dispatched_task, worktree_ops_path)", c, r)
	}
	if c, r := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s2", Cwd: "/custom-ws/app"}, rules); c != SessionCodingAgent || r != "dev_repo_path" {
		t.Fatalf("custom dev repo rule = (%q, %q), want (coding_agent, dev_repo_path)", c, r)
	}
	// R2-N4: modifying the rules file on disk hot-reloads on the next Current() call.
	updatedJSON := `{"version":1,"worktree_ops_path_patterns":["/custom-ops/","/hot-reloaded-ops/"],"dev_repo_path_patterns":["/custom-ws/"]}`
	if err := os.WriteFile(rulesPath, []byte(updatedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(rulesPath, future, future)
	if c, r := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s3", Cwd: "/hot-reloaded-ops/job"}, loader.Current()); c != SessionDispatchedTask || r != "worktree_ops_path" {
		t.Fatalf("R2-N4: hot-reloaded rules not applied: (%q, %q)", c, r)
	}
}

// M6.1, M7, F1, F2: strict loader errors on missing/corrupt files; F1 drops standalone scheduled/patrol;
// F2 drops bare /workspace/; M7 requires local personal_flow_path_patterns for personal flow spaces.
func TestProvenanceStrictRulesAndF1F2M7(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadSessionProvenanceRulesStrict(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected error for missing explicit rules file")
	}
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSessionProvenanceRulesStrict(badPath); err == nil {
		t.Fatal("expected error for unsupported rules version")
	}
	for _, title := range []string{"Review scheduled roadmap", "Patrol notes for park", "Daily digest discussion"} {
		if cls, _ := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s", Title: title}, nil); cls == SessionScheduled {
			t.Fatalf("F1 regression: title %q classified as scheduled", title)
		}
	}
	if cls, _ := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s", Title: "Cron nightly sync"}, nil); cls != SessionScheduled {
		t.Fatalf("cron title = %q, want scheduled", cls)
	}
	if cls, _ := ClassifySessionStructural(SessionStructuralInput{SessionID: "h/s", Cwd: "/home/demo/workspace/notes"}, nil); cls == SessionCodingAgent {
		t.Fatalf("F2 regression: bare /workspace/ classified as coding_agent")
	}
	flowIn := SessionStructuralInput{SessionID: "h/enkeep.ses_1", Cwd: "/home/demo/spaces/personal-journal"}
	if cls, _ := ClassifySessionStructural(flowIn, nil); cls == SessionDirectHuman {
		t.Fatalf("M7 regression: personal flow space matched without local rules")
	}
	rules, reason := ParseSessionProvenanceRules([]byte(`{"version":1,"personal_flow_path_patterns":["/spaces/personal-"]}`))
	if reason != "" || rules == nil {
		t.Fatalf("ParseSessionProvenanceRules failed: %s", reason)
	}
	if cls, r := ClassifySessionStructural(flowIn, rules); cls != SessionDirectHuman || r != "legacy_personal_flow_space" {
		t.Fatalf("personal flow with local rules = (%q, %q), want (direct_human, legacy_personal_flow_space)", cls, r)
	}
}

// M4.5 & M5: unified ResolveEvidenceSessionProvenance drives owner-quote, scene, channel, and untrusted checks.
func TestUnifiedEvidenceSessionProvenanceM4M5(t *testing.T) {
	unknownEv := Evidence{Source: SrcAgent, Ref: "agents/host-a/ses-brand-new", Day: "2026-12-20", Who: WhoSelf, Role: "user", Quote: "Test quote"}
	unknownHint := SessionQuoteHint{SessionClass: "", StickyBy: ReasonRevokedUnverifiedLegacy}
	if got := ClassifyOwnerQuote(unknownEv, unknownHint, ProfileDefault); got != OwnerQuoteNotOwner {
		t.Fatalf("M4.5: unknown live S3 classified as %q, want not_owner", got)
	}
	if !IsExcludedOwnerQuote(unknownEv, unknownHint, ProfileDefault) {
		t.Fatal("M4.5: unknown live S3 must be excluded")
	}

	revokedEv := Evidence{Source: SrcAgent, Ref: "agents/host-a/ses-revoked", Day: "2026-12-20", Who: WhoSelf, Role: "user", SessionClass: SessionDirectHuman, Authority: AuthDirectSelfStatement}
	revokedHint := SessionQuoteHint{SessionClass: "", StickyBy: ReasonRevokedUnverifiedLegacy}
	if p := ResolveEvidenceSessionProvenance(revokedEv, revokedHint); !p.Unverified || p.Class != "" {
		t.Fatalf("M5: revoked provenance = %+v, want Unverified=true Class=\"\"", p)
	}
	if ch := ChannelOfWithHint(revokedEv, UnitMeta{}, revokedHint); ch != ChannelDerived {
		t.Fatalf("M5: revoked channel = %q, want derived", ch)
	}
	if !IsUntrustedAgentEvidenceWithHint(revokedEv, revokedHint) {
		t.Fatal("M5: revoked evidence must be untrusted")
	}
	if sc := SceneTypeOfEvidenceWithHint(revokedEv, revokedHint); sc != "" {
		t.Fatalf("M5: revoked scene = %q, want empty", sc)
	}

	restoredEv := Evidence{Source: SrcAgent, Ref: "agents/host-a/enkeep.ses_restored", Day: "2026-12-20", Who: WhoSelf, Role: "user", SessionClass: "", Authority: AuthDirectSelfStatement}
	restoredHint := SessionQuoteHint{SessionClass: SessionDirectHuman, StickyBy: "legacy_personal_flow_space"}
	if ch := ChannelOfWithHint(restoredEv, UnitMeta{}, restoredHint); ch == ChannelDerived {
		t.Fatalf("M5: restored personal flow session stayed derived: %q", ch)
	}
	if IsUntrustedAgentEvidenceWithHint(restoredEv, restoredHint) {
		t.Fatal("M5: restored personal flow session must not be untrusted")
	}
	if sc := SceneTypeOfEvidenceWithHint(restoredEv, restoredHint); sc != SceneHumanSession {
		t.Fatalf("M5: restored scene = %q, want %q", sc, SceneHumanSession)
	}

	// M-2: single-row non-owner / managed SessionClass ALWAYS wins over session-level direct_human
	// across every shared caller (ResolveEvidenceSessionProvenance, ClassifyOwnerQuote, IsOwnerQuote,
	// ChannelOfWithHint, SceneTypeOfEvidenceWithHint, IsUntrustedAgentEvidenceWithHint).
	for _, tc := range []struct {
		name string
		src  string
		ref  string
		cls  SessionClass
	}{
		{"s1_dispatched", SrcAssistant, "chats/persona-u1", SessionDispatchedTask},
		{"s1_scheduled", SrcAssistant, "chats/persona-u1", SessionScheduled},
		{"s1_meta_dev", SrcAssistant, "chats/persona-u1", SessionMetaDev},
		{"s3_dispatched", SrcAgent, "agents/host-a/u1", SessionDispatchedTask},
		{"s2_scheduled", SrcAsk, "asks/u1", SessionScheduled},
	} {
		ev := Evidence{
			Source: tc.src, Ref: tc.ref, Day: "2026-12-20",
			Who: WhoSelf, Role: "user", Authority: AuthDirectSelfCorrection,
			SessionClass: tc.cls, Quote: "Single-row non-owner instruction.",
		}
		dhHint := SessionQuoteHint{SessionClass: SessionDirectHuman}
		p := ResolveEvidenceSessionProvenance(ev, dhHint)
		if !p.Managed || p.Class != tc.cls {
			t.Fatalf("M-2 (%s): ResolveEvidenceSessionProvenance = %+v, want Managed=true Class=%q", tc.name, p, tc.cls)
		}
		if got := ClassifyOwnerQuote(ev, dhHint, ProfileStrict); got != OwnerQuoteAutomated {
			t.Fatalf("M-2 (%s): ClassifyOwnerQuote(ProfileStrict) = %q, want automated", tc.name, got)
		}
		if IsOwnerQuote(ev, dhHint, ProfileStrict) || IsOwnerQuote(ev, dhHint, ProfileDefault) {
			t.Fatalf("M-2 (%s): IsOwnerQuote must reject single-row non-owner even when hint is direct_human", tc.name)
		}
		if sc := SceneTypeOfEvidenceWithHint(ev, dhHint); sc != "" {
			t.Fatalf("M-2 (%s): SceneTypeOfEvidenceWithHint = %q, want empty", tc.name, sc)
		}
	}

	// R2-M4: SessionMetaDev must be classified as managed/automated/excluded both with hint and with empty hint.
	metaEv := Evidence{Source: SrcAgent, Ref: "agents/host-a/ses-meta", Day: "2026-12-20", Who: WhoSelf, Role: "user", SessionClass: SessionMetaDev, Authority: AuthDirectSelfStatement, Quote: "Meta dev quote"}
	for name, hint := range map[string]SessionQuoteHint{
		"empty_hint": {},
		"meta_hint":  {SessionClass: SessionMetaDev, StickyBy: "worktree_meta_dev"},
	} {
		p := ResolveEvidenceSessionProvenance(metaEv, hint)
		if !p.Managed || p.Class != SessionMetaDev {
			t.Fatalf("R2-M4 (%s): provenance = %+v, want Managed=true Class=meta_dev", name, p)
		}
		if got := ClassifyOwnerQuote(metaEv, hint, ProfileDefault); got != OwnerQuoteAutomated {
			t.Fatalf("R2-M4 (%s): ClassifyOwnerQuote = %q, want automated", name, got)
		}
		if !IsAutomatedOwnerQuote(metaEv, hint, ProfileDefault) || !IsExcludedOwnerQuote(metaEv, hint, ProfileDefault) {
			t.Fatalf("R2-M4 (%s): meta_dev must be automated and excluded", name)
		}
		if sc := SceneTypeOfEvidenceWithHint(metaEv, hint); sc != "" {
			t.Fatalf("R2-M4 (%s): SceneTypeOfEvidenceWithHint = %q, want empty", name, sc)
		}
	}

	// Meta-dev self-correction exception must still reject all Persona relay/notice signals
	// shared via isPersonaDispatchedHint (FirstMsgOrigin="notice", FirstMsgRelay="persona"|"persona_strong").
	metaCorr := Evidence{
		Source: SrcAgent, Ref: "agents/host-a/ses-meta-corr", Day: "2026-12-20",
		Who: WhoSelf, Role: "user", SessionClass: SessionMetaDev,
		Authority: AuthDirectSelfCorrection, Quote: "Explicit user correction in meta dev",
	}
	if IsUntrustedAgentEvidenceWithHint(metaCorr, SessionQuoteHint{SessionClass: SessionMetaDev}) {
		t.Fatal("plain meta_dev AuthDirectSelfCorrection without Persona dispatch markers should remain trusted")
	}
	for name, hint := range map[string]SessionQuoteHint{
		"by_persona":           {SessionClass: SessionMetaDev, ByPersona: true},
		"first_msg_notice":     {SessionClass: SessionMetaDev, FirstMsgOrigin: "notice"},
		"first_msg_notice_cap": {SessionClass: SessionMetaDev, FirstMsgOrigin: " NOTICE "},
		"relay_persona":        {SessionClass: SessionMetaDev, FirstMsgRelay: "persona"},
		"relay_persona_strong": {SessionClass: SessionMetaDev, FirstMsgRelay: "persona_strong"},
	} {
		if !IsUntrustedAgentEvidenceWithHint(metaCorr, hint) {
			t.Fatalf("meta_dev relay (%s): AuthDirectSelfCorrection must be rejected as untrusted", name)
		}
	}
}
