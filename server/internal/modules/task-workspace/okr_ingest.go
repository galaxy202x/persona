package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	okrArtifactMaxMeasurements = 16
	okrArtifactIDMaxLength     = 160
	okrArtifactSourceMaxLength = 1024
	okrArtifactScopeMaxLength  = 512
	// okrFactMaxRows bounds one structured table so a single batch stays inside the record value limit and
	// the page capacity the read projection serves (16 rows/page for labeled matrix grids).
	okrFactMaxRows = 256
)

type okrArtifactReading struct {
	seriesID    okrwire.SeriesID
	value       float64
	statistic   string
	observation okrwire.Observation
}

func okrArtifactFingerprint(cycleID string, request okrwire.ArtifactIngestRequest) (string, error) {
	request.MeasuredAt = request.MeasuredAt.UTC()
	request.MainCommit = strings.ToLower(request.MainCommit)
	request.BaseCommit = strings.ToLower(request.BaseCommit)
	raw, err := json.Marshal(struct {
		CycleID string                        `json:"cycle_id"`
		Request okrwire.ArtifactIngestRequest `json:"request"`
	}{CycleID: cycleID, Request: request})
	if err != nil {
		return "", okrInvalidf("encode artifact identity: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func okrValidCommit(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func okrArtifactSeries(snapshot okrwire.CycleSnapshot, seriesID okrwire.SeriesID) (okrwire.MetricSeries, okrwire.MetricSpec, error) {
	for _, series := range snapshot.Series {
		if series.ID == seriesID {
			metric, err := okrMetric(snapshot, series)
			return series, metric, err
		}
	}
	return okrwire.MetricSeries{}, okrwire.MetricSpec{}, okrInvalidf("unknown series %q in cycle %q", seriesID, snapshot.Cycle.ID)
}

func okrArtifactStatisticMatches(metric okrwire.MetricSpec, expected string) bool {
	configured := strings.ToLower(strings.TrimSpace(metric.Statistic))
	if configured == "" {
		return true
	}
	return strings.Contains(configured, expected)
}

// validateArtifactEnvelope checks the report-wide fields every artifact kind shares and enforces exactly one
// typed payload. Running it for structured reports as well prevents an empty artifact/source identity, a missing
// measured_at, bad commit syntax or a payload mix from reaching reduction and deterministic key derivation.
func validateArtifactEnvelope(request okrwire.ArtifactIngestRequest) error {
	if request.ArtifactID == "" || len(string(request.ArtifactID)) > okrArtifactIDMaxLength {
		return okrInvalidf("artifact_id is required and must be at most %d characters", okrArtifactIDMaxLength)
	}
	if request.SourceRef == "" || len(request.SourceRef) > okrArtifactSourceMaxLength {
		return okrInvalidf("source_ref is required and must be at most %d characters", okrArtifactSourceMaxLength)
	}
	if request.MeasuredAt.IsZero() {
		return okrInvalidf("artifact measured_at is required")
	}
	if request.MainCommit != "" && !okrValidCommit(request.MainCommit) {
		return okrInvalidf("main_commit must be a full lowercase or uppercase hexadecimal commit id")
	}
	if request.BaseCommit != "" && !okrValidCommit(request.BaseCommit) {
		return okrInvalidf("base_commit must be a full lowercase or uppercase hexadecimal commit id")
	}
	switch request.Kind {
	case okrwire.ArtifactCodeScaleReport:
		if request.CodeScale == nil || request.Benchmark != nil || request.Structured != nil {
			return okrInvalidf("code_scale_report requires exactly the code_scale payload")
		}
	case okrwire.ArtifactBenchmarkReport:
		if request.Benchmark == nil || request.CodeScale != nil || request.Structured != nil {
			return okrInvalidf("benchmark_report requires exactly the benchmark payload")
		}
	case okrwire.ArtifactStructuredReport:
		if request.Structured == nil || request.CodeScale != nil || request.Benchmark != nil {
			return okrInvalidf("structured_report requires exactly the structured payload")
		}
	default:
		return okrInvalidf("unsupported artifact kind %q", request.Kind)
	}
	return nil
}

// prepareArtifactReadings validates the typed report against the cycle definitions and turns each value into a
// verified observation. No delta, self/other attribution or branch estimate is accepted from the producer.
func okrPrepareArtifactReadings(snapshot okrwire.CycleSnapshot, request okrwire.ArtifactIngestRequest) ([]okrArtifactReading, error) {
	if err := validateArtifactEnvelope(request); err != nil {
		return nil, err
	}
	readings := make([]okrArtifactReading, 0)
	switch request.Kind {
	case okrwire.ArtifactCodeScaleReport:
		if request.MainCommit == "" || request.BaseCommit == "" {
			return nil, okrInvalidf("code scale artifacts require both main_commit and base_commit")
		}
		if request.MainCommit == request.BaseCommit {
			return nil, okrInvalidf("code scale artifact commit range must contain two distinct commits")
		}
		scope := request.CodeScale.FileScope
		if scope == "" || len(scope) > okrArtifactScopeMaxLength {
			return nil, okrInvalidf("code scale file_scope is required and must be at most %d characters", okrArtifactScopeMaxLength)
		}
		for seriesID, value := range request.CodeScale.Values {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value})
		}
	case okrwire.ArtifactBenchmarkReport:
		report := request.Benchmark
		if report.EnvFingerprint == "" {
			return nil, okrInvalidf("benchmark env_fingerprint is required")
		}
		if report.SampleCount <= 0 {
			return nil, okrInvalidf("benchmark sample_count must be positive")
		}
		if report.Dispersion != nil && (!isFiniteNumber(*report.Dispersion) || *report.Dispersion < 0) {
			return nil, okrInvalidf("benchmark dispersion must be finite and non-negative")
		}
		for seriesID, value := range report.P50 {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value, statistic: "p50"})
		}
		for seriesID, value := range report.P95 {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value, statistic: "p95"})
		}
	}

	if len(readings) == 0 {
		return nil, okrInvalidf("artifact contains no measurements")
	}
	if len(readings) > okrArtifactMaxMeasurements {
		return nil, okrInvalidf("artifact contains %d measurements; the limit is %d", len(readings), okrArtifactMaxMeasurements)
	}
	sort.Slice(readings, func(i, j int) bool { return readings[i].seriesID < readings[j].seriesID })
	seen := make(map[okrwire.SeriesID]bool, len(readings))
	for i := range readings {
		reading := &readings[i]
		if seen[reading.seriesID] {
			return nil, okrInvalidf("series %q appears more than once in one artifact", reading.seriesID)
		}
		seen[reading.seriesID] = true
		if !isFiniteNumber(reading.value) {
			return nil, okrInvalidf("measurement for series %q must be finite", reading.seriesID)
		}
		series, metric, err := okrArtifactSeries(snapshot, reading.seriesID)
		if err != nil {
			return nil, err
		}
		if request.DefinitionVersion != "" && metric.DefinitionVersion != request.DefinitionVersion {
			return nil, okrInvalidf("series %q definition version does not match the artifact", reading.seriesID)
		}
		if reading.statistic != "" && !okrArtifactStatisticMatches(metric, reading.statistic) {
			return nil, okrInvalidf("series %q statistic %q cannot accept a %q reading", reading.seriesID, metric.Statistic, reading.statistic)
		}
		if request.Kind == okrwire.ArtifactBenchmarkReport {
			if request.Benchmark.EnvFingerprint != series.EnvFingerprint {
				return nil, okrInvalidf("artifact environment %q does not match series %q environment %q", request.Benchmark.EnvFingerprint, series.ID, series.EnvFingerprint)
			}
		}
		if request.Kind == okrwire.ArtifactCodeScaleReport && metric.MeasurementScope != "" && metric.MeasurementScope != request.CodeScale.FileScope {
			return nil, okrInvalidf("artifact file scope does not match metric %q measurement_scope", metric.ID)
		}

		observation := okrwire.Observation{
			ID:                okrwire.ObservationID("artifact-" + okrIDHash(string(request.ArtifactID)+"\x00"+string(reading.seriesID))),
			SeriesID:          series.ID,
			Value:             reading.value,
			MeasuredAt:        request.MeasuredAt.UTC(),
			MainCommit:        request.MainCommit,
			BaseCommit:        request.BaseCommit,
			MainlineOrder:     request.MainlineOrder,
			IdempotencyKey:    "artifact:" + string(request.ArtifactID) + ":" + string(series.ID),
			Quality:           okrwire.QualityVerified,
			DefinitionVersion: metric.DefinitionVersion,
			ArtifactRef:       request.SourceRef,
			ArtifactKind:      request.Kind,
		}
		if request.Kind == okrwire.ArtifactBenchmarkReport {
			observation.EnvFingerprint = request.Benchmark.EnvFingerprint
			observation.SampleCount = request.Benchmark.SampleCount
			observation.Dispersion = request.Benchmark.Dispersion
		} else {
			observation.EnvFingerprint = series.EnvFingerprint
			observation.MeasurementScope = request.CodeScale.FileScope
		}
		if err := observation.Validate(); err != nil {
			return nil, okrInvalidf("%v", err)
		}
		reading.observation = observation
	}
	return readings, nil
}

func isFiniteNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// resolveFactContract parses the authoritative versioned FactSpec directly from
// the direction's owner-approved owned-schedule Manifest. No second mutable
// contract copy or test-only provider exists; an unapproved or missing manifest
// fails closed.
func (s *okrStore) resolveFactContract(ctx context.Context, direction, schemaVersion string) (okrwire.FactSpec, error) {
	if s.schedules == nil {
		return okrwire.FactSpec{}, okrInvalidf("structured report schema %q has no approved measurement definition", schemaVersion)
	}
	live, err := s.schedules.Inspect(ctx, directionCollectionKey(direction))
	if err != nil {
		if errors.Is(err, modapi.ErrScheduleNotEligible) || errors.Is(err, modapi.ErrScheduleUnavailable) || errors.Is(err, errOKRForbidden) {
			return okrwire.FactSpec{}, okrInvalidf("structured report schema %q has no approved measurement definition", schemaVersion)
		}
		return okrwire.FactSpec{}, err
	}
	if !live.Approved || !live.Collector.Approved || live.Collector.Manifest == "" {
		return okrwire.FactSpec{}, okrInvalidf("structured report schema %q has no approved measurement definition", schemaVersion)
	}
	manifest, err := okr.ParseMeasurementManifest(live.Collector.Manifest)
	if err != nil {
		return okrwire.FactSpec{}, okrInvalidf("approved measurement manifest is invalid: %v", err)
	}
	if manifest.FactSpec.Version != schemaVersion {
		return okrwire.FactSpec{}, okrInvalidf("structured report schema %q does not match approved measurement version %q", schemaVersion, manifest.FactSpec.Version)
	}
	if err := okr.ValidateFactSpec(manifest.FactSpec); err != nil {
		return okrwire.FactSpec{}, okrInvalidf("%v", err)
	}
	return manifest.FactSpec, nil
}

// okrStructuredSeries selects the authoritative series for a reduced metric: its primary series when present,
// otherwise the first series bound to that metric.
func okrStructuredSeries(snapshot okrwire.CycleSnapshot, metricID okrwire.MetricID) (okrwire.MetricSeries, okrwire.MetricSpec, error) {
	metric, err := okrMetric(snapshot, okrwire.MetricSeries{MetricID: metricID})
	if err != nil {
		return okrwire.MetricSeries{}, okrwire.MetricSpec{}, okrInvalidf("fact reduction %q does not match a cycle metric", metricID)
	}
	var fallback okrwire.MetricSeries
	found := false
	for _, series := range snapshot.Series {
		if series.MetricID != metricID {
			continue
		}
		if series.Role == okr.SeriesPrimary {
			return series, metric, nil
		}
		if !found {
			fallback = series
			found = true
		}
	}
	if !found {
		return okrwire.MetricSeries{}, okrwire.MetricSpec{}, okrInvalidf("fact reduction %q has no series in cycle %q", metricID, snapshot.Cycle.ID)
	}
	return fallback, metric, nil
}

// prepareStructuredReadings validates the typed fact table under its registered contract, reduces it
// deterministically, and turns every present scalar reduction into one verified/provisional observation. Missing
// reductions are absent values (never zero) and produce no observation.
func (s *okrStore) prepareStructuredReadings(ctx context.Context, snapshot okrwire.CycleSnapshot, in okrwire.ArtifactIngestRequest) ([]okrArtifactReading, *okr.StructuredFactSet, error) {
	if err := validateArtifactEnvelope(in); err != nil {
		return nil, nil, err
	}
	if in.Structured == nil {
		return nil, nil, okrInvalidf("structured_report requires a structured payload")
	}
	if len(in.Structured.Rows) > okrFactMaxRows {
		return nil, nil, okrInvalidf("structured report contains %d rows; the limit is %d", len(in.Structured.Rows), okrFactMaxRows)
	}
	spec, err := s.resolveFactContract(ctx, string(in.DirectionID), in.Structured.SchemaVersion)
	if err != nil {
		return nil, nil, err
	}
	if err := okr.ValidateStructuredReport(spec, *in.Structured); err != nil {
		return nil, nil, okrInvalidf("%v", err)
	}
	// The contract fingerprint is scoped by population/environment; per-metric measurement scope is carried
	// on each derived observation, so a multi-metric table keeps each metric's scope comparable separately.
	factSet, err := okr.EvaluateStructuredReport(spec, *in.Structured, "", "")
	if err != nil {
		return nil, nil, okrInvalidf("%v", err)
	}
	readings := make([]okrArtifactReading, 0, len(factSet.Reductions))
	for _, reduction := range factSet.Reductions {
		if reduction.Value == nil {
			continue
		}
		series, metric, err := okrStructuredSeries(snapshot, reduction.ID)
		if err != nil {
			return nil, nil, err
		}
		if in.DefinitionVersion != "" && metric.DefinitionVersion != in.DefinitionVersion {
			return nil, nil, okrInvalidf("series %q definition version does not match the artifact", series.ID)
		}
		observation := okrwire.Observation{
			ID:                      okrwire.ObservationID("artifact-" + okrIDHash(string(in.ArtifactID)+"\x00"+string(series.ID))),
			SeriesID:                series.ID,
			Value:                   *reduction.Value,
			MeasuredAt:              in.MeasuredAt.UTC(),
			MainCommit:              in.MainCommit,
			BaseCommit:              in.BaseCommit,
			MainlineOrder:           in.MainlineOrder,
			IdempotencyKey:          "artifact:" + string(in.ArtifactID) + ":" + string(series.ID),
			Quality:                 reduction.Quality,
			Ratio:                   reduction.Ratio,
			DefinitionVersion:       metric.DefinitionVersion,
			ArtifactRef:             in.SourceRef,
			ArtifactKind:            okrwire.ArtifactStructuredReport,
			EnvFingerprint:          series.EnvFingerprint,
			MeasurementScope:        metric.MeasurementScope,
			FactContractFingerprint: factSet.ContractFingerprint,
		}
		if err := observation.Validate(); err != nil {
			return nil, nil, okrInvalidf("%v", err)
		}
		readings = append(readings, okrArtifactReading{seriesID: series.ID, value: *reduction.Value, observation: observation})
	}
	sort.Slice(readings, func(i, j int) bool { return readings[i].seriesID < readings[j].seriesID })
	if len(readings) == 0 {
		return nil, nil, okrInvalidf("structured report contains no present reductions")
	}
	if len(readings) > okrArtifactMaxMeasurements {
		return nil, nil, okrInvalidf("structured report derives %d observations; the limit is %d", len(readings), okrArtifactMaxMeasurements)
	}
	return readings, &factSet, nil
}

// ingestArtifact atomically persists all observations from one report, its durable idempotency receipt, the
// source evidence for bound runs, and recomputed rollups. A retry after a restart therefore cannot settle the same
// artifact twice.
func (s *okrStore) ingestArtifact(ctx context.Context, in okrwire.ArtifactIngestRequest) (okrwire.ArtifactIngestResult, error) {
	return s.ingestArtifactWithAdmission(ctx, in, nil, "", nil)
}

func (s *okrStore) ingestArtifactWithAdmission(
	ctx context.Context,
	in okrwire.ArtifactIngestRequest,
	ticket *collectionAdmission,
	occurrenceID string,
	admission *boundAdmissionCommit,
) (okrwire.ArtifactIngestResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("direction id is required")
	}
	cycleID := string(in.CycleID)
	if cycleID == "" {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("cycle id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	// Ordinary reports (the HTTP/tool entry point) cannot write into a protected tenure. Only the
	// scheduler-bound admission path (ticket != nil) may proceed, and it explicitly enables protection.
	if ticket == nil {
		if err := s.requireOrdinaryWriteAllowed(ctx, direction, tenure); err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
	}
	in.MeasuredAt = in.MeasuredAt.UTC()
	in.MainCommit = strings.ToLower(in.MainCommit)
	in.BaseCommit = strings.ToLower(in.BaseCommit)
	idempotencyKey := in.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = string(in.ArtifactID)
	}
	in.IdempotencyKey = idempotencyKey
	fingerprint, err := okrArtifactFingerprint(cycleID, in)
	if err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	if len(idempotencyKey) > 256 {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("idempotency_key must be at most 256 characters")
	}
	receiptKey := okrReceiptKey(direction, tenure, "artifact:"+idempotencyKey)

	// A bound batch keeps one request id across its CAS retries so an
	// unknown-commit replay is deduplicated by the record engine.
	var requestID modapi.RecordRequestID
	if ticket != nil {
		requestID = modapi.NewRecordRequestID()
	}
	for attempt := 0; attempt < 3; attempt++ {
		receiptRecord, err := s.get(ctx, okrStateCollection, receiptKey)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if receiptRecord != nil {
			receipt, err := okrDecode[okrObservationReceipt](receiptRecord)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			if receipt.Artifact == nil {
				return okrwire.ArtifactIngestResult{}, okrConflictf("idempotency key %q was already used by a different request kind", idempotencyKey)
			}
			if receipt.Fingerprint != fingerprint {
				return okrwire.ArtifactIngestResult{}, okrConflictf("idempotency key %q was reused with different artifact content", idempotencyKey)
			}
			result := *receipt.Artifact
			result.Replayed = true
			for i := range result.Results {
				result.Results[i].Replayed = true
			}
			return result, nil
		}

		permissions, controlsRev, err := s.controls(ctx, direction, tenure)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if !permissions.CollectionAuthorized {
			return okrwire.ArtifactIngestResult{}, fmt.Errorf("%w: collection authorization is required before importing artifacts", errOKRForbidden)
		}
		snapshot, cycleRecord, err := s.cycle(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if snapshot.Cycle.ID == "" {
			return okrwire.ArtifactIngestResult{}, okrNotFoundf("cycle %q does not exist", cycleID)
		}
		if snapshot.Cycle.Status == okrwire.CycleStatusCompleted || snapshot.Cycle.Status == okrwire.CycleStatusArchived {
			return okrwire.ArtifactIngestResult{}, okrConflictf("cycle %q is closed for new observations", cycleID)
		}
		var factSet *okr.StructuredFactSet
		var readings []okrArtifactReading
		if in.Kind == okrwire.ArtifactStructuredReport {
			prepared, evaluated, err := s.prepareStructuredReadings(ctx, snapshot, in)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			readings = prepared
			factSet = evaluated
		} else {
			readings, err = okrPrepareArtifactReadings(snapshot, in)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
		}
		// Take the write preconditions before the reads that determine each rollup.
		revisions, err := s.rollupRevisions(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		existing, err := s.loadObservations(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		for _, reading := range readings {
			if reading.observation.MeasurementScope == "" {
				continue
			}
			for _, previous := range existing {
				if previous.SeriesID == reading.seriesID && previous.MeasurementScope != "" && previous.MeasurementScope != reading.observation.MeasurementScope {
					return okrwire.ArtifactIngestResult{}, okrInvalidf("series %q file scope changed from %q to %q; create a new series for a definition migration", reading.seriesID, previous.MeasurementScope, reading.observation.MeasurementScope)
				}
			}
		}
		allObservations := append([]okrwire.Observation(nil), existing...)
		for _, reading := range readings {
			allObservations = append(allObservations, reading.observation)
		}
		now := s.now().UTC()
		results := make([]okrwire.ObservationWriteResult, 0, len(readings))
		states := make(map[okrwire.SeriesID]okrwire.SeriesState, len(readings))
		for _, reading := range readings {
			if _, done := states[reading.seriesID]; done {
				continue
			}
			series, _, err := okrArtifactSeries(snapshot, reading.seriesID)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			state, err := s.reconcileSeries(snapshot, series, allObservations, now)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			states[series.ID] = state
		}
		for _, reading := range readings {
			state := states[reading.seriesID]
			results = append(results, okrwire.ObservationWriteResult{
				ObservationID:  reading.observation.ID,
				SeriesID:       reading.seriesID,
				Reconciliation: state.Reconciliation,
			})
		}
		result := okrwire.ArtifactIngestResult{ArtifactID: in.ArtifactID, Results: results}
		receipt := okrObservationReceipt{Fingerprint: fingerprint, Artifact: &result}
		var evidenceOp modapi.RecordOperation
		if ticket != nil {
			evidence := newCollectionSourceEvidence(*ticket, occurrenceID, in, result, now)
			evidenceOp, err = collectionSourceEvidenceOperation(evidence)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
		}
		receiptSort := []byte("q/" + okrIDHash(direction) + "/" + okrIDHash(tenure))
		if ticket != nil {
			receipt.BoundMeasuredAt = in.MeasuredAt
			receiptSort = append(boundReceiptPrefix(ticket.binding, tenure, cycleID), okrTimeKey(in.MeasuredAt)...)
		}
		receiptData, err := okrEncode(receipt)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		// The canonical FactSnapshot and its observation batch index share this commit with the receipt,
		// observations and rollups. Nothing from this batch becomes visible until the whole request commits.
		factDigest := fingerprint
		if factSet != nil && factSet.Digest != "" {
			factDigest = factSet.Digest
		}
		factReadings := make([]okrFactReading, 0, len(readings))
		factObservationIDs := make([]okrwire.ObservationID, 0, len(readings))
		for _, reading := range readings {
			factReadings = append(factReadings, okrFactReading{
				SeriesID: string(reading.seriesID), Value: reading.value, Statistic: reading.statistic,
			})
			factObservationIDs = append(factObservationIDs, reading.observation.ID)
		}
		factRecord := okrFactSnapshot{
			DirectionID:    direction,
			TenureID:       tenure,
			CycleID:        cycleID,
			ArtifactID:     string(in.ArtifactID),
			IdempotencyKey: idempotencyKey,
			Kind:           in.Kind,
			SourceRef:      in.SourceRef,
			MeasuredAt:     in.MeasuredAt,
			Digest:         factDigest,
			Readings:       factReadings,
			Report:         in.Structured,
			FactSet:        factSet,
			ObservationIDs: factObservationIDs,
			CreatedAt:      now,
		}
		factKey := okrFactKey(direction, tenure, cycleID, string(in.ArtifactID))
		factData, err := okrEncode(factRecord)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		// The record engine rejects values above modapi.RecordValueBytes (96 KiB). The 256-row cap does not bound
		// the stored JSON (long columns, the full report and every reduction), so enforce the encoded size here
		// and fail closed with a validation error instead of reaching the storage layer mid-batch.
		if len(factData) > modapi.RecordValueBytes {
			return okrwire.ArtifactIngestResult{}, okrInvalidf(
				"fact snapshot for artifact %q encodes to %d bytes; the record limit is %d bytes; reduce the table width or row count",
				in.ArtifactID, len(factData), modapi.RecordValueBytes)
		}
		factOp := modapi.RecordOperation{
			Op:         modapi.RecordOpPut,
			Collection: modapi.RecordCollection(okrEvidenceCollection),
			Key:        okrKey(factKey),
			Expected:   0,
			SortKey:    okrFactSortKey(direction, tenure, cycleID, in.MeasuredAt, string(in.ArtifactID)),
			Data:       factData,
		}
		ops := make([]modapi.RecordOperation, 0, len(readings)*3+len(states)+8)
		ops = append(ops, okrStateCheck(okrControlsKey(direction, tenure), controlsRev), okrStateCheck(okrCycleKey(direction, tenure, cycleID), revisionOf(cycleRecord)))
		if ticket == nil {
			// Expected-absent protection guard inside the CAS batch (see recordObservation).
			ops = append(ops, okrStateCheck(okrProtectionKey(direction, tenure), 0))
		}
		receiptOp := modapi.RecordOperation{
			Op:         modapi.RecordOpPut,
			Collection: modapi.RecordCollection(okrStateCollection),
			Key:        okrKey(receiptKey),
			Expected:   0,
			SortKey:    receiptSort,
			Data:       receiptData,
		}
		ops = append(ops, receiptOp, factOp)
		if ticket != nil {
			ops = append(ops, evidenceOp)
		}
		for _, reading := range readings {
			index := okrFactIndex{
				FactKey:       factKey,
				ArtifactID:    string(in.ArtifactID),
				ObservationID: reading.observation.ID,
				BatchDigest:   factDigest,
			}
			indexData, encodeErr := okrEncode(index)
			if encodeErr != nil {
				return okrwire.ArtifactIngestResult{}, encodeErr
			}
			indexOp := modapi.RecordOperation{
				Op:         modapi.RecordOpPut,
				Collection: modapi.RecordCollection(okrEvidenceCollection),
				Key:        okrKey(okrFactIndexKey(direction, tenure, cycleID, string(reading.observation.ID))),
				Expected:   0,
				SortKey:    []byte(okrFactIndexKey(direction, tenure, cycleID, string(reading.observation.ID))),
				Data:       indexData,
			}
			ops = append(ops, indexOp)
			op, err := okrPut(okrObservationCollection,
				okrObservationKey(direction, tenure, cycleID, string(reading.observation.ID)), 0,
				okrObservationSortKey(direction, tenure, cycleID, reading.observation), reading.observation)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			ops = append(ops, op)
		}
		for seriesID, state := range states {
			op, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(seriesID)), revisions[seriesID], okrRollupSortKey(direction, tenure, cycleID, string(seriesID)), state)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			ops = append(ops, op)
		}
		if ticket != nil {
			current, err := s.admitCollection(ctx, direction, tenure)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			if current != *ticket || current.cycle != cycleID || controlsRev != ticket.controlsRev || revisionOf(cycleRecord) != ticket.cycleRev {
				return okrwire.ArtifactIngestResult{}, errOKRForbidden
			}
			ops = append(ops, okrStateCheck(okrActiveKey(direction, tenure), ticket.pointerRev), okrStateCheck(directionCollectionKey(direction), ticket.bindingRev))
			if admission != nil {
				ops = append(ops, modapi.RecordOperation{
					Op:         modapi.RecordOpPut,
					Collection: modapi.RecordCollection(okrStateCollection),
					Key:        okrKey(admission.key),
					Expected:   admission.rev,
					SortKey:    admission.sortKey,
					Data:       admission.data,
				})
			}
			protectionOp, enableProtection, err := s.protectionEnableOp(ctx, direction, tenure, cycleID)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			if enableProtection {
				ops = append(ops, protectionOp)
			}
		}
		req := modapi.RecordCommitRequest{RequestID: requestID, Ops: ops}
		if ticket != nil {
			req.Ownership = &modapi.RecordOwnershipFence{
				OwnerKey:   directionCollectionKey(ticket.binding.Direction),
				TaskID:     modapi.OwnedScheduleID(ticket.binding.Task),
				Generation: ticket.binding.Generation,
				Activation: ticket.activation,
				TenureID:   "",
			}
		}
		if err := s.commitRequest(ctx, req); err != nil {
			if errors.Is(err, errOKRConflict) {
				if ticket == nil {
					if state, _, protectionErr := s.protection(ctx, direction, tenure); protectionErr == nil && state != nil {
						return okrwire.ArtifactIngestResult{}, errOKRProtected
					}
				}
				continue
			}
			return okrwire.ArtifactIngestResult{}, err
		}
		return result, nil
	}
	return okrwire.ArtifactIngestResult{}, okrConflictf("concurrent artifact update; retry with the same idempotency key")
}
