package policy

import (
	"context"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func baseReq() Request {
	return Request{
		SchemaVersion: SchemaVersion,
		TodoID:        "todo-1",
		Revision:      "rev-1",
		AttemptID:     "att-1",
		PolicyVersion: "p1",
		ActionKey:     "key-1",
		Phase:         PhaseInitial,
		Signal:        SignalNone,
		AllowedRoutes: []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55},
	}
}

// TestInitialRoutesTable replays every deliverable row of the routing table.
func TestInitialRoutesTable(t *testing.T) {
	cases := []struct {
		name       string
		taskType   string
		wantAction string
		wantRoute  string
		wantReason string
	}{
		{"complex architecture -> neon_xhigh", TypeArchitecture, ActionRoute, RouteNeonXHigh, ReasonComplexArchitecture},
		{"complex plan -> neon_xhigh", TypeComplexPlan, ActionRoute, RouteNeonXHigh, ReasonComplexPlan},
		{"standard plan -> seed", TypePlan, ActionRoute, RouteSeed, ReasonStandardPlan},
		{"development -> seed", TypeDevelopment, ActionRoute, RouteSeed, ReasonDevelopment},
		{"frontend coding -> seed", TypeFrontend, ActionRoute, RouteSeed, ReasonFrontendCoding},
		{"review -> neon_medium", TypeReview, ActionRoute, RouteNeonMedium, ReasonCodeReview},
		{"visual -> neon_high", TypeVisual, ActionRoute, RouteNeonHigh, ReasonVisualDesign},
		{"diagnose -> seed", TypeDiagnose, ActionRoute, RouteSeed, ReasonDiagnosis},
		{"research keeps original", TypeResearch, ActionKeep, "", ReasonResearchKeep},
		{"unknown keeps original", TypeUnknown, ActionKeep, "", ReasonUnknownClassification},
		{"empty type keeps original", "", ActionKeep, "", ReasonUnknownClassification},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := baseReq()
			req.TaskType = tc.taskType
			got := Decide(req)
			if got.Action != tc.wantAction || got.Route != tc.wantRoute || got.Reason != tc.wantReason {
				t.Fatalf("Decide = %+v, want action=%s route=%s reason=%s", got, tc.wantAction, tc.wantRoute, tc.wantReason)
			}
			if got.ActionKey != req.ActionKey || got.Revision != req.Revision || got.PolicyVersion != req.PolicyVersion {
				t.Fatalf("correlation fields not echoed: %+v", got)
			}
			if got.SchemaVersion != SchemaVersion {
				t.Fatalf("schema_version = %d", got.SchemaVersion)
			}
		})
	}
}

// TestReviewRouteNeonMediumToAstra pins the post-ADE route contract: code
// review starts on native AGY Neon Medium and hands off to Astra. A legacy
// sol_max whitelist remains accepted only for old Hub snapshots.
func TestReviewRouteNeonMediumToAstra(t *testing.T) {
	t.Run("initial review prefers neon_medium", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeReview
		got := Decide(req)
		if got.Action != ActionRoute || got.Route != RouteNeonMedium || got.Reason != ReasonCodeReview {
			t.Fatalf("review initial = %+v, want route neon_medium/code_review", got)
		}
	})
	t.Run("old seed/sol_max projection does not impersonate medium", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeReview
		// The stale hub projection before the route correction.
		req.AllowedRoutes = []string{RouteSeed, RouteSolMax}
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonRouteNotAllowed || got.Route != "" {
			t.Fatalf("review without neon_medium must keep route_not_allowed, got %+v", got)
		}
	})
	t.Run("second quality failure escalates neon_medium to astra", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeReview
		req.CurrentRoute = RouteNeonMedium
		req.QualityFailures = intPtr(2)
		req.TriggerID = "review-event-1"
		req.FailureID = "review-defect-1"
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteAstra || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("review second failure = %+v, want handoff astra", got)
		}
	})
	t.Run("legacy sol_max whitelist remains compatible", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeReview
		req.CurrentRoute = RouteNeonMedium
		req.AllowedRoutes = []string{RouteNeonMedium, RouteSolMax}
		req.QualityFailures = intPtr(2)
		req.TriggerID = "review-event-legacy"
		req.FailureID = "review-defect-legacy"
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteSolMax || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("legacy review handoff = %+v, want handoff sol_max", got)
		}
	})
	t.Run("second quality failure fails closed when astra absent", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeReview
		req.CurrentRoute = RouteNeonMedium
		req.AllowedRoutes = []string{RouteNeonMedium}
		req.QualityFailures = intPtr(2)
		req.TriggerID = "review-event-2"
		req.FailureID = "review-defect-2"
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNextRouteNotAllowed {
			t.Fatalf("review handoff without astra must keep next_route_not_allowed, got %+v", got)
		}
	})
}

// TestSameCoreResearchVsComplexPlan is the same-core contrast required by
// batch 4: both may arrive with a core role, but only complex_plan enters the
// architecture chain. Research must stay on the original core dispatch.
func TestSameCoreResearchVsComplexPlan(t *testing.T) {
	research := baseReq()
	research.TaskType = TypeResearch
	gotResearch := Decide(research)
	if gotResearch.Action != ActionKeep || gotResearch.Route != "" {
		t.Fatalf("core research must keep original dispatch, got %+v", gotResearch)
	}

	complexPlan := baseReq()
	complexPlan.TaskType = TypeComplexPlan
	gotComplex := Decide(complexPlan)
	if gotComplex.Action != ActionRoute || gotComplex.Route != RouteNeonXHigh {
		t.Fatalf("core complex_plan must route to neon_xhigh, got %+v", gotComplex)
	}

	architecture := baseReq()
	architecture.TaskType = TypeArchitecture
	gotArch := Decide(architecture)
	if gotArch.Route != RouteNeonXHigh {
		t.Fatalf("architecture must route to neon_xhigh, got %+v", gotArch)
	}
}

// TestExplicitLockPrecedence covers shutdown/manual lock and explicit choice:
// a locked snapshot never changes the dispatch even when the type is high tier.
func TestExplicitLockPrecedence(t *testing.T) {
	for _, tt := range []struct {
		name string
		lock bool
	}{
		{"locked architecture keeps", true},
		{"unlocked architecture routes", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := baseReq()
			req.TaskType = TypeArchitecture
			req.Locked = tt.lock
			got := Decide(req)
			if tt.lock {
				if got.Action != ActionKeep || got.Reason != ReasonLockedKeep {
					t.Fatalf("locked must keep with locked reason, got %+v", got)
				}
			} else if got.Action != ActionRoute || got.Route != RouteNeonXHigh {
				t.Fatalf("unlocked must route, got %+v", got)
			}
		})
	}
}

// TestAllowedRoutesGate verifies the whitelist/preset gating and the missing
// preset safe fallback for tiers that lack the chain.
func TestAllowedRoutesGate(t *testing.T) {
	t.Run("preferred missing from preset keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeArchitecture
		// Revision 95 architecture preset absent on this tier: only seed allowed.
		req.AllowedRoutes = []string{RouteSeed, RouteSolMax}
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonRouteNotAllowed {
			t.Fatalf("want route_not_allowed keep, got %+v", got)
		}
	})
	t.Run("empty allowed routes keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeDevelopment
		req.AllowedRoutes = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes {
			t.Fatalf("want no_allowed_routes keep, got %+v", got)
		}
	})
	t.Run("unknown alias keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeDevelopment
		req.AllowedRoutes = []string{"seed", "gpt-unknown-9"}
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonInvalidRouteAlias {
			t.Fatalf("want invalid_route_alias keep, got %+v", got)
		}
	})
}

// TestQualityFailureCountRules replays batch 3: missing count and zero are not
// escalation; 1 retries; 2 hands off to the next chain tier; 3+ stays.
func TestQualityFailureCountRules(t *testing.T) {
	identity := func(req Request) Request {
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		return req
	}

	t.Run("missing count never guesses", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.QualityFailures = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountMissing {
			t.Fatalf("missing count must keep, got %+v", got)
		}
	})
	t.Run("zero is not a failure", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.QualityFailures = intPtr(0)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountZero {
			t.Fatalf("zero must keep, got %+v", got)
		}
	})
	t.Run("negative count invalid keeps", func(t *testing.T) {
		req := identity(baseReq())
		req.QualityFailures = intPtr(-1)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountInvalid {
			t.Fatalf("negative must keep, got %+v", got)
		}
	})
	t.Run("first failure retries same route", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first failure must retry without route, got %+v", got)
		}
	})
	t.Run("second failure escalates seed to astra", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteAstra || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("second failure must handoff to astra, got %+v", got)
		}
	})
	t.Run("second architecture failure escalates neon_xhigh to astra", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeArchitecture
		req.CurrentRoute = RouteNeonXHigh
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteAstra {
			t.Fatalf("architecture second failure must handoff to astra, got %+v", got)
		}
	})
	t.Run("second visual failure escalates neon_high to opus_5_5", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeVisual
		req.CurrentRoute = RouteNeonHigh
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteOpus55 {
			t.Fatalf("visual second failure must handoff to opus_5_5, got %+v", got)
		}
	})
	t.Run("third and later stay", func(t *testing.T) {
		for _, n := range []int{3, 4, 10} {
			req := identity(baseReq())
			req.TaskType = TypeDevelopment
			req.CurrentRoute = RouteSolMax
			req.QualityFailures = intPtr(n)
			got := Decide(req)
			if got.Action != ActionKeep || got.Reason != ReasonQualityStayAfter {
				t.Fatalf("n=%d must stay, got %+v", n, got)
			}
		}
	})
	t.Run("missing identity rejects execution action", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeDevelopment
		req.QualityFailures = intPtr(1)
		// trigger/failure ids empty
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonExecutionIdentityMissing {
			t.Fatalf("missing identity must keep, got %+v", got)
		}
	})
}

// TestQualityWhitelistFailClosed replays review finding P1: on the second
// quality failure an omitted or empty allowed_routes list must keep (never
// read as "all routes allowed" and hand off), while a non-empty list that
// omits the next tier keeps with the not-allowed reason. A list that contains
// the next tier is the legitimate handoff control.
func TestQualityWhitelistFailClosed(t *testing.T) {
	qualityTwo := func(allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(2)
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		req.AllowedRoutes = allowed
		return req
	}

	t.Run("omitted whitelist keeps", func(t *testing.T) {
		req := qualityTwo(nil)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes || got.Route != "" {
			t.Fatalf("omitted whitelist must fail closed, got %+v", got)
		}
	})
	t.Run("empty whitelist keeps", func(t *testing.T) {
		req := qualityTwo([]string{})
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes || got.Route != "" {
			t.Fatalf("empty whitelist must fail closed, got %+v", got)
		}
	})
	// Contract line 51: the first failure is a non-route retry ("1 retry",
	// route empty); only the second failure needs a whitelisted next tier.
	// An omitted/empty whitelist therefore must NOT block the first retry.
	t.Run("omitted whitelist still retries first failure", func(t *testing.T) {
		req := qualityTwo(nil)
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", got)
		}
	})
	t.Run("empty whitelist still retries first failure", func(t *testing.T) {
		req := qualityTwo([]string{})
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", got)
		}
	})
	t.Run("whitelist without next tier keeps", func(t *testing.T) {
		req := qualityTwo([]string{RouteSeed})
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNextRouteNotAllowed || got.Route != "" {
			t.Fatalf("next tier absent must keep, got %+v", got)
		}
	})
	t.Run("whitelist containing next tier hands off", func(t *testing.T) {
		req := qualityTwo([]string{RouteSeed, RouteAstra})
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteAstra || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("valid whitelist must hand off to astra, got %+v", got)
		}
	})
	t.Run("architecture empty whitelist keeps", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeArchitecture
		req.CurrentRoute = RouteNeonXHigh
		req.QualityFailures = intPtr(2)
		req.TriggerID = "e"
		req.FailureID = "f"
		req.AllowedRoutes = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes {
			t.Fatalf("architecture empty whitelist must keep, got %+v", got)
		}
	})
}

// TestInvalidTaskTypeQualityFallback replays review finding P2: an
// unrecognized task_type must stay distinct from the valid "unknown" enum and
// must block both the first-failure retry and the second-failure handoff. An
// explicit, valid unknown still follows the route-independent retry rule.
func TestInvalidTaskTypeQualityFallback(t *testing.T) {
	execQuality := func(n int, taskType string, allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(n)
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		req.AllowedRoutes = allowed
		return req
	}

	t.Run("invalid type blocks first retry", func(t *testing.T) {
		got := Decide(execQuality(1, "super-architecture-x", []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonInvalidTaskType || got.Route != "" {
			t.Fatalf("invalid type must keep before retry, got %+v", got)
		}
	})
	t.Run("invalid type blocks second handoff", func(t *testing.T) {
		got := Decide(execQuality(2, "super-architecture-x", []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonInvalidTaskType || got.Route != "" {
			t.Fatalf("invalid type must keep before handoff, got %+v", got)
		}
	})
	t.Run("invalid type with missing count still reports invalid type", func(t *testing.T) {
		req := execQuality(0, "super-architecture-x", nil)
		req.QualityFailures = nil
		got := Decide(req)
		if got.Reason != ReasonInvalidTaskType {
			t.Fatalf("invalid type must be reported first, got %+v", got)
		}
	})
	t.Run("valid unknown still retries on first failure", func(t *testing.T) {
		got := Decide(execQuality(1, TypeUnknown, []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionRetry || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("explicit unknown is a valid enum and first failure still retries, got %+v", got)
		}
	})
	t.Run("valid unknown second failure has no chain and keeps", func(t *testing.T) {
		got := Decide(execQuality(2, TypeUnknown, []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonNoNextRoute {
			t.Fatalf("unknown has no chain and must keep, got %+v", got)
		}
	})
	t.Run("invalid type at initial phase still classifies as unknown keep", func(t *testing.T) {
		req := baseReq()
		req.TaskType = "super-architecture-x"
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonUnknownClassification {
			t.Fatalf("initial invalid type keeps as unknown classification, got %+v", got)
		}
	})
}

// TestStallObservationOnly replays contract batch 8 (overriding batch 3): in
// every mode and regardless of confirmation, identity completeness or chain
// depth, a stall signal is observation-only. The plugin must always keep with
// an empty route and never hand off, retry or escalate.
func TestStallObservationOnly(t *testing.T) {
	taskTypes := []string{TypeDiagnose, TypeArchitecture, TypeDevelopment, TypeVisual, TypePlan}
	currentRoutes := []string{RouteSeed, RouteNeonXHigh, RouteNeonHigh, ""}
	for _, tt := range []struct {
		name      string
		confirmed bool
		identity  bool
	}{
		{"unconfirmed without identity", false, false},
		{"unconfirmed with identity", false, true},
		{"confirmed without identity", true, false},
		{"confirmed with complete identity and next tier", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, taskType := range taskTypes {
				for _, current := range currentRoutes {
					req := baseReq()
					req.Phase = PhaseExecution
					req.Signal = SignalStalled
					req.TaskType = taskType
					req.CurrentRoute = current
					req.StallConfirmed = tt.confirmed
					if tt.identity {
						req.TriggerID = "event-1"
						req.FailureID = "defect-1"
					}
					got := Decide(req)
					if got.Action != ActionKeep || got.Route != "" {
						t.Fatalf("stall task=%s current=%s confirmed=%v identity=%v: want keep with empty route, got %+v",
							taskType, current, tt.confirmed, tt.identity, got)
					}
					if got.Reason != ReasonStalledObservationOnly {
						t.Fatalf("stall task=%s: want %s, got %s", taskType, ReasonStalledObservationOnly, got.Reason)
					}
				}
			}
		})
	}
}

// TestStallDoesNotTouchQualityCounter is the invariant that a stall signal must
// not be converted into or counted as a quality failure: feeding the same
// snapshot with signal=stalled versus signal=quality keeps the quality rule
// independent, and a stall response never carries a route even when a quality
// count is also present on the request.
func TestStallDoesNotTouchQualityCounter(t *testing.T) {
	req := baseReq()
	req.Phase = PhaseExecution
	req.Signal = SignalStalled
	req.TaskType = TypeDevelopment
	req.CurrentRoute = RouteSeed
	req.StallConfirmed = true
	req.TriggerID = "e1"
	req.FailureID = "f1"
	// A quality count riding along must not turn the stall into an escalation.
	req.QualityFailures = intPtr(2)
	got := Decide(req)
	if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonStalledObservationOnly {
		t.Fatalf("stall with quality count must stay observation-only keep, got %+v", got)
	}

	// The quality path itself is unchanged by the batch-8 stall lockdown.
	q := baseReq()
	q.Phase = PhaseExecution
	q.Signal = SignalQuality
	q.TaskType = TypeDevelopment
	q.CurrentRoute = RouteSeed
	q.TriggerID = "e2"
	q.FailureID = "f2"
	q.QualityFailures = intPtr(2)
	qGot := Decide(q)
	if qGot.Action != ActionHandoff || qGot.Route != RouteAstra {
		t.Fatalf("quality second failure must still handoff, got %+v", qGot)
	}
}

// TestOutOfOrderSignals checks phase/signal ordering: quality or stalled
// signals arriving at initial/review decision points never escalate.
func TestOutOfOrderSignals(t *testing.T) {
	for _, phase := range []string{PhaseInitial, PhaseReview} {
		for _, signal := range []string{SignalQuality, SignalStalled} {
			req := baseReq()
			req.Phase = phase
			req.Signal = signal
			req.TaskType = TypeDevelopment
			req.QualityFailures = intPtr(2)
			req.StallConfirmed = true
			got := Decide(req)
			if got.Action != ActionKeep || got.Reason != ReasonExecutionSignalOutOfPhase {
				t.Fatalf("phase=%s signal=%s must be out-of-phase keep, got %+v", phase, signal, got)
			}
		}
	}
}

// TestMixedTaskRejudgedPerPhase proves the plugin is stateless and each phase
// re-declares its type: a frontend first dispatch is rejudged as frontend in
// execution, then a later review phase carrying a new visual type does not
// inherit the frontend route.
func TestMixedTaskRejudgedPerPhase(t *testing.T) {
	// Phase 1: frontend coding first dispatch -> seed.
	first := baseReq()
	first.Phase = PhaseInitial
	first.TaskType = TypeFrontend
	if got := Decide(first); got.Route != RouteSeed {
		t.Fatalf("frontend first route = %s", got.Route)
	}

	// Phase 2: quality second failure on the frontend stage -> astra.
	rework := baseReq()
	rework.Phase = PhaseExecution
	rework.TaskType = TypeFrontend
	rework.Signal = SignalQuality
	rework.CurrentRoute = RouteSeed
	rework.QualityFailures = intPtr(2)
	rework.TriggerID = "e2"
	rework.FailureID = "f2"
	if got := Decide(rework); got.Action != ActionHandoff || got.Route != RouteAstra {
		t.Fatalf("frontend rework = %+v", got)
	}

	// Phase 3: a new visual deliverable in a later stage is re-declared and
	// must not inherit seed/astra from the frontend stage.
	visual := baseReq()
	visual.Phase = PhaseInitial
	visual.TaskType = TypeVisual
	if got := Decide(visual); got.Route != RouteNeonHigh {
		t.Fatalf("later visual stage must rejudge to neon_high, got %+v", got)
	}
}

// TestInvalidEnvelopeFallsBack covers schema/phase/signal/type validation.
func TestInvalidEnvelopeFallsBack(t *testing.T) {
	t.Run("wrong schema", func(t *testing.T) {
		req := baseReq()
		req.SchemaVersion = 2
		if got := Decide(req); got.Reason != ReasonUnsupportedSchema {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("missing phase", func(t *testing.T) {
		req := baseReq()
		req.Phase = ""
		if got := Decide(req); got.Reason != ReasonMissingPhase {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("bad phase", func(t *testing.T) {
		req := baseReq()
		req.Phase = "live"
		if got := Decide(req); got.Reason != ReasonInvalidPhase {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("bad signal", func(t *testing.T) {
		req := baseReq()
		req.Signal = "weird"
		if got := Decide(req); got.Reason != ReasonInvalidSignal {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("illegal task type becomes unknown keep", func(t *testing.T) {
		req := baseReq()
		req.TaskType = "super-architecture-x"
		if got := Decide(req); got.Action != ActionKeep || got.Reason != ReasonUnknownClassification {
			t.Fatalf("got %+v", got)
		}
	})
}

// TestTimeoutAndCancellationFallback verifies the context guard used by the
// tool layer.
func TestTimeoutAndCancellationFallback(t *testing.T) {
	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(ctx, req)
		if got.Action != ActionKeep || got.Reason != ReasonCancelledFallback {
			t.Fatalf("cancelled ctx must fallback keep, got %+v", got)
		}
	})
	t.Run("deadline exceeded maps to timeout", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(ctx, req)
		if got.Action != ActionKeep || got.Reason != ReasonTimeoutFallback {
			t.Fatalf("expired deadline must fallback keep, got %+v", got)
		}
	})
	t.Run("background context decides normally", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(context.Background(), req)
		if got.Action != ActionRoute || got.Route != RouteNeonXHigh {
			t.Fatalf("background ctx should route, got %+v", got)
		}
	})
}

// TestOutOfPhaseExecutionSignalsAllFailClosed verifies that every execution-phase
// signal (not only quality/stalled, but also progress/external/decision) fails
// closed on initial and review phases instead of proposing a first-dispatch route.
func TestOutOfPhaseExecutionSignalsAllFailClosed(t *testing.T) {
	execSignals := []string{SignalQuality, SignalStalled, SignalProgress, SignalExternal, SignalDecision}
	for _, phase := range []string{PhaseInitial, PhaseReview} {
		for _, signal := range execSignals {
			t.Run(phase+"/"+signal, func(t *testing.T) {
				req := baseReq()
				req.Phase = phase
				req.Signal = signal
				req.TaskType = TypeArchitecture
				got := Decide(req)
				if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonExecutionSignalOutOfPhase {
					t.Fatalf("phase=%s signal=%s: got %+v, want keep/%s", phase, signal, got, ReasonExecutionSignalOutOfPhase)
				}
			})
		}
		for _, signal := range []string{"", SignalNone} {
			t.Run(phase+"/allowed_signal_"+signal, func(t *testing.T) {
				req := baseReq()
				req.Phase = phase
				req.Signal = signal
				req.TaskType = TypeArchitecture
				got := Decide(req)
				if got.Action != ActionRoute || got.Route != RouteNeonXHigh {
					t.Fatalf("phase=%s signal=%q: got %+v, want route %s", phase, signal, got, RouteNeonXHigh)
				}
			})
		}
	}
}

// TestWhitespaceExecutionIdentityFailsClosed verifies that blank or whitespace-only
// trigger_id / failure_id values cannot satisfy execution identity checks for
// retry or handoff.
func TestWhitespaceExecutionIdentityFailsClosed(t *testing.T) {
	cases := []struct {
		name      string
		triggerID string
		failureID string
		failures  int
	}{
		{"retry blank trigger", "   ", "defect-1", 1},
		{"retry blank failure", "event-1", "\t\n", 1},
		{"retry both blank", " \t ", "\r\n", 1},
		{"handoff blank trigger", "   ", "defect-1", 2},
		{"handoff blank failure", "event-1", "\t\n", 2},
		{"handoff both blank", " \t ", "\r\n", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := baseReq()
			req.Phase = PhaseExecution
			req.Signal = SignalQuality
			req.TaskType = TypeDevelopment
			req.CurrentRoute = RouteSeed
			req.QualityFailures = intPtr(tc.failures)
			req.TriggerID = tc.triggerID
			req.FailureID = tc.failureID
			got := Decide(req)
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonExecutionIdentityMissing {
				t.Fatalf("%s: got %+v, want keep/%s", tc.name, got, ReasonExecutionIdentityMissing)
			}
		})
	}
}

// TestPolicyInvariantsSeededProperty exercises Decide over deterministic seeded
// request combinations to verify fail-closed and contract invariants with
// anti-vacuity coverage counters.
func TestPolicyInvariantsSeededProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	schemas := []int{0, 1, 1, 1, 1, 2}
	phases := []string{"", PhaseInitial, PhaseReview, PhaseExecution, PhaseExecution, "live"}
	signals := []string{"", SignalNone, SignalProgress, SignalExternal, SignalDecision, SignalStalled, SignalQuality, SignalQuality, "weird"}
	taskTypes := []string{
		"", TypeArchitecture, TypeComplexPlan, TypePlan, TypeResearch,
		TypeDevelopment, TypeFrontend, TypeReview, TypeVisual, TypeDiagnose,
		TypeUnknown, "invalid_type",
	}
	allRoutes := []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55}
	currentRoutes := append([]string{"", "", "unknown_route", " seed "}, allRoutes...)
	ids := []string{"", "   ", "\t\n", "id-1", "id-1", "id-1"}
	counts := []*int{nil, intPtr(-1), intPtr(0), intPtr(1), intPtr(2), intPtr(2), intPtr(3)}

	var (
		seenKeep            int
		seenRoute           int
		seenRetry           int
		seenHandoff         int
		seenLegacyHandoff   int
		seenOutOfPhaseNonQS int
		seenBlankIdentity   int
		seenStalled         int
		seenLocked          int
		seenInvalidAlias    int
		seenInvalidTaskType int
	)

	const iterations = 6000
	for i := 0; i < iterations; i++ {
		var allowedRoutes []string
		switch rng.Intn(7) {
		case 0:
			allowedRoutes = nil
		case 1:
			allowedRoutes = []string{}
		case 2:
			allowedRoutes = []string{allRoutes[rng.Intn(len(allRoutes))], "bad_alias"}
		case 3:
			// Exercise legacy sol_max whitelist without astra.
			allowedRoutes = []string{RouteSeed, RouteNeonMedium, RouteNeonXHigh, RouteSolMax}
		default:
			k := 2 + rng.Intn(len(allRoutes)-1)
			allowedRoutes = make([]string, k)
			for j := range allowedRoutes {
				allowedRoutes[j] = allRoutes[rng.Intn(len(allRoutes))]
			}
		}

		req := Request{
			SchemaVersion:   schemas[rng.Intn(len(schemas))],
			ActionKey:       "ak-prop",
			Revision:        "rev-prop",
			PolicyVersion:   "pv-prop",
			Phase:           phases[rng.Intn(len(phases))],
			TaskType:        taskTypes[rng.Intn(len(taskTypes))],
			Signal:          signals[rng.Intn(len(signals))],
			AllowedRoutes:   allowedRoutes,
			CurrentRoute:    currentRoutes[rng.Intn(len(currentRoutes))],
			Locked:          rng.Intn(5) == 0,
			QualityFailures: counts[rng.Intn(len(counts))],
			StallConfirmed:  rng.Intn(2) == 0,
			TriggerID:       ids[rng.Intn(len(ids))],
			FailureID:       ids[rng.Intn(len(ids))],
		}

		got := Decide(req)

		if got.SchemaVersion != SchemaVersion {
			t.Fatalf("iter %d: schema_version=%d", i, got.SchemaVersion)
		}
		if got.ActionKey != req.ActionKey || got.Revision != req.Revision || got.PolicyVersion != req.PolicyVersion {
			t.Fatalf("iter %d: correlation echo mismatch: got=%+v req=%+v", i, got, req)
		}
		if got.Reason == "" || len(got.Reason) > 80 || Explain(got.Reason) == "unknown policy reason" {
			t.Fatalf("iter %d: unexplained or invalid reason %q", i, got.Reason)
		}

		switch got.Action {
		case ActionKeep:
			seenKeep++
			if got.Route != "" {
				t.Fatalf("iter %d: keep response carried route %q", i, got.Route)
			}
		case ActionRoute:
			seenRoute++
			if req.SchemaVersion != SchemaVersion || req.Locked {
				t.Fatalf("iter %d: route emitted under invalid schema or lock: req=%+v got=%+v", i, req, got)
			}
			if req.Phase != PhaseInitial && req.Phase != PhaseReview {
				t.Fatalf("iter %d: route emitted outside initial/review: req=%+v got=%+v", i, req, got)
			}
			if req.Signal != "" && req.Signal != SignalNone {
				t.Fatalf("iter %d: route emitted with execution signal %q: got=%+v", i, req.Signal, got)
			}
			if got.Route == "" || !knownRoutes[got.Route] || !slices.Contains(req.AllowedRoutes, got.Route) {
				t.Fatalf("iter %d: route %q not whitelisted in %v", i, got.Route, req.AllowedRoutes)
			}
		case ActionRetry:
			seenRetry++
			if req.SchemaVersion != SchemaVersion || req.Locked || req.Phase != PhaseExecution || req.Signal != SignalQuality {
				t.Fatalf("iter %d: retry emitted out of contract: req=%+v got=%+v", i, req, got)
			}
			if req.QualityFailures == nil || *req.QualityFailures != 1 || got.Route != "" {
				t.Fatalf("iter %d: retry requires failures=1 and empty route: req=%+v got=%+v", i, req, got)
			}
			if strings.TrimSpace(req.TriggerID) == "" || strings.TrimSpace(req.FailureID) == "" {
				t.Fatalf("iter %d: retry emitted with blank execution identity: req=%+v got=%+v", i, req, got)
			}
			if req.TaskType != "" && !knownTaskTypes[req.TaskType] {
				t.Fatalf("iter %d: retry emitted for invalid task type %q", i, req.TaskType)
			}
		case ActionHandoff:
			seenHandoff++
			if got.Route == RouteSolMax {
				seenLegacyHandoff++
			}
			if req.SchemaVersion != SchemaVersion || req.Locked || req.Phase != PhaseExecution || req.Signal != SignalQuality {
				t.Fatalf("iter %d: handoff emitted out of contract: req=%+v got=%+v", i, req, got)
			}
			if req.QualityFailures == nil || *req.QualityFailures != 2 {
				t.Fatalf("iter %d: handoff requires failures=2: req=%+v got=%+v", i, req, got)
			}
			if strings.TrimSpace(req.TriggerID) == "" || strings.TrimSpace(req.FailureID) == "" {
				t.Fatalf("iter %d: handoff emitted with blank execution identity: req=%+v got=%+v", i, req, got)
			}
			if !knownTaskTypes[req.TaskType] || got.Route == "" || got.Route == req.CurrentRoute || !knownRoutes[got.Route] || !slices.Contains(req.AllowedRoutes, got.Route) {
				t.Fatalf("iter %d: illegal handoff route %q: req=%+v got=%+v", i, got.Route, req, got)
			}
		default:
			t.Fatalf("iter %d: unexpected action %q", i, got.Action)
		}

		if req.SchemaVersion == SchemaVersion && !req.Locked && req.Signal == SignalStalled && got.Action != ActionKeep {
			t.Fatalf("iter %d: stalled signal must never leave keep: req=%+v got=%+v", i, req, got)
		}
		if got.Reason == ReasonLockedKeep {
			seenLocked++
		}
		if got.Reason == ReasonStalledObservationOnly {
			seenStalled++
		}
		if got.Reason == ReasonInvalidRouteAlias {
			seenInvalidAlias++
		}
		if got.Reason == ReasonInvalidTaskType {
			seenInvalidTaskType++
		}
		if got.Reason == ReasonExecutionSignalOutOfPhase && (req.Signal == SignalProgress || req.Signal == SignalExternal || req.Signal == SignalDecision) {
			seenOutOfPhaseNonQS++
		}
		if got.Reason == ReasonExecutionIdentityMissing && ((req.TriggerID != "" && strings.TrimSpace(req.TriggerID) == "") || (req.FailureID != "" && strings.TrimSpace(req.FailureID) == "")) {
			seenBlankIdentity++
		}
	}

	// Anti-vacuity checks: every outcome and guard branch must be exercised.
	for name, count := range map[string]int{
		"keep":                      seenKeep,
		"route":                     seenRoute,
		"retry":                     seenRetry,
		"handoff":                   seenHandoff,
		"legacy_sol_max_handoff":    seenLegacyHandoff,
		"locked":                    seenLocked,
		"stalled":                   seenStalled,
		"invalid_route_alias":       seenInvalidAlias,
		"invalid_task_type":         seenInvalidTaskType,
		"out_of_phase_progress_ext": seenOutOfPhaseNonQS,
		"blank_execution_identity":  seenBlankIdentity,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: property test never hit %s", name)
		}
	}
}
