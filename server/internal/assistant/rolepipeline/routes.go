package rolepipeline

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const rolePipelineBodyMost = 64 << 10

// A cancel key is stored verbatim, including in the reopen ledger. Reject
// invalid Unicode rather than replacing it with another caller's key.
const cancelKeyBytes = 4096

// RouteHost is the manager side of the collaboration pipeline routes. The root package implements these narrow
// operations with its Service; the route bodies stay in this component.
type RouteHost interface {
	HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc)
	HandleTask(pattern string, fn http.HandlerFunc)
	Handle(pattern string, fn http.HandlerFunc)
	FullRole(r *http.Request) bool
	Enabled(ctx context.Context) bool
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	EnsureTodosLoaded(ctx context.Context) error
	TodoOpen(ctx context.Context, todoID string) bool
	CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error)
	BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error)
	Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole
	PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent
	CurrentMachine(todoID string) string
	Project(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary
	RecoverHost
}

type taskRouteKey struct{}

// TaskRoute selects the task's own placement. The to-do alias includes the child rollup.
func TaskRoute(ctx context.Context) bool { return ctx.Value(taskRouteKey{}) == true }

func writePipelineResponse(w http.ResponseWriter, r *http.Request, s RouteHost, out assistantwire.RolePipelineResponse, now time.Time) {
	ctx := r.Context()
	if out.Pipeline != nil {
		out.Summary = s.Project(ctx, r.PathValue("id"), out.Pipeline, now)
	}
	if out.Pipeline == nil || out.Summary == nil {
		WriteHTTPError(w, ErrTaskFactsUnavailable, s.Lang(ctx))
		return
	}
	if out.Summary.Revision != int(out.Pipeline.Revision) {
		WriteHTTPError(w, ErrConflict, s.Lang(ctx))
		return
	}
	apierr.WriteJSON(w, out)
}

// RegisterRoutes installs the collaboration pipeline HTTP routes on the manager.
func RegisterRoutes(s RouteHost, sanitizeDevice func(string) string) {
	writeError := func(w http.ResponseWriter, r *http.Request, err error) {
		WriteHTTPError(w, err, s.Lang(r.Context()))
	}
	forbidden := func(w http.ResponseWriter, r *http.Request) {
		lang := i18n.FromRequest(r).Or(i18n.From(r.Context()))
		apierr.Write(w, http.StatusForbidden, errors.New(i18n.Localize(requestrole.ErrAnswerOnly, lang)))
	}
	badRequest := func(w http.ResponseWriter, r *http.Request) {
		lang := i18n.FromRequest(r).Or(i18n.Lang(s.Lang(r.Context())))
		apierr.Write(w, http.StatusBadRequest, errors.New(i18n.T(lang, "http-status.bad_request")))
	}
	handle := func(todo, task string, handler http.HandlerFunc) {
		s.HandleTodoAndTask(todo, task, func(w http.ResponseWriter, r *http.Request) {
			ctx := i18n.With(r.Context(), i18n.FromRequest(r))
			ctx = context.WithValue(ctx, taskRouteKey{}, assistantwire.IsTaskItemRoute(r.Pattern))
			handler(w, r.WithContext(ctx))
		})
	}
	handleTask := func(task string, handler http.HandlerFunc) {
		s.HandleTask(task, func(w http.ResponseWriter, r *http.Request) {
			ctx := i18n.With(r.Context(), i18n.FromRequest(r))
			ctx = context.WithValue(ctx, taskRouteKey{}, assistantwire.IsTaskItemRoute(r.Pattern))
			handler(w, r.WithContext(ctx))
		})
	}
	handle(assistantwire.RouteTodoRolePipelineDispatch, assistantwire.RouteTaskRolePipelineDispatch, func(w http.ResponseWriter, r *http.Request) {
		device := DispatchDevice(r, sanitizeDevice)
		if device == "" {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in struct {
			Revision int64 `json:"expected_revision"`
		}
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id := r.PathValue("id")
		p, err := s.Load(ctx, id)
		if err != nil {
			writeError(w, r, err)
			return
		}
		if !s.TodoOpen(ctx, id) || !PersonalStage(p) || !p.ArchivedAt.IsZero() || p.Revision != in.Revision || p.PersonalTurn == nil || p.PersonalTurn.ID != "" {
			writeError(w, r, ErrConflict)
			return
		}
		saved, err := s.BeginPersonal(ctx, id, p, device)
		if err != nil {
			writeError(w, r, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	handle(assistantwire.RouteTodoRolePipeline, assistantwire.RouteTaskRolePipeline, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		if !s.Enabled(r.Context()) {
			writeError(w, r, ErrOff)
			return
		}
		if err := s.EnsureTodosLoaded(r.Context()); err != nil {
			writeError(w, r, err)
			return
		}
		p, err := s.Load(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		if p == nil {
			writeError(w, r, ErrNotFound)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: p}, time.Now())
	})
	handle(assistantwire.RouteTodoRolePipelineStart, assistantwire.RouteTaskRolePipelineStart, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in assistantwire.RolePipelineStartRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id := r.PathValue("id")
		if !s.TodoOpen(ctx, id) {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", actionNotAllowedErr(s.Lang(ctx)))
			return
		}
		now := time.Now()
		p, err := s.CreateDocument(ctx, id, in, now)
		if err == nil {
			if PersonalStage(p) {
				p, err = s.BeginPersonal(ctx, id, p, DispatchDevice(r, sanitizeDevice))
			} else {
				err = s.Dispatch(ctx, id, p)
			}
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: p}, now)
	})
	handleTask(assistantwire.RouteTaskRolePipelineReceipt, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in assistantwire.RolePipelineReceiptRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id := r.PathValue("id")
		now := time.Now()
		saved, decision, err := applyReceiptRequest(ctx, s, id, in, now)
		// Only a matching, already committed receipt may retry the ledger write. Keep revision conflicts intact.
		if errors.Is(err, ErrInvalid) && !parallelStageOf(saved) && matchesFinalReport(saved, in.Receipt) {
			decision = assistantwire.RolePipelineDecision{Accepted: true, WaitReview: true, State: saved.State, NextStage: saved.Current}
			err = nil
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		if decision.WaitReview {
			if err := s.MarkReview(ctx, id, saved, now); err != nil {
				writeError(w, r, fmt.Errorf("receipt recorded, but review could not be started: %w", err))
				return
			}
		}
		if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
			if err := s.Dispatch(ctx, id, saved); err != nil {
				writeError(w, r, fmt.Errorf("receipt recorded, but the next stage could not be dispatched: %w", err))
				return
			}
		}
		if cur, lerr := s.Load(ctx, id); lerr == nil && cur != nil {
			saved = cur
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: saved, Decision: &decision}, now)
	})
	handle(assistantwire.RouteTodoRolePipelineHotSwap, assistantwire.RouteTaskRolePipelineHotSwap, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in assistantwire.RolePipelineHotSwapRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id := r.PathValue("id")
		now := time.Now()
		p, err := HotSwap(ctx, s, id, in, now)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: p}, now)
	})
	handle(assistantwire.RouteTodoRolePipelineResume, assistantwire.RouteTaskRolePipelineResume, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id, now := r.PathValue("id"), time.Now()
		p, err := Resume(ctx, s, id, now)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: p}, now)
	})
	handle(assistantwire.RouteTodoRolePipelineCancel, assistantwire.RouteTaskRolePipelineCancel, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in struct {
			ExpectedRevision int64           `json:"expected_revision"`
			IdempotencyKey   json.RawMessage `json:"idempotency_key"`
		}
		if r.ContentLength != 0 {
			if err := decodeRoleBody(w, r, &in); err != nil && !errors.Is(err, io.EOF) {
				badRequest(w, r)
				return
			}
		}
		var key string
		if raw := in.IdempotencyKey; len(raw) > 0 && (raw[0] != '"' || jsonv2.Unmarshal(raw, &key) != nil ||
			len(key) > cancelKeyBytes || strings.IndexByte(key, 0) >= 0) {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		id, lang, now := r.PathValue("id"), s.Lang(ctx), time.Now()
		p, err := s.Load(ctx, id)
		if err != nil {
			writeError(w, r, err)
			return
		}
		if p == nil {
			writeError(w, r, ErrNotFound)
			return
		}
		if !p.ArchivedAt.IsZero() {
			writeError(w, r, actionNotAllowedErr(lang))
			return
		}
		saved, replayed := p, key != "" && p.State == assistantwire.RolePipelineCancelled && p.CancelKey == key
		if !replayed {
			if key != "" && p.CancelReceipts[key] {
				writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: p, Replayed: true}, now)
				return
			}
			if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
				writeError(w, r, staleRevisionErr(lang))
				return
			}
			if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
				apierr.WriteCode(w, http.StatusConflict, "pipeline_not_running", actionNotAllowedErr(lang))
				return
			}
			next := Clone(p)
			next.State = assistantwire.RolePipelineCancelled
			next.ClosedReason, next.ClosedAt = assistantwire.RolePipelineClosedTaskCancelled, now
			next.CancelKey, next.ReopenPending = key, false
			if p.Current >= 0 && p.Current < len(p.Stages) {
				retainSeats(next, p.Stages[p.Current].VerifySeats)
			}
			// Keep any in-flight start delivery claim so FinishDelivery/ReconcileDelivery can still reconcile and
			// release the worker under its original idempotency key.
			next.PersonalTurn, next.ReceiptNudge, next.HandoffPending = nil, nil, false
			endHandoff(next)
			next.UpdatedAt = now
			saved, err = s.Save(ctx, next, p.Revision, now)
			// A task may close and reopen at the same stage and generation.
			// Never rebase a destructive write onto a later revision. Only a
			// verified replay can turn a conflict into a successful response.
			if errors.Is(err, ErrConflict) && key != "" {
				cur, readErr := s.Load(ctx, id)
				if readErr == nil && cur != nil && cur.TodoID == p.TodoID && cur.CreatedAt.Equal(p.CreatedAt) && cur.ArchivedAt.IsZero() {
					if cur.CancelReceipts[key] {
						writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: cur, Replayed: true}, now)
						return
					}
					if cur.State == assistantwire.RolePipelineCancelled && cur.CancelKey == key && sameParallelRound(p, cur) {
						saved, replayed, err = cur, true, nil
					}
				}
			}
			if errors.Is(err, ErrConflict) && in.ExpectedRevision != 0 {
				err = staleRevisionErr(lang)
			}
			if err != nil {
				writeError(w, r, err)
				return
			}
		}
		var releaseErr error
		if len(saved.RetiredSeats) > 0 {
			saved, releaseErr = reconcileRetiredSeats(ctx, s, id, saved, time.Now())
		} else if replayed && saved.Current >= 0 && saved.Current < len(saved.Stages) && len(saved.Stages[saved.Current].VerifySeats) > 0 {
			// A cancellation persisted by an older manager may still have linked seats.
			releaseErr = s.ReleaseSeats(ctx, id, saved.Stages[saved.Current].VerifySeats)
		}
		if releaseErr != nil && !errors.Is(releaseErr, errSeatStartPending) {
			writeError(w, r, releaseErr)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: saved, Replayed: replayed}, time.Now())
	})
	handle(assistantwire.RouteTodoRolePipelineRecover, assistantwire.RouteTaskRolePipelineRecover, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			writeError(w, r, ErrOff)
			return
		}
		var in assistantwire.RolePipelineRecoverRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			writeError(w, r, err)
			return
		}
		now := time.Now()
		id := r.PathValue("id")
		saved, replayed, err := Recover(ctx, s, id, in, now)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writePipelineResponse(w, r, s, assistantwire.RolePipelineResponse{Pipeline: saved, Replayed: replayed}, now)
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleCatalog, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		ctx := r.Context()
		out := assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(ctx)}
		if r.URL.Query().Get("personal_agents") == "1" && DispatchDevice(r, sanitizeDevice) != "" && s.Enabled(ctx) {
			out.PersonalAgents = s.PersonalAgents(ctx)
		}
		apierr.WriteJSON(w, out)
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleConfig, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			forbidden(w, r)
			return
		}
		var in assistantwire.CollaborationRolesConfigRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			badRequest(w, r)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(r.Context())})
	})
}

func decodeRoleBody(w http.ResponseWriter, r *http.Request, v any) error {
	return reqbody.Decode(w, r, v, rolePipelineBodyMost)
}
