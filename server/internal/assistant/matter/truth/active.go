package truth

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgentLive is the matter carrier test: an observed working session is live
// even when its current command looks repetitive or its progress timestamp
// has not advanced. Stalled-work and no-progress watches own that judgment;
// the unattended-matter sweep must not turn a live polling command into a
// missing carrier. A cleanly stopped session gets a short settling grace so
// turn completion and handoff can catch up.
func AgentLive(session proto.Session, now time.Time, settle time.Duration) bool {
	if runtime.SilentRow(session) || runtime.UpstreamRow(session) {
		return false
	}
	// Match ParkPresence's execution evidence even before native turn verification.
	if dispatchguard.Executing(session) || session.QueuedRelayed > 0 || session.Compaction.Running() {
		return true
	}
	if runtime.UnverifiedAgyTurn(session) {
		return false
	}
	if runtime.SessionActive(session) {
		return true
	}
	return runtime.CleanlyStopped(session) && runtime.RecentlyActive(session, now, settle)
}

// ProgressLive reports whether the supervisor received a task progress report
// inside the task's active window. That report is independent of the node's
// session timestamps and is evidence that the work still has a next step.
func ProgressLive(reportedAt, now time.Time, ttl time.Duration) bool {
	return !reportedAt.IsZero() && ttl > 0 && now.Sub(reportedAt) < ttl
}

// StartupGrace bounds how long a newly created task with no linked Agent,
// start failure, or post-launch supervision state is treated as live while its
// asynchronous launch finishes starting.
const StartupGrace = 2 * time.Minute

// StartupGraceActive reports whether a freshly created task is still inside its
// bounded startup grace window relative to createdAt. Tasks with a recorded start
// failure, a linked Agent, or post-launch supervision state receive no grace so
// genuine failures and unattended work alert immediately. A 30-second negative skew
// tolerance (matching one supervision sweep tick) covers tasks created concurrently
// after the tick captured now while still rejecting far-future timestamps.
func StartupGraceActive(createdAt, now time.Time, grace time.Duration, hasAgents, hasStartError, hasSupervisionState bool) bool {
	if createdAt.IsZero() || grace <= 0 || hasAgents || hasStartError || hasSupervisionState {
		return false
	}
	age := now.Sub(createdAt)
	return age >= -30*time.Second && age < grace
}

// QueuedLaunchActive reports whether a started-plan queue entry represents an active
// launch or scheduling wait (placement, workspace, admission, quota, reconnect) rather
// than a skipped/failed task, workflow budget pause, or prerequisite wait. Prerequisite
// queues stay governed by Sweep's dependency rules so a dead step in the same Matter
// tree cannot be masked by its waiting successor.
func QueuedLaunchActive(queueKey string, skipped bool, taskErr string) bool {
	if skipped || taskErr != "" {
		return false
	}
	switch queueKey {
	case "todo_blockers", "request_prerequisites", "workflow_budget_paused":
		return false
	}
	return true
}

// ReviewActive reports whether a supervised task's review, owner-wait settle, or rework
// window keeps it attended without needing a live Agent.
func ReviewActive(autoReview, waitActive, decidedParkUntold, legacyPriorityOpen bool, state string, pendingSince, updatedAt, now time.Time, settle, reworkGrace time.Duration) bool {
	if autoReview || waitActive || decidedParkUntold || legacyPriorityOpen {
		return true
	}
	switch state {
	case ownerwait.StatePendingReview:
		return now.Sub(pendingSince) < settle
	case "rework":
		return now.Sub(updatedAt) < reworkGrace
	}
	return false
}
