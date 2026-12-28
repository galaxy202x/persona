package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type requestGate struct {
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newRequestGate(t *testing.T) *requestGate {
	t.Helper()
	g := &requestGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *requestGate) wait(ctx context.Context) error {
	g.enterOnce.Do(func() { close(g.entered) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *requestGate) open() {
	g.releaseOnce.Do(func() { close(g.release) })
}

func (g *requestGate) isOpen() bool {
	select {
	case <-g.release:
		return true
	default:
		return false
	}
}

type gateTransport struct {
	base    http.RoundTripper
	match   func(*http.Request) bool
	gate    *requestGate
	oneShot bool
	used    atomic.Bool
}

func (t *gateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.match == nil || t.match(req) {
		if !t.oneShot || t.used.CompareAndSwap(false, true) {
			if err := t.gate.wait(req.Context()); err != nil {
				return nil, err
			}
		}
	}
	return t.base.RoundTrip(req)
}

func gatedEngine(t *testing.T, e *engine, match func(*http.Request) bool, gate *requestGate, oneShot bool) *engine {
	t.Helper()
	base := e.client.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport := &gateTransport{base: base, match: match, gate: gate, oneShot: oneShot}
	copy := *e
	copy.client = newClient(t.Context(), copy.cfg, e.client.key, &http.Client{Transport: transport})
	return &copy
}

func jsonHTTPResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}
}

func TestAsyncSubmissionPollLifecycleAndFailedRetry(t *testing.T) {
	f, e := newFake(t)
	seed := fixtureGlobalRetain("seed", "SEED-COMMITTED-1", "shared_with_workers")
	retainComplete(t, e, seed)

	p := fixtureGlobalRetain("async-doc", "ASYNC-PENDING-1", "shared_with_workers")
	p.OperationID, p.Async = "async-op", true
	submitted, err := e.retain(t.Context(), p)
	if err != nil || submitted.Status != "submitted" || submitted.DocumentID == "" || submitted.ProviderOperation == "" || submitted.BankID == "" {
		t.Fatalf("async submit: %+v %v", submitted, err)
	}
	if len(submitted.Pending) != 1 || submitted.Pending[0] != "retain_operation" {
		t.Fatalf("submitted pending reason: %+v", submitted.Pending)
	}
	b, err := e.bankFor(p.partition)
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	doc := state.Documents[submitted.DocumentID]
	if !doc.Uncommitted || doc.committed() || !containsString(doc.Operations, submitted.ProviderOperation) {
		t.Fatalf("submitted document: %+v", doc)
	}
	if state.Intent != nil {
		t.Fatalf("submission left intent: %+v", state.Intent)
	}
	saved, ok := state.Receipts[p.OperationID]
	if !ok || saved.Result.Status != "submitted" || saved.Result.ProviderOperation != submitted.ProviderOperation || saved.Fingerprint == "" {
		t.Fatalf("submitted receipt: %+v", saved)
	}
	generation := state.Generation

	entries, err := e.answerEntries(t.Context(), entriesV2Params("", nil, "SEED"))
	if err != nil || len(entries.Entries) != 1 || entries.Entries[0].Text != "SEED-COMMITTED-1" {
		t.Fatalf("entries must exclude uncommitted doc: %+v %v", entries, err)
	}

	f.mu.Lock()
	f.banks[submitted.BankID].operations[submitted.ProviderOperation] = "pending"
	f.mu.Unlock()
	pending, err := e.retain(t.Context(), p)
	if err != nil || pending.Status != "submitted" {
		t.Fatalf("pending poll: %+v %v", pending, err)
	}
	state, err = b.loadState()
	if err != nil || state.Generation != generation || !state.Documents[submitted.DocumentID].Uncommitted || state.Receipts[p.OperationID].Result.Status != "submitted" {
		t.Fatalf("pending poll changed ledger: %+v %v", state, err)
	}

	f.mu.Lock()
	f.banks[submitted.BankID].operations[submitted.ProviderOperation] = "failed"
	f.mu.Unlock()
	failed, err := e.retain(t.Context(), p)
	if err != nil || failed.Status != "failed" {
		t.Fatalf("failed poll: %+v %v", failed, err)
	}
	state, err = b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Receipts[p.OperationID].Result.Status != "failed" || state.Generation != generation+1 {
		t.Fatalf("failed poll receipt: %+v generation %d", state.Receipts[p.OperationID], state.Generation)
	}
	if failedDoc := state.Documents[submitted.DocumentID]; failedDoc.committed() || !failedDoc.Uncommitted {
		t.Fatalf("failed poll must keep doc uncommitted: %+v", failedDoc)
	}

	f.mu.Lock()
	submissionsBefore := f.submissions
	f.mu.Unlock()
	retried, err := e.retain(t.Context(), p)
	if err != nil || retried.Status != "submitted" || retried.ProviderOperation == submitted.ProviderOperation {
		t.Fatalf("failed retry: %+v %v", retried, err)
	}
	f.mu.Lock()
	submissionsAfter := f.submissions
	f.mu.Unlock()
	if submissionsAfter != submissionsBefore+1 {
		t.Fatalf("failed retry submitted %d new operations", submissionsAfter-submissionsBefore)
	}
	state, err = b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(state.Documents[submitted.DocumentID].Operations, submitted.ProviderOperation) || !containsString(state.Documents[submitted.DocumentID].Operations, retried.ProviderOperation) {
		t.Fatalf("retry lost operation lineage: %+v", state.Documents[submitted.DocumentID].Operations)
	}

	completed, err := e.retain(t.Context(), p)
	mustComplete(t, completed, err)
	if !containsString(completed.Verified, "document_readback") || !containsString(completed.Verified, "operation_completed") {
		t.Fatalf("completed verification: %+v", completed.Verified)
	}
	state, err = b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	committed := state.Documents[submitted.DocumentID]
	if !committed.committed() || committed.Uncommitted {
		t.Fatalf("completed document: %+v", committed)
	}
	if state.Receipts[p.OperationID].Result.Status != "complete" {
		t.Fatalf("completed receipt: %+v", state.Receipts[p.OperationID])
	}
	entries, err = e.answerEntries(t.Context(), entriesV2Params("", nil, "SEED"))
	if err != nil || len(entries.Entries) != 2 {
		t.Fatalf("completed entries: %+v %v", entries, err)
	}

	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()
	replayed, err := e.retain(t.Context(), p)
	mustComplete(t, replayed, err)
	f.mu.Lock()
	callsAfter := len(f.calls)
	f.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatal("completed replay reached provider")
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestPollSubmissionGuardMatrix(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("poll-guard", "POLL-GUARD-1", "shared_with_workers")
	p.OperationID, p.Async = "poll-guard-op", true
	submitted, err := e.retain(t.Context(), p)
	if err != nil || submitted.Status != "submitted" {
		t.Fatalf("submit: %+v %v", submitted, err)
	}
	b, err := e.bankFor(p.partition)
	if err != nil {
		t.Fatal(err)
	}
	updateState := func(fn func(*bankState)) {
		t.Helper()
		if err := b.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer b.release()
		fn(&b.state)
		if err := b.save(); err != nil {
			t.Fatal(err)
		}
	}
	initial, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	originalDigest := initial.Documents[submitted.DocumentID].Digest
	reset := func() {
		updateState(func(s *bankState) {
			doc := s.Documents[submitted.DocumentID]
			doc.Purged = false
			doc.Digest = originalDigest
			s.Documents[submitted.DocumentID] = doc
			s.Rebuild = false
		})
		f.mu.Lock()
		f.operationHTTPError = 0
		f.banks[submitted.BankID].operations[submitted.ProviderOperation] = "completed"
		f.mu.Unlock()
	}

	t.Run("purged document cancelled without provider call", func(t *testing.T) {
		updateState(func(s *bankState) {
			doc := s.Documents[submitted.DocumentID]
			doc.Purged = true
			s.Documents[submitted.DocumentID] = doc
		})
		f.mu.Lock()
		before := len(f.calls)
		f.mu.Unlock()
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "cancelled" {
			t.Fatalf("purged poll: %+v %v", r, err)
		}
		f.mu.Lock()
		after := len(f.calls)
		f.mu.Unlock()
		if after != before {
			t.Fatal("purged poll reached provider")
		}
		reset()
	})
	t.Run("missing document conflicts", func(t *testing.T) {
		var saved documentRecord
		updateState(func(s *bankState) {
			saved = s.Documents[submitted.DocumentID]
			delete(s.Documents, submitted.DocumentID)
		})
		if _, err := e.retain(t.Context(), p); err != errConflict {
			t.Fatalf("missing document poll = %v", err)
		}
		updateState(func(s *bankState) { s.Documents[submitted.DocumentID] = saved })
	})
	t.Run("digest mismatch conflicts", func(t *testing.T) {
		updateState(func(s *bankState) {
			doc := s.Documents[submitted.DocumentID]
			doc.Digest = "other-digest"
			s.Documents[submitted.DocumentID] = doc
		})
		if _, err := e.retain(t.Context(), p); err != errConflict {
			t.Fatalf("digest mismatch poll = %v", err)
		}
		reset()
	})
	t.Run("rebuild conflicts", func(t *testing.T) {
		updateState(func(s *bankState) { s.Rebuild = true })
		if _, err := e.retain(t.Context(), p); err != errConflict {
			t.Fatalf("rebuild poll = %v", err)
		}
		reset()
	})
	t.Run("provider error keeps submitted", func(t *testing.T) {
		f.mu.Lock()
		f.operationHTTPError = http.StatusInternalServerError
		f.mu.Unlock()
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "submitted" {
			t.Fatalf("provider error poll: %+v %v", r, err)
		}
		f.mu.Lock()
		f.operationHTTPError = 0
		f.mu.Unlock()
		state, err := b.loadState()
		if err != nil || state.Receipts[p.OperationID].Result.Status != "submitted" {
			t.Fatalf("provider error changed receipt: %+v %v", state, err)
		}
	})
	t.Run("pending operation keeps submitted", func(t *testing.T) {
		f.mu.Lock()
		f.banks[submitted.BankID].operations[submitted.ProviderOperation] = "pending"
		f.mu.Unlock()
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "submitted" {
			t.Fatalf("pending poll: %+v %v", r, err)
		}
		reset()
	})
	t.Run("readback mismatch keeps submitted", func(t *testing.T) {
		f.mu.Lock()
		delete(f.banks[submitted.BankID].docs, submitted.DocumentID)
		f.mu.Unlock()
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "submitted" {
			t.Fatalf("readback failure poll: %+v %v", r, err)
		}
		state, err := b.loadState()
		if err != nil || state.Receipts[p.OperationID].Result.Status != "submitted" || !state.Documents[submitted.DocumentID].Uncommitted {
			t.Fatalf("readback failure changed ledger: %+v %v", state, err)
		}
		reset()
	})
}

func TestPollLateCompletionCannotResurrectPurgedDocument(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("late-doc", "LATE-RESURRECTION-1", "shared_with_workers")
	p.OperationID, p.Async = "late-op", true
	submitted, err := e.retain(t.Context(), p)
	if err != nil || submitted.Status != "submitted" {
		t.Fatalf("submit: %+v %v", submitted, err)
	}
	b, err := e.bankFor(p.partition)
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	doc := state.Documents[submitted.DocumentID]
	providerDoc, err := json.Marshal(providerDocument{
		ID:           submitted.DocumentID,
		BankID:       submitted.BankID,
		OriginalText: p.Content,
		ContentHash:  doc.ContentHash,
		Tags:         doc.tags(),
		Metadata:     doc.metadata(),
		UnitCount:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	gate := newRequestGate(t)
	var used atomic.Bool
	base := e.client.http.Transport
	transport := &latePollTransport{
		base:        base,
		gate:        gate,
		opID:        submitted.ProviderOperation,
		docID:       submitted.DocumentID,
		docJSON:     providerDoc,
		operationID: &used,
	}
	copy := *e
	copy.client = newClient(t.Context(), copy.cfg, e.client.key, &http.Client{Transport: transport})

	pollDone := make(chan error, 1)
	var pollReceipt receipt
	go func() {
		r, err := copy.retain(t.Context(), p)
		pollReceipt = r
		pollDone <- err
	}()
	<-gate.entered

	purge := purgeRequest{partition: p.partition, PurgeID: "late-purge", Source: p.Source, Scope: p.Scope, Visibility: p.Visibility}
	purged, err := e.purge(t.Context(), purge)
	mustComplete(t, purged, err)
	gate.open()
	pollErr := <-pollDone
	if pollErr != errBusy || pollReceipt.Status != "submitted" {
		t.Fatalf("late completion poll: %+v %v", pollReceipt, pollErr)
	}
	after, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	tombstone := after.Documents[submitted.DocumentID]
	if !tombstone.Purged || tombstone.ContentHash != "" || tombstone.Digest != "" {
		t.Fatalf("late completion resurrected document: %+v", tombstone)
	}
	if saved := after.Receipts[p.OperationID]; saved.Result.Status != "submitted" {
		t.Fatalf("late completion overwrote receipt: %+v", saved)
	}
	f.mu.Lock()
	_, stillThere := f.banks[submitted.BankID].docs[submitted.DocumentID]
	f.mu.Unlock()
	if stillThere {
		t.Fatal("provider document survived purge")
	}
	entries, err := e.answerEntries(t.Context(), entriesV2Params("", nil, "LATE-RESURRECTION"))
	if err != nil || len(entries.Entries) != 0 {
		t.Fatalf("purged document returned in entries: %+v %v", entries, err)
	}
	afterPurge, err := e.retain(t.Context(), p)
	if err != nil || afterPurge.Status != "cancelled" {
		t.Fatalf("post-purge retain: %+v %v", afterPurge, err)
	}
	finalState, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if finalDoc := finalState.Documents[submitted.DocumentID]; !finalDoc.Purged || finalDoc.committed() {
		t.Fatalf("post-purge retain resurrected document: %+v", finalDoc)
	}
}

type latePollTransport struct {
	base        http.RoundTripper
	gate        *requestGate
	opID        string
	docID       string
	docJSON     []byte
	operationID *atomic.Bool
}

func (t *latePollTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/operations/"+t.opID) {
		if t.operationID.CompareAndSwap(false, true) {
			if err := t.gate.wait(req.Context()); err != nil {
				return nil, err
			}
			body, err := json.Marshal(providerOperation{ID: t.opID, Status: "completed"})
			if err != nil {
				return nil, err
			}
			return jsonHTTPResponse(req, http.StatusOK, body), nil
		}
		return t.base.RoundTrip(req)
	}
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/documents/"+t.docID) && t.gate.isOpen() {
		return jsonHTTPResponse(req, http.StatusOK, t.docJSON), nil
	}
	return t.base.RoundTrip(req)
}

func TestSaveSubmissionGuardsAndPersistence(t *testing.T) {
	baseState := func() bankState {
		return bankState{
			Created: true,
			Documents: map[string]documentRecord{
				"doc-existing": {Source: sourceRef{ID: "existing", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "shared", Operations: []string{"op-old"}},
			},
			Models:   map[string]modelRecord{},
			Receipts: map[string]savedReceipt{},
		}
	}
	newIntent := func() *intent {
		doc := documentRecord{Source: sourceRef{ID: "submit-source", Revision: 3}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers", Digest: "fp-doc", Categories: []string{"work"}}
		return &intent{
			Kind: "retain", ID: "op-submit", Fingerprint: "fp-submit", Scope: doc.Scope, Visibility: doc.Visibility,
			DocumentID: doc.Source.documentID(), ProviderID: "provider-op", Document: &doc,
		}
	}
	prepare := func(t *testing.T, state bankState) *bank {
		t.Helper()
		b := newLedgerBank(t)
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		writeLedger(t, b.file, raw)
		return b
	}

	cloneIntent := func(t *testing.T, in *intent) *intent {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out intent
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	for _, tc := range []struct {
		name   string
		mutate func(*intent)
	}{
		{"missing intent", func(in *intent) { in.ID = "other" }},
		{"provider mismatch", func(in *intent) { in.ProviderID = "other-provider" }},
		{"missing document", func(in *intent) { in.Document = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newIntent()
			state := baseState()
			state.Intent = cloneIntent(t, in)
			tc.mutate(state.Intent)
			b := prepare(t, state)
			if _, err := b.saveSubmission(context.Background(), in); err != errBusy {
				t.Fatalf("guard = %v", err)
			}
		})
	}

	in := newIntent()
	state := baseState()
	state.Intent = cloneIntent(t, in)
	b := prepare(t, state)
	r, err := b.saveSubmission(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "submitted" || r.OperationID != in.ID || r.DocumentID != in.DocumentID || r.ProviderOperation != in.ProviderID || r.Revision != 3 || r.BankID != b.id || len(r.Pending) != 1 || r.Pending[0] != "retain_operation" {
		t.Fatalf("submitted receipt: %+v", r)
	}
	reloaded, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Intent != nil || reloaded.Generation != 1 {
		t.Fatalf("submission state: %+v", reloaded)
	}
	doc := reloaded.Documents[in.DocumentID]
	if !doc.Uncommitted || doc.Digest != "fp-doc" || !containsString(doc.Operations, in.ProviderID) {
		t.Fatalf("submitted document: %+v", doc)
	}
	saved := reloaded.Receipts[in.ID]
	if saved.Fingerprint != "fp-submit" || saved.Scope != in.Scope || saved.Visibility != in.Visibility || saved.Result.Status != "submitted" || saved.Result.ProviderOperation != in.ProviderID {
		t.Fatalf("saved receipt: %+v", saved)
	}
	if _, err := b.saveSubmission(context.Background(), in); err != errBusy {
		t.Fatalf("duplicate submission = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.saveSubmission(canceled, in); err == nil {
		t.Fatal("canceled submission succeeded")
	}

	locked := newLedgerBank(t)
	locked.file = b.file
	if err := locked.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.saveSubmission(context.Background(), in); err != errBusy {
		t.Fatalf("locked submission = %v", err)
	}
	locked.release()
}

func TestConcurrentReadersDuringGatedAsyncSubmit(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureRetain("default", "reader-seed", "atlas", "READER-SEED-1", 1))
	p := fixtureRetain("default", "reader-pending", "atlas", "READER-PENDING-1", 1)
	p.OperationID, p.Async = "reader-pending-op", true
	gate := newRequestGate(t)
	gated := gatedEngine(t, e, func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/memories")
	}, gate, false)

	submitDone := make(chan error, 1)
	var submitted receipt
	go func() {
		r, err := gated.retain(t.Context(), p)
		submitted = r
		submitDone <- err
	}()
	<-gate.entered

	entries, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "READER"))
	if err != nil || len(entries.Entries) != 1 || entries.Entries[0].Text != "READER-SEED-1" {
		t.Fatalf("entries while submit blocked: %+v %v", entries, err)
	}
	const readers = 6
	start := make(chan struct{})
	errs := make(chan error, readers)
	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			recall, err := e.recall(t.Context(), recallRequest{access: fixtureAccess("default", "atlas"), Query: "READER", Limit: 20})
			if err != nil {
				errs <- err
				return
			}
			if recall.Degraded != "" {
				errs <- errBusy
				return
			}
			for _, c := range recall.Candidates {
				if c.Text != "READER-SEED-1" {
					errs <- errConflict
					return
				}
			}
			if len(recall.Candidates) != 1 {
				errs <- errConflict
				return
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent reader: %v", err)
	}

	gate.open()
	if err := <-submitDone; err != nil || submitted.Status != "submitted" {
		t.Fatalf("gated submit: %+v %v", submitted, err)
	}
	entries, err = e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "READER"))
	if err != nil || len(entries.Entries) != 1 || entries.Entries[0].Text != "READER-SEED-1" {
		t.Fatalf("entries after submit before poll: %+v %v", entries, err)
	}
	f.mu.Lock()
	f.banks[submitted.BankID].operations[submitted.ProviderOperation] = "completed"
	f.mu.Unlock()
	completed, err := e.retain(t.Context(), p)
	mustComplete(t, completed, err)
	entries, err = e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "READER"))
	if err != nil || len(entries.Entries) != 2 {
		t.Fatalf("entries after completion: %+v %v", entries, err)
	}
}

func TestConcurrentPollCompletionSingleWinner(t *testing.T) {
	_, e := newFake(t)
	p := fixtureGlobalRetain("race-poll", "RACE-POLL-1", "shared_with_workers")
	p.OperationID, p.Async = "race-poll-op", true
	submitted, err := e.retain(t.Context(), p)
	if err != nil || submitted.Status != "submitted" {
		t.Fatalf("submit: %+v %v", submitted, err)
	}
	gate := newRequestGate(t)
	gated := gatedEngine(t, e, func(r *http.Request) bool {
		return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/operations/"+submitted.ProviderOperation)
	}, gate, false)
	results := make([]receipt, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = gated.retain(t.Context(), p)
		}(i)
	}
	close(start)
	<-gate.entered
	gate.open()
	wg.Wait()
	completed, busy := 0, 0
	for i := range results {
		switch {
		case errs[i] == nil && results[i].Status == "complete":
			completed++
		case errs[i] == errBusy:
			busy++
		default:
			t.Fatalf("poll result %d: %+v %v", i, results[i], errs[i])
		}
	}
	if completed != 1 || busy != 1 {
		t.Fatalf("concurrent polls: completed=%d busy=%d", completed, busy)
	}
	b, err := e.bankFor(p.partition)
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Receipts[p.OperationID].Result.Status != "complete" || !state.Documents[submitted.DocumentID].committed() {
		t.Fatalf("concurrent poll ledger: %+v", state)
	}
	if state.Generation != 2 {
		t.Fatalf("concurrent poll generation = %d, want 2", state.Generation)
	}
}
