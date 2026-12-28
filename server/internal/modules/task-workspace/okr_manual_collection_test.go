package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// manualFixture arms the owned task through the same reconcile sweep as the
// production background job, then authorizes the fixed collector scope.
func manualFixture(t *testing.T) (*okrStore, *fakeSchedulePort, collectionBinding) {
	t.Helper()
	s, port, _, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(t.Context()); err != nil {
		t.Fatal(err)
	}
	key := directionCollectionKey(b.Direction)
	cur, err := port.Inspect(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.Enabled {
		t.Fatal("task not armed by reconcile")
	}
	view, err := s.authorizeCollection(t.Context(), b.Direction, testScopeTenure)
	if err != nil {
		t.Fatalf("authorize collection: %v", err)
	}
	if !view.ManualAllowed || view.State != okrwire.BindingLive {
		t.Fatalf("authorize view = %+v", view)
	}
	return s, port, b
}

func manualPayload(t *testing.T, s *okrStore) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(collectionBenchmark(s))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fenceCommitHook revokes authority only at the real fenced ledger batch,
// never at the execution-state write. No sleeps are involved.
type fenceCommitHook struct {
	modapi.RecordsPort
	once func()
}

func (r *fenceCommitHook) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if req.Ownership != nil && r.once != nil {
		fn := r.once
		r.once = nil
		fn()
	}
	return r.RecordsPort.Commit(ctx, req)
}

func TestManualRunCommitsReceiptAndRequestAtomically(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runPayload = manualPayload(t, s)

	result, err := s.runCollection(ctx, b.Direction, testScopeTenure, "request-1")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.State != modapi.ManualStateCommitted {
		t.Fatalf("state = %q reason=%q", result.State, result.Reason)
	}
	if result.LastMeasuredAt.IsZero() {
		t.Fatal("committed result has no ledger measurement time")
	}
	if !result.LastMeasuredAt.Equal(s.now().UTC()) {
		t.Fatalf("measured at %v, want %v", result.LastMeasuredAt, s.now().UTC())
	}
	if len(port.runCalls) != 1 || port.runCalls[0].requestID != "request-1" {
		t.Fatalf("core runs = %+v", port.runCalls)
	}

	request, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "request-1")
	if err != nil || request == nil {
		t.Fatalf("request record missing: %v", err)
	}
	if request.State != modapi.ManualStateCommitted || request.RunID == "" {
		t.Fatalf("request = %+v", request)
	}

	measured, err := s.latestBoundMeasuredAt(ctx, b.Direction, testScopeTenure)
	if err != nil || !measured.Equal(result.LastMeasuredAt) {
		t.Fatalf("ledger measured=%v err=%v", measured, err)
	}
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) == 0 {
		t.Fatalf("observations=%d err=%v", len(rows), err)
	}

	board, err := s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(b.Direction), TenureID: testScopeTenure,
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := board.CollectionBinding
	if binding == nil || binding.State != okrwire.BindingLive || !binding.ManualAllowed {
		t.Fatalf("board binding = %+v", binding)
	}
	if binding.ManualState != modapi.ManualStateCommitted || binding.ManualRequestID != "request-1" {
		t.Fatalf("board manual state = %+v", binding)
	}
	if !binding.LastMeasuredAt.Equal(result.LastMeasuredAt) {
		t.Fatalf("board measured %v != result %v", binding.LastMeasuredAt, result.LastMeasuredAt)
	}
}

func TestManualRunSameRequestReplaysWithoutSecondExecution(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runPayload = manualPayload(t, s)

	first, err := s.runCollection(ctx, b.Direction, testScopeTenure, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.State != modapi.ManualStateCommitted {
		t.Fatalf("first = %+v", first)
	}
	second, err := s.runCollection(ctx, b.Direction, testScopeTenure, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	if second.State != modapi.ManualStateCommitted || !second.LastMeasuredAt.Equal(first.LastMeasuredAt) {
		t.Fatalf("replay = %+v", second)
	}
	if len(port.runCalls) != 1 {
		t.Fatalf("core executed %d times for one request", len(port.runCalls))
	}
}

func TestManualRunCoalescesConcurrentDifferentIdentity(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runPayload = manualPayload(t, s)
	port.holdAfterDispatch = make(chan struct{})
	port.releaseArtifact = make(chan struct{})

	done := make(chan struct{})
	var first okrwire.CollectionRunResult
	var firstErr error
	go func() {
		defer close(done)
		first, firstErr = s.runCollection(context.Background(), b.Direction, testScopeTenure, "click-a")
	}()
	select {
	case <-port.holdAfterDispatch:
	case <-time.After(time.Minute):
		t.Fatal("first run never reached execution")
	}

	// A second click with a different id joins the in-flight admission and
	// must not start another core execution.
	second, err := s.runCollection(ctx, b.Direction, testScopeTenure, "click-b")
	if err != nil {
		t.Fatal(err)
	}
	if second.RequestID != "click-a" || second.State != modapi.ManualStateExecution {
		t.Fatalf("coalesced result = %+v", second)
	}
	if len(port.runCalls) != 1 {
		t.Fatalf("second click started core run %d", len(port.runCalls))
	}
	if req, loadErr := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "click-b"); loadErr != nil {
		t.Fatal(loadErr)
	} else if req != nil {
		t.Fatal("coalesced request id must not be persisted")
	}

	close(port.releaseArtifact)
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("first run did not finish")
	}
	if firstErr != nil || first.State != modapi.ManualStateCommitted {
		t.Fatalf("first run: %+v err=%v", first, firstErr)
	}
	if len(port.runCalls) != 1 {
		t.Fatalf("core runs = %d", len(port.runCalls))
	}
}

func TestManualRunBusyClosesAdmissionFailed(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.busy = true

	result, err := s.runCollection(ctx, b.Direction, testScopeTenure, "busy-1")
	if err != nil {
		t.Fatalf("busy must be a structured result, got %v", err)
	}
	if result.State != modapi.ManualStateFailed || result.Reason != okrManualBusyReason {
		t.Fatalf("result = %+v", result)
	}
	request, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "busy-1")
	if err != nil || request == nil || request.State != modapi.ManualStateFailed ||
		request.Reason != okrManualBusyReason {
		t.Fatalf("persisted request = %+v err=%v", request, err)
	}
}

func TestManualRunUnknownIsNeverRetriedUnderSameIdentity(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runErr = modapi.ErrScheduleUnavailable
	port.runUnknown = true

	result, err := s.runCollection(ctx, b.Direction, testScopeTenure, "unknown-1")
	if err != nil {
		t.Fatalf("unknown outcome must be structured: %v", err)
	}
	if result.State != modapi.ManualStateUnknown {
		t.Fatalf("result = %+v", result)
	}
	request, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "unknown-1")
	if err != nil || request == nil || request.State != modapi.ManualStateUnknown {
		t.Fatalf("request = %+v err=%v", request, err)
	}

	// Replaying the same identity returns the unknown state without another
	// node execution.
	runsAfterFirst := len(port.runCalls)
	replay, err := s.runCollection(ctx, b.Direction, testScopeTenure, "unknown-1")
	if err != nil {
		t.Fatal(err)
	}
	if replay.State != modapi.ManualStateUnknown || len(port.runCalls) != runsAfterFirst {
		t.Fatalf("replay = %+v runs=%d", replay, len(port.runCalls))
	}
}

func TestManualRunRejectsUnauthorizedCollector(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	key := directionCollectionKey(b.Direction)
	cur := port.tasks[key]
	cur.Collector.AllowManual = false
	port.tasks[key] = cur

	_, err := s.runCollection(ctx, b.Direction, testScopeTenure, "denied-1")
	if !errors.Is(err, errOKRForbidden) {
		t.Fatalf("manual run after scope change: %v", err)
	}
	if len(port.runCalls) != 0 {
		t.Fatal("unauthorized run reached the executor")
	}
	if req, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "denied-1"); err != nil {
		t.Fatal(err)
	} else if req != nil {
		t.Fatal("request persisted before authorization gate")
	}
}

func TestManualRunRejectsStaleAuthority(t *testing.T) {
	ctx := t.Context()
	for _, change := range []string{"grant", "disabled", "ended", "no_lead", "wrong_tenure"} {
		t.Run(change, func(t *testing.T) {
			s, port, lister, b := reconcileFixture(t, okrwire.CycleStatusActive)
			if err := s.reconcileCollections(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := s.authorizeCollection(ctx, b.Direction, testScopeTenure); err != nil {
				t.Fatal(err)
			}
			key := directionCollectionKey(b.Direction)
			requestedTenure := testScopeTenure
			switch change {
			case "grant":
				cur := port.tasks[key]
				cur.Approved = false
				port.tasks[key] = cur
			case "disabled":
				port.enabled[key] = false
			case "ended":
				ended := lister.dirs[0]
				ended.EndedAt = time.Unix(100, 0).UTC()
				lister.dirs[0] = ended
			case "no_lead":
				changed := lister.dirs[0]
				changed.TenureID = ""
				lister.dirs[0] = changed
			case "wrong_tenure":
				requestedTenure = "stale-other-term"
			}
			_, err := s.runCollection(ctx, b.Direction, requestedTenure, "stale-1")
			if !errors.Is(err, errOKRForbidden) {
				t.Fatalf("change %q accepted run: %v", change, err)
			}
			if len(port.runCalls) != 0 {
				t.Fatalf("change %q reached executor", change)
			}
		})
	}
}

func TestManualRunUnloadedSchedulePortFailsClosed(t *testing.T) {
	ctx := t.Context()
	s, _, b := manualFixture(t)
	s.owned = nil
	_, err := s.runCollection(ctx, b.Direction, testScopeTenure, "unloaded-1")
	if !errors.Is(err, modapi.ErrScheduleUnavailable) {
		t.Fatalf("unloaded port: %v", err)
	}
}

func TestManualRevocationAtLedgerCommitLeavesNoMeasurement(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runPayload = manualPayload(t, s)
	revoked := false
	s.records = &fenceCommitHook{RecordsPort: s.records, once: func() {
		revoked = true
		_, err := s.setControls(ctx, okrwire.ControlsPatch{
			DirectionID:          okrwire.DirectionID(b.Direction),
			TenureID:             testScopeTenure,
			CollectionAuthorized: okrBool(false),
		})
		if err != nil {
			t.Fatal(err)
		}
	}}

	result, runErr := s.runCollection(ctx, b.Direction, testScopeTenure, "revoke-1")
	if !revoked || runErr != nil {
		t.Fatalf("revoked=%t err=%v", revoked, runErr)
	}
	if result.State != modapi.ManualStateFailed || result.Reason != "not_eligible" {
		t.Fatalf("result = %+v", result)
	}
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) != 0 {
		t.Fatalf("revoked ledger wrote %d observations: %v", len(rows), err)
	}
	request, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, "revoke-1")
	if err != nil || request == nil {
		t.Fatalf("request missing after revoked commit: %v", err)
	}
	if request.State != modapi.ManualStateFailed || request.Reason != "not_eligible" {
		t.Fatalf("request = %+v", request)
	}
}

func TestManualLateArtifactAfterRevocationIsRejected(t *testing.T) {
	ctx := t.Context()
	s, port, b := manualFixture(t)
	port.runPayload = manualPayload(t, s)
	if _, err := s.runCollection(ctx, b.Direction, testScopeTenure, "late-1"); err != nil {
		t.Fatal(err)
	}
	before, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.setControls(ctx, okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(b.Direction),
		TenureID:             testScopeTenure,
		CollectionAuthorized: okrBool(false),
	}); err != nil {
		t.Fatal(err)
	}
	payload := manualPayload(t, s)
	occurrence := modapi.ScheduleOccurrence{
		OwnerKey:  directionCollectionKey(b.Direction),
		TaskID:    modapi.OwnedScheduleID(b.Task),
		RunID:     "run-late",
		RequestID: "late-1",
	}
	err = s.DispatchArtifact(ctx, occurrence, payload)
	if !errors.Is(err, modapi.ErrScheduleNotEligible) && !errors.Is(err, errOKRForbidden) {
		t.Fatalf("late artifact: %v", err)
	}
	after, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(after) != len(before) {
		t.Fatalf("late artifact wrote %d vs %d observations: %v", len(after), len(before), err)
	}
}

func TestManualBoardHidesExecutionUntilAuthorized(t *testing.T) {
	ctx := t.Context()
	s, _, _, b := reconcileFixture(t, okrwire.CycleStatusActive)
	if err := s.reconcileCollections(ctx); err != nil {
		t.Fatal(err)
	}
	board, err := s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(b.Direction), TenureID: testScopeTenure,
	})
	if err != nil {
		t.Fatal(err)
	}
	if board.CollectionBinding == nil || board.CollectionBinding.ManualAllowed {
		t.Fatalf("manual allowed without collector grant: %+v", board.CollectionBinding)
	}
	if board.CollectionBinding.ManualState != "" {
		t.Fatalf("manual state leaked: %+v", board.CollectionBinding)
	}

	if _, err := s.authorizeCollection(ctx, b.Direction, testScopeTenure); err != nil {
		t.Fatal(err)
	}
	board, err = s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(b.Direction), TenureID: testScopeTenure,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !board.CollectionBinding.ManualAllowed {
		t.Fatalf("manual not advertised after authorization: %+v", board.CollectionBinding)
	}
}

// evidenceBatchCommitFailure fails a ledger batch that contains source
// evidence. Because evidence is now part of the artifact batch, the failure
// rolls back the receipt, observations, rollups and terminal admission together.
type evidenceBatchCommitFailure struct {
	modapi.RecordsPort
	fail bool
}

func (f *evidenceBatchCommitFailure) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if f.fail {
		for _, op := range req.Ops {
			if strings.HasPrefix(string(op.Key), "se/") {
				return modapi.RecordCommitResult{}, modapi.ErrRecordBusy
			}
		}
	}
	return f.RecordsPort.Commit(ctx, req)
}

// TestManualEvidenceCommitsAtomicallyWithReceiptAndAdmission proves a storage
// failure cannot leave a committed run without its evidence. The failed batch
// changes nothing; retrying the same execution admission commits every record
// in one batch, and a terminal admission is not reopened for backfill.
func TestManualEvidenceCommitsAtomicallyWithReceiptAndAdmission(t *testing.T) {
	ctx := t.Context()
	s, _, b := manualFixture(t)
	stored := bindingFromStore(t, s, b)
	requestID := "req-atomic"
	runID := "run-" + requestID
	request := manualCollectionRequest{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		RequestID:   requestID,
		State:       modapi.ManualStateAccepted,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putManualRequest(ctx, request, 0); err != nil {
		t.Fatal(err)
	}
	occurrence := modapi.ScheduleOccurrence{
		OwnerKey:  directionCollectionKey(b.Direction),
		TaskID:    modapi.OwnedScheduleID(stored.Task),
		RunID:     modapi.ScheduleRunID(runID),
		RequestID: modapi.ManualRequestID(requestID),
	}
	if err := s.DispatchSchedule(ctx, occurrence); err != nil {
		t.Fatal(err)
	}

	rollupKey := okrRollupKey(b.Direction, testScopeTenure, "cycle", "primary")
	beforeRollup, err := s.get(ctx, okrRollupCollection, rollupKey)
	if err != nil || beforeRollup == nil {
		t.Fatalf("baseline rollup missing: %v", err)
	}

	failing := &evidenceBatchCommitFailure{RecordsPort: s.records, fail: true}
	s.records = failing
	payload := manualPayload(t, s)
	if err := s.DispatchArtifact(ctx, occurrence, payload); !errors.Is(err, errOKRUnavailable) {
		t.Fatalf("injected batch failure: %v", err)
	}

	current, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, requestID)
	if err != nil || current == nil || current.State != modapi.ManualStateExecution {
		t.Fatalf("admission should remain execution after batch rollback: %+v err=%v", current, err)
	}
	if rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle"); err != nil || len(rows) != 0 {
		t.Fatalf("rollback left observations: %d err=%v", len(rows), err)
	}
	if evidence := sourceEvidenceFor(t, s, b); len(evidence) != 0 {
		t.Fatalf("rollback left evidence: %d", len(evidence))
	}
	receipts, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc,
		[]byte("r/"), okrPrefixEnd([]byte("r/")))
	if err != nil || len(receipts) != 0 {
		t.Fatalf("rollback left receipts: %d err=%v", len(receipts), err)
	}
	rollup, err := s.get(ctx, okrRollupCollection, rollupKey)
	if err != nil || rollup == nil || rollup.Revision != beforeRollup.Revision ||
		!bytes.Equal(rollup.Data, beforeRollup.Data) {
		t.Fatalf("rollup changed after failed batch: before=%+v after=%+v err=%v", beforeRollup, rollup, err)
	}

	failing.fail = false
	if err := s.DispatchArtifact(ctx, occurrence, payload); err != nil {
		t.Fatalf("retry after rolled-back batch failed: %v", err)
	}
	current, err = s.loadManualRequest(ctx, b.Direction, testScopeTenure, requestID)
	if err != nil || current == nil || current.State != modapi.ManualStateCommitted || current.RunID != runID {
		t.Fatalf("admission not committed atomically: %+v err=%v", current, err)
	}
	if rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle"); err != nil || len(rows) != 1 {
		t.Fatalf("observations after retry: %d err=%v", len(rows), err)
	}
	if evidence := sourceEvidenceFor(t, s, b); len(evidence) != 1 {
		t.Fatalf("evidence after retry = %d, want 1", len(evidence))
	}

	// A committed manual admission is terminal; the receipt's own replay path
	// is used by admission-less scheduler delivery, not to bypass this guard.
	if err := s.DispatchArtifact(ctx, occurrence, payload); !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatalf("committed admission accepted again: %v", err)
	}
	if evidence := sourceEvidenceFor(t, s, b); len(evidence) != 1 {
		t.Fatalf("guard retry changed evidence: %d", len(evidence))
	}
}

type afterGetKeyHook struct {
	modapi.RecordsPort
	targetKey string
	onGet     func()
	once      func()
}

func (h *afterGetKeyHook) Get(ctx context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	res, err := h.RecordsPort.Get(ctx, query)
	if err == nil {
		for _, k := range query.Keys {
			if string(k) == h.targetKey {
				if h.onGet != nil {
					h.onGet()
				}
				if h.once != nil {
					fn := h.once
					h.once = nil
					fn()
				}
				break
			}
		}
	}
	return res, err
}

func TestManualRequestCASTOCTOUPreventsDowngradeAndResurrection(t *testing.T) {
	t.Run("terminalize cannot downgrade concurrently committed request", func(t *testing.T) {
		ctx := t.Context()
		s, _, b := manualFixture(t)
		reqID := "toctou-term-1"
		base := s.records
		req := manualCollectionRequest{
			DirectionID: b.Direction,
			TenureID:    testScopeTenure,
			RequestID:   reqID,
			State:       modapi.ManualStateExecution,
			RunID:       "run-1",
			UpdatedAt:   s.now().UTC(),
		}
		if err := s.putManualRequest(ctx, req, 0); err != nil {
			t.Fatal(err)
		}
		key := okrManualKey(b.Direction, testScopeTenure, reqID)
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			once: func() {
				// Simulate a concurrent DispatchArtifact committing the request between load and CAS.
				direct := *s
				direct.records = base
				rec, err := direct.get(ctx, okrStateCollection, key)
				if err != nil || rec == nil {
					t.Errorf("concurrent load: rec=%v err=%v", rec, err)
					return
				}
				committed := req
				committed.State = modapi.ManualStateCommitted
				committed.UpdatedAt = s.now().UTC().Add(time.Second)
				if err := direct.putManualRequest(ctx, committed, revisionOf(rec)); err != nil {
					t.Errorf("concurrent commit: %v", err)
				}
			},
		}

		if err := s.terminalizeManualRequest(ctx, b.Direction, testScopeTenure, reqID, modapi.ManualStateFailed, "execution_failed"); err != nil {
			t.Fatalf("terminalizeManualRequest: %v", err)
		}
		s.records = base
		got, err := s.loadManualRequest(ctx, b.Direction, testScopeTenure, reqID)
		if err != nil || got == nil {
			t.Fatalf("load after terminalize: got=%+v err=%v", got, err)
		}
		if got.State != modapi.ManualStateCommitted {
			t.Fatalf("committed manual request downgraded to %q (reason=%q)", got.State, got.Reason)
		}
	})

	t.Run("markManualExecution cannot resurrect concurrently failed request", func(t *testing.T) {
		ctx := t.Context()
		s, _, b := manualFixture(t)
		reqID := "toctou-exec-1"
		base := s.records
		req := manualCollectionRequest{
			DirectionID: b.Direction,
			TenureID:    testScopeTenure,
			RequestID:   reqID,
			State:       modapi.ManualStateAccepted,
			UpdatedAt:   s.now().UTC(),
		}
		if err := s.putManualRequest(ctx, req, 0); err != nil {
			t.Fatal(err)
		}
		key := okrManualKey(b.Direction, testScopeTenure, reqID)
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			once: func() {
				direct := *s
				direct.records = base
				if err := direct.terminalizeManualRequest(ctx, b.Direction, testScopeTenure, reqID, modapi.ManualStateFailed, "not_eligible"); err != nil {
					t.Errorf("concurrent terminalize: %v", err)
				}
			},
		}

		occ := modapi.ScheduleOccurrence{
			OwnerKey:  directionCollectionKey(b.Direction),
			RunID:     "run-exec-1",
			RequestID: modapi.ManualRequestID(reqID),
		}
		err := s.markManualExecution(ctx, b.Direction, testScopeTenure, occ)
		if !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("markManualExecution err = %v, want ErrScheduleNotEligible", err)
		}
		s.records = base
		got, loadErr := s.loadManualRequest(ctx, b.Direction, testScopeTenure, reqID)
		if loadErr != nil || got == nil {
			t.Fatalf("load after markManualExecution: got=%+v err=%v", got, loadErr)
		}
		if got.State != modapi.ManualStateFailed {
			t.Fatalf("terminal manual request resurrected to %q (run=%q)", got.State, got.RunID)
		}
	})

	t.Run("DispatchArtifact cannot commit concurrently failed manual request", func(t *testing.T) {
		ctx := t.Context()
		s, _, b := manualFixture(t)
		reqID := "toctou-dispatch-1"
		base := s.records
		req := manualCollectionRequest{
			DirectionID: b.Direction,
			TenureID:    testScopeTenure,
			RequestID:   reqID,
			State:       modapi.ManualStateExecution,
			RunID:       "run-dispatch-1",
			UpdatedAt:   s.now().UTC(),
		}
		if err := s.putManualRequest(ctx, req, 0); err != nil {
			t.Fatal(err)
		}
		key := okrManualKey(b.Direction, testScopeTenure, reqID)
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			once: func() {
				direct := *s
				direct.records = base
				if err := direct.terminalizeManualRequest(ctx, b.Direction, testScopeTenure, reqID, modapi.ManualStateFailed, "execution_failed"); err != nil {
					t.Errorf("concurrent terminalize: %v", err)
				}
			},
		}

		occ := modapi.ScheduleOccurrence{
			OwnerKey:  directionCollectionKey(b.Direction),
			RunID:     "run-dispatch-1",
			RequestID: modapi.ManualRequestID(reqID),
		}
		err := s.DispatchArtifact(ctx, occ, manualPayload(t, s))
		if !errors.Is(err, errOKRConflict) && !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("DispatchArtifact err = %v, want conflict or ErrScheduleNotEligible", err)
		}
		s.records = base
		got, loadErr := s.loadManualRequest(ctx, b.Direction, testScopeTenure, reqID)
		if loadErr != nil || got == nil {
			t.Fatalf("load after DispatchArtifact: got=%+v err=%v", got, loadErr)
		}
		if got.State != modapi.ManualStateFailed {
			t.Fatalf("failed manual request overwritten to %q by DispatchArtifact", got.State)
		}
		if rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle"); err != nil || len(rows) != 0 {
			t.Fatalf("conflicting DispatchArtifact wrote %d observations: %v", len(rows), err)
		}
	})
}
