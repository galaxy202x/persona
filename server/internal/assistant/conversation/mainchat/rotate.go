package mainchat

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// rotation is one attempt, with what it read before it takes the lock and checks again.
type rotation struct {
	ref     assistantwire.SessionRef
	policy  RotationPolicy
	checkAt time.Time
	row     proto.Session
	watch   Reservation
	left    handoff
}

// RotationHistory keeps at most one chat's age evidence and index result. Idle chats below the turn threshold do not
// need another index read until their transcript changes. The zero RotationHistory has read nothing yet.
type RotationHistory struct {
	ref          assistantwire.SessionRef
	rev          int64
	updated      time.Time
	total        int
	retryTurnsAt time.Time
	firstItemAt  time.Time
	retryAgeAt   time.Time
}

// RotateLoop rotates the main conversation once it is idle and long or old enough, until ctx ends.
func (c *Chat) RotateLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var history RotationHistory
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if _, err := c.RotateIfIdle(ctx, now, &history); err != nil && ctx.Err() == nil {
				var conflict *rpc.Error
				if !errors.As(err, &conflict) || (conflict.Code != "busy" && conflict.Code != "main_changed") {
					c.core.Logf("assistant: idle main rotation: %v", err)
				}
			}
		}
	}
}

// RotateIfIdle puts the main conversation away with a handoff when the policy says so, and answers its id then.
func (c *Chat) RotateIfIdle(ctx context.Context, now time.Time, history *RotationHistory) (string, error) {
	cfg := c.profiles.Profile(ctx)
	policy, ref := cfg.rotation, cfg.route()
	if !policy.enabled || ref.SessionID == "" || ref.MachineID == "" || c.core.Store() == nil || c.core.Hello(ctx).Assistant.Standby {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	watch, ok := c.activity.Watch(ref.SessionID)
	if !ok {
		return "", nil
	}
	defer watch.End()
	row, ok := c.idleRow(ctx, ref, now, policy.minutes)
	if !ok || !c.due(ctx, history, ref, row, policy, now) {
		return "", nil
	}
	// Read the handoff while writes can still proceed. A message accepted during either read cancels this attempt.
	left, err := c.prepareHandoff(ctx, ref.MachineID, ref.SessionID)
	if err != nil {
		return "", err // keep the current chat when its context cannot be read
	}
	if left.Partial {
		return "", nil
	}
	away, err := c.cutOver(ctx, rotation{ref: ref, policy: policy, checkAt: now, row: row, watch: watch, left: left})
	if err != nil {
		return "", err
	}
	watch.End() // delivery can proceed once the durable cutover is complete
	finish, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancelFinish()
	c.renameFormer(finish, away)
	c.profiles.Changed(finish)
	c.archive.Archived(finish, away.machine, away.session)
	return away.session, nil
}

// due reports whether the idle conversation is old or long enough.
func (c *Chat) due(ctx context.Context, history *RotationHistory, ref assistantwire.SessionRef, row proto.Session, policy RotationPolicy, now time.Time) bool {
	age := time.Duration(policy.days) * 24 * time.Hour
	return ageReached(now, age, row.StartedAt()) || ageReached(now, age, row.UpdatedAt) ||
		c.turnCount(ctx, history, ref, row, now) >= policy.turns ||
		// Older and some current nodes omit the creation time. A timestamp near the start of the retained history
		// proves a lower bound on its age, including when the logical chat has changed engines.
		ageReached(now, age, c.firstItem(ctx, history, ref, now))
}

// cutOver checks again under the lock that nothing changed since the attempt read it, then commits the route, the
// archiving and the handoff together. A write failure leaves the active chat and any previous handoff intact. A lock
// held by another change is busy at once: the next tick tries again.
func (c *Chat) cutOver(ctx context.Context, r rotation) (Former, error) {
	if !c.mu.TryLock() {
		return Former{}, c.busy(ctx)
	}
	defer c.mu.Unlock()
	cfg := c.profiles.Profile(ctx)
	if !cfg.isMain(r.ref) {
		return Former{}, c.changed(ctx)
	}
	row, idle := c.idleRow(ctx, r.ref, r.checkAt, r.policy.minutes)
	if !idle || cfg.rotation != r.policy || row.Rev != r.row.Rev || !row.UpdatedAt.Equal(r.row.UpdatedAt) || !r.watch.Reserve() {
		return Former{}, c.busy(ctx)
	}
	away := NewFormer(r.ref.MachineID, r.ref.SessionID, time.Now().UTC())
	r.left.Until = away.until
	err := c.profiles.CommitArchived(ctx, func(p Profile) (Selection, error) {
		if !p.isMain(r.ref) {
			return p.selection, c.changed(ctx)
		}
		if p.rotation != r.policy || c.core.Hello(ctx).Assistant.Standby {
			return p.selection, c.busy(ctx)
		}
		return p.selection.Rotated(away), nil
	}, away, map[string]any{handoffKey: r.left})
	return away, err
}

func ageReached(now time.Time, age time.Duration, at time.Time) bool {
	return !at.IsZero() && now.Sub(at) >= age
}

func (c *Chat) turnCount(ctx context.Context, cached *RotationHistory, ref assistantwire.SessionRef, row proto.Session, now time.Time) int {
	if cached.ref == ref && cached.rev == row.Rev && cached.updated.Equal(row.UpdatedAt) &&
		(cached.retryTurnsAt.IsZero() || now.Before(cached.retryTurnsAt)) {
		return cached.total
	}
	if cached.ref != ref {
		*cached = RotationHistory{ref: ref}
	}
	cached.rev, cached.updated = row.Rev, row.UpdatedAt
	cached.total, cached.retryTurnsAt = 0, time.Time{}
	var index proto.UserInputIndex
	read, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if err := c.core.Call(read, ref.MachineID, assistantwire.DeviceSessionItems, map[string]any{
		"session_id": ref.SessionID, "user_inputs": true, "meta_only": true,
	}, &index); err != nil {
		cached.retryTurnsAt = now.Add(5 * time.Minute)
		return 0
	}
	cached.total = index.Total
	return index.Total
}

func (c *Chat) firstItem(ctx context.Context, cached *RotationHistory, ref assistantwire.SessionRef, now time.Time) time.Time {
	if !cached.firstItemAt.IsZero() || now.Before(cached.retryAgeAt) {
		return cached.firstItemAt
	}
	read, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.core.Call(read, ref.MachineID, assistantwire.DeviceSessionItems, map[string]any{
		"session_id": ref.SessionID, "from_seq": 1, "through_seq": 8, "lazy_images": true,
	}, &page); err == nil {
		for _, item := range page.Items {
			if !item.TS.IsZero() && (cached.firstItemAt.IsZero() || item.TS.Before(cached.firstItemAt)) {
				cached.firstItemAt = item.TS
			}
		}
	}
	cached.retryAgeAt = now.Add(5 * time.Minute)
	return cached.firstItemAt
}

// idleRow is the conversation's row, and whether nothing has happened or waits in it for minutes.
func (c *Chat) idleRow(ctx context.Context, ref assistantwire.SessionRef, now time.Time, minutes int) (proto.Session, bool) {
	row, ok := c.sessions.Row(ctx, ref.MachineID, ref.SessionID)
	if !ok || row.IsDeleted() || row.LogicalPlaceholder || row.Archived || row.Starting ||
		(row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || row.Compaction.Running() ||
		row.State == proto.StateWorking || row.State == proto.StateNeedsYou || row.State == proto.StateOffline || row.State == proto.StateUnknown || row.PendingInteractions > 0 ||
		row.BackgroundWorking || todoruntime.BackgroundRunning(row) || len(row.Queued) > 0 ||
		logicalrow.HasPendingInput(&row) {
		return row, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	compacting, lastIn, lastEnd := c.activity.Compaction(maincompact.NewRef(ref.MachineID, ref.SessionID))
	if lastIn.After(last) {
		last = lastIn
	}
	if lastEnd.After(last) {
		last = lastEnd
	}
	if compacting || last.IsZero() || now.Sub(last) < time.Duration(minutes)*time.Minute ||
		c.activity.Queued(ref.SessionID) > 0 || c.activity.InMeetingTurn(ref.MachineID, ref.SessionID) ||
		c.activity.HasPendingInteraction(ref.MachineID, ref.SessionID) {
		return row, false
	}
	return row, true
}
