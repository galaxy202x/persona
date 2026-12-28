package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRecoverActionsIdempotencyAndErrors(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	t.Run("retry_stage is idempotent and stale revision refused", func(t *testing.T) {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
		in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "retry-1"}
		saved, replayed, err := Recover(ctx, h, "t1", in, now)
		if err != nil || replayed || saved.State != assistantwire.RolePipelineRunning {
			t.Fatalf("first recover: saved=%+v replayed=%v err=%v", saved, replayed, err)
		}
		if redispatch, _, _, _, _ := h.counts(); redispatch != 1 || len(h.redispatchKeys) != 1 || h.redispatchKeys[0] == "" {
			t.Fatalf("redispatch=%d keys=%v", redispatch, h.redispatchKeys)
		}
		saved, replayed, err = Recover(ctx, h, "t1", in, now)
		if err != nil || !replayed {
			t.Fatalf("replay: saved=%+v replayed=%v err=%v", saved, replayed, err)
		}
		if redispatch, _, _, _, _ := h.counts(); redispatch != 1 {
			t.Fatalf("replay repeated side effect: %d", redispatch)
		}
		if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionArchive, IdempotencyKey: "retry-1"}, now); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("same key with another action: %v", err)
		}
		if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionArchive, IdempotencyKey: "retry-2", ExpectedRevision: 999}, now); !errors.Is(err, ErrStaleRevision) {
			t.Fatalf("stale expected revision: %v", err)
		}
	})
	t.Run("retry_start notifies start retry", func(t *testing.T) {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineRunning
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: failedStartFacts(now), retryStarted: true}
		saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionRetryStart, IdempotencyKey: "start-1"}, now)
		if err != nil || saved.State != assistantwire.RolePipelineRunning {
			t.Fatalf("retry_start: saved=%+v err=%v", saved, err)
		}
		if _, _, _, _, retry := h.counts(); retry != 1 {
			t.Fatalf("retry start calls = %d", retry)
		}
	})
	t.Run("handoff_supervisor", func(t *testing.T) {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineRunning
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en",
			facts: TaskFacts{Lang: "en", SupervisorSession: "supervisor"}}
		saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "handoff-1", Note: "take over"}, now)
		if err != nil || !saved.HandedOffToSupervisor || saved.Supervisor != "supervisor" || saved.HandoffNote != "take over" {
			t.Fatalf("handoff: saved=%+v err=%v", saved, err)
		}
		if _, _, notify, _, _ := h.counts(); notify != 1 {
			t.Fatalf("notify calls = %d", notify)
		}
	})
	t.Run("skip_review completes a passed pending review", func(t *testing.T) {
		p := testPipeline(t, 2)
		p.Current, p.State = 2, assistantwire.RolePipelinePendingReview
		p.Attempts = []assistantwire.RolePipelineAttempt{{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Accepted: true,
			Verdict: assistantwire.RoleVerdictPass, Round: 1}}
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
		saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionSkipReview, IdempotencyKey: "skip-1"}, now)
		if err != nil || saved.State != assistantwire.RolePipelineCompleted {
			t.Fatalf("skip_review: saved=%+v err=%v", saved, err)
		}
		if _, _, _, skip, _ := h.counts(); skip != 1 {
			t.Fatalf("skip calls = %d", skip)
		}
	})
	t.Run("archive releases retained seats", func(t *testing.T) {
		p := parallelSeatDoc(t, now)
		h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
		saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionArchive, IdempotencyKey: "archive-1"}, now)
		if err != nil || saved.ArchivedAt.IsZero() || saved.State != assistantwire.RolePipelineCancelled || len(h.released) != 2 {
			t.Fatalf("archive: saved=%+v released=%d err=%v", saved, len(h.released), err)
		}
	})
}

func TestSuggestedActionsAreAcceptedByRecovery(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute)
	cases := []struct {
		name  string
		doc   func() *assistantwire.RolePipeline
		facts TaskFacts
	}{
		{"blocked missing supervisor", func() *assistantwire.RolePipeline {
			p := testPipeline(t, 2)
			p.HandedOffToSupervisor = true
			return p
		}, TaskFacts{Lang: "en"}},
		{"needs user with bound session", func() *assistantwire.RolePipeline {
			p := stoppedStagePipeline(t, now)
			p.State = assistantwire.RolePipelineNeedsUser
			return p
		}, TaskFacts{Lang: "en"}},
		{"pending review", func() *assistantwire.RolePipeline {
			p := testPipeline(t, 2)
			p.Current, p.State = 2, assistantwire.RolePipelinePendingReview
			p.Attempts = []assistantwire.RolePipelineAttempt{{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Accepted: true,
				Verdict: assistantwire.RoleVerdictPass, Round: 1}}
			return p
		}, TaskFacts{Lang: "en", SupervisorSession: "supervisor"}},
		{"failed start", func() *assistantwire.RolePipeline {
			p := testPipeline(t, 2)
			return p
		}, TaskFacts{Lang: "en", StartFailed: true, StartFailedAt: now}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.doc()
			sum := SummaryWithFacts(p, nil, now, tc.facts)
			if len(sum.SuggestedActions) == 0 {
				t.Fatalf("no suggested actions for %+v", sum)
			}
			for _, action := range sum.SuggestedActions {
				if err := recoveryActionAllowed(p, action, tc.facts, "en"); err != nil {
					t.Fatalf("suggested %q refused: %v", action, err)
				}
				if _, err := ApplyRecovery(Clone(p), assistantwire.RolePipelineRecoverRequest{
					Action: action, IdempotencyKey: "probe-" + string(action)}, tc.facts, now); err != nil {
					t.Fatalf("ApplyRecovery refused suggested %q: %v", action, err)
				}
			}
		})
	}
}

func TestRecoverRouteRegisteredForTodoAndTask(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute)
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	fixture := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	var redispatched int
	h := NewRouteHost()
	mux := http.NewServeMux()
	h.HandleTodoAndTaskFn = func(todo, task string, fn http.HandlerFunc) {
		mux.HandleFunc(todo, fn)
		mux.HandleFunc(task, fn)
	}
	h.HandleFn = func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }
	h.HandleTaskFn = func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }
	h.FullRoleFn = func(*http.Request) bool { return true }
	h.EnabledFn = func(context.Context) bool { return true }
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return fixture.load() }
	h.EnsureTodosLoadedFn = func(context.Context) error { return nil }
	h.SaveFn = func(_ context.Context, doc *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return fixture.save(doc, expected, at)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{Lang: "en"} }
	var refusal error
	h.RedispatchKeyedFn = func(context.Context, string, *assistantwire.RolePipeline, string, time.Time) error {
		redispatched++
		return refusal
	}
	h.ReleaseSeatsFn = func(context.Context, string, []assistantwire.RolePipelineVerifySeat) error { return nil }
	h.ProjectFn = func(_ context.Context, _ string, doc *assistantwire.RolePipeline, _ time.Time) *assistantwire.RolePipelineSummary {
		return &assistantwire.RolePipelineSummary{Revision: int(doc.Revision)}
	}
	RegisterRoutes(h, func(string) string { return "" })
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	for _, path := range []string{"/api/v1/todos/t1/pipeline/recover", "/api/v1/tasks/t1/pipeline/recover"} {
		w := post(path, `{"action":"retry_stage","idempotency_key":"route-`+path+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", path, w.Code, w.Body.String())
		}
		var out assistantwire.RolePipelineResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Pipeline == nil || out.Summary == nil || out.Replayed {
			t.Fatalf("POST %s response = %s (%v)", path, w.Body.String(), err)
		}
		w = post(path, `{"action":"retry_stage","idempotency_key":"route-`+path+`"}`)
		var replay assistantwire.RolePipelineResponse
		if err := json.Unmarshal(w.Body.Bytes(), &replay); err != nil || !replay.Replayed {
			t.Fatalf("POST %s replay = %s (%v)", path, w.Body.String(), err)
		}
	}
	if redispatched != 2 {
		t.Fatalf("redispatched = %d, want one per route", redispatched)
	}
	// Refused again for the same reason: the owner who pressed Retry reads it.
	doc, _ := fixture.load()
	refusal = refuseStart(doc, &rpc.Error{Code: "readonly_unsupported", Message: "for planning Agents"}, "en")
	w := post("/api/v1/tasks/t1/pipeline/recover", `{"action":"retry_stage","idempotency_key":"refused"}`)
	if body := w.Body.String(); w.Code != http.StatusConflict || !strings.Contains(body, `"code":"pipeline_stage_not_started"`) ||
		!strings.Contains(body, "cannot be held to read-only on this computer") || strings.Contains(body, "for planning Agents") {
		t.Fatalf("a refused retry: %d %s", w.Code, body)
	}
}

type failingPipelineStore struct{ err error }

func (failingPipelineStore) TodoRolePipeline(context.Context, string) (*db.TodoRolePipelineRow, error) {
	return nil, nil
}
func (failingPipelineStore) PutTodoRolePipeline(context.Context, string, json.RawMessage, int64, time.Time) (*db.TodoRolePipelineRow, error) {
	return nil, errors.New("write failed")
}
func (failingPipelineStore) DeleteTodoRolePipeline(context.Context, string) error { return nil }

type cacheHost struct {
	store   PipelineStore
	cached  map[string]*assistantwire.RolePipeline
	dropped bool
}

func (h *cacheHost) On(context.Context) bool                            { return true }
func (h *cacheHost) Store() PipelineStore                               { return h.store }
func (h *cacheHost) Cached(id string) *assistantwire.RolePipeline       { return h.cached[id] }
func (h *cacheHost) SetCached(id string, p *assistantwire.RolePipeline) { h.cached[id] = Clone(p) }
func (h *cacheHost) DropCached(id string)                               { h.dropped = true; delete(h.cached, id) }
func (h *cacheHost) SaveCached(context.Context, *assistantwire.RolePipeline, int64) (*assistantwire.RolePipeline, error) {
	return nil, errors.New("unused")
}
func (h *cacheHost) ScheduleTimeout(context.Context, string, *assistantwire.RolePipeline) {}
func (h *cacheHost) Changed(context.Context)                                              {}
func (h *cacheHost) Logf(string, ...any)                                                  {}

func TestSaveDropsCacheOnNonConflictWriteError(t *testing.T) {
	p := testPipeline(t, 2)
	host := &cacheHost{store: failingPipelineStore{}, cached: map[string]*assistantwire.RolePipeline{"t1": p}}
	host.cached["t1"].Revision = 4
	if _, err := Save(t.Context(), host, Clone(p), 4, time.Now()); err == nil {
		t.Fatal("expected write error")
	}
	if !host.dropped || host.Cached("t1") != nil {
		t.Fatalf("cache not dropped after generic write error: %+v", host.cached)
	}
}

type failingSavePersonalHost struct {
	fakeConnector
	doc *assistantwire.RolePipeline
}

func (h *failingSavePersonalHost) ConnectorTool(string) bool { return true }
func (h *failingSavePersonalHost) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (h *failingSavePersonalHost) On(context.Context) bool { return true }
func (h *failingSavePersonalHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return Clone(h.doc), nil
}
func (h *failingSavePersonalHost) Save(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error) {
	return nil, errors.New("definite write failure")
}
func (h *failingSavePersonalHost) Title() string { return "t1" }
func (h *failingSavePersonalHost) Message(context.Context, *assistantwire.RolePipeline) string {
	return ""
}
func (h *failingSavePersonalHost) Send(context.Context, string, json.RawMessage, string) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (h *failingSavePersonalHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}
func (h *failingSavePersonalHost) Logf(string, ...any) {}
func (h *failingSavePersonalHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return nil
}

func TestPersonalKeylessUnsubmittedKeepsSendPending(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a", Background: true}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn-1", StartedAt: now, SendPending: true}
	h := &failingSavePersonalHost{doc: p}
	saved, ok := commitPersonalTurnSendCAS(t.Context(), context.Background(), h, Clone(p), "", "")
	if ok || saved != nil {
		t.Fatalf("uncommitted keyless send returned saved=%+v ok=%v", saved, ok)
	}
	if h.doc.PersonalTurn == nil || !h.doc.PersonalTurn.SendPending || h.doc.PersonalTurn.ID != "turn-1" {
		t.Fatalf("keyless pending turn was dropped: %+v", h.doc.PersonalTurn)
	}
}
