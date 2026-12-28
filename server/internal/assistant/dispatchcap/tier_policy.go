package dispatchcap

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Permission tier constants for Persona's single authoritative global permission configuration,
// with four canonical tiers matching Claude Code execution modes 1:1:
//
//   - TierDefault ("default", Ask per request): Agents ask before editing files
//     or running commands; Assistant proceeds step-by-step and confirms sensitive,
//     reversible-setting, outward, and irreversible actions.
//   - TierAcceptEdits ("acceptEdits", Auto accept edits): Agents automatically allow
//     file edits and still ask before running commands (engines without native
//     acceptEdits deterministically fall back to default via MapTierForAgent);
//     Assistant stays in guided orchestration and confirms reversible-setting,
//     outward, and irreversible actions.
//   - TierAuto ("auto", Auto): Agents evaluate risk and auto-approve safe
//     operations (engines without native auto deterministically fall back to
//     default via MapTierForAgent); Assistant auto-approves low-risk internal
//     reversible settings while still confirming outward, irreversible, and
//     credential/login actions.
//   - TierFullAccess ("bypassPermissions", Full access): Agents edit files
//     and run commands without confirmation prompts, and Assistant enters high-autonomy
//     orchestration (autonomous behavior), while preserving every hard safety boundary
//     (passwords/login/2FA/forms/physical locks, read-only tasks, guest/inbox/taint
//     isolation, and anti-self-escalation).
const (
	// TierDefault asks per request and keeps step-by-step guided orchestration.
	TierDefault = proto.ModeDefault
	// TierAcceptEdits auto-accepts file edits while still confirming commands and guided Assistant actions.
	TierAcceptEdits = "acceptEdits"
	// TierAuto enables Agent auto-approval and Assistant low-risk internal reversible auto-approval.
	TierAuto = "auto"
	// TierFullAccess enables Agent full access (bypassPermissions) and Assistant autonomous orchestration.
	TierFullAccess = proto.ModeBypass

	// PermissionTierKey is the canonical persona_settings key for the unified four-tier permission configuration.
	PermissionTierKey = "assistant.permission_tier"
	// CodeFullAccessConfirmRequired is the stable HTTP 400 error code when escalating permission_tier to
	// bypassPermissions without explicit owner confirmation.
	CodeFullAccessConfirmRequired = "full_access_confirmation_required"
)

// PermissionTiers lists the four canonical global permission tiers in ascending authority order.
var PermissionTiers = []string{TierDefault, TierAcceptEdits, TierAuto, TierFullAccess}

// PermissionTierStrings returns a copy of the four canonical global permission tier wire strings in ascending order.
func PermissionTierStrings() []string {
	return []string{TierDefault, TierAcceptEdits, TierAuto, TierFullAccess}
}

// ParsePermissionTier parses an exact canonical tier string ("default", "acceptEdits", "auto", "bypassPermissions").
// Legacy aliases and unknown strings return ("", false).
func ParsePermissionTier(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case TierDefault:
		return TierDefault, true
	case TierAcceptEdits:
		return TierAcceptEdits, true
	case TierAuto:
		return TierAuto, true
	case TierFullAccess:
		return TierFullAccess, true
	default:
		return "", false
	}
}

// NormalizePermissionTier normalizes any current or legacy permission mode / orchestration policy string
// into one of the four canonical global tiers, failing closed to TierDefault on empty or unknown input.
//
// Mapping rules (deterministic, fail-closed, never silently escalates):
//   - "default", "plan", "guided", "model_led", "", unknown -> TierDefault
//   - "acceptEdits" -> TierAcceptEdits
//   - "auto" -> TierAuto
//   - "bypassPermissions", "bypass", "danger", "full", "autonomous" -> TierFullAccess
func NormalizePermissionTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "acceptedits":
		return TierAcceptEdits
	case "auto":
		return TierAuto
	case "bypasspermissions", "bypass", "danger", "full", "autonomous":
		return TierFullAccess
	default:
		return TierDefault
	}
}

// ValidPermissionTierInput reports whether raw is accepted by the unified permission_tier API
// (the four canonical tiers plus legacy aliases accepted for rolling-upgrade clients).
func ValidPermissionTierInput(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "default", "acceptedits", "auto", "bypasspermissions", "plan", "guided", "model_led", "autonomous":
		return true
	default:
		return false
	}
}

// LegacyPermissionModeNormalized reports whether raw is a retired/legacy global mode or policy
// value that normalizes to a canonical tier (plan, model_led, guided, autonomous).
func LegacyPermissionModeNormalized(raw string) bool {
	s := strings.TrimSpace(raw)
	if _, exact := ParsePermissionTier(s); exact {
		return false
	}
	return ValidPermissionTierInput(s)
}

// IsFullAccessTier reports whether tier is the full-access tier (bypassPermissions).
func IsFullAccessTier(tier string) bool {
	return tier == TierFullAccess
}

// PermissionTierRank orders the four global tiers (default=0, acceptEdits=1, auto=2, bypassPermissions=3).
func PermissionTierRank(tier string) int {
	switch tier {
	case TierAcceptEdits:
		return 1
	case TierAuto:
		return 2
	case TierFullAccess:
		return 3
	default:
		return 0
	}
}

// RequiresOwnerConfirmation reports whether switching to target requires explicit owner confirmation
// (anti-self-escalation: escalating to full access always requires explicit owner consent).
func RequiresOwnerConfirmation(target string) bool {
	return target == TierFullAccess
}

// ResolveGlobalTier resolves the single authoritative global permission tier from persisted
// assistant settings, reconciling explicit permission_tier, legacy default_permission_mode,
// and legacy orchestration_policy without ever silently escalating a fresh install or presenting
// a legacy default_permission_mode=bypassPermissions with guided orchestration as active Full access.
//
// Precedence:
//  1. Explicit persisted permission_tier (canonical four-tier value).
//  2. Legacy orchestration_policy == "autonomous" -> TierFullAccess (preserves upgraded autonomous owners).
//  3. Legacy persisted default_permission_mode (normalized: plan -> default, acceptEdits -> acceptEdits,
//     auto -> auto; bypassPermissions without autonomous orchestration does NOT falsely claim active
//     TierFullAccess and falls back to TierDefault until the owner explicitly confirms Full access).
//  4. Fresh/unset -> TierDefault (safe fail-closed default).
func ResolveGlobalTier(explicitTier, legacyDefaultMode, legacyOrchestrationPolicy string) string {
	if parsed, ok := ParsePermissionTier(explicitTier); ok {
		return parsed
	}
	if strings.EqualFold(strings.TrimSpace(legacyOrchestrationPolicy), "autonomous") {
		return TierFullAccess
	}
	if strings.TrimSpace(legacyDefaultMode) != "" {
		norm := NormalizePermissionTier(legacyDefaultMode)
		if norm == TierFullAccess {
			return TierDefault
		}
		return norm
	}
	return TierDefault
}

// GlobalPolicyEffects captures all assistant-side behaviors derived deterministically from the
// single global permission tier.
type GlobalPolicyEffects struct {
	tier                          string
	orchestrationPolicy           string
	autoApproveReversibleSettings bool
	parkWatchAutoApprove          bool
	defaultPermissionMode         string
}

// Tier returns the canonical four-tier permission level.
func (e GlobalPolicyEffects) Tier() string { return e.tier }

// OrchestrationPolicy returns the projected assistant orchestration policy ("guided" or "autonomous").
func (e GlobalPolicyEffects) OrchestrationPolicy() string { return e.orchestrationPolicy }

// AutoApproveReversibleSettings reports whether Tier 1 internal reversible settings auto-approve.
func (e GlobalPolicyEffects) AutoApproveReversibleSettings() bool {
	return e.autoApproveReversibleSettings
}

// ParkWatchAutoApprove reports whether permitted (non-forbidden) command watches auto-approve.
func (e GlobalPolicyEffects) ParkWatchAutoApprove() bool { return e.parkWatchAutoApprove }

// DefaultPermissionMode returns the projected wire default_permission_mode ("default", "acceptEdits", "auto", "bypassPermissions").
func (e GlobalPolicyEffects) DefaultPermissionMode() string { return e.defaultPermissionMode }

// DeriveGlobalEffects computes the authoritative assistant-side effects for tier.
// Hard safety boundaries (passwords/login/forms/physical locks, read-only tasks, guest/inbox/taint,
// forbidden watch commands, anti-self-escalation) remain enforced unconditionally at every tier.
func DeriveGlobalEffects(tier string) GlobalPolicyEffects {
	normalized := NormalizePermissionTier(tier)
	switch normalized {
	case TierFullAccess:
		return GlobalPolicyEffects{
			tier:                          TierFullAccess,
			orchestrationPolicy:           "autonomous",
			autoApproveReversibleSettings: true,
			parkWatchAutoApprove:          true,
			defaultPermissionMode:         TierFullAccess,
		}
	case TierAuto:
		return GlobalPolicyEffects{
			tier:                          TierAuto,
			orchestrationPolicy:           "guided",
			autoApproveReversibleSettings: true,
			parkWatchAutoApprove:          false,
			defaultPermissionMode:         TierAuto,
		}
	case TierAcceptEdits:
		return GlobalPolicyEffects{
			tier:                          TierAcceptEdits,
			orchestrationPolicy:           "guided",
			autoApproveReversibleSettings: false,
			parkWatchAutoApprove:          false,
			defaultPermissionMode:         TierAcceptEdits,
		}
	default:
		return GlobalPolicyEffects{
			tier:                          TierDefault,
			orchestrationPolicy:           "guided",
			autoApproveReversibleSettings: false,
			parkWatchAutoApprove:          false,
			defaultPermissionMode:         TierDefault,
		}
	}
}

// EffectiveOrchestrationPolicy returns the authoritative orchestration policy ("guided" or "autonomous")
// combining the unified permission tier with legacy orchestration_policy compatibility.
// When explicitTier is set, it is the single source of truth; otherwise legacyOrchestrationPolicy applies.
func EffectiveOrchestrationPolicy(explicitTier, legacyOrchestrationPolicy string) string {
	if parsed, ok := ParsePermissionTier(explicitTier); ok {
		return DeriveGlobalEffects(parsed).OrchestrationPolicy()
	}
	if strings.EqualFold(strings.TrimSpace(legacyOrchestrationPolicy), "autonomous") {
		return "autonomous"
	}
	return "guided"
}

// EffectiveReversibleSettings returns whether low-risk internal reversible settings auto-approve.
// When explicitTier is set, it drives reversible auto-approval (auto & bypassPermissions = true;
// default = false unless legacy explicitSaved overrides on a pre-unification config).
// An explicit legacy saved boolean still takes precedence when explicitTier is absent (rolling upgrade).
func EffectiveReversibleSettings(explicitTier string, legacySaved *bool, configFallback bool) bool {
	if parsed, ok := ParsePermissionTier(explicitTier); ok {
		return DeriveGlobalEffects(parsed).AutoApproveReversibleSettings()
	}
	if legacySaved != nil {
		return *legacySaved
	}
	return configFallback
}

// EffectiveParkWatchAutoApprove returns whether permitted (non-forbidden) command watches auto-approve.
// When explicitTier is set, TierFullAccess enables it (and TierDefault/TierAuto require approval).
// Without explicitTier, legacySaved governs for rolling-upgrade compatibility.
func EffectiveParkWatchAutoApprove(explicitTier string, legacySaved *bool) bool {
	if parsed, ok := ParsePermissionTier(explicitTier); ok {
		return DeriveGlobalEffects(parsed).ParkWatchAutoApprove()
	}
	return legacySaved != nil && *legacySaved
}

// EffectiveDefaultPermissionMode resolves the effective global default permission mode when an
// explicit unified permission tier is set; otherwise falls back to legacyDefaultMode (which may be
// empty on pre-unification profiles, preserving their existing fallback contract).
func EffectiveDefaultPermissionMode(explicitTier, legacyDefaultMode string) string {
	if parsed, ok := ParsePermissionTier(explicitTier); ok {
		return parsed
	}
	return strings.TrimSpace(legacyDefaultMode)
}

// AgentModeResolution describes the deterministic engine mapping of a global permission tier.
type AgentModeResolution struct {
	requestedTier string
	mode          string
	fallback      bool
	reason        string
}

// RequestedTier returns the normalized three-tier input.
func (r AgentModeResolution) RequestedTier() string { return r.requestedTier }

// Mode returns the concrete wire permission_mode to pass to the runtime ("" when the runtime takes no mode).
func (r AgentModeResolution) Mode() string { return r.mode }

// Fallback reports whether the engine did not natively support RequestedTier and mapped deterministically.
func (r AgentModeResolution) Fallback() bool { return r.fallback }

// Reason returns the stable machine-readable reason when Fallback is true or Mode is empty.
func (r AgentModeResolution) Reason() string { return r.reason }

// MapTierForAgent deterministically maps a global four-tier permission tier to the concrete
// wire permission_mode supported by agent (and optional launcher-listed mode set) for purpose.
//
// Deterministic capability & fallback table (single source of truth):
//   - Read-only / safety boundaries:
//   - PurposeAgent (inbox.agent) never inherits global TierFullAccess or TierAuto implicitly unless
//     resolved via its own safety boundary; callers enforcing inbox isolation pass purpose=PurposeAgent
//     which enforces inboxModes (for example agy forbids auto and falls back to default, never bypass).
//   - Engines taking no start permission mode (pi, omp, and terminal traex):
//   - Mode="", Fallback=true, Reason="runtime_no_permission_mode".
//   - Cursor (terminal & ACP):
//   - TierDefault -> "default"
//   - TierAcceptEdits -> "acceptEdits"
//   - TierAuto -> "default" (Fallback=true, Reason="auto_fallback_to_default"; never escalates to bypass)
//   - TierFullAccess -> "bypassPermissions"
//   - Antigravity (agy):
//   - PurposeAgent (inbox): TierAuto -> "default" (Fallback=true, Reason="inbox_auto_fallback_to_default")
//   - Other purposes: supports all four tiers ("default", "acceptEdits", "auto", "bypassPermissions")
//   - Claude, Codex, chat-mode Traex, and standard/unknown launchers:
//   - Honor listed modes when the launcher declares a non-empty mode set (for non-fixed profiles):
//     exact match first, else for TierAcceptEdits or TierAuto fall back to "default" if listed
//     (never escalate to bypass), else Mode="", Fallback=true, Reason="mode_not_listed".
func MapTierForAgent(purpose, agent string, listed proto.PermissionModeSet, tier string) AgentModeResolution {
	norm := NormalizePermissionTier(tier)
	a := strings.ToLower(strings.TrimSpace(agent))
	p := profile(a)

	// Runtimes that take no permission mode on this surface.
	if p.refuseMode && !(p.chatModes && (purpose == PurposeAgent || TraexChatPurpose(purpose))) {
		return AgentModeResolution{requestedTier: norm, mode: "", fallback: true, reason: "runtime_no_permission_mode"}
	}
	if len(p.supportedModes(listed)) == 0 && !(p.chatModes && (purpose == PurposeAgent || TraexChatPurpose(purpose))) {
		return AgentModeResolution{requestedTier: norm, mode: "", fallback: true, reason: "runtime_no_permission_mode"}
	}

	want := norm
	if PermissionModeSupportedForPurpose(purpose, a, listed, want) {
		return AgentModeResolution{requestedTier: norm, mode: want}
	}

	// Deterministic fail-closed fallbacks: NEVER escalate (acceptEdits/auto NEVER fall back to bypassPermissions).
	if norm == TierAcceptEdits && PermissionModeSupportedForPurpose(purpose, a, listed, proto.ModeDefault) {
		return AgentModeResolution{
			requestedTier: norm,
			mode:          proto.ModeDefault,
			fallback:      true,
			reason:        "accept_edits_fallback_to_default",
		}
	}
	if norm == TierAuto && PermissionModeSupportedForPurpose(purpose, a, listed, proto.ModeDefault) {
		reason := "auto_fallback_to_default"
		if purpose == PurposeAgent {
			reason = "inbox_auto_fallback_to_default"
		}
		return AgentModeResolution{
			requestedTier: norm,
			mode:          proto.ModeDefault,
			fallback:      true,
			reason:        reason,
		}
	}

	// If a runtime explicitly lists only a subset and does not support the requested mode (or default),
	// leave Mode empty so the runtime's own safe default applies without widening.
	supported := p.supportedModes(listed)
	if norm == TierFullAccess && slices.Contains(supported, proto.ModeDefault) && PermissionModeSupportedForPurpose(purpose, a, listed, proto.ModeDefault) {
		return AgentModeResolution{
			requestedTier: norm,
			mode:          proto.ModeDefault,
			fallback:      true,
			reason:        "full_access_fallback_to_default",
		}
	}
	return AgentModeResolution{
		requestedTier: norm,
		mode:          "",
		fallback:      true,
		reason:        "mode_not_listed",
	}
}

// CursorModeForTier maps the global permission tier to the concrete Cursor default permission mode.
// Cursor supports default, acceptEdits, and bypassPermissions (not auto), so TierAuto deterministically maps to default.
func CursorModeForTier(tier string) string {
	res := MapTierForAgent("", "cursor", 0, tier)
	if res.Mode() != "" {
		return res.Mode()
	}
	return proto.ModeDefault
}
