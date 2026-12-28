package agentwait

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Read consumes completed replies. A mid-turn peek still waits for completion.
func (w *ReplyWaits) Read(self string, ref assistantwire.SessionRef, sess proto.Session, items []proto.Item, readAt time.Time) ([]ReplyNotice, []ReplyNotice) {
	var retracts, wakes []ReplyNotice
	observed := false
	unsettledInBatch := false
	w.mu.Lock()
	w.prune(readAt)
	for key, batch := range w.batches {
		if key.supervisor != self {
			continue
		}
		target := batch.targets[ref]
		if target == nil {
			continue
		}
		if !ObservedReply(target.settled, target.sentAt, target.baselineUpdatedAt, target.baselineRev, target.inputID, &target.sawWorking, sess, items, readAt, ReplyOfflineGrace) {
			unsettledInBatch = true
			continue
		}
		observed = true
		w.removeTarget(key, batch, ref, readAt, &retracts, &wakes)
	}
	if observed || !unsettledInBatch {
		w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, readAt)
	}
	w.mu.Unlock()
	return retracts, wakes
}

func (w *ReplyWaits) DismissTarget(self string, ref assistantwire.SessionRef, at time.Time) ([]ReplyNotice, []ReplyNotice) {
	var retracts, wakes []ReplyNotice
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
	for key, batch := range w.batches {
		if key.supervisor != self || batch.targets[ref] == nil {
			continue
		}
		w.removeTarget(key, batch, ref, at, &retracts, &wakes)
	}
	w.mu.Unlock()
	return retracts, wakes
}

func (w *ReplyWaits) DismissTodo(self, todoID string, at time.Time, agents []assistantwire.SessionRef) ([]ReplyNotice, []ReplyNotice) {
	var retracts, wakes []ReplyNotice
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordTodoHandled(self, todoID, at)
	for key, batch := range w.batches {
		if key.todo == todoID && (self == "" || key.supervisor == self) {
			if batch.wakeKey != "" {
				old := ReplyNotice{todo: key.todo, to: key.supervisor, key: batch.wakeKey, mode: key.mode}
				w.handled.MarkRetracted(old.id(), old.key, at)
				retracts = append(retracts, old)
			} else {
				retracts = append(retracts, ReplyNotice{todo: key.todo, to: key.supervisor, mode: key.mode})
			}
			delete(w.batches, key)
			continue
		}
		if self != "" && key.supervisor == self && key.todo == "" && len(agents) > 0 {
			for _, ref := range agents {
				if target := batch.targets[ref]; target != nil && target.settled {
					w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
					w.removeTarget(key, batch, ref, at, &retracts, &wakes)
					if w.batches[key] == nil {
						break
					}
				}
			}
		}
	}
	w.mu.Unlock()
	return retracts, wakes
}

// CloseTodo is called while delivery may still be locked. Durable retractions
// are drained only after the caller releases its outer locks.
func (w *ReplyWaits) CloseTodo(todoID string, at time.Time) {
	if todoID == "" {
		return
	}
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordTodoHandled("", todoID, at)
	for key, batch := range w.batches {
		if key.todo != todoID {
			continue
		}
		if batch.wakeKey != "" {
			w.handled.MarkRetracted(ReplyWakeID(key.todo, key.supervisor), batch.wakeKey, at)
		}
		delete(w.batches, key)
	}
	w.handled.MarkPendingRetractTodo(todoID, at)
	w.mu.Unlock()
}

// DrainClosedTodos releases the leaf lock before entering the durable outbox.
func (w *ReplyWaits) DrainClosedTodos(retract func(string, string, time.Time)) {
	w.mu.Lock()
	pending := w.handled.TakePendingRetractTodos()
	w.mu.Unlock()
	for id, at := range pending {
		retract("", id, at)
	}
}

// Answer resets a blocked target to wait for the reply to the new input.
func (w *ReplyWaits) Answer(self string, ref assistantwire.SessionRef, sess proto.Session, at time.Time) ([]ReplyNotice, bool) {
	var retracts []ReplyNotice
	activeInBatch := false
	w.mu.Lock()
	w.prune(at)
	for key, batch := range w.batches {
		if key.supervisor != self {
			continue
		}
		target := batch.targets[ref]
		if target == nil {
			continue
		}
		if target.settled && target.outcome == "needs_you" {
			activeInBatch = true
			if batch.wakeKey != "" {
				old := ReplyNotice{todo: key.todo, to: key.supervisor, key: batch.wakeKey, mode: key.mode}
				w.handled.MarkRetracted(old.id(), old.key, at)
				retracts = append(retracts, old)
			} else {
				retracts = append(retracts, ReplyNotice{todo: key.todo, to: key.supervisor, mode: key.mode})
			}
			delete(batch.retired, ref)
			target.settled, target.outcome, target.settledAt = false, "", time.Time{}
			target.sawWorking = false
			target.sentAt, target.inputID = at, ""
			target.baselineRev, target.baselineUpdatedAt = sess.Rev, sess.UpdatedAt
			batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
			if at.After(batch.lastSentAt) {
				batch.lastSentAt = at
			}
		} else if !target.settled {
			activeInBatch = true
		}
	}
	if !activeInBatch {
		w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
	}
	w.mu.Unlock()
	return retracts, activeInBatch
}

// OwnsTarget distinguishes a live batch from a wake restored only in the outbox.
func (w *ReplyWaits) OwnsTarget(g ReplyNotice, ref assistantwire.SessionRef) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.batches[g.batch()]
	return b != nil && b.wakeKey != "" && b.wakeKey == g.key && b.targets[ref] != nil
}

func (w *ReplyWaits) Retract(list []ReplyNotice, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, g := range list {
		w.handled.MarkRetracted(g.id(), g.key, at)
	}
}

// Narrow removes a handled target from an outbox-only wake. Retraction and
// replacement identity share one epoch decision with live sends.
func (w *ReplyWaits) Narrow(g ReplyNotice, detail string, ref assistantwire.SessionRef, at time.Time, onlyNeedsYou bool) (ReplyNotice, bool, bool) {
	var changed, drop bool
	if len(g.targets) > 0 {
		var latest time.Time
		g.detail, g.incomplete, latest, g.targets, changed, drop = NarrowReplyWakeTargets(g.targets, ref.MachineID, ref.SessionID, at, onlyNeedsYou)
		if !latest.IsZero() {
			g.at = latest
		}
	} else {
		if !g.at.IsZero() && g.at.After(at) {
			return ReplyNotice{}, false, false
		}
		g.detail, g.incomplete, changed, drop = NarrowDetail(detail, ref.MachineID, ref.SessionID, onlyNeedsYou)
	}
	if !changed {
		return ReplyNotice{}, false, drop
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handled.MarkRetracted(g.id(), g.key, at)
	if !drop {
		g.key = fmt.Sprintf("%s~%d", g.key, w.handled.NextEpoch())
	}
	return g, true, drop
}

// Validate checks live ownership on a first delivery. A previously tried relay
// keeps its original payload when only some targets remain unread.
func (w *ReplyWaits) Validate(g ReplyNotice, detail string, tracked, rewound, triedQueued bool) ([]ReplyWakeTarget, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !triedQueued && !rewound {
		if w.handled.IsRetracted(g.id(), g.key) {
			return nil, false
		}
		if batch := w.batches[g.batch()]; batch != nil {
			if batch.wakeKey != "" && batch.wakeKey == g.key {
				if len(g.targets) == 0 || len(batch.retired) == 0 {
					return g.targets, true
				}
				live := make([]ReplyWakeTarget, 0, len(g.targets))
				for _, dt := range g.targets {
					ref := assistantwire.SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}
					if retiredAt, retired := batch.retired[ref]; retired && (dt.SentAt().IsZero() || retiredAt.IsZero() || !dt.SentAt().After(retiredAt)) {
						continue
					}
					live = append(live, dt)
				}
				if len(live) == 0 {
					return nil, false
				}
				if g.mode == ReplyWakeNone {
					if _, incomplete, _, _ := FormatReplyWakeTargets(live); !incomplete {
						return nil, false
					}
				}
				if len(live) == len(g.targets) {
					return g.targets, true
				}
				return live, true
			}
			return nil, false
		}
		if tracked {
			return nil, false
		}
	}
	if w.handled.IsTodoHandled(g.to, g.todo, g.at) {
		return nil, false
	}
	if len(g.targets) > 0 {
		unread := w.handled.UnreadTargets(g.to, g.at, g.targets)
		if len(unread) == 0 {
			return nil, false
		}

		if !triedQueued {
			return unread, true
		}
		return g.targets, true
	}
	if refs := ParseDetailRefs(detail); len(refs) > 0 && w.handled.AllRefsHandled(g.to, g.at, refs) {
		return nil, false
	}
	return g.targets, true
}

func (b *replyBatch) removeDelivered(g ReplyNotice) bool {
	removed := false
	for _, dt := range g.targets {
		ref := assistantwire.SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}
		if cur := b.targets[ref]; cur != nil && cur.settled && (dt.SentAt().IsZero() || !cur.sentAt.After(dt.SentAt())) {
			delete(b.targets, ref)
			removed = true
		}
	}
	return removed
}

func (w *ReplyWaits) retireDeferred(key batchKey, batch *replyBatch, g ReplyNotice) []ReplyNotice {
	batch.removeDelivered(g)
	batch.replyWake.Reset()
	batch.retired = nil
	if len(batch.targets) == 0 {
		delete(w.batches, key)
		return nil
	}
	batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	if next, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
		return []ReplyNotice{next}
	}
	return nil
}

func (w *ReplyWaits) retireCurrent(key batchKey, batch *replyBatch, g ReplyNotice) []ReplyNotice {
	if key.mode == ReplyWakeDeferred {
		return w.retireDeferred(key, batch, g)
	}
	delete(w.batches, key)
	return nil
}

func (w *ReplyWaits) Retire(list []ReplyNotice, now time.Time) []ReplyNotice {
	var wakes []ReplyNotice
	for _, g := range list {
		key := g.batch()
		w.mu.Lock()
		w.handled.MarkRetracted(g.id(), g.key, now)
		if b := w.batches[key]; b != nil && b.wakeKey == g.key {
			wakes = append(wakes, w.retireCurrent(key, b, g)...)
		}
		w.mu.Unlock()
	}
	return wakes
}

// Delivered retires only the targets actually sent if a concurrent send
// expanded the batch during relay delivery.
func (w *ReplyWaits) Delivered(list []ReplyNotice, now time.Time) ([]ReplyNotice, []ReplyNotice) {
	var retracts, wakes []ReplyNotice
	w.mu.Lock()
	for _, g := range list {
		w.handled.MarkRetracted(g.id(), g.key, now)
		key := g.batch()
		batch := w.batches[key]
		if batch == nil {
			continue
		}
		if batch.wakeKey == g.key {
			wakes = append(wakes, w.retireCurrent(key, batch, g)...)
			continue
		}
		if !batch.removeDelivered(g) {
			continue
		}
		oldWakeKey := batch.wakeKey
		if oldWakeKey != "" {
			old := ReplyNotice{todo: key.todo, to: key.supervisor, key: oldWakeKey, mode: key.mode}
			w.handled.MarkRetracted(old.id(), old.key, now)
			retracts = append(retracts, old)
		}
		if len(batch.targets) == 0 {
			delete(w.batches, key)
			continue
		}
		batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
		batch.retired = nil
		if next, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
			wakes = append(wakes, next)
		}
	}
	w.mu.Unlock()
	return retracts, wakes
}

func (w *ReplyWaits) Retarget(oldSupervisor, newSupervisor string, todoIDs map[string]bool) {
	if oldSupervisor == "" || newSupervisor == "" || oldSupervisor == newSupervisor || len(todoIDs) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for todoID := range todoIDs {
		for oldKey, batch := range w.batches {
			if oldKey.supervisor != oldSupervisor || oldKey.todo != todoID {
				continue
			}
			newKey := oldKey
			newKey.supervisor = newSupervisor
			delete(w.batches, oldKey)
			if existing := w.batches[newKey]; existing != nil {
				for ref, target := range batch.targets {
					if _, has := existing.targets[ref]; !has {
						existing.targets[ref] = target
					}
				}
			} else {
				w.batches[newKey] = batch
			}
		}
		w.handled.RetargetTodo(oldSupervisor, newSupervisor, todoID)
	}
}
