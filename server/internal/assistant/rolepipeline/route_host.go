package rolepipeline

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// routeHostAdapter implements RouteHost and RecoverHost from injected functions, so the manager root package keeps
// only the Service-specific closures and the route bodies stay in this component.
type routeHostAdapter struct {
	HandleTodoAndTaskFn  func(todoRoute, taskRoute string, fn http.HandlerFunc)
	HandleFn             func(pattern string, fn http.HandlerFunc)
	HandleTaskFn         func(pattern string, fn http.HandlerFunc)
	FullRoleFn           func(r *http.Request) bool
	EnabledFn            func(ctx context.Context) bool
	LoadFn               func(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	EnsureTodosLoadedFn  func(ctx context.Context) error
	TodoOpenFn           func(ctx context.Context, todoID string) bool
	CreateDocumentFn     func(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error)
	BeginPersonalFn      func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error)
	DispatchFn           func(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	MarkReviewFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	SaveFn               func(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeatsFn       func(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) error
	ApplyReceiptFn       func(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	CollaborationRolesFn func(ctx context.Context) []assistantwire.CollaborationRole
	PersonalAgentsFn     func(ctx context.Context) []assistantwire.RolePersonalAgent
	CurrentMachineFn     func(todoID string) string
	ProjectFn            func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary
	LangFn               func(ctx context.Context) string
	TaskFactsFn          func(ctx context.Context, todoID string) TaskFacts
	SessionsFn           func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool)
	RetryStartFn         func(ctx context.Context, todoID string, failedAt time.Time) (bool, error)
	RedispatchFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	RedispatchKeyedFn    func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error
	NudgeReceiptFn       func(ctx context.Context, todoID string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error
	SupervisorFn         func(ctx context.Context, todoID string) (supervisor, title string, reachable bool)
	NotifySupervisorFn   func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error
	SkipReviewFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

// NewRouteHost returns the adapter used by the manager to bind the route and recovery ports.
func NewRouteHost() *routeHostAdapter { return &routeHostAdapter{} }

// BindTaskView uses one task reader for action guards and responses. The latter
// must project the exact pipeline revision returned by the operation.
func BindTaskView[T SessionSource](h *routeHostAdapter,
	read func(context.Context, string, *assistantwire.RolePipeline, time.Time) (TaskFacts, *assistantwire.RolePipelineSummary),
	host func(string) T,
) {
	h.TaskFactsFn = func(ctx context.Context, id string) TaskFacts {
		facts, _ := read(ctx, id, nil, time.Now().UTC())
		return facts
	}
	h.SessionsFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
		return host(id).StageSessions(ctx, p)
	}
	h.ProjectFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary {
		_, sum := read(ctx, id, p, now)
		return sum
	}
}

func (h *routeHostAdapter) HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc) {
	h.HandleTodoAndTaskFn(todoRoute, taskRoute, fn)
}
func (h *routeHostAdapter) Handle(pattern string, fn http.HandlerFunc) { h.HandleFn(pattern, fn) }
func (h *routeHostAdapter) HandleTask(pattern string, fn http.HandlerFunc) {
	h.HandleTaskFn(pattern, fn)
}
func (h *routeHostAdapter) FullRole(r *http.Request) bool    { return h.FullRoleFn(r) }
func (h *routeHostAdapter) Enabled(ctx context.Context) bool { return h.EnabledFn(ctx) }
func (h *routeHostAdapter) Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return h.LoadFn(ctx, todoID)
}
func (h *routeHostAdapter) EnsureTodosLoaded(ctx context.Context) error {
	return h.EnsureTodosLoadedFn(ctx)
}
func (h *routeHostAdapter) TodoOpen(ctx context.Context, todoID string) bool {
	return h.TodoOpenFn(ctx, todoID)
}
func (h *routeHostAdapter) CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.CreateDocumentFn(ctx, todoID, in, now)
}
func (h *routeHostAdapter) BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	return h.BeginPersonalFn(ctx, todoID, p, device)
}
func (h *routeHostAdapter) Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error {
	return h.DispatchFn(ctx, todoID, p)
}
func (h *routeHostAdapter) MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.MarkReviewFn(ctx, todoID, p, now)
}
func (h *routeHostAdapter) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.SaveFn(ctx, p, expected, now)
}
func (h *routeHostAdapter) ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) error {
	return h.ReleaseSeatsFn(ctx, todoID, seats)
}
func (h *routeHostAdapter) ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return h.ApplyReceiptFn(ctx, todoID, in, expected, now)
}
func (h *routeHostAdapter) CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	return h.CollaborationRolesFn(ctx)
}
func (h *routeHostAdapter) PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent {
	return h.PersonalAgentsFn(ctx)
}
func (h *routeHostAdapter) CurrentMachine(todoID string) string { return h.CurrentMachineFn(todoID) }
func (h *routeHostAdapter) Project(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary {
	return h.ProjectFn(ctx, todoID, p, now)
}
func (h *routeHostAdapter) Lang(ctx context.Context) string { return h.LangFn(ctx) }
func (h *routeHostAdapter) TaskFacts(ctx context.Context, todoID string) TaskFacts {
	facts := h.TaskFactsFn(ctx, todoID)
	if !facts.ReadFailed && h.SessionsFn != nil {
		if p, err := h.Load(ctx, todoID); err != nil || p == nil {
			facts.ReadFailed = true
		} else {
			sessions, known := h.SessionsFn(ctx, todoID, p)
			facts.SessionUnknown = !known
			now := time.Now().UTC()
			facts.SessionActive = HasActiveSession(p, sessions, now)
			facts.observeReceipt(p, sessions, now)
			if facts.SessionUnknown {
				facts.ReceiptMissing, facts.receiptUnknown = false, true
			}
		}
	}
	return facts
}
func (h *routeHostAdapter) RetryStart(ctx context.Context, todoID string, failedAt time.Time) (bool, error) {
	return h.RetryStartFn(ctx, todoID, failedAt)
}
func (h *routeHostAdapter) Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	if h.RedispatchFn != nil {
		return h.RedispatchFn(ctx, todoID, p, now)
	}
	if h.RedispatchKeyedFn != nil {
		return h.RedispatchKeyedFn(ctx, todoID, p, "", now)
	}
	return nil
}

// RedispatchWithKey redispaches a recovered stage with its stable idempotency key, when the host supports it.
func (h *routeHostAdapter) RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error {
	if h.RedispatchKeyedFn != nil {
		return h.RedispatchKeyedFn(ctx, todoID, p, key, now)
	}
	return h.RedispatchFn(ctx, todoID, p, now)
}
func (h *routeHostAdapter) NudgeReceipt(ctx context.Context, todoID string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	return h.NudgeReceiptFn(ctx, todoID, op, now)
}
func (h *routeHostAdapter) Supervisor(ctx context.Context, todoID string) string {
	if supervisor, _, reachable := h.SupervisorFn(ctx, todoID); reachable {
		return supervisor
	}
	return ""
}
func (h *routeHostAdapter) NotifySupervisor(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error {
	return h.NotifySupervisorFn(ctx, todoID, p, key, note, now)
}
func (h *routeHostAdapter) SkipReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.SkipReviewFn(ctx, todoID, p, now)
}

// SummaryForTask projects p with the task's facts and, only while the pipeline observes a live stage, its agents.
func SummaryForTask(p *assistantwire.RolePipeline, now time.Time, facts TaskFacts, agents func() []proto.Session) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	var live []proto.Session
	if ObservesLive(p) || p.State == assistantwire.RolePipelineNeedsUser {
		if agents != nil {
			live = agents()
		}
	}
	return SummaryWithFacts(p, live, now, facts)
}

// RequireTodo looks up todoID and returns ErrNotFound when lookup has no value.
func RequireTodo[T any](lookup func(string) (T, bool), id string, fn func(T) (*assistantwire.RolePipeline, error)) (*assistantwire.RolePipeline, error) {
	t, ok := lookup(id)
	if !ok {
		return nil, ErrNotFound
	}
	return fn(t)
}

// RequireTodoLoaded looks up todoID, loads todos once when absent, and returns missing with a store that has no todo
// source (storeless manager).
func RequireTodoLoaded[T any](ctx context.Context, id string, lookup func(string) (T, bool), ensure func(context.Context) error, hasStore func() bool, missing error) (T, error) {
	var zero T
	if t, ok := lookup(id); ok {
		return t, nil
	}
	if err := ensure(ctx); err != nil {
		return zero, err
	}
	if t, ok := lookup(id); ok {
		return t, nil
	}
	if !hasStore() {
		return zero, nil
	}
	return zero, missing
}

// WithTodo runs fn with todoID's value when lookup has one.
func WithTodo[T any](lookup func(string) (T, bool), id string, fn func(T)) {
	if t, ok := lookup(id); ok {
		fn(t)
	}
}

// TodoResult is fn(t) when lookup has todoID, otherwise missing.
func TodoResult[T, R any](lookup func(string) (T, bool), id string, fn func(T) R, missing R) R {
	t, ok := lookup(id)
	if !ok {
		return missing
	}
	return fn(t)
}

// RetryStartResult normalizes a non-retryable start error into a non-started result.
func RetryStartResult(started bool, err error, ignored ...error) (bool, error) {
	for _, e := range ignored {
		if errors.Is(err, e) {
			return false, nil
		}
	}
	return started, err
}

// NudgeReceiptFor sends the manual reminder and arms the next automatic reminder when the reminder succeeds.
func NudgeReceiptFor(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, lang string, now time.Time, host DeliveryHost, load func(context.Context, string) (*assistantwire.RolePipeline, error)) error {
	if err := sendManualReceiptNudge(ctx, host, op, lang, now); err != nil {
		return err
	}
	if cur, err := load(ctx, id); err == nil && cur != nil {
		ScheduleReceiptNudge(ctx, host, cur)
	}
	return nil
}

// SendOnce sends a message unless it is there already. send says whether the message was held back, which is not sent.
func SendOnce(there func() (bool, error), send func() (held bool, err error)) error {
	if sent, _ := there(); sent {
		return nil
	}
	if held, err := send(); err != nil || !held {
		return err
	}
	return ErrSupervisorNotify
}

// NotifySupervisorFor validates the recipient and sends the idempotent handoff signal.
// The sender must confirm receipt before returning success.
func NotifySupervisorFor(ctx context.Context, id string, p *assistantwire.RolePipeline, key, note string, now time.Time, lang string, recipient func(context.Context, string) (supervisor, title string, reachable bool), signal func(id, key, detail string, at time.Time) error) error {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return actionNotAllowedErr(lang)
	}
	sup, title, _ := recipient(ctx, id)
	if sup == "" || sup != p.Supervisor {
		return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_no_supervisor")
	}
	sigKey, detail := SupervisorHandoffSignal(id, p.CreatedAt.UTC().Format(time.RFC3339Nano)+":"+key, note, p, title, lang)
	if err := signal(id, sigKey, detail, now); err != nil {
		return localizedErr(ErrSupervisorNotify, lang, "assistant-role_pipeline.err_supervisor_notify_failed")
	}
	return nil
}
