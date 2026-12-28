package okr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	// DefaultSnoozeDuration is the quiet period after "later". It only restores proposal eligibility; new evidence
	// is still required when the period ends.
	DefaultSnoozeDuration = 14 * 24 * time.Hour
	// DefaultProposalTTL limits how long one confirmation remains valid.
	DefaultProposalTTL = 30 * 24 * time.Hour
	// MaxKeyResults bounds a focused proposal. The normal recommendation is one to three.
	MaxKeyResults = 4
)

func guidanceProblem(code okrwire.GuidanceReason, format string, args ...any) *okrwire.GuidanceProblem {
	return &okrwire.GuidanceProblem{Code: code, Message: fmt.Sprintf(format, args...)}
}

// EvidenceFingerprint combines structured evidence and source references into the stable identity used by the
// anti-nagging gates. An explicit fingerprint from the caller takes precedence.
func EvidenceFingerprint(evidence []okrwire.Evidence, refs []string, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if len(evidence) == 0 && len(refs) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(struct {
		Evidence []okrwire.Evidence `json:"evidence"`
		Refs     []string           `json:"refs"`
	}{Evidence: evidence, Refs: refs})
	if err != nil {
		return "", fmt.Errorf("encode proposal evidence: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// BaselineFingerprint captures every definition that makes two values directly comparable. Target and budget are
// deliberately excluded: calibrating them does not reset the baseline.
func BaselineFingerprint(metrics []okrwire.MetricSpec) string {
	type baseline struct {
		ID                okrwire.MetricID    `json:"id"`
		Baseline          *float64            `json:"baseline"`
		DefinitionVersion string              `json:"definition_version"`
		RatioScope        *okrwire.RatioScope `json:"ratio_scope"`
	}
	parts := make([]baseline, 0, len(metrics))
	for _, metric := range metrics {
		parts = append(parts, baseline{
			ID: metric.ID, Baseline: metric.Baseline, DefinitionVersion: metric.DefinitionVersion, RatioScope: metric.RatioScope,
		})
	}
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ValidateProposalDraft enforces a focused, evidence-backed target proposal before any state is written.
func ValidateProposalDraft(kind okrwire.ProposalKind, draft okrwire.CycleInput) *okrwire.GuidanceProblem {
	switch kind {
	case okrwire.ProposalInitialDraft, okrwire.ProposalCalibration, okrwire.ProposalNextCycle:
	default:
		return guidanceProblem(okrwire.ReasonInvalidRequest, "kind must be initial_draft, calibration or next_cycle")
	}
	if len(draft.Metrics) == 0 {
		return guidanceProblem(okrwire.ReasonInvalidRequest, "a proposal needs at least one key result")
	}
	if len(draft.Metrics) > MaxKeyResults {
		return guidanceProblem(okrwire.ReasonTooManyKeyResults, "a proposal may contain at most %d key results", MaxKeyResults)
	}
	seen := map[okrwire.MetricID]struct{}{}
	baselines, targets := 0, 0
	for _, metric := range draft.Metrics {
		if _, duplicate := seen[metric.ID]; duplicate {
			return guidanceProblem(okrwire.ReasonInvalidRequest, "duplicate metric id %q", metric.ID)
		}
		seen[metric.ID] = struct{}{}
		if metric.Baseline != nil {
			baselines++
		}
		if metric.Target != nil {
			targets++
		}
	}
	if targets == 0 {
		return guidanceProblem(okrwire.ReasonInvalidRequest, "a target proposal needs at least one numeric target")
	}
	if kind == okrwire.ProposalInitialDraft && baselines == 0 {
		return guidanceProblem(okrwire.ReasonBaselineRequired, "an initial draft needs a measured baseline; no number was invented")
	}
	return nil
}

// ValidateCalibration prevents a leader from quietly lowering ambition or resetting the baseline. User-requested
// adjustment is the only bypass and is consumed after one proposal revision.
func ValidateCalibration(current, proposed []okrwire.MetricSpec, userAdjustment bool) *okrwire.GuidanceProblem {
	if userAdjustment {
		return nil
	}
	before := make(map[okrwire.MetricID]okrwire.MetricSpec, len(current))
	for _, metric := range current {
		before[metric.ID] = metric
	}
	after := make(map[okrwire.MetricID]okrwire.MetricSpec, len(proposed))
	for _, metric := range proposed {
		after[metric.ID] = metric
	}
	for id, old := range before {
		newMetric, ok := after[id]
		if !ok {
			return guidanceProblem(okrwire.ReasonTargetRelaxed, "calibration may not remove key result %q without an explicit user adjustment", id)
		}
		if !sameOptionalNumber(old.Baseline, newMetric.Baseline) ||
			old.DefinitionVersion != newMetric.DefinitionVersion ||
			!reflect.DeepEqual(old.RatioScope, newMetric.RatioScope) {
			return guidanceProblem(okrwire.ReasonBaselineReset, "calibration may not reset the baseline or definition of %q", id)
		}
		if relaxedTarget(old, newMetric) {
			return guidanceProblem(okrwire.ReasonTargetRelaxed, "calibration may not lower the target for %q without an explicit user adjustment", id)
		}
	}
	return nil
}

func sameOptionalNumber(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return sameNumber(*a, *b)
}

func relaxedTarget(old, newMetric okrwire.MetricSpec) bool {
	if old.Target == nil {
		return false
	}
	if newMetric.Target == nil {
		return true
	}
	switch old.Direction {
	case okrwire.LowerIsBetter:
		return *newMetric.Target > *old.Target && !sameNumber(*newMetric.Target, *old.Target)
	case okrwire.HigherIsBetter:
		return *newMetric.Target < *old.Target && !sameNumber(*newMetric.Target, *old.Target)
	default:
		return false
	}
}

// ProposalAllowed applies the durable low-noise gates. everProposed comes from the persistent evidence receipt;
// adjustmentAllowed is set only by an explicit user adjust decision and consumed by the next proposal update.
func ProposalAllowed(
	state okrwire.GuidanceState,
	snoozedUntil time.Time,
	snoozeFingerprint string,
	fingerprint string,
	everProposed bool,
	adjustmentAllowed bool,
	now time.Time,
) *okrwire.GuidanceProblem {
	if fingerprint == "" {
		return guidanceProblem(okrwire.ReasonEvidenceRequired, "a proposal needs structured evidence, evidence references or an evidence fingerprint")
	}
	if state == okrwire.GuidanceMuted {
		return &okrwire.GuidanceProblem{Code: okrwire.ReasonMuted, Message: "the user muted guidance for this direction"}
	}
	if snoozedUntil.After(now) {
		return &okrwire.GuidanceProblem{
			Code: okrwire.ReasonCooldown, Message: "this direction is in its proposal cooldown", RetryAt: snoozedUntil,
		}
	}
	if snoozeFingerprint != "" && fingerprint == snoozeFingerprint {
		return guidanceProblem(okrwire.ReasonNoNewEvidence, "the evidence is unchanged since the user snoozed this proposal")
	}
	if everProposed && !adjustmentAllowed {
		return guidanceProblem(okrwire.ReasonDuplicateEvidence, "this evidence fingerprint was already proposed for this tenure")
	}
	return nil
}

// ValidateDecision checks the proposal version and active status before any user confirmation is applied.
func ValidateDecision(proposal *okrwire.Proposal, action okrwire.DecisionAction, expected uint64, now time.Time) *okrwire.GuidanceProblem {
	if action == okrwire.DecisionUnmute {
		return nil
	}
	if proposal == nil {
		return guidanceProblem(okrwire.ReasonProposalNotFound, "there is no proposal to decide")
	}
	if expected == 0 {
		return guidanceProblem(okrwire.ReasonProposalStale, "expected_version is required for a proposal decision")
	}
	if proposal.Revision != expected {
		return &okrwire.GuidanceProblem{
			Code:       okrwire.ReasonProposalStale,
			Message:    fmt.Sprintf("proposal revision %d does not match expected %d", proposal.Revision, expected),
			ProposalID: proposal.ID, ProposalRevision: proposal.Revision,
		}
	}
	if !proposal.ExpiresAt.IsZero() && !now.Before(proposal.ExpiresAt) {
		return &okrwire.GuidanceProblem{
			Code: okrwire.ReasonProposalExpired, Message: "this proposal has expired",
			ProposalID: proposal.ID, ProposalRevision: proposal.Revision,
		}
	}
	switch action {
	case okrwire.DecisionAccept, okrwire.DecisionAdjust, okrwire.DecisionSnooze, okrwire.DecisionMute:
	default:
		return guidanceProblem(okrwire.ReasonInvalidRequest, "decision must be accept, adjust, snooze, mute or unmute")
	}
	if proposal.Status != okrwire.ProposalProposed {
		return &okrwire.GuidanceProblem{
			Code: okrwire.ReasonProposalNotActive, Message: "this proposal version is not awaiting a decision",
			ProposalID: proposal.ID, ProposalRevision: proposal.Revision,
		}
	}
	return nil
}

// ValidateProposalBinding invalidates a confirmation when its source cycle, active pointer or baseline changed.
func ValidateProposalBinding(
	proposal okrwire.Proposal,
	source *okrwire.CycleSnapshot,
	pointerCycleID okrwire.CycleID,
	directionEnded bool,
	now time.Time,
) *okrwire.GuidanceProblem {
	if directionEnded {
		return guidanceProblem(okrwire.ReasonDirectionEnded, "the direction has ended; its proposal can no longer be confirmed")
	}
	if !proposal.ExpiresAt.IsZero() && !now.Before(proposal.ExpiresAt) {
		return &okrwire.GuidanceProblem{Code: okrwire.ReasonProposalExpired, Message: "this proposal has expired", ProposalID: proposal.ID}
	}
	if proposal.SourceCycleID != "" {
		if source == nil || source.Cycle.ID != proposal.SourceCycleID {
			return guidanceProblem(okrwire.ReasonCycleChanged, "the proposal's source cycle no longer exists")
		}
		if source.Cycle.Status == okrwire.CycleStatusArchived {
			return guidanceProblem(okrwire.ReasonCycleChanged, "the proposal's source cycle was archived")
		}
		if proposal.BaselineFingerprint != "" {
			current := BaselineFingerprint(source.Metrics)
			if current != proposal.BaselineFingerprint {
				return guidanceProblem(okrwire.ReasonBaselineChanged, "the cycle baseline or measurement definition changed after this proposal")
			}
		}
	}
	if proposal.Kind == okrwire.ProposalNextCycle {
		if pointerCycleID != "" && pointerCycleID != proposal.SourceCycleID {
			return guidanceProblem(okrwire.ReasonCycleChanged, "the active cycle changed after this proposal")
		}
		return nil
	}
	if proposal.BoundCycleID != "" && pointerCycleID != proposal.BoundCycleID {
		return guidanceProblem(okrwire.ReasonCycleChanged, "the active cycle changed after this proposal")
	}
	if proposal.BoundCycleID == "" && pointerCycleID != "" {
		return guidanceProblem(okrwire.ReasonCycleChanged, "a cycle was created after this initial proposal")
	}
	return nil
}

// TransitionDecision returns new guidance and proposal values. It performs no I/O and is the only decision state
// transition used by the persistence service.
func TransitionDecision(
	guidance okrwire.GuidanceRecord,
	proposal *okrwire.Proposal,
	action okrwire.DecisionAction,
	feedback string,
	now time.Time,
	snoozeUntil time.Time,
) (okrwire.GuidanceRecord, *okrwire.Proposal) {
	guidance.Revision++
	guidance.UpdatedAt = now
	if proposal != nil {
		copy := *proposal
		copy.UpdatedAt = now
		proposal = &copy
		guidance.Proposal = proposal
	}
	switch action {
	case okrwire.DecisionAccept:
		guidance.State = okrwire.GuidanceTracking
		guidance.AdjustmentAllowed = false
		if proposal != nil {
			proposal.Status = okrwire.ProposalAccepted
		}
	case okrwire.DecisionAdjust:
		guidance.State = okrwire.GuidanceDraftReady
		guidance.AdjustmentAllowed = true
		if proposal != nil {
			proposal.Revision++
			proposal.Status = okrwire.ProposalAdjustmentRequest
			proposal.Feedback = feedback
		}
	case okrwire.DecisionSnooze:
		guidance.State = okrwire.GuidanceSnoozed
		guidance.SnoozedUntil = snoozeUntil
		if proposal != nil {
			guidance.SnoozeEvidenceFingerprint = proposal.EvidenceFingerprint
			proposal.Status = okrwire.ProposalSnoozed
		}
	case okrwire.DecisionMute:
		guidance.State = okrwire.GuidanceMuted
		if proposal != nil {
			proposal.Status = okrwire.ProposalWithdrawn
		}
	case okrwire.DecisionUnmute:
		guidance.State = okrwire.GuidanceSilentObserving
		guidance.SnoozedUntil = time.Time{}
		guidance.SnoozeEvidenceFingerprint = ""
		guidance.AdjustmentAllowed = false
		if proposal != nil && proposal.Status != okrwire.ProposalAccepted {
			proposal.Status = okrwire.ProposalWithdrawn
		}
	}
	return guidance, proposal
}

// EffectiveState computes the user-visible state without writing on read. In particular, an expired snooze merely
// becomes eligible for new evidence; it does not create or resurface a proposal by itself.
func EffectiveState(guidance *okrwire.GuidanceRecord, muted bool, now time.Time) okrwire.GuidanceState {
	if muted {
		return okrwire.GuidanceMuted
	}
	if guidance == nil {
		return okrwire.GuidanceSilentObserving
	}
	if guidance.State == okrwire.GuidanceSnoozed {
		if guidance.SnoozedUntil.After(now) {
			return okrwire.GuidanceSnoozed
		}
		return okrwire.GuidanceSilentObserving
	}
	if guidance.Proposal != nil {
		switch guidance.Proposal.Status {
		case okrwire.ProposalProposed:
			return okrwire.GuidanceProposed
		case okrwire.ProposalDraft, okrwire.ProposalAdjustmentRequest:
			return okrwire.GuidanceDraftReady
		case okrwire.ProposalAccepted:
			return okrwire.GuidanceTracking
		}
	}
	if guidance.State == okrwire.GuidanceMuted {
		// The direction-level mute was explicitly removed, possibly through another tenure or device.
		return okrwire.GuidanceSilentObserving
	}
	return guidance.State
}

// SnoozeDeadline applies the default fourteen-day cooldown. An explicit deadline may be used by tests or migrations
// but must be in the future.
func SnoozeDeadline(now time.Time, days int, until time.Time) (time.Time, *okrwire.GuidanceProblem) {
	if !until.IsZero() {
		if !until.After(now) {
			return time.Time{}, guidanceProblem(okrwire.ReasonInvalidRequest, "snooze_until must be in the future")
		}
		return until.UTC(), nil
	}
	if days < 0 || days > 3650 {
		return time.Time{}, guidanceProblem(okrwire.ReasonInvalidRequest, "snooze_days must be between 0 and 3650")
	}
	if days == 0 {
		days = int(DefaultSnoozeDuration / (24 * time.Hour))
	}
	return now.Add(time.Duration(days) * 24 * time.Hour).UTC(), nil
}

// ReviewBoard derives the cycle review exclusively from primary-series reconciliations on the board.
func ReviewBoard(board okrwire.Board, now time.Time) okrwire.CycleReview {
	review := okrwire.CycleReview{Ready: false, Achieved: true, Metrics: []okrwire.MetricReview{}, CheckedAt: now}
	if board.Cycle != nil {
		review.CycleID = board.Cycle.Cycle.ID
	}
	targets := 0
	allConfirmed := true
	for _, metric := range board.Metrics {
		if metric.Metric.Target == nil {
			continue
		}
		targets++
		state, ok := primarySeriesState(metric)
		item := okrwire.MetricReview{MetricID: metric.Metric.ID}
		if !ok {
			item.Reason = "no measurement series"
			review.Achieved = false
			review.Missing = append(review.Missing, string(metric.Metric.ID)+":no_series")
			allConfirmed = false
			review.Metrics = append(review.Metrics, item)
			continue
		}
		item.TargetStatus = state.TargetStatus
		item.MeasurementTrust = state.MeasurementTrust
		item.Achieved = state.TargetStatus == okrwire.TargetAchieved &&
			state.MeasurementTrust == okrwire.MeasurementTrusted
		switch {
		case state.TargetStatus != okrwire.TargetAchieved:
			item.Reason = "target not achieved"
			review.Achieved = false
		case state.MeasurementTrust != okrwire.MeasurementTrusted:
			item.Reason = "measurement is not trusted"
			review.Achieved = false
		}
		if !item.Achieved {
			allConfirmed = false
		}
		review.Metrics = append(review.Metrics, item)
	}
	if targets == 0 {
		review.Achieved = false
		allConfirmed = false
		review.Missing = append(review.Missing, "no_configured_targets")
	}
	review.Ready = targets > 0 && allConfirmed
	return review
}

func primarySeriesState(metric okrwire.MetricBoard) (okrwire.SeriesState, bool) {
	if len(metric.Series) == 0 {
		return okrwire.SeriesState{}, false
	}
	for _, state := range metric.Series {
		if state.Series.ID == metric.PrimarySeriesID || state.Series.Role == okrwire.SeriesPrimary {
			return state, true
		}
	}
	return metric.Series[0], true
}

// ReadinessFor reports whether silent gathering found both substantive delivery evidence and a quantified baseline.
func ReadinessFor(board okrwire.Board, evidenceCount int, fingerprint string, now time.Time) okrwire.Readiness {
	readiness := okrwire.Readiness{
		EvidenceFingerprint: fingerprint, Missing: []okrwire.ReadinessGap{}, CheckedAt: now,
	}
	readiness.DeliveryEvidence = evidenceCount > 0
	for _, metric := range board.Metrics {
		if metric.Metric.Baseline != nil {
			readiness.BaselineEvidence = true
			break
		}
	}
	if !readiness.DeliveryEvidence {
		readiness.Missing = append(readiness.Missing, okrwire.ReadinessNoDelivery)
	}
	if !readiness.BaselineEvidence {
		readiness.Missing = append(readiness.Missing, okrwire.ReadinessNoBaseline)
	}
	readiness.Ready = readiness.DeliveryEvidence && readiness.BaselineEvidence
	return readiness
}
