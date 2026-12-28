package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func toLedgerClaimOps(ops []portrait.ClaimOp) []ledger.ClaimOpRecord {
	if len(ops) == 0 {
		return nil
	}
	out := make([]ledger.ClaimOpRecord, 0, len(ops))
	for _, op := range ops {
		out = append(out, ledger.ClaimOpRecord{
			ClaimID:           op.ClaimID,
			Dimension:         op.Dimension,
			LedgerRef:         op.LedgerRef,
			MatchedLedgerRefs: slices.Clone(op.MatchedLedgerRefs),
			EvidenceIDs:       slices.Clone(op.EvidenceIDs),
			Before: ledger.ClaimStateSnapshot{
				Revision:     op.Before.Revision,
				Status:       op.Before.Status,
				Text:         op.Before.Text,
				UserEditText: op.Before.UserEditText,
				UserEditAt:   op.Before.UserEditAt,
				SourceKind:   op.Before.SourceKind,
				Confidence:   op.Before.Confidence,
				UpdatedAt:    op.Before.UpdatedAt,
			},
			After: ledger.ClaimStateSnapshot{
				Revision:     op.After.Revision,
				Status:       op.After.Status,
				Text:         op.After.Text,
				UserEditText: op.After.UserEditText,
				UserEditAt:   op.After.UserEditAt,
				SourceKind:   op.After.SourceKind,
				Confidence:   op.After.Confidence,
				UpdatedAt:    op.After.UpdatedAt,
			},
		})
	}
	return out
}

func toPortraitClaimOps(recs []ledger.ClaimOpRecord) []portrait.ClaimOp {
	if len(recs) == 0 {
		return nil
	}
	out := make([]portrait.ClaimOp, 0, len(recs))
	for _, rec := range recs {
		out = append(out, portrait.ClaimOp{
			ClaimID:           rec.ClaimID,
			Dimension:         rec.Dimension,
			LedgerRef:         rec.LedgerRef,
			MatchedLedgerRefs: slices.Clone(rec.MatchedLedgerRefs),
			EvidenceIDs:       slices.Clone(rec.EvidenceIDs),
			Before: portrait.ClaimSnapshot{
				Revision:     rec.Before.Revision,
				Status:       rec.Before.Status,
				Text:         rec.Before.Text,
				UserEditText: rec.Before.UserEditText,
				UserEditAt:   rec.Before.UserEditAt,
				SourceKind:   rec.Before.SourceKind,
				Confidence:   rec.Before.Confidence,
				UpdatedAt:    rec.Before.UpdatedAt,
			},
			After: portrait.ClaimSnapshot{
				Revision:     rec.After.Revision,
				Status:       rec.After.Status,
				Text:         rec.After.Text,
				UserEditText: rec.After.UserEditText,
				UserEditAt:   rec.After.UserEditAt,
				SourceKind:   rec.After.SourceKind,
				Confidence:   rec.After.Confidence,
				UpdatedAt:    rec.After.UpdatedAt,
			},
		})
	}
	return out
}

func toLedgerClaimConflicts(conflicts []portrait.ClaimUndoConflict) []ledger.UndoConflict {
	if len(conflicts) == 0 {
		return nil
	}
	out := make([]ledger.UndoConflict, 0, len(conflicts))
	for _, c := range conflicts {
		out = append(out, ledger.UndoConflict{
			Kind:   "claim",
			ID:     c.ClaimID,
			Reason: c.Reason,
		})
	}
	return out
}

func clonePortraitJSON(pt *portrait.Portrait) ([]byte, error) {
	if pt == nil {
		return nil, nil
	}
	return json.Marshal(pt)
}

// localNow returns the current time in the curator's configured clock and time zone, matching localDay().
func (a *app) localNow() time.Time {
	now := time.Now
	loc := time.Local
	if a != nil && a.c != nil {
		if a.c.Now != nil {
			now = a.c.Now
		}
		if override := a.readLoc.Load(); override != nil {
			loc = override
		} else if a.c.Loc != nil {
			loc = a.c.Loc
		}
	}
	return now().In(loc)
}

// retireLedgerRuleOp retires a single ledger rule under a persisted unique local operation ID,
// syncing only matching portrait claims and tombstones without collaterally retiring sibling rules
// that share evidence IDs. Portrait is updated first with a pre-allocated unique opID (preventing
// concurrent background portraitRefreshLight from dropping or flipping claims before snapshot
// capture), followed by a single atomic ledger commit (with strictly op-scoped portrait rollback
// on ledger write error).
func (a *app) retireLedgerRuleOp(id string, t tr) (ledger.RetirementOperation, error) {
	h := a.ensureLedger()
	if h == nil {
		return ledger.RetirementOperation{}, fmt.Errorf("%s", t.s("账本未就绪", "ledger unavailable"))
	}
	h.LockOps()
	defer h.UnlockOps()

	if err := h.Reload(); err != nil {
		return ledger.RetirementOperation{}, err
	}
	lsSnap := h.Snapshot()
	target := lsSnap.Resolve(id)
	if target == nil {
		return ledger.RetirementOperation{}, fmt.Errorf("%s", t.s("找不到这条账本规则", "ledger rule not found"))
	}
	opID := ledger.NewLocalRetirementOpID(lsSnap.RetirementOpSeq)
	targetID := target.ID
	exclEv := lsSnap.ExclusiveEvidenceIDsForRule(targetID, target.BaseEvidenceIDs())
	ruleText := target.Text
	today := a.localDay()

	var (
		claimOps     []portrait.ClaimOp
		ptTombstones []entry.LineageTombstone
	)
	if a.c != nil && a.c.St != nil {
		now := time.Now().UTC().Format(time.RFC3339)
		if perr := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, tsNow string) (bool, error) {
			at := now
			if at == "" {
				at = tsNow
			}
			claimOps, ptTombstones = pt.RejectClaimsForLedgerOp(opID, targetID, exclEv, ruleText, "ledger_retire", at, "ledger_retired")
			return len(claimOps) > 0 || len(ptTombstones) > 0, nil
		}); perr != nil {
			return ledger.RetirementOperation{}, perr
		}
	}

	var op ledger.RetirementOperation
	ledClaims := toLedgerClaimOps(claimOps)
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		var ok bool
		op, ok = ls.RetireRuleOperationWithPortrait(opID, targetID, "ledger_retire", today, "retired", ledClaims, ptTombstones)
		if !ok {
			return false, fmt.Errorf("%s", t.s("找不到这条账本规则", "ledger rule not found"))
		}
		return true, nil
	}); err != nil {
		if a.c != nil && a.c.St != nil && (len(claimOps) > 0 || len(ptTombstones) > 0) {
			_ = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
				_, _, changed := pt.RollbackClaimsForOp(opID, claimOps, map[string]bool{targetID: true}, nil)
				return changed, nil
			})
		}
		return ledger.RetirementOperation{}, err
	}

	a.invalidateMemoryCaches("rule_update")
	a.warmMemoryPoolAsync()
	return op, nil
}

// retireConflictRulesOp atomically retires one or more conflicting loser rules under a single local
// operation ID (optionally updating winnerID's SupersedesRuleID) and syncs matching portrait claims
// deduplicated across losers so no portrait claim is transitioned twice in the same operation.
// Portrait is updated first with a pre-allocated unique opID, followed by a single atomic ledger
// commit (with strictly op-scoped portrait rollback on ledger write error).
func (a *app) retireConflictRulesOp(winnerID string, loserIDs []string, markedBy, reason string) (ledger.RetirementOperation, error) {
	h := a.ensureLedger()
	if h == nil {
		return ledger.RetirementOperation{}, errors.New("ledger unavailable")
	}
	h.LockOps()
	defer h.UnlockOps()

	if err := h.Reload(); err != nil {
		return ledger.RetirementOperation{}, err
	}
	markedBy = strings.TrimSpace(markedBy)
	if markedBy == "" {
		markedBy = "conflict_retire"
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "conflict_retired"
	}

	lsSnap := h.Snapshot()
	var winner *ledger.LedgerRule
	if strings.TrimSpace(winnerID) != "" {
		winner = lsSnap.Resolve(winnerID)
	}
	seen := map[string]bool{}
	var targets []*ledger.LedgerRule
	for _, rawID := range loserIDs {
		r := lsSnap.Resolve(rawID)
		if r == nil || seen[r.ID] {
			continue
		}
		if winner != nil && r.ID == winner.ID {
			continue
		}
		if ledger.IsConfirmedHardRule(r) && !strings.EqualFold(markedBy, "ledger_retire") {
			continue
		}
		seen[r.ID] = true
		targets = append(targets, r)
	}
	if len(targets) == 0 {
		// Delegate to ledger so confirmed-hard isolation audit logs and ErrNoRetirementTargets
		// remain identical to the direct ledger path.
		today := a.localDay()
		var op ledger.RetirementOperation
		err := h.Update(func(ls *ledger.State) (bool, error) {
			var rerr error
			op, rerr = ls.RetireConflictOperation(winnerID, loserIDs, markedBy, today, reason)
			return rerr == nil, rerr
		})
		return op, err
	}

	opID := ledger.NewLocalRetirementOpID(lsSnap.RetirementOpSeq)
	today := a.localDay()
	rollbackRefs := make(map[string]bool, len(targets))
	specs := make([]portrait.LedgerRejectSpec, 0, len(targets))
	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range targets {
		rollbackRefs[r.ID] = true
		specs = append(specs, portrait.LedgerRejectSpec{
			LedgerRef:      r.ID,
			ExclusiveEvIDs: lsSnap.ExclusiveEvidenceIDsForRule(r.ID, r.BaseEvidenceIDs()),
			Text:           r.Text,
			MarkedBy:       markedBy,
			At:             now,
			Reason:         reason,
		})
	}

	var (
		claimOps     []portrait.ClaimOp
		ptTombstones []entry.LineageTombstone
	)
	if a.c != nil && a.c.St != nil && len(specs) > 0 {
		if perr := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, tsNow string) (bool, error) {
			if now == "" {
				for i := range specs {
					specs[i].At = tsNow
				}
			}
			claimOps, ptTombstones = pt.RejectClaimsForLedgerBatchOp(opID, specs)
			return len(claimOps) > 0 || len(ptTombstones) > 0, nil
		}); perr != nil {
			return ledger.RetirementOperation{}, perr
		}
	}

	var op ledger.RetirementOperation
	ledClaims := toLedgerClaimOps(claimOps)
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		var rerr error
		op, rerr = ls.RetireConflictOperationWithPortrait(opID, winnerID, loserIDs, markedBy, today, reason, ledClaims, ptTombstones)
		if rerr != nil {
			return false, rerr
		}
		return true, nil
	}); err != nil {
		if a.c != nil && a.c.St != nil && (len(claimOps) > 0 || len(ptTombstones) > 0) {
			_ = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
				_, _, changed := pt.RollbackClaimsForOp(opID, claimOps, rollbackRefs, nil)
				return changed, nil
			})
		}
		return ledger.RetirementOperation{}, err
	}

	a.invalidateMemoryCaches("rule_update")
	a.warmMemoryPoolAsync()
	return op, nil
}

// rejectPortraitClaimOp rejects a portrait claim under a persisted local operation ID while
// preserving confirmed-hard isolation and preventing collateral retirement of unrelated rules
// sharing evidence IDs. Portrait is updated first with a pre-allocated unique opID, followed by a
// single atomic ledger update (never clobbering concurrent ledger writes on rollback).
func (a *app) rejectPortraitClaimOp(id string, t tr) (op ledger.RetirementOperation, isolatedHard bool, err error) {
	if a.c == nil || a.c.St == nil {
		return ledger.RetirementOperation{}, false, fmt.Errorf("curator not ready")
	}
	h := a.ensureLedger()
	if h != nil {
		h.LockOps()
		defer h.UnlockOps()
		if err = h.Reload(); err != nil {
			return ledger.RetirementOperation{}, false, err
		}
	}

	// Step 1: Resolve target claim and its lineage without mutating either store yet.
	var (
		rejRef   string
		rejText  string
		rejEvIDs []string
		found    bool
	)
	a.c.St.Lock()
	var ptCheck *portrait.Portrait
	ptCheck, err = portrait.LoadExisting(a.c.St.Dir)
	if err == nil && ptCheck == nil {
		ptCheck = a.portraitLoadedSnapshot()
	}
	if err == nil && ptCheck != nil {
		if cl, ok := ptCheck.FindClaim(id); ok {
			found = true
			rejRef = portrait.ClaimLedgerRef(cl)
			rejEvIDs = portrait.ClaimBaseEvidenceIDs(cl)
			rejText = cl.Shown()
			if rejRef == "" && a.c.St.S != nil {
				for _, eid := range rejEvIDs {
					if e := a.c.St.S.Entries[eid]; e != nil && strings.TrimSpace(e.LedgerRef) != "" {
						rejRef = strings.TrimSpace(e.LedgerRef)
						break
					}
				}
			}
		}
	}
	a.c.St.Unlock()
	if err != nil {
		return ledger.RetirementOperation{}, false, err
	}
	if !found {
		return ledger.RetirementOperation{}, false, fmt.Errorf("%s", t.s("找不到这条画像线索", "portrait claim not found"))
	}

	// Step 2: Resolve canonical rule ID, confirmed-hard status, and exclusive evidence from ledger snapshot.
	canonRef := rejRef
	var exclEv []string
	var seqHint uint64
	if h != nil {
		lsSnap := h.Snapshot()
		seqHint = lsSnap.RetirementOpSeq
		if rejRef != "" {
			if r := lsSnap.Resolve(rejRef); r != nil {
				canonRef = r.ID
				isolatedHard = ledger.IsConfirmedHardRule(r)
			}
		}
		if !isolatedHard && canonRef != "" {
			exclEv = lsSnap.ExclusiveEvidenceIDsForRule(canonRef, rejEvIDs)
		} else {
			exclEv = slices.Clone(rejEvIDs)
		}
	} else {
		exclEv = slices.Clone(rejEvIDs)
	}
	opID := ledger.NewLocalRetirementOpID(seqHint)

	// Step 3: Commit portrait rejection tagged with opID first. If portrait write fails, zero ledger
	// mutations have occurred.
	var (
		claimOps     []portrait.ClaimOp
		ptTombstones []entry.LineageTombstone
	)
	err = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, now string) (bool, error) {
		var ok bool
		claimOps, ptTombstones, ok = pt.RejectClaimForOp(opID, id, canonRef, rejEvIDs, exclEv, now, isolatedHard)
		if !ok {
			return false, fmt.Errorf("%s", t.s("找不到这条画像线索", "portrait claim not found"))
		}
		return true, nil
	})
	if err != nil {
		return ledger.RetirementOperation{}, isolatedHard, err
	}

	// Step 4: Commit ledger retirement + attach portrait claim snapshots and tombstones in ONE atomic
	// h.Update. If ledger write fails, perform a strictly op-scoped portrait undo (never clobbering
	// concurrent portrait writes).
	today := a.localDay()
	if h != nil {
		ledClaims := toLedgerClaimOps(claimOps)
		var actualIsolated bool
		if lerr := h.Update(func(ls *ledger.State) (bool, error) {
			op, actualIsolated = ls.RetirePortraitLinkedOperation(
				opID,
				canonRef,
				rejEvIDs,
				rejText,
				"portrait_reject",
				today,
				"portrait_rejected",
				"portrait_reject:"+id+"@"+today,
				id,
				ledClaims,
				ptTombstones,
			)
			return true, nil
		}); lerr != nil {
			rollbackRefs := map[string]bool{}
			if canonRef != "" {
				rollbackRefs[canonRef] = true
			}
			_ = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
				_, _, changed := pt.RollbackClaimsForOp(opID, claimOps, rollbackRefs, nil)
				return changed, nil
			})
			return ledger.RetirementOperation{}, isolatedHard, lerr
		}
		isolatedHard = actualIsolated
	}

	if isolatedHard && canonRef != "" {
		log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
			Layer:      "page_actions",
			ID:         canonRef,
			Op:         "tombstone_isolated",
			HardBefore: true,
			HardAfter:  true,
			Reason:     "portrait_reject",
		}))
	}

	a.invalidateMemoryCaches("mark_wrong")
	a.warmMemoryPoolAsync()
	return op, isolatedHard, nil
}

// undoRetirementOperation performs a ledger-first, two-phase idempotent undo of opID:
//  1. Phase 1 commits the ledger side (restoring unmodified rules and dropping opID's ledger
//     tombstones first, so portrait refreshes can never re-inject stale ledger tombstones).
//  2. Phase 2 restores unmodified portrait claims and cleans up opID's portrait tombstones.
//  3. Phase 3 finalizes opID's UndoneAt and merged UndoSummary on disk.
//
// Subsequent independent rejections, edits, deletions, merges, or re-retirements are preserved
// intact and reported in UndoSummary.Conflicts. Repeating undo on opID is strictly idempotent,
// and retrying after a transient Phase 2/3 failure completes cleanly without re-applying Phase 1.
func (a *app) undoRetirementOperation(_ context.Context, opID string) (ledger.UndoSummary, error) {
	opID = strings.TrimSpace(opID)
	if opID == "" {
		return ledger.UndoSummary{}, ledger.ErrInvalidRetirementOp
	}
	h := a.ensureLedger()
	if h == nil {
		return ledger.UndoSummary{}, errors.New("ledger unavailable")
	}
	h.LockOps()
	defer h.UnlockOps()

	if err := h.Reload(); err != nil {
		return ledger.UndoSummary{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339)

	// Phase 1: Commit ledger undo first (or idempotently resume/short-circuit).
	var phase ledger.UndoLedgerPhase
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		var uerr error
		phase, uerr = ls.BeginLedgerUndo(opID, now)
		if uerr != nil {
			return false, uerr
		}
		if phase.LedgerMutated && phase.Op.Kind == ledger.RetireOpConflictRetire && len(phase.RestoredLiveRules) > 0 {
			for _, rec := range phase.Op.Rules {
				if rec.Before.SupersedesRuleID == rec.After.SupersedesRuleID {
					continue
				}
				r := ls.Rules[rec.RuleID]
				if r == nil || len(r.SupersedesRuleIDs) == 0 || r.SupersedesRuleID != rec.Before.SupersedesRuleID {
					continue
				}
				kept := make([]string, 0, len(r.SupersedesRuleIDs))
				for _, tid := range r.SupersedesRuleIDs {
					if phase.RestoredLiveRules[tid] {
						continue
					}
					kept = append(kept, tid)
				}
				if rec.Before.SupersedesRuleID != "" && !slices.Contains(kept, rec.Before.SupersedesRuleID) {
					kept = append(kept, rec.Before.SupersedesRuleID)
				}
				r.SetSupersededRuleIDs(kept)
			}
		}
		return phase.LedgerMutated, nil
	}); err != nil {
		return ledger.UndoSummary{}, err
	}
	if phase.AlreadyUndone {
		return phase.Summary, nil
	}
	if !phase.NeedsPortraitUndo {
		a.invalidateMemoryCaches("restore")
		a.warmMemoryPoolAsync()
		return phase.Summary, nil
	}

	// Phase 2: Apply targeted portrait undo now that ledger tombstones for opID are already gone.
	var (
		ptRestored  []string
		ptConflicts []ledger.UndoConflict
	)
	if a.c != nil && a.c.St != nil {
		pClaimOps := toPortraitClaimOps(phase.Op.Claims)
		if perr := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
			var rawConflicts []portrait.ClaimUndoConflict
			var changed bool
			ptRestored, rawConflicts, changed = pt.UndoClaimsForOp(opID, pClaimOps, phase.RestoredLiveRules, phase.ConflictedBlockedRules)
			ptConflicts = toLedgerClaimConflicts(rawConflicts)
			return changed, nil
		}); perr != nil {
			// Leave UndoneAt unset while LedgerUndoneAt is persisted so retrying completes Phase 2/3 idempotently.
			return ledger.UndoSummary{}, perr
		}
	}

	// Phase 3: Finalize UndoneAt and merged UndoSummary atomically in ledger-state.json.
	var summary ledger.UndoSummary
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		var ferr error
		summary, ferr = ls.FinalizePortraitUndo(opID, now, ptRestored, ptConflicts)
		if ferr != nil {
			return false, ferr
		}
		return !summary.AlreadyUndone, nil
	}); err != nil {
		return ledger.UndoSummary{}, err
	}

	if !summary.AlreadyUndone {
		a.invalidateMemoryCaches("restore")
		a.warmMemoryPoolAsync()
	}
	return summary, nil
}

func formatRetirementUndoToast(t tr, res ledger.UndoSummary) string {
	if res.AlreadyUndone {
		return t.s("该次退役操作已撤销，无需重复操作", "This retirement operation was already undone")
	}
	restored := res.RestoredCount()
	conflicts := len(res.Conflicts)
	switch {
	case restored > 0 && conflicts == 0:
		return t.f("已精确撤销本次退役，恢复 %d 项", "Undone retirement: restored %d item(s)", restored)
	case restored > 0 && conflicts > 0:
		return t.f("已恢复 %d 项，跳过 %d 项（保留后续独立修改）", "Restored %d item(s); skipped %d item(s) with subsequent changes", restored, conflicts)
	case restored == 0 && conflicts > 0:
		return t.f("保留 %d 项后续独立修改，未覆盖任何条目", "Preserved %d item(s) modified after retirement; nothing overwritten", conflicts)
	default:
		return t.s("已撤销本次退役记录", "Retirement operation undone")
	}
}
