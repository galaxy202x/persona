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

// unsentMessageFeedStore is the optional DB query reading unsent message cards by inbox ref via assistant_feed_unsent.
type unsentMessageFeedStore interface {
	UnsentMessageFeedByRefs(context.Context, []string) ([]db.FeedRow, error)
}

// MessageCardSyncer serializes live filing/reopening broadcasts of unsent message cards per inbox ref.
// The zero value is ready to use.
type MessageCardSyncer struct {
	mu    sync.Mutex
	lanes map[string]*cardSyncLane
}

type cardSyncLane struct {
	active  bool
	again   bool
	waiters int
	execMu  sync.Mutex
}

// WithRef runs fn under ref's serialization lane so card writes and broadcasts for ref cannot interleave with
// live filing/reopening projections from SyncRefs.
func (m *MessageCardSyncer) WithRef(ref string, fn func()) {
	if fn == nil {
		return
	}
	if ref == "" {
		fn()
		return
	}
	lane := m.enterExec(ref)
	defer m.leaveExec(ref, lane)
	fn()
}

func (m *MessageCardSyncer) enterExec(ref string) *cardSyncLane {
	m.mu.Lock()
	if m.lanes == nil {
		m.lanes = map[string]*cardSyncLane{}
	}
	lane := m.lanes[ref]
	if lane == nil {
		lane = &cardSyncLane{}
		m.lanes[ref] = lane
	}
	lane.waiters++
	m.mu.Unlock()
	lane.execMu.Lock()
	return lane
}

func (m *MessageCardSyncer) leaveExec(ref string, lane *cardSyncLane) {
	lane.execMu.Unlock()
	m.mu.Lock()
	lane.waiters--
	if lane.waiters == 0 && !lane.active && m.lanes[ref] == lane {
		delete(m.lanes, ref)
	}
	m.mu.Unlock()
}

// SyncInboxRows broadcasts live filing/reopening projections for saved inbox rows that have unsent message cards.
func (m *MessageCardSyncer) SyncInboxRows(
	ctx context.Context,
	rows []db.InboxRow,
	failed map[string]bool,
	st any,
	kept func([]string) []assistantwire.FeedItem,
	done CardDoneAt,
	broadcast func(context.Context, string, assistantwire.FeedItem),
) {
	refs := make([]string, 0, len(rows))
	for _, r := range rows {
		if !failed[r.ID] && !slices.Contains(refs, r.ID) {
			refs = append(refs, r.ID)
		}
	}
	m.SyncRefs(ctx, refs, st, kept, done, broadcast)
}

// SyncRefs broadcasts live filing/reopening projections for unsent message cards belonging to refs.
// Each ref runs single-flight on live state with a detached context so rapid archive/reopen transitions never arrive
// out of order, and cards with a recorded send are skipped so markCardsSent remains the only broadcaster of sent text.
func (m *MessageCardSyncer) SyncRefs(
	ctx context.Context,
	refs []string,
	st any,
	kept func([]string) []assistantwire.FeedItem,
	done CardDoneAt,
	broadcast func(context.Context, string, assistantwire.FeedItem),
) {
	if len(refs) == 0 || done == nil || broadcast == nil {
		return
	}
	bgCtx := context.WithoutCancel(ctx)
	read := func(ids []string) ([]assistantwire.FeedItem, bool) {
		if st != nil {
			us, ok := st.(unsentMessageFeedStore)
			if !ok {
				return nil, false
			}
			rows, err := us.UnsentMessageFeedByRefs(bgCtx, ids)
			if err != nil {
				return nil, false
			}
			out := make([]assistantwire.FeedItem, 0, len(rows))
			for _, r := range rows {
				out = append(out, feedwindow.FeedItemOfRow(r))
			}
			return out, true
		}
		if kept == nil {
			return nil, false
		}
		return kept(ids), true
	}
	probe, ok := read(refs)
	if !ok {
		return
	}
	for _, ref := range unsentCardRefs(probe) {
		m.syncOne(bgCtx, ref, read, done, broadcast)
	}
}

func (m *MessageCardSyncer) syncOne(
	ctx context.Context,
	ref string,
	read func([]string) ([]assistantwire.FeedItem, bool),
	done CardDoneAt,
	broadcast func(context.Context, string, assistantwire.FeedItem),
) {
	m.mu.Lock()
	if m.lanes == nil {
		m.lanes = map[string]*cardSyncLane{}
	}
	lane := m.lanes[ref]
	if lane == nil {
		lane = &cardSyncLane{}
		m.lanes[ref] = lane
	}
	if lane.active {
		lane.again = true
		m.mu.Unlock()
		return
	}
	lane.active = true
	m.mu.Unlock()

	released := false
	defer func() {
		if released {
			return
		}
		m.mu.Lock()
		lane.active = false
		lane.again = false
		if lane.waiters == 0 && m.lanes[ref] == lane {
			delete(m.lanes, ref)
		}
		m.mu.Unlock()
	}()

	for {
		lane.execMu.Lock()
		func() {
			defer lane.execMu.Unlock()
			cards, ok := read([]string{ref})
			if !ok || len(cards) == 0 {
				return
			}
			ids := unsentCardRefs(cards)
			if len(ids) == 0 {
				return
			}
			sent := done(ctx, ids, true)
			filed := done(ctx, ids, false)
			for _, it := range cards {
				if it.Kind != feedMessage || cardSentAt(it) != nil {
					continue
				}
				if at, ok := sent[it.Ref]; ok && !at.Before(it.At) {
					continue
				}
				if at, ok := filed[it.Ref]; ok {
					it = patchMessageCard(it, "filed_at", at.UTC())
				}
				broadcast(ctx, it.Conversation, it)
			}
		}()
		m.mu.Lock()
		if !lane.again {
			lane.active = false
			released = true
			if lane.waiters == 0 && m.lanes[ref] == lane {
				delete(m.lanes, ref)
			}
			m.mu.Unlock()
			return
		}
		lane.again = false
		m.mu.Unlock()
	}
}

// WaitersForTest reports the number of goroutines currently inside or queued on WithRef for ref.
func (m *MessageCardSyncer) WaitersForTest(ref string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lane := m.lanes[ref]; lane != nil {
		return lane.waiters
	}
	return 0
}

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
	ids = unsentCardRefs(items)
	if len(ids) == 0 {
		return items
	}
	filed := done(ctx, ids, false)
	for i, it := range items {
		if it.Kind != feedMessage || cardSentAt(it) != nil {
			continue
		}
		if at, ok := filed[it.Ref]; ok {
			items[i] = patchMessageCard(it, "filed_at", at.UTC())
		}
	}
	return items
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
