package feed

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// CardDoneAt is the inbox's read-only completion lookup for message cards: sentOnly selects a recorded reply that
// went out from the card, otherwise the item's filing time. The root supplies it; the feed never writes a row here.
type CardDoneAt func(ctx context.Context, ids []string, sentOnly bool) map[string]time.Time

// PresentMessageCards restores send and filing facts on the message cards of a paged, open or clear-floor read.
// A recorded reply fills a missing sent_at; a card without one gets filed_at while its inbox item is filed. The
// facts are projected onto the returned page only: reading old or cleared data neither repairs stored feed rows nor
// broadcasts a change, so a restart repeats the same read without a write. Full and raw reads keep their separate
// durable reconciliation.
func PresentMessageCards(ctx context.Context, items []assistantwire.FeedItem, done CardDoneAt) []assistantwire.FeedItem {
	ids := unsentCardRefs(items)
	if len(ids) == 0 {
		return items
	}
	sent := done(ctx, ids, true)
	for i, it := range items {
		if it.Kind != feedMessage || cardSentAt(it) != nil {
			continue
		}
		if at, ok := sent[it.Ref]; ok && !at.Before(it.At) {
			items[i] = patchMessageCard(it, "sent_at", at.UTC())
		}
	}
	FileMessageCards(ctx, items, func(ctx context.Context, ids []string) map[string]time.Time {
		return done(ctx, ids, false)
	})
	return items
}

// FileMessageCards projects filed_at onto unsent message cards in items whose inbox items are filed.
// It mutates only the returned slice entries and never writes back to storage.
func FileMessageCards(ctx context.Context, items []assistantwire.FeedItem, filedAt func(context.Context, []string) map[string]time.Time) {
	ids := unsentCardRefs(items)
	if len(ids) == 0 {
		return
	}
	filed := filedAt(ctx, ids)
	for i, it := range items {
		if it.Kind != feedMessage || cardSentAt(it) != nil {
			continue
		}
		if at, ok := filed[it.Ref]; ok {
			items[i] = patchMessageCard(it, "filed_at", at.UTC())
		}
	}
}

// CardClosed reports whether a projected message card is already sent or filed and therefore no longer pending.
func CardClosed(it assistantwire.FeedItem) bool {
	var b struct {
		SentAt  *time.Time `json:"sent_at"`
		FiledAt *time.Time `json:"filed_at"`
	}
	_ = json.Unmarshal(it.Body, &b)
	return b.SentAt != nil || b.FiledAt != nil
}

// StaleDraftConflictBody builds the HTTP 409 task_draft_stale payload, including the latest projected item
// as a backward-compatible optional field when available.
func StaleDraftConflictBody(msg string, item assistantwire.FeedItem) map[string]any {
	body := map[string]any{"code": "task_draft_stale", "error": msg}
	if item.ID != "" {
		body["item"] = item
	}
	return body
}

// FilingTracker remembers each inbox item's last committed effective filing timestamp (absent when open)
// so live assistant_feed broadcasts fire only on actual filing or reopen transitions, drop superseded
// updates, and deliver events in storage-commit order.
type FilingTracker struct {
	filed  map[string]time.Time
	verMu  sync.Mutex
	seq    uint64
	ver    map[string]uint64
	emitMu sync.Mutex
}

type filingTransition struct {
	filedAt *time.Time
	ver     uint64
}

// FilingUpdate carries committed filing-state transitions stamped with per-ref versions so
// concurrent broadcasts drop superseded states and deliver updates in storage-commit order.
type FilingUpdate struct {
	tracker     *FilingTracker
	transitions map[string]filingTransition
}

// Empty reports whether u carries no transitions to broadcast.
func (u FilingUpdate) Empty() bool { return len(u.transitions) == 0 }

func (t *FilingTracker) bumpVersion(id string) uint64 {
	t.verMu.Lock()
	defer t.verMu.Unlock()
	t.seq++
	if t.ver == nil {
		t.ver = map[string]uint64{}
	}
	t.ver[id] = t.seq
	return t.seq
}

func (t *FilingTracker) isCurrent(id string, ver uint64) bool {
	t.verMu.Lock()
	defer t.verMu.Unlock()
	cur, ok := t.ver[id]
	return ok && cur == ver
}

// Observe seeds id's baseline filing timestamp if it was not already tracked and is currently filed.
func (t *FilingTracker) Observe(id string, filedAt *time.Time) {
	if id == "" || filedAt == nil {
		return
	}
	if t.filed == nil {
		t.filed = map[string]time.Time{}
	}
	if _, ok := t.filed[id]; !ok {
		t.filed[id] = filedAt.UTC()
	}
}

// ObserveItem seeds baseline filing timestamps for id and any live merged members it tracks.
func (t *FilingTracker) ObserveItem(
	id string,
	info func(id string) (doneAt *time.Time, mergedInto string, personaSent bool, members []string, ok bool),
) {
	if id == "" || info == nil {
		return
	}
	lookup := func(cur string) (*time.Time, string, bool) {
		doneAt, mergedInto, _, _, ok := info(cur)
		return doneAt, mergedInto, ok
	}
	t.Observe(id, EffectiveFiledAt(id, lookup))
	_, _, _, members, ok := info(id)
	if !ok {
		return
	}
	for _, memberID := range members {
		t.Observe(memberID, EffectiveFiledAt(memberID, lookup))
	}
}

// ObservePrevJSON decodes done_at from a pre-mutation item JSON snapshot and seeds id's baseline when filed.
func (t *FilingTracker) ObservePrevJSON(id string, prev []byte) {
	if id == "" || len(prev) == 0 {
		return
	}
	var p struct {
		DoneAt *time.Time `json:"done_at"`
	}
	if json.Unmarshal(prev, &p) == nil && p.DoneAt != nil {
		t.Observe(id, p.DoneAt)
	}
}

// Seed sets id's committed filing state unconditionally (used when loading or restoring rows from storage).
func (t *FilingTracker) Seed(id string, filedAt *time.Time) {
	if id == "" {
		return
	}
	if filedAt == nil {
		delete(t.filed, id)
		t.verMu.Lock()
		delete(t.ver, id)
		t.verMu.Unlock()
		return
	}
	if t.filed == nil {
		t.filed = map[string]time.Time{}
	}
	t.filed[id] = filedAt.UTC()
	t.bumpVersion(id)
}

// SeedItem unconditionally sets id's committed effective filing state using info.
func (t *FilingTracker) SeedItem(
	id string,
	info func(id string) (doneAt *time.Time, mergedInto string, personaSent bool, members []string, ok bool),
) {
	if id == "" || info == nil {
		return
	}
	lookup := func(cur string) (*time.Time, string, bool) {
		doneAt, mergedInto, _, _, ok := info(cur)
		return doneAt, mergedInto, ok
	}
	t.Seed(id, EffectiveFiledAt(id, lookup))
}

func (t *FilingTracker) transitionVersion(id string, filedAt *time.Time, skipBroadcast bool) (uint64, bool) {
	if id == "" {
		return 0, false
	}
	prev, wasFiled := t.filed[id]
	if filedAt == nil {
		if !wasFiled {
			return 0, false
		}
		delete(t.filed, id)
		return t.bumpVersion(id), true
	}
	next := filedAt.UTC()
	if wasFiled && prev.Equal(next) {
		return 0, false
	}
	if t.filed == nil {
		t.filed = map[string]time.Time{}
	}
	t.filed[id] = next
	ver := t.bumpVersion(id)
	return ver, !skipBroadcast
}

// Transition updates id's committed filing timestamp and reports whether live message cards for id should broadcast.
// When skipBroadcast is true (a Persona-sent reply whose markCardsSent broadcasts sent_at), the new filing timestamp
// is still recorded so a later reopen is detected and broadcast.
func (t *FilingTracker) Transition(id string, filedAt *time.Time, skipBroadcast bool) bool {
	_, ok := t.transitionVersion(id, filedAt, skipBroadcast)
	return ok
}

// Forget drops id when an inbox item is evicted from memory.
func (t *FilingTracker) Forget(id string) {
	delete(t.filed, id)
	t.verMu.Lock()
	delete(t.ver, id)
	t.verMu.Unlock()
}

// EffectiveFiledAt resolves id's own filing time or, for an unfinished merged member, its survivor's filing time.
func EffectiveFiledAt(id string, lookup func(string) (doneAt *time.Time, mergedInto string, ok bool)) *time.Time {
	visited := map[string]bool{}
	cur := id
	for range maxMergeHops {
		if cur == "" || visited[cur] {
			return nil
		}
		visited[cur] = true
		doneAt, mergedInto, ok := lookup(cur)
		if !ok {
			return nil
		}
		if doneAt != nil {
			return doneAt
		}
		cur = mergedInto
	}
	return nil
}

// CommitBatch records committed filing states for each succeeded row (and its merged members when it is a survivor)
// and returns a versioned FilingUpdate to broadcast (nil time = reopened).
func (t *FilingTracker) CommitBatch(
	saved []string,
	failed map[string]bool,
	info func(id string) (doneAt *time.Time, mergedInto string, personaSent bool, members []string, ok bool),
) FilingUpdate {
	lookup := func(id string) (*time.Time, string, bool) {
		doneAt, mergedInto, _, _, ok := info(id)
		return doneAt, mergedInto, ok
	}
	var transitions map[string]filingTransition
	record := func(id string, at *time.Time, ver uint64) {
		if transitions == nil {
			transitions = map[string]filingTransition{}
		}
		var cp *time.Time
		if at != nil {
			u := at.UTC()
			cp = &u
		}
		transitions[id] = filingTransition{filedAt: cp, ver: ver}
	}
	for _, id := range saved {
		if failed[id] {
			continue
		}
		_, _, personaSent, members, ok := info(id)
		if !ok {
			continue
		}
		filedAt := EffectiveFiledAt(id, lookup)
		if ver, changed := t.transitionVersion(id, filedAt, personaSent); changed {
			record(id, filedAt, ver)
		}
		for _, memberID := range members {
			if failed[memberID] {
				continue
			}
			mDone, mMerged, _, _, mOK := info(memberID)
			if mOK && mMerged == id && mDone == nil {
				if ver, changed := t.transitionVersion(memberID, filedAt, false); changed {
					record(memberID, filedAt, ver)
				}
			}
		}
	}
	if len(transitions) == 0 {
		return FilingUpdate{}
	}
	return FilingUpdate{tracker: t, transitions: transitions}
}

const maxMergeHops = 16

// ResolveCardDoneAt resolves each inbox item's completion timestamp from live memory and stored history.
// When sentOnly is false, an unfinished merged member inherits its survivor's filing timestamp once the survivor
// is filed; while the survivor remains open, the member stays unfiled.
func ResolveCardDoneAt(
	ids []string,
	sentOnly bool,
	lookupLive func(id string) (doneAt, sentAt *time.Time, mergedInto string, ok bool),
	fetchStored func([]string) ([][]byte, error),
	decode func([]byte) (id string, doneAt, sentAt *time.Time, ok bool),
) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var missing []string
	missingSurvivors := map[string][]string{}
	recordDirect := func(id string, doneAt, sentAt *time.Time) bool {
		if sentOnly {
			if sentAt != nil {
				out[id] = *sentAt
				return true
			}
			return false
		}
		if doneAt != nil {
			out[id] = *doneAt
			return true
		}
		return false
	}
	for _, id := range ids {
		doneAt, sentAt, mergedInto, ok := lookupLive(id)
		if !ok {
			if !slices.Contains(missing, id) {
				missing = append(missing, id)
			}
			continue
		}
		if recordDirect(id, doneAt, sentAt) || sentOnly {
			continue
		}
		curMerged := mergedInto
		visited := map[string]bool{id: true}
		for range maxMergeHops {
			if curMerged == "" || visited[curMerged] {
				break
			}
			visited[curMerged] = true
			svDone, _, svMerged, found := lookupLive(curMerged)
			if !found {
				missingSurvivors[curMerged] = append(missingSurvivors[curMerged], id)
				break
			}
			if svDone != nil {
				out[id] = *svDone
				break
			}
			curMerged = svMerged
		}
	}
	fetchIDs := slices.Clone(missing)
	for svID := range missingSurvivors {
		if !slices.Contains(fetchIDs, svID) {
			fetchIDs = append(fetchIDs, svID)
		}
	}
	if len(fetchIDs) == 0 || fetchStored == nil {
		return out, nil
	}
	rows, err := fetchStored(fetchIDs)
	if err != nil {
		return out, err
	}
	missingSet := make(map[string]bool, len(missing))
	for _, id := range missing {
		missingSet[id] = true
	}
	for _, raw := range rows {
		id, doneAt, sentAt, ok := decode(raw)
		if !ok {
			continue
		}
		if liveDone, liveSent, _, found := lookupLive(id); found {
			doneAt, sentAt = liveDone, liveSent
		}
		if missingSet[id] {
			recordDirect(id, doneAt, sentAt)
		}
		if !sentOnly && doneAt != nil {
			for _, memberID := range missingSurvivors[id] {
				out[memberID] = *doneAt
			}
		}
	}
	return out, nil
}

// BroadcastFiledMessageCards projects and broadcasts unsent message draft cards for inbox items whose
// effective filing state transitioned (non-nil time = filed_at set; nil time = reopened/cleared).
// Superseded transitions are discarded before querying storage and before broadcasting, and broadcast
// delivery is serialized per tracker outside storage locks so events arrive in storage-commit order.
// Stored feed rows are never mutated.
func BroadcastFiledMessageCards(
	ctx context.Context,
	store any,
	updates FilingUpdate,
	memoryCards func(refs []string) []assistantwire.FeedItem,
	broadcast func(context.Context, string, assistantwire.FeedItem),
) error {
	if len(updates.transitions) == 0 || broadcast == nil {
		return nil
	}
	tracker := updates.tracker
	refs := make([]string, 0, len(updates.transitions))
	for ref, tr := range updates.transitions {
		if tracker == nil || tracker.isCurrent(ref, tr.ver) {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	slices.Sort(refs)
	var cards []assistantwire.FeedItem
	if store != nil {
		st, ok := store.(interface {
			UnsentFeedByRefs(context.Context, string, []string) ([]db.FeedRow, error)
		})
		if !ok {
			return nil
		}
		rows, err := st.UnsentFeedByRefs(ctx, feedMessage, refs)
		if err != nil {
			return err
		}
		cards = make([]assistantwire.FeedItem, 0, len(rows))
		for _, row := range rows {
			cards = append(cards, feedwindow.FeedItemOfRow(row))
		}
	} else if memoryCards != nil {
		cards = memoryCards(refs)
		feedwindow.SortItems(cards)
	}
	if len(cards) == 0 {
		return nil
	}
	if tracker != nil {
		tracker.emitMu.Lock()
		defer tracker.emitMu.Unlock()
	}
	for _, it := range cards {
		if it.Kind != feedMessage || cardSentAt(it) != nil {
			continue
		}
		tr, ok := updates.transitions[it.Ref]
		if !ok {
			continue
		}
		if tracker != nil && !tracker.isCurrent(it.Ref, tr.ver) {
			continue
		}
		if tr.filedAt != nil {
			it = patchMessageCard(it, "filed_at", tr.filedAt.UTC())
		} else {
			it = deleteMessageCardKey(it, "filed_at")
		}
		broadcast(ctx, it.Conversation, it)
	}
	return nil
}

// MarkMemoryMessageCardsSent merges patch into every unsent in-memory message card about ref created at or before at
// and returns the updated cards. Caller holds the feed map lock.
func MarkMemoryMessageCardsSent(feeds map[string][]assistantwire.FeedItem, ref string, at time.Time, patch json.RawMessage) []assistantwire.FeedItem {
	var p map[string]json.RawMessage
	_ = json.Unmarshal(patch, &p)
	var out []assistantwire.FeedItem
	for c, list := range feeds {
		for i, it := range list {
			if it.Kind != feedMessage || it.Ref != ref || it.At.After(at) || cardSentAt(it) != nil {
				continue
			}
			var body map[string]json.RawMessage
			_ = json.Unmarshal(it.Body, &body)
			if body == nil {
				body = map[string]json.RawMessage{}
			}
			for k, v := range p {
				body[k] = v
			}
			it.Body, _ = json.Marshal(body)
			feeds[c][i] = it
			out = append(out, it)
		}
	}
	return out
}

// UnsentMemoryMessageCards collects all unsent message cards about refs from an in-memory feed map.
// Caller holds the feed map lock.
func UnsentMemoryMessageCards(feeds map[string][]assistantwire.FeedItem, refs []string) []assistantwire.FeedItem {
	var out []assistantwire.FeedItem
	for _, list := range feeds {
		for _, it := range list {
			if it.Kind == feedMessage && slices.Contains(refs, it.Ref) && cardSentAt(it) == nil {
				out = append(out, it)
			}
		}
	}
	return out
}

// SettleMessageCards restores missing sent_at timestamps on message cards from recorded inbox sends.
func SettleMessageCards(
	ctx context.Context,
	items []assistantwire.FeedItem,
	sentAt func(context.Context, []string) map[string]time.Time,
	markSent func(ctx context.Context, ref string, at time.Time) []assistantwire.FeedItem,
) {
	ids := unsentCardRefs(items)
	if len(ids) == 0 {
		return
	}
	sent := sentAt(ctx, ids)
	for _, it := range items {
		if it.Kind != feedMessage || cardSentAt(it) != nil {
			continue
		}
		at, ok := sent[it.Ref]
		if !ok || at.Before(it.At) {
			continue
		}
		for _, m := range markSent(ctx, it.Ref, at) {
			for j := range items {
				if items[j].ID == m.ID {
					items[j] = m
				}
			}
		}
	}
}

// unsentCardRefs is the distinct inbox items whose cards on items do not say a reply went out.
func unsentCardRefs(items []assistantwire.FeedItem) []string {
	var ids []string
	for _, it := range items {
		if it.Kind == feedMessage && cardSentAt(it) == nil && !slices.Contains(ids, it.Ref) {
			ids = append(ids, it.Ref)
		}
	}
	return ids
}

// patchMessageCard adds key at to the card's JSON body, leaving every other field as it was.
func patchMessageCard(it assistantwire.FeedItem, key string, at time.Time) assistantwire.FeedItem {
	var body map[string]json.RawMessage
	_ = json.Unmarshal(it.Body, &body)
	if body == nil {
		body = map[string]json.RawMessage{}
	}
	raw, _ := json.Marshal(at)
	body[key] = raw
	it.Body, _ = json.Marshal(body)
	return it
}

// deleteMessageCardKey removes key from a copy of the card's JSON body when present.
func deleteMessageCardKey(it assistantwire.FeedItem, key string) assistantwire.FeedItem {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(it.Body, &body); err != nil || body == nil {
		return it
	}
	if _, ok := body[key]; !ok {
		return it
	}
	delete(body, key)
	it.Body, _ = json.Marshal(body)
	return it
}
