package okr

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
)

var (
	// ErrIdempotencyConflict means one event key was reused with different content.
	ErrIdempotencyConflict = errors.New("okr: idempotency key reused with different observation content")
	// ErrObservationConflict means one observation ID was reused with different content.
	ErrObservationConflict = errors.New("okr: observation id reused with different content")
	// ErrBaselineConflict means the frozen metric baseline and its named observation disagree.
	ErrBaselineConflict = errors.New("okr: baseline value does not match its observation")
	// ErrBaselineNotFound means a named baseline observation is absent and no frozen baseline value exists.
	ErrBaselineNotFound = errors.New("okr: baseline observation not found")
	// ErrAmbiguousOrder means observations without a complete mainline order also lack usable measurement times.
	ErrAmbiguousOrder = errors.New("okr: observations need either a complete mainline order or measurement times")
)

// Reconcile rebuilds one metric series from raw observations. Observations from another series or environment are
// isolated and never mixed. Idempotency keys are deduplicated before ordering; mainline order takes precedence over
// arrival order, and measurement time is used when no complete mainline order is available.
func Reconcile(spec MetricSpec, series MetricSeries, observations []Observation) (Result, error) {
	if err := spec.Validate(); err != nil {
		return Result{}, err
	}
	if series.ExpectedCadence < 0 {
		return Result{}, fmt.Errorf("okr: series %q expected cadence must not be negative", series.ID)
	}

	unique, err := deduplicateObservations(observations)
	if err != nil {
		return Result{}, err
	}
	selected, isolated := isolateObservations(series, unique)
	if err := orderObservations(selected); err != nil {
		return Result{}, err
	}

	result := Result{Isolated: isolated}
	if spec.Baseline != nil {
		result.Baseline = *spec.Baseline
	}

	baseline, baselineAvailable, prev, start, err := chooseBaseline(spec, series, selected)
	if err != nil {
		return Result{}, err
	}
	result.Baseline = baseline
	baselineAvailable = baselineAvailable || prev != nil
	baselineID := ObservationID("")
	if prev != nil {
		baselineID = prev.ID
	}

	var (
		current          float64
		currentID        ObservationID
		currentAvailable bool
		latestQuality    ObservationQuality
		latestRejected   bool
		pendingGap       bool
		migration        *DefinitionMigration
	)
	if prev != nil && prev.ID != "" {
		current = prev.Value
		currentID = prev.ID
		currentAvailable = true
		latestQuality = prev.Quality
	}

	if prev != nil && observationMismatchesSpec(spec, *prev) {
		migration = &DefinitionMigration{
			ToObsID:               prev.ID,
			FromDefinitionVersion: spec.DefinitionVersion,
			ToDefinitionVersion:   effectiveDefinitionVersion(spec, *prev),
			ToDenominatorID:       ratioDenominatorID(*prev),
			ToPopulationID:        ratioPopulationID(*prev),
		}
	}

	for i := start; i < len(selected) && migration == nil; i++ {
		obs := selected[i]
		if !observationUsable(obs) {
			var fromID ObservationID
			if prev != nil {
				fromID = prev.ID
			}
			appendBreakpoint(&result.Breakpoints, Breakpoint{
				FromObsID: fromID, ToObsID: obs.ID, Reason: BreakpointUntrustedObservation,
			})
			latestRejected = true
			pendingGap = true
			continue
		}

		if m := migrationBetween(spec, *prev, obs); m != nil {
			migration = m
			appendBreakpoint(&result.Breakpoints, Breakpoint{
				FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointDefinitionMigration,
			})
			break
		}

		delta := obs.Value - prev.Value
		sampleGap := pendingGap || obs.MissingBefore
		if !sampleGap && series.ExpectedCadence > 0 && !prev.MeasuredAt.IsZero() && !obs.MeasuredAt.IsZero() {
			sampleGap = obs.MeasuredAt.Sub(prev.MeasuredAt) > 2*series.ExpectedCadence
		}
		if pendingGap {
			appendBreakpoint(&result.Breakpoints, Breakpoint{
				FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointUntrustedObservation,
			})
			pendingGap = false
		}
		if obs.MissingBefore || (series.ExpectedCadence > 0 && sampleGap) {
			appendBreakpoint(&result.Breakpoints, Breakpoint{
				FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointMissingSamples,
			})
		}

		result.Entries = append(result.Entries, TrendEntry{
			ID:             EntryID("interval:" + string(prev.ID) + "->" + string(obs.ID)),
			FromObsID:      prev.ID,
			ToObsID:        obs.ID,
			FromMeasuredAt: prev.MeasuredAt,
			ToMeasuredAt:   obs.MeasuredAt,
			Delta:          delta,
		})

		current = obs.Value
		currentID = obs.ID
		currentAvailable = true
		latestQuality = obs.Quality
		latestRejected = false
		prev = &selected[i]
	}

	result.Baseline = baseline
	result.BaselineObservationID = baselineID
	if currentAvailable {
		currentVal := current
		result.Current = &currentVal
		result.CurrentObservationID = currentID
		netChange := 0.0
		if baselineAvailable {
			netChange = current - baseline
		}
		netVal := netChange
		result.NetChange = &netVal
	}

	applyTargetAndRate(&result.Reconciliation, spec, baselineAvailable, currentAvailable, migration != nil)
	applyMeasurementTrust(&result.Reconciliation, len(selected) > 0, currentAvailable, latestRejected, latestQuality, migration != nil)
	result.Migration = migration

	return result, nil
}

func deduplicateObservations(observations []Observation) ([]Observation, error) {
	byKey := make(map[string]string, len(observations))
	byID := make(map[ObservationID]string, len(observations))
	unique := make([]Observation, 0, len(observations))
	for _, obs := range observations {
		if err := obs.Validate(); err != nil {
			return nil, err
		}
		keyPayload, err := canonicalObservation(obs, true)
		if err != nil {
			return nil, err
		}
		if obs.IdempotencyKey != "" {
			if previous, ok := byKey[obs.IdempotencyKey]; ok {
				if previous != keyPayload {
					return nil, fmt.Errorf("%w: %q", ErrIdempotencyConflict, obs.IdempotencyKey)
				}
				continue
			}
			byKey[obs.IdempotencyKey] = keyPayload
		}
		idPayload, err := canonicalObservation(obs, false)
		if err != nil {
			return nil, err
		}
		if previous, ok := byID[obs.ID]; ok {
			if previous != idPayload {
				return nil, fmt.Errorf("%w: %q", ErrObservationConflict, obs.ID)
			}
			continue
		}
		byID[obs.ID] = idPayload
		unique = append(unique, obs)
	}
	return unique, nil
}

func canonicalObservation(obs Observation, ignoreID bool) (string, error) {
	if ignoreID {
		obs.ID = ""
	}
	obs.MeasuredAt = obs.MeasuredAt.UTC()
	encoded, err := json.Marshal(obs)
	if err != nil {
		return "", fmt.Errorf("okr: encode observation %q: %w", obs.ID, err)
	}
	return string(encoded), nil
}

func isolateObservations(series MetricSeries, observations []Observation) ([]Observation, []IsolatedGroup) {
	selected := make([]Observation, 0, len(observations))
	groups := make(map[string]*IsolatedGroup)
	for _, obs := range observations {
		sameSeries := series.ID == "" || obs.SeriesID == "" || obs.SeriesID == series.ID
		if sameSeries && obs.EnvFingerprint == series.EnvFingerprint {
			selected = append(selected, obs)
			continue
		}
		key := string(obs.SeriesID) + "\x00" + obs.EnvFingerprint
		group := groups[key]
		if group == nil {
			group = &IsolatedGroup{SeriesID: obs.SeriesID, EnvFingerprint: obs.EnvFingerprint}
			groups[key] = group
		}
		group.ObservationIDs = append(group.ObservationIDs, obs.ID)
	}

	isolated := make([]IsolatedGroup, 0, len(groups))
	for _, group := range groups {
		slices.Sort(group.ObservationIDs)
		isolated = append(isolated, *group)
	}
	sort.Slice(isolated, func(i, j int) bool {
		if isolated[i].EnvFingerprint != isolated[j].EnvFingerprint {
			return isolated[i].EnvFingerprint < isolated[j].EnvFingerprint
		}
		return isolated[i].SeriesID < isolated[j].SeriesID
	})
	return selected, isolated
}

func orderObservations(observations []Observation) error {
	allOrdered := true
	for _, obs := range observations {
		if obs.MainlineOrder == nil {
			allOrdered = false
			break
		}
	}
	if allOrdered {
		sort.Slice(observations, func(i, j int) bool {
			left, right := *observations[i].MainlineOrder, *observations[j].MainlineOrder
			if left != right {
				return left < right
			}
			if !observations[i].MeasuredAt.Equal(observations[j].MeasuredAt) {
				return observations[i].MeasuredAt.Before(observations[j].MeasuredAt)
			}
			return observations[i].ID < observations[j].ID
		})
		return nil
	}

	for _, obs := range observations {
		if obs.MeasuredAt.IsZero() {
			return fmt.Errorf("%w: %q has no measurement time", ErrAmbiguousOrder, obs.ID)
		}
	}
	sort.Slice(observations, func(i, j int) bool {
		if !observations[i].MeasuredAt.Equal(observations[j].MeasuredAt) {
			return observations[i].MeasuredAt.Before(observations[j].MeasuredAt)
		}
		if observations[i].MainlineOrder != nil && observations[j].MainlineOrder != nil {
			if left, right := *observations[i].MainlineOrder, *observations[j].MainlineOrder; left != right {
				return left < right
			}
		}
		return observations[i].ID < observations[j].ID
	})
	return nil
}

func chooseBaseline(spec MetricSpec, series MetricSeries, observations []Observation) (float64, bool, *Observation, int, error) {
	if series.BaselineObservationID != "" {
		for i := range observations {
			if observations[i].ID != series.BaselineObservationID {
				continue
			}
			obs := observations[i]
			if !observationUsable(obs) {
				return 0, false, nil, 0, fmt.Errorf("okr: baseline observation %q is not usable", obs.ID)
			}
			if spec.Baseline != nil && !sameNumber(*spec.Baseline, obs.Value) {
				return 0, false, nil, 0, fmt.Errorf("%w: metric baseline %v, observation %q value %v", ErrBaselineConflict, *spec.Baseline, obs.ID, obs.Value)
			}
			return obs.Value, true, &observations[i], i + 1, nil
		}
		if spec.Baseline == nil {
			return 0, false, nil, 0, fmt.Errorf("%w: %q", ErrBaselineNotFound, series.BaselineObservationID)
		}
	}

	if spec.Baseline != nil {
		baseline := *spec.Baseline
		if series.BaselineObservationID == "" {
			if i := firstUsableObservation(observations); i >= 0 && sameNumber(observations[i].Value, baseline) {
				return baseline, true, &observations[i], i + 1, nil
			}
		}
		synthetic := Observation{ID: series.BaselineObservationID, Value: baseline, EnvFingerprint: series.EnvFingerprint}
		return baseline, true, &synthetic, 0, nil
	}

	if i := firstUsableObservation(observations); i >= 0 {
		return observations[i].Value, true, &observations[i], i + 1, nil
	}
	return 0, false, nil, 0, nil
}

func firstUsableObservation(observations []Observation) int {
	for i := range observations {
		if observationUsable(observations[i]) {
			return i
		}
	}
	return -1
}

func observationUsable(obs Observation) bool {
	return obs.Quality != QualitySuspect && obs.Quality != QualityInvalid
}

func appendBreakpoint(breakpoints *[]Breakpoint, breakpoint Breakpoint) {
	if n := len(*breakpoints); n > 0 && (*breakpoints)[n-1] == breakpoint {
		return
	}
	*breakpoints = append(*breakpoints, breakpoint)
}

func effectiveDefinitionVersion(spec MetricSpec, obs Observation) string {
	if obs.DefinitionVersion != "" {
		return obs.DefinitionVersion
	}
	return spec.DefinitionVersion
}

func ratioDenominatorID(obs Observation) DenominatorID {
	if obs.Ratio == nil {
		return ""
	}
	return obs.Ratio.DenominatorID
}

func ratioPopulationID(obs Observation) PopulationID {
	if obs.Ratio == nil {
		return ""
	}
	return obs.Ratio.PopulationID
}

func observationMismatchesSpec(spec MetricSpec, obs Observation) bool {
	if obs.DefinitionVersion != "" && spec.DefinitionVersion != "" && obs.DefinitionVersion != spec.DefinitionVersion {
		return true
	}
	if spec.RatioScope == nil || obs.Ratio == nil {
		return false
	}
	if spec.RatioScope.DenominatorID != "" && obs.Ratio.DenominatorID != "" && obs.Ratio.DenominatorID != spec.RatioScope.DenominatorID {
		return true
	}
	return spec.RatioScope.PopulationID != "" && obs.Ratio.PopulationID != "" && obs.Ratio.PopulationID != spec.RatioScope.PopulationID
}

func migrationBetween(spec MetricSpec, from, to Observation) *DefinitionMigration {
	fromVersion := effectiveDefinitionVersion(spec, from)
	toVersion := effectiveDefinitionVersion(spec, to)
	fromDen, toDen := ratioDenominatorID(from), ratioDenominatorID(to)
	fromPop, toPop := ratioPopulationID(from), ratioPopulationID(to)

	changed := fromVersion != "" && toVersion != "" && fromVersion != toVersion
	changed = changed || (fromDen != "" && toDen != "" && fromDen != toDen)
	changed = changed || (fromPop != "" && toPop != "" && fromPop != toPop)
	changed = changed || (from.MeasurementScope != "" && to.MeasurementScope != "" && from.MeasurementScope != to.MeasurementScope)
	changed = changed || (from.FactContractFingerprint != "" && to.FactContractFingerprint != "" &&
		from.FactContractFingerprint != to.FactContractFingerprint)
	if spec.RatioScope != nil && to.Ratio != nil {
		if spec.RatioScope.DenominatorID != "" && toDen != "" && toDen != spec.RatioScope.DenominatorID {
			changed = true
		}
		if spec.RatioScope.PopulationID != "" && toPop != "" && toPop != spec.RatioScope.PopulationID {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return &DefinitionMigration{
		FromObsID:               from.ID,
		ToObsID:                 to.ID,
		FromDefinitionVersion:   fromVersion,
		ToDefinitionVersion:     toVersion,
		FromDenominatorID:       fromDen,
		ToDenominatorID:         toDen,
		FromPopulationID:        fromPop,
		ToPopulationID:          toPop,
		FromContractFingerprint: from.FactContractFingerprint,
		ToContractFingerprint:   to.FactContractFingerprint,
	}
}

func applyTargetAndRate(rec *Reconciliation, spec MetricSpec, baselineAvailable, currentAvailable, migrated bool) {
	if migrated {
		if spec.Target != nil {
			rec.TargetStatus = TargetIncomparable
		} else {
			rec.TargetStatus = TargetNotConfigured
		}
		return
	}
	if baselineAvailable && currentAvailable && rec.NetChange != nil && rec.Baseline != 0 {
		rate := *rec.NetChange / math.Abs(rec.Baseline)
		rec.ChangeRate = &rate
	}
	if spec.Target == nil {
		rec.TargetStatus = TargetNotConfigured
		return
	}
	switch {
	case !baselineAvailable:
		rec.TargetStatus = TargetNoBaseline
	case !currentAvailable || rec.Current == nil:
		rec.TargetStatus = TargetNoMeasurement
	default:
		current := *rec.Current
		achieved := false
		switch spec.Direction {
		case LowerIsBetter:
			achieved = current <= *spec.Target
		case HigherIsBetter:
			achieved = current >= *spec.Target
		}
		if achieved {
			rec.TargetStatus = TargetAchieved
		} else {
			rec.TargetStatus = TargetNotAchieved
		}
	}
}

func applyMeasurementTrust(rec *Reconciliation, anyObservation, currentAvailable, latestRejected bool, latestQuality ObservationQuality, migrated bool) {
	switch {
	case migrated:
		rec.MeasurementTrust = MeasurementDefinitionChanged
	case latestRejected:
		rec.MeasurementTrust = MeasurementUntrusted
	case !currentAvailable:
		if anyObservation {
			rec.MeasurementTrust = MeasurementUntrusted
		} else {
			rec.MeasurementTrust = MeasurementMissing
		}
	case latestQuality == QualityProvisional:
		rec.MeasurementTrust = MeasurementProvisional
	default:
		rec.MeasurementTrust = MeasurementTrusted
	}
}
