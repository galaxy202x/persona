package taskworkspace

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func TestOKRReadPathsPreservePersistedRollupUpdatedAt(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	now := base
	store.now = func() time.Time { return now }
	ctx := t.Context()
	const direction, tenure, cycle = "dir-updated-at", "tenure-1", "cycle-updated-at"
	okrAuthorize(t, store, direction, tenure)
	if _, err := store.saveCycle(ctx, okrCycleRequest(direction, tenure, cycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}

	firstWrite := base.Add(time.Hour)
	now = firstWrite
	if _, err := store.recordObservation(ctx, okrObservationRequest(direction, tenure, cycle, "one", "commit-1", 100, 110)); err != nil {
		t.Fatal(err)
	}

	now = base.Add(10 * time.Hour)
	if state := boardSeries(t, store, direction, tenure, "latency", "primary"); !state.UpdatedAt.Equal(firstWrite) {
		t.Fatalf("board updated_at = %s, want persisted rollup time %s", state.UpdatedAt, firstWrite)
	}

	findHistorySeries := func(page okrwire.HistoryPage, cycleID string) okrwire.SeriesState {
		t.Helper()
		for _, historyCycle := range page.Cycles {
			if string(historyCycle.Cycle.ID) != cycleID {
				continue
			}
			for _, state := range historyCycle.Series {
				if string(state.Series.ID) == "primary" {
					return state
				}
			}
		}
		t.Fatalf("history cycle %s series primary not found", cycleID)
		return okrwire.SeriesState{}
	}

	detail, err := store.history(ctx, direction, tenure, cycle, "primary", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if state := findHistorySeries(detail, cycle); !state.UpdatedAt.Equal(firstWrite) {
		t.Fatalf("cycle history updated_at = %s, want persisted rollup time %s", state.UpdatedAt, firstWrite)
	}
	archived, err := store.history(ctx, direction, tenure, "", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if state := findHistorySeries(archived, cycle); !state.UpdatedAt.Equal(firstWrite) {
		t.Fatalf("history list updated_at = %s, want persisted rollup time %s", state.UpdatedAt, firstWrite)
	}

	secondWrite := base.Add(11 * time.Hour)
	now = secondWrite
	if _, err := store.recordObservation(ctx, okrObservationRequest(direction, tenure, cycle, "two", "commit-2", 101, 120)); err != nil {
		t.Fatal(err)
	}
	now = base.Add(12 * time.Hour)
	if state := boardSeries(t, store, direction, tenure, "latency", "primary"); !state.UpdatedAt.Equal(secondWrite) {
		t.Fatalf("board updated_at after rollup write = %s, want %s", state.UpdatedAt, secondWrite)
	}
}

func TestOKRRollupBreakpointsAreCappedForRecordSize(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	request := okrCycleRequest("dir-breakpoints", "tenure-1", "cycle-breakpoints", okrwire.CycleStatusActive)
	request.Metrics[0].DirectionID = "dir-breakpoints"
	snapshot := okrwire.CycleSnapshot{Cycle: request.Cycle, Metrics: request.Metrics, Series: request.Series}
	series := request.Series[0]

	const observationCount = 201
	observations := make([]okrwire.Observation, 0, observationCount)
	for i := 0; i < observationCount; i++ {
		order := uint64(i)
		observations = append(observations, okrwire.Observation{
			ID:             okrwire.ObservationID(fmt.Sprintf("obs-%03d", i)),
			SeriesID:       series.ID,
			Value:          100 + float64(i),
			MeasuredAt:     now.Add(time.Duration(i) * time.Hour),
			EnvFingerprint: series.EnvFingerprint,
			MainlineOrder:  &order,
			Quality:        okrwire.QualityVerified,
			MissingBefore:  i > 0,
		})
	}

	state, err := store.reconcileSeries(snapshot, series, observations, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Breakpoints) != okrRollupBreakpointLimit {
		t.Fatalf("breakpoints = %d, want cap %d", len(state.Breakpoints), okrRollupBreakpointLimit)
	}
	if first := state.Breakpoints[0].ToObsID; first != "obs-137" {
		t.Fatalf("first retained breakpoint ends at %q, want newest window starting at obs-137", first)
	}
	if last := state.Breakpoints[len(state.Breakpoints)-1].ToObsID; last != "obs-200" {
		t.Fatalf("last retained breakpoint ends at %q, want obs-200", last)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= 96<<10 {
		t.Fatalf("rollup JSON is %d bytes, want below the 96 KiB record limit", len(raw))
	}
}
