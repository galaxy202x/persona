package socketflow

import "sync"

// CommandBuffer is a bounded FIFO whose caller owns synchronization. Wait and
// Wake use a close-and-replace channel so every waiter observes newly available
// room without a goroutine or timer in this package.
type CommandBuffer[T any] struct {
	pending []command[T]
	bytes   int
	space   chan struct{}
}

type command[T any] struct {
	value T
	size  int
}

// Push appends value when frame and byte bounds both have room, or when the
// buffer is empty so a single oversized command cannot deadlock Send.
func (q *CommandBuffer[T]) Push(value T, size, maxFrames, maxBytes int) bool {
	if size < 0 {
		size = 0
	}
	if maxFrames <= 0 || (len(q.pending) > 0 && (len(q.pending) >= maxFrames || q.bytes+size > maxBytes)) {
		return false
	}
	q.pending = append(q.pending, command[T]{value: value, size: size})
	q.bytes += size
	return true
}

// Send waits for bounded room while releasing mu. It always returns with mu
// held, including when the connection closes or alive becomes false.
func (q *CommandBuffer[T]) Send(mu sync.Locker, alive func() bool, value T, size, maxFrames, maxBytes int, done <-chan struct{}, admitted func()) {
	for alive() {
		if q.Push(value, size, maxFrames, maxBytes) {
			admitted()
			return
		}
		space := q.Wait()
		mu.Unlock()
		select {
		case <-space:
		case <-done:
			mu.Lock()
			return
		}
		mu.Lock()
	}
}

// Drain handles commands in FIFO order. Peek keeps the head reserved during
// handle, so a producer cannot start a concurrent drain before after and Pop.
func (q *CommandBuffer[T]) Drain(mu sync.Locker, handle, after func(T)) {
	for {
		cmd, ok := q.Peek()
		if !ok {
			return
		}
		mu.Unlock()
		handle(cmd)
		mu.Lock()
		after(cmd)
		q.Pop()
	}
}

// Peek returns the oldest command without releasing its reservation.
func (q *CommandBuffer[T]) Peek() (T, bool) {
	if len(q.pending) == 0 {
		var zero T
		return zero, false
	}
	return q.pending[0].value, true
}

// Pop removes the oldest command and wakes every waiter.
func (q *CommandBuffer[T]) Pop() (T, bool) {
	if len(q.pending) == 0 {
		var zero T
		return zero, false
	}
	cmd := q.pending[0]
	var zero command[T]
	q.pending[0] = zero
	q.pending = q.pending[1:]
	if len(q.pending) == 0 {
		q.pending = nil
	}
	q.bytes -= cmd.size
	q.Wake()
	return cmd.value, true
}

// Wait returns the channel closed by the next Pop or Wake.
func (q *CommandBuffer[T]) Wait() <-chan struct{} {
	if q.space == nil {
		q.space = make(chan struct{})
	}
	return q.space
}

// Len reports the queued command count.
func (q *CommandBuffer[T]) Len() int { return len(q.pending) }

// Wake releases all current waiters.
func (q *CommandBuffer[T]) Wake() {
	if q.space != nil {
		close(q.space)
		q.space = nil
	}
}
