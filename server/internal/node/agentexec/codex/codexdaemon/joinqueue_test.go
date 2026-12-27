package codexdaemon

import "testing"

func TestJoinQueueEnqueueBoundedByQueueLength(t *testing.T) {
	t.Parallel()

	t.Run("single item does not overspawn up to concurrency limit", func(t *testing.T) {
		q := NewJoinQueue(4)
		if start := q.Enqueue([]string{"thread-1"}); start != 1 {
			t.Fatalf("Enqueue(1 id) start = %d, want 1", start)
		}
		if q.Active() != 1 || q.Pending() != 1 {
			t.Fatalf("Active=%d Pending=%d, want 1 and 1", q.Active(), q.Pending())
		}
	})

	t.Run("duplicates and empty ids do not inflate worker starts", func(t *testing.T) {
		q := NewJoinQueue(4)
		if start := q.Enqueue([]string{"", "thread-1", "thread-1", ""}); start != 1 {
			t.Fatalf("Enqueue(deduped 1 id) start = %d, want 1", start)
		}
		if q.Active() != 1 || q.Pending() != 1 {
			t.Fatalf("Active=%d Pending=%d, want 1 and 1", q.Active(), q.Pending())
		}
	})

	t.Run("partially active pool only starts workers for pending items up to cap", func(t *testing.T) {
		q := NewJoinQueue(4)
		if start := q.Enqueue([]string{"t1", "t2"}); start != 2 {
			t.Fatalf("initial start = %d, want 2", start)
		}
		if id, ok := q.Pop(); !ok || id != "t1" {
			t.Fatalf("Pop() = (%q, %v), want (t1, true)", id, ok)
		}
		if id, ok := q.Pop(); !ok || id != "t2" {
			t.Fatalf("Pop() = (%q, %v), want (t2, true)", id, ok)
		}
		// 2 workers are busy, queue is empty; enqueuing 1 item needs only 1 more worker, not 2.
		if start := q.Enqueue([]string{"t3"}); start != 1 {
			t.Fatalf("next start = %d, want 1", start)
		}
		if q.Active() != 3 || q.Pending() != 1 {
			t.Fatalf("Active=%d Pending=%d, want 3 and 1", q.Active(), q.Pending())
		}
	})

	t.Run("batch larger than limit still caps at limit", func(t *testing.T) {
		q := NewJoinQueue(3)
		if start := q.Enqueue([]string{"t1", "t2", "t3", "t4", "t5"}); start != 3 {
			t.Fatalf("start = %d, want 3", start)
		}
		if q.Active() != 3 || q.Pending() != 5 {
			t.Fatalf("Active=%d Pending=%d, want 3 and 5", q.Active(), q.Pending())
		}
	})
}

func TestJoinQueuePopReleasesBackingArrayWhenEmpty(t *testing.T) {
	t.Parallel()

	q := NewJoinQueue(2)
	q.Enqueue([]string{"t1", "t2"})
	backing := q.queue[:cap(q.queue)]

	if id, ok := q.Pop(); !ok || id != "t1" {
		t.Fatalf("first Pop() = (%q, %v), want (t1, true)", id, ok)
	}
	if backing[0] != "" {
		t.Fatalf("popped slot still retains %q in backing array", backing[0])
	}
	if id, ok := q.Pop(); !ok || id != "t2" {
		t.Fatalf("second Pop() = (%q, %v), want (t2, true)", id, ok)
	}
	if backing[1] != "" {
		t.Fatalf("second popped slot still retains %q in backing array", backing[1])
	}
	if q.queue != nil || cap(q.queue) != 0 {
		t.Fatalf("drained queue retained backing slice cap=%d, want nil", cap(q.queue))
	}
}
