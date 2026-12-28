package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Two-layer automatic machine placement kernel mechanism:
//
// When task_plan omits machine, the task is persisted inside its started plan with TaskQueue.Key == "pending_placement".
// Visible tasks emit a one-way placement.pending wake event carrying only {plan_id, todo_id, batch_size}. External
// scheduler extensions granted the named-only tasks.schedule scope poll GET /api/v1/assistant/placement/pending
// (refreshing a short 60s active lease) and submit CAS assign/defer calls. The kernel re-verifies every hard constraint
// and atomically reserves an admission slot (claimIfAllowed) before starting the Agent and writing placement.go audit.
//
// Fallback is never fail-closed: with no active tasks.schedule lease (or for hidden privacy-space tasks), fallback runs
// at 0s; with an active lease, any task still unassigned after 15s falls back to admission.go:recommendMachine. Tasks
// with no matching computer remain queued up to the existing 30m admissionQueueMaxWait bound.

const (
	pendingPlacementQueueKey = "pending_placement"
	placementReasonExtension = "extension_assigned"
	placementReasonFallback  = "fallback_recommend"

	placementLeaseTTL     = 60 * time.Second
	placementDeferMin     = time.Second
	placementDeferMax     = 5 * time.Minute
	placementDeferDefault = 30 * time.Second
	placementBodyLimit    = 16 << 10
	placementIdleSweep    = time.Minute

	placementAssignRPCBudgetDefault = 8 * time.Second
	placementAssignRetryAfter       = 250 * time.Millisecond

	placementMaxCapabilities = 16
	placementMaxCandidates   = 32
	placementMaxTagRunes     = 64
	placementMaxReasonRunes  = 480
)

var (
	pendingPlacementFallbackWait  = 15 * time.Second
	pendingPlacementRetryInterval = 30 * time.Second
)

// taskPlacementWait persists automatic placement state inside TaskQueue so hub restarts resume cleanly.
type taskPlacementWait struct {
	Version    int       `json:"version"`
	BatchID    string    `json:"batch_id,omitempty"`
	BatchSize  int       `json:"batch_size,omitempty"`
	BatchIndex int       `json:"batch_index,omitempty"`
	EnqueuedAt time.Time `json:"enqueued_at"`
	FallbackAt time.Time `json:"fallback_at"`
	DeferUntil time.Time `json:"defer_until,omitempty"`
	LastReason string    `json:"last_reason,omitempty"`
	Notified   bool      `json:"notified,omitempty"`
}

// placementSchedulerBook holds short-TTL active scheduler leases and coordinates fallback sweeps.
type placementSchedulerBook struct {
	mu              sync.Mutex
	leases          map[string]time.Time // extension id -> lease expiry
	verdicts        map[string]map[string]placementMachineVerdict
	audit           []placementAuditEntry
	assignRPCBudget time.Duration
	wake            chan struct{}
	now             func() time.Time // tests override clock without sleeps
	inFlight        placementrank.InFlightSet
	manualSweep     bool // tests disable automatic background goroutine when placementFallbackLoop is not running
	loopRunning     atomic.Bool
	cooldowns       placementrank.CooldownBook
}

type placementEventPublisher interface {
	PlacementEvent(event string, params any) error
}

func (b *BusHub) PlacementEvent(event string, params any) error { return b.notifyHub(event, params) }

func (s *Service) placementNow() time.Time {
	s.placementSched.mu.Lock()
	fn := s.placementSched.now
	s.placementSched.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) placementWakeChan() chan struct{} {
	s.placementSched.mu.Lock()
	defer s.placementSched.mu.Unlock()
	if s.placementSched.wake == nil {
		s.placementSched.wake = make(chan struct{}, 1)
	}
	return s.placementSched.wake
}

func (s *Service) wakePendingPlacement() {
	ch := s.placementWakeChan()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// touchPlacementLease refreshes extID's short-TTL active scheduler lease.
func (s *Service) touchPlacementLease(extID string, now time.Time) time.Time {
	extID = strings.TrimSpace(extID)
	if extID == "" {
		return time.Time{}
	}
	exp := now.Add(placementLeaseTTL)
	s.placementSched.mu.Lock()
	if s.placementSched.leases == nil {
		s.placementSched.leases = map[string]time.Time{}
	}
	if previous, ok := s.placementSched.leases[extID]; !ok || !previous.After(now) {
		delete(s.placementSched.verdicts, extID)
	}
	s.placementSched.leases[extID] = exp
	s.placementSched.mu.Unlock()
	return exp
}

// hasActivePlacementLease reports whether at least one scheduler extension holds an unexpired lease at now.
func (s *Service) hasActivePlacementLease(now time.Time) bool {
	s.placementSched.mu.Lock()
	defer s.placementSched.mu.Unlock()
	active := false
	for id, exp := range s.placementSched.leases {
		if !exp.After(now) {
			delete(s.placementSched.leases, id)
			delete(s.placementSched.verdicts, id)
			continue
		}
		active = true
	}
	return active
}

// normalizePlacementConstraints validates and normalizes optional placement_constraints on t.
func (s *Service) normalizePlacementConstraints(ctx context.Context, t *PlanTask) error {
	normalized, err := admissionline.NormalizePlacementConstraints(t.PlacementConstraints, placementMaxCapabilities, placementMaxCandidates, placementMaxTagRunes, func(v string) string {
		if m, ok := s.machineByName(ctx, v); ok {
			return m.ID
		}
		return v
	})
	if err == nil {
		t.PlacementConstraints = normalized
	}
	return err
}

// normalizeToolEnv validates and normalizes optional per-task tool_env overrides on t.
func (t *PlanTask) normalizeToolEnv() error {
	if t == nil || len(t.ToolEnv) == 0 {
		if t != nil {
			t.ToolEnv = nil
		}
		return nil
	}
	norm, err := proto.SanitizeToolEnv(t.ToolEnv)
	if err != nil {
		return err
	}
	t.ToolEnv = norm
	return nil
}

// inheritTodoDispatchIsolation carries host resource_lock and tool_env overrides from prevTodo onto continuation task t.
func inheritTodoDispatchIsolation(prevTodo Todo, t *PlanTask) {
	if t == nil {
		return
	}
	if len(prevTodo.ToolEnv) > 0 {
		t.ToolEnv = proto.MergeToolEnv(prevTodo.ToolEnv, t.ToolEnv)
	}
	t.PlacementConstraints = placementrank.InheritResourceLock(prevTodo.ResourceLock, t.PlacementConstraints)
}

// setTodoDispatchIsolation attaches resource_lock and validated tool_env to the open Todo row on start.
func (s *Service) setTodoDispatchIsolation(todoID string, pc *assistantwire.PlacementConstraints, toolEnv map[string]string) {
	lock := ""
	if pc != nil {
		lock = pc.ResourceLock
	}
	if todoID == "" || (lock == "" && len(toolEnv) == 0) {
		return
	}
	s.todos.setDispatchIsolation(todoID, lock, toolEnv)
}

func (b *todoBook) setDispatchIsolation(todoID, lock string, toolEnv map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.todos[todoID]
	if t == nil {
		return
	}
	if lock != "" {
		t.ResourceLock = lock
	}
	if len(toolEnv) > 0 {
		t.ToolEnv = maps.Clone(toolEnv)
	}
}

func (s *Service) isHubDevice(ctx context.Context, d Device) bool {
	var m *proto.Machine
	if s.devs != nil {
		m, _, _ = s.devs.MachineResources(d.ID)
	}
	return s.isHubMachine(ctx, d, m)
}

// machineMatchesPlacementConstraints checks kernel-enforced hard placement constraints for candidate device d.
// Unknown capability tags are passed through because custom inventory belongs to the extension layer.
func (s *Service) machineMatchesPlacementConstraints(ctx context.Context, t PlanTask, d Device) (hitKey string, hitArgs i18n.Args, err error) {
	var m *proto.Machine
	if s.devs != nil {
		m, _, _ = s.devs.MachineResources(d.ID)
	}
	isHub := s.isHubMachine(ctx, d, m)
	if err := s.requireNodeBoundary(d, t.BoundaryConstraints); err != nil {
		return "boundary_constraints_unsupported", nil, err
	}
	if key, args, err := admissionline.CheckPlacementHardConstraints(t.spaceWorkspace(), t.Machine, d.ID, d.Name, machinePlatformOS(m), machinePlatformArch(m), isHub, s.admissionSettings(ctx), s.canonical, t.PlacementConstraints); err != nil {
		return key, args, err
	}
	return placementrank.EvaluateTaskManifestConstraints(s.devs, d.ID, firstNonEmpty(d.Name, d.ID), t.TodoID, t.PlacementConstraints, s.logf)
}

func (s *Service) preparedWorkspaceMachine(pt PlanTask) string {
	if w := pt.WorkspaceResolved; w != nil && placementrank.WorkspacePrepared(w.Created, w.Reused, pt.nodeDispatchedWorkspace()) {
		return strings.TrimSpace(w.Machine)
	}
	return ""
}

func (s *Service) devicePassesPlacementLocalChecks(ctx context.Context, pt PlanTask, d Device, pl *placement) (string, bool) {
	if prepared := s.preparedWorkspaceMachine(pt); prepared != "" && s.canonical(d.ID) != s.canonical(prepared) {
		pl.hit(d.ID, "workspace_prepared", nil)
		return "", false
	}
	if hitKey, hitArgs, err := s.machineMatchesPlacementConstraints(ctx, pt, d); err != nil {
		pl.hit(d.ID, hitKey, hitArgs)
		return "", false
	}
	dir, failKey := placementrank.CheckCandidateWorkspaceLocal(pt.Cwd, pt.scratchWorkspace() || pt.spaceWorkspace(), d, assistantWorkspace)
	if failKey != "" {
		pl.hit(d.ID, failKey, nil)
		return "", false
	}
	return dir, true
}

func (s *Service) probePlacementCandidate(probeCtx, parentCtx context.Context, pt PlanTask, machineID, dir string, checkPresence bool, pl *placement) (eligible, structural, missingLauncher, timedOut bool) {
	if probeCtx.Err() != nil {
		return false, false, false, true
	}
	// Resolve the effective launcher on this computer even when the task names no launcher (#15953).
	req := s.planTaskLaunchReq(probeCtx, &pt)
	resolved, model, err := s.models().TaskStartCompatibilityModel(probeCtx, req, machineID)
	if err != nil {
		if placementrank.IsContextTimeout(probeCtx, err) {
			return false, false, false, true
		}
		var line *i18n.Message
		if errors.As(err, &line) {
			pl.violation(machineID, line)
		} else {
			pl.hit(machineID, "tier_unavailable", i18n.Args{"tier": pt.Tier})
		}
		return false, false, false, false
	}
	checkedLauncher, checkedModel, missing := s.models().PlacementLauncherTarget(probeCtx, req, machineID, resolved, model, checkPresence)
	if probeCtx.Err() != nil {
		return false, false, false, true
	}
	if missing {
		pl.hit(machineID, "launcher_missing", i18n.Args{"launcher": checkedLauncher})
		return false, false, true, false
	}
	if err := s.checkRolePipelineMachine(probeCtx, pt, machineID, checkPresence, false); err != nil {
		return false, false, false, placementrank.IsContextTimeout(probeCtx, err)
	}
	if dir != "" && !pt.backendWorkspace() && !pt.scratchWorkspace() {
		if status := s.taskDirectoryStatus(probeCtx, machineID, dir); status == "node_rpc_timeout" || probeCtx.Err() != nil {
			if parentCtx == nil || parentCtx.Err() == nil {
				pl.hit(machineID, "node_rpc_timeout", nil)
			}
			return false, false, false, true
		} else if status != "" {
			pl.hit(machineID, status, nil)
			return false, false, false, false
		}
	}
	// Run the same on-the-spot health probe as assignPendingPlacement.
	if h, bad := s.models().LauncherUnusableNowFor(probeCtx, machineID, checkedLauncher, checkedModel); probeCtx.Err() != nil {
		if parentCtx == nil || parentCtx.Err() == nil {
			pl.hit(machineID, "node_rpc_timeout", nil)
		}
		return false, false, false, true
	} else if bad {
		pl.hit(machineID, "launcher_unhealthy", i18n.Args{"launcher": checkedLauncher, "kind": cmp.Or(h.Kind, "unhealthy")})
		return false, true, false, false
	}
	return true, true, false, false
}

func (s *Service) devicePassesPlacementHardConstraints(ctx context.Context, pt PlanTask, d Device, checkPresence bool, pl *placement) (eligible, structurallyEligible bool) {
	checkCtx := ctx
	if pl == nil {
		checkCtx = context.WithValue(ctx, placementKey{}, (*placement)(nil))
	} else if placementOf(ctx) != pl {
		checkCtx = context.WithValue(ctx, placementKey{}, pl)
	}
	dir, ok := s.devicePassesPlacementLocalChecks(checkCtx, pt, d, pl)
	if !ok {
		return false, false
	}
	eligible, structural, _, _ := s.probePlacementCandidate(checkCtx, nil, pt, d.ID, dir, checkPresence, pl)
	return eligible, structural
}

func (s *Service) placementLocalizedErr(ctx context.Context, err error) string {
	var msg *i18n.Message
	if errors.As(err, &msg) {
		return msg.Text(s.lang(ctx))
	}
	return err.Error()
}

func placementCandidateViews(pl *placement, labelFn func(string) string) []admissionline.PlacementCandidateView {
	if pl == nil {
		return nil
	}
	out := make([]admissionline.PlacementCandidateView, len(pl.Candidates))
	for i, c := range pl.Candidates {
		hits := make([]admissionline.PlacementHitView, len(c.Hits))
		for j, h := range c.Hits {
			hits[j] = admissionline.NewPlacementHitView(h.Key, h.Args)
		}
		label := c.Machine
		if labelFn != nil {
			label = labelFn(c.Machine)
		}
		out[i] = admissionline.NewPlacementCandidateView(c.Machine, label, hits)
	}
	return out
}

func (s *Service) placementNoMatchReason(ctx context.Context, pl *placement) string {
	views := placementCandidateViews(pl, func(m string) string {
		if d, ok := s.device(ctx, m); ok {
			return firstNonEmpty(d.Name, m)
		}
		return m
	})
	return clip(oneLine(admissionline.FormatPlacementNoMatch(s.lang(ctx), views)), placementMaxReasonRunes)
}

func placementDiagnosticLog(pl *placement) string {
	return admissionline.FormatPlacementDiagnosticLog(placementCandidateViews(pl, nil))
}

func (s *Service) pendingPlacementQueueEntry(ctx context.Context, planID string, batchSize, batchIdx int, now time.Time) TaskQueue {
	if batchSize < 1 {
		batchSize = 1
	}
	fallbackAt := now
	if s.hasActivePlacementLease(now) {
		fallbackAt = now.Add(pendingPlacementFallbackWait)
	}
	reason := i18n.T(s.lang(ctx), "assistant-tasks.placement_waiting")
	return TaskQueue{
		Reason:   reason,
		Key:      pendingPlacementQueueKey,
		Attempt:  0,
		QueuedAt: now,
		NextAt:   fallbackAt,
		Placement: &taskPlacementWait{
			Version:    1,
			BatchID:    planID,
			BatchSize:  batchSize,
			BatchIndex: batchIdx,
			EnqueuedAt: now,
			FallbackAt: fallbackAt,
			Notified:   true,
		},
	}
}

// placementWaitReason is the latest persisted diagnosis, or the initial scheduling
// message before the first placement attempt.
func (s *Service) placementWaitReason(ctx context.Context, task *PlanTask) string {
	if task == nil || task.Queue == nil || task.Queue.Key != pendingPlacementQueueKey {
		return ""
	}
	if reason := task.queueReason(); reason != "" {
		return reason
	}
	return i18n.T(s.lang(ctx), "assistant-tasks.placement_waiting")
}

func (s *Service) pendingPlacementPending(ctx context.Context, t Todo) bool {
	if t.ID == "" {
		return false
	}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.TodoID == t.ID && pt.Queue != nil && pt.Queue.Key == pendingPlacementQueueKey {
				return true
			}
		}
	}
	return false
}

func (s *Service) placementVisibleToExtensions(ctx context.Context, todoID string) bool {
	if todoID == "" {
		return false
	}
	return s.todoVerdicts(ctx, []string{todoID}, nil, nil)[todoID] == todoShown
}

func (s *Service) emitPlacementPending(planID, todoID string, batchSize int) {
	if planID == "" || todoID == "" || batchSize <= 0 {
		return
	}
	ev := assistantwire.PlacementPendingEvent{PlanID: assistantwire.PlanID(planID), TodoID: wireids.TodoID(todoID), BatchSize: batchSize}
	if pub, ok := s.hub.(placementEventPublisher); ok {
		if err := pub.PlacementEvent(assistantwire.EventPlacementPending, ev); err != nil {
			s.logf("placement: event %s: %v", todoID, err)
		}
		return
	}
	if pub, ok := s.hub.(todoEventPublisher); ok {
		if err := pub.TodoEvent(assistantwire.EventPlacementPending, ev); err != nil {
			s.logf("placement: event %s: %v", todoID, err)
		}
	}
}

func (s *Service) onPendingPlacementEnqueued(ctx context.Context, planID, todoID string, batchSize int) {
	now := s.placementNow()
	visible := s.placementVisibleToExtensions(ctx, todoID)
	activeLease := s.hasActivePlacementLease(now)
	s.logf("task %s: placement queue: enqueued (plan %s, visible=%t, active_lease=%t)", todoID, planID, visible, activeLease)
	if visible {
		s.emitPlacementPending(planID, todoID, batchSize)
	}
	needsImmediate := !visible || !activeLease
	if s.placementSched.loopRunning.Load() {
		s.wakePendingPlacement()
		return
	}
	s.placementSched.mu.Lock()
	manual := s.placementSched.manualSweep
	s.placementSched.mu.Unlock()
	if needsImmediate && !manual {
		s.taskStarting.Add(1)
		go func() {
			defer s.taskStarting.Add(-1)
			s.sweepPendingPlacement(s.runCtx())
		}()
	}
}

// placementFallbackLoop resumes persisted pending_placement tasks across hub restarts and drives 0s/15s fallback and 30m timeouts.
func (s *Service) placementFallbackLoop(ctx context.Context) {
	s.placementSched.loopRunning.Store(true)
	defer s.placementSched.loopRunning.Store(false)
	wake := s.placementWakeChan()
	for {
		nextWait := s.sweepPendingPlacement(ctx)
		if nextWait <= 0 {
			nextWait = placementIdleSweep
		}
		timer := time.NewTimer(nextWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// sweepPendingPlacement runs one pass over persisted pending_placement tasks and returns when the next check is due.
func placementBatchIndex(q *TaskQueue) int {
	if q != nil && q.Placement != nil {
		return q.Placement.BatchIndex
	}
	return 0
}

func (s *Service) sweepPendingPlacement(ctx context.Context) time.Duration {
	cctx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	defer cancel()
	if err := s.ensureTodosLoaded(cctx); err != nil {
		s.logf("placement queue: load todos: %v", err)
		return placementIdleSweep
	}
	now := s.placementNow()
	activeLease := s.hasActivePlacementLease(now)
	nextWake := placementIdleSweep
	type placementEntry struct {
		plan *TaskPlan
		idx  int
		pt   PlanTask
		todo Todo
	}
	var entries []placementEntry
	for _, p := range s.queueCandidatePlans(cctx) {
		if p.State != planStarted {
			continue
		}
		for i := range p.Tasks {
			if q := p.Tasks[i].Queue; q != nil && q.Key == pendingPlacementQueueKey {
				td, _ := s.todoNow(p.Tasks[i].TodoID)
				entries = append(entries, placementEntry{plan: p, idx: i, pt: p.Tasks[i], todo: td})
			}
		}
	}
	if prioritizeOwnerRequestsOf(s.settings(cctx)) && len(entries) > 1 {
		slices.SortStableFunc(entries, func(a, b placementEntry) int {
			return autonomy.ComparePlacementEntry(true,
				a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, placementBatchIndex(a.pt.Queue), a.plan.ID, a.pt.TodoID,
				b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, placementBatchIndex(b.pt.Queue), b.plan.ID, b.pt.TodoID)
		})
	}
	for _, e := range entries {
		func() {
			p, i, pt := e.plan, e.idx, e.pt
			q := pt.Queue
			todo, ok := s.todoNow(pt.TodoID)
			if !ok || todo.DoneAt != nil || todo.Cancelled() || db.TodoPutOff(todo.SomedayUntil) {
				s.placementSched.cooldowns.ClearTask(pt.TodoID)
				placementrank.WithWriteContext(ctx, func(wctx context.Context) {
					if err := s.patchPlanTask(wctx, p.ID, i, func(t *PlanTask) {
						if t.Queue != nil && t.Queue.Key == pendingPlacementQueueKey {
							t.Queue = nil
						}
					}); err != nil {
						s.logf("task %s: placement queue: clear ended task: %v", pt.TodoID, err)
					}
				})
				return
			}
			if now.Sub(q.QueuedAt) >= admissionQueueMaxWait {
				s.placementSched.cooldowns.ClearTask(pt.TodoID)
				placementrank.WithFailWriteContext(ctx, func(wctx context.Context) {
					s.failQueuedStart(wctx, p, i, pt, q)
				})
				return
			}
			pw := cmp.Or(q.Placement, &taskPlacementWait{Version: 1, BatchID: p.ID, BatchSize: 1, EnqueuedAt: q.QueuedAt, FallbackAt: q.NextAt})
			if !pw.DeferUntil.IsZero() && pw.DeferUntil.After(now) {
				nextWake = placementrank.ClampWake(nextWake, pw.DeferUntil.Sub(now))
				nextWake = placementrank.ClampWake(nextWake, admissionQueueMaxWait-now.Sub(q.QueuedAt))
				return
			}
			pctx, cancelProbe := placementrank.ProbeContext(ctx)
			defer cancelProbe()
			visible := s.placementVisibleToExtensions(pctx, pt.TodoID)
			if activeLease && visible && !pw.DeferUntil.IsZero() && !pw.Notified {
				placementrank.WithWriteContext(pctx, func(wctx context.Context) {
					s.emitPlacementPending(p.ID, pt.TodoID, max(pw.BatchSize, 1))
					_ = s.patchPlanTask(wctx, p.ID, i, func(t *PlanTask) {
						if t.Queue != nil && t.Queue.Key == pendingPlacementQueueKey && t.Queue.Placement != nil && t.Queue.Placement.Version == pw.Version {
							t.Queue.Placement.Notified = true
						}
					})
				})
			}
			fallbackDue := !pw.FallbackAt.After(now) || (q.Attempt == 0 && (!visible || !activeLease))
			if !fallbackDue {
				nextWake = placementrank.ClampWake(nextWake, pw.FallbackAt.Sub(now))
				nextWake = placementrank.ClampWake(nextWake, admissionQueueMaxWait-now.Sub(q.QueuedAt))
				return
			}
			s.runPlacementFallback(pctx, p, i, pt, pw.Version, now)
			nextWake = placementrank.ClampWake(nextWake, pendingPlacementRetryInterval)
			nextWake = placementrank.ClampWake(nextWake, admissionQueueMaxWait-now.Sub(q.QueuedAt))
		}()
	}
	return nextWake
}

// fallbackTaskLauncher is the launcher a deferred task would start on machine, judged by the selection ResolveLaunch
// starts it with (models.TaskStartLauncher): its own launcher, else its tier's pick on that machine, else its direction
// lead's pin or its space's default, else the profile's balanced pool, else agent.new. The fallback's candidate filter
// must judge this launcher so a task without an explicit launcher never gets recommended a computer whose resolved
// launcher is missing or unhealthy, which would reject the assignment every 30s until the 30m queue deadline.
func (s *Service) fallbackTaskLauncher(ctx context.Context, pt PlanTask, machine string) (string, error) {
	return s.models().TaskStartCompatibility(ctx, s.planTaskLaunchReq(ctx, &pt), machine)
}

// recommendPlanMachine is the read-only portion of placement. An owner
// reviewing permissions and a queued task use the same constraints and ranking.
func (s *Service) recommendPlanMachine(ctx context.Context, pt PlanTask, pl *placement) (Device, bool) {
	pctx := placementrank.WithManifestConstraints(context.WithValue(ctx, placementKey{}, pl), pt.PlacementConstraints)
	workload := placementrank.TaskWorkload(pt.PlacementConstraints)
	// Candidate filtering must match what assignPendingPlacement enforces. checkPresence is only relaxed on a second
	// pass for tasks without any launcher or tier: fitLauncher swaps a default launcher a computer lacks instead of
	// refusing, so a missing default alone must not starve the task when no computer offers it. A failing launcher is
	// always a refusal there and stays one here.
	suitable := func(checkPresence bool) func(Device) bool {
		return func(d Device) bool {
			eligible, structural := s.devicePassesPlacementHardConstraints(pctx, pt, d, checkPresence, pl)
			if structural {
				pl.considered = append(pl.considered, d.ID)
			}
			return eligible && (pl.startable == nil || pl.startable(d.ID))
		}
	}
	alt, ok := s.recommendMachine(pctx, "", suitable(true), workload)
	if !ok && pt.Launcher == "" && pt.Tier == "" {
		// No computer offers the resolved default: keep the pre-#15953 behavior and let the assignment swap to a
		// launcher the chosen computer has rather than failing at the queue deadline. Health stays enforced.
		alt, ok = s.recommendMachine(pctx, "", suitable(false), workload)
	}
	return alt, ok
}

func (s *Service) runPlacementFallback(ctx context.Context, p *TaskPlan, idx int, pt PlanTask, version int, now time.Time) {
	doneInFlight, acquired := s.placementSched.inFlight.Acquire(pt.TodoID)
	if !acquired {
		return
	}
	defer doneInFlight()

	pl := newPlacement("auto", "enforce")
	pl.TaskID = pt.TodoID
	pctx := context.WithValue(s.withVisitorOrigin(ctx, p.Conversation), placementKey{}, pl)

	var failReason, lastMachine string
	var assignErr error
	policy := placementrank.ResolveSlowCandidatePolicy(s.admissionSettings(pctx).SlowCandidateBackoff)
	if policy.Enabled() && s.preparedWorkspaceMachine(pt) == "" {
		mctx := placementrank.WithManifestConstraints(pctx, pt.PlacementConstraints)
		localDirs := map[string]string{}
		ranked := s.rankedAdmissionCandidates(mctx, "", func(d Device) bool {
			dir, ok := s.devicePassesPlacementLocalChecks(mctx, pt, d, pl)
			if ok {
				localDirs[d.ID] = dir
			}
			return ok
		}, placementrank.TaskWorkload(pt.PlacementConstraints))
		rankedIDs := make([]string, len(ranked))
		for i, r := range ranked {
			rankedIDs[i] = r.d.ID
		}
		assignCtx, cancelAssign, _ := s.placementAssignBudgetContext(pctx)
		defer cancelAssign()
		res := placementrank.RunSlowCandidateFallback(pctx, assignCtx, time.Now, s.placementNow, pt.TodoID, rankedIDs, s.canonical,
			pt.Launcher == "" && pt.Tier == "", policy, &s.placementSched.cooldowns,
			func(id string) { pl.hit(id, "candidate_cooldown", nil) },
			func(id string) { pl.hit(id, "node_rpc_timeout", nil) },
			func(probeCtx context.Context, machineID string, checkPresence bool) placementrank.ProbeCandidateResult {
				eligible, structural, missing, timedOut := s.probePlacementCandidate(probeCtx, pctx, pt, machineID, localDirs[machineID], checkPresence, pl)
				if structural {
					pl.considered = append(pl.considered, machineID)
				}
				return placementrank.NewProbeCandidateResult(eligible && (pl.startable == nil || pl.startable(machineID)), missing, timedOut)
			},
			func(aCtx context.Context, machineID string, probeTimeout time.Duration) placementrank.AssignCandidateResult {
				pl.Headroom = s.machineHeadroom(machineID)
				reason := placementrank.FormatAutoSelectionReason(s.lang(ctx), pl.Headroom)
				_, outcome, err := s.assignPendingPlacementChecked(aCtx, p.ID, p.Conversation, idx, pt, machineID, version, placementReasonFallback, reason, pl, probeTimeout)
				return placementrank.NewAssignCandidateResult(err == nil, outcome, err)
			})
		if res.Assigned() || res.ParentCanceled() || res.VersionConflict() {
			return
		}
		lastMachine, assignErr = res.LastMachine(), res.LastErr()
		if assignErr != nil {
			failReason = clip(oneLine(s.placementLocalizedErr(ctx, assignErr)), placementMaxReasonRunes)
		} else {
			failReason = s.placementNoMatchReason(ctx, pl)
		}
	} else if alt, ok := s.recommendPlanMachine(pctx, pt, pl); ok {
		pl.Headroom = s.machineHeadroom(alt.ID)
		reason := placementrank.FormatAutoSelectionReason(s.lang(ctx), pl.Headroom)
		if _, err := s.assignPendingPlacement(pctx, p.ID, p.Conversation, idx, pt, alt.ID, version, placementReasonFallback, reason, pl); err == nil {
			return
		} else {
			lastMachine, assignErr = alt.ID, err
			failReason = clip(oneLine(s.placementLocalizedErr(ctx, err)), placementMaxReasonRunes)
		}
	} else {
		failReason = s.placementNoMatchReason(ctx, pl)
	}

	retryAt := now.Add(pendingPlacementRetryInterval)
	attempt, updated := 0, false
	writeCtx, cancelWrite := placementrank.WriteContext(ctx)
	defer cancelWrite()
	if err := s.patchPlanTask(writeCtx, p.ID, idx, func(t *PlanTask) {
		if t.TodoID != pt.TodoID || t.Queue == nil || t.Queue.Key != pendingPlacementQueueKey {
			return
		}
		if t.Queue.Placement == nil {
			t.Queue.Placement = &taskPlacementWait{Version: version, BatchID: p.ID, BatchSize: 1, EnqueuedAt: t.Queue.QueuedAt}
		}
		if t.Queue.Placement.Version != version {
			return
		}
		t.Queue.Attempt++
		attempt = t.Queue.Attempt
		t.Queue.Reason = failReason
		t.Queue.NextAt = retryAt
		t.Queue.Placement.Version++
		t.Queue.Placement.LastReason = failReason
		t.Queue.Placement.DeferUntil = time.Time{}
		t.Queue.Placement.FallbackAt = retryAt
		t.Queue.Placement.Notified = true
		pl.ReasonKey = pendingPlacementQueueKey
		pl.Reason = failReason
		pl.WaitAt = retryAt
		t.Placement = pl
		updated = true
	}); err != nil {
		s.logf("task %s: placement fallback requeue: %v", pt.TodoID, err)
		return
	}
	if updated {
		if assignErr != nil {
			s.logf("task %s: placement queue (attempt %d): assign %s failed: %s", pt.TodoID, attempt, lastMachine, failReason)
		} else {
			s.logf("task %s: placement queue (attempt %d): %s [%s]", pt.TodoID, attempt, failReason, placementDiagnosticLog(pl))
		}
	}
}

type placementHTTPError struct {
	status int
	code   string
	err    error
	extra  map[string]any
}

func (e *placementHTTPError) Error() string { return e.err.Error() }
func (e *placementHTTPError) Unwrap() error { return e.err }

func (s *Service) placementAssignBudgetContext(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	budget := placementAssignRPCBudgetDefault
	s.placementSched.mu.Lock()
	if s.placementSched.assignRPCBudget > 0 {
		budget = s.placementSched.assignRPCBudget
	}
	s.placementSched.mu.Unlock()
	return placementrank.AssignBudgetContext(ctx, budget)
}

func placementNodeRPCTimeout(machine string, budget time.Duration) *placementHTTPError {
	return &placementHTTPError{status: http.StatusServiceUnavailable, code: "node_rpc_timeout",
		err: fmt.Errorf("node RPC to machine %q exceeded the %s assignment budget", machine, budget),
		extra: map[string]any{
			"machine": machine, "retry_after_ms": placementAssignRetryAfter.Milliseconds(),
		}}
}

func placementAssignRPCError(ctx context.Context, machine string, budget time.Duration, cause error) error {
	if placementrank.IsContextTimeout(ctx, cause) {
		return placementNodeRPCTimeout(machine, budget)
	}
	return nil
}

type placementAssignResult struct {
	PlanID      string   `json:"plan_id"`
	TodoID      string   `json:"todo_id"`
	Machine     string   `json:"machine"`
	Cwd         string   `json:"cwd"`
	PlacementID string   `json:"placement_id"`
	Warnings    []string `json:"warnings,omitempty"`
}

func placementCASErr(casResult string, expectedVersion, currentVersion int, currentMachine string) error {
	status, code, err, extra := placementrank.CASErrorDetail(casResult, expectedVersion, currentVersion, currentMachine)
	return &placementHTTPError{status: status, code: code, err: err, extra: extra}
}

// assignPendingPlacement verifies every kernel hard constraint and atomically claims an admission slot (claimIfAllowed)
// before CAS-committing the target machine into the plan and launching the Agent asynchronously.
func (s *Service) assignPendingPlacement(ctx context.Context, planID, conversation string, idx int, pt PlanTask, targetMachine string, expectedVersion int, reasonKey, reason string, audit *placement) (*placementAssignResult, error) {
	res, _, err := s.assignPendingPlacementChecked(ctx, planID, conversation, idx, pt, targetMachine, expectedVersion, reasonKey, reason, audit, 0)
	return res, err
}

func (s *Service) assignPendingPlacementChecked(ctx context.Context, planID, conversation string, idx int, pt PlanTask, targetMachine string, expectedVersion int, reasonKey, reason string, audit *placement, stage1Timeout time.Duration) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
	ctx, cancel, budget := s.placementAssignBudgetContext(s.withVisitorOrigin(ctx, conversation))
	defer cancel()
	requestCtx := placementrank.AssignRequestContext(ctx)
	stage1Ctx := ctx
	var cancelStage1 context.CancelFunc = func() {}
	if stage1Timeout > 0 {
		var ok bool
		stage1Ctx, cancelStage1, ok = placementrank.CandidateProbeContext(requestCtx, ctx, time.Now(), stage1Timeout)
		if !ok {
			return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementNodeRPCTimeout(targetMachine, budget)
		}
		defer cancelStage1()
	}
	stage1Fail := func(err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(false, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), err
	}
	stage1TimeoutFail := func(machine string, cause error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementAssignRPCError(stage1Ctx, machine, budget, cause)
	}
	stage2Fail := func(timedOut bool, err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(timedOut, true, false, false, requestCtx.Err() != nil, ctx.Err() != nil), err
	}
	if placementAssignRPCError(stage1Ctx, targetMachine, budget, nil) != nil {
		return stage1TimeoutFail(targetMachine, nil)
	}
	m, ok := s.machineByName(stage1Ctx, targetMachine)
	if !ok {
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "unknown_machine",
			err: fmt.Errorf("unknown machine %q", targetMachine)})
	}
	if !m.Reachable {
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "machine_offline",
			err: machineOffline(firstNonEmpty(m.Name, m.ID))})
	}
	if err := s.enforcePlacementMachineVerdict(stage1Ctx, &pt, m.ID, false); err != nil {
		return stage1Fail(err)
	}
	if hitKey, _, err := s.machineMatchesPlacementConstraints(stage1Ctx, pt, m); err != nil {
		if placementAssignRPCError(stage1Ctx, m.ID, budget, err) != nil {
			return stage1TimeoutFail(m.ID, err)
		}
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "constraint_violated", err: err,
			extra: map[string]any{"constraint": hitKey}})
	}

	candidate := pt
	candidate.Machine = m.ID
	scratchOrSpace := candidate.scratchWorkspace() || candidate.spaceWorkspace()
	expandedCwd, failKey := placementrank.CheckCandidateWorkspaceLocal(candidate.Cwd, scratchOrSpace, m, assistantWorkspace)
	switch failKey {
	case "scratch_unsupported":
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "scratch_unsupported",
			err: spacework.ScratchUnsupportedError(s.lang(ctx), firstNonEmpty(m.Name, m.ID))})
	case "directory_unknown":
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "directory_unknown",
			err: fmt.Errorf("computer %q has not reported a home directory to expand %q", firstNonEmpty(m.Name, m.ID), candidate.Cwd)})
	case "assistant_workspace":
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "agent_assistant_workspace",
			err: i18n.Err("rpc-errors.agent_assistant_workspace")})
	}
	if !scratchOrSpace {
		candidate.Cwd = expandedCwd
		if candidate.Cwd != "" && !candidate.backendWorkspace() {
			if status := s.taskDirectoryStatus(stage1Ctx, m.ID, candidate.Cwd); status == "node_rpc_timeout" {
				return nil, placementrank.NewAssignFailureOutcome(true, false, false, false, requestCtx.Err() != nil, ctx.Err() != nil), placementNodeRPCTimeout(m.ID, budget)
			} else if status != "" {
				return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: status,
					err: i18n.Err("assistant-tasks.placement_"+status, i18n.Args{
						"directory": candidate.Cwd, "machine": firstNonEmpty(m.Name, m.ID),
					})})
			}
		}
	}

	// Launcher fitting, speed/readonly/mode checks, and launcher health verification on the chosen computer.
	asked := ""
	if candidate.CallerPermission != nil {
		asked = strings.TrimSpace(*candidate.CallerPermission)
	}
	own := candidate.launchPick()
	resolved, _, fit, _, err := s.resolvePlanTask(stage1Ctx, &candidate, launchadapt.DraftFromTaskPlan, s.taskKeep(stage1Ctx, &candidate))
	if err != nil {
		if placementAssignRPCError(stage1Ctx, m.ID, budget, err) != nil {
			return stage1TimeoutFail(m.ID, err)
		}
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "launcher_unavailable", err: err})
	}
	if err := s.checkRolePipelineMachine(stage1Ctx, candidate, m.ID, false, false); err != nil {
		if placementAssignRPCError(stage1Ctx, m.ID, budget, err) != nil {
			return stage1TimeoutFail(m.ID, err)
		}
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "launcher_unavailable", err: err})
	}
	resolvedLauncher := cmp.Or(resolved.LegacyLauncher, resolved.Runtime)
	if mode := dispatchcap.TaskWorkspaceMode(candidate.Capability, resolved, candidate.CallerPermission, candidate.Readonly); mode != "" && !candidate.preservePermission {
		candidate.Permission, candidate.preservePermission = mode, true
	}
	configuredMode := resolved.ConfiguredLegacyMode()
	if !candidate.preservePermission {
		if candidate.CallerPermission != nil {
			candidate.Permission = *candidate.CallerPermission
			candidate.normalizeReadonlyPermission(readonlyModeOf(s.settings(stage1Ctx)))
		}
		candidate.Permission = dispatchcap.TaskDefault(fit, candidate.Readonly, candidate.Permission, configuredMode, nil)
	}
	takesModes := fit.TakesModes()
	if !takesModes {
		if err := models.StartModesRefused(cmp.Or(candidate.Launcher, resolvedLauncher), fit.Agent, asked, own.Effort); err != nil {
			return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "launcher_unavailable", err: err})
		}
		if asked != "" {
			candidate.Permission = ""
		}
	}
	if !models.StartTakesEffort(fit.Agent) {
		candidate.Effort = ""
	}
	if candidate.Permission == "" && takesModes {
		candidate.Permission = s.taskPermission(stage1Ctx, m.ID, nil)
	}
	// Name the resolved launcher and model, not the task's possibly empty fields: a default-launcher task must never
	// format a blank launcher in fixed_launcher_unhealthy, nor a tier task's model_route gate judge no model.
	// The candidate filter judges the same target, so it never selects a computer this gate then refuses (#45309).
	checkedLauncher, checkedModel, _ := s.models().PlacementLauncherTarget(stage1Ctx, s.planTaskLaunchReq(stage1Ctx, &candidate), m.ID,
		s.models().StartLauncher(stage1Ctx, cmp.Or(candidate.Launcher, resolvedLauncher)), resolved.EffectiveModel(), false)
	r, bad := s.models().LauncherUnusableNowFor(stage1Ctx, m.ID, checkedLauncher, checkedModel)
	if placementAssignRPCError(stage1Ctx, m.ID, budget, nil) != nil {
		return stage1TimeoutFail(m.ID, nil)
	}
	if bad {
		return stage1Fail(&placementHTTPError{status: http.StatusUnprocessableEntity, code: "launcher_unavailable",
			err: i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
				"machine": m.ID, "launcher": checkedLauncher, "reason": r.Error,
			})})
	}
	cancelStage1()
	// Stage 2: workspace preparation and admission claim. Once resolveTaskWorkspace runs, automatic failover stops.
	if err := s.resolveTaskWorkspace(ctx, &candidate); err != nil {
		if timeout := placementAssignRPCError(ctx, m.ID, budget, err); timeout != nil {
			return stage2Fail(true, timeout)
		}
		code := "workspace_unavailable"
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "scratch_unsupported" {
			code = "scratch_unsupported"
		}
		return stage2Fail(false, &placementHTTPError{status: http.StatusUnprocessableEntity, code: code, err: err})
	}
	s.resolveTaskRepo(ctx, &candidate)
	if timeout := placementAssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
		return stage2Fail(true, timeout)
	}

	pl := audit
	if pl == nil {
		pl = newPlacement("auto", "enforce")
	} else {
		cp := *pl
		cp.Candidates = pl.cloneCandidates()
		pl = &cp
	}
	if pt.Placement != nil && pt.Placement.ID != "" && pt.Placement.isPending() {
		pl.ID = pt.Placement.ID
		if !pt.Placement.At.IsZero() {
			pl.At = pt.Placement.At
		}
	}
	pl.TaskID = pt.TodoID
	pl.markPending(m.ID)
	pl.ReasonKey = reasonKey
	pl.Reason = clip(oneLine(reason), placementMaxReasonRunes)
	pl.candidate(m.ID)

	// Atomic admission gate & slot claim. Released on any failure or CAS conflict; handed to runPlanTaskStart on success.
	var release func()
	releaseTransferred := false
	defer func() {
		if release != nil && !releaseTransferred {
			release()
		}
	}()
	if s.devs != nil && s.admissionEnabled(ctx) {
		cfg := s.admissionSettings(ctx)
		direction := s.taskDirection(ctx, &candidate)
		launcher := s.models().StartLauncher(ctx, cmp.Or(candidate.Launcher, resolvedLauncher))
		lim := s.withPoolLimit(ctx, s.limitsForAt(ctx, s.placementNow(), m.ID, direction, candidate.Project, cfg).withLauncher(cfg, launcher), candidate.Pool, launcher)
		lim.Workload = placementrank.TaskWorkload(candidate.PlacementConstraints)
		if candidate.PlacementConstraints != nil {
			lim.ResourceLock = candidate.PlacementConstraints.ResourceLock
		}
		var violation *i18n.Message
		release, violation = s.claimIfAllowed(context.WithValue(ctx, placementKey{}, pl), m.ID, direction, lim)
		if violation != nil {
			if timeout := placementAssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
				return stage2Fail(true, timeout)
			}
			return stage2Fail(false, &placementHTTPError{status: http.StatusUnprocessableEntity, code: "admission_refused",
				err: s.admissionRefused(context.WithValue(ctx, placementKey{}, pl), &candidate, direction, launcher, violation)})
		}
	}

	if pl.Reason != "" {
		candidate.noteWhy(pl.Reason)
	}
	candidate.Placement = pl

	todo, _ := s.todoNow(pt.TodoID)
	readiness, readinessErr := s.taskTodoReadiness(ctx, todo, pt)
	if readinessErr != nil {
		s.logf("task %s: placement queue: read prerequisites: %v", pt.TodoID, readinessErr)
	}
	blocked := readinessErr != nil || !readiness.ready()
	// The bounded context ends before the CAS commit. A late timeout must never turn a committed assignment into a 503
	// or leave a launch running behind that response; once the CAS starts, its outcome is authoritative.
	if timeout := placementAssignRPCError(ctx, m.ID, budget, nil); timeout != nil {
		return stage2Fail(true, timeout)
	}
	if err := s.enforcePlacementMachineVerdict(ctx, &candidate, m.ID, false); err != nil {
		return stage2Fail(false, err)
	}
	ctx = requestCtx

	wasRetry := false
	casResult := "not_pending"
	currentVersion := 0
	currentMachine := ""
	applyPatch := func(live *PlanTask) {
		if live.TodoID != pt.TodoID {
			casResult = "not_found"
			return
		}
		if live.Queue == nil || live.Queue.Key != pendingPlacementQueueKey {
			casResult = "already_assigned"
			currentMachine = live.Machine
			return
		}
		liveVer := 1
		if live.Queue.Placement != nil && live.Queue.Placement.Version > 0 {
			liveVer = live.Queue.Placement.Version
		}
		if liveVer != expectedVersion {
			casResult = "version_mismatch"
			currentVersion = liveVer
			return
		}
		wasRetry = live.Queue.Retry
		live.Machine, live.ForceMachine, live.ForceReason = candidate.Machine, candidate.ForceMachine, candidate.ForceReason
		live.Cwd, live.Repo, live.Workspace = candidate.Cwd, candidate.Repo, candidate.Workspace
		live.WorkspaceResolved, live.WorkspaceInferred = candidate.WorkspaceResolved, candidate.WorkspaceInferred
		live.Launcher, live.Model, live.Effort, live.Speed, live.Tier = candidate.Launcher, candidate.Model, candidate.Effort, candidate.Speed, candidate.Tier
		live.Permission, live.Why, live.Placement = candidate.Permission, candidate.Why, pl
		if blocked {
			q := s.blockerWaitQueue(ctx, readiness.refs())
			q.Retry = wasRetry
			live.Queue = q
			live.Placement = queuedPlacement(*live, q)
			pl = live.Placement
		} else {
			live.Queue = nil
		}
		casResult = "ok"
	}
	commitFail := func(conflict bool, err error) (*placementAssignResult, placementrank.AssignFailureOutcome, error) {
		return nil, placementrank.NewAssignFailureOutcome(false, true, true, conflict, requestCtx.Err() != nil, false), err
	}
	if !candidate.OwnerStarted {
		var patchErr error
		for attempt := 0; attempt < 2; attempt++ {
			revBlocked, standingRev, revErr := standingRevocationBlocksTask(ctx, s, candidate)
			if revErr != nil {
				return commitFail(false, fmt.Errorf("read standing authorizations: %w", revErr))
			}
			if revBlocked {
				return commitFail(false, &placementHTTPError{status: http.StatusUnprocessableEntity, code: "standing_revoked",
					err: errors.New("standing authorization was revoked for this computer and directory; owner confirmation is required")})
			}
			casResult = "not_pending"
			_, patchErr = s.editPlanTask(ctx, planID, idx, &standingRev, func(pt *PlanTask) error { applyPatch(pt); return nil })
			if errors.Is(patchErr, db.ErrSettingRevisionConflict) {
				if attempt == 0 {
					continue
				}
				return commitFail(false, &placementHTTPError{status: http.StatusUnprocessableEntity, code: "standing_revoked",
					err: errors.New("standing authorizations changed during placement; owner confirmation is required")})
			}
			break
		}
		if patchErr != nil {
			return commitFail(false, patchErr)
		}
	} else if err := s.patchPlanTask(ctx, planID, idx, applyPatch); err != nil {
		return commitFail(false, err)
	}
	if casResult != "ok" {
		return commitFail(casResult == "version_mismatch" || casResult == "already_assigned", placementCASErr(casResult, expectedVersion, currentVersion, currentMachine))
	}

	s.placementSched.cooldowns.ClearTask(pt.TodoID)
	s.savePlacement(ctx, pl)
	if blocked {
		s.logf("task %s: placed on %s and waiting for prerequisites", pt.TodoID, m.ID)
	} else {
		s.logf("task %s: placement queue: assigned to %s (%s)", pt.TodoID, m.ID, pl.Reason)
		candidate.Queue = nil
		candidate.admissionRelease = release
		candidate.admissionClaimMachine = m.ID
		releaseTransferred = true
		s.startPlanTaskAsync(planID, conversation, idx, candidate, wasRetry, nil)
	}
	assignedCwd := candidate.Cwd
	if assignedCwd == "" && candidate.WorkspaceResolved != nil {
		assignedCwd = candidate.WorkspaceResolved.Path
	}
	return &placementAssignResult{
		PlanID: planID, TodoID: pt.TodoID, Machine: m.ID, Cwd: assignedCwd, PlacementID: pl.ID,
		Warnings: slices.Clone(candidate.schedulerWarnings),
	}, placementrank.AssignFailureOutcome{}, nil
}

func (s *Service) findPendingPlacementTask(ctx context.Context, todoID string) (*TaskPlan, int, PlanTask, bool) {
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.TodoID == todoID {
				return p, i, pt, true
			}
		}
	}
	if todo, ok := s.todoNow(todoID); ok {
		if p, i, err := s.currentPlanAssignment(ctx, todo); err == nil {
			return p, i, p.Tasks[i], true
		}
	}
	return nil, 0, PlanTask{}, false
}

func (s *Service) deferPendingPlacement(ctx context.Context, planID string, idx int, todoID, reason string, nextAt time.Time, expectedVersion int) (int, time.Time, error) {
	now := s.placementNow()
	nextAt = placementrank.ClampDeferTime(now, nextAt, placementDeferMin, placementDeferMax, placementDeferDefault)
	reason = clip(oneLine(reason), placementMaxReasonRunes)
	fallbackAt := nextAt.Add(pendingPlacementFallbackWait)
	casResult := "not_pending"
	newVersion := 0
	currentVersion := 0
	currentMachine := ""
	if err := s.patchPlanTask(ctx, planID, idx, func(live *PlanTask) {
		if live.TodoID != todoID {
			casResult = "not_found"
			return
		}
		if live.Queue == nil || live.Queue.Key != pendingPlacementQueueKey {
			casResult = "already_assigned"
			currentMachine = live.Machine
			return
		}
		if live.Queue.Placement == nil {
			live.Queue.Placement = &taskPlacementWait{Version: 1, BatchID: planID, BatchSize: 1, EnqueuedAt: live.Queue.QueuedAt}
		}
		if live.Queue.Placement.Version != expectedVersion {
			casResult = "version_mismatch"
			currentVersion = live.Queue.Placement.Version
			return
		}
		live.Queue.Attempt++
		live.Queue.Reason = reason
		live.Queue.NextAt = nextAt
		live.Queue.Placement.Version++
		live.Queue.Placement.LastReason = reason
		live.Queue.Placement.DeferUntil = nextAt
		live.Queue.Placement.FallbackAt = fallbackAt
		live.Queue.Placement.Notified = false
		live.Placement = queuedPlacement(*live, live.Queue)
		newVersion = live.Queue.Placement.Version
		casResult = "ok"
	}); err != nil {
		return 0, time.Time{}, err
	}
	if casResult == "ok" {
		s.wakePendingPlacement()
		return newVersion, nextAt, nil
	}
	return 0, time.Time{}, placementCASErr(casResult, expectedVersion, currentVersion, currentMachine)
}

func writePlacementErr(w http.ResponseWriter, err error) {
	var pe *placementHTTPError
	if errors.As(err, &pe) {
		body := map[string]any{"error": pe.Error(), "code": pe.code}
		for k, v := range pe.extra {
			body[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(pe.status)
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	apierr.Write(w, http.StatusServiceUnavailable, err)
}

func (s *Service) checkPlacementCaller(w http.ResponseWriter, r *http.Request) (fromExtension bool, extID string, ok bool) {
	role := r.Header.Get(assistantwire.RoleHeader)
	if role != "" && role != roleFull && role != roleExtension {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot access placement scheduling"))
		return false, "", false
	}
	if role == roleExtension {
		extID = strings.TrimSpace(r.Header.Get(ExtensionHeader))
		if extID == "" {
			apierr.Write(w, http.StatusForbidden, errors.New("the extension of this request is unknown"))
			return false, "", false
		}
		s.touchPlacementLease(extID, s.placementNow())
		return true, extID, true
	}
	return false, "", true
}

// placementRoutes registers the tasks.schedule endpoints. The pending queue uses CAS assign/defer;
// lease-owned machine verdicts and their audit are registered by placementVerdictRoutes.
func (s *Service) placementRoutes() {
	s.placementVerdictRoutes()
	s.handle("GET /api/v1/assistant/placement/pending", func(w http.ResponseWriter, r *http.Request) {
		fromExt, _, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		if !s.todosReadable(ctx, w) {
			return
		}
		now := s.placementNow()
		type pendingCandidate struct {
			planID string
			pt     PlanTask
			todo   Todo
		}
		var raw []pendingCandidate
		var todoIDs []string
		for _, p := range s.queueCandidatePlans(ctx) {
			if p.State != planStarted {
				continue
			}
			for _, pt := range p.Tasks {
				if pt.TodoID == "" || pt.Queue == nil || pt.Queue.Key != pendingPlacementQueueKey {
					continue
				}
				todo, exists := s.todoNow(pt.TodoID)
				if !exists || todo.DoneAt != nil || todo.Cancelled() {
					continue
				}
				if pt.Queue.Placement != nil && !pt.Queue.Placement.DeferUntil.IsZero() && pt.Queue.Placement.DeferUntil.After(now) {
					continue
				}
				raw = append(raw, pendingCandidate{planID: p.ID, pt: pt, todo: todo})
				todoIDs = append(todoIDs, pt.TodoID)
			}
		}
		if prioritizeOwnerRequestsOf(s.settings(ctx)) && len(raw) > 1 {
			slices.SortStableFunc(raw, func(a, b pendingCandidate) int {
				return autonomy.ComparePlacementEntry(true,
					a.todo.OwnerRequested, a.todo.OwnerPriorityOverride, a.todo.Priority, a.pt.Queue.QueuedAt, placementBatchIndex(a.pt.Queue), a.planID, a.pt.TodoID,
					b.todo.OwnerRequested, b.todo.OwnerPriorityOverride, b.todo.Priority, b.pt.Queue.QueuedAt, placementBatchIndex(b.pt.Queue), b.planID, b.pt.TodoID)
			})
		}
		var hidden map[string]bool
		if fromExt && len(todoIDs) > 0 {
			hidden = s.todosHidden(ctx, todoIDs, nil)
		}
		tasks := make([]assistantwire.PlacementPendingTask, 0, len(raw))
		for _, item := range raw {
			if hidden[item.pt.TodoID] {
				continue
			}
			q, pw := item.pt.Queue, item.pt.Queue.Placement
			var ver, batchSize, batchIdx int
			var batchID, lastReason string
			var fallbackAt time.Time
			if pw != nil {
				ver, batchID, batchSize, batchIdx, fallbackAt, lastReason = pw.Version, pw.BatchID, pw.BatchSize, pw.BatchIndex, pw.FallbackAt, pw.LastReason
			}
			tasks = append(tasks, placementrank.BuildPendingTask(item.planID, item.pt.TodoID, item.pt.Role, item.pt.Readonly,
				item.pt.Launcher, item.pt.Tier, item.pt.Host, item.pt.Cwd, item.pt.MachinePolicy,
				item.pt.PlacementConstraints, q.Attempt, q.QueuedAt, q.NextAt, ver, batchID, batchSize, batchIdx, fallbackAt, lastReason, pw != nil))
		}
		apierr.WriteJSON(w, map[string]any{"lease_ttl_seconds": int(placementLeaseTTL.Seconds()), "tasks": tasks})
	})

	s.handle("POST /api/v1/assistant/placement/{todo_id}/assign", func(w http.ResponseWriter, r *http.Request) {
		fromExt, extID, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		var in struct {
			Machine      string `json:"machine"`
			Reason       string `json:"reason"`
			Version      int    `json:"version"`
			ForceMachine bool   `json:"force_machine"`
			ForceReason  string `json:"force_reason"`
		}
		todoID, ok := decodePlacementAction(w, r, &in)
		if !ok {
			return
		}
		if in.Machine, in.Reason = strings.TrimSpace(in.Machine), strings.TrimSpace(in.Reason); in.Machine == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("machine is required"))
			return
		}
		if in.Version <= 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("version must be a positive integer"))
			return
		}
		p, idx, pt, ok := s.resolvePendingPlacementTarget(w, r.Context(), fromExt, todoID)
		if !ok {
			return
		}
		if pt.Queue == nil || pt.Queue.Key != pendingPlacementQueueKey {
			writePlacementErr(w, placementCASErr("already_assigned", in.Version, 0, pt.Machine))
			return
		}
		curVer := 1
		if pt.Queue.Placement != nil && pt.Queue.Placement.Version > 0 {
			curVer = pt.Queue.Placement.Version
		}
		if curVer != in.Version {
			writePlacementErr(w, placementCASErr("version_mismatch", in.Version, curVer, ""))
			return
		}
		pt.ForceMachine, pt.ForceReason = in.ForceMachine, in.ForceReason
		if err := validatePlacementForceReason(&pt); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res, err := s.assignPendingPlacement(r.Context(), p.ID, p.Conversation, idx, pt, in.Machine, in.Version,
			placementReasonExtension, placementrank.DefaultAssignAuditReason(in.Reason, fromExt, extID), nil)
		if err != nil {
			writePlacementErr(w, err)
			return
		}
		out := map[string]any{
			"assigned": true, "plan_id": res.PlanID, "todo_id": res.TodoID, "machine": res.Machine,
			"cwd": res.Cwd, "placement_id": res.PlacementID, "placement_status": placementStatusPending,
		}
		if len(res.Warnings) > 0 {
			out["warnings"] = res.Warnings
		}
		apierr.WriteJSON(w, out)
	})

	s.handle("POST /api/v1/assistant/placement/{todo_id}/defer", func(w http.ResponseWriter, r *http.Request) {
		fromExt, _, ok := s.checkPlacementCaller(w, r)
		if !ok {
			return
		}
		var in struct {
			Reason  string    `json:"reason"`
			NextAt  time.Time `json:"next_at"`
			Version int       `json:"version"`
		}
		todoID, ok := decodePlacementAction(w, r, &in)
		if !ok {
			return
		}
		if in.Reason = strings.TrimSpace(in.Reason); in.Reason == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("reason is required"))
			return
		}
		if in.Version <= 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("version must be a positive integer"))
			return
		}
		p, idx, pt, ok := s.resolvePendingPlacementTarget(w, r.Context(), fromExt, todoID)
		if !ok {
			return
		}
		newVer, nextAt, err := s.deferPendingPlacement(r.Context(), p.ID, idx, pt.TodoID, in.Reason, in.NextAt, in.Version)
		if err != nil {
			writePlacementErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"deferred": true, "plan_id": p.ID, "todo_id": pt.TodoID, "version": newVer, "next_at": nextAt})
	})
}

func decodePlacementAction(w http.ResponseWriter, r *http.Request, dst any) (string, bool) {
	todoID := strings.TrimSpace(r.PathValue("todo_id"))
	if todoID == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("todo_id is required"))
		return "", false
	}
	if err := placementrank.DecodeStrictJSON(w, r.Body, placementBodyLimit, dst); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return "", false
	}
	return todoID, true
}

func (s *Service) resolvePendingPlacementTarget(w http.ResponseWriter, ctx context.Context, fromExt bool, todoID string) (*TaskPlan, int, PlanTask, bool) {
	if !s.todosReadable(ctx, w) {
		return nil, 0, PlanTask{}, false
	}
	if fromExt && s.todosHidden(ctx, []string{todoID}, nil)[todoID] {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, 0, PlanTask{}, false
	}
	todo, exists := s.todoNow(todoID)
	if !exists {
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		return nil, 0, PlanTask{}, false
	}
	if todo.DoneAt != nil || todo.Cancelled() {
		writePlacementErr(w, &placementHTTPError{status: http.StatusConflict, code: "placement_conflict", err: errors.New("task is no longer open")})
		return nil, 0, PlanTask{}, false
	}
	p, idx, pt, found := s.findPendingPlacementTask(ctx, todoID)
	if !found {
		writePlacementErr(w, placementCASErr("not_found", 0, 0, ""))
		return nil, 0, PlanTask{}, false
	}
	return p, idx, pt, true
}
