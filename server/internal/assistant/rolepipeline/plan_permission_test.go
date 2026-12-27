package rolepipeline

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type permTestHost struct {
	ManagerHost
	doc      *assistantwire.RolePipeline
	launched map[[2]string]assistantwire.ResolvedLaunchWire
	observed map[[2]string]string
}

func (h permTestHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.doc, nil
}
func (h permTestHost) ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	r, ok := h.launched[[2]string{machine, session}]
	return r, ok
}
func (h permTestHost) ObservedMode(machine, session string) string {
	return h.observed[[2]string{machine, session}]
}

func TestPlanPermissionCustodyHelpers(t *testing.T) {
	if !CanGrantAutonomousBypass(proto.ModeBypass, false, false, "") {
		t.Fatal("expected bypassPermissions grant")
	}
	if CanGrantAutonomousBypass(proto.ModeBypass, false, true, "") {
		t.Fatal("deferred task must not grant autonomous bypass")
	}
	if !PlanTaskRestrictsWritePermission(false, false, string(proto.DriverPermissionModeAcceptEdits), "") {
		t.Fatal("acceptEdits must restrict write escalation")
	}
	if !PlanTaskRestrictsWritePermission(false, false, "", "workspace") {
		t.Fatal("workspace capability must restrict write escalation")
	}
	if PlanTaskRestrictsWritePermission(false, false, "", "") {
		t.Fatal("empty permission/capability should not restrict inherited full ceiling")
	}

	ctx := context.Background()
	h := permTestHost{
		doc: &assistantwire.RolePipeline{
			StageSessions: []assistantwire.RolePipelineStageSession{
				{StageIndex: 0, MachineID: "m1", SessionID: "s-ro", ReadOnly: true},
				{StageIndex: 1, MachineID: "m1", SessionID: "s-writer", ReadOnly: false},
			},
		},
		launched: map[[2]string]assistantwire.ResolvedLaunchWire{
			{"m1", "s-ro"}:     {Capability: "full", LegacyMode: proto.ModeBypass, Todo: "todo_1"},
			{"m1", "s-writer"}: {Capability: "full", LegacyMode: proto.ModeBypass, Todo: ""},
		},
	}
	noAgents := func(func(string, string)) {}
	if !HasBypassWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("expected non-readonly stage writer with full+bypassPermissions to pass")
	}
	if HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("unexpected restriction for full+bypassPermissions writer")
	}
	h.observed = map[[2]string]string{{"m1", "s-writer"}: string(proto.DriverPermissionModeAcceptEdits)}
	if !HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("live observed acceptEdits must restrict bypass escalation")
	}
	h.observed = nil
	h.launched[[2]string{"m1", "s-writer"}] = assistantwire.ResolvedLaunchWire{Capability: "workspace", LegacyMode: string(proto.DriverPermissionModeAcceptEdits), Todo: "todo_1"}
	if !HasRestrictedWriterCustody(ctx, h, "todo_1", noAgents) {
		t.Fatal("explicit workspace custody must restrict bypass escalation")
	}

	// Linked read-only stage sessions in todo.Agents must neither grant bypass custody nor trigger restricted writer custody.
	roOnly := permTestHost{
		doc: &assistantwire.RolePipeline{
			StageSessions: []assistantwire.RolePipelineStageSession{
				{StageIndex: 0, MachineID: "m1", SessionID: "s-ro", ReadOnly: true},
			},
		},
		launched: map[[2]string]assistantwire.ResolvedLaunchWire{
			{"m1", "s-ro"}: {Capability: "readonly", LegacyMode: proto.ModePlan, Todo: "todo_1"},
		},
	}
	emitRO := func(fn func(string, string)) { fn("m1", "s-ro") }
	if HasRestrictedWriterCustody(ctx, roOnly, "todo_1", emitRO) {
		t.Fatal("linked readonly stage session must not mark todo as having restricted writer custody")
	}
	roOnly.launched[[2]string{"m1", "s-ro"}] = assistantwire.ResolvedLaunchWire{Capability: "full", LegacyMode: proto.ModeBypass, Todo: "todo_1"}
	if HasBypassWriterCustody(ctx, roOnly, "todo_1", emitRO) {
		t.Fatal("linked readonly stage session must not grant bypass writer custody")
	}
}

func TestMatchPlanTaskIndex(t *testing.T) {
	type task struct {
		todo, reserved string
		skipped        bool
	}
	for _, tc := range []struct {
		name  string
		tasks []task
		index int
		named bool
		clear bool
	}{
		{"no tasks", nil, -1, false, true},
		{"named", []task{{todo: "other"}, {todo: "mine"}}, 1, true, true},
		{"named twice", []task{{todo: "mine"}, {todo: "mine"}}, -1, true, false},
		{"a name beats reservations", []task{{reserved: "mine"}, {reserved: "mine"}, {todo: "mine"}}, 2, true, true},
		{"reserved", []task{{}, {reserved: "mine"}}, 1, false, true},
		{"reserved twice", []task{{reserved: "mine"}, {reserved: "mine"}}, -1, false, false},
		{"only task names nobody", []task{{}}, 0, false, true},
		{"only task was skipped", []task{{skipped: true}}, -1, false, true},
		{"only task is reserved for another", []task{{reserved: "other"}}, -1, false, false},
		{"only task names another", []task{{todo: "other"}}, -1, false, true},
		{"two tasks name nobody", []task{{}, {}}, -1, false, true},
	} {
		index, named, clear := MatchPlanTaskIndex("mine", len(tc.tasks), func(i int) (string, string, bool) {
			return tc.tasks[i].todo, tc.tasks[i].reserved, tc.tasks[i].skipped
		})
		if index != tc.index || named != tc.named || clear != tc.clear {
			t.Errorf("%s: got %d, %v, %v; want %d, %v, %v", tc.name, index, named, clear, tc.index, tc.named, tc.clear)
		}
	}
}

func TestStagePermissionDecisionMatrix(t *testing.T) {
	const (
		bypass  = proto.ModeBypass
		edits   = string(proto.DriverPermissionModeAcceptEdits)
		defMode = proto.ModeDefault
	)
	for _, tc := range []struct {
		name           string
		hasBypass      bool
		hasRestricted  bool
		planOK         bool
		planReadonly   bool
		planDeferred   bool
		planPerm       string
		planCap        string
		globalTier     string
		callerCeiling  string
		callerRestrict bool
		roleMode       string
		wantMode       string
		wantCap        string
	}{
		{
			name:   "initial writer inherits global full access when unrestricted",
			planOK: true, globalTier: bypass, callerCeiling: "full",
			wantMode: bypass, wantCap: "full",
		},
		{
			name:   "initial writer respects lower explicit role permission mode under global full access",
			planOK: true, globalTier: bypass, callerCeiling: "full", roleMode: edits,
			wantMode: "", wantCap: "",
		},
		{
			name:   "initial writer fails closed when global tier is acceptEdits",
			planOK: true, globalTier: edits, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when global tier is default",
			planOK: true, globalTier: defMode, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when caller is restricted (guest/inbox/outward/taint)",
			planOK: true, globalTier: bypass, callerCeiling: "full", callerRestrict: true,
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when caller ceiling is below full",
			planOK: true, globalTier: bypass, callerCeiling: "workspace",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when plan explicitly requests workspace capability",
			planOK: true, planCap: "workspace", globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when plan explicitly requests acceptEdits",
			planOK: true, planPerm: edits, globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when plan is readonly or deferred",
			planOK: true, planReadonly: true, globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:   "initial writer fails closed when plan is unread or ambiguous",
			planOK: false, globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:          "restricted prior writer never escalates even under global full access",
			hasRestricted: true, planOK: true, globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
		{
			name:      "prior bypass custody preserves bypass under explicit bypass plan even if global tier is default",
			hasBypass: true, planOK: true, planPerm: bypass, globalTier: defMode, callerCeiling: "workspace",
			wantMode: bypass, wantCap: "full",
		},
		{
			name:      "prior bypass custody fails closed when plan restricts writes",
			hasBypass: true, planOK: true, planPerm: edits, globalTier: bypass, callerCeiling: "full",
			wantMode: "", wantCap: "workspace",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotMode, gotCap := StagePermissionDecision(
				tc.hasBypass, tc.hasRestricted,
				tc.planOK, tc.planReadonly, tc.planDeferred,
				tc.planPerm, tc.planCap,
				tc.globalTier, tc.callerCeiling,
				tc.callerRestrict, tc.roleMode,
			)
			if gotMode != tc.wantMode || gotCap != tc.wantCap {
				t.Fatalf("StagePermissionDecision() = (%q, %q), want (%q, %q)", gotMode, gotCap, tc.wantMode, tc.wantCap)
			}
		})
	}
}

func TestPreserveWritablePlanTaskAndSkipReadonlyStageConfirmation(t *testing.T) {
	if !PreserveWritablePlanTask(true, false) {
		t.Fatal("writable pipeline starting with readonly Stage 0 must preserve persisted TaskPlan permissions")
	}
	if PreserveWritablePlanTask(true, true) || PreserveWritablePlanTask(false, false) {
		t.Fatal("only readonly Stage 0 on a writable task should defer plan mutation")
	}
	if !SkipReadonlyStageConfirmation(true, false, proto.ModePlan) {
		t.Fatal("readonly Stage 0 plan preview must not overwrite writable pipeline task permissions")
	}
	if SkipReadonlyStageConfirmation(true, true, proto.ModePlan) || SkipReadonlyStageConfirmation(false, false, proto.ModePlan) || SkipReadonlyStageConfirmation(true, false, proto.ModeBypass) {
		t.Fatal("SkipReadonlyStageConfirmation matched unexpectedly")
	}
}
