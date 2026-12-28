package convpins

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ConversationDirectionsKey stores per-conversation direction metadata (notes, auto-review policy,
// goal-level progress, and policy fingerprint state) for non-leader conversations (ordinary chats
// and space supervisors) separately from legacy assistant.directions so rolling back to an older
// manager never strips fields or marks non-leader conversations as ended legacy directions.
const ConversationDirectionsKey = "assistant.conversation_directions"

// SnapshotActiveConversationCap limits how many pinned or active non-main conversations are
// added to the main-chat live snapshot beyond legacy leaders and space supervisors.
const SnapshotActiveConversationCap = 24

// SplitDirectionRecords partitions in-memory direction records into legacy assistant.directions
// entries and rollback-safe assistant.conversation_directions entries.
func SplitDirectionRecords[V any](all map[string]*V, isConversationOnly func(*V) bool) (legacy, conv map[string]*V) {
	legacy = make(map[string]*V, len(all))
	conv = make(map[string]*V)
	for id, v := range all {
		if v == nil {
			continue
		}
		if isConversationOnly(v) {
			conv[id] = v
		} else {
			legacy[id] = v
		}
	}
	return legacy, conv
}

// MergeDirectionBooks merges legacy assistant.directions and rollback-safe
// assistant.conversation_directions into a single in-memory map. Records in
// assistant.conversation_directions always keep conversation_only = true unless a legacy
// assistant.directions record already owns that id (for example after promotion). When an entry
// exists in both, the legacy record wins and inherits any missing notes/policy/progress from the
// conversation-only record.
func MergeDirectionBooks[V any](
	legacy, conv map[string]*V,
	markConversationOnly func(*V),
	inherit func(dst, src *V),
) map[string]*V {
	out := make(map[string]*V, len(legacy)+len(conv))
	for id, v := range legacy {
		if v != nil {
			out[id] = v
		}
	}
	for id, v := range conv {
		if v == nil {
			continue
		}
		markConversationOnly(v)
		if dst, exists := out[id]; exists {
			if inherit != nil {
				inherit(dst, v)
			}
			continue
		}
		out[id] = v
	}
	return out
}

// DirectionBookStore is the narrow settings store surface needed to persist direction books.
type DirectionBookStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

// LoadDirectionBooks loads both assistant.directions and assistant.conversation_directions from st.
// If st is nil, it returns empty maps. Any read error from either key aborts loading so callers
// fail closed and never overwrite persisted state.
func LoadDirectionBooks[V any](
	ctx context.Context,
	st DirectionBookStore,
	markConversationOnly func(*V),
	inherit func(dst, src *V),
) (map[string]*V, error) {
	legacy := map[string]*V{}
	conv := map[string]*V{}
	if st != nil {
		if _, err := st.Setting(ctx, settings.DirectionsKey, &legacy); err != nil {
			return nil, err
		}
		if _, err := st.Setting(ctx, ConversationDirectionsKey, &conv); err != nil {
			return nil, err
		}
	}
	return MergeDirectionBooks(legacy, conv, markConversationOnly, inherit), nil
}

// SaveDirectionBooks persists legacy records under assistant.directions and conversation-only
// records under assistant.conversation_directions. Using atomic PutSettings when supported keeps
// both keys consistent across promotion/migration while keeping assistant.directions free of
// conversation-only entries that older managers would misclassify on rollback.
func SaveDirectionBooks[V any](
	ctx context.Context,
	st DirectionBookStore,
	all map[string]*V,
	isConversationOnly func(*V) bool,
) error {
	if st == nil {
		return nil
	}
	legacy, conv := SplitDirectionRecords(all, isConversationOnly)
	if batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, map[string]any{
			settings.DirectionsKey:    legacy,
			ConversationDirectionsKey: conv,
		})
	}
	if err := st.PutSetting(ctx, ConversationDirectionsKey, conv); err != nil {
		return err
	}
	return st.PutSetting(ctx, settings.DirectionsKey, legacy)
}

// TrackedCompactSessions collects deduplicated conversation IDs on machine that should be tracked
// by mainAutoCompactSessions (main, current direction leaders, public space conversations, and
// pinned non-main conversations hosted on machine).
func TrackedCompactSessions(
	machine, main, background string,
	isMainOnMachine bool,
	leaders []string,
	pins []assistantwire.ConversationPin,
	spaceIDs []string,
	onMachine func(id string) bool,
) []string {
	if machine == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{"": true}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range spaceIDs {
		if id != main && !slices.Contains(leaders, id) {
			add(id)
		}
	}
	if isMainOnMachine && main != "" {
		add(main)
	}
	for _, id := range leaders {
		if id != "" && id != main && onMachine(id) {
			add(id)
		}
	}
	for _, pin := range pins {
		id := strings.TrimSpace(string(pin.ConversationID))
		if id == "" || id == main || id == background || seen[id] {
			continue
		}
		if onMachine(id) {
			add(id)
		}
	}
	return out
}

// ResolveCompactRole classifies conversation sid on machine for automatic compaction and
// assistant.main_compact_window ("main", "leader", "space", or ""). Pinned non-main conversations
// running on machine receive the "leader" compaction role so they share main_compact_window and
// early idle/turn-end compaction; unpinning restores "" (ordinary launcher window).
func ResolveCompactRole(
	machine, sid, main, background string,
	isMainOnMachine, isLeader, isPinned, isOnMachine, isPublicSpace bool,
) string {
	if sid == "" || machine == "" {
		return ""
	}
	if isMainOnMachine {
		return "main"
	}
	if isLeader && isOnMachine {
		return "leader"
	}
	if sid != main && sid != background && isPinned && isOnMachine {
		return "leader"
	}
	if sid != main && !isLeader && isPublicSpace {
		return "space"
	}
	return ""
}

// ActiveConversationIDs builds the ordered, deduplicated list of active non-main business lines
// for snapshots and briefings: baseIDs first (e.g. resident leaders / active supervisors), then
// pinned non-main conversations, then non-main conversations that currently own open supervised
// tasks. Main, background supervisor, leader-agent refs ("machine/session"), hidden conversations,
// and archived/ineligible entries (when filter returns false) are excluded. maxExtra > 0 bounds
// how many non-base pinned/active conversations are appended, and caps baseIDs at
// SnapshotActiveConversationCap when baseIDs exceeds SnapshotActiveConversationCap so snapshots stay bounded.
func ActiveConversationIDs(
	main, background string,
	baseIDs []string,
	pins []assistantwire.ConversationPin,
	openTaskSupervisors []string,
	hidden map[string]bool,
	eligible func(id string) bool,
	maxExtra int,
) []string {
	seen := map[string]bool{"": true}
	if main != "" {
		seen[main] = true
	}
	if background != "" {
		seen[background] = true
	}
	out := make([]string, 0, len(baseIDs)+len(pins))
	baseCap := SnapshotActiveConversationCap
	if maxExtra > baseCap {
		baseCap = maxExtra
	}
	for _, id := range baseIDs {
		id = strings.TrimSpace(id)
		if seen[id] || hidden[id] {
			continue
		}
		if maxExtra > 0 && len(out) >= baseCap {
			break
		}
		seen[id] = true
		out = append(out, id)
	}
	extra := 0
	tryAdd := func(id string) {
		id = strings.TrimSpace(id)
		if seen[id] || hidden[id] || strings.Contains(id, "/") {
			return
		}
		if maxExtra > 0 && extra >= maxExtra {
			return
		}
		if eligible != nil && !eligible(id) {
			return
		}
		seen[id] = true
		extra++
		out = append(out, id)
	}
	for _, pin := range pins {
		tryAdd(string(pin.ConversationID))
	}
	sortedTasks := slices.Clone(openTaskSupervisors)
	slices.Sort(sortedTasks)
	for _, id := range sortedTasks {
		tryAdd(id)
	}
	return out
}

// FormatDirectionSnapshotName appends a compact latest goal-level progress hint (when fresh within
// 24 hours) to a direction or active conversation's display label in the main-chat live snapshot.
func FormatDirectionSnapshotName(name string, p *assistantwire.LeaderProgressSnapshot, now time.Time) string {
	if p == nil || p.At.IsZero() || now.Sub(p.At) > 24*time.Hour {
		return name
	}
	var parts []string
	if s := strings.TrimSpace(p.Doing); s != "" {
		parts = append(parts, "doing="+clipRunes(s, 48))
	} else if s := strings.TrimSpace(p.Reached); s != "" {
		parts = append(parts, "reached="+clipRunes(s, 48))
	}
	if s := strings.TrimSpace(p.NeedsYou); s != "" {
		parts = append(parts, "needs_you="+clipRunes(s, 40))
	}
	if len(parts) == 0 {
		return name
	}
	return cmp.Or(name, "conversation") + " (" + strings.Join(parts, "; ") + ")"
}

func clipRunes(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// TallyLeaderProjects picks, for each supervisor, the project slug most of its tasks belong to
// (breaking ties by newest creation time, then lexicographically).
func TallyLeaderProjects(visit func(add func(supervisor, project string, createdAt time.Time))) map[string]string {
	type tally struct {
		n    int
		last time.Time
	}
	counts := map[string]map[string]*tally{}
	visit(func(supervisor, project string, createdAt time.Time) {
		if supervisor == "" || project == "" {
			return
		}
		by := counts[supervisor]
		if by == nil {
			by = map[string]*tally{}
			counts[supervisor] = by
		}
		c := by[project]
		if c == nil {
			c = &tally{}
			by[project] = c
		}
		c.n++
		if createdAt.After(c.last) {
			c.last = createdAt
		}
	})
	out := map[string]string{}
	for lead, by := range counts {
		best, bestTally := "", tally{}
		for p, c := range by {
			if c.n > bestTally.n || c.n == bestTally.n && (c.last.After(bestTally.last) || c.last.Equal(bestTally.last) && p < best) {
				best, bestTally = p, *c
			}
		}
		out[lead] = best
	}
	return out
}

// InheritConversationMetadata copies missing notes, auto-review policy, progress, and policy
// fingerprint fields from a conversation-only record onto a legacy direction record.
func InheritConversationMetadata(
	dstNotes *string, dstNotesAt, dstNotesLastAt **time.Time,
	dstPolicy *assistantwire.AutoReviewPolicy,
	dstProgress **assistantwire.LeaderProgressSnapshot,
	dstNotesInEffect **string, dstRoleInEffect *string,
	srcNotes string, srcNotesAt, srcNotesLastAt *time.Time,
	srcPolicy assistantwire.AutoReviewPolicy,
	srcProgress *assistantwire.LeaderProgressSnapshot,
	srcNotesInEffect *string, srcRoleInEffect string,
) {
	if *dstNotes == "" && srcNotes != "" {
		*dstNotes, *dstNotesAt, *dstNotesLastAt = srcNotes, srcNotesAt, srcNotesLastAt
	}
	if *dstPolicy == "" && srcPolicy != "" {
		*dstPolicy = srcPolicy
	}
	if *dstProgress == nil && srcProgress != nil {
		cp := *srcProgress
		*dstProgress = &cp
	}
	if *dstNotesInEffect == nil && srcNotesInEffect != nil {
		cp := *srcNotesInEffect
		*dstNotesInEffect = &cp
	}
	if *dstRoleInEffect == "" && srcRoleInEffect != "" {
		*dstRoleInEffect = srcRoleInEffect
	}
}

// ActiveDirectionSummaryInput bundles the inputs needed to build main-chat direction labels
// including pinned and active non-main conversations with fresh progress hints.
func AnnotateSnapshotNames(ids []string, names map[string]string, progressOf func(string) (*assistantwire.LeaderProgressSnapshot, bool), now time.Time) {
	for _, id := range ids {
		if p, convOnly := progressOf(id); convOnly && p != nil {
			names[id] = FormatDirectionSnapshotName(names[id], p, now)
		}
	}
}

// OutsideDirectionWriteValues builds the settings write map for creating an outside direction.
// It always writes the profile and legacy assistant.directions, and includes
// assistant.conversation_directions only when conversation-only records are present so legacy
// CAS write-sets remain unchanged when no conversation-only records exist.
func OutsideDirectionWriteValues[V any](profile any, all map[string]*V, isConversationOnly func(*V) bool) map[string]any {
	legacy, conv := SplitDirectionRecords(all, isConversationOnly)
	values := map[string]any{settings.ProfileKey: profile, settings.DirectionsKey: legacy}
	if len(conv) > 0 {
		values[ConversationDirectionsKey] = conv
	}
	return values
}

// DistinctMachines deduplicates machine IDs by canonical identity, skipping blanks.
func DistinctMachines(ids []string, canonical func(string) string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range ids {
		if m == "" {
			continue
		}
		canon := canonical(m)
		if seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, m)
	}
	return out
}
