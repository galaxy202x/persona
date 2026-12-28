package records

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Plans owns one service's storeless plans and serializes edits through
// publication. The in-memory and database paths use the same persisted task
// representation. Only the bytes of a row need copying.
type Plans struct {
	mu    sync.Mutex
	rows  map[string]db.TaskPlanRow
	edits map[string]*planEdit
}

type planEdit struct {
	mu    sync.Mutex
	users int
}

func NewPlans() Plans {
	return Plans{rows: make(map[string]db.TaskPlanRow), edits: make(map[string]*planEdit)}
}

// Count waiters before acquiring a plan so the last editor cannot retire a
// lock with a writer already queued on it. Never wait or publish under mu.
func (b *Plans) editing(id string) func() {
	b.mu.Lock()
	e := b.edits[id]
	if e == nil {
		e = &planEdit{}
		b.edits[id] = e
	}
	e.users++
	b.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		b.mu.Lock()
		e.users--
		if e.users == 0 {
			delete(b.edits, id)
		}
		b.mu.Unlock()
	}
}

func copyPlanRow(row db.TaskPlanRow) db.TaskPlanRow {
	row.Tasks = slices.Clone(row.Tasks)
	return row
}

func (b *Plans) Create(ctx context.Context, store platform.Store, row db.TaskPlanRow) error {
	if store != nil {
		if err := store.CreateTaskPlan(ctx, row); err != nil {
			return err
		}
	} else {
		b.mu.Lock()
		b.rows[row.ID] = copyPlanRow(row)
		b.mu.Unlock()
	}
	traytell.Invalidate()
	return nil
}

func (b *Plans) Load(ctx context.Context, store platform.Store, id string) (db.TaskPlanRow, error) {
	if store != nil {
		row, err := store.TaskPlan(ctx, id)
		if err != nil {
			return db.TaskPlanRow{}, err
		}
		return copyPlanRow(*row), nil
	}
	b.mu.Lock()
	row, ok := b.rows[id]
	b.mu.Unlock()
	if !ok {
		return db.TaskPlanRow{}, db.ErrTaskPlanNotFound
	}
	return copyPlanRow(row), nil
}

// ByID takes a single snapshot for a feed page, including any missing cards.
func (b *Plans) ByID(ctx context.Context, store platform.Store, ids []string) ([]db.TaskPlanRow, error) {
	if store != nil {
		return store.TaskPlansByID(ctx, ids)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := make([]db.TaskPlanRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := b.rows[id]; ok {
			rows = append(rows, copyPlanRow(row))
		}
	}
	return rows, nil
}

func (b *Plans) AutomaticRelease(ctx context.Context, store platform.Store, conversation string) ([]db.TaskPlanRow, error) {
	if reader, ok := store.(interface {
		TaskPlansForAutomaticRelease(context.Context, string) ([]db.TaskPlanRow, error)
	}); ok {
		return reader.TaskPlansForAutomaticRelease(ctx, conversation)
	}
	return b.Conversation(ctx, store, conversation)
}

func (b *Plans) RetireOpen(ctx context.Context, store platform.Store, rotation string) ([]db.TaskPlanRow, error) {
	writer, ok := store.(interface {
		RetireOpenPlans(context.Context, string, time.Time) ([]db.TaskPlanRow, error)
	})
	if !ok {
		return nil, nil
	}
	return writer.RetireOpenPlans(ctx, rotation, time.Now().UTC())
}

func (b *Plans) AssignmentCandidates(ctx context.Context, store platform.Store, todo string) ([]db.TaskPlanRow, error) {
	if reader, ok := store.(interface {
		StartedTaskPlansForTodo(context.Context, string) ([]db.TaskPlanRow, error)
	}); ok {
		return reader.StartedTaskPlansForTodo(ctx, todo)
	}
	return b.History(ctx, store, time.Time{}, 0)
}

// Feed joins the feed snapshot to all plan timestamps under one lock.
// The caller still holds the feed lock. No other path takes it from here.
func (b *Plans) Feed(items []assistantwire.FeedItem, keep func(assistantwire.FeedItem, *time.Time, bool) bool) []assistantwire.FeedItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.FeedItem
	for _, it := range items {
		var at *time.Time
		row, found := b.rows[it.Ref]
		if found {
			at = &row.UpdatedAt
		}
		if keep(it, at, row.State == "open") {
			out = append(out, it)
		}
	}
	return out
}

func (b *Plans) matching(keep func(db.TaskPlanRow) bool) []db.TaskPlanRow {
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []db.TaskPlanRow
	for _, r := range b.rows {
		if keep == nil || keep(r) {
			rows = append(rows, copyPlanRow(r))
		}
	}
	return rows
}

func (b *Plans) Conversation(ctx context.Context, store platform.Store, conversation string, decidedSince ...time.Time) ([]db.TaskPlanRow, error) {
	if store != nil {
		return db.ConversationTaskPlans(ctx, store, conversation, decidedSince...)
	}
	return b.matching(func(r db.TaskPlanRow) bool { return r.Conversation == conversation }), nil
}

func (b *Plans) OpenFor(ctx context.Context, store platform.Store, conversation string) ([]db.TaskPlanRow, error) {
	if store != nil {
		return db.OpenTaskPlansForConversation(ctx, store, conversation)
	}
	return b.matching(func(r db.TaskPlanRow) bool { return r.Conversation == conversation && r.State == "open" }), nil
}

// Pending includes plans with deferred permissions. The reader of a storeless
// task blob identifies those tasks when it decodes the row.
func (b *Plans) Pending(ctx context.Context, store platform.Store) ([]db.TaskPlanRow, error) {
	if store == nil {
		return b.matching(nil), nil
	}
	reader, ok := store.(interface {
		OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error)
	})
	if !ok {
		return nil, errors.New("pending plans: store does not support open-plan reads")
	}
	if pending, ok := store.(interface {
		PendingTaskPlans(context.Context) ([]db.TaskPlanRow, error)
	}); ok {
		return pending.PendingTaskPlans(ctx)
	}
	return reader.OpenTaskPlans(ctx)
}

type queuedPlans interface {
	TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error)
}

// A renamed query would otherwise read as an empty queue.
var _ queuedPlans = (*db.DB)(nil)

func (b *Plans) Queued(ctx context.Context, store platform.Store, since time.Time) ([]db.TaskPlanRow, error) {
	if store == nil {
		return b.matching(nil), nil
	}
	if q, ok := store.(queuedPlans); ok {
		return q.TaskPlansQueued(ctx, since)
	}
	return nil, nil
}

// History reads the requested window of stored rows. A zero limit includes
// the complete history for takeover and storeless binding lookups.
func (b *Plans) History(ctx context.Context, store platform.Store, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	if store != nil {
		return traytell.Rows(ctx, store, since, limit)
	}
	return b.matching(func(r db.TaskPlanRow) bool { return r.State == "started" || r.State == "dismissed" }), nil
}

type versionedPlans interface {
	UpdateTaskPlanIfUnchanged(context.Context, string, string, string, json.RawMessage, time.Time, time.Time) (bool, error)
}

// Move compares the current state and, for retries, the precise version read
// before admission. A rejected or failed move leaves the saved row untouched.
func (b *Plans) Move(ctx context.Context, store platform.Store, row *db.TaskPlanRow, from string, previous *time.Time) (moved bool, err error) {
	defer func() {
		if moved && err == nil {
			traytell.Invalidate()
		}
	}()
	row.UpdatedAt = time.Now().UTC()
	if previous != nil && !row.UpdatedAt.Truncate(time.Microsecond).After(previous.Truncate(time.Microsecond)) {
		row.UpdatedAt = previous.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	if store == nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		cur, ok := b.rows[row.ID]
		if !ok || cur.State != from || previous != nil && !cur.UpdatedAt.Equal(*previous) {
			return false, nil
		}
		b.rows[row.ID] = copyPlanRow(*row)
		return true, nil
	}
	if previous != nil {
		writer, ok := store.(versionedPlans)
		if !ok {
			return false, errors.New("task plan store does not support versioned retry")
		}
		return writer.UpdateTaskPlanIfUnchanged(ctx, row.ID, from, row.State, row.Tasks, row.UpdatedAt, *previous)
	}
	return store.UpdateTaskPlan(ctx, row.ID, from, row.State, row.Tasks, row.UpdatedAt)
}

func (b *Plans) MoveCovered(ctx context.Context, store platform.Store, row *db.TaskPlanRow, from string, previous time.Time) (bool, error) {
	if _, ok := store.(versionedPlans); store != nil && !ok {
		return b.Move(ctx, store, row, from, nil)
	}
	return b.Move(ctx, store, row, from, &previous)
}

// SettleStart runs the link or failure under the to-do write already held by
// the caller. A start without a plan has no edit to serialize with.
func (b *Plans) SettleStart(planID string, settle func()) {
	if planID != "" {
		defer b.editing(planID)()
	}
	settle()
}

func (b *Plans) Republish(ctx context.Context, store platform.Store, id string, publish func(db.TaskPlanRow)) {
	defer b.editing(id)()
	if row, err := b.Load(ctx, store, id); err == nil {
		publish(row)
	}
}
