//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/db"
)

func findingReceiver(t *testing.T, s *Service, title, notes, supervisor, criterion string, source ...string) Todo {
	receiver, err := s.newTodo(t.Context(), title, notes, "conv1", "", false)
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(t.Context(), receiver.ID, supervisor, []string{criterion}, 0, source...))
	return receiver
}

func askOwnerToStop(t *testing.T, s *Service, id, recommend string) *acceptAsk {
	reviewTask(t, s, id, map[string]any{
		"prior_decision": "none in fixture", "new_context": "new fixture context", "verdict": reviewNeedsUser,
		"why_owner": whyPriority, "reason": "Continue the recovery?", "recommend": recommend,
		"options":         []map[string]string{{"label": "Stop work", "leads_to": "Abandon the recovery"}, {"label": "Continue", "leads_to": "Keep investigating"}},
		"cost_of_waiting": "No dependent work is blocked",
	})
	waitFor(t, "owner card", func() bool { return askOf(s, id) != nil })
	return askOf(s, id)
}

func TestInvestigationOwnerCancellationRecordsSourceAndClosesFollowUp(t *testing.T) {
	for _, scenario := range []string{"recommended", "alternative", "both abandoned", "completed", "ongoing", "unauthorized", "superseded", "reopened", "pending", "reopened_open", "superseded_open"} {
		t.Run(scenario, func(t *testing.T) { testOwnerCancellation(t, scenario) })
	}
}

func testOwnerCancellation(t *testing.T, scenario string) {
	ctx, st := t.Context(), taskRecoveryDatabase(t)
	s, parent := findingTask(t, st)
	report := reportFindings(t, s, parent, []investigationFinding{investigateLogs})
	receiver := findingReceiver(t, s, investigateLogs.Next, "", "conv1", investigateLogs.Next)
	binding := findingDisposition{ID: investigateLogs.ID, FollowUp: receiver.ID}
	var other Todo
	switch scenario {
	case "both abandoned", "completed", "ongoing", "unauthorized":
		other = findingReceiver(t, s, investigateLogs.Next, "", "conv1", investigateLogs.Next)
		binding = findingDisposition{ID: investigateLogs.ID, FollowUps: []string{receiver.ID, other.ID}}
	}
	_, err := confirmTestFindings(s, parent.ID, report.Version, binding)
	requireSupervisionOK(t, err)
	recommend := cond(scenario == "alternative", "Continue", "Stop work")
	ask := askOwnerToStop(t, s, receiver.ID, recommend)
	rec := postAcceptFindingDrop(s, receiver, ask, "Stop work", recommend == "Continue")
	failSupervisionIf(t, rec.Code != 200, "owner answer: %d %s", rec.Code, rec.Body.String())
	rows, err := st.ListTodoDecisions(ctx, receiver.ID, false)
	failSupervisionIf(t, err != nil || len(rows) != 1, "owner ledger: %+v %v", rows, err)
	d := rows[0]
	d.CreatedAt = d.CreatedAt.UTC()
	if recommend == "Continue" {
		failSupervisionIf(t, d.Source != db.DecisionCard || d.SourceMachine != "" || d.SourceSession != "" ||
			d.SourceMessage != d.AskID || d.AskID != askDecisionPrefix+ask.AskedAt.UTC().Format(timeKeyLayout), "unexpected owner card provenance: %+v", d)
		reviewTask(t, s, receiver.ID, rolloutDecision())
		if next := askOf(s, receiver.ID); next == nil || next.AskedAt.Equal(ask.AskedAt) {
			t.Fatal("expected a replacement card")
		}
	}
	if _, err := reviewErr(s, receiver.ID, map[string]any{"verdict": reviewCancelled, "note": "Stop work"}); err == nil {
		t.Fatal("a note alone bypassed the finding guard")
	}
	cancel := func(id, decision string) {
		reviewTask(t, s, id, map[string]any{"verdict": reviewCancelled, "owner_cancel_decision_id": decision, "note": "Stop work"})
	}
	pending := scenario == "pending" || scenario == "superseded_open"
	if pending {
		requireSupervisionOK(t, s.recordFollowUpAbandonment(ctx, "conv1", receiver, d.ID))
	} else {
		cancel(receiver.ID, d.ID)
		cancel(receiver.ID, d.ID)
	}
	got := todoNow(s, receiver.ID)
	failSupervisionIf(t, !pending && (got.DoneAt == nil || got.DoneBy != db.DoneByCancelled), "not cancelled: %+v", got)
	f := todoNow(s, parent.ID).Supervision.Investigation.Items[0]
	failSupervisionIf(t, !reflect.DeepEqual(f.OwnerAbandonments[receiver.ID], d) || f.Disposition.Done != "" ||
		!slices.Equal(f.Disposition.followUpIDs(), binding.followUpIDs()), "lost binding or decision: %+v", f)
	failSupervisionIf(t, findingActionMet(got.Supervision, f.Next), "abandonment became a completed action")
	ledgers, err := st.ListTodoSupervision(ctx)
	requireSupervisionOK(t, err)
	var persisted investigationFindings
	for _, row := range ledgers {
		if row.TodoID == parent.ID {
			requireSupervisionOK(t, json.Unmarshal(row.InvestigationFindings, &persisted))
		}
	}
	failSupervisionIf(t, len(persisted.Items) != 1 || !reflect.DeepEqual(persisted.Items[0].OwnerAbandonments[receiver.ID], d), "source abandonment not durable: %+v", persisted)
	raw, _ := json.Marshal(map[string]any{"id": receiver.ID})
	out, err := s.toolTodoGet(ctx, "", "conv1", raw)
	failSupervisionIf(t, err != nil || !strings.Contains(out, "owner_abandoned_follow_ups") || !strings.Contains(out, d.ID) || !strings.Contains(out, parent.ID), "binding/decision not readable: %s %v", out, err)
	forceCancel := func(id, reason string) {
		if _, err := s.cancelTodo(ctx, id, reason, nil); lifecycleapi.InvestigationGuardKey(err) != "assistant-tasks.investigation_handoff_open" || todoNow(s, id).DoneAt != nil {
			t.Fatalf("cancelTodo bypassed investigation_handoff_open: %v", err)
		}
		row, err := st.CancelTodo(ctx, id, reason, nil, time.Now().UTC())
		requireSupervisionOK(t, err)
		s.setTodoRow(id, *row, nil)
	}
	switch scenario {
	case "both abandoned":
		card := askOwnerToStop(t, s, other.ID, "Stop work")
		answer := postAcceptFindingDrop(s, other, card, "Stop work", false)
		failSupervisionIf(t, answer.Code != 200, "second answer: %s", answer.Body.String())
		cancel(other.ID, issueDecisionRows(t, s, other.ID)[0].ID)
		_, err = confirmTestFindings(s, parent.ID, report.Version, binding)
		requireSupervisionOK(t, err)
	case "completed":
		reviewTask(t, s, other.ID, map[string]any{"verdict": reviewAccepted})
	case "unauthorized":
		forceCancel(other.ID, "No owner decision")
	case "reopened", "reopened_open":
		requireSupervisionOK(t, s.reopenTodo(ctx, receiver.ID))
		if scenario == "reopened" {
			forceCancel(receiver.ID, "No new decision")
		}
	case "superseded", "superseded_open":
		_, err = st.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: "replacement", TodoID: receiver.ID, Question: d.Question, Choice: "Continue", Source: db.DecisionManual, SupersedesID: d.ID, CreatedAt: time.Now()})
		requireSupervisionOK(t, err)
	}
	currentParent := todoNow(s, parent.ID)
	if scenario == "reopened_open" || scenario == "superseded_open" {
		live := todoNow(s, receiver.ID)
		source := currentParent.Supervision.Investigation.Items[0]
		failSupervisionIf(t, live.DoneAt != nil || source.OwnerAbandonments[live.ID].ID != d.ID ||
			s.ownerAbandonedFollowUp(ctx, live, source), "expected open follow-up with obsolete abandonment")
	}
	aggregate := s.investigationAggregateError(ctx, currentParent, currentParent.Supervision, nil)
	transition := s.investigationTransitionError(ctx, currentParent, currentParent.Supervision, nil)
	_, review := reviewErr(s, parent.ID, map[string]any{"verdict": reviewAccepted, "note": "Reviewed the findings.", "checks": completeReviewChecks(currentParent)})
	result := todoNow(s, parent.ID)
	switch scenario {
	case "unauthorized", "superseded", "reopened", "pending":
		failSupervisionIf(t, aggregate == nil || transition == nil || review == nil || result.DoneAt != nil,
			"invalid closeout: %v / %v / %v", aggregate, transition, review)
	default:
		failSupervisionIf(t, aggregate != nil || transition != nil || review != nil || result.DoneAt == nil || result.Supervision.State != reviewAccepted,
			"blocked closeout: %v / %v / %v", aggregate, transition, review)
	}
}

func TestInvestigationOwnerCancellationRejectsUnverifiedDecisions(t *testing.T) {
	for _, name := range []string{"agent", "manual without card", "missing receipt", "mismatched receipt", "invalid receipt", "partial agent", "superseded", "before report", "other task", "foreign supervisor"} {
		t.Run(name, func(t *testing.T) {
			s, parent, receiver := receivedFindingReadFixture(t, true)
			pts := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
			store := &memOwnerDropStore{profileTaskStore: pts}
			s.setStore(func() Store { return store })
			asked := decisionReceiptKey(time.Now())
			d := db.TodoDecisionRow{ID: "dec_owner", TodoID: receiver.ID, Question: "Continue?", Choice: "Stop work", Source: db.DecisionCard, SourceMessage: asked, AskID: asked, CreatedAt: time.Now().UTC()}
			switch name {
			case "agent":
				d.Source = db.DecisionAgent
			case "manual without card":
				d.Source = db.DecisionManual
				d.SourceMessage, d.AskID = "", ""
			case "missing receipt":
				d.AskID = ""
			case "mismatched receipt":
				d.AskID = decisionReceiptKey(time.Now().Add(-time.Hour))
			case "invalid receipt":
				d.SourceMessage, d.AskID = "todo:decision@invalid", "todo:decision@invalid"
			case "partial agent":
				d.SourceSession = "agent"
			case "superseded":
				d.SupersededBy = "dec_later"
			case "before report":
				d.CreatedAt = parent.Supervision.Investigation.Items[0].ReportedAt.Add(-time.Minute)
			case "other task":
				d.TodoID = "other"
			case "foreign supervisor":
				s.todos.mu.Lock()
				s.todos.todos[parent.ID].Supervision.Supervisor = "other"
				s.todos.mu.Unlock()
			}
			store.decisions = []db.TodoDecisionRow{d}
			if err := s.recordFollowUpAbandonment(context.Background(), "conv1", receiver, d.ID); err == nil {
				t.Fatal("unverified decision abandoned source")
			}
			if len(todoNow(s, parent.ID).Supervision.Investigation.Items[0].OwnerAbandonments) != 0 {
				t.Fatal("rejected cancellation mutated the source")
			}
		})
	}
	t.Run("archived_parent_supervisor_allowed_for_main", func(t *testing.T) {
		s, parent, receiver := receivedFindingReadFixture(t, true)
		store := &memOwnerDropStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
		s.setStore(func() Store { return store })
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		s.todos.mu.Lock()
		s.todos.todos[parent.ID].Supervision.Supervisor = "archived-dir"
		s.todos.mu.Unlock()
		if _, err := s.archive().Set(context.Background(), "server", "archived-dir", true, titleByUser); err != nil {
			t.Fatal(err)
		}
		d := db.TodoDecisionRow{ID: "dec_owner", TodoID: receiver.ID, Question: "Continue?", Choice: "Stop work", Source: db.DecisionCard, SourceMessage: "question-card", SourceMachine: "box", SourceSession: "agent", CreatedAt: time.Now().UTC()}
		store.decisions = []db.TodoDecisionRow{d}
		if err := s.recordFollowUpAbandonment(context.Background(), "conv1", receiver, d.ID); err != nil {
			t.Fatalf("main failed owner abandonment for archived parent: %v", err)
		}
	})
}

func TestTaskDecidedRelayCannotAuthorizeOwnerAbandonment(t *testing.T) {
	for _, recommended := range []bool{false, true} {
		t.Run(map[bool]string{false: "other option", true: "recommended"}[recommended], func(t *testing.T) {
			st := taskRecoveryDatabase(t)
			s, _, parent := findingTaskWithHub(t, st)
			report := reportFindings(t, s, parent, []investigationFinding{investigateLogs})
			ctx := context.Background()
			receiver := findingReceiver(t, s, investigateLogs.Next, "", "conv1", investigateLogs.Next)
			_, err := confirmTestFindings(s, parent.ID, report.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: receiver.ID})
			requireSupervisionOK(t, err)
			recommend := "Continue"
			if recommended {
				recommend = "Stop work"
			}
			askOwnerToStop(t, s, receiver.ID, recommend)
			raw, _ := json.Marshal(map[string]any{"todo_id": receiver.ID, "option": "Stop work", "said": "The owner told me to stop"})
			if _, err := s.toolTaskDecided(ctx, "server", "conv1", raw); err != nil {
				t.Fatal(err)
			}
			rows, err := st.ListTodoDecisions(ctx, receiver.ID, false)
			failSupervisionIf(t, err != nil || len(rows) != 1 || rows[0].SourceMachine != "server" || rows[0].SourceSession != "conv1", "relay lost its provenance: %+v %v", rows, err)
			if err := s.recordFollowUpAbandonment(ctx, "conv1", todoNow(s, receiver.ID), rows[0].ID); err == nil {
				t.Fatal("an Agent-relayed choice authorized owner abandonment")
			}
			if len(todoNow(s, parent.ID).Supervision.Investigation.Items[0].OwnerAbandonments) != 0 {
				t.Fatal("relayed choice changed source finding")
			}
		})
	}
}
