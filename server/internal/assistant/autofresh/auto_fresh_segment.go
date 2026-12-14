package autofresh

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Loop sweeps the conversations for an idle rotation once a minute until ctx ends (the assistant's run starts it).
func (s *Component) Loop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.sweepAutoFreshSegments(ctx, now)
		}
	}
}

func (s *Component) sweepAutoFreshSegments(ctx context.Context, now time.Time) {
	s.host.Convswitch().Rotations().Sweep(ctx, s, now)
}

// The component is the rotation book's Host (segmentrotate.Book.Sweep): the questions a sweep asks of the assistant.
var _ segmentrotate.Host = (*Component)(nil)

// Ready says whether a sweep may run now: a store that switches logical conversations, a manager that is neither
// stopping nor on standby, and segments switched on.
func (s *Component) Ready(ctx context.Context) bool {
	if s.host.Store() == nil || s.host.IsStopping() || s.host.Hello(ctx).Assistant.Standby {
		return false
	}
	if _, ok := s.host.Store().(ports.LogicalSwitchStore); !ok {
		return false
	}
	return s.host.SegmentsEnabled(ctx)
}

// Policy is the rotation policy in force (the root's, from the owner's settings and the manager's config).
func (s *Component) Policy() segmentrotate.Policy {
	return s.host.Policy()
}

// Targets are the conversations policy names, each on the machine it runs on; an outside or ended direction is
// left out.
func (s *Component) Targets(ctx context.Context, policy segmentrotate.Policy) []segmentrotate.Ref {
	roles := s.host.Roles(ctx)
	sids := segmentrotate.SelectTargetSessions(policy, roles.main, roles.leaders, nil)
	out := make([]segmentrotate.Ref, 0, len(sids))
	for _, sid := range sids {
		if machine := s.host.TargetMachine(ctx, sid); machine != "" {
			ref := segmentrotate.NewRef(machine, sid)
			if !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// Eligible is logical's active segment when the conversation is idle enough to rotate under policy at now.
func (s *Component) Eligible(ctx context.Context, logical segmentrotate.Ref, now time.Time, policy segmentrotate.Policy) (segmentrotate.ActiveSegment, bool) {
	st, ok := s.host.Store().(ports.LogicalSwitchStore)
	if !ok {
		return segmentrotate.ActiveSegment{}, false
	}
	row, _, _, phys, taskBoundaryOnly, eligible := s.autoFreshEligibleSession(ctx, st, logical.Machine(), logical.Session(), now, policy)
	if !eligible {
		return segmentrotate.ActiveSegment{}, false
	}
	tokens := int64(row.ContextTokens) + int64(row.OutputTokensValue())
	return segmentrotate.NewActiveSegment(phys, row.Rev, row.UpdatedAt).
		WithTaskBoundaryOnly(taskBoundaryOnly).
		WithTokens(tokens).
		WithWedged(row.TurnErrorCode == proto.TurnErrorStreamIdleWedged), true
}

// ProbeMetrics reads the physical segment's history position and counts compaction markers in its recent page.
// It uses durable history at the segment's revision and falls back to the machine. The history position can
// exceed the page limit, so reaching the item threshold does not require reading that many items.
func (s *Component) ProbeMetrics(ctx context.Context, seg segmentrotate.ActiveSegment, policy segmentrotate.Policy) (compactions, itemCount int, ok bool) {
	phys := seg.Physical()
	if hs, hasHistory := s.host.Store().(durablehistory.PageStore); hasHistory {
		hist, err := hs.ConversationHistory(ctx, phys.Machine(), phys.Session())
		if err == nil && hist != nil && hist.TailSeq != nil && (seg.Rev() == 0 || hist.Revision == seg.Rev()) {
			itemCount = *hist.TailSeq
			if !seg.TaskBoundaryOnly() && policy.MaxItems() > 0 && itemCount >= policy.MaxItems() {
				return 0, itemCount, true
			}
			if policy.MinCompactions() <= 0 || itemCount == 0 {
				return 0, itemCount, true
			}
			readCtx, cancel := context.WithTimeout(ctx, s.host.HistoryTimeout())
			rows, readErr := hs.ConversationItems(readCtx, phys.Machine(), phys.Session(), hist.History, 0, *hist.TailSeq, segmentrotate.ProbeItemsLimit, true)
			cancel()
			if readErr == nil {
				for _, row := range rows {
					if segmentrotate.IsCompactionItem(row.Item) {
						compactions++
					}
				}
				return compactions, itemCount, true
			}
		}
	}

	readCtx, cancel := context.WithTimeout(ctx, s.host.HistoryTimeout())
	defer cancel()
	var page durablehistory.Page
	if err := s.host.LogicalHistory().PhysicalCall(readCtx, phys.Machine(), assistantwire.DeviceSessionItems, map[string]any{
		"session_id": phys.Session(), "limit": segmentrotate.ProbeItemsLimit, "lazy_images": true,
	}, &page); err != nil {
		return 0, 0, false
	}
	itemCount = len(page.Items)
	if page.ToSeq != nil {
		itemCount = max(itemCount, *page.ToSeq)
	}
	for _, it := range page.Items {
		// Some older sources report a position on each item without the page's tail.
		itemCount = max(itemCount, it.Seq)
		if segmentrotate.IsCompactionItem(it) {
			compactions++
		}
	}
	return compactions, itemCount, true
}

// StartRotation opens an automatic fresh_segment batch for logical, unless one is pending, it cools down or it is no
// longer eligible.
func (s *Component) StartRotation(ctx context.Context, logical segmentrotate.Ref, now time.Time, policy segmentrotate.Policy, reason string) bool {
	st, ok := s.host.Store().(ports.LogicalSwitchStore)
	if !ok {
		return false
	}
	return s.startAutoFreshSegment(ctx, st, policy, logical.Machine(), logical.Session(), now, reason)
}

func (s *Component) autoFreshEligibleSession(ctx context.Context, st ports.LogicalSwitchStore, logicalMachine, sid string, now time.Time, policy segmentrotate.Policy) (proto.Session, *db.LogicalConversation, models.ConversationExecution, segmentrotate.Ref, bool, bool) {
	row, known := s.host.Session(ctx, logicalMachine, sid)
	if !known || !row.Assistant || row.PaneID != "" || row.IsDeleted() || row.Archived || row.LogicalPlaceholder || row.Starting ||
		(row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || row.Compaction.Running() ||
		row.State == proto.StateWorking || row.State == proto.StateNeedsYou || row.State == proto.StateOffline || row.State == proto.StateUnknown ||
		row.PendingInteractions > 0 || row.BackgroundWorking || row.BackgroundWaiting || todoruntime.BackgroundRunning(row) || len(row.Queued) > 0 ||
		logicalrow.HasPendingInput(&row) || s.host.ConversationSwitchBusy(logicalMachine, sid, row) {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	wedged := row.TurnErrorCode == proto.TurnErrorStreamIdleWedged
	if s.host.IsGuest(ctx, logicalMachine, sid) || (!wedged && s.host.QueuedFor(sid) > 0) || s.host.MeetingTurnNow(logicalMachine, sid) || s.host.HasPendingMainInteraction(logicalMachine, sid) {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	if s.host.Roles(ctx).isMain(logicalMachine, sid) {
		compacting, lastIn, lastEnd := s.host.MainAutoCompact().Activity(maincompact.NewRef(logicalMachine, sid))
		if lastIn.After(last) {
			last = lastIn
		}
		if lastEnd.After(last) {
			last = lastEnd
		}
		if compacting {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
	}
	if last.IsZero() {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	idle := now.Sub(last)
	fullIdle := idle >= policy.IdleDuration()
	taskBoundaryIdle := !fullIdle && policy.TaskBoundaryIdleDuration() > 0 && idle >= policy.TaskBoundaryIdleDuration() &&
		(policy.MinCompactions() > 0 || policy.MaxTokens() > 0)
	if !fullIdle && !taskBoundaryIdle && !wedged {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	c, err := st.LogicalConversation(ctx, logicalMachine, sid)
	if err != nil {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	phys := segmentrotate.NewRef(logicalMachine, sid)
	if c != nil {
		if c.Deleted || c.MachineID != logicalMachine || c.SessionID != sid || c.Switch != nil {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
		active, ok := c.Active()
		if !ok || s.host.IsZeroTurnPreparedSegment(ctx, c, active) {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
		phys = segmentrotate.NewRef(active.MachineID, active.SessionID)
		if phys.Machine() != logicalMachine || phys.Session() != sid {
			if s.host.HasPendingMainInteraction(phys.Machine(), phys.Session()) || s.host.ConversationSwitchBusy(phys.Machine(), phys.Session(), row) {
				return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
			}
		}
	}
	if pending, err := st.ConversationInputPending(ctx, logicalMachine, sid); err != nil || pending {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	if unresolved, err := st.ConversationUnresolvedInput(ctx, logicalMachine, sid); err != nil || unresolved != nil {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	current := s.host.ExecutionNow(logicalMachine, row, c)
	if current.Machine == "" || current.Launcher == "" {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	if _, bad := s.host.Models().LauncherUnusable(ctx, current.Machine, current.Launcher); bad {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	return row, c, current, phys, taskBoundaryIdle, true
}

func (s *Component) startAutoFreshSegment(ctx context.Context, st ports.LogicalSwitchStore, policy segmentrotate.Policy, logicalMachine, sid string, now time.Time, reason string) bool {
	ref := segmentrotate.NewRef(logicalMachine, sid)
	s.host.Convswitch().Lock()
	defer s.host.Convswitch().Unlock()
	state, _, err := s.host.Convswitch().Load(ctx)
	if err != nil {
		s.host.Logf("assistant: auto fresh_segment %s/%s: switch state: %v", logicalMachine, textfmt.Short(sid), err)
		return false
	}
	if s.host.Convswitch().RunLocked(ctx, &state) {
		if err := s.host.Convswitch().Save(ctx, state); err != nil {
			s.host.Logf("assistant: auto fresh_segment %s/%s: switch state save: %v", logicalMachine, textfmt.Short(sid), err)
			return false
		}
	}
	defer func() { s.host.Convswitch().Settle(state) }()

	if convswitch.Pending(state, logicalMachine, sid) || s.host.Convswitch().Rotations().CoolingDown(ref, now) || autoFreshPersistedCoolingDown(state, logicalMachine, sid, now, policy) {
		return false
	}
	_, c, current, _, _, ok := s.autoFreshEligibleSession(ctx, st, logicalMachine, sid, now, policy)
	if !ok {
		return false
	}
	epoch := int64(1)
	if c != nil {
		epoch = c.Epoch
	}
	target := current
	target.PermissionMode = cmp.Or(target.PermissionMode, "default")
	item := convswitch.ConversationSwitchItem{
		Machine:        logicalMachine,
		ConversationID: sid,
		ExpectedEpoch:  epoch,
		Before:         current,
		Target:         target,
		FreshSegment:   true,
		OperationID:    randomHex(16),
		Outcome:        convswitch.Ready,
	}
	batch := convswitch.ConversationSwitchBatch{
		ID:        randomHex(16),
		CreatedAt: now.UTC(),
		Items:     []convswitch.ConversationSwitchItem{item},
		FirstTurn: false,
		AutoFresh: &convswitch.ConversationSwitchAutoFresh{Reason: reason},
	}
	state.Batches = append(state.Batches, batch)
	if err := s.host.Convswitch().Save(ctx, state); err != nil {
		s.host.Logf("assistant: auto fresh_segment %s/%s: save batch: %v", logicalMachine, textfmt.Short(sid), err)
		return false
	}
	s.host.Convswitch().NoteBatch()
	s.host.Convswitch().Rotations().NoteAttempt(ref, now, policy.FailureCooldown())
	s.host.Logf("assistant: auto fresh_segment started for %s/%s (epoch=%d, reason=%s, batch=%s)",
		logicalMachine, textfmt.Short(sid), epoch, reason, batch.ID)
	if s.host.Convswitch().RunLocked(ctx, &state) {
		if err := s.host.Convswitch().Save(ctx, state); err != nil {
			s.host.Logf("assistant: auto fresh_segment %s/%s: save progress: %v", logicalMachine, textfmt.Short(sid), err)
		}
	}
	return true
}

// SettleLocked records cooldown/backoff once an automatic fresh_segment batch settles,
// and prunes old settled batches. Called with the book held (convswitch's Lock).
func (s *Component) SettleLocked(state *convswitch.ConversationSwitchState, now time.Time) bool {
	afBook := s.host.Convswitch().Rotations()
	if afBook.HasCustomClock() {
		now = afBook.Now()
	}
	changed := false
	policy := s.host.Policy()
	cooldown := policy.Cooldown()
	failureCooldown := policy.FailureCooldown()
	for i := range state.Batches {
		b := &state.Batches[i]
		af := b.AutoFresh
		if af == nil || af.Settled {
			continue
		}
		if !convswitch.ItemsSettled(b.Items) {
			continue
		}
		for _, item := range b.Items {
			ref := segmentrotate.NewRef(item.Machine, item.ConversationID)
			switch item.Outcome {
			case convswitch.Switched:
				afBook.NoteSuccess(ref, now, cooldown)
				s.host.Logf("assistant: auto fresh_segment completed for %s/%s (batch=%s, reason=%s, summary_source=%s)",
					item.Machine, textfmt.Short(item.ConversationID), b.ID, af.Reason, cmp.Or(string(item.SummarySource), "none"))
			case convswitch.Refused:
				backoff := afBook.NoteFailure(ref, now, failureCooldown)
				s.host.Logf("assistant: auto fresh_segment deferred for %s/%s (batch=%s, reason=%s, code=%s, detail=%s); backing off %s",
					item.Machine, textfmt.Short(item.ConversationID), b.ID, af.Reason, cmp.Or(item.Code, "refused"), cmp.Or(item.Reason, "unavailable"), backoff)
			}
		}
		af.Settled = true
		changed = true
	}
	if pruneAutoFreshSegments(state, now) {
		changed = true
	}
	return changed
}

func autoFreshPersistedCoolingDown(state convswitch.ConversationSwitchState, machine, sid string, now time.Time, policy segmentrotate.Policy) bool {
	var settled []segmentrotate.SettledRecord
	for _, b := range state.Batches {
		if b.AutoFresh == nil || !b.AutoFresh.Settled {
			continue
		}
		for _, it := range b.Items {
			if it.Machine == machine && it.ConversationID == sid {
				settled = append(settled, segmentrotate.NewSettledRecord(b.CreatedAt, it.Outcome == convswitch.Switched))
			}
		}
	}
	return segmentrotate.PersistedCooldownActive(settled, now, policy.Cooldown(), policy.FailureCooldown())
}

type autoFreshSegmentReceiptStore interface {
	LastAutoFreshSegment(context.Context, string, string, int, int, []string) (int, error)
}

// LastSegment returns the last accepted automatic segment after the clear floor, even after a later manual switch.
func (s *Component) LastSegment(ctx context.Context, c *db.LogicalConversation) (conversationlog.Segment, bool) {
	if ordinal := s.lastSegmentOrdinal(ctx, c); ordinal > 1 {
		for _, seg := range c.Segments {
			if seg.Ordinal == ordinal && (seg.State == "active" || seg.State == "retired") {
				return seg, true
			}
		}
	}
	var none conversationlog.Segment
	return none, false
}

// Older receipts can be matched by the operation IDs of the automatic batches that produced them.
func (s *Component) lastSegmentOrdinal(ctx context.Context, c *db.LogicalConversation) int {
	st, ok := s.host.Store().(autoFreshSegmentReceiptStore)
	a, active := c.Active()
	if !ok || !active || a.Ordinal <= max(1, c.ClearFloorOrdinal) || !s.host.Rotates(ctx, c.MachineID, c.SessionID) {
		return 0
	}
	ordinal, err := st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, nil)
	if err != nil || ordinal > 0 {
		return ordinal
	}
	state, _, err := s.host.Convswitch().Load(ctx)
	if err != nil {
		return 0
	}
	var legacy []string
	for _, batch := range state.Batches {
		if batch.AutoFresh == nil {
			continue
		}
		for _, item := range batch.Items {
			if item.Machine == c.MachineID && item.ConversationID == c.SessionID && item.Outcome == convswitch.Switched && item.OperationID != "" {
				legacy = append(legacy, item.OperationID)
			}
		}
	}
	if len(legacy) == 0 {
		return 0
	}
	ordinal, _ = st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, legacy)
	return ordinal
}

func pruneAutoFreshSegments(state *convswitch.ConversationSwitchState, now time.Time) bool {
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b convswitch.ConversationSwitchBatch) bool {
		if b.AutoFresh == nil || !b.AutoFresh.Settled || now.Sub(b.CreatedAt) <= segmentrotate.BatchKeep {
			return false
		}
		return convswitch.ItemsSettled(b.Items)
	})
	return len(state.Batches) != before
}

// Roles is what the rotation reads of the owner's settings: the main conversation, the machine its route runs
// on, and the direction leaders.
type Roles struct {
	main, mainMachine string
	leaders           []string
}

// NewRoles is the owner's settings as the rotation reads them.
func NewRoles(main, mainMachine string, leaders []string) Roles {
	return Roles{main: main, mainMachine: mainMachine, leaders: leaders}
}

// isMain says whether conversation sid on machine is the owner's main conversation (the root's isMainSession).
func (r Roles) isMain(machine, sid string) bool {
	return sid != "" && r.main == sid && machine != "" && r.mainMachine == machine
}
