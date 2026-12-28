package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file use synthetic, neutral placeholders.

type smAntiVacuityCounts struct {
	retireSingle           int
	retireConflict         int
	reRetire               int
	independentReject      int
	independentEdit        int
	independentDeleteMerge int
	independentRestore     int
	undoFullSuccess        int
	undoPartialOrConflict  int
	repeatUndoIdempotent   int
	reloadVerified         int
	conflictReasons        map[string]int
}

func seedStateMachineApp(t *testing.T, seed int64) (*app, []string, []string) {
	t.Helper()
	a := newV06PR2App(t)
	ruleIDs := []string{"lr-sm-0", "lr-sm-1", "lr-sm-2", "lr-sm-3", "lr-sm-4", "lr-sm-5"}
	claimIDs := []string{"pt-sm-0", "pt-sm-1", "pt-sm-2", "pt-sm-3", "pt-sm-4", "pt-sm-5"}
	sharedSets := [][]string{
		{"ev-shared-1", "ev-uniq-0"},
		{"ev-shared-1", "ev-uniq-1"},
		{"ev-shared-1", "ev-shared-2", "ev-uniq-2"},
		{"ev-shared-2", "ev-uniq-3"},
		{"ev-shared-2", "ev-uniq-4"},
		{"ev-uniq-5"},
	}
	initStatuses := []ledger.RuleStatus{
		ledger.StatusActive,
		ledger.StatusActive,
		ledger.StatusProposed,
		ledger.StatusActive,
		ledger.StatusDemoted,
		ledger.StatusActive,
	}

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		for i, rid := range ruleIDs {
			ls.Rules[rid] = &ledger.LedgerRule{
				ID:             rid,
				Kind:           ledger.KindRule,
				Scope:          "global",
				Text:           fmt.Sprintf("Synthetic seed %d rule %d policy text", seed, i),
				CompactText:    fmt.Sprintf("Seed %d rule %d", seed, i),
				Status:         initStatuses[i],
				Origin:         ledger.OriginUserAuthored,
				ConfirmedBy:    "user",
				ConfirmedAt:    "2026-12-01",
				EvidenceIDs:    slices.Clone(sharedSets[i]),
				EvidenceCount:  len(sharedSets[i]),
				DistinctDays:   []string{"2026-12-01"},
				FirstSeen:      "2026-12-01",
				LastEvidenceAt: "2026-12-01",
			}
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	sec, ok := pt.Section(entry.PortraitDimGuardrails)
	if !ok {
		t.Fatal("guardrails section missing")
	}
	for i, cid := range claimIDs {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:              cid,
			Dimension:       entry.PortraitDimGuardrails,
			Text:            fmt.Sprintf("Synthetic seed %d rule %d policy text", seed, i),
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      portrait.SourceLedgerSynced,
			Confidence:      portrait.ConfidenceHigh,
			GuardrailExempt: true,
			LedgerRef:       ruleIDs[i],
			EvidenceIDs:     append([]string{ruleIDs[i]}, sharedSets[i]...),
			UpdatedAt:       "2026-12-01T08:00:00Z",
		})
	}
	if vsec, ok := pt.Section(entry.PortraitDimValuesBeliefs); ok {
		vsec.Claims = append(vsec.Claims, portrait.PortraitClaim{
			ID:          "pt-sm-6",
			Dimension:   entry.PortraitDimValuesBeliefs,
			Text:        fmt.Sprintf("Synthetic seed %d standalone self portrait claim", seed),
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  portrait.SourceSelfStatement,
			Confidence:  portrait.ConfidenceHigh,
			EvidenceIDs: []string{"ev-uniq-6"},
			UpdatedAt:   "2026-12-01T08:00:00Z",
		})
		claimIDs = append(claimIDs, "pt-sm-6")
	}
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatalf("save portrait: %v", err)
	}
	a.setPortrait(pt)
	return a, ruleIDs, claimIDs
}

type trackedOp struct {
	op          ledger.RetirementOperation
	undone      bool
	touchedRule map[string]bool
	touchedClm  map[string]bool
}

func ruleExistsIn(ls *ledger.State, id string) bool {
	return ls != nil && ls.Rules[id] != nil
}

func assertUndoInvariants(
	t *testing.T,
	stepLabel string,
	trOp trackedOp,
	lsBefore, lsAfter *ledger.State,
	ptBefore, ptAfter *portrait.Portrait,
	res ledger.UndoSummary,
	allRuleIDs, allClaimIDs []string,
) {
	t.Helper()
	restoredRuleSet := map[string]bool{}
	for _, id := range res.RestoredRules {
		if !trOp.touchedRule[id] {
			t.Fatalf("%s: undo(%s) restored rule %s not in op.Rules", stepLabel, trOp.op.ID, id)
		}
		restoredRuleSet[id] = true
	}
	restoredClaimSet := map[string]bool{}
	for _, id := range res.RestoredClaims {
		if !trOp.touchedClm[id] {
			t.Fatalf("%s: undo(%s) restored claim %s not in op.Claims", stepLabel, trOp.op.ID, id)
		}
		restoredClaimSet[id] = true
	}

	// Exact XOR partition: every rule in op.Rules must appear in EITHER RestoredRules OR rule Conflicts (never both, never neither).
	ruleConflictSet := map[string]bool{}
	claimConflictSet := map[string]bool{}
	for _, c := range res.Conflicts {
		switch c.Kind {
		case "rule":
			if !trOp.touchedRule[c.ID] {
				t.Fatalf("%s: undo(%s) reported rule conflict for %s not in op.Rules", stepLabel, trOp.op.ID, c.ID)
			}
			if restoredRuleSet[c.ID] {
				t.Fatalf("%s: undo(%s) reported rule %s as BOTH restored and conflicted", stepLabel, trOp.op.ID, c.ID)
			}
			ruleConflictSet[c.ID] = true
		case "claim":
			if !trOp.touchedClm[c.ID] {
				t.Fatalf("%s: undo(%s) reported claim conflict for %s not in op.Claims", stepLabel, trOp.op.ID, c.ID)
			}
			if restoredClaimSet[c.ID] {
				t.Fatalf("%s: undo(%s) reported claim %s as BOTH restored and conflicted", stepLabel, trOp.op.ID, c.ID)
			}
			claimConflictSet[c.ID] = true
		default:
			t.Fatalf("%s: undo(%s) unknown conflict kind %+v", stepLabel, trOp.op.ID, c)
		}
	}
	for _, rec := range trOp.op.Rules {
		if !restoredRuleSet[rec.RuleID] && !ruleConflictSet[rec.RuleID] {
			t.Fatalf("%s: undo(%s) silently dropped op.Rule %s (neither restored nor conflicted)", stepLabel, trOp.op.ID, rec.RuleID)
		}
	}
	for _, crec := range trOp.op.Claims {
		if !restoredClaimSet[crec.ClaimID] && !claimConflictSet[crec.ClaimID] {
			t.Fatalf("%s: undo(%s) silently dropped op.Claim %s (neither restored nor conflicted)", stepLabel, trOp.op.ID, crec.ClaimID)
		}
	}

	// Untouched rules must remain identical across undo, and untouched retired rules must keep tombstone protection.
	for _, rid := range allRuleIDs {
		if restoredRuleSet[rid] {
			continue
		}
		rb := lsBefore.Rules[rid]
		ra := lsAfter.Rules[rid]
		if (rb == nil) != (ra == nil) {
			t.Fatalf("%s: undo(%s) changed existence of non-restored rule %s", stepLabel, trOp.op.ID, rid)
		}
		if rb != nil && ledger.CaptureRuleSnapshot(rb).Revision != ledger.CaptureRuleSnapshot(ra).Revision {
			t.Fatalf("%s: undo(%s) mutated non-restored rule %s revision %d -> %d", stepLabel, trOp.op.ID, rid, rb.Revision, ra.Revision)
		}
		if rb != nil && (rb.Status != ra.Status || rb.Text != ra.Text || rb.MergedInto != ra.MergedInto || rb.UserEdited != ra.UserEdited) {
			t.Fatalf("%s: undo(%s) mutated non-restored rule %s: before=%+v after=%+v", stepLabel, trOp.op.ID, rid, rb, ra)
		}
		if rb != nil && rb.Status == ledger.StatusRetired && rb.MergedInto == "" && lsBefore.IsRuleTombstoned(rb) && !lsAfter.IsRuleTombstoned(ra) {
			t.Fatalf("%s: undo(%s) wiped tombstone of non-restored retired rule %s", stepLabel, trOp.op.ID, rid)
		}
	}

	// Untouched claims must remain identical across undo.
	for _, cid := range allClaimIDs {
		if restoredClaimSet[cid] {
			continue
		}
		cb, okB := ptBefore.FindClaim(cid)
		ca, okA := ptAfter.FindClaim(cid)
		if okB != okA {
			t.Fatalf("%s: undo(%s) changed existence of non-restored claim %s", stepLabel, trOp.op.ID, cid)
		}
		if okB && (cb.Status != ca.Status || cb.Shown() != ca.Shown() || cb.Revision != ca.Revision) {
			t.Fatalf("%s: undo(%s) mutated non-restored claim %s: before=%+v after=%+v", stepLabel, trOp.op.ID, cid, cb, ca)
		}
	}

	// Every restored rule must match op.Before (including counters & timestamps) and have monotonically increased Revision.
	for _, rec := range trOp.op.Rules {
		if !restoredRuleSet[rec.RuleID] {
			continue
		}
		r := lsAfter.Rules[rec.RuleID]
		if r == nil {
			t.Fatalf("%s: restored rule %s missing after undo", stepLabel, rec.RuleID)
		}
		if r.Status != rec.Before.Status || r.Text != rec.Before.Text || r.CompactText != rec.Before.CompactText ||
			r.UserEdited != rec.Before.UserEdited || r.MergedInto != rec.Before.MergedInto ||
			r.SupersedesRuleID != rec.Before.SupersedesRuleID || r.ConfirmedBy != rec.Before.ConfirmedBy ||
			r.ConfirmedAt != rec.Before.ConfirmedAt || r.HardReason != rec.Before.HardReason ||
			r.CounterCount != rec.Before.CounterCount || !slices.Equal(r.CounterIDs, rec.Before.CounterIDs) ||
			!slices.Equal(r.CounterDays, rec.Before.CounterDays) || !slices.Equal(r.CounterEvents, rec.Before.CounterEvents) {
			t.Fatalf("%s: restored rule %s mismatch: got=%+v wantBefore=%+v", stepLabel, rec.RuleID, r, rec.Before)
		}
		if r.Revision <= rec.After.Revision {
			t.Fatalf("%s: restored rule %s revision did not advance monotonically: got=%d afterOp=%d", stepLabel, rec.RuleID, r.Revision, rec.After.Revision)
		}
		if r.Status != ledger.StatusRetired && lsAfter.IsRuleTombstoned(r) {
			t.Fatalf("%s: restored live rule %s is still tombstoned: %+v", stepLabel, rec.RuleID, lsAfter.RejectedLineages)
		}
	}

	// Every restored claim must match op.Before (full snapshot) and advance Revision.
	for _, crec := range trOp.op.Claims {
		if !restoredClaimSet[crec.ClaimID] {
			continue
		}
		cl, ok := ptAfter.FindClaim(crec.ClaimID)
		if !ok {
			t.Fatalf("%s: restored claim %s missing after undo", stepLabel, crec.ClaimID)
		}
		var editText, editAt string
		if cl.UserEdit != nil {
			editText = cl.UserEdit.Text
			editAt = cl.UserEdit.At
		}
		if cl.Status != crec.Before.Status || cl.Text != crec.Before.Text ||
			editText != crec.Before.UserEditText || editAt != crec.Before.UserEditAt ||
			cl.SourceKind != crec.Before.SourceKind || cl.Confidence != crec.Before.Confidence ||
			cl.UpdatedAt != crec.Before.UpdatedAt || cl.Revision <= crec.After.Revision {
			t.Fatalf("%s: restored claim %s mismatch: got=%+v wantBefore=%+v", stepLabel, crec.ClaimID, cl, crec.Before)
		}
	}

	// Any rule that was modified after op MUST NOT appear in RestoredRules.
	for _, rec := range trOp.op.Rules {
		rb := lsBefore.Rules[rec.RuleID]
		diverged := rb == nil ||
			rb.Revision != rec.After.Revision ||
			rb.Status != rec.After.Status ||
			rb.Text != rec.After.Text ||
			rb.CompactText != rec.After.CompactText ||
			rb.MergedInto != rec.After.MergedInto ||
			rb.UserEdited != rec.After.UserEdited ||
			rb.SupersedesRuleID != rec.After.SupersedesRuleID ||
			rb.ConfirmedBy != rec.After.ConfirmedBy ||
			rb.HardReason != rec.After.HardReason ||
			rb.CounterCount != rec.After.CounterCount ||
			!slices.Equal(rb.CounterIDs, rec.After.CounterIDs)
		if diverged && restoredRuleSet[rec.RuleID] {
			t.Fatalf("%s: undo(%s) overwrote diverged rule %s! beforeUndo=%+v opAfter=%+v", stepLabel, trOp.op.ID, rec.RuleID, rb, rec.After)
		}
	}

	// Symmetric divergence guard for portrait claims: any claim modified/deleted after op MUST NOT appear in RestoredClaims.
	for _, crec := range trOp.op.Claims {
		cb, ok := ptBefore.FindClaim(crec.ClaimID)
		var editText, editAt string
		if ok && cb.UserEdit != nil {
			editText = cb.UserEdit.Text
			editAt = cb.UserEdit.At
		}
		diverged := !ok ||
			cb.Revision != crec.After.Revision ||
			cb.Status != crec.After.Status ||
			cb.Text != crec.After.Text ||
			editText != crec.After.UserEditText ||
			editAt != crec.After.UserEditAt ||
			cb.UpdatedAt != crec.After.UpdatedAt
		if diverged && restoredClaimSet[crec.ClaimID] {
			t.Fatalf("%s: undo(%s) overwrote diverged claim %s! beforeUndo=(%v %+v) opAfter=%+v", stepLabel, trOp.op.ID, crec.ClaimID, ok, cb, crec.After)
		}
	}

	// History cap invariant.
	if len(lsAfter.RetirementOps) > ledger.MaxRetirementOps {
		t.Fatalf("%s: RetirementOps exceeded cap: %d > %d", stepLabel, len(lsAfter.RetirementOps), ledger.MaxRetirementOps)
	}
}

func TestRetirementOperationUndoBoundedStateMachine(t *testing.T) {
	seeds := []int64{
		101, 202, 303, 404, 505, 606, 707, 808,
		909, 1010, 1111, 1212, 1313, 1414, 1515, 1616,
	}
	counts := smAntiVacuityCounts{conflictReasons: map[string]int{}}
	ctx := context.Background()

	for _, seed := range seeds {
		seed := seed
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			a, ruleIDs, claimIDs := seedStateMachineApp(t, seed)
			var ops []trackedOp
			isolatedHardOps := map[string]bool{}

			recordOp := func(op ledger.RetirementOperation) {
				trOp := trackedOp{
					op:          op,
					touchedRule: map[string]bool{},
					touchedClm:  map[string]bool{},
				}
				for _, r := range op.Rules {
					trOp.touchedRule[r.RuleID] = true
				}
				for _, c := range op.Claims {
					trOp.touchedClm[c.ClaimID] = true
				}
				ops = append(ops, trOp)
			}

			liveRules := func() []string {
				ls := a.ledgerSnapshot()
				var out []string
				for _, id := range ruleIDs {
					if r := ls.Rules[id]; r != nil && r.MergedInto == "" && r.Status != ledger.StatusRetired {
						out = append(out, id)
					}
				}
				return out
			}
			retiredRules := func() []string {
				ls := a.ledgerSnapshot()
				var out []string
				for _, id := range ruleIDs {
					if r := ls.Rules[id]; r != nil && r.MergedInto == "" && r.Status == ledger.StatusRetired {
						out = append(out, id)
					}
				}
				return out
			}
			existingRules := func() []string {
				ls := a.ledgerSnapshot()
				var out []string
				for _, id := range ruleIDs {
					if r := ls.Rules[id]; r != nil && r.MergedInto == "" {
						out = append(out, id)
					}
				}
				return out
			}

			const stepsPerSeed = 80
			for step := 0; step < stepsPerSeed; step++ {
				stepLabel := fmt.Sprintf("seed=%d step=%d", seed, step)
				action := rng.Intn(100)

				switch {
				case action < 14:
					// 1. Single-rule retirement (prefer live rules so we exercise fresh retirements).
					cands := liveRules()
					if len(cands) == 0 {
						cands = existingRules()
					}
					if len(cands) == 0 {
						continue
					}
					target := cands[rng.Intn(len(cands))]
					wasRetired := a.ledgerSnapshot().Rules[target].Status == ledger.StatusRetired
					op, err := a.retireLedgerRuleOp(target, trOf("en", "en"))
					if err != nil {
						t.Fatalf("%s: retireLedgerRuleOp(%s): %v", stepLabel, target, err)
					}
					recordOp(op)
					if wasRetired {
						counts.reRetire++
					} else {
						counts.retireSingle++
					}

				case action < 28:
					// 2. Multi-rule conflict retirement with winner + 1..3 losers.
					cands := liveRules()
					if len(cands) < 2 {
						continue
					}
					rng.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
					winner := cands[0]
					nLosers := 1 + rng.Intn(min(3, len(cands)-1))
					losers := cands[1 : 1+nLosers]
					op, err := a.retireConflictRulesOp(winner, losers, "conflict_retire", fmt.Sprintf("seed_%d_step_%d", seed, step))
					if errors.Is(err, ledger.ErrNoRetirementTargets) {
						// Verify every skipped loser was indeed confirmed-hard isolated.
						lsNow := a.ledgerSnapshot()
						for _, lid := range losers {
							if r := lsNow.Rules[lid]; r != nil && !ledger.IsConfirmedHardRule(r) {
								t.Fatalf("%s: retireConflictRulesOp skipped non-hard loser %s: %+v", stepLabel, lid, r)
							}
						}
						continue
					}
					if err != nil {
						t.Fatalf("%s: retireConflictRulesOp(%s, %v): %v", stepLabel, winner, losers, err)
					}
					recordOp(op)
					counts.retireConflict++

				case action < 36:
					// 3. Explicit second / re-retirement of an already retired rule.
					cands := retiredRules()
					if len(cands) == 0 {
						continue
					}
					target := cands[rng.Intn(len(cands))]
					op, err := a.retireLedgerRuleOp(target, trOf("en", "en"))
					if err != nil {
						t.Fatalf("%s: re-retire(%s): %v", stepLabel, target, err)
					}
					recordOp(op)
					counts.reRetire++

				case action < 50:
					// 4. Independent rejection: portrait:reject (live or already-rejected claim) or direct external tombstone.
					if rng.Intn(3) == 0 {
						pt := a.portraitLoadedSnapshot()
						var liveClaims, rejectedClaims []string
						for _, cid := range claimIDs {
							if cl, ok := pt.FindClaim(cid); ok {
								if cl.Status == entry.PortraitStatusRejected {
									rejectedClaims = append(rejectedClaims, cid)
								} else {
									liveClaims = append(liveClaims, cid)
								}
							}
						}
						var cands []string
						if len(rejectedClaims) > 0 && rng.Intn(3) == 0 {
							cands = rejectedClaims
						} else if len(liveClaims) > 0 {
							cands = liveClaims
						} else {
							cands = rejectedClaims
						}
						if len(cands) == 0 {
							continue
						}
						cid := cands[rng.Intn(len(cands))]
						op, isolatedHard, err := a.rejectPortraitClaimOp(cid, trOf("en", "en"))
						if err != nil {
							t.Fatalf("%s: rejectPortraitClaimOp(%s): %v", stepLabel, cid, err)
						}
						if isolatedHard {
							isolatedHardOps[op.ID] = true
						}
						recordOp(op)
						counts.independentReject++
					} else {
						// Prefer a retired rule with an active unmodified op so external-tombstone conflict detection is exercised.
						lsNow := a.ledgerSnapshot()
						var cands []string
						for _, trOp := range ops {
							if trOp.undone {
								continue
							}
							for _, rec := range trOp.op.Rules {
								if rec.Before.Status != ledger.StatusRetired && rec.After.Status == ledger.StatusRetired {
									if r := lsNow.Rules[rec.RuleID]; r != nil && r.Status == ledger.StatusRetired && r.Revision == rec.After.Revision {
										cands = append(cands, rec.RuleID)
									}
								}
							}
						}
						if len(cands) == 0 {
							cands = retiredRules()
						}
						if len(cands) == 0 {
							continue
						}
						rid := cands[rng.Intn(len(cands))]
						if err := a.led.Update(func(ls *ledger.State) (bool, error) {
							ls.AddLineageTombstone(entry.LineageTombstone{
								LedgerRef: rid,
								MarkedBy:  "hub_mark_wrong",
								MarkedAt:  fmt.Sprintf("2026-12-%02d", 10+(step%15)),
								Reason:    "external_reject",
							})
							return true, nil
						}); err != nil {
							t.Fatalf("%s: external tombstone: %v", stepLabel, err)
						}
						counts.independentReject++
					}

				case action < 62:
					// 5. Independent edit on a rule (live or retired) or portrait claim.
					if rng.Intn(3) != 0 {
						cands := existingRules()
						if len(cands) == 0 {
							continue
						}
						rid := cands[rng.Intn(len(cands))]
						newText := fmt.Sprintf("Edited seed %d step %d text for %s", seed, step, rid)
						_, handled, err := a.v4Action(ctx, &page{}, "ledger:edit:"+rid, map[string]string{"text": newText}, trOf("en", "en"))
						if !handled || err != nil {
							t.Fatalf("%s: ledger:edit(%s): handled=%v err=%v", stepLabel, rid, handled, err)
						}
						counts.independentEdit++
					} else {
						pt := a.portraitLoadedSnapshot()
						var existingClaims []string
						for _, cid := range claimIDs {
							if _, ok := pt.FindClaim(cid); ok {
								existingClaims = append(existingClaims, cid)
							}
						}
						if len(existingClaims) == 0 {
							continue
						}
						cid := existingClaims[rng.Intn(len(existingClaims))]
						newText := fmt.Sprintf("Edited claim seed %d step %d for %s", seed, step, cid)
						_, handled, err := a.v4Action(ctx, &page{}, "portrait:edit:"+cid, map[string]string{"text": newText}, trOf("en", "en"))
						if !handled || err != nil {
							t.Fatalf("%s: portrait:edit(%s): handled=%v err=%v", stepLabel, cid, handled, err)
						}
						counts.independentEdit++
					}

				case action < 70:
					// 6. Independent restore/confirm/promote on a retired rule.
					cands := retiredRules()
					if len(cands) == 0 {
						continue
					}
					rid := cands[rng.Intn(len(cands))]
					verb := "ledger:confirm:"
					if rng.Intn(2) == 0 {
						verb = "ledger:promote:"
					}
					_, handled, err := a.v4Action(ctx, &page{}, verb+rid, nil, trOf("en", "en"))
					if !handled || err != nil {
						t.Fatalf("%s: %s%s: handled=%v err=%v", stepLabel, verb, rid, handled, err)
					}
					counts.independentRestore++

				case action < 77:
					// 7. Independent deletion (rule or portrait claim) or rule merge.
					// Keep at least 3 existing rules alive so each seed stays rich across all steps.
					cands := existingRules()
					if len(cands) <= 3 {
						continue
					}
					target := cands[rng.Intn(len(cands))]
					switch rng.Intn(3) {
					case 0:
						if err := a.led.Update(func(ls *ledger.State) (bool, error) {
							delete(ls.Rules, target)
							return true, nil
						}); err != nil {
							t.Fatalf("%s: delete rule %s: %v", stepLabel, target, err)
						}
						counts.independentDeleteMerge++
					case 1:
						// Merge a non-hard, non-edited rule into another live rule.
						other := ""
						for _, id := range cands {
							if id != target && a.ledgerSnapshot().Rules[id].Status != ledger.StatusRetired {
								other = id
								break
							}
						}
						if other == "" {
							continue
						}
						merged := false
						if err := a.led.Update(func(ls *ledger.State) (bool, error) {
							r := ls.Rules[target]
							if r == nil || r.Status == ledger.StatusHard || r.UserEdited {
								return false, nil
							}
							r.Status = ledger.StatusRetired
							r.MergedInto = other
							r.Revision++
							merged = true
							return true, nil
						}); err != nil {
							t.Fatalf("%s: merge rule %s: %v", stepLabel, target, err)
						}
						if merged {
							counts.independentDeleteMerge++
						}
					default:
						// Delete a portrait claim directly (keeping at least 3 claims alive).
						ptCur := a.portraitLoadedSnapshot()
						var existingClaims []string
						for _, cid := range claimIDs {
							if _, ok := ptCur.FindClaim(cid); ok {
								existingClaims = append(existingClaims, cid)
							}
						}
						if len(existingClaims) <= 3 {
							continue
						}
						delCID := existingClaims[rng.Intn(len(existingClaims))]
						if err := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
							deleted := false
							for i := range pt.Sections {
								beforeLen := len(pt.Sections[i].Claims)
								pt.Sections[i].Claims = slices.DeleteFunc(pt.Sections[i].Claims, func(cl portrait.PortraitClaim) bool {
									return cl.ID == delCID
								})
								if len(pt.Sections[i].Claims) != beforeLen {
									deleted = true
								}
							}
							return deleted, nil
						}); err != nil {
							t.Fatalf("%s: delete portrait claim %s: %v", stepLabel, delCID, err)
						}
						counts.independentDeleteMerge++
					}

				case action < 90:
					// 8. Operation-scoped undo on an active (not-yet-undone) op.
					var activeIdx []int
					for i, op := range ops {
						if !op.undone {
							activeIdx = append(activeIdx, i)
						}
					}
					if len(activeIdx) == 0 {
						continue
					}
					pick := activeIdx[rng.Intn(len(activeIdx))]
					if rng.Intn(2) == 0 {
						pick = activeIdx[len(activeIdx)-1]
					}
					trOp := ops[pick]
					lsBefore := a.ledgerSnapshot().Clone()
					ptBefore, err := portrait.LoadExisting(a.c.St.Dir)
					if err != nil {
						t.Fatalf("%s: load portrait before undo: %v", stepLabel, err)
					}

					res, err := a.undoRetirementOperation(ctx, trOp.op.ID)
					if err != nil {
						t.Fatalf("%s: undoRetirementOperation(%s): %v", stepLabel, trOp.op.ID, err)
					}
					if res.AlreadyUndone {
						t.Fatalf("%s: active op %s reported AlreadyUndone", stepLabel, trOp.op.ID)
					}
					ops[pick].undone = true

					lsAfter := a.ledgerSnapshot().Clone()
					ptAfter, err := portrait.LoadExisting(a.c.St.Dir)
					if err != nil {
						t.Fatalf("%s: load portrait after undo: %v", stepLabel, err)
					}
					assertUndoInvariants(t, stepLabel, trOp, lsBefore, lsAfter, ptBefore, ptAfter, res, ruleIDs, claimIDs)

					if len(res.Conflicts) == 0 && res.RestoredCount() > 0 {
						counts.undoFullSuccess++
					} else if len(res.Conflicts) > 0 {
						counts.undoPartialOrConflict++
						for _, c := range res.Conflicts {
							counts.conflictReasons[c.Reason]++
						}
					}

				case action < 96:
					// 9. Repeat undo on an already-undone op (must be strictly idempotent).
					var undoneIdx []int
					for i, op := range ops {
						if op.undone {
							undoneIdx = append(undoneIdx, i)
						}
					}
					if len(undoneIdx) == 0 {
						continue
					}
					pick := undoneIdx[rng.Intn(len(undoneIdx))]
					opID := ops[pick].op.ID
					lsBefore, err := ledger.EncodeState(a.ledgerSnapshot())
					if err != nil {
						t.Fatalf("%s: encode ledger before repeat undo: %v", stepLabel, err)
					}
					ptBefore, err := portrait.LoadExisting(a.c.St.Dir)
					if err != nil {
						t.Fatalf("%s: load portrait before repeat undo: %v", stepLabel, err)
					}
					ptBeforeRaw, err := clonePortraitJSON(ptBefore)
					if err != nil {
						t.Fatalf("%s: marshal portrait before repeat undo: %v", stepLabel, err)
					}

					res, err := a.undoRetirementOperation(ctx, opID)
					if err != nil {
						t.Fatalf("%s: repeat undo(%s): %v", stepLabel, opID, err)
					}
					if !res.AlreadyUndone {
						t.Fatalf("%s: repeat undo(%s) did not report AlreadyUndone: %+v", stepLabel, opID, res)
					}
					lsAfter, err := ledger.EncodeState(a.ledgerSnapshot())
					if err != nil {
						t.Fatalf("%s: encode ledger after repeat undo: %v", stepLabel, err)
					}
					ptAfter, err := portrait.LoadExisting(a.c.St.Dir)
					if err != nil {
						t.Fatalf("%s: load portrait after repeat undo: %v", stepLabel, err)
					}
					ptAfterRaw, err := clonePortraitJSON(ptAfter)
					if err != nil {
						t.Fatalf("%s: marshal portrait after repeat undo: %v", stepLabel, err)
					}
					if string(lsBefore) != string(lsAfter) || string(ptBeforeRaw) != string(ptAfterRaw) {
						t.Fatalf("%s: repeat undo(%s) mutated persisted state", stepLabel, opID)
					}
					counts.repeatUndoIdempotent++

				default:
					// 10. Reload persistence roundtrip verification from disk.
					waitWarmMemoryPool(t, a)
					reopenedLed, err := ledger.Open(a.c.St.Dir)
					if err != nil {
						t.Fatalf("%s: reopen ledger: %v", stepLabel, err)
					}
					memLed := a.ledgerSnapshot()
					diskLed := reopenedLed.Snapshot()
					if len(memLed.Rules) != len(diskLed.Rules) || len(memLed.RetirementOps) != len(diskLed.RetirementOps) ||
						len(memLed.RejectedLineages) != len(diskLed.RejectedLineages) {
						t.Fatalf("%s: ledger disk divergence: mem=(rules=%d ops=%d ts=%d) disk=(rules=%d ops=%d ts=%d)",
							stepLabel, len(memLed.Rules), len(memLed.RetirementOps), len(memLed.RejectedLineages),
							len(diskLed.Rules), len(diskLed.RetirementOps), len(diskLed.RejectedLineages))
					}
					for _, rid := range ruleIDs {
						if ruleExistsIn(memLed, rid) != ruleExistsIn(diskLed, rid) {
							t.Fatalf("%s: rule %s presence diverged on disk", stepLabel, rid)
						}
						if mr := memLed.Rules[rid]; mr != nil {
							dr := diskLed.Rules[rid]
							if mr.Status != dr.Status || mr.Revision != dr.Revision || mr.Text != dr.Text || mr.MergedInto != dr.MergedInto {
								t.Fatalf("%s: rule %s diverged on disk: mem=%+v disk=%+v", stepLabel, rid, mr, dr)
							}
						}
					}
					diskPt, err := portrait.LoadExisting(a.c.St.Dir)
					if err != nil || diskPt == nil {
						t.Fatalf("%s: reload portrait: %v", stepLabel, err)
					}
					memPt := a.portraitLoadedSnapshot()
					for _, cid := range claimIDs {
						mc, mOK := memPt.FindClaim(cid)
						dc, dOK := diskPt.FindClaim(cid)
						if mOK != dOK || (mOK && (mc.Status != dc.Status || mc.Revision != dc.Revision || mc.Shown() != dc.Shown())) {
							t.Fatalf("%s: claim %s diverged on disk: mem=(%v %+v) disk=(%v %+v)", stepLabel, cid, mOK, mc, dOK, dc)
						}
					}
					counts.reloadVerified++
				}

				// Post-step global invariant: no live unmerged rule or live portrait claim may ever
				// collaterally match another distinct rule's retirement tombstone via shared evidence.
				lsNow := a.ledgerSnapshot()
				for _, rid := range ruleIDs {
					r := lsNow.Rules[rid]
					if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired {
						continue
					}
					for _, ts := range lsNow.RejectedLineages {
						if tsRef := strings.TrimSpace(ts.LedgerRef); tsRef != "" && tsRef != r.ID {
							if ts.MatchesLineage(r.ID, r.BaseEvidenceIDs()) {
								t.Fatalf("%s: live rule %s collaterally matched tombstone owned by %s: ts=%+v",
									stepLabel, r.ID, tsRef, ts)
							}
						}
					}
				}
				ptNow := a.portraitLoadedSnapshot()
				if ptNow != nil {
					for _, cid := range claimIDs {
						cl, ok := ptNow.FindClaim(cid)
						if !ok || cl.Status == entry.PortraitStatusRejected {
							continue
						}
						clRef := portrait.ClaimLedgerRef(cl)
						for _, ts := range ptNow.RejectedLineages {
							if tsRef := strings.TrimSpace(ts.LedgerRef); tsRef != "" && clRef != "" && tsRef != clRef {
								// Confirmed-hard portrait rejections intentionally preserve full shared evidence
								// on the portrait tombstone (matching TestHardPortraitRejectDoesNotRetireConfirmedHardRule),
								// including if the backing hard rule is later deleted or retired.
								if ts.MarkedBy == "portrait_reject" && (ledger.IsConfirmedHardRule(lsNow.Rules[tsRef]) || isolatedHardOps[strings.TrimSpace(ts.OperationID)]) {
									continue
								}
								if ts.MatchesLineage(clRef, portrait.ClaimBaseEvidenceIDs(cl)) {
									t.Fatalf("%s: live claim %s (ref %s) collaterally matched portrait tombstone owned by %s: ts=%+v",
										stepLabel, cl.ID, clRef, tsRef, ts)
								}
							}
						}
					}
				}
			}

			// Final per-seed persistence roundtrip verification.
			waitWarmMemoryPool(t, a)
			diskLed, err := ledger.LoadState(a.c.St.Dir)
			if err != nil {
				t.Fatalf("seed=%d final LoadState: %v", seed, err)
			}
			if len(diskLed.RetirementOps) != len(a.ledgerSnapshot().RetirementOps) {
				t.Fatalf("seed=%d final op count mismatch: disk=%d mem=%d", seed, len(diskLed.RetirementOps), len(a.ledgerSnapshot().RetirementOps))
			}
			counts.reloadVerified++
		})
	}

	t.Logf("state-machine anti-vacuity measured across %d seeds: retireSingle=%d retireConflict=%d reRetire=%d independentReject=%d independentEdit=%d independentDeleteMerge=%d independentRestore=%d undoFullSuccess=%d undoPartialOrConflict=%d repeatUndoIdempotent=%d reloadVerified=%d conflictReasons=%v",
		len(seeds), counts.retireSingle, counts.retireConflict, counts.reRetire,
		counts.independentReject, counts.independentEdit, counts.independentDeleteMerge,
		counts.independentRestore, counts.undoFullSuccess, counts.undoPartialOrConflict,
		counts.repeatUndoIdempotent, counts.reloadVerified, counts.conflictReasons)

	// Post-call measured anti-vacuity gates proving every state-machine transition and conflict class fired.
	if counts.retireSingle < 16 {
		t.Fatalf("anti-vacuity: retireSingle = %d, want >= 16", counts.retireSingle)
	}
	if counts.retireConflict < 16 {
		t.Fatalf("anti-vacuity: retireConflict = %d, want >= 16", counts.retireConflict)
	}
	if counts.reRetire < 12 {
		t.Fatalf("anti-vacuity: reRetire = %d, want >= 12", counts.reRetire)
	}
	if counts.independentReject < 12 {
		t.Fatalf("anti-vacuity: independentReject = %d, want >= 12", counts.independentReject)
	}
	if counts.independentEdit < 16 {
		t.Fatalf("anti-vacuity: independentEdit = %d, want >= 16", counts.independentEdit)
	}
	if counts.independentDeleteMerge < 12 {
		t.Fatalf("anti-vacuity: independentDeleteMerge = %d, want >= 12", counts.independentDeleteMerge)
	}
	if counts.independentRestore < 12 {
		t.Fatalf("anti-vacuity: independentRestore = %d, want >= 12", counts.independentRestore)
	}
	if counts.undoFullSuccess < 16 {
		t.Fatalf("anti-vacuity: undoFullSuccess = %d, want >= 16", counts.undoFullSuccess)
	}
	if counts.undoPartialOrConflict < 16 {
		t.Fatalf("anti-vacuity: undoPartialOrConflict = %d, want >= 16", counts.undoPartialOrConflict)
	}
	if counts.repeatUndoIdempotent < 16 {
		t.Fatalf("anti-vacuity: repeatUndoIdempotent = %d, want >= 16", counts.repeatUndoIdempotent)
	}
	if counts.reloadVerified < 16 {
		t.Fatalf("anti-vacuity: reloadVerified = %d, want >= 16", counts.reloadVerified)
	}
	for _, reason := range []string{
		ledger.ConflictEdited,
		ledger.ConflictDeleted,
		ledger.ConflictMerged,
		ledger.ConflictReRetired,
		ledger.ConflictReRejected,
		ledger.ConflictStatusChanged,
		ledger.ConflictIndependentlyRejected,
		ledger.ConflictLinkedRuleConflict,
	} {
		if counts.conflictReasons[reason] == 0 {
			t.Fatalf("anti-vacuity: conflict reason %q never observed (observed=%+v)", reason, counts.conflictReasons)
		}
	}
}
