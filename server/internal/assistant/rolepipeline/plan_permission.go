package rolepipeline

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PreserveWritablePlanTask reports whether a role-pipeline Stage 0 readonly launch should keep the
// persisted TaskPlan task's writable permission intent untouched for later writable stages.
func PreserveWritablePlanTask(stageReadOnly, taskReadonly bool) bool {
	return stageReadOnly && !taskReadonly
}

// SkipReadonlyStageConfirmation reports whether a Stage 0 read-only plan preview should not overwrite
// a writable role-pipeline task's persisted permission fields during owner Start confirmation.
func SkipReadonlyStageConfirmation(pipelineEnabled, taskReadonly bool, previewEffective string) bool {
	return pipelineEnabled && !taskReadonly && previewEffective == proto.ModePlan
}

// AgentEmitter emits (machine, session) pairs linked to a to-do.
type AgentEmitter = func(func(machine, session string))

// ResolveAutonomousStagePermission computes the (mode, planCap) for a writable rolepipeline stage
// using either prior bypass custody or unrestricted global Full access inheritance.
func ResolveAutonomousStagePermission(
	ctx context.Context,
	h ManagerHost,
	todoID string,
	emitAgents AgentEmitter,
	planOK, planReadonly, planDeferred bool,
	planPermission, planCapability string,
	globalTier, callerCeiling string,
	callerRestricted bool,
	stageRole string,
	tiers map[string]assistantwire.ModelTier,
) (mode, planCap string) {
	roleMode := ""
	if stageRole != "" && tiers != nil {
		roleMode = tiers[strings.TrimPrefix(stageRole, "@")].PermissionMode
	}
	return StagePermissionDecision(
		HasBypassWriterCustody(ctx, h, todoID, emitAgents),
		HasRestrictedWriterCustody(ctx, h, todoID, emitAgents),
		planOK, planReadonly, planDeferred, planPermission, planCapability,
		globalTier, callerCeiling, callerRestricted, roleMode,
	)
}

// StagePermissionDecision computes the effective (mode, capability) constraint for a writable rolepipeline
// stage when no owner confirmation card governs the assignment.
//
// Invariants:
//   - When a prior writer ran with full/bypassPermissions custody (hasBypassCustody), preserve the existing
//     custody recovery rules: grant (bypassPermissions, full) when the plan in force explicitly asks for
//     bypassPermissions or when the caller ceiling is full and neither the plan nor a prior writer restricts it.
//   - When no prior writer has run yet (no bypass custody, no restricted custody) and no plan/caller boundary
//     restricts writes: if the global permission tier is Full access (bypassPermissions) and the caller has
//     full capability without guest/outward/inbox/taint restrictions, return ("", "") when the target role sets
//     an explicit lower PermissionMode (so launch resolution respects the role's ceiling without escalating it),
//     or return (bypassPermissions, full) when no lower role PermissionMode restricts it.
//   - Otherwise fail closed to ("", "workspace") so restricted contexts, non-full tiers, unread/ambiguous plans,
//     explicitly restricted plans, or restricted prior writers can never silently escalate.
func StagePermissionDecision(
	hasBypassCustody, hasRestrictedCustody bool,
	planOK, planReadonly, planDeferred bool,
	planPermission, planCapability string,
	globalTier, callerCeiling string,
	callerRestricted bool,
	rolePermissionMode string,
) (mode, planCap string) {
	if !planOK {
		return "", "workspace"
	}
	if hasBypassCustody {
		if CanGrantAutonomousBypass(planPermission, planReadonly, planDeferred, planCapability) {
			return proto.ModeBypass, "full"
		}
		if callerCeiling == "full" && !PlanTaskRestrictsWritePermission(planReadonly, planDeferred, planPermission, planCapability) && !hasRestrictedCustody {
			return proto.ModeBypass, "full"
		}
		return "", "workspace"
	}
	if callerRestricted || hasRestrictedCustody || callerCeiling != "full" ||
		!dispatchcap.IsFullAccessTier(globalTier) ||
		PlanTaskRestrictsWritePermission(planReadonly, planDeferred, planPermission, planCapability) {
		return "", "workspace"
	}
	if rolePermissionMode != "" && rolePermissionMode != proto.ModeBypass {
		return "", ""
	}
	return proto.ModeBypass, "full"
}

// CanGrantAutonomousBypass reports whether a planned task explicitly opted into writable
// bypassPermissions execution without deferring or requesting read-only/plan-only bounds.
func CanGrantAutonomousBypass(permission string, readonly, deferred bool, capability string) bool {
	return permission == proto.ModeBypass && !readonly && !deferred &&
		!dispatchcap.ReadonlyIntent(readonly, permission, capability)
}

// PlanTaskRestrictsWritePermission reports whether a matched TaskPlan task explicitly asked for
// read-only, deferred, or workspace/prompting bounds rather than full bypass execution.
func PlanTaskRestrictsWritePermission(readonly, deferred bool, permission, capability string) bool {
	if readonly || deferred || dispatchcap.ReadonlyIntent(readonly, permission, capability) {
		return true
	}
	switch permission {
	case string(proto.DriverPermissionModeAcceptEdits), proto.ModeDefault, proto.ModePlan, "auto":
		return true
	}
	switch capability {
	case "readonly", "workspace", dispatchcap.PlanCapability:
		return true
	}
	return false
}

// SamePlanOwner verifies that the to-do belongs to the conversation that authored the TaskPlan
// and has not been reassigned to an unrelated supervisor.
func SamePlanOwner(planConversation, origin, supervisor string) bool {
	return planConversation == origin && (supervisor == "" || supervisor == planConversation)
}

// MatchPlanTaskIndex finds the task of todoID among the n tasks at reads: the one that names it (named), else the one
// reserved for it, else the only task of a legacy plan that names and reserves nobody. index is -1 when no task is
// todoID's. clear is false, and index -1, when the plan does not tell: two tasks name it (named) or are reserved for it,
// or the only task is reserved for another to-do. Such a plan says nothing about todoID's permission.
func MatchPlanTaskIndex(todoID string, n int, at func(int) (todo, reserved string, skipped bool)) (index int, named, clear bool) {
	for _, byName := range []bool{true, false} {
		index = -1
		for i := range n {
			id, reserved, _ := at(i)
			if byName && id != todoID || !byName && (id != "" || reserved != todoID) {
				continue
			}
			if index >= 0 {
				return -1, byName, false
			}
			index = i
		}
		if index >= 0 {
			return index, byName, true
		}
	}
	if n == 1 {
		if id, reserved, skipped := at(0); id == "" && !skipped {
			if reserved != "" {
				return -1, false, false
			}
			return 0, false, true
		}
	}
	return -1, false, true
}

// HasBypassWriterCustody returns true when a prior non-readonly stage session or linked agent on
// this to-do ran with resolved full capability and bypassPermissions mode.
func HasBypassWriterCustody(ctx context.Context, h ManagerHost, todoID string, emitAgents func(func(machine, session string))) bool {
	isBypassCustody := func(machine, session string) bool {
		if machine == "" || session == "" {
			return false
		}
		r, ok := h.ResolvedLaunchFor(machine, session)
		if !ok {
			return false
		}
		return r.Capability == "full" && r.LegacyMode == proto.ModeBypass && (r.Todo == "" || r.Todo == todoID)
	}
	readonlySessions := map[[2]string]bool{}
	if rp, err := h.Load(ctx, todoID); err == nil && rp != nil {
		for _, ss := range rp.StageSessions {
			if ss.ReadOnly {
				readonlySessions[[2]string{string(ss.MachineID), string(ss.SessionID)}] = true
				continue
			}
			if isBypassCustody(string(ss.MachineID), string(ss.SessionID)) {
				return true
			}
		}
	}
	matched := false
	emitAgents(func(machine, session string) {
		if !matched && !readonlySessions[[2]string{machine, session}] && isBypassCustody(machine, session) {
			matched = true
		}
	})
	return matched
}

// HasRestrictedWriterCustody returns true when a prior writable stage session or linked agent on
// this to-do was explicitly launched/observed under a restricted workspace or prompting mode.
func HasRestrictedWriterCustody(ctx context.Context, h ManagerHost, todoID string, emitAgents func(func(machine, session string))) bool {
	isRestricted := func(machine, session string) bool {
		if machine == "" || session == "" {
			return false
		}
		if live := h.ObservedMode(machine, session); live != "" && live != proto.ModeBypass {
			return true
		}
		r, ok := h.ResolvedLaunchFor(machine, session)
		if !ok || (r.Todo != "" && r.Todo != todoID) {
			return false
		}
		if r.Capability != "full" || r.LegacyMode != proto.ModeBypass {
			// Explicit or preset lower ceilings must be preserved rather than escalated.
			return r.Capability == "readonly" || r.Capability == "workspace" ||
				(r.LegacyMode != "" && r.LegacyMode != proto.ModeBypass)
		}
		return false
	}
	readonlySessions := map[[2]string]bool{}
	if rp, err := h.Load(ctx, todoID); err == nil && rp != nil {
		for _, ss := range rp.StageSessions {
			if ss.ReadOnly {
				readonlySessions[[2]string{string(ss.MachineID), string(ss.SessionID)}] = true
				continue
			}
			if isRestricted(string(ss.MachineID), string(ss.SessionID)) {
				return true
			}
		}
	}
	restricted := false
	emitAgents(func(machine, session string) {
		if !restricted && !readonlySessions[[2]string{machine, session}] && isRestricted(machine, session) {
			restricted = true
		}
	})
	return restricted
}
