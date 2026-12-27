package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ShareTaskTx takes a share lock on a to-do that is not marked personal. A missing or personal one is ErrTodoNotFound.
func ShareTaskTx(ctx context.Context, tx pgx.Tx, id string) error {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT true FROM `+todosTable+` WHERE id = $1 AND item_type IS DISTINCT FROM $2 FOR SHARE`,
		id, ItemTypePersonal).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTodoNotFound
	}
	return err
}

// ShareTodoItemTypeTx takes a share lock on a to-do and returns its stored item type, "" when unset.
func ShareTodoItemTypeTx(ctx context.Context, tx pgx.Tx, id string) (itemType string, err error) {
	err = tx.QueryRow(ctx, `SELECT COALESCE(item_type, '') FROM `+todosTable+` WHERE id = $1 FOR SHARE`, id).Scan(&itemType)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrTodoNotFound
	}
	return itemType, err
}
