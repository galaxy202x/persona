package assistant

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
)

const maxSettingCASAttempts = 16

func marshalCanonicalJSON(v any) []byte { return reconcile.MarshalCanonicalJSON(v) }
func settingJSONEqual(a, b any) bool    { return reconcile.SettingJSONEqual(a, b) }
func cloneViaJSON[T any](v T) T         { return reconcile.CloneViaJSON(v) }
func cloneRelayState(in relayState) relayState {
	out := relayrows.CloneState(in)
	normalizeRelayStateMaps(&out)
	return out
}

func normalizeRelayStateMaps(rs *relayState) {
	writerlease.EnsureMap(&rs.Queue)
	writerlease.EnsureMap(&rs.Hops)
	writerlease.EnsureMap(&rs.Spawned)
	writerlease.EnsureMap(&rs.LegacyBackground)
	writerlease.EnsureMap(&rs.SupervisePending)
}

func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	return reconcile.MergeMapDelta(base, target, fresh, relayrows.CloneState[V], func(a, b V) bool { return settingJSONEqual(a, b) })
}
func relayQueueTier(m relayMsg) int { return relaypriority.QueueTier(m.Tool, m.Priority) }
func isRelayHeadPinned(m relayMsg) bool {
	return !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.Withdrawn
}

// mergeRelayQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh.
// targetHeadDraining preserves the selected in-flight head even before its first attempt timestamp is persisted.
func mergeRelayQueueSlice(conv string, base, target, fresh []relayMsg, targetHeadDraining, prioritized bool) []relayMsg {
	keyOf := func(m relayMsg) string {
		if id := relayMsgID(conv, m); id != "" {
			return id
		}
		return string(marshalCanonicalJSON(m))
	}
	return supervisequeue.MergeQueueSlice(base, target, fresh, keyOf, sameRelayValue, sameRelayHeadContent, isRelayHeadPinned, targetHeadDraining, relayQueueTier, prioritized)
}
func mergeRelayQueueMapDelta(base, target, fresh map[string][]relayMsg, draining map[string]bool, prioritized bool) map[string][]relayMsg {
	return supervisequeue.MergeQueueMapDelta(base, target, fresh, relayrows.CloneState[[]relayMsg], func(a, b []relayMsg) bool { return settingJSONEqual(a, b) }, func(id string, a, b, c []relayMsg) []relayMsg {
		return mergeRelayQueueSlice(id, a, b, c, draining[id], prioritized)
	})
}
func mergeFanoutDelta(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	return reconcile.MergeFanoutDelta(base, target, fresh, func(a, b time.Time) bool { return a.Equal(b) })
}

// mergeRelayStateDelta replays only the per-key mutations from (base -> target) onto fresh and preserves active drain heads.
func mergeRelayStateDelta(base, target, fresh relayState, draining map[string]bool) relayState {
	normalizeRelayStateMaps(&fresh)
	out := relayState{
		DeploymentFailures:  mergeMapDelta(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:           mergeMapDelta(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:               mergeRelayQueueMapDelta(base.Queue, target.Queue, fresh.Queue, draining, true),
		Hops:                mergeMapDelta(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:    mergeMapDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:    mergeMapDelta(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:             mergeMapDelta(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:               mergeMapDelta(base.Spoke, target.Spoke, fresh.Spoke),
		Later:               mergeRelayQueueMapDelta(base.Later, target.Later, fresh.Later, nil, false),
		LaterSends:          mergeMapDelta(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:              mergeMapDelta(base.Handed, target.Handed, fresh.Handed),
		Fanout:              mergeFanoutDelta(base.Fanout, target.Fanout, fresh.Fanout),
		KeptNotes:           relayrows.MergeSliceDelta(base.KeptNotes, target.KeptNotes, fresh.KeptNotes),
		SetupNotified:       mergeMapDelta(base.SetupNotified, target.SetupNotified, fresh.SetupNotified),
		ConsumedConclusions: mergeMapDelta(base.ConsumedConclusions, target.ConsumedConclusions, fresh.ConsumedConclusions),
	}
	normalizeRelayStateMaps(&out)
	return out
}

// commitRelayLocked persists candidate to assistant.relay using row-revision CAS when the store supports it.
// Caller must hold s.relays.mu and ensure s.relays.loaded is true.
func (s *Service) commitRelayLocked(ctx context.Context, candidate relayState) (relayState, error) {
	ls, base, target := s.relayLaterStore(), s.relays.persisted, cloneRelayState(candidate)
	if ls != nil {
		base.Later, base.LaterSends, target.Later, target.LaterSends = nil, nil, nil, nil
	}
	return s.commitRelayWithLocked(ctx, candidate.Later, candidate.LaterSends, target, func(fresh relayState) relayState {
		return mergeRelayStateDelta(base, target, fresh, s.relays.draining)
	})
}

func (s *Service) commitRelayWithLocked(ctx context.Context, savedLater map[string][]relayMsg, savedLaterSends map[string]relayLaterSend, initial relayState, onConflict func(relayState) relayState) (relayState, error) {
	b, st, ls := &s.relays, s.store(), s.relayLaterStore()
	if st == nil {
		if ls != nil {
			initial.Later, initial.LaterSends = savedLater, savedLaterSends
		}
		b.st = initial
		return initial, nil
	}
	finish := func(cur relayState) relayState {
		b.persisted = cloneRelayState(cur)
		b.rows.SyncInFlight(&b.persisted)
		if ls != nil {
			cur.Later, cur.LaterSends = savedLater, savedLaterSends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(reconcile.SettingCASStore)
	if b.rows.Engaged() {
		cas, ok = &b.rows, true
	}
	if !ok {
		if err := st.PutSetting(ctx, relayKey, initial); err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		return finish(initial), nil
	}
	saved, newRev, err := reconcile.RunSettingCAS(ctx, cas, relayKey, maxSettingCASAttempts, b.rev, initial, s.observeStoreWriteErr, func(fresh relayState) (relayState, error) {
		normalizeRelayStateMaps(&fresh)
		fresh = relayrows.KeepInFlight(&b.rows, fresh, b.st, b.mergeDelta)
		if ls != nil {
			if len(fresh.Later) > 0 || len(fresh.LaterSends) > 0 {
				var err error
				if savedLater, savedLaterSends, err = importLegacyRelayLater(ctx, s, ls, fresh.Later, fresh.LaterSends, savedLater, savedLaterSends); err != nil {
					return relayState{}, err
				}
			}
			fresh.Later, fresh.LaterSends = nil, nil
		}
		next := onConflict(fresh)
		if ls != nil {
			next.Later, next.LaterSends = nil, nil
		}
		return next, nil
	}, relayrows.ErrConflict)
	if err != nil {
		return relayState{}, err
	}
	b.rev = newRev
	return finish(saved), nil
}

func (s *Service) relayWriteCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(s.runCtx()), relayWriteTimeout)
}
func (b *relayBook) mergeDelta(base, target, cur relayState) relayState {
	return mergeRelayStateDelta(base, target, cur, b.draining)
}
func (s *Service) flushRelayLocked(ids ...string) error {
	b := &s.relays
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	err := b.rows.Unlocked(ctx, &b.mu, &b.st, &b.persisted, &b.loaded, ids...)
	if err != nil && !errors.Is(err, relayrows.ErrNotReady) {
		s.observeStoreWriteErr(err)
		s.logf("save conversation relay rows: %v", err)
	}
	return err
}
func (s *Service) saveRelayRowsLocked(ids ...string) {
	bound := s.boundWriterLease()
	switch err := s.flushRelayLocked(ids...); {
	case errors.Is(err, relayrows.ErrNotReady):
		s.saveRelayBestEffortLocked()
	case err != nil:
		s.scheduleRelayRetryLocked(bound, err)
	}
}
func (s *Service) admitRelayLocked(to, from, tool string, durable bool, now time.Time, apply func(*relayState)) (int, error) {
	b, bound := &s.relays, s.boundWriterLease()
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	applyWhole := func(rs *relayState) {
		apply(rs)
		rs.Fanout = mergeFanoutDelta(b.persisted.Fanout, s.sendFanout.Snapshot(now), rs.Fanout)
	}
	staged := 0
	committed, usedFallback, err := relayrows.RunAdmit(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, to, tool == superviseTool, durable,
		func(rs *relayState) bool {
			apply(rs)
			if tool == "conversation_send" && from == to {
				relayrows.SyncSenderFanout(&rs.Fanout, b.persisted.Fanout, to, s.sendFanout.SenderWindow(to, now))
			}
			staged = len(rs.Queue[to])
			return true
		}, applyWhole, b.mergeDelta,
		func(fctx context.Context) error {
			ls, base, preTarget := s.relayLaterStore(), b.persisted, b.st
			if ls != nil {
				base.Later, base.LaterSends, preTarget.Later, preTarget.LaterSends = nil, nil, nil, nil
			}
			initial := cloneRelayState(preTarget)
			applyWhole(&initial)
			_, ferr := s.commitRelayWithLocked(fctx, b.st.Later, b.st.LaterSends, initial, func(fresh relayState) relayState {
				if !relayrows.StatesEqual(&base, &preTarget) {
					fresh = mergeRelayStateDelta(base, preTarget, fresh, b.draining)
				}
				applyWhole(&fresh)
				return fresh
			})
			if ferr == nil {
				b.retry.Clear()
			}
			return ferr
		},
		func(fb bool, rerr error) {
			if !fb {
				s.observeStoreWriteErr(rerr)
			}
			s.logf("save conversation relay: %v", rerr)
		},
		func(ferr error) { s.observeStoreWriteErr(ferr); s.scheduleRelayRetryLocked(bound, ferr) })
	if err != nil {
		return 0, err
	}
	if committed && !usedFallback && tool == "conversation_send" && from != "" && from != to {
		relayrows.SyncSenderFanout(&b.st.Fanout, b.persisted.Fanout, from, s.sendFanout.SenderWindow(from, now))
		s.saveRelayRowsLocked(from)
	}
	return max(staged, len(b.st.Queue[to])), nil
}

// admitDeploymentWake queues msg for conversation to if deploymentwake.Admit lets failure key through. The failure table and
// the queue are saved in one write; when it fails both are as before (the relay's other upkeep in that write is not undone).
func (s *Service) admitDeploymentWake(ctx context.Context, cfg Settings, to, key string, msg relayMsg) (bool, error) {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return false, errors.New("the relay queue cannot be read")
	}
	prevSeen, prevQueue := b.st.DeploymentFailures, b.st.Queue
	seen, onceID, admitted := deploymentwake.Admit(prevSeen, key, msg.At)
	if !admitted {
		b.mu.Unlock()
		return false, nil
	}
	msg.OnceID, msg.QueuedAt, msg.Depth = onceID, msg.At, len(prevQueue[to])+1
	b.st.DeploymentFailures, b.st.Queue = seen, maps.Clone(prevQueue)
	b.st.Queue[to] = append(slices.Clone(prevQueue[to]), msg)
	if err := s.saveRelayLocked(); err != nil {
		b.st.DeploymentFailures, b.st.Queue = prevSeen, prevQueue
		b.mu.Unlock()
		return false, err
	}
	b.mu.Unlock()
	s.publish(ctx)
	s.drainIfIdle(ctx, s.directionMachine(ctx, cfg, to), to)
	return true, nil
}
func (s *Service) retireRelayHeadLocked(id string, msg relayMsg, replayOK, ended bool) (taken bool, replay []superviseSignal, headChanged bool, err error) {
	b, bound := &s.relays, s.boundWriterLease()
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	taken, err = relayrows.RetireOrFallback(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, id, msg.Tool == superviseTool,
		func(rs *relayState) bool {
			if replay, taken = takeRelayHeadInState(rs, id, msg, replayOK); taken {
				supervisequeue.Left(b.holdsLocked(rs), id, rs.Queue[id], b.sentByLocked(id), ended)
			}
			return taken
		}, func(base, target, cur relayState) relayState { return mergeRelayStateDelta(base, target, cur, nil) },
		func() { delete(b.draining, id) }, s.saveRelayLocked,
		func(rerr error) { s.observeStoreWriteErr(rerr); s.logf("save conversation relay rows: %v", rerr) },
		func(ferr error) { s.observeStoreWriteErr(ferr); s.scheduleRelayRetryLocked(bound, ferr) })
	if err != nil || !taken {
		return false, nil, false, err
	}
	if slices.ContainsFunc(b.st.Queue[id], func(m relayMsg) bool { return relayMsgID(id, m) == relayMsgID(id, msg) }) {
		return false, nil, true, nil
	}
	s.clearRelayHeadBookLocked(id, msg)
	return true, replay, false, nil
}
