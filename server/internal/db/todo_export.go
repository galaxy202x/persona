package db

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ExportOpenTodosTx reads the content of every open to-do for a profile export, by id. The database may predate this
// build: a column it lacks is left out, and a table it lacks is named in missing.
func ExportOpenTodosTx(ctx context.Context, tx pgx.Tx) (todos []map[string]any, missing []string, err error) {
	rows, err := tx.Query(ctx, `SELECT table_name, column_name FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = ANY($1)`, []string{todosTable, "pt_items", "todo_category_assignments"})
	if err != nil {
		return nil, nil, err
	}
	columns := map[string][]string{}
	var table, column string
	_, err = pgx.ForEachRow(rows, []any{&table, &column}, func() error {
		columns[table] = append(columns[table], column)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	has := func(table string) bool {
		if columns[table] != nil {
			return true
		}
		missing = append(missing, table)
		return false
	}
	if !has(todosTable) {
		return nil, missing, nil
	}
	selection := `SELECT t.title, t.notes`
	for _, name := range strings.Fields("priority due_at due_date remind_at project someday_until tags") {
		if slices.Contains(columns[todosTable], name) {
			selection += ", t." + name
			if name == "due_date" {
				selection += "::text"
			}
		}
	}
	from := ` FROM ` + todosTable + ` t`
	if has("pt_items") {
		selection += `, p.todo_id IS NOT NULL AS personal`
		if slices.Contains(columns["pt_items"], "checklist") {
			selection += `, p.section, p.checklist`
		}
		from += ` LEFT JOIN pt_items p ON p.todo_id=t.id`
	}
	if has("todo_category_assignments") {
		selection += `, c.category_id`
		from += ` LEFT JOIN todo_category_assignments c ON c.todo_id=t.id`
	}
	rows, err = tx.Query(ctx, selection+from+` WHERE t.done_at IS NULL ORDER BY t.id`)
	if err != nil {
		return nil, missing, err
	}
	todos, err = pgx.CollectRows(rows, pgx.RowToMap)
	return todos, missing, err
}
