package dispatchcap

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPermissionTierParseAndNormalize(t *testing.T) {
	for _, want := range []string{TierDefault, TierAcceptEdits, TierAuto, TierFullAccess} {
		got, ok := ParsePermissionTier(want)
		if !ok || got != want {
			t.Fatalf("ParsePermissionTier(%q) = (%q, %v), want (%q, true)", want, got, ok, want)
		}
		if LegacyPermissionModeNormalized(want) {
			t.Fatalf("canonical tier %q should not be marked legacy", want)
		}
	}

	cases := []struct {
		raw        string
		want       string
		wantValid  bool
		wantLegacy bool
	}{
		{"", TierDefault, false, false},
		{"unknown", TierDefault, false, false},
		{"default", TierDefault, true, false},
		{"acceptEdits", TierAcceptEdits, true, false},
		{"auto", TierAuto, true, false},
		{"bypassPermissions", TierFullAccess, true, false},
		{"plan", TierDefault, true, true},
		{"guided", TierDefault, true, true},
		{"model_led", TierDefault, true, true},
		{"MODEL_LED", TierDefault, true, true},
		{"autonomous", TierFullAccess, true, true},
		{"bypass", TierFullAccess, false, false},
		{"danger", TierFullAccess, false, false},
	}
	for _, tc := range cases {
		if got := NormalizePermissionTier(tc.raw); got != tc.want {
			t.Errorf("NormalizePermissionTier(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if got := ValidPermissionTierInput(tc.raw); got != tc.wantValid {
			t.Errorf("ValidPermissionTierInput(%q) = %v, want %v", tc.raw, got, tc.wantValid)
		}
		if got := LegacyPermissionModeNormalized(tc.raw); got != tc.wantLegacy {
			t.Errorf("LegacyPermissionModeNormalized(%q) = %v, want %v", tc.raw, got, tc.wantLegacy)
		}
	}
}

func TestResolveGlobalTierPrecedenceAndFailClosed(t *testing.T) {
	cases := []struct {
		name              string
		explicitTier      string
		legacyDefaultMode string
		legacyOrchPolicy  string
		want              string
	}{
		{"fresh_unset", "", "", "", TierDefault},
		{"explicit_default_overrides_legacy_autonomous", "default", "bypassPermissions", "autonomous", TierDefault},
		{"explicit_acceptEdits_overrides_legacy_bypass", "acceptEdits", "bypassPermissions", "guided", TierAcceptEdits},
		{"explicit_auto_overrides_legacy_bypass", "auto", "bypassPermissions", "guided", TierAuto},
		{"explicit_full_overrides_legacy_guided", "bypassPermissions", "default", "guided", TierFullAccess},
		{"legacy_autonomous_without_explicit", "", "default", "autonomous", TierFullAccess},
		{"legacy_bypass_with_guided_does_not_claim_full_access", "", "bypassPermissions", "guided", TierDefault},
		{"legacy_bypass_with_empty_orch_does_not_claim_full_access", "", "bypassPermissions", "", TierDefault},
		{"legacy_bypass_with_autonomous_preserves_full_access", "", "bypassPermissions", "autonomous", TierFullAccess},
		{"legacy_auto_without_explicit", "", "auto", "guided", TierAuto},
		{"legacy_acceptEdits_preserves_acceptEdits", "", "acceptEdits", "guided", TierAcceptEdits},
		{"legacy_plan_normalizes_to_default", "", "plan", "guided", TierDefault},
		{"legacy_model_led_normalizes_to_default", "", "", "model_led", TierDefault},
		{"corrupt_explicit_falls_back_safely", "garbage", "", "", TierDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveGlobalTier(tc.explicitTier, tc.legacyDefaultMode, tc.legacyOrchPolicy); got != tc.want {
				t.Fatalf("ResolveGlobalTier(%q, %q, %q) = %q, want %q",
					tc.explicitTier, tc.legacyDefaultMode, tc.legacyOrchPolicy, got, tc.want)
			}
		})
	}
}

func TestDeriveGlobalEffects(t *testing.T) {
	def := DeriveGlobalEffects(TierDefault)
	if def.OrchestrationPolicy() != "guided" || def.AutoApproveReversibleSettings() || def.ParkWatchAutoApprove() || def.DefaultPermissionMode() != "default" {
		t.Fatalf("unexpected default effects: %+v", def)
	}
	edits := DeriveGlobalEffects(TierAcceptEdits)
	if edits.OrchestrationPolicy() != "guided" || edits.AutoApproveReversibleSettings() || edits.ParkWatchAutoApprove() || edits.DefaultPermissionMode() != "acceptEdits" {
		t.Fatalf("unexpected acceptEdits effects: %+v", edits)
	}
	auto := DeriveGlobalEffects(TierAuto)
	if auto.OrchestrationPolicy() != "guided" || !auto.AutoApproveReversibleSettings() || auto.ParkWatchAutoApprove() || auto.DefaultPermissionMode() != "auto" {
		t.Fatalf("unexpected auto effects: %+v", auto)
	}
	full := DeriveGlobalEffects(TierFullAccess)
	if full.OrchestrationPolicy() != "autonomous" || !full.AutoApproveReversibleSettings() || !full.ParkWatchAutoApprove() || full.DefaultPermissionMode() != "bypassPermissions" {
		t.Fatalf("unexpected full-access effects: %+v", full)
	}
	// Unknown tier fails closed to default.
	bad := DeriveGlobalEffects("unknown")
	if bad != def {
		t.Fatalf("unknown tier effects = %+v, want %+v", bad, def)
	}
}

func TestMapTierForAgentDeterministicAndNeverEscalates(t *testing.T) {
	cases := []struct {
		purpose      string
		agent        string
		listed       proto.PermissionModeSet
		tier         string
		wantMode     string
		wantFallback bool
		wantReason   string
	}{
		{"", "claude", 0, TierDefault, "default", false, ""},
		{"", "claude", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{"", "claude", 0, TierAuto, "auto", false, ""},
		{"", "claude", 0, TierFullAccess, "bypassPermissions", false, ""},
		{"", "codex", 0, TierDefault, "default", false, ""},
		{"", "codex", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{"", "codex", 0, TierAuto, "auto", false, ""},
		{"", "codex", 0, TierFullAccess, "bypassPermissions", false, ""},
		{"", "cursor", 0, TierDefault, "default", false, ""},
		{"", "cursor", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{"", "cursor", 0, TierAuto, "default", true, "auto_fallback_to_default"},
		{"", "cursor", 0, TierFullAccess, "bypassPermissions", false, ""},
		{"", "agy", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{"", "agy", 0, TierAuto, "auto", false, ""},
		{PurposeAgent, "agy", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{PurposeAgent, "agy", 0, TierAuto, "default", true, "inbox_auto_fallback_to_default"},
		{PurposeAgent, "agy", 0, TierFullAccess, "bypassPermissions", false, ""},
		{"", "pi", 0, TierFullAccess, "", true, "runtime_no_permission_mode"},
		{"", "pi", proto.PermissionModeSetOf("default", "plan", "bypassPermissions"), TierFullAccess, "bypassPermissions", false, ""},
		{"", "pi", proto.PermissionModeSetOf("default", "plan", "bypassPermissions"), TierAuto, "default", true, "auto_fallback_to_default"},
		{"", "pi", proto.PermissionModeSetOf("default", "plan", "bypassPermissions"), TierAcceptEdits, "default", true, "accept_edits_fallback_to_default"},
		{"", "omp", 0, TierFullAccess, "", true, "runtime_no_permission_mode"},
		{"agent.new", "traex", 0, TierFullAccess, "", true, "runtime_no_permission_mode"},
		{PurposeMain, "traex", 0, TierAcceptEdits, "acceptEdits", false, ""},
		{PurposeMain, "traex", 0, TierAuto, "auto", false, ""},
		{PurposeMain, "traex", 0, TierFullAccess, "bypassPermissions", false, ""},
		// Narrowed runtime-listed mode set: acceptEdits and auto fall back to default, never escalate to bypassPermissions.
		{"", "codex", proto.PermissionModeSetOf("default", "bypassPermissions"), TierAcceptEdits, "default", true, "accept_edits_fallback_to_default"},
		{"", "codex", proto.PermissionModeSetOf("default", "bypassPermissions"), TierAuto, "default", true, "auto_fallback_to_default"},
		// Narrowed runtime-listed mode set without bypassPermissions: full falls back to default.
		{"", "codex", proto.PermissionModeSetOf("default"), TierFullAccess, "default", true, "full_access_fallback_to_default"},
		// Listed only plan: full cannot escalate or run unsupported mode -> empty mode.
		{"", "codex", proto.PermissionModeSetOf("plan"), TierFullAccess, "", true, "mode_not_listed"},
	}
	for _, tc := range cases {
		got := MapTierForAgent(tc.purpose, tc.agent, tc.listed, tc.tier)
		if got.Mode() != tc.wantMode || got.Fallback() != tc.wantFallback || got.Reason() != tc.wantReason {
			t.Errorf("MapTierForAgent(%q, %q, %v, %q) = %+v, want {mode:%q fallback:%v reason:%q}",
				tc.purpose, tc.agent, tc.listed.List(), tc.tier, got, tc.wantMode, tc.wantFallback, tc.wantReason)
		}
	}
	if got := CursorModeForTier(TierAcceptEdits); got != "acceptEdits" {
		t.Fatalf("CursorModeForTier(acceptEdits) = %q, want acceptEdits", got)
	}
	if got := CursorModeForTier(TierAuto); got != proto.ModeDefault {
		t.Fatalf("CursorModeForTier(auto) = %q, want default", got)
	}
	if got := CursorModeForTier(TierFullAccess); got != proto.ModeBypass {
		t.Fatalf("CursorModeForTier(bypassPermissions) = %q, want bypassPermissions", got)
	}
}

func TestPermissionTierPropertyInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.OneOf(
			rapid.SampledFrom([]string{"", "default", "auto", "bypassPermissions", "acceptEdits", "plan", "guided", "model_led", "autonomous", "unknown", "bypass", "danger"}),
			rapid.String(),
		).Draw(t, "raw")
		tier := NormalizePermissionTier(raw)
		if !slices.Contains(PermissionTiers, tier) {
			t.Fatalf("NormalizePermissionTier(%q) produced non-canonical tier %q", raw, tier)
		}
		if RequiresOwnerConfirmation(tier) != (tier == TierFullAccess) {
			t.Fatalf("RequiresOwnerConfirmation(%q) mismatch", tier)
		}
		agent := rapid.SampledFrom([]string{"", "claude", "codex", "agy", "cursor", "pi", "omp", "traex", "custom"}).Draw(t, "agent")
		purpose := rapid.SampledFrom([]string{"", "agent.new", PurposeMain, PurposeAgent, PurposeSupervise}).Draw(t, "purpose")
		listedBits := rapid.Uint8Range(0, (1<<uint(len(proto.PermissionModes)))-1).Draw(t, "listed")
		listed := proto.PermissionModeSet(listedBits)

		res := MapTierForAgent(purpose, agent, listed, tier)
		// Security invariant: mapping a non-full-access tier must NEVER escalate to bypassPermissions.
		if tier != TierFullAccess && res.Mode() == proto.ModeBypass {
			t.Fatalf("escalation detected: tier=%q agent=%q purpose=%q listed=%v -> %+v",
				tier, agent, purpose, listed.List(), res)
		}
		// Soundness invariant: any non-empty mapped mode must be supported by the agent/purpose.
		if res.Mode() != "" && !PermissionModeSupportedForPurpose(purpose, agent, listed, res.Mode()) {
			t.Fatalf("unsupported mapped mode: tier=%q agent=%q purpose=%q listed=%v -> %+v",
				tier, agent, purpose, listed.List(), res)
		}
		// Monotonicity invariant: mapped mode rank never exceeds requested tier rank.
		if res.Mode() != "" {
			gotRank, ok := PermissionModeRank(res.Mode())
			wantRank, _ := PermissionModeRank(tier)
			if !ok || gotRank > wantRank {
				t.Fatalf("rank widened: tier=%q (%d) -> mode=%q (%d)", tier, wantRank, res.Mode(), gotRank)
			}
		}

		// Global tier resolution precedence and fail-closed invariants across legacy states.
		statePool := []string{
			"", " ", "default", "acceptEdits", "auto", "bypassPermissions",
			"plan", "guided", "model_led", "autonomous", "AUTONOMOUS",
			"bypass", "danger", "full", "unknown", "garbage",
		}
		explicitTier := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "explicitTier")
		legacyDefaultMode := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "legacyDefaultMode")
		legacyOrchPolicy := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "legacyOrchPolicy")

		resolved := ResolveGlobalTier(explicitTier, legacyDefaultMode, legacyOrchPolicy)
		if !slices.Contains(PermissionTiers, resolved) {
			t.Fatalf("ResolveGlobalTier(%q, %q, %q) produced non-canonical tier %q",
				explicitTier, legacyDefaultMode, legacyOrchPolicy, resolved)
		}
		parsedExplicit, explicitOK := ParsePermissionTier(explicitTier)
		if explicitOK && resolved != parsedExplicit {
			t.Fatalf("explicit tier did not take precedence: explicit=%q -> %q", explicitTier, resolved)
		}
		effOrch := EffectiveOrchestrationPolicy(explicitTier, legacyOrchPolicy)
		if effOrch != "guided" && effOrch != "autonomous" {
			t.Fatalf("EffectiveOrchestrationPolicy(%q, %q) = %q", explicitTier, legacyOrchPolicy, effOrch)
		}
		// Core reconciliation invariant: ResolveGlobalTier agrees with EffectiveOrchestrationPolicy on Full access.
		// In particular, legacy default_permission_mode=bypassPermissions with non-autonomous orchestration and no
		// explicit tier must NEVER claim TierFullAccess.
		if (resolved == TierFullAccess) != (effOrch == "autonomous") {
			t.Fatalf("tier/orchestration split: ResolveGlobalTier(%q, %q, %q)=%q but EffectiveOrchestrationPolicy=%q",
				explicitTier, legacyDefaultMode, legacyOrchPolicy, resolved, effOrch)
		}
		if !explicitOK && !strings.EqualFold(strings.TrimSpace(legacyOrchPolicy), "autonomous") && resolved == TierFullAccess {
			t.Fatalf("unexpected full-access escalation without explicit tier or autonomous policy: mode=%q orch=%q",
				legacyDefaultMode, legacyOrchPolicy)
		}
		// Derived effects round-trip: persisting DeriveGlobalEffects(t) always resolves back to t.
		eff := DeriveGlobalEffects(resolved)
		if got := ResolveGlobalTier(eff.Tier(), eff.DefaultPermissionMode(), eff.OrchestrationPolicy()); got != resolved {
			t.Fatalf("effects round-trip mismatch: tier=%q eff=%+v -> %q", resolved, eff, got)
		}
	})
}
