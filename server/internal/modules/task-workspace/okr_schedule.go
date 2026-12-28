package taskworkspace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// okrCollectionSlot is the built-in schedules slot declared in module.json.
const okrCollectionSlot = "okr-collection"

// okrCollectionReconcileInterval is how often the background sweep repairs bindings and arming after a missed write or
// reload.
const okrCollectionReconcileInterval = time.Minute

// DispatchSchedule is the live slot consumer. The scheduler calls it only for a
// task whose owner marker and registered slot match this module. Admission is
// re-checked at dispatch using the direction's authoritative resolved scope; a
// stale cycle, grant, proof or binding settles as a quiet skip with no Agent
// session and no notification.
func (s *okrStore) DispatchSchedule(ctx context.Context, occurrence modapi.ScheduleOccurrence) error {
	if err := s.ready(); err != nil {
		return err
	}
	if occurrence.OwnerKey == "" || occurrence.TaskID == "" {
		return modapi.ErrScheduleNotEligible
	}
	record, err := s.get(ctx, okrStateCollection, occurrence.OwnerKey)
	if err != nil {
		return err
	}
	if record == nil {
		return modapi.ErrScheduleNotEligible
	}
	b, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	if b.Direction == "" || b.Tenure != "" || string(occurrence.TaskID) != b.Task || occurrence.OwnerKey != directionCollectionKey(b.Direction) {
		return modapi.ErrScheduleNotEligible
	}
	scopeTenure, err := s.resolveTenure(ctx, b.Direction, "")
	if err != nil {
		return err
	}
	ticket, cycleView, err := s.admitCollectionWithCycle(ctx, b.Direction, scopeTenure)
	if err != nil {
		if errors.Is(err, errOKRForbidden) {
			return modapi.ErrScheduleNotEligible
		}
		return err
	}
	if err := s.verifyCollectionProof(ticket, cycleView); err != nil {
		if errors.Is(err, errOKRForbidden) {
			return modapi.ErrScheduleNotEligible
		}
		return err
	}
	if occurrence.RequestID != "" {
		if err := s.markManualExecution(ctx, b.Direction, scopeTenure, occurrence); err != nil {
			if errors.Is(err, errOKRForbidden) {
				return modapi.ErrScheduleNotEligible
			}
			return err
		}
	}
	// Eligible: the scheduler has already recorded the durable occurrence and
	// the ledger is the measurement authority. Reports arrive through the
	// guarded artifact path; this slice starts no model work and sends no
	// notification.
	return nil
}

func okrTaskEveryMinutes(snapshot okrwire.CycleSnapshot) int {
	return int(snapshot.Measurement.ExpectedCadence / time.Minute)
}

// okrOwnedTaskSpec builds the single direction-owned task specification (empty Tenure so the task and its owner
// approval survive lead rotation).
func okrOwnedTaskSpec(direction, key string, everyMinutes int) modapi.OwnedTaskSpec {
	return modapi.OwnedTaskSpec{
		Slot:         okrCollectionSlot,
		Key:          key,
		Direction:    direction,
		Tenure:       "",
		Title:        "OKR collection",
		Repeat:       "interval",
		EveryMinutes: everyMinutes,
	}
}

// reconcileCollections is the idempotent sweep behind binding, arming and
// retirement. Every direction has at most one direction-owned collection task;
// legacy tenure-scoped bindings are retired without migrating approval. Each
// direction resolves its authoritative OKR scope through the same resolveTenure
// rule as the default board.
func (s *okrStore) reconcileCollections(ctx context.Context) error {
	if s.owned == nil {
		return nil
	}
	// Read the live direction directory before touching existing bindings so a
	// transient directory outage aborts the sweep instead of retiring healthy
	// direction-owned tasks.
	var (
		dirs    []modapi.WorkspaceDirection
		dirByID map[string]modapi.WorkspaceDirection
	)
	if s.directionLister != nil {
		var listErr error
		dirs, listErr = s.directionLister.Directions(ctx)
		if listErr != nil {
			return listErr
		}
		dirByID = make(map[string]modapi.WorkspaceDirection, len(dirs))
		for _, dir := range dirs {
			dirByID[string(dir.ID)] = dir
		}
	}

	var errs []error
	seen := make(map[string]bool)

	// Existing bindings cover ended, retired and reloaded directions even when
	// the direction projection no longer lists them.
	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc,
		[]byte("b/"), okrPrefixEnd([]byte("b/")))
	if err != nil {
		return err
	}
	for i := range records {
		b, decodeErr := okrDecode[collectionBinding](&records[i])
		if decodeErr != nil {
			errs = append(errs, decodeErr)
			continue
		}
		if b.Tenure != "" {
			// Legacy tenure-scoped binding: retire its owned task without
			// migrating approval so the direction transitions cleanly to one
			// direction-owned task.
			legacyKey := legacyTenureCollectionKey(b.Direction, b.Tenure)
			if retireErr := s.retireBoundTask(ctx, legacyKey, b.Task); retireErr != nil && !errors.Is(retireErr, modapi.ErrScheduleNotEligible) {
				errs = append(errs, retireErr)
			}
			continue
		}
		key := directionCollectionKey(b.Direction)
		seen[key] = true
		if reconcileErr := s.reconcileBoundDirection(ctx, key, b, dirByID); reconcileErr != nil {
			errs = append(errs, reconcileErr)
		}
	}

	// Active directions without a direction-owned binding are first-time
	// candidates. Creating the disabled task precedes the reverse-reference
	// write; arming happens only after the reference is saved and eligibility
	// is confirmed in the direction's resolved scope.
	for _, dir := range dirs {
		if dir.EndedAt.IsZero() && dir.TenureID != "" {
			key := directionCollectionKey(string(dir.ID))
			if seen[key] {
				continue
			}
			seen[key] = true
			if reconcileErr := s.reconcileNewDirection(ctx, dir); reconcileErr != nil {
				errs = append(errs, reconcileErr)
			}
		}
	}
	return errors.Join(errs...)
}

// activeCycleSnapshot reports whether (direction, scopeTenure) currently points
// to an active cycle snapshot, independent of collection authorization.
func (s *okrStore) activeCycleSnapshot(ctx context.Context, direction, scopeTenure string) (bool, okrwire.CycleSnapshot, error) {
	active, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, scopeTenure))
	if err != nil || active == nil {
		return false, okrwire.CycleSnapshot{}, err
	}
	ptr, err := okrDecode[okrActivePointer](active)
	if err != nil {
		return false, okrwire.CycleSnapshot{}, err
	}
	if string(ptr.DirectionID) != direction || string(ptr.TenureID) != scopeTenure || ptr.CycleID == "" {
		return false, okrwire.CycleSnapshot{}, nil
	}
	snapshot, _, err := s.cycle(ctx, direction, scopeTenure, string(ptr.CycleID))
	if err != nil {
		return false, okrwire.CycleSnapshot{}, err
	}
	c := snapshot.Cycle
	if c.ID == ptr.CycleID && c.DirectionID == ptr.DirectionID && c.TenureID == ptr.TenureID && c.Status == okrwire.CycleStatusActive {
		return true, snapshot, nil
	}
	return false, okrwire.CycleSnapshot{}, nil
}

// reconcileBoundDirection validates the live direction and its resolved scope's
// active cycle for an existing direction-owned binding. An ended direction,
// direction without an active lead, vanished direction or missing active cycle
// retires the exact referenced task.
func (s *okrStore) reconcileBoundDirection(ctx context.Context, key string, b collectionBinding, dirByID map[string]modapi.WorkspaceDirection) error {
	var dir modapi.WorkspaceDirection
	if dirByID != nil {
		var ok bool
		dir, ok = dirByID[b.Direction]
		if !ok || !dir.EndedAt.IsZero() || dir.TenureID == "" {
			return s.retireBoundTask(ctx, key, b.Task)
		}
	} else {
		if s.directions == nil {
			return s.retireBoundTask(ctx, key, b.Task)
		}
		var err error
		dir, err = s.directions.Direction(ctx, modapi.WorkspaceDirectionID(b.Direction))
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return s.retireBoundTask(ctx, key, b.Task)
		}
		if !dir.EndedAt.IsZero() || dir.TenureID == "" {
			return s.retireBoundTask(ctx, key, b.Task)
		}
	}
	scopeTenure, err := s.resolveTenure(ctx, string(dir.ID), "")
	if err != nil {
		return err
	}
	hasActive, snapshot, err := s.activeCycleSnapshot(ctx, string(dir.ID), scopeTenure)
	if err != nil {
		return err
	}
	if !hasActive {
		return s.retireBoundTask(ctx, key, b.Task)
	}
	return s.reconcileActiveDirection(ctx, string(dir.ID), scopeTenure, key, &b, snapshot)
}

func (s *okrStore) reconcileNewDirection(ctx context.Context, dir modapi.WorkspaceDirection) error {
	direction := string(dir.ID)
	scopeTenure, err := s.resolveTenure(ctx, direction, "")
	if err != nil {
		return err
	}
	hasActive, snapshot, err := s.activeCycleSnapshot(ctx, direction, scopeTenure)
	if err != nil || !hasActive {
		return err
	}
	key := directionCollectionKey(direction)
	return s.reconcileActiveDirection(ctx, direction, scopeTenure, key, nil, snapshot)
}

func (s *okrStore) reconcileActiveDirection(ctx context.Context, direction, scopeTenure, key string, b *collectionBinding, snapshot okrwire.CycleSnapshot) error {
	if snapshot.Measurement == nil {
		// A cycle without a measurement definition has no collector to run. Retire an existing task instead of
		// leaving an hourly empty invocation behind; the binding can arm again once a definition is drafted.
		if b != nil {
			return s.retireBoundTask(ctx, key, b.Task)
		}
		return nil
	}
	cur, err := s.owned.EnsureTask(ctx, okrOwnedTaskSpec(direction, key, okrTaskEveryMinutes(snapshot)))
	if err != nil {
		return err
	}
	if b == nil {
		// The reverse reference does not exist yet. Bind only while the task is
		// disabled, which is how EnsureTask creates it; a recovered task that is
		// somehow armed is disarmed first so no period is replayed.
		if cur.Enabled {
			cur, err = s.owned.SetEnabled(ctx, key, false)
			if err != nil {
				return err
			}
		}
		binding := collectionBinding{
			Direction:  direction,
			Task:       string(cur.TaskID),
			Generation: cur.Generation,
		}
		if err := s.bindCollection(ctx, binding); err != nil {
			return err
		}
		b = &binding
	} else if string(cur.TaskID) != b.Task || cur.Generation != b.Generation {
		// The persisted reverse reference disagrees with the live task. Never
		// overwrite it or arm a mismatched definition.
		return errOKRConflict
	}

	_, cycleErr := s.activeCollectionCycle(ctx, direction, scopeTenure)
	if cycleErr != nil && !errors.Is(cycleErr, errOKRForbidden) {
		return cycleErr
	}
	eligible := cycleErr == nil && cur.OwnerKey == key && cur.Approved && cur.Activation != 0
	if cur.Enabled != eligible {
		if _, err := s.owned.SetEnabled(ctx, key, eligible); err != nil {
			return err
		}
	}
	if eligible {
		if _, err := s.admitCollection(ctx, direction, scopeTenure); err != nil {
			if errors.Is(err, errOKRForbidden) {
				if _, disableErr := s.owned.SetEnabled(ctx, key, false); disableErr != nil {
					return disableErr
				}
				return nil
			}
			return err
		}
	}
	return nil
}

// retireBoundTask disables the task only when key and task id match exactly.
func (s *okrStore) retireBoundTask(ctx context.Context, key, taskID string) error {
	return s.owned.Retire(ctx, key, modapi.OwnedScheduleID(taskID))
}

// runCollectionReconcile is the module background job: one sweep at start,
// then periodically. It exits with the manager context.
func (s *okrStore) runCollectionReconcile(ctx context.Context) error {
	_ = s.reconcileCollections(ctx)
	ticker := time.NewTicker(okrCollectionReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			_ = s.reconcileCollections(ctx)
		}
	}
}
