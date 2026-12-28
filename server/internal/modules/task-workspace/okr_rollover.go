package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type okrRolloverPreparation struct {
	result okrwire.RolloverResult
	ops    []modapi.RecordOperation
}

func (s *okrStore) rollover(ctx context.Context, in okrwire.RolloverRequest) (okrwire.RolloverResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.RolloverResult{}, err
	}
	direction := string(in.DirectionID)
	ended, err := s.checkGuidanceDirection(ctx, direction)
	if err != nil {
		return okrwire.RolloverResult{}, err
	}
	if ended {
		return okrwire.RolloverResult{}, guidanceProblem(okrwire.ReasonDirectionEnded, "the direction has ended; cycles can no longer be transitioned")
	}
	switch in.Action {
	case okrwire.RolloverArchiveAndStartNext, okrwire.RolloverArchiveOnly, okrwire.RolloverKeepObserving:
	default:
		return okrwire.RolloverResult{}, guidanceProblem(okrwire.ReasonInvalidRequest, "action must be archive_and_start_next, archive_only or keep_observing")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.RolloverResult{}, err
	}
	in.TenureID = okrwire.TenureID(tenure)
	now := s.now().UTC()
	prepared, err := s.prepareRollover(ctx, in, now)
	if err != nil {
		return okrwire.RolloverResult{}, err
	}
	if prepared.result.Replayed {
		return prepared.result, nil
	}
	// A next-cycle proposal is accepted by the explicit rollover action. Other guidance states, especially snooze and
	// mute, are left untouched because they govern proactive suggestions rather than active tracking.
	guidance, guidanceRevision, err := s.guidanceRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.RolloverResult{}, err
	}
	if guidance.Proposal != nil && guidance.Proposal.Kind == okrwire.ProposalNextCycle &&
		(guidance.Proposal.Status == okrwire.ProposalProposed || guidance.Proposal.Status == okrwire.ProposalAdjustmentRequest) {
		proposal := *guidance.Proposal
		proposal.Status = okrwire.ProposalAccepted
		proposal.UpdatedAt = now
		if prepared.result.Next != nil {
			proposal.AcceptedCycleID = prepared.result.Next.Cycle.ID
		}
		guidance.Proposal = &proposal
		guidance.State = okrwire.GuidanceTracking
		guidance.Revision++
		guidance.UpdatedAt = now
		op, err := guidancePut(direction, tenure, guidanceRevision, guidance)
		if err != nil {
			return okrwire.RolloverResult{}, err
		}
		prepared.ops = append(prepared.ops, op)
	}
	if err := s.commit(ctx, prepared.ops); err != nil {
		return okrwire.RolloverResult{}, err
	}
	// Rollover can activate the next cycle; re-evaluate the owned schedule.
	_ = s.reconcileCollections(ctx)
	return prepared.result, nil
}

// prepareRollover reads all required revisions and returns one atomic batch. No cycle is changed before Commit.
func (s *okrStore) prepareRollover(ctx context.Context, in okrwire.RolloverRequest, now time.Time) (okrRolloverPreparation, error) {
	direction, tenure := string(in.DirectionID), string(in.TenureID)
	old, oldRecord, err := s.cycle(ctx, direction, tenure, string(in.CycleID))
	if err != nil {
		return okrRolloverPreparation{}, err
	}
	if oldRecord == nil {
		return okrRolloverPreparation{}, okrNotFoundf("cycle %q does not exist", in.CycleID)
	}
	if in.ExpectedRevision == 0 || old.Revision != in.ExpectedRevision {
		if old.Cycle.Status == okrwire.CycleStatusArchived && in.ExpectedRevision != 0 && in.ExpectedRevision+1 == old.Revision {
			if replayed, ok := s.replayedRollover(ctx, in, old, now); ok {
				return okrRolloverPreparation{result: replayed}, nil
			}
		}
		return okrRolloverPreparation{}, okrConflictf("cycle revision %d does not match expected %d", old.Revision, in.ExpectedRevision)
	}

	pointerRecord, pointer, err := s.activePointer(ctx, direction, tenure)
	if err != nil {
		return okrRolloverPreparation{}, err
	}
	if pointer != nil && pointer.CycleID != old.Cycle.ID {
		return okrRolloverPreparation{}, guidanceProblem(okrwire.ReasonCycleChanged,
			"active cycle is %q, not %q", pointer.CycleID, old.Cycle.ID)
	}
	review, err := s.reviewCycle(ctx, old, now)
	if err != nil {
		return okrRolloverPreparation{}, err
	}
	result := okrwire.RolloverResult{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		Action: in.Action, Review: review,
	}
	pointerExpected := revisionOf(pointerRecord)

	if in.Action == okrwire.RolloverKeepObserving && old.Cycle.Status == okrwire.CycleStatusActive {
		result.Next = &old
		return okrRolloverPreparation{result: result}, nil
	}

	oldCycle := old.Cycle
	switch in.Action {
	case okrwire.RolloverKeepObserving:
		if oldCycle.Status == okrwire.CycleStatusArchived || oldCycle.Status == okrwire.CycleStatusDraft {
			return okrRolloverPreparation{}, okrConflictf("cycle %q cannot continue observing from %s", oldCycle.ID, oldCycle.Status)
		}
		oldCycle.Status = okrwire.CycleStatusActive
		oldCycle.Phase = okrwire.CyclePhaseTracking
	case okrwire.RolloverArchiveOnly, okrwire.RolloverArchiveAndStartNext:
		oldCycle.Status = okrwire.CycleStatusArchived
		oldCycle.Phase = okrwire.CyclePhaseClosed
	}
	oldRequest := okrwire.CycleSaveRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		ExpectedRevision: old.Revision, Cycle: oldCycle, Metrics: old.Metrics, Series: old.Series,
		Measurement: old.Measurement,
	}
	oldPrepared, err := s.prepareCycleSave(ctx, oldRequest, now, okrCyclePrepareOptions{skipPointer: true, preserveLegacySeries: true})
	if err != nil {
		return okrRolloverPreparation{}, err
	}
	ops := append([]modapi.RecordOperation{}, oldPrepared.ops...)
	if in.Action != okrwire.RolloverKeepObserving {
		result.Archived = &oldPrepared.result.CycleSnapshot
	} else {
		result.Next = &oldPrepared.result.CycleSnapshot
	}

	var next *okrwire.CycleSnapshot
	if in.Action == okrwire.RolloverArchiveAndStartNext {
		nextInput := in.NormalizeNext()
		if nextInput == nil {
			return okrRolloverPreparation{}, guidanceProblem(okrwire.ReasonNextCycleRequired, "next_cycle is required for archive_and_start_next")
		}
		// Legacy cycles created before expected_cadence became required may have
		// zero cadence on stored series. When copied into next_cycle during
		// rollover, normalize only those carried-over legacy series to PR 1's
		// documented default; newly added series must still specify a cadence.
		normalizeLegacyRolloverCadence(old.Series, nextInput.Series)
		if problem := okr.ValidateProposalDraft(okrwire.ProposalNextCycle, *nextInput); problem != nil {
			return okrRolloverPreparation{}, problem
		}
		if nextInput.Cycle.ID == "" {
			nextInput.Cycle.ID = okrwire.CycleID(string(old.Cycle.ID) + "-next")
		}
		normalizeProposalDraft(nextInput, okrwire.ProposalNextCycle, &old, now)
		nextInput.Cycle.PreviousCycleID = old.Cycle.ID
		nextRequest := okrwire.CycleSaveRequest{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
			Cycle: nextInput.Cycle, Metrics: nextInput.Metrics, Series: nextInput.Series,
			Measurement: nextInput.Measurement,
		}
		nextRequest.Cycle.Status = okrwire.CycleStatusActive
		nextRequest.Cycle.Phase = okrwire.CyclePhaseTracking
		if nextRequest.Cycle.ID == old.Cycle.ID {
			return okrRolloverPreparation{}, guidanceProblem(okrwire.ReasonInvalidRequest, "the next cycle needs a distinct id")
		}
		nextPrepared, err := s.prepareCycleSave(ctx, nextRequest, now, okrCyclePrepareOptions{acceptTarget: true, skipPointer: true})
		if err != nil {
			return okrRolloverPreparation{}, err
		}
		ops = append(ops, nextPrepared.ops...)
		next = &nextPrepared.result.CycleSnapshot
		result.Next = next
	}

	var pointerOp *modapi.RecordOperation
	if in.Action == okrwire.RolloverKeepObserving {
		value := okrActivePointer{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
			CycleID: old.Cycle.ID, UpdatedAt: now,
		}
		op, err := okrPut(okrStateCollection, okrActiveKey(direction, tenure), pointerExpected,
			okrActiveSortKey(direction, tenure), value)
		if err != nil {
			return okrRolloverPreparation{}, err
		}
		pointerOp = &op
	} else if next != nil {
		value := okrActivePointer{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
			CycleID: next.Cycle.ID, UpdatedAt: now,
		}
		op, err := okrPut(okrStateCollection, okrActiveKey(direction, tenure), pointerExpected,
			okrActiveSortKey(direction, tenure), value)
		if err != nil {
			return okrRolloverPreparation{}, err
		}
		pointerOp = &op
	} else if pointer != nil {
		op := okrRemove(okrStateCollection, okrActiveKey(direction, tenure), pointerExpected)
		pointerOp = &op
	}
	if pointerOp != nil {
		ops = append(ops, *pointerOp)
	}
	return okrRolloverPreparation{result: result, ops: ops}, nil
}

func (s *okrStore) activePointer(ctx context.Context, direction, tenure string) (*modapi.StorageRecord, *okrActivePointer, error) {
	record, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, tenure))
	if err != nil || record == nil {
		return record, nil, err
	}
	pointer, err := okrDecode[okrActivePointer](record)
	if err != nil {
		return nil, nil, err
	}
	return record, &pointer, nil
}

func (s *okrStore) reviewCycle(ctx context.Context, snapshot okrwire.CycleSnapshot, now time.Time) (okrwire.CycleReview, error) {
	observations, err := s.loadObservations(ctx, string(snapshot.Cycle.DirectionID), string(snapshot.Cycle.TenureID), string(snapshot.Cycle.ID))
	if err != nil {
		return okrwire.CycleReview{}, err
	}
	states, err := s.reconcileAll(snapshot, observations, now)
	if err != nil {
		return okrwire.CycleReview{}, err
	}
	board := okrwire.Board{Cycle: &snapshot, Metrics: []okrwire.MetricBoard{}}
	bySeries := map[okrwire.SeriesID]okrwire.SeriesState{}
	for _, state := range states {
		bySeries[state.Series.ID] = state
	}
	for _, metric := range snapshot.Metrics {
		item := okrwire.MetricBoard{Metric: metric, Series: []okrwire.SeriesState{}}
		for _, series := range snapshot.Series {
			if series.MetricID != metric.ID {
				continue
			}
			if item.PrimarySeriesID == "" || series.Role == okrwire.SeriesPrimary {
				item.PrimarySeriesID = series.ID
			}
			if state, ok := bySeries[series.ID]; ok {
				item.Series = append(item.Series, state)
			}
		}
		board.Metrics = append(board.Metrics, item)
	}
	return okr.ReviewBoard(board, now), nil
}

func (s *okrStore) replayedRollover(ctx context.Context, in okrwire.RolloverRequest, old okrwire.CycleSnapshot, now time.Time) (okrwire.RolloverResult, bool) {
	if in.Action == okrwire.RolloverKeepObserving || old.Cycle.Phase != okrwire.CyclePhaseClosed {
		return okrwire.RolloverResult{}, false
	}
	review, err := s.reviewCycle(ctx, old, now)
	if err != nil {
		return okrwire.RolloverResult{}, false
	}
	result := okrwire.RolloverResult{
		DirectionID: old.Cycle.DirectionID, TenureID: old.Cycle.TenureID,
		Action: in.Action, Replayed: true, Archived: &old, Review: review,
	}
	direction, tenure := string(old.Cycle.DirectionID), string(old.Cycle.TenureID)
	if in.Action == okrwire.RolloverArchiveOnly {
		_, pointer, err := s.activePointer(ctx, direction, tenure)
		if err != nil || (pointer != nil && pointer.CycleID == old.Cycle.ID) {
			return okrwire.RolloverResult{}, false
		}
		hasSuccessor, err := s.hasSuccessorCycle(ctx, direction, tenure, old.Cycle.ID)
		if err != nil || hasSuccessor {
			return okrwire.RolloverResult{}, false
		}
		return result, true
	}
	nextInput := in.NormalizeNext()
	if nextInput == nil {
		return okrwire.RolloverResult{}, false
	}
	nextInput.Metrics = slices.Clone(nextInput.Metrics)
	nextInput.Series = slices.Clone(nextInput.Series)
	normalizeLegacyRolloverCadence(old.Series, nextInput.Series)
	if okr.ValidateProposalDraft(okrwire.ProposalNextCycle, *nextInput) != nil {
		return okrwire.RolloverResult{}, false
	}
	if nextInput.Cycle.ID == "" {
		nextInput.Cycle.ID = okrwire.CycleID(string(old.Cycle.ID) + "-next")
	}
	normalizeProposalDraft(nextInput, okrwire.ProposalNextCycle, &old, now)
	nextInput.Cycle.PreviousCycleID = old.Cycle.ID
	next, _, err := s.cycle(ctx, direction, tenure, string(nextInput.Cycle.ID))
	if err != nil || next.Cycle.ID == "" || next.Cycle.PreviousCycleID != old.Cycle.ID {
		return okrwire.RolloverResult{}, false
	}
	if !rolloverNextMatches(direction, nextInput, next) {
		return okrwire.RolloverResult{}, false
	}
	result.Next = &next
	return result, true
}

func (s *okrStore) hasSuccessorCycle(ctx context.Context, direction, tenure string, previousID okrwire.CycleID) (bool, error) {
	prefix := okrCyclePrefix(direction, tenure)
	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return false, err
	}
	for i := range records {
		snapshot, err := okrDecode[okrwire.CycleSnapshot](&records[i])
		if err != nil {
			return false, err
		}
		if snapshot.Cycle.PreviousCycleID == previousID {
			return true, nil
		}
	}
	return false, nil
}

func rolloverNextMatches(direction string, nextInput *okrwire.CycleInput, committed okrwire.CycleSnapshot) bool {
	if committed.Cycle.ID != nextInput.Cycle.ID ||
		committed.Cycle.Title != nextInput.Cycle.Title ||
		committed.Cycle.Objective != nextInput.Cycle.Objective ||
		!committed.Cycle.PeriodStart.Equal(nextInput.Cycle.PeriodStart) ||
		!committed.Cycle.PeriodEnd.Equal(nextInput.Cycle.PeriodEnd) {
		return false
	}
	metrics := nextInput.Metrics
	if metrics == nil {
		metrics = []okrwire.MetricSpec{}
	}
	for i := range metrics {
		if metrics[i].DirectionID != "" && metrics[i].DirectionID != okrwire.DirectionID(direction) {
			return false
		}
		metrics[i].DirectionID = okrwire.DirectionID(direction)
	}
	series := nextInput.Series
	if series == nil {
		series = []okrwire.MetricSeries{}
	}
	var measurement *okrwire.MeasurementDefinition
	if nextInput.Measurement != nil {
		normalized := *nextInput.Measurement
		if normalized.FactSpec.Version == "" {
			normalized.FactSpec.Version = normalized.Version
		}
		measurement = &normalized
	}
	return jsonEqual(metrics, committed.Metrics) &&
		jsonEqual(series, committed.Series) &&
		jsonEqual(measurement, committed.Measurement)
}

func jsonEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ab, bb)
}

// normalizeLegacyRolloverCadence applies PR 1's documented default expected
// cadence solely to zero-cadence series carried forward from a legacy archived
// cycle. Newly created series with zero cadence stay untouched so validation
// rejects them.
func normalizeLegacyRolloverCadence(oldSeries, nextSeries []okrwire.MetricSeries) {
	legacyZero := make(map[okrwire.SeriesID]bool, len(oldSeries))
	for _, s := range oldSeries {
		if s.ExpectedCadence == 0 {
			legacyZero[s.ID] = true
		}
	}
	if len(legacyZero) == 0 {
		return
	}
	for i := range nextSeries {
		if nextSeries[i].ExpectedCadence == 0 && legacyZero[nextSeries[i].ID] {
			nextSeries[i].ExpectedCadence = okrwire.DefaultExpectedCadence
		}
	}
}
