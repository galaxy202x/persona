package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- turns ----

// retireTodoWork withdraws the manager's pending follow-ups for the agents of a todo that just ended (completed or a
// failed start): the scheduled wake — one postponed while the machine was offline included — and the open work card
// are cleared, so neither can wake the finished agent nor let a card answer back into the finished turn. The turn's
// own work state is kept, as workStartedObserved keeps it: with no wake and no card the tick never acts on the entry,
// and triage never redoes a turn it already triaged.
func (s *Service) retireTodoWork(settle bool, keys ...[2]string) {
	now := time.Now().UTC()
	for _, k := range keys {
		s.work.mu.Lock()
		s.work.init()
		saved := agentdelivery.ApplyRetireTodoWork(k, settle, now, s.work.triaging, s.work.generation, s.work.entries, s.work.cards)
		s.work.mu.Unlock()
		s.saveWork(saved)
		s.publishSoon()
		s.bindRetiredTurn(k, now, settle)
	}
}

func (s *Service) retireDetachedRetry(k [2]string, now time.Time) (*db.SessionWork, string) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	return agentdelivery.RetireDetachedRetryEntry(k, now, s.work.entries, s.work.cards, s.work.gone, s.work.triaging, s.work.generation)
}

// bindRetiredTurn attaches the node's own stopped-turn timestamp to a durable
// retirement. If it cannot be read, the marker stays until a new TurnStarted.
// settle also writes the close-only SettledTurnAt that later stop/exit recoveries must not rewrite.
func (s *Service) bindRetiredTurn(k [2]string, retiredAt time.Time, settle bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, ok := s.session(ctx, k[0], k[1])
	if !ok || c.Status != proto.StatusDone && c.Status != proto.StatusIdle || c.UpdatedAt.IsZero() {
		return
	}
	s.work.mu.Lock()
	saved, ok := agentdelivery.BindRetiredTurnEntry(s.work.entries, k, retiredAt, c.UpdatedAt.UTC(), time.Now(), settle)
	s.work.mu.Unlock()
	if ok {
		s.saveWork(saved)
	}
}

// workStartedObserved: a session began working (again). Whatever the manager was going to do for its last turn is
// off; a card for it is withdrawn. How long the turn waited is recorded.
//
// A first or reconnected working list observes a running turn; it does not
// prove that the turn started while this manager was connected.
func (s *Service) workStartedObserved(ctx context.Context, machine, sid string, now time.Time, newTurn bool) {
	k := [2]string{machine, sid}
	if newTurn {
		s.clearToolLoop(k, loopTurnChanged)
	}
	s.work.mu.Lock()
	s.work.init()
	saved, prev, card, by, would, managed, changed, ok := agentdelivery.ObserveWorkStartedEntry(
		k, now, newTurn, workSentWindow, s.work.started, s.work.viewed, s.work.generation,
		s.work.entries, s.work.sent, s.work.told, s.work.would, s.work.cards,
		func() { delete(s.work.approved, k) },
	)
	s.work.mu.Unlock()
	if !ok {
		return
	}
	if card != "" {
		s.workEvent(machine, sid, "withdrawn", map[string]any{"by": by})
	}
	if prev.Work.Phase != "" {
		detail := map[string]any{"after": now.Sub(prev.TurnAt).Seconds(), "phase": string(prev.Work.Phase), "on": prev.Work.On, "by": by}
		if by == "user" && !managed && would != "" && s.startedByHand(ctx, machine, sid) {
			detail["hand"] = would
		}
		s.workEvent(machine, sid, "resumed", detail)
	}
	s.saveWork(saved)
	if changed {
		s.publishSoon()
	}
}

// workSentWindow is how long after the manager sent a session something a turn it starts is the manager's doing.
const workSentWindow = 2 * time.Minute

// The triage actions a resumed event's `hand` names (workWould): the switch that alone would have gone on with the stop.
const (
	handDecide       = "decide"
	handAutoContinue = "auto_continue"
	handWake         = "wake"
)

// workTold notes that this manager sent machine's session sid a message now.
func (s *Service) workTold(machine, sid string) {
	s.work.mu.Lock()
	s.work.init()
	s.work.told[[2]string{machine, sid}] = time.Now()
	s.work.mu.Unlock()
}

// workWould notes, for the session's stop the triage just acted on, the action that was left undone only because its
// switch is off ("" clears it): what a resumed event's `hand` says when the session then goes on without Persona.
func (s *Service) workWould(k [2]string, action string) {
	s.work.mu.Lock()
	s.work.init()
	if action == "" {
		delete(s.work.would, k)
	} else {
		s.work.would[k] = action
	}
	s.work.mu.Unlock()
}

// startedByHand: nothing says the turn machine's session sid just started was the agent's own doing (a background
// task reporting back, a /loop). With no message of this manager's before it (workStartedObserved), that leaves a
// message from outside Persona: the owner's, in an app or typed into the agent's terminal. A session that cannot be
// read is not counted.
func (s *Service) startedByHand(ctx context.Context, machine, sid string) bool {
	sess, ok := s.nodeSession(machine, sid) // as the node listed it; asked only when this manager holds no list
	if !ok {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		sess, ok = s.session(ctx, machine, sid)
	}
	return ok && !sess.WokeByTask && sess.Loop == nil
}

// workSeen: the user looked at a session. The first look after a turn ended is how long it waited for them.
func (s *Service) workSeen(machine, sid string, at time.Time) {
	k := [2]string{machine, sid}
	s.work.mu.Lock()
	s.work.init()
	cancelled, first, phase, on, turn := agentdelivery.ObserveWorkSeenEntry(
		k, at, time.Now(), s.work.seen, s.work.started, s.work.viewed, s.work.triaging, s.work.generation, s.work.entries,
	)
	s.work.mu.Unlock()
	if cancelled != nil {
		s.saveWork(*cancelled)
		s.publishSoon()
	}
	if first {
		s.workEvent(machine, sid, "seen", map[string]any{"after": at.Sub(turn).Seconds(), "phase": phase, "on": on})
	}
}

// workTurnEnded: a session on machine stopped. Once it stays stopped a moment, its turn is triaged; agents waiting
// for this one are woken.
func (s *Service) workTurnEnded(ctx context.Context, machine, sid string) {
	if !s.workActive(ctx) || !s.loadWork(ctx) {
		return
	}
	s.wakeWaitersOn(machine, sid)
	// On a timer: a goroutine asleep through the window would hold a stack per pending turn end (#2472).
	s.afterTurnCompletion(settleOf(s.triageCfg(ctx)), func() { s.workTurnSettled(ctx, machine, sid) })
}

// workTurnSettled checks the turn after the settle window.
func (s *Service) workTurnSettled(ctx context.Context, machine, sid string) {
	v := s.newWorkView(ctx)
	c, ok := v.session(machine, sid)
	if !ok || c.Status == proto.StatusWorking {
		return
	}
	s.triageTurn(ctx, v, machine, c)
}

// triageTurn works out where c stands after its turn and acts on it. Once per turn.
func (s *Service) triageTurn(ctx context.Context, v *workView, machine string, c proto.Session) {
	quotaWait := s.protectedQuotaWait(ctx, machine, c)
	invalidArgumentGoesOn := s.invalidArgumentRecovers(ctx, c)
	if c.HiddenByDirectory() || c.Status == proto.StatusOffline || c.Status == proto.StatusWorking || c.Starting {
		return
	}
	if s.isReviewer(machine, c.SessionID) {
		return // a review's reviewer: its turn is the review's (supervise_autoreview.go), never the user's to decide
	}
	if s.meetingHooks().TurnNow(machine, c.SessionID) {
		return // a meeting's batch started it: a side exchange, no work state (meeting_turns.go)
	}
	k := [2]string{machine, c.SessionID}
	s.work.mu.Lock()
	s.work.init()
	prev := s.work.entries[k]
	proceed, generation, last, had, recRow := agentdelivery.BeginTriageTurnLocked(
		k, c, quotaWait, turnErrorTransient(c), invalidArgumentGoesOn, prev != nil && workRetiredForTurn(prev.Work, c.UpdatedAt),
		s.work.entries, s.work.triaging, s.work.generation, retiredRetry, func() {
			tried := triedTurn{turn: c.UpdatedAt, at: time.Now()}
			if was, ok := s.work.tried[k]; ok && sameTurn(c, was.turn) {
				tried.read = was.read
			}
			s.work.tried[k] = tried
		})
	s.work.mu.Unlock()
	if !proceed {
		if recRow != nil {
			s.putWork(ctx, *recRow)
		}
		return
	}
	var revisitSettle, modelFailed bool
	defer func() {
		s.work.mu.Lock()
		delete(s.work.triaging, k)
		delete(s.work.generation, k)
		if t, ok := s.work.tried[k]; ok && sameTurn(c, t.turn) {
			t.modelFailed = modelFailed
			if e := s.work.entries[k]; e != nil && sameTurn(c, e.TurnAt) {
				t.read = nil // a settled turn no longer needs its cached transcript
			}
			s.work.tried[k] = t
		}
		s.work.mu.Unlock()
		if revisitSettle {
			if cur, ok := s.workEntry(k); !ok || cur.WakeAt == nil {
				s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), machine, c.SessionID)
			}
		}
	}()

	start := time.Now()
	if _, _, ok := agentdelivery.WorkTurn1SessionEligible(c, false, false); ok && s.triageSwitches(ctx).transientOn() {
		if handled, retryLater := s.tryWorkTurn1Failover(ctx, machine, c, last); handled {
			return
		} else if retryLater {
			s.work.mu.Lock()
			if tr, ok := s.work.tried[k]; ok && sameTurn(c, tr.turn) {
				delete(s.work.tried, k)
			}
			s.work.mu.Unlock()
			return
		}
		revisitSettle = true
	}
	if s.supervisedWorkerLauncherFailure(ctx, c) && !turnErrorTransient(c) {
		return // supervision owns launcher recovery; no model-error question is opened for the user
	}
	var same bool // the model says it still waits on the step the user approved
	w, by, skip := triageRules(c, s.location(ctx), s.lang(ctx))
	if invalidArgumentGoesOn && w != nil && w.On == proto.WaitUser {
		w = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Line: workT(s.lang(ctx), "upstream_invalid_argument_retrying"),
			Wait: clip(oneLine(c.TurnError), 200)}
	}
	if skip {
		return // the agent asks itself (or its terminal does), which the list shows, or it had nothing to say
	}
	if (c.Assistant || !s.workOn(ctx)) && (w == nil || w.On != proto.WaitTransient && !(quotaWait && w.On == proto.WaitExternal)) {
		// A turn that ended outside mechanical recovery breaks the run of transient failures.
		if had && (last.Retries > 0 || last.OwnerContinued) {
			if retired, recovered := retiredRetry(c, last); recovered {
				last = retired
			} else {
				last.Retries, last.RateLimitRetries, last.RateLimitLauncher, last.OwnerContinued = 0, 0, "", false
			}
			s.putWork(ctx, last)
		}
		return
	}
	var liveOwner bool
	if w != nil && w.On == proto.WaitTransient {
		priorOwner := turnrecovery.PriorOwnerContinued(had, last.Work, last.OwnerContinued)
		var allow, unavail bool
		_, allow, unavail, liveOwner, _ = s.inboxTransientGuard(ctx, v, machine, c, priorOwner)
		if !allow {
			if !unavail && had && (last.WakeAt != nil && last.Work.On == proto.WaitTransient || last.OwnerContinued) {
				clearWorkWake(&last)
				last.OwnerContinued = false
				s.putWork(ctx, last)
			}
			return
		}
	}
	personWait := false // its closeout says it stopped on a person, background work or not
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	task, _ := s.openTodoOfAgent(machine, c.SessionID)
	runtimeWork := false
	if task.hasTaskRuntime() && (w == nil || backgroundRule(c) && task.WaitState != nil) {
		w, by, runtimeWork = taskRuntimeWork(task, s.lang(ctx)), "rule", true
		personWait = w.Phase == proto.WorkBlocked
	} else if w != nil && backgroundRule(c) {
		// A closeout that names a person takes precedence over background work and /loop (#14899). Read it with
		// triage enabled. triageTurnModel reuses the read so the task can settle on the reported wait.
		_, reply := s.triageRead(ctx, machine, c)
		if reply == "" {
			reply = turnread.ReplyText(c.LastText, false) // as triageTurnModel reads it
		}
		if co, _, ok := closeout.Parse(reply); ok && closeoutWaitsOnPerson(co) {
			w, by, personWait = nil, "", true
		}
	}
	if w == nil {
		mctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		var err error
		w, same, err = s.triageTurnModel(mctx, v, machine, c)
		if err != nil {
			modelFailed = true
			s.logf("triage %s/%s: %v", machine, short(c.SessionID), err)
			s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": clip(err.Error(), 200)})
			return
		}
		by = workByModel
		if w.By != "" {
			by = w.By // decided from the agent's closeout, without the model
		}
	}
	s.applyApproval(k, w, same)
	w.TurnAt, w.At, w.By = c.UpdatedAt, time.Now().UTC(), by
	e := db.SessionWork{MachineID: machine, SessionID: c.SessionID, TurnAt: c.UpdatedAt, Work: *w, Turn1FailoverDone: last.Turn1FailoverDone}
	carryCounts(&e, last, c)
	e.OwnerContinued = turnrecovery.CarryOwnerContinued(e.Work, last.Work, liveOwner, last.OwnerContinued)
	if now, ok := s.session(ctx, machine, c.SessionID); ok && !sameTurn(now, e.TurnAt) {
		return // it went on while the model read it: the next end decides
	}
	closed, err := s.completedTodo(ctx, machine, c.SessionID)
	if err != nil {
		s.logf("triage %s/%s: cannot read todos: %v", machine, short(c.SessionID), err)
		s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": "todo state unavailable"})
		return // leave the turn retryable when its task state is unknown
	}
	var tryBackup bool
	if !closed && !runtimeWork {
		tryBackup = s.actOn(ctx, v, machine, c, &e)
	}
	if runtimeWork {
		s.workWould(k, "")
	}
	// Validate the stored conclusion even when no action was possible, e.g.
	// when the only source for a Codex App thread was read-only history.
	clearUnsupportedUserWait(&e.Work, s.lang(ctx))
	// The turn after a status question is its answer (agents_closeout_ask.go): never asked again, whatever it says.
	answersAsk := had && last.Work.CloseoutAsk == closeoutAskSent && !sameTurn(c, last.TurnAt)
	switch {
	case answersAsk && continues(e.Work):
		// Cut off before it answered: the turn that goes on from here is the answer.
		e.Work.CloseoutAsk, answersAsk = closeoutAskSent, false
	case !answersAsk && !closed && !task.hasTaskRuntime():
		s.planCloseoutAsk(ctx, machine, c, &e)
	}
	if runtimeWork && !closed && c.ReadOnlyReason == "" && s.triageSwitches(ctx).Wake && e.Wakes < maxWakes(s.triageCfg(ctx)) {
		now := time.Now()
		startRuntimeCIWatch(task, &e, now, now.Add(turnrecovery.WakeAfter(0, e.Wakes)).UTC())
	}
	if e.WakeAt != nil && e.Work.On == proto.WaitExternal && e.Work.ResetsAt.IsZero() {
		if !task.hasTaskRuntime() && ciWaitIntent(&e.Work) {
			ask, reply, _ := turnread.LastOf(ctx, s, machine, c.SessionID)
			startCIWatch(c, &e, time.Now(), ask, reply)
		}
		if e.Work.CI != nil {
			closed, proof, err := s.ciClosedTodo(ctx, machine, c.SessionID, "", last.Work, c.UpdatedAt)
			if err != nil {
				s.logf("triage %s/%s: cannot read todos: %v", machine, short(c.SessionID), err)
				s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": "todo state unavailable"})
				return // do not mark this turn triaged; backfill retries after backoff
			}
			if closed {
				agentdelivery.CancelCIWatch(&e)
			} else {
				e.Work.CI.TodoProof = proof
			}
		}
		latest, ok := s.session(ctx, machine, c.SessionID)
		if !ok || latest.Status == proto.StatusWorking || !sameTurn(latest, e.TurnAt) {
			return // activity during the transcript read invalidated this turn
		}
		if latest.Status != proto.StatusDone || latest.PendingInteractions > 0 || len(latest.Queued) > 0 {
			agentdelivery.ClearWakeOrRuntimeWait(&e)
		}
		if !s.putTriageWork(e, generation) {
			return
		}
	} else if tryBackup || stoppedOnTransientRateLimit(c, e.Work) {
		if !s.putTriageWork(e, generation) {
			return
		}
		if tryBackup {
			s.tryGatewayFallback(ctx, machine, c)
		}
		s.settleRateLimitStop(ctx, c, e)
	} else {
		s.putWork(ctx, e)
	}
	if personWait && backgroundRunning(c) {
		// Its turn end was put off for the background work (taskAgentSettled): settle it now that its state says why
		// it stopped, so its task gets its receipt, judgment and supervision signal.
		s.tasks.turns.judging.Go(context.WithoutCancel(ctx), "", func(ctx context.Context) { s.taskTurnSettled(ctx, machine, c.SessionID) })
	}
	if e.Work.Phase == proto.WorkDone {
		s.work.mu.Lock()
		var items []proto.Item
		if t, ok := s.work.tried[k]; ok && sameTurn(c, t.turn) && t.read != nil {
			items = t.read.items
		}
		s.work.mu.Unlock()
		s.goRecordWorkerDone(ctx, e, items)
	}
	s.logf("triage %s/%s: %s%s (%s %.1fs): %s", machine, short(c.SessionID), e.Work.Phase, orEmpty("/", e.Work.On), by,
		time.Since(start).Seconds(), e.Work.Line)
	s.workEvent(machine, c.SessionID, "triaged", map[string]any{"phase": string(e.Work.Phase), "on": e.Work.On, "by": by,
		"line": e.Work.Line, "ms": time.Since(start).Milliseconds()})
	if answersAsk {
		s.workEvent(machine, c.SessionID, closeoutAskOutcome(e.Work), map[string]any{"phase": string(e.Work.Phase)})
	}
}

func unsupportedUserWait(w *proto.WorkState) bool {
	return turnrecovery.UnsupportedUserWait(w, workByModel)
}

func clearUnsupportedUserWait(w *proto.WorkState, lang i18n.Lang) {
	turnrecovery.ClearUnsupportedUserWait(w, workByModel, func(s *proto.WorkState) { unfinished(s, lang) })
}

func carryCounts(e *db.SessionWork, last db.SessionWork, c proto.Session) {
	e.Retries, e.Wakes, e.RateLimitRetries, e.RateLimitLauncher = turnrecovery.CarryCounts(
		e.Work, last.Work, c.TurnErrorAfterWork, upstreamInvalidArgument(c), runtimeStepDesync(c), transientRateLimited(c),
		c.Launcher, last.RateLimitLauncher, last.Retries, last.Wakes, last.RateLimitRetries)
}

// applyApproval: a turn still waiting on the step the user already said yes to (same: the model says so, and the
// words agree) is a wait the manager ends: no second card for it. A turn that is no such wait ends the approval, so
// what is left in s.work.approved always held for the latest triaged turn.
func (s *Service) applyApproval(k [2]string, w *proto.WorkState, same bool) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	if a, ok := s.work.approved[k]; ok && !agentdelivery.ApplyApprovalToWork(w, same, a.covers(w), risky(w.Then)) {
		delete(s.work.approved, k)
	}
}

func orEmpty(sep, s string) string {
	if s == "" {
		return ""
	}
	return sep + s
}

// triageRules settles what needs no model. skip: the agent waits for the user on its own card or dialog.
func triageRules(c proto.Session, loc *time.Location, l i18n.Lang) (w *proto.WorkState, by string, skip bool) {
	reset, hasReset := usageLimitReset(c)
	return turnrecovery.TriageRules(c, loc, l, time.Now(), sessionTurnErrorCode(c), turnErrorTransient(c),
		transientRateLimited(c), capacityUnavailableTurn(c), runtimeStepDesync(c), upstreamInvalidArgument(c),
		reset, hasReset, answerLabel(l, answerSkip), answerLabel(l, answerHandled), answerLabel(l, answerRetry))
}

func limitWork(c proto.Session, now time.Time, loc *time.Location, l i18n.Lang) *proto.WorkState {
	reset, hasReset := usageLimitReset(c)
	return turnrecovery.LimitWork(c, reset, hasReset, now, loc, l, answerLabel(l, answerRetry), answerLabel(l, answerSkip))
}

// backgroundRule: triageRules' state for c, when it gave one, is its background work's or its /loop's.
func backgroundRule(c proto.Session) bool {
	return c.TurnError == "" && (runningInBackground(c) > 0 || c.Loop != nil)
}

func runningInBackground(c proto.Session) int { return turnrecovery.RunningInBackground(c) }

// capacityUnavailableTurn reports whether c ended on a transient upstream model-capacity shortage
// (such as Antigravity HTTP 503 "No capacity available"), distinct from rate limits and hard errors.
func capacityUnavailableTurn(c proto.Session) bool {
	return models.IsCapacityUnavailableSession(c, c.TurnError)
}

func risky(texts ...string) bool     { return cardpolicy.Risky(texts...) }
func riskyWordsIn(t string) []string { return cardpolicy.RiskyWordsIn(t) }

func (s *Service) workTurn1PlanBlocked(ctx context.Context, pt PlanTask) bool {
	return pt.Turn1Failover != nil || pt.PermissionConfirmation != nil || pt.ExecutionDecisionID != "" ||
		pt.RequestGate != "" || s.planRequestGate(pt) != "" || pt.Queue != nil ||
		(pt.RolePipeline != nil && pt.RolePipeline.Enabled && s.rolePipelineOn(ctx))
}

func (s *Service) todoTurn1FailoverDone(ctx context.Context, t Todo, pt *PlanTask, machine, sid string) bool {
	if pt != nil && pt.Turn1Failover != nil || !s.loadWork(ctx) {
		return true
	}
	keys := make([][2]string, len(t.Agents))
	for i, a := range t.Agents {
		keys[i] = [2]string{a.MachineID, a.SessionID}
	}
	s.work.mu.Lock()
	done := agentdelivery.HasWorkTurn1FailoverDone(s.work.entries, machine, sid, keys)
	s.work.mu.Unlock()
	return done
}

func (s *Service) markWorkTurn1FailoverDone(ctx context.Context, machine, sid string, turnAt time.Time, retire bool) error {
	k := [2]string{machine, sid}
	var putDB func(context.Context, db.SessionWork) error
	if st := s.workDB(); st != nil {
		putDB = st.PutSessionWork
	}
	err := agentdelivery.PersistWorkTurn1Failover(ctx, machine, sid, turnAt, time.Now().UTC(), retire,
		func(wctx context.Context) (func(), error) { return s.lockWorkWrite(wctx, k) },
		func() (db.SessionWork, bool) { return s.workEntry(k) }, putDB,
		func(saved db.SessionWork) {
			s.work.mu.Lock()
			s.work.init()
			if retire && s.work.entries[k] != nil && s.work.entries[k].InteractionID != "" {
				delete(s.work.cards, s.work.entries[k].InteractionID)
			}
			s.work.entries[k] = &saved
			s.work.mu.Unlock()
		}, s.logf)
	if err == nil && retire {
		s.publishSoon()
	}
	return err
}

func (s *Service) stopOrphanTurn1Replacement(ctx context.Context, mid, sid string) {
	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	defer scancel()
	if err := s.stopContinuedAgent(sctx, TodoAgent{MachineID: mid, SessionID: sid}, proto.Session{MachineID: mid, SessionID: sid, Status: proto.StatusWorking}, true, nil); err != nil &&
		!taskapp.StopErrSaysSessionGone(err, sid) && !taskapp.IsNoTerminalStopError(err) {
		s.logf("turn1 failover: stop orphan %s/%s: %v", mid, short(sid), err)
	}
}

func (s *Service) reportWorkTurn1FailoverFailure(ctx context.Context, todo Todo, plan *TaskPlan, idx int, targetMachine, label string, err error) {
	msg := clip(oneLine(err.Error()), 200)
	s.logf("task %s: turn1 failover %s failed: %v", todo.ID, label, err)
	if plan != nil {
		_ = s.patchPlanTask(ctx, plan.ID, idx, func(pTask *PlanTask) { pTask.Error = err.Error() })
	}
	_, _ = s.failTodoIf(ctx, todo.ID, msg, func(t Todo) bool { return !todoHasActiveAgent(t) })
	s.taskStartFailed(ctx, todo, targetMachine, nil, msg)
}

func (s *Service) workTurn1TodoEligible(t Todo, machine, sid string) bool {
	if t.Cancelled() || s.isLeaderSession(machine, sid) || hasOtherTaskAgent(t, machine, sid) || s.followUpsHeld(machine, sid) || s.parkedSession(machine, sid) {
		return false
	}
	st := t.Supervision.state(t)
	return st != reviewTimedOut && st != reviewClosing
}

func (s *Service) workTurn1OwnerGuard(ctx context.Context, machine, sid string, origTurnAt time.Time) (proto.Session, string, string, bool) {
	synth := db.SessionWork{
		MachineID: machine, SessionID: sid, TurnAt: origTurnAt,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, TurnAt: origTurnAt},
	}
	fresh, why := s.workGuard(s.newWorkView(ctx), synth, false)
	if why != "" || turnrecovery.WorkTurn1HasPendingInput(fresh) || len(s.pendingInteractionsForSession(machine, sid)) > 0 {
		return proto.Session{}, "", "", false
	}
	todo, ok := s.taskOf(ctx, machine, sid)
	if !ok || !s.workTurn1TodoEligible(todo, machine, sid) {
		return proto.Session{}, "", "", false
	}
	up, errText, ok := agentdelivery.WorkTurn1SessionEligible(fresh, s.isReviewer(machine, sid), s.meetingHooks().TurnNow(machine, sid))
	if !ok {
		return proto.Session{}, "", "", false
	}
	return fresh, up, errText, true
}

func (s *Service) revertWorkTurn1FailoverDone(ctx context.Context, machine, sid string, turnAt time.Time) {
	k := [2]string{machine, sid}
	var putDB func(context.Context, db.SessionWork) error
	if st := s.workDB(); st != nil {
		putDB = st.PutSessionWork
	}
	_ = agentdelivery.RevertWorkTurn1Failover(ctx, machine, sid, turnAt, time.Now().UTC(),
		func(wctx context.Context) (func(), error) { return s.lockWorkWrite(wctx, k) },
		func() (db.SessionWork, bool) { return s.workEntry(k) }, putDB,
		func(saved db.SessionWork) {
			s.work.mu.Lock()
			s.work.init()
			s.work.entries[k] = &saved
			s.work.mu.Unlock()
		}, s.logf)
}

func (s *Service) workTurn1FailoverPending(ctx context.Context, t Todo, c proto.Session) bool {
	if !s.triageSwitches(ctx).transientOn() || !s.loadWork(ctx) {
		return false
	}
	if len(s.pendingInteractionsForSession(c.MachineID, c.SessionID)) > 0 {
		return false
	}
	if _, _, ok := agentdelivery.WorkTurn1SessionEligible(c, s.isReviewer(c.MachineID, c.SessionID), s.meetingHooks().TurnNow(c.MachineID, c.SessionID)); !ok {
		return false
	}
	if s.tasks.starts.TaskStartOnWay(t.ID) {
		return true
	}
	if !c.UpdatedAt.IsZero() && time.Since(c.UpdatedAt) > workBackfill {
		return false
	}
	k := [2]string{c.MachineID, c.SessionID}
	s.work.mu.Lock()
	e := s.work.entries[k]
	tried, hasTried := s.work.tried[k]
	pending, blocked := agentdelivery.WorkTurn1PendingEntryState(c, s.work.triaging[k], e, hasTried, tried.turn, e != nil && workRetiredForTurn(e.Work, c.UpdatedAt))
	s.work.mu.Unlock()
	if pending || blocked {
		return pending
	}
	if !s.workTurn1TodoEligible(t, c.MachineID, c.SessionID) {
		return false
	}
	plan, idx, err := s.findPlanAssignment(ctx, t, nil)
	if err != nil && !errors.Is(err, errTaskNotInPlan) {
		return false
	}
	if plan != nil {
		pt := plan.Tasks[idx]
		if s.todoTurn1FailoverDone(ctx, t, &pt, c.MachineID, c.SessionID) || s.workTurn1PlanBlocked(ctx, pt) {
			return false
		}
		res := pt.Resolved
		if res == nil {
			if r, ok := s.resolvedLaunchFor(ctx, c.MachineID, c.SessionID); ok {
				res = &r
			}
		}
		return agentdelivery.WorkTurn1HasBackupPending(ctx, s.models(), c.MachineID, c, res, pt.Tier, pt.Launcher, pt.Model, pt.Runtime, pt.Channel, pt.defaulted, pt.Readonly, pt.canReroute())
	}
	if t.PlanID != "" || s.todoTurn1FailoverDone(ctx, t, nil, c.MachineID, c.SessionID) {
		return false
	}
	r, origin, ok := s.resolvedLaunchWithOrigin(ctx, c.MachineID, c.SessionID)
	return ok && origin == "assistant_start" && agentdelivery.WorkTurn1HasBackupPending(ctx, s.models(), c.MachineID, c, &r, r.Preset, r.LegacyLauncher, r.EffectiveModel(), r.Runtime, r.Channel, false, r.Capability == "readonly", false)
}

func (s *Service) tryWorkTurn1Failover(ctx context.Context, machine string, c proto.Session, last db.SessionWork) (handled, retryLater bool) {
	if _, _, ok := agentdelivery.WorkTurn1SessionEligible(c, s.isReviewer(machine, c.SessionID), s.meetingHooks().TurnNow(machine, c.SessionID)); !ok || last.Turn1FailoverDone || !s.loadWork(ctx) {
		return false, false
	}
	todo, ok := s.taskOf(ctx, machine, c.SessionID)
	if !ok || !s.workTurn1TodoEligible(todo, machine, c.SessionID) {
		return false, false
	}
	claim, claimed := s.tasks.starts.Claim(todo.ID)
	if !claimed {
		return false, true
	}
	var started proto.Session
	var settleAfterClaim bool
	defer func() {
		s.tasks.starts.Finish(claim, started, false)
		if settleAfterClaim {
			s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), machine, c.SessionID)
		}
	}()
	origTurnAt := c.UpdatedAt
	fresh, upstreamClass, errText, ok := s.workTurn1OwnerGuard(ctx, machine, c.SessionID, origTurnAt)
	if !ok {
		return false, false
	}
	c = fresh
	if todo, ok = s.taskOf(ctx, machine, c.SessionID); !ok || !s.workTurn1TodoEligible(todo, machine, c.SessionID) {
		return false, false
	}
	plan, idx, perr := s.findPlanAssignment(ctx, todo, nil)
	if perr != nil && !errors.Is(perr, errTaskNotInPlan) {
		return false, false
	}
	var pt *PlanTask
	if plan != nil {
		cp := plan.Tasks[idx]
		pt = &cp
		if s.workTurn1PlanBlocked(ctx, *pt) {
			return false, false
		}
	}
	if s.todoTurn1FailoverDone(ctx, todo, pt, machine, c.SessionID) {
		return false, false
	}
	var oldAgent TodoAgent
	for _, a := range todo.Agents {
		if a.active() && a.MachineID == machine && a.SessionID == c.SessionID {
			oldAgent = a
			break
		}
	}
	var custodyWire assistantwire.ResolvedLaunchWire
	var effectivePreset string
	linkCtx, linkCancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer linkCancel()
	ownerGuard := func() bool {
		_, _, _, ok := s.workTurn1OwnerGuard(ctx, machine, c.SessionID, origTurnAt)
		return ok
	}
	revertPlanFailover := func() {
		if plan == nil {
			return
		}
		if err := s.patchPlanTask(linkCtx, plan.ID, idx, func(pTask *PlanTask) {
			if pTask.Turn1Failover != nil && pTask.Turn1Failover.FromSession == c.SessionID && pTask.Turn1Failover.ToSession == "" {
				pTask.Turn1Failover = nil
			}
		}); err != nil {
			s.logf("task %s: revert turn1 failover plan mark: %v", todo.ID, err)
		}
	}
	handled = agentdelivery.RunWorkTurn1Failover(ctx, s.models(), s.lang(ctx), machine, c, upstreamClass, errText, s.call, ownerGuard,
		func(userPrompt string, promptClipped bool) (string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool, bool) {
			if pt != nil {
				res := pt.Resolved
				if res == nil {
					if r, rok := s.resolvedLaunchFor(ctx, machine, c.SessionID); rok {
						res = &r
					}
				}
				effectivePreset = strings.TrimSpace(pt.Tier)
				if effectivePreset == "" && res != nil {
					effectivePreset = strings.TrimSpace(res.Preset)
				}
				req := s.planTaskLaunchReq(ctx, pt)
				req.Draft.Preset = effectivePreset
				req.Caller, req.FailClosedReadonly = assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}, pt.Readonly
				altFn := func(ctx context.Context) []string {
					from, ok := s.machineByName(ctx, machine)
					if !ok {
						return nil
					}
					var ids []string
					for _, d := range s.devices(ctx) {
						if d.Reachable && d.ID != from.ID && s.taskRerouteWorkspace(ctx, *pt, from, d) {
							ids = append(ids, d.ID)
						}
					}
					return ids
				}
				tm, bw, _, fl, fm, tl, tm2, te, ok := agentdelivery.SelectWorkTurn1Backup(
					ctx, s.models(), machine, c, res, effectivePreset, pt.Launcher, pt.Model, pt.Runtime, pt.Channel, pt.defaulted, req, pt.Readonly, pt.ExcludeFamilies, pt.canReroute(), altFn)
				return tm, bw, fl, fm, tl, tm2, te, "", "", pt.Readonly, ok
			}
			var origin string
			var hasCustody bool
			custodyWire, origin, hasCustody = s.resolvedLaunchWithOrigin(ctx, machine, c.SessionID)
			return agentdelivery.SelectWorkTurn1AgentStartBackup(ctx, s.models(), machine, todo.ID, todo.PlanID, todo.Notes, oldAgent.Cwd, userPrompt, promptClipped, c, custodyWire, origin, hasCustody)
		},
		func(rec assistantwire.PlanTurn1Failover) bool {
			if plan != nil {
				if _, err := s.editPlanTask(linkCtx, plan.ID, idx, nil, func(pTask *PlanTask) error {
					if pTask.Turn1Failover != nil {
						return errors.New("turn1 failover already recorded")
					}
					cp := rec
					pTask.Turn1Failover, pTask.StartOpID, pTask.startAttempt, pTask.dispatchActionKey = &cp, "", nil, ""
					return nil
				}); err != nil {
					return false
				}
			}
			if err := s.markWorkTurn1FailoverDone(linkCtx, machine, c.SessionID, origTurnAt, true); err != nil {
				revertPlanFailover()
				return false
			}
			s.cancelTaskSettleTimer(machine, c.SessionID)
			return true
		},
		func() {
			revertPlanFailover()
			s.revertWorkTurn1FailoverDone(linkCtx, machine, c.SessionID, origTurnAt)
		},
		func() error {
			if oldAgent.SessionID == "" {
				return nil
			}
			sctx, scancel := context.WithTimeout(linkCtx, 10*time.Second)
			err := s.stopContinuedAgent(sctx, oldAgent, c, true, nil)
			scancel()
			if err != nil && !taskapp.StopErrSaysSessionGone(err, oldAgent.SessionID) && !taskapp.IsNoTerminalStopError(err) {
				return fmt.Errorf("stop old session %s/%s: %w", machine, short(c.SessionID), err)
			}
			s.endSessionCards(machine, c.SessionID)
			if err := s.releaseStoppedAgents(linkCtx, todo.ID, []TodoAgent{oldAgent}); err != nil {
				return fmt.Errorf("release old session %s/%s: %w", machine, short(c.SessionID), err)
			}
			return nil
		},
		func(err error) {
			s.reportWorkTurn1FailoverFailure(linkCtx, todo, plan, idx, machine, "retire old", err)
			settleAfterClaim = true
		},
		func(targetMachine string, backupWire assistantwire.ResolvedLaunchWire, failedL, failedM, toL, toM, toEff, prompt, cwd string, readonly bool) (string, string, string, string, error) {
			if pt != nil {
				return s.launchWorkTurn1PlanReplacement(ctx, linkCtx, todo, plan, idx, *pt, effectivePreset, upstreamClass, machine, targetMachine, failedL, failedM, toL, toM, toEff)
			}
			backupWire.Todo, backupWire.Workdir = todo.ID, cwd
			if custodyWire.DelegatedReadScopes != nil {
				backupWire.DelegatedReadScopes = custodyWire.DelegatedReadScopes
			}
			params := agentdelivery.BuildWorkTurn1AgentStartParams(todo.ID, todo.Title, cwd, prompt, readonly, custodyWire, c, backupWire, s.models().StartAgentForResolved(linkCtx, backupWire))
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
			newSess, err := s.startResolved(sctx, backupWire, params, launchCustodyMeta{ParentKind: db.CustodyParentConversation, ParentSession: cmp.Or(supervisorOf(todo), todo.Origin), Origin: "assistant_start", TodoID: todo.ID})
			scancel()
			if err != nil {
				return "", "", "", "", err
			}
			mid := cmp.Or(newSess.MachineID, targetMachine)
			if lerr := s.linkTodoAgent(linkCtx, todo.ID, mid, newSess.SessionID, todo.Title, cmp.Or(newSess.Cwd, cwd), cmp.Or(newSess.Agent, backupWire.Agent, backupWire.Runtime)); lerr != nil {
				s.stopOrphanTurn1Replacement(linkCtx, mid, newSess.SessionID)
				return "", "", "", "", lerr
			}
			_ = s.markWorkTurn1FailoverDone(linkCtx, mid, newSess.SessionID, time.Time{}, false)
			s.ensureSupervisor(linkCtx, todo.ID)
			return mid, newSess.SessionID, cmp.Or(newSess.Launcher, toL), cmp.Or(newSess.Model, backupWire.EffectiveModel(), toM), nil
		},
		func(targetMachine string, err error) {
			s.reportWorkTurn1FailoverFailure(linkCtx, todo, plan, idx, targetMachine, "replacement launch", err)
		},
		func(newMid, newSID, notice string) {
			started = proto.Session{MachineID: newMid, SessionID: newSID}
			body := noticeBody{Text: notice}
			if todo.Origin != "" {
				_, _ = s.appendFeedOnce(linkCtx, turnrecovery.WorkTurn1FailoverFeedID(todo.Origin, todo.ID), todo.Origin, feedNotice, todo.ID, body)
			}
			if v := todo.Supervision; v != nil && v.Supervisor != "" && v.Supervisor != todo.Origin {
				_, _ = s.appendFeedOnce(linkCtx, turnrecovery.WorkTurn1FailoverFeedID(v.Supervisor, todo.ID), v.Supervisor, feedNotice, todo.ID, body)
			}
			s.snapshotStale()
		})
	return handled, false
}

func (s *Service) launchWorkTurn1PlanReplacement(ctx, linkCtx context.Context, todo Todo, plan *TaskPlan, idx int, pt PlanTask, effectivePreset, upstreamClass, machine, targetMachine, failedL, failedM, toL, toM, toEff string) (string, string, string, string, error) {
	repl := pt
	repl.planID, repl.planIndex, repl.freshRerun = plan.ID, idx, true
	repl.Resolved, repl.Dispatch, repl.Placement, repl.Queue, repl.Start = nil, nil, nil, nil, nil
	repl.StartOpID, repl.startAttempt, repl.dispatchActionKey, repl.callerPick, repl.preStartSessionIDs, repl.startAttemptAt = "", nil, "", nil, nil, time.Time{}
	repl.Error, repl.ErrorCode, repl.ErrorArgs, repl.RetryWith = "", "", nil, nil
	repl.turn1SkipLauncher, repl.turn1SkipModel = "", ""
	if effectivePreset != "" {
		repl.Tier = effectivePreset
		repl.Launcher, repl.Model, repl.Runtime, repl.Channel = "", "", "", ""
		if targetMachine == machine {
			repl.turn1SkipLauncher, repl.turn1SkipModel = failedL, failedM
		}
	} else {
		repl.Launcher, repl.Model, repl.Effort, repl.Runtime, repl.Channel, repl.LauncherDefaultModel, repl.defaulted = toL, toM, toEff, "", "", toM == "", false
	}
	if targetMachine != machine {
		from, _ := s.machineByName(ctx, machine)
		alt, _ := s.machineByName(ctx, targetMachine)
		repl.Machine, repl.MachinePolicy = cmp.Or(alt.ID, targetMachine), machineFixed
		if repl.scratchWorkspace() {
			repl.Cwd, repl.WorkspaceResolved = "", nil
		} else {
			repl.Cwd, repl.WorkspaceResolved = s.rerouteCwd(ctx, pt, from, alt), nil
		}
		fromName := firstNonEmpty(from.Name, from.ID, machine)
		if pt.Reroute != nil && strings.TrimSpace(pt.Reroute.FromMachine) != "" {
			fromName = pt.Reroute.FromMachine
		}
		repl.Reroute = &PlanReroute{FromMachine: fromName, ToMachine: firstNonEmpty(alt.Name, alt.ID, targetMachine)}
	} else if repl.WorkspaceResolved != nil && (repl.WorkspaceResolved.Created || repl.WorkspaceResolved.Reused) {
		ws := *repl.WorkspaceResolved
		ws.Created, ws.Reused = false, true
		repl.WorkspaceResolved = &ws
	}
	repl.run, _ = s.readTodoRun(linkCtx, todo.ID)
	defer func() {
		if repl.admissionRelease != nil {
			repl.admissionRelease()
		}
		s.releaseTaskWorkspace(repl.TodoID)
	}()
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), repl.planStartTimeout())
	mid, sid, err := s.startTaskAgent(managerhost.WithAgentStartTime(sctx, time.Now().UTC()), &repl, true)
	scancel()
	if err != nil {
		return "", "", "", "", err
	}
	actualL, actualM := cmp.Or(repl.Launcher, toL), cmp.Or(repl.Model, toM)
	finalNotice := turnrecovery.WorkTurn1SwitchNotice(s.lang(ctx), failedL, failedM, actualL, actualM, upstreamClass)
	repl.noteWhy(finalNotice)
	if repl.Reroute != nil {
		repl.Reroute.Reason = finalNotice
	}
	s.restage(linkCtx, repl.TodoID, func(st *todoStage) {
		st.NoReportChannelSessions = taskapp.RecordNoReportChannel(st.NoReportChannelSessions, s.canonical(mid), sid, repl.verifiedReportChannel)
	})
	lerr := s.linkPlanAgent(linkCtx, repl, mid, sid, false)
	if errors.Is(lerr, db.ErrTodoCompleted) {
		lerr = s.linkPlanAgent(linkCtx, repl, mid, sid, true)
	}
	if lerr != nil {
		s.stopOrphanTurn1Replacement(linkCtx, mid, sid)
		return "", "", "", "", lerr
	}
	_ = s.markWorkTurn1FailoverDone(linkCtx, mid, sid, time.Time{}, false)
	s.updatePlanTask(linkCtx, plan.ID, idx, repl)
	_ = s.patchPlanTask(linkCtx, plan.ID, idx, func(pTask *PlanTask) {
		pTask.Dispatch, pTask.StartOpID, pTask.startAttempt, pTask.dispatchActionKey = repl.Dispatch, "", nil, ""
		if pTask.Turn1Failover != nil {
			pTask.Turn1Failover.ToMachine, pTask.Turn1Failover.ToSession = mid, sid
			pTask.Turn1Failover.ToLauncher, pTask.Turn1Failover.ToModel = actualL, actualM
		}
	})
	return mid, sid, actualL, actualM, nil
}
