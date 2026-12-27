package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// Manual collection admission lives in the okr_state collection so its
// compare-and-swap revisions and the ledger batch share the same store. The
// prefixes are scoped to one direction storage scope; request ids are opaque
// and never select a task, script or destination.
const (
	okrManualPrefix     = "m/"
	okrManualIDMaxLen   = 128
	okrManualBusyReason = "already_running"
)

type manualCollectionRequest struct {
	DirectionID string    `json:"direction_id"`
	TenureID    string    `json:"tenure_id"`
	RequestID   string    `json:"request_id"`
	State       string    `json:"state"`
	RunID       string    `json:"run_id,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func okrManualKey(direction, tenure, requestID string) string {
	return okrManualPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(requestID)
}

func okrManualPrefixFor(direction, tenure string) []byte {
	return []byte(okrManualPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrManualSortKey(direction, tenure, requestID string, at time.Time) []byte {
	prefix := okrManualPrefixFor(direction, tenure)
	return append(prefix, []byte(okrTimeKey(at)+"/"+okrIDHash(requestID))...)
}

func validManualRequestID(id string) bool {
	if id == "" || len(id) > okrManualIDMaxLen {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// okrCollectorSpecFor builds the owned-schedule CollectorSpec from one drafted
// MeasurementDefinition and its canonical rendered Manifest text. The owner
// card shows the complete Manifest and complete script source, and pins script,
// manifest, cadence and triggers into one immutable approval digest.
func okrCollectorSpecFor(def okrwire.MeasurementDefinition, manifest string) modapi.CollectorSpec {
	return modapi.CollectorSpec{
		MachineID:    modapi.CollectorMachineID(def.Script.MachineID),
		Directory:    def.Script.Directory,
		EveryMinutes: int(def.ExpectedCadence / time.Minute),
		Manifest:     manifest,
		AllowManual:  true,
		EventSource:  mergeCollectionEvent,
		Program: modapi.ScheduledScript{
			Interpreter:    def.Script.Interpreter,
			Source:         def.Script.Source,
			Args:           slices.Clone(def.Script.Args),
			Directory:      def.Script.Directory,
			TimeoutSeconds: def.Script.TimeoutSeconds,
			Output:         modapi.ScriptJSON,
		},
	}
}

// resolveCollectionScope checks that the direction currently exists, has not
// ended, and has a live lead seat, then resolves the direction's authoritative
// storage scope using the same resolveTenure rule as the default board. An
// explicit tenure that matches neither the live manager tenure nor the resolved
// storage scope is rejected fail-closed.
func (s *okrStore) resolveCollectionScope(ctx context.Context, direction, requestedTenure string) (string, error) {
	if direction == "" {
		return "", okrInvalidf("direction id is required")
	}
	if s.directions == nil {
		return "", errOKRForbidden
	}
	dir, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		return "", err
	}
	if string(dir.ID) != direction || !dir.EndedAt.IsZero() || dir.TenureID == "" {
		return "", errOKRForbidden
	}
	scopeTenure, err := s.resolveTenure(ctx, direction, "")
	if err != nil {
		return "", err
	}
	requested := strings.TrimSpace(requestedTenure)
	if requested != "" && requested != string(dir.TenureID) && requested != scopeTenure {
		return "", errOKRForbidden
	}
	return scopeTenure, nil
}

// authorizeCollection presents the owner card for the active cycle's drafted
// measurement definition on the direction's owned task. Collection permission,
// a live active direction, an active cycle and a valid measurement definition
// are required first.
func (s *okrStore) authorizeCollection(ctx context.Context, direction, requestedTenure string) (okrwire.CollectionBindingView, error) {
	if err := s.ready(); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if s.owned == nil {
		return okrwire.CollectionBindingView{}, modapi.ErrScheduleUnavailable
	}
	scopeTenure, err := s.resolveCollectionScope(ctx, direction, requestedTenure)
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	_, view, err := s.admitCollectionWithCycle(ctx, direction, scopeTenure)
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if view.snapshot.Measurement == nil {
		return okrwire.CollectionBindingView{}, okrInvalidf("active cycle %q has no drafted measurement definition", view.cycle)
	}
	def := *view.snapshot.Measurement
	if def.FactSpec.Version == "" {
		def.FactSpec.Version = def.Version
	}
	if err := okr.ValidateMeasurementDefinition(def, view.snapshot.Metrics, view.snapshot.Series); err != nil {
		return okrwire.CollectionBindingView{}, okrInvalidf("%v", err)
	}
	manifest, err := okr.RenderMeasurementManifest(def)
	if err != nil {
		return okrwire.CollectionBindingView{}, okrInvalidf("%v", err)
	}

	key := directionCollectionKey(direction)
	if _, err := s.owned.AuthorizeCollector(ctx, key, okrCollectorSpecFor(def, manifest)); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	// Fix the approved measurement contract digest and cycle population manifest
	// into the direction-owned binding only after the owner approves the card.
	ticket, latestView, err := s.admitCollectionWithCycle(ctx, direction, scopeTenure)
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if latestView.snapshot.Measurement == nil {
		return okrwire.CollectionBindingView{}, errOKRConflict
	}
	latestManifest, err := okr.RenderMeasurementManifest(*latestView.snapshot.Measurement)
	if err != nil || latestManifest != manifest ||
		okrMeasurementContractDigest(latestView.snapshot.Measurement.Script, latestManifest) != okrMeasurementContractDigest(def.Script, manifest) {
		return okrwire.CollectionBindingView{}, errOKRConflict
	}
	if err := s.stampCollectionProof(ctx, ticket.binding, latestView, manifest); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	board, err := s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(scopeTenure),
	})
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if board.CollectionBinding == nil {
		return okrwire.CollectionBindingView{State: okrwire.BindingUnavailable}, nil
	}
	return *board.CollectionBinding, nil
}

// runCollection admits one idempotent manual request and drives the direction's
// owned task synchronously. The scheduler callback moves the request to
// execution; the artifact consumer commits it atomically with the receipt.
func (s *okrStore) runCollection(ctx context.Context, direction, requestedTenure, requestID string) (okrwire.CollectionRunResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if s.owned == nil {
		return okrwire.CollectionRunResult{}, modapi.ErrScheduleUnavailable
	}
	if !validManualRequestID(requestID) {
		return okrwire.CollectionRunResult{}, okrInvalidf("request_id is required and must be at most %d characters", okrManualIDMaxLen)
	}
	scopeTenure, err := s.resolveCollectionScope(ctx, direction, requestedTenure)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	ticket, view, err := s.admitCollectionWithCycle(ctx, direction, scopeTenure)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if err := s.verifyCollectionProof(ticket, view); err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if !ticket.collector.Approved || !ticket.collector.AllowManual {
		return okrwire.CollectionRunResult{}, errOKRForbidden
	}
	key := directionCollectionKey(direction)

	existing, err := s.loadManualRequest(ctx, direction, scopeTenure, requestID)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if existing != nil {
		return s.manualRunResult(ctx, direction, scopeTenure, *existing), nil
	}

	// Coalesce a concurrent click with a different identity while one
	// request is still admitted. The scheduler lock is the second gate.
	if active, err := s.latestActiveManualRequest(ctx, direction, scopeTenure); err != nil {
		return okrwire.CollectionRunResult{}, err
	} else if active != nil {
		return s.manualRunResult(ctx, direction, scopeTenure, *active), nil
	}

	now := s.now().UTC()
	request := manualCollectionRequest{
		DirectionID: direction,
		TenureID:    scopeTenure,
		RequestID:   requestID,
		State:       modapi.ManualStateAccepted,
		UpdatedAt:   now,
	}
	if err := s.putManualRequest(ctx, request, 0); err != nil {
		if !errors.Is(err, errOKRConflict) {
			return okrwire.CollectionRunResult{}, err
		}
		// A racing click with the same id won; replay its durable state.
		current, loadErr := s.loadManualRequest(ctx, direction, scopeTenure, requestID)
		if loadErr != nil {
			return okrwire.CollectionRunResult{}, loadErr
		}
		if current == nil {
			return okrwire.CollectionRunResult{}, errOKRConflict
		}
		return s.manualRunResult(ctx, direction, scopeTenure, *current), nil
	}

	run, runErr := s.owned.RunOwnedManual(ctx, key, requestID)
	if runErr != nil {
		switch {
		case errors.Is(runErr, modapi.ErrOwnedRunBusy):
			// Another occurrence owns the task; close this admission as
			// failed without claiming an execution or a measurement.
			_ = s.terminalizeManualRequest(ctx, direction, scopeTenure, requestID,
				modapi.ManualStateFailed, okrManualBusyReason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: okrManualBusyReason,
			}, nil
		case run.Unknown || isUnknownRunError(runErr):
			// The node outcome is unknown; the request stays closed as unknown
			// and the same identity is never executed twice.
			reason := manualFailureReason(runErr)
			_ = s.terminalizeManualRequest(ctx, direction, scopeTenure, requestID,
				modapi.ManualStateUnknown, reason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateUnknown, Reason: reason,
			}, nil
		case errors.Is(runErr, modapi.ErrScheduleNotEligible) || errors.Is(runErr, errOKRForbidden):
			// Stale view, revoked grant, unloaded slot or ended direction.
			_ = s.terminalizeManualRequest(ctx, direction, scopeTenure, requestID,
				modapi.ManualStateFailed, "not_eligible")
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: "not_eligible",
			}, nil
		default:
			reason := manualFailureReason(runErr)
			_ = s.terminalizeManualRequest(ctx, direction, scopeTenure, requestID,
				modapi.ManualStateFailed, reason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: reason,
			}, nil
		}
	}

	committed, err := s.loadManualRequest(ctx, direction, scopeTenure, requestID)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if committed == nil {
		return okrwire.CollectionRunResult{RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateUnknown}, nil
	}
	return s.manualRunResult(ctx, direction, scopeTenure, *committed), nil
}

func manualFailureReason(err error) string {
	switch {
	case errors.Is(err, modapi.ErrScheduleNotEligible):
		return "not_eligible"
	case errors.Is(err, modapi.ErrOwnedRunBusy):
		return okrManualBusyReason
	default:
		return "execution_failed"
	}
}

// isUnknownRunError reports a lost node acknowledgement without exposing
// transport text. The request stays open as unknown and is never re-executed
// under the same identity.
func isUnknownRunError(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "unknown") || errors.Is(err, modapi.ErrScheduleUnavailable))
}

func (s *okrStore) manualRunResult(ctx context.Context, direction, tenure string, request manualCollectionRequest) okrwire.CollectionRunResult {
	result := okrwire.CollectionRunResult{
		RequestID: okrwire.ManualRequestID(request.RequestID),
		State:     request.State,
		Reason:    request.Reason,
	}
	if request.State == modapi.ManualStateCommitted {
		if measured, err := s.latestBoundMeasuredAt(ctx, direction, tenure); err == nil {
			result.LastMeasuredAt = measured
		}
	}
	return result
}

func (s *okrStore) loadManualRequest(ctx context.Context, direction, tenure, requestID string) (*manualCollectionRequest, error) {
	record, err := s.get(ctx, okrStateCollection, okrManualKey(direction, tenure, requestID))
	if err != nil || record == nil {
		return nil, err
	}
	request, err := okrDecode[manualCollectionRequest](record)
	if err != nil {
		return nil, err
	}
	if request.DirectionID != direction || request.TenureID != tenure || request.RequestID != requestID {
		return nil, errOKRForbidden
	}
	return &request, nil
}

func (s *okrStore) putManualRequest(ctx context.Context, request manualCollectionRequest, expected modapi.RecordRevision) error {
	op, err := okrPut(okrStateCollection, okrManualKey(request.DirectionID, request.TenureID, request.RequestID),
		expected, okrManualSortKey(request.DirectionID, request.TenureID, request.RequestID, request.UpdatedAt), request)
	if err != nil {
		return err
	}
	return s.commit(ctx, []modapi.RecordOperation{op})
}

// latestActiveManualRequest returns the newest non-terminal admission. The
// bounded descending scan is the coalescing point for concurrent clicks with
// different ids.
func (s *okrStore) latestActiveManualRequest(ctx context.Context, direction, tenure string) (*manualCollectionRequest, error) {
	prefix := okrManualPrefixFor(direction, tenure)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Limit:      20,
	})
	if err != nil {
		return nil, err
	}
	for i := range page.Records {
		request, err := okrDecode[manualCollectionRequest](&page.Records[i])
		if err != nil {
			return nil, err
		}
		if request.DirectionID != direction || request.TenureID != tenure {
			continue
		}
		if request.State == modapi.ManualStateAccepted || request.State == modapi.ManualStateExecution {
			copy := request
			return &copy, nil
		}
	}
	return nil, nil
}

// markManualExecution transitions accepted -> execution after the scheduler
// has passed every authority check and before the node RPC. A retry carrying
// the same stable run id is idempotent; any terminal state refuses execution.
func (s *okrStore) markManualExecution(ctx context.Context, direction, scopeTenure string, occurrence modapi.ScheduleOccurrence) error {
	requestID := string(occurrence.RequestID)
	request, err := s.loadManualRequest(ctx, direction, scopeTenure, requestID)
	if err != nil {
		return err
	}
	if request == nil {
		return modapi.ErrScheduleNotEligible
	}
	switch request.State {
	case modapi.ManualStateExecution:
		if request.RunID == string(occurrence.RunID) {
			return nil
		}
		return errOKRConflict
	case modapi.ManualStateAccepted:
	default:
		return modapi.ErrScheduleNotEligible
	}
	request.State = modapi.ManualStateExecution
	request.RunID = string(occurrence.RunID)
	request.UpdatedAt = s.now().UTC()
	for attempt := 0; attempt < 3; attempt++ {
		record, err := s.get(ctx, okrStateCollection, okrManualKey(direction, scopeTenure, requestID))
		if err != nil {
			return err
		}
		if record == nil {
			return modapi.ErrScheduleNotEligible
		}
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrManualKey(direction, scopeTenure, requestID), expected,
			okrManualSortKey(direction, scopeTenure, requestID, request.UpdatedAt), request)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				// Another writer advanced the same request; reload and decide.
				current, loadErr := s.loadManualRequest(ctx, direction, scopeTenure, requestID)
				if loadErr != nil {
					return loadErr
				}
				if current == nil {
					return modapi.ErrScheduleNotEligible
				}
				if current.State == modapi.ManualStateExecution && current.RunID == string(occurrence.RunID) {
					return nil
				}
				if current.State == modapi.ManualStateAccepted {
					continue
				}
				return modapi.ErrScheduleNotEligible
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}

// terminalizeManualRequest closes an admission only while it is still
// accepted or execution. A committed request is never downgraded.
func (s *okrStore) terminalizeManualRequest(ctx context.Context, direction, tenure, requestID, state, reason string) error {
	for attempt := 0; attempt < 3; attempt++ {
		request, err := s.loadManualRequest(ctx, direction, tenure, requestID)
		if err != nil || request == nil {
			return err
		}
		if request.State == modapi.ManualStateCommitted {
			return nil
		}
		if request.State == modapi.ManualStateFailed || request.State == modapi.ManualStateUnknown {
			return nil
		}
		request.State = state
		request.Reason = reason
		request.UpdatedAt = s.now().UTC()
		record, err := s.get(ctx, okrStateCollection, okrManualKey(direction, tenure, requestID))
		if err != nil {
			return err
		}
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrManualKey(direction, tenure, requestID), expected,
			okrManualSortKey(direction, tenure, requestID, request.UpdatedAt), request)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}

// boundAdmissionCommit names the admission record CAS revision and the
// finalized record appended to the ledger batch that commits the artifact
// receipt. Manual requests and merge events share this one atomic path.
type boundAdmissionCommit struct {
	key     string
	rev     modapi.RecordRevision
	sortKey []byte
	data    []byte
}

// commitManualAdmission encodes the terminal manual request for the ledger
// batch while retaining its CAS revision and ordering key.
func (s *okrStore) commitManualAdmission(request manualCollectionRequest, record *modapi.StorageRecord) (*boundAdmissionCommit, error) {
	committed := request
	committed.State = modapi.ManualStateCommitted
	committed.Reason = ""
	committed.UpdatedAt = s.now().UTC()
	data, err := okrEncode(committed)
	if err != nil {
		return nil, err
	}
	return &boundAdmissionCommit{
		key:     okrManualKey(request.DirectionID, request.TenureID, request.RequestID),
		rev:     revisionOf(record),
		sortKey: okrManualSortKey(request.DirectionID, request.TenureID, request.RequestID, committed.UpdatedAt),
		data:    data,
	}, nil
}

// DispatchArtifact validates the node-produced payload and commits it through
// the fenced ledger. For a manual occurrence the request reaches committed in
// the same atomic batch as the receipt and observations.
func (s *okrStore) DispatchArtifact(ctx context.Context, occurrence modapi.ScheduleOccurrence, payload json.RawMessage) error {
	if err := s.ready(); err != nil {
		return err
	}
	var in okrwire.ArtifactIngestRequest
	if err := json.Unmarshal(payload, &in); err != nil {
		return okrInvalidf("artifact payload is not valid JSON: %v", err)
	}
	record, err := s.get(ctx, okrStateCollection, occurrence.OwnerKey)
	if err != nil {
		return err
	}
	if record == nil {
		return modapi.ErrScheduleNotEligible
	}
	binding, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	if binding.Direction == "" || binding.Tenure != "" || occurrence.OwnerKey != directionCollectionKey(binding.Direction) {
		return modapi.ErrScheduleNotEligible
	}
	scopeTenure, err := s.resolveTenure(ctx, binding.Direction, "")
	if err != nil {
		return err
	}
	ticket, cycleView, err := s.admitCollectionWithCycle(ctx, binding.Direction, scopeTenure)
	if err != nil {
		return err
	}
	// The pre-run proof and approved manifest must still match at receipt time;
	// the ledger batch re-checks the binding, controls, pointer and cycle revisions.
	if err := s.verifyCollectionProof(ticket, cycleView); err != nil {
		return err
	}

	// Only the execution admission can be committed with its artifact. The
	// receipt's idempotent replay is handled inside ingest; a terminal
	// admission is never reopened to bypass this state guard.
	var admission *boundAdmissionCommit
	if occurrence.RequestID != "" {
		requestID := string(occurrence.RequestID)
		request, loadErr := s.loadManualRequest(ctx, binding.Direction, scopeTenure, requestID)
		if loadErr != nil {
			return loadErr
		}
		if request == nil || request.State != modapi.ManualStateExecution ||
			request.RunID != string(occurrence.RunID) {
			return modapi.ErrScheduleNotEligible
		}
		requestRecord, getErr := s.get(ctx, okrStateCollection, okrManualKey(binding.Direction, scopeTenure, requestID))
		if getErr != nil {
			return getErr
		}
		if requestRecord == nil {
			return modapi.ErrScheduleNotEligible
		}
		admission, err = s.commitManualAdmission(*request, requestRecord)
		if err != nil {
			return err
		}
	} else if occurrence.EventKey != "" {
		eventAdmission, loadErr := s.loadMergeEvent(ctx, binding.Direction, scopeTenure, occurrence.EventKey)
		if loadErr != nil {
			return loadErr
		}
		if eventAdmission != nil &&
			eventAdmission.State == modapi.ManualStateCommitted &&
			eventAdmission.RunID == string(occurrence.RunID) {
			if eventAdmission.CycleID != ticket.cycle {
				// The committed observation belongs to the original cycle; a
				// replay after rollover must not be ingested into the active one.
				return modapi.ErrScheduleNotEligible
			}
			// The receipt replay below is idempotent and writes no new evidence.
		} else {
			admission, err = s.commitMergeEvent(ctx, binding.Direction, scopeTenure, occurrence, ticket)
			if err != nil {
				return err
			}
		}
	}

	occurrenceID := string(occurrence.RunID)
	if occurrenceID == "" {
		occurrenceID = okrIDHash(string(payload))
	}
	if _, err := s.ingestBoundArtifactWithAdmission(ctx, ticket, occurrenceID, in, admission); err != nil {
		return err
	}
	return nil
}
