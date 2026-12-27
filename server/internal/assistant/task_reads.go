package assistant

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskReadProjection struct {
	historical   bool
	summary      assistantwire.TaskSummary
	view         assistantwire.TodoSummary
	wait         *assistantwire.TodoWait
	nextChangeAt time.Time
	fingerprint  [32]byte
	listed, own  bool // in this list; a concern or a question of the owner's, which a list without owner rows may leave out
}

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoRoundsHandler, s.todoImageHandler(writeTaskNotFound), s.taskItemWindow)
}

func (s *Service) taskItemWindow(next http.HandlerFunc) http.HandlerFunc {
	return routes.ItemWindow(s.todos.window.Pin, s.ensureTodosLoaded, s.todos.window.Ensure, errTodosUnavailable)(next)
}

func (s *Service) tasksKernelEnabled(context.Context) bool { return true }

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskListProjection(ctx context.Context, cfg Settings) ([]listedTodo, todoProjection, error) {
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return nil, todoProjection{}, err
	}
	directions := s.todoDirectionLabels(ctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	s.populateTodoEffectiveDirections(rows, directions)
	now := s.todoViewNow()
	p := s.projectTodoReads(ctx, rows, now, s.todoSupersededFor(rows, now), cfg, false, false)
	if p.err != nil {
		return nil, todoProjection{}, p.err
	}
	applyTodoProjection(rows, p)
	p.historicalEvidence = historicalRows(rows)
	tasks := rows[:0]
	for i, row := range rows {
		if p.tasks[i].listed {
			tasks = append(tasks, row)
		}
	}
	return tasks, p, nil
}

func taskConversationFields(row listedTodo) (string, string, string, string, string, string, string) {
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	return row.ID, row.Origin, row.ConversationID, supervisor, row.DirectionID, row.EffectiveDirectionID, row.PartOf
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	ctx, role := ownerReadCloseCtx(assistantwire.WithOwnerRows(r.Context(), page.OwnerRows()), r), r.Header.Get(RoleHeader)
	ctx = todolist.WithTaskListDigest(ctx)
	ext, wantCards := role == roleExtension, fullRole(r) && page.Cards()
	var partial bool
	moves := s.tview.moves.Load() // before the kept list is checked: a build is given the runs that the check has read
	build := func(ctx context.Context) (routes.ListSnapshot, error) {
		cfg := s.todoListSettings(ctx)
		gen, writes := s.todoViewGen(), s.trevision.writes.Load()
		if !page.NeedsColdDetails() {
			ctx = records.WithHeaderOnly(ctx)
		}
		rows, p, err := s.readTaskListProjection(ctx, cfg)
		if err != nil {
			return routes.ListSnapshot{}, err
		}
		var revision string
		if ext {
			if rows, partial, err = s.extensionRows(ctx, rows, p); err != nil || partial {
				return routes.ListSnapshot{}, err
			}
		} else {
			if s.todoViewsSeen(gen, writes, p, nil) {
				s.todoViewDiffers()
			}
			var cacheable bool
			if revision, cacheable = s.taskListRevision(ctx, cfg, p, writes, moves); !cacheable {
				rejectTodoListCache(ctx)
			} else {
				observeTodoListInput(ctx, revision, func(ctx context.Context) string { return s.currentTaskRevision(ctx, cfg, moves) })
			}
		}
		related := map[string]bool(nil)
		if conversation := page.RelatedConversationID(); conversation != "" {
			related = todolist.RelatedConversationIDs(rows, conversation, taskConversationFields)
		}
		s.todos.mu.RLock()
		hasCold := s.todos.window.Enabled() || s.todos.history.HasCold()
		s.todos.mu.RUnlock()
		shown, cardCtx := taskview.ShownTo(ext, rows, func(row listedTodo) string { return row.ID }), context.WithoutCancel(ctx)
		return routes.BuildSnapshot(rows, revision, page.NeedsColdDetails() || !hasCold, fullRole(r), wantCards,
			func(row listedTodo) bool { return related == nil || related[row.ID] },
			func(row listedTodo) (assistantwire.TaskSummary, string, string) {
				return shown(*row.taskSummary), row.Title, row.Notes
			},
			taskview.Count,
			func(row listedTodo) (any, any) { return s.waitingCard(cardCtx, row) },
		), nil
	}
	var snapshot routes.ListSnapshot
	pinnedToken, pin := "", (func(routes.ListSnapshot) string)(nil)
	if role != "" && role != roleFull {
		snapshot, err = build(ctx)
	} else {
		snapshot, pinnedToken, pin, err = s.todoListResponses.tasks.ReadOrCursor(ctx, s.todoListSource(ctx), page.CursorSnapshot(), page.BaseCacheKey(),
			func(snap routes.ListSnapshot) bool { return !page.NeedsColdDetails() || snap.HasFullNotes() },
			routes.ListSnapshot.DedupKey, routes.ListSnapshot.SizeBytes, build)
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if partial {
		taskRefusal().Refuse(w, false, true, nil)
		return
	}
	routes.ServeListPageWithPin(w, r, page, snapshot, pinnedToken, pin)
}

// currentTaskRevision is the revision of the task list as last worked out. A change of the runs that waits to be looked at
// (todoViewSettle) leaves it unknown, but not for a list built after that change: moves is tview's count of them before
// anything was read for that list.
func (s *Service) currentTaskRevision(ctx context.Context, cfg Settings, moves uint64) string {
	b := &s.tview
	b.mu.Lock()
	writes := s.trevision.writes.Load()
	views := make([][32]byte, 0, len(b.listed))
	stale := b.listed == nil || (len(b.machines) != 0 || b.rechecking) && moves != b.moves.Load()
	now := b.clock()
	for _, row := range b.listed {
		if row.task == ([32]byte{}) {
			continue
		}
		views = append(views, row.task)
		if !row.taskNextChangeAt.IsZero() && !now.Before(row.taskNextChangeAt) {
			stale = true
		}
	}
	b.mu.Unlock()
	return taskview.Revision(s.trevision.id(), writes, todoRevisionPrefsOf(cfg), stale, s.todoDirectionLabels(ctx, cfg), views)
}

func (s *Service) taskListRevision(ctx context.Context, cfg Settings, p todoProjection, writes, moves uint64) (string, bool) {
	if p.taskListErr != nil {
		return "", false
	}
	views := taskview.CollectFingerprints(len(p.tasks), func(i int) (bool, [32]byte, assistantwire.TaskSummary) {
		return p.tasks[i].listed || p.tasks[i].own, p.tasks[i].fingerprint, p.tasks[i].summary // as todoViewsSeen: the lists with and without owner rows have one revision
	}, p.historical)
	tag := taskview.Revision(s.trevision.id(), writes, todoRevisionPrefsOf(cfg), false, s.todoDirectionLabels(ctx, cfg), views)
	return tag, writes == s.trevision.writes.Load() && tag == s.currentTaskRevision(ctx, cfg, moves) && writes == s.trevision.writes.Load()
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(r.Context(), cfg, 0)) // 0: the caller's list may be from before any change
}
