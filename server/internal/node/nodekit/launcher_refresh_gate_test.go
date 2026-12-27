package nodekit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/singleflight"
)

type testRefreshHarness struct {
	mu          sync.Mutex
	gate        LauncherRefreshGate
	group       singleflight.Group
	generation  uint64
	invalidated uint64
	cached      string
	fresh       bool
	scanFn      func(context.Context) (string, error)
}

type testDiscovery struct {
	value       string
	generation  uint64
	scanSeq     uint64
	invalidated uint64
	published   bool
}

func (h *testRefreshHarness) fetch(ctx context.Context, forced bool, observer func()) (string, error) {
	h.mu.Lock()
	ticket := h.gate.Observe(h.generation)
	cached, fresh := h.cached, h.fresh
	h.mu.Unlock()
	if !forced && fresh && cached != "" {
		return cached, nil
	}
	read := func() (any, error) {
		h.mu.Lock()
		inv := h.invalidated
		cur := testDiscovery{
			value:       h.cached,
			generation:  h.generation,
			scanSeq:     h.gate.PublishedScan(),
			invalidated: inv,
			published:   true,
		}
		if cur.value != "" && h.fresh && h.gate.Accepts(ticket, forced, cur.generation, cur.scanSeq) {
			h.mu.Unlock()
			return cur, nil
		}
		if err := ctx.Err(); err != nil {
			h.mu.Unlock()
			return nil, err
		}
		scanSeq := h.gate.BeginScan()
		h.mu.Unlock()

		val, err := h.scanFn(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		h.mu.Lock()
		published := h.invalidated == inv
		if published {
			h.cached, h.fresh = val, true
			h.generation++
			h.gate.MarkPublished(scanSeq)
		}
		cur = testDiscovery{
			value:       val,
			generation:  h.generation,
			scanSeq:     scanSeq,
			invalidated: inv,
			published:   published,
		}
		h.mu.Unlock()
		return cur, nil
	}
	return WaitSingleflightRefresh(
		ctx,
		&h.group,
		"shell",
		observer,
		read,
		func(err error) (string, error, bool) {
			if forced {
				return "", err, false
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.cached == "" {
				return "", err, false
			}
			return h.cached, nil, false
		},
		func(v any) (string, bool) {
			got := v.(testDiscovery)
			h.mu.Lock()
			defer h.mu.Unlock()
			if got.published && got.invalidated == h.invalidated && h.gate.Accepts(ticket, forced, got.generation, got.scanSeq) {
				return got.value, true
			}
			return "", false
		},
	)
}

func TestLauncherRefreshGateForcedRefreshTriggersNewScanAfterPreExistingScan(t *testing.T) {
	scan1Started := make(chan struct{})
	releaseScan1 := make(chan struct{})
	var releaseOnce sync.Once
	unlock1 := func() { releaseOnce.Do(func() { close(releaseScan1) }) }
	t.Cleanup(unlock1)

	var installed atomic.Bool
	var scans atomic.Int32
	h := &testRefreshHarness{
		cached: "initial",
		fresh:  false,
		scanFn: func(context.Context) (string, error) {
			if scans.Add(1) == 1 {
				close(scan1Started)
				<-releaseScan1
				return "before-install", nil
			}
			if installed.Load() {
				return "after-install", nil
			}
			return "before-install", nil
		},
	}

	type res struct {
		val string
		err error
	}
	bgDone := make(chan res, 1)
	go func() {
		v, err := h.fetch(context.Background(), false, nil)
		bgDone <- res{v, err}
	}()
	<-scan1Started

	installed.Store(true)

	// One ordinary caller and three concurrent forced refreshes join the in-flight scan #1.
	ordinaryJoined := make(chan struct{})
	ordinaryDone := make(chan res, 1)
	go func() {
		v, err := h.fetch(context.Background(), false, func() { close(ordinaryJoined) })
		ordinaryDone <- res{v, err}
	}()
	<-ordinaryJoined

	const forcedCallers = 3
	forcedJoined := make(chan struct{}, forcedCallers)
	forcedDone := make(chan res, forcedCallers)
	for range forcedCallers {
		go func() {
			v, err := h.fetch(context.Background(), true, func() { forcedJoined <- struct{}{} })
			forcedDone <- res{v, err}
		}()
	}
	for range forcedCallers {
		<-forcedJoined
	}

	unlock1()

	if got := <-bgDone; got.err != nil || got.val != "before-install" {
		t.Fatalf("background scan = %+v, want before-install", got)
	}
	if got := <-ordinaryDone; got.err != nil || got.val != "before-install" {
		t.Fatalf("ordinary caller = %+v, want shared before-install", got)
	}
	for i := range forcedCallers {
		got := <-forcedDone
		if got.err != nil || got.val != "after-install" {
			t.Fatalf("forced caller %d = %+v, want after-install", i, got)
		}
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("scan count = %d, want 2 (pre-existing scan + single coalesced rescan)", got)
	}
}

func TestLauncherRefreshGateCoalescesConcurrentForcedRefreshesStartedTogether(t *testing.T) {
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	var releaseOnce sync.Once
	unlock := func() { releaseOnce.Do(func() { close(releaseScan) }) }
	t.Cleanup(unlock)

	var scans atomic.Int32
	h := &testRefreshHarness{
		cached: "old",
		fresh:  true,
		scanFn: func(context.Context) (string, error) {
			scans.Add(1)
			close(scanStarted)
			<-releaseScan
			return "fresh", nil
		},
	}

	// Both callers observe the same ScanSeq before scan #1 begins, so both may share scan #1.
	h.mu.Lock()
	ticket := h.gate.Observe(h.generation)
	h.mu.Unlock()
	if !h.gate.Accepts(ticket, true, h.generation+1, ticket.scanSeq+1) {
		t.Fatal("same-epoch forced callers must accept a scan started strictly after Observe")
	}

	type res struct {
		val string
		err error
	}
	firstDone := make(chan res, 1)
	go func() {
		v, err := h.fetch(context.Background(), true, nil)
		firstDone <- res{v, err}
	}()
	<-scanStarted
	unlock()
	if got := <-firstDone; got.err != nil || got.val != "fresh" {
		t.Fatalf("first forced refresh = %+v, want fresh", got)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("scan count = %d, want 1", got)
	}
}

func TestLauncherRefreshGateRejectsPreExistingScanPublishedBeforeJoin(t *testing.T) {
	var gate LauncherRefreshGate
	const initialGen = uint64(5)

	// Scan #1 begins before the forced refresh arrives.
	scan1 := gate.BeginScan()

	// Forced refresh arrives while scan #1 is in flight and snapshots ScanSeq=1, Generation=5.
	ticket := gate.Observe(initialGen)

	// Scan #1 finishes and publishes generation 6 before the forced refresh enters singleflight.
	publishedGen := initialGen + 1
	gate.MarkPublished(scan1)

	if gate.Accepts(ticket, true, publishedGen, gate.PublishedScan()) {
		t.Fatal("forced refresh accepted cache entry published by a scan that started before Observe")
	}
	if !gate.Accepts(ticket, false, publishedGen, gate.PublishedScan()) {
		t.Fatal("ordinary caller should accept cache entry published by scan #1")
	}

	// Only a scan started strictly after Observe satisfies the forced refresh.
	scan2 := gate.BeginScan()
	gate.MarkPublished(scan2)
	if !gate.Accepts(ticket, true, publishedGen+1, gate.PublishedScan()) {
		t.Fatal("forced refresh rejected cache entry published by scan started after Observe")
	}
}

func TestLauncherRefreshGateCancellationAndTimeoutBoundaries(t *testing.T) {
	t.Run("cancel while waiting on stale scan returns promptly without rescan", func(t *testing.T) {
		scan1Started := make(chan struct{})
		releaseScan1 := make(chan struct{})
		var releaseOnce sync.Once
		unlock1 := func() { releaseOnce.Do(func() { close(releaseScan1) }) }
		t.Cleanup(unlock1)

		var scans atomic.Int32
		h := &testRefreshHarness{
			cached: "old",
			fresh:  false,
			scanFn: func(context.Context) (string, error) {
				scans.Add(1)
				close(scan1Started)
				<-releaseScan1
				return "stale", nil
			},
		}

		bgDone := make(chan error, 1)
		go func() {
			_, err := h.fetch(context.Background(), false, nil)
			bgDone <- err
		}()
		<-scan1Started

		ctx, cancel := context.WithCancel(context.Background())
		joined := make(chan struct{})
		errCh := make(chan error, 1)
		go func() {
			_, err := h.fetch(ctx, true, func() { close(joined) })
			errCh <- err
		}()
		<-joined
		cancel()

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled forced refresh err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("canceled forced refresh blocked on in-flight stale scan")
		}

		unlock1()
		if err := <-bgDone; err != nil {
			t.Fatalf("background scan err = %v", err)
		}
		if got := scans.Load(); got != 1 {
			t.Fatalf("scan count = %d, want 1 (canceled caller must not start a rescan)", got)
		}
	})

	t.Run("deadline exceeded while waiting on stale scan returns without rescan", func(t *testing.T) {
		scan1Started := make(chan struct{})
		releaseScan1 := make(chan struct{})
		var releaseOnce sync.Once
		unlock1 := func() { releaseOnce.Do(func() { close(releaseScan1) }) }
		t.Cleanup(unlock1)

		var scans atomic.Int32
		h := &testRefreshHarness{
			cached: "old",
			fresh:  false,
			scanFn: func(context.Context) (string, error) {
				scans.Add(1)
				close(scan1Started)
				<-releaseScan1
				return "stale", nil
			},
		}

		bgDone := make(chan error, 1)
		go func() {
			_, err := h.fetch(context.Background(), false, nil)
			bgDone <- err
		}()
		<-scan1Started

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := h.fetch(ctx, true, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed-out forced refresh err = %v, want context.DeadlineExceeded", err)
		}

		unlock1()
		if err := <-bgDone; err != nil {
			t.Fatalf("background scan err = %v", err)
		}
		if got := scans.Load(); got != 1 {
			t.Fatalf("scan count = %d, want 1", got)
		}
	})

	t.Run("leader canceled before scan starts lets live waiter retry", func(t *testing.T) {
		var scans atomic.Int32
		h := &testRefreshHarness{
			cached: "old",
			fresh:  false,
			scanFn: func(context.Context) (string, error) {
				scans.Add(1)
				return "recovered", nil
			},
		}

		leaderEntered := make(chan struct{})
		releaseLeader := make(chan struct{})

		leaderRes := h.group.DoChan("shell", func() (any, error) {
			close(leaderEntered)
			<-releaseLeader
			return nil, context.Canceled
		})
		<-leaderEntered

		waiterJoined := make(chan struct{})
		waiterDone := make(chan string, 1)
		waiterErr := make(chan error, 1)
		go func() {
			val, err := h.fetch(context.Background(), true, func() { close(waiterJoined) })
			waiterDone <- val
			waiterErr <- err
		}()
		<-waiterJoined
		close(releaseLeader)
		<-leaderRes

		if err := <-waiterErr; err != nil {
			t.Fatalf("live waiter err = %v", err)
		}
		if val := <-waiterDone; val != "recovered" {
			t.Fatalf("live waiter val = %q, want recovered", val)
		}
		if got := scans.Load(); got != 1 {
			t.Fatalf("scan count = %d, want 1", got)
		}
	})
}
