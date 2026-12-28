package askround

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The ask-todo book: the durable records of the ask_user questions whose cards nobody answered, now to-dos (#1617).
// This file owns the record, the book and its persistence; the root keeps the orchestration (making the to-do, telling
// the asking conversation, claiming and settling its answer, the deadline sweep's effects) and reaches the book through
// Lock/List.

const (
	// Key is the settings key the records are kept under.
	Key = "assistant.ask_todos"
	// Keep is how long a question's record is kept after it was asked; a to-do still open after it is an ordinary
	// to-do from then on (its decision goes to no conversation).
	Keep = 30 * 24 * time.Hour
	// Max bounds the records; past it the oldest go first.
	Max = 200
	// Prefix is the prefix of every to-do a question became; the lifecycle package owns the same convention.
	Prefix = "todo_ask_"
)

// ClaimHold is how long a claimed answer holds off another before it counts as lost: longer than a send takes. A
// variable for the tests.
var ClaimHold = 5 * time.Minute

// ErrUnreadable is a question-to-do book that could not be read (the root tells it from "no such record").
var ErrUnreadable = errors.New("the ask_user to-do records can't be read")

// AskTodo is the record of a question that became a to-do.
type AskTodo askroundwire.AskTodo

// Held: an answer of a's is being sent.
func (a AskTodo) Held(now time.Time) bool {
	return !a.ClaimedAt.IsZero() && now.Sub(a.ClaimedAt) < ClaimHold
}

// AskTodoBook is the durable book of question to-dos. Its mu guards list; the root holds it as the Service's askTodos field
// and keeps taking the lock through Lock/Unlock so the existing lock order (todos.writing → askTodos.mu → relays.mu)
// is unchanged.
type AskTodoBook struct {
	mu     sync.Mutex
	loaded bool
	list   []AskTodo
	// making is held while a question's to-do is made, so two hand-overs of one expiry make one.
	making sync.Mutex
}

// Lock, Unlock and the list accessors let the root's orchestration keep taking the book's lock as it did when the
// struct lived there.
func (b *AskTodoBook) Lock()   { b.mu.Lock() }
func (b *AskTodoBook) Unlock() { b.mu.Unlock() }

// LockCreation serializes expiry handovers until the record and its to-do are both saved.
func (b *AskTodoBook) LockCreation()   { b.making.Lock() }
func (b *AskTodoBook) UnlockCreation() { b.making.Unlock() }

// TryLock is TryLock of the book's lock: for the tests that hold a claim and check a run is read without it.
func (b *AskTodoBook) TryLock() bool { return b.mu.TryLock() }

// List is the book's records; the caller holds the lock.
func (b *AskTodoBook) List() []AskTodo { return b.list }

// SetList replaces the book's records; the caller holds the lock.
func (b *AskTodoBook) SetList(list []AskTodo) { b.list = list }

// Loaded says whether the records were read; the caller holds the lock.
func (b *AskTodoBook) Loaded() bool { return b.loaded }

// SetLoaded marks the records read (or failed to read); the caller holds the lock.
func (b *AskTodoBook) SetLoaded(loaded bool) { b.loaded = loaded }

// ID is the to-do id of interaction ix: Prefix + the interaction id without its "ix_".
func ID(ix proto.Interaction) string { return Prefix + strings.TrimPrefix(ix.ID, "ix_") }

// IsAskTodo: id is a to-do that came from a question.
func IsAskTodo(id string) bool { return len(id) >= len(Prefix) && id[:len(Prefix)] == Prefix }

// Load reads the records once; the caller holds the lock. false when the store could not be read (they stay unloaded,
// and the next call tries again). A book with no store is loaded empty.
func LoadAskTodos(ctx context.Context, h Host, b *AskTodoBook) bool {
	if b.loaded {
		return true
	}
	var list []AskTodo
	if st := h.Store(); st != nil {
		if _, err := st.Setting(ctx, Key, &list); err != nil {
			h.Logf("ask_user to-dos: load: %v", err)
			return false
		}
	}
	for i := range list {
		list[i] = withoutGrantDefault(list[i])
	}
	b.list, b.loaded = list, true
	return true
}

// todoOpenReader is the optional Host capability that answers whether a question-to-do is still open
// in the todo store. AskTodo records only hold history; AskerClosedAt survives an owner reopen, so its
// timestamp alone cannot tell a closed ask from one the owner reopened.
type todoOpenReader interface {
	AskTodoStillOpen(ctx context.Context, id string) (open, known bool)
}

// askTodoOpen reports whether record a is currently open. Answered/Dropped are settled at once; an
// asker-closed record is settled only when its to-do is known closed. Unknown or missing readers are
// treated as open so we never evict an ask that might still be waiting on the owner.
func askTodoOpen(ctx context.Context, h Host, a AskTodo) bool {
	if !a.AnsweredAt.IsZero() || !a.DroppedAt.IsZero() {
		return false
	}
	if a.AskerClosedAt.IsZero() {
		return true
	}
	r, ok := h.(todoOpenReader)
	if !ok {
		return true
	}
	open, known := r.AskTodoStillOpen(ctx, string(a.TodoID))
	if !known {
		return true
	}
	return open
}

// Save writes the records: settled records past Keep are dropped, and past Max settled records
// oldest-first make room. Open questions stay ahead of settled ones and are retained past Keep, because
// losing their record would orphan the ask conversation and erase its protection classification.
func SaveAskTodos(ctx context.Context, h Host, b *AskTodoBook) error {
	now := time.Now()
	list := slices.Clone(b.list)
	list = slices.DeleteFunc(list, func(a AskTodo) bool { return !askTodoOpen(ctx, h, a) && now.Sub(a.AskedAt) > Keep })
	if len(list) > Max {
		settled := make([]int, 0, len(list))
		for i := range list {
			if !askTodoOpen(ctx, h, list[i]) {
				settled = append(settled, i)
			}
		}
		slices.SortStableFunc(settled, func(i, j int) int {
			return list[i].AskedAt.Compare(list[j].AskedAt)
		})
		drop := make(map[int]bool, len(settled))
		over := len(list) - Max
		for _, i := range settled {
			if len(drop) >= over {
				break
			}
			drop[i] = true
		}
		if len(drop) > 0 {
			kept := make([]AskTodo, 0, len(list)-len(drop))
			for i := range list {
				if !drop[i] {
					kept = append(kept, list[i])
				}
			}
			list = kept
		}
		if len(list) > Max {
			h.Logf("ask_user to-dos: %d open records kept past the %d cap; settled records are evicted first", len(list), Max)
		}
	}
	if st := h.Store(); st != nil {
		toStore := list
		if toStore == nil {
			toStore = []AskTodo{}
		}
		if err := st.PutSetting(ctx, Key, toStore); err != nil {
			return err
		}
	}
	b.list = list
	return nil
}

// Index is the position of to-do id's record in the book, -1 when it has none; the caller holds the lock.
func IndexAskTodo(b *AskTodoBook, id string) int {
	return slices.IndexFunc(b.list, func(a AskTodo) bool { return string(a.TodoID) == id })
}

// Find returns the record of to-do id; the caller holds the lock.
func FindAskTodo(b *AskTodoBook, id string) (AskTodo, bool) {
	i := IndexAskTodo(b, id)
	if i < 0 {
		return AskTodo{}, false
	}
	return b.list[i], true
}

// Keep records rec unless its to-do has a record already; the caller holds the lock and the book is loaded.
func KeepAskTodo(b *AskTodoBook, rec AskTodo) (added bool) {
	if slices.ContainsFunc(b.list, func(a AskTodo) bool { return a.TodoID == rec.TodoID }) {
		return false
	}
	b.list = append(b.list, rec)
	return true
}

// DropAskTodo removes to-do id's record, if any (a save that failed puts the book back as it was).
func DropAskTodo(b *AskTodoBook, id string) {
	b.list = slices.DeleteFunc(b.list, func(a AskTodo) bool { return string(a.TodoID) == id })
}

// Claim takes the telling of to-do id's question (answered: the owner's call, else that it was dropped), written
// before it is told, and returns the record as it was before the claim. claimed is false when it is no such to-do, it
// was answered (or an answer is being sent), or, for a drop, that was told already (or, when inline, the to-do was
// already closed by hand). run is answered's run identity (nil for a drop). The caller holds the lock.
func ClaimAskTodo(b *AskTodoBook, id string, answered, inline bool, run *db.TodoRun, now time.Time) (prev AskTodo, claimed bool) {
	i := IndexAskTodo(b, id)
	if i < 0 || !b.list[i].AnsweredAt.IsZero() || b.list[i].Held(now) ||
		answered && b.list[i].ByDefault || (!answered || inline) && !b.list[i].DroppedAt.IsZero() ||
		!answered && !b.list[i].AskerClosedAt.IsZero() {
		return AskTodo{}, false
	}
	prev = b.list[i]
	if answered {
		b.list[i].ClaimedAt = now.UTC()
		b.list[i].ClaimedRun = run
	} else {
		b.list[i].DroppedAt = now.UTC()
	}
	return prev, true
}

// RestoreClaim puts prev back at to-do id's position after a claim whose save failed; the caller holds the lock.
func RestoreAskClaim(b *AskTodoBook, id string, prev AskTodo) {
	if i := IndexAskTodo(b, id); i >= 0 {
		b.list[i] = prev
	}
}

// Settle ends an answer's claim on to-do id: sent (it was answered), or given back. Reports whether the record exists.
// The caller holds the lock.
func SettleAskTodo(b *AskTodoBook, id string, sent bool, now time.Time) bool {
	i := IndexAskTodo(b, id)
	if i < 0 {
		return false
	}
	if sent {
		b.list[i].AnsweredAt = now.UTC()
	}
	b.list[i].ClaimedAt = time.Time{}
	b.list[i].ClaimedRun = nil
	return true
}

// AskerClosed ends the claim the asking conversation took to close to-do id itself: AskerClosedAt is kept, so a later
// close or deletion tells it nothing and no deadline default follows. Reports whether the record exists; the caller
// holds the lock and saves afterwards.
func AskerClosed(b *AskTodoBook, id string, now time.Time) (prev AskTodo, ok bool) {
	i := IndexAskTodo(b, id)
	if i < 0 {
		return AskTodo{}, false
	}
	prev = b.list[i]
	b.list[i].AskerClosedAt, b.list[i].ClaimedAt, b.list[i].ClaimedRun = now.UTC(), time.Time{}, nil
	return prev, true
}

// ReadRun reads a to-do's run identity for an answer.
type ReadRun func(ctx context.Context, id string) (*db.TodoRun, error)

// Claim claims the telling of to-do id's question (answered: the owner's call, else that it was dropped), written
// before it is told, and returns the record as it was before the claim. claimed is false when it is no such to-do, it
// was answered (or an answer is being sent), or, for a drop, that was told already (or, when inline, the to-do was
// already closed by hand). A save that fails puts the book back and returns the error. A book that can't be read is
// errUnreadable. The book is loaded here, under its lock.
func Claim(ctx context.Context, h Host, b *AskTodoBook, id string, answered, inline bool, readRun ReadRun, staled, tree func()) (prev AskTodo, claimed bool, err error) {
	if !IsAskTodo(id) {
		return AskTodo{}, false, nil
	}
	var run *db.TodoRun
	if answered && readRun != nil {
		// A terminal action can remove the row before the answer claims it.
		// Let the ordinary claim guard reject that stale answer (#24072).
		if run, err = readRun(ctx, id); errors.Is(err, db.ErrTodoNotFound) {
			run = nil
		} else if err != nil {
			return AskTodo{}, false, err
		}
	}
	b.Lock()
	defer b.Unlock()
	if !LoadAskTodos(ctx, h, b) {
		return AskTodo{}, false, ErrUnreadable
	}
	prev, claimed = ClaimAskTodo(b, id, answered, inline, run, time.Now())
	if !claimed {
		return AskTodo{}, false, nil
	}
	if err := SaveAskTodos(ctx, h, b); err != nil {
		h.Logf("ask_user to-do %s: save: %v", id, err)
		RestoreAskClaim(b, id, prev)
		return AskTodo{}, false, err
	}
	if staled != nil {
		staled()
	}
	if tree != nil {
		tree()
	}
	return prev, true, nil
}

// Settle ends an answer's claim on to-do id: sent (it was answered), or given back (it could not go anywhere). The book
// is loaded here, under its lock; a failed save is logged.
func Settle(ctx context.Context, h Host, b *AskTodoBook, id string, sent bool, tree func()) {
	b.Lock()
	defer b.Unlock()
	if SettleAskTodo(b, id, sent, time.Now()) {
		if err := SaveAskTodos(ctx, h, b); err != nil {
			h.Logf("ask_user to-do %s: save: %v", id, err)
		}
		if tree != nil {
			tree()
		}
	}
}

// KeepAskTodoRecord records rec unless its to-do has a record already. The book is loaded here, under its lock.
func KeepAskTodoRecord(ctx context.Context, h Host, b *AskTodoBook, rec AskTodo) error {
	b.Lock()
	defer b.Unlock()
	if !LoadAskTodos(ctx, h, b) {
		return ErrUnreadable
	}
	if !KeepAskTodo(b, rec) {
		return nil
	}
	if err := SaveAskTodos(ctx, h, b); err != nil {
		DropAskTodo(b, string(rec.TodoID))
		return err
	}
	return nil
}

// FindAskTodoRecord is to-do id's record when it came from a question. The book is loaded here, under its lock.
func FindAskTodoRecord(ctx context.Context, h Host, b *AskTodoBook, id string) (AskTodo, bool) {
	if !IsAskTodo(id) {
		return AskTodo{}, false
	}
	b.Lock()
	defer b.Unlock()
	if !LoadAskTodos(ctx, h, b) {
		return AskTodo{}, false
	}
	return FindAskTodo(b, id)
}

// FindAskTodoRecordChecked is FindAskTodoRecord that tells a book that could not be read (ErrUnreadable) from a to-do with no record.
func FindAskTodoRecordChecked(ctx context.Context, h Host, b *AskTodoBook, id string) (AskTodo, bool, error) {
	if !IsAskTodo(id) {
		return AskTodo{}, false, nil
	}
	b.Lock()
	defer b.Unlock()
	if !LoadAskTodos(ctx, h, b) {
		return AskTodo{}, false, ErrUnreadable
	}
	a, ok := FindAskTodo(b, id)
	return a, ok, nil
}

// MarkAskerClosed ends the claim the asking conversation took to close to-do id itself: AskerClosedAt is kept, so a
// later close or deletion tells it nothing and no deadline default follows. A save that fails leaves the claim to run
// out (ClaimHold) and logs it. The book is loaded here, under its lock.
func MarkAskerClosed(ctx context.Context, h Host, b *AskTodoBook, id string, tree func()) {
	b.Lock()
	defer b.Unlock()
	prev, ok := AskerClosed(b, id, time.Now())
	if !ok {
		return
	}
	if err := SaveAskTodos(ctx, h, b); err != nil {
		h.Logf("ask_user to-do %s: keep that its asker closed it: %v", id, err)
		RestoreAskClaim(b, id, prev) // the save may have dropped records past Keep from the book: find it again
		return
	}
	if tree != nil {
		tree() // what the tree shows of the question changed with the record
	}
}

// TodoRecord is the record a question interaction becomes: its to-do id, who asked and what, when, and the deadline
// (nil: none) and card source the root read off the card.
func TodoRecord(ix proto.Interaction, questions []string, cardSource string, d *Deadline) AskTodo {
	rec := AskTodo{TodoID: wireids.TodoID(ID(ix)), Interaction: ix.ID, MachineID: wireids.MachineID(ix.MachineID), SessionID: wireids.SessionID(ix.SessionID),
		Questions: questions, QuestionDetails: ix.Questions, AskedAt: ix.CreatedAt, CardSource: cardSource}
	if d != nil {
		rec.Deadline, rec.Reversible, rec.Recommends = d.At, d.Reversible, d.Recommends
	}
	rec.Protected = rec.ProtectedBy(ix)
	return rec
}

// ProtectedBy: a question-to-do is lifecycle-protected when it may not be quietly retired or closed on the asker's
// own judgment: an outward write, an irreversible or outward decision class, its own card source saying so, or a
// deadline that cannot be undone. One rule for the to-do's lifecycle and the close's confirmation.
func (a AskTodo) ProtectedBy(ix proto.Interaction) bool {
	return ix.OutwardWrite || ix.DecisionClass == proto.DecisionIrreversible || ix.DecisionClass == proto.DecisionOutward ||
		a.CardSource == cardSourceIrreversible || a.CardSource == cardSourceOutward || !a.Deadline.IsZero() && !a.Reversible
}

// IsOutward: the question asks about something others see (replying in a chat, an outward send), not an
// irreversible or spending action. Closing it is reversible and executes nothing itself, so the asking
// conversation may retire a verified stale outward question directly; only the owner-facing card's old
// protection rule treated it like an irreversible one.
func (a AskTodo) IsOutward() bool {
	switch a.CardSource {
	case "decision_outward", "plan_outward", "settings_outward", "ask_escalated_outward", "outward_write":
		return true
	}
	return false
}

// WhyOwner restores the decision risk class the ask_user card carried before it expired into a question-to-do.
// Hydration needs it for the overview digest's hard hints and the web's detail-review gate.
func (a AskTodo) WhyOwner() string {
	switch a.CardSource {
	case cardSourceOutward:
		return "visible_to_others"
	case cardSourceIrreversible, cardSourcePlanMoney:
		return "irreversible"
	case "decision_owner_knows":
		return "only_owner_knows"
	case "decision_direction":
		return "priority"
	}
	return ""
}

// HardProtected: the question closes only after the owner confirms. Irreversible, money, secret/form and
// an irreversible deadline are hard; outward questions are soft and handled by IsOutward.
func (a AskTodo) HardProtected() bool {
	if !a.Deadline.IsZero() && !a.Reversible {
		return true
	}
	switch a.CardSource {
	case "decision_irreversible", "plan_money", "secret_form", "plan_irreversible", "settings_irreversible",
		"settings_in_person", "owner_irreversible", "owner_money", "owner_in_person", "spending_cap", "outward_write":
		return true
	}
	if a.IsOutward() {
		return false
	}
	// Records from before CardSource was kept, or protected without a known source, stay conservative.
	return a.Protected
}

// Confirmed: the question is one the owner must confirm before it closes. Outward verification questions
// are not in this set: closing one executes no outward action and the owner can reopen it.
func (a AskTodo) Confirmed() bool {
	return a.HardProtected()
}

// Questions are the questions as one line's texts, each trimmed, as the record keeps them.
func Questions(ix proto.Interaction) []string {
	var out []string
	for _, q := range ix.Questions {
		out = append(out, strings.TrimSpace(q.Question))
	}
	return out
}
