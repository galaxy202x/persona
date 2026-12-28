package portrait

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// ClaimSnapshot captures a portrait claim's exact version and lifecycle fields before or after an op.
type ClaimSnapshot struct {
	Revision     uint64
	Status       string
	Text         string
	UserEditText string
	UserEditAt   string
	SourceKind   string
	Confidence   string
	UpdatedAt    string
}

// ClaimOp captures one portrait claim's before and after snapshots for operation-scoped undo.
type ClaimOp struct {
	ClaimID           string
	Dimension         string
	LedgerRef         string
	MatchedLedgerRefs []string
	EvidenceIDs       []string
	Before            ClaimSnapshot
	After             ClaimSnapshot
}

func mergeSortedRefs(groups ...[]string) []string {
	seen := map[string]bool{}
	for _, grp := range groups {
		for _, raw := range grp {
			if ref := strings.TrimSpace(raw); ref != "" {
				seen[ref] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for ref := range seen {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func claimOpRefs(rec ClaimOp) []string {
	return mergeSortedRefs([]string{rec.LedgerRef}, rec.MatchedLedgerRefs)
}

// ClaimUndoConflict describes a portrait claim skipped during operation-scoped undo because an
// independent modification occurred after the operation.
type ClaimUndoConflict struct {
	ClaimID string `json:"claim_id"`
	Reason  string `json:"reason"`
}

// PortraitUndoRecord persists the exact portrait-phase outcome of an undone operation ID inside
// portrait.json so retrying an interrupted Phase 3 ledger finalization is strictly idempotent.
type PortraitUndoRecord struct {
	OpID      string              `json:"op_id"`
	Restored  []string            `json:"restored,omitempty"`
	Conflicts []ClaimUndoConflict `json:"conflicts,omitempty"`
}

func (r PortraitUndoRecord) clone() PortraitUndoRecord {
	return PortraitUndoRecord{
		OpID:      r.OpID,
		Restored:  slices.Clone(r.Restored),
		Conflicts: slices.Clone(r.Conflicts),
	}
}

func (p *Portrait) findUndoneRetirementOp(opID string) (PortraitUndoRecord, bool) {
	if p == nil || opID == "" {
		return PortraitUndoRecord{}, false
	}
	for i := len(p.UndoneRetirementOps) - 1; i >= 0; i-- {
		if p.UndoneRetirementOps[i].OpID == opID {
			return p.UndoneRetirementOps[i].clone(), true
		}
	}
	return PortraitUndoRecord{}, false
}

func (p *Portrait) recordUndoneRetirementOp(opID string, restored []string, conflicts []ClaimUndoConflict) {
	if p == nil || opID == "" {
		return
	}
	rec := PortraitUndoRecord{
		OpID:      opID,
		Restored:  slices.Clone(restored),
		Conflicts: slices.Clone(conflicts),
	}
	for i := range p.UndoneRetirementOps {
		if p.UndoneRetirementOps[i].OpID == opID {
			p.UndoneRetirementOps[i] = rec
			return
		}
	}
	p.UndoneRetirementOps = append(p.UndoneRetirementOps, rec)
	if len(p.UndoneRetirementOps) > MaxUndoneRetirementOps {
		p.UndoneRetirementOps = slices.Clone(p.UndoneRetirementOps[len(p.UndoneRetirementOps)-MaxUndoneRetirementOps:])
	}
}

// RestoreRejectedClaimsForLedgerRef un-rejects only portrait claims explicitly linked to ledgerRef
// (never touching claims belonging to another rule or unlinked claims) when a retired ledger rule
// is explicitly restored active or promoted to hard.
func (p *Portrait) RestoreRejectedClaimsForLedgerRef(ledgerRef, now string) bool {
	if p == nil {
		return false
	}
	ref := strings.TrimSpace(ledgerRef)
	if ref == "" {
		return false
	}
	changed := false
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.Status != entry.PortraitStatusRejected {
				continue
			}
			if ClaimLedgerRef(*cl) != ref {
				continue
			}
			cl.Status = entry.PortraitStatusConfirmed
			if now != "" {
				cl.UpdatedAt = now
			}
			cl.Revision++
			changed = true
		}
	}
	if changed {
		p.recount()
	}
	return changed
}

func parseTimestampOrDay(raw string) (time.Time, bool, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, ""
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC(), true, s[:10]
	}
	if len(s) >= 10 {
		day := s[:10]
		if _, err := time.Parse("2006-01-02", day); err == nil {
			return time.Time{}, false, day
		}
	}
	return time.Time{}, false, ""
}

func isStrictlyAfterTimestamp(candidate, cutoff string) bool {
	candTime, candFull, candDay := parseTimestampOrDay(candidate)
	cutTime, cutFull, cutDay := parseTimestampOrDay(cutoff)
	if candFull && cutFull {
		return candTime.After(cutTime)
	}
	if candDay != "" && cutDay != "" {
		return candDay > cutDay
	}
	return false
}

func isProtectedRestoredTombstone(ts entry.LineageTombstone, allowedOpIDs []string, restoredAt string) bool {
	if tsOp := strings.TrimSpace(ts.OperationID); tsOp != "" {
		return !slices.Contains(allowedOpIDs, tsOp)
	}
	if restoredAt != "" && isStrictlyAfterTimestamp(ts.MarkedAt, restoredAt) {
		return true
	}
	return false
}

func (p *Portrait) claimBlockedByRemainingTombstone(cl PortraitClaim) bool {
	if p == nil || len(p.RejectedLineages) == 0 {
		return false
	}
	for _, ts := range p.RejectedLineages {
		if claimMatchesTombstone(cl, ts) {
			return true
		}
	}
	return false
}

// ReconcileRestoredRule cleans up portrait tombstones and restores rejected portrait claims
// explicitly linked to ledgerRef after an explicit ledger restore (including retries after an
// earlier portrait I/O failure). It never deletes tombstones owned by other rules, preserves
// tombstones from operations outside allowedOpIDs or strictly newer than restoredAt, and skips
// claims still blocked by a surviving tombstone or modified strictly after restoredAt.
func (p *Portrait) ReconcileRestoredRule(ledgerRef string, evidenceIDs []string, text string, allowedOpIDs []string, restoredAt, now string) bool {
	if p == nil {
		return false
	}
	inferredRef, baseIDs := normalizeBaseEvidenceSlice(evidenceIDs)
	ref := strings.TrimSpace(ledgerRef)
	if ref == "" {
		ref = inferredRef
	}
	if ref == "" {
		return false
	}
	fp := norm.Q(text)
	changed := false
	var removedTombstones []entry.LineageTombstone

	if len(p.RejectedLineages) > 0 {
		out := make([]entry.LineageTombstone, 0, len(p.RejectedLineages))
		var preserved []entry.LineageTombstone
		for _, ts := range p.RejectedLineages {
			tsRef := strings.TrimSpace(ts.LedgerRef)
			if tsRef != "" {
				if tsRef == ref {
					if isProtectedRestoredTombstone(ts, allowedOpIDs, restoredAt) {
						out = append(out, ts)
						continue
					}
					removedTombstones = append(removedTombstones, ts)
					changed = true
					continue
				}
				// Never delete a tombstone explicitly owned by another rule via shared evidence.
				if len(baseIDs) > 0 && len(ts.EvidenceIDs) > 0 {
					narrowed := subtractPortraitIDs(ts.EvidenceIDs, baseIDs)
					if !slices.Equal(narrowed, ts.EvidenceIDs) {
						ts.EvidenceIDs = narrowed
						changed = true
					}
				}
				out = append(out, ts)
				continue
			}
			hit := ts.MatchesLineage(ref, baseIDs) || (fp != "" && ts.TextFingerprint != "" && ts.TextFingerprint == fp)
			if !hit || isProtectedRestoredTombstone(ts, allowedOpIDs, restoredAt) {
				out = append(out, ts)
				continue
			}
			removedTombstones = append(removedTombstones, ts)
			changed = true
			remainingEv := subtractPortraitIDs(ts.EvidenceIDs, baseIDs)
			if len(remainingEv) > 0 && (fp == "" || ts.TextFingerprint != fp) {
				kept := ts
				kept.EvidenceIDs = remainingEv
				if !kept.Empty() {
					out = append(out, kept)
				}
			}
			for _, cl := range p.otherRejectedClaimsSharingEvidence(ref, baseIDs, fp) {
				clRef := ClaimLedgerRef(cl)
				preserved = append(preserved, entry.LineageTombstone{
					LedgerRef:       clRef,
					EvidenceIDs:     subtractPortraitIDs(ClaimBaseEvidenceIDs(cl), baseIDs),
					TextFingerprint: norm.Q(cl.Shown()),
					MarkedBy:        ts.MarkedBy,
					MarkedAt:        ts.MarkedAt,
					Reason:          ts.Reason,
					OperationID:     ts.OperationID,
				})
			}
		}
		if len(out) == 0 {
			p.RejectedLineages = nil
		} else {
			p.RejectedLineages = out
		}
		for _, ts := range preserved {
			if p.AddLineageTombstone(ts) {
				changed = true
			}
		}
	}

	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.Status != entry.PortraitStatusRejected {
				continue
			}
			if ClaimLedgerRef(*cl) != ref {
				continue
			}
			if restoredAt != "" && isStrictlyAfterTimestamp(cl.UpdatedAt, restoredAt) {
				continue
			}
			if p.claimBlockedByRemainingTombstone(*cl) {
				continue
			}
			cl.Status = entry.PortraitStatusConfirmed
			if now != "" {
				cl.UpdatedAt = now
			}
			cl.Revision++
			changed = true
		}
	}
	if p.dropOrphanedBuildRejectedClaims(removedTombstones, nil) {
		changed = true
	}
	if changed {
		p.recount()
	}
	return changed
}

// dropOrphanedBuildRejectedClaims removes claims that were never explicitly rejected (Revision==0,
// UserEdit==nil, not tracked in trackedClaimIDs) and were marked rejected solely by a background
// portrait.Build matching a tombstone in removedTombstones, provided no remaining tombstone in p
// still covers them. Leaving such build-derived ghosts behind would cause the next portrait.Build
// to synthesize a permanent legacy tombstone blocking the restored rule.
func (p *Portrait) dropOrphanedBuildRejectedClaims(removedTombstones []entry.LineageTombstone, trackedClaimIDs map[string]bool) bool {
	if p == nil || len(removedTombstones) == 0 {
		return false
	}
	changed := false
	for i := range p.Sections {
		claims := p.Sections[i].Claims
		if len(claims) == 0 {
			continue
		}
		var kept []PortraitClaim
		for _, cl := range claims {
			if cl.Status == entry.PortraitStatusRejected &&
				cl.Revision == 0 &&
				cl.UserEdit == nil &&
				!trackedClaimIDs[cl.ID] &&
				claimMatchesAnyTombstone(cl, removedTombstones) &&
				!claimMatchesAnyTombstone(cl, p.RejectedLineages) {
				changed = true
				continue
			}
			kept = append(kept, cl)
		}
		if len(kept) != len(claims) {
			p.Sections[i].Claims = kept
		}
	}
	return changed
}

// LedgerRejectSpec identifies one retired ledger rule synced into portrait under a shared operation ID.
type LedgerRejectSpec struct {
	LedgerRef      string
	ExclusiveEvIDs []string
	Text           string
	MarkedBy       string
	At             string
	Reason         string
}

// CaptureClaimSnapshot snapshots cl's current version and lifecycle fields.
func CaptureClaimSnapshot(cl PortraitClaim) ClaimSnapshot {
	snap := ClaimSnapshot{
		Revision:   cl.Revision,
		Status:     cl.Status,
		Text:       cl.Text,
		SourceKind: cl.SourceKind,
		Confidence: cl.Confidence,
		UpdatedAt:  cl.UpdatedAt,
	}
	if cl.UserEdit != nil {
		snap.UserEditText = cl.UserEdit.Text
		snap.UserEditAt = cl.UserEdit.At
	}
	return snap
}

func claimMatchesSnapshot(cl PortraitClaim, snap ClaimSnapshot) bool {
	var editText, editAt string
	if cl.UserEdit != nil {
		editText = cl.UserEdit.Text
		editAt = cl.UserEdit.At
	}
	return cl.Revision == snap.Revision &&
		cl.Status == snap.Status &&
		cl.Text == snap.Text &&
		editText == snap.UserEditText &&
		editAt == snap.UserEditAt &&
		cl.SourceKind == snap.SourceKind &&
		cl.Confidence == snap.Confidence &&
		cl.UpdatedAt == snap.UpdatedAt
}

func restoreClaimFromSnapshot(cl *PortraitClaim, before, after ClaimSnapshot) {
	cl.Status = before.Status
	cl.Text = before.Text
	cl.SourceKind = before.SourceKind
	cl.Confidence = before.Confidence
	cl.UpdatedAt = before.UpdatedAt
	if before.UserEditText != "" || before.UserEditAt != "" {
		cl.UserEdit = &entry.UserEdit{Text: before.UserEditText, At: before.UserEditAt}
	} else {
		cl.UserEdit = nil
	}
	cl.Revision = max(cl.Revision, after.Revision) + 1
}

func subtractPortraitIDs(list, remove []string) []string {
	if len(list) == 0 || len(remove) == 0 {
		return list
	}
	rm := make(map[string]bool, len(remove))
	for _, id := range remove {
		if b := baseEntryID(id); b != "" {
			rm[b] = true
		}
	}
	var out []string
	for _, id := range list {
		b := baseEntryID(id)
		if b == "" || rm[b] {
			continue
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasOpScopedTombstoneForClaim(cl PortraitClaim, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	for _, ts := range tombstones {
		if strings.TrimSpace(ts.OperationID) == "" {
			continue
		}
		if claimMatchesTombstone(cl, ts) {
			return true
		}
	}
	return false
}

func (p *Portrait) otherRejectedClaimsSharingEvidence(excludeRef string, evIDs []string, excludeFP string) []PortraitClaim {
	if p == nil || len(evIDs) == 0 {
		return nil
	}
	var out []PortraitClaim
	for _, sec := range p.Sections {
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusRejected {
				continue
			}
			clRef := ClaimLedgerRef(cl)
			if excludeRef != "" && clRef == excludeRef {
				continue
			}
			if excludeFP != "" && clRef == "" && norm.Q(cl.Shown()) == excludeFP {
				continue
			}
			if sharesAnyID(ClaimBaseEvidenceIDs(cl), evIDs) {
				out = append(out, cl)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RejectClaimsForLedgerOp rejects only portrait claims owned by ledgerRef (or matching exclusiveEvIDs
// / exact text when the claim does not belong to another explicit LedgerRef), records a portrait
// tombstone tagged with opID, and returns exact before/after claim snapshots for safe undo.
func (p *Portrait) RejectClaimsForLedgerOp(opID, ledgerRef string, exclusiveEvIDs []string, text, markedBy, at, reason string) ([]ClaimOp, []entry.LineageTombstone) {
	return p.RejectClaimsForLedgerBatchOp(opID, []LedgerRejectSpec{{
		LedgerRef:      ledgerRef,
		ExclusiveEvIDs: exclusiveEvIDs,
		Text:           text,
		MarkedBy:       markedBy,
		At:             at,
		Reason:         reason,
	}})
}

func (p *Portrait) exclusiveEvidenceIDsForRef(ref string, evIDs []string) []string {
	_, normBase := normalizeBaseEvidenceSlice(evIDs)
	if p == nil || len(normBase) == 0 {
		return normBase
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return normBase
	}
	otherEv := make(map[string]bool)
	for _, sec := range p.Sections {
		for _, cl := range sec.Claims {
			clRef := ClaimLedgerRef(cl)
			if clRef == "" || clRef == ref {
				continue
			}
			for _, id := range ClaimBaseEvidenceIDs(cl) {
				otherEv[id] = true
			}
		}
	}
	if len(otherEv) == 0 {
		return normBase
	}
	var out []string
	for _, id := range normBase {
		if !otherEv[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RejectClaimsForLedgerBatchOp rejects portrait claims for one or more retired ledger rules under
// a single operation ID, ensuring each matched portrait claim is transitioned at most once per
// operation while recording every matched loser rule ref so partial undo checks all of them.
func (p *Portrait) RejectClaimsForLedgerBatchOp(opID string, specs []LedgerRejectSpec) ([]ClaimOp, []entry.LineageTombstone) {
	if p == nil || len(specs) == 0 {
		return nil, nil
	}
	opID = strings.TrimSpace(opID)
	opIdxByClaim := map[string]int{}
	var ops []ClaimOp
	var tombstones []entry.LineageTombstone

	for _, sp := range specs {
		ref := strings.TrimSpace(sp.LedgerRef)
		_, exclBase := normalizeBaseEvidenceSlice(sp.ExclusiveEvIDs)
		if ref != "" {
			exclBase = p.exclusiveEvidenceIDsForRef(ref, exclBase)
		}
		fp := norm.Q(sp.Text)
		ts := canonicalTombstone(entry.LineageTombstone{
			LedgerRef:       ref,
			EvidenceIDs:     exclBase,
			TextFingerprint: fp,
			MarkedBy:        strings.TrimSpace(sp.MarkedBy),
			MarkedAt:        strings.TrimSpace(sp.At),
			Reason:          strings.TrimSpace(sp.Reason),
			OperationID:     opID,
		})
		if ts.Empty() {
			continue
		}
		p.AddLineageTombstone(ts)
		tombstones = append(tombstones, ts)

		for i := range p.Sections {
			for j := range p.Sections[i].Claims {
				cl := &p.Sections[i].Claims[j]
				clRefs := ClaimLedgerRefs(*cl)
				// Never collaterally reject a claim explicitly linked solely to a different ledger rule.
				if ref != "" && len(clRefs) > 0 && !slices.Contains(clRefs, ref) {
					continue
				}
				matched := false
				if ref != "" && slices.Contains(clRefs, ref) {
					matched = true
				} else if len(exclBase) > 0 && sharesAnyID(ClaimBaseEvidenceIDs(*cl), exclBase) {
					matched = true
				} else if fp != "" && (norm.Q(cl.Shown()) == fp || norm.Q(cl.Text) == fp) {
					matched = true
				}
				if !matched {
					continue
				}
				if idx, already := opIdxByClaim[cl.ID]; already {
					if ref != "" {
						ops[idx].MatchedLedgerRefs = mergeSortedRefs(ops[idx].MatchedLedgerRefs, []string{ops[idx].LedgerRef, ref})
						if ops[idx].LedgerRef == "" {
							ops[idx].LedgerRef = ref
						}
					}
					continue
				}
				before := CaptureClaimSnapshot(*cl)
				cl.Status = entry.PortraitStatusRejected
				if sp.At != "" {
					cl.UpdatedAt = sp.At
				}
				cl.Revision++
				after := CaptureClaimSnapshot(*cl)
				recordedRef := ClaimLedgerRef(*cl)
				if recordedRef == "" {
					recordedRef = ref
				}
				matchedRefs := mergeSortedRefs(clRefs, []string{recordedRef, ref})
				opIdxByClaim[cl.ID] = len(ops)
				ops = append(ops, ClaimOp{
					ClaimID:           cl.ID,
					Dimension:         cl.Dimension,
					LedgerRef:         recordedRef,
					MatchedLedgerRefs: matchedRefs,
					EvidenceIDs:       ClaimBaseEvidenceIDs(*cl),
					Before:            before,
					After:             after,
				})
			}
		}
	}
	if len(ops) > 0 || len(tombstones) > 0 {
		p.recount()
	}
	return ops, tombstones
}

// RejectClaimForOp rejects claimID under opID, recording exact before/after snapshots for every
// affected claim and tagging the created portrait tombstone with opID.
// When isolateHard is true, the tombstone preserves full resolvedEvIDs for confirmed-hard isolation
// parity; when isolateHard is false and resolvedRef != "", exclusiveEvIDs scopes the tombstone so
// unrelated rules sharing evidence are not collaterally affected.
func (p *Portrait) RejectClaimForOp(opID, claimID, resolvedRef string, resolvedEvIDs, exclusiveEvIDs []string, now string, isolateHard bool) ([]ClaimOp, []entry.LineageTombstone, bool) {
	if p == nil || strings.TrimSpace(claimID) == "" {
		return nil, nil, false
	}
	var target *PortraitClaim
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			if p.Sections[i].Claims[j].ID == claimID {
				target = &p.Sections[i].Claims[j]
				break
			}
		}
		if target != nil {
			break
		}
	}
	if target == nil {
		return nil, nil, false
	}
	ref := strings.TrimSpace(resolvedRef)
	if ref == "" {
		ref = ClaimLedgerRef(*target)
	}
	tombEv := resolvedEvIDs
	if !isolateHard && ref != "" {
		tombEv = p.exclusiveEvidenceIDsForRef(ref, exclusiveEvIDs)
	}
	_, normTombEv := normalizeBaseEvidenceSlice(tombEv)

	before := CaptureClaimSnapshot(*target)
	target.Status = entry.PortraitStatusRejected
	if now != "" {
		target.UpdatedAt = now
	}
	target.Revision++
	after := CaptureClaimSnapshot(*target)
	ops := []ClaimOp{{
		ClaimID:           target.ID,
		Dimension:         target.Dimension,
		LedgerRef:         ref,
		MatchedLedgerRefs: mergeSortedRefs(ClaimLedgerRefs(*target), []string{ref}),
		EvidenceIDs:       ClaimBaseEvidenceIDs(*target),
		Before:            before,
		After:             after,
	}}

	ts := canonicalTombstone(entry.LineageTombstone{
		LedgerRef:       ref,
		EvidenceIDs:     normTombEv,
		TextFingerprint: norm.Q(target.Shown()),
		MarkedBy:        "portrait_reject",
		MarkedAt:        strings.TrimSpace(now),
		Reason:          "portrait_rejected",
		OperationID:     strings.TrimSpace(opID),
	})
	p.AddLineageTombstone(ts)

	// Reject sibling claims belonging to the same lineage, never crossing into a different explicit LedgerRef.
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			cl := &p.Sections[i].Claims[j]
			if cl.ID == target.ID || cl.Status == entry.PortraitStatusRejected {
				continue
			}
			clRefs := ClaimLedgerRefs(*cl)
			if ref != "" && len(clRefs) > 0 && !slices.Contains(clRefs, ref) {
				continue
			}
			if !claimMatchesTombstone(*cl, ts) {
				continue
			}
			sb := CaptureClaimSnapshot(*cl)
			cl.Status = entry.PortraitStatusRejected
			if now != "" {
				cl.UpdatedAt = now
			}
			cl.Revision++
			sa := CaptureClaimSnapshot(*cl)
			recordedRef := ClaimLedgerRef(*cl)
			if recordedRef == "" {
				recordedRef = ref
			}
			ops = append(ops, ClaimOp{
				ClaimID:           cl.ID,
				Dimension:         cl.Dimension,
				LedgerRef:         recordedRef,
				MatchedLedgerRefs: mergeSortedRefs(clRefs, []string{recordedRef, ref}),
				EvidenceIDs:       ClaimBaseEvidenceIDs(*cl),
				Before:            sb,
				After:             sa,
			})
		}
	}
	p.recount()
	return ops, []entry.LineageTombstone{ts}, true
}

func (p *Portrait) hasIndependentClaimTombstone(cl PortraitClaim, recordedRefs []string, opID string) bool {
	if p == nil || len(p.RejectedLineages) == 0 {
		return false
	}
	clRefs := ClaimLedgerRefs(cl)
	baseEv := ClaimBaseEvidenceIDs(cl)
	fpShown := norm.Q(cl.Shown())
	fpText := norm.Q(cl.Text)
	for _, ts := range p.RejectedLineages {
		if strings.TrimSpace(ts.OperationID) == opID {
			continue
		}
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsRef != "" {
			if slices.Contains(clRefs, tsRef) || slices.Contains(recordedRefs, tsRef) {
				return true
			}
			// Only skip cross-rule evidence/text matching when cl explicitly belongs to a
			// different ledger rule; an unlinked claim is still blocked by an independent rule
			// tombstone whose evidence or text fingerprint matches it.
			if len(clRefs) > 0 {
				continue
			}
		}
		if ts.TextFingerprint != "" && (ts.TextFingerprint == fpShown || ts.TextFingerprint == fpText) {
			return true
		}
		if len(baseEv) > 0 && ts.MatchesLineage("", baseEv) {
			return true
		}
	}
	return false
}

// UndoClaimsForOp restores only portrait claims from opID whose current version and state still
// match the operation's after-snapshot (and whose linked ledger rule did not stay retired/demoted
// due to conflict). Tombstones belonging to other operations or rules are never deleted, and
// portrait tombstones owned by opID for rules restored live in ledger are always cleared so a
// restored ledger rule is never ghosted via sharedRejectedLineages.
// The portrait-phase receipt is persisted onto p.UndoneRetirementOps so retries after a Phase 3
// ledger finalization failure return the exact committed result idempotently.
func (p *Portrait) UndoClaimsForOp(opID string, claims []ClaimOp, restoredLiveRules, conflictedBlockedRules map[string]bool) (restored []string, conflicts []ClaimUndoConflict, changed bool) {
	return p.undoClaimsForOp(opID, claims, restoredLiveRules, conflictedBlockedRules, true)
}

// RollbackClaimsForOp reverses an uncommitted operation's portrait mutations after a failed ledger
// write without recording an undo receipt in p.UndoneRetirementOps.
func (p *Portrait) RollbackClaimsForOp(opID string, claims []ClaimOp, restoredLiveRules, conflictedBlockedRules map[string]bool) (restored []string, conflicts []ClaimUndoConflict, changed bool) {
	return p.undoClaimsForOp(opID, claims, restoredLiveRules, conflictedBlockedRules, false)
}

func (p *Portrait) undoClaimsForOp(opID string, claims []ClaimOp, restoredLiveRules, conflictedBlockedRules map[string]bool, recordReceipt bool) (restored []string, conflicts []ClaimUndoConflict, changed bool) {
	if p == nil || strings.TrimSpace(opID) == "" {
		return nil, nil, false
	}
	opID = strings.TrimSpace(opID)
	if recordReceipt {
		if prev, ok := p.findUndoneRetirementOp(opID); ok {
			return prev.Restored, prev.Conflicts, false
		}
	}
	restoredRefs := map[string]bool{}
	conflictedRejectedRefs := map[string]bool{}
	var conflictedRejectedClaims []PortraitClaim
	var deletedUnlinkedTexts []string
	var restoredLiveEvidence []string

	for _, rec := range claims {
		var target *PortraitClaim
		for i := range p.Sections {
			for j := range p.Sections[i].Claims {
				if p.Sections[i].Claims[j].ID == rec.ClaimID {
					target = &p.Sections[i].Claims[j]
					break
				}
			}
			if target != nil {
				break
			}
		}
		if target == nil {
			conflicts = append(conflicts, ClaimUndoConflict{ClaimID: rec.ClaimID, Reason: "deleted"})
			recRefs := claimOpRefs(rec)
			if len(recRefs) > 0 {
				for _, r := range recRefs {
					if !restoredLiveRules[r] {
						conflictedRejectedRefs[r] = true
					}
				}
			} else if strings.TrimSpace(rec.Before.Text) != "" {
				deletedUnlinkedTexts = append(deletedUnlinkedTexts, rec.Before.Text)
			}
			continue
		}
		allRefs := mergeSortedRefs(ClaimLedgerRefs(*target), claimOpRefs(rec))
		linkedConflict := false
		for _, r := range allRefs {
			if conflictedBlockedRules[r] {
				linkedConflict = true
				break
			}
		}
		if linkedConflict {
			conflicts = append(conflicts, ClaimUndoConflict{ClaimID: rec.ClaimID, Reason: "linked_rule_conflict"})
			for _, r := range allRefs {
				if !restoredLiveRules[r] {
					conflictedRejectedRefs[r] = true
				}
			}
			if target.Status == entry.PortraitStatusRejected {
				conflictedRejectedClaims = append(conflictedRejectedClaims, *target)
			}
			continue
		}
		if reason, conflicted := p.checkClaimUndoConflict(*target, rec, opID); conflicted {
			conflicts = append(conflicts, ClaimUndoConflict{ClaimID: rec.ClaimID, Reason: reason})
			if target.Status == entry.PortraitStatusRejected {
				for _, r := range allRefs {
					if !restoredLiveRules[r] {
						conflictedRejectedRefs[r] = true
					}
				}
				conflictedRejectedClaims = append(conflictedRejectedClaims, *target)
			}
			continue
		}
		restoreClaimFromSnapshot(target, rec.Before, rec.After)
		restored = append(restored, target.ID)
		changed = true
		if target.Status != entry.PortraitStatusRejected {
			for _, r := range allRefs {
				restoredRefs[r] = true
			}
			restoredLiveEvidence = append(restoredLiveEvidence, ClaimBaseEvidenceIDs(*target)...)
		} else {
			// Restoring an already-rejected claim keeps it rejected: retain tombstone protection
			// unless the backing ledger rule was restored live or another tombstone already covers it.
			for _, r := range allRefs {
				if !restoredLiveRules[r] {
					conflictedRejectedRefs[r] = true
				}
			}
			conflictedRejectedClaims = append(conflictedRejectedClaims, *target)
		}
	}

	trackedClaimIDs := make(map[string]bool, len(claims))
	for _, rec := range claims {
		if rec.ClaimID != "" {
			trackedClaimIDs[rec.ClaimID] = true
		}
	}
	_, restoredLiveEvidence = normalizeBaseEvidenceSlice(restoredLiveEvidence)
	if p.cleanupPortraitTombstonesForUndo(opID, trackedClaimIDs, restoredRefs, restoredLiveRules, conflictedBlockedRules, conflictedRejectedRefs, conflictedRejectedClaims, deletedUnlinkedTexts, restoredLiveEvidence) {
		changed = true
	}
	if recordReceipt {
		p.recordUndoneRetirementOp(opID, restored, conflicts)
		changed = true
	}
	if changed {
		p.recount()
	}
	return restored, conflicts, changed
}

func (p *Portrait) checkClaimUndoConflict(cl PortraitClaim, rec ClaimOp, opID string) (string, bool) {
	var editText, editAt string
	if cl.UserEdit != nil {
		editText = cl.UserEdit.Text
		editAt = cl.UserEdit.At
	}
	if cl.Text != rec.After.Text || editText != rec.After.UserEditText || editAt != rec.After.UserEditAt {
		return "edited", true
	}
	if cl.Status != rec.After.Status {
		return "status_changed", true
	}
	if cl.Revision != rec.After.Revision {
		if cl.Status == entry.PortraitStatusRejected && rec.After.Status == entry.PortraitStatusRejected {
			return "re_rejected", true
		}
		return "modified_after_op", true
	}
	if !claimMatchesSnapshot(cl, rec.After) {
		return "modified_after_op", true
	}
	if rec.After.Status == entry.PortraitStatusRejected && rec.Before.Status != entry.PortraitStatusRejected && p.hasIndependentClaimTombstone(cl, claimOpRefs(rec), opID) {
		return "independently_rejected", true
	}
	return "", false
}

func (p *Portrait) scopedPreservedTombstoneForClaim(
	cl PortraitClaim,
	restoredRefs, restoredLiveRules map[string]bool,
	restoredLiveEvidence []string,
	markedBy, markedAt, reason string,
) entry.LineageTombstone {
	if cl.Status != entry.PortraitStatusRejected {
		return entry.LineageTombstone{}
	}
	clRef := ClaimLedgerRef(cl)
	if clRef != "" && !restoredLiveRules[clRef] && !restoredRefs[clRef] {
		return entry.LineageTombstone{
			LedgerRef:       clRef,
			EvidenceIDs:     subtractPortraitIDs(p.exclusiveEvidenceIDsForRef(clRef, ClaimBaseEvidenceIDs(cl)), restoredLiveEvidence),
			TextFingerprint: norm.Q(cl.Shown()),
			MarkedBy:        markedBy,
			MarkedAt:        markedAt,
			Reason:          reason,
		}
	}
	return entry.LineageTombstone{
		TextFingerprint: norm.Q(cl.Shown()),
		MarkedBy:        markedBy,
		MarkedAt:        markedAt,
		Reason:          reason,
	}
}

func (p *Portrait) cleanupPortraitTombstonesForUndo(
	opID string,
	trackedClaimIDs map[string]bool,
	restoredRefs, restoredLiveRules, conflictedBlockedRules, conflictedRejectedRefs map[string]bool,
	conflictedRejectedClaims []PortraitClaim,
	deletedUnlinkedTexts []string,
	restoredLiveEvidence []string,
) bool {
	if p == nil || len(p.RejectedLineages) == 0 {
		return false
	}
	otherRefTombstone := make(map[string]bool)
	for _, ts := range p.RejectedLineages {
		if strings.TrimSpace(ts.OperationID) != opID {
			if r := strings.TrimSpace(ts.LedgerRef); r != "" {
				otherRefTombstone[r] = true
			}
		}
	}
	changed := false
	out := make([]entry.LineageTombstone, 0, len(p.RejectedLineages))
	var preserved []entry.LineageTombstone
	var removedOpTombstones []entry.LineageTombstone
	for _, ts := range p.RejectedLineages {
		tsOp := strings.TrimSpace(ts.OperationID)
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsOp == opID {
			if tsRef != "" {
				// If the backing ledger rule was restored live, never leave opID's portrait tombstone
				// behind to ghost the restored rule via sharedRejectedLineages.
				if restoredLiveRules[tsRef] {
					removedOpTombstones = append(removedOpTombstones, ts)
					changed = true
					continue
				}
				// If another claim with the same LedgerRef was restored, preserve only text-scoped
				// tombstones for any conflicted still-rejected claims rather than a LedgerRef-wide block.
				if restoredRefs[tsRef] {
					for _, cl := range conflictedRejectedClaims {
						if ClaimLedgerRef(cl) == tsRef {
							preserved = append(preserved, entry.LineageTombstone{
								TextFingerprint: norm.Q(cl.Shown()),
								MarkedBy:        ts.MarkedBy,
								MarkedAt:        ts.MarkedAt,
								Reason:          ts.Reason,
							})
						}
					}
					removedOpTombstones = append(removedOpTombstones, ts)
					changed = true
					continue
				}
				if conflictedBlockedRules[tsRef] || conflictedRejectedRefs[tsRef] {
					// If another independent tombstone (e.g. a subsequent re-retirement op) already
					// protects tsRef, drop opID's tombstone cleanly rather than leaving a legacy duplicate.
					if otherRefTombstone[tsRef] {
						changed = true
						continue
					}
					kept := ts
					kept.OperationID = ""
					if len(restoredLiveEvidence) > 0 && len(kept.EvidenceIDs) > 0 {
						kept.EvidenceIDs = subtractPortraitIDs(kept.EvidenceIDs, restoredLiveEvidence)
					}
					out = append(out, kept)
					changed = true
					continue
				}
				removedOpTombstones = append(removedOpTombstones, ts)
				changed = true
				continue
			}
			// Untargeted op tombstone: preserve strictly scoped tombstones for conflicted rejected
			// claims and deleted unlinked claims without leaking shared evidence or restored refs.
			for _, cl := range conflictedRejectedClaims {
				if scoped := p.scopedPreservedTombstoneForClaim(cl, restoredRefs, restoredLiveRules, restoredLiveEvidence, ts.MarkedBy, ts.MarkedAt, ts.Reason); !scoped.Empty() {
					preserved = append(preserved, scoped)
				}
			}
			for _, txt := range deletedUnlinkedTexts {
				if fp := norm.Q(txt); fp != "" {
					preserved = append(preserved, entry.LineageTombstone{
						TextFingerprint: fp,
						MarkedBy:        ts.MarkedBy,
						MarkedAt:        ts.MarkedAt,
						Reason:          ts.Reason,
					})
				}
			}
			removedOpTombstones = append(removedOpTombstones, ts)
			changed = true
			continue
		}
		// Never delete another operation's or legacy tombstone.
		if tsRef != "" && !restoredRefs[tsRef] && !restoredLiveRules[tsRef] && len(restoredLiveEvidence) > 0 && len(ts.EvidenceIDs) > 0 {
			narrowed := subtractPortraitIDs(ts.EvidenceIDs, restoredLiveEvidence)
			if !slices.Equal(narrowed, ts.EvidenceIDs) {
				ts.EvidenceIDs = narrowed
				changed = true
			}
		}
		out = append(out, ts)
	}
	if len(out) == 0 {
		p.RejectedLineages = nil
	} else {
		p.RejectedLineages = out
	}
	for _, pts := range preserved {
		if p.AddLineageTombstone(pts) {
			changed = true
		}
	}
	// Ensure every conflicted/still-rejected claim remains covered by a strictly scoped tombstone
	// so a subsequent portrait.Build never synthesizes an unscoped evidence tombstone that leaks
	// shared evidence back onto restored live rules.
	for _, cl := range conflictedRejectedClaims {
		if cl.Status != entry.PortraitStatusRejected {
			continue
		}
		if claimMatchesAnyTombstone(cl, p.RejectedLineages) {
			continue
		}
		if scoped := p.scopedPreservedTombstoneForClaim(cl, restoredRefs, restoredLiveRules, restoredLiveEvidence, "portrait_reject", cl.UpdatedAt, "portrait_rejected"); !scoped.Empty() && p.AddLineageTombstone(scoped) {
			changed = true
		}
	}
	if p.dropOrphanedBuildRejectedClaims(removedOpTombstones, trackedClaimIDs) {
		changed = true
	}
	return changed
}
