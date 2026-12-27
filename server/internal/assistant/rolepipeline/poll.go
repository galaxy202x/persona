package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PollPending reconciles outstanding deliveries and pending recovery operations for each pipeline. Deliveries are
// reconciled even when task facts block automatic nudging so an interrupted start or send still settles.
func PollPending(ctx context.Context, pending map[string]*assistantwire.RolePipeline, now time.Time,
	todoFacts func(id string) (TaskFacts, bool),
	reconcileDelivery func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error,
	reconcileRecovery func(ctx context.Context, id string, now time.Time) error,
	logf func(string, ...any)) {
	PollPendingTodo(ctx, nil, pending, now, todoFacts, func(f TaskFacts) TaskFacts { return f },
		func(ctx context.Context, id string, _ TaskFacts, p *assistantwire.RolePipeline, at time.Time) error {
			return reconcileDelivery(ctx, id, p, at)
		}, reconcileRecovery, logf)
}

// PollPendingTodo is PollPending for managers that resolve their task value on each pass. The per-pipeline lookups and
// facts are planned serially; the reconcile calls then run concurrently under a bounded worker set, each with its own
// timeout, and a pipeline already in flight is skipped for this pass.
func PollPendingTodo[T any](ctx context.Context, gate PollGate, pending map[string]*assistantwire.RolePipeline, now time.Time,
	lookup func(string) (T, bool), factsOf func(T) TaskFacts,
	reconcileDelivery func(ctx context.Context, id string, t T, p *assistantwire.RolePipeline, now time.Time) error,
	reconcileRecovery func(ctx context.Context, id string, now time.Time) error, logf func(string, ...any)) {
	jobs := make(map[string]func(context.Context))
	for id, p := range pending {
		t, ok := lookup(id)
		if !ok {
			continue
		}
		// Retired assignments can outlive a round. A new generation's
		// claimed starts still need a wake after a manager restart.
		recovering := HasPendingRecovery(p) || mayHandOver(p)
		reconcileDeliveryNeeded := p.Delivery != nil || automaticNudgeNeedsProbe(p) ||
			(!recovering || PendingParallelStarts(p)) && !FactsBlockAuto(factsOf(t))
		if !reconcileDeliveryNeeded && !recovering {
			continue
		}
		id, t, p := id, t, p
		jobs[PollPipelineKey(id)] = func(jobCtx context.Context) {
			if reconcileDeliveryNeeded {
				if err := reconcileDelivery(jobCtx, id, t, p, now); err != nil {
					logf("task %s: check handoff: %v", id, err)
				}
			}
			if recovering {
				if err := reconcileRecovery(jobCtx, id, now); err != nil {
					logf("task %s: check pending recovery: %v", id, err)
				}
			}
		}
	}
	newPollBatch(gate, pollItemConcurrency, pollItemTimeout).run(ctx, jobs)
}

// PollPersonalTurns polls live personal Agent turns for the manager's personal-stage pipelines.
func PollPersonalTurns(ctx context.Context, on, ext bool, ids func(context.Context) ([]string, error), ensure func(context.Context) error,
	open func(string) bool, poll func(context.Context, string), logf func(string, ...any)) {
	if !on || !ext {
		return
	}
	list, err := ids(ctx)
	if err != nil {
		logf("personal stage poll: %v", err)
		return
	}
	if len(list) == 0 || ensure(ctx) != nil {
		return
	}
	for _, id := range list {
		if open(id) && ctx.Err() == nil {
			poll(ctx, id)
		}
	}
}

// DispatchParallelVerify starts one parallel verification stage's seats once per document generation. The start fence
// is keyed by the stage generation so an old in-flight dispatch cannot swallow a retried round's dispatch.
func DispatchParallelVerify(ctx context.Context, todoID string, requested *assistantwire.RolePipeline, h ParallelHost, book *Book) {
	p, err := h.Load(ctx)
	if err != nil {
		h.Logf("task %s: load verification stage: %v", todoID, err)
		return
	}
	if !sameParallelSeat(requested, p, "") || string(p.TodoID) != todoID {
		return
	}
	stageIndex := p.Current
	key := parallelStart{TodoID: todoID, CreatedAt: p.CreatedAt.UTC(), Stage: stageIndex, Round: p.ReworkRounds,
		Generation: p.Stages[stageIndex].VerifyGeneration}
	if !book.tryStart(key) {
		return
	}
	defer book.endStart(key)
	DispatchParallel(ctx, h, p)
}
