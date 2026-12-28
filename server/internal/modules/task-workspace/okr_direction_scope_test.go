package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// leadChangeDirectory models a live manager direction directory whose current
// lead session and tenure can rotate while persisted OKR records survive restarts.
type leadChangeDirectory struct {
	modapi.WorkspaceConfigPort
	dirs map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection
	err  error
}

func (d *leadChangeDirectory) CheckTarget(http.ResponseWriter, *http.Request) bool { return true }

func (d *leadChangeDirectory) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	if d.err != nil {
		return modapi.WorkspaceDirection{}, d.err
	}
	dir, ok := d.dirs[id]
	if !ok {
		return modapi.WorkspaceDirection{}, errors.New("direction not found")
	}
	return dir, nil
}

func (d *leadChangeDirectory) Directions(_ context.Context) ([]modapi.WorkspaceDirection, error) {
	if d.err != nil {
		return nil, d.err
	}
	out := make([]modapi.WorkspaceDirection, 0, len(d.dirs))
	for _, dir := range d.dirs {
		out = append(out, dir)
	}
	return out, nil
}

func (d *leadChangeDirectory) AuthorizeDirectionLead(ctx context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	dir, err := d.Direction(ctx, id)
	if err != nil {
		return "", err
	}
	if call.Session == "" || !dir.EndedAt.IsZero() || dir.TenureID == "" || call.Session != dir.SessionID {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	return dir.TenureID, nil
}

// TestDirectionOKRPreservedAcrossLeadChangeEmptyBindingAndRestart reproduces the
// exact production regression from #42208:
//   - An earlier tenure (e.g. legacy "current" or tenure-1) owns an active cycle,
//     controls, observations and history.
//   - The lead changes to tenure-2 and the collection reconciler runs (or a
//     pre-existing empty binding already exists under tenure-2).
//   - After a hub restart (fresh store and HTTP/MCP host over the same records),
//     default board, HTTP history and MCP tools must still read the existing cycle,
//     controls and history; the new lead can keep writing; former and other-direction
//     leads cannot write; and the empty binding is retired.
func TestDirectionOKRPreservedAcrossLeadChangeEmptyBindingAndRestart(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	dirID := modapi.WorkspaceDirectionID("dir-alpha")
	otherDirID := modapi.WorkspaceDirectionID("dir-beta")
	directory := &leadChangeDirectory{
		dirs: map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{
			dirID:      {ID: dirID, TenureID: "tenure-1", SessionID: "lead-1"},
			otherDirID: {ID: otherDirID, TenureID: "tenure-beta", SessionID: "lead-beta"},
		},
	}

	// 1. Seed existing OKR cycle, controls and an observation under historical "current" tenure.
	seed := newOKRStore(records)
	seed.now = func() time.Time { return base }
	if _, err := seed.setControls(ctx, okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(dirID),
		TenureID:             okrInitialTenure,
		UIVisible:            okrBool(true),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
		AlertsSubscribed:     okrBool(true),
	}); err != nil {
		t.Fatalf("seed controls: %v", err)
	}
	cycleReq := okrCycleRequest(string(dirID), okrInitialTenure, "cycle-v1", okrwire.CycleStatusActive)
	cycleReq.Series[0].ExpectedCadence = 24 * time.Hour
	cycleReq.Measurement = testMeasurementForMetrics(cycleReq.Metrics)
	if _, err := seed.saveCycle(ctx, cycleReq); err != nil {
		t.Fatalf("seed cycle: %v", err)
	}
	obsReq := okrObservationRequest(string(dirID), okrInitialTenure, "cycle-v1", "obs-1", "head-1", 1, 92)
	obsReq.Observation.MeasuredAt = base.Add(time.Hour)
	if _, err := seed.recordObservation(ctx, obsReq); err != nil {
		t.Fatalf("seed observation: %v", err)
	}

	// 2. Lead changes to tenure-2 ("lead-2"), and a pre-existing legacy tenure-scoped
	// collection binding exists under tenure-2 (as created before direction-owned tasks).
	directory.dirs[dirID] = modapi.WorkspaceDirection{ID: dirID, TenureID: "tenure-2", SessionID: "lead-2"}
	port := newFakeSchedulePort()
	emptyKey := legacyTenureCollectionKey(string(dirID), "tenure-2")
	task, err := port.EnsureTask(ctx, okrOwnedTaskSpec(string(dirID), emptyKey, 60))
	if err != nil {
		t.Fatalf("seed empty task: %v", err)
	}
	if _, err := port.SetEnabled(ctx, emptyKey, true); err != nil {
		t.Fatalf("enable empty task: %v", err)
	}
	emptyBinding := collectionBinding{
		Direction:  string(dirID),
		Tenure:     "tenure-2",
		Task:       string(task.TaskID),
		Generation: task.Generation,
	}
	emptyOp, err := okrPut(okrStateCollection, emptyKey, 0, []byte(emptyKey), emptyBinding)
	if err != nil {
		t.Fatalf("encode empty binding: %v", err)
	}
	if err := seed.commit(ctx, []modapi.RecordOperation{emptyOp}); err != nil {
		t.Fatalf("seed empty binding: %v", err)
	}

	// 3. Simulate a hub restart: construct a brand-new host and store backed by the same records.
	restarted := newOKRStore(records)
	restarted.now = func() time.Time { return base.Add(2 * time.Hour) }
	restarted.directions = directory
	restarted.directionLister = directory
	restarted.schedules = port
	restarted.owned = port
	restarted.lead = directory

	if err := restarted.reconcileCollections(ctx); err != nil {
		t.Fatalf("reconcile after restart: %v", err)
	}

	// The pre-existing legacy tenure binding under tenure-2 must be retired,
	// one direction-owned task must be armed for dir-alpha (following its active
	// cycle in "current"), and dir-beta (no active cycle) must never get a task.
	if port.enabled[emptyKey] {
		t.Fatalf("legacy binding task %q remained enabled after reconcile", emptyKey)
	}
	if len(port.retired) == 0 || port.retired[0].key != emptyKey {
		t.Fatalf("legacy binding was not retired: retired=%+v", port.retired)
	}
	alphaKey := directionCollectionKey(string(dirID))
	if !port.enabled[alphaKey] {
		t.Fatalf("direction-owned task %q was not armed for active cycle under historical tenure", alphaKey)
	}
	betaKey := directionCollectionKey(string(otherDirID))
	if _, ok := port.tasks[betaKey]; ok {
		t.Fatalf("direction without active cycle got a collection task: %+v", port.tasks[betaKey])
	}

	// 4. Register a fresh HTTP + MCP host after restart and verify every read path returns
	// the direction's existing cycle, controls and history when tenure_id is omitted.
	host := &customHost{
		mux:     http.NewServeMux(),
		records: records,
		todos:   &spyTodoPort{config: directory, governance: &okrConfirmGovernance{}},
	}
	if err := (Module{}).Register(host); err != nil {
		t.Fatalf("register restarted host: %v", err)
	}

	// Default HTTP board read (no tenure_id).
	rec := okrHTTP(t, host, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default board HTTP = %d %s", rec.Code, rec.Body.String())
	}
	var board okrwire.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
		t.Fatalf("decode board: %v", err)
	}
	if board.Cycle == nil || board.Cycle.Cycle.ID != "cycle-v1" {
		t.Fatalf("default board lost existing cycle after lead change + empty binding: tenure=%q cycle=%+v",
			board.TenureID, board.Cycle)
	}
	if !board.Controls.UIVisible || !board.Controls.TargetAccepted || !board.Controls.CollectionAuthorized || !board.Controls.AlertsSubscribed {
		t.Fatalf("default board lost controls after lead change: %+v", board.Controls)
	}

	// Default HTTP history read (no tenure_id).
	rec = okrHTTP(t, host, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/history", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default history HTTP = %d %s", rec.Code, rec.Body.String())
	}
	var hist okrwire.HistoryPage
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(hist.Cycles) != 1 || hist.Cycles[0].Cycle.ID != "cycle-v1" {
		t.Fatalf("default history lost cycles: %+v", hist.Cycles)
	}

	// Default MCP read (workspace_okr_get without tenure_id).
	toolRes, err := runOKRToolCall(t, host, "workspace_okr_get", modapi.ToolCall{Session: "lead-2"}, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(dirID),
	})
	if err != nil {
		t.Fatalf("workspace_okr_get: %v", err)
	}
	var mcpBoard okrwire.Board
	if err := json.Unmarshal([]byte(toolRes.Text), &mcpBoard); err != nil {
		t.Fatalf("decode MCP board: %v", err)
	}
	if mcpBoard.Cycle == nil || mcpBoard.Cycle.Cycle.ID != "cycle-v1" {
		t.Fatalf("MCP workspace_okr_get lost cycle: %+v", mcpBoard)
	}

	// 5. Current lead (lead-2) can keep writing to the existing cycle created under the earlier tenure.
	updateReq := okrCycleRequest(string(dirID), "", "cycle-v1", okrwire.CycleStatusActive)
	updateReq.ExpectedRevision = board.Cycle.Revision
	updateReq.Cycle.Title = "Updated by lead 2"
	updateReq.Series[0].ExpectedCadence = 24 * time.Hour
	if _, err := runOKRToolCall(t, host, "workspace_okr_cycle_save", modapi.ToolCall{Session: "lead-2"}, updateReq); err != nil {
		t.Fatalf("current lead could not edit existing cycle: %v", err)
	}

	// 6. Former lead (lead-1) and another direction's lead (lead-beta) are still forbidden.
	for _, unauthorized := range []modapi.WorkspaceSessionID{"lead-1", "lead-beta", ""} {
		_, err := runOKRToolCall(t, host, "workspace_okr_controls_set", modapi.ToolCall{Session: unauthorized}, okrwire.ControlsPatch{
			DirectionID: okrwire.DirectionID(dirID),
			UIVisible:   okrBool(false),
		})
		if !errors.Is(err, errOKRForbidden) {
			t.Fatalf("unauthorized session %q write err = %v, want forbidden", unauthorized, err)
		}
	}
}

// TestLegacyZeroCadenceSeriesExpiresByDefault reproduces #42208: a series stored
// without ExpectedCadence or StaleAfter must expire after the documented default
// instead of staying fresh forever.
func TestLegacyZeroCadenceSeriesExpiresByDefault(t *testing.T) {
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	state := okrwire.SeriesState{
		Series: okrwire.MetricSeries{
			ID:             "legacy-primary",
			MetricID:       "latency",
			EnvFingerprint: "linux-amd64",
			Role:           okrwire.SeriesPrimary,
		},
		LastMeasuredAt: base,
	}
	okrApplyFreshness(&state, true, base.Add(72*time.Hour))
	if state.FreshnessState != okrwire.FreshnessStale {
		t.Fatalf("legacy zero-cadence series after 72h: freshness = %q, want stale", state.FreshnessState)
	}
	if state.CollectionState != okrwire.CollectionOffline {
		t.Fatalf("legacy zero-cadence series after 72h: collection = %q, want offline", state.CollectionState)
	}
}

// TestMissingAndMigrationFallbackOmitCurrentAndNetChange reproduces #42208 and
// Android PR #41578 P2: without a usable current observation, current and
// net_change must be omitted in JSON instead of falling back to baseline and 0.
func TestMissingAndMigrationFallbackOmitCurrentAndNetChange(t *testing.T) {
	spec := okr.MetricSpec{
		ID:                "latency",
		DirectionID:       "dir-1",
		Title:             "Cold start P95",
		Unit:              "ms",
		Direction:         okr.LowerIsBetter,
		Baseline:          okrFloat(640),
		Target:            okrFloat(400),
		DefinitionVersion: "v1",
	}
	series := okr.MetricSeries{
		ID:              "primary",
		MetricID:        "latency",
		EnvFingerprint:  "linux-amd64",
		Role:            okr.SeriesPrimary,
		ExpectedCadence: 24 * time.Hour,
	}

	t.Run("no observations", func(t *testing.T) {
		res, err := okr.Reconcile(spec, series, nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(res.Reconciliation)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if _, hasCurrent := payload["current"]; hasCurrent {
			t.Fatalf("missing observation serialized current=%v in %s, want absent", payload["current"], raw)
		}
		if _, hasNetChange := payload["net_change"]; hasNetChange {
			t.Fatalf("missing observation serialized net_change=%v in %s, want absent", payload["net_change"], raw)
		}
		if payload["baseline"] != float64(640) {
			t.Fatalf("baseline = %v, want 640", payload["baseline"])
		}
	})

	t.Run("configured baseline plus first observation definition migration", func(t *testing.T) {
		order := uint64(1)
		migrated := okr.Observation{
			ID:                "obs-v2",
			SeriesID:          "primary",
			Value:             500,
			MeasuredAt:        time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
			EnvFingerprint:    "linux-amd64",
			MainlineOrder:     &order,
			Quality:           okr.QualityVerified,
			DefinitionVersion: "v2",
		}
		res, err := okr.Reconcile(spec, series, []okr.Observation{migrated})
		if err != nil {
			t.Fatal(err)
		}
		if res.MeasurementTrust != okr.MeasurementDefinitionChanged {
			t.Fatalf("trust = %q, want definition_changed", res.MeasurementTrust)
		}
		if res.CurrentObservationID != "" {
			t.Fatalf("current_observation_id = %q, want empty", res.CurrentObservationID)
		}
		raw, err := json.Marshal(res.Reconciliation)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if _, hasCurrent := payload["current"]; hasCurrent {
			t.Fatalf("migration fallback serialized current=%v in %s, want absent", payload["current"], raw)
		}
		if _, hasNetChange := payload["net_change"]; hasNetChange {
			t.Fatalf("migration fallback serialized net_change=%v in %s, want absent", payload["net_change"], raw)
		}
	})
}

// TestSeriesCadenceRequiredOnCreateEditAndRolloverNext verifies that new and
// edited series require a positive ExpectedCadence while legacy zero-cadence
// cycles remain readable, archivable via rollover, and expire by DefaultStaleAfter.
func TestSeriesCadenceRequiredOnCreateEditAndRolloverNext(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	store := newOKRStore(records)
	store.now = func() time.Time { return base }

	okrAuthorize(t, store, "dir-cad", "tenure-1")

	// 1. Creating a series without ExpectedCadence is rejected.
	noCadence := okrCycleRequest("dir-cad", "tenure-1", "cycle-bad", okrwire.CycleStatusActive)
	noCadence.Series[0].ExpectedCadence = 0
	if _, err := store.saveCycle(ctx, noCadence); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("create without cadence err = %v, want invalid", err)
	}

	// 2. Creating with positive ExpectedCadence succeeds; editing it back to 0 is rejected.
	valid := okrCycleRequest("dir-cad", "tenure-1", "cycle-ok", okrwire.CycleStatusActive)
	saved, err := store.saveCycle(ctx, valid)
	if err != nil {
		t.Fatalf("create with cadence: %v", err)
	}
	editZero := valid
	editZero.ExpectedRevision = saved.Revision
	editZero.Series[0].ExpectedCadence = 0
	if _, err := store.saveCycle(ctx, editZero); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("edit clearing cadence err = %v, want invalid", err)
	}

	// 3. Seed a legacy stored cycle with zero ExpectedCadence (as persisted before this change)
	// and verify it remains readable, expires after DefaultStaleAfter, and can still be archived.
	legacyDir := "dir-legacy-cad"
	okrAuthorize(t, store, legacyDir, "tenure-legacy")
	legacySnap := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-legacy", DirectionID: okrwire.DirectionID(legacyDir), TenureID: "tenure-legacy",
			Title: "Legacy cycle", Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: base, PeriodEnd: base.Add(7 * 24 * time.Hour), Revision: 1,
		},
		Metrics: []okrwire.MetricSpec{{
			ID: "latency", DirectionID: okrwire.DirectionID(legacyDir), Title: "Latency",
			Unit: "ms", Direction: okrwire.LowerIsBetter, Baseline: okrFloat(100), Target: okrFloat(80),
			DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64", Role: okrwire.SeriesPrimary,
		}},
		Revision:  1,
		UpdatedAt: base,
	}
	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(legacyDir, "tenure-legacy", "cycle-legacy"), 0,
		okrCycleSortKey(legacyDir, "tenure-legacy", legacySnap), legacySnap)
	if err != nil {
		t.Fatal(err)
	}
	ptrOp, err := okrPut(okrStateCollection, okrActiveKey(legacyDir, "tenure-legacy"), 0,
		okrActiveSortKey(legacyDir, "tenure-legacy"), okrActivePointer{
			DirectionID: okrwire.DirectionID(legacyDir), TenureID: "tenure-legacy",
			CycleID: "cycle-legacy", UpdatedAt: base,
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.commit(ctx, []modapi.RecordOperation{cycleOp, ptrOp}); err != nil {
		t.Fatal(err)
	}

	// Legacy cycle accepts an observation and expires once past DefaultStaleAfter (48h).
	obs := okrObservationRequest(legacyDir, "tenure-legacy", "cycle-legacy", "obs-legacy", "head-1", 1, 90)
	obs.Observation.MeasuredAt = base
	if _, err := store.recordObservation(ctx, obs); err != nil {
		t.Fatalf("record legacy observation: %v", err)
	}
	store.now = func() time.Time { return base.Add(okrwire.DefaultStaleAfter + time.Minute) }
	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(legacyDir)})
	if err != nil {
		t.Fatalf("read legacy board: %v", err)
	}
	if len(board.Metrics) != 1 || len(board.Metrics[0].Series) != 1 ||
		board.Metrics[0].Series[0].FreshnessState != okrwire.FreshnessStale {
		t.Fatalf("legacy board freshness = %+v, want stale after %v", board.Metrics, okrwire.DefaultStaleAfter)
	}

	// Archiving the legacy cycle via rollover must succeed even though its stored series had cadence 0.
	rolled, err := store.rollover(ctx, okrwire.RolloverRequest{
		DirectionID:      okrwire.DirectionID(legacyDir),
		CycleID:          "cycle-legacy",
		ExpectedRevision: 1,
		Action:           okrwire.RolloverArchiveOnly,
	})
	if err != nil || rolled.Archived == nil || rolled.Archived.Cycle.Status != okrwire.CycleStatusArchived {
		t.Fatalf("archive legacy cycle = %+v err=%v", rolled, err)
	}
}

// TestOldClientDecodesOmittedCurrentAndNetChange verifies wire compatibility:
// an older client decoding non-pointer float64 fields decodes cleanly when the
// new server omits current and net_change.
func TestOldClientDecodesOmittedCurrentAndNetChange(t *testing.T) {
	spec := okr.MetricSpec{
		ID: "latency", DirectionID: "dir-1", Title: "P95", Unit: "ms",
		Direction: okr.LowerIsBetter, Baseline: okrFloat(640), Target: okrFloat(400), DefinitionVersion: "v1",
	}
	series := okr.MetricSeries{
		ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64",
		Role: okr.SeriesPrimary, ExpectedCadence: 24 * time.Hour,
	}
	res, err := okr.Reconcile(spec, series, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res.Reconciliation)
	if err != nil {
		t.Fatal(err)
	}
	var legacyClient struct {
		Baseline         float64 `json:"baseline"`
		Current          float64 `json:"current"`
		NetChange        float64 `json:"net_change"`
		MeasurementTrust string  `json:"measurement_trust"`
	}
	if err := json.Unmarshal(raw, &legacyClient); err != nil {
		t.Fatalf("legacy client failed to decode %s: %v", raw, err)
	}
	if legacyClient.Baseline != 640 || legacyClient.Current != 0 || legacyClient.NetChange != 0 || legacyClient.MeasurementTrust != "missing" {
		t.Fatalf("unexpected legacy decode: %+v", legacyClient)
	}
}
