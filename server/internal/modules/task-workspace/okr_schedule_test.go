package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

type retireCall struct {
	key    string
	taskID modapi.OwnedScheduleID
}

type fakeSchedulePort struct {
	tasks      map[string]modapi.OwnedSchedule
	enabled    map[string]bool
	retired    []retireCall
	ensureErrs map[string]error
	setErrs    map[string]error
	setCalls   []bool
	setHook    func(key string, enabled bool) error
	inspectHook func(key string, cur *modapi.OwnedSchedule)

	consumers    map[string]modapi.ScheduleConsumer
	authorized   map[string]modapi.CollectorSpec
	runPayload   json.RawMessage
	runErr       error
	runUnknown   bool
	busy         bool
	runCalls     []fakeManualRun
	eventCalls   []fakeEventRun
	inspects     int
	authorizeErr error

	// holdAfterDispatch is closed once the consumer has accepted admission;
	// RunOwnedManual/RunOwnedEvent block until releaseArtifact is closed,
	// letting tests observe the durable execution state without sleeping.
	holdAfterDispatch chan struct{}
	releaseArtifact   chan struct{}
}

type fakeManualRun struct {
	key       string
	requestID string
	runID     string
}

type fakeEventRun struct {
	key       string
	eventKey  string
	eventName string
	runID     string
}

func newFakeSchedulePort() *fakeSchedulePort {
	return &fakeSchedulePort{
		tasks:      map[string]modapi.OwnedSchedule{},
		enabled:    map[string]bool{},
		ensureErrs: map[string]error{},
		setErrs:    map[string]error{},
		consumers:  map[string]modapi.ScheduleConsumer{},
		authorized: map[string]modapi.CollectorSpec{},
	}
}

func (p *fakeSchedulePort) RegisterSlot(slot string, consumer modapi.ScheduleConsumer) error {
	p.consumers[slot] = consumer
	return nil
}

func (p *fakeSchedulePort) EnsureTask(_ context.Context, spec modapi.OwnedTaskSpec) (modapi.OwnedSchedule, error) {
	if err := p.ensureErrs[spec.Key]; err != nil {
		return modapi.OwnedSchedule{}, err
	}
	if cur, ok := p.tasks[spec.Key]; ok {
		return cur, nil
	}
	cur := modapi.OwnedSchedule{
		OwnerKey: spec.Key, TaskID: modapi.OwnedScheduleID("task-" + spec.Key),
		Generation: 1, Activation: 1, Approved: true, Enabled: false,
	}
	p.tasks[spec.Key] = cur
	return cur, nil
}

func (p *fakeSchedulePort) Inspect(_ context.Context, key string) (modapi.OwnedSchedule, error) {
	p.inspects++
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	cur.Enabled = p.enabled[key]
	if p.inspectHook != nil {
		p.inspectHook(key, &cur)
	}
	return cur, nil
}

func (p *fakeSchedulePort) SetEnabled(_ context.Context, key string, enabled bool) (modapi.OwnedSchedule, error) {
	p.setCalls = append(p.setCalls, enabled)
	if p.setHook != nil {
		if err := p.setHook(key, enabled); err != nil {
			return modapi.OwnedSchedule{}, err
		}
	}
	if err := p.setErrs[key]; err != nil {
		return modapi.OwnedSchedule{}, err
	}
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = enabled
	cur.Enabled = enabled
	p.tasks[key] = cur
	return cur, nil
}

func (p *fakeSchedulePort) Retire(_ context.Context, key string, taskID modapi.OwnedScheduleID) error {
	cur, ok := p.tasks[key]
	if !ok || cur.TaskID != taskID {
		return modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = false
	cur.Enabled = false
	p.tasks[key] = cur
	p.retired = append(p.retired, retireCall{key: key, taskID: taskID})
	return nil
}

func (p *fakeSchedulePort) AuthorizeCollector(_ context.Context, key string, spec modapi.CollectorSpec) (modapi.OwnedSchedule, error) {
	if p.authorizeErr != nil {
		return modapi.OwnedSchedule{}, p.authorizeErr
	}
	cur, ok := p.tasks[key]
	if !ok {
		cur = modapi.OwnedSchedule{OwnerKey: key, TaskID: modapi.OwnedScheduleID("task-" + key), Generation: 1, Activation: 1, Approved: true}
	}
	cur.Collector = modapi.CollectorGrant{
		Approved:    true,
		AllowManual: spec.AllowManual,
		Consumer:    okrCollectionSlot,
		Generation:  cur.Generation,
		Manifest:    spec.Manifest,
	}
	p.tasks[key] = cur
	p.authorized[key] = spec
	return cur, nil
}

func (p *fakeSchedulePort) RunOwnedManual(ctx context.Context, key, requestID string) (modapi.OwnedManualRun, error) {
	if p.busy {
		return modapi.OwnedManualRun{RunID: modapi.ScheduleRunID("run-busy")}, modapi.ErrOwnedRunBusy
	}
	runID := "run-" + requestID
	p.runCalls = append(p.runCalls, fakeManualRun{key: key, requestID: requestID, runID: runID})
	occurrence := modapi.ScheduleOccurrence{
		OwnerKey:  key,
		TaskID:    modapi.OwnedScheduleID(p.tasks[key].TaskID),
		RunID:     modapi.ScheduleRunID(runID),
		RequestID: modapi.ManualRequestID(requestID),
	}
	if err := p.executeOccurrence(ctx, occurrence); err != nil {
		return modapi.OwnedManualRun{RunID: occurrence.RunID}, err
	}
	return modapi.OwnedManualRun{RunID: occurrence.RunID, Unknown: p.runUnknown}, nil
}

func (p *fakeSchedulePort) RunOwnedEvent(ctx context.Context, key, eventKey, eventName string, _ time.Time) (modapi.OwnedEventRun, error) {
	if p.busy {
		return modapi.OwnedEventRun{RunID: modapi.ScheduleRunID("run-busy")}, modapi.ErrOwnedRunBusy
	}
	runID := "run-" + eventKey
	p.eventCalls = append(p.eventCalls, fakeEventRun{key: key, eventKey: eventKey, eventName: eventName, runID: runID})
	occurrence := modapi.ScheduleOccurrence{
		OwnerKey: key,
		TaskID:   modapi.OwnedScheduleID(p.tasks[key].TaskID),
		RunID:    modapi.ScheduleRunID(runID),
		EventKey: eventKey,
	}
	if err := p.executeOccurrence(ctx, occurrence); err != nil {
		return modapi.OwnedEventRun{RunID: occurrence.RunID}, err
	}
	return modapi.OwnedEventRun{RunID: occurrence.RunID, Unknown: p.runUnknown}, nil
}

func (p *fakeSchedulePort) executeOccurrence(ctx context.Context, occurrence modapi.ScheduleOccurrence) error {
	consumer, ok := p.consumers[okrCollectionSlot]
	if !ok {
		return modapi.ErrScheduleUnavailable
	}
	if err := consumer.DispatchSchedule(ctx, occurrence); err != nil {
		return err
	}
	if p.holdAfterDispatch != nil {
		close(p.holdAfterDispatch)
		select {
		case <-p.releaseArtifact:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.runErr != nil {
		return p.runErr
	}
	if p.runPayload != nil {
		artifact, ok := consumer.(modapi.ScheduleArtifactConsumer)
		if !ok {
			return modapi.ErrScheduleUnavailable
		}
		if err := artifact.DispatchArtifact(ctx, occurrence, p.runPayload); err != nil {
			return err
		}
	}
	return nil
}

type reconcileDirectionLister struct {
	seat    modapi.WorkspaceDirection
	dirs    []modapi.WorkspaceDirection
	dirErr  error
	listErr error
}

func (l *reconcileDirectionLister) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	if l.dirErr != nil {
		return modapi.WorkspaceDirection{}, l.dirErr
	}
	for _, d := range l.dirs {
		if string(d.ID) == string(id) {
			return d, nil
		}
	}
	return l.seat, nil
}

func (l *reconcileDirectionLister) Directions(context.Context) ([]modapi.WorkspaceDirection, error) {
	if l.listErr != nil {
		return nil, l.listErr
	}
	return l.dirs, nil
}

func reconcileFixture(t *testing.T, status okrwire.CycleStatus) (*okrStore, *fakeSchedulePort, *reconcileDirectionLister, collectionBinding) {
	t.Helper()
	s, _, b := collectionStore(t, status)
	port := newFakeSchedulePort()
	lister := &reconcileDirectionLister{dirs: []modapi.WorkspaceDirection{{
		ID: modapi.WorkspaceDirectionID(b.Direction), TenureID: testScopeTenure,
	}}}
	s.directions = lister
	s.directionLister = lister
	s.schedules = port
	s.owned = port
	if err := port.RegisterSlot(okrCollectionSlot, s); err != nil {
		t.Fatal(err)
	}
	return s, port, lister, b
}

func TestReconcileBindsBeforeArming(t *testing.T) {
	ctx := t.Context()
	s, port, _, b := reconcileFixture(t, okrwire.CycleStatusActive)

	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)
	cur, err := port.Inspect(ctx, key)
	if err != nil || !cur.Enabled {
		t.Fatalf("task not armed: %+v err=%v", cur, err)
	}
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil || record == nil {
		t.Fatalf("reverse binding missing: %v", err)
	}
	stored, err := okrDecode[collectionBinding](record)
	if err != nil || stored.Task != string(cur.TaskID) || stored.Generation != cur.Generation {
		t.Fatalf("binding %+v does not match task %+v", stored, cur)
	}

	// A second sweep is idempotent and does not replay or toggle.
	before := cur.TaskID
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	again, _ := port.Inspect(ctx, key)
	if again.TaskID != before || !again.Enabled {
		t.Fatalf("second sweep changed task: %+v", again)
	}
}

// TestProofRestampPreservesBindingSortKey guards the authorization CAS: the
// proof update must keep the "b/" sort index so reconcileCollections still
// discovers the binding and does not disarm its task as an unknown direction.
func TestProofRestampPreservesBindingSortKey(t *testing.T) {
	ctx := t.Context()
	s, port, _, _ := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey("direction")
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil || record == nil {
		t.Fatalf("binding missing before proof restamp: %v", err)
	}
	binding, err := okrDecode[collectionBinding](record)
	if err != nil {
		t.Fatal(err)
	}
	before, err := port.Inspect(ctx, key)
	if err != nil || !before.Enabled {
		t.Fatalf("task should be armed before restamp: %+v err=%v", before, err)
	}

	// Production re-authorization re-stamps the proof through the CAS path.
	view, err := s.activeCollectionCycle(ctx, binding.Direction, testScopeTenure)
	if err != nil {
		t.Fatal(err)
	}
	manifest := testApprovedManifestFor(t, view.snapshot.Measurement)
	if err := s.stampCollectionProof(ctx, binding, view, manifest); err != nil {
		t.Fatalf("stamp proof: %v", err)
	}

	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc,
		[]byte("b/"), okrPrefixEnd([]byte("b/")))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i := range records {
		if string(records[i].Key) == string(okrKey(key)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("proof update moved binding out of the b/ scan range: %d records", len(records))
	}

	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("sweep after proof restamp failed: %v", err)
	}
	after, err := port.Inspect(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Enabled {
		t.Fatalf("reconcile disabled the armed task after proof restamp: %+v", after)
	}
	if after.TaskID != before.TaskID || after.Generation != before.Generation {
		t.Fatalf("task identity changed: before=%+v after=%+v", before, after)
	}
}

func TestReconcileDoesNotArmWithoutGrant(t *testing.T) {
	ctx := t.Context()
	s, port, _, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if _, err := s.setControls(ctx, okrwire.ControlsPatch{
		DirectionID: okrwire.DirectionID(b.Direction), TenureID: testScopeTenure,
		CollectionAuthorized: okrBool(false),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)
	cur, err := port.Inspect(ctx, key)
	if err != nil || cur.Enabled {
		t.Fatalf("task armed without collection grant: %+v err=%v", cur, err)
	}
}

func TestReconcileSkipsTaskWithoutMeasurementAndRearmsAfterDefinition(t *testing.T) {
	ctx := t.Context()
	s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
	key := directionCollectionKey(b.Direction)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := port.Inspect(ctx, key)
	if err != nil || !first.Enabled {
		t.Fatalf("measured cycle task not armed: %+v err=%v", first, err)
	}

	other := modapi.WorkspaceDirectionID("other-no-measurement")
	otherTenure := testScopeTenure
	okrAuthorize(t, s, string(other), otherTenure)
	otherReq := okrCycleRequest(string(other), otherTenure, "other-cycle", okrwire.CycleStatusActive)
	if _, err := s.saveCycle(ctx, otherReq); err != nil {
		t.Fatalf("save cycle without measurement: %v", err)
	}
	lister.dirs = append(lister.dirs, modapi.WorkspaceDirection{
		ID: other, TenureID: modapi.WorkspaceTenureID(otherTenure),
	})
	otherKey := directionCollectionKey(string(other))

	cycle, _, err := s.cycle(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || cycle.Cycle.ID == "" {
		t.Fatalf("load cycle: %v", err)
	}
	measurement := cycle.Measurement
	setCycleMeasurement := func(def *okrwire.MeasurementDefinition) {
		t.Helper()
		snapshot, cycleRecord, err := s.cycle(ctx, b.Direction, testScopeTenure, "cycle")
		if err != nil || cycleRecord == nil {
			t.Fatalf("reload cycle: %v", err)
		}
		snapshot.Measurement = def
		op, err := okrPut(okrStateCollection, okrCycleKey(b.Direction, testScopeTenure, "cycle"),
			revisionOf(cycleRecord), okrCycleSortKey(b.Direction, testScopeTenure, snapshot), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			t.Fatal(err)
		}
	}

	setCycleMeasurement(nil)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	if cur, ok := port.tasks[otherKey]; ok {
		t.Fatalf("direction without measurement created task %+v", cur)
	}
	if len(port.retired) != 1 || port.retired[0].key != key {
		t.Fatalf("existing task not retired: %+v", port.retired)
	}
	if port.enabled[key] {
		t.Fatal("task stayed enabled after measurement definition was removed")
	}

	setCycleMeasurement(measurement)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := port.Inspect(ctx, key)
	if err != nil || !restored.Enabled {
		t.Fatalf("task not rearmed after measurement definition: %+v err=%v", restored, err)
	}
	if restored.TaskID != first.TaskID {
		t.Fatalf("task id changed: before=%s after=%s", first.TaskID, restored.TaskID)
	}
	if _, ok := port.tasks[otherKey]; ok {
		t.Fatalf("direction without measurement still got a task after another direction rearmed: %+v", port.tasks[otherKey])
	}
}

func TestReconcileRetiresEndedTenureByExactIdentity(t *testing.T) {
	ctx := t.Context()
	s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)
	taskID := port.tasks[key].TaskID

	ended := lister.dirs[0]
	ended.EndedAt = time.Unix(100, 0).UTC()
	lister.dirs[0] = ended
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	if len(port.retired) != 1 || port.retired[0].key != key || port.retired[0].taskID != taskID {
		t.Fatalf("retirements = %+v, want exact %s/%s", port.retired, key, taskID)
	}
	if port.enabled[key] {
		t.Fatal("ended direction task stayed enabled")
	}
}

func TestReconcileContinuesAfterPartialFailure(t *testing.T) {
	ctx := t.Context()
	s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
	other := modapi.WorkspaceDirection{ID: "other-dir", TenureID: "other-term"}
	lister.dirs = append(lister.dirs, other)
	okrAuthorize(t, s, string(other.ID), string(other.TenureID))
	otherReq := okrCycleRequest(string(other.ID), string(other.TenureID), "other-cycle", okrwire.CycleStatusActive)
	otherReq.Measurement = testMeasurementForMetrics(otherReq.Metrics)
	if _, err := s.saveCycle(ctx, otherReq); err != nil {
		t.Fatal(err)
	}
	otherKey := directionCollectionKey(string(other.ID))
	port.ensureErrs[otherKey] = errors.New("store unavailable")

	err := s.reconcileCollections(ctx)
	if err == nil {
		t.Fatal("partial failure must be reported")
	}
	if !errors.Is(err, port.ensureErrs[otherKey]) {
		t.Fatalf("unexpected join: %v", err)
	}
	// The healthy direction was still bound and armed.
	key := directionCollectionKey(b.Direction)
	cur, inspectErr := port.Inspect(ctx, key)
	if inspectErr != nil || !cur.Enabled {
		t.Fatalf("healthy direction not reconciled: %+v %v", cur, inspectErr)
	}
}

func TestReconcileDoesNotRetireOnTransientDirectionLookupError(t *testing.T) {
	ctx := t.Context()
	s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)
	origTaskID := port.tasks[key].TaskID
	if !port.enabled[key] {
		t.Fatal("precondition: task should be armed")
	}

	// A transient direction directory outage must fail the sweep without retiring
	// or disarming the live direction's owned task.
	transient := errors.New("direction directory transiently unavailable")
	lister.dirErr = transient
	lister.listErr = transient
	err := s.reconcileCollections(ctx)
	if !errors.Is(err, transient) {
		t.Fatalf("transient outage err = %v, want %v", err, transient)
	}
	if len(port.retired) != 0 {
		t.Fatalf("transient outage retired active task: %+v", port.retired)
	}
	if !port.enabled[key] {
		t.Fatal("transient outage disarmed active task")
	}

	// Context cancellation on a direction-reader-only store must also preserve the task.
	lister.dirErr = context.Canceled
	lister.listErr = nil
	savedLister := s.directionLister
	s.directionLister = nil
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	err = s.reconcileCollections(cancelCtx)
	s.directionLister = savedLister
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled sweep err = %v, want context.Canceled", err)
	}
	if len(port.retired) != 0 || !port.enabled[key] {
		t.Fatalf("canceled sweep retired/disarmed active task: retired=%+v enabled=%v", port.retired, port.enabled[key])
	}

	// After recovery, the same task remains armed.
	lister.dirErr = nil
	lister.listErr = nil
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("recovered sweep: %v", err)
	}
	if len(port.retired) != 0 || !port.enabled[key] || port.tasks[key].TaskID != origTaskID {
		t.Fatalf("recovered task altered: retired=%+v task=%+v", port.retired, port.tasks[key])
	}

	// A genuinely vanished direction (absent from a healthy Directions snapshot) is retired.
	lister.dirs = nil
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("vanished direction sweep: %v", err)
	}
	if len(port.retired) != 1 || port.retired[0].key != key || port.retired[0].taskID != origTaskID {
		t.Fatalf("vanished direction retirements = %+v, want %s/%s", port.retired, key, origTaskID)
	}
}

func TestReconcileDoesNotTransientlyArmUnapprovedTaskAndPropagatesDisarmError(t *testing.T) {
	ctx := t.Context()
	s, port, _, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)

	// Revoke owner approval and disarm the task. Subsequent sweeps must never
	// transiently call SetEnabled(true) before discovering !cur.Approved.
	cur := port.tasks[key]
	cur.Approved = false
	cur.Enabled = false
	port.tasks[key] = cur
	port.enabled[key] = false
	port.setCalls = nil

	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatalf("reconcile unapproved task: %v", err)
	}
	for _, enabled := range port.setCalls {
		if enabled {
			t.Fatalf("reconcile transiently armed an unapproved task: setCalls=%v", port.setCalls)
		}
	}
	if port.enabled[key] {
		t.Fatal("unapproved task ended up armed")
	}

	// If approval is revoked concurrently between EnsureTask and admitCollection,
	// a failure while disarming must be returned rather than silently swallowed.
	cur.Approved = true
	cur.Enabled = false
	port.tasks[key] = cur
	port.enabled[key] = false
	disarmErr := errors.New("scheduler store unavailable on disarm")
	port.inspectHook = func(k string, out *modapi.OwnedSchedule) {
		if k == key {
			out.Approved = false
		}
	}
	port.setHook = func(k string, enabled bool) error {
		if k == key && !enabled {
			return disarmErr
		}
		return nil
	}
	err := s.reconcileCollections(ctx)
	if !errors.Is(err, disarmErr) {
		t.Fatalf("failed rollback disarm err = %v, want %v", err, disarmErr)
	}
}

func TestRapidReconcileTransientFailureAndApprovalInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
		key := directionCollectionKey(b.Direction)
		if err := s.reconcileCollections(ctx); err != nil {
			rt.Fatalf("initial reconcile: %v", err)
		}
		origTaskID := port.tasks[key].TaskID
		retired := false

		steps := rapid.IntRange(1, 18).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			action := rapid.IntRange(0, 4).Draw(rt, "action")
			switch action {
			case 0: // Transient directory outage: must never retire or disarm.
				if retired {
					continue
				}
				wasEnabled := port.enabled[key]
				transient := errors.New("transient store error")
				lister.dirErr = transient
				lister.listErr = transient
				err := s.reconcileCollections(ctx)
				lister.dirErr = nil
				lister.listErr = nil
				if !errors.Is(err, transient) {
					rt.Fatalf("transient outage returned %v, want transient error", err)
				}
				if len(port.retired) != 0 {
					rt.Fatalf("transient outage retired active task: %+v", port.retired)
				}
				if port.enabled[key] != wasEnabled {
					rt.Fatalf("transient outage flipped enabled %v -> %v", wasEnabled, port.enabled[key])
				}
			case 1: // Toggle owner approval and reconcile: unapproved tasks must never see SetEnabled(true).
				if retired {
					continue
				}
				approved := rapid.Bool().Draw(rt, "approved")
				cur := port.tasks[key]
				cur.Approved = approved
				port.tasks[key] = cur
				port.setCalls = nil
				if err := s.reconcileCollections(ctx); err != nil {
					rt.Fatalf("approval toggle reconcile: %v", err)
				}
				if !approved {
					for _, enabled := range port.setCalls {
						if enabled {
							rt.Fatalf("unapproved task transiently armed: setCalls=%v", port.setCalls)
						}
					}
					if port.enabled[key] {
						rt.Fatal("unapproved task remained enabled")
					}
				}
			case 2: // Toggle collection authorization grant.
				if retired {
					continue
				}
				auth := rapid.Bool().Draw(rt, "authorized")
				if _, err := s.setControls(ctx, okrwire.ControlsPatch{
					DirectionID: okrwire.DirectionID(b.Direction), TenureID: testScopeTenure,
					CollectionAuthorized: okrBool(auth),
				}); err != nil {
					rt.Fatalf("setControls: %v", err)
				}
				if err := s.reconcileCollections(ctx); err != nil {
					rt.Fatalf("grant toggle reconcile: %v", err)
				}
				wantEnabled := auth && port.tasks[key].Approved
				if port.enabled[key] != wantEnabled {
					rt.Fatalf("after grant=%v approved=%v: enabled=%v want=%v", auth, port.tasks[key].Approved, port.enabled[key], wantEnabled)
				}
			case 3: // Healthy reconcile keeps task identity intact.
				if retired {
					continue
				}
				if err := s.reconcileCollections(ctx); err != nil {
					rt.Fatalf("healthy reconcile: %v", err)
				}
				if port.tasks[key].TaskID != origTaskID || len(port.retired) != 0 {
					rt.Fatalf("healthy reconcile altered/retired task: retired=%+v id=%s", port.retired, port.tasks[key].TaskID)
				}
			case 4: // End or vanish direction: must retire exact task on healthy sweep.
				if retired {
					continue
				}
				if rapid.Bool().Draw(rt, "vanish") {
					lister.dirs = nil
				} else {
					ended := lister.dirs[0]
					ended.EndedAt = time.Unix(200, 0).UTC()
					lister.dirs[0] = ended
				}
				if err := s.reconcileCollections(ctx); err != nil {
					rt.Fatalf("retire reconcile: %v", err)
				}
				if len(port.retired) != 1 || port.retired[0].taskID != origTaskID || port.enabled[key] {
					rt.Fatalf("expected retirement of %s, got retired=%+v enabled=%v", origTaskID, port.retired, port.enabled[key])
				}
				retired = true
			}
		}
	})
}
