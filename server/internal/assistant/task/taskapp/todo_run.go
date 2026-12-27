package taskapp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// todoRunStore is a to-do store that keeps each to-do's execution rounds. A store without them has none to read or
// queue: ReadTodoRun and QueueTodoRun answer nil for it.
type todoRunStore interface {
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
	QueueTodoRun(context.Context, string, bool, *db.TodoRun) (db.TodoRun, error)
}

// errNoTakeover is a to-do store that cannot take a to-do out of Someday with the start it queues or the Agent it links.
var errNoTakeover = errors.New("the to-do store cannot take over a to-do that is put off")

// ReadTodoRun is the to-do's current run.
func ReadTodoRun(ctx context.Context, store any, id string) (*db.TodoRun, error) {
	st, ok := store.(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.ReadTodoRun(ctx, id)
	return &run, err
}

// QueueTodoRun queues the to-do's run, or picks up the one already queued: the run the start belongs to.
func QueueTodoRun(ctx context.Context, store any, id string, restart bool, expected *db.TodoRun) (*db.TodoRun, error) {
	st, ok := store.(todoRunStore)
	if !ok {
		return nil, nil
	}
	run, err := st.QueueTodoRun(ctx, id, restart, expected)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// StartTodoRun is the run of a start that was given one when its task was dispatched. It is that run while the to-do is
// open in it, whatever the to-do has begun to wait on since: queueing it again would refuse a parked to-do, or open a
// newer run that the start's own outcome could then not settle. The caller has seen that no Agent works on it. hold: the
// start is still in line, and a wait recorded meanwhile keeps it there (db.ErrTodoStateConflict).
func StartTodoRun(ctx context.Context, store any, id string, run *db.TodoRun, hold bool) (*db.TodoRun, error) {
	st, ok := store.(interface {
		ReadTodoState(context.Context, string) (db.TodoStateRow, error)
	})
	if !ok || run == nil {
		return QueueTodoRun(ctx, store, id, false, run)
	}
	row, err := st.ReadTodoState(ctx, id)
	switch state := row.State; {
	case err != nil:
		return nil, err
	case state.ReopenEpoch != run.ReopenEpoch || state.RunEpoch != run.RunEpoch:
		return nil, db.ErrTodoRunChanged
	case row.Legacy.DoneAt != nil:
		return nil, db.ErrTodoCompleted
	case row.Legacy.SomedayUntil != nil && row.Legacy.SomedayUntil.After(time.Now()):
		return nil, db.ErrTodoPutOff
	}
	switch row.State.ExecutionState {
	case "waiting_agent_input", "waiting_owner", "waiting_external", "needs_review":
		if hold {
			return nil, db.ErrTodoStateConflict
		}
	}
	return run, nil
}

// TakeTodoRun queues the run of a to-do that a started plan has just taken over, and takes it out of Someday with the
// same write, with any external wait recorded before: the row as it is then, and the run the start belongs to. Nothing
// is queued when the store cannot do both.
func TakeTodoRun(ctx context.Context, store any, id string, restart bool, expected *db.TodoRun) (*db.TodoRow, *db.TodoRun, error) {
	st, ok := store.(interface {
		TakeTodoRun(context.Context, string, bool, *db.TodoRun) (*db.TodoRow, db.TodoRun, error)
	})
	if !ok {
		return nil, nil, errNoTakeover
	}
	row, run, err := st.TakeTodoRun(ctx, id, restart, expected)
	if err != nil {
		return nil, nil, err
	}
	return row, &run, nil
}

// HandedOverLink is the store's link for a to-do put off to Someday that somebody hands to an Agent: the to-do leaves
// Someday with the same write (db.LinkTodoAgentHandedOver). A store that cannot do both links nothing.
func HandedOverLink(store any) func(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string,
	linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	st, ok := store.(interface {
		LinkTodoAgentHandedOver(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string,
			linkedAt time.Time, runs ...*db.TodoRun) ([]string, error)
	})
	if !ok {
		return func(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
			return nil, errNoTakeover
		}
	}
	return st.LinkTodoAgentHandedOver
}

// ValidateWaitingEdit validates the resulting (waiting_kind, waiting_on) pair after applying e onto cur.
func ValidateWaitingEdit(curKind, curOn string, e db.TodoEdit) error {
	kind, on := curKind, curOn
	if e.WaitingKind != nil {
		kind = strings.TrimSpace(*e.WaitingKind)
		if kind == "" && e.WaitingOn == nil {
			on = ""
		}
	}
	if e.WaitingOn != nil {
		on = strings.TrimSpace(*e.WaitingOn)
	}
	return db.ValidateTodoWaiting(kind, on)
}
