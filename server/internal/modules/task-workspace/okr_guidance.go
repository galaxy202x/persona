package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const okrGuidanceBodyLimit = 512 << 10

// okrDirectionReader is the narrow existence/tenure boundary supplied by the selected manager. A missing or private
// direction is indistinguishable to the caller, and an ended direction invalidates new proposals and confirmations.
type okrDirectionReader interface {
	Direction(context.Context, modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error)
}

func okrGuidancePrefix(direction string) []byte {
	return []byte("g/" + okrIDHash(direction) + "/")
}

func okrGuidanceKey(direction, tenure string) string {
	return "g/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrGuidanceSortKey(direction, tenure string) []byte {
	return []byte(okrGuidanceKey(direction, tenure))
}

func okrMuteKey(direction string) string {
	return "m/" + okrIDHash(direction)
}

func okrProposalEvidenceKey(direction, tenure, fingerprint string) string {
	return "f/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(fingerprint)
}

func okrDecisionKey(direction, tenure string, proposal okrwire.ProposalID, version uint64) string {
	return fmt.Sprintf("d/%s/%s/%s/%020d", okrIDHash(direction), okrIDHash(tenure), okrIDHash(string(proposal)), version)
}

func guidanceProblem(code okrwire.GuidanceReason, format string, args ...any) error {
	return &okrwire.GuidanceProblem{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (s *okrStore) checkGuidanceDirection(ctx context.Context, direction string) (bool, error) {
	if direction == "" {
		return false, guidanceProblem(okrwire.ReasonInvalidRequest, "direction id is required")
	}
	if s.directions == nil {
		if s.directionsRequired {
			return false, guidanceProblem(okrwire.ReasonDirectionNotFound, "direction access validation is unavailable")
		}
		// Direct store users and unit-test harnesses may deliberately omit the external directory. The module always
		// installs the selected manager's reader, which is the public HTTP/MCP fail-closed boundary.
		return false, nil
	}
	item, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		return false, guidanceProblem(okrwire.ReasonDirectionNotFound, "direction is missing or not available in this manager")
	}
	return !item.EndedAt.IsZero(), nil
}

func (s *okrStore) guidanceRecord(ctx context.Context, direction, tenure string) (okrwire.GuidanceRecord, modapi.RecordRevision, error) {
	record, err := s.get(ctx, okrStateCollection, okrGuidanceKey(direction, tenure))
	if err != nil {
		return okrwire.GuidanceRecord{}, 0, err
	}
	state := okrwire.GuidanceRecord{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		State: okrwire.GuidanceSilentObserving,
	}
	if record == nil {
		return state, 0, nil
	}
	stored, err := okrDecode[okrwire.GuidanceRecord](record)
	if err != nil {
		return state, 0, err
	}
	stored.DirectionID = state.DirectionID
	stored.TenureID = state.TenureID
	if stored.State == "" {
		stored.State = okrwire.GuidanceSilentObserving
	}
	return stored, modapi.RecordRevision(record.Revision), nil
}

func guidancePut(direction, tenure string, expected modapi.RecordRevision, state okrwire.GuidanceRecord) (modapi.RecordOperation, error) {
	return okrPut(okrStateCollection, okrGuidanceKey(direction, tenure), expected, okrGuidanceSortKey(direction, tenure), state)
}

func (s *okrStore) muteState(ctx context.Context, direction string) (*okrwire.MuteState, modapi.RecordRevision, error) {
	record, err := s.get(ctx, okrStateCollection, okrMuteKey(direction))
	if err != nil {
		return nil, 0, err
	}
	if record == nil {
		return nil, 0, nil
	}
	mute, err := okrDecode[okrwire.MuteState](record)
	if err != nil {
		return nil, 0, err
	}
	return &mute, modapi.RecordRevision(record.Revision), nil
}

func (s *okrStore) guidance(ctx context.Context, query okrwire.DirectionQuery) (okrwire.GuidanceStatus, error) {
	if err := s.ready(); err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	direction := string(query.DirectionID)
	ended, err := s.checkGuidanceDirection(ctx, direction)
	if err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	tenure, err := s.resolveTenure(ctx, direction, string(query.TenureID))
	if err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	now := s.now().UTC()
	board, err := s.board(ctx, okrwire.DirectionQuery{DirectionID: query.DirectionID, TenureID: okrwire.TenureID(tenure)})
	if err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	guidance, _, err := s.guidanceRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	mute, _, err := s.muteState(ctx, direction)
	if err != nil {
		return okrwire.GuidanceStatus{}, err
	}
	evidenceCount := 0
	evidenceFingerprint := ""
	if board.Cycle != nil {
		evidence, err := s.loadEvidence(ctx, direction, tenure, string(board.Cycle.Cycle.ID))
		if err != nil {
			return okrwire.GuidanceStatus{}, err
		}
		evidenceCount = len(evidence)
		evidenceFingerprint, err = okr.EvidenceFingerprint(evidence, nil, "")
		if err != nil {
			return okrwire.GuidanceStatus{}, err
		}
	}
	review := okr.ReviewBoard(board, now)
	status := okrwire.GuidanceStatus{
		DirectionID:    okrwire.DirectionID(direction),
		TenureID:       okrwire.TenureID(tenure),
		State:          okr.EffectiveState(&guidance, mute != nil, now),
		Revision:       guidance.Revision,
		Muted:          mute != nil,
		DirectionEnded: ended,
		CanPropose:     !ended && mute == nil && !guidance.SnoozedUntil.After(now),
		CanDecide:      false,
		SnoozedUntil:   guidance.SnoozedUntil,
		Proposal:       guidance.Proposal,
		Readiness:      okr.ReadinessFor(board, evidenceCount, evidenceFingerprint, now),
		Review:         review,
		Summary:        okrwire.Summary{Board: board, GeneratedAt: now},
	}
	if guidance.Proposal != nil {
		status.ProposalExpired = !guidance.Proposal.ExpiresAt.IsZero() && !now.Before(guidance.Proposal.ExpiresAt)
		status.CanDecide = !ended && mute == nil && !status.ProposalExpired && guidance.Proposal.Status == okrwire.ProposalProposed
	}
	return status, nil
}

func (s *okrStore) propose(ctx context.Context, in okrwire.ProposalRequest) (okrwire.ProposalResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.ProposalResult{}, err
	}
	direction := string(in.DirectionID)
	ended, err := s.checkGuidanceDirection(ctx, direction)
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	if ended {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonDirectionEnded, "the direction has ended; proposals are frozen")
	}
	kind := in.NormalizeKind()
	draft := in.NormalizeDraft()
	if problem := okr.ValidateProposalDraft(kind, draft); problem != nil {
		return okrwire.ProposalResult{}, problem
	}
	for i := range draft.Metrics {
		if draft.Metrics[i].DirectionID != "" && draft.Metrics[i].DirectionID != okrwire.DirectionID(direction) {
			return okrwire.ProposalResult{}, okrInvalidf("metric %s belongs to another direction", draft.Metrics[i].ID)
		}
		draft.Metrics[i].DirectionID = okrwire.DirectionID(direction)
		if err := draft.Metrics[i].Validate(); err != nil {
			return okrwire.ProposalResult{}, okrInvalidf("%v", err)
		}
	}
	expected, err := in.NormalizeExpected()
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	fingerprint, err := okr.EvidenceFingerprint(in.Evidence, in.EvidenceRefs, firstNonEmpty(in.EvidenceFingerprint, in.Fingerprint))
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	if fingerprint == "" {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonEvidenceRequired, "a proposal needs evidence, evidence references or an evidence fingerprint")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	now := s.now().UTC()
	guidance, guidanceRevision, err := s.guidanceRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	mute, _, err := s.muteState(ctx, direction)
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	result := okrwire.ProposalResult{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		State: okr.EffectiveState(&guidance, mute != nil, now), GuidanceRevision: guidance.Revision,
	}
	if mute != nil {
		result.Suppressed = true
		result.Reason = okrwire.ReasonMuted
		return result, nil
	}
	if guidance.SnoozedUntil.After(now) {
		result.Suppressed = true
		result.Reason = okrwire.ReasonCooldown
		result.RetryAt = guidance.SnoozedUntil
		result.Proposal = guidance.Proposal
		return result, nil
	}

	current := guidance.Proposal
	terminalCurrent := current != nil && (current.Status == okrwire.ProposalAccepted || current.Status == okrwire.ProposalWithdrawn)
	if current != nil && !terminalCurrent && in.ProposalID != "" && current.ID != in.ProposalID {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonProposalStale,
			"proposal %q is already active for this tenure; update it in place as %q", current.ID, current.ID)
	}
	reuseCurrentID := current != nil && (!terminalCurrent || in.ProposalID == "" || in.ProposalID == current.ID)
	if current == nil && expected != 0 {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonProposalNotFound, "expected_revision was supplied but no proposal exists")
	}
	if current != nil && expected != 0 && expected != current.Revision {
		return okrwire.ProposalResult{}, &okrwire.GuidanceProblem{
			Code: okrwire.ReasonProposalStale, Message: fmt.Sprintf("proposal revision %d does not match expected %d", current.Revision, expected),
			ProposalID: current.ID, ProposalRevision: current.Revision,
		}
	}
	if current != nil && current.Status == okrwire.ProposalProposed && current.EvidenceFingerprint == fingerprint && !in.DraftOnly {
		result.Proposal = current
		result.State = okrwire.GuidanceProposed
		result.Replayed = true
		result.Suppressed = true
		result.Reason = okrwire.ReasonDuplicateEvidence
		return result, nil
	}

	evidenceRecord, err := s.get(ctx, okrStateCollection, okrProposalEvidenceKey(direction, tenure, fingerprint))
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	adjustmentAllowed := guidance.AdjustmentAllowed && current != nil &&
		(current.Status == okrwire.ProposalAdjustmentRequest || current.Status == okrwire.ProposalDraft)
	if problem := okr.ProposalAllowed(guidance.State, guidance.SnoozedUntil, guidance.SnoozeEvidenceFingerprint,
		fingerprint, evidenceRecord != nil, adjustmentAllowed, now); problem != nil {
		if problem.Code == okrwire.ReasonDuplicateEvidence || problem.Code == okrwire.ReasonNoNewEvidence {
			result.Suppressed = true
			result.Reason = problem.Code
			result.Proposal = current
			return result, nil
		}
		return okrwire.ProposalResult{}, problem
	}

	source, pointerID, err := s.proposalSource(ctx, direction, tenure, kind, in.SourceCycleID)
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	if in.SourceCycleID != "" && source == nil {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged,
			"source cycle %q does not exist", in.SourceCycleID)
	}
	if kind == okrwire.ProposalCalibration && source == nil {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged, "calibration requires an active source cycle")
	}
	if kind == okrwire.ProposalNextCycle && source == nil {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged, "next-cycle proposal requires an active source cycle")
	}
	if source != nil && source.Cycle.Status == okrwire.CycleStatusArchived {
		return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged,
			"source cycle %q is archived", source.Cycle.ID)
	}
	if in.ExpectedCycleRevision != 0 {
		if source == nil {
			return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged,
				"expected cycle revision %d but no source cycle exists", in.ExpectedCycleRevision)
		}
		if source.Revision != in.ExpectedCycleRevision {
			return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonCycleChanged,
				"cycle revision %d does not match expected %d", source.Revision, in.ExpectedCycleRevision)
		}
	}
	if kind == okrwire.ProposalCalibration {
		if problem := okr.ValidateCalibration(source.Metrics, draft.Metrics, adjustmentAllowed); problem != nil {
			return okrwire.ProposalResult{}, problem
		}
	}
	normalizeProposalDraft(&draft, kind, source, now)
	if err := validateProposalSeries(draft); err != nil {
		return okrwire.ProposalResult{}, err
	}

	proposal := okrwire.Proposal{
		Kind: kind, Status: okrwire.ProposalProposed, Revision: 1,
		EvidenceFingerprint: fingerprint, EvidenceRefs: in.EvidenceRefs, EvidenceSummary: in.EvidenceSummary,
		SourceCycleID: in.SourceCycleID, Draft: draft, CreatedAt: now, UpdatedAt: now,
	}
	if source != nil {
		proposal.SourceCycleID = source.Cycle.ID
		proposal.SourceCycleRevision = source.Revision
		proposal.BaselineFingerprint = okr.BaselineFingerprint(source.Metrics)
		if kind != okrwire.ProposalNextCycle {
			proposal.BoundCycleID = source.Cycle.ID
		}
	} else if pointerID != "" {
		proposal.BoundCycleID = pointerID
	}
	if in.ExpiresAt.IsZero() {
		proposal.ExpiresAt = now.Add(okr.DefaultProposalTTL)
	} else {
		if !in.ExpiresAt.After(now) {
			return okrwire.ProposalResult{}, guidanceProblem(okrwire.ReasonInvalidRequest, "expires_at must be in the future")
		}
		proposal.ExpiresAt = in.ExpiresAt.UTC()
	}
	if reuseCurrentID {
		proposal.ID = current.ID
		proposal.Revision = current.Revision + 1
		proposal.CreatedAt = current.CreatedAt
	} else {
		proposal.ID = in.ProposalID
		if proposal.ID == "" {
			proposal.ID = okrwire.ProposalID("proposal-" + okrIDHash(stringsJoin(direction, tenure, string(kind), fingerprint)))
		}
	}
	if in.DraftOnly {
		proposal.Status = okrwire.ProposalDraft
	} else {
		proposal.ProposedAt = now
	}
	guidance.Proposal = &proposal
	guidance.State = okrwire.GuidanceProposed
	if in.DraftOnly {
		guidance.State = okrwire.GuidanceDraftReady
	}
	guidance.AdjustmentAllowed = in.DraftOnly && adjustmentAllowed
	guidance.Revision++
	guidance.UpdatedAt = now
	guidance.DirectionID = okrwire.DirectionID(direction)
	guidance.TenureID = okrwire.TenureID(tenure)
	guidanceOp, err := guidancePut(direction, tenure, guidanceRevision, guidance)
	if err != nil {
		return okrwire.ProposalResult{}, err
	}
	ops := []modapi.RecordOperation{guidanceOp}
	if !in.DraftOnly && evidenceRecord == nil {
		receipt := okrwire.ProposalEvidenceReceipt{Fingerprint: fingerprint, ProposalID: proposal.ID, ProposedAt: now}
		op, err := okrPut(okrStateCollection, okrProposalEvidenceKey(direction, tenure, fingerprint), 0,
			[]byte("f"+okrIDHash(direction)+okrIDHash(tenure)+okrIDHash(fingerprint)), receipt)
		if err != nil {
			return okrwire.ProposalResult{}, err
		}
		ops = append(ops, op)
	}
	if err := s.commit(ctx, ops); err != nil {
		return okrwire.ProposalResult{}, err
	}
	result.State = guidance.State
	result.Proposal = &proposal
	result.GuidanceRevision = guidance.Revision
	return result, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func stringsJoin(values ...string) string {
	return strings.Join(values, "\x00")
}

func validateProposalSeries(draft okrwire.CycleInput) error {
	metrics := map[okrwire.MetricID]struct{}{}
	for _, metric := range draft.Metrics {
		metrics[metric.ID] = struct{}{}
	}
	series := map[okrwire.SeriesID]struct{}{}
	for _, item := range draft.Series {
		if err := item.Validate(); err != nil {
			return okrInvalidf("%v", err)
		}
		if _, ok := metrics[item.MetricID]; !ok {
			return okrInvalidf("series %s refers to unknown metric %s", item.ID, item.MetricID)
		}
		if _, duplicate := series[item.ID]; duplicate {
			return okrInvalidf("duplicate series id %q", item.ID)
		}
		series[item.ID] = struct{}{}
	}
	return nil
}

func normalizeProposalDraft(draft *okrwire.CycleInput, kind okrwire.ProposalKind, source *okrwire.CycleSnapshot, now time.Time) {
	if draft.Cycle.ID == "" && source != nil && kind == okrwire.ProposalCalibration {
		draft.Cycle.ID = source.Cycle.ID
	}
	if draft.Cycle.Title == "" && source != nil {
		draft.Cycle.Title = source.Cycle.Title
	}
	if draft.Cycle.Objective == "" && source != nil {
		draft.Cycle.Objective = source.Cycle.Objective
	}
	if draft.Cycle.Phase == "" && source != nil && kind == okrwire.ProposalCalibration {
		draft.Cycle.Phase = source.Cycle.Phase
	}
	if draft.Cycle.Status == "" && source != nil && kind == okrwire.ProposalCalibration {
		draft.Cycle.Status = source.Cycle.Status
	}
	if draft.Cycle.PeriodStart.IsZero() && source != nil && kind == okrwire.ProposalCalibration {
		draft.Cycle.PeriodStart = source.Cycle.PeriodStart
	}
	if draft.Cycle.PeriodEnd.IsZero() && source != nil && kind == okrwire.ProposalCalibration {
		draft.Cycle.PeriodEnd = source.Cycle.PeriodEnd
	}
	if draft.Cycle.ID == "" {
		draft.Cycle.ID = okrwire.CycleID("cycle-" + okrIDHash(stringsJoin(string(kind), draft.Cycle.Title, now.Format(time.RFC3339Nano))))
	}
	if draft.Cycle.Title == "" {
		switch kind {
		case okrwire.ProposalCalibration:
			draft.Cycle.Title = "Calibrated direction targets"
		case okrwire.ProposalNextCycle:
			draft.Cycle.Title = "Next direction targets"
		default:
			draft.Cycle.Title = "Initial direction targets"
		}
	}
	if draft.Cycle.Phase == "" {
		draft.Cycle.Phase = okrwire.CyclePhasePlanning
	}
	if draft.Cycle.Status == "" {
		draft.Cycle.Status = okrwire.CycleStatusDraft
	}
	if draft.Cycle.PeriodStart.IsZero() {
		if source != nil && kind == okrwire.ProposalNextCycle {
			draft.Cycle.PeriodStart = source.Cycle.PeriodEnd
		} else {
			draft.Cycle.PeriodStart = now
		}
	}
	if draft.Cycle.PeriodEnd.IsZero() {
		length := 30 * 24 * time.Hour
		if source != nil && source.Cycle.PeriodEnd.After(source.Cycle.PeriodStart) {
			length = source.Cycle.PeriodEnd.Sub(source.Cycle.PeriodStart)
		}
		draft.Cycle.PeriodEnd = draft.Cycle.PeriodStart.Add(length)
	}
}

func (s *okrStore) proposalSource(ctx context.Context, direction, tenure string, kind okrwire.ProposalKind, requested okrwire.CycleID) (*okrwire.CycleSnapshot, okrwire.CycleID, error) {
	pointerRecord, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, tenure))
	if err != nil {
		return nil, "", err
	}
	var pointerID okrwire.CycleID
	if pointerRecord != nil {
		pointer, err := okrDecode[okrActivePointer](pointerRecord)
		if err != nil {
			return nil, "", err
		}
		pointerID = pointer.CycleID
	}
	sourceID := requested
	if sourceID == "" && (kind == okrwire.ProposalCalibration || kind == okrwire.ProposalNextCycle) {
		sourceID = pointerID
	}
	if sourceID == "" {
		return nil, pointerID, nil
	}
	source, _, err := s.cycle(ctx, direction, tenure, string(sourceID))
	if err != nil {
		return nil, pointerID, err
	}
	if source.Cycle.ID == "" {
		return nil, pointerID, nil
	}
	return &source, pointerID, nil
}

func decisionRequestHash(action okrwire.DecisionAction, feedback string, days int, until time.Time) string {
	raw, _ := json.Marshal(struct {
		Action   okrwire.DecisionAction `json:"action"`
		Feedback string                 `json:"feedback,omitempty"`
		Days     int                    `json:"days,omitempty"`
		Until    time.Time              `json:"until,omitzero"`
	}{action, feedback, days, until.UTC()})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *okrStore) decide(ctx context.Context, in okrwire.DecisionRequest) (decisionResult okrwire.DecisionResult, retErr error) {
	if err := s.ready(); err != nil {
		return okrwire.DecisionResult{}, err
	}
	direction := string(in.DirectionID)
	ended, err := s.checkGuidanceDirection(ctx, direction)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	action, err := in.NormalizeAction()
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	if action == okrwire.DecisionUnmute {
		return s.unmute(ctx, direction, tenure)
	}
	if ended {
		return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonDirectionEnded, "the direction has ended; its proposal can no longer be confirmed")
	}
	expected, err := in.NormalizeExpected()
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	now := s.now().UTC()
	guidance, guidanceRevision, err := s.guidanceRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	proposalID := in.ProposalID
	if proposalID == "" && guidance.Proposal != nil {
		proposalID = guidance.Proposal.ID
	}
	if proposalID == "" {
		return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonProposalNotFound, "there is no current proposal")
	}
	hash := decisionRequestHash(action, in.Feedback, in.SnoozeDays, in.SnoozeUntil)
	receiptKey := okrDecisionKey(direction, tenure, proposalID, expected)
	// A concurrent identical confirmation may commit after our first receipt read but before cycle/binding validation.
	// Any failed path therefore gives the durable receipt one final chance to answer the retry idempotently.
	defer func() {
		if retErr == nil {
			return
		}
		if replay, ok := s.replayDecision(ctx, direction, tenure, proposalID, expected, hash); ok {
			decisionResult = replay
			retErr = nil
		}
	}()
	receiptRecord, err := s.get(ctx, okrStateCollection, receiptKey)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	if receiptRecord != nil {
		receipt, err := okrDecode[okrwire.DecisionReceipt](receiptRecord)
		if err != nil {
			return okrwire.DecisionResult{}, err
		}
		if receipt.RequestHash != hash {
			return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonIdempotencyConflict,
				"proposal %s version %d already received a different confirmation", proposalID, expected)
		}
		receipt.Result.Replayed = true
		return receipt.Result, nil
	}
	proposal := guidance.Proposal
	if proposal == nil {
		return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonProposalNotFound, "there is no current proposal")
	}
	if proposal.ID != proposalID {
		return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonProposalStale,
			"proposal %q is not the current proposal %q", proposalID, proposal.ID)
	}
	if problem := okr.ValidateDecision(proposal, action, expected, now); problem != nil {
		return okrwire.DecisionResult{}, problem
	}
	mute, _, err := s.muteState(ctx, direction)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	if mute != nil {
		return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonMuted, "guidance is muted; only an explicit unmute can resume it")
	}

	var source *okrwire.CycleSnapshot
	var pointerID okrwire.CycleID
	if proposal.SourceCycleID != "" || proposal.Kind != okrwire.ProposalInitialDraft {
		source, pointerID, err = s.proposalSource(ctx, direction, tenure, proposal.Kind, proposal.SourceCycleID)
		if err != nil {
			return okrwire.DecisionResult{}, err
		}
	} else {
		_, pointerID, err = s.proposalSource(ctx, direction, tenure, proposal.Kind, "")
		if err != nil {
			return okrwire.DecisionResult{}, err
		}
	}
	if problem := okr.ValidateProposalBinding(*proposal, source, pointerID, ended, now); problem != nil {
		return okrwire.DecisionResult{}, problem
	}

	snoozeUntil := time.Time{}
	if action == okrwire.DecisionSnooze {
		var problem *okrwire.GuidanceProblem
		snoozeUntil, problem = okr.SnoozeDeadline(now, in.SnoozeDays, in.SnoozeUntil)
		if problem != nil {
			return okrwire.DecisionResult{}, problem
		}
	}

	ops := []modapi.RecordOperation{}
	if action == okrwire.DecisionMute {
		muteState := okrwire.MuteState{DirectionID: okrwire.DirectionID(direction), MutedAt: now, Revision: 1}
		op, err := okrPut(okrStateCollection, okrMuteKey(direction), 0, []byte("m"+okrIDHash(direction)), muteState)
		if err != nil {
			return okrwire.DecisionResult{}, err
		}
		ops = append(ops, op)
	}
	var acceptedCycle *okrwire.CycleSnapshot
	if action == okrwire.DecisionAccept {
		if proposal.Kind == okrwire.ProposalNextCycle {
			if source == nil {
				return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonCycleChanged, "the cycle being replaced no longer exists")
			}
			rollover, err := s.prepareRollover(ctx, okrwire.RolloverRequest{
				DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
				CycleID: source.Cycle.ID, ExpectedRevision: source.Revision,
				Action: okrwire.RolloverArchiveAndStartNext, NextCycle: &proposal.Draft,
			}, now)
			if err != nil {
				return okrwire.DecisionResult{}, err
			}
			ops = append(ops, rollover.ops...)
			acceptedCycle = rollover.result.Next
		} else {
			expectedCycle := uint64(0)
			if proposal.Kind == okrwire.ProposalCalibration {
				if source == nil {
					return okrwire.DecisionResult{}, guidanceProblem(okrwire.ReasonCycleChanged, "the calibrated cycle no longer exists")
				}
				expectedCycle = source.Revision
			}
			cycleRequest := cycleRequestFromProposal(direction, tenure, *proposal, expectedCycle)
			prepared, err := s.prepareCycleSave(ctx, cycleRequest, now, okrCyclePrepareOptions{acceptTarget: true})
			if err != nil {
				return okrwire.DecisionResult{}, err
			}
			ops = append(ops, prepared.ops...)
			acceptedCycle = &prepared.result.CycleSnapshot
		}
	}

	updated, updatedProposal := okr.TransitionDecision(guidance, proposal, action, in.Feedback, now, snoozeUntil)
	if acceptedCycle != nil && updatedProposal != nil {
		updatedProposal.AcceptedCycleID = acceptedCycle.Cycle.ID
	}
	guidanceOp, err := guidancePut(direction, tenure, guidanceRevision, updated)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	ops = append(ops, guidanceOp)
	result := okrwire.DecisionResult{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		ProposalID: proposalID, ProposalRevision: expected, Decision: action, State: updated.State,
		GuidanceRevision: updated.Revision, Proposal: updatedProposal, Cycle: acceptedCycle,
	}
	receipt := okrwire.DecisionReceipt{RequestHash: hash, Result: result}
	receiptOp, err := okrPut(okrStateCollection, receiptKey, 0, []byte("d"+okrIDHash(direction)+okrIDHash(tenure)+okrIDHash(string(proposalID))), receipt)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	ops = append(ops, receiptOp)
	if err := s.commit(ctx, ops); err != nil {
		if errors.Is(err, errOKRConflict) {
			if replay, ok := s.replayDecision(ctx, direction, tenure, proposalID, expected, hash); ok {
				return replay, nil
			}
		}
		return okrwire.DecisionResult{}, err
	}
	return result, nil
}

func (s *okrStore) replayDecision(ctx context.Context, direction, tenure string, proposalID okrwire.ProposalID, expected uint64, hash string) (okrwire.DecisionResult, bool) {
	record, err := s.get(ctx, okrStateCollection, okrDecisionKey(direction, tenure, proposalID, expected))
	if err != nil || record == nil {
		return okrwire.DecisionResult{}, false
	}
	receipt, err := okrDecode[okrwire.DecisionReceipt](record)
	if err != nil || receipt.RequestHash != hash {
		return okrwire.DecisionResult{}, false
	}
	receipt.Result.Replayed = true
	return receipt.Result, true
}

func cycleRequestFromProposal(direction, tenure string, proposal okrwire.Proposal, expectedCycle uint64) okrwire.CycleSaveRequest {
	draft := proposal.Draft
	draft.Cycle.DirectionID = okrwire.DirectionID(direction)
	draft.Cycle.TenureID = okrwire.TenureID(tenure)
	draft.Cycle.Status = okrwire.CycleStatusActive
	draft.Cycle.Phase = okrwire.CyclePhaseTracking
	if draft.Cycle.ID == "" {
		draft.Cycle.ID = okrwire.CycleID("cycle-" + okrIDHash(string(proposal.ID)))
	}
	return okrwire.CycleSaveRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		ExpectedRevision: expectedCycle, Cycle: draft.Cycle, Metrics: draft.Metrics, Series: draft.Series,
		Measurement: draft.Measurement,
	}
}

func (s *okrStore) unmute(ctx context.Context, direction, tenure string) (okrwire.DecisionResult, error) {
	now := s.now().UTC()
	guidance, guidanceRevision, err := s.guidanceRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	mute, muteRevision, err := s.muteState(ctx, direction)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	if mute == nil && guidance.State != okrwire.GuidanceMuted && guidance.SnoozedUntil.IsZero() {
		return okrwire.DecisionResult{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
			Decision: okrwire.DecisionUnmute, State: okr.EffectiveState(&guidance, false, now),
			GuidanceRevision: guidance.Revision, Proposal: guidance.Proposal,
		}, nil
	}
	updated, proposal := okr.TransitionDecision(guidance, guidance.Proposal, okrwire.DecisionUnmute, "", now, time.Time{})
	guidanceOp, err := guidancePut(direction, tenure, guidanceRevision, updated)
	if err != nil {
		return okrwire.DecisionResult{}, err
	}
	ops := []modapi.RecordOperation{guidanceOp}
	if mute != nil {
		ops = append(ops, okrRemove(okrStateCollection, okrMuteKey(direction), muteRevision))
	}
	if err := s.commit(ctx, ops); err != nil {
		return okrwire.DecisionResult{}, err
	}
	return okrwire.DecisionResult{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		Decision: okrwire.DecisionUnmute, State: updated.State, GuidanceRevision: updated.Revision, Proposal: proposal,
	}, nil
}
