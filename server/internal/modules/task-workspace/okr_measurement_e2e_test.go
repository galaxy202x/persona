package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// realScriptSchedulePort mirrors the core scheduled-script runner: it stores
// the owner-approved CollectorSpec (program + manifest + cadence) and executes
// the approved /bin/sh script directly in its declared directory under a clean
// POSIX environment (PATH=/usr/bin:/bin, LC_ALL=C) with no preinstalled node
// binary required.
type realScriptSchedulePort struct {
	*fakeSchedulePort
	approvedSpecs map[string]modapi.CollectorSpec
	lastCardText  string
}

func newRealScriptSchedulePort() *realScriptSchedulePort {
	return &realScriptSchedulePort{
		fakeSchedulePort: newFakeSchedulePort(),
		approvedSpecs:    map[string]modapi.CollectorSpec{},
	}
}

func (p *realScriptSchedulePort) AuthorizeCollector(ctx context.Context, key string, spec modapi.CollectorSpec) (modapi.OwnedSchedule, error) {
	p.lastCardText = "Declared measurement manifest:\n" + spec.Manifest + "\n\nScript:\n" + spec.Program.Source
	cur, err := p.fakeSchedulePort.AuthorizeCollector(ctx, key, spec)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	p.approvedSpecs[key] = spec
	return cur, nil
}

// runScheduled executes the approved script for key as a scheduled occurrence,
// exactly as the node runner does, and delivers the parsed JSON payload to the
// registered okr-collection slot consumer.
func (p *realScriptSchedulePort) runScheduled(ctx context.Context, key, runID string) error {
	cur, ok := p.tasks[key]
	if !ok || !p.enabled[key] || !cur.Approved || !cur.Collector.Approved {
		return modapi.ErrScheduleNotEligible
	}
	spec, ok := p.approvedSpecs[key]
	if !ok {
		return modapi.ErrScheduleNotEligible
	}
	consumer, ok := p.consumers[okrCollectionSlot]
	if !ok {
		return modapi.ErrScheduleUnavailable
	}
	occ := modapi.ScheduleOccurrence{
		OwnerKey: key,
		TaskID:   cur.TaskID,
		RunID:    modapi.ScheduleRunID(runID),
	}
	if err := consumer.DispatchSchedule(ctx, occ); err != nil {
		return err
	}
	payload, err := execPinnedScript(ctx, spec.Program)
	if err != nil {
		return err
	}
	artifact, ok := consumer.(modapi.ScheduleArtifactConsumer)
	if !ok {
		return modapi.ErrScheduleUnavailable
	}
	return artifact.DispatchArtifact(ctx, occ, payload)
}

func execPinnedScript(ctx context.Context, prog modapi.ScheduledScript) (json.RawMessage, error) {
	if prog.Interpreter != "/bin/sh" {
		return nil, errors.New("unsupported interpreter")
	}
	args := append([]string{"-s", "--"}, prog.Args...)
	cmd := exec.CommandContext(ctx, prog.Interpreter, args...)
	cmd.Dir = prog.Directory
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Stdin = strings.NewReader(prog.Source)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("script failed: " + err.Error() + ": " + stderr.String())
	}
	var envelope struct {
		Version int             `json:"version"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &envelope); err != nil {
		return nil, err
	}
	if envelope.Version != 1 || len(envelope.Payload) == 0 {
		return nil, errors.New("invalid json_v1 envelope")
	}
	return envelope.Payload, nil
}

// TestMeasurementDefinitionEndToEndDraftApproveRunIngestRender verifies the
// complete pipeline with zero preinstalled collector binary on the node:
//  1. Lead drafts a versioned MeasurementDefinition via workspace_okr_cycle_save.
//  2. Owner approves once via POST /okr/directions/{id}/collection/authorize;
//     the card text contains the full script and complete Manifest (including
//     the explicit script-declared read scope notice).
//  3. Scheduled run executes the real /bin/sh script against a temp directory,
//     emitting structured facts in json_v1 format.
//  4. Production resolveFactContract parses the approved Manifest (no test-only
//     provider), stores facts and derived observations, and reconciles metrics.
//  5. Lead publishes a table presentation via workspace_okr_presentation_publish
//     and GET /okr/directions/{id}?presentation=view renders status=active.
//  6. Mutating any part of the definition (script, read scope, columns,
//     reductions, or cadence) blocks execution until re-approved.
//  7. A failing script writes zero measurements.
func TestMeasurementDefinitionEndToEndDraftApproveRunIngestRender(t *testing.T) {
	ctx := t.Context()
	workDir := t.TempDir()
	// Seed three fixture files in the read-only target directory.
	fixture := "alpha migrated\nbeta core\ngamma migrated\n"
	if err := os.WriteFile(filepath.Join(workDir, "status.txt"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}

	records := newMemoryRecords()
	dirID := modapi.WorkspaceDirectionID("dir-e2e")
	directory := &leadChangeDirectory{
		dirs: map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{
			dirID: {ID: dirID, TenureID: "tenure-1", SessionID: "lead-1"},
		},
	}
	port := newRealScriptSchedulePort()
	host := &customHost{
		mux:       http.NewServeMux(),
		records:   records,
		todos:     &spyTodoPort{config: directory, governance: &okrConfirmGovernance{}},
		schedules: port,
	}
	if err := (Module{}).Register(host); err != nil {
		t.Fatalf("register module: %v", err)
	}

	// Enable target acceptance and collection authorization first.
	if _, err := runOKRToolCall(t, host, "workspace_okr_controls_set", modapi.ToolCall{Session: "lead-1"}, okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(dirID),
		UIVisible:            okrBool(true),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
	}); err != nil {
		t.Fatalf("set controls: %v", err)
	}

	scriptSource := `#!/bin/sh
set -eu
rows=""
first=1
while read -r name state; do
  [ -z "$name" ] && continue
  if [ "$first" -eq 0 ]; then rows="$rows,"; fi
  first=0
  rows="$rows{\"values\":{\"item\":{\"kind\":\"id\",\"id\":\"$name\"},\"stage\":{\"kind\":\"enum\",\"enum\":\"$state\"}}}"
done < status.txt
printf '{"version":1,"payload":{"source_ref":"script://status-audit","kind":"structured_report","measured_at":"2026-12-22T12:00:00Z","structured":{"schema_version":"audit-v1","rows":[%s],"provenance":{"kind":"script_measured","script_id":"self","approval_id":"self"}}}}\n' "$rows"
`

	now := time.Now().UTC().Truncate(time.Second)
	def := okrwire.MeasurementDefinition{
		Version:           "audit-v1",
		ExpectedCadence:   6 * time.Hour,
		DeclaredReadScope: []string{"status.txt"},
		Script: okrwire.MeasurementScript{
			Interpreter:    "/bin/sh",
			Source:         scriptSource,
			Directory:      workDir,
			TimeoutSeconds: 30,
		},
		FactSpec: okrwire.FactSpec{
			Version:      "audit-v1",
			RowKey:       "item",
			PopulationID: "modules",
			Columns: []okrwire.FactColumn{
				{ID: "item", Type: okrwire.FactColumnTypeID, Required: true},
				{ID: "stage", Type: okrwire.FactColumnEnum, Enum: []string{"core", "migrated"}, Required: true},
			},
			Reductions: []okrwire.MetricReduction{
				{
					ID: "migrated_count",
					Op: okrwire.MetricReductionCountMatch,
					Match: &okrwire.FactMatch{
						Column: "stage",
						Value:  okrwire.FactValue{Kind: okrwire.FactValueEnum, Enum: "migrated"},
					},
				},
			},
		},
	}

	// 1. Lead drafts the active cycle + versioned measurement definition via MCP.
	saveReq := okrwire.CycleSaveRequest{
		DirectionID: okrwire.DirectionID(dirID),
		Cycle: okrwire.Cycle{
			ID:          "cycle-1",
			Title:       "Migration Wave 1",
			Objective:   "Track migrated modules automatically",
			Phase:       okrwire.CyclePhaseTracking,
			Status:      okrwire.CycleStatusActive,
			PeriodStart: now.Add(-24 * time.Hour),
			PeriodEnd:   now.Add(14 * 24 * time.Hour),
		},
		Metrics: []okrwire.MetricSpec{{
			ID:                "migrated_count",
			Title:             "Migrated Modules",
			Unit:              "modules",
			Direction:         okrwire.HigherIsBetter,
			Baseline:          okrFloat(0),
			Target:            okrFloat(3),
			DefinitionVersion: "audit-v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID:              "primary",
			MetricID:        "migrated_count",
			EnvFingerprint:  "modules",
			Role:            okrwire.SeriesPrimary,
			ExpectedCadence: 6 * time.Hour,
		}},
		Measurement: &def,
	}
	saveRes, err := runOKRToolCall(t, host, "workspace_okr_cycle_save", modapi.ToolCall{Session: "lead-1"}, saveReq)
	if err != nil {
		t.Fatalf("workspace_okr_cycle_save: %v", err)
	}
	var savedSnap okrwire.CycleSnapshot
	if err := json.Unmarshal([]byte(saveRes.Text), &savedSnap); err != nil {
		t.Fatalf("decode saved cycle: %v", err)
	}

	// Before owner approval, scheduled run cannot execute.
	key := directionCollectionKey(string(dirID))
	if err := port.runScheduled(ctx, key, "run-before-approve"); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatalf("run before approval err = %v, want not eligible", err)
	}

	// 2. Owner approves once via the HTTP authorize route.
	rec := okrHTTP(t, host, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/collection/authorize", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize HTTP = %d %s", rec.Code, rec.Body.String())
	}
	spec := port.authorized[key]
	if spec.EveryMinutes != 360 {
		t.Fatalf("authorized EveryMinutes = %d, want 360 (6h)", spec.EveryMinutes)
	}
	if !strings.Contains(port.lastCardText, "Declared read scope (script-declared, not sandbox-enforced):") {
		t.Fatalf("approval card missing explicit non-sandbox read scope header:\n%s", port.lastCardText)
	}
	if !strings.Contains(port.lastCardText, "status.txt") || !strings.Contains(port.lastCardText, "migrated_count") || !strings.Contains(port.lastCardText, scriptSource) {
		t.Fatalf("approval card missing manifest details or full script:\n%s", port.lastCardText)
	}

	// 3 & 4. Scheduled run executes the real /bin/sh script, ingests facts under
	// the approved Manifest, and reconciles migrated_count = 2.
	if err := port.runScheduled(ctx, key, "run-1"); err != nil {
		t.Fatalf("scheduled run failed: %v", err)
	}

	// Verify reconciled metric value on the default board.
	rec = okrHTTP(t, host, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("board HTTP = %d %s", rec.Code, rec.Body.String())
	}
	var board okrwire.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
		t.Fatalf("decode board: %v", err)
	}
	if len(board.Metrics) != 1 || len(board.Metrics[0].Series) != 1 {
		t.Fatalf("board metrics = %+v", board.Metrics)
	}
	gotCurrent := board.Metrics[0].Series[0].Current
	if gotCurrent == nil || *gotCurrent != 2 {
		t.Fatalf("reconciled migrated_count = %v, want 2", gotCurrent)
	}

	// 5. Lead publishes presentation layout and HTTP view renders the real fixture rows.
	if _, err := runOKRToolCall(t, host, "workspace_okr_presentation_publish", modapi.ToolCall{Session: "lead-1"}, okrPresentationWriteArgs{
		DirectionID: string(dirID),
		Spec: okrwire.PresentationSpec{
			SchemaVersion: "audit-v1",
			Kind:          okrwire.PresentationTable,
			Columns:       []okrwire.PresentationColumnRef{{ID: "item"}, {ID: "stage"}},
		},
	}); err != nil {
		t.Fatalf("workspace_okr_presentation_publish: %v", err)
	}

	rec = okrHTTP(t, host, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"?presentation=view", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("presentation view HTTP = %d %s", rec.Code, rec.Body.String())
	}
	var viewBoard okrwire.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &viewBoard); err != nil {
		t.Fatalf("decode view board: %v", err)
	}
	if viewBoard.Presentation == nil || viewBoard.Presentation.Status != okrwire.PresentationActive {
		t.Fatalf("presentation = %+v, want active", viewBoard.Presentation)
	}
	if viewBoard.Presentation.TotalRows != 3 {
		t.Fatalf("total rows = %d, want 3", viewBoard.Presentation.TotalRows)
	}
	if _, err := modapi.ParseReadOnlyContextView(viewBoard.Presentation.View); err != nil {
		t.Fatalf("presentation view failed static admission: %v", err)
	}
	if !bytes.Contains(viewBoard.Presentation.View, []byte("alpha")) ||
		!bytes.Contains(viewBoard.Presentation.View, []byte("beta")) ||
		!bytes.Contains(viewBoard.Presentation.View, []byte("gamma")) {
		t.Fatalf("presentation view missing expected rows: %s", viewBoard.Presentation.View)
	}

	// 6. Any single change to script, declared_read_scope, columns, reductions, or
	// expected_cadence immediately invalidates approval until owner re-approves.
	rev := savedSnap.Revision
	for _, mutation := range []struct {
		name string
		edit func(*okrwire.MeasurementDefinition)
	}{
		{name: "script", edit: func(d *okrwire.MeasurementDefinition) { d.Script.Source += "# changed\n" }},
		{name: "read_scope", edit: func(d *okrwire.MeasurementDefinition) { d.DeclaredReadScope = []string{"status.txt", "README.md"} }},
		{name: "columns", edit: func(d *okrwire.MeasurementDefinition) {
			d.FactSpec.Columns = append(d.FactSpec.Columns, okrwire.FactColumn{ID: "notes", Type: okrwire.FactColumnTypeID})
		}},
		{name: "reductions", edit: func(d *okrwire.MeasurementDefinition) {
			d.FactSpec.Reductions = []okrwire.MetricReduction{{ID: "migrated_count", Op: okrwire.MetricReductionCount}}
		}},
		{name: "cadence", edit: func(d *okrwire.MeasurementDefinition) { d.ExpectedCadence = 12 * time.Hour }},
	} {
		t.Run("change_"+mutation.name+"_requires_reapproval", func(t *testing.T) {
			mutated := def
			mutated.DeclaredReadScope = append([]string(nil), def.DeclaredReadScope...)
			mutated.FactSpec.Columns = append([]okrwire.FactColumn(nil), def.FactSpec.Columns...)
			mutated.FactSpec.Reductions = append([]okrwire.MetricReduction(nil), def.FactSpec.Reductions...)
			mutation.edit(&mutated)

			// For script-only changes, the core scheduler's approval digest check
			// rejects execution because the drafted script differs from the
			// approved script; simulate that digest mismatch when only script changes.
			updateReq := saveReq
			updateReq.ExpectedRevision = rev
			updateReq.Measurement = &mutated
			res, err := runOKRToolCall(t, host, "workspace_okr_cycle_save", modapi.ToolCall{Session: "lead-1"}, updateReq)
			if err != nil {
				t.Fatalf("save mutated cycle: %v", err)
			}
			var nextSnap okrwire.CycleSnapshot
			if err := json.Unmarshal([]byte(res.Text), &nextSnap); err != nil {
				t.Fatal(err)
			}
			rev = nextSnap.Revision

			// Even without touching the scheduler's prior approval grant, changing
			// any part of the drafted measurement definition (script, read scope,
			// columns, reductions, or cadence) causes verifyCollectionProof to
			// reject scheduled and manual runs until the owner re-approves.
			if err := port.runScheduled(ctx, key, "run-blocked-"+mutation.name); !errors.Is(err, modapi.ErrScheduleNotEligible) {
				t.Fatalf("mutation %q was NOT blocked before re-approval: err=%v", mutation.name, err)
			}
			// Manual run is also blocked.
			runRec := okrHTTP(t, host, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/collection/run", `{"request_id":"blocked-`+mutation.name+`"}`)
			if runRec.Code == http.StatusOK {
				t.Fatalf("manual run succeeded after unapproved %q mutation: %s", mutation.name, runRec.Body.String())
			}

			// Re-approve restores execution cleanly.
			reAuth := okrHTTP(t, host, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/collection/authorize", "")
			if reAuth.Code != http.StatusOK {
				t.Fatalf("re-authorize after %q HTTP=%d %s", mutation.name, reAuth.Code, reAuth.Body.String())
			}
		})
	}

	// 7. A failing script writes zero new measurements.
	failingDef := def
	failingDef.Script.Source = "#!/bin/sh\nexit 1\n"
	failReq := saveReq
	failReq.ExpectedRevision = rev
	failReq.Measurement = &failingDef
	if _, err := runOKRToolCall(t, host, "workspace_okr_cycle_save", modapi.ToolCall{Session: "lead-1"}, failReq); err != nil {
		t.Fatalf("save failing script: %v", err)
	}
	if reAuth := okrHTTP(t, host, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/collection/authorize", ""); reAuth.Code != http.StatusOK {
		t.Fatalf("authorize failing script HTTP=%d %s", reAuth.Code, reAuth.Body.String())
	}
	beforeObs, err := records.Scan(ctx, modapi.RecordScanQuery{
		Collection: okrObservationCollection, Order: modapi.RecordScanSortAsc, Limit: modapi.RecordScanLimit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := port.runScheduled(ctx, key, "run-fail"); err == nil {
		t.Fatal("failing script unexpectedly succeeded")
	}
	afterObs, err := records.Scan(ctx, modapi.RecordScanQuery{
		Collection: okrObservationCollection, Order: modapi.RecordScanSortAsc, Limit: modapi.RecordScanLimit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterObs.Records) != len(beforeObs.Records) {
		t.Fatalf("failing script wrote observations: before=%d after=%d", len(beforeObs.Records), len(afterObs.Records))
	}
}

// TestHistoricalTenureCollectionSurvivesLeadRotationWithoutReapproval verifies
// PR 1 (#42231) P2 fix #1:
//   - An active cycle lives under historical tenure "current" while the live lead
//     is "tenure-2".
//   - Reconcile binds one direction-owned task following resolveTenure, retiring
//     any legacy tenure-scoped binding.
//   - Authorize, scheduled run, manual run, and merge-event run all succeed.
//   - Rotating the lead to "tenure-3" keeps the existing approval valid across
//     scheduled, manual, and merge-event runs with NO re-approval, while former
//     leads lose MCP write authority immediately.
func TestHistoricalTenureCollectionSurvivesLeadRotationWithoutReapproval(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	dirID := modapi.WorkspaceDirectionID("dir-hist-rot")

	// Seed an active cycle + measurement definition under historical "current".
	seed := newOKRStore(records)
	seed.now = func() time.Time { return base }
	okrAuthorize(t, seed, string(dirID), okrInitialTenure)
	cycleReq := okrCycleRequest(string(dirID), okrInitialTenure, "cycle-hist", okrwire.CycleStatusActive)
	cycleReq.Measurement = testMeasurementForMetrics(cycleReq.Metrics)
	if _, err := seed.saveCycle(ctx, cycleReq); err != nil {
		t.Fatalf("seed historical cycle: %v", err)
	}

	directory := &leadChangeDirectory{
		dirs: map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{
			dirID: {ID: dirID, TenureID: "tenure-2", SessionID: "lead-2"},
		},
	}
	port := newFakeSchedulePort()
	s := newOKRStore(records)
	s.now = func() time.Time { return base }
	s.directions = directory
	s.directionLister = directory
	s.schedules = port
	s.owned = port
	s.lead = directory
	if err := port.RegisterSlot(okrCollectionSlot, s); err != nil {
		t.Fatal(err)
	}

	// Reconcile follows the resolved "current" scope even though live lead is "tenure-2".
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	key := directionCollectionKey(string(dirID))
	cur, err := port.Inspect(ctx, key)
	if err != nil || !cur.Enabled {
		t.Fatalf("direction-owned task not armed: %+v err=%v", cur, err)
	}

	// Authorize under tenure-2 (cycle lives in "current").
	view, err := s.authorizeCollection(ctx, string(dirID), "")
	if err != nil || !view.ManualAllowed || view.State != okrwire.BindingLive {
		t.Fatalf("authorize = %+v err=%v", view, err)
	}
	// Grant merge event on the same approved schedule.
	cur = port.tasks[key]
	cur.GrantedEvent = mergeCollectionEvent
	cur.EventSince = base.Add(-time.Hour)
	port.tasks[key] = cur

	proof := mergeCandidateForTest(s).proof
	proof.MergedAt = base.Add(-time.Minute)
	deliveryAdapter := &fakeMergeDeliveryPort{
		found:     true,
		echoProof: true,
		delivery: modapi.WorkspaceMergeDelivery{
			TodoID: "todo-rot",
			Proof:  proof,
			Lineage: []modapi.WorkspaceMergeLineage{{
				Direction: dirID,
				Tenure:    "tenure-2",
			}},
		},
	}
	s.delivery = deliveryAdapter
	port.runPayload = manualPayload(t, s)

	// Scheduled, manual, and merge runs all succeed under tenure-2.
	occ := modapi.ScheduleOccurrence{OwnerKey: key, TaskID: cur.TaskID, RunID: "sched-t2"}
	if err := s.DispatchSchedule(ctx, occ); err != nil {
		t.Fatalf("scheduled dispatch under tenure-2: %v", err)
	}
	if err := s.DispatchArtifact(ctx, occ, port.runPayload); err != nil {
		t.Fatalf("scheduled artifact under tenure-2: %v", err)
	}
	manualRes, err := s.runCollection(ctx, string(dirID), "", "manual-t2")
	if err != nil || manualRes.State != modapi.ManualStateCommitted {
		t.Fatalf("manual under tenure-2 = %+v err=%v", manualRes, err)
	}
	if err := s.HandleEvent(ctx, mergeEvent(t, proof, modapi.WorkspaceMergeLineage{Direction: dirID, Tenure: "tenure-2"})); err != nil {
		t.Fatalf("merge under tenure-2: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("merge event calls under tenure-2 = %d, want 1", len(port.eventCalls))
	}

	// Now rotate the lead to tenure-3 ("lead-3") WITHOUT re-approving!
	directory.dirs[dirID] = modapi.WorkspaceDirection{ID: dirID, TenureID: "tenure-3", SessionID: "lead-3"}
	deliveryAdapter.delivery.Lineage = []modapi.WorkspaceMergeLineage{{Direction: dirID, Tenure: "tenure-3"}}

	// Reconcile preserves the exact same direction-owned task without retirement or duplication.
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("reconcile after rotation: %v", err)
	}
	if len(port.retired) != 0 {
		t.Fatalf("lead rotation retired direction-owned task: %+v", port.retired)
	}
	if len(port.tasks) != 1 || !port.enabled[key] {
		t.Fatalf("tasks after rotation = %+v enabled=%+v", port.tasks, port.enabled)
	}

	// Scheduled, manual, and merge runs all continue to succeed without re-approval.
	occ3 := modapi.ScheduleOccurrence{OwnerKey: key, TaskID: cur.TaskID, RunID: "sched-t3"}
	if err := s.DispatchSchedule(ctx, occ3); err != nil {
		t.Fatalf("scheduled dispatch after rotation: %v", err)
	}
	if err := s.DispatchArtifact(ctx, occ3, port.runPayload); err != nil {
		t.Fatalf("scheduled artifact after rotation: %v", err)
	}
	manualRes3, err := s.runCollection(ctx, string(dirID), "", "manual-t3")
	if err != nil || manualRes3.State != modapi.ManualStateCommitted {
		t.Fatalf("manual after rotation = %+v err=%v", manualRes3, err)
	}
	proof3 := distinctMergeProof(proof, "99", base.Add(-30*time.Second))
	if err := s.HandleEvent(ctx, mergeEvent(t, proof3, modapi.WorkspaceMergeLineage{Direction: dirID, Tenure: "tenure-3"})); err != nil {
		t.Fatalf("merge after rotation: %v", err)
	}
	if len(port.eventCalls) != 2 {
		t.Fatalf("merge event calls after rotation = %d, want 2", len(port.eventCalls))
	}

	// Former lead ("lead-2") cannot write via MCP after rotation; new lead ("lead-3") can.
	if _, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: "lead-2"}, string(dirID), ""); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("former lead still authorized: %v", err)
	}
	if gotScope, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: "lead-3"}, string(dirID), ""); err != nil || string(gotScope) != okrInitialTenure {
		t.Fatalf("new lead auth = %q err=%v, want %q", gotScope, err, okrInitialTenure)
	}
}

// TestLegacyZeroCadenceRolloverStartNextOverHTTP verifies PR 1 (#42231) P2 fix #2:
// rolling over a legacy cycle whose series had ExpectedCadence==0 via HTTP
// archive_and_start_next normalizes the carried-over series to
// okrwire.DefaultExpectedCadence, while a brand-new series with zero cadence
// in next_cycle is still rejected with 400 Bad Request.
func TestLegacyZeroCadenceRolloverStartNextOverHTTP(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	dirID := modapi.WorkspaceDirectionID("dir-rollover-legacy")
	directory := &leadChangeDirectory{
		dirs: map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{
			dirID: {ID: dirID, TenureID: "tenure-1", SessionID: "lead-1"},
		},
	}

	// Seed a legacy stored active cycle with zero ExpectedCadence.
	seed := newOKRStore(records)
	seed.now = func() time.Time { return base }
	okrAuthorize(t, seed, string(dirID), "tenure-1")
	legacySnap := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-legacy", DirectionID: okrwire.DirectionID(dirID), TenureID: "tenure-1",
			Title: "Legacy Wave", Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: base, PeriodEnd: base.Add(7 * 24 * time.Hour), Revision: 1,
		},
		Metrics: []okrwire.MetricSpec{{
			ID: "latency", DirectionID: okrwire.DirectionID(dirID), Title: "Latency",
			Unit: "ms", Direction: okrwire.LowerIsBetter, Baseline: okrFloat(100), Target: okrFloat(80),
			DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64", Role: okrwire.SeriesPrimary,
			// Legacy zero ExpectedCadence as persisted before PR 1.
		}},
		Revision:  1,
		UpdatedAt: base,
	}
	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(string(dirID), "tenure-1", "cycle-legacy"), 0,
		okrCycleSortKey(string(dirID), "tenure-1", legacySnap), legacySnap)
	if err != nil {
		t.Fatal(err)
	}
	ptrOp, err := okrPut(okrStateCollection, okrActiveKey(string(dirID), "tenure-1"), 0,
		okrActiveSortKey(string(dirID), "tenure-1"), okrActivePointer{
			DirectionID: okrwire.DirectionID(dirID), TenureID: "tenure-1",
			CycleID: "cycle-legacy", UpdatedAt: base,
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.commit(ctx, []modapi.RecordOperation{cycleOp, ptrOp}); err != nil {
		t.Fatal(err)
	}

	host := &customHost{
		mux:     http.NewServeMux(),
		records: records,
		todos:   &spyTodoPort{config: directory, governance: &okrConfirmGovernance{}},
	}
	if err := (Module{}).Register(host); err != nil {
		t.Fatalf("register host: %v", err)
	}

	// 1. A brand-new series with ExpectedCadence==0 in next_cycle is still rejected with 400.
	badBody, err := json.Marshal(okrwire.RolloverRequest{
		ExpectedRevision: 1,
		Action:           okrwire.RolloverArchiveAndStartNext,
		NextCycle: &okrwire.CycleInput{
			Cycle: okrwire.Cycle{
				ID: "cycle-next-bad", Title: "Next Bad",
				Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
				PeriodStart: base.Add(7 * 24 * time.Hour), PeriodEnd: base.Add(14 * 24 * time.Hour),
			},
			Metrics: legacySnap.Metrics,
			Series: []okrwire.MetricSeries{
				{ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64", Role: okrwire.SeriesPrimary},
				{ID: "brand-new-zero", MetricID: "latency", EnvFingerprint: "darwin-arm64", Role: okrwire.SeriesControl},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	badRec := okrHTTP(t, host, http.MethodPost,
		modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/cycles/cycle-legacy/rollover", string(badBody))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("brand-new zero-cadence series HTTP = %d %s, want 400", badRec.Code, badRec.Body.String())
	}

	// 2. Carrying forward the legacy zero-cadence series unchanged (as the Web UI
	// does by copying cycleSnap.series into next_cycle) succeeds and applies
	// okrwire.DefaultExpectedCadence on the server.
	goodBody, err := json.Marshal(okrwire.RolloverRequest{
		ExpectedRevision: 1,
		Action:           okrwire.RolloverArchiveAndStartNext,
		NextCycle: &okrwire.CycleInput{
			Cycle: okrwire.Cycle{
				ID: "cycle-next", Title: "Next Wave",
				Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
				PeriodStart: base.Add(7 * 24 * time.Hour), PeriodEnd: base.Add(14 * 24 * time.Hour),
			},
			Metrics: legacySnap.Metrics,
			Series:  legacySnap.Series, // ExpectedCadence == 0 verbatim from legacy cycle
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	goodRec := okrHTTP(t, host, http.MethodPost,
		modapi.TaskWorkspacePath+"/okr/directions/"+string(dirID)+"/cycles/cycle-legacy/rollover", string(goodBody))
	if goodRec.Code != http.StatusOK {
		t.Fatalf("legacy rollover start_next HTTP = %d %s, want 200", goodRec.Code, goodRec.Body.String())
	}
	var rolled okrwire.RolloverResult
	if err := json.Unmarshal(goodRec.Body.Bytes(), &rolled); err != nil {
		t.Fatalf("decode rollover result: %v", err)
	}
	if rolled.Archived == nil || rolled.Archived.Cycle.Status != okrwire.CycleStatusArchived {
		t.Fatalf("archived = %+v", rolled.Archived)
	}
	if rolled.Next == nil || len(rolled.Next.Series) != 1 {
		t.Fatalf("next = %+v", rolled.Next)
	}
	if rolled.Next.Series[0].ExpectedCadence != okrwire.DefaultExpectedCadence {
		t.Fatalf("next series ExpectedCadence = %v, want %v", rolled.Next.Series[0].ExpectedCadence, okrwire.DefaultExpectedCadence)
	}
}

func sampleRolloverMeasurementDef() *okrwire.MeasurementDefinition {
	return &okrwire.MeasurementDefinition{
		Version:           "rollover-measure-v1",
		ExpectedCadence:   24 * time.Hour,
		DeclaredReadScope: []string{"inputs/module-classification.json"},
		Script: okrwire.MeasurementScript{
			Interpreter:    "/bin/sh",
			Source:         "#!/bin/sh\nprintf '{\"version\":1,\"payload\":{}}'\n",
			Directory:      "/workspace/repo",
			TimeoutSeconds: 30,
		},
		FactSpec: okrwire.FactSpec{
			Version:      "rollover-measure-v1",
			RowKey:       "module_id",
			PopulationID: "server_modules",
			Columns: []okrwire.FactColumn{
				{ID: "module_id", Type: okrwire.FactColumnTypeID, Required: true},
				{ID: "latency", Type: okrwire.FactColumnNumber, Unit: "ms", Required: true},
			},
			Reductions: []okrwire.MetricReduction{
				{ID: "latency", Op: okrwire.MetricReductionSum, Column: "latency"},
			},
		},
	}
}

func TestRolloverRequestNormalizeNextMeasurement(t *testing.T) {
	measurement := sampleRolloverMeasurementDef()

	// 1. Flat rollover with cycle fields + measurement preserves measurement.
	flat := okrwire.RolloverRequest{
		Action:      okrwire.RolloverArchiveAndStartNext,
		Cycle:       okrwire.Cycle{ID: "cycle-2", Title: "Wave 2"},
		Metrics:     []okrwire.MetricSpec{{ID: "latency"}},
		Series:      []okrwire.MetricSeries{{ID: "primary", MetricID: "latency"}},
		Measurement: measurement,
	}
	gotFlat := flat.NormalizeNext()
	if gotFlat == nil {
		t.Fatal("flat NormalizeNext() = nil, want non-nil")
	}
	if !reflect.DeepEqual(gotFlat.Measurement, measurement) {
		t.Fatalf("flat NormalizeNext().Measurement = %+v, want %+v", gotFlat.Measurement, measurement)
	}

	// 2. Flat rollover with ONLY measurement is still recognized as supplying a next cycle.
	onlyMeasurement := okrwire.RolloverRequest{
		Action:      okrwire.RolloverArchiveAndStartNext,
		Measurement: measurement,
	}
	gotOnly := onlyMeasurement.NormalizeNext()
	if gotOnly == nil {
		t.Fatal("measurement-only flat NormalizeNext() = nil, want non-nil")
	}
	if !reflect.DeepEqual(gotOnly.Measurement, measurement) {
		t.Fatalf("measurement-only NormalizeNext().Measurement = %+v, want %+v", gotOnly.Measurement, measurement)
	}

	// 3. Nested next_cycle / next / cycle shapes stay unchanged.
	nestedWith := &okrwire.CycleInput{
		Cycle:       okrwire.Cycle{ID: "cycle-nested", Title: "Nested"},
		Measurement: measurement,
	}
	if got := (okrwire.RolloverRequest{NextCycle: nestedWith}).NormalizeNext(); got != nestedWith {
		t.Fatalf("next_cycle NormalizeNext() = %+v, want %+v", got, nestedWith)
	}
	nestedWithout := &okrwire.CycleInput{Cycle: okrwire.Cycle{ID: "cycle-no-measure", Title: "No Measure"}}
	if got := (okrwire.RolloverRequest{NextCycle: nestedWithout, Measurement: measurement}).NormalizeNext(); got != nestedWithout || got.Measurement != nil {
		t.Fatalf("nested next_cycle should remain authoritative, got %+v", got)
	}

	// 4. Empty rollover request still returns nil.
	if got := (okrwire.RolloverRequest{Action: okrwire.RolloverArchiveAndStartNext}).NormalizeNext(); got != nil {
		t.Fatalf("empty NormalizeNext() = %+v, want nil", got)
	}
}

// TestRolloverPreservesMeasurementFlatAndNestedOverHTTPAndMCP verifies that
// archive_and_start_next preserves Measurement across flat HTTP, flat MCP
// (including tool schema declaration), and nested HTTP requests.
func TestRolloverPreservesMeasurementFlatAndNestedOverHTTPAndMCP(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	measurement := sampleRolloverMeasurementDef()

	seedActiveCycle := func(t *testing.T, dirID string) (*customHost, okrwire.CycleSnapshot) {
		t.Helper()
		records := newMemoryRecords()
		directory := &leadChangeDirectory{
			dirs: map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{
				modapi.WorkspaceDirectionID(dirID): {
					ID:        modapi.WorkspaceDirectionID(dirID),
					TenureID:  "tenure-1",
					SessionID: modapi.WorkspaceSessionID(dirID),
				},
			},
		}
		store := newOKRStore(records)
		store.now = func() time.Time { return base }
		okrAuthorize(t, store, dirID, "tenure-1")
		saved, err := store.saveCycle(ctx, okrwire.CycleSaveRequest{
			DirectionID: okrwire.DirectionID(dirID),
			TenureID:    "tenure-1",
			Cycle: okrwire.Cycle{
				ID: "cycle-1", Title: "Wave 1",
				Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
				PeriodStart: base, PeriodEnd: base.Add(7 * 24 * time.Hour),
			},
			Metrics: []okrwire.MetricSpec{{
				ID: "latency", DirectionID: okrwire.DirectionID(dirID), Title: "Latency",
				Unit: "ms", Direction: okrwire.LowerIsBetter, Baseline: okrFloat(100), Target: okrFloat(80),
				DefinitionVersion: "v1",
			}},
			Series: []okrwire.MetricSeries{{
				ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64",
				Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour,
			}},
		})
		if err != nil {
			t.Fatalf("seed cycle: %v", err)
		}
		host := &customHost{
			mux:     http.NewServeMux(),
			records: records,
			todos:   &spyTodoPort{config: directory, governance: &okrConfirmGovernance{}},
		}
		if err := (Module{}).Register(host); err != nil {
			t.Fatalf("register host: %v", err)
		}
		return host, saved.CycleSnapshot
	}

	// 1. Flat HTTP rollover preserves Measurement on the next cycle and persisted board.
	t.Run("flat_http", func(t *testing.T) {
		dirID := "dir-rollover-flat-http"
		host, seed := seedActiveCycle(t, dirID)

		body, err := json.Marshal(map[string]any{
			"expected_revision": 1,
			"action":            okrwire.RolloverArchiveAndStartNext,
			"id":                "cycle-2-flat-http",
			"title":             "Wave 2 Flat HTTP",
			"phase":             okrwire.CyclePhaseTracking,
			"status":            okrwire.CycleStatusActive,
			"period_start":      base.Add(7 * 24 * time.Hour),
			"period_end":        base.Add(14 * 24 * time.Hour),
			"metrics":           seed.Metrics,
			"series":            seed.Series,
			"measurement":       measurement,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := okrHTTP(t, host, http.MethodPost,
			modapi.TaskWorkspacePath+"/okr/directions/"+dirID+"/cycles/cycle-1/rollover", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("flat HTTP rollover = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var rolled okrwire.RolloverResult
		if err := json.Unmarshal(rec.Body.Bytes(), &rolled); err != nil {
			t.Fatalf("decode rollover result: %v", err)
		}
		if rolled.Next == nil || rolled.Next.Cycle.ID != "cycle-2-flat-http" {
			t.Fatalf("rolled.Next = %+v", rolled.Next)
		}
		if !reflect.DeepEqual(rolled.Next.Measurement, measurement) {
			t.Fatalf("flat HTTP next measurement = %+v, want %+v", rolled.Next.Measurement, measurement)
		}

		// Verify persisted state via GET board returns the identical measurement definition.
		boardRec := okrHTTP(t, host, http.MethodGet,
			modapi.TaskWorkspacePath+"/okr/directions/"+dirID, "")
		if boardRec.Code != http.StatusOK {
			t.Fatalf("GET board = %d %s", boardRec.Code, boardRec.Body.String())
		}
		var board okrwire.Board
		if err := json.Unmarshal(boardRec.Body.Bytes(), &board); err != nil {
			t.Fatalf("decode board: %v", err)
		}
		if board.Cycle == nil || !reflect.DeepEqual(board.Cycle.Measurement, measurement) {
			t.Fatalf("persisted board measurement = %+v, want %+v", board.Cycle, measurement)
		}
	})

	// 2. Flat MCP rollover preserves Measurement on the next cycle and persisted board.
	t.Run("flat_mcp", func(t *testing.T) {
		dirID := "dir-rollover-flat-mcp"
		host, seed := seedActiveCycle(t, dirID)

		text := runOKRTool(t, host, "workspace_okr_cycle_rollover", map[string]any{
			"direction_id":      dirID,
			"tenure_id":         "tenure-1",
			"cycle_id":          "cycle-1",
			"expected_revision": 1,
			"action":            okrwire.RolloverArchiveAndStartNext,
			"metrics":           seed.Metrics,
			"series":            seed.Series,
			"measurement":       measurement,
		})
		var rolled okrwire.RolloverResult
		if err := json.Unmarshal([]byte(text), &rolled); err != nil {
			t.Fatalf("decode MCP rollover result: %v (%s)", err, text)
		}
		if rolled.Next == nil || !reflect.DeepEqual(rolled.Next.Measurement, measurement) {
			t.Fatalf("flat MCP next measurement = %+v, want %+v", rolled.Next, measurement)
		}

		boardRec := okrHTTP(t, host, http.MethodGet,
			modapi.TaskWorkspacePath+"/okr/directions/"+dirID, "")
		if boardRec.Code != http.StatusOK {
			t.Fatalf("GET board after MCP rollover = %d %s", boardRec.Code, boardRec.Body.String())
		}
		var board okrwire.Board
		if err := json.Unmarshal(boardRec.Body.Bytes(), &board); err != nil {
			t.Fatalf("decode board after MCP rollover: %v", err)
		}
		if board.Cycle == nil || !reflect.DeepEqual(board.Cycle.Measurement, measurement) {
			t.Fatalf("persisted board measurement after MCP rollover = %+v, want %+v", board.Cycle, measurement)
		}
	})

	// 3. Nested HTTP rollover keeps its existing behavior (both with and without measurement).
	t.Run("nested_http", func(t *testing.T) {
		dirID := "dir-rollover-nested-http"
		host, seed := seedActiveCycle(t, dirID)

		body, err := json.Marshal(okrwire.RolloverRequest{
			ExpectedRevision: 1,
			Action:           okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{
				Cycle: okrwire.Cycle{
					ID: "cycle-2-nested", Title: "Wave 2 Nested",
					Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
					PeriodStart: base.Add(7 * 24 * time.Hour), PeriodEnd: base.Add(14 * 24 * time.Hour),
				},
				Metrics:     seed.Metrics,
				Series:      seed.Series,
				Measurement: measurement,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := okrHTTP(t, host, http.MethodPost,
			modapi.TaskWorkspacePath+"/okr/directions/"+dirID+"/cycles/cycle-1/rollover", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("nested HTTP rollover = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var rolled okrwire.RolloverResult
		if err := json.Unmarshal(rec.Body.Bytes(), &rolled); err != nil {
			t.Fatalf("decode nested rollover result: %v", err)
		}
		if rolled.Next == nil || !reflect.DeepEqual(rolled.Next.Measurement, measurement) {
			t.Fatalf("nested HTTP next measurement = %+v, want %+v", rolled.Next, measurement)
		}

		// A subsequent nested rollover without measurement clears it (unchanged behavior).
		bodyNoMeasure, err := json.Marshal(okrwire.RolloverRequest{
			ExpectedRevision: 1,
			Action:           okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{
				Cycle: okrwire.Cycle{
					ID: "cycle-3-nested-none", Title: "Wave 3 Nested None",
					Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
					PeriodStart: base.Add(14 * 24 * time.Hour), PeriodEnd: base.Add(21 * 24 * time.Hour),
				},
				Metrics: seed.Metrics,
				Series:  seed.Series,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		recNoMeasure := okrHTTP(t, host, http.MethodPost,
			modapi.TaskWorkspacePath+"/okr/directions/"+dirID+"/cycles/cycle-2-nested/rollover", string(bodyNoMeasure))
		if recNoMeasure.Code != http.StatusOK {
			t.Fatalf("nested HTTP rollover without measurement = %d %s, want 200", recNoMeasure.Code, recNoMeasure.Body.String())
		}
		var rolledNoMeasure okrwire.RolloverResult
		if err := json.Unmarshal(recNoMeasure.Body.Bytes(), &rolledNoMeasure); err != nil {
			t.Fatalf("decode nested rollover result: %v", err)
		}
		if rolledNoMeasure.Next == nil || rolledNoMeasure.Next.Measurement != nil {
			t.Fatalf("nested rollover without measurement got %+v, want nil measurement", rolledNoMeasure.Next)
		}
	})
}
