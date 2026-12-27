package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// LockTodoDoneAtTx locks the to-do's row and returns when it was closed, nil while it is open. Unlike LockTodoTx it
// takes no appointment lock.
func LockTodoDoneAtTx(ctx context.Context, tx pgx.Tx, id string) (*time.Time, error) {
	var doneAt *time.Time
	err := tx.QueryRow(ctx, `SELECT done_at FROM `+todosTable+` WHERE id=$1 FOR UPDATE`, id).Scan(&doneAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoNotFound
	}
	return doneAt, err
}

// TodoOpenTx reports whether the to-do is neither closed nor cancelled.
func TodoOpenTx(ctx context.Context, tx pgx.Tx, id string) (open bool, err error) {
	err = tx.QueryRow(ctx, `SELECT done_at IS NULL AND done_by <> $2 FROM `+todosTable+` WHERE id=$1`, id, DoneByCancelled).Scan(&open)
	return open, err
}

// TodoClosureTx reads the title, the closing time (nil while open) and the reopen epoch without locking the row.
func TodoClosureTx(ctx context.Context, tx pgx.Tx, id string) (title string, doneAt *time.Time, reopenEpoch int64, err error) {
	err = tx.QueryRow(ctx, `SELECT title, done_at, reopen_epoch FROM `+todosTable+` WHERE id=$1`, id).Scan(&title, &doneAt, &reopenEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrTodoNotFound
	}
	return title, doneAt, reopenEpoch, err
}

// ReadTodoWorkspaceRules reads the stored workspace rules of a to-do: revision 0 and nil when it has none.
func ReadTodoWorkspaceRules(ctx context.Context, q queryRower, id string) (revision int64, rules []byte, err error) {
	err = q.QueryRow(ctx, `SELECT COALESCE(r.revision,0),r.rules FROM `+todosTable+` t LEFT JOIN todo_workspace_rules r ON r.todo_id=t.id WHERE t.id=$1`, id).
		Scan(&revision, &rules)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrTodoNotFound
	}
	return revision, rules, err
}

// ClosedTodoWorkspaceRowsTx reads the workspace operations of closed to-dos that manager may reclaim, oldest closing
// first: revision, record and closing time.
func ClosedTodoWorkspaceRowsTx(ctx context.Context, tx pgx.Tx, manager string, since, cutoff time.Time) (pgx.Rows, error) {
	return tx.Query(ctx, `SELECT o.revision, o.record, t.done_at
			FROM task_workspace_operations o JOIN `+todosTable+` t ON t.id=o.todo_id
			WHERE o.record->'plan'->'source'->>'manager'=$1 AND t.done_at IS NOT NULL
			  AND (o.record ? 'reclaim_claim' OR (t.done_at BETWEEN $2 AND $3
			    AND COALESCE(NULLIF(o.record->>'node_operation_id',''), o.operation_id)=o.operation_id
			    AND NOT EXISTS (SELECT 1 FROM task_workspace_operations successor
			      WHERE successor.todo_id=o.todo_id AND successor.workspace_id=o.workspace_id
			        AND successor.record->>'previous_operation_id'=o.operation_id
			        AND successor.record->>'node_operation_id'=successor.operation_id)
			    AND o.record->>'state' IN ('ready','cancelled','failed','cleaning')))
			ORDER BY t.done_at, o.operation_id`, manager, since, cutoff)
}
