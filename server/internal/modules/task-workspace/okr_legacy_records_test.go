package taskworkspace

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// TestLegacyOKRRecordsIgnoreRemovedFields proves cycles, rollups and evidence written before PR 乙 still decode.
// Removed fields are ignored by Go's JSON decoder; the read path returns the retained current/trend fields.
func TestLegacyOKRRecordsIgnoreRemovedFields(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	store := newOKRStore(records)
	const direction, tenure, cycleID = "dir-legacy", testScopeTenure, "cycle-legacy"
	okrAuthorize(t, store, direction, tenure)

	req := okrCycleRequest(direction, tenure, cycleID, "active")
	saved, err := store.saveCycle(ctx, req)
	if err != nil {
		t.Fatalf("save cycle: %v", err)
	}
	obsReq := okrObservationRequest(direction, tenure, cycleID, "obs-1", "head-1", 1, 90)
	obsReq.Observation.MeasuredAt = store.now()
	if _, err := store.recordObservation(ctx, obsReq); err != nil {
		t.Fatalf("record observation: %v", err)
	}

	// Add removed definitions and unknown fields to the stored cycle record.
	cycleRecord, err := store.get(ctx, okrStateCollection, okrCycleKey(direction, tenure, cycleID))
	if err != nil || cycleRecord == nil {
		t.Fatalf("load cycle record: %v", err)
	}
	var cycleMap map[string]any
	if err := json.Unmarshal(cycleRecord.Data, &cycleMap); err != nil {
		t.Fatal(err)
	}
	metrics, ok := cycleMap["metrics"].([]any)
	if !ok || len(metrics) == 0 {
		t.Fatalf("cycle metrics = %#v", cycleMap["metrics"])
	}
	metricMap := metrics[0].(map[string]any)
	metricMap["budget_limit"] = 120
	metricMap["noise_policy"] = map[string]any{
		"absolute_threshold":   1,
		"confirmation_windows": 2,
	}
	cycleMap["legacy_unknown"] = "ignored"
	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(direction, tenure, cycleID),
		revisionOf(cycleRecord), okrCycleSortKey(direction, tenure, saved.CycleSnapshot), cycleMap)
	if err != nil {
		t.Fatal(err)
	}

	// Add removed attribution/noise fields to the cached rollup.
	seriesID := req.Series[0].ID
	rollupRecord, err := store.get(ctx, okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(seriesID)))
	if err != nil || rollupRecord == nil {
		t.Fatalf("load rollup record: %v", err)
	}
	var rollupMap map[string]any
	if err := json.Unmarshal(rollupRecord.Data, &rollupMap); err != nil {
		t.Fatal(err)
	}
	rollupMap["verified_self"] = -10
	rollupMap["verified_external"] = 4
	rollupMap["unverified"] = 6
	rollupMap["progress_ratio"] = 0.7
	rollupMap["budget_status"] = "exceeded"
	rollupMap["change_significance"] = "pending_retest"
	rollupMap["attribution_status"] = "mixed"
	rollupMap["noise"] = map[string]any{"state": "pending_retest", "consecutive_windows": 1}
	if entries, ok := rollupMap["recent_entries"].([]any); ok && len(entries) > 0 {
		entry := entries[0].(map[string]any)
		entry["state"] = "verified_self"
		entry["change_ids"] = []string{"change-1"}
	}
	rollupOp, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(seriesID)),
		revisionOf(rollupRecord), okrRollupSortKey(direction, tenure, cycleID, string(seriesID)), rollupMap)
	if err != nil {
		t.Fatal(err)
	}

	// Old change evidence is also decoded and returned as an ignored timeline record.
	oldEvidence := map[string]any{
		"id":          "old-change",
		"kind":        "change",
		"occurred_at": store.now().UTC().Format("2006-01-02T15:04:05.000000000Z"),
		"change":      map[string]any{"id": "old-change", "state": "verified_self", "order": 1},
	}
	evidenceOp, err := okrPut(okrEvidenceCollection, okrEvidenceKey(direction, tenure, cycleID, "old-change"),
		0, okrEvidenceSortKey(direction, tenure, cycleID, mustEvidence(t, oldEvidence)), oldEvidence)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.commit(ctx, []modapi.RecordOperation{cycleOp, rollupOp, evidenceOp}); err != nil {
		t.Fatalf("commit legacy records: %v", err)
	}

	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure)})
	if err != nil {
		t.Fatalf("board with legacy records: %v", err)
	}
	if board.Cycle == nil || board.Cycle.Cycle.ID != cycleID {
		t.Fatalf("board cycle missing: %+v", board.Cycle)
	}
	if len(board.Metrics) != 1 || len(board.Metrics[0].Series) != 1 {
		t.Fatalf("board metrics = %+v", board.Metrics)
	}
	series := board.Metrics[0].Series[0]
	if series.Current == nil || *series.Current != 90 {
		t.Fatalf("current = %v, want 90", series.Current)
	}
	if series.LastMeasuredAt.IsZero() {
		t.Fatal("last measured at missing")
	}

	history, err := store.history(ctx, direction, tenure, cycleID, "", "", 20)
	if err != nil {
		t.Fatalf("history with legacy records: %v", err)
	}
	if len(history.Cycles) != 1 {
		t.Fatalf("history cycles = %d, want 1", len(history.Cycles))
	}
	if len(history.Evidence) != 1 || history.Evidence[0].ID != "old-change" {
		t.Fatalf("legacy evidence = %+v", history.Evidence)
	}
}

func mustEvidence(t *testing.T, raw map[string]any) okrwire.Evidence {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var evidence okrwire.Evidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		t.Fatal(err)
	}
	return evidence
}
