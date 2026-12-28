package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestPollSubmissionResolvesPrunedOperation(t *testing.T) {
	t.Run("pruned operation verifies existing document", func(t *testing.T) {
		f, e := newFake(t)
		p := fixtureGlobalRetain("pruned-doc", "PRUNED-DOC-1", "shared_with_workers")
		p.OperationID, p.Async = "pruned-op", true
		submitted, err := e.retain(t.Context(), p)
		if err != nil || submitted.Status != "submitted" {
			t.Fatalf("submit: %+v %v", submitted, err)
		}
		bankID, err := e.bankID(p.partition)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		delete(f.banks[bankID].operations, submitted.ProviderOperation)
		f.mu.Unlock()

		completed, err := e.retain(t.Context(), p)
		mustComplete(t, completed, err)
		if !slices.Contains(completed.Verified, "document_readback") || completed.ProviderOperation != submitted.ProviderOperation {
			t.Fatalf("pruned completion: %+v", completed)
		}
		state := loadStateFor(t, e, p.partition)
		if !state.Documents[submitted.DocumentID].committed() || state.Receipts[p.OperationID].Result.Status != "complete" {
			t.Fatalf("ledger after pruned completion: %+v", state)
		}
	})

	t.Run("pruned operation without document fails and retries", func(t *testing.T) {
		f, e := newFake(t)
		p := fixtureGlobalRetain("pruned-missing", "PRUNED-MISSING-1", "shared_with_workers")
		p.OperationID, p.Async = "pruned-missing-op", true
		submitted, err := e.retain(t.Context(), p)
		if err != nil || submitted.Status != "submitted" {
			t.Fatalf("submit: %+v %v", submitted, err)
		}
		bankID, err := e.bankID(p.partition)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		delete(f.banks[bankID].operations, submitted.ProviderOperation)
		delete(f.banks[bankID].docs, submitted.DocumentID)
		maps.DeleteFunc(f.banks[bankID].units, func(_ string, m providerMemory) bool { return m.DocumentID == submitted.DocumentID })
		f.mu.Unlock()

		failed, err := e.retain(t.Context(), p)
		if err != nil || failed.Status != "failed" {
			t.Fatalf("pruned missing poll: %+v %v", failed, err)
		}
		state := loadStateFor(t, e, p.partition)
		if state.Receipts[p.OperationID].Result.Status != "failed" || state.Documents[submitted.DocumentID].committed() {
			t.Fatalf("ledger after failed pruned poll: %+v", state)
		}

		retried, err := e.retain(t.Context(), p)
		if err != nil || retried.Status != "submitted" || retried.ProviderOperation == submitted.ProviderOperation {
			t.Fatalf("retry after pruned failure: %+v %v", retried, err)
		}
		completed, err := e.retain(t.Context(), p)
		mustComplete(t, completed, err)
		if completed.ProviderOperation != retried.ProviderOperation || !slices.Contains(completed.Verified, "document_readback") {
			t.Fatalf("retried completion: %+v", completed)
		}
	})

	t.Run("transient readback failure keeps submitted", func(t *testing.T) {
		f, e := newFake(t)
		p := fixtureGlobalRetain("pruned-transient", "PRUNED-TRANSIENT-1", "shared_with_workers")
		p.OperationID, p.Async = "pruned-transient-op", true
		submitted, err := e.retain(t.Context(), p)
		if err != nil || submitted.Status != "submitted" {
			t.Fatalf("submit: %+v %v", submitted, err)
		}
		bankID, err := e.bankID(p.partition)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		delete(f.banks[bankID].operations, submitted.ProviderOperation)
		f.mu.Unlock()
		wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/documents/"+submitted.DocumentID) {
				return jsonHTTPResponse(req, http.StatusInternalServerError, []byte(`{}`)), true, nil
			}
			return nil, false, nil
		})
		pending, err := wrapped.retain(t.Context(), p)
		if err != nil || pending.Status != "submitted" {
			t.Fatalf("transient pruned poll: %+v %v", pending, err)
		}
		state := loadStateFor(t, wrapped, p.partition)
		if state.Receipts[p.OperationID].Result.Status != "submitted" || state.Documents[submitted.DocumentID].committed() {
			t.Fatalf("ledger after transient readback failure: %+v", state)
		}
		completed, err := e.retain(t.Context(), p)
		mustComplete(t, completed, err)
	})

	t.Run("operation endpoint 404 is treated as pruned", func(t *testing.T) {
		f, e := newFake(t)
		p := fixtureGlobalRetain("pruned-404", "PRUNED-404-1", "shared_with_workers")
		p.OperationID, p.Async = "pruned-404-op", true
		submitted, err := e.retain(t.Context(), p)
		if err != nil || submitted.Status != "submitted" {
			t.Fatalf("submit: %+v %v", submitted, err)
		}
		wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/operations/"+submitted.ProviderOperation) {
				return jsonHTTPResponse(req, http.StatusNotFound, []byte(`{}`)), true, nil
			}
			return nil, false, nil
		})
		completed, err := wrapped.retain(t.Context(), p)
		mustComplete(t, completed, err)
		if !slices.Contains(completed.Verified, "document_readback") {
			t.Fatalf("404 operation completion: %+v", completed)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, exists := f.banks[submitted.BankID].docs[submitted.DocumentID]; !exists {
			t.Fatal("provider document missing after 404 operation completion")
		}
	})
}
