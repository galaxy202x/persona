package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func makeHindsightInit(endpoint, dataDir string, enabled, allowWrites bool) *ext.Init {
	cfgRaw, _ := json.Marshal(map[string]any{
		"endpoint":     endpoint,
		"enabled":      enabled,
		"allow_writes": allowWrites,
		"owner_id":     "owner-1",
		"dataset_id":   "ds-1",
	})
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    cfgRaw,
			Secrets:   map[string]string{"api_key": "hs-secret"},
			Extension: &wire.ExtensionInfo{DataDir: dataDir},
			Granted: wire.Permissions{
				Network: []string{"config:endpoint:http"},
			},
			Active: map[string][]string{
				"memory_sources": {contributionID},
			},
		},
	}
}

func TestInitNilHubDoesNotPanicWhenMemoryChanges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/default/banks":
			_, _ = w.Write([]byte(`{"banks":[],"total":0,"offset":0}`))
		case r.Method == http.MethodPut:
			bankID := r.URL.Path[len("/v1/default/banks/"):]
			_, _ = w.Write([]byte(`{"bank_id":"` + bankID + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prog := program(srv.Client())
	dir := t.TempDir()
	if _, err := prog.Init(t.Context(), makeHindsightInit(srv.URL, dir, true, true), nil); err != nil {
		t.Fatalf("Init with nil hub failed: %v", err)
	}

	// Retain invokes b.begin -> b.changed("retain_pending"); with nil hub it must not panic.
	reqRaw, _ := json.Marshal(map[string]any{
		"contribution":     contributionID,
		"contract_version": 2,
		"owner_id":         "owner-1",
		"dataset_id":       "ds-1",
		"operation_id":     "op-nilhub-1",
		"source":           map[string]any{"source_id": "note-1", "source_revision": 1},
		"scope":            map[string]any{"kind": "global", "id": "main"},
		"visibility":       "shared",
		"categories":       []string{"fact"},
		"content":          "remember this",
	})
	_, err := prog.Namespaces["memory"](t.Context(), "retain", reqRaw)
	if err != nil {
		t.Fatalf("retain with nil hub returned error: %v", err)
	}
}

func TestInitNilParamsAndDisableClearsClient(t *testing.T) {
	prog := program(nil)
	if _, err := prog.Init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected error for nil *ext.Init")
	}

	dir := t.TempDir()
	if _, err := prog.Init(t.Context(), makeHindsightInit("http://127.0.0.1:8888", dir, true, false), nil); err != nil {
		t.Fatalf("enable init: %v", err)
	}
	if _, err := prog.Init(t.Context(), makeHindsightInit("http://127.0.0.1:8888", dir, false, false), nil); err != nil {
		t.Fatalf("disable init: %v", err)
	}

	entriesRaw, _ := json.Marshal(map[string]any{
		"contribution": contributionID,
		"limit":        10,
		"query":        "hello",
	})
	if _, err := prog.Namespaces["memory"](t.Context(), "entries", entriesRaw); err == nil {
		t.Fatal("expected errNotReady after disabling Hindsight")
	}
}

func TestConcurrentReinitAndMemoryReadsAreRaceFree(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"source_facts":{}}`))
	}))
	defer srv.Close()

	prog := program(srv.Client())
	dir := t.TempDir()
	if _, err := prog.Init(t.Context(), makeHindsightInit(srv.URL, dir, true, false), nil); err != nil {
		t.Fatalf("initial Init: %v", err)
	}

	entriesRaw, _ := json.Marshal(map[string]any{
		"contribution": contributionID,
		"limit":        10,
		"query":        "check",
	})

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if id == 0 {
					enabled := i%2 == 0
					_, _ = prog.Init(t.Context(), makeHindsightInit(srv.URL, dir, enabled, false), nil)
				} else {
					_, _ = prog.Namespaces["memory"](t.Context(), "entries", entriesRaw)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestNormalizeConfigRejectsNonFiniteRecallMinScore(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.01} {
		score := v
		_, err := normalizeConfig(config{
			Endpoint:       "http://127.0.0.1:8888",
			Enabled:        true,
			OwnerID:        "owner-1",
			RecallMinScore: &score,
		}, "key")
		if err == nil {
			t.Errorf("normalizeConfig accepted RecallMinScore=%v, want error", v)
		}
	}
}

func TestPropertyNormalizeConfigRecallMinScoreAndToggleSafety(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		prog := program(nil)
		steps := rapid.IntRange(2, 10).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			enabled := rapid.Bool().Draw(rt, "enabled")
			allowWrites := enabled && rapid.Bool().Draw(rt, "allowWrites")
			if _, err := prog.Init(t.Context(), makeHindsightInit("http://127.0.0.1:8888", dir, enabled, allowWrites), nil); err != nil {
				rt.Fatalf("step %d Init(enabled=%v, writes=%v) failed: %v", i, enabled, allowWrites, err)
			}
			entriesRaw, _ := json.Marshal(map[string]any{
				"contribution": contributionID,
				"limit":        5,
				"query":        "probe",
			})
			_, err := prog.Namespaces["memory"](t.Context(), "entries", entriesRaw)
			if !enabled && err == nil {
				rt.Fatalf("step %d disabled engine unexpectedly accepted memory.entries", i)
			}
			if enabled && err != nil {
				rt.Fatalf("step %d enabled engine unexpectedly failed memory.entries: %v", i, err)
			}
		}
	})
}
