package turnread

import (
	"encoding/json"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNonFinalApprovalResultsNeverFinishPermissionCall(t *testing.T) {
	at := time.Now()
	input := json.RawMessage(`{"command":"printf example"}`)
	for _, msg := range []string{
		"PreToolUse:Bash hook error: " + approvalops.WaitingText + " The command was not executed.",
		"PreToolUse:Bash hook error: " + approvalops.ClarifyingText,
	} {
		items := []proto.Item{
			{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
				ToolName: "Bash", ToolUseID: "bash-call", ToolInput: input},
			{ID: "result#0", Seq: 11, TS: at.Add(time.Second), Role: "user", Kind: proto.KindToolResult,
				ToolUseID: "bash-call", IsError: true, Text: msg},
			{ID: "text#0", Seq: 12, TS: at.Add(2 * time.Second), Role: "assistant", Kind: proto.KindText,
				Text: "Please confirm the pending card."},
		}
		if PlanCallFinished(proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", ToolUseID: "bash-call", ToolInput: input, CreatedAt: at}, items) {
			t.Fatalf("non-final result finished call with ToolUseID: %q", msg)
		}
		if PlanCallFinished(proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", ToolInput: input, CreatedAt: at}, items) {
			t.Fatalf("non-final result finished call matched by ToolInput: %q", msg)
		}
		// checkPlanInteraction concatenates pages newest first: newer-page assistant text must not win before the older
		// page's non-final WaitingText / ClarifyingText result is inspected (#12918).
		newestFirst := []proto.Item{
			items[2],
			items[0],
			items[1],
		}
		if PlanCallFinished(proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", ToolInput: input, CreatedAt: at}, newestFirst) {
			t.Fatalf("newest-page-first assistant text bypassed older non-final result: %q", msg)
		}
	}
	// Genuine terminal command output that merely quotes WaitingText (for example grep over approval.go) still reconciles.
	grepItems := []proto.Item{
		{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "Bash", ToolUseID: "bash-call", ToolInput: input},
		{ID: "result#0", Seq: 11, TS: at.Add(time.Second), Role: "user", Kind: proto.KindToolResult,
			ToolUseID: "bash-call", Text: `server/internal/approval/approval.go:51:const WaitingText = "` + approvalops.WaitingText + `"`},
	}
	if !PlanCallFinished(proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", ToolUseID: "bash-call", ToolInput: input, CreatedAt: at}, grepItems) {
		t.Fatal("ordinary stdout quoting WaitingText was misclassified as a non-final hook release")
	}
}

// planItems is a plan's call and its result around at (a copy of the assistant root's fleet_cards_test.go fixture,
// which its fleet tests still use).
func planItems(at time.Time) []proto.Item {
	return []proto.Item{
		{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "ExitPlanMode", ToolUseID: "plan-call"},
		{ID: "result#0", Seq: 11, TS: at.Add(time.Second), Role: "user", Kind: proto.KindToolResult,
			ToolUseID: "plan-call", Text: "The plan was answered in the terminal."},
	}
}

func TestPlanCallFinishedRequiresTheMatchingToolResult(t *testing.T) {
	at := time.Now()
	ix := proto.Interaction{CreatedAt: at}
	valid := planItems(at)
	for _, tc := range []struct {
		name  string
		items []proto.Item
		id    string
		want  bool
	}{
		{"id omitted by PermissionRequest", valid, "", true},
		{"exact tool id", valid, "plan-call", true},
		{"wrong tool id", valid, "other-call", false},
		{"still waiting, even if working", valid[:1], "", false},
		{"model says approved, not a result", []proto.Item{valid[0], {Role: "assistant", Kind: proto.KindText, Text: "User approved."}}, "", false},
		{"human says approved, not a result", []proto.Item{valid[0], {Role: "user", Kind: proto.KindText, Text: "Approved."}}, "", false},
		{"another tool finished", []proto.Item{valid[0], {Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash", TS: at.Add(time.Second)}}, "", false},
		{"old plan", planItems(at.Add(-time.Minute)), "", false},
		{"plan created later", planItems(at.Add(time.Minute)), "", false},
		{"two candidate calls", append(append([]proto.Item{}, valid...), proto.Item{Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "ExitPlanMode", ToolUseID: "other-plan", TS: at.Add(-2 * time.Millisecond)}), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix.ToolUseID = tc.id
			if got := PlanCallFinished(ix, tc.items); got != tc.want {
				t.Fatalf("finished = %v, want %v", got, tc.want)
			}
		})
	}
	for _, mutate := range []func([]proto.Item){
		func(x []proto.Item) { x[0].TS = time.Time{} },
		func(x []proto.Item) { x[1].TS = time.Time{} },
		func(x []proto.Item) { x[1].TS = at.Add(-time.Second) },
		func(x []proto.Item) { x[1].Role = "assistant" },
	} {
		x := planItems(at)
		mutate(x)
		if PlanCallFinished(proto.Interaction{CreatedAt: at}, x) {
			t.Fatal("missing or earlier completion cannot answer a pending plan")
		}
	}
	valid[1].IsError = true
	if !PlanCallFinished(proto.Interaction{CreatedAt: at}, valid) {
		t.Fatal("an ended, rejected call must not leave an approval card")
	}
}

// Parallel calls of one message are written one by one, some after the first call's card is up. They do not show that the
// agent moved on; the call's own result or a later message does.
func TestPermissionWithoutIDIgnoresItsOwnMessage(t *testing.T) {
	at := time.Now()
	input := json.RawMessage(`{"file_path":"/tmp/example.txt","old_string":"a","new_string":"b"}`)
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Edit", ToolInput: input, CreatedAt: at}
	call := proto.Item{ID: "call#0", Seq: 10, TS: at.Add(-time.Millisecond), Role: "assistant", Kind: proto.KindToolUse,
		ToolName: "Edit", ToolUseID: "edit-call", ToolInput: input, AssistantRound: "round-1"}
	noRound := call
	noRound.AssistantRound = ""
	later := func(seq int, round, kind string) proto.Item {
		it := proto.Item{ID: "later", Seq: seq, TS: at.Add(time.Duration(seq) * time.Second), Role: "assistant", Kind: kind, AssistantRound: round}
		if kind == proto.KindToolUse {
			it.ToolName, it.ToolUseID = "Bash", "later-call"
		} else {
			it.Text = "Moving on."
		}
		return it
	}
	result := func(id string) proto.Item {
		return proto.Item{ID: "result#0", Seq: 14, TS: at.Add(time.Minute), Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"}
	}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"later calls of the same message", []proto.Item{call, later(11, "round-1", proto.KindToolUse), later(12, "round-1", proto.KindToolUse)}, false},
		{"later text of the same message", []proto.Item{call, later(11, "round-1", proto.KindText)}, false},
		{"a parallel call's result", []proto.Item{call, later(11, "round-1", proto.KindToolUse), result("later-call")}, false},
		{"a call of a later message", []proto.Item{call, later(11, "round-1", proto.KindToolUse), later(12, "round-2", proto.KindToolUse)}, true},
		{"text of a later message", []proto.Item{call, later(12, "round-2", proto.KindText)}, true},
		{"its own result", []proto.Item{call, later(11, "round-1", proto.KindToolUse), result("edit-call")}, true},
		{"its own result without rounds", []proto.Item{noRound, result("edit-call")}, true},
		{"the call has no round", []proto.Item{noRound, later(12, "round-2", proto.KindToolUse)}, false},
		{"the later item has no round", []proto.Item{call, later(12, "", proto.KindToolUse)}, false},
		{"thinking has no round", []proto.Item{call, later(12, "", proto.KindThinking)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PlanCallFinished(ix, tc.items); got != tc.want {
				t.Fatalf("finished = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPermissionCallIsNeverGuessed(t *testing.T) {
	at := time.Now()
	// A plan's call and result right before and after the card: a plan without an id takes them, a permission does not.
	if PlanCallFinished(proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", CreatedAt: at}, planItems(at)) {
		t.Fatal("a permission card without its tool call's id was ended by another call's result")
	}
}
