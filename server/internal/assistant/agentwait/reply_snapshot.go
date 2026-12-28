package agentwait

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (w *ReplyWaits) Snapshot(now time.Time, lim int) (int, []byte, error) {
	w.mu.Lock()
	w.prune(now)
	handledRaw, herr := w.handled.HandoverSnapshot(now, ReplyWaitTTL, lim)
	batches := make(map[string]ReplyWakeHandoverBatch, len(w.batches))
	for k, b := range w.batches {
		ts := make(map[string]ReplyWakeHandoverTarget, len(b.targets))
		for r, t := range b.targets {
			ts[writerlease.PackTuple(r.MachineID, r.SessionID)] = NewReplyWakeHandoverTarget(t.sentAt.UTC(), t.baselineUpdatedAt.UTC(), t.settledAt.UTC(), t.inputID, t.label, t.outcome, t.baselineRev, t.sawWorking, t.settled, t.wakeKey)
		}
		policy, bk := b.replyWake.Policy(), writerlease.PackTuple(k.supervisor, k.todo)
		next := NewReplyWakeHandoverBatch(ts, b.lastSentAt.UTC(), b.epoch, b.wakeKey, k.mode, policy.Interval(), b.replyWake.Deadline().UTC())
		if k.mode == ReplyWakeImmediate {
			batches[bk] = next.WithPolicyBatches(batches[bk].PolicyBatches())
		} else {
			batches[bk] = batches[bk].WithPolicyBatch(next)
		}
	}
	w.mu.Unlock()
	if herr != nil {
		return 1, nil, herr
	}
	raw, err := writerlease.MarshalHandoverJSON(NewReplyWakeHandover(writerlease.CapMap(batches, lim), handledRaw))
	return 1, raw, err
}

func (w *ReplyWaits) Restore(ver int, raw []byte, now time.Time) error {
	var d ReplyWakeHandover
	if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.handled.HandoverRestore(d.Handled(), now, ReplyWaitTTL); err != nil {
		return err
	}
	for bk, b := range d.Batches() {
		p, ok := writerlease.UnpackTuple(bk, 2)
		if !ok {
			p, ok = writerlease.UnpackTuple(bk, 3)
		}
		if !ok {
			continue
		}
		legacyMode, legacyKnown := ReplyWakeImmediate, true
		if len(p) == 3 {
			legacyMode, legacyKnown = ParseReplyWakeMode(p[2])
			if !legacyKnown {
				continue
			}
		}
		for _, current := range b.AllBatches() {
			key := batchKey{supervisor: p[0], todo: p[1], mode: current.ReplyWake()}
			if len(p) == 3 {
				key.mode = legacyMode
			}
			policy := NewReplyWakePolicy(key.mode, current.ReplyWakeInterval())
			nb := &replyBatch{targets: map[assistantwire.SessionRef]*replyTarget{}, lastSentAt: current.LastAt(), epoch: current.Epoch(), wakeKey: current.WakeKey(),
				replyWake: RestoreReplyWakeWindow(policy, current.ReplyWakeDue())}
			for tk, t := range current.Targets() {
				if tp, ok := writerlease.UnpackTuple(tk, 2); ok {
					nb.targets[assistantwire.SessionRef{MachineID: tp[0], SessionID: tp[1]}] = &replyTarget{t.SentAt(), t.Input(), t.BaseRev(), t.BaseUpd(), t.Label(), t.Saw(), t.Set(), t.SetAt(), t.Outcome(), t.WakeKey()}
				}
			}
			w.handled.ObserveWakeKey(current.WakeKey())
			writerlease.SetMapEntry(&w.batches, key, nb)
		}
	}
	w.prune(now)
	return nil
}
