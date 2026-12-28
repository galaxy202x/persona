package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// Wave 12-2 idle-release policy and reapability decisions. The node root
// keeps the process fields; these functions are the node-free rule core behind
// the ReapDeps/Proc ports.

// IdleTimeout is how long an idle process is kept, unless the main
// conversation's release policy says otherwise (ReleaseWindow).
const IdleTimeout = 20 * time.Minute

// TaskMaxIdle bounds how long a process with background tasks or monitors is
// kept past its last turn.
const TaskMaxIdle = 12 * time.Hour

// CompactTimeout bounds how long a manual, idle or runtime compaction is allowed to run.
const CompactTimeout = 10 * time.Minute

// Give the interactive writer time to report its timeout and release inputs
// before the node steps in for a bridge that stopped responding.
func compactDeadline(p Proc, fallback time.Duration) time.Duration {
	if _, interactive := p.W122Compacting(); interactive {
		return tuisubmit.CompactWait + time.Minute
	}
	return fallback
}

// InputKeep is how long a message whose lifecycle never comes is remembered.
const InputKeep = time.Minute

// IdleCompactDefault is 75% of the standard context window, used when a process has not yet
// reported a window-specific idle compaction threshold.
const IdleCompactDefault = modelswitch.StandardWindow / 4 * 3

// ReleaseOf reads a policy's release fields via the node-free assistant core;
// one out of range stays zero.
func ReleaseOf(c assistantwire.IdleCompaction) ReleaseWindow {
	after, compactAt := assistant.ReleaseWindow(c)
	return NewReleaseWindow(after, compactAt)
}

// ReapableWith reports whether p is idle long enough to end, or no longer
// running; p.mu is held by the caller. Background tasks and monitors are
// children of the process (killed with it) and wake it when they report, so a
// process waiting on them stays (2026-10-30: a 23-minute background command
// was killed at minute 20 and the conversation never heard back).
func ReapableWith(p Proc, now time.Time, subagentActive bool, idleTimeout, taskMaxIdle, inputKeep time.Duration) bool {
	if !p.W122Attributable() {
		return true // exited but still in the table (its exit found another owner): nothing there to keep, busy or not
	}
	if running, _ := p.W122Compacting(); running {
		return now.Sub(p.W122LastActive()) > compactDeadline(p, CompactTimeout)
	}
	if p.W122Busy() || p.W122Manual() || p.W122ControlsLen() > 0 || writtenActive(p, now, inputKeep) {
		return false
	}
	if p.W122HasCodex() && p.W122CXBusy() {
		return false
	}
	if p.W122TasksLen() > 0 || subagentActive {
		return now.Sub(p.W122LastActive()) > taskMaxIdle
	}
	idle := idleTimeout
	if p.W122ReleaseAfter() > 0 {
		idle = p.W122ReleaseAfter()
	}
	return now.Sub(p.W122LastActive()) > idle
}

func writtenActive(p Proc, now time.Time, inputKeep time.Duration) bool {
	for _, w := range p.W122Written() {
		if w.Queued() || p.W122Lifecycle() && now.Sub(w.At()) <= inputKeep {
			return true
		}
	}
	return false
}

// IdleCompactable reports whether an about-to-be-let-go process has a context
// worth compacting first; p.mu is held. Threshold/role rules live in
// compactbeforeinput and are unit-tested there; the release token threshold
// replaces the window default.
func IdleCompactable(p Proc, defaultThreshold int) bool {
	threshold := compactbeforeinput.IdleThreshold(p.W122CompactIdleAt(), p.W122ReleaseCompactAt(), defaultThreshold)
	running, _ := p.W122Compacting()
	return compactbeforeinput.IdleCompactEligible(p.W122Agent(), p.W122Round(), running, p.W122Compacted(), p.W122ContextTokens(), threshold)
}

// IdleReleaseCompactionSuppressed applies the main/lead-only policy switch to
// a session state projection.
func IdleReleaseCompactionSuppressed(d ReapDeps, id string) bool {
	st := d.StateGet(id)
	return st.Found() && compactbeforeinput.ReleaseCompactionSuppressed(
		d.AgyMainLeadsOnly(), st.IsMain(), st.IsLeader(), st.TaskID() != "")
}
