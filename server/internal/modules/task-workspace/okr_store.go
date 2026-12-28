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

const (
	okrStateCollection       = "okr_state"
	okrObservationCollection = "okr_observations"
	okrEvidenceCollection    = "okr_evidence"
	okrRollupCollection      = "okr_rollups"
	okrInitialTenure         = "current"
	okrRecentEntries         = 8
	okrRollupBreakpointLimit = 64
	okrHistoryDefaultLimit   = 20
	okrHistoryMaxLimit       = 100
	okrObservationBodyLimit  = 512 << 10
	okrCycleBodyLimit        = 512 << 10
	okrControlsBodyLimit     = 64 << 10
	okrFixedNanoTimeLayout   = "2006-01-02T15:04:05.000000000Z"
)

var (
	errOKRInvalid     = errors.New("invalid OKR request")
	errOKRNotFound    = errors.New("OKR record not found")
	errOKRConflict    = errors.New("OKR record conflict")
	errOKRForbidden   = errors.New("OKR operation is not permitted by the direction controls")
	errOKRUnavailable = modapi.ErrRecordUnavailable
	// errOKRProtected is a forbidden write into a source-protected cycle. It wraps errOKRForbidden so
	// HTTP maps it to 403, while its message names the boundary and the bound collection path.
	errOKRProtected = fmt.Errorf("%w: this cycle is source-protected; only the approved script collection path may write measurements", errOKRForbidden)
)

// okrStore owns the four declared record collections. It has no database or Core dependency beyond the narrow
// RecordsPort; every identity in a key is hashed to stay inside the record key bound while the stored value keeps
// the stable identifiers for validation and display.
type okrStore struct {
	records            modapi.RecordsPort
	directions         okrDirectionReader
	directionLister    okrDirectionLister
	schedules          modapi.OwnedScheduleReader
	owned              modapi.SchedulePort
	lead               modapi.WorkspaceLeadAuthority
	confirmer          modapi.WorkspaceWriteConfirmer
	directionsRequired bool
	now                func() time.Time
}

// okrDirectionLister lists every direction (including ended terms) so the
// collection reconciler can retire bindings whose tenure ended.
type okrDirectionLister interface {
	Directions(context.Context) ([]modapi.WorkspaceDirection, error)
}

func newOKRStore(records modapi.RecordsPort) *okrStore {
	return &okrStore{records: records, now: time.Now}
}

func (s *okrStore) ready() error {
	if s == nil || s.records == nil {
		return errOKRUnavailable
	}
	return nil
}

func okrInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRInvalid, fmt.Sprintf(format, args...))
}

func okrConflictf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRConflict, fmt.Sprintf(format, args...))
}

func okrNotFoundf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRNotFound, fmt.Sprintf(format, args...))
}

func classifyOKRRecordError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		return fmt.Errorf("%w: %v", errOKRUnavailable, err)
	case errors.Is(err, modapi.ErrRecordConflict):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	case errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordQuota), errors.Is(err, modapi.ErrRecordCursor):
		return fmt.Errorf("%w: %v", errOKRInvalid, err)
	default:
		return err
	}
}

func okrIDHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrReceiptHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrKey(value string) modapi.RecordLogicalKey { return modapi.RecordLogicalKey(value) }

func okrPrefixEnd(prefix []byte) []byte {
	end := append([]byte(nil), prefix...)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] < 0xff {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

func okrTimeKey(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00.000000000Z"
	}
	return t.UTC().Format(okrFixedNanoTimeLayout)
}

func okrActiveKey(direction, tenure string) string {
	return "a/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrActivePrefix(direction string) []byte {
	return []byte("a/" + okrIDHash(direction) + "/")
}

func okrActiveSortKey(direction, tenure string) []byte {
	return []byte("a/" + okrIDHash(direction) + "/" + okrIDHash(tenure))
}

func okrCycleKey(direction, tenure, cycle string) string {
	return "c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle)
}

func okrCyclePrefix(direction, tenure string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrDirectionCyclePrefix(direction string) []byte {
	return []byte("c/" + okrIDHash(direction) + "/")
}

func okrControlsKey(direction, tenure string) string {
	return "p/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrControlsPrefix(direction string) []byte {
	return []byte("p/" + okrIDHash(direction) + "/")
}

// okrProtectionKey holds the explicit source-protection boundary for one direction tenure. It is a
// separate record from the cycle snapshot so an old client resaving a cycle cannot omit or clear it.
func okrProtectionKey(direction, tenure string) string {
	return "pr/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrProtectionSortKey(direction, tenure string) []byte {
	return []byte(okrProtectionKey(direction, tenure))
}

func okrReceiptKey(direction, tenure, idempotencyKey string) string {
	return "r/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrReceiptHash(idempotencyKey)
}

func okrObservationKey(direction, tenure, cycle, observation string) string {
	return "o/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(observation)
}

func okrObservationPrefix(direction, tenure, cycle string) []byte {
	return []byte("o/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrEvidenceKey(direction, tenure, cycle, evidence string) string {
	return "e/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(evidence)
}

func okrEvidencePrefix(direction, tenure, cycle string) []byte {
	return []byte("e/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrRollupKey(direction, tenure, cycle, series string) string {
	return "l/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(series)
}

func okrRollupPrefix(direction, tenure, cycle string) []byte {
	return []byte("l/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

// Fact snapshots and their observation batch index live in the declared evidence collection under "f/"
// and "fi/" prefixes. The existing change/milestone evidence stays under "e/", so the two never mix scans.
func okrFactKey(direction, tenure, cycle, artifact string) string {
	return "f/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(artifact)
}

func okrFactIndexKey(direction, tenure, cycle, observation string) string {
	return "fi/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(observation)
}

func okrFactPrefix(direction, tenure, cycle string) []byte {
	return []byte("f/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrFactIndexPrefix(direction, tenure, cycle string) []byte {
	return []byte("fi/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrFactSortKey(direction, tenure, cycle string, measuredAt time.Time, artifact string) []byte {
	return []byte("f/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) +
		"/t/" + okrTimeKey(measuredAt) + "/" + okrIDHash(artifact))
}

// okrFactReading is the normalized scalar fact behind one derived observation in a code-scale or benchmark report.
type okrFactReading struct {
	SeriesID  string  `json:"series_id"`
	Value     float64 `json:"value"`
	Statistic string  `json:"statistic,omitempty"`
}

// okrFactSnapshot is the canonical, order-independent fact record committed in the same atomic batch as the
// observations, rollups and durable receipt. The read path reaches it only through an authoritative observation
// batch reference, never by picking the newest fact record.
type okrFactSnapshot struct {
	DirectionID    string                    `json:"direction_id"`
	TenureID       string                    `json:"tenure_id"`
	CycleID        string                    `json:"cycle_id"`
	ArtifactID     string                    `json:"artifact_id"`
	IdempotencyKey string                    `json:"idempotency_key"`
	Kind           okrwire.ArtifactKind      `json:"kind"`
	SourceRef      string                    `json:"source_ref"`
	MeasuredAt     time.Time                 `json:"measured_at"`
	Digest         string                    `json:"digest"`
	Readings       []okrFactReading          `json:"readings,omitempty"`
	Report         *okrwire.StructuredReport `json:"report,omitempty"`
	FactSet        *okr.StructuredFactSet    `json:"fact_set,omitempty"`
	ObservationIDs []okrwire.ObservationID   `json:"observation_ids"`
	CreatedAt      time.Time                 `json:"created_at"`
}

// okrFactIndex is the batch reference from one authoritative observation to the snapshot that produced it.
type okrFactIndex struct {
	FactKey       string                `json:"fact_key"`
	ArtifactID    string                `json:"artifact_id"`
	ObservationID okrwire.ObservationID `json:"observation_id"`
	BatchDigest   string                `json:"batch_digest"`
}

type okrActivePointer struct {
	DirectionID okrwire.DirectionID `json:"direction_id"`
	TenureID    okrwire.TenureID    `json:"tenure_id"`
	CycleID     okrwire.CycleID     `json:"cycle_id"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// okrProtection is the explicit, tenure-scoped source-protection state. Once present it covers every
// cycle of the tenure, so cycle replacement, proposal acceptance and rollover cannot bypass it. It is
// never inferred from collection controls: tenures without this record keep the legacy behavior and
// existing facts are never re-provenanced.
type okrProtection struct {
	Direction string    `json:"direction_id"`
	Tenure    string    `json:"tenure_id"`
	Cycle     string    `json:"cycle_id,omitempty"`
	EnabledAt time.Time `json:"enabled_at"`
}

type okrObservationReceipt struct {
	// BoundMeasuredAt is present only on a receipt committed under the schedule fence.
	BoundMeasuredAt time.Time                      `json:"bound_measured_at,omitzero"`
	Fingerprint     string                         `json:"fingerprint"`
	Result          okrwire.ObservationWriteResult `json:"result"`
	// Artifact is set for batch artifact receipts. Result remains the zero value in that case.
	Artifact *okrwire.ArtifactIngestResult `json:"artifact,omitempty"`
}

func okrEncode(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, okrInvalidf("encode record: %v", err)
	}
	return data, nil
}

func okrDecode[T any](record *modapi.StorageRecord) (T, error) {
	var value T
	if record == nil {
		return value, nil
	}
	if err := json.Unmarshal(record.Data, &value); err != nil {
		return value, fmt.Errorf("okr: decode stored record %q: %w", record.Key, err)
	}
	return value, nil
}

func (s *okrStore) get(ctx context.Context, collection, key string) (*modapi.StorageRecord, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	result, err := s.records.Get(ctx, modapi.RecordGetQuery{
		Collection: modapi.RecordCollection(collection),
		Keys:       []modapi.RecordLogicalKey{okrKey(key)},
	})
	if err != nil {
		return nil, classifyOKRRecordError(err)
	}
	if len(result.Results) == 0 || !result.Results[0].Found {
		return nil, nil
	}
	return result.Results[0].Record, nil
}

func (s *okrStore) scanPage(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := s.ready(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	if query.Limit <= 0 || query.Limit > modapi.RecordScanLimit {
		query.Limit = modapi.RecordScanLimit
	}
	result, err := s.records.Scan(ctx, query)
	if err != nil {
		return modapi.RecordScanResult{}, classifyOKRRecordError(err)
	}
	return result, nil
}

func (s *okrStore) scanAll(ctx context.Context, collection string, order modapi.RecordScanOrder, lower, upper []byte) ([]modapi.StorageRecord, error) {
	var records []modapi.StorageRecord
	cursor := ""
	for {
		page, err := s.scanPage(ctx, modapi.RecordScanQuery{
			Collection: modapi.RecordCollection(collection),
			Order:      order,
			Lower:      lower,
			Upper:      upper,
			Cursor:     cursor,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			return records, nil
		}
		cursor = page.NextCursor
	}
}

func okrPut(collection, key string, expected modapi.RecordRevision, sortKey []byte, value any) (modapi.RecordOperation, error) {
	data, err := okrEncode(value)
	if err != nil {
		return modapi.RecordOperation{}, err
	}
	if sortKey == nil {
		sortKey = []byte{}
	}
	return modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   expected,
		SortKey:    sortKey,
		Data:       data,
	}, nil
}

func okrRemove(collection, key string, expected modapi.RecordRevision) modapi.RecordOperation {
	return modapi.RecordOperation{
		Op:         modapi.RecordOpRemove,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   expected,
	}
}

func (s *okrStore) commit(ctx context.Context, ops []modapi.RecordOperation) error {
	return s.commitRequest(ctx, modapi.RecordCommitRequest{Ops: ops})
}

func (s *okrStore) commitRequest(ctx context.Context, req modapi.RecordCommitRequest) error {
	if len(req.Ops) == 0 {
		return nil
	}
	if _, err := s.records.Commit(ctx, req); err != nil {
		return classifyOKRRecordError(err)
	}
	return nil
}

// managerTenure returns the authoritative manager-scoped tenure for a direction. The manager is the source of
// truth for a live lead seat. A missing port is a record-only deployment (the module stays on record discovery);
// a lookup failure is returned to the caller so a transient Direction error can never be mistaken for "no manager
// tenure" and let an explicit manager UUID bypass the tenure convergence checks.
func (s *okrStore) managerTenure(ctx context.Context, direction string) (string, error) {
	if s.directions == nil {
		return "", nil
	}
	view, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		return "", err
	}
	return string(view.TenureID), nil
}

// Scope tiers rank existing OKR ownership records for a direction. Collection
// bindings (b/) and protection records (pr/) never enter this ranking so an
// empty binding can never shadow a direction's existing cycle, controls or history.
const (
	okrScopeMetadata     = 1 // explicit controls (p/) or guidance (g/)
	okrScopeCycleHistory = 2 // stored cycle snapshot (c/)
	okrScopeOpenCycle    = 3 // non-active open pointer (a/ -> draft or paused)
	okrScopeActiveCycle  = 4 // active cycle pointer (a/ -> active)
)

type okrScopeCandidate struct {
	tenure    string
	tier      int
	updatedAt time.Time
	revision  uint64
}

// pickDirectionScope chooses the single deterministic default OKR storage scope
// for a direction from its persisted OKR records, without dropping or merging
// records from other tenures. Precedence is a strict total order:
//  1. Highest tier (active cycle > open cycle > stored cycle history > controls/guidance)
//  2. Latest UpdatedAt
//  3. Highest Revision
//  4. Live manager tenure (when non-empty)
//  5. Lexicographically smallest tenure ID
//
// When no OKR state exists yet, the live manager tenure is used (or "current" in
// record-only deployments with no direction reader).
func pickDirectionScope(candidates []okrScopeCandidate, manager string) string {
	var best *okrScopeCandidate
	for i := range candidates {
		c := candidates[i]
		if c.tenure == "" {
			continue
		}
		if best == nil || scopeCandidateBeats(c, *best, manager) {
			copy := c
			best = &copy
		}
	}
	if best != nil {
		return best.tenure
	}
	if manager != "" {
		return manager
	}
	return okrInitialTenure
}

func scopeCandidateBeats(a, b okrScopeCandidate, manager string) bool {
	if a.tier != b.tier {
		return a.tier > b.tier
	}
	if !a.updatedAt.Equal(b.updatedAt) {
		return a.updatedAt.After(b.updatedAt)
	}
	if a.revision != b.revision {
		return a.revision > b.revision
	}
	if manager != "" && (a.tenure == manager) != (b.tenure == manager) {
		return a.tenure == manager
	}
	return a.tenure < b.tenure
}

// resolveTenure is the single authority every read, HTTP route and MCP write goes
// through. OKRs belong to the direction, not a tenure: an omitted request (or a
// request naming the live manager tenure) resolves to the direction's single
// deterministic default scope, whichever tenure created its existing cycle,
// controls or history. An explicit non-live tenure (including the literal
// historical "current" when the live manager tenure is a UUID) stays directly
// addressable for reads without dropping or merging records. A manager lookup
// failure fails closed.
func (s *okrStore) resolveTenure(ctx context.Context, direction, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	manager, err := s.managerTenure(ctx, direction)
	if err != nil {
		return "", err
	}
	if requested != "" && requested != manager {
		return requested, nil
	}
	return s.resolveDirectionScope(ctx, direction, manager)
}

// resolveDirectionScope scans the direction's persisted OKR records (pointers,
// cycles, controls and guidance — never collection bindings) and applies
// pickDirectionScope.
func (s *okrStore) resolveDirectionScope(ctx context.Context, direction, manager string) (string, error) {
	var candidates []okrScopeCandidate

	pointers, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrActivePrefix(direction), okrPrefixEnd(okrActivePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range pointers {
		pointer, err := okrDecode[okrActivePointer](&pointers[i])
		if err != nil {
			return "", err
		}
		if pointer.TenureID == "" {
			continue
		}
		tier := okrScopeOpenCycle
		if pointer.CycleID != "" {
			snapshot, _, err := s.cycle(ctx, direction, string(pointer.TenureID), string(pointer.CycleID))
			if err != nil {
				return "", err
			}
			if snapshot.Cycle.Status == okr.CycleStatusActive {
				tier = okrScopeActiveCycle
			}
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:    string(pointer.TenureID),
			tier:      tier,
			updatedAt: pointer.UpdatedAt,
		})
	}
	if len(candidates) > 0 {
		return pickDirectionScope(candidates, manager), nil
	}

	cycles, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrDirectionCyclePrefix(direction), okrPrefixEnd(okrDirectionCyclePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range cycles {
		snapshot, err := okrDecode[okrwire.CycleSnapshot](&cycles[i])
		if err != nil {
			return "", err
		}
		if snapshot.Cycle.TenureID == "" {
			continue
		}
		updatedAt := snapshot.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = snapshot.Cycle.PeriodEnd
		}
		if updatedAt.IsZero() {
			updatedAt = snapshot.Cycle.PeriodStart
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:    string(snapshot.Cycle.TenureID),
			tier:      okrScopeCycleHistory,
			updatedAt: updatedAt,
			revision:  snapshot.Revision,
		})
	}
	if len(candidates) > 0 {
		return pickDirectionScope(candidates, manager), nil
	}

	controlRecords, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrControlsPrefix(direction), okrPrefixEnd(okrControlsPrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range controlRecords {
		controls, err := okrDecode[okrwire.ControlsState](&controlRecords[i])
		if err != nil {
			return "", err
		}
		if controls.TenureID == "" {
			continue
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:   string(controls.TenureID),
			tier:     okrScopeMetadata,
			revision: controls.Revision,
		})
	}

	guidanceRecords, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, okrGuidancePrefix(direction), okrPrefixEnd(okrGuidancePrefix(direction)))
	if err != nil {
		return "", err
	}
	for i := range guidanceRecords {
		guidance, err := okrDecode[okrwire.GuidanceRecord](&guidanceRecords[i])
		if err != nil {
			return "", err
		}
		if guidance.TenureID == "" {
			continue
		}
		candidates = append(candidates, okrScopeCandidate{
			tenure:    string(guidance.TenureID),
			tier:      okrScopeMetadata,
			updatedAt: guidance.UpdatedAt,
			revision:  guidance.Revision,
		})
	}

	return pickDirectionScope(candidates, manager), nil
}

func (s *okrStore) controls(ctx context.Context, direction, tenure string) (okrwire.ControlsState, modapi.RecordRevision, error) {
	state := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
	}
	record, err := s.get(ctx, okrStateCollection, okrControlsKey(direction, tenure))
	if err != nil {
		return state, 0, err
	}
	if record == nil {
		return state, 0, nil
	}
	stored, err := okrDecode[okrwire.ControlsState](record)
	if err != nil {
		return state, 0, err
	}
	stored.DirectionID = state.DirectionID
	stored.TenureID = state.TenureID
	return stored, modapi.RecordRevision(record.Revision), nil
}

// protection reads the explicit protection state for a tenure. A nil state means legacy behavior.
func (s *okrStore) protection(ctx context.Context, direction, tenure string) (*okrProtection, modapi.RecordRevision, error) {
	record, err := s.get(ctx, okrStateCollection, okrProtectionKey(direction, tenure))
	if err != nil {
		return nil, 0, err
	}
	if record == nil {
		return nil, 0, nil
	}
	state, err := okrDecode[okrProtection](record)
	if err != nil {
		return nil, 0, err
	}
	return &state, modapi.RecordRevision(record.Revision), nil
}

// requireOrdinaryWriteAllowed rejects manual/ordinary measurement writes into a protected tenure.
// The bound collection path (ticket != nil) calls ensureProtection instead and is the only writer.
func (s *okrStore) requireOrdinaryWriteAllowed(ctx context.Context, direction, tenure string) error {
	state, _, err := s.protection(ctx, direction, tenure)
	if err != nil {
		return err
	}
	if state != nil {
		return errOKRProtected
	}
	return nil
}

// protectionEnableOp builds the insert-only protection operation for a bound collection batch. The
// expected revision is the protection record's current revision (0 when absent); an already enabled
// tenure yields no operation, so replays and repeated scheduled runs are idempotent.
func (s *okrStore) protectionEnableOp(ctx context.Context, direction, tenure, cycle string) (modapi.RecordOperation, bool, error) {
	state, revision, err := s.protection(ctx, direction, tenure)
	if err != nil {
		return modapi.RecordOperation{}, false, err
	}
	if state != nil {
		return modapi.RecordOperation{}, false, nil
	}
	value := okrProtection{Direction: direction, Tenure: tenure, Cycle: cycle, EnabledAt: s.now().UTC()}
	op, err := okrPut(okrStateCollection, okrProtectionKey(direction, tenure), revision,
		okrProtectionSortKey(direction, tenure), value)
	if err != nil {
		return modapi.RecordOperation{}, false, err
	}
	return op, true, nil
}

func (s *okrStore) setControls(ctx context.Context, in okrwire.ControlsPatch) (okrwire.ControlsState, error) {
	if err := s.ready(); err != nil {
		return okrwire.ControlsState{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.ControlsState{}, okrInvalidf("direction id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.Controls != nil {
		if in.UIVisible != nil || in.TargetAccepted != nil || in.CollectionAuthorized != nil || in.AlertsSubscribed != nil || in.Unmute != nil {
			return okrwire.ControlsState{}, okrInvalidf("use either controls or individual fields, not both")
		}
		controls := *in.Controls
		in.UIVisible = &controls.UIVisible
		in.TargetAccepted = &controls.TargetAccepted
		in.CollectionAuthorized = &controls.CollectionAuthorized
		in.AlertsSubscribed = &controls.AlertsSubscribed
	}
	hasControlPatch := in.UIVisible != nil || in.TargetAccepted != nil || in.CollectionAuthorized != nil || in.AlertsSubscribed != nil
	if !hasControlPatch && (in.Unmute == nil || !*in.Unmute) {
		return okrwire.ControlsState{}, okrInvalidf("at least one control field or the explicit unmute command is required")
	}
	if !hasControlPatch && in.Unmute != nil && *in.Unmute {
		if _, err := s.unmute(ctx, direction, tenure); err != nil {
			return okrwire.ControlsState{}, err
		}
		current, _, err := s.controls(ctx, direction, tenure)
		return current, err
	}

	current, expected, err := s.controls(ctx, direction, tenure)
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.ExpectedRevision != 0 && in.ExpectedRevision != current.Revision {
		return okrwire.ControlsState{}, okrConflictf("controls revision %d does not match expected %d", current.Revision, in.ExpectedRevision)
	}
	if in.UIVisible != nil {
		current.UIVisible = *in.UIVisible
	}
	if in.TargetAccepted != nil {
		current.TargetAccepted = *in.TargetAccepted
	}
	if in.CollectionAuthorized != nil {
		current.CollectionAuthorized = *in.CollectionAuthorized
	}
	if in.AlertsSubscribed != nil {
		current.AlertsSubscribed = *in.AlertsSubscribed
	}
	current.Revision++
	op, err := okrPut(okrStateCollection, okrControlsKey(direction, tenure), expected, append(okrControlsPrefix(direction), []byte(okrIDHash(tenure))...), current)
	if err != nil {
		return okrwire.ControlsState{}, err
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		return okrwire.ControlsState{}, err
	}
	if in.Unmute != nil && *in.Unmute {
		if _, err := s.unmute(ctx, direction, tenure); err != nil {
			return okrwire.ControlsState{}, err
		}
	}
	// Explicit collection grant changes arming; reconcile without failing the
	// control write if the scheduler is temporarily unavailable.
	_ = s.reconcileCollections(ctx)
	return current, nil
}

func (s *okrStore) cycle(ctx context.Context, direction, tenure, cycleID string) (okrwire.CycleSnapshot, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, okrStateCollection, okrCycleKey(direction, tenure, cycleID))
	if err != nil {
		return okrwire.CycleSnapshot{}, nil, err
	}
	if record == nil {
		return okrwire.CycleSnapshot{}, nil, nil
	}
	snapshot, err := okrDecode[okrwire.CycleSnapshot](record)
	if err != nil {
		return okrwire.CycleSnapshot{}, nil, err
	}
	return snapshot, record, nil
}

type okrCyclePrepareOptions struct {
	// acceptTarget records the user's explicit proposal acceptance in the same commit as the new active cycle.
	acceptTarget bool
	// skipPointer lets rollover prepare the old and new cycles before writing one explicitly checked pointer op.
	skipPointer bool
	// preserveLegacySeries allows lifecycle-only rollover transitions on an already-stored cycle whose series
	// predate the required ExpectedCadence rule.
	preserveLegacySeries bool
}

type okrCyclePreparation struct {
	result okrwire.CycleSaveResult
	ops    []modapi.RecordOperation
	states []okrwire.SeriesState
}

func (s *okrStore) saveCycle(ctx context.Context, in okrwire.CycleSaveRequest) (okrwire.CycleSaveResult, error) {
	prepared, err := s.prepareCycleSave(ctx, in, time.Time{}, okrCyclePrepareOptions{})
	if err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	if err := s.commit(ctx, prepared.ops); err != nil {
		return okrwire.CycleSaveResult{}, err
	}
	// A new active cycle can make a pending tenure eligible; reconcile arms it
	// promptly. The periodic sweep covers any failure here.
	_ = s.reconcileCollections(ctx)
	return prepared.result, nil
}

// prepareCycleSave validates a complete cycle and reads every compare-and-swap revision, but writes nothing. The
// caller can append proposal, decision or rollover operations and commit the whole batch atomically.
func (s *okrStore) prepareCycleSave(ctx context.Context, in okrwire.CycleSaveRequest, now time.Time, opts okrCyclePrepareOptions) (okrCyclePreparation, error) {
	if err := s.ready(); err != nil {
		return okrCyclePreparation{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrCyclePreparation{}, okrInvalidf("direction id is required")
	}
	cycle, metrics, series, expected := in.Normalize()
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	if cycle.DirectionID != "" && string(cycle.DirectionID) != direction {
		return okrCyclePreparation{}, okrInvalidf("cycle direction does not match the path direction")
	}
	if cycle.TenureID != "" && string(cycle.TenureID) != tenure {
		manager, managerErr := s.managerTenure(ctx, direction)
		if managerErr != nil {
			return okrCyclePreparation{}, managerErr
		}
		requested := strings.TrimSpace(string(in.TenureID))
		liveRequest := requested == "" || (manager != "" && requested == manager)
		if !liveRequest || manager == "" || string(cycle.TenureID) != manager {
			return okrCyclePreparation{}, okrInvalidf("cycle tenure does not match the requested tenure")
		}
	}
	cycle.DirectionID = okrwire.DirectionID(direction)
	cycle.TenureID = okrwire.TenureID(tenure)
	if err := cycle.Validate(); err != nil {
		return okrCyclePreparation{}, okrInvalidf("%v", err)
	}
	var controlsOp *modapi.RecordOperation
	if cycle.Status == okr.CycleStatusActive {
		permissions, controlsRevision, err := s.controls(ctx, direction, tenure)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		if !permissions.TargetAccepted {
			if !opts.acceptTarget {
				return okrCyclePreparation{}, fmt.Errorf("%w: target acceptance is required before activating a cycle", errOKRForbidden)
			}
			accepted := permissions
			accepted.TargetAccepted = true
			accepted.Revision++
			op, err := okrPut(okrStateCollection, okrControlsKey(direction, tenure), controlsRevision,
				append(okrControlsPrefix(direction), []byte(okrIDHash(tenure))...), accepted)
			if err != nil {
				return okrCyclePreparation{}, err
			}
			controlsOp = &op
		}
	}

	metricIDs := make(map[okrwire.MetricID]struct{}, len(metrics))
	for i := range metrics {
		if metrics[i].DirectionID != "" && metrics[i].DirectionID != okrwire.DirectionID(direction) {
			return okrCyclePreparation{}, okrInvalidf("metric %s belongs to another direction", metrics[i].ID)
		}
		metrics[i].DirectionID = okrwire.DirectionID(direction)
		// Budget judgements were removed; old budget values remain readable in stored cycles but are not carried
		// into a newly saved cycle.
		metrics[i].BudgetLimit = nil
		if err := metrics[i].Validate(); err != nil {
			return okrCyclePreparation{}, okrInvalidf("%v", err)
		}
		if _, duplicate := metricIDs[metrics[i].ID]; duplicate {
			return okrCyclePreparation{}, okrInvalidf("duplicate metric id %q", metrics[i].ID)
		}
		metricIDs[metrics[i].ID] = struct{}{}
	}
	seriesIDs := make(map[okrwire.SeriesID]struct{}, len(series))
	for i := range series {
		var validateErr error
		if opts.preserveLegacySeries {
			validateErr = series[i].ValidateStored()
		} else {
			validateErr = series[i].Validate()
		}
		if validateErr != nil {
			return okrCyclePreparation{}, okrInvalidf("%v", validateErr)
		}
		if _, ok := metricIDs[series[i].MetricID]; !ok {
			return okrCyclePreparation{}, okrInvalidf("series %s refers to unknown metric %s", series[i].ID, series[i].MetricID)
		}
		if _, duplicate := seriesIDs[series[i].ID]; duplicate {
			return okrCyclePreparation{}, okrInvalidf("duplicate series id %q", series[i].ID)
		}
		seriesIDs[series[i].ID] = struct{}{}
	}

	var measurement *okrwire.MeasurementDefinition
	if raw := in.NormalizeMeasurement(); raw != nil {
		normalized := *raw
		if normalized.FactSpec.Version == "" {
			normalized.FactSpec.Version = normalized.Version
		}
		if err := okr.ValidateMeasurementDefinition(normalized, metrics, series); err != nil {
			return okrCyclePreparation{}, okrInvalidf("%v", err)
		}
		measurement = &normalized
	}

	existing, existingRecord, err := s.cycle(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	if expected == 0 && existingRecord != nil {
		return okrCyclePreparation{}, okrConflictf("cycle %q already exists at revision %d", cycle.ID, existing.Revision)
	}
	if expected > 0 {
		if existingRecord == nil {
			return okrCyclePreparation{}, okrNotFoundf("cycle %q does not exist", cycle.ID)
		}
		if existing.Revision != expected {
			return okrCyclePreparation{}, okrConflictf("cycle revision %d does not match expected %d", existing.Revision, expected)
		}
	}

	// Omitted key_results preserve the stored judgments; an explicit empty list clears them.
	keyResults := []okrwire.KeyResult{}
	if provided := in.NormalizeKeyResults(); provided != nil {
		keyResults = *provided
	} else if existingRecord != nil && existing.KeyResults != nil {
		keyResults = existing.KeyResults
	}
	// Kept results are checked too: this save replaces the metrics they may refer to.
	if err := okrwire.ValidateKeyResults(keyResults, metricIDs); err != nil {
		return okrCyclePreparation{}, okrInvalidf("%v", err)
	}

	if now.IsZero() {
		now = s.now()
	}
	now = now.UTC()
	cycle.Revision = expected + 1
	snapshot := okrwire.CycleSnapshot{
		Cycle:       cycle,
		KeyResults:  keyResults,
		Metrics:     metrics,
		Series:      series,
		Measurement: measurement,
		Revision:    cycle.Revision,
		UpdatedAt:   now,
	}
	if snapshot.Metrics == nil {
		snapshot.Metrics = []okrwire.MetricSpec{}
	}
	if snapshot.Series == nil {
		snapshot.Series = []okrwire.MetricSeries{}
	}

	// Capture the revisions before loading samples. A collector that commits
	// between these reads and the cycle write must invalidate this batch.
	rollupRevisions, err := s.rollupRevisions(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	observations, err := s.loadObservations(ctx, direction, tenure, string(cycle.ID))
	if err != nil {
		return okrCyclePreparation{}, err
	}
	states, err := s.reconcileAll(snapshot, observations, now)
	if err != nil {
		return okrCyclePreparation{}, err
	}

	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(direction, tenure, string(cycle.ID)), revisionOf(existingRecord), okrCycleSortKey(direction, tenure, snapshot), snapshot)
	if err != nil {
		return okrCyclePreparation{}, err
	}
	ops := []modapi.RecordOperation{cycleOp}
	if controlsOp != nil {
		ops = append(ops, *controlsOp)
	}
	if !opts.skipPointer {
		pointerOp, err := s.cyclePointerOperation(ctx, direction, tenure, snapshot, now)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		if pointerOp != nil {
			ops = append(ops, *pointerOp)
		}
	}
	for _, state := range states {
		expectedRollup := rollupRevisions[state.Series.ID]
		op, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, string(cycle.ID), string(state.Series.ID)), expectedRollup, okrRollupSortKey(direction, tenure, string(cycle.ID), string(state.Series.ID)), state)
		if err != nil {
			return okrCyclePreparation{}, err
		}
		ops = append(ops, op)
	}
	return okrCyclePreparation{
		result: okrwire.CycleSaveResult{
			DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), CycleSnapshot: snapshot,
		},
		ops: ops, states: states,
	}, nil
}

func revisionOf(record *modapi.StorageRecord) modapi.RecordRevision {
	if record == nil {
		return 0
	}
	return modapi.RecordRevision(record.Revision)
}

func okrCycleSortKey(direction, tenure string, snapshot okrwire.CycleSnapshot) []byte {
	return append(okrCyclePrefix(direction, tenure), []byte(okrTimeKey(snapshot.Cycle.PeriodStart)+"/"+okrIDHash(string(snapshot.Cycle.ID)))...)
}

func okrRollupSortKey(direction, tenure, cycle, series string) []byte {
	return append(okrRollupPrefix(direction, tenure, cycle), []byte(okrIDHash(series))...)
}

// cyclePointerOperation enforces the single-current-cycle invariant. The pointer record's expected storage revision
// is the compare-and-swap point: two concurrently activating cycles cannot both replace an absent or stale pointer.
func (s *okrStore) cyclePointerOperation(ctx context.Context, direction, tenure string, snapshot okrwire.CycleSnapshot, now time.Time) (*modapi.RecordOperation, error) {
	key := okrActiveKey(direction, tenure)
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil {
		return nil, err
	}
	var pointer *okrActivePointer
	if record != nil {
		stored, err := okrDecode[okrActivePointer](record)
		if err != nil {
			return nil, err
		}
		pointer = &stored
	}
	closed := snapshot.Cycle.Status == okr.CycleStatusCompleted || snapshot.Cycle.Status == okr.CycleStatusArchived
	if pointer != nil && pointer.CycleID == snapshot.Cycle.ID {
		if closed {
			op := okrRemove(okrStateCollection, key, revisionOf(record))
			return &op, nil
		}
		value := *pointer
		value.UpdatedAt = now
		op, err := okrPut(okrStateCollection, key, revisionOf(record), okrActiveSortKey(direction, tenure), value)
		if err != nil {
			return nil, err
		}
		return &op, nil
	}
	if closed {
		return nil, nil
	}
	if pointer != nil && (snapshot.Cycle.Status == okr.CycleStatusDraft || snapshot.Cycle.Status == okr.CycleStatusPaused) {
		other, _, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
		if err != nil {
			return nil, err
		}
		if other.Cycle.Status == okr.CycleStatusActive {
			// A draft or paused sibling never hides the active cycle.
			return nil, nil
		}
	}
	if pointer != nil && snapshot.Cycle.Status == okr.CycleStatusActive {
		other, _, err := s.cycle(ctx, direction, tenure, string(pointer.CycleID))
		if err != nil {
			return nil, err
		}
		if other.Cycle.Status == okr.CycleStatusActive {
			return nil, okrConflictf("cycle %q is already active for this direction tenure; complete or archive it first", other.Cycle.ID)
		}
	}
	value := okrActivePointer{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     snapshot.Cycle.ID,
		UpdatedAt:   now,
	}
	op, err := okrPut(okrStateCollection, key, revisionOf(record), okrActiveSortKey(direction, tenure), value)
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func (s *okrStore) rollupRevisions(ctx context.Context, direction, tenure, cycle string) (map[okrwire.SeriesID]modapi.RecordRevision, error) {
	records, err := s.scanAll(ctx, okrRollupCollection, modapi.RecordScanSortAsc, okrRollupPrefix(direction, tenure, cycle), okrPrefixEnd(okrRollupPrefix(direction, tenure, cycle)))
	if err != nil {
		return nil, err
	}
	out := make(map[okrwire.SeriesID]modapi.RecordRevision, len(records))
	for i := range records {
		state, err := okrDecode[okrwire.SeriesState](&records[i])
		if err != nil {
			return nil, err
		}
		out[state.Series.ID] = modapi.RecordRevision(records[i].Revision)
	}
	return out, nil
}
