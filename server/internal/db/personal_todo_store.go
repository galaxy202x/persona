package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// PersonalTodoStore is every read and write of a caller that knows it holds a personal to-do. DB is its only
// implementation and still keeps the rows in the to-do table with the tasks. The storage split (#34278) gives personal
// to-dos a table of their own behind it. The Tx methods work in the caller's transaction.
type PersonalTodoStore interface {
	Transaction(ctx context.Context, fn func(pgx.Tx) error) error

	CreatePersonalTodo(ctx context.Context, t TodoRow, details *PersonalTodoFieldsEdit) error
	CreateSourceTodo(ctx context.Context, scope, source, key string, row TodoRow) (TodoRow, bool, error)
	EditPersonalTodo(ctx context.Context, id string, e TodoEdit, at time.Time) (*TodoRow, error)
	EditPersonalTodoTx(ctx context.Context, tx pgx.Tx, id string, e TodoEdit, at time.Time) (*TodoRow, error)
	DeletePersonalTodo(ctx context.Context, id string) error
	SetPersonalTodoSomeday(ctx context.Context, id string, until *time.Time) (*TodoRow, error)
	RestorePersonalTodo(ctx context.Context, id string, at time.Time) (*TodoRow, error)

	PersonalTodoDetails(ctx context.Context, ids []string) (map[string]PersonalTodoFields, error)
	PersonalTodoTaskIDs(ctx context.Context, ids []string) (map[string][]string, error)

	PersonalTodoHandoffReceipt(ctx context.Context, id, op string) (*PersonalTodoHandoff, error)
	ReservePersonalTodoHandoff(ctx context.Context, id, op string, to PersonalTodoHandoff) (*PersonalTodoHandoff, error)
	RecordPersonalTodoHandoff(ctx context.Context, id, op string, at time.Time, limit int) (bool, error)

	ClaimTodoReminder(ctx context.Context, id string, remindAt, now time.Time) (bool, error)
	GetTodoImport(ctx context.Context, source, externalID string) (TodoImport, bool, error)
	InsertTodoImport(ctx context.Context, in TodoImport, at time.Time) (bool, error)
	SetTodoImportFingerprint(ctx context.Context, source, externalID, fingerprint string, at time.Time) error

	LockPersonalTodoTx(ctx context.Context, tx pgx.Tx, id string) (*TodoRow, json.RawMessage, error)
	LockPersonalTodoDueTx(ctx context.Context, tx pgx.Tx, id string) (time.Time, error)
}

var _ PersonalTodoStore = (*DB)(nil)

// EditPersonalTodo edits a personal to-do, and its details when the edit has them, in one transaction.
func (d *DB) EditPersonalTodo(ctx context.Context, id string, e TodoEdit, at time.Time) (*TodoRow, error) {
	return d.EditTodo(ctx, id, e, at)
}

// EditPersonalTodoTx is EditPersonalTodo in the caller's transaction.
func (d *DB) EditPersonalTodoTx(ctx context.Context, tx pgx.Tx, id string, e TodoEdit, at time.Time) (*TodoRow, error) {
	return EditTodoTx(ctx, tx, id, e, at, d.todoState)
}

// DeletePersonalTodo deletes a personal to-do with its details.
func (d *DB) DeletePersonalTodo(ctx context.Context, id string) error { return d.DeleteTodo(ctx, id) }

// SetPersonalTodoSomeday puts a personal to-do off until until, or with nil takes it out of Someday.
func (d *DB) SetPersonalTodoSomeday(ctx context.Context, id string, until *time.Time) (*TodoRow, error) {
	return d.SetTodoSomeday(ctx, id, until)
}

// RestorePersonalTodo records that the owner brought a personal to-do back from Inactive.
func (d *DB) RestorePersonalTodo(ctx context.Context, id string, at time.Time) (*TodoRow, error) {
	return d.RestoreTodo(ctx, id, at)
}

// LockPersonalTodoTx locks a personal to-do and reads it with its material receipts, nil when it has no details.
func (d *DB) LockPersonalTodoTx(ctx context.Context, tx pgx.Tx, id string) (*TodoRow, json.RawMessage, error) {
	row, err := LockTodoTx(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	receipts, err := personalTodoMaterialReceiptsTx(ctx, tx, row.ID)
	return row, receipts, err
}
