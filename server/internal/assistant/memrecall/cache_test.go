package memrecall

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeBatchSource struct {
	mu     sync.Mutex
	now    time.Time
	gen    uint64
	reads  int
	batch  []string
	failed bool
	onRead func(n int)
}

func (f *fakeBatchSource) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeBatchSource) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *fakeBatchSource) read(_ context.Context) ([]string, ReadOutcome) {
	f.mu.Lock()
	f.reads++
	n, b, failed, hook := f.reads, slices.Clone(f.batch), f.failed, f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return b, ReadOutcome{}.WithSource(failed)
}

func (f *fakeBatchSource) generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

func (f *fakeBatchSource) readCount(t *testing.T, c *BatchCache[[]string]) int {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Wait(waitCtx); err != nil {
		t.Fatalf("background read did not finish: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// TestBatchCacheStaleWhileRevalidateAndBackoff verifies stale-cache resilience end-to-end:
//   - same-generation failures retain a non-empty previous good batch up to 15m;
//   - bounded exponential backoff follows 10s -> 20s -> 30s (capped at 30s);
//   - sustained failures past 15m clear the stale batch;
//   - a subsequent full success resets failures to 0 and refreshes goodAt;
//   - a generation change refreshes cleanly without carrying over stale entries.
func TestBatchCacheStaleWhileRevalidateAndBackoff(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		batch: []string{"proj-alpha:rule-1"},
	}
	c := NewBatchCache(src.read, src.generation, func(b []string) bool { return len(b) > 0 }, src.clock)

	// 1. Initial healthy read caches batch for the 15-minute fallback TTL.
	got, err := c.Get(ctx, time.Second, errSlow)
	if err != nil || !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 1 {
		t.Fatalf("initial read: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
	src.advance(14*time.Minute + 59*time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 1 {
		t.Fatalf("within fresh window: reads=%d want 1", src.readCount(t, c))
	}

	// 2. Refresh fails (#1 -> 10s backoff): keeps previous good batch.
	src.mu.Lock()
	src.batch, src.failed = nil, true
	src.mu.Unlock()
	src.advance(2 * time.Second) // t = 15m01s
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 2 {
		t.Fatalf("fail #1: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 1 {
		t.Fatalf("failures after #1 = %d, want 1", c.Failures())
	}

	// 9s later (< 10s): must not retry yet, still serves retained batch.
	src.advance(9 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 2 {
		t.Fatalf("backoff #1 fired early: got=%v reads=%d", got, src.readCount(t, c))
	}

	// 11s after #1 (>= 10s): retry #2 fails -> 20s backoff, still retains good batch.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 3 {
		t.Fatalf("fail #2: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 2 {
		t.Fatalf("failures after #2 = %d, want 2", c.Failures())
	}

	// 19s later (< 20s): must not retry yet.
	src.advance(19 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 3 {
		t.Fatalf("backoff #2 fired early: reads=%d", src.readCount(t, c))
	}

	// 21s after #2 (>= 20s): retry #3 fails -> 30s backoff cap, still retains good batch.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 4 {
		t.Fatalf("fail #3: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 3 {
		t.Fatalf("failures after #3 = %d, want 3", c.Failures())
	}

	// 29s later (< 30s): must not retry yet.
	src.advance(29 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 4 {
		t.Fatalf("backoff #3 fired early: reads=%d", src.readCount(t, c))
	}

	// 31s after #3 (>= 30s): retry #4 fails -> stays capped at 30s, still within 15m of staleSince.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 5 {
		t.Fatalf("fail #4: got=%v reads=%d", got, src.readCount(t, c))
	}

	// 3. Advance past 15m from staleSince while still inside the 30s retry window:
	// stale batch must be cleared immediately rather than served indefinitely.
	src.advance(14 * time.Minute) // > 15m from first failure (staleSince)
	if got, _ = c.Get(ctx, time.Second, errSlow); len(got) != 0 || src.readCount(t, c) != 6 {
		t.Fatalf("past 15m stale ceiling: got=%v reads=%d, want empty", got, src.readCount(t, c))
	}

	// 4. Full-source recovery resets failure count to 0 and refreshes goodAt.
	src.mu.Lock()
	src.batch, src.failed = []string{"proj-alpha:rule-2"}, false
	src.mu.Unlock()
	src.advance(31 * time.Second)
	_, _ = c.Get(ctx, time.Second, errSlow)
	if src.readCount(t, c) != 7 {
		t.Fatalf("recovery read count = %d, want 7", src.readCount(t, c))
	}
	if got = c.Cached(ctx); !slices.Equal(got, []string{"proj-alpha:rule-2"}) || c.Failures() != 0 {
		t.Fatalf("after recovery: got=%v failures=%d", got, c.Failures())
	}

	// Subsequent failure after recovery restarts backoff at 10s and retains the newly refreshed batch.
	src.mu.Lock()
	src.batch, src.failed = nil, true
	src.mu.Unlock()
	src.advance(CacheFresh + time.Second)
	_, _ = c.Get(ctx, time.Second, errSlow)
	if src.readCount(t, c) != 8 || c.Failures() != 1 {
		t.Fatalf("post-recovery fail #1: reads=%d failures=%d", src.readCount(t, c), c.Failures())
	}
	if got = c.Cached(ctx); !slices.Equal(got, []string{"proj-alpha:rule-2"}) {
		t.Fatalf("post-recovery retained batch = %v, want rule-2", got)
	}

	// 5. Generation change whose read fails within stale window retains the last non-empty batch
	// rather than wiping standing memory to empty on timeout.
	src.mu.Lock()
	src.gen++
	src.mu.Unlock()
	if got, err = c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"proj-alpha:rule-2"}) || src.readCount(t, c) != 9 {
		t.Fatalf("gen change with failure: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
	if c.Failures() != 1 {
		t.Fatalf("new gen failures = %d, want 1", c.Failures())
	}
}

// TestBatchCacheConcurrentReadsAndGenBump exercises concurrent callers under -race.
func TestBatchCacheConcurrentReadsAndGenBump(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		batch: []string{"proj-alpha:v1"},
	}
	c := NewBatchCache(src.read, src.generation, func(b []string) bool { return len(b) > 0 }, src.clock)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := c.Get(ctx, 2*time.Second, errSlow)
			if err != nil || len(b) != 1 {
				t.Errorf("concurrent Get = %v %v", b, err)
			}
		}()
	}
	wg.Wait()
	if n := src.readCount(t, c); n != 1 {
		t.Fatalf("8 concurrent cold callers triggered %d reads, want 1", n)
	}

	// Generation changes mid-read -> cache follows up with a read for the new generation.
	src.mu.Lock()
	src.gen++
	src.batch = []string{"proj-alpha:v2"}
	src.onRead = func(n int) {
		if n == 2 {
			src.mu.Lock()
			src.gen++
			src.batch = []string{"proj-alpha:v3"}
			src.mu.Unlock()
		}
	}
	src.mu.Unlock()
	got, err := c.Get(ctx, 2*time.Second, errSlow)
	if err != nil || !slices.Equal(got, []string{"proj-alpha:v3"}) || src.readCount(t, c) != 3 {
		t.Fatalf("mid-read gen change: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
}

// TestBatchCacheInvalidateAndNotifyChange verifies immediate single-event invalidation,
// non-blocking push refresh, coalescing of concurrent notifications mid-read, preserved
// 15m fallback polling after recovery, and preserved 10s->20s->30s failure backoff.
func TestBatchCacheInvalidateAndNotifyChange(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		batch: []string{"entry-v1"},
	}
	c := NewBatchCache(src.read, src.generation, func(b []string) bool { return len(b) > 0 }, src.clock)

	// 1. Prime cache; within 15m window no re-read happens.
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-v1"}) || src.readCount(t, c) != 1 {
		t.Fatalf("initial read: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}

	// 2. Lazy Invalidate() bypasses the 15m CacheFresh window on next Get without advancing clock.
	src.mu.Lock()
	src.batch = []string{"entry-v2"}
	src.mu.Unlock()
	c.Invalidate()
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-v2"}) || src.readCount(t, c) != 2 {
		t.Fatalf("after Invalidate: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}

	// 3. NotifyChange() refreshes asynchronously immediately and updates Cached() without advancing clock.
	src.mu.Lock()
	src.batch = []string{"entry-v3-after-mark-wrong"}
	src.mu.Unlock()
	c.NotifyChange(ctx)
	if src.readCount(t, c) != 3 {
		t.Fatalf("after NotifyChange: reads=%d, want 3", src.readCount(t, c))
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-v3-after-mark-wrong"}) {
		t.Fatalf("Cached after NotifyChange = %v, want v3", got)
	}

	// 4. Normal 15m fallback CacheFresh still holds after NotifyChange completes.
	src.advance(14*time.Minute + 59*time.Second)
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-v3-after-mark-wrong"}) || src.readCount(t, c) != 3 {
		t.Fatalf("within 15m after NotifyChange: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}

	// 5. Burst of NotifyChange calls during an in-flight read coalesces into exactly one follow-up read,
	// while Cached() keeps serving the same-generation batch (stale-while-revalidate) and Get() waits for the new batch.
	started := make(chan struct{})
	release := make(chan struct{})
	src.mu.Lock()
	src.batch = []string{"entry-v4-mid"}
	src.onRead = func(n int) {
		if n == 4 {
			close(started)
			<-release
		}
	}
	src.mu.Unlock()

	c.NotifyChange(ctx)
	<-started
	// While the live invalidation read is in flight on the same config generation, Cached() must NOT return empty.
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-v3-after-mark-wrong"}) {
		t.Fatalf("Cached during in-flight NotifyChange = %v, want retained v3", got)
	}
	src.mu.Lock()
	src.batch = []string{"entry-v5-coalesced"}
	src.mu.Unlock()
	// Fire 3 rapid notifications while read #4 is blocked.
	c.NotifyChange(ctx)
	c.NotifyChange(ctx)
	c.NotifyChange(ctx)

	// Start Get() while read #4 is still blocked; it must wait and return the final post-burst batch.
	getDone := make(chan []string, 1)
	go func() {
		b, err := c.Get(ctx, 2*time.Second, errSlow)
		if err != nil {
			t.Errorf("Get during in-flight NotifyChange failed: %v", err)
		}
		getDone <- b
	}()
	close(release)

	if got := <-getDone; !slices.Equal(got, []string{"entry-v5-coalesced"}) {
		t.Fatalf("after coalesced burst: got=%v, want v5", got)
	}
	if n := src.readCount(t, c); n != 5 {
		t.Fatalf("coalesced burst read count = %d, want 5 (1 in-flight + 1 coalesced follow-up)", n)
	}

	// 5b. A configuration generation change serves the previous non-empty batch via Cached() while
	// the new generation's background read is in flight, then switches once the read succeeds.
	genStarted := make(chan struct{})
	genRelease := make(chan struct{})
	src.mu.Lock()
	src.gen++
	src.batch = []string{"entry-new-gen"}
	src.onRead = func(n int) {
		if n == 6 {
			close(genStarted)
			<-genRelease
		}
	}
	src.mu.Unlock()
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-v5-coalesced"}) {
		t.Fatalf("Cached during config gen bump = %v, want retained v5", got)
	}
	<-genStarted
	close(genRelease)
	if src.readCount(t, c) != 6 {
		t.Fatalf("config gen read count = %d, want 6", src.readCount(t, c))
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-new-gen"}) {
		t.Fatalf("Cached after config gen refresh = %v, want entry-new-gen", got)
	}

	// 6. Failure on NotifyChange keeps prior good batch and enters normal 10s backoff;
	// a new NotifyChange can still preempt backoff immediately once healthy again.
	src.mu.Lock()
	src.onRead = nil
	src.batch, src.failed = nil, true
	src.mu.Unlock()
	c.NotifyChange(ctx)
	if src.readCount(t, c) != 7 || c.Failures() != 1 {
		t.Fatalf("failed NotifyChange: reads=%d failures=%d", src.readCount(t, c), c.Failures())
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-new-gen"}) {
		t.Fatalf("retained batch after failed NotifyChange = %v", got)
	}
	src.advance(9 * time.Second)
	if _, _ = c.Get(ctx, time.Second, errSlow); src.readCount(t, c) != 7 {
		t.Fatalf("backoff fired early: reads=%d, want 7", src.readCount(t, c))
	}
	src.mu.Lock()
	src.batch, src.failed = []string{"entry-v6-recovered"}, false
	src.mu.Unlock()
	c.NotifyChange(ctx)
	if src.readCount(t, c) != 8 || c.Failures() != 0 {
		t.Fatalf("recovery NotifyChange: reads=%d failures=%d", src.readCount(t, c), c.Failures())
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-v6-recovered"}) {
		t.Fatalf("recovered batch = %v, want v6", got)
	}
}

// TestBatchCacheNotifyChangeCancellation verifies that NotifyChange respects cancellation
// of its long-lived runtime context: already-canceled contexts do not start a read, and
// canceling mid-read propagates to the read function and skips queued follow-up reads.
func TestBatchCacheNotifyChangeCancellation(t *testing.T) {
	started := make(chan struct{})
	canceledInRead := make(chan bool, 1)
	var readsMu sync.Mutex
	reads := 0
	c := NewBatchCache(
		func(ctx context.Context) ([]string, ReadOutcome) {
			readsMu.Lock()
			reads++
			n := reads
			readsMu.Unlock()
			if n == 1 {
				close(started)
				<-ctx.Done()
				canceledInRead <- true
				return nil, ReadOutcome{}.WithSource(true)
			}
			return []string{"unexpected"}, ReadOutcome{}
		},
		func() uint64 { return 1 },
		func(b []string) bool { return len(b) > 0 },
		nil,
	)

	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	c.NotifyChange(preCanceled)
	readsMu.Lock()
	if reads != 0 {
		t.Fatalf("pre-canceled NotifyChange started %d reads, want 0", reads)
	}
	readsMu.Unlock()

	runCtx, cancelRun := context.WithCancel(context.Background())
	c.NotifyChange(runCtx)
	<-started
	// Queue a follow-up refresh with the same runtime context, then cancel it.
	c.NotifyChange(runCtx)
	cancelRun()

	if !<-canceledInRead {
		t.Fatal("in-flight NotifyChange read did not observe ctx cancellation")
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWait()
	if err := c.Wait(waitCtx); err != nil {
		t.Fatalf("Wait after cancel: %v", err)
	}
	readsMu.Lock()
	defer readsMu.Unlock()
	if reads != 1 {
		t.Fatalf("reads after canceled follow-up = %d, want 1", reads)
	}
}

// TestBatchCacheEventDrivenAndDayRollover verifies:
//   - unchanged memory across 5 minutes of repeated supervisor wakes performs <= 1 pull;
//   - NotifyChange immediately refreshes so the next assembly observes updated entries;
//   - fallback TTL refreshes at 15m (not before) and calendar day rollover refreshes once
//     across midnight even within 15m;
//   - each read receives its structured refresh reason in ctx and records LastReason().
func TestBatchCacheEventDrivenAndDayRollover(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	loc := time.FixedZone("UTC+8", 8*3600)
	var reasonsMu sync.Mutex
	var reasons []string

	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 26, 12, 0, 0, 0, loc),
		batch: []string{"entry-initial"},
	}
	c := NewBatchCache(
		func(rctx context.Context) ([]string, ReadOutcome) {
			reasonsMu.Lock()
			reasons = append(reasons, CacheRefreshReasonFromContext(rctx))
			reasonsMu.Unlock()
			return src.read(rctx)
		},
		src.generation,
		func(b []string) bool { return len(b) > 0 },
		src.clock,
	)

	// 1. Cold load + repeated wakes across 5 minutes with unchanged memory: total pulls <= 1.
	for i := range 6 {
		got, err := c.Get(ctx, time.Second, errSlow)
		if err != nil || !slices.Equal(got, []string{"entry-initial"}) {
			t.Fatalf("wake %d Get: got=%v err=%v", i, got, err)
		}
		if gotCached := c.Cached(ctx); !slices.Equal(gotCached, []string{"entry-initial"}) {
			t.Fatalf("wake %d Cached: got=%v", i, gotCached)
		}
		if i < 5 {
			src.advance(time.Minute) // 0m -> 1m -> 2m -> 3m -> 4m -> 5m
		}
	}
	if n := src.readCount(t, c); n != 1 {
		t.Fatalf("5 minutes of unchanged wakes triggered %d pulls, want 1", n)
	}
	if got := c.LastReason(); got != CacheRefreshCold {
		t.Fatalf("LastReason after cold load = %q, want %q", got, CacheRefreshCold)
	}

	// 2. Mutation + NotifyChange immediately refreshes; next assembly sees updated content.
	src.mu.Lock()
	src.batch = []string{"entry-updated-after-event"}
	src.mu.Unlock()
	c.NotifyChange(ctx)
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-updated-after-event"}) {
		t.Fatalf("after NotifyChange Get: got=%v err=%v", got, err)
	}
	if n := src.readCount(t, c); n != 2 {
		t.Fatalf("reads after NotifyChange = %d, want 2", n)
	}
	if got := c.LastReason(); got != CacheRefreshEvent {
		t.Fatalf("LastReason after NotifyChange = %q, want %q", got, CacheRefreshEvent)
	}

	// 3. Fallback TTL boundary: no refresh at 14m59s, refreshes at 15m.
	src.advance(14*time.Minute + 59*time.Second)
	if _, err := c.Get(ctx, time.Second, errSlow); err != nil || src.readCount(t, c) != 2 {
		t.Fatalf("at 14m59s reads=%d, want 2", src.readCount(t, c))
	}
	src.mu.Lock()
	src.batch = []string{"entry-fallback-ttl"}
	src.mu.Unlock()
	src.advance(time.Second) // exact 15m boundary
	_, _ = c.Get(ctx, time.Second, errSlow)
	if n := src.readCount(t, c); n != 3 {
		t.Fatalf("at 15m fallback boundary reads=%d, want 3", n)
	}
	if got := c.LastReason(); got != CacheRefreshFallbackTTL {
		t.Fatalf("LastReason after fallback TTL = %q, want %q", got, CacheRefreshFallbackTTL)
	}

	// 4. Calendar day rollover: cached at 23:55, crossing midnight to 00:01 (6m < 15m) refreshes once.
	src.mu.Lock()
	src.now = time.Date(2026, 12, 26, 23, 55, 0, 0, loc)
	src.gen++
	src.batch = []string{"entry-day-1"}
	src.mu.Unlock()
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-day-1"}) {
		t.Fatalf("day-1 prime: got=%v err=%v", got, err)
	}
	if n := src.readCount(t, c); n != 4 || c.LastReason() != CacheRefreshGenerationChanged {
		t.Fatalf("day-1 prime reads=%d reason=%q", n, c.LastReason())
	}

	src.mu.Lock()
	src.batch = []string{"entry-day-2"}
	src.mu.Unlock()
	src.advance(6 * time.Minute) // 2026-12-27 00:01:00
	_, _ = c.Get(ctx, time.Second, errSlow)
	if n := src.readCount(t, c); n != 5 {
		t.Fatalf("day rollover reads=%d, want 5", n)
	}
	if got := c.LastReason(); got != CacheRefreshDayRollover {
		t.Fatalf("LastReason after day rollover = %q, want %q", got, CacheRefreshDayRollover)
	}
	if got := c.Cached(ctx); !slices.Equal(got, []string{"entry-day-2"}) {
		t.Fatalf("Cached after day rollover = %v, want entry-day-2", got)
	}

	// Subsequent assemblies on the same new day within 15m do not re-pull.
	src.advance(5 * time.Minute) // 00:06:00
	if got, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(got, []string{"entry-day-2"}) || src.readCount(t, c) != 5 {
		t.Fatalf("same-day reuse after rollover: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}

	reasonsMu.Lock()
	defer reasonsMu.Unlock()
	wantReasons := []string{
		CacheRefreshCold,
		CacheRefreshEvent,
		CacheRefreshFallbackTTL,
		CacheRefreshGenerationChanged,
		CacheRefreshDayRollover,
	}
	if !slices.Equal(reasons, wantReasons) {
		t.Fatalf("observed context reasons = %v, want %v", reasons, wantReasons)
	}
}

// TestBatchCacheRetainsLastGoodAcrossGenerationChangeAndTimeout verifies:
//   - while a generation-change background refresh is in flight, Cached() keeps serving the previous non-empty standing batch;
//   - when the first read after a generation change times out/fails, the previous non-empty batch is retained rather than wiped to empty;
//   - once a subsequent read succeeds, the cache immediately switches to the new list (including rule revocation and 0-source disabled extension clearing).
func TestBatchCacheRetainsLastGoodAcrossGenerationChangeAndTimeout(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	var mu sync.Mutex
	now := time.Date(2026, 12, 27, 8, 40, 0, 0, time.UTC)
	gen := uint64(1)
	batch := []string{"standing:rule-keep", "standing:rule-revoke"}
	outcome := ReadOutcome{}.WithSource(false)
	reads := 0
	var onRead func(n int)

	c := NewBatchCache(
		func(_ context.Context) ([]string, ReadOutcome) {
			mu.Lock()
			reads++
			n, b, out, hook := reads, slices.Clone(batch), outcome, onRead
			mu.Unlock()
			if hook != nil {
				hook(n)
			}
			return b, out
		},
		func() uint64 {
			mu.Lock()
			defer mu.Unlock()
			return gen
		},
		func(b []string) bool { return len(b) > 0 },
		func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	)

	// Prime cache on generation 1.
	got, err := c.Get(ctx, time.Second, errSlow)
	if err != nil || !slices.Equal(got, []string{"standing:rule-keep", "standing:rule-revoke"}) {
		t.Fatalf("initial prime = %v, %v", got, err)
	}

	// 1. Settings change bumps generation; background refresh is in flight and slow.
	// Cached() must continue returning the previous non-empty standing list.
	started := make(chan struct{})
	release := make(chan struct{})
	mu.Lock()
	gen = 2
	batch = nil
	outcome = ReadOutcome{}.WithSource(true) // simulates 10s timeout failure
	onRead = func(n int) {
		if n == 2 {
			close(started)
			<-release
		}
	}
	mu.Unlock()

	if during := c.Cached(ctx); !slices.Equal(during, []string{"standing:rule-keep", "standing:rule-revoke"}) {
		t.Fatalf("Cached() during in-flight generation refresh = %v, want previous non-empty batch", during)
	}
	<-started
	close(release)
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("wait failed read: %v", err)
	}

	// 2. First post-generation read timed out/failed: cache must retain previous non-empty batch.
	if afterFail := c.Cached(ctx); !slices.Equal(afterFail, []string{"standing:rule-keep", "standing:rule-revoke"}) {
		t.Fatalf("Cached() after generation-change timeout = %v, want retained non-empty batch", afterFail)
	}
	if c.Failures() != 1 {
		t.Fatalf("Failures() after generation-change timeout = %d, want 1", c.Failures())
	}

	// 3a. Recovery read succeeds with one rule revoked: switches immediately and drops revoked rule.
	mu.Lock()
	onRead = nil
	batch = []string{"standing:rule-keep"}
	outcome = ReadOutcome{}.WithSource(false)
	now = now.Add(CacheRetryBase + time.Second)
	mu.Unlock()

	if _, err := c.Get(ctx, time.Second, errSlow); err != nil {
		t.Fatalf("after recovery Get: %v", err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("wait recovery read: %v", err)
	}
	if afterRecover := c.Cached(ctx); !slices.Equal(afterRecover, []string{"standing:rule-keep"}) || c.Failures() != 0 {
		t.Fatalf("Cached() after recovery = %v (failures=%d), want [standing:rule-keep]", afterRecover, c.Failures())
	}

	// 3b. A subsequent failure/timeout after recovery must retain only [standing:rule-keep] and never resurrect rule-revoke.
	mu.Lock()
	batch = nil
	outcome = ReadOutcome{}.WithSource(true)
	now = now.Add(CacheFresh + time.Second)
	mu.Unlock()
	if _, err := c.Get(ctx, time.Second, errSlow); err != nil {
		t.Fatalf("post-recovery timeout Get: %v", err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("wait post-recovery timeout: %v", err)
	}
	if afterFail2 := c.Cached(ctx); !slices.Equal(afterFail2, []string{"standing:rule-keep"}) {
		t.Fatalf("Cached() after second timeout = %v, want [standing:rule-keep] (never revoked rule)", afterFail2)
	}

	// 3c. An active source succeeding with zero entries (!failed) must clear the cache immediately.
	mu.Lock()
	batch = nil
	outcome = ReadOutcome{}.WithSource(false)
	now = now.Add(CacheRetryBase + time.Second)
	mu.Unlock()
	if _, err := c.Get(ctx, time.Second, errSlow); err != nil {
		t.Fatalf("active source zero-entries Get: %v", err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("wait active source zero-entries: %v", err)
	}
	if afterZero := c.Cached(ctx); len(afterZero) != 0 {
		t.Fatalf("Cached() after active source returned zero entries = %v, want empty", afterZero)
	}

	// 3d. Re-prime then disable/uninstall all memory sources (0 configured sources, zero ReadOutcome):
	// cache must clear cleanly rather than keeping dead entries.
	mu.Lock()
	gen = 3
	batch = []string{"standing:rule-readded"}
	outcome = ReadOutcome{}.WithSource(false)
	mu.Unlock()
	if readded, err := c.Get(ctx, time.Second, errSlow); err != nil || !slices.Equal(readded, []string{"standing:rule-readded"}) {
		t.Fatalf("re-prime Get = %v, %v", readded, err)
	}
	mu.Lock()
	gen = 4
	batch = nil
	outcome = ReadOutcome{} // 0 configured sources, !failed
	mu.Unlock()

	if cleared, err := c.Get(ctx, time.Second, errSlow); err != nil || len(cleared) != 0 {
		t.Fatalf("disabled extension Get = %v, %v, want empty", cleared, err)
	}
	if afterClear := c.Cached(ctx); len(afterClear) != 0 {
		t.Fatalf("Cached() after disabling extension = %v, want empty", afterClear)
	}
}
