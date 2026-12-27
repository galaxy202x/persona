package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The reads and row locks other packages made on the to-do table themselves until #34278.
func TestTodoTableReadsForOtherPackages(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, row := range []TodoRow{
		{ID: "task", Title: "Task", ItemType: ItemTypeTask, CreatedAt: at, UpdatedAt: at},
		{ID: "mine", Title: "Mine", ItemType: ItemTypePersonal, DueAt: &at, CreatedAt: at, UpdatedAt: at},
		{ID: "unset", Title: "Unset", CreatedAt: at, UpdatedAt: at},
		{ID: "closed", Title: "Closed", DoneAt: &at, CreatedAt: at, UpdatedAt: at},
	} {
		if err := d.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET thread = $1 WHERE id = 'task'`,
		json.RawMessage(`{"channel":"feishu","chat_id":"chat","thread_id":"topic"}`)); err != nil {
		t.Fatal(err)
	}

	// inTx runs read in a transaction and, while its locks are held, tries the row with lock from another connection.
	inTx := func(id, lock string, read func(pgx.Tx) error) (held bool) {
		t.Helper()
		err := d.Transaction(ctx, func(tx pgx.Tx) error {
			if err := read(tx); err != nil {
				return err
			}
			_, err := d.pool.Exec(ctx, `SELECT FROM todos WHERE id = $1 `+lock+` NOWAIT`, id)
			var busy *pgconn.PgError
			if held = errors.As(err, &busy) && busy.Code == "55P03"; held {
				return nil
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return held
	}

	doneAt := func(id string, want *time.Time) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			got, err := LockTodoDoneAtTx(ctx, tx, id)
			if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
				t.Errorf("%s closed at %v, want %v", id, got, want)
			}
			return err
		}
	}
	if !inTx("task", "FOR SHARE", doneAt("task", nil)) || !inTx("closed", "FOR SHARE", doneAt("closed", &at)) {
		t.Error("LockTodoDoneAtTx left the row open to a share lock")
	}
	due := func(tx pgx.Tx) error {
		got, err := d.LockPersonalTodoDueTx(ctx, tx, "mine")
		if !got.Equal(at) {
			t.Errorf("due %v, want %v", got, at)
		}
		return err
	}
	if !inTx("mine", "FOR SHARE", due) {
		t.Error("LockPersonalTodoDueTx left the row open to a share lock")
	}
	share := func(tx pgx.Tx) error { return ShareTaskTx(ctx, tx, "unset") }
	if inTx("unset", "FOR SHARE", share) || !inTx("unset", "FOR UPDATE", share) {
		t.Error("ShareTaskTx did not take exactly a share lock")
	}
	itemType := func(tx pgx.Tx) error {
		got, err := ShareTodoItemTypeTx(ctx, tx, "mine")
		if got != ItemTypePersonal {
			t.Errorf("item type %q", got)
		}
		return err
	}
	if inTx("mine", "FOR SHARE", itemType) || !inTx("mine", "FOR UPDATE", itemType) {
		t.Error("ShareTodoItemTypeTx did not take exactly a share lock")
	}

	if err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		if id, err := TodoOfThreadTx(ctx, tx, "feishu", "chat", "topic"); err != nil || id != "task" {
			t.Errorf("thread's to-do %q, %v", id, err)
		}
		if title, closed, epoch, err := TodoClosureTx(ctx, tx, "closed"); err != nil || title != "Closed" || closed == nil || !closed.Equal(at) || epoch != 0 {
			t.Errorf("closure %q %v %d, %v", title, closed, epoch, err)
		}
		for id, want := range map[string]bool{"task": true, "closed": false} {
			if got, err := TodoOpenTx(ctx, tx, id); err != nil || got != want {
				t.Errorf("%s open %v, %v", id, got, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for name, read := range map[string]func(pgx.Tx) error{
		"lock":     func(tx pgx.Tx) error { _, err := LockTodoDoneAtTx(ctx, tx, "gone"); return err },
		"closure":  func(tx pgx.Tx) error { _, _, _, err := TodoClosureTx(ctx, tx, "gone"); return err },
		"thread":   func(tx pgx.Tx) error { _, err := TodoOfThreadTx(ctx, tx, "feishu", "chat", "gone"); return err },
		"due":      func(tx pgx.Tx) error { _, err := d.LockPersonalTodoDueTx(ctx, tx, "task"); return err },
		"type":     func(tx pgx.Tx) error { _, err := ShareTodoItemTypeTx(ctx, tx, "gone"); return err },
		"personal": func(tx pgx.Tx) error { return ShareTaskTx(ctx, tx, "mine") },
		"rules":    func(tx pgx.Tx) error { _, _, err := ReadTodoWorkspaceRules(ctx, tx, "gone"); return err },
	} {
		if err := d.Transaction(ctx, read); !errors.Is(err, ErrTodoNotFound) {
			t.Errorf("%s: %v, want ErrTodoNotFound", name, err)
		}
	}
	if _, _, err := d.TodoRepositorySet(ctx, "gone"); !errors.Is(err, ErrTodoNotFound) {
		t.Errorf("repository set: %v, want ErrTodoNotFound", err)
	}
}

func TestExportOpenTodosFromAnOlderDatabase(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, row := range []TodoRow{
		{ID: "b", Title: "Second", CreatedAt: at, UpdatedAt: at},
		{ID: "a", Title: "First", Priority: "high", CreatedAt: at, UpdatedAt: at},
		{ID: "c", Title: "Closed", DoneAt: &at, CreatedAt: at, UpdatedAt: at},
	} {
		if err := d.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	undo := errors.New("undo the schema change")
	for _, test := range []struct {
		name, change string
		missing      []string
		titles       []string
		absent       string
	}{
		{"current", `SELECT`, nil, []string{"First", "Second"}, "tags"},
		{"no category table", `DROP TABLE todo_category_assignments CASCADE`, []string{"todo_category_assignments"}, []string{"First", "Second"}, "category_id"},
		{"no personal table", `DROP TABLE pt_items CASCADE`, []string{"pt_items"}, []string{"First", "Second"}, "personal"},
		{"no checklist", `ALTER TABLE pt_items DROP COLUMN checklist CASCADE`, nil, []string{"First", "Second"}, "section"},
		{"no priority", `ALTER TABLE todos DROP COLUMN priority CASCADE`, nil, []string{"First", "Second"}, "priority"},
		{"no to-dos", `DROP TABLE todos CASCADE`, []string{"todos"}, nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := d.Transaction(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, test.change); err != nil {
					return err
				}
				todos, missing, err := ExportOpenTodosTx(ctx, tx)
				if err != nil {
					return err
				}
				var titles []string
				for _, todo := range todos {
					titles = append(titles, todo["title"].(string))
					if _, ok := todo[test.absent]; ok {
						t.Errorf("exported %s", test.absent)
					}
				}
				if !reflect.DeepEqual(titles, test.titles) || !reflect.DeepEqual(missing, test.missing) {
					t.Errorf("exported %v without %v, want %v without %v", titles, missing, test.titles, test.missing)
				}
				return undo
			})
			if !errors.Is(err, undo) {
				t.Fatal(err)
			}
		})
	}
}
