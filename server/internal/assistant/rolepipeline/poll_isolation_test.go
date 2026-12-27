package rolepipeline

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func pollTestPipeline(id string) *assistantwire.RolePipeline {
	return &assistantwire.RolePipeline{
		TodoID:   assistantwire.RolePipelineTodoID(id),
		Delivery: &assistantwire.RoleStageDelivery{},
	}
}

// pollRecorder records how many times each id was reconciled.
type pollRecorder struct {
	mu       sync.Mutex
	counts   map[string]int
	blocking map[string]bool
	started  map[string]chan struct{}
	finished map[string]chan struct{}
	release  map[string]chan struct{}
}

func newPollRecorder(ids ...string) *pollRecorder {
	r := &pollRecorder{
		counts:   map[string]int{},
		blocking: map[string]bool{},
		started:  map[string]chan struct{}{},
		finished: map[string]chan struct{}{},
		release:  map[string]chan struct{}{},
	}
	for _, id := range ids {
		r.blocking[id] = true
		r.started[id] = make(chan struct{}, 1)
		r.finished[id] = make(chan struct{}, 1)
		r.release[id] = make(chan struct{})
	}
	return r
}

func signalOnce(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *pollRecorder) reconcileDelivery(ctx context.Context, id string, _ string, _ *assistantwire.RolePipeline, _ time.Time) error {
	r.mu.Lock()
	r.counts[id]++
	block := r.blocking[id]
	r.mu.Unlock()
	signalOnce(r.started[id])
	if !block {
		signalOnce(r.finished[id])
		return nil
	}
	var err error
	select {
	case <-r.release[id]:
	case <-ctx.Done():
		err = ctx.Err()
	}
	signalOnce(r.finished[id])
	return err
}

func (r *pollRecorder) count(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[id]
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitForSignals(t *testing.T, ch <-chan struct{}, n int, what string) {
	t.Helper()
	for range n {
		waitForSignal(t, ch, what)
	}
}

func fenceReleased(t *testing.T, gate PollGate, key string) {
	t.Helper()
	if !gate.TryPoll(key) {
		t.Fatalf("fence %s still held after the pass finished", key)
	}
	gate.EndPoll(key)
}

// Two outstanding pipelines reconcile at the same time: a pipeline blocked on an
// unresponsive launcher does not prevent the healthy one from finishing.
func TestPollPendingTodoReconcilesPipelinesConcurrently(t *testing.T) {
	rec := newPollRecorder("a", "b")
	gate := &Book{}
	pending := map[string]*assistantwire.RolePipeline{
		"a": pollTestPipeline("a"),
		"b": pollTestPipeline("b"),
	}
	done := make(chan struct{})
	go func() {
		PollPendingTodo(context.Background(), gate, pending, time.Now().UTC(),
			func(id string) (string, bool) { return id, true },
			func(string) TaskFacts { return TaskFacts{} },
			rec.reconcileDelivery,
			func(context.Context, string, time.Time) error { return nil },
			func(string, ...any) {},
		)
		close(done)
	}()

	waitForSignal(t, rec.started["a"], "pipeline a to start")
	waitForSignal(t, rec.started["b"], "pipeline b to start alongside a")

	// Let b finish while a is still blocked.
	close(rec.release["b"])
	waitForSignal(t, rec.finished["b"], "the healthy pipeline to finish")
	select {
	case <-rec.finished["a"]:
		t.Fatal("the blocked pipeline finished before being released")
	default:
	}

	close(rec.release["a"])
	waitForSignal(t, done, "the whole pass to finish after releasing a")
}

// A pass that overlaps the previous tick skips the pipeline still in flight and
// reconciles every other pipeline; once it finishes the fence is released.
func TestPollPendingTodoSkipsPipelineStillInFlightAcrossPasses(t *testing.T) {
	rec := newPollRecorder("slow", "healthy")
	rec.blocking["healthy"] = false
	gate := &Book{}
	first := map[string]*assistantwire.RolePipeline{"slow": pollTestPipeline("slow")}

	firstDone := make(chan struct{})
	go func() {
		PollPendingTodo(context.Background(), gate, first, time.Now().UTC(),
			func(id string) (string, bool) { return id, true },
			func(string) TaskFacts { return TaskFacts{} },
			rec.reconcileDelivery,
			func(context.Context, string, time.Time) error { return nil },
			func(string, ...any) {},
		)
		close(firstDone)
	}()
	waitForSignal(t, rec.started["slow"], "slow pipeline to start")

	// The next tick runs while slow is still recovering.
	second := map[string]*assistantwire.RolePipeline{
		"slow":    pollTestPipeline("slow"),
		"healthy": pollTestPipeline("healthy"),
	}
	PollPendingTodo(context.Background(), gate, second, time.Now().UTC(),
		func(id string) (string, bool) { return id, true },
		func(string) TaskFacts { return TaskFacts{} },
		rec.reconcileDelivery,
		func(context.Context, string, time.Time) error { return nil },
		func(string, ...any) {},
	)

	if got := rec.count("slow"); got != 1 {
		t.Fatalf("slow pipeline reconciled %d times across overlapping passes, want 1", got)
	}
	if got := rec.count("healthy"); got != 1 {
		t.Fatalf("healthy pipeline reconciled %d times, want 1", got)
	}

	close(rec.release["slow"])
	waitForSignal(t, firstDone, "first pass to finish and release its fence")
	fenceReleased(t, gate, PollPipelineKey("slow"))

	// The fence is released, so a later pass may reconcile slow again.
	third := map[string]*assistantwire.RolePipeline{"slow": pollTestPipeline("slow")}
	PollPendingTodo(context.Background(), gate, third, time.Now().UTC(),
		func(id string) (string, bool) { return id, true },
		func(string) TaskFacts { return TaskFacts{} },
		rec.reconcileDelivery,
		func(context.Context, string, time.Time) error { return nil },
		func(string, ...any) {},
	)
	if got := rec.count("slow"); got != 2 {
		t.Fatalf("slow pipeline reconciled %d times after release, want 2", got)
	}
}

// The three top-level polls launched on one tick run independently, and a poll
// still running is not re-entered by the next tick.
func TestStartPollRunsSiblingPollsTogetherAndDedupes(t *testing.T) {
	gate := &Book{}
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	clubDone := make(chan struct{})
	personalDone := make(chan struct{})
	var slowCalls atomic.Int32
	var startOnce sync.Once

	run := func(name string, done chan struct{}) func(context.Context) {
		return func(ctx context.Context) {
			if name == "role" {
				slowCalls.Add(1)
				startOnce.Do(func() { close(slowStarted) })
				select {
				case <-releaseSlow:
				case <-ctx.Done():
				}
				return
			}
			close(done)
		}
	}

	StartPoll(context.Background(), gate, PollRunKey("club"), run("club", clubDone))
	StartPoll(context.Background(), gate, PollRunKey("personal"), run("personal", personalDone))
	roleDone := StartPoll(context.Background(), gate, PollRunKey("role"), run("role", nil))

	waitForSignal(t, slowStarted, "role poll to start")
	waitForSignal(t, clubDone, "club poll to run while role is slow")
	waitForSignal(t, personalDone, "personal poll to run while role is slow")

	// Repeating the same key while it is in flight is skipped.
	skipped := StartPoll(context.Background(), gate, PollRunKey("role"), run("role", nil))
	waitForSignal(t, skipped, "duplicate role poll to be skipped")
	if got := slowCalls.Load(); got != 1 {
		t.Fatalf("role poll ran %d times, want 1", got)
	}

	close(releaseSlow)
	waitForSignal(t, roleDone, "role poll to finish and release its fence")
	fenceReleased(t, gate, PollRunKey("role"))

	again := StartPoll(context.Background(), gate, PollRunKey("role"), run("role", nil))
	waitForSignal(t, again, "role poll to run again after release")
	if got := slowCalls.Load(); got != 2 {
		t.Fatalf("role poll ran %d times after release, want 2", got)
	}
}

// A stuck pipeline is bounded by the per-item timeout: the batch returns and
// releases the fence once the context deadline fires.
func TestPollBatchTimesOutStuckItemAndReleasesFence(t *testing.T) {
	gate := &Book{}
	batch := newPollBatch(gate, 1, 30*time.Millisecond)
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		batch.run(context.Background(), map[string]func(context.Context){
			"stuck": func(ctx context.Context) {
				close(started)
				<-ctx.Done()
			},
		})
		close(done)
	}()
	waitForSignal(t, started, "stuck item to start")
	waitForSignal(t, done, "batch to return after the item timeout")
	fenceReleased(t, gate, PollPipelineKey("stuck"))
}

// Cancelling the batch context ends every worker, closes the batch and releases
// the fence, leaving no worker behind.
func TestPollBatchCancelEndsWorkersAndReleasesFence(t *testing.T) {
	gate := &Book{}
	ctx, cancel := context.WithCancel(context.Background())
	batch := newPollBatch(gate, 2, 0)
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		batch.run(ctx, map[string]func(context.Context){
			"a": func(c context.Context) { close(started); <-c.Done() },
			"b": func(c context.Context) { <-c.Done() },
		})
		close(done)
	}()
	waitForSignal(t, started, "worker to start")
	cancel()
	waitForSignal(t, done, "batch to finish after cancel")
	fenceReleased(t, gate, PollPipelineKey("a"))
	fenceReleased(t, gate, PollPipelineKey("b"))
}

// Cancelling while a later item waits for a free worker slot stops scheduling it
// and leaves every fence releasable exactly once.
func TestPollBatchCancelWhileWaitingForSlot(t *testing.T) {
	gate := &Book{}
	ctx, cancel := context.WithCancel(context.Background())
	batch := newPollBatch(gate, 1, 0)
	var started atomic.Int32
	arrived := make(chan struct{}, 2)
	jobs := map[string]func(context.Context){
		"first": func(c context.Context) {
			started.Add(1)
			arrived <- struct{}{}
			<-c.Done()
		},
		"second": func(c context.Context) {
			started.Add(1)
			arrived <- struct{}{}
			<-c.Done()
		},
	}
	done := make(chan struct{})
	go func() { batch.run(ctx, jobs); close(done) }()
	waitForSignals(t, arrived, 1, "one worker to take the only slot")
	cancel()
	waitForSignal(t, done, "batch to finish after cancel")
	if got := started.Load(); got != 1 {
		t.Fatalf("started %d workers, want 1 (queued item must not launch)", got)
	}
	fenceReleased(t, gate, PollPipelineKey("first"))
	fenceReleased(t, gate, PollPipelineKey("second"))
}

// The worker pool never exceeds its bound even with many items.
func TestPollBatchBoundedConcurrency(t *testing.T) {
	const n = 12
	gate := &Book{}
	batch := newPollBatch(gate, 3, 0)
	var active, maxActive atomic.Int32
	arrived := make(chan struct{}, n)
	release := make(chan struct{})
	jobs := map[string]func(context.Context){}
	for i := range n {
		id := "j" + string(rune('a'+i))
		jobs[id] = func(context.Context) {
			cur := active.Add(1)
			for {
				old := maxActive.Load()
				if cur <= old || maxActive.CompareAndSwap(old, cur) {
					break
				}
			}
			arrived <- struct{}{}
			<-release
			active.Add(-1)
		}
	}
	done := make(chan struct{})
	go func() { batch.run(context.Background(), jobs); close(done) }()
	waitForSignals(t, arrived, 3, "the pool to fill to its bound")
	if got := maxActive.Load(); got > 3 {
		t.Fatalf("peak concurrency %d above bound 3", got)
	}
	close(release)
	waitForSignal(t, done, "all jobs to finish")
	if got := maxActive.Load(); got > 3 {
		t.Fatalf("peak concurrency %d above bound 3", got)
	}
}

// Property: for any set of keys and a random concurrency bound, keys already in
// flight are skipped, every other key runs exactly once, peak concurrency stays
// within the bound and the fence is released after the batch.
func TestRapidPollBatchDedupAndBound(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "jobs")
		bound := rapid.IntRange(1, 5).Draw(rt, "bound")
		heldCount := rapid.IntRange(0, n).Draw(rt, "held")

		gate := &Book{}
		held := map[string]bool{}
		for i := range heldCount {
			key := PollPipelineKey("k" + string(rune('a'+i)))
			if gate.TryPoll(key) {
				held[key] = true
			}
		}

		var ran, active, maxActive atomic.Int32
		arrived := make(chan struct{}, n)
		release := make(chan struct{})
		jobs := map[string]func(context.Context){}
		for i := range n {
			key := PollPipelineKey("k" + string(rune('a'+i)))
			jobs[key] = func(context.Context) {
				ran.Add(1)
				cur := active.Add(1)
				for {
					old := maxActive.Load()
					if cur <= old || maxActive.CompareAndSwap(old, cur) {
						break
					}
				}
				arrived <- struct{}{}
				<-release
				active.Add(-1)
			}
		}

		batch := newPollBatch(gate, bound, 0)
		done := make(chan struct{})
		go func() { batch.run(context.Background(), jobs); close(done) }()

		want := int32(n - len(held))
		target := want
		if target > int32(bound) {
			target = int32(bound)
		}
		for range target {
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				rt.Fatalf("timed out waiting for %d active jobs", target)
			}
		}
		if got := maxActive.Load(); got > int32(bound) {
			rt.Fatalf("peak concurrency %d above bound %d", got, bound)
		}

		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			rt.Fatal("batch did not finish")
		}
		if got := ran.Load(); got != want {
			rt.Fatalf("ran %d jobs, want %d", got, want)
		}
		for i := range n {
			key := PollPipelineKey("k" + string(rune('a'+i)))
			if held[key] {
				continue
			}
			if !gate.TryPoll(key) {
				rt.Fatalf("fence for %s was not released", key)
			}
			gate.EndPoll(key)
		}
	})
}
