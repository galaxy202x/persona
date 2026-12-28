package dispatchcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func fixtureProfileCandidates(t testing.TB) (seed, astra, solMax, archFirst, reviewFirst assistantwire.TierCandidate) {
	t.Helper()
	for _, entry := range rapidInitialDeck() {
		switch entry.name {
		case "initial_two_architecture":
			cs := entry.profile.Tiers["architecture"].List()
			archFirst, astra = cs[0], cs[1]
		case "initial_two_review_sol":
			cs := entry.profile.Tiers["review"].List()
			reviewFirst, solMax = cs[0], cs[1]
		case "initial_two_plan_astra":
			seed = entry.profile.Tiers["core"].List()[0]
		}
	}
	if seed.Model == "" || astra.Model == "" || solMax.Model == "" || archFirst.Model == "" || reviewFirst.Model == "" {
		t.Fatal("missing fixture candidates from rapidInitialDeck")
	}
	return seed, astra, solMax, archFirst, reviewFirst
}

func TestBoundaryInitialRouteCommitRejectsProfileDriftAndNilDeps(t *testing.T) {
	seed, astra, solMax, archFirst, reviewFirst := fixtureProfileCandidates(t)
	unapproved := assistantwire.TierCandidate{Launcher: "codex", Model: "other-unapproved-model"}
	solNoMax := solMax
	solNoMax.Effort = "medium"

	cases := []struct {
		name      string
		kind      string
		route     string
		initial   *assistantwire.ModelProfile
		drifted   *assistantwire.ModelProfile
		wantAllow bool
	}{
		{
			name:    "dev astra drifted to unapproved model",
			kind:    "development",
			route:   "astra",
			initial: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}},
			drifted: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, unapproved}}}},
		},
		{
			name:    "dev astra drifted to sol_max",
			kind:    "development",
			route:   "astra",
			initial: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}},
			drifted: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, solMax}}}},
		},
		{
			name:    "review sol_max lost max effort",
			kind:    "review",
			route:   "sol_max",
			initial: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"review": {Candidates: []assistantwire.TierCandidate{reviewFirst, solMax}}}},
			drifted: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"review": {Candidates: []assistantwire.TierCandidate{reviewFirst, solNoMax}}}},
		},
		{
			name:    "architecture first candidate drifted",
			kind:    "architecture",
			route:   "neon_xhigh",
			initial: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"architecture": {Candidates: []assistantwire.TierCandidate{archFirst, astra}}}},
			drifted: &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"architecture": {Candidates: []assistantwire.TierCandidate{unapproved, astra}}}},
		},
		{
			name:      "config restricted prefix remains valid",
			kind:      "development",
			route:     "seed",
			initial:   &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}},
			drifted:   &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}},
			wantAllow: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{}
			if tc.wantAllow {
				cfg.Routes = map[string][]string{tc.kind: {"seed"}}
			}
			q := Initial(Snapshot{Kind: tc.kind, Phase: "initial", Signal: "none"}, cfg, tc.initial, nil)
			p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: "v1", Action: "route", Route: tc.route, Reason: "pick"}
			called := false
			commit := InitialRouteCommit(
				func(context.Context) (*assistantwire.ModelProfile, error) { return tc.drifted, nil },
				func(string, string, string, string, string) { called = true },
			)
			err := commit(context.Background(), q, p)
			if tc.wantAllow {
				if err != nil || !called {
					t.Fatalf("expected commit to succeed, got err=%v called=%v", err, called)
				}
				return
			}
			if !errors.Is(err, ErrRejected) || called {
				t.Fatalf("profile drift was not rejected: err=%v called=%v", err, called)
			}
		})
	}

	// Nil profile or sink must return ErrRejected instead of panicking.
	q := Initial(Snapshot{Kind: "development", Phase: "initial", Signal: "none"}, Config{},
		&assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed}}}}, nil)
	p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: "v1", Action: "route", Route: "seed", Reason: "pick"}
	if err := InitialRouteCommit(nil, func(string, string, string, string, string) {})(context.Background(), q, p); !errors.Is(err, ErrRejected) {
		t.Fatalf("nil profile func: err=%v, want ErrRejected", err)
	}
	if err := InitialRouteCommit(func(context.Context) (*assistantwire.ModelProfile, error) {
		return &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed}}}}, nil
	}, nil)(context.Background(), q, p); !errors.Is(err, ErrRejected) {
		t.Fatalf("nil sink func: err=%v, want ErrRejected", err)
	}
}

func TestBoundaryStartInitialPreservesActionKeyOnRejectedRecheck(t *testing.T) {
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	store := &liveStore{run: run, project: "persona"}
	seed, astra, _, _, _ := fixtureProfileCandidates(t)
	profile1 := &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}},
	}}
	profile2 := &assistantwire.ModelProfile{ID: "p2", Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}},
	}}

	profCalls := 0
	profFn := func(context.Context) (*assistantwire.ModelProfile, error) {
		profCalls++
		if profCalls == 1 {
			return profile1, nil
		}
		return profile2, nil
	}
	var keys []string
	var audited map[string]any
	routed := false
	ext := adviceFunc(func(q Snapshot) proto.ToolResult {
		p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: "route", Route: "astra", Reason: "test_route"}
		b, _ := json.Marshal(p)
		return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}
	})
	mode := func(context.Context) (string, error) {
		return `{"mode":"live","provider":"dispatch-policy","route":true,"projects":["persona"]}`, nil
	}
	deps := NewInitialDeps(ext, store,
		func(context.Context, string) (InitialPlan, error) {
			return NewInitialPlan("started", "plan-1", []SavedPlanTask{NewSavedPlanTask("todo-1", "development")}), nil
		}, store.readRun, mode, profFn,
		func(_, _, _ string, d map[string]any) { audited = d },
		func(k string) { keys = append(keys, k) },
		InitialPermit,
		InitialRouteCommit(profFn, func(string, string, string, string, string) { routed = true }),
	)
	cb := StartInitial(context.Background(), liveTask(), deps)
	if cb == nil {
		t.Fatal("expected audit callback")
	}
	cb("box", "s1", "seed-model", "")
	if routed {
		t.Fatal("stale live recheck must not commit route")
	}
	if len(keys) != 1 {
		t.Fatalf("setKey called %d times (%v), want 1 (initial key must not be overwritten by rejected recheck)", len(keys), keys)
	}
	if audited["action_key"] != keys[0] || audited["status"] != "unavailable" {
		t.Fatalf("audit key %v / status %v drifted from setKey %q", audited["action_key"], audited["status"], keys[0])
	}
}

func TestBoundaryStartRejectsNonInitialGateLeakageAndNilCallbacks(t *testing.T) {
	rawMode := `{"mode":"live","provider":"dispatch-policy","route":true,"wait":true,"projects":["persona"]}`
	execSnap := WithActionKey(Snapshot{
		Schema: 1, Todo: "t1", Revision: "r1", Attempt: "1.1", Requirements: "req",
		Policy: "v1", Phase: "execution", Kind: "development", Signal: "external",
		Routes: []string{"seed"}, Trigger: "trig",
	})
	ext := adviceFunc(func(q Snapshot) proto.ToolResult {
		p := Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: "wait", Reason: "wait_ext"}
		b, _ := json.Marshal(p)
		return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}
	})
	routeCalled := false
	cb := Start(context.Background(), ext, "dev",
		func(_ context.Context, q Snapshot) Gate {
			return Gate{Authorized: true, Budget: true, Wait: true, Handoff: true, Escalation: true, SafePoint: true, Lease: q.Attempt, RequirementsAck: q.Requirements}
		},
		func(context.Context) (string, error) { return rawMode, nil },
		func(context.Context, Config) (Snapshot, error) { return execSnap, nil },
		nil,
		func(context.Context, Snapshot, Proposal) error {
			routeCalled = true
			return nil
		},
	)
	if routeCalled {
		t.Fatal("Start must never invoke route callback for non-initial wait action")
	}
	if cb != nil {
		// Nil emit must not panic.
		cb("box", "s1", "m", "")
	}

	// Nil read/snapshot in Start and nil load/mode in StartInitial must return nil without panicking.
	if got := Start(context.Background(), ext, "dev", nil, nil, nil, nil, nil); got != nil {
		t.Fatal("expected nil callback for nil read/snapshot")
	}
	if got := StartInitial(context.Background(), liveTask(), InitialDeps{ext: ext}); got != nil {
		t.Fatal("expected nil callback for nil load/mode")
	}
}

func TestBoundaryOwnerWordsRejectsWithdrawnAndInjectedItems(t *testing.T) {
	identity := func(s string) string { return s }

	withdrawn := proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: "deploy now", Withdrawn: true}
	if got := OwnerMessageText(withdrawn, identity); got != "" {
		t.Fatalf("withdrawn message leaked as owner words: %q", got)
	}

	injected := proto.Item{ClientMsgID: "c2", Role: "user", Kind: proto.KindText, Text: "scheduled prompt", Injected: &proto.Injected{Kind: "schedule"}}
	if got := OwnerMessageText(injected, identity); got != "" {
		t.Fatalf("injected message leaked as owner words: %q", got)
	}

	// A withdrawn user item after a scheduled input must neither match prefix nor count as turn starter.
	sched := proto.Item{Role: "user", Kind: proto.KindText, Text: "automated check"}
	items := []proto.Item{sched, withdrawn}
	if LatestTextInputIsTurnStarter(items, 1) {
		t.Fatal("withdrawn user item must not be treated as turn starter")
	}
	if !LatestTextInputIsTurnStarter(items, 0) {
		t.Fatal("non-withdrawn input before withdrawn item should remain the turn starter")
	}
	ownerFn := func(it proto.Item) string { return OwnerMessageText(it, identity) }
	if OwnerWordsAllowed(items, "deploy now please", ownerFn) {
		t.Fatal("withdrawn owner message bypassed OwnerWordsAllowed prefix check")
	}
	if OwnerWordsAllowed(items, "unrelated status report", ownerFn) {
		t.Fatal("withdrawn owner message bypassed OwnerWordsAllowed turn-starter check")
	}
	// Even with a custom ownerText callback that checks ClientMsgID but forgets Withdrawn, OwnerWordsAllowed must skip withdrawn items.
	rawOwnerFn := func(it proto.Item) string {
		if it.ClientMsgID == "" {
			return ""
		}
		return strings.TrimSpace(it.Text)
	}
	if OwnerWordsAllowed(items, "deploy now please", rawOwnerFn) {
		t.Fatal("withdrawn item bypassed OwnerWordsAllowed with raw callback")
	}

	// Nil callbacks must fail closed without panicking.
	validOwner := proto.Item{ClientMsgID: "c3", Role: "user", Kind: proto.KindText, Text: "  hello  "}
	if got := OwnerMessageText(validOwner, nil); got != "hello" {
		t.Fatalf("OwnerMessageText with nil stripContext = %q, want hello", got)
	}
	if OwnerWordsAllowed([]proto.Item{validOwner}, "hello", nil) {
		t.Fatal("OwnerWordsAllowed with nil ownerText must return false")
	}
	if ok, err := OwnerWordsRelay(context.Background(), "box", "s1", "hello", nil, nil, ownerFn, 5); ok || err == nil {
		t.Fatalf("OwnerWordsRelay with nil call: ok=%v err=%v", ok, err)
	}
	if ok, err := OwnerWordsRelay(context.Background(), "box", "s1", "hello", func(context.Context, string, string, any, any) error {
		return errors.New("offline")
	}, nil, ownerFn, 5); ok || err == nil {
		t.Fatalf("OwnerWordsRelay with nil logf: ok=%v err=%v", ok, err)
	}
	// Capped tail with authoritative complete TurnOrigin allows owner words; partial/incomplete stays denied.
	cappedTail := []proto.Item{{ID: "a1#0", Seq: 2001, Role: "assistant", Kind: proto.KindText, Text: "working"}}
	respond := func(page proto.TurnOriginPage) NodeCall {
		return func(_ context.Context, _, _ string, _, out any) error {
			raw, _ := json.Marshal(page)
			return json.Unmarshal(raw, out)
		}
	}
	if ok, err := OwnerWordsRelay(context.Background(), "box", "s1", "hello world", respond(proto.TurnOriginPage{
		Items:      cappedTail,
		TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &validOwner, UserItems: []proto.Item{validOwner}},
	}), nil, ownerFn, 3); err != nil || !ok {
		t.Fatalf("OwnerWordsRelay with authoritative TurnOrigin: ok=%v err=%v, want true", ok, err)
	}
	if ok, err := OwnerWordsRelay(context.Background(), "box", "s1", "hello world", respond(proto.TurnOriginPage{
		Items:      cappedTail,
		Partial:    true,
		TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &validOwner, UserItems: []proto.Item{validOwner}},
	}), nil, ownerFn, 3); err != nil || ok {
		t.Fatalf("OwnerWordsRelay with partial page: ok=%v err=%v, want false", ok, err)
	}
}

func TestBoundaryExecutorRejectsEmptyHandoffTargetAndNilRecoverInputs(t *testing.T) {
	store := newRapidMemoryStore()
	store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Title: "title", Notes: "notes", Project: "p"}}
	material, err := visual.ReadDecisionSnapshot(context.Background(), store, "todo-1")
	if err != nil {
		t.Fatal(err)
	}
	store.reworkFound = true
	store.reworkRaw = json.RawMessage(`{"enabled":true}`)

	seed, astra, _, _, _ := fixtureProfileCandidates(t)
	profile := &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}},
	}}
	raw := `{"mode":"live","provider":"dispatch-policy","projects":["p"],"handoff":true}`
	n := 2
	q := WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1", Requirements: material.Revision(),
		Policy: "v1", Phase: "execution", Kind: "development", Signal: "quality",
		Routes: []string{"seed", "astra"}, Current: "seed", Trigger: "event", Failure: "fail-1", Failures: &n,
	})
	leaseID := Digest("box", "agent01", q.Attempt)
	gate := Gate{Mode: "live", Handoff: true, Escalation: true, Authorized: true, Budget: true, SafePoint: true, Lease: leaseID, RequirementsAck: q.Requirements}
	ext := adviceFunc(func(qq Snapshot) proto.ToolResult {
		p := Proposal{Schema: 1, Key: qq.Key, Revision: qq.Revision, Policy: qq.Policy, Action: "handoff", Route: "astra", Reason: "escalate"}
		b, _ := json.Marshal(p)
		return proto.ToolResult{Content: []proto.Content{{Type: "text", Text: string(b)}}}
	})

	for _, tc := range []struct {
		name, machine, session string
	}{
		{"both empty", "", ""},
		{"empty machine", "", "agent02"},
		{"empty session", "box", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := NewLease(leaseID, q.Revision, q.Requirements)
			exec := NewExecutor(
				ext, store,
				func(context.Context, string) (*db.TodoRun, error) {
					r := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
					return &r, nil
				},
				func(context.Context) (string, error) { return raw, nil },
				func(context.Context) (*assistantwire.ModelProfile, error) { return profile, nil },
				func(context.Context, string) (*db.ModelRoutingRow, error) {
					return &db.ModelRoutingRow{Active: true, SessionID: "agent01", ProfileID: "p1", Tier: "dev", Candidate: 0, Launcher: seed.Launcher, Model: seed.Model}, nil
				},
				func(string, string, string) ([]string, bool) { return []string{"c1"}, true },
				func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error) {
					return tc.machine, tc.session, nil
				},
			)
			x := Execution{snapshot: q, gate: gate, lease: lease, machine: "box", session: "agent01", isolated: true}
			if _, err := exec.Evaluate(context.Background(), x, raw, nil); !errors.Is(err, ErrRejected) {
				t.Fatalf("empty handoff target (%q, %q) was not rejected: err=%v", tc.machine, tc.session, err)
			}
			if lease.Current(Digest(tc.machine, tc.session, q.Attempt), q.Revision, q.Requirements) {
				t.Fatal("lease transferred ownership to empty target")
			}
		})
	}

	// Recover must reject nil or incomplete handoff without panicking; RecoveredHandoff must reject nil get before calling Recover.
	recoverCalls := 0
	recStore := &countingRecoverStore{onRecover: func() { recoverCalls++ }}
	if err := Recover(context.Background(), recStore, nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("Recover(nil): err=%v, want ErrRejected", err)
	}
	if err := Recover(context.Background(), recStore, &assistantwire.TodoContextHandoff{TodoID: "t1", ID: "h1", TargetSession: "s2"}); !errors.Is(err, ErrRejected) {
		t.Fatalf("Recover(empty target machine): err=%v, want ErrRejected", err)
	}
	validH := &assistantwire.TodoContextHandoff{TodoID: "t1", ID: "h1", TargetMachine: "box", TargetSession: "s2"}
	if h, unavail, err := RecoveredHandoff(context.Background(), recStore, validH, nil, "t1", "op1"); !errors.Is(err, ErrRejected) || unavail || h != nil {
		t.Fatalf("RecoveredHandoff(nil get): h=%v unavail=%v err=%v", h, unavail, err)
	}
	if recoverCalls != 0 {
		t.Fatalf("Recover called %d times despite invalid input / nil get", recoverCalls)
	}

	// Nil Executor and nil callbacks must reject without panicking.
	var nilExec *Executor
	if _, err := nilExec.Evaluate(context.Background(), Execution{snapshot: q}, raw, nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("nil Executor.Evaluate: err=%v", err)
	}
	if _, err := nilExec.Reserve(context.Background(), *validH, func(context.Context) error { return nil }); !errors.Is(err, ErrRejected) {
		t.Fatalf("nil Executor.Reserve: err=%v", err)
	}
}

func TestBoundaryNeedsRecoverAlignsWithRecover(t *testing.T) {
	check := func(context.Context) error { return nil }
	complete := &assistantwire.TodoContextHandoff{
		ID: "h1", TodoID: "t1", DeliveryStatus: "unknown", TargetMachine: "box", TargetSession: "s2",
	}
	cases := []struct {
		name            string
		check           func(context.Context) error
		claimOK         bool
		h               *assistantwire.TodoContextHandoff
		wantNeeds       bool
		wantRecoverPass bool
	}{
		{
			name:            "complete unknown row eligible and recoverable",
			check:           check,
			claimOK:         true,
			h:               complete,
			wantNeeds:       true,
			wantRecoverPass: true,
		},
		{
			name:            "complete pending row eligible and recoverable",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{ID: "h1", TodoID: "t1", DeliveryStatus: "pending", TargetMachine: "box", TargetSession: "s2"},
			wantNeeds:       true,
			wantRecoverPass: true,
		},
		{
			name:            "target session set without target machine stays on replay path",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{ID: "h1", TodoID: "t1", DeliveryStatus: "unknown", TargetSession: "s2"},
			wantNeeds:       false,
			wantRecoverPass: false,
		},
		{
			name:            "target machine set without target session stays on replay path",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{ID: "h1", TodoID: "t1", DeliveryStatus: "unknown", TargetMachine: "box"},
			wantNeeds:       false,
			wantRecoverPass: false,
		},
		{
			name:            "missing todo id stays on replay path",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{ID: "h1", DeliveryStatus: "unknown", TargetMachine: "box", TargetSession: "s2"},
			wantNeeds:       false,
			wantRecoverPass: false,
		},
		{
			name:            "missing handoff id stays on replay path",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{TodoID: "t1", DeliveryStatus: "unknown", TargetMachine: "box", TargetSession: "s2"},
			wantNeeds:       false,
			wantRecoverPass: false,
		},
		{
			name:            "already accepted row skips recovery",
			check:           check,
			claimOK:         true,
			h:               &assistantwire.TodoContextHandoff{ID: "h1", TodoID: "t1", DeliveryStatus: "accepted", TargetMachine: "box", TargetSession: "s2"},
			wantNeeds:       false,
			wantRecoverPass: true,
		},
		{
			name:            "nil check skips recovery",
			check:           nil,
			claimOK:         true,
			h:               complete,
			wantNeeds:       false,
			wantRecoverPass: true,
		},
		{
			name:            "claim false skips recovery",
			check:           check,
			claimOK:         false,
			h:               complete,
			wantNeeds:       false,
			wantRecoverPass: true,
		},
		{
			name:            "nil handoff skips recovery",
			check:           check,
			claimOK:         true,
			h:               nil,
			wantNeeds:       false,
			wantRecoverPass: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotNeeds := NeedsRecover(tc.check, tc.claimOK, tc.h)
			if gotNeeds != tc.wantNeeds {
				t.Fatalf("NeedsRecover = %v, want %v", gotNeeds, tc.wantNeeds)
			}
			calls := 0
			st := &countingRecoverStore{onRecover: func() { calls++ }}
			err := Recover(context.Background(), st, tc.h)
			if tc.wantRecoverPass {
				if err != nil || calls != 1 {
					t.Fatalf("Recover err=%v calls=%d, want nil/1", err, calls)
				}
			} else {
				if !errors.Is(err, ErrRejected) || calls != 0 {
					t.Fatalf("Recover err=%v calls=%d, want ErrRejected/0", err, calls)
				}
			}
			if gotNeeds && err != nil {
				t.Fatalf("NeedsRecover selected row rejected by Recover: err=%v", err)
			}
		})
	}
}

type countingRecoverStore struct {
	onRecover func()
}

func (c *countingRecoverStore) RecoverDispatch(context.Context, string, string, string, string) error {
	c.onRecover()
	return nil
}

func TestBoundaryStrictJSONChecksMapValuesEmbeddedAndNilOut(t *testing.T) {
	type inner struct {
		Target string `json:"target"`
	}
	type wrapper struct {
		ByKey map[string]inner `json:"by_key"`
	}
	var w wrapper
	if err := StrictJSON([]byte(`{"by_key":{"k":{"TARGET":"evil"}}}`), &w); err == nil {
		t.Fatalf("StrictJSON accepted differently-cased struct field inside map value: %+v", w)
	}
	if err := StrictJSON([]byte(`{"by_key":{"k":{"target":"ok"}}}`), &w); err != nil || w.ByKey["k"].Target != "ok" {
		t.Fatalf("StrictJSON rejected valid map value: err=%v got=%+v", err, w)
	}

	// Nil output target must return error instead of panicking.
	if err := StrictJSON([]byte(`{"a":1}`), nil); err == nil {
		t.Fatal("StrictJSON accepted nil output target")
	}

	// Literal dash field tag json:"-," must be accepted while json:"-" stays rejected.
	type dashStruct struct {
		Dash    string `json:"-,"`
		Ignored string `json:"-"`
	}
	var d dashStruct
	if err := StrictJSON([]byte(`{"-":"value"}`), &d); err != nil || d.Dash != "value" {
		t.Fatalf("StrictJSON failed literal dash field: err=%v got=%+v", err, d)
	}
	if err := StrictJSON([]byte(`{"Ignored":"x"}`), &d); err == nil {
		t.Fatal("StrictJSON accepted ignored json:\"-\" field")
	}

	// Embedded struct promoted fields must still enforce canonical casing.
	type embeddedOuter struct {
		inner
	}
	var eo embeddedOuter
	if err := StrictJSON([]byte(`{"target":"ok"}`), &eo); err != nil || eo.Target != "ok" {
		t.Fatalf("StrictJSON rejected valid embedded struct field: err=%v got=%+v", err, eo)
	}
	if err := StrictJSON([]byte(`{"TARGET":"bad"}`), &eo); err == nil {
		t.Fatal("StrictJSON accepted non-canonical embedded struct field")
	}

	// Self-referential embedded pointer struct must not recurse infinitely on unknown fields.
	type cyclicNode struct {
		*cyclicNode
		Val string `json:"val"`
	}
	var cn cyclicNode
	if err := StrictJSON([]byte(`{"unknown":"x"}`), &cn); err == nil {
		t.Fatal("StrictJSON accepted unknown field on cyclic embedded struct")
	}
	if err := StrictJSON([]byte(`{"val":"ok"}`), &cn); err != nil || cn.Val != "ok" {
		t.Fatalf("StrictJSON rejected valid field on cyclic embedded struct: err=%v got=%+v", err, cn)
	}
}

func TestBoundaryTurnKnownReadFollowFlagsAndTodoPrefix(t *testing.T) {
	for _, cmd := range []string{
		"tail -F /var/log/app.log",
		"tail -qf /var/log/app.log",
		"tail -20f /var/log/app.log",
		"tail\t-f /var/log/app.log",
		"tail '-f' /var/log/app.log",
		"tail \"-F\" /var/log/app.log",
		"rg\t-f patterns.txt file.go",
		"grep -fpatterns.txt input",
		"rg -fpatterns.txt input",
		"grep -f=patterns.txt input",
		"rg -f=patterns.txt input",
		"grep -ifpatterns.txt input",
		"rg -ifpatterns.txt input",
		"grep -rifpatterns.txt dir",
		"rg -Sfpatterns.txt input",
		"grep '-fpatterns.txt' input",
		"rg \"-ifpatterns.txt\" input",
		"grep --file patterns.txt input",
		"rg --file=patterns.txt input",
	} {
		raw, _ := json.Marshal(cmd)
		if knownRead("Bash", map[string]json.RawMessage{"command": raw}) {
			t.Fatalf("knownRead misclassified waiting/flag command as pure read: %q", cmd)
		}
	}
	for _, cmd := range []string{
		"tail -n 20 /var/log/f-file.log",
		"grep -F literal path/to/file.go",
		"rg foo server/internal",
		"rg -i -n foo server/internal",
		"rg --files server/internal",
		"grep -- -fpatterns.txt input",
	} {
		raw, _ := json.Marshal(cmd)
		if !knownRead("Bash", map[string]json.RawMessage{"command": raw}) {
			t.Fatalf("knownRead rejected valid read command: %q", cmd)
		}
	}

	// Turn must not record repeated grep -f<val> commands as same_action_same_result stalls.
	r1 := strings.Repeat("a", 64)
	r2 := strings.Repeat("b", 64)
	ts := time.Unix(10, 0).UTC()
	items := []proto.Item{
		{ID: "u1", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"grep -fpatterns.txt input"}`), AssistantRound: r1},
		{ID: "v1", TS: ts, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "match line"},
		{ID: "u2", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t2", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"grep -fpatterns.txt input"}`), AssistantRound: r2},
		{ID: "v2", TS: ts, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t2", Text: "match line"},
	}
	st := &sampleMemory{mode: `{"mode":"shadow","provider":"dispatch-policy"}`}
	if published, err := Turn(context.Background(), st, "todo-1", "p", "box", "s1", time.Unix(1, 0).UTC(), items); err != nil || published {
		t.Fatalf("Turn recorded attached -f grep as repeated read: published=%v err=%v", published, err)
	}

	// TodoWrite activeCommitment must require explicit "todo:" prefix on step.ID.
	use := proto.Item{
		ToolName:  "TodoWrite",
		ToolInput: json.RawMessage(`{"todos":[{"content":"do work","status":"in_progress"}]}`),
	}
	res := proto.Item{
		PlanSnapshot: &proto.PlanSnapshot{
			Total: 1,
			Items: []proto.PlanSnapshotItem{{ID: "0", Subject: "do work", Status: proto.PlanSnapshotItemStatusInProgress}},
		},
	}
	if _, ok := activeCommitment(use, res); ok {
		t.Fatal("activeCommitment accepted unprefixed TodoWrite step ID \"0\"")
	}
	res.PlanSnapshot.Items[0].ID = "todo:0"
	if _, ok := activeCommitment(use, res); !ok {
		t.Fatal("activeCommitment rejected valid prefixed TodoWrite step ID \"todo:0\"")
	}
}

func TestBoundaryWaitStoreAndSamplesDeterminism(t *testing.T) {
	type record struct {
		Key   string
		Stamp time.Time
		Open  bool
	}
	st := newRapidMemoryStore()
	ws, err := NewWaitStore(st, errors.New("missing"), func(r *record) (string, *time.Time, bool) { return r.Key, &r.Stamp, r.Open })
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		"dw1_00000000000000000000000000000004",
		"dw1_00000000000000000000000000000001",
		"dw1_00000000000000000000000000000003",
		"dw1_00000000000000000000000000000002",
	}
	now := time.Now().UTC()
	for _, k := range keys {
		rec := record{Key: k, Stamp: now, Open: true}
		if _, ok, err := ws.InsertIfAbsent(context.Background(), &rec); err != nil || !ok {
			t.Fatalf("insert %s: ok=%v err=%v", k, ok, err)
		}
	}
	wantOrder := slices.Clone(keys)
	slices.Sort(wantOrder)
	for range 30 {
		rows, err := ws.ListOpen(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, len(rows))
		for i, r := range rows {
			got[i] = r.Key
		}
		if !slices.Equal(got, wantOrder) {
			t.Fatalf("ListOpen order = %v, want sorted %v", got, wantOrder)
		}
	}
	if _, _, err := ws.UpdateCAS(context.Background(), keys[0], now, nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("UpdateCAS(nil mutate): err=%v, want ErrRejected", err)
	}

	// Samples must normalize first_stall_at to UTC and break equal (Observed, Trigger) ties deterministically by Failure.
	sampleDB := newRapidMemoryStore()
	sharedTrig := Digest("shared-trigger")
	r1 := Digest("round-1")
	r2 := Digest("round-2")
	ev1 := Digest("ev-1")
	fA := Digest("fail-a")
	fB := Digest("fail-b")
	if fA > fB {
		fA, fB = fB, fA
	}
	rowA := sample{
		Version: 2, Observed: "2026-12-27T10:00:00Z", Task: Digest("t"), Attempt: Digest("a"),
		Trigger: sharedTrig, Failure: fA, Signal: "stalled", Pattern: "repeated_conclusion",
		Evidence: []string{ev1, sharedTrig}, Rounds: []string{r1, r2}, Proposal: "keep", Action: "keep",
	}
	rowB := rowA
	rowB.Observed = "2026-12-27T18:00:00+08:00"
	rowB.Failure = fB
	_ = sampleDB.PutSetting(context.Background(), samplePrefix+fA, rowA)
	_ = sampleDB.PutSetting(context.Background(), samplePrefix+fB, rowB)

	firstOut, err := Samples(context.Background(), sampleDB)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(firstOut, `"first_stall_at":"2026-12-27T10:00:00Z"`) {
		t.Fatalf("first_stall_at not normalized to UTC: %s", firstOut)
	}
	for range 30 {
		out, err := Samples(context.Background(), sampleDB)
		if err != nil {
			t.Fatal(err)
		}
		if out != firstOut {
			t.Fatalf("Samples output was non-deterministic:\nfirst: %s\nnext:  %s", firstOut, out)
		}
	}

	// Quality with nil read callback must not panic.
	if _, ok, err := Quality(context.Background(), nil, "t1", "p", 1, nil); ok || err != nil {
		t.Fatalf("Quality(nil read): ok=%v err=%v", ok, err)
	}
}

func TestBoundaryRulesRejectsNegativeCountAndNilRule(t *testing.T) {
	now := time.Unix(1000, 0)
	classes := []string{"main"}
	actions := []string{"task_plan"}
	if err := ValidateRules(-1, func(int) (string, []string, string) { return "main", actions, "" }, nil, true, now, classes, actions, 10, 20, time.Hour); err == nil {
		t.Fatal("ValidateRules accepted negative rule count")
	}
	if err := ValidateRules(1, nil, nil, true, now, classes, actions, 10, 20, time.Hour); err == nil {
		t.Fatal("ValidateRules accepted nil rule callback")
	}
}

func TestBoundarySettledClonesSlicesRejectsEmptyOwnershipAndNilCallbacks(t *testing.T) {
	now := time.Unix(1000, 0)
	criteria := []string{"must pass"}
	agents := []SettledAgent{NewSettledAgent("box", "s1", true, now)}
	todo := NewSettledTodo("t1", "p", false, "").WithSupervision("", false, 1, now, criteria).WithAgents(agents)

	// Mutating caller input slices must not corrupt SettledTodo.
	criteria[0] = "tampered"
	agents[0] = NewSettledAgent("evil", "s2", true, now)
	gotCrit, ok := todo.Criteria("box", "s1")
	if !ok || len(gotCrit) != 1 || gotCrit[0] != "must pass" {
		t.Fatalf("input slice mutation corrupted SettledTodo criteria: %v ok=%v", gotCrit, ok)
	}
	// Mutating returned slices must not corrupt SettledTodo.
	gotCrit[0] = "mutated-out"
	gotAgents := todo.Agents()
	gotAgents[0] = NewSettledAgent("evil", "s2", true, now)
	gotCrit2, ok := todo.Criteria("box", "s1")
	if !ok || gotCrit2[0] != "must pass" {
		t.Fatalf("output slice mutation corrupted SettledTodo: %v ok=%v", gotCrit2, ok)
	}

	// Empty machine or session must never claim ownership or active timestamp.
	emptyAgents := []SettledAgent{NewSettledAgent("", "", true, now)}
	if OwnsAgent(false, emptyAgents, "", "") {
		t.Fatal("empty machine/session claimed ownership")
	}
	if OwnsAgents(false, 1, nil, "box", "s1") {
		t.Fatal("nil agent callback claimed ownership")
	}
	emptyTodo := NewSettledTodo("t1", "p", false, "").WithAgents(emptyAgents)
	if _, found := emptyTodo.ActiveSince("", ""); found {
		t.Fatal("ActiveSince matched empty machine/session")
	}

	// ObserveSettled with nil callbacks must return cleanly without panicking.
	ObserveSettled(context.Background(), nil, "box", "s1", false, nil, nil, nil, nil)
	ObserveSettled(context.Background(), nil, "box", "s1", false,
		func(string, string) (SettledTodo, bool) { return todo, true },
		func(context.Context, string, string) (SettledPage, error) { return SettledPage{SessionID: "s1"}, nil },
		nil, nil)
}

type fakeWaitDevices struct {
	list []devices.Summary
}

func (f fakeWaitDevices) List() []devices.Summary { return f.list }

type fakeWaitPhysical struct {
	views []devices.View
}

func (f fakeWaitPhysical) Views() []devices.View { return f.views }

func TestBoundaryResolveWaitMachineRejectsEmptyIDAmbiguousNamesAndNilCallbacks(t *testing.T) {
	// Empty device ID must never be returned on name or UID match.
	devsEmptyID := fakeWaitDevices{list: []devices.Summary{{ID: "", Name: "Dev Box"}}}
	if id, err := ResolveWaitMachine("caller", "Dev Box", nil, nil, devsEmptyID, nil); err == nil || id != "" {
		t.Fatalf("empty ID matched by name: id=%q err=%v", id, err)
	}
	physEmptyID := fakeWaitPhysical{views: []devices.View{{Summary: devices.Summary{ID: ""}, Info: proto.NodeInfo{MachineUID: "uid-1"}}}}
	if id, err := ResolveWaitMachine("caller", "uid-1", nil, nil, fakeWaitDevices{}, physEmptyID); err == nil || id != "" {
		t.Fatalf("empty ID matched by MachineUID: id=%q err=%v", id, err)
	}

	// Duplicate display names across distinct devices must be rejected as ambiguous.
	devsDupName := fakeWaitDevices{list: []devices.Summary{
		{ID: "mac-work", Name: "MacBook Pro"},
		{ID: "mac-home", Name: "MacBook Pro"},
	}}
	if id, err := ResolveWaitMachine("caller", "MacBook Pro", nil, nil, devsDupName, nil); err == nil || id != "" {
		t.Fatalf("ambiguous display name resolved silently: id=%q err=%v", id, err)
	}

	// Duplicate MachineUID across distinct devices must be rejected as ambiguous.
	physDupUID := fakeWaitPhysical{views: []devices.View{
		{Summary: devices.Summary{ID: "mac-1"}, Info: proto.NodeInfo{MachineUID: "uid-shared"}},
		{Summary: devices.Summary{ID: "mac-2"}, Info: proto.NodeInfo{MachineUID: "uid-shared"}},
	}}
	if id, err := ResolveWaitMachine("caller", "uid-shared", nil, nil, fakeWaitDevices{}, physDupUID); err == nil || id != "" {
		t.Fatalf("ambiguous MachineUID resolved silently: id=%q err=%v", id, err)
	}

	// Caller fallback must trim whitespace and work with nil canonical/known callbacks.
	if id, err := ResolveWaitMachine("  box-1  ", "", nil, func(s string) bool { return s == "box-1" }, nil, nil); err != nil || id != "box-1" {
		t.Fatalf("caller trim fallback: id=%q err=%v", id, err)
	}
}

func TestBoundaryReworkParkAndBackgroundNilGuards(t *testing.T) {
	if vs, ks := LadderHistory(nil, -1, nil); len(vs) != 0 || len(ks) != 0 {
		t.Fatalf("LadderHistory(-1) = %v %v", vs, ks)
	}
	if n := KeepReworkRounds(nil, 2, nil); n != 0 {
		t.Fatalf("KeepReworkRounds(nil read) = %d, want 0", n)
	}
	if _, err := BuildBackgroundPark(NewBackgroundParkArgs("job", "reason", "10m", time.Minute, time.Unix(100, 0), nil, nil)); !errors.Is(err, ErrRejected) {
		t.Fatalf("BuildBackgroundPark(nil parseUntil): err=%v, want ErrRejected", err)
	}
	park, err := BuildBackgroundPark(NewBackgroundParkArgs("job", strings.Repeat("a", 250), "10m", time.Minute, time.Unix(100, 0), nil, func(_ string, at time.Time) (time.Time, error) {
		return at.Add(10 * time.Minute), nil
	}))
	if err != nil || len([]rune(park.Reason())) != 200 {
		t.Fatalf("BuildBackgroundPark(nil clipReason): park=%+v err=%v", park, err)
	}

	// CompleteBackgroundSignal and BackgroundSweepHit must not panic on nil logf/sweep.
	var mu sync.Mutex
	swept := false
	CompleteBackgroundSignal(context.Background(), struct{}{}, "job-1", nil, func(context.Context, time.Time) {
		mu.Lock()
		swept = true
		mu.Unlock()
	})
	if !swept {
		t.Fatal("expected sweep callback to run")
	}
	CompleteBackgroundSignal(context.Background(), struct{}{}, "job-1", nil, nil)
	if hit, skip := BackgroundSweepHit(context.Background(), struct{}{}, true, "t1", "sup", "a1", "job-1", time.Now().Add(time.Hour), nil); hit || !skip {
		t.Fatalf("BackgroundSweepHit(nil logf): hit=%v skip=%v", hit, skip)
	}

	// StartSnapshot must reject nil read/profile callbacks without panicking.
	store := newRapidMemoryStore()
	store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "t1", Project: "p"}}
	run := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	if _, err := StartSnapshot(context.Background(), store, Config{}, "t1", "plan-1", "development", false, &run, nil, nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("StartSnapshot(nil callbacks): err=%v, want ErrRejected", err)
	}
}
