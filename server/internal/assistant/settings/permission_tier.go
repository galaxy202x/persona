package settings

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// PermissionTierKey is the persona_settings key for Persona's unified four-tier global permission setting.
	PermissionTierKey = dispatchcap.PermissionTierKey
	// CodeFullAccessConfirmRequired is the stable HTTP 400 error code when escalating permission_tier to
	// bypassPermissions without explicit owner confirmation.
	CodeFullAccessConfirmRequired = dispatchcap.CodeFullAccessConfirmRequired
)

// ValidatePermissionTierHTTP parses permission_tier on PUT/PATCH /api/v1/assistant and enforces
// explicit owner confirmation (confirm_autonomous=true) whenever escalating to full access (bypassPermissions).
// Downgrades to default, acceptEdits, or auto succeed immediately without confirmation; legacy values (plan,
// guided, model_led) normalize safely to default.
func ValidatePermissionTierHTTP(raw json.RawMessage, confirmFullAccess *bool, out *string) (string, error) {
	if raw == nil {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !dispatchcap.ValidPermissionTierInput(value) {
		return "", i18n.Err("assistant-profile.bad_permission_tier")
	}
	tier := dispatchcap.NormalizePermissionTier(value)
	if dispatchcap.RequiresOwnerConfirmation(tier) && (confirmFullAccess == nil || !*confirmFullAccess) {
		return CodeFullAccessConfirmRequired, i18n.Err("assistant-profile.full_access_confirmation_required")
	}
	*out = tier
	return "", nil
}

// ValidatePermissionTierToolWrite parses permission_tier writes coming from AI/MCP tools
// (persona_settings single set and batch). Escalating to bypassPermissions always requires an explicit
// owner confirmation card (Tier3HardRedLine + DecisionInPerson + autonomy/gate.go anti-self-escalation).
func ValidatePermissionTierToolWrite(raw json.RawMessage) (string, bool, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !dispatchcap.ValidPermissionTierInput(value) {
		return "", false, i18n.Err("assistant-profile.bad_permission_tier")
	}
	return dispatchcap.NormalizePermissionTier(value), dispatchcap.LegacyPermissionModeNormalized(value), nil
}

// PermissionTierCardText formats the owner confirmation card text for a persona_settings tier switch.
func PermissionTierCardText(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-settings_tool.change_permission_tier", i18n.Args{"before": before, "after": after})
}

// PermissionTierAppliedSummary describes the applied unified permission tier returned to persona_settings callers.
func PermissionTierAppliedSummary(tier string, normalized bool) string {
	msg := PermissionTierKey + " is " + dispatchcap.NormalizePermissionTier(tier) + " across Agents and Assistant"
	if normalized {
		msg += " (legacy value normalized to four-tier policy)"
	}
	return msg
}

// PermissionTierDecisionClass returns DecisionInPerson when escalating to full access so no assistant,
// supervisor, or extension can approve it on the owner's behalf.
func PermissionTierDecisionClass(target string) proto.DecisionClass {
	if dispatchcap.RequiresOwnerConfirmation(target) {
		return proto.DecisionInPerson
	}
	return ""
}

// PermissionTierChange validates an assistant.permission_tier tool write and returns the canonical tier,
// summary, unchanged flag, decision class, and localized owner card builder.
func PermissionTierChange(raw json.RawMessage, before string, hasStore bool) (
	tier string, summary string, unchanged bool, class proto.DecisionClass, cardFn func(i18n.Lang) string, err error,
) {
	return PermissionTierChangeWithSync(raw, before, true, hasStore)
}

// PermissionTierChangeWithSync behaves like PermissionTierChange, except persistedInSync reports whether
// the stored profile already explicitly persists permission_tier and all of its derived fields
// (default_permission_mode, orchestration_policy, auto_approve_reversible_settings, park_watch_auto_approve).
// When persistedInSync is false (for example an upgraded profile with only legacy
// default_permission_mode=bypassPermissions and guided orchestration), re-saving the same tier is NEVER
// treated as unchanged so the owner can persist and reconcile the derived fields (with owner confirmation
// still enforced whenever the target is bypassPermissions).
func PermissionTierChangeWithSync(raw json.RawMessage, before string, persistedInSync, hasStore bool) (
	tier string, summary string, unchanged bool, class proto.DecisionClass, cardFn func(i18n.Lang) string, err error,
) {
	tier, normalized, err := ValidatePermissionTierToolWrite(raw)
	if err != nil {
		return "", "", false, "", nil, err
	}
	beforeNorm := dispatchcap.NormalizePermissionTier(before)
	if tier == beforeNorm && persistedInSync {
		msg := PermissionTierKey + " is unchanged"
		if normalized {
			msg += " (legacy value normalized to " + tier + ")"
		}
		return tier, msg, true, "", nil, nil
	}
	if !hasStore {
		return "", "", false, "", nil, errNoManagerStore
	}
	return tier, PermissionTierAppliedSummary(tier, normalized), false, PermissionTierDecisionClass(tier), func(l i18n.Lang) string {
		text := PermissionTierCardText(l, beforeNorm, tier)
		if normalized {
			text += " (" + strings.TrimSpace(tier) + ")"
		}
		return text
	}, nil
}

// PermissionTierPersistedInSync reports whether the stored settings fields already explicitly persist
// tier along with every derived field produced by ApplyTierEffects.
func PermissionTierPersistedInSync(explicitTier, defaultMode, orchPolicy string, reversible, parkWatch *bool) bool {
	parsed, ok := dispatchcap.ParsePermissionTier(explicitTier)
	if !ok {
		return false
	}
	eff := dispatchcap.DeriveGlobalEffects(parsed)
	return strings.TrimSpace(defaultMode) == eff.DefaultPermissionMode() &&
		NormalizeOrchestrationPolicy(orchPolicy) == eff.OrchestrationPolicy() &&
		reversible != nil && *reversible == eff.AutoApproveReversibleSettings() &&
		parkWatch != nil && *parkWatch == eff.ParkWatchAutoApprove()
}

var (
	errNoManagerStore = errors.New("no database on this manager")
	// ErrFullAccessConfirmRequired is returned when a legacy REST write would escalate an active
	// explicit permission_tier to bypassPermissions without confirm_autonomous=true.
	ErrFullAccessConfirmRequired = i18n.Err("assistant-profile.full_access_confirmation_required")
)

// ApplyPermissionTierPatch applies the unified permission_tier, legacy orchestration_policy, and legacy
// default_permission_mode fields to a settings record in one place so assistant root wiring stays compact.
//
// Security and rollback invariants:
//   - If an explicit permission_tier is already stored and a legacy default_permission_mode write would
//     escalate it to bypassPermissions without confirmFullAccess=true, ApplyPermissionTierPatch refuses
//     with ErrFullAccessConfirmRequired so no legacy client can silently escalate to Full access + autonomous.
//   - Whenever an explicit permission_tier is set or transitioned (via either permission_tier or a legacy
//     field), all derived persisted fields (default_permission_mode, orchestration_policy,
//     auto_approve_reversible_settings, park_watch_auto_approve) are recomputed atomically so rolling back
//     to an older manager never sees mixed raw state.
func ApplyPermissionTierPatch(
	hasTier, hasOrch bool,
	inTier, inOrch, inDefaultMode string,
	confirmFullAccess *bool,
	dstTier, dstDefaultMode, dstOrch *string,
	dstReversible, dstParkWatch **bool,
) error {
	if hasTier {
		ApplyTierEffects(inTier, dstTier, dstDefaultMode, dstOrch, dstReversible, dstParkWatch)
		return nil
	}
	if hasOrch {
		ReconcileOrchestrationPolicyWrite(inOrch, dstTier, dstDefaultMode, dstOrch, dstReversible, dstParkWatch)
	}
	if inDefaultMode != "" {
		if *dstTier != "" {
			nextTier := dispatchcap.NormalizePermissionTier(inDefaultMode)
			if dispatchcap.RequiresOwnerConfirmation(nextTier) && *dstTier != dispatchcap.TierFullAccess &&
				(confirmFullAccess == nil || !*confirmFullAccess) {
				return ErrFullAccessConfirmRequired
			}
			ApplyTierEffects(nextTier, dstTier, dstDefaultMode, dstOrch, dstReversible, dstParkWatch)
		} else {
			*dstDefaultMode = inDefaultMode
		}
	}
	return nil
}

// ReconcileOrchestrationPolicyWrite updates orchestration_policy and transitions permission_tier
// along with all derived persisted fields in lockstep:
//   - Setting autonomous always applies TierFullAccess effects (even when permission_tier was empty on
//     a pre-unification profile, so permission_tier, auto_approve_reversible_settings, and
//     park_watch_auto_approve stay synchronized).
//   - Setting guided when an explicit TierFullAccess is active downgrades to TierDefault and recomputes
//     all derived fields so rollback never sees mixed state.
func ReconcileOrchestrationPolicyWrite(
	policy string,
	dstTier, dstDefaultMode, dstOrch *string,
	dstReversible, dstParkWatch **bool,
) {
	*dstOrch = policy
	if policy == OrchestrationAutonomous {
		ApplyTierEffects(dispatchcap.TierFullAccess, dstTier, dstDefaultMode, dstOrch, dstReversible, dstParkWatch)
		return
	}
	if *dstTier == dispatchcap.TierFullAccess {
		ApplyTierEffects(dispatchcap.TierDefault, dstTier, dstDefaultMode, dstOrch, dstReversible, dstParkWatch)
	}
}

// ApplyTierEffects writes the derived fields of tier onto a Settings record's permission fields.
func ApplyTierEffects(
	tier string,
	dstTier, dstDefaultMode, dstOrch *string,
	dstReversible, dstParkWatch **bool,
) {
	eff := dispatchcap.DeriveGlobalEffects(tier)
	*dstTier, *dstDefaultMode, *dstOrch = eff.Tier(), eff.DefaultPermissionMode(), eff.OrchestrationPolicy()
	rev, watch := eff.AutoApproveReversibleSettings(), eff.ParkWatchAutoApprove()
	*dstReversible, *dstParkWatch = &rev, &watch
}
