// Wave 12-3 supervision-round lifecycle: settle detection, the all-tools
// wait and round decisions. The node root owns the process struct, the
// process table and the node/keeper locks; this package runs the state
// machine behind the explicit W123RoundProc/W123RoundDeps ports. Lock order
// and the copy-under-lock rules stay exactly as in the root implementation.
package assistant

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
)

// W123RoundMinClaude is the first Claude Code version supporting
// --resume-session-at.
var W123RoundMinClaude = [3]int{2, 1, 322}

// W123RoundToolSet is the PERSONA_TOOL_SET a supervision round asks for.
const W123RoundToolSet = "supervise"

// W123RoundBuiltinTools are the built-in tools a supervision round gets.
const W123RoundBuiltinTools = "Bash,Read,Write,Skill,ToolSearch"

// Round decision outcomes, matching the root answer context/why values.
const (
	W123RoundFresh          = "fresh"
	W123RoundKept           = "kept"
	W123RoundWhyBusy        = "busy"
	W123RoundWhyUnsupported = "unsupported"
	W123RoundWhyNoAnchor    = "no_anchor"
	W123RoundWhyStartFailed = "start_failed"
)

// W123RoundPoll is how often the all-tools wait looks again.
const W123RoundPoll = 50 * time.Millisecond

// W123RoundStopExitWait bounds how long a Stop-ended round process may take
// to exit after the wait began.
const W123RoundStopExitWait = 10 * time.Second

// W123SpawnRound is the portable spawn decision superviseRound returns.
type W123SpawnRound struct {
	anchor  string
	toolSet string
	rewind  bool
}

// Anchor returns the transcript anchor to resume at.
func (s W123SpawnRound) Anchor() string { return s.anchor }

// ToolSet returns the PERSONA_TOOL_SET for the spawn.
func (s W123SpawnRound) ToolSet() string { return s.toolSet }

// Rewind reports the spawn is a rewind rather than a supervision round.
func (s W123SpawnRound) Rewind() bool { return s.rewind }

// W123RoundOutcome is the answer sink the round decision writes to.
type W123RoundOutcome interface {
	W123Set(context, why string)
	W123Size(bytes int64)
}

// W123RoundProc is the assistant process projection. Lock/Unlock bracket
// the locked field readers; atomic readers need no lock.
type W123RoundProc interface {
	Raw() any
	Lock()
	Unlock()
	ID() string
	Alive() bool
	Agent() string
	ClaudeVersionLocked() string
	Round() bool
	Born() time.Time
	LastOut() int64
	Reading() int32
	SetLastOut(v int64)
	AddReading(delta int32)
	BusyLocked() bool
	CompactingLocked() bool
	ManualLocked() bool
	TasksLocked() int
	ControlsLocked() int
	WrittenAnyHeldLocked() bool
	CodexBusyLocked() bool
	RetireLocked() bool
	SettleArmedLocked() bool
	SetSettleArmedLocked(v bool)
	AwaitedLocked() bool
	SetAwaitedLocked(v bool)
	AwaitStoppedLocked() bool
	SetAwaitStoppedLocked(v bool)
	Exited() <-chan struct{}
	Stop()
	InvalidateTasksLocked()
	ForgetTaskInventoryLocked()
}

// W123RoundClock supplies the test-overridable settle duration.
type W123RoundClock interface {
	SettleDuration() time.Duration
}

// W123RoundDeps lists the node operations the round state machine uses.
// LockNode/UnlockNode bracket node-table reads; the other *Locked methods
// assume the node lock is held.
type W123RoundDeps interface {
	W123RoundClock
	Logf(format string, args ...any)
	TurnWait() time.Duration
	HasRunningSubagent(id string) bool
	LockNode()
	UnlockNode()
	HookActiveLocked(id string) bool
	RecoveringLocked(id string) bool
	ProcessSessionLocked(id string, p W123RoundProc) bool
	TakeAssistantLocked(id string)
	RetireAuthority(stop bool, p W123RoundProc)
	ProcessSession(id string, p W123RoundProc) bool
	SettleConversationEdit(p W123RoundProc)
	TakeLife(id string) func()
	ClearTasks(id string)
	NotifySessionsSoon()
	ScheduleSettled(p W123RoundProc, wait time.Duration)
	CancelAssistantRecovery(id string)
	LocalSessionProc(id string) W123RoundProc
	TranscriptPath(id string) string
	ClaudeVersion(ctx context.Context) string
}

// W123RoundWorkingLocked reports whether stopping p would lose work. Caller
// holds p.mu.
func W123RoundWorkingLocked(p W123RoundProc) bool {
	return p.TasksLocked() > 0 || W123RoundWorkingBesidesLocked(p)
}

// W123RoundWorkingBesidesLocked reports the non-task working states. Caller
// holds p.mu.
func W123RoundWorkingBesidesLocked(p W123RoundProc) bool {
	if p.BusyLocked() || p.CompactingLocked() || p.ManualLocked() || p.WrittenAnyHeldLocked() {
		return true
	}
	return p.CodexBusyLocked()
}

// W123RoundOnlyTerminalsLocked reports a Codex process kept working only by
// background terminals. Caller holds p.mu.
func W123RoundOnlyTerminalsLocked(p W123RoundProc) bool {
	return p.Agent() == "codex" && p.Alive() && p.TasksLocked() > 0 && !W123RoundWorkingBesidesLocked(p)
}

// W123RoundWorkWord builds the log word describing what keeps p working.
// Caller holds p.mu.
func W123RoundWorkWord(p W123RoundProc) string {
	var parts []string
	if p.BusyLocked() {
		parts = append(parts, "a turn")
	}
	if n := p.TasksLocked(); n > 0 {
		parts = append(parts, strconv.Itoa(n)+" background task(s)")
	}
	if p.CompactingLocked() || p.ManualLocked() {
		parts = append(parts, "a compaction")
	}
	if p.WrittenAnyHeldLocked() {
		parts = append(parts, "a held message")
	}
	if len(parts) == 0 {
		return "nothing now"
	}
	return strings.Join(parts, ", ")
}

// W123RoundQuiet is the time since the latest send/output, or zero while the
// reader is on a line.
func W123RoundQuiet(p W123RoundProc) time.Duration {
	if p.Reading() > 0 {
		return 0
	}
	return time.Since(p.Born()) - time.Duration(p.LastOut())
}

// W123RoundPrinted restarts the quiet interval after output or a send.
func W123RoundPrinted(p W123RoundProc) {
	p.SetLastOut(int64(time.Since(p.Born())))
}

// W123RoundLineRead notes the reader finished a line and returned to the pipe.
func W123RoundLineRead(p W123RoundProc) {
	W123RoundPrinted(p)
	p.AddReading(-1)
}

// W123RoundSettledLocked reports p is not working and has been quiet for the
// settle duration. Caller holds p.mu.
func W123RoundSettledLocked(d W123RoundClock, p W123RoundProc) bool {
	return !W123RoundWorkingLocked(p) && W123RoundQuiet(p) >= d.SettleDuration()
}

// W123RoundSupervise decides how a round for id goes in and records the
// outcome on r.
func W123RoundSupervise(ctx context.Context, d W123RoundDeps, r W123RoundOutcome,
	id string, p W123RoundProc, agent string, guest bool) W123SpawnRound {
	kept := func(why string) W123SpawnRound {
		r.W123Set(W123RoundKept, why)
		d.Logf("assistant %s: supervision round goes in as before (%s)", id, why)
		return W123SpawnRound{}
	}
	if id == "" || agent != "claude" || guest {
		return kept(W123RoundWhyUnsupported)
	}
	version := ""
	if p != nil && p.Alive() {
		subagentBusy := p.Agent() == "claude" && d.HasRunningSubagent(id)
		p.Lock()
		busy := W123RoundWorkingLocked(p) || subagentBusy
		other := p.Agent() != "claude"
		version = p.ClaudeVersionLocked()
		p.Unlock()
		if other {
			return kept(W123RoundWhyUnsupported)
		}
		if busy {
			return kept(W123RoundWhyBusy)
		}
	}
	path := d.TranscriptPath(id)
	if path == "" {
		return kept(W123RoundWhyNoAnchor)
	}
	tr, err := ParseRoundAnchor(path)
	if err != nil {
		d.Logf("assistant %s: read its transcript for the round: %v", id, err)
		return kept(W123RoundWhyNoAnchor)
	}
	r.W123Size(tr.Size())
	if version = cmp.Or(version, tr.Version()); version == "" {
		version = d.ClaudeVersion(ctx)
	}
	if !termhost.VersionAtLeast(version, W123RoundMinClaude) {
		return kept(W123RoundWhyUnsupported)
	}
	if tr.Anchor() == "" {
		return kept(W123RoundWhyNoAnchor)
	}
	r.W123Set(W123RoundFresh, "")
	return W123SpawnRound{anchor: tr.Anchor(), toolSet: W123RoundToolSet}
}

// W123RoundStopSettled waits for p to settle, then detaches it from the
// process table. See the root lock-order comments; the node and process locks
// are held across the table lookup as in the original.
func W123RoundStopSettled(ctx context.Context, d W123RoundDeps, p W123RoundProc) bool {
	deadline := time.Now().Add(d.SettleDuration())
	for {
		subagentActive := p.Agent() == "claude" && p.Alive() && d.HasRunningSubagent(p.ID())
		d.LockNode()
		hookActive := d.HookActiveLocked(p.ID())
		recovering := d.RecoveringLocked(p.ID())
		p.Lock()
		alive, current := p.Alive(), d.ProcessSessionLocked(p.ID(), p)
		working := alive && (W123RoundWorkingLocked(p) || subagentActive || p.ControlsLocked() > 0 || recovering || hookActive)
		wait := d.SettleDuration() - W123RoundQuiet(p)
		stop := !alive || current && !working && wait <= 0
		if stop && current {
			d.TakeAssistantLocked(p.ID())
			p.InvalidateTasksLocked()
		}
		p.Unlock()
		d.RetireAuthority(stop && current, p) // p released: n->k, not p->k (#33387)
		d.UnlockNode()
		if stop && alive {
			p.Stop()
		}
		if wait = min(wait, time.Until(deadline)); stop || !current || working || wait <= 0 {
			return stop
		}
		select {
		case <-time.After(wait):
		case <-p.Exited():
		case <-ctx.Done():
			return false
		}
	}
}

// W123RoundSettleSoon arms the one settle look for p.
func W123RoundSettleSoon(d W123RoundDeps, p W123RoundProc) {
	p.Lock()
	armed := p.SettleArmedLocked()
	p.SetSettleArmedLocked(true)
	p.Unlock()
	if !armed {
		d.ScheduleSettled(p, d.SettleDuration())
	}
}

// W123RoundSettled runs the settle look for a round process and lets it go
// once settled.
func W123RoundSettled(ctx context.Context, d W123RoundDeps, p W123RoundProc) {
	subagentActive := p.Agent() == "claude" && p.Alive() && d.HasRunningSubagent(p.ID())
	p.Lock()
	if !p.Alive() {
		p.SetSettleArmedLocked(false)
		p.Unlock()
		return
	}
	if !W123RoundSettledLocked(d, p) || subagentActive {
		wait := d.SettleDuration() // working: what ends it may print nothing
		if !W123RoundWorkingLocked(p) && !subagentActive {
			wait -= W123RoundQuiet(p)
		}
		turnOver := W123RoundOnlyTerminalsLocked(p) && W123RoundQuiet(p) >= d.SettleDuration()
		p.Unlock()
		if turnOver {
			d.SettleConversationEdit(p)
		}
		d.ScheduleSettled(p, wait)
		return
	}
	p.SetSettleArmedLocked(false)
	retire := p.RetireLocked()
	p.Unlock()
	d.SettleConversationEdit(p)
	if retire {
		unlock := d.TakeLife(p.ID())
		current := d.ProcessSession(p.ID(), p)
		if current && W123RoundStopSettled(ctx, d, p) {
			d.ClearTasks(p.ID())
			if p.Round() {
				d.Logf("assistant %s: the supervision round's process that took a message needing every tool settled: let go, the next message starts with every tool", p.ID())
			} else {
				d.Logf("assistant %s: the process with a revised supervision policy settled: let go, the next message starts with the updated policy", p.ID())
			}
		}
		unlock()
	}
	d.NotifySessionsSoon()
}

// W123RoundAwaitTurn waits while p runs a turn, up to TurnWait. The caller
// holds the conversation's typing and assistantLife locks.
func W123RoundAwaitTurn(ctx context.Context, d W123RoundDeps, p W123RoundProc) {
	start := time.Now()
	deadline := start.Add(d.TurnWait())
	p.Lock()
	if p.RetireLocked() {
		p.Unlock()
		return
	}
	p.SetAwaitedLocked(true)
	p.Unlock()
	waited, outcome := false, ""
	var stopExit time.Time
	defer func() {
		p.Lock()
		p.SetAwaitedLocked(false)
		p.SetAwaitStoppedLocked(false)
		p.Unlock()
		if waited {
			d.Logf("assistant %s: a message that needs every tool waited %s for a supervision round's turn: %s", p.ID(),
				time.Since(start).Round(time.Millisecond), outcome)
		}
	}()
	tick := time.NewTicker(W123RoundPoll)
	defer tick.Stop()
	for {
		d.LockNode()
		current, recovering := d.ProcessSessionLocked(p.ID(), p), d.RecoveringLocked(p.ID())
		d.UnlockNode()
		if recovering {
			d.CancelAssistantRecovery(p.ID())
		}
		p.Lock()
		if p.AwaitStoppedLocked() && stopExit.IsZero() {
			stopExit = time.Now().Add(W123RoundStopExitWait)
		}
		switch {
		case !p.Alive():
			outcome = "exited"
		case p.AwaitStoppedLocked() && time.Now().Before(stopExit):
		case !current:
			outcome = "replaced"
		case !(p.BusyLocked() || p.CompactingLocked() || p.ManualLocked() || p.WrittenAnyHeldLocked()):
			outcome = "turn_ended"
		case !time.Now().Before(deadline):
			outcome = "bound"
		}
		if outcome != "" {
			if p.AwaitStoppedLocked() {
				outcome = "stopped"
			}
			p.SetAwaitedLocked(false)
			p.SetAwaitStoppedLocked(false)
		}
		p.Unlock()
		if outcome != "" {
			return
		}
		waited = true
		select {
		case <-tick.C:
		case <-p.Exited():
		case <-ctx.Done():
			outcome = "ctx"
			return
		}
	}
}

// W123RoundStopAwaited ends p when a message waits on it. Returns true when it
// did.
func W123RoundStopAwaited(d W123RoundDeps, id string) bool {
	p := d.LocalSessionProc(id)
	if p == nil {
		return false
	}
	p.Lock()
	awaited := p.AwaitedLocked()
	if awaited {
		p.SetAwaitStoppedLocked(true)
		p.ForgetTaskInventoryLocked()
	}
	p.Unlock()
	if awaited {
		p.Stop() // takes the process lock itself
	}
	return awaited
}
