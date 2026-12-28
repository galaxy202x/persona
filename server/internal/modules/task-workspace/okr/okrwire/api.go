package okrwire

import "time"

// Controls are the four independent permissions of one direction tenure. Enabling or disabling one field never
// changes another. UI visibility only controls presentation; target acceptance allows a cycle to become active;
// collection authorization allows measured observations to enter the ledger; alert subscription only affects the
// notifications produced by later guidance work.
type Controls struct {
	UIVisible            bool `json:"ui_visible"`
	TargetAccepted       bool `json:"target_accepted"`
	CollectionAuthorized bool `json:"collection_authorized"`
	AlertsSubscribed     bool `json:"alerts_subscribed"`
}

// ControlsPatch changes only the fields that are present. Pointer booleans distinguish an omitted field from an
// explicit false. ExpectedRevision, when nonzero, must match the persisted controls revision.
type ControlsPatch struct {
	DirectionID          DirectionID `json:"direction_id,omitempty"`
	TenureID             TenureID    `json:"tenure_id,omitempty"`
	UIVisible            *bool       `json:"ui_visible,omitempty"`
	TargetAccepted       *bool       `json:"target_accepted,omitempty"`
	CollectionAuthorized *bool       `json:"collection_authorized,omitempty"`
	AlertsSubscribed     *bool       `json:"alerts_subscribed,omitempty"`
	ExpectedRevision     uint64      `json:"expected_revision,omitempty"`
	// Unmute is an explicit recovery command, not a fifth permission. It removes durable guidance mute without changing
	// any of the four controls. It may be sent alone or alongside a control patch.
	Unmute *bool `json:"unmute,omitempty"`
	// Controls accepts the same values as a complete nested object for clients that already hold ControlsState.
	Controls *Controls `json:"controls,omitempty"`
}

// ControlsState is the persisted permission state and its monotonic revision.
type ControlsState struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id"`
	Controls
	Revision uint64 `json:"revision"`
}

// CycleSnapshot is one complete version of a cycle and its metric and series definitions. Revision is the
// application-level optimistic version; it increases on every successful save.
type CycleSnapshot struct {
	Cycle       Cycle                  `json:"cycle"`
	KeyResults  []KeyResult            `json:"key_results,omitempty"`
	Metrics     []MetricSpec           `json:"metrics"`
	Series      []MetricSeries         `json:"series,omitempty"`
	Measurement *MeasurementDefinition `json:"measurement,omitempty"`
	Revision    uint64                 `json:"revision"`
	UpdatedAt   time.Time              `json:"updated_at"`
}

// CycleInput accepts metric, series and measurement definitions either beside a nested cycle object or inside it.
type CycleInput struct {
	Cycle
	KeyResults  *[]KeyResult           `json:"key_results,omitempty"`
	Metrics     []MetricSpec           `json:"metrics,omitempty"`
	Series      []MetricSeries         `json:"series,omitempty"`
	Measurement *MeasurementDefinition `json:"measurement,omitempty"`
}

// CycleSaveRequest creates or replaces a cycle definition. A zero ExpectedRevision creates a new cycle; a nonzero
// value must equal the current CycleSnapshot.Revision. DirectionID comes from the HTTP path and is required for MCP.
//
// The anonymous Cycle fields accept a flat request. NestedCycle accepts {"cycle": {...}}; CycleInput also allows
// metrics, series and measurement inside that object.
type CycleSaveRequest struct {
	DirectionID      DirectionID `json:"direction_id,omitempty"`
	TenureID         TenureID    `json:"tenure_id,omitempty"`
	ExpectedRevision uint64      `json:"expected_revision,omitempty"`
	Cycle
	NestedCycle *CycleInput            `json:"cycle,omitempty"`
	KeyResults  *[]KeyResult           `json:"key_results,omitempty"`
	Metrics     []MetricSpec           `json:"metrics,omitempty"`
	Series      []MetricSeries         `json:"series,omitempty"`
	Measurement *MeasurementDefinition `json:"measurement,omitempty"`
}

// Normalize merges the two accepted request shapes and returns the cycle definition to persist.
func (r CycleSaveRequest) Normalize() (Cycle, []MetricSpec, []MetricSeries, uint64) {
	cycle := r.Cycle
	metrics, series := r.Metrics, r.Series
	if r.NestedCycle != nil {
		cycle = r.NestedCycle.Cycle
		if r.NestedCycle.Metrics != nil {
			metrics = r.NestedCycle.Metrics
		}
		if r.NestedCycle.Series != nil {
			series = r.NestedCycle.Series
		}
	}
	expected := r.ExpectedRevision
	if expected == 0 {
		expected = cycle.Revision
	}
	return cycle, metrics, series, expected
}

// NormalizeMeasurement returns the optional measurement definition in either accepted request shape.
func (r CycleSaveRequest) NormalizeMeasurement() *MeasurementDefinition {
	if r.NestedCycle != nil && r.NestedCycle.Measurement != nil {
		return r.NestedCycle.Measurement
	}
	return r.Measurement
}

// NormalizeKeyResults returns the key-result list in either accepted request shape. A nil pointer means
// the field was omitted and stored key results must be preserved; a non-nil pointer to an empty slice is
// an explicit clear.
func (r CycleSaveRequest) NormalizeKeyResults() *[]KeyResult {
	if r.NestedCycle != nil && r.NestedCycle.KeyResults != nil {
		return r.NestedCycle.KeyResults
	}
	return r.KeyResults
}

// KeyResultUpdateRequest patches one key result by its stable id. Every optional field is a pointer so an
// omitted field keeps its stored value. ExpectedRevision must match the current CycleSnapshot.Revision.
type KeyResultUpdateRequest struct {
	DirectionID      DirectionID `json:"direction_id,omitempty"`
	TenureID         TenureID    `json:"tenure_id,omitempty"`
	CycleID          CycleID     `json:"cycle_id"`
	KeyResultID      KeyResultID `json:"key_result_id"`
	ExpectedRevision uint64      `json:"expected_revision,omitempty"`

	Title          *string                  `json:"title,omitempty"`
	Status         *KeyResultStatus         `json:"status,omitempty"`
	Acceptance     *string                  `json:"acceptance,omitempty"`
	Reason         *string                  `json:"reason,omitempty"`
	Gap            *string                  `json:"gap,omitempty"`
	Next           *string                  `json:"next,omitempty"`
	Evidence       *[]KeyResultEvidenceLink `json:"evidence,omitempty"`
	VerifiedCommit *string                  `json:"verified_commit,omitempty"`
	VerifiedAt     *time.Time               `json:"verified_at,omitempty"`
	MetricIDs      *[]MetricID              `json:"metric_ids,omitempty"`
}

// CycleSaveResult returns the saved version.
type CycleSaveResult struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id"`
	CycleSnapshot
}

// ObservationWriteRequest is one measured fact. The anonymous Observation fields accept a flat request;
// NestedObservation accepts {"observation": {...}}. Attribution state and delta are deliberately absent: the server
// derives them from the authoritative ledger.
type ObservationWriteRequest struct {
	DirectionID DirectionID `json:"direction_id,omitempty"`
	TenureID    TenureID    `json:"tenure_id,omitempty"`
	CycleID     CycleID     `json:"cycle_id,omitempty"`
	Observation
	NestedObservation *Observation `json:"observation,omitempty"`
}

// Normalize returns the supplied observation in either request shape.
func (r ObservationWriteRequest) Normalize() Observation {
	if r.NestedObservation != nil {
		return *r.NestedObservation
	}
	return r.Observation
}

// ObservationWriteResult is the compact authoritative reconciliation produced by the write. Replayed is true when a
// persistent idempotency receipt returned the result of an earlier successful request.
type ObservationWriteResult struct {
	ObservationID ObservationID `json:"observation_id"`
	SeriesID      SeriesID      `json:"series_id,omitempty"`
	Replayed      bool          `json:"replayed,omitempty"`
	Reconciliation
}

// FreshnessState is the server-computed age of the latest real observation.
type FreshnessState string

const (
	FreshnessMissing FreshnessState = "missing"
	FreshnessFresh   FreshnessState = "fresh"
	FreshnessStale   FreshnessState = "stale"
)

// CollectionState describes whether measurements are authorized and arriving. It is independent of whether the
// measured target or budget is healthy.
type CollectionState string

const (
	CollectionActive       CollectionState = "active"
	CollectionUnauthorized CollectionState = "unauthorized"
	CollectionOffline      CollectionState = "offline"
	CollectionUnconfigured CollectionState = "unconfigured"
)

// WindowSummary is the trend aggregation over one time window. Timed windows are unavailable when any interval lacks a
// real measurement time. The all window remains available for mainline-order-only observations.
type WindowSummary struct {
	Window        string  `json:"window"`
	Available     bool    `json:"available"`
	HasTimestamps bool    `json:"has_timestamps"`
	NetChange     float64 `json:"delta"`
	EventCount    int     `json:"event_count"`
}

// SeriesState is the latest derived result for one independently comparable series.
type SeriesState struct {
	Series MetricSeries `json:"series"`
	Reconciliation
	Migration     *DefinitionMigration `json:"migration,omitempty"`
	Breakpoints   []Breakpoint         `json:"breakpoints,omitempty"`
	RecentEntries []TrendEntry         `json:"recent_entries,omitempty"`
	// LastMeasuredAt is the greatest real measured_at among usable observations, never the rollup UpdatedAt.
	LastMeasuredAt  time.Time       `json:"last_measured_at,omitzero"`
	FreshnessState  FreshnessState  `json:"freshness_state"`
	CollectionState CollectionState `json:"collection_state"`
	HasTimestamps   bool            `json:"has_timestamps"`
	Windows         []WindowSummary `json:"windows,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// MetricBoard joins a metric definition with all of its current series results.
type MetricBoard struct {
	Metric          MetricSpec    `json:"metric"`
	PrimarySeriesID SeriesID      `json:"primary_series_id,omitempty"`
	Series          []SeriesState `json:"series"`
}

// BindingState describes the scheduler relationship, independent of per-series freshness.
type BindingState string

const (
	BindingOff         BindingState = "off"
	BindingMissing     BindingState = "unbound"
	BindingUnavailable BindingState = "unavailable"
	BindingLive        BindingState = "bound"
)

// CollectionBindingView contains no task identifier, node, program or approval material.
// LastMeasuredAt comes only from a committed report from this binding and cycle.
type CollectionBindingView struct {
	State          BindingState `json:"state"`
	NextRunAt      time.Time    `json:"next_run_at,omitzero"`
	LastAttemptAt  time.Time    `json:"last_attempt_at,omitzero"`
	LastMeasuredAt time.Time    `json:"last_measured_at,omitzero"`
	// ManualAllowed reports that a live, digest-approved collector permits
	// owner-requested runs. It is false without an approval grant.
	ManualAllowed bool `json:"manual_allowed,omitempty"`
	// ManualState is the latest durable admission state ("", accepted,
	// execution, committed, failed, unknown) for this binding.
	ManualState string `json:"manual_state,omitempty"`
	// ManualRequestID correlates the latest request with the caller's id.
	ManualRequestID ManualRequestID `json:"manual_request_id,omitempty"`
	ManualUpdatedAt time.Time       `json:"manual_updated_at,omitzero"`
}

// ManualRequestID is the client-supplied idempotency identity of one
// on-demand collection run. It never selects a task, script, node or destination.
type ManualRequestID string

// ManualCollectionRequest is the only body of an on-demand collection run. The
// client supplies an opaque idempotency identity; it cannot select the task,
// script, node, cycle or destination.
type ManualCollectionRequest struct {
	RequestID ManualRequestID `json:"request_id"`
}

// CollectionRunResult is the authoritative admission state after a manual
// run request. It never carries a measurement timestamp from an
// acknowledgement: LastMeasuredAt is read from the committed ledger.
type CollectionRunResult struct {
	RequestID      ManualRequestID `json:"request_id"`
	State          string          `json:"state"`
	Reason         string          `json:"reason,omitempty"`
	LastMeasuredAt time.Time       `json:"last_measured_at,omitempty"`
}

// Board is the current direction-tenure snapshot. The server supplies every derived value.
type Board struct {
	DirectionID       DirectionID            `json:"direction_id"`
	TenureID          TenureID               `json:"tenure_id"`
	Controls          Controls               `json:"controls"`
	ControlsRevision  uint64                 `json:"controls_revision"`
	CollectionBinding *CollectionBindingView `json:"collection_binding,omitempty"`
	Cycle             *CycleSnapshot         `json:"cycle,omitempty"`
	Metrics           []MetricBoard          `json:"metrics"`
	// Presentation is populated only by the explicitly opt-in board read (presentation=view). The default board
	// and guidance context never include it, so raw fact rows never leave through the compact response.
	Presentation *PresentationView `json:"presentation,omitempty"`
}

// DirectionQuery identifies one direction and, optionally, one of its tenures. Empty TenureID resolves the current
// tenure bound by the active-cycle pointer and falls back to the initial tenure.
type DirectionQuery struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id,omitempty"`
}

// EvidenceID identifies one milestone record inside a cycle.
type EvidenceID string

// EvidenceKind distinguishes timeline milestones from internal key-result status history.
type EvidenceKind string

const (
	// EvidenceMilestone records a human timeline event or a key-result judgment change.
	EvidenceMilestone EvidenceKind = "milestone"
)

// Evidence is one milestone kept in the evidence collection.
type Evidence struct {
	ID         EvidenceID   `json:"id"`
	Kind       EvidenceKind `json:"kind"`
	OccurredAt time.Time    `json:"occurred_at,omitempty"`
	Title      string       `json:"title,omitempty"`
	Detail     string       `json:"detail,omitempty"`
	Reference  string       `json:"reference,omitempty"`
}

// CycleHistory is one historical cycle and the read-only derived states cached for it.
type CycleHistory struct {
	CycleSnapshot
	Series []SeriesState `json:"series,omitempty"`
}

// HistoryPage is one page of cycle history. When a cycle is selected, Entries and Evidence contain its full
// recomputed attribution ledger and evidence timeline.
type HistoryPage struct {
	DirectionID DirectionID    `json:"direction_id"`
	TenureID    TenureID       `json:"tenure_id"`
	Cycles      []CycleHistory `json:"cycles"`
	Entries     []TrendEntry   `json:"entries,omitempty"`
	Evidence    []Evidence     `json:"evidence,omitempty"`
	NextCursor  string         `json:"next_cursor,omitempty"`
	HasMore     bool           `json:"has_more,omitempty"`
}
