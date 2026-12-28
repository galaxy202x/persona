package policy

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestRouteChainBoundaries walks every routing chain end to end: first route,
// whitelist gate, retry, every handoff position, chain exhaustion, legacy
// sol_max compatibility, and the fail-closed fallbacks around each step.
func TestRouteChainBoundaries(t *testing.T) {
	allRoutes := []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55}
	chainTypes := []string{
		TypeArchitecture, TypeComplexPlan, TypePlan, TypeDevelopment,
		TypeFrontend, TypeReview, TypeVisual, TypeDiagnose,
	}
	if len(routeChain) != len(chainTypes) {
		t.Fatalf("routeChain has %d entries, test expects %d", len(routeChain), len(chainTypes))
	}

	execQuality := func(taskType, current string, n int, allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = current
		req.AllowedRoutes = allowed
		req.QualityFailures = intPtr(n)
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		return req
	}

	for _, taskType := range chainTypes {
		chain, ok := routeChain[taskType]
		if !ok || len(chain) != 2 {
			t.Fatalf("task type %q chain = %v, want two tiers", taskType, chain)
		}
		reason, ok := reasonForType[taskType]
		if !ok {
			t.Fatalf("task type %q has no first-route reason", taskType)
		}
		first, second := chain[0], chain[1]

		t.Run(taskType+"/initial prefers first tier", func(t *testing.T) {
			req := baseReq()
			req.TaskType = taskType
			req.AllowedRoutes = slices.Clone(allRoutes)
			got := Decide(req)
			if got.Action != ActionRoute || got.Route != first || got.Reason != reason {
				t.Fatalf("got %+v, want route=%s reason=%s", got, first, reason)
			}
		})
		t.Run(taskType+"/review phase uses same first tier", func(t *testing.T) {
			req := baseReq()
			req.Phase = PhaseReview
			req.TaskType = taskType
			req.AllowedRoutes = slices.Clone(allRoutes)
			got := Decide(req)
			if got.Action != ActionRoute || got.Route != first || got.Reason != reason {
				t.Fatalf("got %+v, want route=%s reason=%s", got, first, reason)
			}
		})
		t.Run(taskType+"/missing first tier keeps", func(t *testing.T) {
			req := baseReq()
			req.TaskType = taskType
			req.AllowedRoutes = []string{second}
			got := Decide(req)
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonRouteNotAllowed {
				t.Fatalf("got %+v, want route_not_allowed keep", got)
			}
		})
		t.Run(taskType+"/first failure retries without whitelist", func(t *testing.T) {
			got := Decide(execQuality(taskType, first, 1, nil))
			if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
				t.Fatalf("got %+v, want retry", got)
			}
		})
		t.Run(taskType+"/second failure hands off from first tier", func(t *testing.T) {
			got := Decide(execQuality(taskType, first, 2, slices.Clone(allRoutes)))
			if got.Action != ActionHandoff || got.Route != second || got.Reason != ReasonQualityEscalateSecond {
				t.Fatalf("got %+v, want handoff=%s", got, second)
			}
		})
		t.Run(taskType+"/absent current route targets second tier", func(t *testing.T) {
			got := Decide(execQuality(taskType, "", 2, slices.Clone(allRoutes)))
			if got.Action != ActionHandoff || got.Route != second || got.Reason != ReasonQualityEscalateSecond {
				t.Fatalf("got %+v, want handoff=%s", got, second)
			}
		})
		t.Run(taskType+"/top tier has no next route", func(t *testing.T) {
			got := Decide(execQuality(taskType, second, 2, slices.Clone(allRoutes)))
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonNoNextRoute {
				t.Fatalf("got %+v, want no_next_route keep", got)
			}
		})
		t.Run(taskType+"/current route outside chain keeps", func(t *testing.T) {
			outside := RouteSeed
			if slices.Contains(chain, RouteSeed) {
				outside = RouteOpus55
				if slices.Contains(chain, RouteOpus55) {
					outside = RouteNeonMedium
				}
			}
			got := Decide(execQuality(taskType, outside, 2, slices.Clone(allRoutes)))
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonNextRouteNotInChain {
				t.Fatalf("got %+v, want next_route_not_in_chain keep", got)
			}
		})
		t.Run(taskType+"/next tier absent from whitelist keeps", func(t *testing.T) {
			got := Decide(execQuality(taskType, first, 2, []string{first}))
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonNextRouteNotAllowed {
				t.Fatalf("got %+v, want next_route_not_allowed keep", got)
			}
		})
		t.Run(taskType+"/legacy sol_max compatibility only for astra chains", func(t *testing.T) {
			got := Decide(execQuality(taskType, first, 2, []string{first, RouteSolMax}))
			if second == RouteAstra {
				if got.Action != ActionHandoff || got.Route != RouteSolMax || got.Reason != ReasonQualityEscalateSecond {
					t.Fatalf("got %+v, want legacy handoff sol_max", got)
				}
				return
			}
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonNextRouteNotAllowed {
				t.Fatalf("got %+v, want next_route_not_allowed keep for non-astra chain", got)
			}
		})
		t.Run(taskType+"/third failure stays", func(t *testing.T) {
			got := Decide(execQuality(taskType, first, 3, slices.Clone(allRoutes)))
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonQualityStayAfter {
				t.Fatalf("got %+v, want quality_stay_after keep", got)
			}
		})
		t.Run(taskType+"/blank identity rejects handoff", func(t *testing.T) {
			req := execQuality(taskType, first, 2, slices.Clone(allRoutes))
			req.TriggerID = " \t "
			got := Decide(req)
			if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonExecutionIdentityMissing {
				t.Fatalf("got %+v, want execution_identity_missing keep", got)
			}
		})
	}

	t.Run("research and unknown have no execution chain", func(t *testing.T) {
		for _, taskType := range []string{TypeResearch, TypeUnknown, ""} {
			req := baseReq()
			req.TaskType = taskType
			gotInitial := Decide(req)
			if gotInitial.Action != ActionKeep || gotInitial.Route != "" {
				t.Fatalf("initial %q = %+v, want keep", taskType, gotInitial)
			}
			gotTwo := Decide(execQuality(taskType, RouteSeed, 2, slices.Clone(allRoutes)))
			if gotTwo.Action != ActionKeep || gotTwo.Route != "" || gotTwo.Reason != ReasonNoNextRoute {
				t.Fatalf("execution %q = %+v, want no_next_route keep", taskType, gotTwo)
			}
		}
	})
}

// TestExecutionIdentityWhitespaceBoundaries checks every standard Unicode
// whitespace form used as an execution identity and confirms that padded real
// identifiers remain usable.
func TestExecutionIdentityWhitespaceBoundaries(t *testing.T) {
	spaces := []string{" ", "\t", "\n", "\r\n", "\v", "\f", "\u0085", "\u00a0", "\u2003"}
	for _, space := range spaces {
		for _, failures := range []int{1, 2} {
			for _, tc := range []struct {
				name      string
				triggerID string
				failureID string
			}{
				{"blank trigger", space, "defect-1"},
				{"blank failure", "event-1", space},
				{"blank both", space, space},
			} {
				req := baseReq()
				req.Phase = PhaseExecution
				req.Signal = SignalQuality
				req.TaskType = TypeDevelopment
				req.CurrentRoute = RouteSeed
				req.QualityFailures = intPtr(failures)
				req.TriggerID = tc.triggerID
				req.FailureID = tc.failureID
				got := Decide(req)
				if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonExecutionIdentityMissing {
					t.Fatalf("space=%q failures=%d %s: got %+v, want identity_missing keep", space, failures, tc.name, got)
				}
			}
		}
	}

	req := baseReq()
	req.Phase = PhaseExecution
	req.Signal = SignalQuality
	req.TaskType = TypeDevelopment
	req.CurrentRoute = RouteSeed
	req.QualityFailures = intPtr(1)
	req.TriggerID = "  event-1  "
	req.FailureID = "\tdefect-1\n"
	got := Decide(req)
	if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
		t.Fatalf("padded non-blank identity = %+v, want retry", got)
	}
}

// TestDecisionDeterminismAndAllowedRoutePermutation verifies that repeated
// calls and every reordering or duplication of allowed_routes produce the
// identical response.
func TestDecisionDeterminismAndAllowedRoutePermutation(t *testing.T) {
	allRoutes := []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55}
	makeQuality := func(taskType, current string, n int, allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = current
		req.AllowedRoutes = allowed
		req.QualityFailures = intPtr(n)
		req.TriggerID = "event-perm"
		req.FailureID = "defect-perm"
		return req
	}

	requests := []Request{}
	for _, taskType := range []string{
		TypeArchitecture, TypeComplexPlan, TypePlan, TypeDevelopment,
		TypeFrontend, TypeReview, TypeVisual, TypeDiagnose,
	} {
		initial := baseReq()
		initial.TaskType = taskType
		initial.AllowedRoutes = slices.Clone(allRoutes)
		requests = append(requests, initial)
		requests = append(requests, makeQuality(taskType, routeChain[taskType][0], 2, slices.Clone(allRoutes)))
		requests = append(requests, makeQuality(taskType, routeChain[taskType][0], 2, []string{routeChain[taskType][0], RouteSolMax}))
	}
	locked := baseReq()
	locked.TaskType = TypeArchitecture
	locked.Locked = true
	locked.AllowedRoutes = []string{RouteNeonXHigh, RouteAstra}
	requests = append(requests, locked)
	invalidAlias := baseReq()
	invalidAlias.TaskType = TypeDevelopment
	invalidAlias.AllowedRoutes = []string{RouteSeed, "unknown_alias"}
	requests = append(requests, invalidAlias)

	for i, req := range requests {
		want := Decide(req)
		if again := Decide(req); again != want {
			t.Fatalf("request %d not deterministic: first=%+v second=%+v", i, want, again)
		}
		variants := [][]string{}
		rev := slices.Clone(req.AllowedRoutes)
		slices.Reverse(rev)
		variants = append(variants, rev)
		if len(req.AllowedRoutes) > 1 {
			rot := append(slices.Clone(req.AllowedRoutes[1:]), req.AllowedRoutes[0])
			variants = append(variants, rot)
		}
		if len(req.AllowedRoutes) > 0 {
			dup := append(slices.Clone(req.AllowedRoutes), req.AllowedRoutes[0], req.AllowedRoutes[len(req.AllowedRoutes)-1])
			variants = append(variants, dup)
		}
		for j, allowed := range variants {
			alt := req
			alt.AllowedRoutes = allowed
			if got := Decide(alt); got != want {
				t.Fatalf("request %d variant %d changed response: got=%+v want=%+v", i, j, got, want)
			}
		}
	}
}

// TestDecisionInvariantsAcrossSeeds runs a bounded deterministic property test
// across 16 seeds plus a fixed boundary corpus. It checks hard constraints,
// correlation echo, determinism, allowed_routes permutation invariance, and
// anti-vacuity coverage of every emitted outcome and guard reason.
func TestDecisionInvariantsAcrossSeeds(t *testing.T) {
	allRoutes := []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55}
	chainTypes := []string{
		TypeArchitecture, TypeComplexPlan, TypePlan, TypeDevelopment,
		TypeFrontend, TypeReview, TypeVisual, TypeDiagnose,
	}
	counts := map[string]int{}

	check := func(label string, req Request) {
		t.Helper()
		got := Decide(req)
		assertDecisionInvariants(t, label, req, got)
		counts[got.Action]++
		counts[got.Reason]++
		if got.Action == ActionHandoff && got.Route == RouteSolMax {
			counts["legacy_sol_max_handoff"]++
		}
		if again := Decide(req); again != got {
			t.Fatalf("%s: nondeterministic response: first=%+v second=%+v", label, got, again)
		}
		rev := slices.Clone(req.AllowedRoutes)
		slices.Reverse(rev)
		alt := req
		alt.AllowedRoutes = rev
		if permuted := Decide(alt); permuted != got {
			t.Fatalf("%s: reversed allowed_routes changed response: got=%+v reversed=%+v", label, got, permuted)
		}
		if len(req.AllowedRoutes) > 0 {
			rot := append(slices.Clone(req.AllowedRoutes[1:]), req.AllowedRoutes[0], req.AllowedRoutes[0])
			altRot := req
			altRot.AllowedRoutes = rot
			if permuted := Decide(altRot); permuted != got {
				t.Fatalf("%s: rotated duplicated allowed_routes changed response: got=%+v rotated=%+v", label, got, permuted)
			}
		}
	}

	execQuality := func(taskType, current string, n *int, allowed []string, trigger, failure string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = current
		req.AllowedRoutes = allowed
		req.QualityFailures = n
		req.TriggerID = trigger
		req.FailureID = failure
		return req
	}

	// Fixed boundary corpus guarantees every guard branch is observed.
	corpus := []Request{}
	for _, taskType := range chainTypes {
		initial := baseReq()
		initial.TaskType = taskType
		initial.AllowedRoutes = slices.Clone(allRoutes)
		corpus = append(corpus, initial)
		corpus = append(corpus, execQuality(taskType, routeChain[taskType][0], intPtr(2), slices.Clone(allRoutes), "e", "f"))
		corpus = append(corpus, execQuality(taskType, routeChain[taskType][0], intPtr(2), []string{routeChain[taskType][0], RouteSolMax}, "e", "f"))
	}
	for _, taskType := range []string{TypeResearch, TypeUnknown, ""} {
		req := baseReq()
		req.TaskType = taskType
		corpus = append(corpus, req)
		corpus = append(corpus, execQuality(taskType, RouteSeed, intPtr(2), slices.Clone(allRoutes), "e", "f"))
	}
	invalidInitial := baseReq()
	invalidInitial.TaskType = "invalid_type"
	corpus = append(corpus, invalidInitial)
	noRoutes := baseReq()
	noRoutes.TaskType = TypeArchitecture
	noRoutes.AllowedRoutes = nil
	corpus = append(corpus, noRoutes)
	routeNotAllowed := baseReq()
	routeNotAllowed.TaskType = TypeArchitecture
	routeNotAllowed.AllowedRoutes = []string{RouteSeed}
	corpus = append(corpus, routeNotAllowed)
	badSchema := baseReq()
	badSchema.SchemaVersion = 2
	corpus = append(corpus, badSchema)
	locked := baseReq()
	locked.TaskType = TypeArchitecture
	locked.Locked = true
	corpus = append(corpus, locked)
	missingPhase := baseReq()
	missingPhase.Phase = ""
	corpus = append(corpus, missingPhase)
	badPhase := baseReq()
	badPhase.Phase = "live"
	corpus = append(corpus, badPhase)
	badSignal := baseReq()
	badSignal.Signal = "weird"
	corpus = append(corpus, badSignal)
	badAlias := baseReq()
	badAlias.TaskType = TypeDevelopment
	badAlias.AllowedRoutes = []string{RouteSeed, "bad_alias"}
	corpus = append(corpus, badAlias)
	for _, signal := range []string{SignalProgress, SignalExternal, SignalDecision, SignalStalled, SignalQuality} {
		outOfPhase := baseReq()
		outOfPhase.Signal = signal
		outOfPhase.TaskType = TypeDevelopment
		corpus = append(corpus, outOfPhase)
	}
	for _, signal := range []string{SignalNone, SignalProgress, SignalExternal, SignalDecision, SignalStalled, ""} {
		execSignal := baseReq()
		execSignal.Phase = PhaseExecution
		execSignal.Signal = signal
		execSignal.TaskType = TypeDevelopment
		corpus = append(corpus, execSignal)
	}
	invalidTypeQuality := execQuality("invalid_type", RouteSeed, intPtr(1), slices.Clone(allRoutes), "e", "f")
	corpus = append(corpus, invalidTypeQuality)
	corpus = append(corpus,
		execQuality(TypeDevelopment, RouteSeed, nil, slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(0), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(-1), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(-maxTestInt-1), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(1), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(2), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(3), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(maxTestInt), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(1), nil, " ", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(2), slices.Clone(allRoutes), "e", "\u2003"),
		execQuality(TypeDevelopment, RouteAstra, intPtr(2), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeVisual, RouteSeed, intPtr(2), slices.Clone(allRoutes), "e", "f"),
		execQuality(TypeDevelopment, RouteSeed, intPtr(2), []string{RouteSeed}, "e", "f"),
		execQuality(TypeVisual, RouteNeonHigh, intPtr(2), []string{RouteNeonHigh, RouteSolMax}, "e", "f"),
	)
	for i, req := range corpus {
		check(fmt.Sprintf("corpus/%d", i), req)
	}

	seeds := []int64{101, 202, 303, 404, 505, 606, 707, 808, 909, 1010, 1111, 1212, 1313, 1414, 1515, 1616}
	const iterationsPerSeed = 400
	for _, seed := range seeds {
		rng := rand.New(rand.NewSource(seed))
		for i := 0; i < iterationsPerSeed; i++ {
			schema := SchemaVersion
			switch rng.Intn(10) {
			case 0:
				schema = 0
			case 1:
				schema = 2
			}

			phases := []string{PhaseInitial, PhaseInitial, PhaseInitial, PhaseReview, PhaseReview, PhaseExecution, PhaseExecution, PhaseExecution, PhaseExecution, PhaseExecution, "", "live"}
			phase := phases[rng.Intn(len(phases))]

			signals := []string{"", SignalNone, SignalNone, SignalProgress, SignalExternal, SignalDecision, SignalStalled, SignalQuality, SignalQuality, SignalQuality, "weird"}
			signal := signals[rng.Intn(len(signals))]

			taskTypes := []string{
				TypeArchitecture, TypeComplexPlan, TypePlan, TypeDevelopment,
				TypeFrontend, TypeReview, TypeVisual, TypeDiagnose,
				TypeResearch, TypeUnknown, "", "invalid_type",
			}
			taskType := taskTypes[rng.Intn(len(taskTypes))]

			var allowed []string
			switch rng.Intn(8) {
			case 0:
				allowed = nil
			case 1:
				allowed = []string{}
			case 2:
				allowed = []string{allRoutes[rng.Intn(len(allRoutes))], "bad_alias"}
			case 3:
				allowed = []string{RouteSeed, RouteNeonMedium, RouteNeonXHigh, RouteSolMax}
			case 4:
				allowed = []string{allRoutes[rng.Intn(len(allRoutes))]}
			case 5:
				a, b := rng.Intn(len(allRoutes)), rng.Intn(len(allRoutes))
				allowed = []string{allRoutes[a], allRoutes[b]}
			case 6:
				allowed = slices.Clone(allRoutes)
			default:
				k := 1 + rng.Intn(len(allRoutes))
				allowed = make([]string, k)
				for j := range allowed {
					allowed[j] = allRoutes[rng.Intn(len(allRoutes))]
				}
			}

			currentChoices := []string{"", "", "", "unknown_route", " seed "}
			if chain, ok := routeChain[taskType]; ok {
				currentChoices = append(currentChoices, chain[0], chain[0], chain[1])
			}
			currentChoices = append(currentChoices, allRoutes...)
			current := currentChoices[rng.Intn(len(currentChoices))]

			countsPool := []*int{
				nil, nil, intPtr(-1), intPtr(0), intPtr(1), intPtr(1),
				intPtr(2), intPtr(2), intPtr(2), intPtr(2), intPtr(3),
				intPtr(maxTestInt), intPtr(-maxTestInt - 1),
			}
			failures := countsPool[rng.Intn(len(countsPool))]

			idChoices := []string{"", "   ", "\t\n", "\u00a0", "\u2003", "event-1", "event-1", "defect-1"}
			var trigger, failure string
			switch rng.Intn(4) {
			case 0:
				trigger, failure = idChoices[rng.Intn(len(idChoices))], idChoices[rng.Intn(len(idChoices))]
			case 1:
				trigger, failure = "event-1", "defect-1"
			case 2:
				trigger, failure = idChoices[rng.Intn(5)], "defect-1"
			default:
				trigger, failure = "event-1", idChoices[rng.Intn(5)]
			}

			req := Request{
				SchemaVersion:   schema,
				TodoID:          "todo-prop",
				Revision:        "rev-prop",
				AttemptID:       "att-prop",
				PolicyVersion:   "pv-prop",
				ActionKey:       "ak-prop",
				Phase:           phase,
				TaskType:        taskType,
				Signal:          signal,
				AllowedRoutes:   allowed,
				CurrentRoute:    current,
				Locked:          rng.Intn(8) == 0,
				QualityFailures: failures,
				StallConfirmed:  rng.Intn(2) == 0,
				TriggerID:       trigger,
				FailureID:       failure,
			}
			check("seed", req)
		}
	}

	required := []string{
		ActionKeep, ActionRoute, ActionRetry, ActionHandoff,
		"legacy_sol_max_handoff",
		ReasonUnsupportedSchema, ReasonLockedKeep, ReasonMissingPhase, ReasonInvalidPhase,
		ReasonInvalidSignal, ReasonInvalidRouteAlias, ReasonExecutionSignalOutOfPhase,
		ReasonResearchKeep, ReasonUnknownClassification, ReasonNoAllowedRoutes, ReasonRouteNotAllowed,
		ReasonProgressKeep, ReasonExternalKeep, ReasonDecisionKeep, ReasonSignalNoneKeep,
		ReasonStalledObservationOnly, ReasonInvalidTaskType,
		ReasonQualityCountMissing, ReasonQualityCountZero, ReasonQualityCountInvalid,
		ReasonExecutionIdentityMissing, ReasonQualityRetryFirst, ReasonQualityEscalateSecond,
		ReasonQualityStayAfter, ReasonNoNextRoute, ReasonNextRouteNotInChain, ReasonNextRouteNotAllowed,
	}
	for _, reason := range reasonForType {
		required = append(required, reason)
	}
	for _, key := range required {
		if counts[key] == 0 {
			t.Fatalf("anti-vacuity failure: property run never observed %q", key)
		}
	}
}

const maxTestInt = int(^uint(0) >> 1)

func assertDecisionInvariants(t *testing.T, label string, req Request, got Response) {
	t.Helper()
	if got.SchemaVersion != SchemaVersion {
		t.Fatalf("%s: schema_version=%d", label, got.SchemaVersion)
	}
	if got.ActionKey != req.ActionKey || got.Revision != req.Revision || got.PolicyVersion != req.PolicyVersion {
		t.Fatalf("%s: correlation echo mismatch: got=%+v req=%+v", label, got, req)
	}
	if got.Reason == "" || len(got.Reason) > 80 || Explain(got.Reason) == "unknown policy reason" {
		t.Fatalf("%s: unexplained or invalid reason %q", label, got.Reason)
	}
	if req.Signal == SignalStalled && got.Action != ActionKeep {
		t.Fatalf("%s: stalled signal must never leave keep: req=%+v got=%+v", label, req, got)
	}
	if req.SchemaVersion != SchemaVersion || req.Locked || req.Phase == "" || !knownPhases[req.Phase] ||
		(req.Signal != "" && !knownSignals[req.Signal]) || hasUnknownRouteAlias(req.AllowedRoutes) {
		if got.Action != ActionKeep {
			t.Fatalf("%s: fail-closed guard violated: req=%+v got=%+v", label, req, got)
		}
	}
	if (req.Phase == PhaseInitial || req.Phase == PhaseReview) && req.Signal != "" && req.Signal != SignalNone && got.Action != ActionKeep {
		t.Fatalf("%s: out-of-phase signal emitted action: req=%+v got=%+v", label, req, got)
	}

	switch got.Action {
	case ActionKeep:
		if got.Route != "" {
			t.Fatalf("%s: keep response carried route %q", label, got.Route)
		}
	case ActionRoute:
		chain, ok := routeChain[req.TaskType]
		if req.SchemaVersion != SchemaVersion || req.Locked || !ok || len(chain) == 0 {
			t.Fatalf("%s: route emitted outside contract: req=%+v got=%+v", label, req, got)
		}
		if req.Phase != PhaseInitial && req.Phase != PhaseReview {
			t.Fatalf("%s: route emitted outside initial/review: req=%+v got=%+v", label, req, got)
		}
		if req.Signal != "" && req.Signal != SignalNone {
			t.Fatalf("%s: route emitted with execution signal %q: got=%+v", label, req.Signal, got)
		}
		if got.Route != chain[0] || !slices.Contains(req.AllowedRoutes, got.Route) {
			t.Fatalf("%s: route %q not preferred/whitelisted in %v", label, got.Route, req.AllowedRoutes)
		}
		if got.Reason != reasonForType[req.TaskType] {
			t.Fatalf("%s: route reason %q does not match task type %q", label, got.Reason, req.TaskType)
		}
	case ActionRetry:
		if req.SchemaVersion != SchemaVersion || req.Locked || req.Phase != PhaseExecution || req.Signal != SignalQuality {
			t.Fatalf("%s: retry emitted out of contract: req=%+v got=%+v", label, req, got)
		}
		if req.QualityFailures == nil || *req.QualityFailures != 1 || got.Route != "" {
			t.Fatalf("%s: retry requires failures=1 and empty route: req=%+v got=%+v", label, req, got)
		}
		if req.TaskType != "" && !knownTaskTypes[req.TaskType] {
			t.Fatalf("%s: retry emitted for invalid task type %q", label, req.TaskType)
		}
		if strings.TrimSpace(req.TriggerID) == "" || strings.TrimSpace(req.FailureID) == "" {
			t.Fatalf("%s: retry emitted with blank execution identity: req=%+v", label, req)
		}
		if got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("%s: retry reason = %q", label, got.Reason)
		}
	case ActionHandoff:
		if req.SchemaVersion != SchemaVersion || req.Locked || req.Phase != PhaseExecution || req.Signal != SignalQuality {
			t.Fatalf("%s: handoff emitted out of contract: req=%+v got=%+v", label, req, got)
		}
		if req.QualityFailures == nil || *req.QualityFailures != 2 {
			t.Fatalf("%s: handoff requires failures=2: req=%+v got=%+v", label, req, got)
		}
		if !knownTaskTypes[req.TaskType] {
			t.Fatalf("%s: handoff emitted for invalid task type %q", label, req.TaskType)
		}
		if strings.TrimSpace(req.TriggerID) == "" || strings.TrimSpace(req.FailureID) == "" {
			t.Fatalf("%s: handoff emitted with blank execution identity: req=%+v", label, req)
		}
		chain := routeChain[req.TaskType]
		if len(chain) < 2 {
			t.Fatalf("%s: handoff emitted for task type without chain %q", label, req.TaskType)
		}
		idx := 0
		if req.CurrentRoute != "" {
			idx = slices.Index(chain, req.CurrentRoute)
		}
		if idx < 0 || idx+1 >= len(chain) {
			t.Fatalf("%s: handoff emitted with invalid current route %q in chain %v", label, req.CurrentRoute, chain)
		}
		expected := chain[idx+1]
		if !slices.Contains(req.AllowedRoutes, expected) {
			if expected == RouteAstra && slices.Contains(req.AllowedRoutes, RouteSolMax) {
				expected = RouteSolMax
			} else {
				t.Fatalf("%s: handoff route %q absent from whitelist %v", label, expected, req.AllowedRoutes)
			}
		}
		if got.Route != expected || !knownRoutes[got.Route] || !slices.Contains(req.AllowedRoutes, got.Route) {
			t.Fatalf("%s: handoff route %q, want %q whitelisted in %v", label, got.Route, expected, req.AllowedRoutes)
		}
		if req.CurrentRoute != "" && got.Route == req.CurrentRoute {
			t.Fatalf("%s: handoff route equals current route %q", label, got.Route)
		}
		if got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("%s: handoff reason = %q", label, got.Reason)
		}
	default:
		t.Fatalf("%s: unexpected action %q", label, got.Action)
	}
}

func hasUnknownRouteAlias(list []string) bool {
	for _, r := range list {
		if !knownRoutes[r] {
			return true
		}
	}
	return false
}

// TestConcurrentDecideDeterminism exercises Decide and DecideContext from
// many goroutines against shared request slices under the race detector.
func TestConcurrentDecideDeterminism(t *testing.T) {
	allRoutes := []string{RouteSeed, RouteSolMax, RouteNeonMedium, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55}
	makeQuality := func(taskType, current string, n int) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = current
		req.AllowedRoutes = allRoutes
		req.QualityFailures = intPtr(n)
		req.TriggerID = "event-concurrent"
		req.FailureID = "defect-concurrent"
		return req
	}

	routeReq := baseReq()
	routeReq.TaskType = TypeArchitecture
	routeReq.AllowedRoutes = allRoutes
	stalledReq := makeQuality(TypeDevelopment, RouteSeed, 2)
	stalledReq.Signal = SignalStalled
	lockedReq := baseReq()
	lockedReq.TaskType = TypeArchitecture
	lockedReq.Locked = true
	lockedReq.AllowedRoutes = allRoutes
	badSchema := baseReq()
	badSchema.SchemaVersion = 2
	outOfPhase := baseReq()
	outOfPhase.Signal = SignalProgress
	invalidAlias := baseReq()
	invalidAlias.TaskType = TypeDevelopment
	invalidAlias.AllowedRoutes = []string{RouteSeed, "bad_alias"}

	cases := []struct {
		name string
		req  Request
	}{
		{"route", routeReq},
		{"retry", makeQuality(TypeDevelopment, RouteSeed, 1)},
		{"handoff", makeQuality(TypeDevelopment, RouteSeed, 2)},
		{"legacy handoff", makeQuality(TypeReview, RouteNeonMedium, 2)},
		{"stalled", stalledReq},
		{"locked", lockedReq},
		{"unsupported schema", badSchema},
		{"out of phase", outOfPhase},
		{"invalid alias", invalidAlias},
	}
	// The legacy review handoff uses a sol_max-only whitelist.
	legacy := makeQuality(TypeReview, RouteNeonMedium, 2)
	legacy.AllowedRoutes = []string{RouteNeonMedium, RouteSolMax}
	cases[3].req = legacy

	expected := make([]Response, len(cases))
	for i, tc := range cases {
		expected[i] = Decide(tc.req)
		if expected[i].Action != ActionKeep && expected[i].Action != ActionRoute && expected[i].Action != ActionRetry && expected[i].Action != ActionHandoff {
			t.Fatalf("case %s produced unknown action %q", tc.name, expected[i].Action)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				idx := (id + i) % len(cases)
				got := Decide(cases[idx].req)
				if got != expected[idx] {
					t.Errorf("goroutine %d case %s: got %+v want %+v", id, cases[idx].name, got, expected[idx])
					return
				}
				if gotCtx := DecideContext(context.Background(), cases[idx].req); gotCtx != expected[idx] {
					t.Errorf("goroutine %d case %s context: got %+v want %+v", id, cases[idx].name, gotCtx, expected[idx])
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
