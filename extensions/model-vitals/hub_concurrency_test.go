package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type raceTestNodes struct {
	snapA Snapshot
	snapB Snapshot
}

func (n *raceTestNodes) Call(_ context.Context, machine, _ string, _ any, out any) error {
	var src Snapshot
	switch machine {
	case "m-a":
		src = n.snapA
	case "m-b":
		src = n.snapB
	default:
		return errors.New("unknown machine")
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// TestHubConcurrentSyncAndMergedSnapshotNoRace proves that concurrent syncAll (which prunes
// expired rows on existing machine records) and mergedSnapshot never race on shared Row backing arrays.
func TestHubConcurrentSyncAndMergedSnapshotNoRace(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	expiredDate := now.AddDate(0, 0, -(RetentionDays + 5)).Format("2006-01-02")
	today := now.Format("2006-01-02")

	// Machine A holds an expired row followed by active rows so pruneHubState shifts rows.
	makeRowsA := func() []AggRow {
		rows := make([]AggRow, 0, 32)
		rows = append(rows, AggRow{
			Date:     expiredDate,
			Runtime:  RuntimeCodex,
			Model:    "model-old",
			Effort:   "high",
			Counters: Counters{Steps: 1, OutN: 1, Out: 10},
		})
		for i := 0; i < 31; i++ {
			rows = append(rows, AggRow{
				Date:     today,
				Runtime:  RuntimeCodex,
				Model:    "model-active",
				Effort:   "high",
				Counters: Counters{Steps: 1, OutN: 1, Out: 20},
			})
		}
		return rows
	}

	snapA := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       today,
		Zone:        "UTC",
		Days:        RetentionDays,
		Rows:        makeRowsA(),
	}
	snapB := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       today,
		Zone:        "UTC",
		Days:        RetentionDays,
		Rows: []AggRow{
			{
				Date:     today,
				Runtime:  RuntimeClaudeCode,
				Model:    "claude-sonnet",
				Effort:   "medium",
				Counters: Counters{Steps: 3, OutN: 3, Out: 300},
			},
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-a", "m-b"}, Timezone: "UTC"}
	a.nodes = &raceTestNodes{snapA: snapA, snapB: snapB}
	a.lister = &fakeLister{
		machines: []hubMachine{
			{ID: "m-a", Name: "Alpha", Online: true},
			{ID: "m-b", Name: "Beta", Online: true},
		},
	}
	a.state.Machines["m-a"] = machineRecord{
		ID:       "m-a",
		Name:     "Alpha",
		SyncedAt: now,
		Snapshot: snapA,
	}

	const iterations = 40
	var wg sync.WaitGroup
	wg.Add(2)

	// Writer repeatedly re-injects expired+active rows and triggers syncAll -> pruneHubState.
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			a.mu.Lock()
			a.state.Machines["m-a"] = machineRecord{
				ID:       "m-a",
				Name:     "Alpha",
				SyncedAt: now,
				Snapshot: Snapshot{
					Version:     1,
					GeneratedAt: now.Format(time.RFC3339),
					Today:       today,
					Zone:        "UTC",
					Days:        RetentionDays,
					Rows:        makeRowsA(),
				},
			}
			a.mu.Unlock()
			a.syncAll(context.Background(), 2*time.Second)
		}
	}()

	// Reader concurrently builds merged snapshots from a.state.Machines.
	go func() {
		defer wg.Done()
		for i := 0; i < iterations*2; i++ {
			snap := a.mergedSnapshot(context.Background())
			for _, row := range snap.Rows {
				if !row.Counters.Valid() {
					t.Errorf("invalid merged counters: %+v", row)
					return
				}
			}
		}
	}()

	wg.Wait()
}

type hangingFirstNode struct {
	fastSnap   Snapshot
	firstCalls atomic.Int32
	fastCalls  atomic.Int32
}

func (h *hangingFirstNode) Call(ctx context.Context, machine, _ string, _ any, out any) error {
	if machine == "m-slow" {
		h.firstCalls.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}
	if machine == "m-fast" {
		h.fastCalls.Add(1)
		b, err := json.Marshal(h.fastSnap)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	return errors.New("unknown machine")
}

// TestHubSyncAllFairDeadlinePreventsSlowNodeStarvation proves that when syncAll runs under
// a bounded parent context deadline, one hanging node does not consume the entire budget and
// starve subsequent healthy nodes.
func TestHubSyncAllFairDeadlinePreventsSlowNodeStarvation(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	fastSnap := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       "2026-12-27",
		Zone:        "UTC",
		Days:        RetentionDays,
		Rows: []AggRow{
			{
				Date:     "2026-12-27",
				Runtime:  RuntimeCodex,
				Model:    "model-fast",
				Effort:   "high",
				Counters: Counters{Steps: 1, OutN: 1, Out: 150, ReasonN: 1, Active: 1, Reason: 30, TTFTN: 1, TTFTMs: 600},
			},
		},
	}

	nodes := &hangingFirstNode{fastSnap: fastSnap}
	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-slow", "m-fast"}, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = &fakeLister{
		machines: []hubMachine{
			{ID: "m-slow", Name: "Slow", Online: true},
			{ID: "m-fast", Name: "Fast", Online: true},
		},
	}

	// Simulate maybeRefreshOnDemand: parent ctx has a bounded deadline equal to callTimeout.
	rctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	changed := a.syncAll(rctx, 200*time.Millisecond)
	if !changed {
		t.Fatalf("expected healthy second node to sync despite first node hanging (firstCalls=%d fastCalls=%d)",
			nodes.firstCalls.Load(), nodes.fastCalls.Load())
	}
	if nodes.fastCalls.Load() != 1 {
		t.Fatalf("expected healthy node to be called once, got %d", nodes.fastCalls.Load())
	}
	snap := a.mergedSnapshot(context.Background())
	if len(snap.Rows) != 1 || snap.Rows[0].Model != "model-fast" || snap.Rows[0].Steps != 1 {
		t.Fatalf("expected healthy node row in merged snapshot, got %+v", snap.Rows)
	}
}

type barrierNodeCaller struct {
	entered chan struct{}
	release chan struct{}
	snap    Snapshot
}

func (b *barrierNodeCaller) Call(_ context.Context, _, _ string, _ any, out any) error {
	close(b.entered)
	<-b.release
	raw, err := json.Marshal(b.snap)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// TestHubSyncAllDoesNotResurrectRemovedMachine ensures that if a machine is removed from config
// while its RPC call is in flight, syncAll discards the stale response rather than re-inserting it.
func TestHubSyncAllDoesNotResurrectRemovedMachine(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	caller := &barrierNodeCaller{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		snap: Snapshot{
			Version:     1,
			GeneratedAt: now.Format(time.RFC3339),
			Today:       "2026-12-27",
			Zone:        "UTC",
			Days:        RetentionDays,
			Rows: []AggRow{
				{Date: "2026-12-27", Runtime: RuntimeCodex, Model: "removed-model", Effort: "high", Counters: Counters{Steps: 2}},
			},
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-removed"}, Timezone: "UTC"}
	a.nodes = caller
	a.lister = &fakeLister{machines: []hubMachine{{ID: "m-removed", Name: "Old", Online: true}}}

	done := make(chan bool, 1)
	go func() {
		done <- a.syncAll(context.Background(), 2*time.Second)
	}()

	<-caller.entered
	a.mu.Lock()
	a.cfg.Machines = nil
	pruneHubState(a.state, a.cfg.Machines, now, "UTC")
	a.mu.Unlock()
	close(caller.release)

	if changed := <-done; changed {
		t.Fatalf("syncAll must not mark state changed for a removed machine")
	}
	a.mu.Lock()
	_, exists := a.state.Machines["m-removed"]
	a.mu.Unlock()
	if exists {
		t.Fatalf("removed machine was resurrected in hub state")
	}
}

// TestNodeWorkerConcurrentSyncAndSnapshotNoRace exercises concurrent vitals.sync and
// vitals.snapshot RPC calls across alternating timezones under -race.
func TestNodeWorkerConcurrentSyncAndSnapshotNoRace(t *testing.T) {
	now := time.Date(2026, 12, 27, 3, 30, 0, 0, time.UTC)
	home := t.TempDir()
	writeCodexSample(t, home, "2026-12-27T02:00:00Z", "s-conc", "gpt-conc", "high", 90, 10, 400)

	w := newNodeWorker(home, filepath.Join(t.TempDir(), "node-conc"), configSpec{Timezone: "UTC"})
	w.now = func() time.Time { return now }

	zones := []string{"UTC", "UTC-08:00", "UTC+08:00"}
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				z := zones[(id+i)%len(zones)]
				method := "snapshot"
				if (id+i)%2 == 0 {
					method = "sync"
				}
				params, _ := json.Marshal(nodeSyncParams{Timezone: z})
				res, err := w.rpc(context.Background(), method, params)
				if err != nil {
					t.Errorf("rpc(%s, %s): %v", method, z, err)
					return
				}
				snap := res.(*Snapshot)
				if snap.Zone != z {
					t.Errorf("rpc(%s, %s) returned wrong zone %q", method, z, snap.Zone)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestMergeMachineSnapshotsRejectsInvalidRowsAndNegativeMeta(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-a": {
			ID:       "m-a",
			Name:     "A",
			SyncedAt: now,
			Snapshot: Snapshot{
				Errors: -5,
				Sources: []SourceInfo{
					{Runtime: RuntimeCodex, Files: -3},
					{Runtime: RuntimeCodex, Files: 2},
				},
				Rows: []AggRow{
					{
						Date:     "2026-12-27",
						Runtime:  RuntimeCodex,
						Model:    "gpt-test",
						Effort:   "high",
						Counters: Counters{Steps: 4, OutN: 4, Out: 400},
					},
					{
						Date:     "2026-12-27",
						Runtime:  RuntimeCodex,
						Model:    "gpt-test",
						Effort:   "high",
						Counters: Counters{Steps: -10, OutN: -10, Out: -1000},
					},
					{
						Date:     "2026-12-01 invalid",
						Runtime:  RuntimeCodex,
						Model:    "gpt-test",
						Effort:   "high",
						Counters: Counters{Steps: 9, OutN: 9, Out: 900},
					},
				},
			},
		},
	}

	snap := mergeMachineSnapshots([]string{"m-a"}, nil, records, now, time.UTC, "UTC")
	if snap.Errors != 0 {
		t.Fatalf("negative node error count must be clamped, got %d", snap.Errors)
	}
	if len(snap.Rows) != 1 {
		t.Fatalf("expected only the 1 valid row, got %+v", snap.Rows)
	}
	if snap.Rows[0].Steps != 4 || snap.Rows[0].Out != 400 {
		t.Fatalf("invalid row corrupted merged sums: %+v", snap.Rows[0])
	}
	for _, s := range snap.Sources {
		if s.Runtime == RuntimeCodex && s.Files != 2 {
			t.Fatalf("negative source file count must be ignored, got %d", s.Files)
		}
	}
}
