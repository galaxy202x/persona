package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
)

// resolveSendReplyWake is the root's fact gathering for an omitted reply_wake;
// the decision itself lives in agentwait.ResolveDefaultReplyWake.
func (s *Service) resolveSendReplyWake(ctx context.Context, self, machine, session string, omitted, handoff bool, target proto.Session) (agentwait.ReplyWakePolicy, bool) {
	cfg := s.settings(ctx)
	facts := agentwait.NewDefaultReplyWakeFacts(
		omitted, handoff, false, cfg.AgentReplyWakeDefault, s.supervisionMode(ctx), false, target.Loop != nil)
	if t, ok := s.taskOf(ctx, machine, session); ok {
		facts = facts.WithSupervisedTask(s.effectiveSupervisor(ctx, cfg, t) == self, t.Supervision.parking() != nil)
	}
	return agentwait.ResolveDefaultReplyWake(facts)
}

func (g superviseSignal) replyNotice() agentwait.ReplyNotice {
	return agentwait.PendingReply(g.To, g.Todo, g.Key, g.AgentSendReplyWake, g.At, g.NotBefore, g.AgentSendReplyWakeInterval, g.AgentSendTargets)
}

func replyNotices(list []superviseSignal) []agentwait.ReplyNotice {
	var out []agentwait.ReplyNotice
	for _, g := range list {
		if g.Kind == sigAgentSendReplies {
			out = append(out, g.replyNotice())
		}
	}
	return out
}

func replySignal(n agentwait.ReplyNotice) superviseSignal {
	g := superviseSignal{Kind: sigAgentSendReplies}
	g.To, g.Todo, g.Key, g.AgentSendReplyWake = n.Address()
	g.At, g.NotBefore, g.AgentSendReplyWakeInterval = n.Timing()
	g.Detail, g.AgentSendIncomplete, g.AgentSendTargets, g.agentSendTracked = n.Summary()
	return g
}

func (s *Service) applyReplyWakes(retracts, wakes []agentwait.ReplyNotice) {
	for _, g := range retracts {
		s.retractSuperviseSignal(replySignal(g))
	}
	for _, g := range wakes {
		s.signal(replySignal(g))
	}
}

func (s *Service) trackAgentSendReplyWait(ctx context.Context, self, machine string, pre proto.Session, sentAt time.Time, policy agentwait.ReplyWakePolicy, inputID string) {
	var todoID string
	if t, ok := s.taskOf(ctx, machine, pre.SessionID); ok {
		owner := t.Origin
		if t.Supervision != nil {
			owner = s.effectiveSupervisor(ctx, s.settings(ctx), t)
		}
		if owner == self {
			todoID = t.ID
		}
	}

	var restored *agentwait.ReplyNotice
	if policy.Mode() != agentwait.ReplyWakeImmediate {
		s.restoreSupervisePending(context.Background())
		b := &s.supervise
		b.mu.Lock()
		g, ok := b.pending[agentwait.ReplyWakeID(todoID, self)]
		if ok {
			pending := g.replyNotice()
			restored = &pending
		}
		b.mu.Unlock()
	}
	s.applyReplyWakes(s.tasks.replyWaits.Track(self, todoID, machine, pre, sentAt, policy, inputID, agentLabel(pre), restored))
}

func (s *Service) mergeAgentSendReplyPoliciesLocked(cur, next superviseSignal) superviseSignal {
	if cur.Kind != sigAgentSendReplies || next.Kind != sigAgentSendReplies {
		return next
	}
	merged, other := next, cur
	targets := agentwait.MergeReplyWakeTargets(cur.AgentSendTargets, next.AgentSendTargets)
	merged.AgentSendTargets = targets
	merged.Detail, merged.AgentSendIncomplete, merged.At, _ = agentwait.FormatReplyWakeTargets(targets)
	merged.NotBefore, merged.AgentSendReplyWakeInterval = agentwait.MergeReplyWakeTiming(cur.NotBefore, cur.AgentSendReplyWakeInterval, next.NotBefore, next.AgentSendReplyWakeInterval)

	s.tasks.replyWaits.RetireMerged(other.replyNotice(), merged.replyNotice())
	return merged
}

func (s *Service) reconcileAgentSendReplyWaits(machine string, list []proto.Session, now time.Time) {
	wakes, traces := s.tasks.replyWaits.Reconcile(machine, list, now)
	agentwait.LogReplyWakeTraces(s.logf, traces)
	s.applyReplyWakes(nil, wakes)
}

// sweepAgentSendReplyWaits reuses cached rows: the node sends no new event for an unchanged inventory, even after
// an offline target has passed its grace period or a fast turn has ended before its send registered.
func (s *Service) sweepAgentSendReplyWaits(now time.Time) {
	if s.devs == nil {
		return
	}

	for _, machine := range s.tasks.replyWaits.PendingMachines() {
		if !s.devs.ConnectedAt(machine).IsZero() {
			if list, ok := s.devs.Sessions(machine); ok {
				s.reconcileAgentSendReplyWaits(machine, list, now)
			}
		}
	}
}

// noteAgentSendReplyRead consumes settled or already-completed waits for ref when the sending
// conversation reads it back with agent_read, while leaving mid-turn peeks waiting.
func (s *Service) noteAgentSendReplyRead(self, machine string, sess proto.Session, items []proto.Item, readAt time.Time) {
	if self == "" || machine == "" || sess.SessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}

	s.applyReplyWakes(s.tasks.replyWaits.Read(self, ref, sess, items, readAt))
	s.consumePendingAgentSendReplyTarget(self, ref, readAt, false)
}

// dismissAgentSendReplyTarget retires any tracked wait or pending wake for (self, ref) after an
// explicit handling action (non-tracked agent_send, agent_interrupt, agent_archive).
func (s *Service) dismissAgentSendReplyTarget(self string, ref SessionRef, at time.Time) {
	if self == "" || ref.MachineID == "" || ref.SessionID == "" {
		return
	}

	s.applyReplyWakes(s.tasks.replyWaits.DismissTarget(self, ref, at))
	s.consumePendingAgentSendReplyTarget(self, ref, at, false)
}

// dismissAgentSendReplyWaitsForTodo retires reply waits and pending sigAgentSendReplies wakes for
// todoID. When self is empty (closed/deleted to-do), every supervisor's waits on todoID are retired.
func (s *Service) dismissAgentSendReplyWaitsForTodo(self, todoID string, at time.Time, agents ...TodoAgent) {
	if todoID == "" {
		return
	}

	var refs []SessionRef
	for _, a := range agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			refs = append(refs, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
		}
	}
	s.applyReplyWakes(s.tasks.replyWaits.DismissTodo(self, todoID, at, refs))
	s.retractPendingAgentSendRepliesForTodo(self, todoID, at)
}

// noteAgentSendInteractionAnswered retracts a pending needs_you wake for (self, machine, sessionID)
// and resets an active tracked target to wait for the post-answer reply.
func (s *Service) noteAgentSendInteractionAnswered(self, machine, sessionID string, sess proto.Session, at time.Time) {
	if self == "" || machine == "" || sessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sessionID}

	retracts, activeInBatch := s.tasks.replyWaits.Answer(self, ref, sess, at)
	s.applyReplyWakes(retracts, nil)
	if !activeInBatch {
		s.consumePendingAgentSendReplyTarget(self, ref, at, true)
	}
}

func clearEmptyBatchBucketLocked(b *superviseBook, to string) {
	if to == "" {
		return
	}
	for _, other := range b.pending {
		if other.batchTo == to {
			return
		}
	}
	delete(b.batch, to)
}

// consumePendingAgentSendReplyTarget narrows or retracts restored pending/durable sigAgentSendReplies
// entries for self when ref is read or handled after a restart (when the target has no live batch).
func (s *Service) consumePendingAgentSendReplyTarget(self string, ref SessionRef, at time.Time, onlyNeedsYou bool) {
	b := &s.supervise
	w := &s.tasks.replyWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()

	narrow := func(cur superviseSignal) (superviseSignal, bool, bool) {
		n, changed, drop := w.Narrow(cur.replyNotice(), cur.Detail, ref, at, onlyNeedsYou)
		if !changed || drop {
			return superviseSignal{}, changed, drop
		}
		_, _, cur.Key, _ = n.Address()
		cur.Detail, cur.AgentSendIncomplete, cur.AgentSendTargets, _ = n.Summary()
		cur.At, _, _ = n.Timing()
		cur.PendingPredecessors = nil
		return cur, true, false
	}
	type narrowedEntry struct {
		oldKey string
		rep    superviseSignal
	}
	narrowedByID := map[string]narrowedEntry{}
	deletedByID := map[string]superviseSignal{}
	for id, cur := range b.pending {
		if cur.Kind != sigAgentSendReplies || cur.To != self || w.OwnsTarget(cur.replyNotice(), ref) {
			continue
		}
		narrowed, changed, drop := narrow(cur)
		if !changed {
			continue
		}
		b.forgetToldLocked(cur)
		if drop {
			delete(b.pending, id)
			clearEmptyBatchBucketLocked(b, cur.batchTo)
			deletedByID[id] = cur
		} else {
			b.pending[id] = narrowed
			narrowedByID[id] = narrowedEntry{oldKey: cur.Key, rep: narrowed}
		}
	}

	if err := s.superviseOutbox().Register(context.Background(), func(pending map[string]superviseSignal) (dirty bool) {
		for id, cur := range pending {
			if cur.Kind != sigAgentSendReplies || cur.To != self || w.OwnsTarget(cur.replyNotice(), ref) {
				continue
			}
			if entry, ok := narrowedByID[id]; ok && cur.Key == entry.oldKey {
				pending[id], dirty = entry.rep, true
				continue
			}
			if del, ok := deletedByID[id]; ok && cur.Key == del.Key {
				delete(pending, id)
				dirty = true
				continue
			}
			narrowed, changed, drop := narrow(cur)
			if !changed {
				continue
			}
			b.forgetToldLocked(cur)
			if pending[id], dirty = narrowed, true; drop {
				delete(pending, id)
			}
		}
		return dirty
	}); err != nil {
		s.logf("supervise: could not update pending agent_send_replies after read: %v", err)
	}
}

func (s *Service) retractPendingAgentSendRepliesForTodo(self, todoID string, at time.Time) {
	prefix := todoID + "|" + sigAgentSendReplies + "@"
	matches := func(id string, g superviseSignal) bool {
		if g.Kind != sigAgentSendReplies || g.Todo != todoID || !strings.HasPrefix(id, prefix) {
			return false
		}
		return self == "" || g.To == self
	}
	b := &s.supervise
	w := &s.tasks.replyWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	var retracted []superviseSignal
	for id, cur := range b.pending {
		if !matches(id, cur) {
			continue
		}
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.batchTo)
		b.forgetToldLocked(cur)
		retracted = append(retracted, cur)
	}
	if err := s.superviseOutbox().Register(context.Background(), func(pending map[string]superviseSignal) (dirty bool) {
		for id, cur := range pending {
			if matches(id, cur) {
				delete(pending, id)
				b.forgetToldLocked(cur)
				retracted, dirty = append(retracted, cur), true
			}
		}
		return dirty
	}); err != nil {
		s.logf("supervise: could not retract pending agent_send_replies for %s: %v", todoID, err)
	}
	if len(retracted) > 0 {
		w.Retract(replyNotices(retracted), at)
	}
}

// agentSendReplyStillValid revalidates a sigAgentSendReplies signal before rendering or retrying a
// tried queued relay. Untried restored wakes can narrow to only remaining unread targets; tried
// queued relays keep their exact text while unread targets remain and drop once all are handled.
func (s *Service) agentSendReplyStillValid(g superviseSignal, triedQueued bool) (superviseSignal, bool) {
	if g.Kind != sigAgentSendReplies {
		return g, true
	}

	unread, ok := s.tasks.replyWaits.Validate(g.replyNotice(), g.Detail, g.agentSendTracked, !g.Rewound.IsZero(), triedQueued)
	if !ok {
		return superviseSignal{}, false
	}
	if len(unread) < len(g.AgentSendTargets) {
		detail, incomplete, latest, targets := agentwait.FormatReplyWakeTargets(unread)
		g.Detail, g.AgentSendIncomplete, g.AgentSendTargets = detail, incomplete, targets
		if !latest.IsZero() {
			g.At = latest
		}
	}
	return g, true
}
