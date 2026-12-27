package askround

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// OpenLifecycle reads the same live sweep data as the overview. The to-do
// inventory caches ordinary edits; a lifecycle sweep need not change them.
func OpenLifecycle(ctx context.Context, h Host) map[string]overviewdigest.LifecycleSignals {
	reader, _ := h.Store().(overviewdigest.LifecycleReader)
	return overviewdigest.LifecycleRows(ctx, reader)
}

// SnapshotNeedsRecheck keeps the asking conversation's work eligible after the
// owner-facing card has moved to Recheck. A sweep is not a source check.
func SnapshotNeedsRecheck(state string, expiresAt, askedAt, now time.Time) bool {
	group, _ := (assistantwire.DecisionCheck{}).DecisionFreshness(assistantwire.OverviewLifecycleState(state), expiresAt, askedAt, true, now)
	return state == db.ItemLifecycleNeedsRecheck || group == assistantwire.TodoFreshnessRecheck
}

// SnapshotAskTodoBook reads the book under its lock and returns its snapshot lines and total.
func SnapshotAskTodoBook(ctx context.Context, h Host, b *AskTodoBook, loc *time.Location, now time.Time, max int,
	open func(id string) bool, userSince func(a AskTodo) bool, withChecks bool) ([]prompts.SnapshotAsked, int) {
	b.Lock()
	if !LoadAskTodos(ctx, h, b) {
		b.Unlock()
		return nil, 0
	}
	list := slices.Clone(b.List())
	b.Unlock()
	var needsRecheck func(AskTodo) bool
	if withChecks && len(list) > 0 {
		rows := OpenLifecycle(ctx, h)
		needsRecheck = func(a AskTodo) bool {
			row := rows[string(a.TodoID)]
			return SnapshotNeedsRecheck(row.State(), overviewdigest.TimeValue(row.ExpiresAt()), a.AskedAt, now)
		}
	}
	return snapshotLines(list, loc, now, max, open, userSince, needsRecheck)
}

// PlanClose is PlanFromHost with the direct-close guardrails applied: an outward ask's own asker
// may close it directly after 24h with evidence, and under 24h it falls back to the owner card.
func PlanClose(ctx context.Context, h AskerCloseHost, machine, self, id string, now time.Time, reason string) (close, questionCard bool, decide *db.TodoDecisionRow, err error) {
	close, questionCard, decide, record, err := PlanFromHost(ctx, h, machine, self, id)
	if err != nil {
		return false, false, nil, fmt.Errorf("%s: %w", AskerCloseUnreadable, err)
	}
	if !close || decide != nil || questionCard || !IsAskTodo(id) {
		return close, questionCard, decide, nil
	}
	if err := DirectAskerClose(record, now, reason); err != nil {
		if errors.Is(err, ErrOutwardAskerCloseTooSoon) {
			return close, true, decide, nil
		}
		return false, false, nil, err
	}
	return close, questionCard, decide, nil
}

// DoneEdit builds the complete/reopen edit for todo_complete, preserving the owner's evidence reason
// and marking a cardless asker close with done_by=asker_closed.
func DoneEdit(complete bool, reason string, askerClosed bool) db.TodoEdit {
	if askerClosed {
		by := db.DoneByAskerClosed
		if reason != "" {
			return db.TodoEdit{Done: &complete, DoneReason: &reason, DoneBy: &by}
		}
		return db.TodoEdit{Done: &complete, DoneBy: &by}
	}
	if reason != "" {
		return db.TodoEdit{Done: &complete, DoneReason: &reason}
	}
	return db.TodoEdit{Done: &complete}
}

// TodoListLifecycleNote renders the lifecycle suffix of a to-do list line when a question or a
// needs-recheck item makes the state relevant to the asker.
func TodoListLifecycleNote(id, state string) string {
	if state == db.ItemLifecycleNeedsRecheck || (IsAskTodo(id) && state != "") {
		return "  lifecycle_state: " + state + "\n"
	}
	return ""
}

// AskTodoGetText renders the ask metadata lines of todo_get for a question to-do.
func AskTodoGetText(a AskTodo, found bool, row overviewdigest.LifecycleSignals, loc *time.Location, layout string) string {
	var b strings.Builder
	if found {
		fmt.Fprintf(&b, "ask conversation: %s (machine %s), asked %s\n", a.SessionID, a.MachineID, a.AskedAt.In(loc).Format(layout))
		if a.CardSource != "" {
			fmt.Fprintf(&b, "ask source: %s\n", a.CardSource)
		}
		switch {
		case a.Confirmed():
			b.WriteString("ask protection: owner confirmation required\n")
		case a.IsOutward():
			b.WriteString("ask protection: outward; direct close requires a reason and 24h wait\n")
		}
	}
	if lifecycle := row.State(); lifecycle != "" {
		fmt.Fprintf(&b, "lifecycle_state: %s\n", lifecycle)
	}
	if expiresAt := overviewdigest.TimeValue(row.ExpiresAt()); !expiresAt.IsZero() {
		fmt.Fprintf(&b, "expires_at: %s\n", expiresAt.In(loc).Format(layout))
	}
	return b.String()
}

// AskTodoMatchesConversation reports whether a question to-do belongs to the asking conversation.
func AskTodoMatchesConversation(a AskTodo, convID string) bool {
	return string(a.SessionID) == convID
}

// Decision keeps the original question and round identity independent of
// source checks. The caller has already filtered empty question records.
func (a AskTodo) Decision(questions []proto.Question) assistantwire.TodoDecisionAsk {
	ask := assistantwire.TodoDecisionAsk{Outcome: "decide", Verdict: strings.Join(a.Questions, " / "), Question: a.Questions[0], AskedAt: a.AskedAt, WhyOwner: a.WhyOwner()}
	ask.Deadline, ask.Default = ExpiredQuestionDeadline(a)
	// Legacy rows mark their first option as recommended. Only use that contract for a real recommendation;
	// the questions above always retain the original order and choices without inventing one.
	if len(questions) == 1 && !questions[0].MultiSelect {
		q := questions[0]
		if i := slices.IndexFunc(q.Options, func(o proto.QuestionOption) bool { return o.Label == q.Recommend }); i >= 0 {
			ask.Recommend = q.Recommend
			ask.Options = append(ask.Options, assistantwire.TodoDecisionOption{Label: q.Options[i].Label, LeadsTo: q.Options[i].Description})
			for j, o := range q.Options {
				if j != i {
					ask.Options = append(ask.Options, assistantwire.TodoDecisionOption{Label: o.Label, LeadsTo: o.Description})
				}
			}
		}
	}
	return ask
}
