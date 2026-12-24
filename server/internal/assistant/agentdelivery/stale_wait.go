package agentdelivery

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsRuntimeExternalWait reports whether w is a blocked/external state written from
// task runtime rules (TaskRuntimeWork / startRuntimeCIWatch), distinct from
// background tasks, /loop, usage-limit waits, or closeout/model waits.
func IsRuntimeExternalWait(w proto.WorkState) bool {
	return w.Phase == proto.WorkBlocked && w.On == proto.WaitExternal &&
		w.By == "rule" && w.Wait != "" && w.ResetsAt.IsZero() && w.Closeout == nil
}

// ClearStaleExternalWait clears a stale blocked/external wait (such as a cancelled
// CI watch or a task-runtime external wait whose task left waiting), preserving
// TurnAt and By so backfill does not re-triage the same stopped turn.
// Background tasks, /loop waits, usage-limit waits, and non-external waits are preserved.
func ClearStaleExternalWait(e *db.SessionWork) bool {
	w := &e.Work
	if w.Phase != proto.WorkBlocked || w.On != proto.WaitExternal || !w.ResetsAt.IsZero() {
		return false
	}
	if w.Wait == "" && w.CI == nil {
		return false
	}
	e.WakeAt, w.WakeAt, w.CI = nil, time.Time{}, nil
	w.Phase, w.On, w.Wait, w.Then, w.Line = "", "", "", "", ""
	if w.By == "" {
		w.By = "rule"
	}
	return true
}

// CancelCIWatch cancels an active CI watch and clears its stale blocked/external
// wait when the entry was only waiting on CI or task-runtime external checks.
func CancelCIWatch(e *db.SessionWork) {
	if !ClearStaleExternalWait(e) {
		e.WakeAt, e.Work.WakeAt, e.Work.CI = nil, time.Time{}, nil
	}
}

// ClearWakeOrRuntimeWait clears a pending wake on e and, when e held a CI watch or
// a task-runtime external wait, exits its stale blocked/external state as well.
func ClearWakeOrRuntimeWait(e *db.SessionWork) {
	if e.Work.CI != nil || IsRuntimeExternalWait(e.Work) {
		CancelCIWatch(e)
		return
	}
	ClearWake(e)
}

// RetireTodoWorkEntry clears pending wake, CI watch, work card, and any stale
// runtime/CI blocked/external wait when a todo completes or fails, then marks RetiredAt.
func RetireTodoWorkEntry(e *db.SessionWork, settle bool, now time.Time) {
	staleWait := IsRuntimeExternalWait(e.Work) || e.Work.CI != nil ||
		(settle && e.Work.Phase == proto.WorkBlocked && e.Work.On == proto.WaitExternal && e.Work.ResetsAt.IsZero() && e.Work.Wait != "")
	e.WakeAt, e.Work.WakeAt, e.Work.CI, e.InteractionID, e.Work.InteractionID = nil, time.Time{}, nil, "", ""
	e.OwnerContinued = false
	if staleWait {
		e.Work.Phase, e.Work.On, e.Work.Wait, e.Work.Then, e.Work.Line = "", "", "", "", ""
		if e.Work.By == "" {
			e.Work.By = "rule"
		}
	}
	e.Work.RetiredAt, e.Work.RetiredTurnAt = now, time.Time{}
	e.UpdatedAt = now
}

// SyncRuntimeExternalWait clears or refreshes a session's stale runtime/CI
// blocked/external wait after its task leaves TaskPhaseWaiting (or clears WaitState).
// doneLine, when non-empty, updates a non-closeout entry to WorkDone with that line.
func SyncRuntimeExternalWait(e *db.SessionWork, doneLine string, now time.Time) bool {
	if e == nil {
		return false
	}
	if !IsRuntimeExternalWait(e.Work) && !(e.Work.CI != nil && e.Work.Phase == proto.WorkBlocked && e.Work.On == proto.WaitExternal && e.Work.ResetsAt.IsZero()) {
		return false
	}
	if !ClearStaleExternalWait(e) {
		return false
	}
	if doneLine != "" && e.Work.Closeout == nil {
		e.Work.Phase, e.Work.Line = proto.WorkDone, doneLine
	}
	e.UpdatedAt = now
	return true
}

// IsSystemCIWatch reports whether entry carries a system-managed CI or runtime
// external watch for session c's current turn.
func IsSystemCIWatch(c proto.Session, entry db.SessionWork, hasEntry bool) bool {
	if c.Work != nil && (c.Work.CI != nil || IsRuntimeExternalWait(*c.Work)) {
		return true
	}
	return hasEntry && SameTurn(c.UpdatedAt, entry.TurnAt) && (entry.Work.CI != nil || IsRuntimeExternalWait(entry.Work))
}

// IsZombieRuntimeExternalWait reports whether w is a persisted runtime external
// wait with no active wake or CI watch whose task is no longer in waiting state.
func IsZombieRuntimeExternalWait(w proto.WorkState, taskStillWaiting bool) bool {
	return !taskStillWaiting && IsRuntimeExternalWait(w) && w.WakeAt.IsZero() && w.CI == nil
}
