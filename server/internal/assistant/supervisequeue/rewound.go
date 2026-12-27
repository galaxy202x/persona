package supervisequeue

import (
	"slices"
	"time"

	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/proto"
)

// Settlement is what shows that a signal was dealt with after the message that told it, when a rewind took that message out. The zero one
// is ByState's.
type Settlement struct{ followUp, work bool }

// ByFollowUp: nothing about the task says so. A review by its supervisor since, or a message to its Agent, does.
func ByFollowUp() Settlement { return Settlement{followUp: true} }

// ByWork: as ByFollowUp, or what it is about has been at work again since.
func ByWork() Settlement { return Settlement{followUp: true, work: true} }

// ByState: the signal names a state that is looked at again before it is told, by its key. While that lasts, it stands, whatever its
// supervisor did about it.
func ByState() Settlement { return Settlement{} }

// SettledBy says which goes for a kind. Every kind is looked at again before it is told as well: a closed task settles it, for one.
// The owner's instruction to a direction (owner_words without a task) has no supervision, so nothing settles it. handed: this one is what
// its supervisor has to do itself, or no state says. looked: this one is looked at again, though its kind is not.
func SettledBy(kind string, handed, looked bool) Settlement {
	if handed {
		return ByFollowUp()
	} else if looked {
		return ByState()
	}
	switch kind {
	case "idle", "unjudged", "interrupted", "stalled", "direction_idle", "leader_down":
		return ByWork()
	case "acceptance_recheck", "admission_wait", "agent_send_replies", "all_stopped", "ask", "bg_job_alert", "bg_job_completed", "bg_job_escalated",
		"blockers_unblocked", "cardless_wait", "covered_by_done", "decide", "decision_reply", "delivery_hold", "draft_pr", "escalated", "estimate_due",
		"foreground_stalled", "handoff_result", "loop_noop", "matter_escalated", "matter_unattended", "needs_user_external_info", "needs_you", "no_progress",
		"orphaned", "outage_recovery", "overdue", "owner_present", "parent_closeout", "park_contact_due", "park_pr_review_due", "parked_due", "parked_summary",
		"pr_conflict", "pr_event", "recheck", "review", "review_nudge", "stale_todo", "stuck", "stuck_escalated", "timed_out", "todo_ready",
		"topic_followup", "undecidable", "write_conflict":
		return ByState()
	}
	return ByFollowUp()
}

// TurnsOnly is agents without what a compaction of its own, which is no turn, shows of one: that it works, and when it moved.
func TurnsOnly(agents []proto.Session, compacting func(c *proto.Compaction, status string, updated time.Time) bool) []proto.Session {
	agents = slices.Clone(agents)
	for i, c := range agents {
		if compacting(c.Compaction, c.Status, c.UpdatedAt) {
			agents[i].State, agents[i].UpdatedAt = "", time.Time{}
		}
	}
	return agents
}

// Settled says a signal told at told was dealt with since. reviewed: its supervisor reviewed the task since; wrote: or wrote to one of its
// Agents. agents: the task's, as they are now. While the one the signal names (session on machine) is among them, what another one does
// says nothing about it, and what was written may have gone to another one unless it moved since. A signal that names none was raised when
// all of them had stopped.
func (by Settlement) Settled(reviewed, wrote bool, agents []proto.Session, machine, session string, told time.Time) bool {
	if i := slices.IndexFunc(agents, func(c proto.Session) bool { return c.SessionID == session && c.MachineID == machine }); i >= 0 && len(agents) > 1 {
		agents = agents[i : i+1]
		wrote = wrote && taskprojection.LastSessionProgress(agents[0]).After(told)
	}
	return by.followUp && (reviewed || wrote) ||
		by.work && slices.ContainsFunc(agents, func(c proto.Session) bool { return taskprojection.WorkedSince(c, told) })
}
