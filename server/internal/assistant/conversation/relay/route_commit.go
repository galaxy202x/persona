package relay

import (
	"context"
	"maps"
	"slices"
	"sync"
)

// RouteChoice is what a feature decides while the relay lock is held: the receiver the message waits for and the
// message to append. commit false saves nothing because the feature settled the outcome itself (the message was placed
// by another writer, or the route no longer allows it). The callback runs under the relay lock, so it may take only
// the feature's lock ordered after it and must not do IO.
type RouteChoice[M any] func(queues map[string][]M) (to string, msg M, commit bool)

// RouteRestore undoes a route the choice moved when the queue save failed. It runs under the same lock.
type RouteRestore func()

// CommitRoute asks choose for the target under the lock, appends the message to that receiver's queue and saves the
// queue. When the save fails the queue is put back and restore undoes the route, so queue and route agree. A state that
// cannot be read changes nothing.
func CommitRoute[M any](ctx context.Context, mu sync.Locker, queues Queues[M], choose RouteChoice[M], restore RouteRestore) (bool, error) {
	mu.Lock()
	defer mu.Unlock()
	if !queues.Load(ctx) {
		return false, ErrUnreadable
	}
	to, msg, commit := choose(queues.All())
	if !commit {
		return false, nil
	}
	before := queues.All()
	next := maps.Clone(before)
	next[to] = append(slices.Clone(next[to]), msg)
	queues.SetAll(next)
	if err := queues.Save(); err != nil {
		queues.SetAll(before)
		if restore != nil {
			restore()
		}
		return false, err
	}
	return true, nil
}

// Drop removes every message match selects from one receiver's queue and saves the queue best effort: the removal
// holds in this process when the save fails and is saved later. Unlike Outbox.Withdraw it does not mark a message that
// is being sent; a feature that drops a head the sender already read rechecks that head under the lock before sending.
func Drop[M any](ctx context.Context, mu sync.Locker, queues Queues[M], to string, match func(M) bool) {
	mu.Lock()
	defer mu.Unlock()
	if !queues.Load(ctx) {
		return
	}
	all := queues.All()
	kept := slices.DeleteFunc(slices.Clone(all[to]), match)
	if len(kept) == len(all[to]) {
		return
	}
	next := maps.Clone(all)
	Put(&next, to, kept)
	queues.SetAll(next)
	queues.SaveSoon()
}
