package agentwait

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const ReplyOfflineGrace = 2 * time.Minute
const ReplyWaitTTL = 6 * time.Hour

// ReplyNotice carries only reply data across the supervision boundary. It
// never contains a batch, a live target or a reference to handled state.
type ReplyNotice struct {
	todo, to, key, detail string
	mode                  ReplyWakeMode
	interval              time.Duration
	at, notBefore         time.Time
	targets               []ReplyWakeTarget
	incomplete, tracked   bool
}

func PendingReply(to, todo, key string, mode ReplyWakeMode, at, notBefore time.Time, interval time.Duration, targets []ReplyWakeTarget) ReplyNotice {
	return ReplyNotice{to: to, todo: todo, key: key, mode: mode, at: at, notBefore: notBefore, interval: interval, targets: slices.Clone(targets)}
}

func (g ReplyNotice) Address() (string, string, string, ReplyWakeMode) {
	return g.to, g.todo, g.key, g.mode
}

func (g ReplyNotice) Timing() (time.Time, time.Time, time.Duration) {
	return g.at, g.notBefore, g.interval
}

func (g ReplyNotice) Summary() (string, bool, []ReplyWakeTarget, bool) {
	return g.detail, g.incomplete, g.targets, g.tracked
}

func (g ReplyNotice) id() string { return ReplyWakeID(g.todo, g.to) }

func (g ReplyNotice) batch() batchKey { return batchKey{g.to, g.todo, g.mode} }

type batchKey struct {
	supervisor string
	todo       string
	mode       ReplyWakeMode
}

// ReplyWaits is a leaf under the supervision, to-do and delivery locks.
// Methods return retractions and wakes for delivery after unlocking.
type ReplyWaits struct {
	mu      sync.Mutex
	batches map[batchKey]*replyBatch
	handled handledBook
}

type replyBatch struct {
	targets    map[assistantwire.SessionRef]*replyTarget
	retired    map[assistantwire.SessionRef]time.Time // targets retired from this batch by RetireMerged while a newer wakeKey is still in flight
	lastSentAt time.Time
	epoch      uint64
	replyWake  ReplyWakeWindow
	// Keep the settled targets while the wake can still be retracted and expanded by another send.
	wakeKey string
}

type replyTarget struct {
	sentAt            time.Time
	inputID           string
	baselineRev       int64
	baselineUpdatedAt time.Time
	label             string
	sawWorking        bool
	settled           bool
	settledAt         time.Time
	outcome           string
	wakeKey           string
}

func (w *ReplyWaits) PendingTimes(todo string) (times []time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, b := range w.batches {
		if k.todo != todo {
			continue
		}
		for _, t := range b.targets {
			if !t.settled {
				times = append(times, t.sentAt)
			}
		}
	}
	return times
}

func (w *ReplyWaits) ObserveRestored(keys []string, legacy map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, key := range keys {
		w.handled.ObserveWakeKey(key)
	}
	w.handled.ObserveWakeKeys(legacy)
}

func restoredBatch(g ReplyNotice, mode ReplyWakeMode) *replyBatch {
	batch := &replyBatch{targets: map[assistantwire.SessionRef]*replyTarget{}, lastSentAt: g.at, wakeKey: g.key,
		replyWake: RestoreReplyWakeWindow(NewReplyWakePolicy(mode, g.interval), g.notBefore)}
	for _, target := range g.targets {
		batch.targets[assistantwire.SessionRef{MachineID: target.MachineID(), SessionID: target.SessionID()}] = &replyTarget{
			sentAt: target.SentAt(), label: target.Label(), settled: true, settledAt: target.SettledAt(), outcome: target.Outcome(), wakeKey: g.key,
		}
	}
	return batch
}

func (w *ReplyWaits) Track(self, todo, machine string, pre proto.Session, sentAt time.Time, policy ReplyWakePolicy, inputID, label string, restored *ReplyNotice) ([]ReplyNotice, []ReplyNotice) {
	key := batchKey{supervisor: self, todo: todo, mode: policy.Mode()}
	ref := assistantwire.SessionRef{MachineID: machine, SessionID: pre.SessionID}
	var retracts, wakes []ReplyNotice
	w.mu.Lock()
	w.prune(sentAt)
	if w.batches == nil {
		w.batches = make(map[batchKey]*replyBatch)
	}
	batch := w.batches[key]
	if batch == nil {
		if restored != nil && restored.batch() == key {
			batch = restoredBatch(*restored, key.mode)
		} else {
			batch = &replyBatch{targets: make(map[assistantwire.SessionRef]*replyTarget), replyWake: NewReplyWakeWindow(policy)}
		}
		w.batches[key] = batch
	}
	if target := batch.targets[ref]; target != nil && ReplySendIsOlder(sentAt, target.sentAt) {
		w.mu.Unlock()
		return nil, nil // an older concurrent send finished its call after the newer send registered
	}
	batch.replyWake.SetPolicy(policy)
	for otherKey, otherBatch := range w.batches {
		if otherKey == key || otherKey.supervisor != key.supervisor || otherKey.todo != key.todo || otherBatch.targets[ref] == nil || ReplySendIsOlder(sentAt, otherBatch.targets[ref].sentAt) {
			continue
		}
		w.removeTarget(otherKey, otherBatch, ref, sentAt, &retracts, &wakes)
	}
	oldWakeKey := batch.wakeKey
	keepPending := key.mode != ReplyWakeImmediate && oldWakeKey != ""
	if !keepPending {
		if oldWakeKey != "" {
			w.handled.MarkRetracted(ReplyWakeID(key.todo, key.supervisor), oldWakeKey, sentAt)
		}
		batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	}
	if sentAt.After(batch.lastSentAt) {
		batch.lastSentAt = sentAt
	}
	delete(batch.retired, ref)
	batch.targets[ref] = &replyTarget{
		sentAt: sentAt, inputID: inputID, baselineRev: pre.Rev, baselineUpdatedAt: pre.UpdatedAt, label: label,
	}
	w.mu.Unlock()
	if !keepPending {
		retracts = append([]ReplyNotice{{todo: key.todo, to: key.supervisor, key: oldWakeKey, mode: key.mode}}, retracts...)
	}
	return retracts, wakes
}

func (t *replyTarget) settle(outcome string, now time.Time) {
	t.settled, t.outcome, t.settledAt = true, outcome, now
}

func (b *replyBatch) completedSignal(key batchKey, nextEpoch func() uint64) (ReplyNotice, ReplyWakeDecision, bool) {
	if len(b.targets) == 0 {
		return ReplyNotice{}, ReplyWakeDecision{}, false
	}
	targets := make([]ReplyWakeTarget, 0, len(b.targets))
	newSettled := false
	for ref, target := range b.targets {
		if !target.settled {
			continue
		}
		newSettled = newSettled || b.wakeKey == "" || target.wakeKey != b.wakeKey
		targets = append(targets, NewReplyWakeTarget(ref.MachineID, ref.SessionID, target.label, target.outcome, target.sentAt, target.settledAt))
	}
	if len(targets) == 0 {
		return ReplyNotice{}, ReplyWakeDecision{}, false
	}
	detail, incomplete, at, sorted := FormatReplyWakeTargets(targets)
	urgent := incomplete || b.wakeKey != "" && b.replyWake.Deadline().IsZero()
	if !b.replyWake.Admit(b.wakeKey, len(b.targets), len(targets), newSettled, incomplete) {
		if key.mode == ReplyWakeNone && newSettled && len(targets) > 0 {
			return ReplyNotice{}, b.replyWake.Decide(at, urgent), false
		}
		return ReplyNotice{}, ReplyWakeDecision{}, false
	}
	decision := b.replyWake.Decide(at, urgent)
	if key.mode != ReplyWakeImmediate && b.wakeKey != "" {
		b.epoch = nextEpoch()
	}
	b.retired = nil
	b.wakeKey = fmt.Sprintf("%d@%d", b.lastSentAt.UnixNano(), b.epoch)
	for _, target := range b.targets {
		if target.settled {
			target.wakeKey = b.wakeKey
		}
	}
	return ReplyNotice{
		todo: key.todo, to: key.supervisor, at: at,
		key: b.wakeKey, detail: detail, incomplete: incomplete, targets: sorted,
		mode: key.mode, interval: b.replyWake.Policy().Interval(),
		notBefore: decision.NotBefore(), tracked: true,
	}, decision, true
}

func (b *replyBatch) markRetired(ref assistantwire.SessionRef, sentAt time.Time) {
	if b.retired == nil {
		b.retired = make(map[assistantwire.SessionRef]time.Time)
	}
	if prev, ok := b.retired[ref]; !ok || sentAt.IsZero() || (!prev.IsZero() && sentAt.After(prev)) {
		b.retired[ref] = sentAt
	}
}

func (w *ReplyWaits) RetireMerged(other, merged ReplyNotice) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !ShouldRetireMergedReplyWake(other.mode, merged.mode, other.key, merged.key) {
		return
	}
	w.handled.MarkRetracted(other.id(), other.key, time.Now())
	if mergedBatch := w.batches[merged.batch()]; mergedBatch != nil && len(mergedBatch.retired) > 0 {
		if len(other.targets) == 0 {
			mergedBatch.retired = nil
		} else {
			for _, dt := range other.targets {
				delete(mergedBatch.retired, assistantwire.SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()})
			}
		}
	}
	if otherBatch := w.batches[other.batch()]; otherBatch != nil {
		recordRetired := otherBatch.wakeKey != other.key
		if len(other.targets) > 0 {
			for _, dt := range other.targets {
				ref := assistantwire.SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}
				if cur := otherBatch.targets[ref]; cur != nil && cur.settled && (dt.SentAt().IsZero() || !cur.sentAt.After(dt.SentAt())) {
					delete(otherBatch.targets, ref)
					if recordRetired {
						otherBatch.markRetired(ref, cur.sentAt)
					}
				}
			}
		} else {
			for ref, target := range otherBatch.targets {
				if target.settled && (target.wakeKey == "" || target.wakeKey == other.key) {
					delete(otherBatch.targets, ref)
					if recordRetired {
						otherBatch.markRetired(ref, target.sentAt)
					}
				}
			}
		}
		if otherBatch.wakeKey == other.key {
			otherBatch.replyWake.Reset()
			otherBatch.retired = nil
			if len(otherBatch.targets) == 0 {
				delete(w.batches, other.batch())
			} else {
				otherBatch.epoch, otherBatch.wakeKey = w.handled.NextEpoch(), ""
			}
		} else if len(otherBatch.targets) == 0 {
			delete(w.batches, other.batch())
		}
	}
}

func (w *ReplyWaits) Observe(machine string, sess proto.Session, now time.Time, logf func(string, ...any)) []ReplyNotice {
	ref := assistantwire.SessionRef{MachineID: machine, SessionID: sess.SessionID}
	var wakes []ReplyNotice
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		target := batch.targets[ref]
		if target == nil || target.settled || now.Before(target.sentAt) {
			continue
		}
		outcome := replyTurnOutcome(sess)
		if NeedsYou(&sess) {
			outcome = "needs_you"
		}
		target.settle(outcome, now)
		g, decision, ok := batch.completedSignal(key, w.handled.NextEpoch)
		LogReplyWakeDecision(logf, key.supervisor, key.todo, decision)
		if ok {
			wakes = append(wakes, g)
		}
	}
	w.mu.Unlock()
	return wakes
}

func (w *ReplyWaits) Reconcile(machine string, list []proto.Session, now time.Time) ([]ReplyNotice, []string) {
	var wakes []ReplyNotice
	var traces []string
	var listed map[string]*proto.Session
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		settled := false
		for ref, target := range batch.targets {
			if ref.MachineID != machine || target.settled || now.Before(target.sentAt) {
				continue
			}
			if listed == nil {
				listed = make(map[string]*proto.Session, len(list))
				for i := range list {
					if !list[i].IsDeleted() {
						listed[list[i].SessionID] = &list[i]
					}
				}
			}
			if outcome, ok := target.reconcile(listed[ref.SessionID], now); ok {
				target.settle(outcome, now)
				settled = true
			}
		}
		if settled {
			g, decision, ok := batch.completedSignal(key, w.handled.NextEpoch)
			if trace := decision.Trace(key.supervisor, key.todo); trace != "" {
				traces = append(traces, trace)
			}
			if ok {
				wakes = append(wakes, g)
			}
		}
	}
	w.mu.Unlock()
	return wakes, traces
}

func (w *ReplyWaits) PendingMachines() []string {
	w.mu.Lock()
	machines := map[string]bool{}
	for _, batch := range w.batches {
		for ref, target := range batch.targets {
			if !target.settled {
				machines[ref.MachineID] = true
			}
		}
	}
	w.mu.Unlock()

	out := make([]string, 0, len(machines))
	for machine := range machines {
		out = append(out, machine)
	}
	return out
}

func (w *ReplyWaits) prune(now time.Time) {
	for key, batch := range w.batches {
		if due := batch.replyWake.Deadline(); now.Sub(batch.lastSentAt) >= ReplyWaitTTL && (due.IsZero() || now.Sub(due) >= ReplyWaitTTL) {
			delete(w.batches, key)
		}
	}
	w.handled.Prune(now, ReplyWaitTTL)
}

func (w *ReplyWaits) Prune(now time.Time) {
	w.mu.Lock()
	w.prune(now)
	w.mu.Unlock()
}

// removeTarget removes ref from batch, recording any retraction and emitting a narrowed
// wake if remaining targets in the batch are already settled. w.mu is held.
func (w *ReplyWaits) removeTarget(key batchKey, batch *replyBatch, ref assistantwire.SessionRef, at time.Time, retracts *[]ReplyNotice, wakes *[]ReplyNotice) {
	delete(batch.targets, ref)
	delete(batch.retired, ref)
	oldWakeKey := batch.wakeKey
	if oldWakeKey != "" {
		old := ReplyNotice{todo: key.todo, to: key.supervisor, key: oldWakeKey, mode: key.mode}
		w.handled.MarkRetracted(old.id(), old.key, at)
		*retracts = append(*retracts, old)
	}
	if len(batch.targets) == 0 {
		delete(w.batches, key)
		if oldWakeKey == "" {
			*retracts = append(*retracts, ReplyNotice{todo: key.todo, to: key.supervisor, mode: key.mode})
		}
		return
	}
	batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	if g, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
		*wakes = append(*wakes, g)
	}
}
