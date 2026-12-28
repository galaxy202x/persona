package taskworkspace

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// keyResultMilestoneID is deterministic for one cycle revision so a retried status change cannot
// create a second evidence record for the same transition.
func keyResultMilestoneID(keyResultID string, revision uint64) okrwire.EvidenceID {
	return okrwire.EvidenceID(fmt.Sprintf("kr-status-%s-r%d", okrIDHash(keyResultID)[:16], revision))
}

// updateKeyResult patches one key result by stable id. The cycle record and the status-change
// milestone are committed in one atomic record batch, so the judgment and its change history can
// never diverge. The lead authority is checked by the tool boundary, not here.
func (s *okrStore) updateKeyResult(ctx context.Context, in okrwire.KeyResultUpdateRequest) (okrwire.CycleSaveResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.CycleSaveResult{}, okrInvalidf("direction id is required")
	}
	if in.CycleID == "" {
		return okrwire.CycleSaveResult{}, okrInvalidf("cycle id is required")
	}
	if in.KeyResultID == "" {
		return okrwire.CycleSaveResult{}, okrInvalidf("key result id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.CycleSaveResult{}, err
	}

	snapshot, cycleRecord, err := s.cycle(ctx, direction, tenure, string(in.CycleID))
	if err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	if cycleRecord == nil {
		return okrwire.CycleSaveResult{}, okrNotFoundf("cycle %q does not exist", in.CycleID)
	}
	if in.ExpectedRevision == 0 || snapshot.Revision != in.ExpectedRevision {
		return okrwire.CycleSaveResult{}, okrConflictf(
			"cycle revision %d does not match expected %d", snapshot.Revision, in.ExpectedRevision)
	}

	index := -1
	for i := range snapshot.KeyResults {
		if snapshot.KeyResults[i].ID == in.KeyResultID {
			index = i
			break
		}
	}
	if index < 0 {
		return okrwire.CycleSaveResult{}, okrInvalidf("key result %q does not exist on cycle %q", in.KeyResultID, in.CycleID)
	}

	updated := snapshot.KeyResults[index]
	oldStatus := updated.Status
	if in.Title != nil {
		updated.Title = *in.Title
	}
	if in.Status != nil {
		updated.Status = *in.Status
	}
	if in.Acceptance != nil {
		updated.Acceptance = *in.Acceptance
	}
	if in.Reason != nil {
		updated.Reason = *in.Reason
	}
	if in.Gap != nil {
		updated.Gap = *in.Gap
	}
	if in.Next != nil {
		updated.Next = *in.Next
	}
	if in.Evidence != nil {
		updated.Evidence = *in.Evidence
	}
	if in.VerifiedCommit != nil {
		updated.VerifiedCommit = *in.VerifiedCommit
	}
	if in.VerifiedAt != nil {
		updated.VerifiedAt = in.VerifiedAt
	}
	if in.MetricIDs != nil {
		updated.MetricIDs = *in.MetricIDs
	}

	metricIDs := make(map[okrwire.MetricID]struct{}, len(snapshot.Metrics))
	for _, metric := range snapshot.Metrics {
		metricIDs[metric.ID] = struct{}{}
	}
	if err := updated.Validate(metricIDs); err != nil {
		return okrwire.CycleSaveResult{}, okrInvalidf("%v", err)
	}

	now := s.now().UTC()
	newRevision := in.ExpectedRevision + 1
	snapshot.KeyResults[index] = updated
	snapshot.Revision = newRevision
	snapshot.Cycle.Revision = newRevision
	snapshot.UpdatedAt = now

	cycleOp, err := okrPut(
		okrStateCollection,
		okrCycleKey(direction, tenure, string(in.CycleID)),
		revisionOf(cycleRecord),
		okrCycleSortKey(direction, tenure, snapshot),
		snapshot,
	)
	if err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	ops := []modapi.RecordOperation{cycleOp}

	if oldStatus != updated.Status {
		milestone := okrwire.Evidence{
			ID:         keyResultMilestoneID(string(updated.ID), newRevision),
			Kind:       okrwire.EvidenceMilestone,
			OccurredAt: now,
			Title: fmt.Sprintf("Key result %q judgment changed: %s to %s",
				updated.ID, oldStatus, updated.Status),
			Detail:    updated.Reason,
			Reference: string(updated.ID),
		}
		evidenceOp, err := okrPut(
			okrEvidenceCollection,
			okrEvidenceKey(direction, tenure, string(in.CycleID), string(milestone.ID)),
			0,
			okrEvidenceSortKey(direction, tenure, string(in.CycleID), milestone),
			milestone,
		)
		if err != nil {
			return okrwire.CycleSaveResult{}, err
		}
		ops = append(ops, evidenceOp)
	}

	if err := s.commit(ctx, ops); err != nil {
		return okrwire.CycleSaveResult{}, err
	}

	return okrwire.CycleSaveResult{
		DirectionID:   okrwire.DirectionID(direction),
		TenureID:      okrwire.TenureID(tenure),
		CycleSnapshot: snapshot,
	}, nil
}
