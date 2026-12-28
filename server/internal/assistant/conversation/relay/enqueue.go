package relay

import (
	"context"
	"errors"
	"maps"
	"slices"
)

// ErrUnreadable is what an operation answers when the saved state cannot be read: nothing was changed.
var ErrUnreadable = errors.New("the relay queue cannot be read")

// Entry is a message on its way into the receiver's queue, as the feature it comes from knows it. S is the saved state.
type Entry[M, S any] interface {
	// Message is the message, read under the lock.
	Message() M
	// Join is where in queue a message waits that takes msg in, and what the two are as one. The first message takes
	// nothing in while it is being sent.
	Join(queue []M, msg M, sending bool) (at int, joined M, ok bool)
	// Apart is msg as it waits beside queue, with an ID of its own.
	Apart(queue []M, msg M) M
	// Admitted changes what the feature has saved beside the queue, now that msg is in it. Both are saved together.
	Admitted(st S, msg M)
}

// Stock is how the state is stored. A change is made on the state in memory, and again on what another writer stored
// since, so it may run more than once.
type Stock[M, S any] interface {
	QueueIn(st S) []M
	SetQueueIn(st S, queue []M)
	// Admit saves change, and has it in memory once it is saved. must: whoever sends the message acts on the answer, so
	// a save nobody knows the end of has the state read again.
	Admit(change func(st S), must bool) error
	// Keep makes change in memory only and has the state saved later; why is what Admit failed with.
	Keep(change func(st S), why error)
}

// Enqueue puts a message in the receiver's queue and returns how many wait there then. A message that waits already may
// take it in; otherwise it goes behind those of its tier. A message that was tried keeps the first place.
//
// must decides what a failed save leaves. With it the queue is as before and the error is returned: the caller still has
// the message. Without it the message waits in memory and is saved later: a stop before that loses it.
func Enqueue[M, S any](ctx context.Context, r Receiver[M], stock Stock[M, S], e Entry[M, S], must bool) (waiting int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.book
	if !b.Load(ctx) {
		return 0, ErrUnreadable
	}
	msg := e.Message()
	change := func(st S) {
		queue := stock.QueueIn(st)
		in, sending := b.Queued(msg, len(queue)+1), b.Sending()
		next := slices.Clone(queue)
		if at, joined, ok := e.Join(queue, in, sending); ok {
			next[at] = joined
		} else {
			next = append(next, e.Apart(queue, in))
		}
		next = Order(next, sending || len(queue) > 0 && b.Tried(queue[0]), b.Tier)
		stock.SetQueueIn(st, next)
		e.Admitted(st, in)
		waiting = len(next)
	}
	if err := stock.Admit(change, must); err != nil {
		if must {
			return 0, err
		}
		stock.Keep(change, err)
	}
	return max(waiting, len(b.Queue())), nil
}

// EnqueueOnce puts msg in the receiver's queue unless it waits there already, and reports whether a saved queue holds it,
// and whether that is news. When the save fails the queue is as before: the caller still has msg.
func (r Receiver[M]) EnqueueOnce(ctx context.Context, msg M) (saved, added bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.book
	if !b.Load(ctx) {
		return false, false
	}
	if holds(b, msg) {
		return true, false
	}
	queue := b.Queue()
	b.SetQueue(Insert(queue, b.Queued(msg, len(queue)+1), b.Sending() || len(queue) > 0 && b.Tried(queue[0]), b.Tier))
	if b.Save() != nil {
		b.SetQueue(queue)
		return false, false
	}
	return true, true
}

// Record is what one feature has saved beside the queues, by its own keys.
type Record[R any] interface {
	Entries() map[string]R
	SetEntries(entries map[string]R)
}

// EnqueueNoted puts a message last in the receiver's queue together with the note its feature makes of it in record.
// note sees the record and the queue under the lock and returns the entries to save, the message and whether it goes
// into the queue. enqueue false saves only the note (a retirement with no retry). false ok says the note is not to be
// made at all. Both the note and the queue are saved together, and when that fails both are as before.
func EnqueueNoted[M, R any](ctx context.Context, r Receiver[M], record Record[R], note func(entries map[string]R, queue []M) (map[string]R, M, bool, bool)) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.book
	if !b.Load(ctx) {
		return false, ErrUnreadable
	}
	entries, queue := record.Entries(), b.Queue()
	noted, msg, enqueue, ok := note(maps.Clone(entries), queue)
	if !ok {
		return false, nil
	}
	record.SetEntries(noted)
	if enqueue {
		b.SetQueue(append(slices.Clone(queue), b.Queued(msg, len(queue)+1)))
	}
	if err := b.Save(); err != nil {
		record.SetEntries(entries)
		b.SetQueue(queue)
		return false, err
	}
	return true, nil
}

type queueRecord[M any] struct{ Queues[M] }

func (q queueRecord[M]) Entries() map[string][]M           { return q.All() }
func (q queueRecord[M]) SetEntries(entries map[string][]M) { q.SetAll(entries) }

// EnqueueWithStoppedHead stores the sender notice and a retirement-only head
// in the same write. A restart after the sender consumed the notice must not
// enqueue it again. The receiver and the stopped queue must be distinct.
func EnqueueWithStoppedHead[M any](ctx context.Context, r Receiver[M], queues Queues[M], target string, matches func(M) bool, stopped, notice M) bool {
	ok, err := EnqueueNoted(ctx, r, queueRecord[M]{queues}, func(all map[string][]M, _ []M) (map[string][]M, M, bool, bool) {
		q := all[target]
		if len(q) == 0 || !matches(q[0]) {
			return nil, notice, false, false
		}
		all[target] = slices.Clone(q)
		all[target][0] = stopped
		return all, notice, true, true
	})
	return ok && err == nil
}
