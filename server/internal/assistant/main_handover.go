package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
)

// Replacing the main conversation (#4866, docs/assistant/assistant.md "New main chat"): the put-away main's open tasks move with supervisor/origin (task_leader.go) to the new main, so provenance, review and receipts count the new main as hander; the ledger stays as-is and only a legacy background notice may finish in the old chat (#5732).
// Leader-supervised tasks keep their leader; closed tasks and owner to-dos are untouched.

// handOverMainTasks moves the open tasks of conversation from to conversation to; nothing moves when from is a leader now (it supervises its tasks).
func (s *Service) handOverMainTasks(ctx context.Context, from, to string) int {
	if from == "" || to == "" || from == to || s.isLeaderRef(from) || s.supervisionRoleOf(ctx, from).IsLeader() {
		return 0
	}
	// The last cutover precedes the new chat's first send, even when a later sweep
	// finishes the move. Leave a full millisecond for clients that sort at that precision.
	at := time.Now()
	cfg := s.settings(ctx)
	if cfg.Main == to && slices.ContainsFunc(cfg.Former, func(f FormerMain) bool { return f.SessionID == from }) &&
		!cfg.Former[0].Until.IsZero() {
		at = cfg.Former[0].Until
	}
	at = at.Truncate(time.Millisecond).Add(-time.Millisecond)
	moved := 0
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool {
		return taskOpen(*t) && (t.Origin == from || t.Supervision != nil && t.Supervision.Supervisor == from)
	}) {
		heldBy := func(v *Supervision) bool { return v.Supervisor == from || v.Supervisor == "" && t.Origin == from }
		if s.handOverTask(ctx, t, from, to, at, heldBy) {
			moved++
		}
	}
	if moved > 0 {
		s.logf("assistant: %d open task(s) of the replaced main conversation %s handed to %s", moved, short(from), short(to))
	}
	s.handOverMainScheduledTasks(ctx, from, to)
	return moved
}

type alwaysCopyStore interface {
	CopyAlways(ctx context.Context, fromSession, toSession string) (int, error)
}

// isInboxSession reports whether session is Inbox-origin; fail closed when the origin book cannot be loaded.
func (s *Service) isInboxSession(ctx context.Context, session string) bool {
	o, known := s.originOf(ctx, session)
	return !known || o != nil && o.Origin == OriginInbox
}

func (s *Service) mainAlwaysCopyAllowed(ctx context.Context, from, to string) bool {
	return from != "" && to != "" && from != to && !s.isLeaderRef(from) && !s.supervisionRoleOf(ctx, from).IsLeader() && !s.isInboxSession(ctx, from)
}

// handOverMainAlways copies "Always allow" grants and compact-window overrides from a replaced main once (#16158); never from a leader/Inbox conversation, and not from the periodic sweep so revocations stick.
func (s *Service) handOverMainAlways(ctx context.Context, from, to string) int {
	if !s.mainAlwaysCopyAllowed(ctx, from, to) {
		return 0
	}
	_ = s.models().InheritCompactWindowOverrides(ctx, from, to)
	st, ok := s.store().(alwaysCopyStore)
	if !ok {
		return 0
	}
	cctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	copied, err := st.CopyAlways(cctx, from, to)
	if err != nil {
		s.logf("assistant: carry always grants from %s to %s: %v", short(from), short(to), err)
		return 0
	}
	if copied > 0 {
		s.logf("assistant: %d always-allow grant(s) of the replaced main conversation %s carried to %s", copied, short(from), short(to))
	}
	return copied
}

// mainTargetMachine resolves the machine hosting replacement main conversation to: it trusts an explicit
// MainMachineID binding first, otherwise locates to among connected devices before falling back to mainRouteMachine.
func (s *Service) mainTargetMachine(ctx context.Context, cfg Settings, to string) string {
	if cfg.Main == to && cfg.MainMachineID != "" {
		return cfg.MainMachineID
	}
	if m, _, found := s.findSession(ctx, to, cfg.mainRouteMachine()); found {
		return m
	}
	return cfg.mainRouteMachine()
}

// pendingOneOffRetry reports whether a one-off task whose initial attempt already flipped Enabled=false still has
// an automatic retry eligible to run (so main handover must migrate it too instead of leaving the retry on the old main).
func pendingOneOffRetry(t schedule.Task, runs []schedule.ScheduleRun, now time.Time) bool {
	if !t.Done() {
		return false
	}
	for _, r := range slices.Backward(runs) {
		if r.RefID != t.ID {
			continue
		}
		if r.Status != schedule.RunFailed || r.Manual || r.Retried || r.DeliveryUnknown {
			return false
		}
		return schedule.RetryCancelled(t, true, r, runs, now) == ""
	}
	return false
}

// handOverMainScheduledTasks moves pending scheduled tasks bound to the replaced main conversation from onto
// the new main conversation to (and its machine). Quiet, repeating, or sensitive-space tasks are isolated to their
// own conversation so they neither fire into the archived old main conversation nor leak into the new one. Completed
// one-off follow-ups (with no pending automatic retry), workout tasks, and other conversations' tasks stay untouched.
func (s *Service) handOverMainScheduledTasks(ctx context.Context, from, to string) int {
	if from == "" || to == "" || from == to || s.isLeaderRef(from) || s.supervisionRoleOf(ctx, from).IsLeader() {
		return 0
	}
	return s.handOverScheduledTasks(ctx, from, to, s.mainTargetMachine(ctx, s.settings(ctx), to))
}

func (s *Service) handOverScheduledTasks(ctx context.Context, from, to, toMachine string) int {
	if from == "" || to == "" || from == to {
		return 0
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return 0
	}
	now := time.Now().UTC()
	tasks := slices.Clone(sc.Tasks)
	moved := 0
	for i := range tasks {
		t := &tasks[i]
		if t.SessionID != from || t.WorkoutID != "" {
			continue
		}
		if t.Done() && !sc.Sending[t.ID] && !pendingOneOffRetry(*t, sc.Runs, now) {
			continue
		}
		if t.PushesOnlyAsked() || t.Repeat != schedule.RepeatOnce || (t.Space != "" && s.trackPolicy(ctx, t.Space).ConfirmsOutbound()) {
			t.SessionID = ""
		} else {
			t.SessionID = to
			if toMachine != "" {
				t.MachineID = toMachine
			}
		}
		moved++
	}
	if moved == 0 {
		sc.Mu.Unlock()
		return 0
	}
	if err := s.schedule().SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		s.logf("assistant: hand over %d scheduled task(s) from %s to %s: %v", moved, short(from), short(to), err)
		return 0
	}
	sc.Mu.Unlock()
	s.schedule().BroadcastSchedule()
	s.logf("assistant: %d scheduled task(s) of the replaced main conversation %s handed to %s", moved, short(from), short(to))
	return moved
}

// retargetFormerMainTask prevents a scheduled run from resurrecting an archived former main conversation:
// if a replacement main conversation already exists, a non-quiet one-off follow-up targets it; otherwise
// (including the gap after POST /api/v1/assistant/main/new or /clear before the new main starts, or legacy
// quiet/repeating tasks) the run falls back to its own conversation on the current assistant configuration.
func (s *Service) retargetFormerMainTask(ctx context.Context, t *schedule.Task, run *schedule.ScheduleRun) {
	if t.SessionID == "" || t.WorkoutID != "" || s.isLeaderRef(t.SessionID) || s.supervisionRoleOf(ctx, t.SessionID).IsLeader() {
		return
	}
	cfg := s.settings(ctx)
	if cfg.Main == t.SessionID || !slices.ContainsFunc(cfg.Former, func(f FormerMain) bool { return f.SessionID == t.SessionID }) {
		return
	}
	if cfg.Main != "" && !t.PushesOnlyAsked() && t.Repeat == schedule.RepeatOnce && !(t.Space != "" && s.trackPolicy(ctx, t.Space).ConfirmsOutbound()) {
		t.SessionID = cfg.Main
		if m := s.mainTargetMachine(ctx, cfg, cfg.Main); m != "" {
			t.MachineID = m
		}
		return
	}
	t.SessionID = ""
	if cfg.Main == "" && !t.PushesOnlyAsked() && t.Repeat == schedule.RepeatOnce && run != nil {
		run.ConversationReason = "source_unavailable"
	}
}

// handOverTask moves task t from conversation from to conversation to (handOverMainTasks): its origin when it is
// from, its supervisor when heldBy says the ledger is from's. Its card goes to the new conversation with its supervision
// (a leader keeps the card it has, and a task "Move to…" already moved has its card there). False when nothing moved
// (a write failed: the next pass tries again).
func (s *Service) handOverTask(ctx context.Context, t Todo, from, to string, at time.Time, heldBy func(*Supervision) bool) bool {
	// Move the owner and admit its review together, as an explicit task move does.
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	moved, supervised := false, false
	if t.Origin == from {
		if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{Origin: &to}); err != nil {
			s.logf("task %s: hand over to the main conversation: origin: %v", t.ID, err)
			return false
		}
		s.todos.mu.Lock() // the stored row moved; memory follows (setTodoRow leaves the origin alone for every other writer)
		if m := s.todos.todos[t.ID]; m != nil {
			m.Origin = to
		}
		s.todos.unlockMutated(t.ID)
		s.todosChanged(ctx)
		moved = true
	}
	if t.Supervision != nil {
		pending := false
		v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
			if !heldBy(v) {
				return false // a leader's, or moved meanwhile
			}
			v.Supervisor = to
			pending = v.state(t) == reviewPending
			return true
		})
		switch {
		case err != nil:
			s.logf("task %s: hand over to the main conversation: %v", t.ID, err)
		case changed:
			moved, supervised = true, true
			if cur, ok := s.todoNow(t.ID); ok && cur.Supervision != nil {
				if terr := s.transferPendingAsks(ctx, cur); terr != nil {
					s.logf("task %s: transfer pending signals from %s to %s: %v", t.ID, short(from), short(to), terr)
				}
			}
			if pending { // the old conversation was told; the new one has not been
				g := superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), Recipient: to, Detail: "主对话换了，这个任务转给你验收"} // i18n-ignore: the supervision message is the assistant's prompt
				// A handover can keep the same external-PR review key. Its previous supervisor's
				// early admission and delivery fingerprint do not acknowledge the new supervisor.
				s.supervise.mu.Lock()
				s.supervise.forgetToldLocked(g)
				s.supervise.mu.Unlock()
				s.signal(g)
			}
		}
	}
	if supervised {
		body := taskCardBody{Wake: wakeActive, Reason: "handover"}
		if _, err := s.appendFeedAt(ctx, to, feedTask, t.ID, body, at); err != nil {
			s.logf("task %s: handover feed: %v", t.ID, err)
		}
	}
	if moved {
		s.logf("task %s: the main conversation %s was replaced; %s takes it over", t.ID, short(from), short(to))
	}
	return moved
}

// handOverFormerMainTasks moves what a former main conversation (Settings.Former) still holds to the main one: switches
// made before tasks moved with the main conversation, and a move a restart or a failed write cut short. It runs from the
// supervision loop and is idempotent: a moved task is no longer the former conversation's.
func (s *Service) handOverFormerMainTasks(ctx context.Context) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || len(cfg.Former) == 0 {
		return
	}
	for _, f := range cfg.Former {
		if f.SessionID != cfg.Main {
			s.handOverMainTasks(ctx, f.SessionID, cfg.Main)
		}
	}
}
