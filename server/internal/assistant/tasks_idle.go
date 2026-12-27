package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stopping idle terminal and reversible non-pane runtime agents (docs/assistant/todos.md "Idle Agents stop too").

// idleSeen: (machine, session) -> when the pass first saw it running. After a hub restart the first list of a machine
// (marked by idlePrimed) counts from each agent's own UpdatedAt; later sightings count from when first seen.
type idleSeen map[[2]string]time.Time

// idlePrimed is the mark of a machine whose running agents the pass has listed once since the hub started.
func idlePrimed(machine string) [2]string { return [2]string{machine, ""} }

// openTaskOf reports the activeBySession owner's open task, its last activity, and whether personal verification
// protects it. Other callers (custody and archival) keep this single-owner meaning; idle sweeps use sessionTodoGate.
func (s *Service) openTaskOf(key [2]string) (open bool, touched time.Time, userCheck bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	id, ok := s.todos.activeBySession[key]
	if !ok {
		return false, time.Time{}, false
	}
	t := s.todos.todos[id]
	if t == nil {
		return true, time.Time{}, false
	}
	return true, t.UpdatedAt, t.Supervision.state(*t) == reviewUserCheck
}

// sessionTodoProtection collects pure facts for every open to-do linked to c (SessionID or alias), optionally excluding one to-do ID.
func (s *Service) sessionTodoProtection(machine string, c proto.Session, excludeTodo ...string) idleclose.TaskProtection {
	ids, exclude := idleclose.SessionIDs(c), ""
	if len(excludeTodo) > 0 {
		exclude = excludeTodo[0]
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	activeIDs, missingActive := map[string]bool{}, false
	for k, activeID := range s.todos.activeBySession {
		if activeID != "" && activeID != exclude && s.sameMachine(k[0], machine) && slices.Contains(ids, k[1]) {
			activeIDs[activeID], missingActive = true, missingActive || s.todos.todos[activeID] == nil
		}
	}
	var facts []idleclose.TodoGateFact
	for id, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || id == exclude {
			continue
		}
		if !activeIDs[id] && !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.active() && s.sameMachine(a.MachineID, machine) && slices.Contains(ids, a.SessionID)
		}) {
			continue
		}
		facts = append(facts, idleclose.NewTodoGateFact(t.UpdatedAt, orphanWaitsOnDecision(*t), t.Supervision.state(*t) == reviewUserCheck))
	}
	return idleclose.EvaluateTodoGateProtection(facts, missingActive)
}

func rolePipelineHoldsSession(p *assistantwire.RolePipeline, machine string, ids []string, same func(string, string) bool) bool {
	if p == nil || p.ArchivedAt != (time.Time{}) || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	if d := p.Delivery; d != nil && same(string(d.Target.MachineID), machine) && slices.Contains(ids, string(d.Target.SessionID)) {
		return true
	}
	for i := len(p.StageSessions) - 1; i >= 0; i-- {
		ss := p.StageSessions[i]
		if ss.StageIndex == p.Current && same(string(ss.MachineID), machine) && slices.Contains(ids, string(ss.SessionID)) {
			return true
		}
	}
	return false
}

func rolePipelineSummaryHoldsSession(p *assistantwire.RolePipelineSummary, machine string, ids []string, same func(string, string) bool) bool {
	if p == nil || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	if h := p.Handler; h != nil && h.Kind == assistantwire.RolePipelineHandlerKindStageAgent &&
		same(h.MachineID, machine) && slices.Contains(ids, h.SessionID) {
		return true
	}
	return false
}

// sessionReleasedFromTasks reports whether c is unpinned by any active open-to-do/current stage and carries at
// least one explicitly released (non-dismissed) task link, allowing idle superseded stage workers to retire on the
// completed-tier schedule instead of remaining resident for IdleCloseHours.
func (s *Service) sessionReleasedFromTasks(machine string, c proto.Session) bool {
	ids := idleclose.SessionIDs(c)
	released := false
	var openTodoIDs []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		if t.DoneAt == nil {
			if rolePipelineSummaryHoldsSession(t.RolePipeline, machine, ids, s.sameMachine) {
				s.todos.mu.RUnlock()
				return false
			}
			openTodoIDs = append(openTodoIDs, t.ID)
		}
		for _, a := range t.Agents {
			if a.DismissedAt == nil && a.ReleasedAt != nil && s.sameMachine(a.MachineID, machine) && slices.Contains(ids, a.SessionID) {
				released = true
			}
		}
	}
	s.todos.mu.RUnlock()
	if !released {
		return false
	}
	for _, id := range openTodoIDs {
		if rolePipelineHoldsSession(s.rolePipelines.Cached(id), machine, ids, s.sameMachine) {
			return false
		}
	}
	return true
}

// closeIdleAgents retires the agents on reachable machines that have been idle for too long (idleclose.Closeable).
func (s *Service) closeIdleAgents(ctx context.Context, refused taskCloseRefused, completed doneSeen, seen idleSeen) {
	cfg := s.settings(ctx)
	idle, done := idleclose.IdleAfter(cfg.IdleCloseHours), idleclose.DoneAfter(cfg.DoneCloseMinutes)
	if (idle <= 0 && done <= 0) || !s.todosLoaded() {
		return
	}
	fleetPins, convPins := s.pinsNow().Sessions, cfg.PinnedConversations
	now := s.taskActivityNow()
	running := map[[2]string]bool{}
	closedTasks := map[[2]string]bool{}
	for _, a := range s.doneTaskAgents() {
		key := [2]string{a.machine, a.session}
		if w := completed[key]; !w.resumed || !sameTaskCompletion(w.done, a.doneAt) {
			closedTasks[key] = true
		}
	}
	for _, d := range s.devices(ctx) {
		var list []proto.Session
		var err error
		if d.Reachable {
			list, err = s.listedSessions(ctx, d.ID) // an archive row is offline: never closed, never running
		}
		if !d.Reachable || err != nil {
			for k := range seen { // an unreachable or failed machine keeps what was seen
				if k[0] == d.ID {
					running[k] = true
				}
			}
			continue
		}
		_, primed := seen[idlePrimed(d.ID)]
		seen[idlePrimed(d.ID)], running[idlePrimed(d.ID)] = now, true
		for _, c := range list {
			if !idleclose.Trackable(c) {
				continue
			}
			key := [2]string{d.ID, c.SessionID}
			if s.assistantsConversation(ctx, d.ID, c) || idleclose.SessionOrAliasPinned(d.ID, c, fleetPins, convPins, s.sameMachine) ||
				idleclose.AnySessionID(c, func(sid string) bool { return closedTasks[[2]string{d.ID, sid}] }) {
				continue
			}
			running[key] = true
			prev, ok := seen[key]
			since := idleclose.LatestSeenRunning(idleclose.SeedIdleSeen(prev, ok, primed, c.UpdatedAt, now), c, func(sid string) time.Time {
				if w := completed[[2]string{d.ID, sid}]; w.resumed {
					return w.running
				}
				return time.Time{}
			})
			seen[key] = since
			if idleclose.Busy(c) {
				seen[key] = now
				continue
			}
			tp := s.sessionTodoProtection(d.ID, c)
			if !tp.HasActiveOrUnknownTask() && s.sessionReleasedFromTasks(d.ID, c) {
				tp = tp.WithReleased(true)
			}
			decision := idleclose.Closeable(c, since, now, idle, done, tp)
			if !decision.ShouldClose() || idleclose.AnySessionID(c, func(sid string) bool { return s.sessionActivityReason(ctx, d.ID, sid, now) != "" }) {
				continue
			}
			if r, ok := refused[key]; ok && idleclose.RefusalActive(r.updated, c.UpdatedAt, r.at, now, taskCloseRetry) {
				continue
			}
			if s.retireAgent(ctx, refused, "idle", d.ID, c, now) {
				if decision.Tier() == idleclose.TierDone {
					s.logf("idle close: tier=done machine=%s session=%s quiet=%s", d.ID, c.SessionID, decision.Quiet().Round(time.Second))
				}
				delete(seen, key)
			}
		}
	}
	for k := range seen {
		if !running[k] {
			delete(seen, k)
		}
	}
}
