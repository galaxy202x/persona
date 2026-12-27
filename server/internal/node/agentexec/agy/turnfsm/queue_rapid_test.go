package turnfsm

import (
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

// queueModel is the independent reference ledger used as a differential
// oracle. It tracks the same five invariants directly instead of sharing the
// implementation's bookkeeping.
type queueModel struct {
	ids      []string
	state    map[string]EntryState
	order    []string
	versions map[string]uint64
}

func newQueueModel() *queueModel {
	return &queueModel{state: map[string]EntryState{}, versions: map[string]uint64{}}
}

func (m *queueModel) enqueue(id string) bool {
	if _, ok := m.state[id]; ok {
		return false
	}
	m.state[id] = StateQueued
	m.versions[id] = 1
	m.ids = append(m.ids, id)
	m.order = append(m.order, id)
	return true
}

func (m *queueModel) queued() []string {
	out := []string{}
	for _, id := range m.order {
		if m.state[id] == StateQueued {
			out = append(out, id)
		}
	}
	return out
}

func (m *queueModel) counts() QueueCounts {
	var c QueueCounts
	for _, st := range m.state {
		switch st {
		case StateQueued:
			c.queued++
		case StateInFlight:
			c.inFlight++
		case StateSettled:
			c.settled++
		case StateCancelled:
			c.cancelled++
		}
	}
	return c
}

// assertConservation pins I1: every admitted id exists exactly once, the count
// ledger sums to the admitted total, and the FIFO order has no duplicates and
// agrees with the queued state.
func assertConservation(t *testing.T, q *DispatchQueue, m *queueModel) {
	t.Helper()
	c := q.Counts()
	if c.Total() != len(m.ids) {
		t.Fatalf("conservation broken: counts=%+v total=%d admitted=%d", c, c.Total(), len(m.ids))
	}
	if got := c; got.queued != len(m.queued()) {
		t.Fatalf("queued count %d != model %d", got.queued, len(m.queued()))
	}
	order := q.QueuedOrder()
	want := m.queued()
	if len(order) != len(want) {
		t.Fatalf("fifo length %d != model %d order=%v want=%v", len(order), len(want), order, want)
	}
	seen := map[string]bool{}
	for i, id := range order {
		if seen[id] {
			t.Fatalf("duplicate id in fifo order at %d: %s", i, id)
		}
		seen[id] = true
		if id != want[i] {
			t.Fatalf("fifo mismatch at %d: got %s want %s (order=%v want=%v)", i, id, want[i], order, want)
		}
	}
	for _, id := range m.ids {
		e, ok := q.Entry(id)
		if !ok {
			t.Fatalf("admitted entry %s missing from ledger", id)
		}
		if e.state != m.state[id] {
			t.Fatalf("entry %s state %s != model %s", id, e.state, m.state[id])
		}
	}
}

// TestDispatchQueue_ConservationAcrossCrash_Rapid is property #4. It drives a
// mixed sequence of enqueue/edit/dispatch/confirm/requeue/cancel and takes
// durable snapshots at arbitrary operation boundaries. Each snapshot is
// reconciled as a fresh process would be, and the restored ledger must keep
// conservation and exact FIFO order at every boundary. The crash boundary is
// chosen independently of the operation sequence so mutations that drop the
// head or lose entries are killed.
func TestDispatchQueue_ConservationAcrossCrash_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		q := NewDispatchQueue()
		m := newQueueModel()
		nextID := 0
		const maxIDs = 12

		// A set of snapshots taken at random boundaries; every one must restore
		// to a self-consistent ledger. We replay the same prefix into a fresh
		// queue by reconciling the last snapshot.
		var snap QueueSnapshot

		steps := rapid.IntRange(1, 120).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // enqueue
				if nextID < maxIDs {
					nextID++
					id := fmt.Sprintf("msg-%02d", nextID)
					if m.enqueue(id) {
						e, reason := q.Enqueue(id, "client-"+id)
						if reason != QueueOK || e.id != id {
							rt.Fatalf("enqueue %s: reason=%q entry=%+v", id, reason, e)
						}
					}
				}
			case 1: // optimistic edit
				if len(m.ids) > 0 {
					id := m.ids[rapid.IntRange(0, len(m.ids)-1).Draw(rt, "edit-id")]
					e, _ := q.Entry(id)
					wantVer := e.version
					digest := fmt.Sprintf("d-%d", step)
					got, reason := q.Edit(id, wantVer, digest)
					if reason != QueueOK {
						rt.Fatalf("edit %s expected ok got %q", id, reason)
					}
					if got.version != wantVer+1 || got.digest != digest {
						rt.Fatalf("edit version/digest not applied: %+v", got)
					}
					// Stale version must be rejected and change nothing.
					if _, stale := q.Edit(id, wantVer, "stale"); stale != QueueVersionConflict {
						rt.Fatalf("stale edit %s reason=%q want version_conflict", id, stale)
					}
				}
			case 2: // dispatch head
				head, ok := q.Head()
				if ok {
					got, reason := q.DispatchHead()
					if reason == QueueNeedsResume {
						// After a crash the head is recovered and must pass the
						// deterministic resume gate before dispatch.
						if _, rr := q.Resume(got.id, true); rr != QueueOK {
							rt.Fatalf("resume recovered %s: %q", got.id, rr)
						}
						got, reason = q.DispatchHead()
					}
					if reason != QueueOK || got.id != head.id {
						rt.Fatalf("dispatch head: reason=%q got=%+v head=%s", reason, got, head.id)
					}
					if len(m.order) == 0 || m.order[0] != head.id {
						rt.Fatalf("model head mismatch before pop: order=%v want %s", m.order, head.id)
					}
					if m.state[head.id] != StateQueued {
						rt.Fatalf("model head %s not queued", head.id)
					}
					m.order = m.order[1:]
					m.state[head.id] = StateInFlight
				}
			case 3: // confirm an in-flight entry
				var inflight []string
				for _, id := range m.ids {
					if m.state[id] == StateInFlight {
						inflight = append(inflight, id)
					}
				}
				if len(inflight) > 0 {
					id := inflight[rapid.IntRange(0, len(inflight)-1).Draw(rt, "confirm-id")]
					if _, reason := q.Confirm(id); reason != QueueOK {
						rt.Fatalf("confirm %s: %q", id, reason)
					}
					m.state[id] = StateSettled
				}
			case 4: // requeue an in-flight entry
				var inflight []string
				for _, id := range m.ids {
					if m.state[id] == StateInFlight {
						inflight = append(inflight, id)
					}
				}
				if len(inflight) > 0 {
					id := inflight[rapid.IntRange(0, len(inflight)-1).Draw(rt, "requeue-id")]
					if _, reason := q.Requeue(id); reason != QueueOK {
						rt.Fatalf("requeue %s: %q", id, reason)
					}
					m.state[id] = StateQueued
					m.order = removeID(m.order, id)
					m.order = append(m.order, id)
				}
			case 5: // cancel any non-terminal entry
				var open []string
				for _, id := range m.ids {
					if m.state[id] == StateQueued || m.state[id] == StateInFlight {
						open = append(open, id)
					}
				}
				if len(open) > 0 {
					id := open[rapid.IntRange(0, len(open)-1).Draw(rt, "cancel-id")]
					if _, reason := q.Cancel(id); reason != QueueOK {
						rt.Fatalf("cancel %s: %q", id, reason)
					}
					m.state[id] = StateCancelled
					m.order = removeID(m.order, id)
				}
			case 6: // crash boundary: snapshot + reconcile into a fresh process
				snap = q.Snapshot()
				restored := Reconcile(snap)
				// The restored queue may have flipped in-flight -> queued; build
				// the corresponding model view for the snapshot boundary.
				rm := newQueueModel()
				for _, e := range snap.entries {
					rm.ids = append(rm.ids, e.id)
					rm.versions[e.id] = e.version
					st := e.state
					if st == StateInFlight {
						st = StateQueued
					}
					rm.state[e.id] = st
				}
				rm.order = append(append([]string(nil), snap.inFlight...), snap.order...)
				assertConservation(t, restored, rm)
				// Every recovered in-flight entry must carry the resume barrier.
				for _, e := range snap.entries {
					if e.state == StateInFlight {
						got, _ := restored.Entry(e.id)
						if !got.recovered || got.resume != ResumeNeeded {
							rt.Fatalf("in-flight %s not marked recovered/needs-resume: %+v", e.id, got)
						}
					}
				}
				// Continue the same model/queue from the restored process so the
				// rest of the sequence exercises recovery too.
				q = restored
				// Rebuild m to the reconciled view (in-flight returned to queued).
				m = rm
			}
			assertConservation(t, q, m)
		}

		// Final crash at the last boundary must also conserve.
		snap = q.Snapshot()
		restored := Reconcile(snap)
		rm := newQueueModel()
		for _, e := range snap.entries {
			rm.ids = append(rm.ids, e.id)
			st := e.state
			if st == StateInFlight {
				st = StateQueued
			}
			rm.state[e.id] = st
		}
		rm.order = append(append([]string(nil), snap.inFlight...), snap.order...)
		assertConservation(t, restored, rm)
	})
}

func removeID(in []string, want string) []string {
	out := in[:0]
	for _, id := range in {
		if id != want {
			out = append(out, id)
		}
	}
	return out
}

// TestDispatchQueue_RecoveredNotStarved_Rapid is property #5 (D11/I4): after a
// crash, every recovered queued entry has a deterministic resume path and the
// FIFO head is never silently dropped or permanently stuck. We randomize
// resume validity and dispatch the whole queue to terminal states, asserting
// each original id is eventually settled or cancelled exactly once and the
// recovered head is always reachable.
func TestDispatchQueue_RecoveredNotStarved_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		q := NewDispatchQueue()
		n := rapid.IntRange(1, 20).Draw(rt, "n")
		ids := make([]string, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("r-%02d", i)
			ids[i] = id
			if _, reason := q.Enqueue(id, "c-"+id); reason != QueueOK {
				rt.Fatalf("enqueue %s: %q", id, reason)
			}
		}

		// Simulate a crash while 0..k entries are in flight.
		inFlight := rapid.IntRange(0, n).Draw(rt, "in-flight")
		for i := 0; i < inFlight; i++ {
			if _, reason := q.DispatchHead(); reason != QueueOK {
				rt.Fatalf("pre-crash dispatch %d: %q", i, reason)
			}
		}
		snap := q.Snapshot()
		q = Reconcile(snap)

		// The first inFlight ids were in flight and are now recovered at the
		// front of the order (the snapshot order preserves them). Every one of
		// them must be gated by needs_resume.
		for i := 0; i < inFlight; i++ {
			e, ok := q.Entry(ids[i])
			if !ok || !e.recovered || e.resume != ResumeNeeded {
				rt.Fatalf("recovered %s not gated: ok=%v entry=%+v", ids[i], ok, e)
			}
		}

		// Drain with randomized resume outcomes. A failed resume stays queued and
		// retryable; a successful resume lets dispatch proceed. entries that are
		// not recovered dispatch normally.
		settled := map[string]bool{}
		cancelled := map[string]bool{}
		guard := 0
		maxSteps := n * 200
		for guard < maxSteps {
			guard++
			head, hasHead := q.Head()
			if !hasHead {
				break
			}
			// If the head is a recovered entry awaiting resume, drive resume.
			if head.recovered && head.resume == ResumeNeeded {
				valid := rapid.IntRange(0, 2).Draw(rt, "resume-valid") != 0 // mostly valid
				_, reason := q.Resume(head.id, valid)
				if !valid {
					if reason != QueueResumeReview {
						rt.Fatalf("failed resume %s reason=%q want resume_review", head.id, reason)
					}
					// Retry with validation on the next iteration to prove the
					// review state is recoverable, not a dead end.
					_, _ = q.Resume(head.id, true)
					continue
				}
				if reason != QueueOK {
					rt.Fatalf("valid resume %s: %q", head.id, reason)
				}
				continue
			}
			got, reason := q.DispatchHead()
			if reason == QueueNeedsResume {
				// Head inspection may have raced ordering; resume whatever is
				// reported and retry.
				_, _ = q.Resume(got.id, true)
				continue
			}
			if reason != QueueOK {
				rt.Fatalf("dispatch %s: %q", head.id, reason)
			}
			// Randomly settle or cancel; both are terminal and remove the id
			// from the FIFO dispatch order.
			if rapid.IntRange(0, 3).Draw(rt, "terminal") == 0 {
				if _, reason := q.Cancel(got.id); reason != QueueOK {
					rt.Fatalf("cancel %s: %q", got.id, reason)
				}
				cancelled[got.id] = true
			} else {
				if _, reason := q.Confirm(got.id); reason != QueueOK {
					rt.Fatalf("confirm %s: %q", got.id, reason)
				}
				settled[got.id] = true
			}
		}

		if guard >= maxSteps {
			rt.Fatalf("recovery drain did not terminate within %d steps (possible starvation)", maxSteps)
		}
		if len(settled)+len(cancelled) != n {
			rt.Fatalf("not every recovered/admitted id reached a terminal state: settled=%d cancelled=%d total=%d want=%d",
				len(settled), len(cancelled), len(settled)+len(cancelled), n)
		}
		for _, id := range ids {
			if !settled[id] && !cancelled[id] {
				rt.Fatalf("id %s never settled or cancelled after recovery", id)
			}
			e, _ := q.Entry(id)
			if e.state != StateSettled && e.state != StateCancelled {
				rt.Fatalf("id %s left in non-terminal state %s", id, e.state)
			}
		}
		// No queued/in-flight residue.
		c := q.Counts()
		if c.queued != 0 || c.inFlight != 0 {
			rt.Fatalf("queue not drained: %+v", c)
		}
	})
}

func TestDispatchQueueSnapshotDeterministicTerminalOrderAndZeroValue(t *testing.T) {
	// Zero-value DispatchQueue must support Enqueue without panicking.
	var zero DispatchQueue
	e, reason := zero.Enqueue("z-1", "c-1")
	if reason != QueueOK || e.ID() != "z-1" {
		t.Fatalf("zero-value Enqueue = (%+v, %q), want (z-1, QueueOK)", e, reason)
	}

	// Build a queue with queued, in-flight, settled, and cancelled entries.
	q := NewDispatchQueue()
	ids := []string{"t-04", "t-01", "t-03", "t-02", "inf-1", "q-1"}
	for _, id := range ids {
		if _, r := q.Enqueue(id, ""); r != QueueOK {
			t.Fatalf("Enqueue(%s): %q", id, r)
		}
	}
	// Cancel t-04 and t-02, dispatch and settle t-01 and t-03, leave inf-1 in flight and q-1 queued.
	_, _ = q.Cancel("t-04")
	_, _ = q.Cancel("t-02")
	for _, id := range []string{"t-01", "t-03"} {
		got, r := q.DispatchHead()
		if r != QueueOK || got.ID() != id {
			t.Fatalf("DispatchHead = (%s, %q), want %s", got.ID(), r, id)
		}
		if _, r := q.Confirm(id); r != QueueOK {
			t.Fatalf("Confirm(%s): %q", id, r)
		}
	}
	if got, r := q.DispatchHead(); r != QueueOK || got.ID() != "inf-1" {
		t.Fatalf("DispatchHead inf-1 = (%s, %q)", got.ID(), r)
	}

	wantOrder := []string{"q-1", "inf-1", "t-01", "t-02", "t-03", "t-04"}
	for i := 0; i < 32; i++ {
		snap := q.Snapshot()
		gotIDs := make([]string, len(snap.Entries()))
		for j, entry := range snap.Entries() {
			gotIDs[j] = entry.ID()
		}
		if !slices.Equal(gotIDs, wantOrder) {
			t.Fatalf("iteration %d: Snapshot entries = %v, want %v", i, gotIDs, wantOrder)
		}
	}
}

func TestDispatchQueue_SnapshotDeterministic_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var q DispatchQueue
		n := rapid.IntRange(2, 16).Draw(rt, "n")
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("e-%02d", rapid.IntRange(0, 99).Draw(rt, fmt.Sprintf("id-%d", i)))
			q.Enqueue(id, "")
		}
		ops := rapid.IntRange(1, n*2).Draw(rt, "ops")
		for i := 0; i < ops; i++ {
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("op-%d", i)) {
			case 0:
				if e, r := q.DispatchHead(); r == QueueOK {
					q.Confirm(e.ID())
				}
			case 1:
				if head, ok := q.Head(); ok {
					q.Cancel(head.ID())
				}
			case 2:
				q.DispatchHead()
			}
		}

		snap1 := q.Snapshot()
		snap2 := q.Snapshot()
		if !slices.Equal(snap1.Entries(), snap2.Entries()) {
			rt.Fatalf("Snapshot() is non-deterministic: %v vs %v", snap1.Entries(), snap2.Entries())
		}
		// Terminal tail (after queued + in-flight prefix) must be strictly sorted by ID.
		prefix := len(snap1.Order()) + len(snap1.InFlight())
		tail := snap1.Entries()[prefix:]
		for i := 1; i < len(tail); i++ {
			if tail[i-1].ID() >= tail[i].ID() {
				rt.Fatalf("terminal snapshot entries not strictly sorted at %d: %q >= %q", i, tail[i-1].ID(), tail[i].ID())
			}
		}
	})
}
