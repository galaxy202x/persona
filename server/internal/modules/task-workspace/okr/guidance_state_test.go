package okr

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func guidanceCode(err error) okrwire.GuidanceReason {
	if err == nil {
		return ""
	}
	var problem *okrwire.GuidanceProblem
	if !errors.As(err, &problem) || problem == nil {
		return ""
	}
	return problem.Code
}

func TestProposalAllowedAntiNaggingGates(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := now.Add(14 * 24 * time.Hour)
	tests := []struct {
		name              string
		state             okrwire.GuidanceState
		snoozedUntil      time.Time
		snoozeFingerprint string
		fingerprint       string
		everProposed      bool
		adjustment        bool
		want              okrwire.GuidanceReason
	}{
		{name: "muted", state: okrwire.GuidanceMuted, fingerprint: "fp", want: okrwire.ReasonMuted},
		{name: "cooldown", state: okrwire.GuidanceSnoozed, snoozedUntil: until, fingerprint: "new", want: okrwire.ReasonCooldown},
		{name: "same evidence after cooldown", state: okrwire.GuidanceSnoozed, snoozedUntil: now, snoozeFingerprint: "old", fingerprint: "old", want: okrwire.ReasonNoNewEvidence},
		{name: "already proposed", state: okrwire.GuidanceTracking, fingerprint: "old", everProposed: true, want: okrwire.ReasonDuplicateEvidence},
		{name: "new evidence after cooldown", state: okrwire.GuidanceSnoozed, snoozedUntil: now, snoozeFingerprint: "old", fingerprint: "new", want: ""},
		{name: "user requested adjustment", state: okrwire.GuidanceDraftReady, fingerprint: "old", everProposed: true, adjustment: true, want: ""},
		{name: "evidence required", state: okrwire.GuidanceSilentObserving, want: okrwire.ReasonEvidenceRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ProposalAllowed(tc.state, tc.snoozedUntil, tc.snoozeFingerprint, tc.fingerprint,
				tc.everProposed, tc.adjustment, now)
			if code := guidanceCode(got); code != tc.want {
				t.Fatalf("code = %q, want %q (%v)", code, tc.want, got)
			}
		})
	}
}

func TestCalibrationImmutableFields(t *testing.T) {
	baseline, target := 100.0, 80.0
	current := []okrwire.MetricSpec{{
		ID: "latency", Direction: okrwire.LowerIsBetter, Baseline: &baseline, Target: &target,
		DefinitionVersion: "v1",
	}}
	clone := func() []okrwire.MetricSpec {
		out := append([]okrwire.MetricSpec(nil), current...)
		return out
	}

	changedBaseline := clone()
	newBaseline := 90.0
	changedBaseline[0].Baseline = &newBaseline
	if code := guidanceCode(ValidateCalibration(current, changedBaseline, false)); code != okrwire.ReasonBaselineReset {
		t.Fatalf("baseline change code = %s", code)
	}

	relaxedTarget := clone()
	weaker := 90.0
	relaxedTarget[0].Target = &weaker
	if code := guidanceCode(ValidateCalibration(current, relaxedTarget, false)); code != okrwire.ReasonTargetRelaxed {
		t.Fatalf("target relaxation code = %s", code)
	}

	if problem := ValidateCalibration(current, relaxedTarget, true); problem != nil {
		t.Fatalf("explicit user adjustment should permit the next revision: %v", problem)
	}
}

func TestDecisionRequiresCurrentUnexpiredProposal(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	proposal := &okrwire.Proposal{
		ID: "proposal-1", Revision: 3, Status: okrwire.ProposalProposed, ExpiresAt: now.Add(time.Hour),
	}
	if code := guidanceCode(ValidateDecision(proposal, okrwire.DecisionAccept, 2, now)); code != okrwire.ReasonProposalStale {
		t.Fatalf("stale version code = %s", code)
	}
	if code := guidanceCode(ValidateDecision(proposal, okrwire.DecisionAccept, 3, now.Add(2*time.Hour))); code != okrwire.ReasonProposalExpired {
		t.Fatalf("expired proposal code = %s", code)
	}
	proposal.Status = okrwire.ProposalDraft
	if code := guidanceCode(ValidateDecision(proposal, okrwire.DecisionAccept, 3, now)); code != okrwire.ReasonProposalNotActive {
		t.Fatalf("draft decision code = %s", code)
	}

	proposal.Status = okrwire.ProposalProposed
	guidance := okrwire.GuidanceRecord{State: okrwire.GuidanceProposed}
	adjusted, next := TransitionDecision(guidance, proposal, okrwire.DecisionAdjust, "focus on compatibility", now, time.Time{})
	if adjusted.State != okrwire.GuidanceDraftReady || !adjusted.AdjustmentAllowed || next.Revision != 4 {
		t.Fatalf("adjust transition = %+v proposal=%+v", adjusted, next)
	}
	accepted, _ := TransitionDecision(adjusted, next, okrwire.DecisionAccept, "", now, time.Time{})
	if accepted.State != okrwire.GuidanceTracking || accepted.AdjustmentAllowed {
		t.Fatalf("accept transition = %+v", accepted)
	}
}

func TestEffectiveStateAfterSnoozeAndMuteRemoval(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	guidance := &okrwire.GuidanceRecord{State: okrwire.GuidanceSnoozed, SnoozedUntil: until}
	if got := EffectiveState(guidance, false, now); got != okrwire.GuidanceSnoozed {
		t.Fatalf("during snooze = %s", got)
	}
	if got := EffectiveState(guidance, false, until); got != okrwire.GuidanceSilentObserving {
		t.Fatalf("after snooze = %s", got)
	}
	muted := &okrwire.GuidanceRecord{State: okrwire.GuidanceMuted}
	if got := EffectiveState(muted, true, now); got != okrwire.GuidanceMuted {
		t.Fatalf("muted = %s", got)
	}
	if got := EffectiveState(muted, false, now); got != okrwire.GuidanceSilentObserving {
		t.Fatalf("removed mute = %s", got)
	}
}
