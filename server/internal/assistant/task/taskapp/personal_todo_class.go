package taskapp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

type TodoClass struct {
	personal, task bool
	// row carries the provenance scalars Project copies onto the personal item; the classification alone decides
	// whether the item belongs to the checklist.
	row db.TodoRow
}

func (class TodoClass) HasPersonal() bool { return class.personal }
func (class TodoClass) HasTask() bool     { return class.task }

func ClassifyTodo(row db.TodoRow, captured, execution bool) TodoClass {
	if askround.IsAskTodo(row.ID) || strings.HasPrefix(row.ID, "ask:") || row.Kind == db.KindConcern {
		return TodoClass{}
	}
	itemType := strings.TrimSpace(row.ItemType)
	task := execution || itemType == db.ItemTypeTask || row.Kind == db.ItemTypeTask || row.ExternalRun != nil ||
		row.PlanID != "" || row.Origin != "" || row.PartOf != "" || len(row.After) > 0 || row.WaitingKind != ""
	personal := !task || captured || itemType == db.ItemTypePersonal || row.DueAt != nil || row.DueDate != nil ||
		row.RemindAt != nil || row.Priority != ""
	return TodoClass{personal: personal, task: task, row: row}
}

type todoExecutionReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func PersonalTodoExecution(ctx context.Context, store platform.Store, ids []string) (map[string]bool, error) {
	if reader, ok := store.(todoExecutionReader); ok {
		return todoExecutionIDs(ctx, reader, ids)
	}
	reader, ok := store.(interface {
		ListTodoRepositories(context.Context, []string) (map[string][]repository.TaskRepository, error)
	})
	if !ok {
		return nil, nil
	}
	repos, err := reader.ListTodoRepositories(ctx, ids)
	if err != nil {
		return nil, err
	}
	work := make(map[string]bool, len(repos))
	for id, bindings := range repos {
		work[id] = len(bindings) > 0
	}
	return work, nil
}

func todoExecutionIDs(ctx context.Context, reader todoExecutionReader, ids []string) (map[string]bool, error) {
	var found []string
	err := reader.QueryRow(ctx, `SELECT ARRAY(
		SELECT todo_id FROM todo_agents WHERE todo_id = ANY($1)
		UNION SELECT todo_id FROM task_brief_todos WHERE todo_id = ANY($1)
		UNION SELECT todo_id FROM todo_supervision WHERE todo_id = ANY($1) AND (btrim(supervisor) <> '' OR done_when <> '[]')
		UNION SELECT todo_id FROM todo_repository_sets WHERE todo_id = ANY($1) AND repositories <> '[]'
		UNION SELECT task_id FROM task_links WHERE task_id = ANY($1) AND state = $2
			AND NOT (kind = $3 AND external_ref = task_id)
	)`, ids, db.TaskLinkStateConfirmed, db.PersonalTodoLinkKind).Scan(&found)
	if err != nil {
		return nil, err
	}
	work := make(map[string]bool, len(found))
	for _, id := range found {
		work[id] = true
	}
	return work, nil
}

// PersonalFieldsSnapshot encodes one pt_items capture as a non-nil map so absent rows still bypass re-reads.
func PersonalFieldsSnapshot(id string, fields db.PersonalTodoFields, ok bool) map[string]db.PersonalTodoFields {
	out := map[string]db.PersonalTodoFields{}
	if ok {
		out[id] = fields
	}
	return out
}

// CapturePersonalFields reads pt_items under the caller's in-memory write lock when no DB transaction ran.
func CapturePersonalFields(ctx context.Context, store db.PersonalTodoStore, id string, fn func(db.PersonalTodoFields, bool)) error {
	if fn == nil || store == nil {
		return nil
	}
	captured, err := store.PersonalTodoDetails(ctx, []string{id})
	if err != nil {
		return err
	}
	fields, ok := captured[id]
	fn(fields, ok)
	return nil
}

// PersonalTodoInputs fetches personal details (unless pre-captured in snapshot) and task-execution flags.
func PersonalTodoInputs(ctx context.Context, store platform.Store, personal db.PersonalTodoStore, ids []string, snapshot map[string]db.PersonalTodoFields) (map[string]db.PersonalTodoFields, map[string]bool, error) {
	details := snapshot
	if details == nil && personal != nil {
		var err error
		details, err = personal.PersonalTodoDetails(ctx, ids)
		if err != nil {
			return nil, nil, err
		}
	}
	work, err := PersonalTodoExecution(ctx, store, ids)
	if err != nil {
		return nil, nil, err
	}
	return details, work, nil
}

func (class TodoClass) Project(item modapi.PersonalTodo, fields db.PersonalTodoFields) (modapi.PersonalTodo, error) {
	item.ScheduleOnly = class.task
	// Provenance markers the legacy /todos row carried; the checklist projection must not drop them for extensions.
	item.StateRevision = class.row.StateRevision
	item.DirectionID = wireids.ConversationID(class.row.DirectionID)
	item.OwnerRequested = class.row.OwnerRequested
	item.InboxItem = wireids.InboxItemID(class.row.InboxItem)
	item.SplitFrom = assistantwire.TaskID(class.row.SplitFrom)
	item.MergedInto = assistantwire.TaskID(class.row.MergedInto)
	item.Kind = assistantwire.CoreTaskKind(class.row.Kind)
	if len(fields.Checklist) > 0 {
		if err := json.Unmarshal(fields.Checklist, &item.Checklist); err != nil {
			return modapi.PersonalTodo{}, err
		}
	}
	if len(fields.Handoffs) > 0 {
		if err := json.Unmarshal(fields.Handoffs, &item.Handoffs); err != nil {
			return modapi.PersonalTodo{}, err
		}
	}
	item.Section = fields.Section
	var err error
	item.MaterialReceipts, err = PersonalTodoMaterials(item.Title, item.Notes, fields.MaterialReceipts)
	return item, err
}
