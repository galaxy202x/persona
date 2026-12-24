package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func listTodoDecisions(ctx context.Context, s *Service, id string) ([]db.TodoDecisionRow, error) {
	return lifecycleapi.LiveDecisions(ctx, s.todoDB(), id, errNoDecisionStore)
}

// ownerCancellationDecision verifies an existing owner answer. The supervisor
// supplies the exact decision it interprets as cancelling this follow-up; notes
// and agent-created decisions cannot substitute for the owner's recorded choice.
func (s *Service) ownerCancellationDecision(ctx context.Context, t Todo, id string) (db.TodoDecisionRow, error) {
	rows, err := listTodoDecisions(ctx, s, t.ID)
	if err != nil {
		return db.TodoDecisionRow{}, err
	}
	if d, ok := taskapp.FindOwnerCancellationDecision(rows, t.ID, id, askDecisionPrefix, timeKeyLayout, t.CreatedAt, t.ReopenedAt,
		func(d db.TodoDecisionRow) bool { return s.verifiedChatCancellation(ctx, t, d) },
		func(d db.TodoDecisionRow) bool {
			ask, ok := s.askCopy(t.ID)
			chosen := ask.Chosen
			if chosen == "" && ask.Response == "" && ask.TextDelivery == "" {
				chosen = ask.Recommend
			}
			return ok && decideAsk(&ask) && !ask.AcceptedAt.IsZero() && !ask.ByDefault && !ask.ByAssistant && !ask.BySupervisor && !ask.Superseded &&
				chosen == d.Choice && ask.Reason == d.Question && !d.CreatedAt.Before(ask.AskedAt.Truncate(time.Microsecond)) && !acceptAskStale(&ask, t)
		}); ok {
		return d, nil
	}
	return db.TodoDecisionRow{}, errors.New("owner_cancel_decision_id needs a current owner answer on this follow-up; an agent note or an unverified manual entry is not an owner cancellation")
}

func (s *Service) ownerAbandonedFollowUp(ctx context.Context, target Todo, f recordedFinding) bool {
	if d, ok := f.OwnerAbandonments[target.ID]; ok {
		rows, err := listTodoDecisions(ctx, s, target.ID)
		return err == nil && taskapp.OwnerAbandonedDecisionActive(d, rows, f.ReportedAt, target.ReopenedAt)
	}
	return false
}

// setDeletedFollowUpAbandonmentsLocked archives (mark=true) or clears (mark=false) owner abandonment markers under todos.writing and supervise.writeMu.
func setDeletedFollowUpAbandonmentsLocked(ctx context.Context, s *Service, child Todo, mark bool, parents ...string) ([]string, error) {
	if mark {
		for _, r := range s.investigationReceivedFindings(child.ID) {
			parents = append(parents, r.ParentID)
		}
		slices.Sort(parents)
		parents = slices.Compact(parents)
	}
	load := func() ([]db.TodoDecisionRow, error) { return listTodoDecisions(ctx, s, child.ID) }
	now, done := time.Now().UTC(), []string(nil)
	for _, pid := range parents {
		parentTodo, _ := s.todoNow(pid)
		var verifyErr error
		_, changed, err := s.updateSupervisionGuardedLockedAt(ctx, pid, now, nil, func(v *Supervision) bool {
			if v.Investigation == nil {
				return false
			}
			var mutated bool
			for i := range v.Investigation.Items {
				f := &v.Investigation.Items[i]
				if !slices.Contains(f.Disposition.followUpIDs(), child.ID) {
					continue
				}
				did, aerr := taskapp.UpdateDeletedOwnerAbandonment(&f.DeletedAbandonments, child.ID, mark, f.OwnerAbandonments[child.ID], f.ReportedAt, child.ReopenedAt, findingActionMet(child.Supervision, f.Next) || followUpFact(parentTodo, child).CompletedMet(f.Next), load)
				if aerr != nil {
					verifyErr = aerr
					return false
				}
				mutated = mutated || did
			}
			return mutated
		}, nil)
		if err = cmp.Or(verifyErr, err); err != nil {
			return done, err
		}
		if changed {
			done = append(done, pid)
		}
	}
	return done, nil
}

// recordFollowUpAbandonment persists the owner's choice on each source finding
// before cancellation. A later close failure leaves an honest, retryable record,
// never a false completed action. Every source supervisor must authorize it.
func (s *Service) recordFollowUpAbandonment(ctx context.Context, self string, t Todo, decisionID string) error {
	current, ok := s.todoNow(t.ID)
	if !ok || !s.canReviewLedger(ctx, self, current, current.Supervision) {
		return errors.New("only the follow-up's current supervisor may record owner cancellation")
	}
	t = current
	received := s.investigationReceivedFindings(t.ID)
	if len(received) == 0 {
		return errors.New("owner_cancel_decision_id applies to a received investigation follow-up")
	}
	if t.Cancelled() {
		for _, r := range received {
			if r.Finding.OwnerAbandonments[t.ID].ID != decisionID || !s.ownerAbandonedFollowUp(ctx, t, r.Finding) {
				return errors.New("the recorded owner cancellation no longer matches this follow-up")
			}
		}
		return nil
	}
	d, err := s.ownerCancellationDecision(ctx, t, decisionID)
	if err != nil {
		return err
	}
	takeoverParents := map[string]string{}
	for _, r := range received {
		parent, ok := s.todoNow(r.ParentID)
		if !ok {
			return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
		}
		if !s.canReviewLedger(ctx, self, parent, parent.Supervision) {
			sup, allowed := s.findingsTakeoverSupervisor(ctx, self, parent)
			if !allowed {
				return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
			}
			takeoverParents[r.ParentID] = sup
		}
		if d.CreatedAt.Before(r.Finding.ReportedAt.Truncate(time.Microsecond)) {
			return errors.New("the owner decision predates the received finding")
		}
	}
	for _, r := range received {
		var changed bool
		takeoverSup := takeoverParents[r.ParentID]
		_, _, err := s.updateSupervisionGuarded(ctx, r.ParentID, func(parent Todo) bool {
			child, ok := s.todoNow(t.ID)
			parentAllowed := s.canReviewLedger(ctx, self, parent, parent.Supervision) ||
				takeoverSup != "" && s.isMain(ctx, self) && parent.Supervision != nil && parent.Supervision.Supervisor == takeoverSup
			return ok && s.canReviewLedger(ctx, self, child, child.Supervision) &&
				(child.ReopenedAt == nil || !d.CreatedAt.Before(child.ReopenedAt.Truncate(time.Microsecond))) &&
				parentAllowed
		}, func(v *Supervision) bool {
			if v.Investigation == nil {
				return false
			}
			for i := range v.Investigation.Items {
				f := &v.Investigation.Items[i]
				if f.ID != r.Finding.ID || !f.ReportedAt.Equal(r.Finding.ReportedAt) || f.investigationFinding != r.Finding.investigationFinding || !slices.Contains(f.Disposition.followUpIDs(), t.ID) {
					continue
				}
				if f.OwnerAbandonments == nil {
					f.OwnerAbandonments = make(map[string]db.TodoDecisionRow)
				}
				f.OwnerAbandonments[t.ID] = d
				delete(f.DeletedAbandonments, t.ID)
				changed = true
				return true
			}
			return false
		})
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("the source finding changed; read its current binding before cancelling")
		}
	}
	return nil
}
