package assistant

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Task Workspace host forwards to-do, plan, ask and repository reads to the root Service without adding state.

// taskWorkspaceOf makes the stateless read component for a Service, including a test's literal Service.
func taskWorkspaceOf(s *Service) *workspace.Component {
	return workspace.New(taskWorkspaceHost{s, s, s})
}
func (s *Service) todoCausalTraceRoutes() { taskWorkspaceOf(s).CausalTraceRoutes() }
func (s *Service) todoJourneyRoutes()     { taskWorkspaceOf(s).JourneyRoutes() }
func (s *Service) todoMergeTrainRoutes()  { taskWorkspaceOf(s).MergeTrainRoutes() }

// taskWorkspaceHost forwards the read Host to its root Service (platform_host.go describes the field).
type taskWorkspaceHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ workspace.Host = taskWorkspaceHost{}

func (h taskWorkspaceHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}
func (h taskWorkspaceHost) LoadTodoInventory(ctx context.Context) (bool, error) {
	return h.s.loadTodoInventory(ctx)
}
func (h taskWorkspaceHost) TodosUnavailable() error { return errTodosUnavailable }
func (h taskWorkspaceHost) TodosHidden(ctx context.Context, ids []string, read map[[2]string]proto.Session) map[string]bool {
	return h.s.todosHidden(ctx, ids, read)
}
func (h taskWorkspaceHost) TodoViewNow() time.Time { return h.s.todoViewNow() }
func (h taskWorkspaceHost) ListTodoBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	return h.s.listTodoBlockers(ctx, id)
}
func (h taskWorkspaceHost) RunSessions(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
	return h.s.todoRunSessions(ctx, machine, want)
}

type mergeTrainTiming struct {
	QueuedAt time.Time `json:"queued_at"`
	LeftAt   time.Time `json:"left_at,omitzero"`
}

// noteMergeTrainObservation keeps first-observed and terminal times for the legacy read endpoint.
func (st *todoStage) noteMergeTrainObservation(status TodoPRStatus, previous *TodoPRStatus, now time.Time) {
	_, _, prURL, ok := mergetrain.ParsePRURL(status.URL)
	if !ok {
		return
	}
	timing := st.MergeTrain[prURL]
	switch status.State {
	case "open":
		if !timing.QueuedAt.IsZero() && timing.LeftAt.IsZero() {
			return
		}
		timing = mergeTrainTiming{QueuedAt: now}
		if previous != nil && previous.State == "open" && !previous.CheckedAt.IsZero() {
			timing.QueuedAt = previous.CheckedAt
		}
	case "merged", "closed":
		if timing.QueuedAt.IsZero() && previous != nil && previous.State == "open" {
			timing.QueuedAt = previous.CheckedAt
		}
		if timing.QueuedAt.IsZero() || !timing.LeftAt.IsZero() {
			return
		}
		timing.LeftAt = now
	default:
		return
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	if st.MergeTrain == nil {
		st.MergeTrain = make(map[string]mergeTrainTiming)
	}
	st.MergeTrain[prURL] = timing
}

func (st *todoStage) pruneMergeTrain() {
	if len(st.MergeTrain) == 0 {
		return
	}
	kept := make(map[string]bool, len(st.PRs)+1)
	for _, ref := range append([]string{st.PR}, st.PRs...) {
		if _, _, url, ok := mergetrain.ParsePRURL(ref); ok {
			kept[url] = true
		}
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	maps.DeleteFunc(st.MergeTrain, func(url string, _ mergeTrainTiming) bool { return !kept[url] })
}

type mergeTrainTodo struct{ t Todo }

func (m mergeTrainTodo) ID() string { return m.t.ID }

func (m mergeTrainTodo) Entries(excluded map[string]bool) []mergetrain.Entry {
	return mergeTrainTaskEntries(m.t, excluded)
}
func (h taskWorkspaceHost) MergeTrainTasks() []workspace.MergeTrainTask {
	s := h.s
	s.todos.mu.RLock()
	var todos []workspace.MergeTrainTask
	for _, todo := range s.todos.todos {
		if todo.DoneAt == nil && !todo.Cancelled() && (todo.PRStatus != nil || len(todo.OtherPRs) > 0) {
			todos = append(todos, mergeTrainTodo{copyTodoLocked(todo)})
		}
	}
	s.todos.mu.RUnlock()
	return todos
}
func (h taskWorkspaceHost) PRExclusions(ctx context.Context, ids []string) (map[string]map[string]bool, error) {
	s := h.s
	out := make(map[string]map[string]bool)
	if len(ids) == 0 {
		return out, nil
	}
	if batch, ok := s.store().(todoRepositoryBatchStore); ok {
		bindings, err := batch.ListTodoRepositories(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, rows := range bindings {
			out[id] = repository.ExcludedPRKeys(rows, nil, normalizePRKey)
		}
		return out, nil
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, id := range ids {
			rows, err := s.todoRepositoryBindings(ctx, id)
			if err != nil {
				return nil, err
			}
			out[id] = repository.ExcludedPRKeys(rows, nil, normalizePRKey)
		}
	}
	return out, nil
}

func mergeTrainTaskEntries(todo Todo, excluded map[string]bool) []mergetrain.Entry {
	var entries []mergetrain.Entry
	add := func(status TodoPRStatus) {
		if status.State != "open" || excluded[normalizePRKey(status.URL)] {
			return
		}
		repo, number, pr, ok := mergetrain.ParsePRURL(status.URL)
		if !ok {
			return
		}
		queuedAt := todo.mergeTrain[pr].QueuedAt
		if queuedAt.IsZero() {
			queuedAt = status.CheckedAt
			if queuedAt.IsZero() {
				queuedAt = todo.CreatedAt
			}
		}
		entries = append(entries, mergetrain.Entry{TodoID: todo.ID, RepoKey: repo, PRNumber: number, PRURL: pr, QueuedAt: queuedAt,
			Approved:    strings.EqualFold(status.Review, "approved") && !status.Draft,
			ChecksGreen: strings.EqualFold(status.Checks, "success") && !status.Draft && !status.Conflicts,
			Conflicts:   status.Conflicts, HeadOID: status.HeadOID, CheckedAt: status.CheckedAt})
	}
	if todo.PRStatus != nil {
		add(*todo.PRStatus)
	}
	for _, status := range todo.OtherPRs {
		add(status)
	}
	return entries
}

type journeyTodo struct {
	t             Todo
	categoryKnown bool
}

func (j journeyTodo) ID() string    { return j.t.ID }
func (j journeyTodo) Title() string { return j.t.Title }
func (j journeyTodo) DTO() any {
	return struct {
		Todo
		CategoryKnown bool `json:"category_known"`
	}{j.t, j.categoryKnown}
}

// todoJourneyInput builds a journey snapshot, with lifecycle and graph when lifecycleAndGraph and visible neighbors when extension.
func (s *Service) todoJourneyInput(ctx context.Context, todo Todo, lifecycleAndGraph, extension bool) (journey.Input, error) {
	return taskWorkspaceOf(s).JourneyInput(ctx, journeyTodo{t: todo}, lifecycleAndGraph, extension)
}
func (h taskWorkspaceHost) TaskNow(ctx context.Context, id string, full bool) (workspace.TraceTask, bool, error) {
	if !full {
		todo, ok := h.s.todoNow(id)
		return journeyTodo{t: todo}, ok, nil
	}
	todo, ok, err := h.s.todo(ctx, id)
	if !ok || err != nil {
		return nil, ok, err
	}
	todo.Supervision = todo.Supervision.view()
	projectCriterionReviews(&todo)
	todo.Delivery = currentDelivery(todo)
	categoryKnown := h.s.decorateTodoCategory(ctx, &todo)
	return journeyTodo{t: h.s.withBrief(todo), categoryKnown: categoryKnown}, true, nil
}
func (h taskWorkspaceHost) QueueOf(ctx context.Context, id string) []journey.QueueItem {
	var out []journey.QueueItem
	for _, plan := range h.s.queueCandidatePlans(ctx) {
		if plan == nil {
			continue
		}
		for i, task := range plan.Tasks {
			if task.TodoID != id || task.Queue == nil {
				continue
			}
			out = append(out, journey.QueueItem{PlanID: assistantwire.TodoJourneyID(plan.ID), PlanUpdatedAt: plan.UpdatedAt, TaskIndex: i, TodoID: assistantwire.TodoJourneyID(task.TodoID),
				Queue: &journey.Queue{Key: task.Queue.Key, Reason: task.Queue.Reason, QueuedAt: task.Queue.QueuedAt, Blockers: slices.Clone(task.Queue.Blockers)}})
		}
	}
	return out
}

// todoOf reads a host-provided journeyTodo directly, else the current book copy.
func (h taskWorkspaceHost) todoOf(task workspace.TraceTask) (Todo, bool) {
	if j, ok := task.(journeyTodo); ok {
		return j.t, true
	}
	return h.s.todoNow(task.ID())
}

// AskWaiting preserves the next-action wait and returns full answerable details only when asked; known covers both ask stores.
func (h taskWorkspaceHost) AskWaiting(ctx context.Context, task workspace.TraceTask, full bool) (bool, time.Time, *assistantwire.TodoStoryPendingDecision, bool) {
	todo, ok := h.todoOf(task)
	if !ok {
		return false, time.Time{}, nil, full
	}
	s := h.s
	ask, readable, found := s.askCopyReadable(todo.ID)
	question, questionFound, questionErr := askround.FindAskTodoRecordChecked(ctx, s, &s.askTodos, todo.ID)
	waiting, since := false, time.Time{}
	if found && (decisionOpen(&ask, todo) || ask.Conclusion && ask.Outcome == outcomeCannot && ask.AcceptedAt.IsZero() && todo.DoneAt == nil && !acceptAskStale(&ask, todo) && ask.RecheckAt.IsZero() && !ownerDecisionReturned(todo.Supervision) || answerBlocked(&ask) && todo.DoneAt == nil && !acceptAskStale(&ask, todo) || s.outsideBackingPending(todo.ID)) {
		waiting, since = true, ask.AskedAt
	}
	if !waiting && questionErr == nil && questionFound && todo.DoneAt == nil && !question.ByDefault && question.AnsweredAt.IsZero() && question.DroppedAt.IsZero() && !question.Held(time.Now()) {
		waiting, since = true, question.AskedAt
	}
	var pending *assistantwire.TodoStoryPendingDecision
	if full && waiting {
		pending = journey.PendingDecision(s.todoAsksInZone(ctx, s.location(ctx), map[string]bool{todo.ID: true})[todo.ID])
	}
	known := full && readable && questionErr == nil && (!waiting || pending != nil || todo.DoneAt != nil)
	return waiting, since, pending, known
}

func (h taskWorkspaceHost) Neighbors(task workspace.TraceTask) []workspace.TraceTask {
	todo, ok := h.todoOf(task)
	if !ok {
		return nil
	}
	neighbors := h.todoJourneyNeighbors(todo)
	out := make([]workspace.TraceTask, len(neighbors))
	for i, neighbor := range neighbors {
		out[i] = journeyTodo{t: neighbor}
	}
	return out
}

func (h taskWorkspaceHost) todoJourneyNeighbors(todo Todo) []Todo {
	s := h.s
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	ids := map[string]bool{}
	for _, id := range append(slices.Clone(todo.After), todo.PartOf, todo.SplitFrom, todo.MergedInto) {
		if id != "" {
			ids[id] = true
		}
	}
	for id, other := range s.todos.todos {
		if id == todo.ID {
			continue
		}
		if other.PartOf == todo.ID || other.SplitFrom == todo.ID || other.MergedInto == todo.ID || slices.Contains(other.After, todo.ID) {
			ids[id] = true
		}
	}
	out := make([]Todo, 0, len(ids))
	for id := range ids {
		if neighbor := s.todos.todos[id]; neighbor != nil {
			out = append(out, copyTodoLocked(neighbor))
		}
	}
	slices.SortFunc(out, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	return out
}
