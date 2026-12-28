package fleetstate

import (
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CloneInteraction returns a value copy of ix whose mutable slice and pointer
// fields are defensively cloned so pure query, mirror, and presentation callers
// cannot mutate live active-card state held under fleet.mu.
func CloneInteraction(ix proto.Interaction) proto.Interaction {
	if ix.ToolInput != nil {
		ix.ToolInput = slices.Clone(ix.ToolInput)
	}
	if ix.AlwaysKeys != nil {
		ix.AlwaysKeys = slices.Clone(ix.AlwaysKeys)
	}
	if ix.AlwaysHonored != nil {
		v := *ix.AlwaysHonored
		ix.AlwaysHonored = &v
	}
	if ix.SeenAt != nil {
		t := *ix.SeenAt
		ix.SeenAt = &t
	}
	if ix.NativeQuestionIndices != nil {
		ix.NativeQuestionIndices = slices.Clone(ix.NativeQuestionIndices)
	}
	return ix
}

// ActiveCardView is a read-only point-in-time snapshot of one active fleet card.
// Query, mirror, journal-retention and presentation paths read immutable copies
// through this projection rather than holding mutable card pointers or locking
// fleet.mu directly. Fields stay unexported so the package adds no exported-field
// record.
type ActiveCardView struct {
	ix               proto.Interaction
	display          proto.Interaction
	receivedAt       time.Time
	claimed          bool
	told             bool
	local            bool
	codex            bool
	hasPrepared      bool
	preparedWaiting  bool
	preparedTerminal bool
	preparedDurable  bool
	preparedGen      uint64
	graceEnded       bool
	expired          bool
	routed           bool
	routeWaking      bool
	routeTodo        string
	routeWork        string
}

// NewActiveCardView builds an immutable read-only projection from one active card.
// Both ix and display are defensively cloned at capture time.
func NewActiveCardView(
	ix, display proto.Interaction,
	receivedAt time.Time,
	claimed, told, local, codex bool,
	hasPrepared, preparedWaiting, preparedTerminal, preparedDurable bool,
	preparedGen uint64,
) ActiveCardView {
	return ActiveCardView{
		ix:               CloneInteraction(ix),
		display:          CloneInteraction(display),
		receivedAt:       receivedAt,
		claimed:          claimed,
		told:             told,
		local:            local,
		codex:            codex,
		hasPrepared:      hasPrepared,
		preparedWaiting:  preparedWaiting,
		preparedTerminal: preparedTerminal,
		preparedDurable:  preparedDurable,
		preparedGen:      preparedGen,
	}
}

func (v ActiveCardView) Ix() proto.Interaction      { return CloneInteraction(v.ix) }
func (v ActiveCardView) Display() proto.Interaction { return CloneInteraction(v.display) }
func (v ActiveCardView) ReceivedAt() time.Time      { return v.receivedAt }
func (v ActiveCardView) Claimed() bool              { return v.claimed }
func (v ActiveCardView) Told() bool                 { return v.told }
func (v ActiveCardView) Local() bool                { return v.local }
func (v ActiveCardView) Codex() bool                { return v.codex }
func (v ActiveCardView) HasPrepared() bool          { return v.hasPrepared }
func (v ActiveCardView) PreparedWaiting() bool      { return v.preparedWaiting }
func (v ActiveCardView) PreparedTerminal() bool     { return v.preparedTerminal }
func (v ActiveCardView) PreparedDurable() bool      { return v.preparedDurable }
func (v ActiveCardView) PreparedGen() uint64        { return v.preparedGen }

// WithEnding adds how far the card's end has come: its grace period ran out, or its deadline did.
func (v ActiveCardView) WithEnding(graceEnded, expired bool) ActiveCardView {
	v.graceEnded, v.expired = graceEnded, expired
	return v
}

// WithRoute adds that supervisors hold the card on its way up to the user: the to-do and the work it goes up for, and
// whether a wake carrying it is in flight.
func (v ActiveCardView) WithRoute(todo, work string, waking bool) ActiveCardView {
	v.routed, v.routeTodo, v.routeWork, v.routeWaking = true, todo, work, waking
	return v
}

func (v ActiveCardView) ID() string        { return v.ix.ID }
func (v ActiveCardView) MachineID() string { return v.ix.MachineID }
func (v ActiveCardView) SessionID() string { return v.ix.SessionID }
func (v ActiveCardView) GraceEnded() bool  { return v.graceEnded }
func (v ActiveCardView) Expired() bool     { return v.expired }
func (v ActiveCardView) Routed() bool      { return v.routed }
func (v ActiveCardView) RouteTodo() string { return v.routeTodo }
func (v ActiveCardView) RouteWork() string { return v.routeWork }
func (v ActiveCardView) RouteWaking() bool { return v.routeWaking }
func (v ActiveCardView) StillPending() bool {
	return !v.claimed && (!v.hasPrepared || !v.preparedTerminal)
}

// WithCards executes fn while holding mu and releases it via defer.
func WithCards(mu *sync.Mutex, fn func()) {
	mu.Lock()
	defer mu.Unlock()
	fn()
}

// EnsureCardMap initializes *cards on first write and returns it. Caller holds mu.
func EnsureCardMap[C comparable](cards *map[string]C) map[string]C {
	if *cards == nil {
		*cards = map[string]C{}
	}
	return *cards
}

// CardView snapshots one active card as a read-only ActiveCardView under mu.
func CardView[C comparable](mu *sync.Mutex, cards *map[string]C, id string, project func(C) ActiveCardView) (ActiveCardView, bool) {
	mu.Lock()
	defer mu.Unlock()
	c, ok := (*cards)[id]
	var zero C
	if !ok || c == zero {
		return ActiveCardView{}, false
	}
	return project(c), true
}

// AllCardViews snapshots every active card as read-only ActiveCardView values under mu.
func AllCardViews[C comparable](mu *sync.Mutex, cards *map[string]C, project func(C) ActiveCardView) []ActiveCardView {
	mu.Lock()
	defer mu.Unlock()
	m := *cards
	out := make([]ActiveCardView, 0, len(m))
	var zero C
	for _, c := range m {
		if c == zero {
			continue
		}
		out = append(out, project(c))
	}
	return out
}

// HasCard reports whether id currently holds an active card under mu.
func HasCard[C comparable](mu *sync.Mutex, cards *map[string]C, id string) bool {
	mu.Lock()
	defer mu.Unlock()
	c, ok := (*cards)[id]
	var zero C
	return ok && c != zero
}

// IsCurrentCard reports whether expected is still the active entry under id.
func IsCurrentCard[C comparable](mu *sync.Mutex, cards *map[string]C, id string, expected C) bool {
	var zero C
	if expected == zero {
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	return (*cards)[id] == expected
}

// CardSnapshotIfCurrent captures a cloned interaction iff expected is still active under id.
func CardSnapshotIfCurrent[C comparable](mu *sync.Mutex, cards *map[string]C, id string, expected C, read func(C) proto.Interaction) (proto.Interaction, bool) {
	var zero C
	if expected == zero {
		return proto.Interaction{}, false
	}
	mu.Lock()
	defer mu.Unlock()
	if (*cards)[id] != expected {
		return proto.Interaction{}, false
	}
	return CloneInteraction(read(expected)), true
}

// TakeCardIf atomically removes expected under id iff it is still current and
// allow (when non-nil) accepts it. onRemove runs under mu immediately after
// deleting the map entry so card-owned timers and end-markers stay atomic with removal.
func TakeCardIf[C comparable](mu *sync.Mutex, cards *map[string]C, id string, expected C, allow func(C) bool, onRemove func(string, C)) (C, bool) {
	var zero C
	if expected == zero {
		return zero, false
	}
	mu.Lock()
	defer mu.Unlock()
	m := *cards
	cur := m[id]
	if cur != expected {
		return zero, false
	}
	if allow != nil && !allow(cur) {
		return zero, false
	}
	delete(m, id)
	if onRemove != nil {
		onRemove(id, cur)
	}
	return cur, true
}

// TakeCardByID atomically removes and returns the active entry under id, if any.
func TakeCardByID[C comparable](mu *sync.Mutex, cards *map[string]C, id string, onRemove func(string, C)) (C, bool) {
	var zero C
	mu.Lock()
	defer mu.Unlock()
	m := *cards
	cur, ok := m[id]
	if !ok || cur == zero {
		return zero, false
	}
	delete(m, id)
	if onRemove != nil {
		onRemove(id, cur)
	}
	return cur, true
}

// TakeMatchingCards atomically removes and returns every active card accepted by match.
func TakeMatchingCards[C comparable](mu *sync.Mutex, cards *map[string]C, match func(C) bool, onRemove func(string, C)) []C {
	mu.Lock()
	defer mu.Unlock()
	m := *cards
	var taken []C
	for id, c := range m {
		if match(c) {
			delete(m, id)
			if onRemove != nil {
				onRemove(id, c)
			}
			taken = append(taken, c)
		}
	}
	return taken
}

// HasMatchingCard reports whether any active entry satisfies match under mu.
func HasMatchingCard[C comparable](mu *sync.Mutex, cards *map[string]C, match func(C) bool) bool {
	mu.Lock()
	defer mu.Unlock()
	for _, c := range *cards {
		if match(c) {
			return true
		}
	}
	return false
}

// FindMatchingCard returns the first active entry accepted by match under mu.
func FindMatchingCard[C comparable](mu *sync.Mutex, cards *map[string]C, match func(C) bool) (C, bool) {
	var zero C
	mu.Lock()
	defer mu.Unlock()
	for _, c := range *cards {
		if match(c) {
			return c, true
		}
	}
	return zero, false
}

// CollectMatchingCards visits active entries under mu and returns values for which collect returns true.
func CollectMatchingCards[C comparable, R any](mu *sync.Mutex, cards *map[string]C, collect func(C) (R, bool)) []R {
	mu.Lock()
	defer mu.Unlock()
	var out []R
	for _, c := range *cards {
		if v, ok := collect(c); ok {
			out = append(out, v)
		}
	}
	return out
}

const (
	unansweredOutcomeClaimed = iota
	unansweredOutcomeWaitPersisting
	unansweredOutcomePersistenceErr
	unansweredOutcomeAlreadyClaimed
	unansweredOutcomeNotCurrent
	unansweredOutcomeRemainsPending
	unansweredOutcomeOrphaned
)

// UnansweredClaimResult captures the atomic single-terminal arbitration result
// when an interaction waiter's deadline expires or its caller disconnects.
type UnansweredClaimResult struct {
	outcome   int
	hasAnswer bool
	expiredIx proto.Interaction
}

func UnansweredClaimed(ix proto.Interaction) UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeClaimed, expiredIx: CloneInteraction(ix)}
}
func UnansweredWaitPersisting() UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeWaitPersisting}
}
func UnansweredPersistenceErr() UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomePersistenceErr}
}
func UnansweredAlreadyClaimed(hasAnswer bool) UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeAlreadyClaimed, hasAnswer: hasAnswer}
}
func UnansweredNotCurrent() UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeNotCurrent}
}
func UnansweredRemainsPending() UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeRemainsPending}
}
func UnansweredOrphaned() UnansweredClaimResult {
	return UnansweredClaimResult{outcome: unansweredOutcomeOrphaned}
}

func (r UnansweredClaimResult) Claimed() bool { return r.outcome == unansweredOutcomeClaimed }
func (r UnansweredClaimResult) WaitPersisting() bool {
	return r.outcome == unansweredOutcomeWaitPersisting
}
func (r UnansweredClaimResult) PersistenceErr() bool {
	return r.outcome == unansweredOutcomePersistenceErr
}
func (r UnansweredClaimResult) AlreadyClaimed() bool {
	return r.outcome == unansweredOutcomeAlreadyClaimed
}
func (r UnansweredClaimResult) NotCurrent() bool { return r.outcome == unansweredOutcomeNotCurrent }
func (r UnansweredClaimResult) RemainsPending() bool {
	return r.outcome == unansweredOutcomeRemainsPending
}
func (r UnansweredClaimResult) Orphaned() bool               { return r.outcome == unansweredOutcomeOrphaned }
func (r UnansweredClaimResult) HasAnswer() bool              { return r.hasAnswer }
func (r UnansweredClaimResult) ExpiredIx() proto.Interaction { return CloneInteraction(r.expiredIx) }

// NotePreparedEnded records that a prepared card left the active map and prunes
// entries older than keepFor. Caller holds the fleet mutex.
func NotePreparedEnded(ended *map[string]time.Time, id string, now time.Time, keepFor time.Duration) {
	if *ended == nil {
		*ended = map[string]time.Time{}
	}
	for k, at := range *ended {
		if now.Sub(at) >= keepFor {
			delete(*ended, k)
		}
	}
	(*ended)[id] = now
}

// BuildPendingCardsSnapshot projects one atomic slice of active card views plus
// authoritative review cards into the sorted display list, told set, and
// receive-time map used by transport and visibility projections.
func BuildPendingCardsSnapshot(
	views []ActiveCardView,
	reviewCards []proto.Interaction,
	reviewTool string,
	decorate func(proto.Interaction) proto.Interaction,
) ([]proto.Interaction, map[string]bool, map[string]time.Time) {
	out := make([]proto.Interaction, 0, len(views)+len(reviewCards))
	told := make(map[string]bool, len(views))
	receivedAt := make(map[string]time.Time, len(views))
	for _, v := range views {
		ix := v.Display()
		out = append(out, ix)
		if v.Told() {
			told[ix.ID] = true
		}
		receivedAt[ix.ID] = v.ReceivedAt()
	}
	reviewCurrent := make(map[string]bool, len(reviewCards))
	for _, ix := range reviewCards {
		reviewCurrent[ix.ID] = true
	}
	seen := make(map[string]bool, len(out)+len(reviewCards))
	unique := out[:0]
	for _, ix := range out {
		if ix.ToolName == reviewTool && !reviewCurrent[ix.ID] {
			continue
		}
		if !seen[ix.ID] {
			seen[ix.ID] = true
			unique = append(unique, ix)
		}
	}
	for _, ix := range reviewCards {
		if !seen[ix.ID] {
			seen[ix.ID] = true
			unique = append(unique, ix)
		}
	}
	out = unique
	if decorate != nil {
		for i := range out {
			out[i] = decorate(out[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return interactionLess(out[i], out[j]) })
	return out, told, receivedAt
}

// interactionLess gives card lists a total order: oldest first, and equal
// timestamps tie-broken by id. Active card views are read from a map, so without
// the id tie-break equal-time cards would keep a different order on each read.
func interactionLess(a, b proto.Interaction) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// UnclaimedDisplayCards extracts display projections of unclaimed cards; when
// sortByCreated is true the result is ordered by CreatedAt ascending.
func UnclaimedDisplayCards(views []ActiveCardView, sortByCreated bool) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(views))
	for _, v := range views {
		if !v.Claimed() {
			out = append(out, v.Display())
		}
	}
	if sortByCreated {
		sort.Slice(out, func(i, j int) bool { return interactionLess(out[i], out[j]) })
	}
	return out
}

// UnclaimedRawCards extracts cloned raw interactions of unclaimed cards.
func UnclaimedRawCards(views []ActiveCardView) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(views))
	for _, v := range views {
		if !v.Claimed() {
			out = append(out, v.Ix())
		}
	}
	return out
}

// DismissedReason maps a terminal unanswered history status to its dismiss reason.
func DismissedReason(status string) string {
	if status == "expired" {
		return proto.DismissedExpired
	}
	return proto.DismissedWithdrawn
}

// StoredOutcome maps a durable interaction outcome query into the resumable hook resolution.
func StoredOutcome(status string, res *proto.Resolution, err error) (string, proto.Resolution, bool) {
	switch {
	case err != nil || status == "" || status == "pending":
		return status, proto.Resolution{}, false
	case res != nil && (status == "resolved" || status == "cancelled" && res.Cancel):
		return status, *res, true
	default:
		r := proto.Resolution{Dismiss: true}
		if res != nil && res.Dismiss {
			r = *res
		}
		if r.Reason == "" && (status == "expired" || status == "cancelled") {
			r.Reason = DismissedReason(status)
		}
		return status, r, true
	}
}

// TerminalReconciled reports whether a hook card's tool call can be reconciled
// against the terminal transcript (an ExitPlanMode plan or a resumable Claude
// Code hook permission). Local, prepared, or already-claimed cards are excluded.
func TerminalReconciled(ix proto.Interaction, hasLocal, hasPrepared, claimed bool) bool {
	if hasLocal || hasPrepared || claimed {
		return false
	}
	switch ix.Kind {
	case proto.IxPlan:
		return ix.ToolName == "ExitPlanMode"
	case proto.IxPermission:
		return (ix.ToolUseID != "" || len(ix.ToolInput) > 0) && ix.Agent == "" && ix.Resumable
	}
	return false
}

// ExpectationMatches checks an occurrence/timestamp expectation against live ix
// under the active-card claim lock.
func ExpectationMatches(createdAt *time.Time, occurrence *proto.Interaction, live proto.Interaction, same func(proto.Interaction, proto.Interaction) bool) bool {
	if occurrence != nil {
		if !occurrence.Detachable && occurrence.CreatedAt.IsZero() {
			return true
		}
		return same(*occurrence, live)
	}
	return createdAt == nil || live.CreatedAt.Equal(*createdAt)
}
