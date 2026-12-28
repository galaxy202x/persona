package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

// propertyFactStore builds an authorized active cycle without a *testing.T so rapid iterations can use it.
func propertyFactStore(rt *rapid.T) *okrStore {
	records := newMemoryRecords()
	s := newOKRStore(records)
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	if _, err := s.setControls(ctx, okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(factTestDirection),
		TenureID:             okrwire.TenureID(factTestTenure),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
	}); err != nil {
		rt.Fatalf("authorize: %v", err)
	}
	if _, err := s.saveCycle(ctx, okrCycleRequest(factTestDirection, factTestTenure, factTestCycle, okrwire.CycleStatusActive)); err != nil {
		rt.Fatalf("save cycle: %v", err)
	}
	return s
}

func propertyCurrentSeries(rt *rapid.T, s *okrStore) okrwire.SeriesState {
	rt.Helper()
	board, err := s.board(context.Background(), okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(factTestDirection),
		TenureID:    okrwire.TenureID(factTestTenure),
	})
	if err != nil {
		rt.Fatalf("board: %v", err)
	}
	for _, metric := range board.Metrics {
		for _, series := range metric.Series {
			if series.Series.ID == "primary" {
				return series
			}
		}
	}
	rt.Fatalf("primary series missing from board")
	return okrwire.SeriesState{}
}

// TestRapidProtectionIsOneWay generates a random number of ordinary writes before and after the bound
// collection enables protection. The boundary is monotonic: pre-enable writes commit, every post-enable
// ordinary observation/artifact is rejected, and the protection record is never removed or re-created.
func TestRapidProtectionIsOneWay(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := propertyFactStore(rt)
		ctx := context.Background()
		preCount := rapid.IntRange(0, 3).Draw(rt, "pre_writes")
		postCount := rapid.IntRange(0, 3).Draw(rt, "post_writes")

		for i := 0; i < preCount; i++ {
			_, err := s.recordObservation(ctx, okrObservationRequest(
				factTestDirection, factTestTenure, factTestCycle,
				fmt.Sprintf("pre-%d", i), "head", uint64(i+1), float64(10+i)))
			if err != nil {
				rt.Fatalf("pre-protection observation %d: %v", i, err)
			}
		}

		op, enabled, err := s.protectionEnableOp(ctx, factTestDirection, factTestTenure, factTestCycle)
		if err != nil || !enabled {
			rt.Fatalf("enable protection: enabled=%v err=%v", enabled, err)
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			rt.Fatalf("commit protection: %v", err)
		}
		state, _, err := s.protection(ctx, factTestDirection, factTestTenure)
		if err != nil || state == nil || state.Cycle != factTestCycle {
			rt.Fatalf("protection state after enable = %+v err=%v", state, err)
		}
		if _, enabledAgain, err := s.protectionEnableOp(ctx, factTestDirection, factTestTenure, factTestCycle); err != nil || enabledAgain {
			rt.Fatalf("second enable must be an idempotent no-op: enabled=%v err=%v", enabledAgain, err)
		}

		for i := 0; i < postCount; i++ {
			_, err := s.recordObservation(ctx, okrObservationRequest(
				factTestDirection, factTestTenure, factTestCycle,
				fmt.Sprintf("post-obs-%d", i), "head", uint64(100+i), float64(20+i)))
			if !errors.Is(err, errOKRProtected) {
				rt.Fatalf("post-protection observation %d err=%v, want protected", i, err)
			}
			_, err = s.ingestArtifact(ctx, factBenchmark(fmt.Sprintf("post-art-%d", i), time.Now(), 90))
			if !errors.Is(err, errOKRProtected) {
				rt.Fatalf("post-protection artifact %d err=%v, want protected", i, err)
			}
		}

		final, _, err := s.protection(ctx, factTestDirection, factTestTenure)
		if err != nil || final == nil || final.Cycle != factTestCycle {
			rt.Fatalf("protection must survive all ordinary writes: %+v err=%v", final, err)
		}
	})
}

// TestRapidFactBatchOutOfOrderReplayAndCoherence generates reports with random distinct measurement times and
// arrives them in index order, then verifies the authoritative current observation resolves to the latest
// measurement batch, every index points at its own coherent snapshot, and replay stays idempotent.
func TestRapidFactBatchOutOfOrderReplayAndCoherence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := propertyFactStore(rt)
		ctx := context.Background()
		n := rapid.IntRange(2, 8).Draw(rt, "report_count")

		// A random permutation of distinct measurement offsets; arrival order is index order, so arrival
		// and measurement order differ whenever the permutation is not sorted.
		offsets := make([]int, n)
		for i := range offsets {
			offsets[i] = i
		}
		for i := n - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "swap")
			offsets[i], offsets[j] = offsets[j], offsets[i]
		}
		base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
		requests := make([]okrwire.ArtifactIngestRequest, n)
		maxIdx := 0
		for i := 0; i < n; i++ {
			at := base.Add(time.Duration(offsets[i]) * time.Minute)
			requests[i] = factBenchmark(fmt.Sprintf("rapid-%d", i), at, float64(90+offsets[i]))
			if _, err := s.ingestArtifact(ctx, requests[i]); err != nil {
				rt.Fatalf("ingest %d: %v", i, err)
			}
			if offsets[i] > offsets[maxIdx] {
				maxIdx = i
			}
		}

		state := propertyCurrentSeries(rt, s)
		current, err := s.loadCurrentFactSnapshot(ctx, factTestDirection, factTestTenure, factTestCycle, state)
		if err != nil || current == nil {
			rt.Fatalf("current snapshot readback: %+v err=%v", current, err)
		}
		if current.ArtifactID != fmt.Sprintf("rapid-%d", maxIdx) {
			rt.Fatalf("current fact = %q, want latest-measured rapid-%d", current.ArtifactID, maxIdx)
		}

		indexes := factIndexRecords(rt, s)
		if len(indexes) != n {
			rt.Fatalf("index count = %d, want %d", len(indexes), n)
		}
		for _, index := range indexes {
			snapshot := factSnapshotByKey(rt, s, index.FactKey)
			if !containsID(snapshot.ObservationIDs, index.ObservationID) {
				rt.Fatalf("index %q points outside its snapshot %q", index.ObservationID, snapshot.ArtifactID)
			}
		}

		// Replaying every report is answered by the durable receipt and adds no batches or indexes.
		for i := 0; i < n; i++ {
			replayed, err := s.ingestArtifact(ctx, requests[i])
			if err != nil || !replayed.Replayed {
				rt.Fatalf("replay %d = %+v err=%v", i, replayed, err)
			}
		}
		if len(factIndexRecords(rt, s)) != n {
			rt.Fatal("replay duplicated fact indexes")
		}
	})
}

// TestRapidDirectionScopeResolutionInvariants verifies that direction OKR scope resolution is a
// deterministic total order over real OKR state, immune to empty collection bindings, invariant
// under candidate permutation, preserves explicit historical tenure reads without merging, and
// survives lead changes.
func TestRapidDirectionScopeResolutionInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		const direction = "dir-rapid-scope"

		// Pure permutation invariance of pickDirectionScope.
		nCand := rapid.IntRange(0, 6).Draw(rt, "candidate_count")
		tenurePool := []string{"current", "tenure-a", "tenure-b", "tenure-c", "tenure-d"}
		manager := rapid.SampledFrom(append([]string{""}, tenurePool...)).Draw(rt, "manager_tenure")
		candidates := make([]okrScopeCandidate, 0, nCand)
		for i := 0; i < nCand; i++ {
			candidates = append(candidates, okrScopeCandidate{
				tenure:    rapid.SampledFrom(tenurePool).Draw(rt, fmt.Sprintf("cand_tenure_%d", i)),
				tier:      rapid.IntRange(okrScopeMetadata, okrScopeActiveCycle).Draw(rt, fmt.Sprintf("cand_tier_%d", i)),
				updatedAt: base.Add(time.Duration(rapid.IntRange(0, 10).Draw(rt, fmt.Sprintf("cand_ts_%d", i))) * time.Hour),
				revision:  uint64(rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("cand_rev_%d", i))),
			})
		}
		winner := pickDirectionScope(candidates, manager)
		if len(candidates) > 0 {
			maxTier := 0
			for _, c := range candidates {
				if c.tier > maxTier {
					maxTier = c.tier
				}
			}
			winnerTier := 0
			var winnerLatest time.Time
			var maxTierLatest time.Time
			for _, c := range candidates {
				if c.tier == maxTier && c.updatedAt.After(maxTierLatest) {
					maxTierLatest = c.updatedAt
				}
				if c.tenure == winner {
					if c.tier > winnerTier {
						winnerTier = c.tier
					}
					if c.tier == maxTier && c.updatedAt.After(winnerLatest) {
						winnerLatest = c.updatedAt
					}
				}
			}
			if winnerTier != maxTier {
				rt.Fatalf("pickDirectionScope picked tenure %q with tier %d, want max tier %d", winner, winnerTier, maxTier)
			}
			if !winnerLatest.Equal(maxTierLatest) {
				rt.Fatalf("pickDirectionScope picked tenure %q with updatedAt %v, want newest %v in tier %d", winner, winnerLatest, maxTierLatest, maxTier)
			}
		}
		if len(candidates) > 1 {
			shuffled := append([]okrScopeCandidate(nil), candidates...)
			for i := len(shuffled) - 1; i > 0; i-- {
				j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("perm_%d", i))
				shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
			}
			if got := pickDirectionScope(shuffled, manager); got != winner {
				rt.Fatalf("pickDirectionScope not permutation-invariant: %q vs %q", winner, got)
			}
		}

		// Store-level test: populate random tenure states and verify empty collection bindings
		// and lead changes never hijack the direction's existing scope.
		records := newMemoryRecords()
		s := newOKRStore(records)
		s.now = func() time.Time { return base }

		tenuresWithCycles := map[string]string{}
		tenureCount := rapid.IntRange(0, 3).Draw(rt, "tenure_count")
		for i := 0; i < tenureCount; i++ {
			ten := tenurePool[i]
			ts := base.Add(time.Duration(rapid.IntRange(1, 24).Draw(rt, fmt.Sprintf("t_ts_%d", i))) * time.Hour)
			s.now = func() time.Time { return ts }
			kind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("t_kind_%d", i))
			switch kind {
			case 0: // active cycle
				if _, err := s.setControls(ctx, okrwire.ControlsPatch{
					DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(ten),
					TargetAccepted: okrBool(true), CollectionAuthorized: okrBool(true),
				}); err != nil {
					rt.Fatalf("controls %s: %v", ten, err)
				}
				cid := fmt.Sprintf("cycle-active-%d", i)
				if _, err := s.saveCycle(ctx, okrCycleRequest(direction, ten, cid, okrwire.CycleStatusActive)); err != nil {
					rt.Fatalf("save active %s: %v", ten, err)
				}
				tenuresWithCycles[ten] = cid
			case 1: // draft cycle
				cid := fmt.Sprintf("cycle-draft-%d", i)
				if _, err := s.saveCycle(ctx, okrCycleRequest(direction, ten, cid, okrwire.CycleStatusDraft)); err != nil {
					rt.Fatalf("save draft %s: %v", ten, err)
				}
				tenuresWithCycles[ten] = cid
			case 2: // archived cycle history only
				cid := fmt.Sprintf("cycle-archived-%d", i)
				if _, err := s.saveCycle(ctx, okrCycleRequest(direction, ten, cid, okrwire.CycleStatusArchived)); err != nil {
					rt.Fatalf("save archived %s: %v", ten, err)
				}
				tenuresWithCycles[ten] = cid
			case 3: // controls only
				if _, err := s.setControls(ctx, okrwire.ControlsPatch{
					DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(ten),
					UIVisible: okrBool(true),
				}); err != nil {
					rt.Fatalf("controls-only %s: %v", ten, err)
				}
			}
		}

		// Attach live manager directory.
		liveManager := rapid.SampledFrom([]string{"", "tenure-a", "tenure-new"}).Draw(rt, "live_manager")
		if liveManager != "" {
			s.directions = &tenureFake{tenure: liveManager}
		}

		beforeEmptyBinding, err := s.resolveTenure(ctx, direction, "")
		if err != nil {
			rt.Fatalf("resolve before empty binding: %v", err)
		}

		// If liveManager is non-empty, passing it explicitly converges with omitting tenure_id.
		if liveManager != "" {
			withManager, err := s.resolveTenure(ctx, direction, liveManager)
			if err != nil || withManager != beforeEmptyBinding {
				rt.Fatalf("resolve(%q)=%q err=%v != resolve('')=%q", liveManager, withManager, err, beforeEmptyBinding)
			}
		}

		// Inject an empty collection binding (and protection record) under a fresh tenure (including liveManager).
		emptyTenure := "tenure-new"
		if liveManager != "" {
			emptyTenure = liveManager
		}
		emptyKey := legacyTenureCollectionKey(direction, emptyTenure)
		bindOp, err := okrPut(okrStateCollection, emptyKey, 0, []byte(emptyKey), collectionBinding{
			Direction: direction, Tenure: emptyTenure, Task: "task-empty", Generation: 1,
		})
		if err != nil {
			rt.Fatalf("encode empty binding: %v", err)
		}
		if err := s.commit(ctx, []modapi.RecordOperation{bindOp}); err != nil {
			rt.Fatalf("commit empty binding: %v", err)
		}

		afterEmptyBinding, err := s.resolveTenure(ctx, direction, "")
		if err != nil {
			rt.Fatalf("resolve after empty binding: %v", err)
		}
		if afterEmptyBinding != beforeEmptyBinding {
			rt.Fatalf("empty binding changed resolved scope from %q to %q", beforeEmptyBinding, afterEmptyBinding)
		}

		// Every historical tenure with a cycle remains explicitly readable without being dropped or merged.
		for ten, wantCycle := range tenuresWithCycles {
			if ten == liveManager {
				continue
			}
			hist, err := s.history(ctx, direction, ten, "", "", "", 20)
			if err != nil {
				rt.Fatalf("explicit history(%s): %v", ten, err)
			}
			if string(hist.TenureID) != ten || len(hist.Cycles) != 1 || string(hist.Cycles[0].Cycle.ID) != wantCycle {
				rt.Fatalf("explicit history(%s) = tenure %q cycles=%d, want %s", ten, hist.TenureID, len(hist.Cycles), wantCycle)
			}
		}

		// Rotating lead to a brand-new tenure keeps the existing direction OKR scope when data exists.
		if tenureCount > 0 {
			s.directions = &tenureFake{tenure: "tenure-rotated"}
			rotated, err := s.resolveTenure(ctx, direction, "")
			if err != nil {
				rt.Fatalf("resolve after rotation: %v", err)
			}
			if rotated == "tenure-rotated" {
				rt.Fatalf("lead rotation hijacked existing direction scope to empty tenure-rotated")
			}
		}
	})
}

// TestRapidFreshnessExpiryInvariants verifies that every series has a strictly positive expiry
// threshold (including legacy zero-cadence series via okrwire.DefaultStaleAfter), exact threshold
// boundary semantics, authorization separation, and monotonicity as wall-clock time advances.
func TestRapidFreshnessExpiryInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		staleAfterHours := rapid.IntRange(0, 120).Draw(rt, "stale_after_hours")
		cadenceHours := rapid.IntRange(0, 72).Draw(rt, "cadence_hours")
		authorized := rapid.Bool().Draw(rt, "authorized")
		hasMeasurement := rapid.Bool().Draw(rt, "has_measurement")

		series := okrwire.MetricSeries{
			ID:              "primary",
			MetricID:        "m1",
			EnvFingerprint:  "linux-amd64",
			Role:            okrwire.SeriesPrimary,
			StaleAfter:      time.Duration(staleAfterHours) * time.Hour,
			ExpectedCadence: time.Duration(cadenceHours) * time.Hour,
		}
		threshold := okrStaleAfter(series)
		if threshold <= 0 {
			rt.Fatalf("okrStaleAfter(%+v) = %v, must be strictly positive", series, threshold)
		}
		switch {
		case series.StaleAfter > 0:
			if threshold != series.StaleAfter {
				rt.Fatalf("threshold = %v, want StaleAfter %v", threshold, series.StaleAfter)
			}
		case series.ExpectedCadence > 0:
			if threshold != 2*series.ExpectedCadence {
				rt.Fatalf("threshold = %v, want 2*ExpectedCadence %v", threshold, 2*series.ExpectedCadence)
			}
		default:
			if threshold != okrwire.DefaultStaleAfter {
				rt.Fatalf("legacy threshold = %v, want DefaultStaleAfter %v", threshold, okrwire.DefaultStaleAfter)
			}
		}

		measuredAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		if !hasMeasurement {
			state := okrwire.SeriesState{Series: series}
			okrApplyFreshness(&state, authorized, measuredAt.Add(10*time.Hour))
			if state.FreshnessState != okrwire.FreshnessMissing {
				rt.Fatalf("no measurement freshness = %q, want missing", state.FreshnessState)
			}
			if !authorized && state.CollectionState != okrwire.CollectionUnauthorized {
				rt.Fatalf("unauthorized collection = %q, want unauthorized", state.CollectionState)
			}
			return
		}

		ageSec := rapid.Int64Range(-60, int64((threshold+48*time.Hour)/time.Second)).Draw(rt, "age_sec")
		now1 := measuredAt.Add(time.Duration(ageSec) * time.Second)
		state1 := okrwire.SeriesState{Series: series, LastMeasuredAt: measuredAt}
		okrApplyFreshness(&state1, authorized, now1)

		wantFresh := okrwire.FreshnessFresh
		if now1.Sub(measuredAt) > threshold {
			wantFresh = okrwire.FreshnessStale
		}
		if state1.FreshnessState != wantFresh {
			rt.Fatalf("age=%v threshold=%v freshness=%q want %q", now1.Sub(measuredAt), threshold, state1.FreshnessState, wantFresh)
		}
		if !authorized && state1.CollectionState != okrwire.CollectionUnauthorized {
			rt.Fatalf("unauthorized collection = %q, want unauthorized", state1.CollectionState)
		}
		if authorized && state1.FreshnessState == okrwire.FreshnessStale && state1.CollectionState != okrwire.CollectionOffline {
			rt.Fatalf("stale authorized collection = %q, want offline", state1.CollectionState)
		}

		// Monotonicity: advancing time never turns a stale series back into fresh.
		advanceSec := rapid.Int64Range(0, int64(48*time.Hour/time.Second)).Draw(rt, "advance_sec")
		now2 := now1.Add(time.Duration(advanceSec) * time.Second)
		state2 := okrwire.SeriesState{Series: series, LastMeasuredAt: measuredAt}
		okrApplyFreshness(&state2, authorized, now2)
		if state1.FreshnessState == okrwire.FreshnessStale && state2.FreshnessState != okrwire.FreshnessStale {
			rt.Fatalf("freshness regressed from stale at %v to %q at later %v", now1, state2.FreshnessState, now2)
		}
	})
}

// TestRapidMissingObservationNeverFallsBackToBaseline verifies across random specs and unusable
// observation sequences (empty, all untrusted, or migration-only on a synthetic baseline) that
// Current and NetChange are always nil and omitted in JSON while Baseline stays intact.
func TestRapidMissingObservationNeverFallsBackToBaseline(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasBaseline := rapid.Bool().Draw(rt, "has_baseline")
		hasTarget := rapid.Bool().Draw(rt, "has_target")
		hasBudget := rapid.Bool().Draw(rt, "has_budget")
		dir := rapid.SampledFrom([]okrwire.MetricDirection{okrwire.LowerIsBetter, okrwire.HigherIsBetter}).Draw(rt, "direction")
		spec := okrwire.MetricSpec{
			ID:                "m1",
			DirectionID:       "dir-1",
			Title:             "Metric",
			Direction:         dir,
			DefinitionVersion: "v1",
		}
		if hasBaseline {
			b := rapid.Float64Range(-1000, 1000).Draw(rt, "baseline")
			spec.Baseline = &b
		}
		if hasTarget {
			tgt := rapid.Float64Range(-1000, 1000).Draw(rt, "target")
			spec.Target = &tgt
		}
		if hasBudget {
			bud := rapid.Float64Range(0, 1000).Draw(rt, "budget")
			spec.BudgetLimit = &bud
		}
		series := okrwire.MetricSeries{
			ID: "s1", MetricID: "m1", EnvFingerprint: "env-1",
			Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour,
		}

		mode := rapid.IntRange(0, 2).Draw(rt, "unusable_mode")
		var obs []okrwire.Observation
		baseTime := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		switch mode {
		case 0: // no observations at all
		case 1: // only untrusted (suspect/invalid) observations
			count := rapid.IntRange(1, 3).Draw(rt, "bad_count")
			for i := 0; i < count; i++ {
				q := rapid.SampledFrom([]okrwire.ObservationQuality{okrwire.QualitySuspect, okrwire.QualityInvalid}).Draw(rt, fmt.Sprintf("q_%d", i))
				obs = append(obs, okrwire.Observation{
					ID: okrwire.ObservationID(fmt.Sprintf("bad-%d", i)), SeriesID: "s1",
					Value:      rapid.Float64Range(0, 500).Draw(rt, fmt.Sprintf("v_%d", i)),
					MeasuredAt: baseTime.Add(time.Duration(i+1) * time.Hour), EnvFingerprint: "env-1", Quality: q,
				})
			}
		case 2: // configured baseline without backing obs + first obs changes definition
			if !hasBaseline {
				b := 100.0
				spec.Baseline = &b
			}
			obs = append(obs, okrwire.Observation{
				ID: "migrated-1", SeriesID: "s1", Value: 50,
				MeasuredAt: baseTime.Add(time.Hour), EnvFingerprint: "env-1",
				Quality: okrwire.QualityVerified, DefinitionVersion: "v2",
			})
		}

		res, err := okr.Reconcile(spec, series, obs)
		if err != nil {
			rt.Fatalf("Reconcile: %v", err)
		}
		if res.Current != nil || res.NetChange != nil || res.CurrentObservationID != "" {
			rt.Fatalf("mode %d produced current=%v net=%v id=%q, want all absent", mode, res.Current, res.NetChange, res.CurrentObservationID)
		}
		if res.ProgressRatio != nil || res.ChangeRate != nil {
			rt.Fatalf("ratios must be nil without current measurement: progress=%v rate=%v", res.ProgressRatio, res.ChangeRate)
		}
		raw, err := json.Marshal(res.Reconciliation)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			rt.Fatalf("unmarshal: %v", err)
		}
		if _, ok := m["current"]; ok {
			rt.Fatalf("JSON unexpectedly contains current: %s", raw)
		}
		if _, ok := m["net_change"]; ok {
			rt.Fatalf("JSON unexpectedly contains net_change: %s", raw)
		}
	})
}

// TestRapidDirectionCollectionScopeAndUniqueness verifies across randomized
// multi-tenure direction states, legacy tenure bindings, and lead rotations:
//  1. At most one enabled collection task exists per direction.
//  2. A direction gets an enabled task iff it is active (not ended, has a live
//     lead) and its resolved scope (resolveTenure) has an active cycle with
//     CollectionAuthorized == true.
//  3. Every legacy tenure-scoped binding is retired without migrating approval.
//  4. Rotating the lead preserves the direction-owned task identity and never
//     drops the active cycle or spawns duplicate tasks.
func TestRapidDirectionCollectionScopeAndUniqueness(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		records := newMemoryRecords()
		port := newFakeSchedulePort()
		s := newOKRStore(records)
		s.now = func() time.Time { return base }
		s.schedules = port
		s.owned = port

		dirCount := rapid.IntRange(1, 3).Draw(rt, "dir_count")
		dirMap := map[modapi.WorkspaceDirectionID]modapi.WorkspaceDirection{}
		tenurePool := []string{"current", "tenure-a", "tenure-b"}
		legacyKeys := map[string]bool{}

		for d := 0; d < dirCount; d++ {
			dirID := modapi.WorkspaceDirectionID(fmt.Sprintf("dir-%d", d))
			ended := rapid.Bool().Draw(rt, fmt.Sprintf("ended_%d", d))
			hasLead := rapid.Bool().Draw(rt, fmt.Sprintf("has_lead_%d", d))
			liveTenure := ""
			if hasLead {
				liveTenure = rapid.SampledFrom([]string{"tenure-a", "tenure-b", "tenure-c"}).Draw(rt, fmt.Sprintf("live_%d", d))
			}
			var endedAt time.Time
			if ended {
				endedAt = base.Add(-time.Hour)
			}
			dirMap[dirID] = modapi.WorkspaceDirection{
				ID:       dirID,
				TenureID: modapi.WorkspaceTenureID(liveTenure),
				EndedAt:  endedAt,
			}

			// Seed random historical/current tenure OKR states.
			for ti, ten := range tenurePool {
				mode := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("state_%d_%d", d, ti))
				s.now = func() time.Time { return base.Add(time.Duration(ti+1) * time.Hour) }
				switch mode {
				case 0: // nothing
				case 1: // active cycle with random authorization
					auth := rapid.Bool().Draw(rt, fmt.Sprintf("auth_%d_%d", d, ti))
					if _, err := s.setControls(ctx, okrwire.ControlsPatch{
						DirectionID: okrwire.DirectionID(dirID), TenureID: okrwire.TenureID(ten),
						TargetAccepted: okrBool(true), CollectionAuthorized: okrBool(auth),
					}); err != nil {
						rt.Fatalf("controls: %v", err)
					}
					req := okrCycleRequest(string(dirID), ten, fmt.Sprintf("c-%d-%d", d, ti), okrwire.CycleStatusActive)
					req.Measurement = testMeasurementForMetrics(req.Metrics)
					if _, err := s.saveCycle(ctx, req); err != nil {
						rt.Fatalf("save active: %v", err)
					}
				case 2: // draft cycle
					req := okrCycleRequest(string(dirID), ten, fmt.Sprintf("d-%d-%d", d, ti), okrwire.CycleStatusDraft)
					if _, err := s.saveCycle(ctx, req); err != nil {
						rt.Fatalf("save draft: %v", err)
					}
				case 3: // legacy tenure-scoped binding
					lKey := legacyTenureCollectionKey(string(dirID), ten)
					task, err := port.EnsureTask(ctx, okrOwnedTaskSpec(string(dirID), lKey, 60))
					if err != nil {
						rt.Fatalf("ensure legacy: %v", err)
					}
					if _, err := port.SetEnabled(ctx, lKey, true); err != nil {
						rt.Fatalf("enable legacy: %v", err)
					}
					b := collectionBinding{Direction: string(dirID), Tenure: ten, Task: string(task.TaskID), Generation: task.Generation}
					op, err := okrPut(okrStateCollection, lKey, 0, []byte(lKey), b)
					if err != nil {
						rt.Fatalf("encode legacy: %v", err)
					}
					if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
						rt.Fatalf("commit legacy: %v", err)
					}
					legacyKeys[lKey] = true
				}
			}
		}

		directory := &leadChangeDirectory{dirs: dirMap}
		s.directions = directory
		s.directionLister = directory
		s.lead = directory

		assertInvariants := func(step string) map[string]modapi.OwnedScheduleID {
			if err := s.reconcileCollections(ctx); err != nil {
				rt.Fatalf("%s reconcile: %v", step, err)
			}
			// Every legacy tenure-scoped binding must be disabled.
			for lKey := range legacyKeys {
				if port.enabled[lKey] {
					rt.Fatalf("%s legacy key %q remained enabled", step, lKey)
				}
			}
			enabledByDir := map[string][]string{}
			for key, on := range port.enabled {
				if !on {
					continue
				}
				for dirID := range dirMap {
					if key == directionCollectionKey(string(dirID)) {
						enabledByDir[string(dirID)] = append(enabledByDir[string(dirID)], key)
					}
				}
			}
			taskIDs := map[string]modapi.OwnedScheduleID{}
			for dirID, dir := range dirMap {
				enabled := enabledByDir[string(dirID)]
				if len(enabled) > 1 {
					rt.Fatalf("%s direction %s has %d enabled tasks: %v", step, dirID, len(enabled), enabled)
				}
				wantEnabled := false
				if dir.EndedAt.IsZero() && dir.TenureID != "" {
					scope, err := s.resolveTenure(ctx, string(dirID), "")
					if err != nil {
						rt.Fatalf("%s resolveTenure(%s): %v", step, dirID, err)
					}
					if _, err := s.activeCollectionCycle(ctx, string(dirID), scope); err == nil {
						wantEnabled = true
					}
				}
				if wantEnabled && len(enabled) != 1 {
					rt.Fatalf("%s direction %s expected 1 enabled task, got %v", step, dirID, enabled)
				}
				if !wantEnabled && len(enabled) != 0 {
					rt.Fatalf("%s direction %s expected 0 enabled tasks, got %v", step, dirID, enabled)
				}
				if len(enabled) == 1 {
					taskIDs[string(dirID)] = port.tasks[enabled[0]].TaskID
				}
			}
			return taskIDs
		}

		beforeTasks := assertInvariants("initial")

		// Rotate leads on all non-ended directions with a lead and verify task identity is preserved.
		for dirID, dir := range dirMap {
			if dir.EndedAt.IsZero() && dir.TenureID != "" {
				dir.TenureID = modapi.WorkspaceTenureID(string(dir.TenureID) + "-next")
				dirMap[dirID] = dir
			}
		}
		afterTasks := assertInvariants("after-rotation")
		for dirID, beforeID := range beforeTasks {
			if afterTasks[dirID] != beforeID {
				rt.Fatalf("lead rotation changed task for %s: %q -> %q", dirID, beforeID, afterTasks[dirID])
			}
		}
	})
}
