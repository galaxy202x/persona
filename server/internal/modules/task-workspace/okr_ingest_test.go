package taskworkspace

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func pilotCommit(n int) string { return fmt.Sprintf("%040x", n) }

func uint64Ptr(value uint64) *uint64 { return &value }

func codeArtifactRequest(direction, tenure, cycle, artifactID string, at time.Time, order uint64, value float64) okrwire.ArtifactIngestRequest {
	return okrwire.ArtifactIngestRequest{
		DirectionID:   okrwire.DirectionID(direction),
		TenureID:      okrwire.TenureID(tenure),
		CycleID:       okrwire.CycleID(cycle),
		ArtifactID:    okrwire.ArtifactID(artifactID),
		SourceRef:     "artifact://code-scale/" + artifactID,
		Kind:          okrwire.ArtifactCodeScaleReport,
		MeasuredAt:    at,
		MainCommit:    pilotCommit(int(order)),
		BaseCommit:    pilotCommit(int(order) - 1),
		MainlineOrder: uint64Ptr(order),
		CodeScale: &okrwire.CodeScaleReport{
			FileScope: "server/internal/assistant/**/*.go",
			Values:    map[okrwire.SeriesID]float64{"s_loc": value},
		},
	}
}

func benchmarkArtifactRequest(direction, tenure, cycle, artifactID, env string, at time.Time, seriesID okrwire.SeriesID, value float64) okrwire.ArtifactIngestRequest {
	return okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     okrwire.CycleID(cycle),
		ArtifactID:  okrwire.ArtifactID(artifactID),
		SourceRef:   "artifact://benchmark/" + artifactID,
		Kind:        okrwire.ArtifactBenchmarkReport,
		MeasuredAt:  at,
		Benchmark: &okrwire.BenchmarkReport{
			EnvFingerprint: env,
			SampleCount:    120,
			P95:            map[okrwire.SeriesID]float64{seriesID: value},
		},
	}
}

func requireOKRFloat(t *testing.T, name string, got, want float64) {
	t.Helper()
	diff := math.Abs(got - want)
	if diff > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func requireOKRFloatPtr(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	requireOKRFloat(t, name, *got, want)
}

func requireWindow(t *testing.T, state okrwire.SeriesState, window string, wantDelta float64, wantEvents int) okrwire.WindowSummary {
	t.Helper()
	for _, summary := range state.Windows {
		if summary.Window != window {
			continue
		}
		if !summary.Available || !summary.HasTimestamps {
			t.Fatalf("window %s unavailable: %+v", window, summary)
		}
		requireOKRFloat(t, window+" delta", summary.NetChange, wantDelta)
		if summary.EventCount != wantEvents {
			t.Fatalf("%s events = %d, want %d", window, summary.EventCount, wantEvents)
		}
		return summary
	}
	t.Fatalf("window %s missing from %+v", window, state.Windows)
	return okrwire.WindowSummary{}
}

func boardSeries(t *testing.T, store *okrStore, direction, tenure, metricID, seriesID string) okrwire.SeriesState {
	t.Helper()
	board, err := store.board(t.Context(), okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure)})
	if err != nil {
		t.Fatal(err)
	}
	for _, metric := range board.Metrics {
		if string(metric.Metric.ID) != metricID {
			continue
		}
		for _, state := range metric.Series {
			if string(state.Series.ID) == seriesID {
				return state
			}
		}
	}
	t.Fatalf("series %s/%s not found on board", metricID, seriesID)
	return okrwire.SeriesState{}
}

func TestOKRArtifactHTTPRouteReplaysAndConflicts(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	ctx := t.Context()
	const direction, tenure, cycle = "dir-http", "tenure-1", "cycle-http"
	okrAuthorize(t, store, direction, tenure)
	if _, err := store.saveCycle(ctx, okrCycleRequest(direction, tenure, cycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}
	request := codeArtifactRequest(direction, tenure, cycle, "http-artifact", time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), 1, 100)
	request.CodeScale.Values = map[okrwire.SeriesID]float64{"primary": 100}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	h := newOKRAPIHost(t, records)
	path := modapi.TaskWorkspacePath + "/okr/directions/" + direction + "/artifacts"
	response := okrHTTP(t, h, http.MethodPost, path, string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("artifact ingest = %d %s", response.Code, response.Body.String())
	}
	var first okrwire.ArtifactIngestResult
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || len(first.Results) != 1 {
		t.Fatalf("artifact response = %s, err %v", response.Body.String(), err)
	}
	response = okrHTTP(t, h, http.MethodPost, path, string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("artifact replay = %d %s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || !first.Replayed {
		t.Fatalf("artifact replay body = %s, err %v", response.Body.String(), err)
	}

	request.CodeScale.Values = map[okrwire.SeriesID]float64{"primary": 99}
	changed, _ := json.Marshal(request)
	response = okrHTTP(t, h, http.MethodPost, path, string(changed))
	if response.Code != http.StatusConflict {
		t.Fatalf("changed artifact = %d %s, want 409", response.Code, response.Body.String())
	}
}

func TestOKRWindowSummariesUseCompleteLedgerAndRejectTimedEventTails(t *testing.T) {
	base := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	at := func(day int, hour int) time.Time {
		return time.Date(2026, 1, day, hour, 0, 0, 0, time.UTC)
	}
	entries := []okrwire.TrendEntry{
		{ID: "e1", Delta: -10, ToMeasuredAt: at(31, 10)},
		{ID: "e2", Delta: 5, ToMeasuredAt: at(29, 10)},
		{ID: "e3", Delta: 7, ToMeasuredAt: at(10, 10)},
		{ID: "e4", Delta: 20, ToMeasuredAt: time.Date(2025, 12, 1, 10, 0, 0, 0, time.UTC)},
	}
	hasTimestamps, windows := okrWindowSummaries(entries, at(31, 10), base)
	if !hasTimestamps {
		t.Fatal("complete timestamped ledger should report timestamps")
	}
	byName := map[string]okrwire.WindowSummary{}
	for _, window := range windows {
		byName[window.Window] = window
	}
	if got := byName["24h"]; got.NetChange != -10 || got.EventCount != 1 {
		t.Fatalf("24h = %+v, want -10/1", got)
	}
	if got := byName["7d"]; got.NetChange != -5 || got.EventCount != 2 {
		t.Fatalf("7d = %+v, want -5/2", got)
	}
	if got := byName["30d"]; got.NetChange != 2 || got.EventCount != 3 {
		t.Fatalf("30d = %+v, want 2/3", got)
	}
	if got := byName["all"]; got.NetChange != 22 || got.EventCount != 4 {
		t.Fatalf("all = %+v, want 22/4", got)
	}

	entries[1].ToMeasuredAt = time.Time{}
	hasTimestamps, windows = okrWindowSummaries(entries, at(31, 10), base)
	if hasTimestamps {
		t.Fatal("ledger with a missing interval timestamp must not claim timed windows")
	}
	for _, window := range windows {
		if window.Window == "all" {
			if !window.Available || window.NetChange != 22 {
				t.Fatalf("all window should remain available: %+v", window)
			}
			continue
		}
		if window.Available || window.HasTimestamps || window.NetChange != 0 || window.EventCount != 0 {
			t.Fatalf("timed window %s must be explicitly unavailable: %+v", window.Window, window)
		}
	}
}
