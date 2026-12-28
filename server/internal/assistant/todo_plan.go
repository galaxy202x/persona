package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A todo's plan (#1683, docs/assistant/todos.md "Due date, reminder, priority"): when it is due (a moment, or a day in the
// user's time zone), when the phone is reminded of it, and its priority. The apps set them through POST / PATCH
// /api/v1/todos, the assistant through its todo_* tools (todo_tools.go). remindLoop pushes each reminder once, when it is
// due: claimed in the store first, so neither a restart nor a second manager pushes it again.

// dayLayout is how a due day is written (the API's due_date, the tools' due).
const dayLayout = "2006-01-02"

// setPlan takes the plan of row (a stored todo, or one made in memory), the project it is in (todo_project.go), when
// the owner last saw it (todo_seen.go) and their restore and Someday (todo_marks.go).
func (t *Todo) setPlan(row db.TodoRow) {
	t.DueAt, t.DueDate = row.DueAt, ""
	if row.DueDate != nil {
		t.DueDate = row.DueDate.UTC().Format(dayLayout)
	}
	t.RemindAt, t.RemindedAt, t.Priority = row.RemindAt, row.RemindedAt, row.Priority
	t.OwnerRequested, t.OwnerPriorityOverride = row.OwnerRequested, row.OwnerPriorityOverride
	t.Project = row.Project
	t.Kind = row.Kind
	t.SeenAt = row.SeenAt
	t.AutoSeenUndone = row.AutoSeenUndone
	t.RestoredAt, t.SomedayUntil = row.RestoredAt, row.SomedayUntil
	t.InboxItem = row.InboxItem
	t.PartOf, t.After = row.PartOf, slices.Clone(row.After)
	t.RequireAcceptedAfter = row.RequireAcceptedAfter
	t.Responsible = todolist.CloneResponsible(row.Responsible)
	t.Audience = row.Audience
	t.DirectionID, t.directionStored = row.DirectionID, row.DirectionStored
	t.ConversationID = row.ConversationID
	t.WaitingKind, t.WaitingOn = row.WaitingKind, row.WaitingOn
	t.SplitFrom, t.MergedInto = row.SplitFrom, row.MergedInto
	t.CoveredBy = row.CoveredBy
	t.ItemType = row.ItemType
	t.Quiet = row.Quiet
	t.StateRevision = row.StateRevision
}

// keepPlan writes t's plan, project and the owner's marks (seen, restored, Someday) into row: a row made in memory for a
// change that is not to them keeps them.
func (t *Todo) keepPlan(row *db.TodoRow) {
	row.DueAt, row.DueDate = t.DueAt, nil
	if d, err := time.Parse(dayLayout, t.DueDate); err == nil {
		row.DueDate = &d
	}
	row.RemindAt, row.RemindedAt, row.Priority = t.RemindAt, t.RemindedAt, t.Priority
	row.OwnerRequested, row.OwnerPriorityOverride = t.OwnerRequested, t.OwnerPriorityOverride
	row.Project = t.Project
	row.Kind = t.Kind
	row.SeenAt = t.SeenAt
	row.AutoSeenUndone = t.AutoSeenUndone
	row.RestoredAt, row.SomedayUntil = t.RestoredAt, t.SomedayUntil
	row.InboxItem = t.InboxItem
	row.PartOf, row.After = t.PartOf, slices.Clone(t.After)
	row.RequireAcceptedAfter = t.RequireAcceptedAfter
	row.Responsible = todolist.CloneResponsible(t.Responsible)
	row.Audience = t.Audience
	row.DirectionID, row.DirectionStored = t.DirectionID, t.directionStored
	row.ConversationID = t.ConversationID
	row.WaitingKind, row.WaitingOn = t.WaitingKind, t.WaitingOn
	row.SplitFrom, row.MergedInto = t.SplitFrom, t.MergedInto
	row.CoveredBy = t.CoveredBy
	row.ItemType = t.ItemType
	row.Quiet = t.Quiet
	row.StateRevision = t.StateRevision
}

// todoRowOf is todo t as a row (what memory has of it; the store-less PATCH changes it).
func todoRowOf(t Todo) db.TodoRow {
	row := db.TodoRow{ID: t.ID, Title: t.Title, Notes: t.Notes, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Origin: t.Origin, PlanID: t.PlanID, StartError: t.StartError, DoneBy: t.DoneBy, DoneReason: t.DoneReason,
		ReopenedAt: t.ReopenedAt, ExternalRun: cloneExternalRun(t.ExternalRun)}
	t.keepPlan(&row)
	return row
}

// dueBy is the moment todo t is due by in loc: its due_at, or the end of its due day there; false without either.
func (t Todo) dueBy(loc *time.Location) (time.Time, bool) {
	if t.DueAt != nil {
		return *t.DueAt, true
	}
	if d, err := time.ParseInLocation(dayLayout, t.DueDate, loc); err == nil {
		return d.AddDate(0, 0, 1).Add(-time.Second), true
	}
	return time.Time{}, false
}

// overdue: t is open and its due moment has passed.
func (t Todo) overdue(now time.Time, loc *time.Location) bool {
	by, ok := t.dueBy(loc)
	return ok && t.DoneAt == nil && !now.Before(by)
}

// dueText is t's due date as the user reads it ("" without one): "11-12 18:00" or the day "11-12".
func (t Todo) dueText(loc *time.Location) string {
	if t.DueAt != nil {
		return t.DueAt.In(loc).Format("01-02 15:04")
	}
	if d, err := time.Parse(dayLayout, t.DueDate); err == nil {
		return d.Format("01-02")
	}
	return ""
}

// todoPlanIn is the wire shape of a POST or PATCH plan; parsing and the Core Task write-boundary checks live in
// tododir so the root package keeps shrinking.
type todoPlanIn = assistantwire.TodoPlanInput

func todoPriority(p string) (string, error) { return tododir.Priority(p) }

// todoAudience validates an optional to-do audience: "", "human", or "autonomous" (#14619).
func todoAudience(a string) (string, error) {
	trimmed := strings.TrimSpace(a)
	if err := db.ValidateTodoAudience(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

// createPlainTodo makes a todo of the user's (no conversation, no plan of tasks) with plan's due date, reminder and
// priority, and tells the apps.
func (s *Service) createPlainTodo(ctx context.Context, title, notes string, plan db.TodoEdit, bindings ...*repository.CreateBindings) (Todo, error) {
	return s.createPlainTodoWithImages(ctx, title, notes, plan, false, nil, bindings...)
}

func (s *Service) createPlainTodoWithImages(ctx context.Context, title, notes string, plan db.TodoEdit, ownerRequested bool, images []db.TodoImage, bindings ...*repository.CreateBindings) (Todo, error) {
	return s.createTodoFromWithImages(ctx, title, notes, "", plan, ownerRequested, images, bindings...)
}

// createTodoFrom is createPlainTodo for a to-do made from an Inbox row (#6480): inboxItem is that row's id, "" for none.
func (s *Service) createTodoFrom(ctx context.Context, title, notes, inboxItem string, plan db.TodoEdit, bindings ...*repository.CreateBindings) (Todo, error) {
	return s.createTodoFromWithImages(ctx, title, notes, inboxItem, plan, false, nil, bindings...)
}

func (s *Service) createTodoFromWithImages(ctx context.Context, title, notes, inboxItem string, plan db.TodoEdit, ownerRequested bool, images []db.TodoImage, bindings ...*repository.CreateBindings) (Todo, error) {
	row := newPlannedTodo(title, notes, plan)
	row.InboxItem, row.Images, row.OwnerRequested = inboxItem, images, ownerRequested
	return s.insertTodo(ctx, row, bindings...)
}

func newPlannedTodo(title, notes string, plan db.TodoEdit) db.TodoRow {
	return lifecycle.PlannedTodo("todo_"+randomHex(8), title, notes, plan, time.Now().UTC())
}

// createDirectionTodo makes a piece of leader's direction (#5846): a todo with plan's due date, reminder, priority and
// project, opened by the leader and supervised by it, with no agent and no done_when, as a Lark topic opens one
// (the lark module's thread_open.go). So the direction tree lists it under that direction (as not started until an agent works on
// it, direction_tree.go), and task_plan's todo_id can run an agent on it later instead of opening a second todo.
func (s *Service) createDirectionTodo(ctx context.Context, leader, title, notes string, plan db.TodoEdit, bindings ...*repository.CreateBindings) (Todo, error) {
	t, err := s.createPieceTodo(ctx, leader, title, notes, plan, bindings...)
	if err != nil {
		return Todo{}, err
	}
	return s.assignNewDirectionTodo(ctx, t)
}

func (s *Service) assignNewDirectionTodo(ctx context.Context, t Todo) (Todo, error) {
	if err := s.superviseTodo(ctx, t.ID, t.Origin, nil, 0); err != nil {
		if rerr := s.removeTodoRollback(context.WithoutCancel(ctx), t.ID); rerr != nil {
			s.logf("todo %s: take back after supervision failure: %v", t.ID, rerr)
		}
		return Todo{}, err
	}
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	return t, nil
}

// createPieceTodo makes a piece of a request that conversation will hand out itself (todo_pieces.go): a to-do with
// plan's links, opened by that conversation, with no agent, so that its task_plan's todo_id can run an Agent on it when
// its turn comes (reusableTodo) instead of opening a second to-do. Unlike a leader's piece (createDirectionTodo) it is
// not supervised until an Agent works on it: the plan that starts it sets that up.
func (s *Service) createPieceTodo(ctx context.Context, conversation, title, notes string, plan db.TodoEdit, bindings ...*repository.CreateBindings) (Todo, error) {
	row := newPlannedTodo(title, notes, plan)
	row.Origin, row.Quiet, row.ItemType = conversation, s.quietTask(ctx, conversation), tododir.CreatedItemType(row.ItemType, conversation, "")
	return s.insertTodo(ctx, row, bindings...)
}

// editTodo makes edit e to todo id as the user's PATCH does: stored, put into memory, the apps and the hub told; a
// todo it closes has its outcome recorded and a question's to-do answered as dropped. db.ErrTodoNotFound when it is not
// there.
func (s *Service) editTodo(ctx context.Context, id string, e db.TodoEdit) (Todo, error) {
	return s.editTodoWithCloseActivity(ctx, id, e, false)
}

func (s *Service) editTodoWithCloseActivity(ctx context.Context, id string, e db.TodoEdit, checkActivity bool) (Todo, error) {
	return s.editTodoWithBlockers(ctx, id, e, checkActivity, todoBlockerBindings{})
}

func (s *Service) editTodoWithBlockers(ctx context.Context, id string, e db.TodoEdit, checkActivity bool, blockers todoBlockerBindings) (Todo, error) {
	return s.editTodoChecked(ctx, id, e, checkActivity, blockers, nil)
}

// editTodoChecked runs an entry point's restriction against the current row while the ledger writer is held.
func (s *Service) editTodoChecked(ctx context.Context, id string, e db.TodoEdit, checkActivity bool, blockers todoBlockerBindings, check func(Todo) error) (Todo, error) {
	return s.editTodoIn(ctx, id, e, checkActivity, blockers, taskapp.SharedEditCheck(check))
}

// editTodoIn is editTodoChecked whose check also names the store of a to-do it found personal; nil otherwise.
func (s *Service) editTodoIn(ctx context.Context, id string, e db.TodoEdit, checkActivity bool, blockers todoBlockerBindings, check func(Todo) (db.PersonalTodoStore, error)) (Todo, error) {
	if e.Audience != nil {
		if err := db.ValidateTodoAudience(*e.Audience); err != nil {
			return Todo{}, err
		}
	}
	if e.ItemType != nil {
		if err := db.ValidateTodoItemType(strings.TrimSpace(*e.ItemType)); err != nil {
			return Todo{}, err
		}
	}
	defer s.todos.window.Pin()()
	if err := s.todos.warm(ctx, id); err != nil {
		return Todo{}, err
	}
	cur, ok := s.todoNow(id)
	if !ok {
		return Todo{}, db.ErrTodoNotFound
	}
	if err := taskapp.ValidateWaitingEdit(cur.WaitingKind, cur.WaitingOn, e); err != nil {
		return Todo{}, err
	}
	if e.Done != nil && *e.Done && !cur.closedForGood() && !lifecycleapi.HasOwnerOutsideWithdraw(ctx) && s.outsideBackingPending(id) {
		return Todo{}, errOutsideDecisionPending
	}
	if cur.isConcern() && cur.DoneAt == nil && e.Done != nil && *e.Done {
		return Todo{}, db.ErrConcernUnreported // only its report closes it (concerns.go); the store checks it again
	}
	links := e.PartOf != nil || e.After != nil || e.RequireAcceptedAfter != nil
	if f := s.pieceWriteHook; links && f != nil {
		f(id)
	}
	if f := s.editWriteHook; f != nil {
		f(id)
	}
	reopening := e.Done != nil && !*e.Done
	var fencedSessions [][2]string
	if reopening {
		fencedSessions = todoProtectedSessions(cur, e.Responsible)
	} else if e.SetResponsible && e.Responsible != nil && e.Responsible.Kind == db.ResponsibleSession && e.Responsible.SessionID != "" {
		fencedSessions = [][2]string{{e.Responsible.MachineID, e.Responsible.SessionID}}
	}
	var staleChecked []TodoAgent
	var staleGone bool
	if e.Done != nil && *e.Done && !cur.closedForGood() {
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, cur)
	}
	var ow *ownerOutsideWithdrawal
	if e.Done != nil && *e.Done && !cur.closedForGood() && !cur.isConcern() && lifecycleapi.HasOwnerOutsideWithdraw(ctx) {
		var err error
		if ow, err = s.beginOwnerOutsideWithdraw(ctx, id); err != nil {
			return Todo{}, err
		}
		defer ow.release()
	}
	// The idle-close fence is checked with the to-do writer held. Waiting releases it before taking the ledger
	// writer, so terminal review and guarded park can still enter in to-do → ledger order.
	if err := s.lockTodoWritingForSessions(ctx, fencedSessions); err != nil {
		return Todo{}, err
	}
	if reopening {
		s.supervise.writeMu.Lock()
	}
	unlock := func() {
		if reopening {
			s.supervise.writeMu.Unlock()
		}
		s.todos.writing.Unlock()
	}
	var personal db.PersonalTodoStore
	if check != nil {
		current, ok := s.todoNow(id)
		if !ok {
			unlock()
			return Todo{}, db.ErrTodoNotFound
		}
		var err error
		if personal, err = check(current); err != nil {
			unlock()
			return Todo{}, err
		}
	}
	if e.Done != nil && *e.Done {
		if current, ok := s.todoNow(id); ok && !current.closedForGood() {
			if err := s.investigationCloseErrorWithProbe(ctx, current, staleChecked, staleGone); err != nil {
				unlock()
				return Todo{}, err
			}
		}
	}
	if links {
		// Checked again with the graph held still: a write since the caller's check may have changed the request
		// (todo_pieces.go). A *pieceError when it no longer holds.
		l, err := s.recheckPieces(id, e)
		if err != nil {
			unlock()
			return Todo{}, err
		}
		e.PartOf, e.After = l.PartOf, l.After
	}
	now := time.Now().UTC()
	var closeGuard func(Todo) error
	if e.Done != nil && *e.Done {
		evalClose := func(live Todo, allowForceSet bool) error {
			forcedReason, forced, err := evalManualClose(ctx, s, id, live, checkActivity)
			if err != nil || !forced {
				return err
			}
			if allowForceSet {
				e.DoneReason = &forcedReason
				ctx = ownerPressedClose(ctx, live)
				return nil
			}
			if e.DoneReason == nil {
				return db.ErrTodoStateConflict
			}
			return nil
		}
		closeGuard = func(live Todo) error { return evalClose(live, false) }
		e.CloseGuard = func() error {
			if live, ok := s.todoNow(id); ok {
				return closeGuard(live)
			}
			return db.ErrTodoNotFound
		}
		if live, ok := s.todoNow(id); !ok {
			unlock()
			return Todo{}, db.ErrTodoNotFound
		} else if err := evalClose(live, true); err != nil {
			unlock()
			return Todo{}, err
		}
	}
	if ow != nil && ow.pending {
		live, ok := s.todoNow(id)
		if !ok {
			unlock()
			return Todo{}, db.ErrTodoNotFound
		}
		if err := e.CheckRevision(live.UpdatedAt); err != nil {
			unlock()
			return Todo{}, err
		}
		if err := lifecycleapi.CheckPreWithdrawCAS(s.todoDB() != nil, e.ExpectedVersion, live.StateRevision); err != nil {
			unlock()
			return Todo{}, err
		}
		if err := ow.commit(ctx); err != nil {
			unlock()
			return Todo{}, err
		}
	}
	var categoryBefore Todo
	if e.Title != nil || e.Project != nil {
		categoryBefore, _ = s.todoNow(id)
	}
	var row *db.TodoRow
	if st := s.todoDB(); st != nil {
		var err error
		if links || len(blockers) > 0 || reopening {
			row, err = s.editTodoAndBlockers(ctx, personal, id, e, blockers, now)
		} else if personal != nil {
			row, err = personal.EditPersonalTodo(ctx, id, e, now)
		} else {
			row, err = st.EditTodo(ctx, id, e, now)
		}
		if err != nil {
			ow.rollback(ctx)
			unlock()
			return Todo{}, err
		}
	} else {
		// as the writes before this one left it, not as it was before the lock; deleted since: not there (never made
		// again from the copy read before the lock)
		base, ok := s.todoNow(id)
		if !ok {
			ow.rollback(ctx)
			unlock()
			return Todo{}, db.ErrTodoNotFound
		}
		if err := e.CheckRevision(base.UpdatedAt); err != nil {
			ow.rollback(ctx)
			unlock()
			return Todo{}, err
		}
		if err := db.CheckExpectedVersion(e.ExpectedVersion, base.StateRevision); err != nil {
			ow.rollback(ctx)
			unlock()
			return Todo{}, err
		}
		r := todoRowOf(base)
		e.Apply(&r, now)
		r.StateRevision++
		edges, _ := s.store().(topology.Edges)
		if err := blockers.write(ctx, edges, id, e.After, now); err != nil {
			ow.rollback(ctx)
			unlock()
			return Todo{}, err
		}
		if err := taskapp.CapturePersonalFields(ctx, s.personalStore(), id, e.OnPersonalFields); err != nil {
			ow.rollback(ctx)
			unlock()
			return Todo{}, err
		}
		row = &r
	}
	var hold error
	var wasOpen, wasTerminal bool
	beforeWrite := func(live *Todo) bool {
		wasOpen, wasTerminal = live.DoneAt == nil, live.closedForGood()
		if closeGuard != nil && s.todoDB() == nil {
			hold = closeGuard(*live)
		}
		if hold == nil && e.Origin != nil {
			live.Origin = row.Origin
		}
		return hold == nil
	}
	out, doneKeys, applied := s.setTodoRow(id, *row, beforeWrite)
	if hold != nil {
		ow.rollback(ctx)
		unlock()
		return Todo{}, hold
	}
	unlock()
	ow.release()
	ow.notify(ctx)
	if applied {
		if categoryBefore.ID != "" && (categoryBefore.Title != out.Title || categoryBefore.Project != out.Project) {
			s.categoryAfterTodoWrite(ctx, id)
		}
		s.todoRowSet(ctx, doneKeys)
		if reopening {
			if !wasOpen && out.DoneAt == nil {
				s.syncRolePipelineLifecycle(ctx, out, rolepipeline.TaskReviewReopened, now)
			}
			s.markRound(ctx, id, time.Time{}) // its new round starts where its links are now
		}
		if cur.failedStart() && !out.failedStart() {
			s.republishTodoPlan(ctx, cur)
			if row.DoneAt != nil {
				s.evaluateTodoAfterDependents(ctx, id)
				s.evaluateParentCloseoutForChild(ctx, id)
			}
		}
	}
	if applied && !wasTerminal && out.closedForGood() {
		s.syncRolePipelineLifecycle(ctx, out, rolepipeline.TaskReviewClosed, now)
	}
	if wasOpen && row.DoneAt != nil {
		s.afterTodoClosed(ctx, cur, out, *row, false, now)
	}
	if reopening && row.DoneAt == nil && (cur.DoneAt != nil || e.RestartWorkAt != nil ||
		row.ReopenedAt != nil && (cur.ReopenedAt == nil || !row.ReopenedAt.Equal(*cur.ReopenedAt))) {
		s.resetTodoReadyWake(ctx, id)
		s.resetParentCloseoutWake(ctx, id)
		s.clearDriftCheck(id)
		s.clearPlaceholderState(ctx, id, false)
	}
	// Unified due-commit point: every owner/API/tool/import/appointment/personal-module due edit lands here on success;
	// the hub's own estimate-derived edit carries AutoDue and stays resettable. Mark the current plan record committed.
	if e.SetDue && out.Supervision != nil && !out.overdue(time.Now(), s.location(ctx)) {
		s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
			return doc.Incidents.ForgetDeadline(id)
		})
	}
	if src, due, ok := stallpolicy.OwnerDueCommit(e.SetDue, e.AutoDue, todoDueString(out)); ok {
		if p, i, perr := s.currentPlanAssignmentIn(ctx, out, nil); perr == nil && p != nil && i >= 0 {
			_ = s.patchPlanTask(ctx, p.ID, i, func(pt *PlanTask) { pt.DueSource, pt.Due = src, due })
		}
	}
	return out, nil
}

func (s *Service) editTodoAndBlockers(ctx context.Context, personal db.PersonalTodoStore, id string, edit db.TodoEdit, blockers todoBlockerBindings, at time.Time) (*db.TodoRow, error) {
	st, ok := s.store().(topology.Store)
	if !ok {
		return nil, errors.New("to-do store does not support topology transactions")
	}
	var ids []string
	if edit.PartOf != nil {
		ids = append(ids, *edit.PartOf)
	}
	if edit.After != nil {
		ids = append(ids, (*edit.After)...)
	}
	var row *db.TodoRow
	err := topology.TransactGraph(ctx, st, at, func(w topology.Write) error {
		w = w.Personal(personal)
		var err error
		if edit.Done != nil && !*edit.Done {
			row, err = w.EditReopening(ctx, id, edit, ids)
		} else {
			if _, err := w.Lock(ctx, append(ids, id)); err != nil {
				return err
			}
			row, err = w.Edit(ctx, id, edit)
		}
		if err != nil {
			return err
		}
		return blockers.write(ctx, w, id, edit.After, at)
	})
	return row, err
}

// deleteTodo deletes todo id as the user's DELETE does; db.ErrTodoNotFound when it is not there.
func (s *Service) deleteTodo(ctx context.Context, id string) error {
	return s.deleteTodoIn(ctx, nil, id, nil)
}

// deleteTodoIn is deleteTodo after check, written through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) deleteTodoIn(ctx context.Context, personal db.PersonalTodoStore, id string, check func(Todo) error) error {
	cur, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	if s.outsideBackingPending(id) {
		return errOutsideDecisionPending
	}
	if err := s.removeTodoIn(ctx, personal, id, check, true); err != nil {
		return err
	}
	afterTodoRemoved(ctx, s, cur)
	return nil
}

func afterTodoRemoved(ctx context.Context, s *Service, cur Todo) {
	s.todoPushOver(cur.ID)
	s.clearDriftCheck(cur.ID)
	s.clearPlaceholderState(ctx, cur.ID, true)
	s.revokeCompositeOneShotsForTodo(cur.ID)
	s.askTodoClosed(context.WithoutCancel(ctx), cur.ID, cur.Title) // a question's to-do deleted unanswered (ask_todo.go)
	s.onTodoWorkspaceReleased(ctx, cur, false)
}

func evalManualClose(ctx context.Context, s *Service, id string, live Todo, checkActivity bool) (string, bool, error) {
	rec, _ := ctx.Value(stillRunningRecorderKey{}).(func(*taskCloseWork))
	return lifecycleapi.EvalManualClose(ctx, id, checkActivity,
		func(at time.Time) (*taskCloseWork, []assistantwire.TodoCloseBlocker) {
			w := s.taskCloseWorkSnapshot(live, at)
			return w, s.todoCloseBlockers(live, w, at)
		}, rec,
		func(at time.Time) error { return s.taskCloseSnapshotError(live, at) },
		func() error {
			if w := s.unconfirmedTaskClose(ctx, live); w != nil {
				return &taskCloseHoldError{todo: id, work: w}
			}
			return nil
		})
}

// ---- reminders ----

var (
	// remindIdle is how long remindLoop sleeps at most: it wakes early when the todos change.
	remindIdle = time.Minute
	// remindLate: a reminder pushed this much after its time (the manager was down) says when it was for.
	remindLate = 2 * time.Minute
)

// remindWakeup is the channel that wakes remindLoop (the todos changed).
func (b *todoBook) remindWakeup() chan struct{} {
	b.remindOnce.Do(func() { b.remindWake = make(chan struct{}, 1) })
	return b.remindWake
}

// remindSoon has remindLoop look again now.
func (s *Service) remindSoon() {
	select {
	case s.todos.remindWakeup() <- struct{}{}:
	default:
	}
}

// remindLoop pushes the todos' reminders when they are due, sleeping until the next one.
func (s *Service) remindLoop(ctx context.Context) {
	lifecycleapi.RunReminderLoop(ctx, s.todos.remindWakeup(), remindIdle,
		func() bool { return s.todoDB() != nil && s.ensureTodosLoaded(ctx) == nil || s.todosLoaded() },
		func(now time.Time) time.Time { return s.remindDue(ctx, now) })
}

// remindDue pushes the reminders due by now and returns when the next one is (zero for none). A mesh member's
// wait while the center pushes the group's (docs/server/mesh.md), as its scheduled tasks do.
func (s *Service) remindDue(ctx context.Context, now time.Time) time.Time {
	return lifecycleapi.DispatchDueReminders(now, func(visit func(string, *time.Time, *time.Time, *time.Time)) {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		for id, t := range s.todos.todos {
			visit(id, t.RemindAt, t.RemindedAt, t.DoneAt)
		}
	}, func() bool { return s.hello(ctx).Assistant.Standby }, func(id string, at time.Time) { s.remind(ctx, id, at, now) })
}

// remind pushes todo id's reminder for at, once: claimed in the store first (another manager, or this one before a
// restart, may have pushed it), marked in memory either way so it is not looked at again.
func (s *Service) remind(ctx context.Context, id string, at, now time.Time) {
	claimed := true
	if st := s.todoDB(); st != nil {
		ok, err := st.ClaimTodoReminder(ctx, id, at, now.UTC())
		if err != nil {
			s.logf("todo %s: reminder: %v", id, err) // looked at again on the next round
			return
		}
		claimed = ok
	}
	s.todos.mu.Lock()
	t, ok := s.todos.todos[id]
	if !ok || t.RemindAt == nil || !t.RemindAt.Equal(at) || t.RemindedAt != nil {
		s.todos.mu.Unlock()
		return
	}
	stamp := now.UTC()
	t.RemindedAt = &stamp
	todo := copyTodoLocked(t)
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
	if !claimed {
		return
	}
	title, body := s.reminderText(ctx, todo, at, now)
	larkTitle, larkBody := s.reminderLarkText(ctx, todo, at, now)
	set := s.settings(ctx)
	// Decided once, on the fullest copy's words, so the phone, the channels and Feishu agree.
	private, known, space := s.todoReminderPrivate(ctx, todo, larkTitle+"\n"+larkBody)
	channelTitle, channelBody := s.reminderCopyText(ctx, private, space, title, body)
	// A reminder the owner set for themself: theirs to act on, so P0 even in the hub's low-distraction mode, keyed by
	// to-do and due time (each due time rings once).
	s.push(withCard(ctx, cardTodoRemind), Notification{Subtitle: i18n.T(s.lang(ctx), "assistant-todos.remind_subtitle"), DeviceID: set.MachineID,
		SessionID: set.Main, Title: channelTitle, Body: channelBody, Level: assistantwire.LevelP0,
		RelatedKey: "todo-remind:" + id + "@" + at.UTC().Format(time.RFC3339)})
	// Only the Feishu copy gets the full notes, to-do deep link and reply context. Ordinary phone and other-channel
	// copies keep their existing short text; the content of a task from a space that redacts stays behind the generic
	// notice on every copy.
	// Feishu's copy, which carries the notes and a link, also stays behind the notice when the origin cannot be told,
	// with the notice it always had then.
	to := assistantwire.SessionRef{MachineID: set.MachineID, SessionID: set.Main}
	reminder := s.larkReminder(ctx, to, todo, larkTitle, larkBody, private, known, space)
	go s.larkModule().TodoReminder(to, reminder)
	go s.channelPush(set.MachineID, set.Main, channelTitle, channelBody)
	s.logf("todo %s: reminded (due %s)", id, at.Format(time.RFC3339))
}

// todoReminderPrivate is whether a reminder of t saying text leaves as only a notice (exitPolicy: the text's own
// categories and its origin track's), whether its origin could be told, and its track.
func (s *Service) todoReminderPrivate(ctx context.Context, t Todo, text string) (private, known bool, space string) {
	space, known = s.todoSourceSpace(ctx, t)
	return s.todoPolicy(ctx, t).Redacts() || s.exitPolicy(ctx, text, t.Origin, space).Redacts(), known, space
}

// reminderChannelText applies the outbound rule to the phone and channel copies of t's reminder saying title and
// body; ordinary text is unchanged.
func (s *Service) reminderChannelText(ctx context.Context, t Todo, title, body string) (string, string) {
	private, _, space := s.todoReminderPrivate(ctx, t, title+"\n"+body)
	return s.reminderCopyText(ctx, private, space, title, body)
}

// reminderCopyText is a reminder's phone or channel copy: only a notice when it is private (from track space).
func (s *Service) reminderCopyText(ctx context.Context, private bool, space, title, body string) (string, string) {
	if private {
		return s.redactedNotice(ctx, s.lang(ctx), space)
	}
	return title, body
}

// reminderText is the push of t's reminder for at, pushed at now: its title, and its due date, the first line of its
// notes and how late it is in the body.
func (s *Service) reminderText(ctx context.Context, t Todo, at, now time.Time) (string, string) {
	return s.reminderTextWithNotes(ctx, t, at, now, clip(oneLine(t.Notes), 120), " · ")
}

// reminderLarkText keeps the notes exactly as saved, including line breaks. answerCards paginates them for Feishu;
// the to-do link remains the way to read anything beyond the existing card budget.
func (s *Service) reminderLarkText(ctx context.Context, t Todo, at, now time.Time) (string, string) {
	return s.reminderTextWithNotes(ctx, t, at, now, t.Notes, "\n\n")
}

func (s *Service) reminderTextWithNotes(ctx context.Context, t Todo, at, now time.Time, notes, sep string) (string, string) {
	loc := s.location(ctx)
	return lifecycleapi.FormatReminderText(s.lang(ctx), loc, t.Title, t.dueText(loc), t.overdue(now, loc), notes, sep, at, now, remindLate)
}

func (s *Service) afterTodoClosed(ctx context.Context, cur, out Todo, row db.TodoRow, cancelled bool, now time.Time) {
	var runningReviewID string
	if out.Supervision != nil && out.Supervision.AutoReview != nil && out.Supervision.AutoReview.State == autoRunning {
		runningReviewID = out.Supervision.AutoReview.ID
	} else if cur.Supervision != nil && cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.State == autoRunning {
		runningReviewID = cur.Supervision.AutoReview.ID
	}
	if runningReviewID != "" {
		go s.endAutoReview(context.WithoutCancel(ctx), row.ID, runningReviewID, reviewEnd{cancelled: codereview.WhyTodoDone})
	}
	if !cancelled {
		s.goRecordTaskOutcome(cur, *row.DoneAt)
	}
	s.todoPushOver(row.ID)
	s.clearDriftCheck(row.ID)
	s.clearPlaceholderState(ctx, row.ID, true)
	s.askTodoClosed(context.WithoutCancel(ctx), row.ID, row.Title)
	s.onTodoWorkspaceReleased(ctx, cur, row.StartError == "" && row.DoneBy != db.DoneByCancelled)
	s.evaluateTodoAfterDependents(ctx, row.ID)
	s.evaluateParentCloseoutForChild(ctx, row.ID)
}

type stillRunningRecorderKey struct{}

func (s *Service) cancelTodo(ctx context.Context, id, reason string, expectedVersion *int64) (Todo, error) {
	return lifecycleapi.RunDirectCancel(ctx, s.store(), id, reason, expectedVersion,
		func() (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error) {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return Todo{}, nil, nil, nil, nil, err
			}
			return prepareOutsideCancel(ctx, s, id, false)
		},
		func() func() { s.todos.writing.Lock(); return s.todos.writing.Unlock },
		func() (Todo, int64, bool, bool, bool, bool) {
			b, ok := s.todoNow(id)
			return b, b.StateRevision, b.isConcern(), b.DoneAt == nil, b.closedForGood(), ok
		},
		func(base Todo) error { return s.receivedFindingsCancelError(ctx, base) },
		func(base Todo) (db.TodoRow, bool, bool) { return todoRowOf(base), base.isConcern(), true },
		func(base Todo) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error {
			return lifecycleapi.WrapCancelDecisionGuard(id, func(gctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow) error {
				return s.receivedFindingsCancelError(gctx, refreshCancelTodo(base, cur, sup))
			})
		},
		func(cur Todo, row *db.TodoRow, now time.Time, unlock func()) Todo {
			wasOpen := false
			out, doneKeys, applied := s.setTodoRow(id, *row, func(live *Todo) bool { wasOpen = live.DoneAt == nil; return true })
			unlock()
			finishCancelledTodo(ctx, s, cur, out, *row, reason, doneKeys, applied, wasOpen, now)
			return out
		},
	)
}

func prepareOutsideCancel(ctx context.Context, s *Service, id string, remove bool) (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error) {
	cur, ok := s.todoNow(id)
	if !ok {
		return Todo{}, nil, nil, nil, nil, db.ErrTodoNotFound
	}
	var ow *ownerOutsideWithdrawal
	if (!cur.closedForGood() || remove) && !cur.isConcern() {
		var err error
		if ow, err = s.beginOwnerOutsideWithdraw(ctx, id); err != nil {
			return Todo{}, nil, nil, nil, nil, err
		}
	}
	commitOW := func(c context.Context) error {
		if ow != nil && ow.pending {
			return ow.commit(c)
		}
		return nil
	}
	return cur, ow.release, commitOW, ow.rollback, ow.notify, nil
}

func finishCancelledTodo(ctx context.Context, s *Service, cur, out Todo, row db.TodoRow, reason string, doneKeys [][2]string, applied, wasOpen bool, now time.Time) {
	if applied {
		s.todoRowSet(ctx, doneKeys)
		if cur.failedStart() && !out.failedStart() {
			s.republishTodoPlan(ctx, cur)
		}
		if out.DoneAt != nil && cur.DoneAt == nil {
			s.syncRolePipelineTaskReview(ctx, out, reviewCancelled, reason, now)
		}
	}
	if wasOpen && row.DoneAt != nil {
		s.afterTodoClosed(ctx, cur, out, row, true, now)
	}
}

func (s *Service) todoCloseBlockers(t Todo, work *taskCloseWork, now time.Time) []assistantwire.TodoCloseBlocker {
	if t.DoneAt != nil {
		return nil
	}
	var agentSummary, agentRef, parkedReason, parkedRef, runtimeWaitReason, runtimeWaitRef, watchCmd string
	if work != nil {
		agentSummary, agentRef = work.items, work.session
	}
	if pk := t.Supervision.parked(); pk != nil {
		parkedReason = pk.Reason
		if pk.Evidence != nil {
			parkedRef = pk.Evidence.URL
			if pk.Evidence.Watch != nil && !pk.WatchStopped {
				watchCmd = pk.Evidence.Watch.Command
			}
		}
	}
	if t.WaitState != nil {
		runtimeWaitReason, runtimeWaitRef = t.WaitState.Reason, t.WaitState.Target.Ref
	}
	var prURLs []string
	for _, pr := range triageOpenPRs(t, now) {
		prURLs = append(prURLs, pr.URL)
	}
	return lifecycleapi.CollectCommitmentBlockers(agentSummary, agentRef, parkedReason, parkedRef, t.WaitingKind, t.WaitingOn, t.Phase, runtimeWaitReason, runtimeWaitRef, prURLs, t.ExternalRun, watchCmd)
}
