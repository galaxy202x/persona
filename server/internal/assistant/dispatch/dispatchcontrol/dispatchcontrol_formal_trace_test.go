package dispatchcontrol

// Real-code JSONL trace emitter for spec/formal/dispatchcontrol/DispatchControlU1.tla.
//
// Every scenario drives deterministic calls through the real dispatchcontrol
// production functions and records one checkpoint per modeled call over the
// closed TLA state vocabulary. Setting PERSONA_DISPATCHCONTROL_TRACE_DIR writes
// one <scenario>.jsonl per scenario; unset writes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const dispatchTraceEnv = "PERSONA_DISPATCHCONTROL_TRACE_DIR"

type dispatchTraceRow struct {
	Scenario string         `json:"scenario"`
	Seq      int            `json:"seq"`
	Actions  []string       `json:"actions"`
	State    map[string]any `json:"state"`
}

type dispatchTraceRecorder struct {
	scenario  string
	component string
	state     map[string]any
	rows      []dispatchTraceRow
}

func dispatchTraceBaseState(component string) map[string]any {
	return map[string]any{
		"component": component,
		// lease
		"leasePhase": "idle", "leaseCase": "none", "leaseOwner": "old",
		"leaseVersion": "r1", "leaseReqs": "q1", "leasePending": "",
		"leaseUsedKey1": false, "leaseUsedKey2": false, "leaseRunCalls": 0,
		"leaseProposal": "none", "leaseOutcome": "none",
		// plan
		"planKind": "none", "planCase": "none", "planKindResult": "none",
		"planLockedResult": false, "planSchemaResult": "none",
		"planTypesResult": "none", "planUsageResult": "none",
		"planUsageFlag": false,
		// control
		"controlKind": "none", "controlCase": "none", "controlOutcome": "none",
		"controlCommitKey": "none", "controlMatchResult": "none",
		// signal
		"signalCase": "none", "signalOutcome": "none", "signalSignal": "none",
		"signalLocked": false, "signalConfirmed": false,
		"signalHasFailures": false, "signalFailures": 0,
		// initial
		"initialKind": "none", "initialCase": "none", "initialRoleResult": "none",
		"initialLocked": false, "initialRouteCount": 0,
		"initialRouteFirst": "none", "initialRouteSecond": "none",
		"initialResolveOutcome": "none", "initialResolveRole": "none",
		"initialResolveRoute": "none", "initialResolveModel": "none",
		"initialResolveEffort": "none", "initialGuardResult": false,
		"initialPermitAuthorized": false, "initialPermitBudget": false,
		"initialPermitLease": "none",
		// execute
		"executeKind": "none", "executeCase": "none", "executeOutcome": "none",
		"executeTargetMachine": "none", "executeTargetSession": "none",
		"executeNeedsRecover": false, "executeUnavailable": false,
		// rework
		"reworkKind": "none", "reworkCase": "none", "reworkCount": 0,
		"reworkFoldVerdict": "none", "reworkFoldKind": "none",
		"reworkLadderAction": "none", "reworkLadderHandled": false,
		"reworkQualityOutcome": "none", "reworkQualityCount": 0,
		"reworkQualityProposal": "none", "reworkQualityNext": false,
		"reworkRetryDelivery": false,
		// wait
		"waitKind": "none", "waitCase": "none", "waitResult": "none",
		"waitPhase": "idle", "waitOpen": false, "waitStamp": 0, "waitRev": 0,
		"waitStored": 0, "waitListed": 0, "waitAdvanced": false,
		"waitGateError": "none", "waitExample": "none", "waitDeadline": "none",
		"waitTarget": "none", "waitReason": "none", "waitEvidence": "none",
		"waitSkip": false,
		// turn
		"turnKind": "none", "turnCase": "none", "turnShadowResult": false,
		"turnOutcome": "none", "turnPattern": "none", "turnRoundsDistinct": false,
		"turnEvidenceDistinct": false, "turnRedacted": false,
		"turnOwnerText": "none", "turnOwnerStarter": false,
		"turnOwnerAllowed": false,
		// settled
		"settledKind": "none", "settledCase": "none", "settledClass": "none",
		"settledOwn": false, "settledEligible": false,
		"settledCriteria": "none", "settledSinceFound": false,
		"settledSinceKind": "none", "settledObserveOutcome": "none",
		// evidence
		"evidencePhase": "none", "evidenceCase": "none", "evidenceOutcome": "none",
		"evidenceMatch": "none", "evidenceHasServed": false,
		"evidenceHasRequest": false, "evidenceTargetKind": "none",
		"evidenceRecordKey": "none", "evidenceRecordAction": "none",
		"evidenceBlocked": false, "evidenceUnavailable": false,
		// rules
		"rulesCase": "none", "rulesOutcome": "none", "rulesReason": "none",
	}
}

func newDispatchTraceRecorder(scenario, component string) *dispatchTraceRecorder {
	r := &dispatchTraceRecorder{scenario: scenario, component: component, state: dispatchTraceBaseState(component)}
	r.emit(nil)
	return r
}

func (r *dispatchTraceRecorder) emit(actions []string) {
	if actions == nil {
		actions = []string{}
	}
	state := make(map[string]any, len(r.state))
	for k, v := range r.state {
		state[k] = v
	}
	r.rows = append(r.rows, dispatchTraceRow{Scenario: r.scenario, Seq: len(r.rows), Actions: actions, State: state})
}

// reset records a table-style transition: the active component state starts
// from its neutral values and applies the given result fields.
func (r *dispatchTraceRecorder) reset(action string, fields map[string]any) {
	base := dispatchTraceBaseState(r.component)
	for k, v := range fields {
		base[k] = v
	}
	base["component"] = r.component
	r.state = base
	r.emit([]string{action})
}

// advance records a transition that carries the previous state and updates the
// listed fields.
func (r *dispatchTraceRecorder) advance(action string, fields map[string]any) {
	for k, v := range fields {
		r.state[k] = v
	}
	r.emit([]string{action})
}

// ---------------------------------------------------------------------------
// Shared in-memory store for real production calls
// ---------------------------------------------------------------------------

type dispatchTraceBareSettingStore struct{}

func (dispatchTraceBareSettingStore) Setting(context.Context, string, any) (bool, error) {
	return false, nil
}

type dispatchTraceBindingCall struct {
	Todo   string
	Key    string
	Action string
	Event  db.WorkEvent
	Detail map[string]any
	Run    db.TodoRun
}

type dispatchTraceStore struct {
	mu sync.Mutex

	modeRaw         string
	modeErr         error
	usageEnabled    bool
	reworkRaw       json.RawMessage
	reworkFound     bool
	reworkErr       error
	todoRun         db.TodoRun
	readRunErr      error
	readRunNil      bool
	material        *db.TodoMaterialSnapshot
	materialErr     error
	settings        map[string]json.RawMessage
	revs            map[string]int64
	compareCalls    int
	readRunCalls    int
	bindings        []dispatchTraceBindingCall
	recoverErr      error
	casConflict     bool
	requirements    string
	requirementsErr error
	reserveErr      error
	reserved        int
}

func newDispatchTraceStore() *dispatchTraceStore {
	return &dispatchTraceStore{
		todoRun:  db.TodoRun{ReopenEpoch: 1, RunEpoch: 1},
		settings: map[string]json.RawMessage{},
		revs:     map[string]int64{},
	}
}

func (s *dispatchTraceStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch key {
	case dispatchcatalog.DispatchModeKey:
		if s.modeErr != nil {
			return false, s.modeErr
		}
		if s.modeRaw == "" {
			return false, nil
		}
		raw := json.RawMessage(s.modeRaw)
		switch v := out.(type) {
		case *json.RawMessage:
			*v = raw
		case *string:
			*v = s.modeRaw
		default:
			if err := json.Unmarshal(raw, out); err != nil {
				return false, err
			}
		}
		return true, nil
	case settings.ProfileKey:
		cfg := struct {
			Enabled bool `json:"usage_task_outcomes"`
		}{Enabled: s.usageEnabled}
		raw, _ := json.Marshal(cfg)
		if v, ok := out.(*json.RawMessage); ok {
			*v = raw
		} else if err := json.Unmarshal(raw, out); err != nil {
			return false, err
		}
		return true, nil
	case reworkescalation.SettingKey:
		if s.reworkErr != nil {
			return false, s.reworkErr
		}
		if !s.reworkFound {
			return false, nil
		}
		raw := append(json.RawMessage(nil), s.reworkRaw...)
		if v, ok := out.(*json.RawMessage); ok {
			*v = raw
		} else if err := json.Unmarshal(raw, out); err != nil {
			return false, err
		}
		return true, nil
	}
	if raw, ok := s.settings[key]; ok {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (s *dispatchTraceStore) PutSetting(_ context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > 2 && raw[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) == nil && json.Valid([]byte(str)) {
			raw = json.RawMessage(str)
		}
	}
	s.settings[key] = raw
	s.revs[key]++
	return nil
}

func (s *dispatchTraceStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return 0, false, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, false, err
	}
	return s.revs[key], true, nil
}

func (s *dispatchTraceStore) CompareSettingRevision(_ context.Context, key string, rev int64, value any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(key, "assistant.dispatch_sample.") {
		s.compareCalls++
	}
	cur := s.revs[key]
	if s.casConflict && strings.HasPrefix(key, waitPrefix) {
		return cur + 1, false, nil
	}
	if cur != rev {
		return cur, false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	s.settings[key] = raw
	s.revs[key] = cur + 1
	return cur + 1, true, nil
}

func (s *dispatchTraceStore) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]json.RawMessage{}
	for k, v := range s.settings {
		if strings.HasPrefix(k, prefix) {
			out[k] = append(json.RawMessage(nil), v...)
		}
	}
	return out, nil
}

func (s *dispatchTraceStore) ReadTodoRun(_ context.Context, _ string) (db.TodoRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readRunCalls++
	if s.readRunErr != nil {
		return db.TodoRun{}, s.readRunErr
	}
	if s.readRunNil {
		return db.TodoRun{}, nil
	}
	return s.todoRun, nil
}

func (s *dispatchTraceStore) TodoMaterialSnapshot(_ context.Context, _ string) (*db.TodoMaterialSnapshot, error) {
	if s.materialErr != nil {
		return nil, s.materialErr
	}
	return s.material, nil
}

func (s *dispatchTraceStore) AddDispatchBinding(_ context.Context, todo string, run db.TodoRun, ev db.WorkEvent, key string, detail func(db.TodoAgentRow) map[string]any) error {
	row := detail(db.TodoAgentRow{TodoID: todo, MachineID: ev.MachineID, SessionID: ev.SessionID, LinkedAt: time.Unix(100, 0)})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings = append(s.bindings, dispatchTraceBindingCall{Todo: todo, Key: key, Event: ev, Detail: row, Run: run})
	return nil
}

func (s *dispatchTraceStore) RecoverDispatch(_ context.Context, _, _, _, _ string) error {
	return s.recoverErr
}

func (s *dispatchTraceStore) DispatchRequirements(_ context.Context, _ string) (string, error) {
	if s.requirementsErr != nil {
		return "", s.requirementsErr
	}
	return s.requirements, nil
}

func (s *dispatchTraceStore) ReserveDispatch(ctx context.Context, _, _, _, _, _, _ string, _ db.TodoRun) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserved++
	if s.reserveErr != nil {
		return ctx, s.reserveErr
	}
	return ctx, nil
}

// ---------------------------------------------------------------------------
// Lease scenarios (lease.go)
// ---------------------------------------------------------------------------

func leaseTraceState(caseName, phase, owner, version, reqs, pending string, used1, used2 bool, runCalls int, proposal, outcome string) map[string]any {
	return map[string]any{
		"leasePhase": phase, "leaseCase": caseName, "leaseOwner": owner,
		"leaseVersion": version, "leaseReqs": reqs, "leasePending": pending,
		"leaseUsedKey1": used1, "leaseUsedKey2": used2, "leaseRunCalls": runCalls,
		"leaseProposal": proposal, "leaseOutcome": outcome,
	}
}

func leaseTraceKeyLabel(key string, s Snapshot) string {
	if key == s.Key {
		return "key1"
	}
	if key == Digest(s.Todo, s.Failure) {
		return "key2"
	}
	return ""
}

func leaseTraceRouteSnapshot() Snapshot {
	return WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1",
		Requirements: "req", Policy: "v1", Phase: "initial",
		Kind: "development", Signal: "none", Routes: []string{"seed"},
	})
}

func leaseTraceRouteProposal(s Snapshot) []byte {
	b, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "route", Route: "seed", Reason: "reason"})
	return b
}

func leaseTraceHandoffSnapshot() Snapshot {
	n := 2
	return WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1",
		Requirements: "req", Policy: "v1", Phase: "execution",
		Kind: "development", Signal: "quality", Routes: []string{"seed", "astra"},
		Current: "seed", Trigger: "event", Failure: "failure", Failures: &n,
	})
}

func leaseTraceHandoffProposal(s Snapshot) []byte {
	b, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "handoff", Route: "astra", Reason: "reason"})
	return b
}

func leaseTraceGate(s Snapshot, lease string, handoff bool) Gate {
	return Gate{
		Mode: "live", Route: true, Wait: true, Handoff: handoff, Escalation: handoff,
		Authorized: true, Budget: true, SafePoint: true, Lease: lease,
		RequirementsAck: s.Requirements,
	}
}

func dispatchTraceLeaseCommit(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("lease_commit_route", "lease")
	s := leaseTraceRouteSnapshot()
	proposal := leaseTraceRouteProposal(s)
	lease := NewLease("old", s.Revision, s.Requirements)
	gate := leaseTraceGate(s, "old", false)
	runs := 0
	out, err := lease.Execute(t.Context(), s, proposal, gate, func(_ context.Context, _ Proposal, key string) (string, error) {
		runs++
		if leaseTraceKeyLabel(key, s) != "key1" {
			t.Fatalf("route key = %q, want action key", key)
		}
		return "old", nil
	})
	if err != nil || out.Action != "route" || runs != 1 {
		t.Fatalf("route execute: out=%+v err=%v runs=%d", out, err, runs)
	}
	if !lease.Current("old", s.Revision, s.Requirements) {
		t.Fatal("committed non-handoff lease is not current")
	}
	r.reset("LeaseExecuteOK", leaseTraceState("route_ok", "committed", "old", "r1", "q1", "", true, false, 1, "route", "committed"))
	dupRuns := 0
	if _, err := lease.Execute(t.Context(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		dupRuns++
		return "", nil
	}); err == nil || dupRuns != 0 {
		t.Fatalf("duplicate execute: err=%v dupRuns=%d", err, dupRuns)
	}
	r.reset("LeaseDuplicate", leaseTraceState("duplicate_key", "committed", "old", "r1", "q1", "", true, false, 1, "route", "rejected"))
	lease.Advance("r2", "q2")
	if lease.Current("old", "r1", "q1") {
		t.Fatal("old revision remained current after advance")
	}
	if !lease.Current("old", "r2", "q2") {
		t.Fatal("advanced revision is not current for the same owner")
	}
	r.reset("LeaseAdvance", leaseTraceState("advance_after_commit", "advanced", "old", "r2", "q2", "", true, false, 1, "route", "advanced"))
	return r
}

func dispatchTraceLeaseHandoff(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("lease_handoff_transfer", "lease")
	s := leaseTraceHandoffSnapshot()
	proposal := leaseTraceHandoffProposal(s)
	lease := NewLease("old", s.Revision, s.Requirements)
	gate := leaseTraceGate(s, "old", true)
	runs := 0
	out, err := lease.Execute(t.Context(), s, proposal, gate, func(_ context.Context, _ Proposal, key string) (string, error) {
		runs++
		if leaseTraceKeyLabel(key, s) != "key2" {
			t.Fatalf("handoff key = %q, want failure key", key)
		}
		if lease.Current("old", s.Revision, s.Requirements) {
			t.Fatal("old session still owns writes during handoff run")
		}
		return "new", nil
	})
	if err != nil || out.Action != "handoff" || runs != 1 {
		t.Fatalf("handoff execute: out=%+v err=%v runs=%d", out, err, runs)
	}
	if !lease.Current("new", s.Revision, s.Requirements) || lease.Current("old", s.Revision, s.Requirements) {
		t.Fatal("handoff did not transfer the lease")
	}
	r.reset("LeaseExecuteOKHandoff", leaseTraceState("handoff_ok", "committed", "new", "r1", "q1", "", false, true, 1, "handoff", "committed"))
	dupRuns := 0
	if _, err := lease.Execute(t.Context(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		dupRuns++
		return "new", nil
	}); err == nil || dupRuns != 0 {
		t.Fatalf("duplicate handoff: err=%v dupRuns=%d", err, dupRuns)
	}
	r.reset("LeaseDuplicate", leaseTraceState("duplicate_key", "committed", "new", "r1", "q1", "", false, true, 1, "handoff", "rejected"))
	lease.Advance("r2", "q2")
	if lease.Current("new", "r1", "q1") || !lease.Current("new", "r2", "q2") {
		t.Fatal("handoff advance did not invalidate previous version")
	}
	r.reset("LeaseAdvance", leaseTraceState("advance_after_commit", "advanced", "new", "r2", "q2", "", false, true, 1, "handoff", "advanced"))
	return r
}

func dispatchTraceLeaseFence(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("lease_fence_recovery", "lease")
	s := leaseTraceHandoffSnapshot()
	proposal := leaseTraceHandoffProposal(s)
	lease := NewLease("old", s.Revision, s.Requirements)
	gate := leaseTraceGate(s, "old", true)
	runs := 0
	_, err := lease.Execute(t.Context(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		runs++
		return "", errors.New("transfer outcome unknown")
	})
	if err == nil || runs != 1 {
		t.Fatalf("run error execute: err=%v runs=%d", err, runs)
	}
	if lease.Current("old", s.Revision, s.Requirements) {
		t.Fatal("uncertain transfer restored old write rights")
	}
	r.reset("LeaseExecuteRunError", leaseTraceState("run_error", "fenced", "old", "r1", "q1", "key2", false, true, 1, "handoff", "run_error"))
	runAgain := 0
	if _, err := lease.Execute(t.Context(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		runAgain++
		return "new", nil
	}); err == nil || runAgain != 0 {
		t.Fatalf("fenced retry: err=%v runAgain=%d", err, runAgain)
	}
	r.reset("LeaseRetryAfterFence", leaseTraceState("pending_fence", "fenced", "old", "r1", "q1", "key2", false, true, 1, "handoff", "rejected"))
	lease.Advance("r2", "q2")
	if lease.Current("old", "r2", "q2") || lease.Current("new", "r2", "q2") {
		t.Fatal("fenced lease became current after advance")
	}
	r.reset("LeaseAdvance", leaseTraceState("advance_fenced", "advanced", "old", "r2", "q2", "key2", false, true, 1, "handoff", "advanced"))
	return r
}

func dispatchTraceLeaseNextInvalid(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("lease_next_invalid", "lease")
	s := leaseTraceHandoffSnapshot()
	proposal := leaseTraceHandoffProposal(s)
	lease := NewLease("old", s.Revision, s.Requirements)
	gate := leaseTraceGate(s, "old", true)
	runs := 0
	_, err := lease.Execute(t.Context(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		runs++
		return "old", nil
	})
	if err == nil || runs != 1 {
		t.Fatalf("same-owner handoff: err=%v runs=%d", err, runs)
	}
	r.reset("LeaseExecuteNextInvalid", leaseTraceState("handoff_same_owner", "fenced", "old", "r1", "q1", "key2", false, true, 1, "handoff", "next_invalid"))
	rs := leaseTraceRouteSnapshot()
	rp := leaseTraceRouteProposal(rs)
	routeLease := NewLease("old", rs.Revision, rs.Requirements)
	routeRuns := 0
	_, err = routeLease.Execute(t.Context(), rs, rp, leaseTraceGate(rs, "old", false), func(context.Context, Proposal, string) (string, error) {
		routeRuns++
		return "new", nil
	})
	if err == nil || routeRuns != 1 {
		t.Fatalf("route changed owner: err=%v runs=%d", err, routeRuns)
	}
	r.reset("LeaseExecuteNextInvalid", leaseTraceState("route_changed_owner", "fenced", "old", "r1", "q1", "key1", true, false, 1, "route", "next_invalid"))
	routeLease.Advance("r2", "q2")
	if routeLease.Current("old", "r2", "q2") {
		t.Fatal("route-fenced lease became current after advance")
	}
	r.advance("LeaseAdvance", leaseTraceState("advance_fenced", "advanced", "old", "r2", "q2", "key1", true, false, 1, "route", "advanced"))
	return r
}

func dispatchTraceLeaseRejections(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("lease_rejections", "lease")
	s := leaseTraceRouteSnapshot()
	proposal := leaseTraceRouteProposal(s)
	rejected := func(name, owner string) {
		r.reset("LeaseReject", leaseTraceState(name, "rejected", owner, "r1", "q1", "", false, false, 0, "route", "rejected"))
	}
	cases := []struct {
		name  string
		lease *Lease
		gate  Gate
		run   func(context.Context, Proposal, string) (string, error)
		ctx   context.Context
		owner string
	}{
		{"gate_mismatch", NewLease("old", s.Revision, s.Requirements), leaseTraceGate(s, "other", false),
			func(context.Context, Proposal, string) (string, error) {
				t.Fatal("run called for gate mismatch")
				return "", nil
			}, t.Context(), "old"},
		{"zero_owner", NewLease("", s.Revision, s.Requirements), leaseTraceGate(s, "old", false),
			func(context.Context, Proposal, string) (string, error) {
				t.Fatal("run called for zero owner")
				return "", nil
			}, t.Context(), "none"},
		{"stale_version", NewLease("old", "old-rev", s.Requirements), leaseTraceGate(s, "old", false),
			func(context.Context, Proposal, string) (string, error) {
				t.Fatal("run called for stale version")
				return "", nil
			}, t.Context(), "old"},
		{"stale_requirements", NewLease("old", s.Revision, "old-req"), leaseTraceGate(s, "old", false),
			func(context.Context, Proposal, string) (string, error) {
				t.Fatal("run called for stale requirements")
				return "", nil
			}, t.Context(), "old"},
		{"nil_run", NewLease("old", s.Revision, s.Requirements), leaseTraceGate(s, "old", false), nil, t.Context(), "old"},
		{"ctx_canceled", NewLease("old", s.Revision, s.Requirements), leaseTraceGate(s, "old", false),
			func(context.Context, Proposal, string) (string, error) {
				t.Fatal("run called for canceled ctx")
				return "", nil
			}, func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			}(), "old"},
	}
	for _, tc := range cases {
		if _, err := tc.lease.Execute(tc.ctx, s, proposal, tc.gate, tc.run); err == nil {
			t.Fatalf("%s: expected rejection", tc.name)
		}
		rejected(tc.name, tc.owner)
	}
	return r
}

// ---------------------------------------------------------------------------
// Plan scenarios (plan.go PlanKind/PlanLocked)
// ---------------------------------------------------------------------------

func planTraceState(kind, caseName, kindResult string, locked bool) map[string]any {
	return map[string]any{
		"planKind": kind, "planCase": caseName, "planKindResult": kindResult,
		"planLockedResult": locked, "planSchemaResult": "none",
		"planTypesResult": "none", "planUsageResult": "none", "planUsageFlag": false,
	}
}

func dispatchTracePlan(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("plan_kind_lock", "plan")
	type kindCase struct {
		name, state, planID, taskPlanID string
		index                           int
		taskID, taskType                string
		saved                           *SavedPlanTask
	}
	valid := func(family string) *SavedPlanTask { return &SavedPlanTask{todoID: "todo-1", taskType: family} }
	saved := func(todo, family string) *SavedPlanTask { return &SavedPlanTask{todoID: todo, taskType: family} }
	base := func(name string) kindCase {
		return kindCase{name: name, state: "started", planID: "plan-1", taskPlanID: "plan-1",
			index: 0, taskID: "todo-1", taskType: "development", saved: valid("development")}
	}
	kindCases := []kindCase{}
	add := func(name string, edit func(*kindCase)) {
		tc := base(name)
		edit(&tc)
		kindCases = append(kindCases, tc)
	}
	for _, family := range []string{"architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose"} {
		f := family
		add("started_"+f, func(c *kindCase) {
			c.taskType = f
			c.saved = valid(f)
		})
	}
	add("state_not_started", func(c *kindCase) { c.state = "draft" })
	add("plan_id_empty", func(c *kindCase) { c.planID = "" })
	add("plan_id_mismatch", func(c *kindCase) { c.taskPlanID = "plan-2" })
	add("negative_index", func(c *kindCase) { c.index = -1 })
	add("task_id_empty", func(c *kindCase) { c.taskID = "" })
	add("saved_todo_mismatch", func(c *kindCase) { c.saved = saved("todo-2", "development") })
	add("saved_type_mismatch", func(c *kindCase) { c.saved = saved("todo-1", "review") })
	add("unknown_family", func(c *kindCase) { c.taskType = "ops"; c.saved = valid("ops") })
	add("saved_nil", func(c *kindCase) { c.saved = nil })
	for _, tc := range kindCases {
		got := PlanKind(tc.state, tc.planID, tc.taskPlanID, tc.index, tc.taskID, tc.taskType, tc.saved)
		if tc.saved != nil {
			extra := PlanKindOf(tc.state, tc.planID, tc.taskPlanID, tc.index, tc.taskID, tc.taskType, tc.saved.TodoID(), tc.saved.TaskType())
			if extra != got {
				t.Fatalf("%s: PlanKindOf=%q PlanKind=%q", tc.name, extra, got)
			}
		}
		r.reset("EvalPlanKind", planTraceState("kind", tc.name, got, false))
	}
	lockedCases := []struct {
		name string
		args func() (string, string, string, string, string, string, bool)
	}{
		{"none_set", func() (string, string, string, string, string, string, bool) { return "", "", "", "", "", "", false }},
		{"model_set", func() (string, string, string, string, string, string, bool) { return "m", "", "", "", "", "", false }},
		{"launcher_set", func() (string, string, string, string, string, string, bool) { return "", "l", "", "", "", "", false }},
		{"effort_set", func() (string, string, string, string, string, string, bool) {
			return "", "", "high", "", "", "", false
		}},
		{"channel_set", func() (string, string, string, string, string, string, bool) { return "", "", "", "c", "", "", false }},
		{"runtime_set", func() (string, string, string, string, string, string, bool) { return "", "", "", "", "r", "", false }},
		{"pool_set", func() (string, string, string, string, string, string, bool) { return "", "", "", "", "", "p", false }},
		{"role_pipeline_set", func() (string, string, string, string, string, string, bool) { return "", "", "", "", "", "", true }},
		{"all_set", func() (string, string, string, string, string, string, bool) {
			return "m", "l", "high", "c", "r", "p", true
		}},
	}
	for _, tc := range lockedCases {
		model, launcher, effort, channel, runtime, pool, pipeline := tc.args()
		got := PlanLocked(model, launcher, effort, channel, runtime, pool, pipeline)
		r.reset("EvalPlanLocked", planTraceState("locked", tc.name, "none", got))
	}
	return r
}

// ---------------------------------------------------------------------------
// Control scenarios (control.go Validate/Apply/Match, config.go Parse/Prepare)
// ---------------------------------------------------------------------------

func controlTraceState(kind, caseName, outcome, key, match string) map[string]any {
	return map[string]any{
		"controlKind": kind, "controlCase": caseName, "controlOutcome": outcome,
		"controlCommitKey": key, "controlMatchResult": match,
	}
}

func controlExecSnapshot(signal string, failures *int, routes []string, current string) Snapshot {
	s := Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
		Policy: "v1", Phase: "execution", Kind: "review", Signal: signal,
		Routes: routes, Current: current, Trigger: "event", Failure: "failure", Failures: failures,
	}
	return WithActionKey(s)
}

func controlProposalJSON(s Snapshot, action, route, reason string) []byte {
	b, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: action, Route: route, Reason: reason})
	return b
}

func dispatchTraceControlValidate(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("control_validate", "control")
	n := func(v int) *int { return &v }
	exec := controlExecSnapshot("quality", n(2), []string{"one", "two"}, "one")
	execNoFail := controlExecSnapshot("external", nil, []string{"one", "two"}, "one")
	initial := WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
		Policy: "v1", Phase: "initial", Kind: "development", Signal: "none", Routes: []string{"seed"},
	})
	stalled := controlExecSnapshot("stalled", n(2), []string{"one", "two"}, "one")
	lockedSnap := controlExecSnapshot("quality", n(1), []string{"one", "two"}, "one")
	lockedSnap.Locked = true
	lockedSnap = WithActionKey(lockedSnap)
	unknownSnap := WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
		Policy: "v1", Phase: "execution", Kind: "unknown", Signal: "quality",
		Routes: []string{"one", "two"}, Current: "one", Trigger: "event", Failure: "failure", Failures: n(1),
	})
	noTrigger := WithActionKey(func() Snapshot {
		s := controlExecSnapshot("quality", n(1), []string{"one", "two"}, "one")
		s.Trigger = ""
		return s
	}())
	noFailure := WithActionKey(func() Snapshot {
		s := controlExecSnapshot("quality", nil, []string{"one", "two"}, "one")
		s.Failure = ""
		return s
	}())
	negative := controlExecSnapshot("quality", n(-1), []string{"one", "two"}, "one")
	first := controlExecSnapshot("quality", n(1), []string{"one", "two"}, "one")
	second := controlExecSnapshot("quality", n(2), []string{"one", "two"}, "one")
	secondNotNext := controlExecSnapshot("quality", n(2), []string{"one", "two"}, "two")
	third := controlExecSnapshot("quality", n(3), []string{"one", "two"}, "one")
	type vcase struct {
		name string
		snap Snapshot
		raw  []byte
	}
	cases := []vcase{
		{"keep_no_route", exec, controlProposalJSON(exec, "keep", "", "reason")},
		{"initial_route_ok", initial, controlProposalJSON(initial, "route", "seed", "reason")},
		{"stalled_rejected", stalled, controlProposalJSON(stalled, "route", "two", "reason")},
		{"locked_rejected", lockedSnap, controlProposalJSON(lockedSnap, "retry", "", "reason")},
		{"unknown_kind_rejected", unknownSnap, controlProposalJSON(unknownSnap, "retry", "", "reason")},
		{"initial_route_not_allowed", initial, controlProposalJSON(initial, "route", "other", "reason")},
		{"execution_missing_trigger", noTrigger, controlProposalJSON(noTrigger, "retry", "", "reason")},
		{"external_wait_ok", execNoFail, controlProposalJSON(execNoFail, "wait", "", "reason")},
		{"decision_ask_ok", execNoFail, controlProposalJSON(execNoFail, "ask", "", "reason")},
		{"missing_failure_rejected", noFailure, controlProposalJSON(noFailure, "retry", "", "reason")},
		{"quality_first_retry_ok", first, controlProposalJSON(first, "retry", "", "reason")},
		{"quality_second_handoff_ok", second, controlProposalJSON(second, "handoff", "two", "reason")},
		{"quality_second_handoff_not_next", secondNotNext, controlProposalJSON(secondNotNext, "handoff", "one", "reason")},
		{"quality_third_rejected", third, controlProposalJSON(third, "handoff", "two", "reason")},
		{"bad_json_rejected", exec, []byte("not-json")},
		{"negative_failures_rejected", negative, controlProposalJSON(negative, "handoff", "two", "reason")},
		{"key_mismatch_rejected", exec, func() []byte {
			p := Proposal{Schema: 1, Key: "other", Revision: exec.Revision, Policy: exec.Policy, Action: "handoff", Route: "two", Reason: "reason"}
			b, _ := json.Marshal(p)
			return b
		}()},
		{"reason_invalid_rejected", second, controlProposalJSON(second, "handoff", "two", "bad reason!")},
		{"missing_field_rejected", WithActionKey(func() Snapshot {
			s := second
			s.Todo = ""
			return s
		}()), func() []byte {
			s := WithActionKey(func() Snapshot { x := second; x.Todo = ""; return x }())
			return controlProposalJSON(s, "handoff", "two", "reason")
		}()},
	}
	// decision_ask_ok needs the decision signal on its own snapshot.
	decisionSnap := controlExecSnapshot("decision", nil, nil, "")
	decisionSnap.Failure = ""
	decisionSnap = WithActionKey(decisionSnap)
	cases[8].snap = decisionSnap
	cases[8].raw = controlProposalJSON(decisionSnap, "ask", "", "reason")
	// external_wait_ok needs no failure.
	externalSnap := controlExecSnapshot("external", nil, nil, "")
	externalSnap.Failure = ""
	externalSnap = WithActionKey(externalSnap)
	cases[7].snap = externalSnap
	cases[7].raw = controlProposalJSON(externalSnap, "wait", "", "reason")
	for _, tc := range cases {
		_, err := Validate(tc.snap, tc.raw)
		outcome := "accepted"
		if err != nil {
			outcome = "rejected"
		}
		r.reset("EvalValidate", controlTraceState("validate", tc.name, outcome, "none", "none"))
	}
	return r
}

func dispatchTraceControlApply(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("control_apply", "control")
	n := func(v int) *int { return &v }
	handoffSnap := controlExecSnapshot("quality", n(2), []string{"one", "two"}, "one")
	handoffRaw := controlProposalJSON(handoffSnap, "handoff", "two", "reason")
	routeSnap := WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
		Policy: "v1", Phase: "initial", Kind: "development", Signal: "none", Routes: []string{"seed"},
	})
	routeRaw := controlProposalJSON(routeSnap, "route", "seed", "reason")
	waitSnap := controlExecSnapshot("external", nil, nil, "")
	waitSnap.Failure = ""
	waitSnap = WithActionKey(waitSnap)
	waitRaw := controlProposalJSON(waitSnap, "wait", "", "reason")
	askSnap := controlExecSnapshot("decision", nil, nil, "")
	askSnap.Failure = ""
	askSnap = WithActionKey(askSnap)
	askRaw := controlProposalJSON(askSnap, "ask", "", "reason")
	retrySnap := controlExecSnapshot("quality", n(1), []string{"one", "two"}, "one")
	retryRaw := controlProposalJSON(retrySnap, "retry", "", "reason")
	keepRaw := controlProposalJSON(handoffSnap, "keep", "", "reason")
	live := Gate{Mode: "live", Route: true, Wait: true, Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: "epoch", RequirementsAck: "req"}
	type acase struct {
		name     string
		snap     Snapshot
		raw      []byte
		gate     Gate
		commit   bool // nil commit when true
		canceled bool
		wantCase string
	}
	cases := []acase{
		{"off_skips_commit", handoffSnap, handoffRaw, Gate{Mode: "off"}, false, false, ""},
		{"shadow_skips_commit", handoffSnap, handoffRaw, Gate{Mode: "shadow"}, false, false, ""},
		{"keep_skips_commit", handoffSnap, keepRaw, live, false, false, ""},
		{"route_committed", routeSnap, routeRaw, live, false, false, ""},
		{"route_gate_off_rejected", routeSnap, routeRaw, func() Gate { g := live; g.Route = false; return g }(), false, false, ""},
		{"wait_committed", waitSnap, waitRaw, live, false, false, ""},
		{"ask_committed", askSnap, askRaw, live, false, false, ""},
		{"wait_gate_off_rejected", waitSnap, waitRaw, func() Gate { g := live; g.Wait = false; return g }(), false, false, ""},
		{"retry_committed", retrySnap, retryRaw, live, false, false, ""},
		{"handoff_committed", handoffSnap, handoffRaw, live, false, false, ""},
		{"handoff_no_escalation_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.Escalation = false; return g }(), false, false, ""},
		{"handoff_no_safepoint_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.SafePoint = false; return g }(), false, false, ""},
		{"handoff_requirements_mismatch_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.RequirementsAck = "other"; return g }(), false, false, ""},
		{"live_unauthorized_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.Authorized = false; return g }(), false, false, ""},
		{"live_no_budget_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.Budget = false; return g }(), false, false, ""},
		{"live_no_lease_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.Lease = ""; return g }(), false, false, ""},
		{"live_commit_nil_rejected", handoffSnap, handoffRaw, live, true, false, ""},
		{"live_ctx_canceled_rejected", handoffSnap, handoffRaw, live, false, true, ""},
		{"live_mode_missing_rejected", handoffSnap, handoffRaw, func() Gate { g := live; g.Mode = ""; return g }(), false, false, ""},
		{"unknown_action_rejected", handoffSnap, func() []byte {
			b, _ := json.Marshal(Proposal{Schema: 1, Key: handoffSnap.Key, Revision: handoffSnap.Revision, Policy: handoffSnap.Policy, Action: "bogus", Route: "", Reason: "reason"})
			return b
		}(), live, false, false, ""},
	}
	for _, tc := range cases {
		ctx := t.Context()
		if tc.canceled {
			c, cancel := context.WithCancel(ctx)
			cancel()
			ctx = c
		}
		committed := false
		commitKey := ""
		var commit Commit
		if !tc.commit {
			commit = func(_ context.Context, _ Snapshot, _ Proposal, _ Gate, key string) error {
				committed = true
				commitKey = key
				return nil
			}
		}
		_, err := Apply(ctx, tc.snap, tc.raw, tc.gate, commit)
		outcome, key, match := "rejected", "none", "none"
		switch {
		case err == nil && !committed:
			outcome = "skipped_ok"
		case err == nil && committed:
			outcome = "committed"
			if commitKey == tc.snap.Key {
				key = "action_key"
			} else if commitKey == Digest(tc.snap.Todo, tc.snap.Failure) {
				key = "failure_key"
			}
		}
		r.reset("EvalApply", controlTraceState("apply", tc.name, outcome, key, match))
	}
	return r
}

func dispatchTraceControlMatch(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("control_match", "control")
	want := Receipt{Request: "id", Model: "m", Effort: "high"}
	cases := []struct {
		name string
		want Receipt
		got  Receipt
	}{
		{"match_exact", want, Receipt{Request: "id", Model: "m", Effort: "high"}},
		{"match_want_no_effort", Receipt{Request: "id", Model: "m"}, Receipt{Request: "id", Model: "m", Effort: "low"}},
		{"match_request_empty", Receipt{}, want},
		{"match_request_mismatch", want, Receipt{Request: "other", Model: "m", Effort: "high"}},
		{"match_want_model_empty", Receipt{Request: "id", Effort: "high"}, want},
		{"match_got_model_empty", want, Receipt{Request: "id", Effort: "high"}},
		{"match_model_diff", want, Receipt{Request: "id", Model: "n", Effort: "high"}},
		{"match_got_effort_empty", want, Receipt{Request: "id", Model: "m"}},
		{"match_effort_diff", want, Receipt{Request: "id", Model: "m", Effort: "low"}},
	}
	for _, tc := range cases {
		got := Match(tc.want, tc.got)
		r.reset("EvalMatch", controlTraceState("match", tc.name, "none", "none", got))
	}
	return r
}

func dispatchTraceControlParse(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("control_parse", "control")
	many := `{"mode":"shadow","provider":"dispatch-policy","routes":{"development":["a","b","c","d","e","f","g","h","i"]}}`
	cases := []struct{ name, raw string }{
		{"mode_off", `{"mode":"off"}`},
		{"mode_shadow_ok", `{"mode":"shadow","provider":"dispatch-policy"}`},
		{"mode_live_projects_ok", `{"mode":"live","provider":"dispatch-policy","projects":["p"],"roles":{"seed":"dev"},"routes":{"development":["seed"]}}`},
		{"mode_live_no_projects_rejected", `{"mode":"live","provider":"dispatch-policy"}`},
		{"bad_mode_rejected", `{"mode":"bogus"}`},
		{"provider_wrong_rejected", `{"mode":"shadow","provider":"other"}`},
		{"empty_project_rejected", `{"mode":"shadow","provider":"dispatch-policy","projects":[""]}`},
		{"bad_role_key_rejected", `{"mode":"shadow","provider":"dispatch-policy","roles":{"bad key":"dev"}}`},
		{"bad_role_value_rejected", `{"mode":"shadow","provider":"dispatch-policy","roles":{"dev":"bad value"}}`},
		{"route_kind_empty_rejected", `{"mode":"shadow","provider":"dispatch-policy","routes":{"":["seed"]}}`},
		{"route_too_many_rejected", many},
		{"route_duplicate_rejected", `{"mode":"shadow","provider":"dispatch-policy","routes":{"development":["seed","seed"]}}`},
		{"live_route_unmapped_role_rejected", `{"mode":"live","provider":"dispatch-policy","projects":["p"],"routes":{"development":["seed"]}}`},
		{"duplicate_json_key_rejected", `{"mode":"off","mode":"shadow"}`},
		{"unknown_field_rejected", `{"mode":"off","command":"run"}`},
		{"wrong_case_key_rejected", `{"Mode":"off"}`},
	}
	for _, tc := range cases {
		_, err := Parse(json.RawMessage(tc.raw))
		outcome := "accepted"
		if err != nil {
			outcome = "rejected"
		}
		r.reset("EvalParse", controlTraceState("parse", tc.name, outcome, "none", "none"))
	}
	return r
}

func dispatchTraceControlPrepare(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("control_prepare", "control")
	cases := []struct {
		name     string
		storeRaw string
		storeErr error
		raw      string
	}{
		{"unchanged", `{"mode":"off"}`, nil, `{"mode":"off"}`},
		{"changed", `{"mode":"off"}`, nil, `{"mode":"shadow","provider":"dispatch-policy"}`},
		{"parse_error", `{"mode":"off"}`, nil, `{"mode":"bogus"}`},
		{"read_error", `{"mode":"off"}`, errors.New("read failed"), `{"mode":"off"}`},
		{"canonical_same", `{"mode":"shadow","provider":"dispatch-policy"}`, nil, `{"provider":"dispatch-policy","mode":"shadow"}`},
	}
	for _, tc := range cases {
		st := newDispatchTraceStore()
		st.modeRaw = tc.storeRaw
		st.modeErr = tc.storeErr
		change, err := PrepareModeChange(t.Context(), st, json.RawMessage(tc.raw))
		outcome := "rejected"
		if err == nil {
			switch {
			case change.Unchanged():
				outcome = "unchanged"
			case change.Apply() != nil:
				outcome = "changed"
			}
		}
		r.reset("EvalPrepare", controlTraceState("prepare", tc.name, outcome, "none", "none"))
	}
	return r
}

var _ = visual.ReadDecisionSnapshot

// ---------------------------------------------------------------------------
// Signal scenario (signal.go ExecutionSnapshot)
// ---------------------------------------------------------------------------

type dispatchTraceReview struct {
	signal, action, trigger, failure string
	n                                int
	nOK                              bool
	stall, consumed, escalate        bool
}

func (r dispatchTraceReview) Signal() string               { return r.signal }
func (r dispatchTraceReview) Action() string               { return r.action }
func (r dispatchTraceReview) TriggerID() string            { return r.trigger }
func (r dispatchTraceReview) FailureID() string            { return r.failure }
func (r dispatchTraceReview) QualityFailures() (int, bool) { return r.n, r.nOK }
func (r dispatchTraceReview) StallConfirmed() bool         { return r.stall }
func (r dispatchTraceReview) Consumed() bool               { return r.consumed }
func (r dispatchTraceReview) Escalate() bool               { return r.escalate }

func dispatchTraceSignal(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("signal_snapshot", "signal")
	base := func() Snapshot {
		return Snapshot{Todo: "todo-1", Attempt: "attempt", Revision: "rev", Requirements: "req", Policy: "v1", Phase: "execution", Kind: "review"}
	}
	review := func(signal, action string, n int, nOK bool, escalate bool) dispatchTraceReview {
		return dispatchTraceReview{signal: signal, action: action, trigger: "trigger", failure: "failure", n: n, nOK: nOK, escalate: escalate}
	}
	type scase struct {
		name   string
		base   Snapshot
		review ReviewSignal
	}
	cases := []scase{
		{"nil_review", base(), nil},
		{"consumed", base(), func() ReviewSignal { rv := review("quality", "retry", 1, true, false); rv.consumed = true; return rv }()},
		{"missing_trigger", base(), func() ReviewSignal { rv := review("quality", "retry", 1, true, false); rv.trigger = ""; return rv }()},
		{"missing_todo", func() Snapshot { s := base(); s.Todo = ""; return s }(), review("quality", "retry", 1, true, false)},
		{"missing_attempt", func() Snapshot { s := base(); s.Attempt = ""; return s }(), review("quality", "retry", 1, true, false)},
		{"missing_revision", func() Snapshot { s := base(); s.Revision = ""; return s }(), review("quality", "retry", 1, true, false)},
		{"missing_requirements", func() Snapshot { s := base(); s.Requirements = ""; return s }(), review("quality", "retry", 1, true, false)},
		{"quality_negative", base(), review("quality", "retry", -1, true, false)},
		{"quality_missing_failure", base(), func() ReviewSignal { rv := review("quality", "retry", 1, true, false); rv.failure = ""; return rv }()},
		{"unknown_signal", base(), review("bogus", "retry", 0, false, false)},
		{"quality_n1_retry", base(), review("quality", "retry", 1, true, false)},
		{"quality_n2_handoff_escalate", base(), review("quality", "handoff", 2, true, true)},
		{"quality_n2_handoff_no_escalate", base(), review("quality", "handoff", 2, true, false)},
		{"quality_n1_handoff", base(), review("quality", "handoff", 1, true, true)},
		{"quality_n2_retry", base(), review("quality", "retry", 2, true, false)},
		{"quality_n3", base(), review("quality", "handoff", 3, true, true)},
		{"quality_n0", base(), review("quality", "retry", 0, true, false)},
		{"quality_count_missing", base(), review("quality", "retry", 0, false, false)},
		{"quality_locked_input", func() Snapshot { s := base(); s.Locked = true; return s }(), review("quality", "retry", 1, true, false)},
		{"stalled_confirmed", base(), func() ReviewSignal { rv := review("stalled", "keep", 0, false, false); rv.stall = true; return rv }()},
		{"stalled_unconfirmed", base(), review("stalled", "keep", 0, false, false)},
		{"progress", base(), review("progress", "keep", 0, false, false)},
		{"none_signal", base(), review("none", "keep", 0, false, false)},
		{"external", base(), review("external", "wait", 0, false, false)},
		{"decision", base(), review("decision", "ask", 0, false, false)},
	}
	for _, tc := range cases {
		snap, err := ExecutionSnapshot(tc.base, "current", tc.review)
		fields := map[string]any{"signalCase": tc.name, "signalOutcome": "rejected",
			"signalSignal": "none", "signalLocked": false, "signalConfirmed": false,
			"signalHasFailures": false, "signalFailures": 0}
		if err == nil {
			failures := 0
			if snap.Failures != nil {
				failures = *snap.Failures
			}
			fields["signalOutcome"] = "accepted"
			fields["signalSignal"] = snap.Signal
			fields["signalLocked"] = snap.Locked
			fields["signalConfirmed"] = snap.Confirmed
			fields["signalHasFailures"] = snap.Failures != nil
			fields["signalFailures"] = failures
		}
		r.reset("EvalExecutionSnapshot", fields)
	}
	return r
}

// ---------------------------------------------------------------------------
// Initial scenarios (initial.go, live_initial.go)
// ---------------------------------------------------------------------------

func dispatchTraceInitialRole(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("initial_role", "initial")
	allTiers := map[string]assistantwire.ModelTier{
		"architecture": {Candidates: []assistantwire.TierCandidate{{Launcher: "agy", Model: "gemini-4-neon-xhigh"}}},
		"core":         {Candidates: []assistantwire.TierCandidate{{Launcher: "claude", Model: "seed-model"}}},
		"dev":          {Candidates: []assistantwire.TierCandidate{{Launcher: "claude", Model: "seed-model"}}},
		"review":       {Candidates: []assistantwire.TierCandidate{{Launcher: "agy", Model: "gemini-4-neon-medium"}}},
		"design":       {Candidates: []assistantwire.TierCandidate{{Launcher: "claude", Model: "opus"}}},
		"diagnose":     {Candidates: []assistantwire.TierCandidate{{Launcher: "claude", Model: "seed-model"}}},
	}
	empty := map[string]assistantwire.ModelTier{}
	cases := []struct {
		name, kind, configured string
		tiers                  map[string]assistantwire.ModelTier
	}{
		{"architecture", "architecture", "", allTiers},
		{"complex_plan", "complex_plan", "", allTiers},
		{"plan", "plan", "", allTiers},
		{"research", "research", "", allTiers},
		{"development", "development", "", allTiers},
		{"frontend", "frontend", "", allTiers},
		{"review", "review", "", allTiers},
		{"visual", "visual", "", allTiers},
		{"diagnose", "diagnose", "", allTiers},
		{"configured_match", "development", "dev", allTiers},
		{"configured_mismatch", "development", "review", allTiers},
		{"missing_tier", "plan", "", empty},
		{"empty_candidate", "plan", "", map[string]assistantwire.ModelTier{"core": {Candidates: []assistantwire.TierCandidate{{Launcher: "", Model: ""}}}}},
		{"unknown_kind", "unknown", "", allTiers},
	}
	for _, tc := range cases {
		got := Role(tc.kind, tc.configured, tc.tiers)
		r.reset("EvalRole", map[string]any{"initialKind": "role", "initialCase": tc.name, "initialRoleResult": got})
	}
	return r
}

func dispatchTraceInitialProjection(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("initial_projection", "initial")
	devProfile := func(first, second assistantwire.TierCandidate) *assistantwire.ModelProfile {
		return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{
			"dev": {Candidates: []assistantwire.TierCandidate{first, second}},
		}}
	}
	seed := assistantwire.TierCandidate{Launcher: "claude", Model: "seed-model"}
	astra := assistantwire.TierCandidate{Launcher: "codex", Model: "codex/gpt-6.3-astra", Effort: "medium"}
	solMax := assistantwire.TierCandidate{Launcher: "codex", Model: "ade/gpt-6.2-sol", Effort: "max"}
	archFirst := assistantwire.TierCandidate{Launcher: "agy", Model: "gemini-4-neon-xhigh"}
	reviewFirst := assistantwire.TierCandidate{Launcher: "agy", Model: "gemini-4-neon-medium"}
	profile := func(role string, cs ...assistantwire.TierCandidate) *assistantwire.ModelProfile {
		return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{
			role: {Candidates: cs},
		}}
	}
	emptyProfile := &assistantwire.ModelProfile{ID: "p"}
	type icase struct {
		name    string
		snap    Snapshot
		cfg     Config
		profile *assistantwire.ModelProfile
		err     error
	}
	cases := []icase{
		{"profile_error", Snapshot{Kind: "development"}, Config{}, nil, errors.New("profile failed")},
		{"profile_nil", Snapshot{Kind: "development"}, Config{}, nil, nil},
		{"locked_input", Snapshot{Kind: "development", Locked: true}, Config{}, devProfile(seed, astra), nil},
		{"research_locked_route", Snapshot{Kind: "research"}, Config{}, profile("core", seed), nil},
		{"architecture_two", Snapshot{Kind: "architecture"}, Config{}, profile("architecture", archFirst, astra), nil},
		{"architecture_stale", Snapshot{Kind: "architecture"}, Config{}, profile("architecture", assistantwire.TierCandidate{Launcher: "proxy", Model: "seed"}, astra), nil},
		{"architecture_missing_tier", Snapshot{Kind: "architecture"}, Config{}, emptyProfile, nil},
		{"review_two_sol_max", Snapshot{Kind: "review"}, Config{}, profile("review", reviewFirst, solMax), nil},
		{"review_first_only", Snapshot{Kind: "review"}, Config{}, profile("review", reviewFirst, assistantwire.TierCandidate{Launcher: "codex", Model: "other-model", Effort: "max"}), nil},
		{"review_wrong_first", Snapshot{Kind: "review"}, Config{}, profile("review", assistantwire.TierCandidate{Launcher: "proxy", Model: "seed"}, solMax), nil},
		{"plan_seed_only", Snapshot{Kind: "plan"}, Config{}, profile("core", seed), nil},
		{"plan_seed_astra", Snapshot{Kind: "plan"}, Config{}, profile("core", seed, astra), nil},
		{"plan_seed_sol_max", Snapshot{Kind: "plan"}, Config{}, profile("core", seed, solMax), nil},
		{"dev_second_mismatch", Snapshot{Kind: "development"}, Config{}, devProfile(seed, assistantwire.TierCandidate{Launcher: "codex", Model: "other-model", Effort: "medium"}), nil},
		{"restricted_config_ok", Snapshot{Kind: "development"}, Config{Routes: map[string][]string{"development": {"seed", "astra"}}}, devProfile(seed, astra), nil},
		{"restricted_config_stale", Snapshot{Kind: "development"}, Config{Routes: map[string][]string{"development": {"stale", "stale2"}}}, devProfile(seed, astra), nil},
		{"role_override_conflict", Snapshot{Kind: "development"}, Config{Roles: map[string]string{"seed": "review"}}, devProfile(seed, astra), nil},
		{"design_two", Snapshot{Kind: "visual"}, Config{}, profile("design",
			assistantwire.TierCandidate{Launcher: "a", Model: "m1"}, assistantwire.TierCandidate{Launcher: "b", Model: "m2"}), nil},
		{"diagnose_two", Snapshot{Kind: "diagnose"}, Config{}, profile("diagnose",
			assistantwire.TierCandidate{Launcher: "a", Model: "m1"}, assistantwire.TierCandidate{Launcher: "b", Model: "m2"}), nil},
		{"unknown_kind_locked", Snapshot{Kind: "unknown"}, Config{}, devProfile(seed, astra), nil},
	}
	for _, tc := range cases {
		q := Initial(tc.snap, tc.cfg, tc.profile, tc.err)
		first, second := "none", "none"
		if len(q.Routes) > 0 {
			first = q.Routes[0]
		}
		if len(q.Routes) > 1 {
			second = q.Routes[1]
		}
		if first != "none" && first != "seed" && first != "neon_xhigh" && first != "neon_medium" && first != "neon_high" {
			t.Fatalf("%s: unexpected first route %q", tc.name, first)
		}
		if second != "none" && second != "astra" && second != "sol_max" && second != "opus_5_5" && second != "neon_high" {
			t.Fatalf("%s: unexpected second route %q", tc.name, second)
		}
		r.reset("EvalInitial", map[string]any{
			"initialKind": "initial", "initialCase": tc.name, "initialLocked": q.Locked,
			"initialRouteCount": len(q.Routes), "initialRouteFirst": first, "initialRouteSecond": second,
		})
	}
	return r
}

func dispatchTraceInitialResolve(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("initial_resolve", "initial")
	seed := assistantwire.TierCandidate{Launcher: "claude", Model: "seed-model"}
	astra := assistantwire.TierCandidate{Launcher: "codex", Model: "codex/gpt-6.3-astra", Effort: "medium"}
	solMax := assistantwire.TierCandidate{Launcher: "codex", Model: "ade/gpt-6.2-sol", Effort: "max"}
	prof := func(cs ...assistantwire.TierCandidate) *assistantwire.ModelProfile {
		return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: cs}}}
	}
	prop := func(action, route string) Proposal { return Proposal{Action: action, Route: route} }
	type rcase struct {
		name    string
		q       Snapshot
		p       Proposal
		profile *assistantwire.ModelProfile
	}
	cases := []rcase{
		{"astra_ok", Snapshot{Kind: "development", Routes: []string{"seed", "astra"}}, prop("route", "astra"), prof(seed, astra)},
		{"sol_max_ok", Snapshot{Kind: "development", Routes: []string{"seed", "sol_max"}}, prop("route", "sol_max"), prof(seed, solMax)},
		{"seed_ok", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("route", "seed"), prof(seed, astra)},
		{"profile_nil", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("route", "seed"), nil},
		{"action_not_route", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("retry", ""), prof(seed)},
		{"route_empty", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("route", ""), prof(seed)},
		{"locked", Snapshot{Kind: "development", Routes: []string{"seed"}, Locked: true}, prop("route", "seed"), prof(seed)},
		{"role_empty", Snapshot{Kind: "unknown", Routes: []string{"seed"}}, prop("route", "seed"), prof(seed)},
		{"route_not_allowed", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("route", "astra"), prof(seed, astra)},
		{"index_out_of_list", Snapshot{Kind: "development", Routes: []string{"seed", "astra"}}, prop("route", "astra"), prof(seed)},
		{"empty_candidate", Snapshot{Kind: "development", Routes: []string{"seed"}}, prop("route", "seed"), prof(assistantwire.TierCandidate{})},
	}
	for _, tc := range cases {
		role, route, _, model, effort, err := ResolveInitialRoute(tc.q, tc.p, tc.profile)
		fields := map[string]any{"initialKind": "resolve", "initialCase": tc.name,
			"initialResolveOutcome": "rejected", "initialResolveRole": "none",
			"initialResolveRoute": "none", "initialResolveModel": "none", "initialResolveEffort": "none"}
		if err == nil {
			fields["initialResolveOutcome"] = "ok"
			fields["initialResolveRole"] = role
			fields["initialResolveRoute"] = route
			fields["initialResolveModel"] = model
			fields["initialResolveEffort"] = effort
		}
		r.reset("EvalResolveInitialRoute", fields)
	}
	return r
}

func dispatchTraceInitialGuardPermit(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("initial_guard_permit", "initial")
	guard := []struct {
		name                         string
		firstTry, retry, reconnect   bool
		handoffID, reuseTodo, todoID string
	}{
		{"first_try_ok", true, false, false, "", "", "todo-1"},
		{"all_clear", true, false, false, "", "", "todo-2"},
		{"not_first_try", false, false, false, "", "", "todo-1"},
		{"retry", true, true, false, "", "", "todo-1"},
		{"reconnect", true, false, true, "", "", "todo-1"},
		{"handoff", true, false, false, "op-1", "", "todo-1"},
		{"reuse", true, false, false, "", "todo-2", "todo-1"},
		{"todo_empty", true, false, false, "", "", ""},
	}
	for _, tc := range guard {
		got := StartObserveGuard(tc.firstTry, tc.retry, tc.reconnect, tc.handoffID, tc.reuseTodo, tc.todoID)
		r.reset("EvalStartObserveGuard", map[string]any{"initialKind": "guard", "initialCase": tc.name, "initialGuardResult": got})
	}
	permits := []struct {
		name string
		q    Snapshot
	}{
		{"unlocked_dev", Snapshot{Kind: "development", Attempt: "attempt"}},
		{"all_good", Snapshot{Kind: "complex_plan", Attempt: "attempt"}},
		{"locked", Snapshot{Kind: "development", Locked: true, Attempt: "attempt"}},
		{"kind_unknown", Snapshot{Kind: "unknown", Attempt: "attempt"}},
		{"kind_empty", Snapshot{Kind: "", Attempt: "attempt"}},
	}
	for _, tc := range permits {
		gate := InitialPermit(context.Background(), tc.q)
		lease := "none"
		if gate.Lease == "attempt" {
			lease = "attempt"
		}
		r.reset("EvalInitialPermit", map[string]any{
			"initialKind": "permit", "initialCase": tc.name,
			"initialPermitAuthorized": gate.Authorized, "initialPermitBudget": gate.Budget,
			"initialPermitLease": lease,
		})
	}
	return r
}

// ---------------------------------------------------------------------------
// Execute scenarios (execute.go)
// ---------------------------------------------------------------------------

func executeTraceState(kind, caseName, outcome, mid, sid string, needsRecover, unavailable bool) map[string]any {
	return map[string]any{
		"executeKind": kind, "executeCase": caseName, "executeOutcome": outcome,
		"executeTargetMachine": mid, "executeTargetSession": sid,
		"executeNeedsRecover": needsRecover, "executeUnavailable": unavailable,
	}
}

func dispatchTraceExecuteHandoffTarget(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("execute_handoff_target", "execute")
	valid := &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetMachine: "box", TargetSession: "next"}
	cases := []struct {
		name string
		h    *assistantwire.TodoContextHandoff
		err  error
	}{
		{"accepted_ok", valid, nil},
		{"nil_handoff", nil, nil},
		{"err", valid, errors.New("handoff transport failed")},
		{"status_not_accepted", &assistantwire.TodoContextHandoff{DeliveryStatus: "unknown", TargetMachine: "box", TargetSession: "next"}, nil},
		{"target_session_empty", &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetMachine: "box"}, nil},
		{"target_machine_empty", &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetSession: "next"}, nil},
	}
	for _, tc := range cases {
		mid, sid, err := HandoffTarget(tc.h, tc.err)
		outcome, tm, ts := "rejected", "none", "none"
		switch {
		case err == nil:
			outcome = "accepted"
			if mid == "box" {
				tm = "box"
			}
			if sid == "next" {
				ts = "next"
			}
		case !errors.Is(err, ErrRejected):
			outcome = "error"
		}
		r.reset("EvalHandoffTarget", executeTraceState("handofftarget", tc.name, outcome, tm, ts, false, false))
	}
	return r
}

func dispatchTraceExecuteNeedsRecover(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("execute_needs_recover", "execute")
	check := func(context.Context) error { return nil }
	h := &assistantwire.TodoContextHandoff{DeliveryStatus: "unknown", TargetSession: "next"}
	cases := []struct {
		name  string
		check func(context.Context) error
		claim bool
		h     *assistantwire.TodoContextHandoff
	}{
		{"needs", check, true, h},
		{"nil_dispatch_check", nil, true, h},
		{"claim_false", check, false, h},
		{"nil_handoff", check, true, nil},
		{"accepted", check, true, &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetSession: "next"}},
		{"empty_target", check, true, &assistantwire.TodoContextHandoff{DeliveryStatus: "unknown"}},
	}
	for _, tc := range cases {
		got := NeedsRecover(tc.check, tc.claim, tc.h)
		r.reset("EvalNeedsRecover", executeTraceState("needsrecover", tc.name, "none", "none", "none", got, false))
	}
	return r
}

func dispatchTraceExecuteRecovered(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("execute_recovered", "execute")
	existing := &assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", TargetMachine: "box", TargetSession: "next"}
	found := &assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", DeliveryStatus: "accepted", TargetMachine: "box", TargetSession: "next"}
	type recCase struct {
		name  string
		store any
		get   func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error)
	}
	cases := []recCase{
		{"recovered_ok", newDispatchTraceStore(), func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) { return found, nil }},
		{"recover_error", &dispatchTraceStore{recoverErr: errors.New("recover failed")}, func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) { return found, nil }},
		{"get_error", newDispatchTraceStore(), func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) {
			return nil, errors.New("read failed")
		}},
		{"get_nil", newDispatchTraceStore(), func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) { return nil, nil }},
		{"store_missing_interface", struct{}{}, func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) { return found, nil }},
	}
	for _, tc := range cases {
		got, unavailable, err := RecoveredHandoff(t.Context(), tc.store, existing, tc.get, "todo-1", "op-1")
		outcome := "rejected"
		if err == nil && got != nil && !unavailable {
			outcome = "recovered"
		} else if err != nil && !unavailable {
			outcome = "error"
		}
		r.reset("EvalRecoveredHandoff", executeTraceState("recovered", tc.name, outcome, "none", "none", false, unavailable))
	}
	return r
}

func dispatchTraceExecuteReserve(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("execute_reserve", "execute")
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	baseHandoff := func(brief string) assistantwire.TodoContextHandoff {
		return assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", SourceMachine: "box", SourceSession: "agent01", BriefRevision: brief}
	}
	checkOK := func(context.Context) error { return nil }
	checkErr := func(context.Context) error { return errors.New("check failed") }
	type rcase struct {
		name   string
		store  any
		h      assistantwire.TodoContextHandoff
		check  func(context.Context) error
		runNil bool
	}
	cases := []rcase{
		{"reserve_ok", newDispatchTraceStore(), baseHandoff("rev"), checkOK, false},
		{"no_interface", dispatchTraceBareSettingStore{}, baseHandoff("rev"), checkOK, false},
		{"check_nil", newDispatchTraceStore(), baseHandoff("rev"), nil, false},
		{"brief_empty", newDispatchTraceStore(), baseHandoff(""), checkOK, false},
		{"run_nil", newDispatchTraceStore(), baseHandoff("rev"), checkOK, true},
		{"requirements_err", func() *dispatchTraceStore {
			s := newDispatchTraceStore()
			s.requirementsErr = errors.New("requirements failed")
			return s
		}(), baseHandoff("rev"), checkOK, false},
		{"check_err", newDispatchTraceStore(), baseHandoff("rev"), checkErr, false},
	}
	for _, tc := range cases {
		store := tc.store
		read := func(context.Context, string) (*db.TodoRun, error) {
			if tc.runNil {
				return nil, nil
			}
			r := run
			return &r, nil
		}
		ss, ok := store.(reworkescalation.SettingStore)
		if !ok {
			ss = dispatchTraceBareSettingStore{}
		}
		exec := NewExecutor(nil, ss, read, func(context.Context) (string, error) { return `{"mode":"off"}`, nil },
			func(context.Context) (*assistantwire.ModelProfile, error) { return nil, nil },
			func(context.Context, string) (*db.ModelRoutingRow, error) { return nil, nil },
			func(string, string, string) ([]string, bool) { return nil, false },
			func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error) {
				return "", "", nil
			})
		_, err := exec.Reserve(t.Context(), tc.h, tc.check)
		outcome := "accepted"
		switch {
		case err == nil:
			outcome = "accepted"
		case errors.Is(err, ErrRejected):
			outcome = "rejected"
		default:
			outcome = "error"
		}
		r.reset("EvalReserve", executeTraceState("reserve", tc.name, outcome, "none", "none", false, false))
	}
	return r
}

type dispatchTraceAdvice func(Snapshot) ([]byte, error)

func (a dispatchTraceAdvice) DispatchPolicyAdvice(_ context.Context, raw json.RawMessage) (proto.ToolResult, bool) {
	var q Snapshot
	if err := json.Unmarshal(raw, &q); err != nil {
		return proto.ToolResult{}, false
	}
	b, err := a(q)
	if err != nil {
		return proto.ToolResult{IsError: true}, true
	}
	return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}, true
}

func dispatchTraceEvaluateProposal(q Snapshot, action, route string) []byte {
	b, _ := json.Marshal(Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: action, Route: route, Reason: "reason"})
	return b
}

func dispatchTraceExecuteEvaluate(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("execute_evaluate", "execute")
	n := func(v int) *int { return &v }
	profile := &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{
			{Launcher: "claude", Model: "seed-model"},
			{Launcher: "codex", Model: "codex/gpt-6.3-astra", Effort: "medium"},
		}},
	}}
	const (
		liveWaitRaw    = `{"mode":"live","provider":"dispatch-policy","projects":["p"],"wait":true}`
		liveHandoffRaw = `{"mode":"live","provider":"dispatch-policy","projects":["p"],"handoff":true}`
		shadowRaw      = `{"mode":"shadow","provider":"dispatch-policy"}`
	)
	liveSnapshot := func() (Snapshot, *dispatchTraceStore) {
		store := newDispatchTraceStore()
		store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Title: "title", Notes: "notes", Project: "p"}}
		material, err := visual.ReadDecisionSnapshot(t.Context(), store, "todo-1")
		if err != nil || material.Todo() == nil {
			t.Fatalf("material snapshot: %v", err)
		}
		q := WithActionKey(Snapshot{
			Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1",
			Requirements: material.Revision(), Policy: "v1", Phase: "execution",
			Kind: "development", Signal: "external", Routes: []string{"seed", "astra"},
			Current: "seed", Trigger: "event", Failure: "",
		})
		return q, store
	}
	handoffSnapshot := func() (Snapshot, *dispatchTraceStore) {
		q, store := liveSnapshot()
		q.Signal = "quality"
		q.Failure = "failure"
		q.Failures = n(2)
		q = WithActionKey(q)
		return q, store
	}
	newExecutor := func(store *dispatchTraceStore, ext any, mode func(context.Context) (string, error),
		prof func(context.Context) (*assistantwire.ModelProfile, error),
		routing func(context.Context, string) (*db.ModelRoutingRow, error),
		handoff func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error),
	) *Executor {
		return NewExecutor(ext, store,
			func(context.Context, string) (*db.TodoRun, error) { run := store.todoRun; return &run, nil },
			mode, prof, routing,
			func(string, string, string) ([]string, bool) { return []string{"criterion"}, true },
			handoff)
	}
	defaultRouting := func() func(context.Context, string) (*db.ModelRoutingRow, error) {
		return func(context.Context, string) (*db.ModelRoutingRow, error) {
			return &db.ModelRoutingRow{Active: true, SessionID: "agent01", ProfileID: "p1", Tier: "dev",
				Candidate: 0, Of: 2, Launcher: "claude", Model: "seed-model", Effort: ""}, nil
		}
	}
	emit := func(name string, err error, lease *Lease) {
		used := false
		if lease != nil {
			lease.mu.Lock()
			used = len(lease.used) > 0
			lease.mu.Unlock()
		}
		outcome := "rejected"
		switch {
		case err == nil && used:
			outcome = "committed"
		case err == nil && !used:
			outcome = "shadow_skipped"
		case err != nil && used:
			outcome = "run_error"
		}
		r.reset("EvalEvaluate", executeTraceState("evaluate", name, outcome, "none", "none", false, false))
	}

	// Shadow advice and shadow keep.
	qShadow, storeShadow := liveSnapshot()
	storeShadow.modeRaw = shadowRaw
	extWait := dispatchTraceAdvice(func(q Snapshot) ([]byte, error) { return dispatchTraceEvaluateProposal(q, "wait", ""), nil })
	extKeep := dispatchTraceAdvice(func(q Snapshot) ([]byte, error) { return dispatchTraceEvaluateProposal(q, "keep", ""), nil })
	shadowExec := Observation(qShadow, "box", "agent01")
	shadowExec.snapshot = qShadow
	modeShadow := func(context.Context) (string, error) { return shadowRaw, nil }
	prof := func(context.Context) (*assistantwire.ModelProfile, error) { return profile, nil }
	for _, tc := range []struct {
		name string
		ext  any
	}{{"shadow_advice_ok", extWait}, {"shadow_keep_ok", extKeep}} {
		exec := newExecutor(storeShadow, tc.ext, modeShadow, prof, defaultRouting(), nil)
		_, err := exec.Evaluate(t.Context(), shadowExec, shadowRaw, nil)
		emit(tc.name, err, nil)
	}

	// Pre-gate rejections.
	rejectSetup := func(name string) (Snapshot, *dispatchTraceStore, string, any, *Executor) {
		q, store := liveSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		raw := liveWaitRaw
		ext := extWait
		exec := newExecutor(store, ext, func(context.Context) (string, error) { return raw, nil }, prof, defaultRouting(), nil)
		return q, store, raw, ext, exec
	}
	preGate := []struct {
		name string
		run  func() error
	}{
		{"config_bad", func() error {
			q, store, raw, ext, exec := rejectSetup("config_bad")
			_ = raw
			exec.getDispatchMode = func(context.Context) (string, error) { return "not-json", nil }
			_, err := exec.Evaluate(t.Context(), Observation(q, "box", "agent01"), "not-json", nil)
			_ = store
			_ = ext
			return err
		}},
		{"config_off", func() error {
			q, _, _, _, exec := rejectSetup("config_off")
			_, err := exec.Evaluate(t.Context(), Observation(q, "box", "agent01"), `{"mode":"off"}`, nil)
			return err
		}},
		{"live_not_isolated", func() error {
			q, _, raw, _, exec := rejectSetup("live_not_isolated")
			_, err := exec.Evaluate(t.Context(), Observation(q, "box", "agent01"), raw, nil)
			return err
		}},
		{"phase_not_execution", func() error {
			q, _, raw, _, exec := rejectSetup("phase_not_execution")
			q.Phase = "initial"
			q = WithActionKey(q)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"policy_not_v1", func() error {
			q, _, raw, _, exec := rejectSetup("policy_not_v1")
			q.Policy = "v2"
			q = WithActionKey(q)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"key_mismatch", func() error {
			q, _, raw, _, exec := rejectSetup("key_mismatch")
			q.Key = "bad"
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"profile_nil", func() error {
			q, store, raw, ext, _ := rejectSetup("profile_nil")
			_ = store
			_ = ext
			exec := newExecutor(store, extWait, func(context.Context) (string, error) { return raw, nil },
				func(context.Context) (*assistantwire.ModelProfile, error) { return nil, nil }, defaultRouting(), nil)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"routes_mismatch", func() error {
			q, _, raw, _, exec := rejectSetup("routes_mismatch")
			q.Routes = []string{"seed"}
			q = WithActionKey(q)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"advice_error", func() error {
			q, _, raw, _, exec := rejectSetup("advice_error")
			exec.ext = dispatchTraceAdvice(func(Snapshot) ([]byte, error) { return nil, errors.New("advice failed") })
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"lease_nil", func() error {
			q, _, raw, _, exec := rejectSetup("lease_nil")
			x := Observation(q, "box", "agent01")
			x.isolated = true
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"session_empty", func() error {
			q, _, raw, _, exec := rejectSetup("session_empty")
			gate := leaseTraceGate(q, Digest("box", "agent01", q.Attempt), false)
			x := Observation(q, "box", "")
			x.isolated = true
			x.gate = gate
			x.lease = NewLease(gate.Lease, q.Revision, q.Requirements)
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"machine_empty", func() error {
			q, _, raw, _, exec := rejectSetup("machine_empty")
			gate := leaseTraceGate(q, Digest("box", "agent01", q.Attempt), false)
			x := Observation(q, "", "agent01")
			x.isolated = true
			x.gate = gate
			x.lease = NewLease(gate.Lease, q.Revision, q.Requirements)
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"gate_lease_mismatch", func() error {
			q, _, raw, _, exec := rejectSetup("gate_lease_mismatch")
			gate := leaseTraceGate(q, Digest("box", "agent01", q.Attempt), false)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			x.gate = gate
			x.lease = NewLease("other", q.Revision, q.Requirements)
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
		{"ladder_load_error", func() error {
			q, store, raw, _, exec := rejectSetup("ladder_load_error")
			store.reworkErr = errors.New("settings failed")
			gate := leaseTraceGate(q, Digest("box", "agent01", q.Attempt), false)
			x := Observation(q, "box", "agent01")
			x.isolated = true
			x.gate = gate
			x.lease = NewLease(gate.Lease, q.Revision, q.Requirements)
			_, err := exec.Evaluate(t.Context(), x, raw, nil)
			return err
		}},
	}
	for _, tc := range preGate {
		err := tc.run()
		emit(tc.name, err, nil)
	}

	// Live ordinary wait commit.
	liveExec := func(q Snapshot, store *dispatchTraceStore, raw string, g Gate, lease *Lease, ordinary Commit,
		handoff func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error),
		mode func(context.Context) (string, error), profFn func(context.Context) (*assistantwire.ModelProfile, error),
		routing func(context.Context, string) (*db.ModelRoutingRow, error),
	) (Proposal, error) {
		ext := dispatchTraceAdvice(func(qq Snapshot) ([]byte, error) {
			if qq.Signal == "quality" {
				return dispatchTraceEvaluateProposal(qq, "handoff", "astra"), nil
			}
			return dispatchTraceEvaluateProposal(qq, "wait", ""), nil
		})
		exec := newExecutor(store, ext, mode, profFn, routing, handoff)
		x := Execution{snapshot: q, gate: g, lease: lease, machine: "box", session: "agent01", isolated: true}
		return exec.Evaluate(t.Context(), x, raw, ordinary)
	}
	gateLease := Digest("box", "agent01", "1.1")
	ordinaryMode := func(context.Context) (string, error) { return liveWaitRaw, nil }
	ordinary := func(context.Context, Snapshot, Proposal, Gate, string) error { return nil }
	{
		q, store := liveSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := Gate{Mode: "live", Route: true, Wait: true, Handoff: false, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		_, err := liveExec(q, store, liveWaitRaw, g, lease, ordinary, nil, ordinaryMode, prof, defaultRouting())
		emit("live_ordinary_committed", err, lease)
	}
	{
		q, store := liveSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := Gate{Mode: "live", Route: true, Wait: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		_, err := liveExec(q, store, liveWaitRaw, g, lease, nil, nil, ordinaryMode, prof, defaultRouting())
		emit("live_ordinary_missing_rejected", err, lease)
	}
	{
		q, store := liveSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := Gate{Mode: "live", Route: true, Wait: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		mode := func(context.Context) (string, error) { return liveHandoffRaw, nil }
		_, err := liveExec(q, store, liveWaitRaw, g, lease, ordinary, nil, mode, prof, defaultRouting())
		emit("live_mode_changed_rejected", err, lease)
	}
	{
		q, store := liveSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		done := time.Now()
		store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Title: "title", Project: "p", DoneAt: &done}}
		g := Gate{Mode: "live", Route: true, Wait: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		_, err := liveExec(q, store, liveWaitRaw, g, lease, ordinary, nil, ordinaryMode, prof, defaultRouting())
		emit("live_brief_invalid_rejected", err, lease)
	}
	// Live handoff commit and rejections.
	handoffGate := func(q Snapshot) Gate {
		return Gate{Mode: "live", Route: true, Wait: false, Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
	}
	handoffOK := func(ctx context.Context, _ string, _ string, _ assistantwire.TierCandidate, _ string, check func(context.Context) error) (string, string, error) {
		if check != nil {
			if err := check(ctx); err != nil {
				return "", "", err
			}
		}
		return "box", "next-session", nil
	}
	{
		q, store := handoffSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := handoffGate(q)
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		_, err := liveExec(q, store, liveHandoffRaw, g, lease, nil, handoffOK, func(context.Context) (string, error) { return liveHandoffRaw, nil }, prof, defaultRouting())
		emit("live_handoff_ok_committed", err, lease)
	}
	{
		q, store := handoffSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := handoffGate(q)
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		calls := 0
		profFn := func(context.Context) (*assistantwire.ModelProfile, error) {
			calls++
			if calls == 1 {
				return profile, nil
			}
			other := *profile
			other.ID = "p2"
			return &other, nil
		}
		_, err := liveExec(q, store, liveHandoffRaw, g, lease, nil, handoffOK, func(context.Context) (string, error) { return liveHandoffRaw, nil }, profFn, defaultRouting())
		emit("live_handoff_profile_changed_rejected", err, lease)
	}
	{
		q, store := handoffSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := handoffGate(q)
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		routing := func(context.Context, string) (*db.ModelRoutingRow, error) {
			return &db.ModelRoutingRow{Active: true, SessionID: "other", ProfileID: "p1", Tier: "dev", Candidate: 0, Of: 2, Launcher: "claude", Model: "seed-model"}, nil
		}
		_, err := liveExec(q, store, liveHandoffRaw, g, lease, nil, handoffOK, func(context.Context) (string, error) { return liveHandoffRaw, nil }, prof, routing)
		emit("live_handoff_routing_mismatch_rejected", err, lease)
	}
	{
		q, store := handoffSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := handoffGate(q)
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		routing := func(context.Context, string) (*db.ModelRoutingRow, error) {
			return &db.ModelRoutingRow{Active: true, SessionID: "agent01", ProfileID: "p1", Tier: "dev", Candidate: 0, Of: 2, Launcher: "wrong", Model: "seed-model"}, nil
		}
		_, err := liveExec(q, store, liveHandoffRaw, g, lease, nil, handoffOK, func(context.Context) (string, error) { return liveHandoffRaw, nil }, prof, routing)
		emit("live_handoff_list_mismatch_rejected", err, lease)
	}
	{
		q, store := handoffSnapshot()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(`{"enabled":true}`)
		g := handoffGate(q)
		lease := NewLease(gateLease, q.Revision, q.Requirements)
		modeCalls := 0
		mode := func(context.Context) (string, error) {
			modeCalls++
			if modeCalls == 1 {
				return liveHandoffRaw, nil
			}
			return `{"mode":"off"}`, nil
		}
		_, err := liveExec(q, store, liveHandoffRaw, g, lease, nil, handoffOK, mode, prof, defaultRouting())
		emit("live_handoff_check_changed_rejected", err, lease)
	}
	return r
}

// ---------------------------------------------------------------------------
// Rework scenarios (rework.go, samples.go)
// ---------------------------------------------------------------------------

func reworkTraceState(kind, caseName string, count int, foldVerdict, foldKind, ladderAction string, handled, qualityAccepted bool, qualityCount int, proposal string, qualityNext, retryDelivery bool) map[string]any {
	qo := "none"
	if qualityAccepted {
		qo = "accepted"
	} else if kind == "quality" {
		qo = "rejected"
	}
	return map[string]any{
		"reworkKind": kind, "reworkCase": caseName, "reworkCount": count,
		"reworkFoldVerdict": foldVerdict, "reworkFoldKind": foldKind,
		"reworkLadderAction": ladderAction, "reworkLadderHandled": handled,
		"reworkQualityOutcome": qo, "reworkQualityCount": qualityCount,
		"reworkQualityProposal": proposal, "reworkQualityNext": qualityNext,
		"reworkRetryDelivery": retryDelivery,
	}
}

func dispatchTraceReworkKeep(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rework_keep", "rework")
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reopen := base.Add(24 * time.Hour)
	type row struct {
		at        time.Time
		verdict   string
		kind      string
		userCheck bool
	}
	read := func(rows []row) func(int) (time.Time, string, string, bool) {
		return func(i int) (time.Time, string, string, bool) {
			return rows[i].at, rows[i].verdict, rows[i].kind, rows[i].userCheck
		}
	}
	reviews := []row{
		{base.Add(time.Hour), "rework", "repeated_error", false},
		{base.Add(2 * time.Hour), "rework", "external_input", false},
		{base.Add(3 * time.Hour), "accepted", "", false},
		{reopen.Add(time.Hour), "rework", "repeated_error", false},
		{reopen.Add(2 * time.Hour), "rework", "external_input", false},
		{reopen.Add(3 * time.Hour), "rework", "substantive_new", false},
	}
	type kcase struct {
		name     string
		reopened *time.Time
		rows     []row
	}
	userCheckRows := []row{
		{base, "rework", "repeated_error", false},
		{base, "accepted", "", true},
		{base, "rework", "low_roi_edge", false},
		{base, "accepted", "", false},
		{base, "rework", "repeated_error", false},
	}
	cancelledRows := append([]row(nil), userCheckRows...)
	cancelledRows[3].verdict = "cancelled"
	cases := []kcase{
		{"two_new_cycle", &reopen, reviews},
		{"without_reopen_window", nil, reviews},
		{"pure_external", nil, []row{{base, "rework", "external_input", false}, {base, "rework", "external_input", false}, {base, "rework", "external_input", false}}},
		{"user_check_continues", nil, userCheckRows},
		{"cancelled_stops", nil, cancelledRows},
		{"pre_reopen_only", &reopen, []row{{base, "rework", "repeated_error", false}, {base, "rework", "low_roi_edge", false}}},
		{"all_reworks_three", nil, []row{{base, "rework", "repeated_error", false}, {base, "rework", "low_roi_edge", false}, {base, "rework", "repeated_error", false}}},
		{"empty_ledger", nil, nil},
	}
	for _, tc := range cases {
		got := KeepReworkRounds(tc.reopened, len(tc.rows), read(tc.rows))
		r.reset("EvalKeepReworkRounds", reworkTraceState("keep", tc.name, got, "none", "none", "none", false, false, 0, "none", false, false))
	}
	return r
}

func dispatchTraceReworkLadder(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rework_ladder_history", "rework")
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reopen := base.Add(24 * time.Hour)
	type lcase struct {
		name     string
		reopened *time.Time
		reviews  []ReworkReview
	}
	cases := []lcase{
		{"pre_reopen_folded", &reopen, []ReworkReview{
			NewReworkReview("rework", "repeated_error", false, 1, base.Add(time.Hour), nil),
			NewReworkReview("rework", "repeated_error", false, 2, reopen.Add(time.Hour), nil),
		}},
		{"no_anchor_passthrough", nil, []ReworkReview{
			NewReworkReview("rework", "repeated_error", false, 1, base.Add(time.Hour), nil),
		}},
		{"quality_defect_marked", nil, []ReworkReview{
			NewReworkReview("rework", "substantive_new", true, 1, base.Add(time.Hour), nil),
		}},
		{"external_input_kept", nil, []ReworkReview{
			NewReworkReview("rework", "external_input", false, 1, base.Add(time.Hour), nil),
		}},
	}
	for _, tc := range cases {
		vs, ks := LadderHistory(func(i int) ReworkReview { return tc.reviews[i] }, len(tc.reviews), tc.reopened)
		verdict, kind := "none", "none"
		if len(vs) > 0 {
			verdict = vs[0]
			kind = ks[0]
			if kind == "" && tc.name != "pre_reopen_folded" {
				t.Fatalf("%s: unexpected empty kind", tc.name)
			}
		}
		if verdict == "" {
			verdict = "none"
		}
		if kind != "" && kind != "repeated_error" && kind != "quality_defect" && kind != "external_input" {
			t.Fatalf("%s: unexpected ladder kind %q", tc.name, kind)
		}
		r.reset("EvalLadderHistory", reworkTraceState("ladder", tc.name, 0, verdict, kind, "none", false, false, 0, "none", false, false))
	}
	return r
}

func dispatchTraceReworkQuality(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rework_quality", "rework")
	at := func(sec int64) time.Time { return time.Unix(sec, 0) }
	checks := func(evidence string) []assistantwire.ReviewCheck {
		return []assistantwire.ReviewCheck{{Criterion: "criterion", Evidence: evidence, Met: false}}
	}
	type qcase struct {
		name string
		n    int
		read func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck)
	}
	reworkChecks := func(n int) func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "quality_defect", i + 1, at(int64(i + 1)), checks("defect-" + string(rune('a'+i)))
		}
	}
	missingIdentity := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, at(int64(i + 1)), nil
	}
	cases := []qcase{
		{"count1_retry", 1, reworkChecks(1)},
		{"count2_handoff", 2, reworkChecks(2)},
		{"count3_keep", 3, reworkChecks(3)},
		{"missing_identity", 2, missingIdentity},
		{"round_not_positive", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "quality_defect", 0, at(1), checks("defect")
		}},
		{"not_quality_defect", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "external_input", 1, at(1), checks("defect")
		}},
		{"incomplete_nonquality", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "substantive_new", 1, at(1), nil
		}},
		{"acceptance_resets", 2, func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			if i == 0 {
				return "accepted", "", 0, at(1), nil
			}
			return "rework", "quality_defect", 1, at(2), checks("defect")
		}},
	}
	for _, tc := range cases {
		store := newDispatchTraceStore()
		store.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}`
		_, _, err := Quality(t.Context(), store, "todo-1", "p", tc.n, tc.read)
		count, proposal, published := 0, "none", false
		for key, raw := range store.settings {
			if !strings.HasPrefix(key, "assistant.dispatch_sample.") {
				continue
			}
			var sample assistantwire.DispatchSample
			if json.Unmarshal(raw, &sample) != nil {
				t.Fatalf("%s: bad published sample", tc.name)
			}
			published = true
			if sample.Count != nil {
				count = *sample.Count
			}
			proposal = sample.Proposal
		}
		if published && err != nil {
			t.Fatalf("%s: published sample with error %v", tc.name, err)
		}
		if proposal != "retry" && proposal != "handoff" && proposal != "keep" && proposal != "none" {
			t.Fatalf("%s: unexpected proposal %q", tc.name, proposal)
		}
		r.reset("EvalQuality", reworkTraceState("quality", tc.name, 0, "none", "none", "none", false, published, count, proposal, false, false))
	}
	return r
}

func dispatchTraceReworkQualityNext(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rework_quality_next", "rework")
	store := newDispatchTraceStore()
	store.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}`
	read := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{
			{Criterion: "criterion", Evidence: "defect-" + string(rune('a'+i)), Met: false},
		}
	}
	ctx, _, err := Quality(t.Context(), store, "todo-1", "p", 2, read)
	if err != nil {
		t.Fatalf("quality setup: %v", err)
	}
	cases := []struct {
		name   string
		ctx    context.Context
		todo   string
		action string
		index  int
		count  int
	}{
		{"next_true", ctx, "todo-1", "next", 1, 2},
		{"wrong_action", ctx, "todo-1", "retry", 1, 2},
		{"wrong_count", ctx, "todo-1", "next", 1, 1},
		{"missing_ctx", t.Context(), "todo-1", "next", 1, 2},
		{"wrong_todo", ctx, "todo-2", "next", 1, 2},
	}
	for _, tc := range cases {
		got := QualityNext(tc.ctx, tc.todo, tc.action, tc.index, tc.count)
		r.reset("EvalQualityNext", reworkTraceState("qualitynext", tc.name, 0, "none", "none", "none", false, false, 0, "none", got, false))
	}
	return r
}

type dispatchTraceEscalateDeps struct {
	of, candidate int
	handoffErr    error
	handoffs      int
	handoffAction string
	handoffIndex  int
	ownerCalls    int
}

func (d *dispatchTraceEscalateDeps) ReworkRouting(context.Context, string) (*db.ModelRoutingRow, error) {
	return &db.ModelRoutingRow{Tier: "dev", Candidate: d.candidate, Of: d.of, Launcher: "fast", Model: "m0"}, nil
}
func (d *dispatchTraceEscalateDeps) ReworkProfile(context.Context) (*assistantwire.ModelProfile, error) {
	return &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{
		{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"},
	}}}}, nil
}
func (d *dispatchTraceEscalateDeps) ReworkHandoff(_ context.Context, _, _, _, _, _, _, _, action string, nextIndex int, _ int) error {
	d.handoffs++
	d.handoffAction = action
	d.handoffIndex = nextIndex
	return d.handoffErr
}
func (d *dispatchTraceEscalateDeps) ReworkEmit(context.Context, map[string]any) {}
func (d *dispatchTraceEscalateDeps) ReworkOwner(context.Context, string, string) error {
	d.ownerCalls++
	return nil
}

func dispatchTraceReworkEscalate(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rework_escalate", "rework")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reopened := now
	reviews := []ReworkReview{
		NewReworkReview("rework", "repeated_error", false, 1, now.Add(-48*time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 2, now.Add(-24*time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 3, now, nil),
	}
	read := func(i int) ReworkReview { return reviews[i] }
	threeReviews := []ReworkReview{
		NewReworkReview("rework", "repeated_error", false, 1, now.Add(-2*time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 2, now.Add(-time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 3, now, nil),
	}
	readThree := func(i int) ReworkReview { return threeReviews[i] }
	type ecase struct {
		name      string
		config    string
		reopened  *time.Time
		n         int
		read      func(int) ReworkReview
		deps      *dispatchTraceEscalateDeps
		fromRetry bool
	}
	cases := []ecase{
		{"next_after_reopen", `{"enabled":true,"ladders":{"dev":["next","stay"]}}`, &reopened, 3, read, &dispatchTraceEscalateDeps{of: 2, candidate: 0}, false},
		{"disabled", `{"enabled":false}`, &reopened, 3, read, &dispatchTraceEscalateDeps{of: 2, candidate: 0}, false},
		{"retry_cell_no_identity", `{"enabled":true,"ladders":{"dev":["retry","next"]}}`, nil, 1, func(int) ReworkReview { return reviews[2] }, &dispatchTraceEscalateDeps{of: 2, candidate: 0}, false},
		{"retry_context_set", `{"enabled":true,"ladders":{"dev":["retry","next"]}}`, nil, 1, func(int) ReworkReview { return reviews[2] }, &dispatchTraceEscalateDeps{of: 2, candidate: 0}, true},
		{"stay_third", `{"enabled":true,"ladders":{"dev":["retry","next","stay"]}}`, nil, 3, readThree, &dispatchTraceEscalateDeps{of: 2, candidate: 0}, false},
		{"owner_top", `{"enabled":true,"ladders":{"dev":["retry","next","stay"]},"top_action":"owner"}`, nil, 2, readThree, &dispatchTraceEscalateDeps{of: 1, candidate: 0}, false},
		{"handoff_error", `{"enabled":true,"ladders":{"dev":["next","stay"]}}`, &reopened, 3, read, &dispatchTraceEscalateDeps{of: 2, candidate: 0, handoffErr: errors.New("offline")}, false},
	}
	for _, tc := range cases {
		store := newDispatchTraceStore()
		store.reworkFound = true
		store.reworkRaw = json.RawMessage(tc.config)
		store.usageEnabled = true
		ctx := t.Context()
		if tc.fromRetry {
			store.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}`
			qread := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
				return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{
					{Criterion: "criterion", Evidence: "defect", Met: false},
				}
			}
			qctx, _, err := Quality(ctx, store, "t1", "proj", 1, qread)
			if err != nil {
				t.Fatalf("%s: quality ctx: %v", tc.name, err)
			}
			ctx = qctx
		}
		before := len(store.bindings)
		action, done, retryCtx := ReworkEscalate(ctx, store, tc.deps, "t1", "proj", tc.reopened, tc.n, tc.read, "repeated_error", "fix", false, func(string, ...any) {})
		RetrySent(retryCtx, store, "t1", "box", "agent01")
		delivery := len(store.bindings) > before
		r.reset("EvalEscalate", reworkTraceState("escalate", tc.name, 0, "none", "none", action, done, false, 0, "none", false, delivery))
	}
	return r
}

// ---------------------------------------------------------------------------
// Wait scenarios (waits.go WaitStore, background_park.go BuildBackgroundPark)
// ---------------------------------------------------------------------------

type dispatchTraceWaitRecord struct {
	Key   string    `json:"key"`
	Stamp time.Time `json:"stamp"`
	Hit   bool      `json:"hit"`
}

const dispatchTraceWaitKey = "dw1_0123456789abcdef0123456789abcdef"
const dispatchTraceWaitOtherKey = "dw1_ffffffffffffffffffffffffffffffff"

func newDispatchTraceWaitStore(st *dispatchTraceStore) *WaitStore[dispatchTraceWaitRecord] {
	ws, err := NewWaitStore(st, errors.New("missing wait"), func(r *dispatchTraceWaitRecord) (string, *time.Time, bool) {
		return r.Key, &r.Stamp, !r.Hit
	})
	if err != nil {
		panic(err)
	}
	return ws
}

func dispatchTraceWaitState(phase, caseName, result string, open bool, stampTick, rev, stored, listed int, advanced bool) map[string]any {
	return map[string]any{
		"waitKind": "store", "waitCase": caseName, "waitResult": result,
		"waitPhase": phase, "waitOpen": open, "waitStamp": stampTick,
		"waitRev": rev, "waitStored": stored, "waitListed": listed,
		"waitAdvanced": advanced,
	}
}

func dispatchTraceWaitStampTick(t *testing.T, rec *dispatchTraceWaitRecord, base time.Time) int {
	t.Helper()
	if rec == nil {
		return 0
	}
	switch {
	case rec.Stamp.Equal(base):
		return 1
	case rec.Stamp.Equal(base.Add(time.Nanosecond)):
		return 2
	default:
		t.Fatalf("unexpected wait stamp %v", rec.Stamp)
		return 0
	}
}

func dispatchTraceWaitStoreLifecycle(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_store_lifecycle", "wait")
	base := time.Unix(100, 0)
	store := newDispatchTraceStore()
	ws := newDispatchTraceWaitStore(store)
	rec := &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: base}
	if _, won, err := ws.InsertIfAbsent(t.Context(), rec); err != nil || !won {
		t.Fatalf("insert: won=%v err=%v", won, err)
	}
	r.reset("WaitInsertOK", dispatchTraceWaitState("stored", "insert_ok", "inserted", true, 1, 1, 1, 0, false))
	if _, won, err := ws.InsertIfAbsent(t.Context(), rec); err != nil || won {
		t.Fatalf("duplicate: won=%v err=%v", won, err)
	}
	r.reset("WaitDuplicate", dispatchTraceWaitState("stored", "duplicate", "duplicate", true, 1, 1, 1, 0, false))
	loaded, err := ws.Load(t.Context(), dispatchTraceWaitKey)
	if err != nil || loaded == nil || loaded.Hit {
		t.Fatalf("load: %+v err=%v", loaded, err)
	}
	r.reset("WaitLoadOK", dispatchTraceWaitState("stored", "load_ok", "loaded", true, 1, 1, 1, 0, false))
	if _, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base, func(*dispatchTraceWaitRecord) (bool, error) {
		return false, nil
	}); err != nil || won {
		t.Fatalf("unchanged update: won=%v err=%v", won, err)
	}
	r.reset("WaitUpdateUnchanged", dispatchTraceWaitState("stored", "update_unchanged", "noop", true, 1, 1, 1, 0, false))
	if _, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base.Add(time.Second), func(r *dispatchTraceWaitRecord) (bool, error) {
		r.Hit = true
		return true, nil
	}); err != nil || won {
		t.Fatalf("expect mismatch update: won=%v err=%v", won, err)
	}
	r.reset("WaitUpdateExpectMismatch", dispatchTraceWaitState("stored", "update_expect_mismatch", "noop", true, 1, 1, 1, 0, false))
	store.casConflict = true
	if _, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base, func(r *dispatchTraceWaitRecord) (bool, error) {
		r.Hit = true
		r.Stamp = base.Add(time.Nanosecond)
		return true, nil
	}); err != nil || won {
		t.Fatalf("lost CAS update: won=%v err=%v", won, err)
	}
	store.casConflict = false
	r.reset("WaitUpdateLostCAS", dispatchTraceWaitState("stored", "update_lost_cas", "lost_cas", true, 1, 1, 1, 0, false))
	updated, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base, func(r *dispatchTraceWaitRecord) (bool, error) {
		r.Hit = true
		return true, nil
	})
	if err != nil || !won || updated == nil || !updated.Hit {
		t.Fatalf("forcing update: rec=%+v won=%v err=%v", updated, won, err)
	}
	if tick := dispatchTraceWaitStampTick(t, updated, base); tick != 2 {
		t.Fatalf("forced stamp tick = %d, want 2", tick)
	}
	r.reset("WaitUpdateForcesAdvance", dispatchTraceWaitState("closed", "update_forces_advance", "updated", false, 2, 2, 1, 0, true))
	if _, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base, func(r *dispatchTraceWaitRecord) (bool, error) {
		r.Hit = false
		return true, nil
	}); err != nil || won {
		t.Fatalf("closed update: won=%v err=%v", won, err)
	}
	r.reset("WaitUpdateClosedNoop", dispatchTraceWaitState("closed", "update_closed_noop", "noop", false, 2, 2, 1, 0, true))
	rows, err := ws.ListOpen(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("list closed: rows=%d err=%v", len(rows), err)
	}
	r.reset("WaitListClosed", dispatchTraceWaitState("closed", "list_skips_closed", "closed_skipped", false, 2, 2, 1, 0, true))
	return r
}

func dispatchTraceWaitStoreUpdated(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_store_updated", "wait")
	base := time.Unix(100, 0)
	store := newDispatchTraceStore()
	ws := newDispatchTraceWaitStore(store)
	if _, won, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: base}); err != nil || !won {
		t.Fatalf("insert: won=%v err=%v", won, err)
	}
	r.reset("WaitInsertOK", dispatchTraceWaitState("stored", "insert_ok", "inserted", true, 1, 1, 1, 0, false))
	updated, won, err := ws.UpdateCAS(t.Context(), dispatchTraceWaitKey, base, func(r *dispatchTraceWaitRecord) (bool, error) {
		r.Hit = true
		r.Stamp = base.Add(time.Nanosecond)
		return true, nil
	})
	if err != nil || !won || updated == nil || !updated.Hit {
		t.Fatalf("update ok: rec=%+v won=%v err=%v", updated, won, err)
	}
	r.reset("WaitUpdateOK", dispatchTraceWaitState("closed", "update_ok", "updated", false, 2, 2, 1, 0, true))
	return r
}

func dispatchTraceWaitStoreListing(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_store_listing", "wait")
	base := time.Unix(100, 0)
	store := newDispatchTraceStore()
	ws := newDispatchTraceWaitStore(store)
	if _, won, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: base}); err != nil || !won {
		t.Fatalf("insert: won=%v err=%v", won, err)
	}
	r.reset("WaitInsertOK", dispatchTraceWaitState("stored", "insert_ok", "inserted", true, 1, 1, 1, 0, false))
	rows, err := ws.ListOpen(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("list open: rows=%d err=%v", len(rows), err)
	}
	r.reset("WaitListOpen", dispatchTraceWaitState("stored", "list_open", "open_listed", true, 1, 1, 1, 1, false))
	return r
}

func dispatchTraceWaitStoreRejects(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_store_rejects", "wait")
	base := time.Unix(100, 0)
	rejectState := func(caseName string) map[string]any {
		return dispatchTraceWaitState("rejected", caseName, "rejected", false, 0, 0, 0, 0, false)
	}
	store := newDispatchTraceStore()
	ws := newDispatchTraceWaitStore(store)
	if _, _, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: "bad", Stamp: base}); !errors.Is(err, ErrRejected) {
		t.Fatalf("bad key insert: %v", err)
	}
	r.reset("WaitInsertReject", rejectState("bad_key"))
	if _, _, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: time.Time{}}); !errors.Is(err, ErrRejected) {
		t.Fatalf("zero stamp insert: %v", err)
	}
	r.reset("WaitInsertReject", rejectState("zero_stamp"))
	if _, _, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: base, Hit: true}); !errors.Is(err, ErrRejected) {
		t.Fatalf("closed insert: %v", err)
	}
	r.reset("WaitInsertReject", rejectState("closed_record"))
	if _, _, err := ws.InsertIfAbsent(t.Context(), nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("nil insert: %v", err)
	}
	r.reset("WaitInsertReject", rejectState("nil_record"))
	corrupt := newDispatchTraceStore()
	corrupt.settings[waitPrefix+dispatchTraceWaitKey] = json.RawMessage(`{"key":"wrong","stamp":"2026-01-01T00:00:00Z"}`)
	corrupt.revs[waitPrefix+dispatchTraceWaitKey] = 1
	if _, err := newDispatchTraceWaitStore(corrupt).ListOpen(t.Context()); !errors.Is(err, ErrRejected) {
		t.Fatalf("list corrupt: %v", err)
	}
	r.reset("WaitListReject", rejectState("list_bad_row"))
	if _, err := newDispatchTraceWaitStore(newDispatchTraceStore()).Load(t.Context(), dispatchTraceWaitKey); err == nil || errors.Is(err, ErrRejected) {
		t.Fatalf("load missing: %v", err)
	}
	r.reset("WaitLoadMissing", dispatchTraceWaitState("idle", "load_missing", "missing", false, 0, 0, 0, 0, false))
	if _, err := newDispatchTraceWaitStore(newDispatchTraceStore()).Load(t.Context(), "bad"); !errors.Is(err, ErrRejected) {
		t.Fatalf("load bad key: %v", err)
	}
	r.reset("WaitLoadBadKey", dispatchTraceWaitState("idle", "load_bad_key", "rejected", false, 0, 0, 0, 0, false))
	return r
}

func dispatchTraceWaitLoadMismatch(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_store_load_mismatch", "wait")
	base := time.Unix(100, 0)
	store := newDispatchTraceStore()
	ws := newDispatchTraceWaitStore(store)
	if _, won, err := ws.InsertIfAbsent(t.Context(), &dispatchTraceWaitRecord{Key: dispatchTraceWaitKey, Stamp: base}); err != nil || !won {
		t.Fatalf("insert: won=%v err=%v", won, err)
	}
	r.reset("WaitInsertOK", dispatchTraceWaitState("stored", "insert_ok", "inserted", true, 1, 1, 1, 0, false))
	// A caller reading with the wrong key sees a record whose stored id differs.
	store.settings[waitPrefix+dispatchTraceWaitKey] = json.RawMessage(`{"key":"` + dispatchTraceWaitOtherKey + `","stamp":"` + base.Format(time.RFC3339Nano) + `"}`)
	if _, err := ws.Load(t.Context(), dispatchTraceWaitKey); !errors.Is(err, ErrRejected) {
		t.Fatalf("load mismatch: %v", err)
	}
	r.reset("WaitLoadMismatch", dispatchTraceWaitState("stored", "load_mismatch", "rejected", true, 1, 1, 1, 0, false))
	return r
}

func dispatchTraceWaitPark(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("wait_park", "wait")
	now := time.Unix(1000, 0)
	explicit := now.Add(10 * time.Minute)
	defaultUntil := 15 * time.Minute
	parseUntil := func(raw string, at time.Time) (time.Time, error) {
		switch raw {
		case "10m":
			return at.Add(10 * time.Minute), nil
		case defaultUntil.String():
			return at.Add(defaultUntil), nil
		default:
			return time.Time{}, errors.New("bad until")
		}
	}
	clip := func(s string, max int) string {
		runes := []rune(s)
		if len(runes) > max {
			return string(runes[:max])
		}
		return s
	}
	type pcase struct {
		name, reason, until string
	}
	cases := []pcase{
		{"explicit_until", "short reason", "10m"},
		{"empty_uses_default", "short reason", "   "},
		{"clipped_reason", strings.Repeat("x", 250), "10m"},
		{"invalid_until", "short reason", "bogus"},
	}
	for _, tc := range cases {
		args := NewBackgroundParkArgs("job1", tc.reason, tc.until, defaultUntil, now, clip, parseUntil)
		park, err := BuildBackgroundPark(args)
		fields := map[string]any{
			"waitKind": "park", "waitCase": tc.name, "waitResult": "error",
			"waitGateError": "none", "waitExample": "none", "waitDeadline": "none",
			"waitTarget": "none", "waitReason": "none", "waitEvidence": "none",
			"waitSkip": false,
		}
		if err != nil {
			r.reset("EvalPark", fields)
			continue
		}
		fields["waitResult"] = "ok"
		switch {
		case park.Until().Equal(explicit):
			fields["waitDeadline"] = "explicit"
		case park.Until().Equal(now.Add(defaultUntil)):
			fields["waitDeadline"] = "default"
		default:
			t.Fatalf("%s: unexpected until %v", tc.name, park.Until())
		}
		if park.Target() == "background_task:job1" {
			fields["waitTarget"] = "background_task:job1"
		}
		if len([]rune(park.Reason())) > 200 {
			t.Fatalf("%s: reason not clipped", tc.name)
		}
		if park.Reason() == tc.reason {
			fields["waitReason"] = "short"
		} else {
			fields["waitReason"] = "clipped"
		}
		if park.Evidence() == tc.reason {
			fields["waitEvidence"] = "raw"
		}
		r.reset("EvalPark", fields)
	}
	return r
}

// ---------------------------------------------------------------------------
// Turn and owner-words scenarios (turn.go, ownerwords.go)
// ---------------------------------------------------------------------------

func dispatchTraceTurnItems() (time.Time, time.Time) {
	return time.Unix(1, 0), time.Unix(2, 0)
}

func dispatchTraceTextItem(id, round, role, text string, ts time.Time) proto.Item {
	return proto.Item{ID: id, TS: ts, Role: role, Kind: proto.KindText, Text: text, AssistantRound: round}
}

func dispatchTraceToolPair(id, round, toolUseID, name, input, resultText string, snapshot *proto.PlanSnapshot, ts time.Time) []proto.Item {
	return []proto.Item{
		{ID: id + "-use", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: toolUseID, ToolName: name,
			ToolInput: json.RawMessage(input), AssistantRound: round},
		{ID: id + "-result", TS: ts, Role: "user", Kind: proto.KindToolResult, ToolUseID: toolUseID,
			Text: resultText, PlanSnapshot: snapshot},
	}
}

func dispatchTraceTurn(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("turn_sampling", "turn")
	since, ts := dispatchTraceTurnItems()
	r1, r2, r3 := Digest("r1"), Digest("r2"), Digest("r3")
	conclusions := func(a, b string) []proto.Item {
		return []proto.Item{
			dispatchTraceTextItem("a", r1, "assistant", a, ts),
			dispatchTraceTextItem("b", r2, "assistant", b, ts),
		}
	}
	todoInput := `{"todos":[{"content":"goal","status":"in_progress"}]}`
	todoDoneInput := `{"todos":[{"content":"goal","status":"completed"}]}`
	snapshot := func(status proto.PlanSnapshotItemStatus) *proto.PlanSnapshot {
		return &proto.PlanSnapshot{Total: 1, Items: []proto.PlanSnapshotItem{{ID: "todo:0", Subject: "goal", Status: status}}}
	}
	todoPair := func(id, round, input string, status proto.PlanSnapshotItemStatus) []proto.Item {
		return dispatchTraceToolPair(id, round, "tool-"+id, "TodoWrite", input, "Todos have been modified successfully.", snapshot(status), ts)
	}
	taskInput := `{"taskId":"1","status":"in_progress"}`
	taskSnapshot := &proto.PlanSnapshot{Total: 1, Items: []proto.PlanSnapshotItem{{ID: "task:1", Subject: "Reproduce", Status: proto.PlanSnapshotItemStatusInProgress}}}
	bashPair := func(id, round, command, result string) []proto.Item {
		input, _ := json.Marshal(map[string]string{"command": command})
		return dispatchTraceToolPair(id, round, "tool-"+id, "Bash", string(input), result, nil, ts)
	}
	appendItems := func(parts ...[]proto.Item) []proto.Item {
		var out []proto.Item
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}
	type tcase struct {
		name     string
		store    any
		storeCfg func(*dispatchTraceStore)
		project  string
		items    []proto.Item
	}
	cases := []tcase{
		{"repeated_conclusion", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p", conclusions("private finding", "private finding")},
		{"todo_write_promise", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(todoPair("u1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress), todoPair("u2", r2, todoInput, proto.PlanSnapshotItemStatusInProgress))},
		{"task_update_promise", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(
				dispatchTraceToolPair("tu1", r1, "tool-tu1", "TaskUpdate", taskInput, "Updated task #1 status", taskSnapshot, ts),
				dispatchTraceToolPair("tu2", r2, "tool-tu2", "TaskUpdate", taskInput, "Updated task #1 status", taskSnapshot, ts))},
		{"same_action_same_result", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(bashPair("a1", r1, "grep foo path1", "one match"), bashPair("a2", r2, "grep foo path1", "one match"))},
		{"mode_off_no_publish", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"off"}` }, "p", conclusions("private finding", "private finding")},
		{"project_other_no_publish", nil, func(s *dispatchTraceStore) {
			s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy","projects":["other"]}`
		}, "p", conclusions("private finding", "private finding")},
		{"parallel_same_round", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			[]proto.Item{dispatchTraceTextItem("a", r1, "assistant", "private finding", ts), dispatchTraceTextItem("b", r1, "assistant", "private finding", ts)}},
		{"new_evidence", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p", conclusions("first finding", "second finding")},
		{"changed_params", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(bashPair("c1", r1, "grep foo path1", "one match"), bashPair("c2", r2, "grep foo path2", "one match"))},
		{"counter_only", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p", conclusions("duration: 600s", "duration: 600s")},
		{"unknown_shell_wait", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(bashPair("w1", r1, "sleep 1 && echo waiting", "waiting"), bashPair("w2", r2, "sleep 1 && echo waiting", "waiting"))},
		{"user_message_resets", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			[]proto.Item{dispatchTraceTextItem("a", r1, "assistant", "private finding", ts),
				dispatchTraceTextItem("u", r2, "user", "hello", ts),
				dispatchTraceTextItem("b", r3, "assistant", "private finding", ts)}},
		{"fold_resets", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			[]proto.Item{dispatchTraceTextItem("a", r1, "assistant", "private finding", ts),
				{ID: "fold", TS: ts, Role: "assistant", Kind: proto.KindFold},
				dispatchTraceTextItem("b", r2, "assistant", "private finding", ts)}},
		{"unclosed_tool_use", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(conclusions("private finding", "private finding"), []proto.Item{{ID: "loose", TS: ts, Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "tool-loose", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`), AssistantRound: r3}})},
		{"duplicate_tool_use", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(bashPair("d1", r1, "grep foo path1", "one match"), []proto.Item{{ID: "d-dup", TS: ts, Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "tool-d1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"grep foo path1"}`), AssistantRound: r2}})},
		{"delivery_clears", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(
				todoPair("x1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress),
				todoPair("x2", r2, todoDoneInput, proto.PlanSnapshotItemStatusCompleted),
				todoPair("x3", r3, todoInput, proto.PlanSnapshotItemStatusInProgress))},
		{"missing_result", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(bashPair("m1", r1, "grep foo path1", "one match"), bashPair("m2", r2, "grep foo path1", ""))},
		{"parallel_commitments", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p",
			appendItems(todoPair("p1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress), todoPair("p2", r1, todoInput, proto.PlanSnapshotItemStatusInProgress))},
		{"empty_items", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}` }, "p", nil},
		{"store_missing_error", struct{}{}, nil, "p", conclusions("private finding", "private finding")},
		{"parse_error", nil, func(s *dispatchTraceStore) { s.modeRaw = `{"mode":"bogus"}` }, "p", conclusions("private finding", "private finding")},
	}
	for _, tc := range cases {
		var store any
		var st *dispatchTraceStore
		if tc.name == "store_missing_error" {
			store = tc.store
		} else {
			st = newDispatchTraceStore()
			tc.storeCfg(st)
			st.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
			store = st
		}
		ok, err := Turn(t.Context(), store, "todo-1", tc.project, "box", "agent01", since, tc.items)
		fields := map[string]any{"turnKind": "turn", "turnCase": tc.name,
			"turnOutcome": "no_sample", "turnPattern": "none",
			"turnRoundsDistinct": false, "turnEvidenceDistinct": false, "turnRedacted": false}
		switch {
		case err != nil:
			fields["turnOutcome"] = "error"
		case ok:
			fields["turnOutcome"] = "published"
			if st != nil {
				for key, raw := range st.settings {
					if !strings.HasPrefix(key, "assistant.dispatch_sample.") {
						continue
					}
					var sample assistantwire.DispatchSample
					if json.Unmarshal(raw, &sample) != nil {
						t.Fatalf("%s: bad sample", tc.name)
					}
					fields["turnPattern"] = sample.Pattern
					fields["turnRoundsDistinct"] = len(sample.Rounds) == 2 && sample.Rounds[0] != sample.Rounds[1]
					fields["turnEvidenceDistinct"] = len(sample.Evidence) == 2 && sample.Evidence[0] != sample.Evidence[1]
					redacted := sample.Action == "keep" && sample.Proposal == "keep" &&
						!strings.Contains(string(raw), "private finding") &&
						len(sample.Task) == 64 && len(sample.Attempt) == 64
					fields["turnRedacted"] = redacted
				}
			}
		}
		r.reset("EvalTurn", fields)
	}
	return r
}

func dispatchTraceTurnShadow(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("turn_shadow", "turn")
	cases := []struct {
		name string
		raw  string
		err  error
	}{
		{"mode_shadow_allowed", `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"mode_shadow_project_in", `{"mode":"shadow","provider":"dispatch-policy","projects":["p"]}`, nil},
		{"mode_shadow_project_out", `{"mode":"shadow","provider":"dispatch-policy","projects":["other"]}`, nil},
		{"mode_off", `{"mode":"off"}`, nil},
		{"mode_live", `{"mode":"live","provider":"dispatch-policy","projects":["p"]}`, nil},
		{"read_error", "", errors.New("read failed")},
		{"parse_error", `{"mode":"bogus"}`, nil},
	}
	for _, tc := range cases {
		st := newDispatchTraceStore()
		st.modeRaw = tc.raw
		st.modeErr = tc.err
		got := ShadowProject(t.Context(), st, "p")
		r.reset("EvalShadowProject", map[string]any{"turnKind": "shadow", "turnCase": tc.name, "turnShadowResult": got})
	}
	return r
}

func dispatchTraceOwnerWords(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("turn_ownerwords", "turn")
	identity := func(s string) string { return s }
	stripped := func(s string) string { return strings.TrimSpace(strings.TrimPrefix(s, "PREFIX:")) }
	texts := []struct {
		name  string
		item  proto.Item
		strip func(string) string
	}{
		{"valid_hello", proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: "  hello  "}, identity},
		{"missing_client_id", proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"from_set", proto.Item{ClientMsgID: "c1", From: "other", Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"wake", proto.Item{ClientMsgID: "c1", Wake: true, Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"scheduled_source", proto.Item{ClientMsgID: "c1", Source: &proto.MessageSource{Kind: "schedule"}, Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"padded_hello", proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: "  hello\t"}, stripped},
	}
	for _, tc := range texts {
		got := OwnerMessageText(tc.item, func(s string) string { return tc.strip(s) })
		r.reset("EvalOwnerMessageText", map[string]any{"turnKind": "ownertext", "turnCase": tc.name, "turnOwnerText": got})
	}
	userText := func(id, text string, queued, wake bool, task bool) proto.Item {
		it := proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: text, Queued: queued, Wake: wake}
		if task {
			it.Task = &proto.TaskNote{}
		}
		return it
	}
	ownerIdx := func(items []proto.Item, id string) int {
		for i, it := range items {
			if it.ID == id {
				return i
			}
		}
		return -1
	}
	starterCases := []struct {
		name    string
		items   []proto.Item
		ownerID string
	}{
		{"owner_latest", []proto.Item{userText("owner", "hello", false, false, false)}, "owner"},
		{"queued_later_skipped", []proto.Item{userText("owner", "hello", false, false, false), userText("queued", "hi", true, false, false)}, "owner"},
		{"task_notice_skipped", []proto.Item{userText("owner", "hello", false, false, false), userText("notice", "done", false, false, true)}, "owner"},
		{"assistant_latest_ignored", []proto.Item{userText("owner", "hello", false, false, false), dispatchTraceTextItem("a", Digest("r1"), "assistant", "ok", time.Unix(2, 0))}, "owner"},
		{"owner_queued_only", []proto.Item{userText("owner", "hello", true, false, false)}, "owner"},
		{"no_user_text", []proto.Item{dispatchTraceTextItem("a", Digest("r1"), "assistant", "ok", time.Unix(2, 0))}, "owner"},
	}
	for _, tc := range starterCases {
		idx := ownerIdx(tc.items, tc.ownerID)
		got := LatestTextInputIsTurnStarter(tc.items, idx)
		r.reset("EvalOwnerStarter", map[string]any{"turnKind": "starter", "turnCase": tc.name, "turnOwnerStarter": got})
	}
	ownerText := func(it proto.Item) string {
		if it.ClientMsgID == "owner" {
			return strings.TrimSpace(it.Text)
		}
		return ""
	}
	ownerItem := func(text string, queued bool) proto.Item {
		return proto.Item{ClientMsgID: "owner", Role: "user", Kind: proto.KindText, Text: text, Queued: queued}
	}
	schedItem := proto.Item{ClientMsgID: "sched", Role: "user", Kind: proto.KindText, Text: "scheduled notice"}
	allowedCases := []struct {
		name  string
		items []proto.Item
		sent  string
	}{
		{"prefix_match", []proto.Item{ownerItem("hello", false)}, "hello world"},
		{"turn_starter_match", []proto.Item{ownerItem("hello", false)}, "different"},
		{"queued_only_false", []proto.Item{ownerItem("hello", true)}, "different"},
		{"scheduled_after_false", []proto.Item{ownerItem("hello", false), schedItem}, "different"},
		{"suffix_only_false", []proto.Item{ownerItem("hello", false), schedItem}, "say hello"},
	}
	for _, tc := range allowedCases {
		got := OwnerWordsAllowed(tc.items, tc.sent, ownerText)
		r.reset("EvalOwnerAllowed", map[string]any{"turnKind": "allowed", "turnCase": tc.name, "turnOwnerAllowed": got})
	}
	return r
}

// ---------------------------------------------------------------------------
// Settled scenarios (settled.go, class.go)
// ---------------------------------------------------------------------------

func dispatchTraceSettledClassOwn(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("settled_class_own", "settled")
	classCases := []struct {
		name                                     string
		session, main                            string
		leader, background, taskConv, originTask bool
	}{
		{"empty_session", "", "", false, false, false, false},
		{"main_match", "s1", "s1", false, false, false, false},
		{"leader", "s1", "", true, false, false, false},
		{"background", "s1", "", false, true, false, false},
		{"task_conversation", "s1", "", false, false, true, false},
		{"origin_task", "s1", "", false, false, false, true},
		{"other", "s1", "", false, false, false, false},
		{"main_mismatch_leader", "s1", "m0", true, false, false, false},
		{"leader_and_main", "s1", "s1", true, false, false, false},
	}
	for _, tc := range classCases {
		got := ConversationClass(NewClassInput(tc.session, tc.main, tc.leader, tc.background, tc.taskConv, tc.originTask))
		r.reset("EvalConversationClass", map[string]any{"settledKind": "class", "settledCase": tc.name, "settledClass": got})
	}
	type agent struct {
		m, s string
		on   bool
	}
	ownCases := []struct {
		name   string
		done   bool
		agents []agent
		m, s   string
	}{
		{"done_one_active_match", true, []agent{{"box", "agent01", true}}, "box", "agent01"},
		{"one_active_match", false, []agent{{"box", "agent01", true}}, "box", "agent01"},
		{"no_agents", false, nil, "box", "agent01"},
		{"all_inactive", false, []agent{{"box", "agent01", false}}, "box", "agent01"},
		{"active_other_machine", false, []agent{{"other", "agent01", true}}, "box", "agent01"},
		{"active_other_session", false, []agent{{"box", "other", true}}, "box", "agent01"},
		{"two_active_both_match", false, []agent{{"box", "agent01", true}, {"box", "agent01", true}}, "box", "agent01"},
		{"two_active_one_other", false, []agent{{"box", "agent01", true}, {"box", "second", true}}, "box", "agent01"},
		{"inactive_plus_active_match", false, []agent{{"box", "agent01", false}, {"box", "agent01", true}}, "box", "agent01"},
	}
	for _, tc := range ownCases {
		got := OwnsAgents(tc.done, len(tc.agents), func(i int) (string, string, bool) {
			return tc.agents[i].m, tc.agents[i].s, tc.agents[i].on
		}, tc.m, tc.s)
		r.reset("EvalOwnAgents", map[string]any{"settledKind": "own", "settledCase": tc.name, "settledOwn": got})
	}
	return r
}

func settledTraceTodo(owned bool, supervision bool, superState string, waiting, waitPresent bool, phase string, done bool, linkedAt, reviewAt time.Time) SettledTodo {
	agents := []SettledAgent{NewSettledAgent("box", "agent01", owned, linkedAt)}
	t := NewSettledTodo("todo-1", "p", done, phase).WithWaitState(waitPresent).WithAgents(agents)
	if supervision {
		t = t.WithSupervision(superState, waiting, 0, reviewAt, nil)
	}
	return t
}

func dispatchTraceSettledEligibilityCriteriaSince(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("settled_eligibility_criteria_since", "settled")
	base := time.Unix(100, 0)
	eligibleCases := []struct {
		name string
		todo SettledTodo
	}{
		{"eligible_ok", settledTraceTodo(true, true, "", false, false, "", false, base, time.Time{})},
		{"no_supervision", settledTraceTodo(true, false, "", false, false, "", false, base, time.Time{})},
		{"super_state_set", settledTraceTodo(true, true, "watching", false, false, "", false, base, time.Time{})},
		{"waiting", settledTraceTodo(true, true, "", true, false, "", false, base, time.Time{})},
		{"wait_state_present", settledTraceTodo(true, true, "", false, true, "", false, base, time.Time{})},
		{"phase_waiting", settledTraceTodo(true, true, "", false, false, string(assistantwire.TaskPhaseWaiting), false, base, time.Time{})},
		{"not_owned", settledTraceTodo(false, true, "", false, false, "", false, base, time.Time{})},
		{"done_todo", settledTraceTodo(true, true, "", false, false, "", true, base, time.Time{})},
	}
	for _, tc := range eligibleCases {
		got := tc.todo.Eligible("box", "agent01")
		r.reset("EvalEligible", map[string]any{"settledKind": "eligible", "settledCase": tc.name, "settledEligible": got})
	}
	withDoneWhen := func(owned, supervision bool, doneWhen []string) SettledTodo {
		todo := NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", owned, base)})
		if supervision {
			todo = todo.WithSupervision("", false, 0, time.Time{}, doneWhen)
		}
		return todo
	}
	criteriaCases := []struct {
		name string
		todo SettledTodo
	}{
		{"not_owned", withDoneWhen(false, true, []string{"criterion"})},
		{"no_supervision", withDoneWhen(true, false, nil)},
		{"done_when_present", withDoneWhen(true, true, []string{"criterion"})},
		{"supervision_empty_donewhen", withDoneWhen(true, true, nil)},
	}
	for _, tc := range criteriaCases {
		vals, ok := tc.todo.Criteria("box", "agent01")
		label := "nil_false"
		if ok {
			if len(vals) == 0 {
				label = "nil_true"
			} else {
				label = "done_when_true"
			}
		}
		r.reset("EvalCriteria", map[string]any{"settledKind": "criteria", "settledCase": tc.name, "settledCriteria": label})
	}
	sinceCases := []struct {
		name string
		todo SettledTodo
	}{
		{"no_active_agent", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", false, base)}).WithSupervision("", false, 0, time.Time{}, nil)},
		{"linked_later", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, base.Add(2*time.Hour))}).WithSupervision("", false, 0, base.Add(time.Hour), nil)},
		{"review_later", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, base)}).WithSupervision("", false, 0, base.Add(2*time.Hour), nil)},
		{"equal", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, base)}).WithSupervision("", false, 0, base, nil)},
		{"matching_inactive", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", false, base)}).WithSupervision("", false, 0, time.Time{}, nil)},
		{"other_session_only", NewSettledTodo("todo-1", "p", false, "").WithAgents([]SettledAgent{NewSettledAgent("box", "other", true, base)}).WithSupervision("", false, 0, time.Time{}, nil)},
	}
	for _, tc := range sinceCases {
		since, found := tc.todo.ActiveSince("box", "agent01")
		kind := "none"
		if found {
			kind = "linked"
			if len(tc.todo.agents) > 0 && !tc.todo.lastReviewAt.IsZero() && since.Equal(tc.todo.lastReviewAt) && tc.todo.lastReviewAt.After(tc.todo.agents[0].linkedAt) {
				kind = "review"
			}
		}
		r.reset("EvalActiveSince", map[string]any{"settledKind": "since", "settledCase": tc.name,
			"settledSinceFound": found, "settledSinceKind": kind})
	}
	return r
}

func dispatchTraceSettledObserve(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("settled_observe", "settled")
	since := time.Unix(1, 0)
	ts := time.Unix(2, 0)
	r1, r2 := Digest("r1"), Digest("r2")
	turnItems := []proto.Item{
		dispatchTraceTextItem("a", r1, "assistant", "private finding", ts),
		dispatchTraceTextItem("b", r2, "assistant", "private finding", ts),
	}
	eligibleTodo := func() SettledTodo {
		return NewSettledTodo("todo-1", "p", false, "").
			WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, since)}).
			WithSupervision("", false, 0, time.Time{}, nil)
	}
	type ocase struct {
		name        string
		followed    bool
		first, next SettledTodo
		page        assistantwire.SessionItems
		fetchErr    error
		modeRaw     string
		readRunErr  error
	}
	pageOK := assistantwire.SessionItems{MachineID: "box", SessionID: "agent01", Items: turnItems}
	notEligible := NewSettledTodo("todo-1", "p", false, "").
		WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, since)})
	roundChanged := eligibleTodo()
	roundChanged.round = 3
	idChanged := eligibleTodo()
	idChanged.id = "todo-2"
	sinceMissing := NewSettledTodo("todo-1", "p", false, "").
		WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", false, since)}).
		WithSupervision("", false, 0, time.Time{}, nil)
	cases := []ocase{
		{"followed_not_observe", true, notEligible, notEligible, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_ok", true, eligibleTodo(), eligibleTodo(), pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_shadow_off", true, eligibleTodo(), eligibleTodo(), pageOK, nil, `{"mode":"off"}`, nil},
		{"not_followed_not_observe_items", false, notEligible, notEligible, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"not_followed_observe_turn", false, eligibleTodo(), eligibleTodo(), pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"not_followed_observe_newer_no_turn", false, eligibleTodo(), eligibleTodo(), func() assistantwire.SessionItems {
			p := pageOK
			p.HasNewer = true
			return p
		}(), nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"not_followed_observe_session_mismatch_no_turn", false, eligibleTodo(), eligibleTodo(), func() assistantwire.SessionItems {
			p := pageOK
			p.SessionID = "other"
			return p
		}(), nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_latest_round_changed", true, eligibleTodo(), roundChanged, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_latest_ineligible", true, eligibleTodo(), notEligible, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_latest_id_changed", true, eligibleTodo(), idChanged, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_since_missing", true, eligibleTodo(), sinceMissing, pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"fetch_error", false, eligibleTodo(), eligibleTodo(), pageOK, errors.New("fetch failed"), `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"followed_observe_turn_error_logged", true, eligibleTodo(), eligibleTodo(), pageOK, nil, `{"mode":"shadow","provider":"dispatch-policy"}`, errors.New("run read failed")},
	}
	for _, tc := range cases {
		store := newDispatchTraceStore()
		store.modeRaw = tc.modeRaw
		store.readRunErr = tc.readRunErr
		reads := 0
		read := func(string, string) (SettledTodo, bool) {
			reads++
			if reads == 1 {
				return tc.first, true
			}
			return tc.next, true
		}
		fetch := func(context.Context, string, string) (assistantwire.SessionItems, error) {
			return tc.page, tc.fetchErr
		}
		itemsCalls, logCalls := 0, 0
		items := func(string, assistantwire.SessionItems) { itemsCalls++ }
		logf := func(string, ...any) { logCalls++ }
		ObserveSettled(t.Context(), store, "box", "agent01", tc.followed, read, fetch, items, logf)
		outcome := "return_early"
		switch {
		case store.compareCalls > 0 || logCalls > 0:
			outcome = "turn_called"
		case itemsCalls > 0:
			outcome = "items_only"
		}
		r.reset("EvalObserveSettled", map[string]any{"settledKind": "observe", "settledCase": tc.name,
			"settledObserveOutcome": outcome})
	}
	return r
}

// ---------------------------------------------------------------------------
// Evidence and binding scenarios (evidence.go, binding.go)
// ---------------------------------------------------------------------------

func evidenceTraceState(phase, caseName, outcome, match string, served, request bool, target, key, action string, blocked, unavailable bool) map[string]any {
	return map[string]any{
		"evidencePhase": phase, "evidenceCase": caseName, "evidenceOutcome": outcome,
		"evidenceMatch": match, "evidenceHasServed": served, "evidenceHasRequest": request,
		"evidenceTargetKind": target, "evidenceRecordKey": key,
		"evidenceRecordAction": action, "evidenceBlocked": blocked,
		"evidenceUnavailable": unavailable,
	}
}

func dispatchTraceEvidenceAttribution(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("evidence_attribution", "evidence")
	start := time.Unix(100, 0)
	end := start.Add(time.Minute)
	baseAgent := func() db.TodoAgentRow {
		return db.TodoAgentRow{TodoID: "todo-1", MachineID: "box", SessionID: "sid", LinkedAt: start}
	}
	agentReleased := func() db.TodoAgentRow {
		a := baseAgent()
		a.ReleasedAt = &end
		return a
	}
	wantReq := Receipt{Request: "req", Model: "model", Effort: "high"}
	cases := []struct {
		name    string
		agent   db.TodoAgentRow
		todo    string
		attempt string
		key     string
		when    time.Time
		want    Receipt
		got     Receipt
		source  string
	}{
		{"valid_basic", baseAgent(), "todo-1", "attempt", "key", start, Receipt{}, Receipt{}, "none"},
		{"valid_header_match", baseAgent(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"valid_header_model_mismatch", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "req", Model: "other", Effort: "high"}, "header"},
		{"valid_partial_reply", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "req", Model: "model"}, "header"},
		{"valid_wrong_request", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "other", Model: "model", Effort: "high"}, "header"},
		{"valid_untrusted_source", baseAgent(), "todo-1", "attempt", "key", start, wantReq, wantReq, "session"},
		{"valid_before_release", agentReleased(), "todo-1", "attempt", "key", start, Receipt{}, Receipt{}, "none"},
		{"invalid_todo_empty", baseAgent(), "", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_agent_todo_mismatch", func() db.TodoAgentRow { a := baseAgent(); a.TodoID = "other"; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_attempt_empty", baseAgent(), "todo-1", "", "key", start, wantReq, wantReq, "header"},
		{"invalid_key_empty", baseAgent(), "todo-1", "attempt", "", start, wantReq, wantReq, "header"},
		{"invalid_session_empty", func() db.TodoAgentRow { a := baseAgent(); a.SessionID = ""; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_machine_empty", func() db.TodoAgentRow { a := baseAgent(); a.MachineID = ""; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_start_error", func() db.TodoAgentRow { a := baseAgent(); a.StartError = "boom"; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_dismissed", func() db.TodoAgentRow { a := baseAgent(); a.DismissedAt = &start; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_linked_zero", func() db.TodoAgentRow { a := baseAgent(); a.LinkedAt = time.Time{}; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"invalid_before_linked", baseAgent(), "todo-1", "attempt", "key", start.Add(-time.Second), wantReq, wantReq, "header"},
		{"invalid_at_released", agentReleased(), "todo-1", "attempt", "key", end, wantReq, wantReq, "header"},
	}
	for _, tc := range cases {
		row, ok := Evidence(tc.agent, tc.todo, tc.attempt, tc.key, tc.when, tc.want, tc.got, tc.source)
		fields := evidenceTraceState("evidence", tc.name, "invalid", "none", false, false, "none", "none", "none", false, false)
		if ok {
			match, _ := row["match"].(string)
			if match == "" {
				match = "unknown"
			}
			fields["evidenceOutcome"] = "valid"
			fields["evidenceMatch"] = match
			fields["evidenceHasServed"] = row["served_model"] != nil
			fields["evidenceHasRequest"] = row["request_id"] != nil
		}
		r.reset("EvalEvidence", fields)
	}
	return r
}

func dispatchTraceEvidenceMatch(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("evidence_match", "evidence")
	want := Receipt{Request: "id", Model: "m", Effort: "high"}
	cases := []struct {
		name string
		want Receipt
		got  Receipt
	}{
		{"exact", want, Receipt{Request: "id", Model: "m", Effort: "high"}},
		{"want_no_effort", Receipt{Request: "id", Model: "m"}, Receipt{Request: "id", Model: "m"}},
		{"request_empty", Receipt{}, want},
		{"request_mismatch", want, Receipt{Request: "other", Model: "m", Effort: "high"}},
		{"want_model_empty", Receipt{Request: "id", Effort: "high"}, want},
		{"got_model_empty", want, Receipt{Request: "id", Effort: "high"}},
		{"model_diff", want, Receipt{Request: "id", Model: "other", Effort: "high"}},
		{"got_effort_empty", want, Receipt{Request: "id", Model: "m"}},
		{"effort_diff", want, Receipt{Request: "id", Model: "m", Effort: "low"}},
	}
	for _, tc := range cases {
		got := Match(tc.want, tc.got)
		r.reset("EvalEvidenceMatch", evidenceTraceState("match", tc.name, "none", got, false, false, "none", "none", "none", false, false))
	}
	return r
}

func dispatchTraceEvidenceStartTarget(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("evidence_start_target", "evidence")
	params := map[string]any{"model": "m", "effort": "high"}
	type stcase struct {
		name    string
		store   any
		enabled bool
		hasRun  bool
		op      string
	}
	cases := []stcase{
		{"no_run_or_handoff", nil, true, false, "op-1"},
		{"usage_disabled", nil, false, true, ""},
		{"usage_enabled_no_op", nil, true, true, ""},
		{"usage_enabled_replay_op", nil, true, true, "op-1"},
		{"store_unsupported", struct{}{}, true, true, "op-1"},
	}
	for _, tc := range cases {
		var store any
		if tc.name == "store_unsupported" {
			store = tc.store
		} else {
			st := newDispatchTraceStore()
			st.usageEnabled = tc.enabled
			store = st
		}
		target := ResolveStartTarget(t.Context(), store, params, tc.hasRun, tc.op)
		kind := "none"
		switch {
		case target == nil:
			kind = "nil"
		case target.Model == "" && target.Effort == "" && target.Request == "":
			kind = "empty"
		default:
			kind = "filled"
		}
		r.reset("EvalStartTarget", evidenceTraceState("starttarget", tc.name, "none", "none", false, false, kind, "none", "none", false, false))
	}
	return r
}

func dispatchTraceEvidenceRecord(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("evidence_record", "evidence")
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	acceptedHandoff := func() *assistantwire.TodoContextHandoff {
		return &assistantwire.TodoContextHandoff{
			ID: "h1", OperationID: "op-1", TodoID: "todo-1", DeliveryStatus: "accepted",
			SourceMachine: "box", SourceSession: "s1", TargetMachine: "box", TargetSession: "s2",
			TargetLauncher: "codex",
		}
	}
	type rcase struct {
		name     string
		start    bool
		run      *db.TodoRun
		op, key  string
		want     *Receipt
		h        *assistantwire.TodoContextHandoff
		replOp   string
		enabled  bool
		canceled bool
	}
	cases := []rcase{
		{"start_default_key", true, &run, "op-1", "", &Receipt{Model: "seed"}, nil, "", true, false},
		{"start_explicit_key", true, &run, "op-1", "kp", &Receipt{Model: "seed"}, nil, "", true, false},
		{"start_no_run", true, nil, "op-1", "", &Receipt{Model: "seed"}, nil, "", true, false},
		{"start_no_op", true, &run, "", "", &Receipt{Model: "seed"}, nil, "", true, false},
		{"start_no_want", true, &run, "op-1", "", nil, nil, "", true, false},
		{"replacement_ok", false, &run, "", "", &Receipt{Model: "gpt-5"}, acceptedHandoff(), "op-1", true, false},
		{"replacement_no_handoff", false, &run, "", "", &Receipt{Model: "gpt-5"}, nil, "op-1", true, false},
		{"replacement_not_accepted", false, &run, "", "", &Receipt{Model: "gpt-5"}, func() *assistantwire.TodoContextHandoff {
			h := acceptedHandoff()
			h.DeliveryStatus = "unknown"
			return h
		}(), "op-1", true, false},
		{"replacement_same_session", false, &run, "", "", &Receipt{Model: "gpt-5"}, func() *assistantwire.TodoContextHandoff {
			h := acceptedHandoff()
			h.TargetMachine = h.SourceMachine
			h.TargetSession = h.SourceSession
			return h
		}(), "op-1", true, false},
		{"replacement_op_mismatch", false, &run, "", "", &Receipt{Model: "gpt-5"}, acceptedHandoff(), "op-2", true, false},
		{"record_disabled_usage", true, &run, "op-1", "", &Receipt{Model: "seed"}, nil, "", false, false},
		{"record_ctx_canceled", true, &run, "op-1", "", &Receipt{Model: "seed"}, nil, "", true, true},
	}
	for _, tc := range cases {
		st := newDispatchTraceStore()
		st.usageEnabled = tc.enabled
		st.todoRun = run
		ctx := t.Context()
		if tc.canceled {
			c, cancel := context.WithCancel(ctx)
			cancel()
			ctx = c
		}
		before := len(st.bindings)
		var err error
		if tc.start {
			err = RecordStart(ctx, st, "todo-1", "box", "sid", tc.op, tc.key, tc.run, tc.want)
		} else {
			err = RecordReplacement(ctx, st, "todo-1", tc.replOp, tc.h, tc.want, tc.run)
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		outcome, keyLabel, action := "skipped", "none", "none"
		if len(st.bindings) > before {
			b := st.bindings[len(st.bindings)-1]
			outcome = "recorded"
			action, _ = b.Detail["action_kind"].(string)
			switch {
			case action == "start" && b.Key == Digest("start", "todo-1", "op-1"):
				keyLabel = "start_key"
			case action == "start":
				keyLabel = "action_key"
			case action == "quality_next" && b.Key == Digest("quality_next", "todo-1", "op-1"):
				keyLabel = "quality_next_key"
			}
		}
		if action == "" {
			action = "none"
		}
		r.reset("EvalRecord", evidenceTraceState("record", tc.name, outcome, "none", false, false, "none", keyLabel, action, false, false))
	}
	return r
}

func dispatchTraceEvidenceRetry(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("evidence_retry", "evidence")
	qread := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{
			{Criterion: "criterion", Evidence: "defect", Met: false},
		}
	}
	makeCtx := func() context.Context {
		st := newDispatchTraceStore()
		st.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}`
		qctx, _, err := Quality(t.Context(), st, "t1", "p", 1, qread)
		if err != nil {
			t.Fatalf("quality ctx: %v", err)
		}
		return qctx
	}
	qctx := makeCtx()
	cases := []struct {
		name    string
		ctx     context.Context
		todo    string
		action  string
		planErr error
		enabled bool
		readErr error
	}{
		{"retry_ok", qctx, "t1", "retry", nil, true, nil},
		{"retry_wrong_action", qctx, "t1", "stay", nil, true, nil},
		{"retry_plan_error", qctx, "t1", "retry", errors.New("plan failed"), true, nil},
		{"retry_wrong_todo", qctx, "t2", "retry", nil, true, nil},
		{"retry_missing_identity", t.Context(), "t1", "retry", nil, true, nil},
		{"retry_usage_disabled", qctx, "t1", "retry", nil, false, nil},
		{"retry_read_error", qctx, "t1", "retry", nil, true, errors.New("read failed")},
	}
	for _, tc := range cases {
		st := newDispatchTraceStore()
		st.usageEnabled = tc.enabled
		st.readRunErr = tc.readErr
		st.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
		before := len(st.bindings)
		retryCtx := RetryContext(tc.ctx, st, tc.todo, tc.action, tc.planErr)
		RetrySent(retryCtx, st, tc.todo, "box", "agent01")
		outcome := "unchanged"
		if len(st.bindings) > before {
			outcome = "delivery_set"
		}
		r.reset("EvalRetry", evidenceTraceState("retry", tc.name, outcome, "none", false, false, "none", "none", "none", false, false))
	}
	return r
}

// ---------------------------------------------------------------------------
// Rules scenario (rules.go ValidateRules)
// ---------------------------------------------------------------------------

func dispatchTraceRules(t *testing.T) *dispatchTraceRecorder {
	t.Helper()
	r := newDispatchTraceRecorder("rules_validate", "rules")
	now := time.Unix(1000, 0)
	classes := []string{"main", "leader", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9"}
	actions := []string{"route", "handoff"}
	expiryIn := now.Add(time.Hour)
	expiryFar := now.Add(48 * time.Hour)
	validRule := func(i int) (string, []string, string) { return classes[i%len(classes)], []string{"route"}, "note" }
	classify := func(err error) string {
		if err == nil {
			return "none"
		}
		msg := err.Error()
		switch {
		case strings.Contains(msg, "must name at least one rule"):
			return "no_rules"
		case strings.Contains(msg, "entries; at most"):
			return "too_many"
		case strings.Contains(msg, "conversation_class must be one of"):
			return "bad_class"
		case strings.Contains(msg, "repeats conversation_class"):
			return "duplicate_class"
		case strings.Contains(msg, "deny must name at least one action"):
			return "empty_deny"
		case strings.Contains(msg, "unknown action"):
			return "unknown_action"
		case strings.Contains(msg, "message is"):
			return "message_too_long"
		case strings.Contains(msg, "expires_at is required"):
			return "expiry_required"
		case strings.Contains(msg, "must be in the future"):
			return "expiry_past"
		case strings.Contains(msg, "must be at most"):
			return "expiry_too_far"
		default:
			return "unknown"
		}
	}
	cases := []struct {
		name          string
		count         int
		rule          func(int) (string, []string, string)
		expiry        *time.Time
		allowNoExpiry bool
	}{
		{"empty_count", 0, validRule, &expiryIn, false},
		{"too_many", 11, validRule, &expiryIn, false},
		{"unknown_class", 1, func(int) (string, []string, string) { return "other", []string{"route"}, "note" }, &expiryIn, false},
		{"duplicate_class", 2, func(int) (string, []string, string) { return "main", []string{"route"}, "note" }, &expiryIn, false},
		{"empty_deny", 1, func(int) (string, []string, string) { return "main", nil, "note" }, &expiryIn, false},
		{"unknown_action", 1, func(int) (string, []string, string) { return "main", []string{"bogus"}, "note" }, &expiryIn, false},
		{"message_too_long", 1, func(int) (string, []string, string) { return "main", []string{"route"}, strings.Repeat("x", 21) }, &expiryIn, false},
		{"expiry_required_missing", 1, validRule, nil, false},
		{"expiry_nil_owner_ok", 1, validRule, nil, true},
		{"expiry_equal_now", 1, validRule, &now, true},
		{"expiry_past", 1, validRule, func() *time.Time { p := now.Add(-time.Hour); return &p }(), true},
		{"expiry_too_far_extension", 1, validRule, &expiryFar, false},
		{"expiry_far_owner_ok", 1, validRule, &expiryFar, true},
		{"expiry_in_range_ok", 1, validRule, &expiryIn, false},
		{"max_rules_boundary_ok", 10, validRule, &expiryIn, false},
		{"valid_single", 1, validRule, &expiryIn, false},
		{"message_exact_max_ok", 1, func(int) (string, []string, string) { return "main", []string{"route"}, strings.Repeat("x", 20) }, &expiryIn, false},
		{"multiple_rules_valid", 2, validRule, &expiryIn, false},
	}
	for _, tc := range cases {
		err := ValidateRules(tc.count, tc.rule, tc.expiry, tc.allowNoExpiry, now, classes, actions, 10, 20, 24*time.Hour)
		outcome := "accepted"
		if err != nil {
			outcome = "rejected"
		}
		reason := classify(err)
		if outcome == "accepted" {
			reason = "none"
		}
		r.reset("EvalRules", map[string]any{"rulesCase": tc.name, "rulesOutcome": outcome, "rulesReason": reason})
	}
	return r
}

// ---------------------------------------------------------------------------
// Trace export entry point
// ---------------------------------------------------------------------------

var dispatchTraceRequiredActions = []string{
	"LeaseReject", "LeaseExecuteOK", "LeaseExecuteOKHandoff",
	"LeaseExecuteRunError", "LeaseExecuteNextInvalid", "LeaseDuplicate",
	"LeaseRetryAfterFence", "LeaseAdvance",
	"EvalPlanKind", "EvalPlanLocked",
	"EvalValidate", "EvalApply", "EvalMatch", "EvalParse", "EvalPrepare",
	"EvalExecutionSnapshot",
	"EvalRole", "EvalInitial", "EvalResolveInitialRoute",
	"EvalStartObserveGuard", "EvalInitialPermit",
	"EvalEvaluate", "EvalHandoffTarget", "EvalNeedsRecover",
	"EvalRecoveredHandoff", "EvalReserve",
	"EvalKeepReworkRounds", "EvalLadderHistory", "EvalQuality",
	"EvalQualityNext", "EvalEscalate",
	"WaitInsertOK", "WaitInsertReject", "WaitListReject", "WaitLoadMissing",
	"WaitLoadBadKey", "WaitDuplicate", "WaitUpdateOK",
	"WaitUpdateForcesAdvance", "WaitUpdateUnchanged",
	"WaitUpdateExpectMismatch", "WaitUpdateLostCAS", "WaitUpdateClosedNoop",
	"WaitListOpen", "WaitListClosed", "WaitLoadOK", "WaitLoadMismatch",
	"EvalPark",
	"EvalShadowProject", "EvalTurn", "EvalOwnerMessageText",
	"EvalOwnerStarter", "EvalOwnerAllowed",
	"EvalConversationClass", "EvalOwnAgents", "EvalEligible", "EvalCriteria",
	"EvalActiveSince", "EvalObserveSettled",
	"EvalEvidence", "EvalEvidenceMatch", "EvalStartTarget", "EvalRecord",
	"EvalRetry", "EvalRules",
}

func TestDispatchControlTraceExport(t *testing.T) {
	scenarios := []*dispatchTraceRecorder{
		dispatchTraceLeaseCommit(t),
		dispatchTraceLeaseHandoff(t),
		dispatchTraceLeaseFence(t),
		dispatchTraceLeaseNextInvalid(t),
		dispatchTraceLeaseRejections(t),
		dispatchTracePlan(t),
		dispatchTraceControlValidate(t),
		dispatchTraceControlApply(t),
		dispatchTraceControlMatch(t),
		dispatchTraceControlParse(t),
		dispatchTraceControlPrepare(t),
		dispatchTraceSignal(t),
		dispatchTraceInitialRole(t),
		dispatchTraceInitialProjection(t),
		dispatchTraceInitialResolve(t),
		dispatchTraceInitialGuardPermit(t),
		dispatchTraceExecuteHandoffTarget(t),
		dispatchTraceExecuteNeedsRecover(t),
		dispatchTraceExecuteRecovered(t),
		dispatchTraceExecuteReserve(t),
		dispatchTraceExecuteEvaluate(t),
		dispatchTraceReworkKeep(t),
		dispatchTraceReworkLadder(t),
		dispatchTraceReworkQuality(t),
		dispatchTraceReworkQualityNext(t),
		dispatchTraceReworkEscalate(t),
		dispatchTraceWaitStoreLifecycle(t),
		dispatchTraceWaitStoreUpdated(t),
		dispatchTraceWaitStoreListing(t),
		dispatchTraceWaitStoreRejects(t),
		dispatchTraceWaitLoadMismatch(t),
		dispatchTraceWaitPark(t),
		dispatchTraceTurnShadow(t),
		dispatchTraceTurn(t),
		dispatchTraceOwnerWords(t),
		dispatchTraceSettledClassOwn(t),
		dispatchTraceSettledEligibilityCriteriaSince(t),
		dispatchTraceSettledObserve(t),
		dispatchTraceEvidenceAttribution(t),
		dispatchTraceEvidenceMatch(t),
		dispatchTraceEvidenceStartTarget(t),
		dispatchTraceEvidenceRecord(t),
		dispatchTraceEvidenceRetry(t),
		dispatchTraceRules(t),
	}
	seenScenarios := map[string]bool{}
	seenActions := map[string]bool{}
	for _, r := range scenarios {
		if r == nil {
			t.Fatal("scenario returned a nil recorder")
		}
		if len(r.rows) < 2 {
			t.Fatalf("scenario %q recorded %d checkpoints, want at least 2", r.scenario, len(r.rows))
		}
		if seenScenarios[r.scenario] {
			t.Fatalf("duplicate scenario name %q", r.scenario)
		}
		seenScenarios[r.scenario] = true
		for i, row := range r.rows {
			if row.Seq != i {
				t.Fatalf("%s row %d has seq %d", r.scenario, i, row.Seq)
			}
			if row.State["component"] != r.component {
				t.Fatalf("%s row %d component = %v, want %s", r.scenario, i, row.State["component"], r.component)
			}
			for _, action := range row.Actions {
				seenActions[action] = true
			}
		}
	}
	for _, action := range dispatchTraceRequiredActions {
		if !seenActions[action] {
			t.Fatalf("trace scenarios never exercised modeled action %s", action)
		}
	}

	outDir := os.Getenv(dispatchTraceEnv)
	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create trace output dir: %v", err)
	}
	for _, r := range scenarios {
		var buf []byte
		for _, row := range r.rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal %s: %v", r.scenario, err)
			}
			buf = append(buf, line...)
			buf = append(buf, '\n')
		}
		path := filepath.Join(outDir, r.scenario+".jsonl")
		if err := os.WriteFile(path, buf, 0o644); err != nil {
			t.Fatalf("write %s trace: %v", path, err)
		}
	}
}
