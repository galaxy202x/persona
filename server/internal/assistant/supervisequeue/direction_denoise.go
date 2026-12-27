package supervisequeue

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// DefaultDirectionDenoiseWindow is the short window during which identical routine supervision
// notices from sibling mother tasks in the same direction are folded or suppressed.
const DefaultDirectionDenoiseWindow = 5 * time.Minute

// DirectionDenoiseKeyPrefix namespaces cross-task direction-level routine deduplication keys
// inside the supervision deduplication map so they remain isolated from per-task keys.
const DirectionDenoiseKeyPrefix = "dir_routine:"

// DefaultMaxDirectionFingerprintsPerDirection caps the number of distinct content-hash
// direction fingerprints retained per direction within the denoising window.
const DefaultMaxDirectionFingerprintsPerDirection = 64

// DefaultMaxDirectionFingerprintsGlobal caps the total number of direction-level routine
// fingerprints retained across all directions within the denoising window.
const DefaultMaxDirectionFingerprintsGlobal = 512

const maxFoldedSiblingIDsShown = 8

// IsKeyNewsKind reports whether a supervision signal kind names a discrete event whose Key is
// itself new information independent of the agent's last summary text.
func IsKeyNewsKind(kind string) bool {
	switch kind {
	case "ask", "acceptance_recheck", "loop_noop", "parked_due", "park_decided", "inbox",
		"owner_cannot_answer", "recheck", "undecidable", "delivery_hold", "failed", "started",
		"all_stopped", "decision_reply", "handoff_result", "agent_send_replies", "estimate_due",
		"overdue", "timed_out", "cardless_wait", "review_nudge", "todo_ready", "pr_merged",
		"parent_closeout", "covered_by_done", "needs_user_external_info", "outage_recovery",
		"recovered", "owner_words", "bg_job_alert", "bg_job_escalated", "bg_job_completed",
		"stuck", "stuck_escalated", "leader_down", "check":
		return true
	}
	return false
}

// IsKeptUntilChange reports whether a routine supervision signal's semantic fingerprint stays
// deduplicated for the task's open lifetime unless its content or state changes.
func IsKeptUntilChange(kind, report, key string) bool {
	switch kind {
	case "report":
		return strings.HasPrefix(key, "missing-delivery-pr:") || report != "question" && report != "blocked"
	case "idle", "unjudged", "stalled", "foreground_stalled", "no_progress", "loop_noop",
		"review", "orphaned", "interrupted", "overdue", "timed_out":
		return true
	}
	return false
}

// DirectionNotice describes one supervision notice for cross-task direction-level routine denoising.
type DirectionNotice struct {
	direction string
	todo      string
	kind      string
	report    string
	content   string
	signalKey string
	immediate bool
	at        time.Time
}

// DescribeDirectionNotice constructs a DirectionNotice from its direction scope, mother-task id,
// signal kind, report subtype, canonical content summary, urgency/immediacy flag, and timestamp.
func DescribeDirectionNotice(direction, todo, kind, report, content string, immediate bool, at time.Time, signalKey ...string) DirectionNotice {
	sk := ""
	if len(signalKey) > 0 {
		sk = signalKey[0]
	}
	return DirectionNotice{
		direction: direction,
		todo:      todo,
		kind:      kind,
		report:    report,
		content:   content,
		signalKey: sk,
		immediate: immediate,
		at:        at,
	}
}

// DirectionSeen records the latest confirmed or reserved routine notice fingerprint in a direction.
type DirectionSeen struct {
	hash        string
	ownerTodo   string
	reservedKey string
	at          time.Time
}

// DescribeDirectionSeen constructs a DirectionSeen record from persisted or in-memory state.
func DescribeDirectionSeen(hash, ownerTodo, reservedKey string, at time.Time) DirectionSeen {
	return DirectionSeen{
		hash:        hash,
		ownerTodo:   ownerTodo,
		reservedKey: reservedKey,
		at:          at,
	}
}

// Hash returns the normalized routine content digest.
func (s DirectionSeen) Hash() string { return s.hash }

// OwnerTodo returns the representative mother-task id that created this direction record.
func (s DirectionSeen) OwnerTodo() string { return s.ownerTodo }

// ReservedKey returns the unacknowledged reservation token, or empty once delivery is confirmed.
func (s DirectionSeen) ReservedKey() string { return s.reservedKey }

// At returns when this direction fingerprint was recorded.
func (s DirectionSeen) At() time.Time { return s.at }

// DirectionBatchStats summarizes how many sibling notices were folded in-batch or suppressed across batches.
type DirectionBatchStats struct {
	foldedInBatch        int
	suppressedCrossBatch int
}

// FoldedInBatch returns the count of sibling-task routine notices folded into a representative entry in the same batch.
func (s DirectionBatchStats) FoldedInBatch() int { return s.foldedInBatch }

// SuppressedCrossBatch returns the count of sibling-task routine notices suppressed by a recent confirmed delivery.
func (s DirectionBatchStats) SuppressedCrossBatch() int { return s.suppressedCrossBatch }

// Changed reports whether any sibling notice was folded or suppressed.
func (s DirectionBatchStats) Changed() bool {
	return s.foldedInBatch > 0 || s.suppressedCrossBatch > 0
}

// IsDirectionHighPriority reports whether a task's structured priority marks it high, urgent,
// or P0 so direction-level routine denoising always exempts it regardless of the unified digest switch.
func IsDirectionHighPriority(priority string) bool {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "high", "urgent", "p0":
		return true
	}
	return false
}

// ResolveDirectionScope returns the stable explicit direction identity eligible for cross-task
// direction denoising, or "" when the notice must bypass denoising. Main-conversation deliveries,
// background-supervisor deliveries, missing tasks, empty/unknown directions, and cross-direction
// fallbacks to main or another conversation all bypass denoising.
func ResolveDirectionScope(recipient, mainConv, bgConv, taskDirectionID string, todoFound, knownDirection bool) string {
	to := strings.TrimSpace(recipient)
	main := strings.TrimSpace(mainConv)
	bg := strings.TrimSpace(bgConv)
	dir := strings.TrimSpace(taskDirectionID)
	if !todoFound || !knownDirection || to == "" || dir == "" {
		return ""
	}
	if to == main || to == bg || dir == main || dir == bg || to != dir {
		return ""
	}
	return dir
}

// IsDirectionDenoisable reports whether a signal kind/report is on the strict routine allowlist
// eligible for cross-task direction denoising. Urgent, immediate, decision, terminal, conflict, and
// discrete episode-keyed event kinds (including foreground_stalled, whose digest fingerprint keys
// each independent stall episode by signal Key) always return false so real alerts and new event
// episodes are never folded or suppressed.
func IsDirectionDenoisable(kind, report string, immediate bool) bool {
	if immediate || IsKeyNewsKind(kind) {
		return false
	}
	switch kind {
	case "report":
		return report == "progress"
	case "stalled":
		return report != "blocked"
	case "idle", "no_progress":
		return true
	}
	return false
}

// NormalizeDirectionContent canonicalizes whitespace in routine notice text for deterministic matching.
func NormalizeDirectionContent(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// BuildDirectionContent builds a canonical routine content string from primary text, step progress,
// and explicit evidence lines so distinct steps or evidence never collide.
func BuildDirectionContent(primary string, step, steps int, evidence []string) string {
	norm := NormalizeDirectionContent(primary)
	if norm == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(norm)
	if step > 0 {
		fmt.Fprintf(&b, "\x00step=%d/%d", step, steps)
	}
	for _, ev := range evidence {
		if clean := NormalizeDirectionContent(ev); clean != "" {
			b.WriteByte('\x00')
			b.WriteString(clean)
		}
	}
	return b.String()
}

// DirectionFingerprint computes the direction-scoped routine key and content hash for n.
// It returns ok=false for urgent/non-routine signals or when direction, todo, or content is empty.
func DirectionFingerprint(n DirectionNotice) (key, hash string, ok bool) {
	if !IsDirectionDenoisable(n.kind, n.report, n.immediate) {
		return "", "", false
	}
	dir := strings.TrimSpace(n.direction)
	todo := strings.TrimSpace(n.todo)
	content := NormalizeDirectionContent(n.content)
	if dir == "" || todo == "" || content == "" {
		return "", "", false
	}
	rawKey, _ := json.Marshal([]string{dir, n.kind, n.report})
	sum := sha256.Sum256([]byte(content))
	return DirectionDenoiseKeyPrefix + string(rawKey), hex.EncodeToString(sum[:]), true
}

// DirectionCompositeKey combines a direction fingerprint's base key and content hash so distinct
// routine bodies in the same direction never overwrite each other in-batch or across batches.
func DirectionCompositeKey(baseKey, hash string) string {
	return baseKey + "|" + hash
}

func withinDirectionWindow(now, at time.Time, window time.Duration) bool {
	if window <= 0 {
		return false
	}
	elapsed := now.UTC().Round(0).Sub(at.UTC().Round(0))
	return elapsed >= 0 && elapsed < window
}

// DirectionReservationToken creates a task-scoped reservation token for a direction fingerprint so
// delivery acknowledgment clears only the exact reservation owned by that delivered signal.
func DirectionReservationToken(todo, signalKey string) string {
	return todo + "|" + signalKey
}

// EffectiveDirectionDenoiseWindow resolves the cross-task routine suppression window.
// When the unified digest policy sets an explicit smaller or zero dedup window, it respects that bound.
func EffectiveDirectionDenoiseWindow(digestPolicyEnabled bool, digestDedupWindow time.Duration) time.Duration {
	if digestPolicyEnabled {
		if digestDedupWindow <= 0 {
			return 0
		}
		if digestDedupWindow < DefaultDirectionDenoiseWindow {
			return digestDedupWindow
		}
	}
	return DefaultDirectionDenoiseWindow
}

// FormatFoldedSiblingsNote builds the deterministic ASCII attribution note appended to a
// representative routine entry when sibling mother tasks in the same direction were folded into it.
func FormatFoldedSiblingsNote(todos []string) string {
	if len(todos) == 0 {
		return ""
	}
	shown := todos
	extra := 0
	if len(shown) > maxFoldedSiblingIDsShown {
		extra = len(shown) - maxFoldedSiblingIDsShown
		shown = shown[:maxFoldedSiblingIDsShown]
	}
	list := strings.Join(shown, ", ")
	if extra > 0 {
		list += fmt.Sprintf(", +%d more", extra)
	}
	return fmt.Sprintf("[folded %d sibling task(s) in this direction: %s]", len(todos), list)
}

type inBatchRepresentative struct {
	outIndex    int
	hash        string
	primaryTodo string
	siblings    []string
}

// FoldDirectionBatch evaluates a direction's candidate (entries, signals) batch against recent
// confirmed direction fingerprints in seen.
//
// Behavior:
//   - Urgent, non-routine, or empty-content notices are never folded or suppressed.
//   - Within the same batch, identical routine notices from sibling mother tasks in the same
//     direction fold into the first representative entry, which is annotated with the folded
//     sibling task IDs via annotate.
//   - Across batches, an identical routine notice already confirmed delivered (empty ReservedKey)
//     for the same direction within window is suppressed; unconfirmed crash-reserved entries fail
//     open and never suppress sibling tasks.
//
// suppressedIndices returns the original indices in entries/signals that were suppressed by a prior
// confirmed cross-batch delivery (not folded into an in-batch representative), allowing callers to
// avoid recording unused per-task deduplication entries for them.
func FoldDirectionBatch[E any, S any](
	entries []E,
	signals []S,
	now time.Time,
	window time.Duration,
	seen map[string]DirectionSeen,
	noticeOf func(E, S) DirectionNotice,
	annotate func(E, []string) E,
) (keptEntries []E, keptSignals []S, updates map[string]DirectionSeen, suppressedIndices []int, stats DirectionBatchStats) {
	if len(entries) == 0 || len(entries) != len(signals) {
		return slices.Clone(entries), slices.Clone(signals), nil, nil, DirectionBatchStats{}
	}
	keptEntries = make([]E, 0, len(entries))
	keptSignals = make([]S, 0, len(signals))
	inBatch := make(map[string]*inBatchRepresentative)
	updates = make(map[string]DirectionSeen)

	for i := range entries {
		n := noticeOf(entries[i], signals[i])
		key, hash, ok := DirectionFingerprint(n)
		if !ok {
			keptEntries = append(keptEntries, entries[i])
			keptSignals = append(keptSignals, signals[i])
			continue
		}
		compKey := DirectionCompositeKey(key, hash)
		rep, existsInBatch := inBatch[compKey]
		if existsInBatch && n.todo != rep.primaryTodo {
			if !slices.Contains(rep.siblings, n.todo) {
				rep.siblings = append(rep.siblings, n.todo)
			}
			stats.foldedInBatch++
			continue
		}
		prev, exists := seen[compKey]
		if !exists {
			prev, exists = seen[key]
		}
		if exists &&
			prev.hash == hash &&
			prev.reservedKey == "" &&
			withinDirectionWindow(now, prev.at, window) {
			stats.suppressedCrossBatch++
			suppressedIndices = append(suppressedIndices, i)
			continue
		}
		outIdx := len(keptEntries)
		keptEntries = append(keptEntries, entries[i])
		keptSignals = append(keptSignals, signals[i])
		if !existsInBatch {
			inBatch[compKey] = &inBatchRepresentative{
				outIndex:    outIdx,
				hash:        hash,
				primaryTodo: n.todo,
			}
			updates[compKey] = DirectionSeen{
				hash:        hash,
				ownerTodo:   n.todo,
				reservedKey: DirectionReservationToken(n.todo, n.signalKey),
				at:          now.UTC().Round(0),
			}
		}
	}

	if annotate != nil {
		for _, rep := range inBatch {
			if len(rep.siblings) > 0 {
				slices.Sort(rep.siblings)
				keptEntries[rep.outIndex] = annotate(keptEntries[rep.outIndex], rep.siblings)
			}
		}
	}
	if len(updates) == 0 {
		updates = nil
	} else {
		CapDirectionFingerprints(updates, func(s DirectionSeen) time.Time { return s.at })
	}
	return keptEntries, keptSignals, updates, suppressedIndices, stats
}

// DirectionEntryContent builds the canonical routine content for a supervision entry, preserving
// Said, Detail (with fallbackDetail), Last, Ask, step progress, and evidence so distinct updates
// never collide (for example identical mechanical Detail text with different agent Last summaries).
func DirectionEntryContent(e prompts.SuperviseEntry, fallbackDetail string) string {
	said := NormalizeDirectionContent(e.Said)
	detail := NormalizeDirectionContent(e.Detail)
	if detail == "" {
		detail = NormalizeDirectionContent(fallbackDetail)
	}
	last := NormalizeDirectionContent(e.Last)
	ask := NormalizeDirectionContent(e.Ask)
	if said == "" && detail == "" && last == "" && ask == "" {
		return ""
	}
	parts := make([]string, 0, 4)
	if said != "" {
		parts = append(parts, "said="+said)
	}
	if detail != "" {
		parts = append(parts, "detail="+detail)
	}
	if last != "" {
		parts = append(parts, "last="+last)
	}
	if ask != "" {
		parts = append(parts, "ask="+ask)
	}
	return BuildDirectionContent(strings.Join(parts, "\x00"), e.Step, e.Steps, e.Evidence)
}

// AnnotateDirectionEntry attaches the folded-sibling attribution note to the surviving entry.
func AnnotateDirectionEntry(e prompts.SuperviseEntry, siblings []string) prompts.SuperviseEntry {
	note := FormatFoldedSiblingsNote(siblings)
	if note == "" {
		return e
	}
	if e.Kind == "report" {
		if e.Said != "" {
			e.Said += "\n" + note
		} else {
			e.Said = note
		}
		return e
	}
	if e.Detail != "" {
		e.Detail += "\n" + note
	} else {
		e.Detail = note
	}
	return e
}

// DirectionSignalImmediate reports whether any urgency, custody, delivery, or special-key property
// disqualifies a signal from direction-level routine denoising.
func DirectionSignalImmediate(key string, flags ...bool) bool {
	for _, f := range flags {
		if f {
			return true
		}
	}
	return strings.HasPrefix(key, "missing-delivery-pr:") ||
		strings.HasPrefix(key, "promise:") ||
		strings.HasPrefix(key, "wait-until-dialog@") ||
		strings.HasPrefix(key, ReadonlyStopKey)
}

type directionCapEntry struct {
	key string
	dir string
	at  time.Time
}

func directionKeyBucket(key string) string {
	rest, ok := strings.CutPrefix(key, DirectionDenoiseKeyPrefix)
	if !ok {
		return ""
	}
	var parts []string
	if idx := strings.LastIndexByte(rest, '|'); idx > 0 {
		if json.Unmarshal([]byte(rest[:idx]), &parts) == nil && len(parts) > 0 {
			return parts[0]
		}
	}
	if json.Unmarshal([]byte(rest), &parts) == nil && len(parts) > 0 {
		return parts[0]
	}
	return ""
}

func compareDirectionEviction(a, b directionCapEntry) int {
	if a.at.Before(b.at) {
		return -1
	}
	if a.at.After(b.at) {
		return 1
	}
	return strings.Compare(a.key, b.key)
}

// CapDirectionFingerprints enforces the deterministic per-direction and global caps on
// direction-level routine entries in entries, leaving all non-direction keys untouched.
// Excess entries are evicted oldest-first (tie-breaking by lexicographically smallest key)
// and fail open so eviction can only cause a routine re-notification rather than swallowing alerts.
func CapDirectionFingerprints[F any](entries map[string]F, atOf func(F) time.Time) int {
	return capDirectionFingerprintsWithLimits(
		entries,
		atOf,
		DefaultMaxDirectionFingerprintsPerDirection,
		DefaultMaxDirectionFingerprintsGlobal,
	)
}

func capDirectionFingerprintsWithLimits[F any](entries map[string]F, atOf func(F) time.Time, maxPerDirection, maxGlobal int) int {
	if len(entries) == 0 || atOf == nil {
		return 0
	}
	dirCount := 0
	for k := range entries {
		if strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
			dirCount++
		}
	}
	if dirCount == 0 {
		return 0
	}
	if maxPerDirection <= 0 || maxGlobal <= 0 {
		for k := range entries {
			if strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
				delete(entries, k)
			}
		}
		return dirCount
	}
	if dirCount <= maxPerDirection && dirCount <= maxGlobal {
		return 0
	}

	byDir := make(map[string][]directionCapEntry)
	for k, v := range entries {
		if !strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
			continue
		}
		dir := directionKeyBucket(k)
		byDir[dir] = append(byDir[dir], directionCapEntry{
			key: k,
			dir: dir,
			at:  atOf(v).UTC().Round(0),
		})
	}

	evicted := 0
	surviving := make([]directionCapEntry, 0, dirCount)
	for _, bucket := range byDir {
		if len(bucket) > maxPerDirection {
			slices.SortFunc(bucket, compareDirectionEviction)
			drop := len(bucket) - maxPerDirection
			for _, item := range bucket[:drop] {
				delete(entries, item.key)
				evicted++
			}
			bucket = bucket[drop:]
		}
		surviving = append(surviving, bucket...)
	}

	if len(surviving) > maxGlobal {
		slices.SortFunc(surviving, compareDirectionEviction)
		drop := len(surviving) - maxGlobal
		for _, item := range surviving[:drop] {
			delete(entries, item.key)
			evicted++
		}
	}
	return evicted
}

// PruneDirectionFingerprints removes expired or anomalous future direction-level routine entries
// from next and enforces the deterministic per-direction and global entry caps.
func PruneDirectionFingerprints[F any](next map[string]F, now time.Time, window time.Duration, atOf func(F) time.Time) {
	for k, v := range next {
		if !strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
			continue
		}
		if !withinDirectionWindow(now, atOf(v), window) {
			delete(next, k)
		}
	}
	CapDirectionFingerprints(next, atOf)
}

// CollectDirectionSeen extracts all direction-level routine records from next into a DirectionSeen map.
func CollectDirectionSeen[F any](next map[string]F, hashOf, keyOf func(F) string, atOf func(F) time.Time) map[string]DirectionSeen {
	var seen map[string]DirectionSeen
	for k, v := range next {
		if !strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
			continue
		}
		if seen == nil {
			seen = make(map[string]DirectionSeen)
		}
		seen[k] = DescribeDirectionSeen(hashOf(v), "", keyOf(v), atOf(v))
	}
	return seen
}

// DirectionReserveTarget carries the destination conversation for direction-level routine
// denoising during reservation and captures the failure-retry signal set (surviving signals plus
// in-batch folded siblings) so transient delivery failures restore folded siblings instead of
// dropping them.
type DirectionReserveTarget[S any] struct {
	to    string
	retry []S
}

// NewDirectionReserveTarget constructs a DirectionReserveTarget for conversation to.
func NewDirectionReserveTarget[S any](to string) DirectionReserveTarget[S] {
	return DirectionReserveTarget[S]{to: to}
}

// To returns the destination conversation id.
func (t *DirectionReserveTarget[S]) To() string {
	if t == nil {
		return ""
	}
	return t.to
}

// SetRetry records the failure-retry signal set on t when t is non-nil.
func (t *DirectionReserveTarget[S]) SetRetry(signals []S) {
	if t != nil {
		t.retry = signals
	}
}

// RetryOr returns the captured failure-retry signal set when populated, or fallback otherwise.
func (t *DirectionReserveTarget[S]) RetryOr(fallback []S) []S {
	if t != nil && len(t.retry) > 0 {
		return t.retry
	}
	return fallback
}

// FirstOrFallback returns the first non-empty slice from overrides, or fallback when none is given.
func FirstOrFallback[S any](overrides [][]S, fallback []S) []S {
	if len(overrides) > 0 && len(overrides[0]) > 0 {
		return overrides[0]
	}
	return fallback
}

// ApplyDirectionDenoiseFor runs ApplyDirectionDenoise and stores the failure-retry signal set on target.
func ApplyDirectionDenoiseFor[E any, S any, F any](
	target *DirectionReserveTarget[S],
	entries []E,
	signals []S,
	outKeys []string,
	now time.Time,
	window time.Duration,
	previous, next map[string]F,
	hashOf, keyOf func(F) string,
	atOf func(F) time.Time,
	makeEntry func(hash, token string, at time.Time) F,
	noticeOf func(E, S) DirectionNotice,
	annotate func(E, []string) E,
) ([]E, []S, DirectionBatchStats) {
	out, kept, retry, stats := ApplyDirectionDenoise(
		entries, signals, outKeys, now, window, previous, next,
		hashOf, keyOf, atOf, makeEntry, noticeOf, annotate,
	)
	target.SetRetry(retry)
	return out, kept, stats
}

// ApplyDirectionDenoise runs direction-level routine folding against the deduplication map next,
// restores per-task entries for cross-batch suppressed signals from previous, records new
// direction reservations into next, and enforces the deterministic per-direction and global caps
// on both next and rollback map previous.
//
// In addition to the surviving rendered (out, kept) slices, it returns retry containing the
// failure-retry signal set (surviving signals plus in-batch folded siblings in original order,
// excluding cross-batch suppressed signals) so callers can restore folded siblings if delivery
// fails while still excluding them from successful-delivery accounting.
func ApplyDirectionDenoise[E any, S any, F any](
	entries []E,
	signals []S,
	outKeys []string,
	now time.Time,
	window time.Duration,
	previous, next map[string]F,
	hashOf, keyOf func(F) string,
	atOf func(F) time.Time,
	makeEntry func(hash, token string, at time.Time) F,
	noticeOf func(E, S) DirectionNotice,
	annotate func(E, []string) E,
) ([]E, []S, []S, DirectionBatchStats) {
	CapDirectionFingerprints(next, atOf)
	CapDirectionFingerprints(previous, atOf)
	dirSeen := CollectDirectionSeen(next, hashOf, keyOf, atOf)
	out, kept, updates, suppressed, stats := FoldDirectionBatch(entries, signals, now, window, dirSeen, noticeOf, annotate)
	suppressedSet := make(map[int]bool, len(suppressed))
	for _, idx := range suppressed {
		suppressedSet[idx] = true
	}
	keptOutKeys := make(map[string]bool, len(outKeys))
	for i, k := range outKeys {
		if k != "" && !suppressedSet[i] {
			keptOutKeys[k] = true
		}
	}
	for _, idx := range suppressed {
		if idx < len(outKeys) && outKeys[idx] != "" && !keptOutKeys[outKeys[idx]] {
			if prev, existed := previous[outKeys[idx]]; existed {
				next[outKeys[idx]] = prev
			} else {
				delete(next, outKeys[idx])
			}
		}
	}
	var retry []S
	if len(kept) > 0 {
		if len(suppressed) == 0 {
			retry = slices.Clone(signals)
		} else {
			retry = make([]S, 0, len(signals)-len(suppressed))
			for i, g := range signals {
				if !suppressedSet[i] {
					retry = append(retry, g)
				}
			}
		}
	}
	for k, u := range updates {
		next[k] = makeEntry(u.Hash(), u.ReservedKey(), u.At())
	}
	CapDirectionFingerprints(next, atOf)
	return out, kept, retry, stats
}

// AckDirectionFingerprints clears the reservation key on direction-level routine entries matching
// any token and enforces the deterministic per-direction and global entry caps when atOf is supplied.
func AckDirectionFingerprints[F any](next map[string]F, tokens map[string]bool, keyOf func(F) string, clearKey func(F) F, atOf ...func(F) time.Time) bool {
	changed := false
	if len(tokens) > 0 {
		for k, v := range next {
			if !strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
				continue
			}
			if tok := keyOf(v); tok != "" && tokens[tok] {
				next[k] = clearKey(v)
				changed = true
			}
		}
	}
	if len(atOf) > 0 && atOf[0] != nil {
		if CapDirectionFingerprints(next, atOf[0]) > 0 {
			changed = true
		}
	}
	return changed
}

// AckDirectionSignals clears the reservation key on direction-level routine entries matching any
// delivered signal and enforces the deterministic per-direction and global entry caps when atOf is supplied.
func AckDirectionSignals[S any, F any](next map[string]F, signals []S, tokenOf func(S) string, keyOf func(F) string, clearKey func(F) F, atOf ...func(F) time.Time) bool {
	var tokens map[string]bool
	if len(signals) > 0 {
		tokens = make(map[string]bool, len(signals))
		for _, g := range signals {
			tokens[tokenOf(g)] = true
		}
	}
	return AckDirectionFingerprints(next, tokens, keyOf, clearKey, atOf...)
}

// DirectionNoiseTracker is a concurrency-safe short-window tracker for direction-level routine
// supervision denoising. Its zero value is ready to use.
type DirectionNoiseTracker struct {
	mu          sync.Mutex
	seen        map[string]DirectionSeen
	nextReserve uint64
}

func (t *DirectionNoiseTracker) capLocked() {
	CapDirectionFingerprints(t.seen, func(s DirectionSeen) time.Time { return s.at })
}

// Filter reserves surviving direction fingerprints under reserveToken and returns the denoised
// batch together with a rollback function that releases the uncommitted reservations on send failure.
func (t *DirectionNoiseTracker) Filter(
	notices []DirectionNotice,
	now time.Time,
	window time.Duration,
	reserveToken func(DirectionNotice) string,
) (kept []DirectionNotice, foldedByIndex map[int][]string, confirm func(), rollback func(), stats DirectionBatchStats) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = make(map[string]DirectionSeen)
	}
	for k, prev := range t.seen {
		if !withinDirectionWindow(now, prev.at, window) {
			delete(t.seen, k)
		}
	}
	t.capLocked()
	snapshot := maps.Clone(t.seen)
	type trackedNotice struct {
		notice   DirectionNotice
		siblings []string
	}
	wrapped := make([]trackedNotice, len(notices))
	for i, n := range notices {
		wrapped[i] = trackedNotice{notice: n}
	}
	keptWrapped, _, updates, _, stats := FoldDirectionBatch(
		wrapped,
		notices,
		now,
		window,
		snapshot,
		func(_ trackedNotice, n DirectionNotice) DirectionNotice { return n },
		func(item trackedNotice, siblings []string) trackedNotice {
			item.siblings = slices.Clone(siblings)
			return item
		},
	)
	kept = make([]DirectionNotice, len(keptWrapped))
	folded := make(map[int][]string)
	for i, item := range keptWrapped {
		kept[i] = item.notice
		if len(item.siblings) > 0 {
			folded[i] = item.siblings
		}
	}
	tokens := make(map[string]string, len(updates))
	prior := make(map[string]DirectionSeen, len(updates))
	hadPrior := make(map[string]bool, len(updates))
	for k, u := range updates {
		if old, exists := t.seen[k]; exists {
			prior[k] = old
			hadPrior[k] = true
		}
		tok := ""
		if reserveToken != nil {
			for _, n := range kept {
				if baseKey, hash, ok := DirectionFingerprint(n); ok && DirectionCompositeKey(baseKey, hash) == k {
					tok = reserveToken(n)
					break
				}
			}
		}
		t.nextReserve++
		u.reservedKey = fmt.Sprintf("%s#%d", tok, t.nextReserve)
		tokens[k] = u.reservedKey
		t.seen[k] = u
	}
	t.capLocked()
	confirm = func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		for k, tok := range tokens {
			if cur, exists := t.seen[k]; exists && cur.reservedKey == tok {
				cur.reservedKey = ""
				t.seen[k] = cur
			}
		}
		t.capLocked()
	}
	rollback = func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		for k, tok := range tokens {
			if cur, exists := t.seen[k]; exists && cur.reservedKey == tok {
				if hadPrior[k] {
					t.seen[k] = prior[k]
				} else {
					delete(t.seen, k)
				}
			}
		}
		t.capLocked()
	}
	return kept, folded, confirm, rollback, stats
}
