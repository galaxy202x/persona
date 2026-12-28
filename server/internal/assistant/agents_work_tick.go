package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- the tick ----

// workLoop runs the tick until ctx ends.
func (s *Service) workLoop(ctx context.Context) {
	t := time.NewTicker(workEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.checkToolLoops(ctx)
			if s.workActive(ctx) {
				s.workTick(ctx, now)
			}
		}
	}
}

// workTick: due wakes go out, cards past their day go, turns that ended unseen while the manager was away (or whose
// triage failed a while ago) are triaged, and the number of unread sessions is sampled.
func (s *Service) workTick(ctx context.Context, now time.Time) {
	if !s.loadWork(ctx) {
		return
	}
	v := s.newWorkView(ctx)
	full := s.workOn(ctx) // off: only transient errors' "Continue" (transient_retry)
	s.work.mu.Lock()
	s.work.init()
	due, quotaDue, waits, cards, agents, sample, prune, backfill := agentdelivery.ScanWorkTickEntries(
		s.work.entries, now, full, &s.work.sampleAt, &s.work.pruneAt, &s.work.backfillAt, workSampleGap, workBackfillEvery,
	)
	s.work.mu.Unlock()
	for _, k := range quotaDue {
		if c, ok := v.session(k[0], k[1]); ok && s.protectedQuotaWait(ctx, k[0], c) {
			due = append(due, k)
		}
	}
	for _, k := range waits {
		if s.agentStopped(v, agents[k]) {
			due = append(due, k)
		}
	}
	for _, k := range due {
		if e, ok := s.workEntry(k); ok && e.Work.CI != nil {
			s.startCIPoll(ctx, k, now)
			continue
		}
		s.workWake(ctx, v, k, now)
	}
	for _, k := range cards {
		s.cardTick(ctx, v, k, now)
	}
	if backfill {
		s.backfillWork(ctx, v, now)
	}
	if sample {
		s.sampleWork(v)
	}
	if st := s.workDB(); prune && st != nil {
		if err := st.PruneSessionWork(ctx, now.Add(-workKeep)); err != nil {
			s.logf("work: prune: %v", err)
		}
		s.ownerWords().Prune(ctx, now.Add(-workKeep)) // the queue of the owner's words is kept as long
	}
}

// agentStopped: the agent a session waits for is not working any more (or is gone).
func (s *Service) agentStopped(v *workView, a proto.WorkAgent) bool {
	if _, ok := v.device(string(a.MachineID)); !ok {
		return false // its machine is away: the fallback wake decides
	}
	c, ok := v.session(string(a.MachineID), string(a.SessionID))
	return !ok || c.Status != proto.StatusWorking
}

// wakeWaitersOn: sid on machine stopped; agents waiting for it are due now.
func (s *Service) wakeWaitersOn(machine, sid string) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	now := time.Now().UTC()
	for _, e := range s.work.entries {
		if a := e.Work.Agent; e.WakeAt != nil && e.Work.On == proto.WaitAgent && a != nil && a.MachineID == wireids.MachineID(machine) && a.SessionID == wireids.SessionID(sid) {
			e.WakeAt, e.Work.WakeAt = &now, now
		}
	}
}

// workGuard: the manager may act on e now — the session is still stopped on the same turn, nothing pending or queued,
// not looked at in herdr (apart from an open task's mechanical transient retry), its machine up, and its todo not
// completed. ownCard: the manager's card for it may be pending.
func (s *Service) workGuard(v *workView, e db.SessionWork, ownCard bool) (proto.Session, string) {
	d, devOK := v.device(e.MachineID)
	if !devOK || !d.Reachable {
		return proto.Session{}, "offline"
	}
	c, ok := v.session(e.MachineID, e.SessionID)
	if v.failed[e.MachineID] {
		return c, "offline" // the hub could not say: nothing is decided on it now
	}
	closed, err := s.completedTodo(v.ctx, e.MachineID, e.SessionID)
	if err != nil {
		return c, "todo state unavailable"
	}
	dirKey := func(dir string) string { return managedworkspace.HomeDirKey(dir, d.Home, d.HomeReal) }
	if closed || (ok && s.isSupersededWorkspaceOrphanWithKey(v.ctx, e.MachineID, c, dirKey)) {
		return c, "task done"
	}
	if !ownCard && s.followUpsHeld(e.MachineID, e.SessionID) {
		return c, "held: the owner said this task is not what they asked" // until its supervisor looks (decision.go)
	}
	if !ownCard && s.parkedSession(e.MachineID, e.SessionID) {
		return c, "held: its task is parked" // a turn of its agent would end the parking (parked.go)
	}
	if why := turnrecovery.WorkGuardSessionReason(c, ok, e.Work, e.InteractionID, ownCard, sameTurn(c, e.TurnAt), turnread.OwnerQueuedInput(c), sessionTurnErrorCode(c), func() bool {
		_, open := s.openTodoOfAgent(e.MachineID, e.SessionID)
		protected := !e.Work.ResetsAt.IsZero() && s.protectedQuotaWait(v.ctx, e.MachineID, c)
		return turnread.MechanicalWakeSurvivesIdle(e.Work, protected, open)
	}); why != "" {
		return c, why
	}
	if !ownCard && e.Work.On == proto.WaitTransient {
		if _, allow, _, _, why := s.inboxTransientGuard(v.ctx, v, e.MachineID, c, e.OwnerContinued); !allow {
			return c, why
		}
	}
	return c, ""
}

func (s *Service) clearWorkWakeAndCI(ctx context.Context, before db.SessionWork) {
	e := before
	agentdelivery.ClearWakeOrRuntimeWait(&e)
	e.OwnerContinued = false
	if before.Work.CI != nil {
		s.replaceCI(before, e)
		return
	}
	s.putWork(ctx, e)
}

func (s *Service) applyWorkWakeGuard(ctx context.Context, k [2]string, e db.SessionWork, now time.Time, postFailover bool) (proto.Session, bool) {
	c, why := s.workGuard(s.newWorkView(ctx), e, false)
	if retired, recovered := retiredRetry(c, e); recovered {
		s.putWork(ctx, retired)
		return proto.Session{}, false
	}
	if why == "" && postFailover {
		if turnrecovery.WorkTurn1HasPendingInput(c) {
			why = "input queued"
		} else if len(s.pendingInteractionsForSession(k[0], k[1])) > 0 {
			why = "asking"
		}
	}
	switch why {
	case "":
		return c, true
	case "offline", "todo state unavailable", "inbox state unavailable":
		before := e
		at := now.Add(time.Minute).UTC() // try again when it is back
		e.WakeAt, e.Work.WakeAt = &at, at
		if before.Work.CI != nil {
			s.replaceCI(before, e)
		} else {
			s.putWork(ctx, e)
		}
		return proto.Session{}, false
	default:
		s.logf("work %s/%s: not woken: %s", k[0], short(k[1]), why)
		s.clearWorkWakeAndCI(ctx, e)
		return proto.Session{}, false
	}
}

// workWake sends what is due for k: "Continue" after a transient error, the continue once a usage limit reset, or a
// wake for a wait.
func (s *Service) workWake(ctx context.Context, v *workView, k [2]string, now time.Time) {
	s.work.mu.Lock()
	s.work.init()
	if s.work.retrying == nil {
		s.work.retrying = map[[2]string]bool{}
	}
	if s.work.retrying[k] {
		s.work.mu.Unlock()
		return
	}
	s.work.retrying[k] = true
	s.work.mu.Unlock()
	defer func() {
		s.work.mu.Lock()
		delete(s.work.retrying, k)
		s.work.mu.Unlock()
	}()
	e, ok := s.workEntry(k)
	if !ok || e.WakeAt == nil || e.Work.On == proto.WaitTransient && e.WakeAt.After(now) || !e.Work.RetiredAt.IsZero() {
		return
	}
	// Read again right before acting: the pass's view may be a send or two old.
	c, ok := s.applyWorkWakeGuard(ctx, k, e, now, false)
	if !ok {
		return
	}
	sw := s.triageSwitches(ctx)
	var inboxOrigin bool
	retrySess := c
	if e.Work.On == proto.WaitTransient {
		if !c.Assistant && sw.transientOn() {
			if todo, open := s.openTodoOfAgent(k[0], k[1]); open && s.tasks.starts.TaskStartOnWay(todo.ID) {
				return
			}
			if e.Retries == 0 && !e.Turn1FailoverDone && len(c.Queued) == 0 && c.QueuedRelayed == 0 {
				if handled, retryLater := s.tryWorkTurn1Failover(ctx, k[0], c, e); handled || retryLater {
					return
				}
				var still bool
				if e, still = s.workEntry(k); !still || e.WakeAt == nil || !e.Work.RetiredAt.IsZero() {
					return
				}
				if c, ok = s.applyWorkWakeGuard(ctx, k, e, now, true); !ok {
					return
				}
				retrySess = c
			}
		}
		if !turnErrorTransient(c) && !s.invalidArgumentRecovers(ctx, c) {
			s.clearWorkWakeAndCI(ctx, e)
			return
		}
		inbox, _, originErr := s.inboxSessionInfo(ctx, k[0], c)
		if originErr {
			at := now.Add(time.Minute).UTC()
			e.WakeAt, e.Work.WakeAt = &at, at
			s.putWork(ctx, e)
			return
		}
		if inbox {
			inboxOrigin = true
			targetLauncher, targetModel, cross, stop := s.peekInboxTransientTarget(ctx, k[0], c)
			if stop {
				clearWorkWake(&e)
				e.OwnerContinued = false
				e.Work.Line = stoppedTransientLine(s.lang(ctx), c, cmp.Or(e.Work.Wait, c.TurnError), false)
				s.putWork(ctx, e)
				if cross {
					s.kickInboxIfLooking(ctx, k[0], c.SessionID)
				}
				return
			}
			retrySess = turnrecovery.InboxRetryTargetSession(c, targetLauncher, targetModel)
		}
		if stopped, backup := s.stopTransientRetry(ctx, k[0], retrySess, &e, s.triageCfg(ctx)); stopped {
			if upstreamInvalidArgument(c) {
				s.finishInvalidArgumentStop(ctx, v, k[0], c, &e)
				return
			}
			s.putWork(ctx, e)
			if backup && sw.transientOn() {
				s.tryGatewayFallback(ctx, k[0], c)
			}
			s.settleRateLimitStop(ctx, c, e)
			if !c.Assistant && !transientRateLimited(c) {
				s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), k[0], c.SessionID)
			}
			return
		}
	}
	if !sw.wakes(e.Work) && !(!sw.Enabled && sw.transientOn() && !e.Work.ResetsAt.IsZero() && s.protectedQuotaWait(ctx, k[0], c)) {
		s.clearWorkWakeAndCI(ctx, e) // turned off since it was set
		return
	}
	if e.Work.CloseoutAsk == closeoutAskPending {
		s.sendCloseoutAsk(ctx, e, c, now)
		return
	}
	if e.Work.CI != nil {
		closed, _, err := s.ciClosedTodo(ctx, e.MachineID, e.SessionID, e.Work.CI.TodoProof, proto.WorkState{}, time.Time{})
		if err != nil || closed {
			current := e
			if err != nil {
				at := now.Add(time.Minute).UTC()
				current.WakeAt, current.Work.WakeAt = &at, at
			} else {
				agentdelivery.CancelCIWatch(&current)
			}
			s.replaceCI(e, current)
			return
		}
	}
	if e.Work.CI != nil && e.Work.CI.Message != "" {
		_, guest, err := s.guestOf(ctx, e.MachineID, e.SessionID)
		if err != nil || guest {
			current := e
			at := e.Work.CI.FallbackAt
			if at.Before(now) {
				at = now.UTC()
			}
			current.Work.CI = nil
			current.WakeAt, current.Work.WakeAt = &at, at
			s.replaceCI(e, current)
			return
		}
		s.deliverCI(ctx, e, now)
		return
	}
	polled := e
	ciLine, handled := s.pollCI(ctx, polled, c, now)
	if handled {
		return
	}
	if ciLine != "" {
		var still bool
		e, still = s.workEntry(k)
		if !still || !sameCIWatch(polled, e) {
			return
		}
		if latest, why := s.workGuard(s.newWorkView(ctx), e, false); why != "" {
			return
		} else {
			c = latest
		}
	}
	pace := s.models().AcquireWorkerWake(ctx, k[0], retrySess, e.Work.On == proto.WaitTransient && transientRateLimited(c), s.triageCfg(ctx), now)
	if pace.Action == assistantwire.ChannelPaceDefer {
		at := pace.RetryAt.UTC()
		e.WakeAt, e.Work.WakeAt = &at, at
		s.putWork(ctx, e)
		s.logf("work %s/%s: deferred by shared 429 %s until %s", k[0], short(k[1]), pace.Reason, at.Format(time.RFC3339))
		return
	}
	probeToken := pace.ProbeToken
	paceSess := retrySess
	defer func() { s.models().ReleaseChannelProbe(ctx, k[0], paceSess, probeToken) }()
	var text, kind, retryModel string
	switch {
	case !e.Work.ResetsAt.IsZero():
		if !s.limitStillDue(ctx, &e, c, now) {
			s.putWork(ctx, e)
			return
		}
		e.Retries++
		text, kind = prompts.RenderAgentLimitContinue(answerLanguage(s.hello(ctx).Locale)), "limit_continued"
	case e.Work.On == proto.WaitTransient:
		if s.softFailSuppressesRetry(ctx, k[0], c) {
			clearWorkWake(&e)
			e.OwnerContinued = false
			e.Work.Line = ""
			s.putWork(ctx, e)
			s.logf("work %s/%s: auto-continue suppressed by softfail guard", k[0], short(k[1]))
			s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), e.MachineID, e.SessionID) // a settle timer: disarmed by the stop
			return
		}
		e.Retries++
		text, kind = continueText, "continued"
		if runtimeStepDesync(c) {
			text = prompts.RenderRuntimeStepDesyncContinue(answerLanguage(s.hello(ctx).Locale),
				turnrecovery.DesyncTools(c.TurnError), turnrecovery.DesyncCollision(c.TurnError))
		} else if upstreamInvalidArgument(c) {
			if e.Retries == 2 {
				if retryModel = s.invalidArgumentModel(ctx, k[0], c); retryModel == "" {
					s.finishInvalidArgumentStop(ctx, v, k[0], c, &e)
					return
				}
			}
			text = prompts.RenderUpstreamInvalidArgumentContinue(answerLanguage(s.hello(ctx).Locale),
				turnrecovery.InvalidArgumentTools(c.TurnError), retryModel)
		}
	case e.Work.On == proto.WaitExternal || e.Work.On == proto.WaitAgent:
		e.Wakes++
		wk := agentWake{Language: answerLanguage(s.hello(ctx).Locale), Attempt: e.Wakes, Wait: e.Work.Wait, Then: e.Work.Then}
		s.work.mu.Lock()
		if a, ok := s.work.approved[k]; ok && risky(e.Work.Then) && a.covers(&e.Work) {
			wk.Approved, wk.ApprovedByTask = a.then, a.task != "" // said yes to: the wake must not tell it to ask again
		}
		s.work.mu.Unlock()
		if a := e.Work.Agent; a != nil && s.agentStopped(v, *a) {
			wk.Agent = a.Label
			if as, ok := v.session(string(a.MachineID), string(a.SessionID)); ok {
				wk.AgentLine = clip(oneLine(as.LastText), 200)
			}
		}
		text, kind = renderWake(wk), "woke"
		if ciLine != "" {
			text = ciLine + "\n\n" + text
		}
	default:
		return
	}
	if ciLine != "" {
		if s.prepareCI(ctx, e, text) {
			if pending, ok := s.workEntry(k); ok {
				s.deliverCI(ctx, pending, now)
				probeToken = 0
			}
		}
		return
	}
	var inboxParams map[string]any
	if kind == "continued" {
		if inboxOrigin {
			var cross, stop bool
			inboxParams, cross, stop = s.prepareInboxTransientRetry(ctx, k[0], c)
			if stop {
				e.Retries--
				clearWorkWake(&e)
				e.OwnerContinued = false
				e.Work.Line = stoppedTransientLine(s.lang(ctx), c, cmp.Or(e.Work.Wait, c.TurnError), false)
				s.putWork(ctx, e)
				if cross {
					s.kickInboxIfLooking(ctx, k[0], c.SessionID)
				}
				return
			}
			retrySess = turnrecovery.InboxRetrySession(c, inboxParams)
		}
		s.logf("work %s/%s: auto-continue: sending %q after a transient model error (attempt %d)", k[0], short(k[1]), text, e.Retries)
	}
	attempt, delivered, err := agentdelivery.DeliverWake(ctx, e, kind, now, kind == "continued" && transientRateLimited(c), retrySess.Launcher,
		func() (db.SessionWork, bool) { return s.workEntry(k) },
		func(apply func(db.SessionWork, bool) (db.SessionWork, bool)) { s.putActiveWake(ctx, k, apply) },
		func(ctx context.Context, id string) error {
			if kind == "continued" {
				return s.sendModelRetry(ctx, e, text, retryModel, inboxOrigin, inboxParams)
			}
			return s.sendWorkText(ctx, k[0], c.SessionID, text, kind == "limit_continued", id)
		})
	if err != nil {
		s.logf("work %s/%s: %s: %v", k[0], short(k[1]), kind, err)
		return
	}
	if !delivered {
		return
	}
	probeToken = 0
	s.logf("work %s/%s: %s (%d)", k[0], short(k[1]), kind, attempt)
	s.workEvent(k[0], k[1], kind, map[string]any{"attempt": attempt, "after": now.Sub(e.TurnAt).Seconds()})
}

// continues: w's wake goes on with what the turn was doing ("Continue" after a transient error, or once a usage limit
// reset): the auto_continue switch's, not the wake switch's.
func continues(w proto.WorkState) bool { return w.On == proto.WaitTransient || !w.ResetsAt.IsZero() }

func (s *Service) limitStillDue(ctx context.Context, e *db.SessionWork, c proto.Session, now time.Time) bool {
	return agentdelivery.LimitStillDue(e, c, now, s.lang(ctx), s.location(ctx), usageLimitReset, limitContinueAt, s.logf)
}

func (s *Service) cardsUp(ctx context.Context) map[string]proto.Interaction {
	return agentdelivery.CardsUp(ctx, s.call, DeviceAll, DeviceInteractionsList, workCardTool, s.logf)
}

func (s *Service) cardBack(v *workView, e db.SessionWork, now time.Time) (*proto.Interaction, bool) {
	return agentdelivery.CardBack(e, now, workCardTTL, workByConversationReply, workByModel,
		func() (proto.Session, string) { return s.workGuard(v, e, true) },
		func(why string) bool { return s.cardSessionGone(e, why, now) },
		func(c proto.Session) proto.Interaction { return workCard(e.MachineID, c, e.Work, e.InteractionID) })
}

// workCardGoneAfter is how long a card's session may be missing from its machine's list, the machine up and listing,
// before the card goes: longer than a node, its engine's bridge or the engine itself takes to come back and list it.
var workCardGoneAfter = 10 * time.Minute

func (s *Service) cardSessionGone(e db.SessionWork, why string, now time.Time) bool {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	return cardpolicy.CardSessionGone(e.InteractionID, why, now, workCardGoneAfter, s.work.gone)
}

// cardTick: k's card is past its day, its turn went on (a turn_started the manager missed while it was away), or its
// session is gone (cardSessionGone): it goes, and the hub withdraws it when the snapshot no longer has it. One read
// back and not out yet is put back out.
func (s *Service) cardTick(ctx context.Context, v *workView, k [2]string, now time.Time) {
	e, ok := s.workEntry(k)
	if !ok || e.InteractionID == "" {
		return
	}
	if c, listed := v.session(k[0], k[1]); listed {
		if retired, recovered := retiredRetry(c, e); recovered {
			s.putWork(ctx, retired)
			return
		}
	}
	s.work.mu.Lock()
	_, out := s.work.cards[e.InteractionID]
	s.work.mu.Unlock()
	var drop, gone bool
	if out {
		c, why := s.workGuard(v, e, true)
		gone = s.cardSessionGone(e, why, now)
		drop = now.After(e.TurnAt.Add(workCardTTL)) || why == "task done" || why == "moved on" && turnrecovery.WentOn(c, e.TurnAt) || gone
	} else {
		ix, keep := s.cardBack(v, e, now)
		if ix != nil {
			s.work.mu.Lock()
			current, exists := s.work.entries[k]
			if exists && current.InteractionID == ix.ID {
				s.work.cards[ix.ID] = *ix
			}
			s.work.mu.Unlock()
			s.publishSoon()
			return
		}
		drop = !keep
	}
	if !drop {
		return
	}
	s.work.mu.Lock()
	delete(s.work.cards, e.InteractionID)
	if since := s.work.gone[e.InteractionID]; !since.IsZero() && now.Sub(since) >= workCardGoneAfter {
		gone = true // cardBack's reason for one not out
	}
	delete(s.work.gone, e.InteractionID)
	s.work.mu.Unlock()
	if !out {
		s.recordEnd(e.InteractionID, "cancelled", nil) // never put back up: nothing else ends it in the history
	}
	if gone {
		s.logf("work %s/%s: card %s withdrawn: the session is no longer on its computer", k[0], short(k[1]), e.InteractionID)
		s.workEvent(k[0], k[1], "withdrawn", map[string]any{"by": "gone"})
	}
	e.InteractionID, e.Work.InteractionID = "", ""
	s.putWork(ctx, e)
}

// backfillWork catches up missed turns and retries failed triage, a few turns per pass.
func (s *Service) backfillWork(ctx context.Context, v *workView, now time.Time) {
	n := 0
	settle := settleOf(s.triageCfg(ctx))
	full := s.workOn(ctx) // off: only the turns a transient error ended (transient_retry)
	for _, d := range v.machines() {
		if !d.Reachable {
			continue
		}
		for _, c := range v.listedSessions(d.ID) { // an archive row is offline: never unread
			if n >= 3 {
				return
			}
			transient := turnErrorTransient(c)
			_, _, turn1Eligible := agentdelivery.WorkTurn1SessionEligible(c, s.isReviewer(d.ID, c.SessionID), s.meetingHooks().TurnNow(d.ID, c.SessionID))
			mechanical := transient || turn1Eligible || s.protectedQuotaWait(ctx, d.ID, c) || s.invalidArgumentRecovers(ctx, c)
			if c.HiddenByDirectory() || (c.Assistant && !mechanical) || (c.State != proto.StateUnread && c.State != proto.StateIdle) ||
				(c.Work != nil && !turnrecovery.PrematureDoneForLateTransient(c, c.Work, transient)) ||
				now.Sub(c.UpdatedAt) > workBackfill || now.Sub(c.UpdatedAt) < settle || (!full && !mechanical) {
				continue
			}
			k := [2]string{d.ID, c.SessionID}
			s.work.mu.Lock()
			tried, ok := s.work.tried[k]
			e, had := s.work.entries[k]
			retired := had && workRetiredForTurn(e.Work, c.UpdatedAt)
			premature := had && turnrecovery.PrematureDoneForLateTransient(c, &e.Work, transient)
			alreadyTriaged := had && sameTurn(c, e.TurnAt) && (e.Work.Phase != "" || e.Work.By != "") && !premature
			s.work.mu.Unlock()
			// A stale goroutine could claim the session and block the next turn's triage.
			if retired || alreadyTriaged {
				continue
			}
			sameAttempt := ok && sameTurn(c, tried.turn)
			if sameAttempt && now.Sub(tried.at) < workRetryTriage && !premature {
				continue
			}
			retryModel := !mechanical && sameAttempt && tried.modelFailed
			if c.State == proto.StateIdle && !retryModel && !turn1Eligible && !turnrecovery.CanBackfillIdle(c, mechanical) {
				continue
			}
			if mechanical {
				priorOwner := had && turnrecovery.PriorOwnerContinued(true, e.Work, e.OwnerContinued)
				if _, allow, _, _, _ := s.inboxTransientGuard(ctx, v, d.ID, c, priorOwner); !allow {
					continue
				}
			}
			n++
			go s.triageTurn(context.WithoutCancel(ctx), s.newWorkView(ctx), d.ID, c) // a model call each: the wakes do not wait
		}
	}
}

func (s *Service) sampleWork(v *workView) {
	var all []proto.Session
	for _, d := range v.machines() {
		all = append(all, v.listedSessions(d.ID)...)
	}
	s.workEvent("", "", "sample", agentdelivery.SampleWorkCounts(all))
}

func httpsLink(u string) bool { return cardpolicy.HTTPSLink(u) }
