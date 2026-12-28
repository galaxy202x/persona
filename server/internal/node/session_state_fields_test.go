//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// recordFieldRules says whose value each field has after an operation made one record of two: "own" is the record this
// node has, "in" the one that comes to it (the hub's copy, the start's, the switch's, the one from before the switch).
// testkit.FieldRule lists the rules. Each field is in one line, tried with nothing else set but a launcher, a directory
// and a start time; what depends on another field is in recordFieldCases. put is also putBack over an earlier record.
var recordFieldRules = []struct{ load, put, adopt, restore, fields string }{
	// Restrictions: no operation drops one.
	{"both", "both", "both", "both", "BoundaryConstraints"},
	{"own|in", "own|in", "own|in", "own|in", "DispatchReadonly EnforceReadonlyRuntime"},
	{"own", "in", "own", "own", "EnforceReadonlyOSSandbox"},
	{"own|in", "own|in", "own|in", "own", "RemoteAgent Visitor"},
	{"own|in", "own|in", "own", "own", "Guest GuestKind GuestRoomID RevokedGuestRoomID"},
	{"both", "both", "both", "own", "ContentTaint"},
	{"own", "own|in", "own", "own", "contentTaintCleared GuestWebRead"},
	// What a start and a switch decide.
	{"own|in", "in|own", "in|own", "in|own", "Launcher Cwd StartedAt MCPPolicy"},
	{"own", "in", "in", "in", "Model ModelFingerprint ModelEffort PlanThen EngineRuntime"},
	{"own", "in", "in", "own", "ModelSource Pane PendingModel EngineHistory PendingHandoff"},
	{"own", "in", "in", "none", "PendingSwitch"},
	{"none", "none", "none", "none", "paneRun"},
	// What a start hands on when it says nothing of it.
	{"own|in", "in|own", "own", "own", "CompactProfile VisitorProcess InheritedTitle SystemPrompt RouterPreassignedID StartOpID"},
	{"in", "own", "own", "own", "CompactInstructions"}, // goes with CompactProfile
	{"in|own", "own|in", "own", "own", "SessionProfile"},
	{"both", "both", "own", "own", "Opening"},
	// What later writers own: a start's older copy does not replace it.
	{"in+own", "own|in", "own+in", "own", "SegmentInputs"},
	{"own|in", "own|in", "own", "own", "SegmentOperation LaunchTranscript TodoCreationID RuntimeAssistant"},
	{"own", "own|in", "own", "own", "CreationID IsSubagent OrcaBackendWorkspace"},
	{"max", "max", "own", "own", "RetiredAtEpoch MinSegmentEpoch"},
	{"own", "max", "own", "own", "StopCauseAt"},
	{"own", "in|own", "own", "own", "RanAt OrcaTerminal"},
	{"own|in", "own", "own", "own", "CodexGoalPause"},
	{"in|own", "own", "own", "own", "DiscussionLedger"}, // two readable ledgers: compaction/discussion
	{"own", "own", "own", "own", "SegmentRetired ExternalResume Compaction AutomaticCompacts IdleCompaction AgyIdleUncompactable AgyIdleCompacted"},
	// The rest is the record's own, and a start writes it anew.
	{"own|in", "in", "own", "own", "SideOf SidePromoted"},
	{"own", "in", "own", "own", `Incarnation StopCause ParentSessionID ParentMachineID SubagentOrigin
		TaskInstructions TaskInstructionFile TaskInstructionChannel ReclaimedHerdr PersonaTab CodexStartTier ModelFromRecovery
		TaskExecution Origin OriginKnown ConfigDir TaskID WorkspaceID WorkspaceHost WorkspaceLabel IsMain IsLeader
		SupervisionInstructions SupervisionRole StyleInstructions AwaitingFirstMessage FreshFork MainCompactWindow
		PlanSelfEntered AppMode AppModeExplicit AppModeAt AutoDegraded AppEffort DesktopImportPlan DesktopPendingModel
		DesktopPendingEffort DesktopSeedRetry Tasks RecoveryPending RecoveryHookPending Ultracode ModelRecovery
		FollowsSetting RoundForkOf StartTitle PendingRewindAnchor PendingRewindCutUUID PendingRewindReset
		PendingRewindCut RewindCuts RewindHeld`},
}

// combinedFields are this node's value, the other record's and what the two make, for the "both" fields and for a type
// FieldSample cannot fill.
var combinedFields = map[string][3]any{
	"BoundaryConstraints": {&proto.BoundaryConstraints{NoOutwardSend: true, DeniedTools: []string{"bash"}}, &proto.BoundaryConstraints{NoGitPushMerge: true, DeniedTools: []string{"edit"}},
		&proto.BoundaryConstraints{NoOutwardSend: true, NoGitPushMerge: true, DeniedTools: []string{"bash", "edit"}}},
	"ContentTaint": {&proto.ContentTaint{SourceClass: proto.TaintSourceWeb, Origin: "own", Hops: 3}, &proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Hops: 1},
		&proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Origin: "own", Hops: 3}},
	"CompactProfile": {compaction.Delivery(), compaction.Discussion()},
	"Opening":        {testOpening(1, "own", false), testOpening(2, "in", false), testOpening(2, "in", false)},
}

func testOpening(revision int, text string, refresh bool) *record.OpeningRecord {
	r := new(record.OpeningRecord)
	if err := json.Unmarshal(fmt.Appendf(nil, `{"version":1,"revision":%d,"fixed_instructions":%q,"needs_refresh":%v}`, revision, text, refresh), r); err != nil {
		panic(err)
	}
	return r
}

const recordFieldID = "00000000-0000-4000-8000-000000000003"

var recordOperations = map[string]func(s *stateFile, in sessionState){
	"load":     func(s *stateFile, in sessionState) { s.merge(map[string]sessionState{recordFieldID: in}) },
	"put":      func(s *stateFile, in sessionState) { s.put(recordFieldID, in) },
	"put back": func(s *stateFile, in sessionState) { s.putBack(recordFieldID, in, true) },
	"adopt":    func(s *stateFile, in sessionState) { s.adoptSwitch(recordFieldID, in) },
	"restore":  func(s *stateFile, in sessionState) { s.restoreLaunch(recordFieldID, in, true, "other") },
}

func requireRecord(t *testing.T, got, want sessionState) {
	t.Helper()
	testkit.SameFields(t, &got, &want)
}

// Every field of a record, through every operation that makes one of two, with both, one and neither of them having it.
func TestStateFieldPrecedence(t *testing.T) {
	ruled := map[string]int{}
	for _, row := range recordFieldRules {
		for _, name := range strings.Fields(row.fields) {
			ruled[name]++
			var zero sessionState
			typ := testkit.Field(&zero, name).Type()
			own, in, both := testkit.FieldSample(typ, "own"), testkit.FieldSample(typ, "in"), reflect.Value{}
			if c, ok := combinedFields[name]; ok {
				own, in, both = reflect.ValueOf(c[0]), reflect.ValueOf(c[1]), reflect.ValueOf(c[2])
			}
			if own.IsZero() || in.IsZero() {
				t.Fatalf("give combinedFields a value for %s (%s)", name, typ)
			}
			none := reflect.Zero(typ)
			for op, rule := range map[string]string{"load": row.load, "put": row.put, "put back": row.put, "adopt": row.adopt, "restore": row.restore} {
				for has, v := range map[string][2]reflect.Value{"both": {own, in}, "both, exchanged": {in, own}, "own": {own, none}, "in": {none, in}, "neither": {none, none}} {
					t.Run(name+"/"+op+"/"+has, func(t *testing.T) {
						base := sessionState{Launcher: "launcher", Cwd: "/w", StartedAt: time.Unix(9, 0).UTC()}
						ours, theirs, want := base, base, base
						testkit.Field(&ours, name).Set(v[0])
						testkit.Field(&theirs, name).Set(v[1])
						testkit.Field(&want, name).Set(testkit.FieldRule(rule, v[0], v[1], both))
						s, sent := newState(), []sessionState(nil)
						s.persist = func(_ string, v sessionState) { sent = append(sent, v) }
						s.Sessions[recordFieldID] = ours
						recordOperations[op](s, theirs)
						requireRecord(t, s.Sessions[recordFieldID], want)
						if op == "load" && len(sent) != 0 || op != "load" && (len(sent) != 1 || !reflect.DeepEqual(sent[0], s.Sessions[recordFieldID])) {
							t.Errorf("sent the hub %+v", sent)
						}
					})
				}
			}
		}
	}
	for f := range reflect.TypeFor[sessionState]().Fields() {
		if ruled[f.Name] != 1 {
			t.Errorf("sessionState.%s is in %d lines of recordFieldRules, want one: say whose value each operation keeps", f.Name, ruled[f.Name])
		}
	}
}

// recordFieldCases are the fields whose value depends on another one's, for each of the operations in ops.
var recordFieldCases = []struct {
	name, ops     string
	own, in, want sessionState
}{
	// An empty guest list is a revoked guest, not a list nobody filled in.
	{"a revoked guest from the hub", "load", sessionState{Guest: []string{"a"}, GuestKind: guestMeeting, GuestRoomID: "room"}, sessionState{Guest: []string{}},
		sessionState{Guest: []string{}, GuestKind: guestMeeting, RevokedGuestRoomID: "room"}},
	{"a revoked guest over an ordinary record", "load", sessionState{}, sessionState{Guest: []string{}}, sessionState{Guest: []string{}, GuestKind: "revoked"}},
	{"a revoked guest over an ordinary record", "put", sessionState{}, sessionState{Guest: []string{}}, sessionState{Guest: []string{}}},
	{"a revoked guest over an ordinary record", "adopt,restore", sessionState{}, sessionState{Guest: []string{}}, sessionState{}},
	{"a revoked guest stays one", "load,put,adopt,restore", sessionState{Guest: []string{}}, sessionState{Guest: []string{"a"}}, sessionState{Guest: []string{}}},
	{"a named kind over revoked", "load,put", sessionState{GuestKind: "revoked"}, sessionState{GuestKind: guestMeeting}, sessionState{GuestKind: guestMeeting}},
	// The first runtime a readonly session is bound to stays, with the weaker of its own sandbox evidence.
	{"readonly, same runtime", "load,put,adopt,restore", sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}, sessionState{EnforceReadonlyRuntime: "r1"}, sessionState{EnforceReadonlyRuntime: "r1"}},
	{"readonly, no upgrade", "load,put,adopt,restore", sessionState{EnforceReadonlyRuntime: "r1"}, sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}, sessionState{EnforceReadonlyRuntime: "r1"}},
	{"readonly, other runtime", "load,put,adopt,restore", sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}, sessionState{EnforceReadonlyRuntime: "r2"},
		sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}},
	{"readonly, first runtime", "load,put,adopt,restore", sessionState{}, sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}, sessionState{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}},
	// A cleared taint stays cleared until something taints the session again.
	{"a cleared taint", "load", sessionState{contentTaintCleared: true}, sessionState{ContentTaint: combinedTaint}, sessionState{contentTaintCleared: true}},
	{"a cleared taint", "put,adopt", sessionState{contentTaintCleared: true}, sessionState{ContentTaint: combinedTaint}, sessionState{ContentTaint: combinedTaint}},
	{"clearing a taint", "put", sessionState{ContentTaint: combinedTaint}, sessionState{contentTaintCleared: true}, sessionState{contentTaintCleared: true}},
	// The later stop's cause goes with its time.
	{"an older stop", "put", sessionState{StopCause: proto.StopUser, StopCauseAt: 5}, sessionState{StopCause: proto.StopExit, StopCauseAt: 4}, sessionState{StopCause: proto.StopUser, StopCauseAt: 5}},
	{"a stop at the same time", "put", sessionState{StopCause: proto.StopUser, StopCauseAt: 5}, sessionState{StopCause: proto.StopExit, StopCauseAt: 5}, sessionState{StopCause: proto.StopExit, StopCauseAt: 5}},
	{"a stop from elsewhere", "load,adopt,restore", sessionState{StopCause: proto.StopUser, StopCauseAt: 5}, sessionState{StopCause: proto.StopExit, StopCauseAt: 6}, sessionState{StopCause: proto.StopUser, StopCauseAt: 5}},
	// Receipts: each once, the older record's first; a start's own only when there are none.
	{"the same receipts", "load", sessionState{SegmentInputs: []string{"x", "b"}}, sessionState{SegmentInputs: []string{"a", "x"}}, sessionState{SegmentInputs: []string{"a", "x", "b"}}},
	{"the same receipts", "adopt", sessionState{SegmentInputs: []string{"x", "b"}}, sessionState{SegmentInputs: []string{"a", "x"}}, sessionState{SegmentInputs: []string{"x", "b", "a"}}},
	{"the same receipts", "put", sessionState{}, sessionState{SegmentInputs: []string{"a", "a"}}, sessionState{SegmentInputs: []string{"a"}}},
	// An opening of the same revision that is to be refreshed wins; a visitor has none.
	{"an opening to refresh", "load,put", sessionState{Opening: testOpening(1, "own", true)}, sessionState{Opening: testOpening(1, "in", false)}, sessionState{Opening: testOpening(1, "own", true)}},
	{"an opening to refresh", "load,put", sessionState{Opening: testOpening(1, "own", false)}, sessionState{Opening: testOpening(1, "in", true)}, sessionState{Opening: testOpening(1, "in", true)}},
	{"a visitor's opening", "load,put", sessionState{Visitor: true}, sessionState{Opening: testOpening(1, "in", false)}, sessionState{Visitor: true}},
	// Fields that go together.
	{"a compaction profile", "load", sessionState{CompactProfile: compaction.Delivery()}, sessionState{CompactProfile: compaction.Discussion(), CompactInstructions: "in"}, sessionState{CompactProfile: compaction.Delivery()}},
	{"a compaction profile", "put", sessionState{CompactProfile: compaction.Discussion(), CompactInstructions: "own"}, sessionState{CompactProfile: compaction.Delivery()}, sessionState{CompactProfile: compaction.Delivery()}},
	{"a creation", "put", sessionState{CreationID: "own"}, sessionState{CreationID: "in", Incarnation: "in"}, sessionState{CreationID: "own"}},
	{"a subagent's parent", "put", sessionState{IsSubagent: true, ParentSessionID: "own", ParentMachineID: "own", SubagentOrigin: "own"}, sessionState{ParentSessionID: "in"},
		sessionState{IsSubagent: true, ParentSessionID: "in", ParentMachineID: "own", SubagentOrigin: "own"}},
	{"a promoted side chat", "load", sessionState{SideOf: "own"}, sessionState{SidePromoted: true}, sessionState{SidePromoted: true}},
	{"a side chat promoted here", "load", sessionState{SidePromoted: true}, sessionState{SideOf: "in"}, sessionState{SidePromoted: true}},
	// Fields that go with the pane.
	{"a terminal took the runtime assistant's place", "load", sessionState{Pane: "p"}, sessionState{RuntimeAssistant: true}, sessionState{Pane: "p"}},
	{"a terminal took the runtime assistant's place", "put", sessionState{RuntimeAssistant: true}, sessionState{Pane: "p"}, sessionState{Pane: "p"}},
	{"another pane", "put", sessionState{Pane: "p", OrcaTerminal: &orcaTerminalOwner{Pane: "p"}, OrcaBackendWorkspace: true, paneRun: new(time.Time)}, sessionState{Pane: "q"}, sessionState{Pane: "q"}},
	{"the same pane and start", "put,adopt", sessionState{Pane: "p", paneRun: new(time.Time)}, sessionState{Pane: "p"}, sessionState{Pane: "p", paneRun: new(time.Time)}},
	{"the same pane, started again", "put,adopt", sessionState{Pane: "p", paneRun: new(time.Time)}, sessionState{Pane: "p", StartedAt: time.Unix(9, 0)}, sessionState{Pane: "p", StartedAt: time.Unix(9, 0)}},
}

var combinedTaint = combinedFields["ContentTaint"][2].(*proto.ContentTaint)

func TestStateFieldsThatDependOnOthers(t *testing.T) {
	for _, tc := range recordFieldCases {
		for op := range strings.SplitSeq(strings.Replace(tc.ops, "put", "put,put back", 1), ",") {
			t.Run(tc.name+"/"+op, func(t *testing.T) {
				s := newState()
				s.Sessions[recordFieldID] = tc.own
				recordOperations[op](s, tc.in)
				requireRecord(t, s.Sessions[recordFieldID], tc.want)
				if _, revoked := s.revokedGuestKind(recordFieldID); revoked != (op == "load" && tc.in.Guest != nil && len(tc.in.Guest) == 0) {
					t.Errorf("revoked = %v", revoked)
				}
			})
		}
	}
}

// With no record here, or none before the start, an operation takes the whole other record or makes none.
func TestStateFieldsWithOneRecord(t *testing.T) {
	var full sessionState
	for f := range reflect.TypeFor[sessionState]().Fields() {
		if c, ok := combinedFields[f.Name]; ok {
			testkit.Field(&full, f.Name).Set(reflect.ValueOf(c[1]))
		} else if f.Name != "paneRun" {
			testkit.Field(&full, f.Name).Set(testkit.FieldSample(f.Type, "in"))
		}
	}
	for op, write := range recordOperations {
		s := newState()
		write(s, full)
		if got, ok := s.Sessions[recordFieldID]; ok == (op == "restore") {
			t.Errorf("%s: a record %v", op, ok)
		} else if ok {
			requireRecord(t, got, full)
		}
	}
	for op, tc := range map[string]struct {
		write func(*stateFile)
		want  func(*sessionState)
	}{
		"restore": {func(s *stateFile) { s.restoreLaunch(recordFieldID, sessionState{}, false, "back") },
			func(v *sessionState) {
				v.Launcher, v.Model, v.ModelFingerprint, v.ModelEffort, v.PendingSwitch = "back", "", "", "", nil
			}},
		"put back": {func(s *stateFile) { s.putBack(recordFieldID, sessionState{}, false) }, func(v *sessionState) { v.EngineHistory, v.PendingSwitch = nil, nil }},
	} {
		s, want := newState(), full
		if tc.write(s); len(s.Sessions) != 0 {
			t.Errorf("%s made a record", op)
		}
		s.Sessions[recordFieldID] = full
		tc.write(s)
		tc.want(&want)
		requireRecord(t, s.Sessions[recordFieldID], want)
	}
	// A pending switch and a queued model take each other's place; a queue that failed leaves the switch.
	s := newState()
	s.Sessions[recordFieldID] = sessionState{PendingModel: &recordwire.QueuedModel{}}
	s.queueSwitch(recordFieldID, &proto.PendingSwitch{Launcher: "x"})
	requireRecord(t, s.Sessions[recordFieldID], sessionState{PendingSwitch: &proto.PendingSwitch{Launcher: "x"}})
	s.queueModel(recordFieldID, &recordwire.QueuedModel{Error: "failed"})
	requireRecord(t, s.Sessions[recordFieldID], sessionState{PendingSwitch: &proto.PendingSwitch{Launcher: "x"}, PendingModel: &recordwire.QueuedModel{Error: "failed"}})
	s.queueModel(recordFieldID, &recordwire.QueuedModel{})
	requireRecord(t, s.Sessions[recordFieldID], sessionState{PendingModel: &recordwire.QueuedModel{}})
}

// Which records each query answers from, and that nothing done to an answer reaches them.
func TestRecordQueriesReturnCopies(t *testing.T) {
	const a, b, c, d = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c", "00000000-0000-4000-8000-00000000000d"
	records := func() map[string]sessionState {
		orca := sessionState{Cwd: "/a", IsMain: true, RuntimeAssistant: true, Pane: "p", WorkspaceHost: host.Orca, WorkspaceID: "w", TaskID: "t", OrcaTerminal: &orcaTerminalOwner{Pane: "p", Workspace: "w", TaskID: "t"}}
		first, guest := orca, orca
		first.ConfigDir, first.SegmentOperation, first.Tasks, first.PendingModel, first.ModelRecovery = "/c", "op", []string{"x", "y"}, &recordwire.QueuedModel{}, &proto.ModelRecovery{To: "m"}
		guest.ConfigDir, guest.Cwd, guest.Guest, guest.Pane, guest.Compaction = "/c", "/g", []string{}, "q", &proto.Compaction{State: proto.CompactionRunning}
		return map[string]sessionState{a: first, c: guest, // c's terminal is another pane's
			b:      {ConfigDir: "default", IsMain: true, RuntimeAssistant: true, Origin: originInbox, WorkspaceID: "w", TaskID: "t", SegmentOperation: "op", Compaction: &proto.Compaction{State: proto.CompactionDone}},
			d:      {IsMain: true, WorkspaceHost: host.Orca, WorkspaceID: "other", TaskID: "t", RewindHeld: []assistantwire.RewindHeld{{Text: "held"}}},
			"../x": {Cwd: "/x", IsMain: true, RuntimeAssistant: true, SegmentRetired: true}}
	}
	s := newState()
	s.Sessions = records()
	check := func(name string, got, want any) {
		t.Helper()
		if ids, ok := got.([]string); ok {
			slices.Sort(ids)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	check("sessionIDs", s.sessionIDs(), []string{"../x", a, b, c, d})
	check("queuedModelIDs", s.queuedModelIDs(), []string{a})
	check("compactingIDs", s.compactingIDs(), []string{c})
	check("configDirs", s.configDirs(), []string{"/c", "/c"})
	check("mainRuntimeCwds", s.mainRuntimeCwds(), map[string]string{a: "/a"})
	check("codexAssistantCwds", s.codexAssistantCwds(), map[string]string{a: "/a", c: "/g", d: ""})
	check("ownsTaskSpace", []bool{s.ownsTaskSpace("t", "w"), s.ownsTaskSpace("t", "other"), s.ownsTaskSpace("u", "w")}, []bool{true, false, false})
	id, ok := s.bySegmentOperation("op")
	_, other := s.bySegmentOperation("another")
	check("bySegmentOperation", []any{id, ok, other}, []any{a, true, false})

	members, targets := s.orcaTaskSpace("t", "w")
	check("orcaTaskSpace's panes", members, map[string]bool{"p": true, "q": true})
	check("orcaTaskSpace's terminals", targets, map[string]sessionState{a: {Cwd: "/a", Pane: "p", WorkspaceID: "w", TaskID: "t", OrcaTerminal: records()[a].OrcaTerminal}})
	lost, held := s.interruptedWork()
	check("interruptedWork's tasks", lost, map[string]sessionState{a: {Cwd: "/a", Tasks: []string{"x", "y"}}})
	check("interruptedWork's held", held, []string{d})
	models := s.modelSessions()
	recovery := models[a].Recovery()
	check("modelSessions", []any{len(models), models[a].Launcher(), recovery, models[b].Recovery()}, []any{5, "", &proto.ModelRecovery{To: "m"}, (*proto.ModelRecovery)(nil)})
	kept, loading := s.retained()
	check("retained", []any{kept, loading}, []any{records(), false})
	s.beginLoad()
	if _, loading = s.retained(); !loading {
		t.Error("retained does not say that the records are loading")
	}

	targets[a].OrcaTerminal.Handle, lost[a].Tasks[0], recovery.To = "changed", "changed", "changed"
	for _, answer := range []map[string]sessionState{kept, targets, lost} {
		answer[b] = sessionState{Launcher: "changed"}
		delete(answer, a)
	}
	check("the records", s.Sessions, records())
}
