package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// personalTodoPort exposes checklist operations on the shared to-do book.
type personalTodoPort struct{ s *Service }

var _ modapi.PersonalTodoPort = personalTodoPort{}

// personalStore is where personal to-dos are kept; nil without a database, when all to-dos are in memory only.
func (s *Service) personalStore() db.PersonalTodoStore {
	st, _ := s.store().(db.PersonalTodoStore)
	return st
}

func (p personalTodoPort) load(ctx context.Context) error {
	if err := p.s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	return nil
}

func (p personalTodoPort) List(ctx context.Context) ([]modapi.PersonalTodo, error) {
	if err := p.load(ctx); err != nil {
		return nil, err
	}
	rows, err := p.s.todos.read(ctx, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	items, err := p.project(ctx, rows, nil)
	if err != nil {
		return nil, err
	}
	if err := p.addLinkedTasks(ctx, items); err != nil {
		if modapi.PersonalTodoExtensionScope(ctx) {
			return nil, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
		}
		return nil, err
	}
	if modapi.PersonalTodoExtensionScope(ctx) {
		return p.visibleExtensionItems(ctx, items)
	}
	return items, nil
}

func (p personalTodoPort) visibleExtensionItems(ctx context.Context, items []modapi.PersonalTodo) ([]modapi.PersonalTodo, error) {
	vs, storeErr := p.s.todoVerdictsRead(ctx, modapi.PersonalTodoVerdictIDs(items), nil, nil)
	blocked := modapi.PersonalTodoHandoffBlocked(ctx, items, p.s.unshownConversations)
	return modapi.FilterExtensionList(items, personalTodoVisibilities(vs), storeErr, blocked)
}

// personalTodoVisibilities is the explicit closed-set switch at the assistant boundary (#34745 P3).
func personalTodoVisibilities(vs map[string]todoVerdict) map[string]modapi.PersonalTodoVisibility {
	out := make(map[string]modapi.PersonalTodoVisibility, len(vs))
	for id, v := range vs {
		switch v {
		case todoShown:
			out[id] = modapi.PersonalTodoShown
		case todoHidden:
			out[id] = modapi.PersonalTodoHidden
		default:
			out[id] = modapi.PersonalTodoUntold
		}
	}
	return out
}

func (p personalTodoPort) Get(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	item, err := p.getItem(ctx, id)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	return p.finish(ctx, item)
}

func (p personalTodoPort) finish(ctx context.Context, item modapi.PersonalTodo) (modapi.PersonalTodo, error) {
	items := []modapi.PersonalTodo{item}
	if err := p.addLinkedTasks(ctx, items); err != nil {
		return modapi.PersonalTodo{}, err
	}
	return p.visiblePersonalTodo(ctx, items[0])
}

// visiblePersonalTodo applies the extension boundary after linked tasks and hand-offs were attached. Owner reads
// pass through; a hidden parent is reported as absent so Get, Create and Edit share one response path.
func (p personalTodoPort) visiblePersonalTodo(ctx context.Context, item modapi.PersonalTodo) (modapi.PersonalTodo, error) {
	if !modapi.PersonalTodoExtensionScope(ctx) {
		return item, nil
	}
	visible, err := p.visibleExtensionItems(ctx, []modapi.PersonalTodo{item})
	if err != nil || len(visible) == 0 {
		if err == nil {
			err = modapi.ErrPersonalTodoNotFound
		}
		return modapi.PersonalTodo{}, err
	}
	return visible[0], nil
}

func (p personalTodoPort) getItem(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	t, ok, err := p.s.todo(ctx, string(id))
	if err != nil {
		return modapi.PersonalTodo{}, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	if !ok {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoNotFound
	}
	return p.projectOne(ctx, t, nil)
}

func (p personalTodoPort) project(ctx context.Context, rows []Todo, snapshot map[string]db.PersonalTodoFields) ([]modapi.PersonalTodo, error) {
	out := make([]modapi.PersonalTodo, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]string, len(rows))
	for i, t := range rows {
		ids[i] = t.ID
	}
	details, work, err := taskapp.PersonalTodoInputs(ctx, p.s.store(), p.s.personalStore(), ids, snapshot)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		execution := work[t.ID] || workspaceHasTaskWork(t, false)
		if !execution {
			_, execution = p.s.briefOfTodo(t.ID)
		}
		fields, captured := details[t.ID]
		class := taskapp.ClassifyTodo(todoRowOf(t), captured, execution)
		if !class.HasPersonal() {
			continue
		}
		item, err := class.Project(personalTodoItem(t), fields)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func personalTodoMember(t Todo, task, captured bool) bool {
	return taskapp.ClassifyTodo(todoRowOf(t), captured, task).HasPersonal()
}

// addLinkedTasks projects just the linked tasks in one pass through the Core Task read model.
func (p personalTodoPort) addLinkedTasks(ctx context.Context, items []modapi.PersonalTodo) error {
	store := p.s.personalStore()
	if store == nil || len(items) == 0 {
		return nil
	}
	ids := modapi.PersonalTodoIDs(items)
	links, err := store.PersonalTodoTaskIDs(ctx, ids)
	if err != nil || len(links) == 0 {
		return err
	}
	taskIDs := modapi.PersonalTodoLinkedTaskIDSet(links)
	cfg, _ := p.s.settingsLastGood(ctx)
	rows, err := p.s.collectTodoReadRows(ctx, false, false, taskIDs, zoneOf(cfg.Timezone))
	if err != nil {
		return err
	}
	tasks := p.s.projectTodoReads(ctx, rows, p.s.todoViewNow(), nil, cfg, false, false)
	if tasks.err != nil {
		return tasks.err
	}
	byID := make(map[string]modapi.PersonalTodoLinkedTask, len(tasks.tasks))
	for _, row := range tasks.tasks {
		task := row.summary
		byID[string(task.ID)] = modapi.PersonalTodoLinkedTask{ID: task.ID, Title: task.Title, Phase: task.Phase}
	}
	for i, id := range ids {
		for _, linked := range links[id] {
			if task, ok := byID[linked]; ok {
				items[i].LinkedTasks = append(items[i].LinkedTasks, task)
			}
		}
	}
	return nil
}

func (p personalTodoPort) projectOne(ctx context.Context, t Todo, snapshot map[string]db.PersonalTodoFields) (modapi.PersonalTodo, error) {
	items, err := p.project(ctx, []Todo{t}, snapshot)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if len(items) == 0 {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoNotFound
	}
	return items[0], nil
}

func personalTodoItem(t Todo) modapi.PersonalTodo {
	return modapi.PersonalTodo{ID: modapi.PersonalTodoID(t.ID), StateRevision: t.StateRevision, Title: t.Title, Notes: t.Notes, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, DoneAt: modapi.PersonalTodoTimeOf(t.DoneAt), DueAt: modapi.PersonalTodoTimeOf(t.DueAt), DueDate: t.DueDate, RemindAt: modapi.PersonalTodoTimeOf(t.RemindAt),
		RemindedAt: modapi.PersonalTodoTimeOf(t.RemindedAt), Priority: t.Priority, SomedayUntil: modapi.PersonalTodoTimeOf(t.SomedayUntil), RestoredAt: modapi.PersonalTodoTimeOf(t.RestoredAt)}
}

func personalTodoPlan(plan modapi.PersonalTodoPlan, e *db.TodoEdit) error {
	in := todoPlanIn{DueAt: assistantwire.PlanValue(plan.DueAt.RawJSON()), DueDate: assistantwire.PlanValue(plan.DueDate.RawJSON()), RemindAt: assistantwire.PlanValue(plan.RemindAt.RawJSON()), Priority: plan.Priority}
	if err := tododir.EditPlanInput(in, e); err != nil {
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoInvalid, err)
	}
	return nil
}

func (p personalTodoPort) Create(ctx context.Context, title, notes string, plan modapi.PersonalTodoPlan) (modapi.PersonalTodo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
	}
	var edit db.TodoEdit
	if err := personalTodoPlan(plan, &edit); err != nil {
		return modapi.PersonalTodo{}, err
	}
	fields, err := taskapp.PersonalTodoDetailsEdit(plan)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodo{}, err
	}
	store := p.s.personalStore()
	if store == nil {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoUnavailable
	}
	t, err := p.s.putPersonalTodo(ctx, store, newPlannedTodo(title, notes, edit), &fields)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	p.s.categoryAfterTodoWrite(ctx, t.ID)
	p.s.todosChanged(ctx)
	return p.Get(ctx, modapi.PersonalTodoID(t.ID))
}

func (p personalTodoPort) CreateFromSource(ctx context.Context, scope string, in assistantwire.SourceTodoRequest) (assistantwire.SourceTodoReply, error) {
	row, created, err := lifecycle.StoreSourceTodo(ctx, p.s.store(), scope, in)
	switch {
	case errors.Is(err, lifecycle.ErrSourceTodoInvalid):
		return assistantwire.SourceTodoReply{}, fmt.Errorf("%w: %v", modapi.ErrPersonalTodoInvalid, err)
	case errors.Is(err, db.ErrTodoNotFound):
		return assistantwire.SourceTodoReply{}, modapi.ErrPersonalTodoSourceGone
	case err != nil:
		return assistantwire.SourceTodoReply{}, fmt.Errorf("%w: %v", modapi.ErrPersonalTodoUnavailable, err)
	}
	if err := p.s.publishSourceTodo(ctx, row); err != nil {
		return assistantwire.SourceTodoReply{}, fmt.Errorf("%w: %v", modapi.ErrPersonalTodoUnavailable, err)
	}
	return assistantwire.SourceTodoReply{TodoID: wireids.TodoID(row.ID), Created: created}, nil
}

// publishSourceTodo adds a newly claimed row to the live book and notifies list clients.
func (s *Service) publishSourceTodo(ctx context.Context, row db.TodoRow) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	current, err := s.todoDB().GetTodo(ctx, row.ID)
	if err != nil {
		return err
	}
	s.todos.mu.Lock()
	if s.todos.todos[row.ID] == nil {
		s.addTodoRowLocked(ctx, *current)
	}
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
	return nil
}

// putPersonalTodo is putNewTodo for a to-do known to be personal. Nil details store no details row.
func (s *Service) putPersonalTodo(ctx context.Context, store db.PersonalTodoStore, row db.TodoRow, details *db.PersonalTodoFieldsEdit) (Todo, error) {
	if store == nil {
		return s.putNewTodo(ctx, row)
	}
	s.setCreatedDirection(ctx, &row)
	if err := store.CreatePersonalTodo(ctx, row, details); err != nil {
		return Todo{}, err
	}
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	return s.addTodoRowLocked(ctx, row), nil
}

func (p personalTodoPort) Edit(ctx context.Context, id modapi.PersonalTodoID, in modapi.PersonalTodoEdit) (modapi.PersonalTodo, error) {
	edit := db.TodoEdit{Notes: in.Notes, Done: in.Done.DoneFlag(), ExpectedVersion: in.ExpectedVersion}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
		}
		edit.Title = &title
	}
	if err := personalTodoPlan(in.PersonalTodoPlan, &edit); err != nil {
		return modapi.PersonalTodo{}, err
	}
	fields, err := taskapp.PersonalTodoDetailsEdit(in.PersonalTodoPlan)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	hasDetails := fields.Section != nil || fields.Checklist != nil || fields.MaterialReceipts != nil
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodo{}, err
	}
	check := func(t Todo) (db.PersonalTodoStore, error) {
		item, err := p.projectOne(ctx, t, nil)
		if err != nil {
			return nil, err
		}
		if _, err := p.visiblePersonalTodo(ctx, item); err != nil {
			return nil, err
		}
		if item.ScheduleOnly && (edit.Title != nil || edit.Notes != nil || edit.Done != nil || hasDetails) {
			return nil, modapi.ErrPersonalTodoConflict
		}
		return taskapp.StoreOf(item, p.s.personalStore()), nil
	}
	if hasDetails {
		if p.s.personalStore() == nil {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoUnavailable
		}
		edit.PersonalFields = &fields
	}
	var snap map[string]db.PersonalTodoFields
	edit.OnPersonalFields = func(f db.PersonalTodoFields, ok bool) { snap = taskapp.PersonalFieldsSnapshot(string(id), f, ok) }
	updated, err := p.s.editTodoIn(ctx, string(id), edit, false, nil, check)
	if err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	item, err := p.projectOne(ctx, updated, snap)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	return p.finish(ctx, item)
}

func (p personalTodoPort) Delete(ctx context.Context, id modapi.PersonalTodoID) error {
	if err := p.load(ctx); err != nil {
		return err
	}
	err := p.s.deleteTodoIn(ctx, p.s.personalStore(), string(id), func(t Todo) error {
		item, err := p.projectOne(ctx, t, nil)
		if err == nil && item.ScheduleOnly {
			return modapi.ErrPersonalTodoConflict
		}
		return err
	})
	return personalTodoError(err)
}

func (p personalTodoPort) Someday(ctx context.Context, id modapi.PersonalTodoID, until modapi.PersonalTodoTime) (modapi.PersonalTodo, error) {
	at := db.SomedayNoDate
	if !until.IsZero() {
		at = until.Time().UTC()
		if !at.After(time.Now()) || at.After(db.SomedayNoDate) {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
		}
	}
	return p.setSomeday(ctx, id, &at)
}

func (p personalTodoPort) ClearSomeday(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	return p.setSomeday(ctx, id, nil)
}

func (p personalTodoPort) setSomeday(ctx context.Context, id modapi.PersonalTodoID, until *time.Time) (modapi.PersonalTodo, error) {
	item, err := p.getItem(ctx, id)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if _, err := p.s.setTodoSomedayIn(ctx, taskapp.StoreOf(item, p.s.personalStore()), string(id), until); err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	return p.Get(ctx, id)
}

func (p personalTodoPort) Restore(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	item, err := p.getItem(ctx, id)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if _, err := p.s.restoreTodoIn(ctx, taskapp.StoreOf(item, p.s.personalStore()), string(id)); err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	return p.Get(ctx, id)
}

func (p personalTodoPort) ImportReminders(ctx context.Context, items []modapi.ImportedReminder) (modapi.ReminderImportResult, error) {
	if len(items) > importBatchMax {
		return modapi.ReminderImportResult{}, modapi.ErrPersonalTodoInvalid
	}
	if err := p.load(ctx); err != nil {
		return modapi.ReminderImportResult{}, err
	}
	imports := make([]importedReminder, len(items))
	for i, item := range items {
		imports[i] = importedReminder{ExternalID: string(item.ExternalID), Title: item.Title, Notes: item.Notes, DueAt: item.DueAt.RawJSON(), DueDate: item.DueDate.RawJSON()}
	}
	out, err := p.s.importReminders(ctx, imports)
	if _, ok := errors.AsType[*badImport](err); ok {
		err = fmt.Errorf("%w: %w", modapi.ErrPersonalTodoInvalid, err)
	}
	return modapi.ReminderImportResult(out), err
}

func (p personalTodoPort) Location(ctx context.Context) *time.Location { return p.s.location(ctx) }

func personalTodoError(err error) error {
	return taskapp.PersonalTodoError(err, errOutsideDecisionPending)
}
