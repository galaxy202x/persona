package rolepipeline

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ManagerHost is the manager side of stage dispatch, review synchronization and hot swapping. The root package
// implements these narrow operations with its Service; the stage routing logic stays in this component.
type ManagerHost interface {
	On(ctx context.Context) bool
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	Logf(format string, args ...any)
	LoadReadOnly(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	Title(todoID string) string
	Notes(todoID string) string
	Lang(ctx context.Context) string
	Agent(todoID string) (machine, session, agent, cwd string, ok bool)
	Confirmed(ctx context.Context, todoID string, stage assistantwire.RolePipelineStage) (worker any, mode, planCap string, err error)
	NonGit(ctx context.Context, todoID string, worker any) bool
	ResolveLaunch(ctx context.Context, todoID string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error)
	ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool)
	ObservedMode(machine, session string) string
	CheckWorkerMode(machine, session, mode, planCap string) error
	ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	NewWorktree(ctx context.Context, todoID string, stageIndex int, machine, cwd string, permit WorkspacePermit) (string, error)
	StartWorker(ctx context.Context, todoID string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error)
	Delivery(todoID string) DeliveryHost
	Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	Unknown(err error) bool
	CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole
	MaxReworkRounds(ctx context.Context) int
	Connector() Connector
	BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error)
	ParallelDispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	ResumePlan(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	MarkReviewState(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

// DispatchPlan is the concrete route and launch for one stage, computed without claiming or sending anything.
type DispatchPlan = dispatchPlan

type dispatchPlan struct {
	StageIndex int
	Prev       assistantwire.RolePipelineStageSession
	Target     assistantwire.RolePipelineStageSession
	Previous   assistantwire.RolePipelineSessionID
	Launch     StageLaunch
	Resolved   assistantwire.ResolvedLaunchWire
	Pick       any
	Confirmed  any
	Existing   bool
	Delivery   *assistantwire.RoleStageDelivery
}

// ReviewCommit is the pure review transition plus the handoff intent to commit with it.
type ReviewCommit = reviewCommit

type reviewCommit struct {
	Plan     ReviewPlan
	Dispatch *DispatchPlan
	Write    *db.TodoRolePipelineWrite
}

// PlanTaskReview computes the pure pipeline transition and, when it dispatches a rework, the handoff intent committed
// with that same document revision.
func PlanReviewOperation(ctx context.Context, h ManagerHost, todoID, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time, withDispatch bool) (*ReviewCommit, error) {
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return nil, fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, verdict, note, checks, requestKey, now)
	if err := plan.RefusalError(); err != nil {
		return nil, err
	}
	commit := &ReviewCommit{Plan: plan}
	if plan.Next == nil {
		return commit, nil
	}
	if plan.Sync.Dispatch && withDispatch && !PersonalStage(plan.Next) && !ParallelStageActive(plan.Next, plan.Next.Current) {
		dp, err := PlanStageDispatch(ctx, h, todoID, plan.Next, plan.Next.Current, now)
		if err != nil {
			return nil, fmt.Errorf("prepare the collaboration pipeline stage route: %w; nothing was recorded", err)
		}
		if dp != nil {
			if err := PrepareDelivery(plan.Next, dp.Target, dp.Previous, now); err != nil {
				return nil, err
			}
			if !dp.Existing {
				plan.Next.Delivery.StartFrom = &dp.Prev
			}
			dp.Delivery = plan.Next.Delivery
			commit.Dispatch = dp
		}
	}
	if err := MarshalReviewWrite(commit, plan.Next, plan.Expected, now); err != nil {
		return nil, err
	}
	return commit, nil
}

// MarshalReviewWrite encodes the planned pipeline document for a transactional write.
func MarshalReviewWrite(commit *ReviewCommit, next *assistantwire.RolePipeline, expected int64, now time.Time) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	commit.Write = &db.TodoRolePipelineWrite{Pipeline: data, ExpectedRevision: expected, At: now}
	return nil
}

// CheckPreflightRework validates a supervisor rework against an existing pipeline before any review ledger or feed
// write. It is strictly read-only: no cache write, seat settlement or timer is started.
func CheckPreflightRework(ctx context.Context, h ManagerHost, todoID, note string, checks []assistantwire.ReviewCheck, now time.Time) (bool, error) {
	if !h.On(ctx) {
		return false, nil
	}
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return false, fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, "rework", note, checks, "", now)
	return plan.Sync.Rerouted, plan.RefusalError()
}

// PreflightUserCheckFeedback validates owner feedback on a user_check task against the collaboration pipeline before
// the task is reopened, a decision is recorded or a message is relayed. rerouted is true when the feedback must go
// back through the pipeline's writable producing stage instead of the task's current Agent session.
func PreflightUserCheckFeedback(ctx context.Context, h ManagerHost, todoID, note string, now time.Time) (bool, error) {
	return PreflightUserCheckFeedbackRequest(ctx, h, todoID, note, "", now)
}

// PreflightUserCheckFeedbackRequest is PreflightUserCheckFeedback with an operation key for same-round recovery.
func PreflightUserCheckFeedbackRequest(ctx context.Context, h ManagerHost, todoID, note, requestKey string, now time.Time) (bool, error) {
	if !h.On(ctx) {
		return false, nil
	}
	p, err := h.LoadReadOnly(ctx, todoID)
	if err != nil {
		return false, fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	plan := PlanTaskReview(p, "rework", note, nil, requestKey, now)
	if err := plan.RefusalError(); err != nil {
		return false, err
	}
	return plan.Sync.Rerouted, nil
}

// SyncTaskReview applies task_review to the pipeline with evidence and an optional operation key. A rework persists
// its handoff claim with the rework state in one compare-and-set save; a conflict is retried from a fresh document,
// and a changed or persistently conflicting pipeline returns an error instead of an ordinary send.
func SyncTaskReviewRequest(ctx context.Context, h ManagerHost, todoID, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) (TaskReviewSync, error) {
	if !h.On(ctx) {
		return TaskReviewSync{}, nil
	}
	var res TaskReviewSync
	lockedReroute := false
	for attempt := 0; attempt < 4; attempt++ {
		commit, err := PlanReviewOperation(ctx, h, todoID, verdict, note, checks, requestKey, now, true)
		if err != nil {
			return res, err
		}
		if verdict == "rework" && lockedReroute && !commit.Plan.Sync.Rerouted {
			return res, errors.New("the collaboration pipeline changed before the rework could be applied; retry review")
		}
		if commit.Plan.Sync.Rerouted {
			lockedReroute = true
		}
		res = commit.Plan.Sync
		if commit.Write == nil {
			if res.Dispatch {
				if err := h.Dispatch(ctx, todoID, commit.Plan.Previous); err != nil {
					return res, err
				}
			}
			return res, nil
		}
		saved, saveErr := h.Save(ctx, Clone(commit.Plan.Next), commit.Plan.Expected, now)
		if saveErr == nil {
			if err := FinishReviewCommit(ctx, h, todoID, commit, saved); err != nil {
				return res, err
			}
			return res, nil
		}
		if !errors.Is(saveErr, ErrConflict) {
			return res, fmt.Errorf("save the collaboration pipeline: %w", saveErr)
		}
	}
	return res, errors.New("the collaboration pipeline kept changing concurrently; the rework was not routed")
}

// FinishReviewCommit releases superseded seats, updates cache after a transactional commit and runs the prepared
// handoff or send. A routing failure is returned so callers never report an unrouted rework as success.
func FinishReviewCommit(ctx context.Context, h ManagerHost, todoID string, commit *ReviewCommit, saved *assistantwire.RolePipeline) error {
	ctx = context.WithoutCancel(ctx)
	if commit.Write != nil {
		saved = releaseManagerSeats(ctx, h, todoID, saved, time.Now())
	}
	if commit.Dispatch != nil && saved != nil {
		return RunStageDispatch(ctx, h, todoID, saved, commit.Dispatch)
	}
	if commit.Plan.Sync.Dispatch && saved != nil {
		return h.Dispatch(ctx, todoID, saved)
	}
	return nil
}

// PlanStageDispatch resolves the concrete target and launch for one stage without claiming or sending anything.
func PlanStageDispatch(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, now time.Time) (*DispatchPlan, error) {
	if p == nil || stageIndex < 0 || stageIndex >= len(p.Stages) {
		return nil, nil
	}
	machine, session, agent, cwd, active := h.Agent(todoID)
	var prev assistantwire.RolePipelineStageSession
	if active {
		prev = LiveStageSession(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session), agent, cwd)
	} else {
		var found bool
		prev, found = PriorStageSession(p)
		if !found {
			return nil, nil
		}
	}
	if p.State == assistantwire.RolePipelineStateRework && !p.Stages[stageIndex].ReadOnly && prev.ReadOnly {
		// The reviewer may have changed directories or already been released.
		// Keep its identity for release, but pin the launch to the last writer's
		// checkout before resolving permissions and saving the restart claim.
		if writer, found := latestWriter(p); found {
			if writer.MachineID != prev.MachineID || writer.Cwd == "" {
				return nil, ErrConflict
			}
			prev.Cwd, prev.Worktree = writer.Cwd, writer.Worktree
		}
	}
	return planStageFrom(ctx, h, todoID, p, stageIndex, prev, active)
}

// On restart re-resolve permissions and launch settings from the original
// checkout, never from a worker that happened to become active afterwards.
func planStageFrom(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, prev assistantwire.RolePipelineStageSession, active bool) (*DispatchPlan, error) {
	stage := p.Stages[stageIndex]
	var worker any
	mode, planCap := "", ""
	if !stage.ReadOnly {
		var err error
		worker, mode, planCap, err = h.Confirmed(ctx, todoID, stage)
		if err != nil {
			return nil, err
		}
	}
	d, prev, compatible := HandoffDraft(p, stage, prev, mode, planCap, func(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
		return h.ResolvedLaunchFor(machine, session)
	}, h.ObservedMode)
	cwd := d.Workdir
	d.ReadonlyElsewhere = stage.ReadOnly
	resolved, pick, err := h.ResolveLaunch(ctx, todoID, d, worker)
	if err != nil {
		return nil, err
	}
	launch := ResolvedStage(stage, resolved)
	if active && compatible && worker != nil {
		if err := h.CheckWorkerMode(d.Machine, string(prev.SessionID), mode, planCap); err != nil {
			return nil, err
		}
	}
	// A writable stage running in a non-Git workspace cannot get a new worktree. Keep its worker in the task
	// workspace, and reuse an already compatible producer session there instead of failing a pointless handoff.
	if stage.Worktree && !stage.ReadOnly {
		if h.NonGit(ctx, todoID, worker) {
			launch.Worktree = false
		} else if active && compatible && NeedsHandoff(p, prev, launch) {
			withoutWorktree := launch
			withoutWorktree.Worktree = false
			candidate := prev
			candidate.Worktree = false
			if !NeedsHandoff(p, candidate, withoutWorktree) && !prev.ReadOnly && candidate.StageIndex == stageIndex {
				launch = withoutWorktree
				prev = candidate
			}
		}
	}
	existing := active && compatible && !NeedsHandoff(p, prev, launch)
	target := assistantwire.RolePipelineStageSession{StageIndex: stageIndex, MachineID: prev.MachineID, Cwd: cwd, Agent: launch.Runtime, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Channel: launch.Channel, ReadOnly: launch.ReadOnly, Worktree: launch.Worktree}
	if other := resolved.ReadonlyFallback; other != nil && other.Reason == assistantwire.ReadonlyFallbackOutsideRole {
		target.InsteadOf, target.Used = other.Preferred, other.Actual
	}
	previous := prev.SessionID
	if !active {
		previous = ""
	}
	if existing {
		target.SessionID = prev.SessionID
		previous = ""
	}
	return &DispatchPlan{StageIndex: stageIndex, Prev: prev, Target: target, Previous: previous, Launch: launch,
		Resolved: resolved, Pick: pick, Confirmed: worker, Existing: existing}, nil
}

// BlockStage records a bounded blocked receipt when a stage cannot be dispatched at all.
func BlockStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, err error) error {
	h.Logf("task %s: stage %d handoff: %v", todoID, stageIndex+1, err)
	in := assistantwire.RolePipelineReceipt{StageIndex: stageIndex, Kind: assistantwire.RoleReceiptBlocked, Summary: textfmt.Clip(textfmt.OneLine(err.Error()), 500)}
	in.NotStarted, in.StartRefusal = notStartedKind(err)
	_, _, saveErr := h.ApplyReceipt(ctx, todoID, in, p.Revision, time.Now())
	return saveErr
}

// RunStageDispatch executes a dispatch plan against a document already carrying its delivery claim.
func RunStageDispatch(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, plan *DispatchPlan) error {
	if plan == nil {
		return nil
	}
	if p.Delivery == nil {
		return errors.New("the collaboration pipeline stage route was not claimed")
	}
	if plan.Existing {
		if err := SendClaimedStage(ctx, h.Delivery(todoID), p.Delivery, StageMessageFor(h, ctx, todoID, p, plan.StageIndex), h.Unknown); err != nil {
			return fmt.Errorf("send the collaboration pipeline stage message: %w", err)
		}
		return nil
	}
	StartWorkerAsync(ctx, h, todoID, p, plan)
	return nil
}

// StartWorkerAsync starts a fresh worker for an already-persisted handoff claim.
func StartWorkerAsync(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, plan *DispatchPlan) {
	startWorkerAt(ctx, h, todoID, p, plan, time.Now().UTC())
}

func startWorkerAt(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, plan *DispatchPlan, now time.Time) {
	ctx = context.WithoutCancel(ctx)
	cur := Clone(p)
	op := cur.Delivery
	stageIndex := plan.StageIndex
	prev, resolved, pick, confirmed := plan.Prev, plan.Resolved, plan.Pick, plan.Confirmed
	cwd := op.Target.Cwd
	go func() {
		if plan.Launch.Worktree && op.WorkspaceReadyAt.IsZero() {
			if op.WorkspaceProtocol == assistantwire.WorkspaceLegacy {
				return // the previous unkeyed request may already own the path
			}
			if op.StartFrom != nil {
				if err := claimStartStep(ctx, h.Delivery(todoID), cur, true, now); err != nil {
					if !errors.Is(err, ErrConflict) {
						h.Logf("task %s: claim handoff workspace: %v", todoID, err)
					}
					return
				}
			}
			var prepErr error
			cwd, prepErr = PrepareWorkspace(ctx, h.Delivery(todoID), cur, prev, func() (string, error) {
				return h.NewWorktree(ctx, todoID, stageIndex, string(prev.MachineID), cwd, checkoutPermit(ctx, h.Delivery(todoID), cur))
			})
			if prepErr != nil {
				h.Logf("task %s: stage %d prepare handoff workspace: %v", todoID, stageIndex+1, prepErr)
				if op.WorkspaceKey != "" && (cwd != "" || errors.Is(prepErr, errWorkspaceUnconfirmed) || h.Unknown(prepErr) || errors.Is(prepErr, context.DeadlineExceeded) || errors.Is(prepErr, context.Canceled)) {
					return // reconcile the same workspace after this lease expires
				}
				if finishErr := FinishDelivery(ctx, h.Delivery(todoID), op, "", "", prepErr, time.Now()); finishErr != nil && !errors.Is(finishErr, ErrConflict) {
					h.Logf("task %s: stage %d record handoff workspace failure: %v", todoID, stageIndex+1, finishErr)
					if latest, loadErr := h.Load(ctx, todoID); loadErr != nil {
						h.Logf("task %s: stage %d reload after workspace failure: %v", todoID, stageIndex+1, loadErr)
					} else if sameStageLaunch(cur, latest) && ownsDelivery(latest, op) && delivering(latest) {
						if blockErr := BlockStage(ctx, h, todoID, latest, stageIndex, prepErr); blockErr != nil {
							h.Logf("task %s: stage %d blocked receipt: %v", todoID, stageIndex+1, blockErr)
						}
					}
				}
				return
			}
		}
		resolved.Workdir = cwd
		message, title := StageMessageFor(h, ctx, todoID, cur, stageIndex), h.Title(todoID)
		if !StillClaimed(ctx, h.Delivery(todoID), op) {
			return
		}
		if op.StartFrom != nil {
			if err := claimStartStep(ctx, h.Delivery(todoID), cur, false, time.Now().UTC()); err != nil {
				if !errors.Is(err, ErrConflict) {
					h.Logf("task %s: claim handoff start: %v", todoID, err)
				}
				return
			}
		}
		c, err := h.StartWorker(ctx, todoID, resolved, pick, confirmed, message, title, startTransportKey(op))
		if h.Unknown(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || err == nil && c.SessionID == "" {
			return
		}
		if err := FinishDelivery(ctx, h.Delivery(todoID), op, assistantwire.RolePipelineSessionID(c.SessionID), c.Agent, err, time.Now()); err != nil {
			h.Logf("task %s: record handoff: %v", todoID, err)
		}
	}()
}

// A replay may restore only the launch saved with the claim. Recompute
// permission checks and runtime availability, but never redirect to a
// different computer, launch configuration or an existing session.
func replayStageStart(ctx context.Context, h ManagerHost, p *assistantwire.RolePipeline, now time.Time) error {
	id, op := string(p.TodoID), p.Delivery
	if op.StartFrom == nil || op.Target.SessionID != "" || op.Target.StageIndex != p.Current ||
		op.HotSwapKey != pendingHotSwapKey(p, p.Current) || PersonalStage(p) || len(p.Stages[p.Current].ParallelRoles) > 0 {
		return ErrConflict
	}
	from := *op.StartFrom
	if machine, session, _, _, active := h.Agent(id); active &&
		(machine != string(from.MachineID) || session != string(from.SessionID)) {
		return ErrConflict
	}
	plan, err := planStageFrom(ctx, h, id, p, p.Current, from, op.Previous != "")
	if err != nil {
		return err
	}
	plan.Target.At = op.Target.At
	if op.Target.Worktree && (!op.WorkspaceReadyAt.IsZero() || op.Target.Cwd != from.Cwd) {
		// Preparation already saved the isolated checkout.
		plan.Target.Cwd, plan.Launch.Worktree = op.Target.Cwd, false
	}
	plan.Target.InsteadOf, plan.Target.Used = op.Target.InsteadOf, op.Target.Used // names for people, not the launch
	if plan.Existing || plan.Previous != op.Previous || plan.Target != op.Target || string(plan.Resolved.Machine) != string(op.Target.MachineID) {
		return ErrConflict
	}
	startWorkerAt(ctx, h, id, p, plan, now)
	return nil
}

// HandoffStage starts a fresh Agent for a stage the live session cannot satisfy.
func HandoffStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int) error {
	return HandoffStageWithKey(ctx, h, todoID, p, stageIndex, "")
}

// HandoffStageWithKey is HandoffStage with a stable delivery key for a recovered dispatch.
func HandoffStageWithKey(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, key string) error {
	key = textfmt.Clip(textfmt.OneLine(key), 200)
	latest := p
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			var err error
			latest, err = h.Load(ctx, todoID)
			if err != nil {
				return fmt.Errorf("reload the collaboration pipeline for handoff: %w", err)
			}
		}
		if !sameStageRound(p, latest) || !delivering(latest) || latest.Current != stageIndex ||
			PersonalStage(latest) || len(latest.Stages[stageIndex].ParallelRoles) > 0 {
			return ErrConflict
		}
		// The task's facts stop the handoff; a task that cannot be read is decided below, once the recovery, delivery and
		// session checks have had their say.
		facts := taskFactsOf(h.Delivery(todoID), ctx)
		if !facts.ReadFailed && factsBlockAuto(facts) {
			return ErrConflict
		}
		if key != "" || pendingHotSwapKey(p, stageIndex) != "" {
			if !sameStageLaunch(p, latest) {
				return ErrConflict
			}
		}
		if key != "" {
			if original := deliveryRecovery(p, proto.StartIdempotencyKey(key)); original != nil {
				idx := recoveryOpIndex(latest, *original)
				if idx < 0 || latest.RecoveryOps[idx].Stale {
					return ErrConflict
				}
				current := latest.RecoveryOps[idx]
				if !current.DeliveredAt.IsZero() && current.DeliveredSession != "" {
					return nil
				}
				if !current.Pending || !current.ClaimedAt.Equal(original.ClaimedAt) {
					return ErrConflict
				}
			}
		}
		if latest.Delivery != nil {
			if key != "" && string(latest.Delivery.Key) == key && latest.Delivery.Target.StageIndex == stageIndex {
				return recoveryInProgressErr(h.Lang(ctx))
			}
			if attempt > 0 && key == "" && latest.Delivery.Target.StageIndex == stageIndex &&
				sameStageLaunch(p, latest) && latest.Delivery.HotSwapKey == pendingHotSwapKey(latest, stageIndex) {
				return nil
			}
			return ErrConflict
		}
		if attempt > 0 {
			machine, session, _, _, active := h.Agent(todoID)
			if active && StageBoundToAgent(latest, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)) {
				if key != "" {
					return ErrConflict
				}
				return nil
			}
			if key == "" && !needsStageHandoff(latest) && boundThisRound(latest) {
				return nil
			}
		}
		// A task that cannot be read blocks the stage for the owner, as the dispatch plan's own failed read did before
		// the facts check: no periodic pass retries a handoff, so returning quietly would leave the pipeline waiting with
		// nothing started. A keyed recovery instead reports the read to the owner who asked for it and stays pending, so
		// a passing read does not leave it stale behind a blocked stage.
		if facts.ReadFailed {
			err := localizedErr(ErrTaskFactsUnavailable, h.Lang(ctx), "assistant-role_pipeline.err_projection_unavailable")
			if key == "" {
				if saveErr := BlockStage(ctx, h, todoID, latest, stageIndex, err); saveErr != nil {
					h.Logf("task %s: stage %d blocked receipt: %v", todoID, stageIndex+1, saveErr)
				}
			}
			return err
		}
		now := time.Now()
		plan, err := PlanStageDispatch(ctx, h, todoID, latest, stageIndex, now)
		if err != nil {
			if saveErr := BlockStage(ctx, h, todoID, latest, stageIndex, err); saveErr != nil {
				h.Logf("task %s: stage %d blocked receipt: %v", todoID, stageIndex+1, saveErr)
			}
			return refuseStart(latest, err, h.Lang(ctx))
		}
		if plan == nil {
			return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
		}
		claimed, err := claimStageDelivery(ctx, h.Delivery(todoID), latest, plan.Target, plan.Previous, key, now, plan.Prev)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return fmt.Errorf("claim the collaboration pipeline stage handoff: %w", err)
		}
		return RunStageDispatch(ctx, h, todoID, claimed, plan)
	}
	return fmt.Errorf("claim the collaboration pipeline stage handoff: %w", ErrConflict)
}

// SendStageMessage sends the current stage's handoff to an existing target session.
func SendStageMessage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stageIndex int, target assistantwire.RolePipelineStageSession) error {
	target.StageIndex, target.ReadOnly = stageIndex, p.Stages[stageIndex].ReadOnly
	if err := SendStage(ctx, h.Delivery(todoID), p, target, StageMessageFor(h, ctx, todoID, p, stageIndex), h.Unknown); err != nil {
		return fmt.Errorf("send the collaboration pipeline stage message: %w", err)
	}
	return nil
}

// StageMessageFor is the compact handoff an advancing stage receives on an existing or newly started Agent.
func StageMessageFor(h ManagerHost, ctx context.Context, todoID string, p *assistantwire.RolePipeline, stageIndex int) string {
	return StageMessage(p, stageIndex, h.Lang(ctx), h.Title(todoID), h.Notes(todoID))
}

// HotSwap changes the current stage's role in place, keeping its workspace and permission ceiling. It is
// compare-and-set on the expected revision and idempotent by request key.
func HotSwap(ctx context.Context, host RouteHost, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	if !ValidRoleSlug(string(in.Role)) {
		return nil, fmt.Errorf("%w: role must be @name", ErrInvalid)
	}
	key := in.IdempotencyKey
	lang := host.Lang(ctx)
	if strings.IndexByte(key, 0) >= 0 {
		return nil, localizeRecoveryError(ErrInvalid, lang)
	}
	var original time.Time
	var originalStage int
	fingerprint := hotSwapFingerprint(in)
	for attempt := 0; attempt < 4; attempt++ {
		p, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, ErrNotFound
		}
		if !p.ArchivedAt.IsZero() {
			return nil, actionNotAllowedErr(lang)
		}
		facts := host.TaskFacts(ctx, todoID)
		if facts.ReadFailed {
			return nil, ErrTaskFactsUnavailable
		}
		targetIdx := p.Current
		if in.StageIndex > 0 || in.StageIndex == 0 && len(p.Stages) > 0 && p.Current == 0 {
			targetIdx = in.StageIndex
		}
		if attempt == 0 {
			original, originalStage = p.CreatedAt, targetIdx
		} else if !p.CreatedAt.Equal(original) || targetIdx != originalStage {
			return nil, ErrConflict
		}
		if key != "" {
			if receipt, ok := p.HotSwapReceipts[key]; ok {
				legacy := in
				legacy.StageIndex = targetIdx
				legacy.Reason = hotSwapReason(in.Reason)
				if receipt != fingerprint && receipt != "resolved:"+hotSwapFingerprint(legacy) {
					return nil, actionNotAllowedErr(lang)
				}
				return p, nil
			}
			for i := len(p.HotSwaps) - 1; i >= 0; i-- {
				swap := p.HotSwaps[i]
				if swap.RequestKey != key {
					continue
				}
				if !hotSwapMatches(swap, targetIdx, in) {
					return nil, actionNotAllowedErr(lang)
				}
				if swap.StageIndex >= 0 && swap.StageIndex < len(p.Stages) && p.Stages[swap.StageIndex].PersonalAgent != nil {
					return p, nil
				}
				if swap.HandoffSent || swap.StageIndex != p.Current {
					return p, nil
				}
				if factsBlockAuto(facts) {
					return nil, actionNotAllowedErr(lang)
				}
				return dispatchHotSwap(ctx, host, todoID, p, i)
			}
		}
		if factsBlockAuto(facts) {
			return nil, actionNotAllowedErr(lang)
		}
		if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
			return nil, staleRevisionErr(lang)
		}
		idx, from, changed, err := PrepareHotSwap(p, in, host.CollaborationRoles(ctx), now)
		if err != nil {
			return nil, err
		}
		if !changed {
			if idx == p.Current && p.Stages[idx].PersonalAgent == nil {
				for i := len(p.HotSwaps) - 1; i >= 0; i-- {
					if swap := p.HotSwaps[i]; swap.StageIndex == idx {
						if !swap.HandoffSent && swap.ToRole == in.Role {
							// Only the owning key can finish an outstanding handoff.
							if key != "" {
								return nil, ErrConflict
							}
							return dispatchHotSwap(ctx, host, todoID, p, i)
						}
						break
					}
				}
			}
			if key == "" {
				return p, nil
			}
			saveHotSwapReceipt(p, key, fingerprint)
			saved, err := host.Save(ctx, p, p.Revision, now)
			if errors.Is(err, ErrConflict) {
				continue
			}
			return saved, err
		}
		stage := &p.Stages[idx]
		if stage.PersonalAgent != nil {
			if err := HotSwapPersonal(p, idx, from, in, now, key); err != nil {
				return nil, err
			}
			saved, err := host.Save(ctx, p, p.Revision, now)
			if errors.Is(err, ErrConflict) {
				continue
			}
			return saved, err
		}
		role, _ := Find(host.CollaborationRoles(ctx), string(in.Role))
		stage.Launcher, stage.Runtime, stage.Model = cmpOr(in.Launcher, role.Launcher), cmpOr(in.Runtime, role.Runtime), cmpOr(in.Model, role.Model)
		swap := assistantwire.RolePipelineHotSwap{StageIndex: idx, FromRole: from, ToRole: in.Role, Runtime: in.Runtime, Launcher: in.Launcher, Model: in.Model, Reason: hotSwapReason(in.Reason), RequestKey: key, RequestFingerprint: fingerprint, At: now}
		recordHotSwap(p, swap)
		saved, err := host.Save(ctx, p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if idx == saved.Current {
			return dispatchHotSwap(ctx, host, todoID, saved, len(saved.HotSwaps)-1)
		}
		return saved, nil
	}
	return nil, ErrConflict
}

// Keep recent history and each stage's outstanding handoff. An active delivery
// also retains its exact record until it is reconciled.
func recordHotSwap(p *assistantwire.RolePipeline, swap assistantwire.RolePipelineHotSwap) {
	const history = 20
	p.HotSwaps = append(p.HotSwaps, swap)
	if len(p.HotSwaps) <= history {
		return
	}
	latest := make(map[int]int, len(p.Stages))
	for i, item := range p.HotSwaps {
		latest[item.StageIndex] = i
	}
	kept := p.HotSwaps[:0]
	for i, item := range p.HotSwaps {
		if i >= len(p.HotSwaps)-history || !item.HandoffSent && latest[item.StageIndex] == i || ownsHotSwapDelivery(p.Delivery, item) {
			kept = append(kept, item)
			continue
		}
		fingerprint := item.RequestFingerprint
		if fingerprint == "" {
			fingerprint = "resolved:" + hotSwapFingerprint(assistantwire.RolePipelineHotSwapRequest{
				StageIndex: item.StageIndex, Role: item.ToRole, Runtime: item.Runtime, Launcher: item.Launcher, Model: item.Model, Reason: item.Reason,
			})
		}
		saveHotSwapReceipt(p, item.RequestKey, fingerprint)
	}
	p.HotSwaps = kept
}

func saveHotSwapReceipt(p *assistantwire.RolePipeline, key, fingerprint string) {
	if key == "" {
		return
	}
	if p.HotSwapReceipts == nil {
		p.HotSwapReceipts = make(map[string]string)
	}
	p.HotSwapReceipts[key] = fingerprint
}

// An ordinary stage can wait for its first worker. A current-role switch
// succeeds only once this handoff was sent or durably claimed.
func dispatchHotSwap(ctx context.Context, host RouteHost, todoID string, p *assistantwire.RolePipeline, index int) (*assistantwire.RolePipeline, error) {
	swap := p.HotSwaps[index]
	if !delivering(p) || handoffClaimed(p) || p.Stages[p.Current].Role != swap.ToRole {
		return p, ErrConflict
	}
	for _, newer := range p.HotSwaps[index+1:] {
		if newer.StageIndex == swap.StageIndex {
			return p, ErrConflict
		}
	}
	if p.Delivery != nil {
		if ownsHotSwapDelivery(p.Delivery, swap) {
			return p, nil
		}
		return p, ErrConflict
	}
	if err := host.Dispatch(ctx, todoID, p); err != nil {
		if !errors.Is(err, ErrConflict) {
			return p, err
		}
		if cur, lerr := host.Load(ctx, todoID); lerr == nil && cur != nil && cur.ArchivedAt.IsZero() && cur.CreatedAt.Equal(p.CreatedAt) {
			for i := len(cur.HotSwaps) - 1; i >= 0; i-- {
				got := cur.HotSwaps[i]
				if got.StageIndex != swap.StageIndex {
					continue
				}
				if got.RequestKey == swap.RequestKey && got.At.Equal(swap.At) && got.ToRole == swap.ToRole &&
					(got.HandoffSent || sameStageRound(p, cur) && cur.Delivery != nil && ownsHotSwapDelivery(cur.Delivery, got)) {
					return cur, nil
				}
				break
			}
		}
		return p, err
	}
	cur, err := host.Load(ctx, todoID)
	if err != nil {
		return p, err
	}
	if cur == nil || !cur.ArchivedAt.IsZero() || !cur.CreatedAt.Equal(p.CreatedAt) {
		return p, ErrConflict
	}
	for i := len(cur.HotSwaps) - 1; i >= 0; i-- {
		got := cur.HotSwaps[i]
		if got.StageIndex != swap.StageIndex {
			continue
		}
		if got.RequestKey != swap.RequestKey || !got.At.Equal(swap.At) || got.ToRole != swap.ToRole {
			return cur, ErrConflict
		}
		if got.HandoffSent || sameStageRound(p, cur) && cur.Delivery != nil && ownsHotSwapDelivery(cur.Delivery, got) {
			return cur, nil
		}
		break
	}
	return cur, localizedErr(ErrConflict, host.Lang(ctx), "assistant-role_pipeline.err_no_runner")
}

func hotSwapReason(reason string) string { return textfmt.Clip(strings.TrimSpace(reason), 300) }

func hotSwapFingerprint(in assistantwire.RolePipelineHotSwapRequest) string {
	in.IdempotencyKey, in.ExpectedRevision = "", 0
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	in.Reason = strings.TrimSpace(in.Reason)
	raw, _ := json.Marshal(in) // the request is composed only of strings and integers
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// New receipts retain the original stage expression, even when that expression
// meant the current stage. Older records retained only the resolved index.
func hotSwapMatches(swap assistantwire.RolePipelineHotSwap, targetIdx int, in assistantwire.RolePipelineHotSwapRequest) bool {
	if swap.RequestFingerprint != "" {
		return swap.RequestFingerprint == hotSwapFingerprint(in)
	}
	return swap.StageIndex == targetIdx && strings.EqualFold(string(swap.ToRole), string(in.Role)) &&
		swap.Runtime == in.Runtime && swap.Model == in.Model && swap.Launcher == in.Launcher && swap.Reason == hotSwapReason(in.Reason)
}

type resumeSnapshot struct {
	createdAt    time.Time
	current      int
	reworkRounds int
	blockedAt    time.Time
	stageID      assistantwire.RolePipelineStageID
	verifyGen    int
}

func observedResumeSnapshot(p *assistantwire.RolePipeline) resumeSnapshot {
	snap := resumeSnapshot{createdAt: p.CreatedAt, current: p.Current, reworkRounds: p.ReworkRounds, blockedAt: p.BlockedAt}
	if p.Current >= 0 && p.Current < len(p.Stages) {
		snap.stageID, snap.verifyGen = p.Stages[p.Current].ID, p.Stages[p.Current].VerifyGeneration
	}
	return snap
}

// Resume reopens a blocked/needs_user pipeline (granting an extra rework round if exhausted, or retrying the current
// stage), atomically persists retired seat credentials and a durable pending dispatch obligation under a stable key,
// and settles only after controlled redispatch succeeds.
func Resume(ctx context.Context, host RecoverHost, todoID string, now time.Time) (*assistantwire.RolePipeline, error) {
	lang := host.Lang(ctx)
	key := string(proto.NewStartIdempotencyKey(now))
	effectKey := string(proto.NewStartIdempotencyKey(now))
	var pinned *resumeSnapshot
	var saved *assistantwire.RolePipeline
	var op assistantwire.RolePipelineRecoveryOp
	committed := false
	for attempt := 0; attempt < 8; attempt++ {
		p, err := host.Load(ctx, todoID)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, recoveryNotFoundErr(lang)
		}
		snap := observedResumeSnapshot(p)
		if pinned == nil {
			pinned = &snap
		} else if *pinned != snap {
			return nil, recoveryStaleErr(lang)
		}
		facts := host.TaskFacts(ctx, todoID)
		if facts.ReadFailed {
			return nil, localizeRecoveryError(ErrTaskFactsUnavailable, lang)
		}
		if !p.ArchivedAt.IsZero() || taskFactsClosed(facts) || facts.Waiting || facts.OwnerHeld || facts.DecisionOpen || facts.StartFailed {
			return nil, actionNotAllowedErr(lang)
		}
		next := Clone(p)
		if _, err := PrepareResume(next, now); err != nil {
			return nil, err
		}
		if PersonalStage(next) && (next.Stages[next.Current].PersonalAgent == nil || !next.Stages[next.Current].PersonalAgent.Background) {
			return nil, localizedErr(ErrConflict, lang, "assistant-role_pipeline.err_no_runner")
		}
		op = assistantwire.RolePipelineRecoveryOp{
			Key: key, Action: assistantwire.RolePipelineRecoveryActionRetryStage, Revision: next.Revision,
			At: now, Pending: true, DocCreatedAt: next.CreatedAt, EffectKey: effectKey,
			StageIndex: next.Current, StageID: next.Stages[next.Current].ID,
			ReworkRounds: next.ReworkRounds, StageGeneration: next.Stages[next.Current].VerifyGeneration,
		}
		if ss, ok := StageSessionFor(next, next.Current); ok {
			op.MachineID, op.SessionID = ss.MachineID, ss.SessionID
		}
		recordPendingRecovery(next, op)
		saved, err = host.Save(ctx, next, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		committed = true
		break
	}
	if !committed {
		return nil, recoveryConflictErr(lang)
	}
	if len(saved.RetiredSeats) > 0 {
		var err error
		saved, err = reconcileRetiredSeats(ctx, host, todoID, saved, now)
		if err != nil {
			return nil, localizeRecoveryError(err, lang)
		}
	}
	var claimed *assistantwire.RolePipeline
	var err error
	for range 4 {
		claimed, err = claimRecoveryOp(ctx, host, todoID, op, now)
		if !errors.Is(err, ErrConflict) {
			break
		}
	}
	if err != nil {
		return nil, localizeRecoveryError(err, lang)
	}
	final, _, err := finishRecoveryOp(ctx, host, todoID, op.Key, claimed, now, lang, true)
	if err == nil {
		return final, nil
	}
	if errors.Is(err, ErrConflict) {
		if settled, ok, werr := waitAsyncResumeStart(ctx, host, todoID, op, now, lang); ok || werr != nil {
			return settled, werr
		}
	}
	return nil, err
}

func waitAsyncResumeStart(ctx context.Context, host RecoverHost, todoID string, op assistantwire.RolePipelineRecoveryOp, now time.Time, lang string) (*assistantwire.RolePipeline, bool, error) {
	deadline := time.Now().Add(200 * time.Millisecond)
	for {
		cur, err := host.Load(ctx, todoID)
		if err != nil || cur == nil {
			return nil, false, err
		}
		idx := recoveryOpIndex(cur, op)
		if idx < 0 {
			return nil, false, nil
		}
		curOp := cur.RecoveryOps[idx]
		if !curOp.Pending {
			if curOp.Stale {
				return nil, true, recoveryStaleErr(lang)
			}
			if !curOp.DeliveredAt.IsZero() && curOp.DeliveredSession != "" {
				return cur, true, nil
			}
			return nil, false, nil
		}
		if !curOp.DeliveredAt.IsZero() && curOp.DeliveredSession != "" {
			if claimed, cerr := claimRecoveryOp(ctx, host, todoID, curOp, now); cerr == nil {
				if final, _, ferr := finishRecoveryOp(ctx, host, todoID, op.Key, claimed, now, lang, true); ferr == nil {
					return final, true, nil
				}
			}
			return cur, true, nil
		}
		if !awaitingStageReceipt(cur, curOp) || cur.Delivery != nil && cur.Delivery.Target.SessionID != "" {
			return nil, false, nil
		}
		if time.Now().After(deadline) {
			return nil, true, recoveryInProgressErr(lang)
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// CreateDocument validates, stores and dispatches a new pipeline document.
func CreateDocument(ctx context.Context, h ManagerHost, todoID, title string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	p, err := CreateDocumentOnly(ctx, h, todoID, title, in, now)
	if err != nil {
		return nil, err
	}
	if err := h.Dispatch(ctx, todoID, p); err != nil {
		return p, err
	}
	return p, nil
}

// CreateDocumentOnly writes the durable pipeline without sending its first prompt.
func CreateDocumentOnly(ctx context.Context, h ManagerHost, todoID, title string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, err := h.Load(ctx, todoID)
	if err != nil {
		return nil, err
	}
	if prev != nil && (prev.Delivery != nil || HasPendingRecovery(prev) || PendingParallelStarts(prev)) {
		return nil, ErrConflict
	}
	if prev != nil && prev.State != assistantwire.RolePipelineCancelled && (len(prev.Attempts) > 0 || prev.PersonalTurn != nil) {
		return nil, fmt.Errorf("%w: it already has receipts; cancel it first", ErrConflict)
	}
	p, err := Normalize(todoID, cmpOr(in.Title, title), in, h.MaxReworkRounds(ctx), now, h.CollaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	for i, stage := range p.Stages {
		if stage.PersonalAgent != nil {
			target, err := Resolve(ctx, h.Connector(), stage.PersonalAgent)
			if err != nil {
				return nil, err
			}
			p.Stages[i].PersonalAgent = target
		}
	}
	expected := int64(0)
	if prev != nil {
		expected = prev.Revision
	}
	p.Revision = expected
	return h.Save(ctx, p, expected, now)
}

// ReviewHeldUnread is why BlocksReviewOperation holds the review of a task whose pipeline could not be read just now.
const ReviewHeldUnread = "Collaboration pipeline: review is on hold because its state could not be read."

// BlocksReviewOperation reports whether a running pipeline has not passed its final contract.
func BlocksReviewOperation(ctx context.Context, h ManagerHost, todoID string) (blocked bool, detail string) {
	if !h.On(ctx) {
		return false, ""
	}
	p, err := h.Load(ctx, todoID)
	if err != nil {
		h.Logf("task %s: check pipeline before review: %v", todoID, err)
		return true, ReviewHeldUnread
	}
	return BlocksReview(p)
}

// BindSessionOperation records the session that ran a stage on the stored document.
func BindSessionOperation(ctx context.Context, h ManagerHost, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	if session.SessionID == "" {
		return
	}
	p, err := h.Load(ctx, todoID)
	if err != nil || p == nil || !BindStageSession(p, session, now) {
		return
	}
	if _, err := h.Save(ctx, p, p.Revision, now); err != nil {
		h.Logf("task %s: bind stage %d session: %v", todoID, session.StageIndex+1, err)
	}
}

// DispatchStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func DispatchStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline) error {
	if p == nil || p.Delivery != nil || p.HandedOffToSupervisor || !p.ArchivedAt.IsZero() || !h.On(ctx) ||
		(p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return nil
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		return queueParallel(ctx, h, todoID, p, time.Now())
	}
	if PersonalStage(p) {
		if _, err := h.BeginPersonal(ctx, todoID, p); err != nil {
			h.Logf("task %s: dispatch personal stage: %v", todoID, err)
			return err
		}
		return nil
	}
	machine, session, _, _, ok := h.Agent(todoID)
	if !ok {
		if _, has := PriorStageSession(p); has {
			// Claim the durable handoff before dispatch returns, so a committed reroute is recoverable after a lost
			// reply or restart; the slow worker start stays asynchronous.
			return HandoffStage(context.WithoutCancel(ctx), h, todoID, p, p.Current)
		}
		h.ResumePlan(ctx, todoID, p)
		return nil
	}
	if StageBoundToAgent(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)) {
		return nil
	}
	return HandoffStage(context.WithoutCancel(ctx), h, todoID, p, p.Current)
}

// RedispatchStage forces a fresh execution of the current stage for a recovery action, even when the stage is
// already bound to the live Agent session.
func RedispatchStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return RedispatchStageWithKey(ctx, h, todoID, p, "", now)
}

// RedispatchStageWithKey is RedispatchStage with a stable idempotency key for the delivery it claims, so a recovered
// dispatch reuses the original key instead of issuing a second send/start. It never reports success without a real
// execution path: a bound session is sent to, an unbound stage hands off to a prior worker, a parallel stage fans
// out, and a personal stage must actually claim a live turn.
func RedispatchStageWithKey(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error {
	if !delivering(p) || !h.On(ctx) {
		return ErrConflict
	}
	if key != "" {
		key = string(proto.StartIdempotencyKey(textfmt.Clip(textfmt.OneLine(key), 200)))
	}
	if p.Delivery != nil {
		if key != "" && string(p.Delivery.Key) == key && p.Delivery.Target.StageIndex == p.Current {
			return recoveryInProgressErr(h.Lang(ctx))
		}
		return ErrConflict
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		return queueParallel(ctx, h, todoID, p, now)
	}
	if PersonalStage(p) {
		if p.PersonalTurn != nil {
			return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_turn_active")
		}
		if p.Stages[p.Current].PersonalAgent == nil || !p.Stages[p.Current].PersonalAgent.Background {
			return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
		}
		if key != "" {
			if claim, ok := personalRecoveryClaimFrom(ctx); ok {
				if claim.effectKey != key {
					return ErrConflict
				}
			} else if op := deliveryRecovery(p, proto.StartIdempotencyKey(key)); op != nil {
				if !personalRecoveryOpMatches(p, op, personalRecoveryClaim{effectKey: op.EffectKey, claimedAt: op.ClaimedAt}, false) {
					return ErrConflict
				}
				ctx = withPersonalRecoveryClaim(ctx, op.EffectKey, op.ClaimedAt)
			} else {
				ctx = withPersonalRecoveryClaim(ctx, key, time.Time{})
			}
		}
		saved, err := h.BeginPersonal(ctx, todoID, p)
		if err != nil {
			return err
		}
		if saved == nil || saved.PersonalTurn == nil || saved.PersonalTurn.ID == "" {
			return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
		}
		return nil
	}
	machine, session, agent, cwd, ok := h.Agent(todoID)
	if ok && StageBoundToAgent(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)) {
		ss, found := StageSessionFor(p, p.Current)
		if !found {
			ss = assistantwire.RolePipelineStageSession{}
		}
		target := ss
		target.StageIndex = p.Current
		target.MachineID, target.SessionID = assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session)
		target.Agent, target.Cwd = cmpOr(agent, target.Agent), cmpOr(cwd, target.Cwd)
		target.ReadOnly = p.Stages[p.Current].ReadOnly
		if err := SendStageWithKey(ctx, h.Delivery(todoID), p, target, StageMessageFor(h, ctx, todoID, p, p.Current), h.Unknown, key); err != nil {
			return fmt.Errorf("send the collaboration pipeline stage message: %w", err)
		}
		return nil
	}
	if !ok {
		if _, has := PriorStageSession(p); has {
			return HandoffStageWithKey(context.WithoutCancel(ctx), h, todoID, p, p.Current, key)
		}
		// No live agent and no prior stage session: ResumePlan is a no-op for an ordinary task, so never claim
		// the recovery succeeded without an execution.
		return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
	}
	return HandoffStageWithKey(context.WithoutCancel(ctx), h, todoID, p, p.Current, key)
}

// ApplyPipelineReceipt applies one stage receipt with compare-and-set retries and releases superseded seats.
func ApplyPipelineReceipt(ctx context.Context, h ManagerHost, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return applyBoundReceipt(ctx, h, todoID, in, expected, nil, now)
}

// GuardedReceiptWriter carries the exact REST authorization snapshot to
// the CAS read. A replacement document can reuse the same revision.
func GuardedReceiptWriter(host func() ManagerHost) func(context.Context, string, assistantwire.RolePipelineReceipt, *assistantwire.RolePipeline, time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return func(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
		return applyBoundReceipt(ctx, host(), id, in, expected.Revision, expected, now)
	}
}

func applyBoundReceipt(ctx context.Context, h ManagerHost, todoID string, in assistantwire.RolePipelineReceipt, expected int64, original *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	saved, decision, err := ApplyReceipt(
		func() (*assistantwire.RolePipeline, error) {
			// A personal stage finishes only through its live turn (rolepipeline.FinishTurn).
			p, err := h.Load(ctx, todoID)
			if err != nil || p == nil {
				return p, err
			}
			if original != nil && (!sameStageRound(original, p) ||
				(parallelStageOf(original) || parallelStageOf(p)) && !sameParallelReceiptSeat(original, p, in.SeatRole)) {
				return nil, ErrConflict
			}
			return p, CheckTurn(p, "")
		},
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, in, expected, now)
	if err != nil {
		return saved, decision, err
	}
	saved = releaseManagerSeats(ctx, h, todoID, saved, now)
	return saved, decision, nil
}

// ProducerStage reads the producer. Its binding is committed with the seat
// start keys so a late dispatch cannot change a replacement document.
func ProducerStage(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	machine, session, agent, cwd, linked := h.Agent(todoID)
	if !linked {
		return assistantwire.RolePipelineStageSession{}, false
	}
	ref := LiveStageSession(p, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session), agent, cwd)
	ref.StageIndex = PreviousProducingStage(p, p.Current)
	ref.ReadOnly, ref.Worktree = p.Stages[ref.StageIndex].ReadOnly, p.Stages[ref.StageIndex].Worktree
	return ref, true
}

// StartSeatWorker starts one parallel verification seat on the locked upstream commit.
func StartSeatWorker(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage, ref assistantwire.RolePipelineStageSession, head string) (proto.Session, error) {
	seat := findSeat(p, p.Current, stage.Role)
	if seat == nil || seat.StartKey == "" || seat.MachineID == "" || seat.MachineID != ref.MachineID ||
		seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
		return proto.Session{}, ErrConflict
	}
	host := h.Delivery(todoID)
	observed, err := resolveSeatStart(ctx, host, *seat)
	if err != nil {
		return proto.Session{}, errSeatStartPending
	}
	if observed.SessionID != "" {
		return proto.Session{SessionID: string(observed.SessionID)}, nil
	}
	prompt := VerifySeatMessage(p, p.Current, string(stage.Kind), stage.Role, head, h.Lang(ctx))
	resolved, pick, err := h.ResolveLaunch(ctx, todoID, WorkerDraft(p, stage, string(ref.MachineID), ref.Cwd), nil)
	// Resolving a launch can outlive the observation that claimed the
	// seats. Re-read both the assignment and task before crossing the
	// device boundary, even when launch preparation itself failed.
	current, readErr := h.Load(ctx, todoID)
	if readErr != nil || !sameParallelSeat(p, current, stage.Role) || !h.On(ctx) {
		return proto.Session{}, errSeatStartPending
	}
	if err != nil {
		if parallelStartGuard(ctx, host) != nil {
			return proto.Session{}, errSeatStartHeld
		}
		return proto.Session{}, err
	}
	title := h.Title(todoID) + " · " + string(stage.Role)
	if err := submitSeatStart(ctx, host, p, stage.Role, time.Now()); err != nil {
		return proto.Session{}, err
	}
	c, err := h.StartWorker(ctx, todoID, resolved, pick, nil, prompt, title, seat.StartRPCKey)
	if h.Unknown(err) || seatStartUncertain(err) {
		return proto.Session{}, errSeatStartPending
	}
	c.Agent = cmpOr(c.Agent, resolved.Runtime)
	return c, err
}

// AdvanceStage follows a committed receipt without replaying it on a dispatch or review failure.
func AdvanceStage(ctx context.Context, h ManagerHost, todoID string, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) error {
	if decision.WaitReview {
		return h.MarkReviewState(ctx, todoID, saved, now)
	}
	if decision.Rework || decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning {
		return h.Dispatch(ctx, todoID, saved)
	}
	return nil
}
