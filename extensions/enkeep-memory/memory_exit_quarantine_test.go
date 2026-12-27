package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestAppExitQuarantineEndToEndLifecycleAndNoRebuild(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-24"
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"wf-e2e-bad": {
			ID: "wf-e2e-bad", Facet: entry.Workflow, Status: entry.Stable, Origin: entry.Behavior,
			TaskType: "incident_debug", TaskHint: "copper valve pressure drop",
			Steps:      []string{"inspect copper valve seat", "tighten flange bolts"},
			ActiveDays: []string{"2026-12-10", day}, Sessions: 4, Count: 5,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"wf-e2e-keep": {
			ID: "wf-e2e-keep", Facet: entry.Workflow, Status: entry.Stable, Origin: entry.Behavior,
			TaskType: "incident_debug", TaskHint: "copper valve pressure drop",
			Steps:      []string{"flush copper valve line", "record manifold pressure"},
			ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"tp-e2e-bad": {
			ID: "tp-e2e-bad", Facet: entry.Tools, Status: entry.Stable, Origin: entry.Behavior,
			Object: "cli:press", Pitfall: "hydraulic seal stall during warmup",
			Fix:        "run press --bleed before loading die",
			ActiveDays: []string{"2026-12-10", day}, Sessions: 4, Count: 5,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"tp-e2e-keep": {
			ID: "tp-e2e-keep", Facet: entry.Tools, Status: entry.Stable, Origin: entry.Behavior,
			Object: "cli:press", Pitfall: "hydraulic seal stall during warmup",
			Fix:        "run press --low-gear first",
			ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	c := &curate.Curator{
		St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	a.exitQuarantineLoader().CheckInterval = 0

	callEntries := func() []byte {
		raw, _ := json.Marshal(memsrc.Params{Contribution: memorySourceID, Limit: 50})
		res, err := a.memory(context.Background(), "entries", raw)
		if err != nil {
			t.Fatalf("memory.entries: %v", err)
		}
		b, _ := json.Marshal(res)
		return b
	}
	callRecall := func(req memsrc.RecallRequest) *memsrc.RecallResponse {
		raw, _ := json.Marshal(req)
		res, err := a.memory(context.Background(), "recall", raw)
		if err != nil {
			t.Fatalf("memory.recall: %v", err)
		}
		return res.(*memsrc.RecallResponse)
	}

	baseEntriesJSON := callEntries()
	baseOpen := callRecall(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-base", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "copper valve pressure drop",
	})
	baseOpenJSON, _ := json.Marshal(baseOpen.Items)
	idxBefore := a.recallIndex.Load()
	if idxBefore == nil {
		t.Fatal("expected recallIndex populated")
	}

	qPath := filepath.Join(dir, entry.ExitQuarantineFilename)
	if err := os.WriteFile(qPath, []byte(`{"version":1,"ids":["wf-e2e-bad","tp-e2e-bad"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	qEntriesJSON := callEntries()
	if bytes.Contains(qEntriesJSON, []byte("wf-e2e-bad")) || bytes.Contains(qEntriesJSON, []byte("tp-e2e-bad")) {
		t.Fatalf("quarantined ID leaked into memory.entries: %s", qEntriesJSON)
	}
	qOpen := callRecall(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-q1", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "copper valve pressure drop",
	})
	for _, it := range qOpen.Items {
		if it.ID == "wf-e2e-bad" {
			t.Fatal("turn_open leaked wf-e2e-bad")
		}
	}
	if a.recallIndex.Load() != idxBefore {
		t.Fatal("exit quarantine must not rebuild a.recallIndex")
	}
	qDirect := callRecall(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-q2", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-e2e-bad", "wf-e2e-keep"},
	})
	if len(qDirect.Items) != 1 || qDirect.Items[0].ID != "wf-e2e-keep" {
		t.Fatalf("expected direct ItemIDs to return only wf-e2e-keep, got %+v", qDirect.Items)
	}

	// Swap list without restart.
	if err := os.WriteFile(qPath, []byte(`{"version":1,"ids":["wf-e2e-keep"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	swapDirect := callRecall(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-swap", Trigger: memsrc.RecallTriggerMissRetry,
		Domain: "work", ItemIDs: []string{"wf-e2e-bad", "wf-e2e-keep"},
	})
	if len(swapDirect.Items) != 1 || swapDirect.Items[0].ID != "wf-e2e-bad" {
		t.Fatalf("expected swapped list to return only wf-e2e-bad, got %+v", swapDirect.Items)
	}

	// Corrupt file fails open.
	if err := os.WriteFile(qPath, []byte(`{"version":1,"ids":["wf-e2e-bad"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(baseEntriesJSON, callEntries()) {
		t.Fatal("corrupt quarantine file must fail open to verbatim baseline")
	}

	// Remove file restores verbatim baseline without touching state.json.
	if err := os.Remove(qPath); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(baseEntriesJSON, callEntries()) {
		t.Fatal("memory.entries not verbatim restored after removing quarantine")
	}
	restoredOpen := callRecall(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-restored", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", TaskType: "incident_debug", Query: "copper valve pressure drop",
	})
	restoredOpenJSON, _ := json.Marshal(restoredOpen.Items)
	if !bytes.Equal(baseOpenJSON, restoredOpenJSON) {
		t.Fatalf("memory.recall not verbatim restored:\nwant: %s\ngot:  %s", baseOpenJSON, restoredOpenJSON)
	}
	stateAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("exit quarantine must not modify state.json")
	}
	if cur := st.S.Entries["wf-e2e-bad"]; cur == nil || cur.Status != entry.Stable {
		t.Fatal("user-visible entry must remain intact in state")
	}
}

func TestAppExitQuarantineLiveRecallTopNBackfill(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-24"
	entries := map[string]*entry.Entry{}
	qIDs := make([]string, 0, 36)
	for i := 0; i < 36; i++ {
		id := fmt.Sprintf("i-live-bad-%02d", i)
		qIDs = append(qIDs, id)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text:  fmt.Sprintf("Calibrate obsidian rotor torque %02d with bronze gauge.", i),
			Count: 20, Sessions: 10, Kinds: []string{"S1", "S3"},
			ActiveDays: []string{"2026-12-10", day}, Last: day, Updated: day + "T09:00:00Z",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "obsidian-rotor"}},
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	entries["i-live-keep-37"] = &entry.Entry{
		ID: "i-live-keep-37", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
		Text:  "Inspect obsidian rotor seals before loading bronze gauge.",
		Count: 2, Sessions: 2, Kinds: []string{"S1", "S3"},
		ActiveDays: []string{"2026-12-10", day}, Last: day, Updated: day + "T09:00:00Z",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "obsidian-rotor"}},
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	st.Replace(&store.State{Entries: entries})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	c := &curate.Curator{
		St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.exitQuarantineLoader().CheckInterval = 0
	a.recallIndex.Store(&recallIndexBundle{
		hot:  memsrc.BuildRecallIndex(nil, memsrc.RecallIndexOptions{NowDay: day, IncludesSidecars: true}),
		live: buildRecallLiveIndexCtx(nil, c.Live.Snapshot().State, nil, nil, 0, 0, 0),
	})

	payload, _ := json.Marshal(map[string]any{"version": 1, "ids": qIDs})
	if err := os.WriteFile(filepath.Join(dir, entry.ExitQuarantineFilename), payload, 0o600); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-live-backfill", Trigger: memsrc.RecallTriggerTurnOpen,
		Domain: "work", Query: "obsidian rotor bronze gauge", Projects: []string{"obsidian-rotor"},
	})
	resAny, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatal(err)
	}
	resp := resAny.(*memsrc.RecallResponse)
	found := false
	for _, it := range resp.Items {
		if it.ID == "i-live-keep-37" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected clean live entry i-live-keep-37 to backfill topN=32 heap, got %+v", resp.Items)
	}
}

func TestAppExitQuarantineConcurrentSwapRace(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	a.exitQuarantineLoader().CheckInterval = 0

	qPath := filepath.Join(dir, entry.ExitQuarantineFilename)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lists := [][]byte{
			[]byte(`{"version":1,"ids":["wf-incident-1"]}`),
			[]byte(`{"version":1,"ids":["tp-git-1"]}`),
			nil,
		}
		for i := 0; i < 40; i++ {
			b := lists[i%len(lists)]
			if b == nil {
				_ = os.Remove(qPath)
				continue
			}
			tmp := fmt.Sprintf("%s.tmp.%d", qPath, i)
			if err := os.WriteFile(tmp, b, 0o600); err == nil {
				_ = os.Rename(tmp, qPath)
			}
		}
		close(stop)
	}()

	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			entriesRaw, _ := json.Marshal(memsrc.Params{Contribution: memorySourceID, Limit: 20})
			recallRaw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID, SessionID: fmt.Sprintf("race-sess-%d", id),
				Trigger: memsrc.RecallTriggerTurnOpen, Domain: "work",
				TaskType: "incident_debug", Query: "production incident",
			})
			for {
				select {
				case <-stop:
					return
				default:
					if _, err := a.memory(context.Background(), "entries", entriesRaw); err != nil {
						t.Errorf("concurrent memory.entries error: %v", err)
						return
					}
					if _, err := a.memory(context.Background(), "recall", recallRaw); err != nil {
						t.Errorf("concurrent memory.recall error: %v", err)
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
}
