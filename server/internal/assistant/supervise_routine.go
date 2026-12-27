package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
)

// Use the same two-minute window as the conversation relay. OwnerWork records verified direct input.
func (limits relayTimings) recentOwnerInput(t Todo, now time.Time) bool {
	for _, a := range t.Agents {
		if t.Supervision != nil && a.ReleasedAt == nil && a.DismissedAt == nil {
			if w := t.Supervision.ownerSessionWork(a.MachineID, a.SessionID); w != nil && w.Instruction != nil {
				if age := now.Sub(w.Instruction.At); age >= 0 && age < limits.present {
					return true
				}
			}
		}
	}
	return false
}

// An owner wait is an idle-shaped stop whose work identity is stored with the wait (including older outbox entries).
func ownerWaitSignal(t Todo, g superviseSignal) bool {
	return g.Kind == sigIdle && t.Supervision != nil && t.Supervision.Waits != nil &&
		g.Key == t.Supervision.Waits.Work.UTC().Format(time.RFC3339Nano)
}

func (limits relayTimings) routineSupervisionSuppressed(t Todo, g superviseSignal, now time.Time) bool {
	return limits.routineSupervisionSuppressedAt(t, g, now, true)
}

func (limits relayTimings) routineSupervisionSuppressedAt(t Todo, g superviseSignal, now time.Time, includeOwnerInput bool) bool {
	switch g.Kind {
	case sigOwnerPresent:
		// Only the generic reminder is redundant; expired cards still need the supervisor's direct path.
		key, _, waiting := ownerPresentTodoWait(t)
		return includeOwnerInput && waiting && g.Key == key && limits.recentOwnerInput(t, now)
	case sigIdle:
		if g.Handoff || ownerWaitSignal(t, g) || t.DoneAt == nil && g.supervisorFollowUp() {
			return false // deliver the decision or handoff itself
		}
	case sigOrphaned, sigEstimateDue, sigOverdue, sigStalled, sigForegroundStalled, sigNoProgress, sigUnjudged, sigInterrupted, sigOutageRecovery:
	default:
		return false
	}
	return t.DoneAt != nil || ownerwait.SuppressesRoutineSignal(triageReviewState(t), g.Kind == sigStalled) ||
		t.Supervision != nil && t.Supervision.Waits != nil || includeOwnerInput && limits.recentOwnerInput(t, now)
}

// signalAgain raises g, which the watch works out anew at each pass. Suppressed signals are not written;
// only one held back solely for recent owner input keeps its task attended in sweepMatters when queueable.
func (s *Service) signalAgain(ctx context.Context, g superviseSignal, now time.Time) {
	if g.Kind == sigStalled || g.Kind == sigNoProgress {
		if handled, known := s.stalledHandled(ctx, g.Todo, g.Kind, g.Session, g.Key); known && handled {
			return
		}
	}
	if t, ok := s.todoNow(g.Todo); ok {
		byWait := relayTimings{}.routineSupervisionSuppressedAt(t, g, time.Time{}, false) || s.ownerCardSuppressesIdle(t, g)
		if byWait || s.relays.timings().routineSupervisionSuppressedAt(t, g, now, true) {
			if g.askOnly = true; !byWait && s.signalReplacing(nil, g) {
				s.supervise.heldBack.Add(g.Todo)
			}
			return
		}
	}
	s.signal(g)
}

func (s *Service) routineSignalSuppressed(g superviseSignal, now time.Time) bool {
	t, ok := s.todoNow(g.Todo)
	return ok && (s.relays.timings().routineSupervisionSuppressedAt(t, g, now, true) || s.ownerCardSuppressesIdle(t, g))
}

func (s *Service) routineSignalSuppressedByWait(g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	return ok && (relayTimings{}.routineSupervisionSuppressedAt(t, g, time.Time{}, false) || s.ownerCardSuppressesIdle(t, g))
}

func (s *Service) ownerCardSuppressesIdle(t Todo, g superviseSignal) bool {
	return g.Kind == sigIdle && !g.Handoff && !g.supervisorFollowUp() &&
		t.Supervision != nil && (ownerWaitSignal(t, g) || t.Supervision.state(t) == reviewNeedsUser) &&
		s.ownerCardAlreadyPending(t)
}
