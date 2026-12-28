package convtags

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ResidentTransition records the profile-side resident mutations prepared inside one group/tag CAS proposal.
// Fields are unexported so this application-layer coordination token stays opaque outside convtags.
type ResidentTransition struct {
	promoted       map[string]string
	ended          []string
	unpinned       []string
	prevSeats      []string
	nextSeats      []string
	profileChanged bool
}

// ProfileChanged reports whether the CAS proposal mutated profile resident fields (leaders, pins, or placements).
func (t ResidentTransition) ProfileChanged() bool { return t.profileChanged }

// IsGrouped reports whether id currently carries a tag belonging to any sidebar group in groups/filters.
// ok is false when the tag book could not be read; callers enforcing deletion protection must fail closed.
func (b *Book[P]) IsGrouped(ctx context.Context, host platform.Base, groups []assistantwire.ConversationGroup, filters []string, id string) (grouped, ok bool) {
	effective := Groups(groups, filters)
	if len(effective) == 0 {
		return false, true
	}
	records, ok := b.Records(ctx, host)
	if !ok {
		return false, false
	}
	return GroupOf(records.TagsOf(id), effective) != "", true
}

// GroupedForDelete reports whether an active (non-archived) conversation id belongs to a sidebar group.
// Archived conversations bypass group delete protection; an unreadable tag book fails closed with err_unreadable.
func (b *Book[P]) GroupedForDelete(ctx context.Context, host platform.Base, groups []assistantwire.ConversationGroup, filters []string, id string, archived bool) (bool, error) {
	if archived {
		return false, nil
	}
	grouped, ok := b.IsGrouped(ctx, host, groups, filters, id)
	if !ok {
		return false, i18n.Err("assistant-conversation_delete.err_unreadable")
	}
	return grouped, nil
}

// ClassifyPromoteResult maps a conversation eligibility lookup into (machine, eligible, err),
// skipping permanent ineligibility sentinels and propagating transient failures as ErrResidentUnavailable.
func ClassifyPromoteResult(machine string, err, errRole, errMissing, errUnavailable error) (string, bool, error) {
	if err == nil {
		return machine, true, nil
	}
	if errors.Is(err, errRole) || errors.Is(err, errMissing) {
		return "", false, nil
	}
	if errors.Is(err, errUnavailable) {
		return "", false, ErrResidentUnavailable
	}
	return "", false, err
}

// ApplyProfileGroupFields applies optional conversation_groups / conversation_tag_filters updates on a
// profile write and, when the effective sidebar group list changed, reads the guarded tag book and invokes
// sync to reconcile resident seats inside the same CAS transaction.
func ApplyProfileGroupFields(
	ctx context.Context,
	write settings.ProfileEdit,
	groupsDst *[]assistantwire.ConversationGroup,
	filtersDst *[]string,
	writeGroups bool, nextGroups []assistantwire.ConversationGroup,
	writeFilters bool, nextFilters []string,
	sync func(prevGroups, nextGroups []assistantwire.ConversationGroup, records Records) (ResidentTransition, error),
) (ResidentTransition, error) {
	if !writeGroups && !writeFilters {
		return ResidentTransition{}, nil
	}
	prev := Groups(*groupsDst, *filtersDst)
	if writeGroups {
		*groupsDst = nextGroups
	}
	if writeFilters {
		*filtersDst = nextFilters
	}
	next := Groups(*groupsDst, *filtersDst)
	if slices.Equal(prev, next) {
		return ResidentTransition{}, nil
	}
	records, err := ReadGuardedBook(ctx, write)
	if err != nil {
		return ResidentTransition{}, err
	}
	return sync(prev, next, records)
}

// ResolveTagTarget resolves a conversation's machine and checks deletion tombstones against st's revisioned ledger.
func ResolveTagTarget[R any](
	ctx context.Context,
	st settings.RevisionStore,
	deletionsKey string,
	machine, id string,
	resolveMachine func() string,
	validID func(string) bool,
	available func(context.Context, string, string) error,
	aliases func(string) []string,
	lookup func(map[string]R, string, string) bool,
	deletedErr func(context.Context) error,
) (string, int64, error) {
	if machine == "" {
		machine = resolveMachine()
	}
	if machine == "" || !validID(id) {
		return "", 0, errors.New("invalid conversation id")
	}
	if err := available(ctx, machine, id); err != nil || st == nil {
		return machine, 0, err
	}
	var rows map[string]R
	rev, _, err := st.SettingWithRevision(ctx, deletionsKey, &rows)
	if err != nil {
		return "", 0, err
	}
	for _, alias := range aliases(machine) {
		if lookup(rows, alias, id) {
			return "", 0, deletedErr(ctx)
		}
	}
	return machine, rev, nil
}

// CompareGroupRenameAdmissions updates pending channel message and checkpoint default_tags during a group rename.
func CompareGroupRenameAdmissions(ctx context.Context, st GroupStore, expected map[string]int64, values map[string]any, from, to string) (map[string]int64, bool, error) {
	return st.CompareSettingsWithPendingAdmissions(ctx, expected, values, func(payload, checkpoint []byte) ([]byte, []byte, error) {
		var err error
		if payload, err = RenameStoredTags(payload, []string{"Message", "default_tags"}, from, to); err != nil {
			return nil, nil, err
		}
		checkpoint, err = RenameStoredTags(checkpoint, []string{"turn", "start", "default_tags"}, from, to)
		return payload, checkpoint, err
	})
}

// ReadGuardedBook loads the conversation tag book under write so profile-driven effective group edits
// (such as changing conversation_tag_filters while conversation_groups is nil) fence concurrent tag writes
// inside the same multi-key CAS transaction.
func ReadGuardedBook(ctx context.Context, write settings.ProfileEdit) (Records, error) {
	var records Records
	if write.Store() != nil {
		if err := write.ReadGuarded(ctx, BookKey, &records); err != nil {
			return nil, err
		}
	}
	if records == nil {
		records = Records{}
	}
	return records, nil
}

// ReadGroupedChecker returns a predicate reporting whether a conversation already belongs to an effective
// sidebar group in the guarded tag book. When no effective groups exist, it avoids reading the tag book.
func ReadGroupedChecker(ctx context.Context, write settings.ProfileEdit, groups []assistantwire.ConversationGroup, filters []string) (func(string) bool, error) {
	effective := Groups(groups, filters)
	if len(effective) == 0 {
		return nil, nil
	}
	records, err := ReadGuardedBook(ctx, write)
	if err != nil {
		return nil, err
	}
	return func(id string) bool { return GroupOf(records.TagsOf(id), effective) != "" }, nil
}

// IsOutsideDirection caches store.OutsideDirections reads across a candidate batch in SyncResidents.
func NewOutsideChecker(ctx context.Context, store any, directionOutside func(string) bool) func(string) (bool, error) {
	var outside map[string]db.OutsideDirection
	var loaded bool
	return func(id string) (bool, error) {
		if !loaded {
			if st, ok := store.(interface {
				OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
			}); ok {
				rows, err := st.OutsideDirections(ctx)
				if err != nil {
					return false, err
				}
				outside = rows
			}
			loaded = true
		}
		if _, ok := outside[id]; ok {
			return true, nil
		}
		return directionOutside(id), nil
	}
}

// SyncResidentSeats aligns leaders, pins, and placements with sidebar group membership in one CAS proposal.
// It processes departures before promotions so a full resident roster swapping seats in one batch does not
// trip maxLeaders due to candidate ID ordering. Chats entering a sidebar group are unpinned while staying
// continuously in leaders (or promoted when eligible), and chats leaving all sidebar groups exit leaders
// non-destructively (unless pinned or an outside reporting direction). Transient lookup errors from
// canPromote are propagated to abort the CAS rather than silently skipping promotion.
func SyncResidentSeats(
	ctx context.Context,
	mainID, bgID string,
	prevGroups, nextGroups []assistantwire.ConversationGroup,
	prevRecords, nextRecords Records,
	touchedIDs []string,
	leaders *[]string,
	pins *[]assistantwire.ConversationPin,
	placed *[]assistantwire.ConversationPlacement,
	maxLeaders int,
	dropPin func(*[]assistantwire.ConversationPin, string) bool,
	hasPin func([]assistantwire.ConversationPin, string) bool,
	dropPlacement func(*[]assistantwire.ConversationPlacement, string) bool,
	endLeader func(*[]string, string) bool,
	canPromote func(string) (string, bool, error),
	isOutside func(string) (bool, error),
	limitErr func(int) error,
) (ResidentTransition, error) {
	var tr ResidentTransition
	seen := make(map[string]bool, len(touchedIDs)+len(prevRecords)+len(nextRecords))
	candidates := make([]string, 0, len(touchedIDs)+len(prevRecords)+len(nextRecords))
	addCandidate := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		candidates = append(candidates, id)
	}
	for _, id := range touchedIDs {
		addCandidate(id)
	}
	if !slices.Equal(prevGroups, nextGroups) {
		for id := range prevRecords {
			addCandidate(id)
		}
		for id := range nextRecords {
			addCandidate(id)
		}
	}
	if len(candidates) == 0 {
		return tr, nil
	}
	slices.Sort(candidates)

	tr.prevSeats = slices.Clone(*leaders)
	nextLeaders := slices.Clone(*leaders)
	nextPins := slices.Clone(*pins)
	nextPlaced := slices.Clone(*placed)
	changed := false

	// Pass 1: remove departing residents first so freed seats are available to promotions in the same batch.
	var entering []string
	for _, id := range candidates {
		if id == mainID || id == bgID {
			continue
		}
		prevGroup := GroupOf(prevRecords.TagsOf(id), prevGroups)
		nextGroup := GroupOf(nextRecords.TagsOf(id), nextGroups)
		if nextGroup != "" {
			entering = append(entering, id)
			continue
		}
		if prevGroup != "" && slices.Contains(nextLeaders, id) && !hasPin(nextPins, id) {
			ext, err := isOutside(id)
			if err != nil {
				return ResidentTransition{}, err
			}
			if !ext && endLeader(&nextLeaders, id) {
				tr.ended = append(tr.ended, id)
				changed = true
			}
		}
	}

	// Pass 2: unpin/clear placements and promote eligible entering residents against maxLeaders.
	for _, id := range entering {
		if dropPin(&nextPins, id) {
			tr.unpinned = append(tr.unpinned, id)
			changed = true
		}
		if dropPlacement(&nextPlaced, id) {
			changed = true
		}
		if slices.Contains(nextLeaders, id) {
			continue
		}
		machine, ok, err := canPromote(id)
		if err != nil {
			return ResidentTransition{}, err
		}
		if !ok {
			continue
		}
		if len(nextLeaders) >= maxLeaders {
			return ResidentTransition{}, limitErr(maxLeaders)
		}
		nextLeaders = append(nextLeaders, id)
		if tr.promoted == nil {
			tr.promoted = make(map[string]string)
		}
		tr.promoted[id] = machine
		changed = true
	}

	if changed {
		*leaders = nextLeaders
		*pins = nextPins
		*placed = nextPlaced
		tr.profileChanged = true
	}
	tr.nextSeats = slices.Clone(*leaders)
	return tr, nil
}

// FinishResidentTransition runs post-commit seat refresh, role notifications, direction promotion,
// and non-destructive direction ending after a committed CAS transaction mutated resident seats.
func FinishResidentTransition(
	prevMain, prevBg, nextMain, nextBg string,
	tr ResidentTransition,
	seatsChanged func(main, bg string, seats []string),
	rolesChanged func(prev, next []string),
	promote func(id, machine string),
	end func(id string),
	directionsSoon func(),
) {
	if !slices.Equal(tr.prevSeats, tr.nextSeats) || prevMain != nextMain || prevBg != nextBg {
		seatsChanged(nextMain, nextBg, tr.nextSeats)
	}
	if len(tr.prevSeats) != len(tr.nextSeats) || slices.ContainsFunc(tr.prevSeats, func(id string) bool { return !slices.Contains(tr.nextSeats, id) }) {
		rolesChanged(tr.prevSeats, tr.nextSeats)
	}
	FinishResidentEffects(tr, promote, end, directionsSoon)
}

// FinishResidentEffects applies direction promotion and non-destructive direction ending after a profile
// write (such as PUT /api/v1/assistant updating conversation_tag_filters) whose seat/role notifications
// were already emitted by updateProfile.
func FinishResidentEffects(
	tr ResidentTransition,
	promote func(id, machine string),
	end func(id string),
	directionsSoon func(),
) {
	if !tr.profileChanged {
		return
	}
	for id, machine := range tr.promoted {
		promote(id, machine)
	}
	for _, id := range tr.ended {
		end(id)
	}
	if len(tr.ended) > 0 {
		directionsSoon()
	}
}
