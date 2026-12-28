package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
)

// Wave 12-2 idle sweep, compact-before-release and the reap loop. Lock
// ordering and the assistantLife/process-directory gates are unchanged; the
// node root implements ReapDeps.

type idleCandidate struct {
	id string
	p  Proc
}

// SweepAssistants is one look of reapAssistants: it compacts the idle processes
// worth compacting before they go (idleCompactable) and lets the other idle
// ones go (reapable).
func SweepAssistants(d ReapDeps) {
	d.Lock()
	ids := d.ActiveIDs()
	d.Unlock()
	release := d.Releases(ids)
	subagentBusy := d.RunningSubagentSet(ids)
	reloading := d.ReloadPreparing()
	d.Lock()
	now := time.Now()
	var stale Proc
	if s := d.TakeStaleSpare(now); s != nil {
		stale = s
	}
	var idle []idleCandidate
	var compact []Proc
	var timedOut []string
	for id, p := range d.ActiveProcesses() {
		hookActive := d.HookFlightActive(id)
		recovering := d.RecoveryLookup(id)
		p.W122Lock()
		p.W122SetRelease(release[id])
		if p.W122Manual() && now.Sub(p.W122LastActive()) > compactDeadline(p, d.CompactTimeout()) {
			p.W122MarkManualTimeout()
			timedOut = append(timedOut, id)
		}
		attributable := p.W122Attributable()
		subActive := p.W122Agent() == "claude" && subagentBusy[id]
		if ReapableWith(p, now, subActive, d.IdleTimeout(), d.TaskMaxIdle(), d.InputKeep()) && (!attributable || (!recovering && !hookActive)) {
			if p.W122ReleaseCompaction() {
				p.W122SetReleaseCompaction(false)
				timedOut = append(timedOut, id)
			}
			if !reloading && attributable && p.W122TasksLen() == 0 && !subActive && IdleCompactable(p, d.IdleCompactDefault()) &&
				!IdleReleaseCompactionSuppressed(d, id) {
				compact = append(compact, p)
			} else {
				idle = append(idle, idleCandidate{id: id, p: p})
			}
		}
		p.W122Unlock()
	}
	d.Unlock()
	for _, id := range timedOut {
		d.CompactionEnded(id, i18n.T("", "node-assistant-compact.timeout"))
	}
	d.SweepCompactions()
	for _, p := range compact {
		CompactIdle(d, p)
	}
	for _, item := range idle {
		ReapIdleProcess(d, item.id, item.p)
	}
	if stale != nil {
		stale.W122Lock()
		idleMS := int64(0)
		if lastActive := stale.W122LastActive(); !lastActive.IsZero() {
			idleMS = now.Sub(lastActive).Milliseconds()
		}
		stale.W122Unlock()
		d.LoggerPrintf("assistant: worker exit reason=spare_expired idle_ms=%d", idleMS)
		stale.W122Stop()
	}
}

// ReapIdleProcess releases one reapable process if no operation holds
// assistantLife, p is still registered for id, and p has not become active
// again since sweepAssistants inspected it.
func ReapIdleProcess(d ReapDeps, id string, p Proc) {
	unlock, ok := d.LifeTryTake(id)
	if !ok {
		return
	}
	defer unlock()
	ReapIdleHeld(d, id, p, false)
}

// ReapIdleHeld performs the release while the caller holds assistantLife.
func ReapIdleHeld(d ReapDeps, id string, p Proc, skipped bool) {
	now := time.Now()
	subActive := p.W122Agent() == "claude" && d.HasRunningSubagent(id)
	d.Lock()
	if d.ProcessSession(id) != p {
		d.Unlock()
		return
	}
	hookActive := d.HookFlightActive(id)
	recovering := d.RecoveryLookup(id)
	p.W122Lock()
	attributable := p.W122Attributable()
	reap := ReapableWith(p, now, subActive, d.IdleTimeout(), d.TaskMaxIdle(), d.InputKeep()) && (!attributable || (!recovering && !hookActive))
	idleMS := int64(0)
	if lastActive := p.W122LastActive(); !lastActive.IsZero() {
		idleMS = now.Sub(lastActive).Milliseconds()
	}
	if reap && skipped {
		p.W122MarkCompacted()
	}
	p.W122Unlock()
	if !reap {
		d.Unlock()
		return
	}
	d.TakeAssistantLocked(id)
	d.RetireAuthority(true, p, false)
	if p.W122HasCodex() {
		p.W122InvalidateUpdateTasks()
	}
	d.Unlock()
	if !attributable {
		d.CancelAssistantRecovery(id)
	}
	exitDetail := ""
	if skipped {
		exitDetail = "compacted_before_release"
	}
	// The exit reason and idle span are attribution only (#41268 PR 1); the
	// stop decision above is unchanged.
	runtimeextras.RecordWorkerExit(id, runtimeextras.WorkerExitIdle, now, idleMS, exitDetail)
	d.LoggerPrintf("assistant %s: worker exit reason=%s idle_ms=%d detail=%s",
		id[:8], runtimeextras.WorkerExitIdle, idleMS, exitDetail)
	p.W122Stop()     // idle release preserves the independent cache snapshot
	d.ClearTasks(id) // let go on purpose: nothing to tell it after a restart
}

// compactIdleInput is the /compact user message written to an idle process.
// Field order matches the legacy root map encoding: message before type, and
// content before role inside the message (alphabetical map-key order).
type compactIdleInput struct {
	Message struct {
		Content string `json:"content"`
		Role    string `json:"role"`
	} `json:"message"`
	Type string `json:"type"`
}

// CompactIdle sends /compact to an idle process before releasing it and
// reports it as session maintenance.
func CompactIdle(d ReapDeps, p Proc) {
	id := p.W122ID()
	if d.ReloadPreparing() {
		return
	}
	// Not while a send, a restore or the user's compaction has this conversation (assistantLife), and only on the same
	// process, still idle: the next sweep tries again.
	unlock, ok := d.LifeTryTake(id)
	if !ok {
		return
	}
	defer unlock()
	subagentActive := p.W122Agent() == "claude" && d.HasRunningSubagent(id)
	d.Lock()
	same := d.ProcessSession(id) == p && !d.RecoveryLookup(id) && !d.HookFlightActive(id)
	d.Unlock()
	p.W122Lock()
	idle := !p.W122WorkingLocked() && !subagentActive && p.W122ControlsLen() == 0
	p.W122Unlock()
	state := d.StateGet(id)
	if !same || !idle || state.SegmentRetired() {
		return
	}
	if p.W122CacheWarmTripped() {
		RecycleTrippedCacheWarm(d, p)
		return
	}
	// The life lock is already held. Recheck activity before releasing without a compact.
	if !state.ProfileKnown() && !state.IsMain() && !state.IsLeader() && state.TaskID() == "" {
		ReapIdleHeld(d, id, p, true)
		return
	}
	command := d.AssistantCompactCommand(id)
	fresh := d.StateGet(id)
	if fresh.Discussion() {
		if !d.CaptureCompactEvidence(context.Background(), id, fresh) {
			ReapIdleHeld(d, id, p, true)
			return
		}
	} else if !fresh.ProfileKnown() && !fresh.IsMain() && !fresh.IsLeader() && fresh.TaskID() == "" {
		ReapIdleHeld(d, id, p, true)
		return
	}
	d.ForgetCacheWarm(id)
	var line compactIdleInput
	line.Type = "user"
	line.Message.Role = "user"
	line.Message.Content = command
	encoded, _ := json.Marshal(line)
	if d.ReloadPreparing() {
		return
	}
	d.Lock()
	if d.ProcessSession(id) != p || d.RecoveryLookup(id) || d.HookFlightActive(id) {
		d.Unlock()
		return
	}
	p.W122Lock()
	if !p.W122Alive() || p.W122WorkingLocked() || p.W122ControlsLen() > 0 {
		p.W122Unlock()
		d.Unlock()
		return
	}
	tokens := p.W122ContextTokens()
	startedAt := time.Now().UTC()
	p.W122BeginCompaction(startedAt)
	p.W122Unlock()
	d.Unlock()
	managed := state.IsMain() || state.IsLeader()
	if managed {
		d.BeginAutomaticCompact(id)
	}
	d.MarkCompactionStarted(id, startedAt)
	d.NotifySessions()
	if err := p.W122Write(encoded); err != nil {
		d.LoggerPrintf("assistant %s: compact: %v", id[:8], err)
		d.CompactionEnded(id, "\u6ca1\u80fd\u5f00\u59cb\u538b\u7f29\uff1a"+err.Error())
		d.StopAssistant(id)
		return
	}
	d.LoggerPrintf("assistant %s: idle with %d tokens in context, compacting before letting it go", id[:8], tokens)
}

// ReapAssistants ends processes idle for a while; their conversations resume
// on the next message. When ctx ends (the connection did) a resident node hands
// its conversations over; any other node stops them and returns once they have
// exited (stopAtConnectionEnd).
func ReapAssistants(d ReapDeps, ctx context.Context) {
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			d.Lock()
			ids := d.ActiveIDs()
			spare := d.TakeSpareLocked()
			d.Unlock()
			if d.KeeperPresent() { // a resident node: the next connection takes them over (assistant_keep.go)
				if spare != nil {
					spare.W122Stop()
				}
				d.HandOverAssistants()
				return
			}
			d.CloseCacheWarmPool()
			d.StopAtConnectionEnd(ids, spare)
			return
		case now := <-prune.C:
			compaction.Prune(ctx, d.Dir(), now)
			continue
		case <-t.C:
		}
		SweepAssistants(d)
		d.SweepAgyIdleCompactions(ctx, d.AgyNow())
		SweepCacheWarm(d, ctx, time.Now())
	}
}
