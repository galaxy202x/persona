package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestMemoryRecallAsyncWarmup_ColdStartSingleFlightAndFastNotReady verifies:
//  1. Cold memory.recall returns an explicit ext.Error{Code: "not_ready"}
//     immediately without blocking on synchronous index construction or
//     launching additional builds.
//  2. Twenty concurrent cold requests while startup/publish warmup is in flight
//     all return not_ready promptly and leave the single-flight builder at 1 build.
//  3. Canceling a caller's context does not cancel or discard the in-flight
//     background build.
//  4. Once the background build finishes, memory.recall serves normal results.
func TestMemoryRecallAsyncWarmup_ColdStartSingleFlightAndFastNotReady(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	buildStarted := make(chan struct{})
	releaseBuild := make(chan struct{})
	var buildCount atomic.Int32
	var activeBuilds atomic.Int32
	var maxConcurrent atomic.Int32
	a.onRecallIndexBuildStart = func() {
		n := buildCount.Add(1)
		cur := activeBuilds.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		if n == 1 {
			close(buildStarted)
			<-releaseBuild
		}
		activeBuilds.Add(-1)
	}

	// Trigger startup/publish warmup and wait until the single-flight builder is active.
	a.scheduleRecallIndexBuild()
	select {
	case <-buildStarted:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("expected background recall index build to start")
	}

	// Start 20 concurrent requests while the recall index is still warming up.
	const callers = 20
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("cold-sess-%d", idx),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			_, errs[idx] = a.memory(ctx, "recall", raw)
		}(i)
	}

	// All 20 cold calls must return promptly while the single background build
	// is still blocked on releaseBuild.
	doneCallers := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCallers)
	}()

	select {
	case <-doneCallers:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("cold memory.recall calls blocked waiting for index build")
	}

	for i, err := range errs {
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "not_ready" {
			close(releaseBuild)
			t.Fatalf("caller %d: got err=%v, want *ext.Error{Code: not_ready}", i, err)
		}
	}

	// Issue a request with a short timeout that cancels while build is running.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	rawCancel, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "cold-canceled",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	if _, err := a.memory(cancelCtx, "recall", rawCancel); !errors.Is(err, context.Canceled) {
		close(releaseBuild)
		t.Fatalf("canceled cold request got err=%v, want context.Canceled", err)
	}

	// Release the background build and verify it completes cleanly and ran single-flight.
	close(releaseBuild)
	a.waitRecallIndexBuild()

	if maxConcurrent.Load() != 1 {
		t.Fatalf("expected max 1 concurrent recall index build, got %d", maxConcurrent.Load())
	}
	if buildCount.Load() != 1 {
		t.Fatalf("expected 1 total recall index build across 20 cold callers, got %d", buildCount.Load())
	}
	if a.recallIndex.Load() == nil || !a.recallIndex.Load().IncludesSidecars() {
		t.Fatal("expected ready recallIndex with sidecars after background build finished")
	}

	// Subsequent request succeeds normally.
	rawOK, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "warm-sess-1",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", rawOK)
	if err != nil {
		t.Fatalf("warm memory.recall failed: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	var found bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected wf-incident-1 after warmup, got %+v", resp.Items)
	}
}

// TestMemoryRecallAsyncWarmup_ConcurrentColdBuildCoalescesToOne verifies that
// 20 concurrent cold requests arriving while no index exists trigger a single
// background build rather than 20 builds (even without pending rebuild noise).
func TestMemoryRecallAsyncWarmup_ConcurrentColdBuildCoalescesToOne(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	// Kick off the first background build and wait until it is running.
	a.scheduleRecallIndexBuild()
	<-started

	// Fire 20 concurrent cold requests while build #1 is in flight.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("coalesce-%d", idx),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			_, err := a.memory(context.Background(), "recall", raw)
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "not_ready" {
				t.Errorf("caller %d: got err=%v, want not_ready", idx, err)
			}
		}(i)
	}
	wg.Wait()

	close(release)
	a.waitRecallIndexBuild()

	if got := builds.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced build across 20 concurrent cold requests, got %d", got)
	}
}

// TestMemoryRecallAsyncWarmup_PublishKeepsPreviousIndexAndHonorsWithdrawals
// verifies that while a post-publish background rebuild is in flight, memory.recall
// continues serving from the previously published index without blocking, while
// live withdrawal/deletion/quarantine checks still filter out withdrawn items
// immediately.
func TestMemoryRecallAsyncWarmup_PublishKeepsPreviousIndexAndHonorsWithdrawals(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.ensureLiveDeltaHooks()

	// Build initial ready index.
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	prevIdx := a.recallIndex.Load()
	if prevIdx == nil {
		t.Fatal("expected initial recall index")
	}

	// Withdraw wf-incident-1 via LiveDelta, then start a slow background rebuild.
	if _, err := c.MarkWrongLiveDelta([]string{"wf-incident-1"}, "user", "withdraw during rebuild"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}

	rebuildStarted := make(chan struct{})
	releaseRebuild := make(chan struct{})
	var rebuilds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if rebuilds.Add(1) == 1 {
			close(rebuildStarted)
			<-releaseRebuild
		}
	}

	// Trigger publish-side background rebuild without blocking.
	rebuildDone := a.triggerRecallIndexBuild(st.S)
	if rebuildDone == nil {
		t.Fatal("expected background rebuild done channel")
	}
	<-rebuildStarted

	// While the new index is still building, memory.recall must still succeed
	// using prevIdx and must immediately exclude the withdrawn wf-incident-1.
	if a.recallIndex.Load() != prevIdx {
		close(releaseRebuild)
		t.Fatal("expected previous recall index to remain active while rebuild is in flight")
	}
	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "during-rebuild",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		close(releaseRebuild)
		t.Fatalf("memory.recall during publish rebuild failed: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			close(releaseRebuild)
			t.Fatalf("withdrawn wf-incident-1 leaked while rebuild was in flight: %+v", resp.Items)
		}
	}

	close(releaseRebuild)
	<-rebuildDone

	if a.recallIndex.Load() == prevIdx {
		t.Fatal("expected recallIndex to swap to rebuilt index after publish rebuild completed")
	}
}

// TestMemoryRecallAsyncWarmup_SameVersionDoesNotRebuildTwice verifies that a
// second scheduleRecallIndexBuild call for an already-stored (snapSeq, deltaGen,
// memGen) version short-circuits without launching a redundant full build.
func TestMemoryRecallAsyncWarmup_SameVersionDoesNotRebuildTwice(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		builds.Add(1)
	}

	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	if got := builds.Load(); got != 1 {
		t.Fatalf("initial build count = %d, want 1", got)
	}

	// Simulate a cold caller that observed idx == nil right before build #1
	// stored the index and now calls scheduleRecallIndexBuild on the same version.
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	if got := builds.Load(); got != 1 {
		t.Fatalf("same-version re-trigger ran redundant build: count = %d, want 1", got)
	}
}

// TestMemoryRecallAsyncWarmup_VersionAdvanceDuringBuildTriggersFollowUp verifies
// that when a new snapshot version arrives while a recall index build is in
// flight, recallBuildPending schedules exactly one follow-up pass so the stored
// index converges to the latest published version (guards against M2).
func TestMemoryRecallAsyncWarmup_VersionAdvanceDuringBuildTriggersFollowUp(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	a.scheduleRecallIndexBuild()
	<-started

	// Advance snapshot version while build #1 is in flight and trigger rebuild.
	st.Lock()
	st.S.Entries["wf-followup-v2"] = &entry.Entry{
		ID: "wf-followup-v2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
		TaskType: "incident_debug", TaskHint: "followup snapshot verification", WorkflowKind: "action_flow",
		Steps:      []string{"check followup canary", "verify convergence"},
		ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
		Last: "2026-12-24", Updated: "2026-12-24T11:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()
	a.scheduleRecallIndexBuild()

	close(release)
	a.waitRecallIndexBuild()

	if got := builds.Load(); got != 2 {
		t.Fatalf("expected follow-up rebuild after version advance, got builds=%d want 2", got)
	}
	idx := a.recallIndex.Load()
	if idx == nil {
		t.Fatal("expected recallIndex after follow-up build")
	}
	var found bool
	for _, it := range idx.ItemsView() {
		if it.ID == "wf-followup-v2" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("follow-up rebuild did not pick up wf-followup-v2 from newer snapshot")
	}
}

// TestMemoryRecallAsyncWarmup_RealPublishPathTriggersAsyncRebuildWithoutBlocking
// verifies the real c.Publish() -> onPublish -> runPublishWorker ->
// runPublishRefreshWithMode path:
//  1. Publish triggers the background recall index rebuild (guards against M7a).
//  2. The publish worker does NOT block waiting for the slow recall index build
//     to finish, so DrainPublish returns promptly and drain.activePub is released.
//  3. Once the background build finishes, recallIndex swaps to include the newly
//     published entry.
func TestMemoryRecallAsyncWarmup_RealPublishPathTriggersAsyncRebuildWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.pubDebounce = -1 // run onPublish worker immediately without debounce delay
	c.OnPublish = a.onPublish

	// Build initial ready index on snapshot v1.
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	prevIdx := a.recallIndex.Load()
	if prevIdx == nil {
		t.Fatal("expected initial recall index")
	}

	buildStarted := make(chan struct{})
	releaseBuild := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(buildStarted)
			<-releaseBuild
		}
	}

	// Publish snapshot v2 through the real c.Publish() -> a.onPublish chain.
	st.Lock()
	st.S.Entries["wf-real-pub-v2"] = &entry.Entry{
		ID: "wf-real-pub-v2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
		TaskType: "incident_debug", TaskHint: "real publish async rebuild", WorkflowKind: "action_flow",
		Steps:      []string{"verify publish trigger", "confirm non-blocking worker"},
		ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
		Last: "2026-12-24", Updated: "2026-12-24T12:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()

	// The real publish worker must trigger the recall index build...
	select {
	case <-buildStarted:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("real c.Publish -> onPublish -> runPublishWorker did not trigger recall index rebuild")
	}

	// ...and DrainPublish must return promptly while the recall index build is
	// still blocked, proving runPublishWorker does not wait on the slow build.
	drained := make(chan struct{})
	go func() {
		a.DrainPublish()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(1 * time.Second):
		close(releaseBuild)
		t.Fatal("runPublishWorker blocked waiting for recall index build to complete")
	}

	close(releaseBuild)
	a.waitRecallIndexBuild()

	idx := a.recallIndex.Load()
	if idx == nil || idx == prevIdx {
		t.Fatal("expected recallIndex to swap to rebuilt v2 index after async build finished")
	}
	var found bool
	for _, it := range idx.ItemsView() {
		if it.ID == "wf-real-pub-v2" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("rebuilt index after real Publish missing wf-real-pub-v2")
	}
}

// TestMemoryRecallAsyncWarmup_CloseCancelsInFlightBuildAndRejectsNew verifies:
//  1. Calling Close() mid-build cancels the in-flight recall index build, waits
//     for the builder goroutine to exit before Close returns (guards against M6b),
//     completes within 1s, and reaches history flush + store close + serveLock release.
//  2. Close() clears recallBuildPending so a queued follow-up build never starts,
//     and rejects any post-Close trigger calls (guards against M6a).
//  3. Batch cancellation inside buildRecallIndexWithDerivedCtx and
//     memsrc.BuildRecallIndexCtx aborts cleanly on a canceled context.
func TestMemoryRecallAsyncWarmup_CloseCancelsInFlightBuildAndRejectsNew(t *testing.T) {
	t.Run("cancels_inflight_build_waits_exit_and_completes_cleanup", func(t *testing.T) {
		dir := t.TempDir()
		st, c := seedRecallState(t, dir)
		lockFile, err := acquireServeSharedLock(dir)
		if err != nil {
			t.Fatalf("acquireServeSharedLock: %v", err)
		}

		a := newApp()
		a.dataDir = dir
		a.c = c
		a.serveLock = lockFile
		a.shutdownWait = 1 * time.Second

		started := make(chan struct{})
		var builds atomic.Int32
		var buildExited atomic.Bool
		a.onRecallIndexBuildStartCtx = func(ctx context.Context) {
			n := builds.Add(1)
			if n == 1 {
				close(started)
				<-ctx.Done()
				// Brief delay after cancellation so if Close() did not wait on
				// waitRecallIndexBuild(), Close() would return before buildExited is set.
				time.Sleep(30 * time.Millisecond)
				buildExited.Store(true)
			}
		}

		a.scheduleRecallIndexBuild()
		<-started

		// Queue a pending version advance before Close to ensure Close clears pending.
		st.Lock()
		c.Publish()
		st.Unlock()
		a.scheduleRecallIndexBuild()

		start := time.Now()
		a.Close()
		elapsed := time.Since(start)

		if elapsed >= time.Second {
			t.Fatalf("Close() took %s during in-flight recall build, want < 1s", elapsed)
		}
		if !buildExited.Load() {
			t.Fatal("Close() returned before canceled recall index builder exited")
		}
		if a.serveLock != nil {
			t.Fatal("Close() timed out before completing history flush, store close, and serveLock release")
		}
		if got := builds.Load(); got != 1 {
			t.Fatalf("Close() failed to clear recallBuildPending: got builds=%d, want 1", got)
		}

		// Post-Close triggers must be rejected without starting a new build.
		if done := a.triggerRecallIndexBuild(st.S); done != nil {
			t.Fatal("triggerRecallIndexBuild after Close returned non-nil channel")
		}
		a.scheduleRecallIndexBuild()
		a.waitRecallIndexBuild()
		if got := builds.Load(); got != 1 {
			t.Fatalf("post-Close trigger started new build: got builds=%d, want 1", got)
		}
	})

	t.Run("batch_ctx_cancellation_aborts_mid_loop", func(t *testing.T) {
		const n = 1536 // 6 batches of 256 per loop
		entries := make(map[string]*entry.Entry, n)
		excludedEntries := make(map[string]*entry.Entry, n)
		sources := make([]memsrc.RecallSource, 0, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("wf-cancel-%04d", i)
			e := &entry.Entry{
				ID: id, Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "cancel check", WorkflowKind: "action_flow",
				Text:       synthCJKWord(rune(0x4e00+(i%40)*7), 6) + " routine cancel check workflow v2",
				Steps:      []string{"step one", "step two"},
				ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
			entries[id] = e
			ex := e.Clone()
			ex.Deleted = true
			excludedEntries[id] = ex
			sources = append(sources, memsrc.RecallSource{
				ID: id, Facet: string(entry.Workflow), TaskType: "incident_debug",
				Text: "cancel check workflow", Steps: []string{"step one", "step two"},
				Domain: memsrc.WireDomainWork, Count: 2, Sessions: 2,
				ActiveDays: []string{"2026-12-10", "2026-12-24"}, LastDay: "2026-12-24",
			})
		}

		// 1. memsrc.BuildRecallIndexCtx must cancel mid-loop (entry check passes,
		// then in-loop batch check #4 triggers cancellation). Removing the in-loop
		// check leaves only entry+post (2 calls < 4), which would return non-nil.
		srcCtx := newCountdownCancelCtx(4)
		if idx := memsrc.BuildRecallIndexCtx(srcCtx, sources, memsrc.DefaultRecallIndexOptions()); idx != nil {
			t.Fatal("expected nil RecallIndex when memsrc.BuildRecallIndexCtx cancels mid-loop")
		}
		if got := srcCtx.calls.Load(); got != 4 {
			t.Fatalf("memsrc.BuildRecallIndexCtx ctx.Err calls=%d, want 4 (mid-loop abort)", got)
		}

		// 2. buildRecallIndexWithDerivedCtx must cancel mid-loop while scanning
		// in.State.Entries (all entries deleted -> BuildRecallIndexCtx receives 0
		// sources and makes only 2 checks, so without the Entries loop check total
		// calls would be 4 < 5 and return non-nil).
		inEmpty := RecallProjectionInputs{State: &store.State{Entries: excludedEntries}}
		derivedEmpty := buildRecallSnapshotDerived(inEmpty, recallSnapshotKey{})
		// Give excluded contact so entries are skipped inside Entries loop (0 sources built).
		inSkip := RecallProjectionInputs{State: &store.State{
			Entries: entries,
			Contacts: map[string]*entry.Contact{
				"person:all": {Person: "person:all", Name: "Muted", PortraitTier: "excluded"},
			},
		}}
		for _, e := range inSkip.State.Entries {
			e.Person = "person:all"
		}
		derivedSkip := buildRecallSnapshotDerived(inSkip, recallSnapshotKey{})
		entryCtx := newCountdownCancelCtx(5)
		if idx := buildRecallIndexWithDerivedCtx(entryCtx, inSkip, derivedSkip, memsrc.DefaultRecallIndexOptions()); idx != nil {
			t.Fatal("expected nil RecallIndex when buildRecallIndexWithDerivedCtx cancels mid Entries loop")
		}
		if got := entryCtx.calls.Load(); got != 5 {
			t.Fatalf("buildRecallIndexWithDerivedCtx ctx.Err calls=%d, want 5 (mid-loop abort)", got)
		}
		// Reset person field for live-index tests below.
		for _, e := range entries {
			e.Person = ""
		}

		// 3. buildRecallLiveIndexCtx collection loop mid-loop cancellation (all
		// entries deleted -> if collection loop check were removed, only entry+post=2
		// calls would run, returning non-nil).
		liveCollectCtx := newCountdownCancelCtx(4)
		if inv := buildRecallLiveIndexCtx(liveCollectCtx, inEmpty.State, derivedEmpty.entityNames, derivedEmpty.excluded, 1, 0, 1); inv != nil {
			t.Fatal("expected nil inverted index when buildRecallLiveIndexCtx cancels mid collection loop")
		}
		if got := liveCollectCtx.calls.Load(); got != 4 {
			t.Fatalf("buildRecallLiveIndexCtx collection loop ctx.Err calls=%d, want 4", got)
		}

		// 4. buildRecallLiveIndexCtx full pipeline mid-loop cancellation: measure
		// exact batch check count across collection + 3 posting tables (Pass 0 &
		// Pass 1) + frequent word table (3 passes) = 10 loops * 6 batches = >= 60
		// loop checks, then verify canceling at early, middle, and late (total-2)
		// points all abort promptly and return nil.
		inFull := RecallProjectionInputs{State: &store.State{Entries: entries}}
		derivedFull := buildRecallSnapshotDerived(inFull, recallSnapshotKey{})
		probeCtx := newCountdownCancelCtx(0) // never cancels; counts calls
		fullInv := buildRecallLiveIndexCtx(probeCtx, inFull.State, derivedFull.entityNames, derivedFull.excluded, 1, 0, 1)
		if fullInv == nil || fullInv.totalDocs != n {
			t.Fatalf("expected complete live index on non-canceled ctx, got %+v", fullInv)
		}
		totalCalls := probeCtx.calls.Load()
		// 10 loops * 6 batches (1536/256) + entry/boundary checks >= 68.
		if totalCalls < 68 {
			t.Fatalf("expected >= 68 batch ctx.Err checks across buildRecallLiveIndexCtx loops, got %d", totalCalls)
		}
		for _, cancelAt := range []int32{4, totalCalls / 3, (2 * totalCalls) / 3, totalCalls - 2} {
			c := newCountdownCancelCtx(cancelAt)
			if inv := buildRecallLiveIndexCtx(c, inFull.State, derivedFull.entityNames, derivedFull.excluded, 1, 0, 1); inv != nil {
				t.Fatalf("expected nil live index when canceling at call %d/%d", cancelAt, totalCalls)
			}
			if got := c.calls.Load(); got != cancelAt {
				t.Fatalf("cancelAt=%d: ctx.Err calls=%d, want %d", cancelAt, got, cancelAt)
			}
		}
	})
}

// TestMemoryRecallAsyncWarmup_EntriesReadDoesNotSyncBuildRecallIndex verifies
// that memory.entries (via recallCatalogDataForState) returns nil immediately
// when cold without triggering or blocking on a recall index build; once
// startup/publish builds the index, recallCatalogDataForState returns it.
func TestMemoryRecallAsyncWarmup_EntriesReadDoesNotSyncBuildRecallIndex(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		builds.Add(1)
	}

	if cat := a.recallCatalogDataForState(c.Live.Snapshot().State); cat != nil {
		t.Fatalf("expected nil catalog before startup/publish build completes, got %+v", cat)
	}
	a.waitRecallIndexBuild()
	if got := builds.Load(); got != 0 {
		t.Fatalf("recallCatalogDataForState must not trigger background builds, got %d", got)
	}

	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()

	if cat := a.recallCatalogDataForState(c.Live.Snapshot().State); cat == nil {
		t.Fatal("expected non-nil catalog once startup/publish build completes")
	}
	if builds.Load() != 1 {
		t.Fatalf("expected 1 background build, got %d", builds.Load())
	}
}

// TestMemoryRecallAsyncWarmup_ColdEntriesCatalogNotifiesOnceAndCacheUpdates
// verifies the full nucleus4k cold-start lifecycle for memory.entries:
//  1. Cold memory.entries returns immediately without recall:catalog while all
//     other standing entries remain intact.
//  2. When the background recall index build finishes (nil -> ready), exactly
//     one memory.changed notification is emitted.
//  3. Re-reading memory.entries immediately returns recall:catalog (local
//     pagePoolCache misses on the updated RecallCatalogFingerprint instead of
//     serving the stale catalog-less page).
//  4. A subsequent publish that changes the catalog buckets does NOT emit an
//     extra memory.changed notification from storeRecallIndex.
func TestMemoryRecallAsyncWarmup_ColdEntriesCatalogNotifiesOnceAndCacheUpdates(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-24"
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"e-standing-1": {
			ID: "e-standing-1", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable,
			Origin: entry.Behavior, Domain: "general", Pinned: true,
			Text:       "Always summarize verification commands before closing a release.",
			ActiveDays: []string{"2026-12-10", day}, Sessions: 3, Count: 4,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"wf-cat-1": {
			ID: "wf-cat-1", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: "staging latency triage", WorkflowKind: "action_flow",
			Steps:      []string{"check service error budget", "inspect latency percentiles"},
			ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOff
	cfg.StandingProfile = memsrc.StandingProfileNucleus4K
	c := &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en",
		Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.asOfDay = day
	a.c = c

	var notifyMu sync.Mutex
	var notifyEvents []memoryChangedParams
	a.memoryNotify.debounce = time.Millisecond
	a.memoryNotify.maxWait = 10 * time.Millisecond
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		notifyMu.Lock()
		notifyEvents = append(notifyEvents, p)
		notifyMu.Unlock()
		return nil
	})

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	readStandingIDs := func() map[string]bool {
		res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		ids := make(map[string]bool, len(res.Entries))
		for _, e := range res.Entries {
			if e.Standing {
				ids[e.ID] = true
			}
		}
		return ids
	}

	// Step 1: Start startup/publish warmup paused before completion; cold read
	// returns standing entries without recall:catalog and starts no extra build.
	a.scheduleRecallIndexBuild()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("expected background recall index build to start")
	}

	coldIDs := readStandingIDs()
	if !coldIDs["e-standing-1"] {
		close(release)
		t.Fatalf("cold memory.entries missing regular standing entry e-standing-1: %v", coldIDs)
	}
	if coldIDs[memsrc.RecallCatalogID] {
		close(release)
		t.Fatalf("cold memory.entries unexpectedly contained %s before index build completed", memsrc.RecallCatalogID)
	}

	// Step 2: Finish initial build -> exactly one memory.changed emitted.
	close(release)
	a.waitRecallIndexBuild()

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !a.memoryNotify.flush(flushCtx) {
		t.Fatal("memory.changed flush timed out after initial build")
	}
	notifyMu.Lock()
	afterFirst := len(notifyEvents)
	firstReason := ""
	if afterFirst > 0 {
		firstReason = notifyEvents[0].Reason
	}
	notifyMu.Unlock()
	if afterFirst != 1 || firstReason != "recall_index_ready" {
		t.Fatalf("expected exactly 1 memory.changed(recall_index_ready) after initial build, got count=%d reason=%q", afterFirst, firstReason)
	}

	// Step 3: Re-read on the same snapshot without invalidating local caches -> recall:catalog must appear.
	warmIDs := readStandingIDs()
	if !warmIDs["e-standing-1"] || !warmIDs[memsrc.RecallCatalogID] {
		t.Fatalf("warm memory.entries must contain both e-standing-1 and %s (cache must not serve stale catalog-less page), got %v", memsrc.RecallCatalogID, warmIDs)
	}

	// Step 4a: Publish a change that does NOT alter catalog buckets (ordinary
	// world note) -> fingerprint unchanged -> must NOT emit extra memory.changed.
	st.Lock()
	st.S.Entries["note-nocat-1"] = &entry.Entry{
		ID: "note-nocat-1", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
		Text:       "Routine non-catalog status observation for fingerprint parity check.",
		ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
		Last: day, Updated: day + "T09:30:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()
	if done := a.triggerRecallIndexBuild(c.Live.Snapshot().State); done != nil {
		<-done
	}

	flushCtx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	if !a.memoryNotify.flush(flushCtx2) {
		t.Fatal("memory.changed flush timed out after non-catalog publish")
	}
	notifyMu.Lock()
	afterNoCatChange := len(notifyEvents)
	notifyMu.Unlock()
	if afterNoCatChange != 1 {
		t.Fatalf("publish with unchanged catalog fingerprint must not emit extra memory.changed; got %d total events", afterNoCatChange)
	}

	// Step 4b: Publish a change that DOES alter catalog buckets (adds a tool pitfall)
	// -> fingerprint changes -> unified rule emits exactly one memory.changed.
	st.Lock()
	st.S.Entries["tp-cat-2"] = &entry.Entry{
		ID: "tp-cat-2", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
		Object: "cli:git", Pitfall: "detached head push rejected", Fix: "push explicit refspec",
		ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
		Last: day, Updated: day + "T10:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()
	if done := a.triggerRecallIndexBuild(c.Live.Snapshot().State); done != nil {
		<-done
	}

	flushCtx3, cancel3 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel3()
	if !a.memoryNotify.flush(flushCtx3) {
		t.Fatal("memory.changed flush timed out after catalog-changing publish")
	}
	notifyMu.Lock()
	afterCatChange := len(notifyEvents)
	notifyMu.Unlock()
	if afterCatChange != 2 {
		t.Fatalf("publish with changed catalog fingerprint must emit one memory.changed; got %d total events, want 2", afterCatChange)
	}
}

// TestMemoryRecallAsyncWarmup_ConcurrentBuildWaitPublishStress hammers
// scheduleRecallIndexBuild, waitRecallIndexBuild, triggerRecallIndexBuild, and
// real c.Publish concurrently under -race to verify single-flight exclusivity
// and that per-build done channels never panic on concurrent trigger/wait cycles.
func TestMemoryRecallAsyncWarmup_ConcurrentBuildWaitPublishStress(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var activeBuilds atomic.Int32
	var maxConcurrent atomic.Int32
	a.onRecallIndexBuildStart = func() {
		cur := activeBuilds.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		activeBuilds.Add(-1)
	}

	const iterations = 120
	var wg sync.WaitGroup

	// Trigger goroutines: cold/warm recall + scheduleRecallIndexBuild.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("stress-%d", id),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			for i := 0; i < iterations; i++ {
				a.scheduleRecallIndexBuild()
				_, _ = a.memory(context.Background(), "recall", raw)
			}
		}(g)
	}

	// Waiter goroutines: waitRecallIndexBuild + DrainPublish.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				a.waitRecallIndexBuild()
				a.DrainPublish()
			}
		}()
	}

	// Publisher goroutines: bump snapshot/cache version and trigger single-flight rebuild.
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				st.Lock()
				c.Publish()
				st.Unlock()
				a.invalidateLocalMemoryCaches()
				if done := a.triggerRecallIndexBuild(c.Live.Snapshot().State); done != nil {
					<-done
				}
			}
		}()
	}

	wg.Wait()
	a.waitRecallIndexBuild()

	if got := maxConcurrent.Load(); got > 1 {
		t.Fatalf("single-flight violated: max concurrent recall index builds = %d, want <= 1", got)
	}
	if a.recallIndex.Load() == nil {
		t.Fatal("expected recallIndex to be populated after stress run")
	}
}

// TestMemoryRecallAsyncWarmup_InitProactivelyBuildsRecallIndex verifies that
// app startup (init) enables memoryNotify before proactively scheduling the
// background recall index build, and completes it without waiting for the first
// memory.recall RPC.
func TestMemoryRecallAsyncWarmup_InitProactivelyBuildsRecallIndex(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"wf-startup-1": {
			ID: "wf-startup-1", Facet: entry.Workflow, Status: entry.Stable,
			TaskType: "incident_debug", TaskHint: "startup warmup probe", WorkflowKind: "action_flow",
			Steps:      []string{"check startup metrics", "verify readiness"},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.source = &kbsrc.Fixture{}
	a.readOnly = true // isolate startup publish + recall warmup without background schedulers
	// Use a long publish debounce to prove startup triggers recall warmup
	// immediately instead of waiting for the debounced publish refresh worker.
	a.pubDebounce = 10 * time.Second

	// Configure a test sender while keeping memoryNotify disabled before init()
	// so we verify app.init enables memoryNotify BEFORE starting the proactive
	// recall index build (preventing fast startup builds from dropping the event).
	var notified atomic.Int32
	a.memoryNotify.debounce = time.Millisecond
	a.memoryNotify.maxWait = 10 * time.Millisecond
	a.memoryNotify.sender = func(p memoryChangedParams) error {
		if p.Reason == "recall_index_ready" {
			notified.Add(1)
		}
		return nil
	}

	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	_, err = a.init(context.Background(), in, nil)
	if err != nil {
		t.Fatalf("app.init: %v", err)
	}

	// Startup must kick the publish worker immediately on the regular path
	// (no debounce timer left armed even when pubDebounce is long).
	a.pubMu.Lock()
	timerArmed := a.pubTimer != nil
	a.pubMu.Unlock()
	if timerArmed {
		t.Fatal("expected app.init to kick startup publish worker immediately without leaving pubTimer armed")
	}

	// Wait for the proactive startup publish worker and its recall index build
	// to complete without ever calling memory.recall first.
	done := make(chan struct{})
	go func() {
		a.DrainPublish()
		a.waitRecallIndexBuild()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("proactive startup recall index build did not complete in time")
	}

	if idx := a.recallIndex.Load(); idx == nil || !idx.IncludesSidecars() {
		t.Fatalf("expected proactive startup build to populate recallIndex with sidecars, got %v", idx)
	}

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !a.memoryNotify.flush(flushCtx) {
		t.Fatal("memory.changed flush timed out after startup warmup")
	}
	if got := notified.Load(); got != 1 {
		t.Fatalf("expected startup build to emit 1 memory.changed(recall_index_ready) after memoryNotify.enable, got %d", got)
	}
}

// TestMemoryRecallAsyncWarmup_UnifiedBundleInstallAndSnapSeqOrdering covers
// M8a (both hot and live indexes installed atomically on initial build and
// snapshot swap) and M8b (out-of-order lower snapSeq cannot overwrite newer).
func TestMemoryRecallAsyncWarmup_UnifiedBundleInstallAndSnapSeqOrdering(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	// M8a: initial build installs unified bundle with both hot and live indexes.
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	b1 := a.recallIndex.Load()
	snap1 := c.Live.Snapshot()
	if b1 == nil || b1.hot == nil || b1.live == nil {
		t.Fatalf("expected unified bundle with non-nil hot and live indexes, got %+v", b1)
	}
	if b1.live.baseState != snap1.State {
		t.Fatalf("expected live index baseState to match snap1.State")
	}

	// Snapshot swap installs a fresh unified bundle pointing to snap2.State.
	st.Lock()
	st.S.Entries["wf-swap-v2"] = &entry.Entry{
		ID: "wf-swap-v2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
		TaskType: "incident_debug", TaskHint: "swap v2 probe", WorkflowKind: "action_flow",
		Steps:      []string{"check v2 metrics", "verify swap"},
		ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
		Last: "2026-12-24", Updated: "2026-12-24T12:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	b2 := a.recallIndex.Load()
	snap2 := c.Live.Snapshot()
	if b2 == nil || b2 == b1 || b2.hot == nil || b2.live == nil {
		t.Fatalf("expected new unified bundle after snapshot swap, got b2=%+v b1=%+v", b2, b1)
	}
	if b2.live.baseState != snap2.State {
		t.Fatalf("expected swapped live index baseState to match snap2.State")
	}

	// M8b: out-of-order lower snapSeq must not overwrite a newer stored snapSeq,
	// even if deltaGen and buildGen are larger.
	hotNew := memsrc.BuildRecallIndex(nil, memsrc.RecallIndexOptions{IncludesSidecars: true})
	liveNew := buildRecallLiveIndexCtx(context.Background(), snap2.State, nil, nil, 10, 0, 1)
	if !a.storeRecallIndex(hotNew, liveNew, 10, 0, 1) {
		t.Fatal("expected snapSeq=10 bundle to install")
	}
	bSeq10 := a.recallIndex.Load()
	if bSeq10 == nil || bSeq10.hot != hotNew || bSeq10.live != liveNew {
		t.Fatal("expected stored bundle to match snapSeq=10")
	}

	hotStale := memsrc.BuildRecallIndex(nil, memsrc.RecallIndexOptions{IncludesSidecars: true})
	liveStale := buildRecallLiveIndexCtx(context.Background(), snap1.State, nil, nil, 9, 99, 99)
	if a.storeRecallIndex(hotStale, liveStale, 9, 99, 99) {
		t.Fatal("expected out-of-order lower snapSeq=9 bundle to be rejected")
	}
	if a.recallIndex.Load() != bSeq10 {
		t.Fatal("out-of-order lower snapSeq overwrote newer recall index bundle")
	}
}

// TestMemoryRecallAsyncWarmup_PostBuildReclaimRunsOnce verifies without wall-clock
// assertions that completing a background recall index build invokes reclaim
// exactly once (after the bundle is already installed so queries are unblocked),
// subsequent memory.recall queries never trigger reclaim, and canceled builds
// do not trigger reclaim.
func TestMemoryRecallAsyncWarmup_PostBuildReclaimRunsOnce(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var mu sync.Mutex
	var phases []string
	var bundleReadyAtReclaim bool
	a.recallBuildReclaimFn = func(phase string) bool {
		mu.Lock()
		phases = append(phases, phase)
		b := a.recallIndex.Load()
		bundleReadyAtReclaim = b != nil && b.hot != nil && b.live != nil
		mu.Unlock()
		return true
	}

	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()

	mu.Lock()
	gotCount := len(phases)
	gotPhases := append([]string(nil), phases...)
	ready := bundleReadyAtReclaim
	mu.Unlock()
	if gotCount != 1 || gotPhases[0] != "recall_index_build" {
		t.Fatalf("expected exactly 1 recall_index_build reclaim after build, got %v", gotPhases)
	}
	if !ready {
		t.Fatal("expected recall index bundle to be installed before post-build reclaim runs")
	}

	// Multiple warm queries must never trigger reclaim.
	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "reclaim-query-check",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	for i := 0; i < 5; i++ {
		if _, err := a.memory(context.Background(), "recall", raw); err != nil {
			t.Fatalf("warm query %d failed: %v", i, err)
		}
	}
	mu.Lock()
	afterQueries := len(phases)
	mu.Unlock()
	if afterQueries != 1 {
		t.Fatalf("warm queries must not trigger post-build reclaim: got %d calls, want 1", afterQueries)
	}

	// A canceled build must not trigger reclaim.
	a2 := newApp()
	t.Cleanup(a2.Close)
	a2.dataDir = dir
	a2.c = c
	var canceledReclaims atomic.Int32
	a2.recallBuildReclaimFn = func(string) bool {
		canceledReclaims.Add(1)
		return true
	}
	started := make(chan struct{})
	a2.onRecallIndexBuildStartCtx = func(ctx context.Context) {
		close(started)
		<-ctx.Done()
	}
	a2.scheduleRecallIndexBuild()
	<-started
	a2.Close()
	if got := canceledReclaims.Load(); got != 0 {
		t.Fatalf("canceled recall index build must not trigger reclaim, got %d", got)
	}
}

// TestMemoryRecallAsyncWarmup_ColdNotReadySkipsDerivedAndQuarantine verifies
// without wall-clock assertions that a cold memory.recall returning not_ready
// does not trigger a build, execute recallDerivedFor, or load exit quarantine state.
func TestMemoryRecallAsyncWarmup_ColdNotReadySkipsDerivedAndQuarantine(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		builds.Add(1)
	}
	var derivedStores atomic.Int32
	a.onBeforeStoreRecallDerived = func() {
		derivedStores.Add(1)
	}

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "cold-skip-derived",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	_, err := a.memory(context.Background(), "recall", raw)
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "not_ready" {
		t.Fatalf("expected ext.Error{Code: not_ready}, got %v", err)
	}

	a.waitRecallIndexBuild()
	if got := builds.Load(); got != 0 {
		t.Fatalf("cold not_ready path must not trigger recall index build (builds=%d)", got)
	}
	if got := derivedStores.Load(); got != 0 {
		t.Fatalf("cold not_ready path must not trigger recallDerivedFor (store calls=%d)", got)
	}
	if a.recallDerived.Load() != nil {
		t.Fatal("cold not_ready path must leave recallDerived nil")
	}
	a.exitQuarantineMu.Lock()
	qLoader := a.exitQuarantine
	a.exitQuarantineMu.Unlock()
	if qLoader != nil {
		t.Fatal("cold not_ready path must not initialize or read exitQuarantine")
	}

	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()

	if _, err := a.memory(context.Background(), "recall", raw); err != nil {
		t.Fatalf("expected warm memory.recall to succeed after build, got %v", err)
	}
}

// TestMemoryRecallAsyncWarmup_WarmPoolCompletesBeforeRecallBuildOnStartupAndPublish
// verifies without wall-clock assertions (catching M9 and M12) that:
//  1. Default app.init immediately kicks the publish worker on the standard path
//     (leaving pubTimer nil instead of waiting for publishRefreshDebounceDefault).
//  2. Both startup and subsequent real c.Publish() run warmMemoryPoolForSnapshot
//     to completion strictly before launching the recall index builder.
func TestMemoryRecallAsyncWarmup_WarmPoolCompletesBeforeRecallBuildOnStartupAndPublish(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"wf-order-1": {
			ID: "wf-order-1", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: "warm order probe", WorkflowKind: "action_flow",
			Steps:      []string{"check pool warm", "verify recall build order"},
			ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.source = &kbsrc.Fixture{}
	a.readOnly = true // isolate startup + publish orchestration without background schedulers

	var eventsMu sync.Mutex
	var events []string
	var recallRunningAtWarmDone atomic.Bool
	var buildStarts atomic.Int32
	a.onWarmMemoryPoolDone = func() {
		a.recallBuildMu.Lock()
		running := a.recallBuildRunning
		a.recallBuildMu.Unlock()
		if running {
			recallRunningAtWarmDone.Store(true)
		}
		eventsMu.Lock()
		events = append(events, "warm_done")
		eventsMu.Unlock()
	}
	a.onRecallIndexBuildStart = func() {
		buildStarts.Add(1)
		eventsMu.Lock()
		events = append(events, "recall_build_start")
		eventsMu.Unlock()
	}

	// Default pubDebounce (0 -> publishRefreshDebounceDefault) tests the real
	// production startup path.
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("app.init: %v", err)
	}

	// M9: startup must immediately kick the publish worker instead of leaving
	// pubTimer armed for publishRefreshDebounceDefault.
	a.pubMu.Lock()
	timerArmed := a.pubTimer != nil
	a.pubMu.Unlock()
	if timerArmed {
		t.Fatal("expected startup app.init to kick publish worker immediately (pubTimer must be nil)")
	}

	a.DrainPublish()
	a.waitRecallIndexBuild()

	eventsMu.Lock()
	startupEvents := append([]string(nil), events...)
	eventsMu.Unlock()
	if recallRunningAtWarmDone.Load() {
		t.Fatalf("recall builder was already running before warmMemoryPoolForSnapshot returned (events=%v)", startupEvents)
	}
	if len(startupEvents) != 2 || startupEvents[0] != "warm_done" || startupEvents[1] != "recall_build_start" {
		t.Fatalf("startup event order = %v, want [warm_done recall_build_start]", startupEvents)
	}

	// Regular publish path must preserve the exact same warm_done -> recall_build_start ordering.
	a.pubMu.Lock()
	a.pubDebounce = -1
	a.pubMu.Unlock()
	a.c.St.Lock()
	a.c.St.S.Entries["wf-order-2"] = &entry.Entry{
		ID: "wf-order-2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
		TaskType: "incident_debug", TaskHint: "publish order probe", WorkflowKind: "action_flow",
		Steps:      []string{"verify publish warm", "verify recall rebuild"},
		ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
		Last: "2026-12-24", Updated: "2026-12-24T10:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	a.c.Publish()
	a.c.St.Unlock()

	a.DrainPublish()
	a.waitRecallIndexBuild()

	eventsMu.Lock()
	allEvents := append([]string(nil), events...)
	eventsMu.Unlock()
	if recallRunningAtWarmDone.Load() {
		t.Fatalf("recall builder was already running before warmMemoryPoolForSnapshot returned on publish (events=%v)", allEvents)
	}
	want := []string{"warm_done", "recall_build_start", "warm_done", "recall_build_start"}
	if len(allEvents) != len(want) {
		t.Fatalf("event sequence = %v, want %v", allEvents, want)
	}
	for i := range want {
		if allEvents[i] != want[i] {
			t.Fatalf("event[%d] = %q, want %q (full=%v)", i, allEvents[i], want[i], allEvents)
		}
	}
	if got := buildStarts.Load(); got != 2 {
		t.Fatalf("expected 2 recall index builds (startup + publish), got %d", got)
	}
}

// TestMemoryRecallAsyncWarmup_OverLimitBuildFailsOnceAndPreservesPreviousBundle
// verifies (catching R2 Bug 2) that:
//  1. When live index construction exceeds the ceiling on Publish, the builder
//     runs only once (no fallback double-build), skips post-build reclaim, and
//     preserves the previously installed bundle.
//  2. In a cold over-limit state, 3 consecutive memory.recall queries trigger
//     zero additional builds (only the 1 startup build), and a later publish
//     after limits recover builds normally.
func TestMemoryRecallAsyncWarmup_OverLimitBuildFailsOnceAndPreservesPreviousBundle(t *testing.T) {
	t.Run("publish_over_limit_builds_once_and_preserves_old_bundle", func(t *testing.T) {
		dir := t.TempDir()
		st, c := seedRecallState(t, dir)
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		a.c = c
		a.pubDebounce = -1
		c.OnPublish = a.onPublish

		var reclaims atomic.Int32
		a.recallBuildReclaimFn = func(string) bool {
			reclaims.Add(1)
			return true
		}

		// Install initial healthy bundle b1.
		a.scheduleRecallIndexBuild()
		a.waitRecallIndexBuild()
		b1 := a.recallIndex.Load()
		if b1 == nil || b1.hot == nil || b1.live == nil {
			t.Fatal("expected initial healthy recall index bundle")
		}
		reclaims.Store(0)

		var builds atomic.Int32
		a.onRecallIndexBuildStart = func() {
			builds.Add(1)
		}

		// Force live index build to fail with errInvIndexLimitExceeded.
		prevLimit := invMaxDocsLimit
		invMaxDocsLimit = 1
		t.Cleanup(func() { invMaxDocsLimit = prevLimit })

		st.Lock()
		st.S.Entries["wf-overlimit-v2"] = &entry.Entry{
			ID: "wf-overlimit-v2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: "overlimit check", WorkflowKind: "action_flow",
			Steps:      []string{"exceed ceiling"},
			ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T12:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
		c.Publish()
		st.Unlock()

		a.DrainPublish()
		a.waitRecallIndexBuild()

		if got := builds.Load(); got != 1 {
			t.Fatalf("over-limit publish must run exactly 1 build (no fallback double-build), got %d", got)
		}
		if a.recallIndex.Load() != b1 {
			t.Fatal("over-limit build failure must preserve previous recall index bundle")
		}
		if got := reclaims.Load(); got != 0 {
			t.Fatalf("failed build must not trigger post-build reclaim, got %d", got)
		}

		// Queries continue serving from b1 without triggering another build.
		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID,
			SessionID:    "overlimit-warm-query",
			Trigger:      memsrc.RecallTriggerTurnOpen,
			Domain:       "work",
			TaskType:     "incident_debug",
			Query:        "production incident debug",
		})
		if _, err := a.memory(context.Background(), "recall", raw); err != nil {
			t.Fatalf("warm query after over-limit failure failed: %v", err)
		}
		if got := builds.Load(); got != 1 {
			t.Fatalf("query after over-limit failure must not trigger rebuild, got %d", got)
		}
	})

	t.Run("cold_over_limit_three_queries_do_not_rebuild_and_next_publish_retries", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Replace(&store.State{Entries: map[string]*entry.Entry{
			"wf-cold-lim-1": {
				ID: "wf-cold-lim-1", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "cold limit one", WorkflowKind: "action_flow",
				Steps:      []string{"step a"},
				ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"wf-cold-lim-2": {
				ID: "wf-cold-lim-2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
				TaskType: "incident_debug", TaskHint: "cold limit two", WorkflowKind: "action_flow",
				Steps:      []string{"step b"},
				ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		}})
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		prevLimit := invMaxDocsLimit
		invMaxDocsLimit = 1
		t.Cleanup(func() { invMaxDocsLimit = prevLimit })

		a := newApp()
		t.Cleanup(a.Close)
		a.source = &kbsrc.Fixture{}
		a.readOnly = true
		var builds atomic.Int32
		a.onRecallIndexBuildStart = func() {
			builds.Add(1)
		}

		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol:  ext.Protocol,
				Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
				Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
				Config:    json.RawMessage(`{"pause_background":true}`),
			},
		}
		if _, err := a.init(context.Background(), in, nil); err != nil {
			t.Fatalf("app.init: %v", err)
		}
		a.DrainPublish()
		a.waitRecallIndexBuild()

		if got := builds.Load(); got != 1 {
			t.Fatalf("cold over-limit startup must attempt exactly 1 build, got %d", got)
		}
		if a.recallIndex.Load() != nil {
			t.Fatal("expected nil recallIndex after cold over-limit failure")
		}

		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID,
			SessionID:    "cold-overlimit-query",
			Trigger:      memsrc.RecallTriggerTurnOpen,
			Domain:       "work",
			TaskType:     "incident_debug",
			Query:        "cold limit one",
		})
		for i := 0; i < 3; i++ {
			_, err := a.memory(context.Background(), "recall", raw)
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "not_ready" {
				t.Fatalf("cold over-limit query %d: got err=%v, want not_ready", i, err)
			}
		}
		a.waitRecallIndexBuild()
		if got := builds.Load(); got != 1 {
			t.Fatalf("3 cold over-limit queries must not trigger rebuilds, got %d total builds", got)
		}

		// Restoring the ceiling and publishing retries automatically and succeeds.
		invMaxDocsLimit = prevLimit
		a.pubMu.Lock()
		a.pubDebounce = -1
		a.pubMu.Unlock()
		a.c.St.Lock()
		a.c.Publish()
		a.c.St.Unlock()
		a.DrainPublish()
		a.waitRecallIndexBuild()

		if got := builds.Load(); got != 2 {
			t.Fatalf("next publish after ceiling recovery should retry once: got %d builds, want 2", got)
		}
		if b := a.recallIndex.Load(); b == nil || b.hot == nil || b.live == nil {
			t.Fatal("expected recallIndex bundle to install on next publish")
		}
	})
}

// TestMemoryRecallAsyncWarmup_BlockedReclaimHoldsWaitAndCloseAndCoalescesTrigger
// verifies without wall-clock assertions (catching R2 Bug 1 and M11) that:
//  1. While reclaimAfterRecallIndexBuild is blocked, recallBuildRunning and
//     recallBuildDone remain active so waitRecallIndexBuild does not return early,
//     and a new publish trigger during reclaim coalesces into the same builder
//     rather than spawning a concurrent second builder.
//  2. Close() does not return while reclaimAfterRecallIndexBuild is in flight.
func TestMemoryRecallAsyncWarmup_BlockedReclaimHoldsWaitAndCloseAndCoalescesTrigger(t *testing.T) {
	t.Run("wait_blocks_on_reclaim_and_coalesces_trigger", func(t *testing.T) {
		dir := t.TempDir()
		st, c := seedRecallState(t, dir)
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		a.c = c

		var builds atomic.Int32
		var activeBuilds atomic.Int32
		var maxConcurrent atomic.Int32
		a.onRecallIndexBuildStart = func() {
			builds.Add(1)
			cur := activeBuilds.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			activeBuilds.Add(-1)
		}

		reclaim1Entered := make(chan struct{})
		releaseReclaim1 := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseReclaim1) }) }
		t.Cleanup(release)

		var reclaimCalls atomic.Int32
		a.recallBuildReclaimFn = func(string) bool {
			if reclaimCalls.Add(1) == 1 {
				close(reclaim1Entered)
				<-releaseReclaim1
			}
			return true
		}

		a.scheduleRecallIndexBuild()
		select {
		case <-reclaim1Entered:
		case <-time.After(3 * time.Second):
			t.Fatal("expected post-build reclaim to start (guards M11)")
		}

		// While blocked in reclaim, running/done must still be active so waiters
		// block and new triggers coalesce into the same builder goroutine.
		a.recallBuildMu.Lock()
		runningDuringReclaim := a.recallBuildRunning
		doneDuringReclaim := a.recallBuildDone
		a.recallBuildMu.Unlock()
		if !runningDuringReclaim || doneDuringReclaim == nil {
			t.Fatalf("builder cleared state before reclaim finished: running=%v doneNil=%v", runningDuringReclaim, doneDuringReclaim == nil)
		}

		waitDone := make(chan struct{})
		go func() {
			a.waitRecallIndexBuild()
			close(waitDone)
		}()

		select {
		case <-waitDone:
			t.Fatal("waitRecallIndexBuild returned before reclaim completed")
		default:
		}

		// Publish a new version while reclaim is blocked; it must coalesce into
		// recallBuildPending instead of starting a second concurrent builder.
		st.Lock()
		st.S.Entries["wf-during-reclaim-v2"] = &entry.Entry{
			ID: "wf-during-reclaim-v2", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: "coalesce during reclaim", WorkflowKind: "action_flow",
			Steps:      []string{"check coalescing", "verify follow-up install"},
			ActiveDays: []string{"2026-12-10", "2026-12-24"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T12:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
		c.Publish()
		st.Unlock()
		a.scheduleRecallIndexBuild()

		a.recallBuildMu.Lock()
		pendingDuringReclaim := a.recallBuildPending
		a.recallBuildMu.Unlock()
		if !pendingDuringReclaim {
			t.Fatal("trigger during reclaim must set recallBuildPending on the active builder")
		}
		if got := builds.Load(); got != 1 {
			t.Fatalf("trigger during reclaim spawned a concurrent second builder: builds=%d, want 1", got)
		}

		release()
		select {
		case <-waitDone:
		case <-time.After(3 * time.Second):
			t.Fatal("waitRecallIndexBuild did not return after reclaim and follow-up build finished")
		}

		if got := builds.Load(); got != 2 {
			t.Fatalf("expected follow-up build after reclaim saw pending work, got builds=%d want 2", got)
		}
		if got := maxConcurrent.Load(); got != 1 {
			t.Fatalf("expected max 1 concurrent builder, got %d", got)
		}
		if got := reclaimCalls.Load(); got != 2 {
			t.Fatalf("expected 2 reclaim calls (after build 1 and build 2), got %d", got)
		}
		var found bool
		for _, it := range a.recallIndex.Load().ItemsView() {
			if it.ID == "wf-during-reclaim-v2" {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("coalesced follow-up build after reclaim did not install wf-during-reclaim-v2")
		}
	})

	t.Run("close_waits_for_blocked_reclaim", func(t *testing.T) {
		dir := t.TempDir()
		_, c := seedRecallState(t, dir)
		a := newApp()
		a.dataDir = dir
		a.c = c
		a.shutdownWait = 3 * time.Second

		reclaimEntered := make(chan struct{})
		releaseReclaim := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseReclaim) }) }
		t.Cleanup(release)

		var reclaimFinished atomic.Bool
		a.recallBuildReclaimFn = func(string) bool {
			close(reclaimEntered)
			<-releaseReclaim
			reclaimFinished.Store(true)
			return true
		}

		a.scheduleRecallIndexBuild()
		select {
		case <-reclaimEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("expected post-build reclaim to start")
		}

		closeDone := make(chan struct{})
		go func() {
			a.Close()
			close(closeDone)
		}()

		// Wait deterministically until Close has marked recallBuildClosed and is
		// waiting on waitRecallIndexBuild, then assert Close has not returned.
		deadline := time.Now().Add(3 * time.Second)
		for {
			a.recallBuildMu.Lock()
			closedFlag := a.recallBuildClosed
			doneCh := a.recallBuildDone
			a.recallBuildMu.Unlock()
			if closedFlag {
				if doneCh == nil {
					t.Fatal("recallBuildDone was nil while reclaim was still blocked")
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for Close() to set recallBuildClosed")
			}
			time.Sleep(time.Millisecond)
		}

		select {
		case <-closeDone:
			t.Fatal("Close() returned before blocked reclaim finished")
		default:
		}
		if reclaimFinished.Load() {
			t.Fatal("reclaim finished before releaseReclaim was closed")
		}

		release()
		select {
		case <-closeDone:
		case <-time.After(3 * time.Second):
			t.Fatal("Close() did not return after reclaim was released")
		}
		if !reclaimFinished.Load() {
			t.Fatal("Close() returned before reclaimFinished became true")
		}
	})
}

// TestMemoryRecallAsyncWarmup_StartupWithNoPendingPublishStillBuildsIndex
// verifies that kickStartupPublishWorker triggers one recall index build even
// when nothing is pending to publish (pubDirty == false, pubRunning == false).
func TestMemoryRecallAsyncWarmup_StartupWithNoPendingPublishStillBuildsIndex(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var pubWorkerStarts atomic.Int32
	a.onPublishWorkerStart = func() {
		pubWorkerStarts.Add(1)
	}
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		builds.Add(1)
	}

	// Ensure nothing is pending to publish and no recall index exists yet.
	a.pubMu.Lock()
	if a.pubDirty || a.pubRunning || a.pubTimer != nil {
		a.pubMu.Unlock()
		t.Fatal("expected clean publish state before kickStartupPublishWorker")
	}
	a.pubMu.Unlock()
	if a.recallIndex.Load() != nil {
		t.Fatal("expected nil recallIndex before startup kick")
	}

	a.kickStartupPublishWorker()
	a.waitRecallIndexBuild()

	if got := pubWorkerStarts.Load(); got != 0 {
		t.Fatalf("expected 0 publish worker runs when nothing pending, got %d", got)
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("expected startup with no pending publish to trigger 1 recall index build, got %d", got)
	}
	if b := a.recallIndex.Load(); b == nil || b.hot == nil || b.live == nil || !b.IncludesSidecars() {
		t.Fatalf("expected complete recall index bundle after startup kick, got %+v", b)
	}
}

// countdownCancelCtx is a deterministic test context that remains live on entry
// and cancels on the Nth Err() check (or never cancels when cancelAt <= 0),
// proving that in-loop batch cancellation checks actually execute and abort.
type countdownCancelCtx struct {
	context.Context
	cancelAt int32
	calls    atomic.Int32
}

func newCountdownCancelCtx(cancelAt int32) *countdownCancelCtx {
	return &countdownCancelCtx{
		Context:  context.Background(),
		cancelAt: cancelAt,
	}
}

func (c *countdownCancelCtx) Err() error {
	n := c.calls.Add(1)
	if c.cancelAt > 0 && n >= c.cancelAt {
		return context.Canceled
	}
	return nil
}
