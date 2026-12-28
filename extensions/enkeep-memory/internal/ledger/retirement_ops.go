package ledger

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// MaxRetirementOps bounds the persisted operation undo history in ledger-state.json.
const MaxRetirementOps = 256

// Operation kinds recorded for local operation-scoped retirement undo.
const (
	RetireOpLedgerRule     = "ledger_retire"
	RetireOpConflictRetire = "conflict_retire"
	RetireOpPortraitReject = "portrait_reject"
	RetireOpLineageRetire  = "lineage_retire"
)

// Undo conflict reason codes reported per skipped item.
const (
	ConflictDeleted               = "deleted"
	ConflictMerged                = "merged"
	ConflictEdited                = "edited"
	ConflictStatusChanged         = "status_changed"
	ConflictReRetired             = "re_retired"
	ConflictReRejected            = "re_rejected"
	ConflictModifiedAfterOp       = "modified_after_op"
	ConflictIndependentlyRejected = "independently_rejected"
	ConflictLinkedRuleConflict    = "linked_rule_conflict"
)

// Sentinel errors returned by retirement and undo operations.
var (
	ErrRetirementOpNotFound = errors.New("retirement operation not found")
	ErrInvalidRetirementOp  = errors.New("invalid retirement operation")
	ErrNoRetirementTargets  = errors.New("no eligible rules to retire")
)

var localOpNonce atomic.Uint64

// NewLocalRetirementOpID generates a collision-free local operation ID without requiring
// a pre-write to ledger-state.json (combining a monotonic process nonce with crypto/rand bytes).
func NewLocalRetirementOpID(seqHint uint64) string {
	n := localOpNonce.Add(1)
	seq := seqHint + 1
	if n > seq {
		seq = n
	}
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		h := fnv.New64a()
		fmt.Fprintf(h, "%d|%d", seq, n)
		sum := h.Sum(nil)
		copy(buf[:], sum[:6])
	}
	return fmt.Sprintf("rop-%06d-%s", seq, hex.EncodeToString(buf[:]))
}

// RuleStateSnapshot captures a rule's version and lifecycle state before or after an operation.
type RuleStateSnapshot struct {
	Revision         uint64          `json:"revision,omitempty"`
	Status           RuleStatus      `json:"status"`
	ConfirmedBy      string          `json:"confirmed_by,omitempty"`
	ConfirmedAt      string          `json:"confirmed_at,omitempty"`
	HardReason       string          `json:"hard_reason,omitempty"`
	Text             string          `json:"text"`
	CompactText      string          `json:"compact_text,omitempty"`
	UserEdited       bool            `json:"user_edited,omitempty"`
	MergedInto       string          `json:"merged_into,omitempty"`
	SupersedesRuleID string          `json:"supersedes_rule_id,omitempty"`
	CounterIDs       []string        `json:"counter_ids,omitempty"`
	CounterCount     int             `json:"counter_count,omitempty"`
	CounterDays      []string        `json:"counter_days,omitempty"`
	CounterEvents    []SightingEvent `json:"counter_events,omitempty"`
}

// Clone returns a deep copy of snap.
func (snap RuleStateSnapshot) Clone() RuleStateSnapshot {
	snap.CounterIDs = slices.Clone(snap.CounterIDs)
	snap.CounterDays = slices.Clone(snap.CounterDays)
	snap.CounterEvents = slices.Clone(snap.CounterEvents)
	return snap
}

// RuleOpRecord records one ledger rule's before and after snapshots within a retirement operation.
type RuleOpRecord struct {
	RuleID string            `json:"rule_id"`
	Before RuleStateSnapshot `json:"before"`
	After  RuleStateSnapshot `json:"after"`
}

// Clone returns a deep copy of rec.
func (rec RuleOpRecord) Clone() RuleOpRecord {
	rec.Before = rec.Before.Clone()
	rec.After = rec.After.Clone()
	return rec
}

// ClaimStateSnapshot captures a portrait claim's version and lifecycle state before or after an operation.
type ClaimStateSnapshot struct {
	Revision     uint64 `json:"revision,omitempty"`
	Status       string `json:"status"`
	Text         string `json:"text"`
	UserEditText string `json:"user_edit_text,omitempty"`
	UserEditAt   string `json:"user_edit_at,omitempty"`
	SourceKind   string `json:"source_kind,omitempty"`
	Confidence   string `json:"confidence,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// ClaimOpRecord records one portrait claim's before and after snapshots within a retirement operation.
type ClaimOpRecord struct {
	ClaimID           string             `json:"claim_id"`
	Dimension         string             `json:"dimension,omitempty"`
	LedgerRef         string             `json:"ledger_ref,omitempty"`
	MatchedLedgerRefs []string           `json:"matched_ledger_refs,omitempty"`
	EvidenceIDs       []string           `json:"evidence_ids,omitempty"`
	Before            ClaimStateSnapshot `json:"before"`
	After             ClaimStateSnapshot `json:"after"`
}

// Clone returns a deep copy of rec with independent slice backing arrays.
func (rec ClaimOpRecord) Clone() ClaimOpRecord {
	rec.MatchedLedgerRefs = slices.Clone(rec.MatchedLedgerRefs)
	rec.EvidenceIDs = slices.Clone(rec.EvidenceIDs)
	return rec
}

func cloneClaimOpRecords(src []ClaimOpRecord) []ClaimOpRecord {
	if len(src) == 0 {
		return nil
	}
	out := make([]ClaimOpRecord, len(src))
	for i, rec := range src {
		out[i] = rec.Clone()
	}
	return out
}

func slicesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		if x != "" && slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// UndoConflict describes one item skipped during operation-scoped undo because an independent
// modification occurred after the operation.
type UndoConflict struct {
	Kind   string `json:"kind"` // "rule" | "claim"
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// UndoSummary reports the exact outcome of undoing one retirement operation.
type UndoSummary struct {
	OperationID    string         `json:"operation_id"`
	AlreadyUndone  bool           `json:"already_undone,omitempty"`
	UndoneAt       string         `json:"undone_at,omitempty"`
	RestoredRules  []string       `json:"restored_rules,omitempty"`
	RestoredClaims []string       `json:"restored_claims,omitempty"`
	Conflicts      []UndoConflict `json:"conflicts,omitempty"`
}

// Clone returns a deep copy of u with independent slice backing arrays.
func (u UndoSummary) Clone() UndoSummary {
	u.RestoredRules = slices.Clone(u.RestoredRules)
	u.RestoredClaims = slices.Clone(u.RestoredClaims)
	u.Conflicts = slices.Clone(u.Conflicts)
	return u
}

// RestoredCount returns the total number of ledger rules and portrait claims restored.
func (u UndoSummary) RestoredCount() int {
	return len(u.RestoredRules) + len(u.RestoredClaims)
}

// RetirementOperation persists one local retirement or conflict-elimination action for safe undo.
type RetirementOperation struct {
	ID                 string                   `json:"id"`
	Kind               string                   `json:"kind"`
	TargetRuleID       string                   `json:"target_rule_id,omitempty"`
	TargetClaimID      string                   `json:"target_claim_id,omitempty"`
	WinnerRuleID       string                   `json:"winner_rule_id,omitempty"`
	MarkedBy           string                   `json:"marked_by,omitempty"`
	Reason             string                   `json:"reason,omitempty"`
	At                 string                   `json:"at"`
	Rules              []RuleOpRecord           `json:"rules,omitempty"`
	Claims             []ClaimOpRecord          `json:"claims,omitempty"`
	LedgerTombstones   []entry.LineageTombstone `json:"ledger_tombstones,omitempty"`
	PortraitTombstones []entry.LineageTombstone `json:"portrait_tombstones,omitempty"`
	LedgerUndoneAt     string                   `json:"ledger_undone_at,omitempty"`
	UndoneAt           string                   `json:"undone_at,omitempty"`
	UndoResult         *UndoSummary             `json:"undo_result,omitempty"`
}

// Clone returns a deep copy of op so callers never alias slices or pointers inside an immutable State snapshot.
func (op RetirementOperation) Clone() RetirementOperation {
	if len(op.Rules) > 0 {
		rules := make([]RuleOpRecord, len(op.Rules))
		for i, r := range op.Rules {
			rules[i] = r.Clone()
		}
		op.Rules = rules
	}
	op.Claims = cloneClaimOpRecords(op.Claims)
	if len(op.LedgerTombstones) > 0 {
		lts := make([]entry.LineageTombstone, len(op.LedgerTombstones))
		for i, ts := range op.LedgerTombstones {
			ts.EvidenceIDs = slices.Clone(ts.EvidenceIDs)
			lts[i] = ts
		}
		op.LedgerTombstones = lts
	}
	if len(op.PortraitTombstones) > 0 {
		pts := make([]entry.LineageTombstone, len(op.PortraitTombstones))
		for i, ts := range op.PortraitTombstones {
			ts.EvidenceIDs = slices.Clone(ts.EvidenceIDs)
			pts[i] = ts
		}
		op.PortraitTombstones = pts
	}
	if op.UndoResult != nil {
		cp := op.UndoResult.Clone()
		op.UndoResult = &cp
	}
	return op
}

// RuleRestoreInfo carries the metadata needed to clean up matching portrait tombstones after an
// explicit single-rule restore without touching other rules sharing evidence or newer rejections.
type RuleRestoreInfo struct {
	RuleID               string
	ExclusiveEvidenceIDs []string
	AllEvidenceIDs       []string
	Text                 string
	RestoredAt           string
	AllowedOpIDs         []string
}

// UndoLedgerPhase captures the result of executing Phase 1 (ledger side) of a two-phase cross-store undo.
type UndoLedgerPhase struct {
	Op                     RetirementOperation
	Summary                UndoSummary
	AlreadyUndone          bool
	NeedsPortraitUndo      bool
	LedgerMutated          bool
	RestoredLiveRules      map[string]bool
	ConflictedBlockedRules map[string]bool
}

// CaptureRuleSnapshot returns a deep-copied snapshot of r's current version and lifecycle fields.
func CaptureRuleSnapshot(r *LedgerRule) RuleStateSnapshot {
	if r == nil {
		return RuleStateSnapshot{}
	}
	return RuleStateSnapshot{
		Revision:         r.Revision,
		Status:           r.Status,
		ConfirmedBy:      r.ConfirmedBy,
		ConfirmedAt:      r.ConfirmedAt,
		HardReason:       r.HardReason,
		Text:             r.Text,
		CompactText:      r.CompactText,
		UserEdited:       r.UserEdited,
		MergedInto:       r.MergedInto,
		SupersedesRuleID: r.SupersedesRuleID,
		CounterIDs:       slices.Clone(r.CounterIDs),
		CounterCount:     r.CounterCount,
		CounterDays:      slices.Clone(r.CounterDays),
		CounterEvents:    slices.Clone(r.CounterEvents),
	}
}

func ruleMatchesSnapshot(r *LedgerRule, snap RuleStateSnapshot) bool {
	if r == nil {
		return false
	}
	return r.Revision == snap.Revision &&
		r.Status == snap.Status &&
		r.ConfirmedBy == snap.ConfirmedBy &&
		r.ConfirmedAt == snap.ConfirmedAt &&
		r.HardReason == snap.HardReason &&
		r.Text == snap.Text &&
		r.CompactText == snap.CompactText &&
		r.UserEdited == snap.UserEdited &&
		r.MergedInto == snap.MergedInto &&
		r.SupersedesRuleID == snap.SupersedesRuleID &&
		r.CounterCount == snap.CounterCount &&
		slices.Equal(r.CounterIDs, snap.CounterIDs) &&
		slices.Equal(r.CounterDays, snap.CounterDays) &&
		slices.Equal(r.CounterEvents, snap.CounterEvents)
}

func restoreRuleFromSnapshot(r *LedgerRule, before, after RuleStateSnapshot) {
	r.Status = before.Status
	r.ConfirmedBy = before.ConfirmedBy
	r.ConfirmedAt = before.ConfirmedAt
	r.HardReason = before.HardReason
	r.Text = before.Text
	r.CompactText = before.CompactText
	r.UserEdited = before.UserEdited
	r.MergedInto = before.MergedInto
	r.SupersedesRuleID = before.SupersedesRuleID
	r.CounterIDs = slices.Clone(before.CounterIDs)
	r.CounterCount = before.CounterCount
	r.CounterDays = slices.Clone(before.CounterDays)
	r.CounterEvents = slices.Clone(before.CounterEvents)
	r.PendingPortraitRestore = nil
	r.Revision = max(r.Revision, after.Revision) + 1
}

func subtractIDs(list, remove []string) []string {
	if len(list) == 0 || len(remove) == 0 {
		return list
	}
	rm := make(map[string]bool, len(remove))
	for _, id := range remove {
		if b := BaseEntryID(id); b != "" {
			rm[b] = true
		}
	}
	var out []string
	for _, id := range list {
		b := BaseEntryID(id)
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

// ExclusiveEvidenceIDsForRule returns the subset of evIDs that are not referenced by any other
// distinct rule in s (excluding rules merged into ruleID).
func (s *State) ExclusiveEvidenceIDsForRule(ruleID string, evIDs []string) []string {
	normIDs := normalizeBaseIDSlice(evIDs)
	if s == nil || len(normIDs) == 0 {
		return normIDs
	}
	target := strings.TrimSpace(ruleID)
	if r := s.Resolve(target); r != nil {
		target = r.ID
	}
	shared := make(map[string]bool)
	for _, other := range s.Rules {
		if other == nil || other.ID == target {
			continue
		}
		if target != "" && other.MergedInto == target {
			continue
		}
		for _, oid := range other.BaseEvidenceIDs() {
			shared[oid] = true
		}
	}
	var out []string
	for _, id := range normIDs {
		if !shared[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *State) otherRetiredRulesSharingEvidence(excludeRuleID string, evIDs []string) []*LedgerRule {
	if s == nil || len(evIDs) == 0 {
		return nil
	}
	want := make(map[string]bool, len(evIDs))
	for _, id := range evIDs {
		if b := BaseEntryID(id); b != "" {
			want[b] = true
		}
	}
	exclude := strings.TrimSpace(excludeRuleID)
	var out []*LedgerRule
	for _, r := range s.Rules {
		if r == nil || r.ID == exclude || r.Status != StatusRetired || r.MergedInto != "" {
			continue
		}
		for _, eid := range r.BaseEvidenceIDs() {
			if want[eid] {
				out = append(out, r)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *State) nextRetirementOpID(preferred string) string {
	s.init()
	s.RetirementOpSeq++
	if p := strings.TrimSpace(preferred); p != "" && s.findRetirementOpIndex(p) < 0 {
		return p
	}
	return NewLocalRetirementOpID(s.RetirementOpSeq)
}

func (op RetirementOperation) isHalfUndone() bool {
	return op.LedgerUndoneAt != "" && op.UndoneAt == ""
}

func (s *State) pruneRetirementOpsExcept(keepOpID string, allowActiveFallback bool) {
	keep := strings.TrimSpace(keepOpID)
	for len(s.RetirementOps) > MaxRetirementOps {
		evictIdx := -1
		// Priority 1: oldest fully undone operation (excluding keepOpID so an operation just
		// finalized remains available for an immediate idempotent repeat undo).
		for i := range s.RetirementOps {
			op := s.RetirementOps[i]
			if op.UndoneAt != "" && (keep == "" || op.ID != keep) {
				evictIdx = i
				break
			}
		}
		// Priority 2 (append path only): oldest not-yet-undone operation (LedgerUndoneAt == "" &&
		// UndoneAt == ""), strictly skipping every half-undone operation (LedgerUndoneAt != "" &&
		// UndoneAt == "") and excluding keepOpID so a newly appended op is never immediately evicted.
		// Finalize paths pass allowActiveFallback=false so completing an undo never evicts a live
		// not-yet-undone operation during temporary half-undone overflow.
		if evictIdx < 0 && allowActiveFallback {
			for i := range s.RetirementOps {
				op := s.RetirementOps[i]
				if !op.isHalfUndone() && (keep == "" || op.ID != keep) {
					evictIdx = i
					break
				}
			}
		}
		// Retain all remaining entries if no eligible eviction candidate exists.
		if evictIdx < 0 {
			break
		}
		s.RetirementOps = append(s.RetirementOps[:evictIdx], s.RetirementOps[evictIdx+1:]...)
	}
}

func (s *State) appendRetirementOp(op RetirementOperation) {
	s.init()
	s.RetirementOps = append(s.RetirementOps, op)
	s.pruneRetirementOpsExcept(op.ID, true)
}

func (s *State) findRetirementOpIndex(opID string) int {
	if s == nil {
		return -1
	}
	want := strings.TrimSpace(opID)
	if want == "" {
		return -1
	}
	for i := range s.RetirementOps {
		if s.RetirementOps[i].ID == want {
			return i
		}
	}
	return -1
}

// FindRetirementOp returns a deep copy of the persisted retirement operation with id, if present.
func (s *State) FindRetirementOp(opID string) (RetirementOperation, bool) {
	idx := s.findRetirementOpIndex(opID)
	if idx < 0 {
		return RetirementOperation{}, false
	}
	return s.RetirementOps[idx].Clone(), true
}

// RecentUndoableRetirementOps returns up to limit most recent not-yet-undone retirement operations
// (newest first) that still have at least one restorable item or tombstone.
func (s *State) RecentUndoableRetirementOps(limit int) []RetirementOperation {
	if s == nil || len(s.RetirementOps) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	var out []RetirementOperation
	for i := len(s.RetirementOps) - 1; i >= 0 && len(out) < limit; i-- {
		op := s.RetirementOps[i]
		if op.UndoneAt != "" {
			continue
		}
		if len(op.Rules) == 0 && len(op.Claims) == 0 && len(op.PortraitTombstones) == 0 && len(op.LedgerTombstones) == 0 {
			continue
		}
		out = append(out, op.Clone())
	}
	return out
}

// ActiveRetirementOpForRule returns the most recent not-yet-undone retirement operation whose
// recorded after-snapshot still matches ruleID's current state without conflict.
func (s *State) ActiveRetirementOpForRule(ruleID string) (RetirementOperation, bool) {
	if s == nil {
		return RetirementOperation{}, false
	}
	id := strings.TrimSpace(ruleID)
	if id == "" {
		return RetirementOperation{}, false
	}
	for i := len(s.RetirementOps) - 1; i >= 0; i-- {
		op := s.RetirementOps[i]
		if op.UndoneAt != "" || op.LedgerUndoneAt != "" {
			continue
		}
		for _, rec := range op.Rules {
			if rec.RuleID != id {
				continue
			}
			if _, conflicted := s.checkRuleUndoConflict(rec, op.ID); !conflicted {
				return op.Clone(), true
			}
		}
	}
	return RetirementOperation{}, false
}

func canonicalTombstoneSlice(src []entry.LineageTombstone) []entry.LineageTombstone {
	if len(src) == 0 {
		return nil
	}
	out := make([]entry.LineageTombstone, 0, len(src))
	for _, ts := range src {
		c := ts.Canonical()
		if !c.Empty() {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RetireRuleOperation retires only the single targeted rule id, persists a unique local operation ID
// with before/after version snapshots, and writes a rule-scoped tombstone carrying only evidence IDs
// exclusive to that rule so sibling rules sharing evidence are never collaterally retired or blocked.
func (s *State) RetireRuleOperation(id, markedBy, at, reason string) (RetirementOperation, bool) {
	return s.RetireRuleOperationWithPortrait("", id, markedBy, at, reason, nil, nil)
}

// RetireRuleOperationWithPortrait retires rule id under preferredOpID (when provided) and attaches
// already-captured portrait claims and tombstones in a single atomic state mutation.
func (s *State) RetireRuleOperationWithPortrait(
	preferredOpID, id, markedBy, at, reason string,
	claims []ClaimOpRecord,
	portraitTombstones []entry.LineageTombstone,
) (RetirementOperation, bool) {
	if s == nil {
		return RetirementOperation{}, false
	}
	s.init()
	r := s.Resolve(id)
	if r == nil {
		return RetirementOperation{}, false
	}
	markedBy = strings.TrimSpace(markedBy)
	if markedBy == "" {
		markedBy = "ledger_retire"
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "retired"
	}
	at = strings.TrimSpace(at)

	opID := s.nextRetirementOpID(preferredOpID)
	before := CaptureRuleSnapshot(r)
	r.Status = StatusRetired
	r.PendingPortraitRestore = nil
	r.Revision++
	after := CaptureRuleSnapshot(r)

	exclEv := s.ExclusiveEvidenceIDsForRule(r.ID, r.BaseEvidenceIDs())
	ts := entry.LineageTombstone{
		LedgerRef:       r.ID,
		EvidenceIDs:     exclEv,
		TextFingerprint: norm.Q(r.Text),
		MarkedBy:        markedBy,
		MarkedAt:        at,
		Reason:          reason,
		OperationID:     opID,
	}
	s.AddLineageTombstone(ts)
	if at != "" {
		s.UpdatedAt = at
	}

	op := RetirementOperation{
		ID:                 opID,
		Kind:               RetireOpLedgerRule,
		TargetRuleID:       r.ID,
		MarkedBy:           markedBy,
		Reason:             reason,
		At:                 at,
		Rules:              []RuleOpRecord{{RuleID: r.ID, Before: before, After: after}},
		Claims:             cloneClaimOpRecords(claims),
		LedgerTombstones:   []entry.LineageTombstone{ts.Canonical()},
		PortraitTombstones: canonicalTombstoneSlice(portraitTombstones),
	}
	s.appendRetirementOp(op)
	return op.Clone(), true
}

// RetireConflictOperation atomically retires one or more conflicting loser rules under a single
// local operation ID, optionally recording SupersedesRuleID on winnerID. Every affected rule's
// before/after state and revision snapshot is persisted so UndoRetirementOperation can reverse
// only the unmodified items from this exact operation.
func (s *State) RetireConflictOperation(winnerID string, loserIDs []string, markedBy, at, reason string) (RetirementOperation, error) {
	return s.RetireConflictOperationWithPortrait("", winnerID, loserIDs, markedBy, at, reason, nil, nil)
}

// RetireConflictOperationWithPortrait performs conflict retirement under preferredOpID (when
// provided) and attaches already-captured portrait claims and tombstones in one atomic mutation.
func (s *State) RetireConflictOperationWithPortrait(
	preferredOpID, winnerID string,
	loserIDs []string,
	markedBy, at, reason string,
	claims []ClaimOpRecord,
	portraitTombstones []entry.LineageTombstone,
) (RetirementOperation, error) {
	if s == nil {
		return RetirementOperation{}, ErrInvalidRetirementOp
	}
	s.init()
	markedBy = strings.TrimSpace(markedBy)
	if markedBy == "" {
		markedBy = "conflict_retire"
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "conflict_retired"
	}
	at = strings.TrimSpace(at)

	var winner *LedgerRule
	if strings.TrimSpace(winnerID) != "" {
		winner = s.Resolve(winnerID)
	}

	seen := map[string]bool{}
	var targets []*LedgerRule
	for _, rawID := range loserIDs {
		r := s.Resolve(rawID)
		if r == nil || seen[r.ID] {
			continue
		}
		if winner != nil && r.ID == winner.ID {
			continue
		}
		if IsConfirmedHardRule(r) && !strings.EqualFold(markedBy, "ledger_retire") {
			logHardPolicyEvent(r, "tombstone_isolated", "requires_rule_page_retirement")
			continue
		}
		seen[r.ID] = true
		targets = append(targets, r)
	}
	if len(targets) == 0 {
		return RetirementOperation{}, ErrNoRetirementTargets
	}

	opID := s.nextRetirementOpID(preferredOpID)
	var records []RuleOpRecord
	var tombstones []entry.LineageTombstone
	for _, r := range targets {
		before := CaptureRuleSnapshot(r)
		r.Status = StatusRetired
		r.PendingPortraitRestore = nil
		r.Revision++
		after := CaptureRuleSnapshot(r)
		records = append(records, RuleOpRecord{RuleID: r.ID, Before: before, After: after})

		exclEv := s.ExclusiveEvidenceIDsForRule(r.ID, r.BaseEvidenceIDs())
		ts := entry.LineageTombstone{
			LedgerRef:       r.ID,
			EvidenceIDs:     exclEv,
			TextFingerprint: norm.Q(r.Text),
			MarkedBy:        markedBy,
			MarkedAt:        at,
			Reason:          reason,
			OperationID:     opID,
		}
		s.AddLineageTombstone(ts)
		tombstones = append(tombstones, ts.Canonical())
	}

	winnerRecordedID := ""
	if winner != nil && winner.Status != StatusRetired {
		winnerRecordedID = winner.ID
		firstLoser := targets[0].ID
		if winner.SupersedesRuleID != firstLoser {
			wBefore := CaptureRuleSnapshot(winner)
			winner.SupersedesRuleID = firstLoser
			winner.Revision++
			wAfter := CaptureRuleSnapshot(winner)
			records = append(records, RuleOpRecord{RuleID: winner.ID, Before: wBefore, After: wAfter})
		}
	}

	if at != "" {
		s.UpdatedAt = at
	}
	op := RetirementOperation{
		ID:                 opID,
		Kind:               RetireOpConflictRetire,
		TargetRuleID:       targets[0].ID,
		WinnerRuleID:       winnerRecordedID,
		MarkedBy:           markedBy,
		Reason:             reason,
		At:                 at,
		Rules:              records,
		Claims:             cloneClaimOpRecords(claims),
		LedgerTombstones:   tombstones,
		PortraitTombstones: canonicalTombstoneSlice(portraitTombstones),
	}
	s.appendRetirementOp(op)
	return op.Clone(), nil
}

// RetirePortraitLinkedOperation records a portrait-rejection operation in s using preferredOpID
// (when provided) and attaches any already-captured portrait claims and tombstones atomically.
// It resolves canonical MergedInto targets and evaluates confirmed-hard isolation inside ledger state,
// returning the persisted op clone and whether confirmed-hard isolation applied.
func (s *State) RetirePortraitLinkedOperation(
	preferredOpID, ledgerRef string,
	evidenceIDs []string,
	text, markedBy, at, reason, counterID, claimID string,
	claims []ClaimOpRecord,
	portraitTombstones []entry.LineageTombstone,
) (RetirementOperation, bool) {
	if s == nil {
		return RetirementOperation{}, false
	}
	s.init()
	markedBy = strings.TrimSpace(markedBy)
	if markedBy == "" {
		markedBy = "portrait_reject"
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "portrait_rejected"
	}
	day := dayPrefix(at)
	ref := strings.TrimSpace(ledgerRef)
	canonRef := ref
	var resolvedRule *LedgerRule
	if ref != "" {
		resolvedRule = s.Resolve(ref)
		if resolvedRule != nil {
			canonRef = resolvedRule.ID
		}
	}
	isolatedHard := resolvedRule != nil && IsConfirmedHardRule(resolvedRule)

	opID := s.nextRetirementOpID(preferredOpID)
	op := RetirementOperation{
		ID:            opID,
		Kind:          RetireOpPortraitReject,
		TargetRuleID:  canonRef,
		TargetClaimID: strings.TrimSpace(claimID),
		MarkedBy:      markedBy,
		Reason:        reason,
		At:            day,
		Claims:        cloneClaimOpRecords(claims),
	}
	for _, pts := range portraitTombstones {
		c := pts.Canonical()
		if !c.Empty() {
			op.PortraitTombstones = append(op.PortraitTombstones, c)
		}
	}

	if isolatedHard {
		// An independent portrait rejection on a confirmed-hard rule supersedes any older pending
		// portrait reconciliation so a subsequent confirm/promote retry never overwrites it.
		if resolvedRule != nil {
			resolvedRule.PendingPortraitRestore = nil
		}
		s.appendRetirementOp(op)
		return op.Clone(), true
	}

	normIDs := normalizeBaseIDSlice(evidenceIDs)
	addCounter := func(r *LedgerRule) {
		if r == nil || counterID == "" {
			return
		}
		if !slices.Contains(r.CounterIDs, counterID) {
			r.CounterIDs = append(r.CounterIDs, counterID)
		}
		if len(r.CounterIDs) > r.CounterCount {
			r.CounterCount = len(r.CounterIDs)
		}
		if day != "" && !slices.Contains(r.CounterDays, day) {
			r.CounterDays = append(r.CounterDays, day)
			sort.Strings(r.CounterDays)
		}
		if !slices.ContainsFunc(r.CounterEvents, func(ev SightingEvent) bool { return ev.ID == counterID }) {
			r.CounterEvents = append(r.CounterEvents, SightingEvent{
				ID:    counterID,
				Day:   day,
				Quote: reason,
			})
		}
	}

	if canonRef != "" {
		if resolvedRule != nil {
			effText := text
			if strings.TrimSpace(effText) == "" {
				effText = resolvedRule.Text
			}
			exclEv := s.ExclusiveEvidenceIDsForRule(resolvedRule.ID, append(slices.Clone(normIDs), resolvedRule.BaseEvidenceIDs()...))
			before := CaptureRuleSnapshot(resolvedRule)
			resolvedRule.Status = StatusRetired
			resolvedRule.PendingPortraitRestore = nil
			addCounter(resolvedRule)
			resolvedRule.Revision++
			after := CaptureRuleSnapshot(resolvedRule)
			op.Rules = append(op.Rules, RuleOpRecord{RuleID: resolvedRule.ID, Before: before, After: after})

			ts := entry.LineageTombstone{
				LedgerRef:       resolvedRule.ID,
				EvidenceIDs:     exclEv,
				TextFingerprint: norm.Q(effText),
				MarkedBy:        markedBy,
				MarkedAt:        day,
				Reason:          reason,
				OperationID:     opID,
			}
			s.AddLineageTombstone(ts)
			op.LedgerTombstones = append(op.LedgerTombstones, ts.Canonical())
		} else {
			ts := entry.LineageTombstone{
				LedgerRef:       canonRef,
				EvidenceIDs:     s.ExclusiveEvidenceIDsForRule(canonRef, normIDs),
				TextFingerprint: norm.Q(text),
				MarkedBy:        markedBy,
				MarkedAt:        day,
				Reason:          reason,
				OperationID:     opID,
			}
			if !ts.Empty() {
				s.AddLineageTombstone(ts)
				op.LedgerTombstones = append(op.LedgerTombstones, ts.Canonical())
			}
		}
	} else {
		ts := entry.LineageTombstone{
			EvidenceIDs:     normIDs,
			TextFingerprint: norm.Q(text),
			MarkedBy:        markedBy,
			MarkedAt:        day,
			Reason:          reason,
			OperationID:     opID,
		}
		if !ts.Empty() {
			var matched []*LedgerRule
			for _, r := range s.Rules {
				if r == nil || r.Status == StatusRetired {
					continue
				}
				if ts.MatchesLineage(r.ID, r.BaseEvidenceIDs()) ||
					(ts.TextFingerprint != "" && norm.Q(r.Text) == ts.TextFingerprint) {
					if IsConfirmedHardRule(r) {
						logHardPolicyEvent(r, "tombstone_isolated", "requires_rule_page_retirement")
						r.PendingPortraitRestore = nil
						continue
					}
					matched = append(matched, r)
				}
			}
			sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
			matchedIDs := make([]string, 0, len(matched))
			for _, r := range matched {
				before := CaptureRuleSnapshot(r)
				r.Status = StatusRetired
				r.PendingPortraitRestore = nil
				addCounter(r)
				r.Revision++
				after := CaptureRuleSnapshot(r)
				op.Rules = append(op.Rules, RuleOpRecord{RuleID: r.ID, Before: before, After: after})
				matchedIDs = append(matchedIDs, r.ID)
			}
			if len(matched) > 0 {
				ruleEvs := make([][]string, len(matched))
				ruleFPs := make([]string, len(matched))
				for j, r := range matched {
					ruleEvs[j] = r.BaseEvidenceIDs()
					ruleFPs[j] = norm.Q(r.Text)
				}
				for i := range op.Claims {
					curRef := strings.TrimSpace(op.Claims[i].LedgerRef)
					isTarget := op.TargetClaimID != "" && op.Claims[i].ClaimID == op.TargetClaimID
					if !isTarget && curRef != "" {
						continue
					}
					claimEv := normalizeBaseIDSlice(op.Claims[i].EvidenceIDs)
					fpText := norm.Q(op.Claims[i].Before.Text)
					fpEdit := norm.Q(op.Claims[i].Before.UserEditText)
					var claimMatchedIDs []string
					if isTarget || (ts.TextFingerprint != "" && (fpText == ts.TextFingerprint || fpEdit == ts.TextFingerprint)) {
						// The target claim (and any unlinked sibling sharing its exact text fingerprint)
						// directly caused every rule in matched to retire and shares any text-only
						// tombstone preserved if the target claim conflicts on undo.
						claimMatchedIDs = matchedIDs
					} else {
						for j, r := range matched {
							evHit := len(claimEv) > 0 && (slices.Contains(claimEv, r.ID) || (len(ruleEvs[j]) > 0 && slicesOverlap(claimEv, ruleEvs[j])))
							textHit := ruleFPs[j] != "" && ((fpText != "" && ruleFPs[j] == fpText) || (fpEdit != "" && ruleFPs[j] == fpEdit))
							if evHit || textHit {
								claimMatchedIDs = append(claimMatchedIDs, r.ID)
							}
						}
						if len(claimMatchedIDs) == 0 && len(claimEv) == 0 {
							claimMatchedIDs = matchedIDs
						}
					}
					if len(claimMatchedIDs) == 0 {
						continue
					}
					refs := entry.NormalizeLineageIDs(append(slices.Clone(op.Claims[i].MatchedLedgerRefs), claimMatchedIDs...))
					if curRef != "" {
						refs = entry.NormalizeLineageIDs(append(refs, curRef))
					} else {
						op.Claims[i].LedgerRef = claimMatchedIDs[0]
					}
					op.Claims[i].MatchedLedgerRefs = refs
				}
			}
			s.AddLineageTombstone(ts)
			op.LedgerTombstones = append(op.LedgerTombstones, ts.Canonical())
		}
	}
	if day != "" && len(op.Rules) > 0 {
		s.UpdatedAt = day
	}
	s.appendRetirementOp(op)
	return op.Clone(), false
}

// AttachPortraitOutcomeToOp records portrait claim before/after snapshots and portrait tombstones
// onto an existing persisted RetirementOperation.
func (s *State) AttachPortraitOutcomeToOp(opID string, claims []ClaimOpRecord, tombstones []entry.LineageTombstone) bool {
	idx := s.findRetirementOpIndex(opID)
	if idx < 0 {
		return false
	}
	op := &s.RetirementOps[idx]
	if len(claims) > 0 {
		op.Claims = append(op.Claims, cloneClaimOpRecords(claims)...)
	}
	for _, ts := range tombstones {
		c := ts.Canonical()
		if !c.Empty() {
			op.PortraitTombstones = append(op.PortraitTombstones, c)
		}
	}
	return true
}

func (s *State) collectRuleRetirementOpIDs(r *LedgerRule, allEv []string) []string {
	if s == nil || r == nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" {
			seen[id] = true
		}
	}
	fp := norm.Q(r.Text)
	// Include any op-scoped ledger tombstones currently blocking r (survives RetirementOps eviction).
	for _, ts := range s.RejectedLineages {
		if strings.TrimSpace(ts.OperationID) == "" {
			continue
		}
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsRef == r.ID {
			add(ts.OperationID)
			continue
		}
		if tsRef == "" && (ts.MatchesLineage(r.ID, allEv) || (fp != "" && ts.TextFingerprint == fp)) {
			add(ts.OperationID)
		}
	}
	// Include persisted operations that actually retired or tombstoned r on the ledger side
	// (deliberately excluding confirmed-hard isolated portrait_reject ops that never retired r).
	for _, op := range s.RetirementOps {
		if strings.TrimSpace(op.ID) == "" {
			continue
		}
		matched := false
		for _, rec := range op.Rules {
			if rec.RuleID == r.ID && rec.After.Status == StatusRetired {
				matched = true
				break
			}
		}
		if !matched {
			for _, ts := range op.LedgerTombstones {
				if strings.TrimSpace(ts.LedgerRef) == r.ID {
					matched = true
					break
				}
			}
		}
		if matched {
			add(op.ID)
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// RestoreRetiredRule explicitly restores an unmerged retired rule to targetStatus (StatusActive
// or StatusHard), advances its revision, removes only tombstones scoped to that rule without
// wiping tombstones owned by other rules sharing evidence, and records a durable pending portrait
// reconciliation marker until portrait cleanup succeeds.
func (s *State) RestoreRetiredRule(id string, targetStatus RuleStatus, by, at string) (RuleRestoreInfo, bool) {
	if s == nil {
		return RuleRestoreInfo{}, false
	}
	r := s.Rules[strings.TrimSpace(id)]
	if r == nil || r.MergedInto != "" || r.Status != StatusRetired {
		return RuleRestoreInfo{}, false
	}
	if targetStatus != StatusHard {
		targetStatus = StatusActive
	}
	allEv := r.BaseEvidenceIDs()
	exclEv := s.ExclusiveEvidenceIDsForRule(r.ID, allEv)
	allowedOpIDs := s.collectRuleRetirementOpIDs(r, allEv)
	restoredAt := strings.TrimSpace(at)

	r.Status = targetStatus
	if targetStatus == StatusHard {
		r.HardReason = HardUserConfirmed
	} else {
		r.HardReason = ""
	}
	if strings.TrimSpace(by) != "" {
		r.ConfirmedBy = strings.TrimSpace(by)
	}
	if restoredAt != "" {
		r.ConfirmedAt = restoredAt
		s.UpdatedAt = restoredAt
	}
	r.PendingPortraitRestore = &PendingPortraitRestore{
		RestoredAt:   restoredAt,
		RuleText:     r.Text,
		AllowedOpIDs: slices.Clone(allowedOpIDs),
	}
	r.Revision++

	s.RemoveLineageTombstone(r.ID, allEv)

	return RuleRestoreInfo{
		RuleID:               r.ID,
		ExclusiveEvidenceIDs: exclEv,
		AllEvidenceIDs:       allEv,
		Text:                 r.Text,
		RestoredAt:           restoredAt,
		AllowedOpIDs:         slices.Clone(allowedOpIDs),
	}, true
}

// SetPendingPortraitRestoreAt refines the durable pending portrait restore timestamp (e.g. to full
// RFC 3339 precision) without mutating ConfirmedAt or UpdatedAt date fields.
func (s *State) SetPendingPortraitRestoreAt(id, at string) string {
	if s == nil {
		return ""
	}
	r := s.Resolve(id)
	if r == nil || r.PendingPortraitRestore == nil {
		return ""
	}
	if ts := strings.TrimSpace(at); ts != "" {
		r.PendingPortraitRestore.RestoredAt = ts
	}
	return r.PendingPortraitRestore.RestoredAt
}

// PendingPortraitRestoreInfo returns the durable portrait reconciliation scope for a live rule
// whose earlier explicit restore committed on the ledger side before portrait reconciliation finished.
func (s *State) PendingPortraitRestoreInfo(id string) (RuleRestoreInfo, bool) {
	if s == nil {
		return RuleRestoreInfo{}, false
	}
	r := s.Resolve(id)
	if r == nil || r.MergedInto != "" || r.Status == StatusRetired || r.PendingPortraitRestore == nil {
		return RuleRestoreInfo{}, false
	}
	allEv := r.BaseEvidenceIDs()
	exclEv := s.ExclusiveEvidenceIDsForRule(r.ID, allEv)
	text := strings.TrimSpace(r.PendingPortraitRestore.RuleText)
	if text == "" {
		text = r.Text
	}
	return RuleRestoreInfo{
		RuleID:               r.ID,
		ExclusiveEvidenceIDs: exclEv,
		AllEvidenceIDs:       allEv,
		Text:                 text,
		RestoredAt:           r.PendingPortraitRestore.RestoredAt,
		AllowedOpIDs:         slices.Clone(r.PendingPortraitRestore.AllowedOpIDs),
	}, true
}

// ClearPortraitRestorePending clears the durable pending portrait reconciliation marker once
// portrait cleanup succeeds.
func (s *State) ClearPortraitRestorePending(id string) bool {
	if s == nil {
		return false
	}
	r := s.Resolve(id)
	if r == nil || r.PendingPortraitRestore == nil {
		return false
	}
	r.PendingPortraitRestore = nil
	return true
}

func (s *State) hasIndependentRuleTombstone(r *LedgerRule, opID string, confirmedHardBefore bool) bool {
	if s == nil || r == nil || len(s.RejectedLineages) == 0 {
		return false
	}
	if confirmedHardBefore {
		for _, ts := range s.RejectedLineages {
			if strings.TrimSpace(ts.OperationID) == opID {
				continue
			}
			if entry.TombstoneBlocksConfirmedHard(ts, r.ID) {
				return true
			}
		}
		return false
	}
	allEv := r.BaseEvidenceIDs()
	fp := norm.Q(r.Text)
	for _, ts := range s.RejectedLineages {
		if strings.TrimSpace(ts.OperationID) == opID {
			continue
		}
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsRef != "" {
			if tsRef == r.ID {
				return true
			}
			continue
		}
		if fp != "" && ts.TextFingerprint != "" && norm.Q(ts.TextFingerprint) == fp {
			return true
		}
		if len(allEv) > 0 && ts.MatchesLineage("", allEv) {
			return true
		}
	}
	return false
}

func (s *State) checkRuleUndoConflict(rec RuleOpRecord, opID string) (string, bool) {
	r := s.Rules[rec.RuleID]
	if r == nil {
		return ConflictDeleted, true
	}
	if r.MergedInto != rec.After.MergedInto {
		return ConflictMerged, true
	}
	if r.Text != rec.After.Text || r.CompactText != rec.After.CompactText || r.UserEdited != rec.After.UserEdited {
		return ConflictEdited, true
	}
	if r.Status != rec.After.Status {
		return ConflictStatusChanged, true
	}
	if r.Revision != rec.After.Revision {
		if r.Status == StatusRetired && rec.After.Status == StatusRetired {
			return ConflictReRetired, true
		}
		return ConflictModifiedAfterOp, true
	}
	if !ruleMatchesSnapshot(r, rec.After) {
		return ConflictModifiedAfterOp, true
	}
	if rec.After.Status == StatusRetired && rec.Before.Status != StatusRetired {
		confirmedHardBefore := entry.IsConfirmedHardLedger(
			string(rec.Before.Status), r.Origin, rec.Before.ConfirmedBy, rec.Before.HardReason, rec.Before.UserEdited,
		)
		if s.hasIndependentRuleTombstone(r, opID, confirmedHardBefore) {
			return ConflictIndependentlyRejected, true
		}
	}
	return "", false
}

// BeginLedgerUndo executes Phase 1 (the ledger half) of an idempotent two-phase cross-store undo.
//   - If opID is already fully undone (UndoneAt != ""), returns AlreadyUndone=true without mutating s.
//   - If opID's ledger phase already committed earlier (LedgerUndoneAt != "", e.g., retrying after a
//     portrait I/O failure), skips re-applying ledger changes and returns the stored ledger outcome so
//     the caller can finish Phase 2 (portrait) and Phase 3 (FinalizePortraitUndo).
//   - If opID has no portrait claims or portrait tombstones, marks UndoneAt immediately in this update.
func (s *State) BeginLedgerUndo(opID, at string) (UndoLedgerPhase, error) {
	if s == nil || strings.TrimSpace(opID) == "" {
		return UndoLedgerPhase{}, ErrInvalidRetirementOp
	}
	idx := s.findRetirementOpIndex(opID)
	if idx < 0 {
		return UndoLedgerPhase{}, ErrRetirementOpNotFound
	}
	op := &s.RetirementOps[idx]
	if op.UndoneAt != "" {
		sum := UndoSummary{
			OperationID:   op.ID,
			AlreadyUndone: true,
			UndoneAt:      op.UndoneAt,
		}
		if op.UndoResult != nil {
			sum = op.UndoResult.Clone()
			sum.AlreadyUndone = true
			sum.UndoneAt = op.UndoneAt
		}
		return UndoLedgerPhase{
			Op:            op.Clone(),
			Summary:       sum,
			AlreadyUndone: true,
		}, nil
	}

	hasPortraitWork := len(op.Claims) > 0 || len(op.PortraitTombstones) > 0
	if op.LedgerUndoneAt != "" {
		var sum UndoSummary
		if op.UndoResult != nil {
			sum = op.UndoResult.Clone()
		} else {
			sum = UndoSummary{OperationID: op.ID, UndoneAt: op.LedgerUndoneAt}
		}
		beforeStatusByRule := make(map[string]RuleStatus, len(op.Rules))
		for _, rec := range op.Rules {
			beforeStatusByRule[rec.RuleID] = rec.Before.Status
		}
		restoredLive := map[string]bool{}
		conflictedBlocked := map[string]bool{}
		for _, rid := range sum.RestoredRules {
			r := s.Rules[rid]
			beforeSt := beforeStatusByRule[rid]
			if r == nil || r.MergedInto != "" ||
				(r.Status == StatusRetired && beforeSt != StatusRetired) ||
				(r.Status == StatusDemoted && beforeSt != StatusDemoted) {
				conflictedBlocked[rid] = true
			} else if r.Status != StatusRetired {
				restoredLive[rid] = true
			}
		}
		for _, c := range sum.Conflicts {
			if c.Kind != "rule" {
				continue
			}
			cur := s.Rules[c.ID]
			if cur == nil || cur.MergedInto != "" || cur.Status == StatusRetired || cur.Status == StatusDemoted {
				conflictedBlocked[c.ID] = true
			} else {
				restoredLive[c.ID] = true
			}
		}
		if !hasPortraitWork {
			op.UndoneAt = op.LedgerUndoneAt
			opClone := op.Clone()
			s.pruneRetirementOpsExcept(opClone.ID, false)
			return UndoLedgerPhase{
				Op:                     opClone,
				Summary:                sum.Clone(),
				NeedsPortraitUndo:      false,
				LedgerMutated:          true,
				RestoredLiveRules:      restoredLive,
				ConflictedBlockedRules: conflictedBlocked,
			}, nil
		}
		return UndoLedgerPhase{
			Op:                     op.Clone(),
			Summary:                sum.Clone(),
			NeedsPortraitUndo:      true,
			LedgerMutated:          false,
			RestoredLiveRules:      restoredLive,
			ConflictedBlockedRules: conflictedBlocked,
		}, nil
	}

	stamp := strings.TrimSpace(at)
	if stamp == "" {
		stamp = "undone"
	}
	summary := UndoSummary{
		OperationID: op.ID,
		UndoneAt:    stamp,
	}
	restoredAll := map[string]bool{}
	restoredLive := map[string]bool{}
	conflictedStillRetired := map[string]bool{}
	conflictedBlocked := map[string]bool{}
	deletedRuleTexts := map[string]string{}
	var restoredLiveEvidence []string

	for _, rec := range op.Rules {
		if reason, conflicted := s.checkRuleUndoConflict(rec, op.ID); conflicted {
			summary.Conflicts = append(summary.Conflicts, UndoConflict{
				Kind:   "rule",
				ID:     rec.RuleID,
				Reason: reason,
			})
			cur := s.Rules[rec.RuleID]
			if cur == nil {
				conflictedStillRetired[rec.RuleID] = true
				conflictedBlocked[rec.RuleID] = true
				deletedRuleTexts[rec.RuleID] = rec.Before.Text
			} else if cur.MergedInto != "" {
				conflictedBlocked[rec.RuleID] = true
			} else if cur.Status == StatusRetired {
				conflictedStillRetired[rec.RuleID] = true
				conflictedBlocked[rec.RuleID] = true
			} else if cur.Status == StatusDemoted {
				conflictedBlocked[rec.RuleID] = true
			}
			continue
		}
		r := s.Rules[rec.RuleID]
		restoreRuleFromSnapshot(r, rec.Before, rec.After)
		summary.RestoredRules = append(summary.RestoredRules, r.ID)
		restoredAll[r.ID] = true
		if r.Status != StatusRetired {
			restoredLive[r.ID] = true
			restoredLiveEvidence = append(restoredLiveEvidence, r.BaseEvidenceIDs()...)
		}
	}

	restoredLiveEvidence = normalizeBaseIDSlice(restoredLiveEvidence)
	s.cleanupLedgerTombstonesForUndo(op.ID, restoredAll, restoredLive, conflictedStillRetired, deletedRuleTexts, restoredLiveEvidence)

	if day := dayPrefix(stamp); day != "" && len(summary.RestoredRules) > 0 {
		s.UpdatedAt = day
	}
	op.LedgerUndoneAt = stamp
	stored := summary.Clone()
	stored.AlreadyUndone = false
	op.UndoResult = &stored
	if !hasPortraitWork {
		op.UndoneAt = stamp
	}
	opClone := op.Clone()
	if !hasPortraitWork {
		s.pruneRetirementOpsExcept(opClone.ID, false)
	}

	return UndoLedgerPhase{
		Op:                     opClone,
		Summary:                summary.Clone(),
		NeedsPortraitUndo:      hasPortraitWork,
		LedgerMutated:          true,
		RestoredLiveRules:      restoredLive,
		ConflictedBlockedRules: conflictedBlocked,
	}, nil
}

// FinalizePortraitUndo records the portrait phase outcome onto opID and marks opID fully undone.
func (s *State) FinalizePortraitUndo(opID, at string, portraitRestored []string, portraitConflicts []UndoConflict) (UndoSummary, error) {
	if s == nil || strings.TrimSpace(opID) == "" {
		return UndoSummary{}, ErrInvalidRetirementOp
	}
	idx := s.findRetirementOpIndex(opID)
	if idx < 0 {
		return UndoSummary{}, ErrRetirementOpNotFound
	}
	op := &s.RetirementOps[idx]
	if op.UndoneAt != "" {
		sum := UndoSummary{
			OperationID:   op.ID,
			AlreadyUndone: true,
			UndoneAt:      op.UndoneAt,
		}
		if op.UndoResult != nil {
			sum = op.UndoResult.Clone()
			sum.AlreadyUndone = true
			sum.UndoneAt = op.UndoneAt
		}
		return sum, nil
	}
	stamp := strings.TrimSpace(at)
	if stamp == "" {
		stamp = op.LedgerUndoneAt
	}
	if stamp == "" {
		stamp = "undone"
	}
	var sum UndoSummary
	if op.UndoResult != nil {
		sum = op.UndoResult.Clone()
	} else {
		sum = UndoSummary{OperationID: op.ID}
	}
	sum.UndoneAt = stamp
	sum.AlreadyUndone = false
	sum.RestoredClaims = slices.Clone(portraitRestored)
	if len(portraitConflicts) > 0 {
		sum.Conflicts = append(sum.Conflicts, portraitConflicts...)
	}
	op.UndoneAt = stamp
	stored := sum.Clone()
	op.UndoResult = &stored
	s.pruneRetirementOpsExcept(op.ID, false)
	return sum.Clone(), nil
}

// UndoRetirementOperation performs operation-scoped safe undo on ledger state s.
// Repeating undo on the same opID is strictly idempotent.
func (s *State) UndoRetirementOperation(opID, at string) (UndoSummary, error) {
	phase, err := s.BeginLedgerUndo(opID, at)
	if err != nil {
		return UndoSummary{}, err
	}
	if phase.AlreadyUndone {
		return phase.Summary.Clone(), nil
	}
	if phase.NeedsPortraitUndo {
		return s.FinalizePortraitUndo(opID, at, nil, nil)
	}
	return phase.Summary.Clone(), nil
}

func (s *State) cleanupLedgerTombstonesForUndo(opID string, restoredAll, restoredLive, conflictedStillRetired map[string]bool, deletedRuleTexts map[string]string, restoredLiveEvidence []string) {
	if s == nil || len(s.RejectedLineages) == 0 {
		return
	}
	otherRefTombstone := make(map[string]bool)
	for _, ts := range s.RejectedLineages {
		if strings.TrimSpace(ts.OperationID) != opID {
			if r := strings.TrimSpace(ts.LedgerRef); r != "" {
				otherRefTombstone[r] = true
			}
		}
	}
	out := make([]entry.LineageTombstone, 0, len(s.RejectedLineages))
	var preserved []entry.LineageTombstone
	for _, ts := range s.RejectedLineages {
		tsOp := strings.TrimSpace(ts.OperationID)
		tsRef := strings.TrimSpace(ts.LedgerRef)
		if tsOp == opID {
			if tsRef != "" {
				stillRetired := conflictedStillRetired[tsRef] || (restoredAll[tsRef] && !restoredLive[tsRef])
				if stillRetired && !otherRefTombstone[tsRef] {
					kept := ts
					kept.OperationID = ""
					if len(restoredLiveEvidence) > 0 && len(kept.EvidenceIDs) > 0 {
						kept.EvidenceIDs = subtractIDs(kept.EvidenceIDs, restoredLiveEvidence)
					}
					out = append(out, kept)
				}
				continue
			}
			// Untargeted op tombstone: preserve rule-scoped tombstones for conflicted still-retired
			// or deleted rules without blocking restored live rules.
			for cid := range conflictedStillRetired {
				if cr := s.Rules[cid]; cr != nil && cr.Status == StatusRetired && cr.MergedInto == "" {
					preserved = append(preserved, entry.LineageTombstone{
						LedgerRef:       cr.ID,
						EvidenceIDs:     subtractIDs(s.ExclusiveEvidenceIDsForRule(cr.ID, cr.BaseEvidenceIDs()), restoredLiveEvidence),
						TextFingerprint: norm.Q(cr.Text),
						MarkedBy:        ts.MarkedBy,
						MarkedAt:        ts.MarkedAt,
						Reason:          ts.Reason,
					})
				} else if cr == nil {
					preserved = append(preserved, entry.LineageTombstone{
						LedgerRef:       cid,
						TextFingerprint: norm.Q(deletedRuleTexts[cid]),
						MarkedBy:        ts.MarkedBy,
						MarkedAt:        ts.MarkedAt,
						Reason:          ts.Reason,
					})
				}
			}
			continue
		}
		// Tombstone belongs to another operation or legacy data: NEVER delete it.
		if tsRef != "" && !restoredAll[tsRef] && len(restoredLiveEvidence) > 0 && len(ts.EvidenceIDs) > 0 {
			ts.EvidenceIDs = subtractIDs(ts.EvidenceIDs, restoredLiveEvidence)
		}
		out = append(out, ts)
	}
	if len(out) == 0 {
		s.RejectedLineages = nil
	} else {
		s.RejectedLineages = out
	}
	sort.Slice(preserved, func(i, j int) bool { return preserved[i].LedgerRef < preserved[j].LedgerRef })
	for _, p := range preserved {
		s.AddLineageTombstone(p)
	}
}
