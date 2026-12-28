package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type recordedHandoffLaunch struct {
	stage    int
	round    int
	swaps    int
	kind     string // "start" or "send"
	runtime  string
	launcher string
	model    string
	session  string
	key      string
}

type restartHandoffRig struct {
	t     testing.TB
	store *testCASStore
	roles []assistantwire.CollaborationRole

	mu              sync.Mutex
	facts           TaskFacts
	active          bool
	activeMachine   string
	activeSession   string
	activeAgent     string
	activeCwd       string
	resolveErr      error
	resolveHook     func(assistantwire.LaunchDraftInput)
	startErr        error
	sendErr         error
	crashOnDispatch bool
	nextSession     int
	launches        []recordedHandoffLaunch
	nudgeCalls      int
	personalClaims  int
	resumePlanCalls int
	startedByKey    map[proto.StartIdempotencyKey]string
	seenSendKeys    map[string]bool
	logs            []string
	// settled wakes whenever a delivery clears or the stage moves to needs_user.
	settled chan struct{}
}

func restartTestRoles() []assistantwire.CollaborationRole {
	return []assistantwire.CollaborationRole{
		FromTier("codeinsight", assistantwire.ModelTier{Launcher: "claude", Runtime: "claude", DisplayName: "Code Insight", Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindInvestigate}),
		FromTier("architect", assistantwire.ModelTier{Launcher: "claude", Runtime: "claude", DisplayName: "Architect", Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindDesign}),
		FromTier("codexdesign", assistantwire.ModelTier{Launcher: "codex", Runtime: "codex", DisplayName: "Codex Design", Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindDesign}),
		FromTier("dev", assistantwire.ModelTier{Launcher: "claude-dev", Runtime: "claude", DisplayName: "Developer", PipelineKind: assistantwire.RolePipelineStageKindImplement}),
		FromTier("codeximpl", assistantwire.ModelTier{Launcher: "codex", Runtime: "codex", DisplayName: "Codex Implementer", PipelineKind: assistantwire.RolePipelineStageKindImplement}),
		FromTier("review", assistantwire.ModelTier{Launcher: "claude", Runtime: "claude", DisplayName: "Reviewer", Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindReview}),
		FromTier("codexreview", assistantwire.ModelTier{Launcher: "codex", Runtime: "codex", DisplayName: "Codex Reviewer", Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindReview}),
	}
}

func newRestartHandoffRig(t testing.TB, p *assistantwire.RolePipeline) *restartHandoffRig {
	t.Helper()
	store := newTestCASStore(p)
	return &restartHandoffRig{
		t:             t,
		store:         store,
		roles:         restartTestRoles(),
		active:        true,
		activeMachine: "box",
		activeSession: "s0",
		activeAgent:   "claude",
		activeCwd:     "/repo",
		startedByKey:  map[proto.StartIdempotencyKey]string{},
		seenSendKeys:  map[string]bool{},
		settled:       make(chan struct{}, 32),
	}
}

func (r *restartHandoffRig) doc() *assistantwire.RolePipeline {
	p, err := r.store.load()
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *restartHandoffRig) saveDoc(p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipeline {
	saved, err := r.store.save(p, p.Revision, now)
	if err != nil {
		r.t.Fatal(err)
	}
	return saved
}

func (r *restartHandoffRig) signalSettled() {
	select {
	case r.settled <- struct{}{}:
	default:
	}
}

func (r *restartHandoffRig) waitDeliverySettled(timeout time.Duration) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		cur := r.doc()
		if cur.Delivery == nil {
			return
		}
		select {
		case <-r.settled:
		case <-deadline.C:
			r.t.Fatalf("delivery did not settle: %+v", cur.Delivery)
		}
	}
}

func (r *restartHandoffRig) swapCountForCurrent(p *assistantwire.RolePipeline) int {
	n := 0
	for _, s := range p.HotSwaps {
		if s.StageIndex == p.Current {
			n++
		}
	}
	return n
}

func (r *restartHandoffRig) launchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.launches)
}

func (r *restartHandoffRig) launchSnapshot() []recordedHandoffLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedHandoffLaunch(nil), r.launches...)
}

type restartDeliveryHost struct{ r *restartHandoffRig }

func (d restartDeliveryHost) On(context.Context) bool { return true }

func (d restartDeliveryHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return d.r.store.load()
}

func (d restartDeliveryHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	before, _ := d.r.store.load()
	saved, err := d.r.store.save(p, expected, now)
	if err == nil && before != nil && before.Delivery != nil && saved.Delivery == nil {
		d.r.signalSettled()
	}
	return saved, err
}

func (d restartDeliveryHost) Call(_ context.Context, _, method string, params, out any) error {
	d.r.mu.Lock()
	defer d.r.mu.Unlock()
	switch method {
	case assistantwire.DeviceSessionSend:
		m := params.(map[string]any)
		if d.r.sendErr != nil {
			return d.r.sendErr
		}
		key, _ := m["client_msg_id"].(string)
		sid, _ := m["session_id"].(string)
		d.r.seenSendKeys[key] = true
		p, _ := d.r.store.load()
		stage, round, swaps := 0, 0, 0
		if p != nil {
			stage, round, swaps = p.Current, p.ReworkRounds, d.r.swapCountForCurrent(p)
		}
		d.r.launches = append(d.r.launches, recordedHandoffLaunch{
			stage: stage, round: round, swaps: swaps, kind: "send", session: sid, key: key,
		})
		return json.Unmarshal([]byte(`{"ok":true}`), out)
	case assistantwire.DeviceSessionSendOnce, proto.MethodSessionSendUnseen:
		d.r.nudgeCalls++
		return json.Unmarshal([]byte(`{"ok":true}`), out)
	case proto.MethodSessionEchoStatus:
		p := params.(proto.SessionEchoParams)
		if d.r.seenSendKeys[string(p.ClientMsgID)] {
			out.(*proto.SessionEchoStatus).State = proto.EchoSeen
		} else {
			out.(*proto.SessionEchoStatus).State = proto.EchoKnownUnseen
		}
		return nil
	case proto.MethodStartStatus:
		p := params.(proto.StartStatusParams)
		if sid, ok := d.r.startedByKey[p.IdempotencyKey]; ok {
			*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}
		} else {
			*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: true}
		}
		return nil
	default:
		return fmt.Errorf("unexpected method %s", method)
	}
}

func (d restartDeliveryHost) Link(_ context.Context, ss assistantwire.RolePipelineStageSession) error {
	d.r.mu.Lock()
	defer d.r.mu.Unlock()
	d.r.active = true
	d.r.activeMachine = string(ss.MachineID)
	d.r.activeSession = string(ss.SessionID)
	d.r.activeAgent = ss.Agent
	if ss.Cwd != "" {
		d.r.activeCwd = ss.Cwd
	}
	return nil
}

func (d restartDeliveryHost) Release(_ context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) {
	d.r.mu.Lock()
	defer d.r.mu.Unlock()
	if d.r.active && d.r.activeMachine == string(machine) && d.r.activeSession == string(session) {
		d.r.active = false
		d.r.activeSession = ""
	}
}

func (d restartDeliveryHost) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}

func (d restartDeliveryHost) TaskFactsFor(context.Context) TaskFacts {
	d.r.mu.Lock()
	defer d.r.mu.Unlock()
	return d.r.facts
}

func (d restartDeliveryHost) StageSessions(_ context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
	if ss, ok := StageSessionFor(p, p.Current); ok && ss.SessionID != "" {
		return []proto.Session{{MachineID: string(ss.MachineID), SessionID: string(ss.SessionID), State: proto.StateIdle}}, true
	}
	return nil, true
}

func (d restartDeliveryHost) Lang(context.Context) string { return "en" }

func (d restartDeliveryHost) Logf(format string, args ...any) {
	d.r.mu.Lock()
	d.r.logs = append(d.r.logs, fmt.Sprintf(format, args...))
	d.r.mu.Unlock()
}

func (r *restartHandoffRig) deliveryHost() restartDeliveryHost { return restartDeliveryHost{r} }

func (r *restartHandoffRig) managerHost() ManagerHost {
	h := NewManagerHost()
	h.OnFn = func(context.Context) bool { return true }
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return r.store.load() }
	h.LoadReadOnlyFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return r.store.load() }
	h.SaveFn = func(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		return r.store.save(p, expected, now)
	}
	h.LogfFn = func(format string, args ...any) {
		r.mu.Lock()
		r.logs = append(r.logs, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	}
	h.TitleFn = func(string) string { return "Fix the bug" }
	h.NotesFn = func(string) string { return "" }
	h.LangFn = func(context.Context) string { return "en" }
	h.AgentFn = func(string) (string, string, string, string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.activeMachine, r.activeSession, r.activeAgent, r.activeCwd, r.active
	}
	h.ConfirmedFn = func(context.Context, string, assistantwire.RolePipelineStage) (any, string, string, error) {
		return nil, "", "", nil
	}
	h.NonGitFn = func(context.Context, string, any) bool { return false }
	h.ResolveLaunchFn = func(_ context.Context, _ string, d assistantwire.LaunchDraftInput, _ any) (assistantwire.ResolvedLaunchWire, any, error) {
		r.mu.Lock()
		hook := r.resolveHook
		resolveErr := r.resolveErr
		r.mu.Unlock()
		if hook != nil {
			hook(d)
		}
		if resolveErr != nil {
			return assistantwire.ResolvedLaunchWire{}, nil, resolveErr
		}
		role, ok := Find(r.roles, d.Preset)
		runtime := cmpOr(d.Runtime, role.Runtime)
		launcher := cmpOr(d.Launcher, role.Launcher)
		model := cmpOr(d.Model, role.Model)
		if !ok {
			runtime = cmpOr(runtime, "claude")
			launcher = cmpOr(launcher, runtime)
		}
		capStr := "workspace"
		if d.ReadonlyWork {
			capStr = "readonly"
		}
		return assistantwire.ResolvedLaunchWire{
			Machine:        wireids.MachineID(d.Machine),
			Workdir:        d.Workdir,
			Runtime:        runtime,
			LegacyLauncher: launcher,
			Model:          model,
			Capability:     capStr,
		}, nil, nil
	}
	h.ResolvedLaunchForFn = func(string, string) (assistantwire.ResolvedLaunchWire, bool) {
		return assistantwire.ResolvedLaunchWire{}, false
	}
	h.ObservedModeFn = func(string, string) string { return "" }
	h.CheckWorkerModeFn = func(string, string, string, string) error { return nil }
	h.ApplyReceiptFn = func(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
		return ApplyReceipt(r.store.load, r.store.save, in, expected, now)
	}
	h.NewWorktreeFn = func(_ context.Context, _ string, stageIndex int, _, cwd string, _ WorkspacePermit) (string, error) {
		return fmt.Sprintf("%s-wt-%d", cwd, stageIndex), nil
	}
	h.StartWorkerFn = func(_ context.Context, _ string, resolved assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, key proto.StartIdempotencyKey) (proto.Session, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.startErr != nil {
			return proto.Session{}, r.startErr
		}
		if existing, ok := r.startedByKey[key]; ok {
			return proto.Session{MachineID: string(resolved.Machine), SessionID: existing, Agent: resolved.Runtime}, nil
		}
		r.nextSession++
		sid := fmt.Sprintf("w%d", r.nextSession)
		r.startedByKey[key] = sid
		p, _ := r.store.load()
		stage, round, swaps := 0, 0, 0
		if p != nil {
			stage, round, swaps = p.Current, p.ReworkRounds, r.swapCountForCurrent(p)
		}
		r.launches = append(r.launches, recordedHandoffLaunch{
			stage: stage, round: round, swaps: swaps, kind: "start",
			runtime: resolved.Runtime, launcher: resolved.LegacyLauncher, model: resolved.Model,
			session: sid, key: string(key),
		})
		return proto.Session{MachineID: string(resolved.Machine), SessionID: sid, Agent: resolved.Runtime}, nil
	}
	h.DeliveryFn = func(string) DeliveryHost { return r.deliveryHost() }
	h.DispatchFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
		return DispatchStage(ctx, h, id, p)
	}
	h.UnknownFn = func(error) bool { return false }
	h.CollaborationRolesFn = func(context.Context) []assistantwire.CollaborationRole { return r.roles }
	h.MaxReworkRoundsFn = func(context.Context) int { return 3 }
	h.BeginPersonalFn = func(ctx context.Context, _ string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
		r.mu.Lock()
		r.personalClaims++
		r.mu.Unlock()
		return ClaimTurn(ctx, restartPersonalHost{r}, p, "", assistantwire.RoleTurnID(fmt.Sprintf("turn-%d", r.personalClaims)), time.Now())
	}
	h.ResumePlanFn = func(context.Context, string, *assistantwire.RolePipeline) {
		r.mu.Lock()
		r.resumePlanCalls++
		r.mu.Unlock()
	}
	return h
}

type restartPersonalHost struct{ r *restartHandoffRig }

func (p restartPersonalHost) ConnectorTool(string) bool { return false }
func (p restartPersonalHost) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (p restartPersonalHost) On(context.Context) bool { return true }
func (p restartPersonalHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return p.r.store.load()
}
func (p restartPersonalHost) Save(_ context.Context, doc *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return p.r.store.save(doc, expected, now)
}
func (p restartPersonalHost) Title() string { return "Fix the bug" }
func (p restartPersonalHost) Message(context.Context, *assistantwire.RolePipeline) string {
	return "run"
}
func (p restartPersonalHost) Send(context.Context, string, json.RawMessage, string) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (p restartPersonalHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}
func (p restartPersonalHost) Logf(string, ...any) {}
func (p restartPersonalHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return nil
}
func (p restartPersonalHost) TaskFactsFor(context.Context) TaskFacts {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	return p.r.facts
}

func (r *restartHandoffRig) routeHost() RouteHost {
	h := NewRouteHost()
	h.EnabledFn = func(context.Context) bool { return true }
	h.LoadFn = func(context.Context, string) (*assistantwire.RolePipeline, error) { return r.store.load() }
	h.SaveFn = func(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		return r.store.save(p, expected, now)
	}
	h.LangFn = func(context.Context) string { return "en" }
	h.CollaborationRolesFn = func(context.Context) []assistantwire.CollaborationRole { return r.roles }
	h.TaskFactsFn = func(context.Context, string) TaskFacts {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.facts
	}
	h.DispatchFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
		r.mu.Lock()
		crash := r.crashOnDispatch
		r.mu.Unlock()
		if crash {
			return context.Canceled
		}
		return DispatchStage(ctx, r.managerHost(), id, p)
	}
	h.RedispatchKeyedFn = func(ctx context.Context, id string, p *assistantwire.RolePipeline, key string, now time.Time) error {
		return RedispatchStageWithKey(ctx, r.managerHost(), id, p, key, now)
	}
	h.SupervisorFn = func(context.Context, string) (string, string, bool) { return "", "Fix the bug", false }
	h.ReleaseSeatsFn = func(context.Context, string, []assistantwire.RolePipelineVerifySeat) error { return nil }
	return h
}

func (r *restartHandoffRig) sweep(ctx context.Context, now time.Time) {
	doc := r.doc()
	pending := Outstanding(map[string]*assistantwire.RolePipeline{string(doc.TodoID): doc})
	mgr := r.managerHost()
	rh := r.routeHost()
	PollPending(ctx, pending, now,
		func(string) (TaskFacts, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.facts, true
		},
		func(ctx context.Context, _ string, p *assistantwire.RolePipeline, at time.Time) error {
			return ReconcileDelivery(ctx, r.deliveryHost(), p, at, mgr)
		},
		func(ctx context.Context, id string, at time.Time) error {
			return ReconcileRecovery(ctx, rh, id, at)
		},
		func(format string, args ...any) {
			r.mu.Lock()
			r.logs = append(r.logs, fmt.Sprintf(format, args...))
			r.mu.Unlock()
		})
	r.waitDeliverySettled(5 * time.Second)
}

func TestOutstandingIncludesInterruptedStageAdvance(t *testing.T) {
	now := time.Now().UTC()

	t.Run("stage 0 accepted via Decide leaves stage 1 outstanding before delivery claim", func(t *testing.T) {
		p := testPipeline(t, 2)
		BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Cwd: "/repo", ReadOnly: true}, now)
		dec, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"}, now.Add(time.Second))
		if err != nil || !dec.Accepted || p.Current != 1 || p.State != assistantwire.RolePipelineRunning || p.Delivery != nil {
			t.Fatalf("stage 0 advance = %+v, err=%v, doc=%+v", dec, err, p)
		}
		out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p})
		if out["t1"] == nil {
			t.Fatalf("Outstanding omitted freshly advanced stage 1 pipeline: %+v", p)
		}
		if NeedsReceiptWatch(p) {
			t.Fatalf("NeedsReceiptWatch should be false while stage 1 owes its handoff")
		}
	})

	t.Run("legacy persisted doc at stage 1 running without delivery or stage 1 session is outstanding", func(t *testing.T) {
		p := testPipeline(t, 2)
		p.State, p.Current, p.Delivery = assistantwire.RolePipelineRunning, 1, nil
		out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p})
		if out["t1"] == nil {
			t.Fatalf("Outstanding omitted legacy stage 1 running pipeline without stage session: %+v", p)
		}
	})

	t.Run("brand-new stage 0 and terminal or paused states do not falsely report owed handoff", func(t *testing.T) {
		fresh := testPipeline(t, 2)
		if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": fresh}); out["t1"] != nil {
			t.Fatalf("brand-new stage 0 should not be outstanding before start: %+v", out)
		}
		for name, mutate := range map[string]func(*assistantwire.RolePipeline){
			"completed": func(p *assistantwire.RolePipeline) {
				p.Current, p.State = 2, assistantwire.RolePipelineCompleted
			},
			"pending_review": func(p *assistantwire.RolePipeline) {
				p.Current, p.State = 2, assistantwire.RolePipelinePendingReview
			},
			"cancelled": func(p *assistantwire.RolePipeline) {
				p.Current, p.State = 1, assistantwire.RolePipelineCancelled
			},
			"needs_user": func(p *assistantwire.RolePipeline) {
				p.Current, p.State = 1, assistantwire.RolePipelineNeedsUser
			},
			"ready": func(p *assistantwire.RolePipeline) {
				p.Current, p.State = 1, assistantwire.RolePipelineReady
			},
			"archived": func(p *assistantwire.RolePipeline) {
				p.Current, p.State, p.ArchivedAt = 1, assistantwire.RolePipelineRunning, now
			},
			"handed_off": func(p *assistantwire.RolePipeline) {
				p.Current, p.State, p.HandedOffToSupervisor, p.Supervisor, p.HandoffNotifiedAt = 1, assistantwire.RolePipelineRunning, true, "sup", now
			},
			"future_swap_at_stage_0": func(p *assistantwire.RolePipeline) {
				p.HotSwaps = []assistantwire.RolePipelineHotSwap{{StageIndex: 1, FromRole: "@dev", ToRole: "@codeximpl", At: now}}
			},
		} {
			t.Run(name, func(t *testing.T) {
				p := testPipeline(t, 2)
				mutate(p)
				if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p}); out["t1"] != nil {
					t.Fatalf("%s pipeline unexpectedly outstanding: %+v", name, out["t1"])
				}
			})
		}
	})
}

func TestInterruptedStageAdvanceRecoversOnceAfterRestart(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)

	t.Run("fresh worker launch recovers once and never double-launches", func(t *testing.T) {
		p := testPipeline(t, 2)
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true,
		}, now)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md",
		}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		// Simulate restart directly from the saved JSON document before Delivery was claimed.
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var restarted assistantwire.RolePipeline
		if err := json.Unmarshal(raw, &restarted); err != nil {
			t.Fatal(err)
		}
		rig := newRestartHandoffRig(t, &restarted)
		rig.sweep(t.Context(), now.Add(2*time.Second))
		got := rig.doc()
		if rig.launchCount() != 1 || got.Delivery != nil || got.State != assistantwire.RolePipelineRunning {
			t.Fatalf("first sweep after restart: launches=%d doc=%+v", rig.launchCount(), got)
		}
		ss, ok := StageSessionFor(got, 1)
		if !ok || ss.SessionID == "" || !StageBoundToAgent(got, ss.MachineID, ss.SessionID) {
			t.Fatalf("stage 1 not bound after recovery: ss=%+v ok=%v doc=%+v", ss, ok, got)
		}
		if !NeedsReceiptWatch(got) {
			t.Fatalf("bound stage 1 should transition to NeedsReceiptWatch")
		}
		// Repeated sweeps must never start a second worker for stage 1.
		for i := 0; i < 3; i++ {
			rig.sweep(t.Context(), now.Add(time.Duration(i+3)*time.Second))
		}
		if rig.launchCount() != 1 {
			t.Fatalf("repeated sweeps double-launched stage 1: %+v", rig.launchSnapshot())
		}
	})

	t.Run("compatible session reuses existing agent once", func(t *testing.T) {
		maxR := 2
		p, err := Normalize("t1", "Design it", assistantwire.RolePipelineStartRequest{
			MaxReworkRounds: &maxR,
			Stages: []assistantwire.RolePipelineStage{
				{Role: "@codeinsight", Prompt: "investigate"},
				{Role: "@architect", Prompt: "design"},
			},
		}, maxR, now, restartTestRoles())
		if err != nil {
			t.Fatal(err)
		}
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true,
		}, now)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md",
		}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rig := newRestartHandoffRig(t, p)
		rig.sweep(t.Context(), now.Add(2*time.Second))
		got := rig.doc()
		launches := rig.launchSnapshot()
		if len(launches) != 1 || launches[0].kind != "send" || launches[0].session != "s0" {
			t.Fatalf("compatible stage advance launches = %+v", launches)
		}
		if !StageBoundToAgent(got, "box", "s0") {
			t.Fatalf("stage 1 not bound to compatible session s0: %+v", got)
		}
		rig.sweep(t.Context(), now.Add(3*time.Second))
		if rig.launchCount() != 1 {
			t.Fatalf("second sweep re-sent compatible stage: %+v", rig.launchSnapshot())
		}
	})

	t.Run("launch resolution refusal after restart moves stage cleanly to needs_user", func(t *testing.T) {
		p := testPipeline(t, 2)
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true,
		}, now)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{
			StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md",
		}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rig := newRestartHandoffRig(t, p)
		rig.resolveErr = &assistantwire.NoReadonlyAgentError{Refusal: errors.New("no launcher available")}
		rig.sweep(t.Context(), now.Add(2*time.Second))
		got := rig.doc()
		if got.State != assistantwire.RolePipelineNeedsUser || rig.launchCount() != 0 {
			t.Fatalf("refused recovery stayed stuck: state=%s launches=%d doc=%+v", got.State, rig.launchCount(), got)
		}
		if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": got}); out["t1"] != nil && !mayHandOver(got) {
			t.Fatalf("blocked stage without hand-over remained outstanding: %+v", got)
		}
	})
}

func TestInterruptedReworkHandoffRecoversWithoutNudgingPriorSession(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	p := testPipeline(t, 2)
	head := strings.Repeat("a", 40)
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true}, now)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 1, MachineID: "box", SessionID: "s1", Agent: "claude", Launcher: "claude-dev", Cwd: "/repo-wt-1", Worktree: true}, now.Add(2*time.Second))
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head}, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "s2", Agent: "claude", Launcher: "claude", Cwd: "/repo-wt-1", ReadOnly: true}, now.Add(4*time.Second))
	// Review requests changes, rewinding to stage 1 (which still has its old round-1 session s1).
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{
		StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"fix race"},
	}, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Crash right after Decide saved rework before Delivery was claimed!
	if NeedsReceiptWatch(p) {
		t.Fatalf("NeedsReceiptWatch must be false before rework handoff is delivered (would nudge old round-1 session)")
	}
	if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p}); out["t1"] == nil {
		t.Fatalf("Outstanding omitted interrupted rework handoff")
	}
	rig := newRestartHandoffRig(t, p)
	rig.activeSession, rig.activeAgent, rig.activeCwd = "s2", "claude", "/repo-wt-1"
	rig.sweep(t.Context(), now.Add(6*time.Second))
	got := rig.doc()
	if rig.nudgeCalls != 0 {
		t.Fatalf("sweep nudged stale session instead of dispatching rework: nudges=%d", rig.nudgeCalls)
	}
	if rig.launchCount() != 1 || got.State != assistantwire.RolePipelineStateRework || got.Current != 1 {
		t.Fatalf("rework recovery: launches=%d state=%s current=%d", rig.launchCount(), got.State, got.Current)
	}
	ss, ok := StageSessionFor(got, 1)
	if !ok || ss.SessionID == "s1" || !StageBoundToAgent(got, ss.MachineID, ss.SessionID) {
		t.Fatalf("rework stage 1 not bound to fresh round-2 worker: %+v", ss)
	}
	rig.sweep(t.Context(), now.Add(7*time.Second))
	if rig.launchCount() != 1 {
		t.Fatalf("second sweep double-launched rework: %+v", rig.launchSnapshot())
	}
}

func TestInterruptedHotSwapRecoversOnceAfterRestart(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)

	for _, startBlocked := range []bool{false, true} {
		name := "from running stage"
		if startBlocked {
			name = "from needs_user stage"
		}
		t.Run(name, func(t *testing.T) {
			p := testPipeline(t, 2)
			BindStageSession(p, assistantwire.RolePipelineStageSession{
				StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true,
			}, now)
			if startBlocked {
				if _, err := Decide(p, assistantwire.RolePipelineReceipt{
					StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "could not proceed",
				}, now.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			rig := newRestartHandoffRig(t, p)
			rig.crashOnDispatch = true
			// HotSwap persists the role swap and then the manager stops before claiming Delivery.
			if _, err := HotSwap(t.Context(), rig.routeHost(), "t1", assistantwire.RolePipelineHotSwapRequest{
				Role: "@codexdesign", Reason: "try codex", IdempotencyKey: "swap-1",
			}, now.Add(2*time.Second)); !errors.Is(err, context.Canceled) {
				t.Fatalf("expected simulated crash during hot-swap dispatch, got %v", err)
			}
			crashed := rig.doc()
			if crashed.Delivery != nil || crashed.State != assistantwire.RolePipelineRunning || crashed.Stages[0].Role != "@codexdesign" {
				t.Fatalf("crashed hot-swap state = %+v", crashed)
			}
			if NeedsReceiptWatch(crashed) {
				t.Fatalf("NeedsReceiptWatch must be false before swapped role handoff is delivered")
			}
			if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": crashed}); out["t1"] == nil {
				t.Fatalf("Outstanding omitted interrupted hot-swap: %+v", crashed)
			}
			// Manager restarts and runs periodic sweep.
			rig.crashOnDispatch = false
			rig.sweep(t.Context(), now.Add(3*time.Second))
			got := rig.doc()
			launches := rig.launchSnapshot()
			if rig.nudgeCalls != 0 {
				t.Fatalf("sweep nudged old role session: nudges=%d", rig.nudgeCalls)
			}
			if len(launches) != 1 || launches[0].runtime != "codex" || launches[0].launcher != "codex" {
				t.Fatalf("hot-swap recovery launches = %+v", launches)
			}
			if len(got.HotSwaps) != 1 || !got.HotSwaps[0].HandoffSent {
				t.Fatalf("hot-swap not marked sent: %+v", got.HotSwaps)
			}
			ss, ok := StageSessionFor(got, 0)
			if !ok || ss.SessionID == "s0" || !StageBoundToAgent(got, ss.MachineID, ss.SessionID) {
				t.Fatalf("swapped stage 0 not bound to new codex session: %+v", ss)
			}
			// Replaying the same HotSwap key and running more sweeps must never double-launch.
			if _, err := HotSwap(t.Context(), rig.routeHost(), "t1", assistantwire.RolePipelineHotSwapRequest{
				Role: "@codexdesign", Reason: "try codex", IdempotencyKey: "swap-1",
			}, now.Add(4*time.Second)); err != nil {
				t.Fatalf("idempotent hot-swap replay failed: %v", err)
			}
			rig.sweep(t.Context(), now.Add(5*time.Second))
			if rig.launchCount() != 1 {
				t.Fatalf("replayed swap or sweep double-launched: %+v", rig.launchSnapshot())
			}
		})
	}
}

func TestInterruptedPersonalStageAdvanceRecoversOnceAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	maxR := 1
	p, err := Normalize("t1", "Personal check", assistantwire.RolePipelineStartRequest{
		MaxReworkRounds: &maxR,
		Stages: []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Prompt: "investigate"},
			{Role: "@review", Prompt: "ask personal reviewer", PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "acct-1", Name: "Reviewer"}},
		},
	}, maxR, now, restartTestRoles())
	if err != nil {
		t.Fatal(err)
	}
	BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Cwd: "/repo", ReadOnly: true}, now)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if p.Current != 1 || p.PersonalTurn != nil {
		t.Fatalf("expected personal stage 1 without turn yet: %+v", p)
	}
	if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": p}); out["t1"] == nil {
		t.Fatalf("Outstanding omitted interrupted personal stage advance")
	}
	rig := newRestartHandoffRig(t, p)
	rig.sweep(t.Context(), now.Add(2*time.Second))
	got := rig.doc()
	if rig.personalClaims != 1 || got.PersonalTurn == nil {
		t.Fatalf("personal stage recovery: claims=%d turn=%+v", rig.personalClaims, got.PersonalTurn)
	}
	if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": got}); out["t1"] != nil {
		t.Fatalf("claimed confirm-mode personal stage should no longer be outstanding: %+v", got)
	}
	rig.sweep(t.Context(), now.Add(3*time.Second))
	if rig.personalClaims != 1 {
		t.Fatalf("second sweep re-claimed personal stage: %d", rig.personalClaims)
	}
}

func TestInterruptedHandoffRespectsTaskGatesAndConcurrentDispatch(t *testing.T) {
	now := time.Now().UTC()

	t.Run("task gates hold recovery without mutating document until clear", func(t *testing.T) {
		p := testPipeline(t, 2)
		BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true}, now)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rig := newRestartHandoffRig(t, p)
		for _, gate := range []TaskFacts{
			{Waiting: true},
			{DecisionOpen: true},
			{OwnerHeld: true},
			{ReadFailed: true},
			{Closed: true},
		} {
			rig.facts = gate
			before := rig.doc()
			rig.sweep(t.Context(), now.Add(2*time.Second))
			// Also check direct ReconcileDelivery under the gate (must not block stage on ReadFailed).
			if err := ReconcileDelivery(t.Context(), rig.deliveryHost(), before, now.Add(2*time.Second), rig.managerHost()); err != nil {
				t.Fatalf("direct reconcile under gate %+v returned error: %v", gate, err)
			}
			after := rig.doc()
			if rig.launchCount() != 0 || after.Revision != before.Revision || after.State != assistantwire.RolePipelineRunning {
				t.Fatalf("gate %+v mutated or launched: launches=%d beforeRev=%d afterRev=%d state=%s", gate, rig.launchCount(), before.Revision, after.Revision, after.State)
			}
		}
		rig.facts = TaskFacts{}
		rig.sweep(t.Context(), now.Add(3*time.Second))
		if rig.launchCount() != 1 {
			t.Fatalf("recovery did not proceed once gates cleared: launches=%d", rig.launchCount())
		}
	})

	t.Run("concurrent live dispatch and periodic sweep start the stage exactly once", func(t *testing.T) {
		p := testPipeline(t, 2)
		BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "box", SessionID: "s0", Agent: "claude", Launcher: "claude", Cwd: "/repo", ReadOnly: true}, now)
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rig := newRestartHandoffRig(t, p)
		bothEntered := make(chan struct{})
		release := make(chan struct{})
		var mu sync.Mutex
		entered := 0
		rig.resolveHook = func(assistantwire.LaunchDraftInput) {
			mu.Lock()
			entered++
			if entered == 2 {
				close(bothEntered)
			}
			mu.Unlock()
			select {
			case <-bothEntered:
			case <-release:
			}
		}
		snap := rig.doc()
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs[0] = DispatchStage(t.Context(), rig.managerHost(), "t1", Clone(snap))
		}()
		go func() {
			defer wg.Done()
			errs[1] = ReconcileDelivery(t.Context(), rig.deliveryHost(), Clone(snap), now.Add(2*time.Second), rig.managerHost())
		}()
		select {
		case <-bothEntered:
			close(release)
		case <-time.After(2 * time.Second):
			close(release)
			wg.Wait()
			t.Fatalf("expected both live dispatch and sweep to enter ResolveLaunch concurrently (entered=%d)", entered)
		}
		wg.Wait()
		rig.waitDeliverySettled(5 * time.Second)
		if rig.launchCount() != 1 {
			t.Fatalf("concurrent dispatch + sweep double-launched: launches=%+v errs=%v", rig.launchSnapshot(), errs)
		}
		if errs[1] != nil {
			t.Fatalf("sweep returned unexpected error on concurrent race: %v", errs[1])
		}
	})
}

func TestRapidInterruptedHandoffRecoveryInvariants(t *testing.T) {
	roles := restartTestRoles()
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC()
		tick := func() time.Time {
			t := time.Now().UTC()
			if !t.After(now) {
				t = now.Add(time.Microsecond)
			}
			now = t
			return now
		}

		// Build a 2-to-4 stage pipeline with an implement stage before any review stage.
		stageCount := rapid.IntRange(2, 4).Draw(rt, "stage_count")
		stages := make([]assistantwire.RolePipelineStage, stageCount)
		stages[0] = assistantwire.RolePipelineStage{
			Role:   assistantwire.CollaborationRoleSlug(rapid.SampledFrom([]string{"@codeinsight", "@architect", "@dev"}).Draw(rt, "s0_role")),
			Prompt: "stage 0",
		}
		for i := 1; i < stageCount-1; i++ {
			stages[i] = assistantwire.RolePipelineStage{
				Role:   assistantwire.CollaborationRoleSlug(rapid.SampledFrom([]string{"@dev", "@codeximpl", "@architect", "@codexdesign"}).Draw(rt, fmt.Sprintf("s%d_role", i))),
				Prompt: fmt.Sprintf("stage %d", i),
			}
		}
		stages[stageCount-1] = assistantwire.RolePipelineStage{
			Role:   assistantwire.CollaborationRoleSlug(rapid.SampledFrom([]string{"@review", "@codexreview", "@dev"}).Draw(rt, "last_role")),
			Prompt: "final stage",
		}
		maxRework := rapid.IntRange(1, 3).Draw(rt, "max_rework")
		p, err := Normalize("t1", "Rapid handoff", assistantwire.RolePipelineStartRequest{
			Stages: stages, MaxReworkRounds: &maxRework,
		}, maxRework, now, roles)
		if err != nil {
			rt.Fatalf("Normalize: %v", err)
		}
		// Bind initial stage 0 agent (stage 0 starts via initial task launch).
		BindStageSession(p, assistantwire.RolePipelineStageSession{
			StageIndex: 0, MachineID: "box", SessionID: "s0",
			Agent: p.Stages[0].Runtime, Launcher: p.Stages[0].Launcher,
			Cwd: "/repo", ReadOnly: p.Stages[0].ReadOnly, Worktree: p.Stages[0].Worktree,
		}, now)

		rig := newRestartHandoffRig(t, p)
		rig.activeAgent = p.Stages[0].Runtime
		// owedEpoch tracks whether the current (stage, round, swaps) epoch owes a handoff.
		type epoch struct {
			stage int
			round int
			swaps int
		}
		currentEpoch := func(doc *assistantwire.RolePipeline) epoch {
			return epoch{stage: doc.Current, round: doc.ReworkRounds, swaps: rig.swapCountForCurrent(doc)}
		}
		epochLaunches := map[epoch]int{}
		seenLaunches := 0
		recordNewLaunches := func() {
			all := rig.launchSnapshot()
			for _, l := range all[seenLaunches:] {
				ep := epoch{stage: l.stage, round: l.round, swaps: l.swaps}
				epochLaunches[ep]++
				if epochLaunches[ep] > 1 {
					rt.Fatalf("double launch in epoch %+v: launches=%+v", ep, all)
				}
			}
			seenLaunches = len(all)
		}

		owed := false
		headSeq := 0
		checkStateInvariants := func() {
			doc := rig.doc()
			recordNewLaunches()
			if owed {
				if doc.State != assistantwire.RolePipelineRunning && doc.State != assistantwire.RolePipelineStateRework {
					rt.Fatalf("owed handoff in non-active state %s", doc.State)
				}
				if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": doc}); out["t1"] == nil {
					rt.Fatalf("Outstanding omitted owed handoff: doc=%+v", doc)
				}
				if NeedsReceiptWatch(doc) {
					rt.Fatalf("NeedsReceiptWatch true while handoff is still owed: doc=%+v", doc)
				}
			}
		}

		steps := rapid.IntRange(4, 18).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			action := rapid.SampledFrom([]string{
				"advance_crash", "advance_crash", "rework_crash",
				"hotswap_crash", "hotswap_future", "block_then_swap_crash",
				"toggle_facts", "sweep", "sweep", "stale_sweep", "legacy_strip",
			}).Draw(rt, fmt.Sprintf("action_%d", step))

			doc := rig.doc()
			switch action {
			case "advance_crash":
				if owed || !delivering(doc) || doc.Delivery != nil {
					continue
				}
				st := doc.Stages[doc.Current]
				in := assistantwire.RolePipelineReceipt{
					StageIndex: doc.Current, Kind: assistantwire.RoleReceiptDone, Summary: "done",
				}
				if st.Contract.Artifact {
					in.ArtifactRef = fmt.Sprintf("artifact-%d.md", step)
				}
				if st.Contract.Commit {
					if st.Contract.Verdict {
						want := LastProducedHead(doc)
						if want == "" {
							headSeq++
							want = strings.Repeat(fmt.Sprintf("%x", headSeq%16), 40)
						}
						in.Head = want
					} else {
						headSeq++
						in.Head = strings.Repeat(fmt.Sprintf("%x", headSeq%16), 40)
					}
				}
				if st.Contract.Verdict {
					in.Verdict = assistantwire.RoleVerdictPass
				}
				dec, err := Decide(doc, in, tick())
				if err != nil {
					continue
				}
				rig.saveDoc(doc, now)
				if dec.Accepted && !dec.WaitReview && dec.State == assistantwire.RolePipelineRunning {
					owed = true
				} else {
					owed = false
				}

			case "rework_crash":
				if owed || !delivering(doc) || doc.Delivery != nil {
					continue
				}
				st := doc.Stages[doc.Current]
				if !st.Contract.Verdict || doc.ReworkRounds >= doc.MaxReworkRounds || doc.Current == 0 {
					continue
				}
				want := LastProducedHead(doc)
				if want == "" {
					headSeq++
					want = strings.Repeat(fmt.Sprintf("%x", headSeq%16), 40)
				}
				in := assistantwire.RolePipelineReceipt{
					StageIndex: doc.Current, Kind: assistantwire.RoleReceiptDone,
					Head: want, Verdict: assistantwire.RoleVerdictChanges,
					Summary: "needs changes", Findings: []string{"fix issue"},
				}
				dec, err := Decide(doc, in, tick())
				if err != nil {
					continue
				}
				rig.saveDoc(doc, now)
				if dec.Rework {
					owed = true
				}

			case "hotswap_crash":
				if !delivering(doc) || doc.Delivery != nil || factsBlockAuto(rig.facts) {
					continue
				}
				st := doc.Stages[doc.Current]
				var candidates []string
				if st.ReadOnly {
					candidates = []string{"@codeinsight", "@architect", "@codexdesign", "@review", "@codexreview"}
				} else {
					candidates = []string{"@dev", "@codeximpl"}
				}
				targetRole := assistantwire.CollaborationRoleSlug(rapid.SampledFrom(candidates).Draw(rt, fmt.Sprintf("swap_role_%d", step)))
				if targetRole == st.Role {
					continue
				}
				rig.crashOnDispatch = true
				_, err := HotSwap(context.Background(), rig.routeHost(), "t1", assistantwire.RolePipelineHotSwapRequest{
					StageIndex: doc.Current, Role: targetRole, Reason: "switch role",
					IdempotencyKey: fmt.Sprintf("swap-%d", step),
				}, tick())
				rig.crashOnDispatch = false
				if errors.Is(err, context.Canceled) {
					owed = true
				}

			case "hotswap_future":
				if !delivering(doc) || doc.Delivery != nil || doc.Current+1 >= len(doc.Stages) || factsBlockAuto(rig.facts) {
					continue
				}
				nextIdx := doc.Current + 1
				st := doc.Stages[nextIdx]
				var candidates []string
				if st.ReadOnly {
					candidates = []string{"@codeinsight", "@architect", "@codexdesign", "@review", "@codexreview"}
				} else {
					candidates = []string{"@dev", "@codeximpl"}
				}
				targetRole := assistantwire.CollaborationRoleSlug(rapid.SampledFrom(candidates).Draw(rt, fmt.Sprintf("future_role_%d", step)))
				if targetRole == st.Role {
					continue
				}
				beforeLaunches := rig.launchCount()
				if _, err := HotSwap(context.Background(), rig.routeHost(), "t1", assistantwire.RolePipelineHotSwapRequest{
					StageIndex: nextIdx, Role: targetRole, Reason: "future switch",
					IdempotencyKey: fmt.Sprintf("fswap-%d", step),
				}, tick()); err != nil {
					rt.Fatalf("future stage swap failed: %v", err)
				}
				if rig.launchCount() != beforeLaunches {
					rt.Fatalf("future stage swap unexpectedly launched worker")
				}

			case "block_then_swap_crash":
				if owed || !delivering(doc) || doc.Delivery != nil || factsBlockAuto(rig.facts) {
					continue
				}
				if _, err := Decide(doc, assistantwire.RolePipelineReceipt{
					StageIndex: doc.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "blocked",
				}, tick()); err != nil {
					continue
				}
				rig.saveDoc(doc, now)
				st := doc.Stages[doc.Current]
				var candidates []string
				if st.ReadOnly {
					candidates = []string{"@codeinsight", "@architect", "@codexdesign", "@review", "@codexreview"}
				} else {
					candidates = []string{"@dev", "@codeximpl"}
				}
				targetRole := assistantwire.CollaborationRoleSlug(rapid.SampledFrom(candidates).Draw(rt, fmt.Sprintf("bswap_role_%d", step)))
				if targetRole == st.Role {
					continue
				}
				rig.crashOnDispatch = true
				_, err := HotSwap(context.Background(), rig.routeHost(), "t1", assistantwire.RolePipelineHotSwapRequest{
					StageIndex: doc.Current, Role: targetRole, Reason: "unblock via swap",
					IdempotencyKey: fmt.Sprintf("bswap-%d", step),
				}, tick())
				rig.crashOnDispatch = false
				if errors.Is(err, context.Canceled) {
					owed = true
				}

			case "toggle_facts":
				if rapid.Bool().Draw(rt, fmt.Sprintf("clear_facts_%d", step)) {
					rig.facts = TaskFacts{}
				} else {
					rig.facts = TaskFacts{
						Waiting:      rapid.Bool().Draw(rt, fmt.Sprintf("wait_%d", step)),
						DecisionOpen: rapid.Bool().Draw(rt, fmt.Sprintf("dec_%d", step)),
						OwnerHeld:    rapid.Bool().Draw(rt, fmt.Sprintf("held_%d", step)),
						ReadFailed:   rapid.Bool().Draw(rt, fmt.Sprintf("read_%d", step)),
					}
				}

			case "legacy_strip":
				if !owed || doc.Delivery != nil {
					continue
				}
				// Strip the explicit pending flag from a pre-restart doc to verify legacy recovery compatibility.
				if raw, err := json.Marshal(doc); err == nil {
					var m map[string]any
					if json.Unmarshal(raw, &m) == nil {
						delete(m, "handoff_pending")
						if cleaned, err := json.Marshal(m); err == nil {
							var legacy assistantwire.RolePipeline
							if json.Unmarshal(cleaned, &legacy) == nil {
								legacy.Revision = doc.Revision
								rig.saveDoc(&legacy, tick())
							}
						}
					}
				}

			case "sweep":
				before := rig.launchCount()
				epBefore := currentEpoch(doc)
				blocked := factsBlockAuto(rig.facts)
				rig.sweep(context.Background(), tick())
				recordNewLaunches()
				after := rig.doc()
				if blocked {
					if rig.launchCount() != before {
						rt.Fatalf("sweep launched under blocking facts %+v", rig.facts)
					}
				} else if owed {
					if after.Delivery != nil {
						rt.Fatalf("delivery not settled after sweep")
					}
					if rig.launchCount() != before+1 {
						rt.Fatalf("owed handoff in epoch %+v did not launch exactly once: before=%d after=%d doc=%+v", epBefore, before, rig.launchCount(), after)
					}
					owed = false
				} else if rig.launchCount() != before {
					rt.Fatalf("sweep launched when no handoff was owed: before=%d after=%d doc=%+v", before, rig.launchCount(), after)
				}

			case "stale_sweep":
				// Run ReconcileDelivery with a stale snapshot after a normal sweep; must never double-launch.
				stale := Clone(doc)
				rig.sweep(context.Background(), tick())
				recordNewLaunches()
				if owed && !factsBlockAuto(rig.facts) {
					owed = false
				}
				before := rig.launchCount()
				if err := ReconcileDelivery(context.Background(), rig.deliveryHost(), stale, tick(), rig.managerHost()); err != nil {
					rt.Fatalf("stale snapshot reconcile returned error: %v", err)
				}
				rig.waitDeliverySettled(5 * time.Second)
				recordNewLaunches()
				if rig.launchCount() != before {
					rt.Fatalf("stale snapshot caused duplicate launch: before=%d after=%d", before, rig.launchCount())
				}
			}

			checkStateInvariants()
		}

		// Final convergence check: clear any temporary gates and verify an owed handoff always recovers once,
		// and a second sweep is always a complete no-op.
		rig.facts = TaskFacts{}
		beforeFinal := rig.launchCount()
		rig.sweep(context.Background(), tick())
		recordNewLaunches()
		if owed && rig.launchCount() != beforeFinal+1 {
			rt.Fatalf("final recovery sweep missed owed handoff: before=%d after=%d doc=%+v", beforeFinal, rig.launchCount(), rig.doc())
		}
		if !owed && rig.launchCount() != beforeFinal {
			rt.Fatalf("final sweep caused spurious launch: before=%d after=%d doc=%+v", beforeFinal, rig.launchCount(), rig.doc())
		}
		afterFirst := rig.launchCount()
		rig.sweep(context.Background(), tick())
		recordNewLaunches()
		if rig.launchCount() != afterFirst {
			rt.Fatalf("idempotent follow-up sweep double-launched: before=%d after=%d", afterFirst, rig.launchCount())
		}

		// Terminal absorption check: cancel and ensure sweeps never launch again.
		finalDoc := rig.doc()
		if CloseForTask(finalDoc, assistantwire.RolePipelineClosedTaskCancelled, tick()) {
			rig.saveDoc(finalDoc, now)
		}
		if out := Outstanding(map[string]*assistantwire.RolePipeline{"t1": rig.doc()}); out["t1"] != nil {
			rt.Fatalf("cancelled pipeline still outstanding: %+v", rig.doc())
		}
		rig.sweep(context.Background(), tick())
		recordNewLaunches()
		if rig.launchCount() != afterFirst {
			rt.Fatalf("cancelled pipeline launched on sweep")
		}
	})
}

func TestAutomaticReworkKeepsProducerCheckout(t *testing.T) {
	const repo, assistant = "/repo/task", "/test/.persona/assistant"
	for _, tc := range []struct {
		name             string
		active, worktree bool
		reviewDir        string
	}{
		{"linked reviewer moved", true, true, repo},
		{"released reviewer", false, true, assistant},
		{"plain repository", true, false, repo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			p, err := Normalize("t1", "Implement and review", assistantwire.RolePipelineStartRequest{
				Stages: []assistantwire.RolePipelineStage{{Role: "@codeximpl", Prompt: "fix"}, {Role: "@codexreview", Prompt: "review"}},
			}, 2, now, restartTestRoles())
			if err != nil {
				t.Fatal(err)
			}
			p.Stages[0].Worktree = tc.worktree
			head := strings.Repeat("a", 40)
			BindStageSession(p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "writer", Agent: "codex", Cwd: repo, Worktree: tc.worktree}, now)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptDone, Head: head}, now); err != nil {
				t.Fatal(err)
			}
			BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 1, MachineID: "box", SessionID: "review", Agent: "codex", Cwd: tc.reviewDir, ReadOnly: true}, now)
			decision, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head,
				Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"fix race"}}, now)
			if err != nil || !decision.Rework || p.Current != 0 || p.ReworkRounds != 1 {
				t.Fatalf("expected first rework, got %+v, %v", decision, err)
			}
			rig := newRestartHandoffRig(t, p)
			rig.active, rig.activeSession, rig.activeAgent, rig.activeCwd = tc.active, "review", "codex", assistant
			if err := AdvanceStage(t.Context(), rig.managerHost(), "t1", p, decision, now); err != nil {
				t.Fatal(err)
			}
			rig.waitDeliverySettled(5 * time.Second)
			ss, ok := StageSessionFor(rig.doc(), 0)
			if !ok || ss.Cwd != repo || ss.Worktree != tc.worktree || ss.MachineID != "box" || ss.SessionID == "writer" || ss.SessionID == "review" {
				t.Fatalf("expected a fresh writer in %s, got session=%s cwd=%s worktree=%t", repo, ss.SessionID, ss.Cwd, ss.Worktree)
			}
		})
	}
}

func TestReworkDoesNotBorrowAnotherMachinesCheckout(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current, p.State = 1, assistantwire.RolePipelineStateRework
	p.StageSessions = []assistantwire.RolePipelineStageSession{
		{StageIndex: 1, MachineID: "box", SessionID: "old", Cwd: "/old", Worktree: true},
		{StageIndex: 1, MachineID: "other", SessionID: "writer", Cwd: "/repo", Worktree: true},
		{StageIndex: 2, MachineID: "box", SessionID: "review", Cwd: "/old", ReadOnly: true},
	}
	rig := newRestartHandoffRig(t, p)
	rig.active = false
	if plan, err := PlanStageDispatch(t.Context(), rig.managerHost(), "t1", p, 1, time.Now()); !errors.Is(err, ErrConflict) || plan != nil {
		t.Fatalf("expected a conflict after the writer moved, got %+v, %v", plan, err)
	}
}
