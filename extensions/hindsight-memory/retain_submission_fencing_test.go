package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestConcurrentPurgeCannotAbandonInFlightRetainSubmission(t *testing.T) {
	for _, async := range []bool{true, false} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			f, e := newFake(t)
			rev1 := fixtureRetain("default", "fence-source", "atlas", "FENCE-REV1", 1)
			retainComplete(t, e, rev1)

			rev2 := fixtureRetain("default", "fence-source", "atlas", "FENCE-REV2", 2)
			rev2.OperationID = "fence-op-rev2"
			rev2.Async = async
			retainPendingFixture(t, f, e, rev2, "not_found")

			gate := newRequestGate(t)
			gated := gatedEngine(t, e, func(r *http.Request) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/memories")
			}, gate, false)
			type outcome struct {
				receipt receipt
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				r, err := gated.retain(t.Context(), rev2)
				done <- outcome{r, err}
			}()
			<-gate.entered

			purge := purgeRequest{
				partition:  rev2.partition,
				PurgeID:    "fence-purge",
				Source:     rev2.Source,
				Scope:      rev2.Scope,
				Visibility: rev2.Visibility,
			}
			if _, err := e.purge(t.Context(), purge); err != errBusy {
				gate.open()
				<-done
				t.Fatalf("purge during in-flight submission = %v, want busy", err)
			}
			gate.open()
			out := <-done
			if out.err != nil {
				t.Fatalf("retain retry failed: %+v %v", out.receipt, out.err)
			}
			wantStatus := "submitted"
			if !async {
				wantStatus = "complete"
			}
			if out.receipt.Status != wantStatus {
				t.Fatalf("retain retry receipt = %+v, want %q", out.receipt, wantStatus)
			}

			purged, err := e.purge(t.Context(), purge)
			mustComplete(t, purged, err)
			bankID, err := e.bankID(rev2.partition)
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			bank := f.banks[bankID]
			_, docExists := bank.docs[rev2.Source.documentID()]
			_, opExists := bank.operations[out.receipt.ProviderOperation]
			f.mu.Unlock()
			if docExists || opExists {
				t.Fatalf("provider data survived purge: document=%v operation=%v", docExists, opExists)
			}
			state := loadStateFor(t, e, rev2.partition)
			tombstone := state.Documents[rev2.Source.documentID()]
			if !tombstone.Purged || tombstone.committed() {
				t.Fatalf("ledger tombstone missing after purge: %+v", tombstone)
			}
			if async {
				replayed, err := e.retain(t.Context(), rev2)
				if err != nil || replayed.Status != "cancelled" {
					t.Fatalf("retain after purge = %+v %v, want cancelled", replayed, err)
				}
			} else if _, err := e.retain(t.Context(), rev2); err != errConflict {
				t.Fatalf("completed retain after purge = %v, want conflict", err)
			}
		})
	}
}
