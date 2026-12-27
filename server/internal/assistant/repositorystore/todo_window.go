package repositorystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/todohistory"
)

// Visit only the proposed batch, returning durable versions to recheck at
// publication. A damaged ledger stops the whole pass before memory changes.
func (d *Store) VisitColdTodos(ctx context.Context, cutoff time.Time, ids []string, visit func(string, int64, time.Time, time.Time, bool)) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := db.ColdTodoRowsTx(ctx, tx, cutoff, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		var check [][2]string
		for rows.Next() {
			var id string
			var rev int64
			var updated, supervised time.Time
			var at *time.Time
			var brief *string
			var leader, reviews, log bool
			if err := rows.Scan(&id, &rev, &updated, &at, &leader, &reviews, &brief, &log); err != nil {
				return err
			}
			if at != nil {
				supervised = *at
			}
			visit(id, rev, updated, supervised, leader)
			if reviews {
				check = append(check, [2]string{todohistory.Reviews, id})
			}
			if log {
				check = append(check, [2]string{todohistory.Brief, *brief})
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, key := range check {
			if _, err := todohistory.Read(ctx, tx, key[0], key[1]); err != nil {
				return err
			}
		}
		return nil
	})
}

// VisitTodoSessionDirs projects only provenance for the requested sessions.
func (d *Store) VisitTodoSessionDirs(ctx context.Context, sessions []string, visit func(string, string, string, string)) error {
	if len(sessions) == 0 {
		return nil
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT session_id,todo_id,machine_id,cwd FROM todo_agents WHERE session_id=ANY($1)`, sessions)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var session, todo, machine, cwd string
			if err := rows.Scan(&session, &todo, &machine, &cwd); err != nil {
				return err
			}
			visit(session, todo, machine, cwd)
		}
		return rows.Err()
	})
}
