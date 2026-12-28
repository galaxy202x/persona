package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

func planThenOf(mode, then string) string {
	return secgate.PlanThenOf(mode, then, proto.PermissionModes)
}
func planThenFlags(mode, then string) string {
	return secgate.PlanThenFlags(mode, then, proto.PermissionModes)
}
func (n *Node) isDispatchReadonly(id string) bool {
	st, ok := n.state.get(id)
	return ok && st.DispatchReadonly
}

// isReadonlyProtected reports whether id (and its parent/fork id set) is bound to enforced read-only, dispatch
// read-only, a pending readonly start window, or a binding conflict, all read from one atomic registry snapshot.
func (n *Node) isReadonlyProtected(h *runtimeConn, id string) bool {
	if n == nil || id == "" {
		return false
	}
	if n.runtimes == nil {
		return n.isDispatchReadonly(id)
	}
	if h == nil {
		h, _, _ = n.runtimes.belongs(id)
	}
	ids := n.readonlySessionIDs(h, id)
	pending, rt, _, dispatch, _, conflict := n.runtimes.readonlySnapshot(ids, n.readonlyBindingForSessionIDs)
	return pending || dispatch || rt != "" || conflict
}
func (n *Node) enforcedReadonlyRuntimeOf(id string) string {
	st, _ := n.state.get(id)
	return st.EnforceReadonlyRuntime
}
func (n *Node) readonlyBindingForSessionIDs(ids ...string) (runtimeID string, persistedSandbox, dispatch bool, cwd string, conflict bool) {
	return runtimeextras.AggregateReadonlyBindings(ids, func(id string) (string, bool, bool, string, bool) {
		st, ok := n.state.get(id)
		return st.EnforceReadonlyRuntime, st.EnforceReadonlyOSSandbox, st.DispatchReadonly, st.Cwd, ok
	})
}

// rowLookup returns nil for a nil host so callers skip runtime-row resolution exactly as before.
func (h *runtimeConn) rowLookup() func(string) (proto.Session, bool) {
	if h == nil {
		return nil
	}
	return h.row
}
func (n *Node) readonlySessionIDs(h *runtimeConn, id string) []string {
	row, hasRow := h.row(id)
	st, _ := n.state.get(id)
	return runtimeextras.CollectReadonlySessionIDs(id, row, hasRow, n.state != nil, st.ParentSessionID, h.rowLookup(), n.isAssistantSession, runtimeIDRe.MatchString)
}
func (n *Node) trustedSandboxSessionIDs(id string) []string {
	st, _ := n.state.get(id)
	return runtimeextras.CollectTrustedSandboxSessionIDs(id, n.state != nil, st.ParentSessionID, runtimeIDRe.MatchString)
}
func (n *Node) readonlyForkBlocked(h *runtimeConn, id string) bool {
	ids := n.readonlySessionIDs(h, id)
	_, _, _, _, conflict := n.readonlyBindingForSessionIDs(ids...)
	return n.runtimes.isPendingReadonly(nil, ids...) || conflict
}
func (n *Node) readonlyCallBinding(h *runtimeConn, id string) (ids []string, runtimeID string, persistedSandbox, dispatch, conflict bool, launcher string) {
	ids = n.readonlySessionIDs(h, id)
	runtimeID, persistedSandbox, dispatch, _, conflict = n.readonlyBindingForSessionIDs(ids...)
	return ids, runtimeID, persistedSandbox, dispatch, conflict, n.readonlyLauncherForIDs(ids)
}
func (n *Node) readonlyLauncherForIDs(ids []string) string {
	return runtimeextras.FirstReadonlyLauncher(ids, func(id string) (string, bool) { st, ok := n.state.get(id); return st.Launcher, ok })
}

// readonlyExcludedID builds the start/fork exclusion predicate from the owner snapshot taken under the registry lock.
func (n *Node) readonlyExcludedID(h *runtimeConn, beforeOwned map[string]bool) func(string) bool {
	return runtimeextras.ForkExcludedID(beforeOwned, func(id string) bool { owner := n.runtimes.ownerOf(id); return owner != nil && owner != h }, func(id string) bool { _, ok := n.state.get(id); return ok })
}

// readonlyActionGate is the shared entry/late gate for compact, queue and rewind actions. It annotates params
// before the RPC and only re-validates on a late check; another connection owning the session is always refused.
func (n *Node) readonlyActionGate(ctx context.Context, h *runtimeConn, id string, expectGen, expectCapGen uint64, prevEnforce, late bool, params map[string]any, fallbackLauncher string, setChannel bool) (bool, error) {
	if params == nil {
		return n.readonlySendGate(ctx, h, id, expectGen, expectCapGen, prevEnforce, late, nil, fallbackLauncher, setChannel)
	}
	req := runtimeextras.TurnLimits(params)
	enforce, err := n.readonlySendGate(ctx, h, id, expectGen, expectCapGen, prevEnforce, late, &req, fallbackLauncher, setChannel)
	runtimeextras.PutTurnLimits(params, req)
	return enforce, err
}

// readonlySendGate is readonlyActionGate for a message: it adds to req what keeps the session from writing.
func (n *Node) readonlySendGate(ctx context.Context, h *runtimeConn, id string, expectGen, expectCapGen uint64, prevEnforce, late bool, req *agentexec.SendRequest, fallbackLauncher string, setChannel bool) (bool, error) {
	_, enforce, roState, err := n.readonlyCallGate(ctx, h, id, sessionState{}, expectGen, expectCapGen, prevEnforce, "", late, false)
	if err != nil {
		return false, err
	}
	if enforce && n.runtimes != nil {
		if owner := n.runtimes.ownerOf(id); owner != nil && owner != h {
			return false, readonlyStartUnsupported()
		}
	}
	if !late && enforce && req != nil {
		if h.agent() != agyAgent {
			req.EnforceReadonly = true
		} else if err = n.applyAgySession(ctx, h, id, cmp.Or(roState.Launcher, fallbackLauncher), req, true, setChannel); err != nil {
			return false, err
		}
	}
	return enforce, nil
}
func (h *runtimeConn) agySandboxSentLocked() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agySandboxSent
}
func (n *Node) planThen(id string) string {
	if st, ok := n.state.get(id); ok {
		return st.PlanThen
	}
	return ""
}
func (n *Node) exitPlanThen(id string) string {
	if st, ok := n.state.get(id); ok {
		return secgate.ExitPlanThen(st.DispatchReadonly, st.PlanThen, st.AppMode)
	}
	return ""
}
func preserveOrClearPlanThen(st *sessionState, fallbackPrev, newMode string, keepSelf bool) bool {
	if st == nil {
		return false
	}
	next, changed := secgate.PreserveOrClearPlanThen(st.AppMode, st.PlanThen, fallbackPrev, newMode, st.DispatchReadonly)
	if changed {
		st.PlanThen = next
	}
	if newMode != "" && !keepSelf && st.PlanSelfEntered {
		st.PlanSelfEntered, changed = false, true
	}
	return changed
}
func (n *Node) preserveSessionPlanThen(id, prevMode, newMode string) {
	if n.state == nil || newMode == "" {
		return
	}
	n.state.update(id, func(st *sessionState) bool { return preserveOrClearPlanThen(st, prevMode, newMode, false) })
}
func (n *Node) enterPlanMode(id, prevMode string) {
	if n.state == nil || id == "" {
		return
	}
	n.state.updateOrCreate(id, sessionState{}, func(st *sessionState) bool {
		nextThen, nextSelf, changed := secgate.EnterPlanState(st.AppMode, st.PlanThen, prevMode, st.PlanSelfEntered, st.DispatchReadonly)
		if changed {
			st.PlanThen, st.PlanSelfEntered = nextThen, nextSelf
		}
		return changed
	})
}
func (n *Node) prepareExitPlan(id string, raw []byte, ix *proto.Interaction) {
	var self bool
	if n.state != nil {
		st, _ := n.state.get(id)
		self = st.PlanSelfEntered
	}
	secgate.PrepareExitPlan(raw, ix, n.exitPlanThen(id), self)
}
func (n *Node) clearPlanSelfEntered(id string) {
	if n.state != nil && id != "" {
		n.state.update(id, func(st *sessionState) bool { ch := st.PlanSelfEntered; st.PlanSelfEntered = false; return ch })
	}
}
func (n *Node) resolvePlanApproval(id, from string, ix proto.Interaction, res proto.Resolution, desktop bool) string {
	n.clearPlanSelfEntered(id)
	mode := secgate.ResolvedPlanAfterMode(ix.PlanThen, res.Mode, proto.ModeBypass, n.isDispatchReadonly(id))
	if desktop {
		mode = claudedesktop.StartMode(mode) // Desktop drops bypassPermissions, including a saved plan_then choice.
	}
	if n.peer != nil && res.ModeActor != nil {
		_ = n.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{SessionID: id, From: from, To: mode, Actor: res.ModeActor})
	}
	return mode
}

// How long, and how often, the node looks at the terminal while a plan waits to be decided. Long: a plan approved in
// the terminal with "manually approve" is followed at once by a permission dialog, which hides the footer until it is
// answered.
var (
	planThenWatch = 10 * time.Minute
	planThenEvery = 3 * time.Second
)

// planThenSet bounds pressing the session over to its mode (modelpool.DriveTuiMode, whose waits have to fit in it).
const planThenSet = 20 * time.Second

// terminalDecided marks an ask whose question the terminal's own dialog answered: its card is withdrawn as dismissed
// (decided on the computer), where a hook that merely went away is cancelled.
type terminalDecided = hooks.TerminalDecision

type terminalDecidedKey = hooks.TerminalKey

type planWatchPort struct{ updateDeps }

func (p planWatchPort) ReadPane(ctx context.Context, pane string) (string, error) {
	return p.n.readPane(ctx, pane, "visible", 60)
}

// planAfterTerminal watches the TUI footer while a plan card is open: when the terminal decides the plan it calls
// decidedHere once and moves the session to the recorded PlanThen mode if the terminal picked another.
func (n *Node) planAfterTerminal(id string, decidedHere func()) (stop func()) {
	return modelpool.WatchPlanAfterTerminal(planThenWatch, planThenEvery, planThenSet, id, short(id), n.planThen(id), decidedHere, planWatchPort{updateDeps{n}})
}
