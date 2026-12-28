package reconcile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExecutionState is the unified conversation execution state shared across read, switch, and drain paths.
type ExecutionState struct{ code string }

var (
	StateIdle       = ExecutionState{code: "idle"}
	StateRunning    = ExecutionState{code: "running"}
	StatePaused     = ExecutionState{code: "paused"}
	StateRecovering = ExecutionState{code: "recovering"}
	StateBlocked    = ExecutionState{code: "blocked"}
)

func (s ExecutionState) String() string {
	if s.code == "" {
		return StateIdle.code
	}
	return s.code
}
func (s ExecutionState) Valid() bool {
	return s == StateIdle || s == StateRunning || s == StatePaused || s == StateRecovering || s == StateBlocked
}

// ConversationSignals holds runtime, manager, and patrol inputs for execution-state derivation.
type ConversationSignals struct {
	row                                                                               proto.Session
	managerQueued                                                                     int
	managerHeld                                                                       bool
	managerQueueKnown, hasPendingInteract, draining, logicalSwitchPending, userPaused bool
	patrolRecovering                                                                  bool
	patrolBlocker                                                                     string
}

// Held marks that what the manager queued can't go in as the conversation is now: it does not keep it from being switched,
// which may be what lets it in.
func (in ConversationSignals) Held(held bool) ConversationSignals {
	in.managerHeld = held
	return in
}

func NewConversationSignals(row proto.Session, pendingInteract bool, managerQueued int, managerQueueKnown, draining, logicalSwitchPending, userPaused, patrolRecovering bool, patrolBlocker string) ConversationSignals {
	return ConversationSignals{
		row: row, hasPendingInteract: pendingInteract, managerQueued: max(0, managerQueued), managerQueueKnown: managerQueueKnown,
		draining: draining, logicalSwitchPending: logicalSwitchPending, userPaused: userPaused,
		patrolRecovering: patrolRecovering, patrolBlocker: strings.TrimSpace(patrolBlocker),
	}
}

// ExecutionView is the unified derived execution state for read tools, switch guards, and relay draining.
type ExecutionView struct {
	exec                                               ExecutionState
	reason                                             string
	queuedTotal, runtimeQueued, managerQueued          int
	needsYou, switchBlocked, busyForSwitch, acceptsDrn bool
	suppressDirect                                     bool
}

func (v ExecutionView) State() ExecutionState    { return v.exec }
func (v ExecutionView) Reason() string           { return v.reason }
func (v ExecutionView) QueuedTotal() int         { return v.queuedTotal }
func (v ExecutionView) RuntimeQueued() int       { return v.runtimeQueued }
func (v ExecutionView) ManagerQueued() int       { return v.managerQueued }
func (v ExecutionView) NeedsYou() bool           { return v.needsYou }
func (v ExecutionView) SwitchBlocked() bool      { return v.switchBlocked }
func (v ExecutionView) BusyForSwitch() bool      { return v.busyForSwitch }
func (v ExecutionView) AcceptsDrain() bool       { return v.acceptsDrn }
func (v ExecutionView) SuppressDirectSend() bool { return v.suppressDirect }
func (v ExecutionView) ListMark() string {
	if v.exec == StatePaused || v.exec == StateRecovering || v.exec == StateBlocked {
		return v.exec.String()
	}
	return ""
}
func (v ExecutionView) ReadHeaderSuffix(projectedState string) string {
	if (projectedState == proto.StateIdle || projectedState == proto.StateUnread || projectedState == "") && v.ListMark() != "" {
		return fmt.Sprintf(" · execution=%s, queued=%d, reason=%s", v.exec.String(), v.queuedTotal, v.reason)
	}
	return ""
}

// DeriveConversationState derives the unified 5-state execution view from runtime and manager signals.
func DeriveConversationState(in ConversationSignals) ExecutionView {
	row := in.row
	relayed := int(row.QueuedRelayed)
	runtimeQueued, runtimeWaiting := max(0, len(row.Queued)-relayed), len(proto.WaitingQueued(row))
	managerQueued := in.managerQueued
	if !in.managerQueueKnown {
		managerQueued = max(in.managerQueued, relayed)
	}
	bgRunning, compacting := todoruntime.BackgroundRunning(row), row.Compaction.Running()
	pendingSwitch, pendingInput := row.PendingSwitchValue() != nil || in.logicalSwitchPending, logicalrow.HasPendingInput(&row)
	patrolBlocker := strings.TrimSpace(in.patrolBlocker)
	needsYou, sessionBlocked := row.State == proto.StateNeedsYou || row.PendingInteractions > 0 || in.hasPendingInteract, row.Status == proto.StatusBlocked
	// Pure StatusWorking keeps switchBlocked=false, busyForSwitch=true so convswitch FreshSegment still queues it.
	switchBlocked := needsYou || sessionBlocked || patrolBlocker != "" || row.Starting || bgRunning || compacting ||
		len(row.Queued) > 0 || runtimeQueued > 0 || managerQueued > 0 && !in.managerHeld || in.userPaused
	// SuppressDirectSend only guards paused/isolated runtime queues, explicit user pause, or in-flight patrol recovery;
	// it never freezes manager queue delivery/reconciliation on pending_interaction or StatusBlocked.
	suppressDirect := runtimeWaiting > 0 || in.userPaused || in.patrolRecovering || patrolBlocker != ""
	out := ExecutionView{
		queuedTotal: runtimeQueued + managerQueued, runtimeQueued: runtimeQueued, managerQueued: managerQueued,
		needsYou: needsYou, switchBlocked: switchBlocked, busyForSwitch: switchBlocked || row.Status == proto.StatusWorking,
		suppressDirect: suppressDirect,
	}
	switch {
	case needsYou:
		out.exec, out.reason = StateBlocked, "pending_interaction"
	case sessionBlocked:
		out.exec, out.reason = StateBlocked, "session_blocked"
	case patrolBlocker != "":
		out.exec, out.reason = StateBlocked, patrolBlocker
	case row.Starting:
		out.exec, out.reason = StateRunning, "session_starting"
	case row.Status == proto.StatusWorking:
		out.exec, out.reason = StateRunning, "turn_running"
	case bgRunning:
		out.exec, out.reason = StateRunning, "background_running"
	case compacting:
		out.exec, out.reason = StateRunning, "compaction_running"
	case pendingSwitch:
		out.exec, out.reason = StateRecovering, "switch_pending"
	case in.patrolRecovering:
		out.exec, out.reason = StateRecovering, "patrol_recovering"
	case in.draining:
		out.exec, out.reason = StateRecovering, "relay_draining"
	// A failed kept message still holds the queue for the owner's Retry or Delete.
	// Only report recovery while at least one input could still be in flight.
	case pendingInput && !slices.ContainsFunc(*row.Undelivered, func(m proto.UndeliveredMessage) bool {
		return m.State != proto.UndeliveredFailed
	}):
		out.exec, out.reason = StateBlocked, "input_delivery_failed"
	case pendingInput:
		out.exec, out.reason = StateRecovering, "input_delivery_pending"
	case runtimeWaiting > 0:
		out.exec, out.reason = StatePaused, "runtime_queue_paused"
	case in.userPaused:
		out.exec, out.reason = StatePaused, "user_paused"
	case managerQueued > 0:
		out.exec, out.reason, out.acceptsDrn = StatePaused, "manager_queue_waiting", true
	default:
		out.exec, out.acceptsDrn = StateIdle, true
	}
	return out
}
