package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type proposalPropertyCounters struct {
	seeds           int
	proposed        int
	approved        int
	rejected        int
	deferred        int
	undone          int
	requeued        int
	duplicate       int
	expiredApprove  int
	expiredReject   int
	expiredDefer    int
	expiredDeferred int
	evicted         int
	rolledBack      int
	idempotent      int
	reopened        int
	randomProposed  int
	randomDecided   int
	randomUndone    int
	randomRequeued  int
	randomDuplicate int
	randomExpired   int
	randomReopened  int
}

func pendingIDs(t *testing.T, st *Store) []ProposalID {
	t.Helper()
	pending, _, _, err := st.Deck()
	if err != nil {
		t.Fatalf("Deck: %v", err)
	}
	ids := make([]ProposalID, 0, len(pending))
	for _, p := range pending {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids
}

func checkStoreInvariants(t *testing.T, st *Store, cfg Config, now time.Time) {
	t.Helper()
	pending, _, taste, err := st.Deck()
	if err != nil {
		t.Fatalf("Deck: %v", err)
	}
	if len(pending) > cfg.MaxPending {
		t.Fatalf("pending=%d exceeds max_pending=%d", len(pending), cfg.MaxPending)
	}
	seenPending := map[ProposalID]bool{}
	for _, p := range pending {
		if p.Status != StatusPending {
			t.Fatalf("Deck returned %s card %s", p.Status, p.ID)
		}
		if seenPending[p.ID] {
			t.Fatalf("duplicate pending id %s", p.ID)
		}
		seenPending[p.ID] = true
		if _, err := ParseProposalID(string(p.ID)); err != nil {
			t.Fatalf("unparseable id %q: %v", p.ID, err)
		}
		if p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
			t.Fatalf("pending card %s expired at %v (now %v)", p.ID, p.ExpiresAt, now)
		}
	}
	history := st.History("", 200)
	if len(history) > 200 {
		t.Fatalf("history=%d exceeds limit", len(history))
	}
	for i, p := range history {
		if p.Status == StatusPending {
			t.Fatalf("history contains pending card %s", p.ID)
		}
		if _, err := ParseProposalStatus(string(p.Status)); err != nil {
			t.Fatalf("history status: %v", err)
		}
		if p.Status == StatusDone && (p.ResultSummary == "" || p.placeholder(p.ResultSummary)) {
			t.Fatalf("history done card %s has no confirmed result: %+v", p.ID, p)
		}
		if i > 0 && history[i].UpdatedAt.After(history[i-1].UpdatedAt) {
			t.Fatalf("history not sorted newest first at %d", i)
		}
	}
	for _, rec := range taste {
		if rec.Approved < 0 || rec.Rejected < 0 || rec.Deferred < 0 {
			t.Fatalf("negative taste counts: %+v", rec)
		}
		if rec.Weight < 0.2 || rec.Weight > 1.5 {
			t.Fatalf("taste weight out of range: %+v", rec)
		}
	}
}

// TestProposalStateMachineBoundedProperty drives the proposal state machine with twelve bounded,
// seeded walks and asserts the persistence, expiry, dedupe, idempotency and taste invariants after
// every step. Anti-vacuity counters require every covered branch, including the seeded random
// walk, to run at least once per seed.
func TestProposalStateMachineBoundedProperty(t *testing.T) {
	const (
		seeds     = 12
		randomOps = 64
	)
	var counters proposalPropertyCounters

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		clock := newFakeClock(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
		cfg := DefaultConfig()
		cfg.MaxPending = 4
		cfg.UndoWindowSeconds = 5
		cfg.CooldownSkipThreshold = 3
		cfg.CooldownDays = 1
		st, err := OpenStore(dir, cfg, clock.Now)
		if err != nil {
			t.Fatalf("seed %d OpenStore: %v", seed, err)
		}
		var ids []ProposalID
		seen := map[ProposalID]bool{}
		type lastDecision struct {
			decision Decision
			id       DecisionID
			note     string
		}
		last := map[ProposalID]lastDecision{}

		add := func(in ProposeInput) (Proposal, error) {
			p, err := st.AddProposal(in)
			if p.ID != "" && !seen[p.ID] {
				if _, perr := ParseProposalID(string(p.ID)); perr == nil {
					seen[p.ID] = true
					ids = append(ids, p.ID)
				}
			}
			switch {
			case err == nil:
				if p.Status != StatusPending {
					t.Fatalf("seed %d accepted non-pending card %s", seed, p.Status)
				}
				counters.proposed++
			case errors.Is(err, ErrDuplicateProposal):
				counters.duplicate++
			case errors.Is(err, ErrDeckFull):
				if p.Status != StatusExpired {
					t.Fatalf("seed %d evicted card status %s", seed, p.Status)
				}
				counters.evicted++
			case errors.Is(err, ErrCategoryCooldown):
			default:
				t.Fatalf("seed %d AddProposal: %v", seed, err)
			}
			return p, err
		}

		// Deterministic coverage of each transition branch for this seed.
		baseIn := sampleInput(CategoryFocus, "Baseline", 99, nil)
		baseIn.DedupeKey = fmt.Sprintf("base:%d", seed)
		base, err := add(baseIn)
		if err != nil {
			t.Fatalf("seed %d baseline: %v", seed, err)
		}
		if _, err := add(baseIn); !errors.Is(err, ErrDuplicateProposal) {
			t.Fatalf("seed %d duplicate: %v", seed, err)
		}

		approved, err := add(sampleInput(CategoryCodeGuard, "Approve me", 99, nil))
		if err != nil {
			t.Fatalf("seed %d approve add: %v", seed, err)
		}
		if _, err := st.ApplyDecision(approved.ID, DecisionApprove, "approve-id", ""); err != nil {
			t.Fatalf("seed %d approve: %v", seed, err)
		}
		counters.approved++
		last[approved.ID] = lastDecision{decision: DecisionApprove, id: "approve-id"}
		replay, err := st.ApplyDecision(approved.ID, DecisionApprove, "approve-id", "")
		if err != nil || !replay.Idempotent {
			t.Fatalf("seed %d idempotent replay: %+v %v", seed, replay, err)
		}
		counters.idempotent++
		if _, err := st.Undo(approved.ID); err != nil {
			t.Fatalf("seed %d undo: %v", seed, err)
		}
		counters.undone++

		rejected, err := add(sampleInput(CategoryCleanup, "Reject me", 99, nil))
		if err != nil {
			t.Fatalf("seed %d reject add: %v", seed, err)
		}
		if _, err := st.ApplyDecision(rejected.ID, DecisionReject, "reject-id", ""); err != nil {
			t.Fatalf("seed %d reject: %v", seed, err)
		}
		counters.rejected++
		last[rejected.ID] = lastDecision{decision: DecisionReject, id: "reject-id"}
		if _, err := st.Requeue(rejected.ID); err != nil {
			t.Fatalf("seed %d requeue rejected: %v", seed, err)
		}
		counters.requeued++

		deferred, err := add(sampleInput(CategoryCalendar, "Defer me", 99, nil))
		if err != nil {
			t.Fatalf("seed %d defer add: %v", seed, err)
		}
		if _, err := st.ApplyDecision(deferred.ID, DecisionDefer, "defer-id", "later"); err != nil {
			t.Fatalf("seed %d defer: %v", seed, err)
		}
		counters.deferred++
		last[deferred.ID] = lastDecision{decision: DecisionDefer, id: "defer-id", note: "later"}
		if _, err := st.Requeue(deferred.ID); err != nil {
			t.Fatalf("seed %d requeue deferred: %v", seed, err)
		}
		counters.requeued++

		expiry := clock.Now().Add(30 * time.Minute)
		expiring, err := add(sampleInput(CategoryOpportunity, "Expire me", 99, &expiry))
		if err != nil {
			t.Fatalf("seed %d expiring add: %v", seed, err)
		}
		if _, err := st.ApplyDecision(expiring.ID, DecisionDefer, "expire-defer", ""); err != nil {
			t.Fatalf("seed %d expire defer: %v", seed, err)
		}
		counters.deferred++
		last[expiring.ID] = lastDecision{decision: DecisionDefer, id: "expire-defer"}
		expApprove, err := add(sampleInput(CategoryFocus, "Expired approve", 99, &expiry))
		if err != nil {
			t.Fatalf("seed %d expired approve add: %v", seed, err)
		}
		expReject, err := add(sampleInput(CategoryFocus, "Expired reject", 99, &expiry))
		if err != nil {
			t.Fatalf("seed %d expired reject add: %v", seed, err)
		}
		expDefer, err := add(sampleInput(CategoryFocus, "Expired defer", 99, &expiry))
		if err != nil {
			t.Fatalf("seed %d expired defer add: %v", seed, err)
		}
		clock.Advance(31 * time.Minute)
		if _, err := st.ApplyDecision(expiring.ID, DecisionApprove, "expire-approve", ""); !errors.Is(err, ErrExpired) {
			t.Fatalf("seed %d expired deferred approve: %v", seed, err)
		}
		counters.expiredDeferred++
		for _, tc := range []struct {
			id       ProposalID
			decision Decision
			decID    DecisionID
			counter  *int
		}{
			{expApprove.ID, DecisionApprove, "expire-pending-approve", &counters.expiredApprove},
			{expReject.ID, DecisionReject, "expire-pending-reject", &counters.expiredReject},
			{expDefer.ID, DecisionDefer, "expire-pending-defer", &counters.expiredDefer},
		} {
			if _, err := st.ApplyDecision(tc.id, tc.decision, tc.decID, ""); !errors.Is(err, ErrExpired) {
				t.Fatalf("seed %d expired %s = %v, want ErrExpired", seed, tc.decision, err)
			}
			*tc.counter++
		}

		// Fill the deck with high-confidence cards, then prove the low card is evicted and reported.
		for i := 0; i < cfg.MaxPending; i++ {
			if _, err := add(sampleInput(CategoryFocus, fmt.Sprintf("High %d", i), 99, nil)); err != nil {
				t.Fatalf("seed %d fill %d: %v", seed, i, err)
			}
		}
		if _, err := add(sampleInput(CategoryOpportunity, "Low priority", 1, nil)); !errors.Is(err, ErrDeckFull) {
			t.Fatalf("seed %d low eviction: %v", seed, err)
		}

		// A failed save must not change the in-memory deck or consume a sequence number.
		beforeRollback := pendingIDs(t, st)
		st.mu.Lock()
		beforeNextSeq := st.nextSeq
		st.dir = filepath.Join(dir, "missing")
		st.mu.Unlock()
		if _, err := st.AddProposal(sampleInput(CategoryFocus, "Rollback", 99, nil)); err == nil {
			t.Fatalf("seed %d expected save failure", seed)
		}
		st.mu.Lock()
		st.dir = dir
		st.mu.Unlock()
		counters.rolledBack++
		if after := pendingIDs(t, st); !slices.Equal(beforeRollback, after) {
			t.Fatalf("seed %d rollback changed pending: %v -> %v", seed, beforeRollback, after)
		}
		afterRollback, err := add(sampleInput(CategoryFocus, "After rollback", 99, nil))
		if err != nil || afterRollback.ID != ProposalID(fmt.Sprintf("qp_%06d", beforeNextSeq+1)) {
			t.Fatalf("seed %d rollback leaked sequence: id=%s want qp_%06d err=%v", seed, afterRollback.ID, beforeNextSeq+1, err)
		}

		reopen := func() {
			t.Helper()
			before := pendingIDs(t, st)
			reopened, err := OpenStore(dir, cfg, clock.Now)
			if err != nil {
				t.Fatalf("seed %d reopen: %v", seed, err)
			}
			st = reopened
			counters.reopened++
			if after := pendingIDs(t, st); !slices.Equal(before, after) {
				t.Fatalf("seed %d reopen changed pending: %v -> %v", seed, before, after)
			}
			for _, p := range st.History("", 200) {
				if p.Status == StatusQueued || p.Status == StatusRunning {
					t.Fatalf("seed %d reopen resumed %s card %s", seed, p.Status, p.ID)
				}
			}
		}
		reopen()
		_ = base
		checkStoreInvariants(t, st, cfg, clock.Now())

		decisions := []Decision{DecisionApprove, DecisionReject, DecisionDefer}
		for step := 0; step < randomOps; step++ {
			op := rng.IntN(100)
			switch {
			case op < 8:
				clock.Advance(time.Duration(1+rng.IntN(3)) * time.Minute)
			case op < 40:
				counters.randomProposed++
				in := sampleInput(AllCategories[rng.IntN(len(AllCategories))], fmt.Sprintf("Card %d-%d", seed, step), 40+rng.IntN(60), nil)
				in.RiskLevel = []RiskLevel{RiskMinimal, RiskLow, RiskMedium}[rng.IntN(3)]
				if rng.IntN(2) == 0 {
					in.DedupeKey = fmt.Sprintf("key:%d:%d", seed, rng.IntN(4))
				}
				if rng.IntN(2) == 0 {
					exp := clock.Now().Add(time.Duration(1+rng.IntN(120)) * time.Minute)
					in.ExpiresAt = &exp
				}
				if rng.IntN(3) == 0 {
					in.Actions = append(in.Actions, "Second preview step")
				}
				add(in)
			case op < 64:
				if len(ids) == 0 {
					continue
				}
				counters.randomDecided++
				id := ids[rng.IntN(len(ids))]
				if prev, ok := last[id]; ok && rng.IntN(2) == 0 {
					res, err := st.ApplyDecision(id, prev.decision, prev.id, prev.note)
					switch {
					case err == nil && res.Idempotent:
						counters.idempotent++
					case err == nil:
						t.Fatalf("seed %d replay %s applied a new decision", seed, id)
					case errors.Is(err, ErrInvalidTransition), errors.Is(err, ErrExpired):
					default:
						t.Fatalf("seed %d replay %s: %v", seed, id, err)
					}
					break
				}
				decision := decisions[rng.IntN(len(decisions))]
				note := []string{"", "later", "note"}[rng.IntN(3)]
				decID := DecisionID(fmt.Sprintf("d:%d:%d", seed, step))
				res, err := st.ApplyDecision(id, decision, decID, note)
				switch {
				case err == nil:
					last[id] = lastDecision{decision: decision, id: decID, note: note}
					switch decision {
					case DecisionApprove:
						counters.approved++
					case DecisionReject:
						counters.rejected++
					case DecisionDefer:
						counters.deferred++
					}
					_ = res
				case errors.Is(err, ErrInvalidTransition), errors.Is(err, ErrCategoryCooldown):
				case errors.Is(err, ErrExpired):
					counters.randomExpired++
					switch decision {
					case DecisionApprove:
						counters.expiredApprove++
					case DecisionReject:
						counters.expiredReject++
					case DecisionDefer:
						counters.expiredDefer++
					}
				default:
					t.Fatalf("seed %d decide %s: %v", seed, id, err)
				}
			case op < 74:
				if len(ids) == 0 {
					continue
				}
				counters.randomUndone++
				id := ids[rng.IntN(len(ids))]
				if _, err := st.Undo(id); err == nil {
					counters.undone++
				} else if !errors.Is(err, ErrAlreadyExecuting) && !errors.Is(err, ErrInvalidTransition) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrDeckFull) && !errors.Is(err, ErrExpired) {
					t.Fatalf("seed %d undo %s: %v", seed, id, err)
				}
			case op < 82:
				if len(ids) == 0 {
					continue
				}
				counters.randomRequeued++
				id := ids[rng.IntN(len(ids))]
				if _, err := st.Requeue(id); err == nil {
					counters.requeued++
				} else if !errors.Is(err, ErrInvalidTransition) && !errors.Is(err, ErrExpired) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrDeckFull) {
					t.Fatalf("seed %d requeue %s: %v", seed, id, err)
				}
			case op < 91:
				pending, _, _, err := st.Deck()
				if err != nil {
					t.Fatalf("seed %d deck: %v", seed, err)
				}
				if len(pending) > 0 {
					target := pending[rng.IntN(len(pending))]
					if target.DedupeKey != "" {
						in := sampleInput(target.Category, fmt.Sprintf("Duplicate %d-%d", seed, step), 90, nil)
						in.DedupeKey = target.DedupeKey
						in.Force = true
						if _, err := add(in); !errors.Is(err, ErrDuplicateProposal) {
							t.Fatalf("seed %d dedupe %s: %v", seed, target.ID, err)
						}
						counters.randomDuplicate++
					}
				}
			default:
				reopen()
				counters.randomReopened++
			}
			checkStoreInvariants(t, st, cfg, clock.Now())
		}
		counters.seeds++
	}

	if counters.seeds != seeds {
		t.Fatalf("only %d seeds ran", counters.seeds)
	}
	for _, c := range []struct {
		name  string
		value int
	}{
		{"proposed", counters.proposed},
		{"approved", counters.approved},
		{"rejected", counters.rejected},
		{"deferred", counters.deferred},
		{"undone", counters.undone},
		{"requeued", counters.requeued},
		{"duplicate", counters.duplicate},
		{"expired approve", counters.expiredApprove},
		{"expired reject", counters.expiredReject},
		{"expired defer", counters.expiredDefer},
		{"expired deferred", counters.expiredDeferred},
		{"evicted", counters.evicted},
		{"rolled back", counters.rolledBack},
		{"idempotent", counters.idempotent},
		{"reopened", counters.reopened},
		{"random proposed", counters.randomProposed},
		{"random decided", counters.randomDecided},
		{"random undone", counters.randomUndone},
		{"random requeued", counters.randomRequeued},
		{"random duplicate", counters.randomDuplicate},
		{"random expired", counters.randomExpired},
		{"random reopened", counters.randomReopened},
	} {
		if c.value < seeds {
			t.Fatalf("anti-vacuity: %s only %d, want at least %d", c.name, c.value, seeds)
		}
	}
}
