package repositorystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// WorkspaceStorageTask resolves only the task and operation named by a Node
// receipt. Managers never discover physical workspaces by scanning task paths.
func (d *Store) WorkspaceStorageTask(ctx context.Context, todo, op string) (taskworkspace.StorageTask, error) {
	var out taskworkspace.StorageTask
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := readTaskWorkspace(ctx, tx, todo, op)
		if err != nil || r == nil {
			return err
		}
		title, closed, reopenEpoch, err := db.TodoClosureTx(ctx, tx, todo)
		if errors.Is(err, db.ErrTodoNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var closedAt time.Time
		if closed != nil {
			closedAt = *closed
		}
		merges, err := workspaceDeliveryProofs(ctx, tx, r)
		out = taskworkspace.NewStorageTask(r, title, closedAt, reopenEpoch, merges)
		return err
	})
	return out, err
}
