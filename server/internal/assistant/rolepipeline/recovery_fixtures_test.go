package rolepipeline

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type selfHealHost struct {
	*testCASStore
	mu            sync.Mutex
	sessions      []proto.Session
	known         bool
	sent          []map[string]any
	failSend      bool
	facts         TaskFacts
	dispatched    int
	redispatch    int
	off           bool
	stageSessions int
}

func (h *selfHealHost) On(context.Context) bool { return !h.off }
func (h *selfHealHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *selfHealHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *selfHealHost) Call(_ context.Context, _ string, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failSend {
		return rpc.ErrNotSent
	}
	if method == proto.MethodSessionEchoStatus {
		out.(*proto.SessionEchoStatus).State = proto.EchoKnownUnseen
		return nil
	}
	if method != assistantwire.DeviceSessionSend && method != assistantwire.DeviceSessionSendOnce && method != proto.MethodSessionSendUnseen {
		return errors.New("unexpected method " + method)
	}
	h.sent = append(h.sent, params.(map[string]any))
	rv := reflect.ValueOf(out)
	if rv.Kind() == reflect.Pointer && !rv.IsNil() {
		if f := rv.Elem().FieldByName("OK"); f.IsValid() && f.CanSet() {
			f.SetBool(true)
		}
	}
	return nil
}
func (h *selfHealHost) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (h *selfHealHost) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
}
func (h *selfHealHost) Logf(string, ...any) {}
func (h *selfHealHost) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stageSessions++
	return append([]proto.Session(nil), h.sessions...), h.known
}
func (h *selfHealHost) Lang(context.Context) string { return "en" }
func (h *selfHealHost) TaskFactsFor(context.Context) TaskFacts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}
func (h *selfHealHost) Dispatch(context.Context, string, *assistantwire.RolePipeline) error {
	h.dispatched++
	return nil
}
func (h *selfHealHost) Redispatch(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.redispatch++
	return nil
}
func (h *selfHealHost) setFailSend(v bool) {
	h.mu.Lock()
	h.failSend = v
	h.mu.Unlock()
}
func (h *selfHealHost) sentKeys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sent))
	for _, m := range h.sent {
		out = append(out, m["client_msg_id"].(string))
	}
	return out
}
func (h *selfHealHost) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sent)
}

type recoveryFixture struct {
	*testCASStore
	mu             sync.Mutex
	lang           string
	facts          TaskFacts
	supervisor     string
	retryStarted   bool
	retryErr       error
	retryCalls     int
	redispatch     int
	redispatchKeys []string
	redispatchErr  error
	nudge          int
	nudgeErr       error
	notify         int
	notifyErr      error
	skip           int
	skipErr        error
	released       []assistantwire.RolePipelineVerifySeat
	sideEffect     func(action assistantwire.RolePipelineRecoveryAction) error
}

func (h *recoveryFixture) On(context.Context) bool { return true }
func (h *recoveryFixture) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *recoveryFixture) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *recoveryFixture) ReleaseSeats(_ context.Context, _ string, seats []assistantwire.RolePipelineVerifySeat) error {
	h.mu.Lock()
	h.released = append(h.released, seats...)
	h.mu.Unlock()
	return nil
}
func (h *recoveryFixture) Lang(context.Context) string { return h.lang }
func (h *recoveryFixture) TaskFacts(context.Context, string) TaskFacts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts
}
func (h *recoveryFixture) Supervisor(context.Context, string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.facts.SupervisorSession
}
func (h *recoveryFixture) sideEffectFor(action assistantwire.RolePipelineRecoveryAction) error {
	if h.sideEffect != nil {
		return h.sideEffect(action)
	}
	return nil
}
func (h *recoveryFixture) RetryStart(context.Context, string, time.Time) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retryCalls++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionRetryStart); err != nil {
		return false, err
	}
	return h.retryStarted, h.retryErr
}
func (h *recoveryFixture) Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.RedispatchWithKey(ctx, todoID, p, "", now)
}

func (h *recoveryFixture) RedispatchWithKey(_ context.Context, _ string, _ *assistantwire.RolePipeline, key string, _ time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.redispatch++
	h.redispatchKeys = append(h.redispatchKeys, key)
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionRetryStage); err != nil {
		return err
	}
	return h.redispatchErr
}
func (h *recoveryFixture) NudgeReceipt(_ context.Context, _ string, op assistantwire.RolePipelineRecoveryOp, now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nudge++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionNudgeReceipt); err != nil {
		return err
	}
	if err := h.nudgeErr; err != nil {
		return err
	}
	cur, _ := h.load()
	if err := confirmManualNudge(cur, op, now); err != nil {
		return err
	}
	_, err := h.save(cur, cur.Revision, now)
	return err
}
func (h *recoveryFixture) NotifySupervisor(context.Context, string, *assistantwire.RolePipeline, string, string, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notify++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionHandoffSupervisor); err != nil {
		return err
	}
	return h.notifyErr
}
func (h *recoveryFixture) SkipReview(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.skip++
	if err := h.sideEffectFor(assistantwire.RolePipelineRecoveryActionSkipReview); err != nil {
		return err
	}
	return h.skipErr
}
func (h *recoveryFixture) counts() (redispatch, nudge, notify, skip, retry int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.redispatch, h.nudge, h.notify, h.skip, h.retryCalls
}
func (h *recoveryFixture) setSideEffect(fn func(assistantwire.RolePipelineRecoveryAction) error) {
	h.mu.Lock()
	h.sideEffect = fn
	h.mu.Unlock()
}

func stoppedStagePipeline(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s1", At: now}}
	return p
}

func idleSession() []proto.Session {
	return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateIdle}}
}

func pendingAction(t *testing.T, p *assistantwire.RolePipeline, action assistantwire.RolePipelineRecoveryAction, facts TaskFacts, at time.Time) {
	t.Helper()
	in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: action}
	seats := p.Stages[p.Current].VerifySeats
	res, err := ApplyRecovery(p, in, facts, at)
	if err != nil || !res.Changed {
		t.Fatalf("prepare %s: %v, %+v", action, err, res)
	}
	recordPendingRecovery(p, newRecoveryOp(p, in, res, seats, at))
}

func failedStartFacts(now time.Time) TaskFacts {
	return TaskFacts{Lang: "en"}.WithTaskResult(&now, "start failed")
}
