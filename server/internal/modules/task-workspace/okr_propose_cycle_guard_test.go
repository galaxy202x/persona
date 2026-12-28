package taskworkspace

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

func TestProposeRejectsMissingOrArchivedSourceAndUnmatchedExpectedRevision(t *testing.T) {
	t.Run("expected_cycle_revision_without_source_cycle", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()

		req := guidanceProposal("dir-1", "tenure-1", "fp-expect-rev")
		req.ExpectedCycleRevision = 2
		if _, err := store.propose(ctx, req); guidanceProblemCode(t, err) != okrwire.ReasonCycleChanged {
			t.Fatalf("propose with ExpectedCycleRevision=2 and no source: err=%v, want %s", err, okrwire.ReasonCycleChanged)
		}

		// Failed optimistic guard must not burn the evidence fingerprint receipt.
		req.ExpectedCycleRevision = 0
		res := mustProposeGuidance(t, store, req)
		if res.Proposal.Revision != 1 {
			t.Fatalf("retry after rejected guard = %+v, want revision 1", res)
		}
	})

	t.Run("explicit_missing_source_cycle_id", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()

		req := guidanceProposal("dir-1", "tenure-1", "fp-missing-src")
		req.SourceCycleID = "cycle-does-not-exist"
		if _, err := store.propose(ctx, req); guidanceProblemCode(t, err) != okrwire.ReasonCycleChanged {
			t.Fatalf("propose with missing SourceCycleID: err=%v, want %s", err, okrwire.ReasonCycleChanged)
		}

		// Evidence fingerprint must remain unused after rejection.
		req.SourceCycleID = ""
		res := mustProposeGuidance(t, store, req)
		if res.Proposal.Revision != 1 {
			t.Fatalf("retry after missing SourceCycleID = %+v, want revision 1", res)
		}
	})

	t.Run("next_cycle_without_active_source_cycle", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()

		req := guidanceProposal("dir-1", "tenure-1", "fp-next-no-source")
		req.Kind = okrwire.ProposalNextCycle
		if _, err := store.propose(ctx, req); guidanceProblemCode(t, err) != okrwire.ReasonCycleChanged {
			t.Fatalf("next_cycle without source: err=%v, want %s", err, okrwire.ReasonCycleChanged)
		}
	})

	t.Run("archived_source_cycle_rejected_for_calibration_and_next_cycle", func(t *testing.T) {
		for _, kind := range []okrwire.ProposalKind{okrwire.ProposalCalibration, okrwire.ProposalNextCycle, okrwire.ProposalInitialDraft} {
			t.Run(string(kind), func(t *testing.T) {
				store, _, _ := newGuidanceStore(t)
				ctx := t.Context()
				okrAuthorize(t, store, "dir-1", "tenure-1")
				if _, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-old", okrwire.CycleStatusActive)); err != nil {
					t.Fatal(err)
				}
				if _, err := store.rollover(ctx, okrwire.RolloverRequest{
					DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-old", ExpectedRevision: 1,
					Action: okrwire.RolloverArchiveOnly,
				}); err != nil {
					t.Fatal(err)
				}

				req := guidanceProposal("dir-1", "tenure-1", "fp-archived-"+string(kind))
				req.Kind = kind
				req.SourceCycleID = "cycle-old"
				if _, err := store.propose(ctx, req); guidanceProblemCode(t, err) != okrwire.ReasonCycleChanged {
					t.Fatalf("propose %s against archived source: err=%v, want %s", kind, err, okrwire.ReasonCycleChanged)
				}
			})
		}
	})
}

func TestRapidProposeCycleSourceGuards(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()

		cycleState := rapid.SampledFrom([]string{"none", "active", "archived"}).Draw(rt, "cycle_state")
		var activeRev uint64
		if cycleState != "none" {
			okrAuthorize(t, store, "dir-1", "tenure-1")
			saved, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-1", okrwire.CycleStatusActive))
			if err != nil {
				rt.Fatalf("saveCycle: %v", err)
			}
			activeRev = saved.Revision
			if cycleState == "archived" {
				if _, err := store.rollover(ctx, okrwire.RolloverRequest{
					DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: saved.Revision,
					Action: okrwire.RolloverArchiveOnly,
				}); err != nil {
					rt.Fatalf("rollover archive: %v", err)
				}
			}
		}

		kind := rapid.SampledFrom([]okrwire.ProposalKind{
			okrwire.ProposalInitialDraft,
			okrwire.ProposalCalibration,
			okrwire.ProposalNextCycle,
		}).Draw(rt, "kind")
		srcChoice := rapid.SampledFrom([]string{"", "cycle-1", "cycle-missing"}).Draw(rt, "source_id")
		expChoice := rapid.SampledFrom([]uint64{0, 1, 99}).Draw(rt, "expected_cycle_rev")

		req := guidanceProposal("dir-1", "tenure-1", fmt.Sprintf("fp-%s-%s-%s-%d", cycleState, kind, srcChoice, expChoice))
		req.Kind = kind
		req.SourceCycleID = okrwire.CycleID(srcChoice)
		req.ExpectedCycleRevision = expChoice
		if kind == okrwire.ProposalCalibration {
			req.Cycle.ID = "cycle-1"
		}

		res, err := store.propose(ctx, req)

		// Compute expected resolved source status.
		var resolvedState string // "", "active", "archived", "missing"
		effectiveID := srcChoice
		if effectiveID == "" && (kind == okrwire.ProposalCalibration || kind == okrwire.ProposalNextCycle) {
			if cycleState == "active" {
				effectiveID = "cycle-1"
			}
		}
		switch {
		case effectiveID == "":
			resolvedState = ""
		case effectiveID == "cycle-1" && cycleState == "active":
			resolvedState = "active"
		case effectiveID == "cycle-1" && cycleState == "archived":
			resolvedState = "archived"
		default:
			resolvedState = "missing"
		}

		wantCycleChanged := false
		if srcChoice != "" && resolvedState != "active" {
			wantCycleChanged = true
		}
		if (kind == okrwire.ProposalCalibration || kind == okrwire.ProposalNextCycle) && resolvedState != "active" {
			wantCycleChanged = true
		}
		if expChoice != 0 && (resolvedState != "active" || expChoice != activeRev) {
			wantCycleChanged = true
		}

		if wantCycleChanged {
			if err == nil {
				rt.Fatalf("state=%s kind=%s src=%q exp=%d: expected ReasonCycleChanged, got ok result=%+v",
					cycleState, kind, srcChoice, expChoice, res)
			}
			if code := guidanceProblemCode(t, err); code != okrwire.ReasonCycleChanged {
				rt.Fatalf("state=%s kind=%s src=%q exp=%d: code=%s, want %s (err=%v)",
					cycleState, kind, srcChoice, expChoice, code, okrwire.ReasonCycleChanged, err)
			}
			// Must not persist proposal or evidence receipt on rejection.
			rec, _, gErr := store.guidanceRecord(ctx, "dir-1", "tenure-1")
			if gErr != nil || rec.Proposal != nil {
				rt.Fatalf("rejected proposal mutated guidance: rec=%+v err=%v", rec, gErr)
			}
		} else if err != nil {
			rt.Fatalf("state=%s kind=%s src=%q exp=%d: unexpected err=%v",
				cycleState, kind, srcChoice, expChoice, err)
		}
	})
}
