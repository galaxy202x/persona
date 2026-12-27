package assistant

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// inboxBook is the inbox's state.
type inboxBook struct {
	timings               inboxreconcile.Sessions
	lang                  func() i18n.Lang // the user's language, for the reasons it writes on items (nil: the default)
	larkAccount           int              // lark.account (InboxConfig.LarkAccount); zero is primary account 1
	mu                    sync.Mutex
	items                 map[string]*InboxItem
	once                  sync.Once
	loadMu                sync.Mutex              // one load at a time
	loaded                atomic.Bool             // what the database keeps was read: until then nothing is taken or written
	running               sync.Mutex              // one collection applied at a time
	saving                sync.Mutex              // snapshots and writes in the same order
	needsYouMu            sync.Mutex              // guards needsYou
	needsYou              inboxTeller             // the "Needs you" count's teller (tellInboxNeedsYou)
	scopes                inboxScopeCache         // the extensions' scopes and what each covers, as last read (inbox_scope.go)
	mark                  map[string]uint64       // bumped on each user parent/done mutation of an id, under mu: a rollback's identity check
	filing                map[string]*inboxFiling // pending filing ownership, independent of an unrelated parent change
	cardFiling            feed.FilingTracker      // last committed effective filing time per item, under mu
	epoch                 string                  // the hub's run and its last round applied (InboxRound.Epoch, Seq), under running
	seq                   uint64
	triaging              sync.Mutex          // one triage pass at a time (inbox_triage.go)
	titling               sync.WaitGroup      // merged rows' titles being written (inbox_merge_title.go; tests wait for it)
	handing               sync.Mutex          // one judge / agent pass at a time (inbox_agent.go)
	handAgain             atomic.Bool         // a pass is asked for: the goroutine holding handing runs it (handInbox)
	passHook, trHook      func()              // tests: pass start; translation pause before commit
	waitHook              func()              // tests: replaces the poll sleep while suggestFrom waits for startup
	workbenchDraftHook    func()              // tests: runs after Workbench generation and before its card item is reloaded
	onDemandDraftSaveHook func()              // tests: runs after an on-demand draft save attempt, before its failure tombstone
	translating           sync.Mutex          // one translation pass at a time (inbox_collect.go)
	replies               sync.Map            // item id -> *inboxReply: replies to one item, one at a time (inbox_triage.go)
	handingOff            sync.Map            // item id -> *sync.Mutex: hand-offs of one item, one at a time (inbox_handoff.go)
	botHandoff            sync.Mutex          // one pass forwarding explicit owner bot mentions to the main conversation
	telling               sync.Map            // item id -> *sync.Mutex: deliveries to one item's conversation, one at a time (deliverNotes)
	watchWakes            sync.Map            // session id -> externalWatchWakeMark: active same-chat or dedicated external watch wake (inbox_external_watch.go)
	snapshots             inboxview.Snapshots // the lists answered with a cursor, for GET /api/v1/inbox?since (inbox_delta.go)
	mutes                 []InboxMute
	mutesMu               sync.Mutex // one read-change-save of the kept mutes at a time
	policies              []InboxPolicy
	policiesMu            sync.Mutex // one read-change-save of the kept policies at a time (inbox_policies.go)
	extRuleVis            inboxcontext.RuleVisSnapshot
	folderCfg             InboxFolderConfig
	folderCfgMu           sync.Mutex // one read-change-save of the folder settings at a time (inbox_folders.go)
	foldering             sync.Mutex // one folder pass at a time
	cardSends             cardLocks  // a message card's id → the lock its "Send" holds (sendFromCard)
	// translation is the translation component (internal/assistant/inboxtranslate), with the translations made and the
	// replies being translated: inboxtranslate() reads it and makes it at its first use (inbox_hub.go).
	translation atomic.Pointer[inboxtranslate.Component]

	// What the rounds and the hub's settings said of the sources (under srcMu, which is taken after mu when both
	// are): the plugins' connectors (their new items are triaged before they enter; InboxConfig.Extensions names them
	// from the start), the built-in ones a round read, how they describe their kinds, every connector's name.
	srcMu      sync.RWMutex
	extensions map[string]bool
	builtin    map[string]bool
	kinds      map[string]string // "<connector>/<kind>" → words
	names      map[string]string
	vias       map[string]inboxVia // a subscription's, by its id (#6222)

	// admitting is one triage of a round's new plugin items at a time (admitInbox): a round meanwhile does not start
	// them again.
	admitting sync.Mutex
	batch     *inboxBatch          // while a collection runs: the items it starts, which enter once triaged
	held      map[string]inboxHeld // by source: the new items its last collection held back (inbox_admit.go)
	// readErrs: the sources the last round could not read, by id, as a short code (assistantwire.ReadFailed…): the
	// apps say which one is behind (InboxTriage.Sources). mailReadErrs: the same of the mail accounts the last mail
	// round could not read, by account id, after the transient-failure grace rounds. Memory only.
	readErrs         map[string]string
	mailReadErrs     map[string]assistantwire.InboxMailFailed
	mailReadFailures map[string]int // consecutive failed mail rounds, capped at mailNoticeFailures
	grouping         inboxGrouping  // the batches being related to events (inbox_group.go)
	// mailAsked: when the mail of an open mail item off its account's page was last looked up (inbox_mail_off_page.go),
	// by item id, under mu: the lookups take the longest unasked first. Memory only.
	mailAsked map[string]time.Time
	// retriaged: the stale "Needs you" items sorted again this run (retriageStale), tried once each. settling: one
	// handled-elsewhere pass at a time; settleAsked: when each item was last looked at by one (inbox_settle.go). Memory
	// only, under mu.
	retriaged     map[string]bool
	settling      sync.Mutex
	settleAsked   map[string]time.Time
	settleSeen    map[string]string // the newest later position the settle model said "open" to, by item
	settleNoGroup map[string]bool   // connector ids known to lack group.tool / messages_around support
	settleGrouped map[string]bool   // connector ids last seen with Group capability enabled
	settlePass    time.Time         // when the last handled-elsewhere pass started
	// pace: when the triage model may be asked again (triagepace): cooldowns, the rule-tiered retries, failed asks.
	pace triagepace.Book
	// mailBaselines: by mail folder key, the baseline, UIDVALIDITY and generation (inbox_mail.go mailBaseline),
	// stored (inboxMailBaselinesKey) when dirty. Under mu.
	mailBaselines      map[string]uint32
	mailBaselinesDirty bool

	cfgMu    sync.Mutex
	cfg      assistantwire.InboxConfig // the hub's (InboxConfigMethod), as last read
	cfgAt    time.Time
	cfgEpoch uint64 // Only a settings notification fences an outstanding fresh read.

	purgedAt time.Time // the last purge of the done items past inboxKeepHistory (purgeInboxHistory), under mu

	listMemo      inboxListMemo                 // each listed item's JSON for GET /api/v1/inbox, under mu (inbox_list_memo.go)
	mainHandoff   taskapp.MainHandoffTitleState // main targets & locale for healing handoff card titles, under mu
	taskLinkCache taskapp.InboxTaskLinkCache    // parsed item references for task routing, under mu

	// Scoped routing receives source arrivals under mu and wakes the outbox worker after persistence.
	externalCapture bool
	externalTriage  externalInboxTriager
	externalWake    chan struct{}

	// Deterministic PR/Issue to-do auto-forwarding state (inbox_forward.go).
	forwarding         sync.Mutex
	forwardAgain       atomic.Bool
	forwardStoreMu     sync.Mutex // serializes ledger DB load and save (lock order: forwardStoreMu -> forwardMu)
	forwardMu          sync.Mutex
	forwardLoaded      bool
	forwardGen         uint64
	forwardLedger      map[string]inboxTodoForwardRecord
	forwardPending     map[string]inboxTodoForwardRecord
	forwardInFlight    map[string]bool
	taskTerm           taskapp.TerminalQueue
	autoStarting       map[string]bool                  // due auto-start Agent launches in flight by item id, under mu
	debounceWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when chat debounce elapses
	autoStartWake      inboxautoagent.WakeAlarm         // single coalesced timer waking checkInboxAutoAgents for sub-minute delays
	deliveryWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when deliveryAfter backoff elapses
	activeChats        inboxautoagent.ActiveChatTracker // recent owner direct replies per chat for active-chat cooldown
	closing            inboxreconcile.Closures[*InboxItem]
	hardBrakes         inboxautoagent.HardBrakeQueue // post-commit interrupt / auto-agent stop queue & approval suppression
	sessionReuses      inboxautoagent.ChatSessionReuseTracker
	draftAgentStarting inboxcontext.DraftAgentTracker
}

// inboxVia is what the last round said a subscription reads (the connector's id and the source's name), for the AI
// twin, and the knowledge-base chat of each of its rows' threads while its knowledge base is on (#6222). Memory only:
// every round says it again before any item of it is handled.
type inboxVia struct {
	connector, source string
	chats             map[string]string
}

func (b *inboxBook) init() {
	b.once.Do(func() {
		b.items = map[string]*InboxItem{}
		b.externalWake = make(chan struct{}, 1)
		b.extensions, b.builtin, b.kinds, b.names = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]string{}
		b.vias = map[string]inboxVia{}
		b.retriaged, b.settleAsked, b.settleSeen = map[string]bool{}, map[string]time.Time{}, map[string]string{}
		b.settleNoGroup, b.settleGrouped = map[string]bool{}, map[string]bool{}
		b.autoStarting = map[string]bool{}
	})
}

// fromExtension says whether a connector (an item's source) is a plugin's, as the rounds said: its new items are
// triaged before they enter (inbox_admit.go).
func (b *inboxBook) fromExtension(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.extensions[source]
}

// builtinSource says whether a connector is one of the hub's own, as a round said. A connector's item from a source
// neither a round nor the settings named (the manager just started) has no fallback tier: never noise by default.
func (b *inboxBook) builtinSource(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.builtin[source] && !b.extensions[source]
}

// knowExtensions takes the plugins' connectors the hub's settings name (InboxConfig.Extensions).
func (b *inboxBook) knowExtensions(ids []string) {
	b.srcMu.Lock()
	defer b.srcMu.Unlock()
	for _, id := range ids {
		b.extensions[id] = true
	}
}

// kindWords is how a plugin's connector describes one of its kinds of things ("" when it does not).
func (b *inboxBook) kindWords(source, kind string) string {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.kinds[source+"/"+kind]
}

// userLang is the user's language for what b writes for people.
func (b *inboxBook) userLang() i18n.Lang {
	if b.lang == nil {
		return i18n.Default
	}
	return b.lang()
}

// byRules is an item's reason when its rules, not the model, filed it.
func (b *inboxBook) byRules() string { return i18n.T(b.userLang(), "assistant-inbox.by_rules") }

// mutedReason is an item's reason when mute name closed it.
func (b *inboxBook) mutedReason(name string) string {
	return i18n.T(b.userLang(), "assistant-inbox.muted", i18n.Args{"name": name})
}

// sourceName is an inbox source for people: Lark (Feishu), mail, a connector's name as the hub last said it.
func (b *inboxBook) sourceName(source string) string {
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	return inboxcontext.CleanSourceName(b.userLang(), source, name)
}

// publishItem is the sole entry that installs or replaces an item in b.items under b.mu.
// Mutations invalidate both the row bytes and the ordered list memo.
func (b *inboxBook) publishItem(id string, it *InboxItem) {
	if prev := b.items[id]; prev != nil && prev != it {
		b.closing.Finish(prev, false, nil)
	}
	b.items[id] = it
	b.listMemo.forget(id)
}

// unpublishItem removes a newly staged item whose initial persistence failed, under b.mu.
func (b *inboxBook) unpublishItem(id string) {
	delete(b.items, id)
	b.listMemo.forget(id)
}

// drop forgets an item, under b.mu, with its reply and delivery locks: they would otherwise stay for the life of the
// hub. A delivery holding or waiting for the lock finds the item gone and stops (deliverNotes).
func (b *inboxBook) drop(id string) {
	b.closing.Finish(b.items[id], false, nil)
	b.unpublishItem(id)
	delete(b.filing, id)
	delete(b.autoStarting, id)
	b.draftAgentStarting.Drop(id)
	b.replies.Delete(id)
	b.telling.Delete(id)
	b.handingOff.Delete(id)
	b.pace.Forget(id)
	b.cardFiling.Forget(id)
}

func (b *inboxBook) cardFilingInfoLocked(saved map[string]*InboxItem, failed map[string]bool) func(string) (*time.Time, string, bool, []string, bool) {
	return func(id string) (*time.Time, string, bool, []string, bool) {
		it := saved[id]
		if it == nil || failed[id] {
			if it = b.items[id]; it != nil {
				it, _ = b.filingSnapshot(it, nil)
			}
		}
		if it == nil {
			return nil, "", false, nil, false
		}
		sent := it.DoneAt != nil && it.DoneBy == "replied" && it.hasChainEventAt(ChainSent, *it.DoneAt)
		members := make([]string, len(it.MergedFrom))
		for i, ref := range it.MergedFrom {
			members[i] = ref.ID
		}
		return it.DoneAt, it.MergedInto, sent, members, true
	}
}

func (b *inboxBook) observeCardFiling(it *InboxItem) {
	b.cardFiling.ObserveItem(it.ID, b.cardFilingInfoLocked(nil, nil))
}

func (b *inboxBook) seedCardFiling(it *InboxItem) {
	b.cardFiling.SeedItem(it.ID, b.cardFilingInfoLocked(nil, nil))
}

func (b *inboxBook) commitCardFilingLocked(ids []string, saved map[string]*InboxItem, failed map[string]bool) feed.FilingUpdate {
	return b.cardFiling.CommitBatch(ids, failed, b.cardFilingInfoLocked(saved, failed))
}

// touched stamps a new per-id mutation generation under b.mu: a rollback checks its stamp to tell its own write
// apart from a concurrent same-valued one (two reopens, two unlinks), which value equality cannot. The item changed,
// so GET /api/v1/inbox encodes it again (inbox_list_memo.go).
func (b *inboxBook) touched(id string) uint64 {
	b.listMemo.forget(id)
	if b.mark == nil {
		b.mark = map[string]uint64{}
	}
	b.mark[id]++
	return b.mark[id]
}

// isCurrent reports whether it is still the live item pointer stored under its id, under b.mu.
func (b *inboxBook) isCurrent(it *InboxItem) bool { return it != nil && b.items[it.ID] == it }

// markOf returns the current mutation generation of id, under b.mu.
func (b *inboxBook) markOf(id string) uint64 { return b.mark[id] }

// sameMark reports whether it is still live and no mutation generation superseded gen, under b.mu.
func (b *inboxBook) sameMark(it *InboxItem, gen uint64) bool {
	return b.isCurrent(it) && b.mark[it.ID] == gen
}

// touchIfCurrent stamps a new generation when it is still live, under b.mu.
func (b *inboxBook) touchIfCurrent(it *InboxItem) (uint64, bool) {
	if !b.isCurrent(it) {
		return 0, false
	}
	return b.touched(it.ID), true
}

// holdsState reports whether it still matches the exact pointer, generation and serialized state left by a write.
func (b *inboxBook) holdsState(it *InboxItem, gen uint64, applied []byte) bool {
	return b.sameMark(it, gen) && bytes.Equal(itemState(it), applied)
}

// mutateItem applies mutate to item id under b.mu and settles an inboxWrite for conditional rollback on store failure.
func (b *inboxBook) mutateItem(id string, mutate func(*InboxItem) error) (*inboxWrite, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, errNoInboxItem
	}
	w := beginWrite(it)
	if err := mutate(it); err != nil {
		b.restore(w)
		return nil, err
	}
	b.settle(w)
	return w, nil
}

// inboxParentWrite tracks one optimistic parent update for generation-guarded rollback on persistence failure.
type inboxParentWrite struct {
	it         *InboxItem
	prev, next *InboxParent
	gen        uint64
}

// stageParent validates and applies a user parent update under b.mu, returning a rollback handle and cloned snapshot.
func (b *inboxBook) stageParent(id string, p *InboxParent) (*inboxParentWrite, InboxItem, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, InboxItem{}, http.StatusNotFound, errNoInboxItem
	}
	if p != nil {
		if err := checkParentRef(p.Kind, p.ID); err != nil {
			return nil, InboxItem{}, http.StatusBadRequest, err
		}
		if p.Kind == ParentInbox {
			if _, ok := b.items[p.ID]; !ok {
				return nil, InboxItem{}, http.StatusNotFound, errNoInboxItem
			}
			if err := b.parentFits(id, p.ID); err != nil {
				return nil, InboxItem{}, http.StatusConflict, err
			}
		}
		p = &InboxParent{Kind: p.Kind, ID: p.ID, By: ParentByUser}
	}
	prev := it.Parent
	it.Parent = p
	gen := b.touched(id)
	return &inboxParentWrite{it: it, prev: prev, next: p, gen: gen}, it.listed(), http.StatusOK, nil
}

// rollbackParentLocked restores the previous parent on write failure only if no concurrent move landed, under b.mu.
func (b *inboxBook) rollbackParentLocked(w *inboxParentWrite) {
	if b.sameMark(w.it, w.gen) && w.it.Parent == w.next {
		w.it.Parent = w.prev
	}
}

// stageDone applies a single-item done/dismiss/reopen filing transition under b.mu.
func (b *inboxBook) stageDone(id string, done, dismiss bool, now time.Time) (*inboxFiling, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok {
		return nil, errNoInboxItem
	}
	w := b.beginFiling(it, now, doneByOf(dismiss))
	if done {
		if it.open() {
			b.file(it, w.now, w.why)
			w.close = true
		} else if w.previousWrite != nil && w.previousWrite.close {
			// Another filing is uncommitted: take over its closure with our own chain entry.
			b.file(it, w.now, w.why)
			w.close = true
		} else {
			it.done(w.now, w.why)
		}
	} else {
		it.DoneAt, it.DoneBy = nil, ""
	}
	b.settleFiling(w)
	return w, nil
}

// stageMergeLocked snapshots, merges and stamps all items participating in a merge under b.mu.
func (b *inboxBook) stageMergeLocked(items []*InboxItem, now time.Time) (sv *InboxItem, took, changed []*InboxItem, before map[string]InboxItem, applied map[string][]byte, gens map[string]uint64) {
	before = map[string]InboxItem{}
	for _, it := range items {
		before[it.ID] = *it
		it.MergedFrom = slices.Clone(it.MergedFrom)
		it.Chain = slices.Clone(it.Chain)
		for _, ref := range it.MergedFrom {
			if m := b.items[ref.ID]; m != nil {
				before[m.ID] = *m
			}
		}
	}
	sv, took = b.merge(items, now)
	changed = append([]*InboxItem{sv}, took...)
	applied, gens = make(map[string][]byte, len(changed)), make(map[string]uint64, len(changed))
	for _, it := range changed {
		applied[it.ID] = itemState(it)
		gens[it.ID] = b.touched(it.ID)
	}
	return sv, took, changed, before, applied, gens
}

// rollbackMergeLocked conditionally restores each merged item whose state and generation still match the failed merge.
func (b *inboxBook) rollbackMergeLocked(changed []*InboxItem, before map[string]InboxItem, applied map[string][]byte, gens map[string]uint64) {
	for _, it := range changed {
		if b.holdsState(it, gens[it.ID], applied[it.ID]) {
			*it = before[it.ID]
			b.touched(it.ID)
		}
	}
	b.forgetListed(changed)
}

// ---- helpers ----

// threadIndex is the items (and the running round's) by thread, for a collection that looks up one thread per
// thing: openFor on each scanned the whole inbox, a week of chats for each of Feishu's few hundred unread ones.
// key is the item's thread among the ones looked up, false for an item of another source; in, when set, says whether
// key(it) is thread, ok, without making the key (openFor asks it of each item filed under a thread). Under b.mu.
type threadIndex struct {
	key func(*InboxItem) (string, bool)
	in  func(it *InboxItem, thread string) bool
	by  map[string][]*InboxItem
}

func (b *inboxBook) threads(key func(*InboxItem) (string, bool)) *threadIndex {
	x := &threadIndex{key: key, by: map[string][]*InboxItem{}}
	b.each(x.file)
	return x
}

// file files an item threads meets: each comes once, so it is not looked for first, as note does.
func (x *threadIndex) file(it *InboxItem) {
	if k, ok := x.key(it); ok {
		x.by[k] = append(x.by[k], it)
	}
}

// note files it under its thread: an item added, or one whose thread may have changed. An entry under a thread it
// has left is skipped by the lookups.
func (x *threadIndex) note(it *InboxItem) {
	if k, ok := x.key(it); ok && !slices.Contains(x.by[k], it) {
		x.by[k] = append(x.by[k], it)
	}
}

// openFor finds the open item of a thread (one this round started too); done is the newest done one. A thread can
// have two open items (an older one moved back after a newer one started): the newest gathers what comes next, the
// same one every collection, so the older one does not become a copy of it (#3796).
func (x *threadIndex) openFor(thread string) (open, done *InboxItem) {
	for _, it := range x.by[thread] {
		if !x.under(it, thread) {
			continue
		}
		if it.DoneAt == nil { // a member of a merged row is collected into as any open row (inbox_merge.go)
			if open == nil || newerItem(it, open) {
				open = it
			}
		} else if done == nil || it.UpdatedAt.After(done.UpdatedAt) {
			done = it
		}
	}
	return open, done
}

// under says whether it is still filed under thread: its thread may have changed since it was.
func (x *threadIndex) under(it *InboxItem, thread string) bool {
	if x.in != nil {
		return x.in(it, thread)
	}
	k, ok := x.key(it)
	return ok && k == thread
}

// newerItem: a holds a later move than b (by its time, then its id, so a tie picks the same one every time).
func newerItem(a, b *InboxItem) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ID > b.ID
}

// each calls f for every item, and every item the running round started, under b.mu.
func (b *inboxBook) each(f func(*InboxItem)) {
	for _, it := range b.items {
		f(it)
	}
	if b.batch != nil {
		for _, it := range b.batch.items {
			f(it)
		}
	}
}

// has says whether an item (or one the running round started) has id, under b.mu.
func (b *inboxBook) has(id string) bool {
	_, ok := b.items[id]
	return ok || b.batch != nil && b.batch.items[id] != nil
}

// Hold new candidates until the route is known. Only plugin items need model
// admission. An urgent signal must be visible even during a slow route lookup.
func (b *inboxBook) add(from string, it *InboxItem) {
	if b.batch != nil && !it.Urgent {
		if b.batch.only == nil && b.fromExtension(from) {
			b.batch.from[it.ID] = from
		} else if !it.externalChecking {
			b.publishItem(it.ID, it)
			return
		}
		b.batch.stage(it)
		return
	}
	b.publishItem(it.ID, it)
}

// readSource notes that the running round read a source: its held-back count is recomputed after the round.
func (b *inboxBook) readSource(id, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.batch != nil {
		b.batch.read[id] = name
	}
}

// inboxChatTitle returns the best known display title for a Lark chat feed from Inbox items, or "".
func (s *Service) inboxChatTitle(feed string) string {
	if feed == "" {
		return ""
	}
	ib := &s.inbox
	ib.mu.Lock()
	defer ib.mu.Unlock()
	for _, it := range ib.items {
		if it == nil {
			continue
		}
		if it.Lark != nil && it.Lark.FeedID == feed {
			if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
				return title
			}
		}
		if it.Connector != nil {
			for _, tag := range it.Connector.Tags {
				if tag.Key == connector.TagChat && tag.Value == feed {
					if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
						return title
					}
				}
			}
		}
	}
	return ""
}

// What the Inbox tells a scheduled briefing's preflight (schedule_briefing_preflight.go) and web_publish origin checks,
// read under the book's own lock so callers outside the Inbox never reach s.inbox directly.

// inboxBookLoaded says whether what the database keeps has been read into the Inbox yet.
func (s *Service) inboxBookLoaded() bool { return s.inbox.loaded.Load() }

// followingInboxItems returns deep copies of open inbox matters waiting on follow-up without mutating state.
func (s *Service) followingInboxItems(ctx context.Context) []InboxItem {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []InboxItem
	for _, it := range b.items {
		if !it.open() {
			continue
		}
		if now := it.nowKey(); now != NowWaiting && now != NowFollowUpAsk && now != NowCheckDue {
			continue
		}
		out = append(out, it.listed())
	}
	return out
}

// inboxOriginAgentCopies returns deep copies of loaded items bound to Agent sessions without mutating state.
func (s *Service) inboxOriginAgentCopies() map[string]*InboxItem {
	out := map[string]*InboxItem{}
	b := &s.inbox
	if !b.loaded.Load() {
		return out
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.Agent != nil && it.Agent.SessionID != "" {
			cp := inboxread.Clone(*it)
			out[it.Agent.SessionID] = &cp
		}
	}
	return out
}

// inboxItemCopy returns a read-only deep clone of item id from memory.
func (s *Service) inboxItemCopy(id string) (InboxItem, bool) {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return inboxread.Clone(*it), true
	}
	return InboxItem{}, false
}

func (b *inboxBook) snapshotItemListed(id string) (InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return it.listed(), true
	}
	return InboxItem{}, false
}

func (b *inboxBook) snapshotListedOf(it *InboxItem) InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur := b.items[it.ID]; cur != nil {
		return cur.listed()
	}
	return it.listed()
}

func (b *inboxBook) isGroupLocked(id string) bool {
	it := b.items[id]
	return it != nil && (it.Kind == KindGroup || it.Kind == KindMention || it.Lark != nil && it.Lark.IsGroup)
}

func (b *inboxBook) snapshotListedLocked(id string, now time.Time) (InboxItem, bool) {
	it, ok := b.items[id]
	if !ok || it.DoneAt != nil && it.DoneAt.Before(now.Add(-inboxKeepDone)) {
		return InboxItem{}, false
	}
	return it.listed(), true
}

func (b *inboxBook) snapshotShownLocked(id string) (InboxItem, bool) {
	it, ok := b.items[id]
	if !ok {
		return InboxItem{}, false
	}
	if it.MergedInto != "" {
		if sv := b.items[it.MergedInto]; sv != nil {
			it = sv
		}
	}
	return it.shown(), true
}

// inboxHasBriefingUpdates says whether the Inbox has something a briefing would report: an open, shown item past the
// noise tier that needs action, or that changed since since.
func (s *Service) inboxHasBriefingUpdates(since time.Time) bool {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	for _, it := range s.inbox.items {
		if it.open() && !it.VisibilityExcluded && it.Tier != TierNoise &&
			(it.Tier == TierAction || !it.UpdatedAt.Before(since)) {
			return true
		}
	}
	return false
}

// inboxSessionLinked reports whether (machine, session) is linked to any Inbox item; fails closed on error.
func (s *Service) inboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error) {
	if session == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	same := func(m string) bool { return machine == "" || m == "" || s.sameMachine(m, machine) }
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	for _, it := range s.inbox.items {
		if it == nil {
			continue
		}
		if (it.Agent != nil && it.Agent.SessionID == session && same(it.Agent.MachineID)) ||
			(it.Handling != nil && it.Handling.SessionID == session && same(it.Handling.MachineID)) {
			return true, nil
		}
		for _, e := range it.Chain {
			if (e.Kind == ChainAgent || e.Kind == ChainAgentStopped) && e.Link != nil && e.Link.SessionID == session && same(e.Link.MachineID) {
				return true, nil
			}
		}
		for _, ho := range it.Handoffs {
			if !assistant && ho.SessionID == session && same(ho.MachineID) {
				return true, nil
			}
		}
	}
	return false, nil
}

// inboxSessionOwnership summarizes how an OriginInbox session relates to loaded Inbox items under s.inbox.mu.
func (s *Service) inboxSessionOwnership(machine, sid, ref string) (hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) {
	same := func(m string) bool { return machine == "" || m == "" || s.sameMachine(m, machine) }
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	for _, it := range s.inbox.items {
		if it == nil {
			continue
		}
		var aSess, aMach, aState, hSess, hMach, hState string
		var aWake, aLost bool
		if it.Agent != nil {
			aSess, aMach, aState, aWake, aLost = it.Agent.SessionID, it.Agent.MachineID, it.Agent.State, it.Agent.Wake, it.Agent.lost(sid)
		}
		if it.Handling != nil {
			hSess, hMach, hState = it.Handling.SessionID, it.Handling.MachineID, it.Handling.State
		}
		o, l, f, p, d := inboxreconcile.ItemSessionOwnership(it.ID, it.open(), it.Agent != nil, aSess, aMach, aState, aWake, aLost,
			it.Handling != nil, hSess, hMach, hState, it.Handoffs, sid, ref, same)
		hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld = hasOpen || o, openLooking || l, openFailed || f, hasPendingHandoff || p, hasDetachedOrOld || d
	}
	if !hasOpen && !hasPendingHandoff && ref != "" && s.inbox.items[ref] == nil {
		hasDetachedOrOld = true
	}
	return hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld
}
