package todolist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// CachedPipelines takes one snapshot of the immutable documents under the caller's book lock.
func CachedPipelines(book map[string]*assistantwire.RolePipeline, ids []string) (map[string]*assistantwire.RolePipeline, []string) {
	loaded := make(map[string]*assistantwire.RolePipeline, len(ids))
	var missing []string
	for _, id := range ids {
		if _, seen := loaded[id]; id != "" && !seen {
			loaded[id] = book[id]
			if loaded[id] == nil {
				missing = append(missing, id)
			}
		}
	}
	return loaded, missing
}

// ReadPipelines validates the entire response before a list read can populate
// the cache or start timers. Only missing records count as absent pipelines.
func ReadPipelines(ctx context.Context, store rolepipeline.PipelineStore, ids []string) (map[string]*assistantwire.RolePipeline, error) {
	if store == nil || len(ids) == 0 {
		return nil, nil
	}
	var rows []*db.TodoRolePipelineRow
	if batch, ok := store.(rolepipeline.PipelineBatchStore); ok {
		var err error
		rows, err = batch.TodoRolePipelines(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("read todo pipelines: %w", err)
		}
	} else {
		for _, id := range ids {
			row, err := store.TodoRolePipeline(ctx, id)
			if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read pipeline for todo %s: %w", id, err)
			}
			rows = append(rows, row)
		}
	}
	loaded := make(map[string]*assistantwire.RolePipeline, len(rows))
	for _, row := range rows {
		if row == nil || row.TodoID == "" {
			return nil, errors.New("read todo pipelines: missing row identity")
		}
		var p assistantwire.RolePipeline
		if err := json.Unmarshal(row.Pipeline, &p); err != nil {
			return nil, fmt.Errorf("decode pipeline for todo %s: %w", row.TodoID, err)
		}
		if string(p.TodoID) != row.TodoID {
			return nil, fmt.Errorf("decode pipeline for todo %s: invalid todo identity", row.TodoID)
		}
		p.Revision = row.Revision
		loaded[row.TodoID] = &p
	}
	return loaded, ctx.Err()
}

// PipelineSummary shares the task projection's clock and session snapshot.
// A released run may still carry a parked card, but cannot speak for the stage.
func PipelineSummary(p *assistantwire.RolePipeline, task rolepipeline.TaskFacts, agents []projection.Agent, sessions map[[2]string]proto.Session, now time.Time) *assistantwire.RolePipelineSummary {
	var active []proto.Session
	if rolepipeline.ObservesLive(p) || p.State == assistantwire.RolePipelineNeedsUser {
		for _, a := range agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			if c, ok := sessions[[2]string{a.MachineID, a.SessionID}]; ok {
				active = append(active, c)
			}
		}
	}
	return rolepipeline.SummaryWithFacts(p, active, now, task)
}

// PipelineFacts uses the same task result, wait and decision as the list.
// The manager supplies its ownership checks and the resolved supervision state.
func PipelineFacts(f *projection.Facts, review assistantwire.ReconcileReviewState, hidden bool, task rolepipeline.TaskFacts) rolepipeline.TaskFacts {
	task = task.WithTaskResult(f.DoneAt, f.StartError)
	task.Waiting = f.WaitingKind != "" && f.WaitingKind != db.WaitingKindOwnerDecision && f.WaitingKind != db.WaitingKindOwnerAction ||
		f.WaitState != nil && f.WaitState.WaitingOn != assistantwire.WaitUser || review == assistantwire.ReconcileReviewParked
	task.UserCheck = review == assistantwire.ReconcileReviewUserCheck
	task.Reworking = review == assistantwire.ReconcileReviewRework
	var ask *assistantwire.TodoDecisionAsk
	task.VerificationKey = ""
	if f.Ask != nil {
		ask = &assistantwire.TodoDecisionAsk{Outcome: f.Ask.Outcome}
		if review != assistantwire.ReconcileReviewNeedsUser && !f.Ask.AskedAt.IsZero() && f.Ask.Delivery == "" &&
			(f.Ask.Outcome == "" || f.Ask.Outcome == "done") {
			task.VerificationKey = acceptfeedback.Key(f.ID, f.Ask.AskedAt)
		}
	}
	task.DecisionOpen = rolepipeline.OpenDecision(task.Done, hidden, review == assistantwire.ReconcileReviewNeedsUser, review == assistantwire.ReconcileReviewUserCheck, ask)
	return task
}

// ProjectPipelineTask binds a pipeline response to the exact document that was read or saved.
// A probe without a document only needs the task-side action guards.
func ProjectPipelineTask(doc *assistantwire.RolePipeline, task rolepipeline.TaskFacts, facts *projection.Facts, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, now time.Time) (rolepipeline.TaskFacts, *assistantwire.RolePipelineSummary) {
	task.Superseded = facts.Superseded
	var sum *assistantwire.RolePipelineSummary
	if doc != nil {
		sessions := make(map[[2]string]proto.Session, len(facts.Sessions))
		for _, session := range facts.Sessions {
			sessions[[2]string{session.MachineID, session.SessionID}] = session
		}
		sum = PipelineSummary(doc, task, facts.Agents, sessions, now)
		rolepipeline.ReconcileProjectedSummaryIn(sum, view, wait, task.Lang)
	}
	task.Waiting = task.Waiting || facts.BlockerReadFailed || rolepipeline.ProjectedWait(view, wait)
	return task, sum
}
