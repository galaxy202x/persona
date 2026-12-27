package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/todohistory"
)

// TaskBriefRow is a task's brief (#3822): Brief is what was asked when the work was handed out, written once and never
// again; State is what happened to it since (scope changes, the overdue mark, the result), JSON the assistant owns.
type TaskBriefRow struct {
	History   todohistory.Summary
	ID        string
	Brief     json.RawMessage
	State     json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TaskBriefTodoRow says which brief a to-do works for, and the to-do it continues (with why) when it took over.
type TaskBriefTodoRow struct {
	TodoID    string
	BriefID   string
	Continues string
	Reason    string
	LinkedAt  time.Time
}

// ListTaskBriefs returns every brief and every to-do's link to one (links oldest first).
func (d *DB) ListTaskBriefs(ctx context.Context) ([]TaskBriefRow, []TaskBriefTodoRow, error) {
	briefs, _, links, err := d.TaskBriefWindow(ctx, time.Time{})
	return briefs, links, err
}

// TaskBriefHeader keeps just the inputs to task list projection and conversation
// access checks. These are needed even for closed tasks whose details are cold.
type TaskBriefHeader struct {
	WorkMode, CompletionMode string
	HasCriteria              bool
	Conversations            []string
}

// TaskBriefWindow reads full records only for recent changes and work with at
// least one open or recently closed to-do. A zero cutoff selects every brief.
// Keep the cold projection in sync with contract and briefConversationsOf.
func (d *DB) TaskBriefWindow(ctx context.Context, since time.Time) ([]TaskBriefRow, map[string]TaskBriefHeader, []TaskBriefTodoRow, error) {
	rows, err := d.pool.Query(ctx, `WITH windowed AS (
		SELECT b.*, ($1::timestamptz IS NULL OR b.updated_at >= $1 OR b.id IN (
			SELECT l.brief_id FROM task_brief_todos l JOIN `+todosTable+` t ON t.id = l.todo_id
			WHERE t.done_at IS NULL OR t.done_at >= $1
		)) AS hot FROM task_briefs b
 WHERE $2::text[] IS NULL OR b.id IN (SELECT brief_id FROM task_brief_todos WHERE todo_id=ANY($2))
	)
	SELECT id, created_at, updated_at, hot,
		CASE WHEN hot THEN brief END, CASE WHEN hot THEN state END, coalesce(convert_from(history_cursor,'UTF8')::jsonb,'{}'::jsonb),
		CASE WHEN NOT hot THEN coalesce(
			jsonb_path_query_array(state, '$.log[*] ? (@.kind == "scope").work_mode ? (@ != "")')->>-1,
			brief->>'work_mode', '') ELSE '' END,
		CASE WHEN NOT hot THEN coalesce(
			jsonb_path_query_array(state, '$.log[*] ? (@.kind == "scope").completion_mode ? (@ != "")')->>-1,
			brief->>'completion_mode', '') ELSE '' END,
		CASE WHEN NOT hot THEN jsonb_path_exists(brief, '$.done_when[0] ? (@ != null)') ELSE false END,
		CASE WHEN NOT hot THEN ARRAY(
			SELECT DISTINCT ref FROM (
				SELECT brief->>'conversation' AS ref
				UNION ALL SELECT jsonb_array_elements_text(convert_from(history_cursor,'UTF8')::jsonb->'conversations')
				UNION ALL SELECT brief#>>'{request,conversation}'
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(brief, '$.request.via[*]'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].by'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].approval.conversation'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].approval.via[*]'))
			) refs WHERE ref <> '' ORDER BY ref
		) END
	FROM windowed`, nullableTime(since), selectedTodos(ctx).ids)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	var hot []TaskBriefRow
	cold := map[string]TaskBriefHeader{}
	for rows.Next() {
		var r TaskBriefRow
		var h TaskBriefHeader
		var full bool
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.UpdatedAt, &full, &r.Brief, &r.State, &r.History, &h.WorkMode, &h.CompletionMode, &h.HasCriteria, &h.Conversations); err != nil {
			return nil, nil, nil, err
		}
		if full {
			hot = append(hot, r)
		} else {
			cold[r.ID] = h
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	links, err := d.taskBriefLinks(ctx)
	return hot, cold, links, err
}

// TaskBriefsByID fetches complete records for a detail or a batch of list rows.
func (d *DB) TaskBriefsByID(ctx context.Context, ids []string) ([]TaskBriefRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, brief, state, created_at, updated_at, coalesce(convert_from(history_cursor,'UTF8')::jsonb,'{}'::jsonb) FROM task_briefs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	var briefs []TaskBriefRow
	for rows.Next() {
		var r TaskBriefRow
		var brief, state []byte
		if err := rows.Scan(&r.ID, &brief, &state, &r.CreatedAt, &r.UpdatedAt, &r.History); err != nil {
			rows.Close()
			return nil, err
		}
		r.Brief, r.State = brief, state
		briefs = append(briefs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return briefs, nil
}

func (d *DB) taskBriefLinks(ctx context.Context) ([]TaskBriefTodoRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, brief_id, continues, reason, linked_at FROM task_brief_todos WHERE $1::text[] IS NULL OR todo_id=ANY($1) ORDER BY linked_at, todo_id`, selectedTodos(ctx).ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []TaskBriefTodoRow
	for rows.Next() {
		var l TaskBriefTodoRow
		if err := rows.Scan(&l.TodoID, &l.BriefID, &l.Continues, &l.Reason, &l.LinkedAt); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

// CreateTaskBrief writes a brief once: one already there under that id stays as it is (false), since a brief is never
// rewritten.
func (d *DB) CreateTaskBrief(ctx context.Context, r TaskBriefRow) (bool, error) {
	var created bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		var err error
		created, err = todohistory.CreateBrief(ctx, tx, r.ID, r.Brief, r.State, r.CreatedAt, r.UpdatedAt)
		return err
	})
	return created && err == nil, err
}

// PutTaskBriefState writes what happened to brief id since it was made (its log, overdue mark and result), never the
// brief itself; false when there is no such brief.
func (d *DB) PutTaskBriefState(ctx context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	var updated bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		w, ok := ctx.Value(dispatchWriter{}).(dispatchWriter)
		if ok {
			if err := checkDispatchWriter(ctx, tx, w.todo, w.machine, w.session); err != nil {
				return err
			}
		}
		var err error
		updated, err = todohistory.PutBrief(ctx, tx, id, state, at, w.todo)
		return err
	})
	return updated && err == nil, err
}

// LinkTaskBriefTodo puts to-do l.TodoID on brief l.BriefID (continuing l.Continues for l.Reason); a to-do already on a
// brief stays on it (false). ErrTodoNotFound when the to-do is gone.
func (d *DB) LinkTaskBriefTodo(ctx context.Context, l TaskBriefTodoRow) (bool, error) {
	tag, err := d.pool.Exec(ctx, `INSERT INTO task_brief_todos (todo_id, brief_id, continues, reason, linked_at)
		SELECT $1, $2, $3, $4, $5 WHERE EXISTS (SELECT 1 FROM `+todosTable+` WHERE id = $1)
		ON CONFLICT (todo_id) DO NOTHING`, l.TodoID, l.BriefID, l.Continues, l.Reason, l.LinkedAt)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		if _, gerr := d.GetTodo(ctx, l.TodoID); gerr != nil {
			return false, gerr
		}
		return false, nil
	}
	return true, nil
}

// UnlinkTaskBriefTodo removes todoID's brief link when a continuation is aborted before its Agent can take over.
func (d *DB) UnlinkTaskBriefTodo(ctx context.Context, todoID string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM task_brief_todos WHERE todo_id = $1`, todoID)
	return err
}
