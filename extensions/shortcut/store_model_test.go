package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type refReceipt struct {
	key       string
	legacyKey string
	status    string // "pending" or "done"
	text      string
	execCount int
}

type modelStats struct {
	doneWrites            int
	doneReplays           int
	legacyReplays         int
	pendingBlocks         int
	keyMismatches         int
	preflightFailures     int
	preReserveCancels     int
	fnFailures            int
	reserveWriteFailures  int
	completeWriteFailures int
	reloads               int
	capacityRejects       int
	memDiskChecks         int
}

func assertStoreMatchesDiskAndModel(t *testing.T, dir string, store *writeStore, ref map[string]refReceipt, stats *modelStats) {
	t.Helper()
	stats.memDiskChecks++

	store.mu.Lock()
	memCopy := make(map[string]writeReceipt, len(store.entries))
	for id, rec := range store.entries {
		memCopy[id] = rec
	}
	store.mu.Unlock()

	if len(memCopy) > maxReceiptEntries {
		t.Fatalf("in-memory entries = %d exceeds %d", len(memCopy), maxReceiptEntries)
	}
	if len(memCopy) != len(ref) {
		t.Fatalf("in-memory entries count = %d, ref count = %d", len(memCopy), len(ref))
	}
	for id, want := range ref {
		got, ok := memCopy[id]
		if !ok {
			t.Fatalf("missing entry %q in memory", id)
		}
		if got.Status != want.status || got.Text != want.text || !got.matches(want.key, want.legacyKey) {
			t.Fatalf("memory entry %q = %+v, ref = %+v", id, got, want)
		}
	}

	assertNoAtomicTempFiles(t, dir)

	data, err := os.ReadFile(store.path)
	if errors.Is(err, os.ErrNotExist) {
		if len(memCopy) != 0 {
			t.Fatalf("disk file missing while memory has %d entries", len(memCopy))
		}
		return
	}
	if err != nil {
		t.Fatalf("read disk store: %v", err)
	}
	if len(data) > maxReceiptStoreBytes {
		t.Fatalf("disk store size = %d exceeds %d", len(data), maxReceiptStoreBytes)
	}
	var disk map[string]writeReceipt
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatalf("disk store invalid JSON: %v", err)
	}
	if len(disk) != len(memCopy) {
		t.Fatalf("disk entries = %d, memory entries = %d", len(disk), len(memCopy))
	}
	for id, memRec := range memCopy {
		diskRec, ok := disk[id]
		if !ok {
			t.Fatalf("entry %q present in memory but absent on disk", id)
		}
		if diskRec.Key != memRec.Key || diskRec.Status != memRec.Status || diskRec.Text != memRec.Text {
			t.Fatalf("disk/memory divergence for %q: disk=%+v mem=%+v", id, diskRec, memRec)
		}
	}
}

// TestWriteStoreModelProperties is a bounded seeded property test exercising
// the two-phase write-receipt lock protocol, legacy key compatibility, fault
// rollbacks, restarts, and capacity limits against an explicit reference model.
func TestWriteStoreModelProperties(t *testing.T) {
	canChmod := os.Geteuid() != 0
	var stats modelStats
	const numSeeds = 16
	const stepsPerSeed = 90
	const idPoolSize = 18

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("seed-%d", seed))
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d openWriteStore: %v", seed, err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		ref := make(map[string]refReceipt)
		execCounts := make(map[string]int)

		// Seed one legacy plaintext receipt on disk before starting the trace to
		// verify rolling-upgrade compatibility on replay and conflict checks.
		legacyID := fmt.Sprintf("legacy-%d", seed)
		legacyArgs := updateArgs{StoryID: 42, WorkflowStateID: 11}
		legacyHashed, legacyPlain, err := receiptKeys("shortcut_update_story_state", legacyArgs)
		if err != nil {
			t.Fatal(err)
		}
		legacyFile := map[string]writeReceipt{
			legacyID: {Key: legacyPlain, Status: "done", Text: "Moved Shortcut story #42 to state 11"},
		}
		rawLegacy, err := json.Marshal(legacyFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.path, rawLegacy, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err = openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d reload legacy store: %v", seed, err)
		}
		ref[legacyID] = refReceipt{
			key:       legacyHashed,
			legacyKey: legacyPlain,
			status:    "done",
			text:      "Moved Shortcut story #42 to state 11",
			execCount: 1,
		}
		execCounts[legacyID] = 1
		assertStoreMatchesDiskAndModel(t, dir, store, ref, &stats)

		for step := range stepsPerSeed {
			op := rng.IntN(100)
			if op < 10 {
				// Reload from disk.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d reload failed: %v", seed, step, err)
				}
				store = reloaded
				stats.reloads++
				assertStoreMatchesDiskAndModel(t, dir, store, ref, &stats)
				continue
			}

			var id, key, legacyKey string
			if op < 18 {
				id = legacyID
				if rng.IntN(3) == 0 {
					key, legacyKey, _ = receiptKeys("shortcut_update_story_state", updateArgs{StoryID: 42, WorkflowStateID: 12})
				} else {
					key, legacyKey = legacyHashed, legacyPlain
				}
			} else {
				slot := rng.IntN(idPoolSize)
				id = fmt.Sprintf("req-%02d", slot)
				variant := 0
				if existing, ok := ref[id]; ok {
					if rng.IntN(3) == 0 {
						variant = 1 // force key mismatch
					} else {
						key, legacyKey = existing.key, existing.legacyKey
					}
				}
				if key == "" {
					args := createArgs{
						Name:            fmt.Sprintf("Story %d-%d", slot, variant),
						Description:     strings.Repeat("x", 32*(variant+1)),
						WorkflowStateID: int64(10 + variant),
					}
					key, legacyKey, err = receiptKeys("shortcut_create_story", args)
					if err != nil {
						t.Fatal(err)
					}
				}
			}

			existing, exists := ref[id]
			mode := rng.IntN(100)
			preflightCalls := 0
			fnCalls := 0

			ctx, cancel := context.WithCancel(t.Context())
			var preflightErr error
			var fnErr error
			failReserveWrite := false
			failCompleteWrite := false
			cancelPreReserve := false

			if !exists {
				switch {
				case mode < 14:
					preflightErr = errors.New("synthetic preflight rejection")
				case mode < 26:
					cancelPreReserve = true
				case mode < 42:
					fnErr = errors.New("synthetic remote write error")
				case canChmod && mode < 54:
					failReserveWrite = true
				case canChmod && mode < 66:
					failCompleteWrite = true
				}
			}

			if failReserveWrite {
				if err := os.Chmod(dir, 0o555); err != nil {
					t.Fatal(err)
				}
			}

			wantText := fmt.Sprintf("Created #%d-%d", seed, step)
			gotText, replayed, commitErr := store.commitWithKeys(ctx, id, key, legacyKey, func() error {
				preflightCalls++
				if cancelPreReserve {
					cancel()
					return nil
				}
				return preflightErr
			}, func() (string, error) {
				fnCalls++
				execCounts[id]++
				if failCompleteWrite {
					if err := os.Chmod(dir, 0o555); err != nil {
						return "", err
					}
				}
				if fnErr != nil {
					return "", fnErr
				}
				return wantText, nil
			})
			cancel()
			if failReserveWrite || failCompleteWrite {
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			if execCounts[id] > 1 {
				t.Fatalf("seed %d step %d: id %q executed %d times (>1)", seed, step, id, execCounts[id])
			}

			switch {
			case exists && !((existing.key == key) || (existing.legacyKey != "" && existing.legacyKey == legacyKey)):
				if commitErr == nil || !strings.Contains(commitErr.Error(), "different Shortcut parameters") {
					t.Fatalf("seed %d step %d mismatch: got err=%v", seed, step, commitErr)
				}
				if preflightCalls != 0 || fnCalls != 0 {
					t.Fatalf("seed %d step %d mismatch invoked preflight=%d fn=%d, want 0", seed, step, preflightCalls, fnCalls)
				}
				stats.keyMismatches++

			case exists && existing.status == "done":
				if commitErr != nil || !replayed || gotText != existing.text {
					t.Fatalf("seed %d step %d done replay: text=%q replayed=%v err=%v, want %q", seed, step, gotText, replayed, commitErr, existing.text)
				}
				if preflightCalls != 0 || fnCalls != 0 {
					t.Fatalf("seed %d step %d done replay invoked preflight=%d fn=%d, want 0", seed, step, preflightCalls, fnCalls)
				}
				stats.doneReplays++
				if id == legacyID {
					stats.legacyReplays++
				}

			case exists && existing.status == "pending":
				if commitErr == nil || !strings.Contains(commitErr.Error(), "unknown outcome") {
					t.Fatalf("seed %d step %d pending block: got err=%v", seed, step, commitErr)
				}
				if preflightCalls != 0 || fnCalls != 0 {
					t.Fatalf("seed %d step %d pending block invoked preflight=%d fn=%d, want 0", seed, step, preflightCalls, fnCalls)
				}
				stats.pendingBlocks++

			case preflightErr != nil:
				if !errors.Is(commitErr, preflightErr) || fnCalls != 0 {
					t.Fatalf("seed %d step %d preflight fail: err=%v fnCalls=%d", seed, step, commitErr, fnCalls)
				}
				stats.preflightFailures++

			case cancelPreReserve:
				if !errors.Is(commitErr, context.Canceled) || fnCalls != 0 {
					t.Fatalf("seed %d step %d pre-reserve cancel: err=%v fnCalls=%d", seed, step, commitErr, fnCalls)
				}
				stats.preReserveCancels++

			case failReserveWrite:
				if commitErr == nil || fnCalls != 0 {
					t.Fatalf("seed %d step %d reserve write fail: err=%v fnCalls=%d", seed, step, commitErr, fnCalls)
				}
				stats.reserveWriteFailures++

			case fnErr != nil:
				if commitErr == nil || !strings.Contains(commitErr.Error(), "unknown") || fnCalls != 1 {
					t.Fatalf("seed %d step %d fn fail: err=%v fnCalls=%d", seed, step, commitErr, fnCalls)
				}
				ref[id] = refReceipt{key: key, legacyKey: legacyKey, status: "pending", execCount: 1}
				stats.fnFailures++

			case failCompleteWrite:
				if commitErr == nil || !strings.Contains(commitErr.Error(), "may have completed") || fnCalls != 1 {
					t.Fatalf("seed %d step %d complete write fail: err=%v fnCalls=%d", seed, step, commitErr, fnCalls)
				}
				// Rollback invariant: memory reverted to persisted "pending".
				ref[id] = refReceipt{key: key, legacyKey: legacyKey, status: "pending", execCount: 1}
				stats.completeWriteFailures++

			default:
				if commitErr != nil || replayed || gotText != wantText || fnCalls != 1 {
					t.Fatalf("seed %d step %d happy write: text=%q replayed=%v err=%v fnCalls=%d", seed, step, gotText, replayed, commitErr, fnCalls)
				}
				ref[id] = refReceipt{key: key, legacyKey: legacyKey, status: "done", text: wantText, execCount: 1}
				stats.doneWrites++
			}

			assertStoreMatchesDiskAndModel(t, dir, store, ref, &stats)
		}
	}

	// Capacity boundary verification (fill to maxReceiptEntries = 256).
	capDir := filepath.Join(t.TempDir(), "capacity")
	capStore, err := openWriteStore(capDir)
	if err != nil {
		t.Fatal(err)
	}
	capRef := make(map[string]refReceipt, maxReceiptEntries)
	for i := range maxReceiptEntries {
		id := fmt.Sprintf("cap-%03d", i)
		key, legacyKey, err := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: int64(i + 1), WorkflowStateID: 11})
		if err != nil {
			t.Fatal(err)
		}
		text := fmt.Sprintf("Moved #%d", i+1)
		got, replayed, err := capStore.commitWithKeys(t.Context(), id, key, legacyKey, nil, func() (string, error) {
			return text, nil
		})
		if err != nil || replayed || got != text {
			t.Fatalf("capacity fill %d: got=%q replayed=%v err=%v", i, got, replayed, err)
		}
		capRef[id] = refReceipt{key: key, legacyKey: legacyKey, status: "done", text: text, execCount: 1}
	}
	assertStoreMatchesDiskAndModel(t, capDir, capStore, capRef, &stats)

	// 257th new ID must be rejected before preflight or execution.
	extraPreflight, extraFn := 0, 0
	extraKey, extraLegacy, _ := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: 999, WorkflowStateID: 11})
	if _, _, err := capStore.commitWithKeys(t.Context(), "cap-overflow", extraKey, extraLegacy, func() error {
		extraPreflight++
		return nil
	}, func() (string, error) {
		extraFn++
		return "bad", nil
	}); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("expected full error at capacity, got %v", err)
	}
	if extraPreflight != 0 || extraFn != 0 {
		t.Fatalf("capacity overflow ran preflight=%d fn=%d, want 0", extraPreflight, extraFn)
	}
	stats.capacityRejects++

	// Replaying an existing entry when full must still succeed.
	firstRef := capRef["cap-000"]
	if got, replayed, err := capStore.commitWithKeys(t.Context(), "cap-000", firstRef.key, firstRef.legacyKey, nil, func() (string, error) {
		t.Fatal("replay at capacity must not re-run fn")
		return "", nil
	}); err != nil || !replayed || got != firstRef.text {
		t.Fatalf("replay at capacity failed: got=%q replayed=%v err=%v", got, replayed, err)
	}
	assertStoreMatchesDiskAndModel(t, capDir, capStore, capRef, &stats)

	// Anti-vacuity assertions: prove every protocol branch and fault path fired.
	checks := []struct {
		name  string
		count int
	}{
		{"doneWrites", stats.doneWrites},
		{"doneReplays", stats.doneReplays},
		{"legacyReplays", stats.legacyReplays},
		{"pendingBlocks", stats.pendingBlocks},
		{"keyMismatches", stats.keyMismatches},
		{"preflightFailures", stats.preflightFailures},
		{"preReserveCancels", stats.preReserveCancels},
		{"fnFailures", stats.fnFailures},
		{"reloads", stats.reloads},
		{"capacityRejects", stats.capacityRejects},
		{"memDiskChecks", stats.memDiskChecks},
	}
	if canChmod {
		checks = append(checks,
			struct {
				name  string
				count int
			}{"reserveWriteFailures", stats.reserveWriteFailures},
			struct {
				name  string
				count int
			}{"completeWriteFailures", stats.completeWriteFailures},
		)
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s count == 0", c.name)
		}
	}
}

// TestWriteStoreConcurrentRaceModelProperties exercises seeded concurrent
// same-ID TOCTOU races, non-blocking distinct-ID overlap, and concurrent
// app.init/render/tool/status operations under the Go race detector without
// fixed sleeps.
func TestWriteStoreConcurrentRaceModelProperties(t *testing.T) {
	var sameIDContests int
	var sameIDBlockedLosers atomic.Int64
	var sameIDReplayedLosers atomic.Int64
	var sameIDMismatchLosers atomic.Int64
	var parallelDistinctOverlaps atomic.Int64
	var concurrentInitOps atomic.Int64

	const numSeeds = 8
	for seed := uint64(101); seed < 101+numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("race-%d", seed))
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		// Phase 1: Same-ID TOCTOU barrier contest across 6 goroutines.
		for round := range 4 {
			sameIDContests++
			id := fmt.Sprintf("contest-%d-%d", seed, round)
			goodKey, goodLegacy, _ := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: int64(round + 1), WorkflowStateID: 11})
			badKey, badLegacy, _ := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: int64(round + 1), WorkflowStateID: 12})
			failWinner := round%2 == 1

			const contenders = 6
			ready := make(chan struct{}, contenders)
			goGate := make(chan struct{})
			fnEntered := make(chan struct{}, 1)
			fnRelease := make(chan struct{})

			var execCount atomic.Int32
			var wg sync.WaitGroup
			for g := range contenders {
				useBadKey := g == contenders-1
				wg.Add(1)
				go func(bad bool) {
					defer wg.Done()
					k, lk := goodKey, goodLegacy
					if bad {
						k, lk = badKey, badLegacy
					}
					_, replayed, err := store.commitWithKeys(t.Context(), id, k, lk, func() error {
						// Align all goroutines after lookup/preflight to maximize
						// TOCTOU contention inside reserve.
						ready <- struct{}{}
						<-goGate
						return nil
					}, func() (string, error) {
						execCount.Add(1)
						select {
						case fnEntered <- struct{}{}:
						default:
						}
						<-fnRelease
						if failWinner {
							return "", errors.New("winner failed")
						}
						return "winner-ok", nil
					})
					if err != nil {
						if strings.Contains(err.Error(), "different Shortcut parameters") {
							sameIDMismatchLosers.Add(1)
						} else if strings.Contains(err.Error(), "previous Shortcut change has an unknown outcome") {
							sameIDBlockedLosers.Add(1)
						}
					} else if replayed {
						sameIDReplayedLosers.Add(1)
					}
				}(useBadKey)
			}

			for range contenders {
				<-ready
			}
			close(goGate)
			<-fnEntered
			close(fnRelease)
			wg.Wait()

			if got := execCount.Load(); got != 1 {
				t.Fatalf("seed %d round %d: same-ID contest executed fn %d times, want 1", seed, round, got)
			}

			// Follow-up replay after settlement verifies post-contest replay/block.
			text, replayed, err := store.commitWithKeys(t.Context(), id, goodKey, goodLegacy, nil, func() (string, error) {
				t.Fatal("post-contest replay executed fn")
				return "", nil
			})
			if failWinner {
				// Winner failed -> receipt is stuck pending (or if bad-key won, mismatch).
				if err == nil {
					t.Fatalf("seed %d round %d: expected error after failed winner, got %q", seed, round, text)
				}
			} else if err == nil && replayed {
				sameIDReplayedLosers.Add(1)
			}
		}

		// Phase 2: Distinct-ID parallel overlap (proves s.mu is released during fn).
		idA := fmt.Sprintf("par-a-%d", seed)
		idB := fmt.Sprintf("par-b-%d", seed)
		keyA, _, _ := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: 100, WorkflowStateID: 11})
		keyB, _, _ := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: 200, WorkflowStateID: 11})

		aInFn := make(chan struct{})
		bDone := make(chan error, 1)
		aDone := make(chan error, 1)

		go func() {
			_, _, err := store.commitWithKeys(t.Context(), idA, keyA, "", nil, func() (string, error) {
				close(aInFn)
				if err := <-bDone; err != nil {
					return "", err
				}
				return "done-a", nil
			})
			aDone <- err
		}()
		<-aInFn
		go func() {
			_, _, err := store.commitWithKeys(t.Context(), idB, keyB, "", nil, func() (string, error) {
				parallelDistinctOverlaps.Add(1)
				return "done-b", nil
			})
			bDone <- err
		}()
		if err := <-aDone; err != nil {
			t.Fatalf("seed %d distinct parallel write A failed: %v", seed, err)
		}

		// Verify store still reloads cleanly after concurrent writes.
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d reload after concurrent writes failed: %v", seed, err)
		}
		if len(reloaded.entries) < 2 {
			t.Fatalf("seed %d reloaded entries = %d, want >= 2", seed, len(reloaded.entries))
		}

		// Phase 3: Concurrent app.init + render/callTool/status under -race.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/member":
				_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader"})
			case "/search/stories":
				_ = json.NewEncoder(w).Encode(storyPage{Data: []story{sampleStory()}})
			case "/workflows":
				_ = json.NewEncoder(w).Encode(sampleWorkflows())
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		var rwg sync.WaitGroup
		for range 4 {
			choice := rng.IntN(3)
			rwg.Add(1)
			go func(c int) {
				defer rwg.Done()
				switch c {
				case 0:
					_, _ = a.render(t.Context(), enUIRequest())
				case 1:
					_, _ = a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{}`))
				default:
					_ = a.status()
				}
				concurrentInitOps.Add(1)
			}(choice)
		}
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			a.mu.Lock()
			a.client = newClient(srv.URL, testToken)
			a.mu.Unlock()
			concurrentInitOps.Add(1)
		}()
		rwg.Wait()
		srv.Close()
	}

	// Anti-vacuity assertions for concurrent race verification.
	if sameIDContests == 0 {
		t.Fatal("anti-vacuity: sameIDContests == 0")
	}
	if sameIDBlockedLosers.Load() == 0 {
		t.Fatal("anti-vacuity: sameIDBlockedLosers == 0")
	}
	if sameIDReplayedLosers.Load() == 0 {
		t.Fatal("anti-vacuity: sameIDReplayedLosers == 0")
	}
	if sameIDMismatchLosers.Load() == 0 {
		t.Fatal("anti-vacuity: sameIDMismatchLosers == 0")
	}
	if parallelDistinctOverlaps.Load() == 0 {
		t.Fatal("anti-vacuity: parallelDistinctOverlaps == 0")
	}
	if concurrentInitOps.Load() == 0 {
		t.Fatal("anti-vacuity: concurrentInitOps == 0")
	}
}
