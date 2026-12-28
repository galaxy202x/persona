package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Interrupted receipts after the fact (docs/assistant/unified-entry.md "Interrupted receipts"): a receipt for a turn the
// model service cut off stays in the chat, but once its task was dealt with it says how (cancelled, rerouted,
// resumed, accepted, done) and the apps draw it grey. Receipts with the same cause in one conversation within
// interruptBatchWindow form one batch: the first is its head and carries the batch, the others name the head in
// `group` and are drawn only inside it. The hub works out both and sends them; the apps only draw.

// interruptBatchWindow is how long after a batch's first interruption another with the same cause still joins it.
const interruptBatchWindow = 10 * time.Minute

// interruptTrackFor is how long the hub keeps re-sending an interrupted receipt when its task changes.
const interruptTrackFor = 48 * time.Hour

// interruptRefreshDelay gathers a burst of changes (a plan's tasks cancelled together) into one refresh.
var interruptRefreshDelay = time.Second

// Resolution values of an interrupted receipt.
const (
	resolutionPending   = "pending"
	resolutionCancelled = "cancelled"
	resolutionRerouted  = "rerouted"
	resolutionResumed   = "resumed"
	resolutionAccepted  = "accepted"
	resolutionDone      = "done"
)

// Cause values of an interrupted receipt: what kind of error cut the turn off.
const (
	causeModelError  = "model_error"  // the model service failed (5xx, overloaded, connection lost…)
	causeRateLimited = "rate_limited" // too many requests or a usage limit
	causeAuth        = "auth"         // not signed in, or the key was refused
	causeModelRoute  = "model_route"  // the model name is not one the service knows
	causeNoOutput    = "no_output"    // the turn answered nothing (#2349)
	causeStopped     = "stopped"      // Persona's Stop interrupted it before it had any output, with its conversation (#10187)
	causeUserStopped = "user_stopped" // native turn interruption (Claude Code Esc / Codex turn_aborted)
)

// interruptCause is the cause of a cut-off turn by its error text (silent: the turn had no output at all).
func interruptCause(errText string, silent bool) string {
	return taskapp.InterruptCause(turnErrorCode(errText), silent)
}

// receiptBatch is what a batch's head says of the whole batch.
type receiptBatch struct {
	Cause string `json:"cause"`
	// Machine: the computer every task of the batch ran on; left out when they ran on several.
	Machine  string       `json:"machine,omitempty"`
	Total    int          `json:"total"`
	Pending  int          `json:"pending"`
	Resolved int          `json:"resolved"`
	Tasks    []batchEntry `json:"tasks"`
}

// batchEntry is one interrupted task of a batch, in the order they were cut off.
type batchEntry struct {
	Receipt    string `json:"receipt"`
	TodoID     string `json:"todo_id"`
	Title      string `json:"title"`
	Resolution string `json:"resolution"`
	At         string `json:"at"`
}

// interruptBook remembers the interrupted receipts the hub still re-sends when their tasks change, and what it last
// sent for each, so that only a change goes out.
type interruptBook struct {
	mu sync.Mutex
	// appendMu: one interrupted receipt at a time picks its batch, so that two cut off at once do not both start one.
	appendMu sync.Mutex
	// convs: conversation → the earliest interrupted receipt still followed there.
	convs map[string]time.Time
	sent  map[string]map[string]string // conversation → receipt id → the body last sent (let go with the conversation)
	armed bool
}

func (b *interruptBook) init() {
	if b.convs == nil {
		b.convs = map[string]time.Time{}
		b.sent = map[string]map[string]string{}
	}
}

// remember records body as what the apps last got of receipt id in conv, and returns what they had before ("" for nothing).
func (b *interruptBook) remember(conv, id, body string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	if b.sent[conv] == nil {
		b.sent[conv] = map[string]string{}
	}
	last := b.sent[conv][id]
	b.sent[conv][id] = body
	return last
}

// follow has the refreshes look at conversation conv's interrupted receipts from at on.
func (b *interruptBook) follow(conv string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	if old, ok := b.convs[conv]; !ok || at.Before(old) {
		b.convs[conv] = at
	}
}

// appendInterrupted writes an interrupted receipt for task t's turn on run, which its body names (#10465): its cause
// (one the caller knows, such as causeStopped, stands), and the batch it joins when another receipt in the same
// conversation with the same cause began one less than interruptBatchWindow ago.
func (s *Service) appendInterrupted(ctx context.Context, t Todo, run SessionRef, body receiptBody, silent bool) {
	body.MachineID, body.SessionID = run.MachineID, run.SessionID
	if body.Cause == "" { // one the caller knows (causeStopped) stands
		body.Cause = interruptCause(body.Error, silent)
	}
	body.Resolution = resolutionPending
	b := &s.interrupts
	b.appendMu.Lock()
	defer b.appendMu.Unlock()
	now := time.Now().UTC()
	if head, ok := s.interruptHead(ctx, t.Origin, body.Cause, now); ok {
		body.Group = head.ID
	}
	item, err := s.appendFeed(ctx, t.Origin, feedReceipt, t.ID, body)
	if err != nil {
		s.logf("task %s: receipt: %v", t.ID, err)
		return
	}
	at := item.At
	if body.Group != "" {
		if head, err := s.feedItem(ctx, body.Group); err == nil && head != nil {
			at = head.At
		}
	}
	b.follow(t.Origin, at)
	s.interruptsSoon()
}

// interruptHead is the head of the batch an interruption with cause in conv at now joins: the latest receipt there
// with that cause that heads a batch (names none) and began at most interruptBatchWindow before now.
func (s *Service) interruptHead(ctx context.Context, conv, cause string, now time.Time) (FeedItem, bool) {
	items, err := s.rawFeed(ctx, conv, now.Add(-interruptBatchWindow))
	if err != nil {
		return FeedItem{}, false
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		rb, ok := interruptedBody(it)
		if !ok || rb.Group != "" || rb.Cause != cause || now.Sub(it.At) > interruptBatchWindow {
			continue
		}
		return it, true
	}
	return FeedItem{}, false
}

// interruptedBody is item's receipt body when it is an interrupted receipt.
func interruptedBody(it FeedItem) (receiptBody, bool) {
	if it.Kind != feedReceipt {
		return receiptBody{}, false
	}
	var rb receiptBody
	if json.Unmarshal(it.Body, &rb) != nil || rb.State != "interrupted" {
		return receiptBody{}, false
	}
	return rb, true
}

// resolveInterruptions writes into the interrupted receipts among items how each was dealt with (resolution) and, on
// each batch's head, the batch. A member whose head is not among items brings the head along (its body changed), so
// a page read after the head still updates it. The page's other receipts tell what went on after an interruption.
func (s *Service) resolveInterruptions(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	have := map[string]int{}
	var earliest time.Time
	found := false
	for i, it := range items {
		have[it.ID] = i
		if _, ok := interruptedBody(it); ok {
			found = true
			if earliest.IsZero() || it.At.Before(earliest) {
				earliest = it.At
			}
		}
	}
	if !found {
		return items
	}
	// The heads that are not on this page, and with them every receipt from the earliest head on: the members a head
	// counts and the receipts that came after its tasks were cut off.
	from := earliest
	for _, it := range items {
		rb, ok := interruptedBody(it)
		if !ok || rb.Group == "" {
			continue
		}
		if _, on := have[rb.Group]; on {
			continue
		}
		if head, err := s.feedItem(ctx, rb.Group); err == nil && head != nil && head.Conversation == it.Conversation {
			have[head.ID] = len(items)
			items = append(items, *head)
			if head.At.Before(from) {
				from = head.At
			}
		}
	}
	// Everything from the earliest head on, not only this page (one read with since): a batch's other receipts and the
	// receipts that came after its tasks were cut off.
	around := items
	if all, err := s.feedFrom(ctx, conversation, from); err == nil {
		around = mergeFeedByID(items, all)
	}
	derived := s.deriveInterruptions(around)
	for i, it := range items {
		if body, ok := derived[it.ID]; ok {
			items[i].Body = body
		}
	}
	taskapp.SortFeedItemsStable(items, func(it FeedItem) time.Time { return it.At }, func(it FeedItem) string { return it.ID })
	s.interrupts.follow(conversation, from)
	return items
}

// interruptReadPages caps how many feed pages feedFrom reads after an interruption.
const interruptReadPages = 20

// feedFrom is conversation conv's feed from at on, page after page (one page is feedPage items): the receipts that
// show a task went on after it was cut off can come long after it in a busy chat. At most interruptReadPages pages.
func (s *Service) feedFrom(ctx context.Context, conv string, at time.Time) ([]FeedItem, error) {
	var out []FeedItem
	since := at.Add(-time.Microsecond)
	for range interruptReadPages {
		page, err := s.rawFeed(ctx, conv, since)
		if err != nil {
			return out, err
		}
		out = append(out, page...)
		if len(page) < feedPage {
			break
		}
		since = page[len(page)-1].At
	}
	return out, nil
}

// mergeFeedByID is a with b's items it lacks, by id.
func mergeFeedByID(a, b []FeedItem) []FeedItem {
	return taskapp.MergeUniqueByID(a, b, func(it FeedItem) string { return it.ID })
}

// deriveInterruptions is the new body of every interrupted receipt among items, by id: resolution on all, batch on
// the heads of batches with more than one receipt. items are one conversation's, in any order.
func (s *Service) deriveInterruptions(items []FeedItem) map[string]json.RawMessage {
	loaded := s.todosLoaded()
	return taskapp.DeriveInterruptions(
		len(items),
		func(i int) (string, string, string, time.Time, json.RawMessage) {
			it := items[i]
			return it.ID, it.Kind, it.Ref, it.At, it.Body
		},
		func(i int, wentOn bool) string { return s.receiptResolution(items[i], loaded, wentOn) },
		interruptCause,
	)
}

// receiptResolution is how the task of interrupted receipt it was dealt with since; pending while it was not. wentOn:
// a later receipt of the same task exists (its agent went on after the interruption). Without the todos read, every
// one is pending.
func (s *Service) receiptResolution(it FeedItem, loaded, wentOn bool) string {
	if !loaded || it.Ref == "" {
		return resolutionPending
	}
	t, ok := s.todoNow(it.Ref)
	if !ok {
		return resolutionCancelled
	}
	at := it.At
	newLinked := false
	for _, a := range t.Agents {
		if a.LinkedAt.After(at) && a.ReleasedAt == nil && a.DismissedAt == nil {
			newLinked = true
			break
		}
	}
	s.tasks.mu.Lock()
	working := s.tasks.working[t.ID]
	s.tasks.mu.Unlock()
	accepted := t.DoneBy == db.DoneByReview || t.Supervision != nil && t.Supervision.state(t) == reviewAccepted
	return taskapp.ReceiptResolution(true, true, true, t.Cancelled(), t.Cancelled() && s.rerouted(t, at),
		t.DoneAt != nil, accepted, newLinked, wentOn, working.After(at))
}

// rerouted: cancelled task t was dispatched again after at, as a new task with the same title from the same
// conversation (the old one cancelled, a new one started).
func (s *Service) rerouted(t Todo, at time.Time) bool {
	title := strings.TrimSpace(t.Title)
	if title == "" || t.Origin == "" {
		return false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, o := range s.todos.todos {
		if o.ID != t.ID && o.Origin == t.Origin && strings.TrimSpace(o.Title) == title && o.CreatedAt.After(at) {
			return true
		}
	}
	return false
}

// interruptsSoon has the followed interrupted receipts looked at again shortly: a task changed (cancelled, closed,
// reopened, an agent linked), one of its agents started a turn, or a receipt was written.
func (s *Service) interruptsSoon() {
	b := &s.interrupts
	b.mu.Lock()
	b.init()
	if b.armed || len(b.convs) == 0 {
		b.mu.Unlock()
		return
	}
	b.armed = true
	b.mu.Unlock()
	time.AfterFunc(interruptRefreshDelay, func() {
		b.mu.Lock()
		b.armed = false
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.refreshInterruptions(ctx)
	})
}

// refreshInterruptions sends the apps every followed interrupted receipt whose body changed since it was last sent
// (an assistant_feed event with the same id: the apps take the new body). Conversations whose receipts are all older
// than interruptTrackFor are let go.
func (s *Service) refreshInterruptions(ctx context.Context) {
	b := &s.interrupts
	b.mu.Lock()
	b.init()
	convs := make(map[string]time.Time, len(b.convs))
	for c, at := range b.convs {
		if time.Since(at) > interruptTrackFor {
			delete(b.convs, c)
			delete(b.sent, c)
			continue
		}
		convs[c] = at
	}
	b.mu.Unlock()
	for conv, from := range convs {
		items, err := s.feedFrom(ctx, conv, from)
		if err != nil {
			continue
		}
		derived := s.deriveInterruptions(items)
		for _, it := range items {
			body, ok := derived[it.ID]
			if !ok {
				continue
			}
			last := b.remember(conv, it.ID, string(body))
			if last == string(body) || last == "" && string(body) == taskapp.NormalJSON(it.Body) {
				continue // the apps have it: sent before, or as stored
			}
			it.Body = body
			s.broadcastFeedItem(ctx, conv, it)
		}
	}
}

// The feed's side of the root package (internal/assistant/feed): the component and its Host; what tasks.go's feed
// route reads besides it (the 404 an extension's token gets, the clear window, the feed as the apps read it); and the
// root's names for what tasks.go, profile.go, fleet_routes.go and the root's tests call.

// feedOf is the Service's feed: a conversation feed's pages and its scope for an extension's token
// (internal/assistant/feed). It holds no state, so each use makes it on the Service, a Service a test builds as a
// literal too; and it is no Service method, so the move adds none (the root's feed method is the feed's items and
// their plans, tasks.go).
func feedOf(s *Service) *feed.Component {
	return assembly.NewFeed(s, assembly.FeedPorts{
		ConversationMachine:        s.conversationMachine,
		ConversationSpace:          s.conversationSpace,
		EnsureTodosLoaded:          s.ensureTodosLoaded,
		ExtensionHides:             s.extensionHides,
		ExtensionHidesConversation: s.extensionHidesConversation,
		InteractionStore:           s.feedInteractionStore,
		IsAssistantRow:             s.isAssistantRow,
		IsLogicalOfflineRow: func(row proto.Session) bool {
			return s.logicalHistory().IsLogicalOfflineRow(row)
		},
		KeptFeed:   s.feedKept,
		LaterTodos: s.feedLaterTodos,
		LogicalRowSpace: func(ctx context.Context, row proto.Session) (string, bool) {
			return s.logicalHistory().LogicalRowSpace(ctx, row)
		},
		MachineAllowed: func(ctx context.Context, machine string, id string) bool {
			return s.spaceMachineAllowed(ctx, s.settings(ctx), machine, id)
		},
		NotedSpaces:         s.notedSpaces,
		PendingInteractions: s.pendingInteractions,
		RoutineSessions:     s.feedRoutineSessions,
		SessionTodos:        s.feedSessionTodos,
		Shown:               s.feedShown,
		Todo:                s.feedTodo,
		TodosHidden: func(ctx context.Context, ids []string) map[string]bool {
			return s.todosHidden(ctx, ids, nil)
		},
	})
}

// serveInteractionHistory is GET /api/v1/interactions/history (feed.Component.ServeInteractionHistory), under the
// name fleet_routes.go registers on the fleet handler.
func (s *Service) serveInteractionHistory(w http.ResponseWriter, r *http.Request) {
	feedOf(s).ServeInteractionHistory(w, r)
}

// errNoSuchConversation is the feed's 404 to an extension's token, as /sessions answers it for a chat it is not shown.
var errNoSuchConversation = i18n.Err("hub-deleted_sessions.unknown")

type feedClearWindow struct {
	at                    *time.Time
	seq                   *int
	clearEpoch, beforeSeq int64
	now                   time.Time
	before                bool
}

type feedClearWindowKey struct{}

func (s *Service) feedClearWindow(ctx context.Context, conversation string, before bool, now time.Time) (feedClearWindow, error) {
	at, seq, clearEpoch, beforeSeq, err := feedwindow.ClearWindow(ctx, s.store(), s.settings(ctx).MachineID, conversation)
	return feedClearWindow{at: at, seq: seq, clearEpoch: clearEpoch, beforeSeq: beforeSeq, now: now, before: at != nil && before}, err
}

// pagedFeed is a page of the conversation's feed (feed.Component.Page) in the clear window tasks.go's route puts in
// ctx (feedClearWindowKey), else up to now.
func (s *Service) pagedFeed(ctx context.Context, conversation string, since time.Time, cursor string) ([]FeedItem, string, error) {
	window, ok := ctx.Value(feedClearWindowKey{}).(feedClearWindow)
	if !ok {
		window.now = decisionNow()
	}
	return feedOf(s).Page(ctx, conversation, since, cursor, window.now, window.at, window.before)
}

// openFeed is page with the cards from before its window that still ask something of the owner
// (feed.Component.OpenFeed; tasks.go).
func (s *Service) openFeed(ctx context.Context, conversation string, before time.Time, floor *time.Time, page []FeedItem) ([]FeedItem, error) {
	return feedOf(s).OpenFeed(ctx, conversation, before, floor, page)
}

// shownFeed is items as the apps read them: task notices and plan snapshots worked out, message cards settled and
// filed, archived cards left out.
func (s *Service) shownFeed(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	items = s.presentFeedItems(ctx, items)
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
	return s.logicalHistory().FilterArchivedFeed(ctx, conversation, items)
}

// presentFeedItems is items presented, without the Codex terminal notices earlier hubs stored as rows of their own.
func (s *Service) presentFeedItems(ctx context.Context, items []FeedItem) []FeedItem {
	out := make([]FeedItem, 0, len(items))
	for _, item := range items {
		if !feedwindow.IsCodexRouteFeed(item.ID, item.Kind, item.Ref, item.Body) {
			out = append(out, s.presentFeedItem(ctx, item, nil))
		}
	}
	return out
}

// extensionFeed is what of a feed's items and of the plans they name an extension's token is shown
// (feed.ExtensionFeed), the plans as tasks.go keeps them.
func (s *Service) extensionFeed(ctx context.Context, items []FeedItem, plans map[string]*TaskPlan) ([]FeedItem, map[string]*TaskPlan, func(TaskCard) bool) {
	return feed.ExtensionFeed(feedOf(s), ctx, items, plans, planScope, s.todosSaid)
}

// planScope is what an extension's scope reads of a plan (feed.ExtensionFeed): its tasks' to-dos and directories, in
// its order; false for no plan.
func planScope(p *TaskPlan) (todos, dirs []string, ok bool) {
	if p == nil {
		return nil, nil, false
	}
	for _, t := range p.Tasks {
		todos, dirs = append(todos, t.TodoID), append(dirs, t.Cwd)
	}
	return todos, dirs, true
}

// feedHiddenFromExtension says whether an extension's token is not shown conversation id's feed
// (feed.Component.HiddenFromExtension; tasks.go).
func (s *Service) feedHiddenFromExtension(ctx context.Context, id string) bool {
	return feedOf(s).HiddenFromExtension(ctx, id)
}

// extensionViewConversations is list as an extension's token is shown it (feed.Component.ExtensionViewConversations;
// profile.go).
func (s *Service) extensionViewConversations(ctx context.Context, list []proto.Session) []proto.Session {
	return feedOf(s).ExtensionViewConversations(ctx, list)
}

// A brief's body as the scope filters it, which feed_scope_test.go builds and reads.
type (
	extBriefBody      = feed.ExtBriefBody
	extBriefAcceptRow = feed.ExtBriefAcceptRow
)

// feedInteractionStore is the fleet's store, guarded (fleetStore), and machine as the fleet names it (fleetMachine).
func (s *Service) feedInteractionStore(machine string) (feed.InteractionStore, string) {
	st := s.fleetStore()
	if st == nil {
		return nil, machine
	}
	if m, ok := s.fleetMachine(machine); ok {
		machine = m.ID
	}
	return st, machine
}

func (s *Service) feedKept(conversation string, keep func(it FeedItem, planAt *time.Time, planOpen bool) bool) []FeedItem {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return s.tasks.planBook.Feed(s.tasks.feed[conversation], keep)
}

func (s *Service) feedLaterTodos(ctx context.Context) (map[string]string, bool) {
	todos := map[string]string{}
	b := &s.later
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadLaterLocked(ctx); err != nil {
		return todos, false
	}
	for _, a := range b.asks {
		if a.ID != "" && a.TodoID != "" {
			todos[a.ID] = a.TodoID
		}
	}
	return todos, true
}

func (s *Service) feedRoutineSessions(ctx context.Context) (map[string]string, bool) {
	sessions := map[string]string{}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return sessions, false
	}
	for _, t := range sc.Tasks {
		sessions[t.ID] = t.SessionID
	}
	sc.Mu.Unlock()
	return sessions, true
}

func (s *Service) feedSessionTodos(want map[[2]string]bool) map[[2]string][]string {
	held := map[[2]string][]string{}
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		for _, a := range t.Agents {
			ref := [2]string{a.MachineID, a.SessionID}
			if want[ref] {
				held[ref] = append(held[ref], id)
			}
		}
	}
	s.todos.mu.RUnlock()
	return held
}

// feedShown presents a page of a paged or open-feed read. Those reads cover a clipped window or a clear floor, so the
// inbox's send and filing facts are projected onto the response only: a read of old, cleared data must not repair
// stored rows. Full and raw reads keep shownFeed's durable reconciliation.
func (s *Service) feedShown(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	items = feed.PresentMessageCards(ctx, s.presentFeedItems(ctx, items), s.inboxCardDoneAt)
	return s.logicalHistory().FilterArchivedFeed(ctx, conversation, items)
}

func (s *Service) feedTodo(id string) (kept, open bool) {
	todo, kept := s.todoNow(id)
	return kept, kept && todo.DoneAt == nil
}

func (s *Service) todosSaid(texts []string) [][]string {
	s.todos.mu.RLock()
	titles := taskview.TitlesOf(s.todos.todos, func(t *Todo) string { return t.Title })
	s.todos.mu.RUnlock()
	s.todos.deleted.Unnamed(titles)
	return taskview.Said(texts, maps.All(titles))
}
