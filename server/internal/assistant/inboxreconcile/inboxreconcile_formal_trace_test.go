package inboxreconcile_test

// Real-code JSONL trace emitter for spec/formal/inboxreconcile/InboxReconcileU1.tla.
//
// Every scenario drives deterministic calls through the real exported
// inboxreconcile production functions (DecideGroupReadAction,
// DecideGroupRepliedAction, ShouldClearFollowOnSuggest,
// ShouldClearSuggestionOnFollow, GroupStateHasSelfReply, ParseAndValidateRequest,
// EvaluateDoneGuard, EvaluateUndoGuard, ItemVersion, MatchBulkItem,
// DoneByAction, DoneResult, UndoResult, MatchLatestDone, DecodeBulkRequest,
// DecodeBulkDone, EvaluateSendFactSettlement, supervisepure.SendSettlesItem,
// ItemSessionOwnership, HandoffView.Destination, HoldsLast, CanAliasLast,
// PutRows and PutReview) and records one checkpoint per modeled call over the
// closed TLA state vocabulary. Setting PERSONA_INBOX_RECONCILE_TRACE_DIR writes
// one <scenario>.jsonl per scenario; unset writes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const inboxTraceEnv = "PERSONA_INBOX_RECONCILE_TRACE_DIR"

type inboxTraceRow struct {
	Scenario string         `json:"scenario"`
	Seq      int            `json:"seq"`
	Actions  []string       `json:"actions"`
	State    map[string]any `json:"state"`
}

type inboxTraceRecorder struct {
	scenario  string
	component string
	state     map[string]any
	rows      []inboxTraceRow
}

func inboxTraceBaseState(component string) map[string]any {
	return map[string]any{
		"component": component,
		// group
		"groupKind": "none", "groupCase": "none", "readAction": "none",
		"repliedClear": false, "repliedFollow": false,
		"repliedWaiting": false, "repliedKeep": false,
		"repliedDisarm": false, "followClear": false,
		"suggestClear": false, "selfReply": false,
		// guard
		"guardKind": "none", "guardCase": "none", "guardResult": "none",
		"guardOpen": true, "guardDoneBy": "none",
		"guardReconcileID": "none", "guardVersion": 1,
		"guardPrevOpen": true, "guardPrevDoneBy": "none",
		"guardPrevReconcileID": "none", "guardPrevVersion": 1,
		// filing
		"filingKind": "none", "filingCase": "none", "filingMatch": false,
		"filingDoneBy": "none", "filingResultAction": "none",
		"filingChanged": false, "filingHasUndo": false,
		"filingDone": false, "filingEvidence": "none",
		"filingLatestMatches": false, "filingDecodeOK": false,
		// send
		"sendKind": "none", "sendCase": "none", "sendClear": false,
		"sendAdvance": false, "sendFollow": false, "sendKeep": false,
		"sendDisarm": false, "sendAnnotate": false,
		// ownership
		"ownCase": "no_relation", "ownOpen": false, "ownLooking": false,
		"ownFailed": false, "ownPending": false, "ownDetached": false,
		// handoff
		"handoffCase": "none", "handoffSend": false, "handoffReason": "none",
		// cursor
		"cursorKind": "none", "cursorCase": "none",
		"curLast": "", "curAlias": "", "curCursor": "", "curLegacy": "",
		"curThingLast": "", "curAtTick": 0, "curUpdatedTick": 1,
		"curScoped": false, "curMerged": false, "curDone": false,
		"curAdvanced": false, "holdsLast": false, "canAlias": false,
		// book
		"bookPhase": "idle", "bookMem": "prev", "bookDB": "prev",
		"bookGen": 0, "bookWriteGen": 0, "bookCreated": false,
		"bookConcurrent": false, "bookHeld": false, "bookUndone": false,
		// rows
		"rowsKind": "none", "rowsCase": "none", "rowsStore": "none",
		"rowsRollback": false, "rowsN": 0, "rowsFailAt": 0,
		"rowsNewInDB": 0, "rowsRestored": 0, "rowsFailed": 0,
		"rowsDowngraded": false, "rowsOutcome": "none",
		"rowsWroteAfterFail": false,
		// review
		"reviewKind": "none", "reviewCase": "none", "reviewBefore": "b0",
		"reviewStore": "b0", "reviewFailed": false,
		"reviewSuperseded": false, "reviewOutcome": "none",
	}
}

func newInboxTraceRecorder(scenario, component string) *inboxTraceRecorder {
	r := &inboxTraceRecorder{
		scenario:  scenario,
		component: component,
		state:     inboxTraceBaseState(component),
	}
	r.emit(nil)
	return r
}

func (r *inboxTraceRecorder) emit(actions []string) {
	if actions == nil {
		actions = []string{}
	}
	state := make(map[string]any, len(r.state))
	for k, v := range r.state {
		state[k] = v
	}
	r.rows = append(r.rows, inboxTraceRow{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  actions,
		State:    state,
	})
}

func (r *inboxTraceRecorder) step(action string, updates map[string]any) {
	for k, v := range updates {
		r.state[k] = v
	}
	r.emit([]string{action})
}

func inboxTraceGroupState(kind, caseName, read string, rc, rf, rw, rk, rd, fc, sc, sr bool) map[string]any {
	return map[string]any{
		"groupKind": kind, "groupCase": caseName, "readAction": read,
		"repliedClear": rc, "repliedFollow": rf, "repliedWaiting": rw,
		"repliedKeep": rk, "repliedDisarm": rd, "followClear": fc,
		"suggestClear": sc, "selfReply": sr,
	}
}

func inboxTraceGuardState(kind, caseName, result string,
	prevOpen bool, prevDoneBy, prevRec string, prevVer int,
	open bool, doneBy, rec string, ver int,
) map[string]any {
	return map[string]any{
		"guardKind": kind, "guardCase": caseName, "guardResult": result,
		"guardOpen": open, "guardDoneBy": doneBy,
		"guardReconcileID": rec, "guardVersion": ver,
		"guardPrevOpen": prevOpen, "guardPrevDoneBy": prevDoneBy,
		"guardPrevReconcileID": prevRec, "guardPrevVersion": prevVer,
	}
}

func inboxTraceGuardStep(r *inboxTraceRecorder, action, kind, caseName, result string,
	open bool, doneBy, rec string, ver int,
) {
	prevOpen, _ := r.state["guardOpen"].(bool)
	prevDoneBy, _ := r.state["guardDoneBy"].(string)
	prevRec, _ := r.state["guardReconcileID"].(string)
	prevVer, _ := r.state["guardVersion"].(int)
	r.step(action, inboxTraceGuardState(kind, caseName, result,
		prevOpen, prevDoneBy, prevRec, prevVer, open, doneBy, rec, ver))
}

func inboxTraceFilingState(kind, caseName string, match bool, doneBy, resultAction string,
	changed, hasUndo, done bool, evidence string, latestMatches, decodeOK bool,
) map[string]any {
	return map[string]any{
		"filingKind": kind, "filingCase": caseName, "filingMatch": match,
		"filingDoneBy": doneBy, "filingResultAction": resultAction,
		"filingChanged": changed, "filingHasUndo": hasUndo,
		"filingDone": done, "filingEvidence": evidence,
		"filingLatestMatches": latestMatches, "filingDecodeOK": decodeOK,
	}
}

func inboxTraceSendState(kind, caseName string, clear, advance, follow, keep, disarm, annotate bool) map[string]any {
	return map[string]any{
		"sendKind": kind, "sendCase": caseName,
		"sendClear": clear, "sendAdvance": advance, "sendFollow": follow,
		"sendKeep": keep, "sendDisarm": disarm, "sendAnnotate": annotate,
	}
}

func inboxTraceOwnershipState(caseName string, open, looking, failed, pending, detached bool) map[string]any {
	return map[string]any{
		"ownCase": caseName, "ownOpen": open, "ownLooking": looking,
		"ownFailed": failed, "ownPending": pending, "ownDetached": detached,
	}
}

func inboxTraceHandoffState(caseName string, send bool, reason string) map[string]any {
	return map[string]any{
		"handoffCase": caseName, "handoffSend": send, "handoffReason": reason,
	}
}

func inboxTraceCursorState(kind, caseName, last, alias, cursor, legacy, thingLast string,
	atTick, updatedTick int, scoped, merged, done, advanced, holds, can bool,
) map[string]any {
	return map[string]any{
		"cursorKind": kind, "cursorCase": caseName,
		"curLast": last, "curAlias": alias, "curCursor": cursor,
		"curLegacy": legacy, "curThingLast": thingLast,
		"curAtTick": atTick, "curUpdatedTick": updatedTick,
		"curScoped": scoped, "curMerged": merged, "curDone": done,
		"curAdvanced": advanced, "holdsLast": holds, "canAlias": can,
	}
}

func inboxTraceRowsState(caseName, store string, rollback bool, n, failAt, newInDB, restored, failed int,
	downgraded bool, outcome string, wroteAfterFail bool,
) map[string]any {
	return map[string]any{
		"rowsKind": "result", "rowsCase": caseName, "rowsStore": store,
		"rowsRollback": rollback, "rowsN": n, "rowsFailAt": failAt,
		"rowsNewInDB": newInDB, "rowsRestored": restored,
		"rowsFailed": failed, "rowsDowngraded": downgraded,
		"rowsOutcome": outcome, "rowsWroteAfterFail": wroteAfterFail,
	}
}

func inboxTraceReviewState(caseName, before, store string, failed, superseded bool, outcome string) map[string]any {
	return map[string]any{
		"reviewKind": "result", "reviewCase": caseName,
		"reviewBefore": before, "reviewStore": store,
		"reviewFailed": failed, "reviewSuperseded": superseded,
		"reviewOutcome": outcome,
	}
}

// ---------------------------------------------------------------------------
// Group scenarios (group_state.go)
// ---------------------------------------------------------------------------

func inboxTraceGroupRead(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("group_read_decisions", "group")
	cases := []struct {
		name                          string
		own, sugg, active, conv, twin bool
		follow, wake                  bool
		tier, want                    string
	}{
		{"own_action", true, false, false, true, true, false, false, "action", "record_only"},
		{"own_fyi", true, false, false, false, false, false, false, "fyi", "record_only"},
		{"suggestion_action", false, true, false, true, true, false, false, "action", "record_only"},
		{"suggestion_fyi", false, true, false, true, true, false, false, "fyi", "record_only"},
		{"active_action", false, false, true, true, true, false, false, "action", "record_only"},
		{"active_fyi", false, false, true, true, true, false, false, "fyi", "record_only"},
		{"active_noise", false, false, true, true, false, false, false, "noise", "record_only"},
		{"fyi_with_conv", false, false, false, true, true, false, false, "fyi", "file"},
		{"fyi_no_conv", false, false, false, false, true, false, false, "fyi", "file"},
		{"noise_with_conv", false, false, false, true, true, false, false, "noise", "file"},
		{"fyi_with_follow", false, false, false, true, true, true, false, "fyi", "record_only"},
		{"noise_with_wake", false, false, false, true, true, false, true, "noise", "record_only"},
		{"action_with_conv_twin", false, false, false, true, true, false, false, "action", "wake"},
		{"untriaged_with_conv_twin", false, false, false, true, true, false, false, "", "wake"},
		{"action_no_conv", false, false, false, false, true, false, false, "action", "record_only"},
		{"action_twin_off", false, false, false, true, false, false, false, "action", "record_only"},
		{"unknown_tier", false, false, false, true, true, false, false, "unknown", "record_only"},
	}
	for _, tc := range cases {
		got := inboxreconcile.DecideGroupReadAction(
			tc.own, tc.sugg, tc.active, tc.conv, tc.twin, tc.follow, tc.wake, tc.tier,
		).String()
		if got != tc.want {
			t.Fatalf("%s: DecideGroupReadAction = %q, want %q", tc.name, got, tc.want)
		}
		r.step("EvalGroupRead", inboxTraceGroupState("read", tc.name, got,
			false, false, false, false, false, false, false, false))
	}
	return r
}

func inboxTraceGroupRepliedFollowSelfReply(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("group_replied_follow_selfreply", "group")
	replied := []struct {
		name                                 string
		hasSugg, repl, fyi, legacy, agent    bool
		clear, follow, waiting, keep, disarm bool
	}{
		{"no_suggestion_done", false, false, false, false, false, true, true, true, false, false},
		{"no_suggestion_agent", false, false, false, false, true, true, true, false, true, false},
		{"replaceable_reply_done", true, true, false, false, false, true, true, true, false, false},
		{"replaceable_reply_agent", true, true, false, false, true, true, true, false, true, false},
		{"fyi_conclusion_done", true, false, true, false, false, true, true, true, false, false},
		{"fyi_conclusion_agent", true, false, true, false, true, true, true, false, true, false},
		{"legacy_draft_done", false, false, false, true, false, true, true, true, false, false},
		{"legacy_draft_with_sugg", true, false, false, true, false, true, true, true, false, false},
		{"non_replaceable_done", true, false, false, false, false, false, false, false, false, true},
		{"non_replaceable_agent", true, false, false, false, true, false, false, false, true, true},
	}
	for _, tc := range replied {
		got := inboxreconcile.DecideGroupRepliedAction(tc.hasSugg, tc.repl, tc.fyi, tc.legacy, tc.agent)
		if got.ClearSuggestion() != tc.clear || got.SynthesizeFollow() != tc.follow ||
			got.SetWaiting() != tc.waiting || got.KeepAgent() != tc.keep ||
			got.DisarmAutoStart() != tc.disarm {
			t.Fatalf("%s: DecideGroupRepliedAction = {clear:%v follow:%v waiting:%v keep:%v disarm:%v}",
				tc.name, got.ClearSuggestion(), got.SynthesizeFollow(), got.SetWaiting(),
				got.KeepAgent(), got.DisarmAutoStart())
		}
		r.step("EvalGroupReplied", inboxTraceGroupState("replied", tc.name, "none",
			got.ClearSuggestion(), got.SynthesizeFollow(), got.SetWaiting(),
			got.KeepAgent(), got.DisarmAutoStart(), false, false, false))
	}

	followCases := []struct {
		name          string
		manager       bool
		kind, outcome string
		handback      bool
		target        assistantwire.InboxFollowTargetKind
		want          bool
	}{
		{"empty_kind_keeps", true, "", "", false, "", false},
		{"conclusion_fyi_clears", true, "conclusion", "fyi", false, "", true},
		{"conclusion_done_clears", true, "conclusion", "done", false, assistantwire.FollowTargetCounterparty, true},
		{"todo_clears_default", true, "todo", "", false, "", true},
		{"todo_preserves_task", true, "todo", "", false, assistantwire.FollowTargetTask, false},
		{"handoff_preserves_task", true, "handoff", "", false, assistantwire.FollowTargetTask, false},
		{"reply_handback_preserves", true, "reply", "", true, "", false},
		{"handoff_turn_conclusion_fyi_keeps", false, "conclusion", "fyi", false, assistantwire.FollowTargetCounterparty, false},
		{"handoff_turn_conclusion_done_clears", false, "conclusion", "done", false, assistantwire.FollowTargetCounterparty, true},
	}
	for _, tc := range followCases {
		got := inboxreconcile.ShouldClearFollowOnSuggest(tc.manager, tc.kind, tc.outcome, tc.handback, tc.target)
		if got != tc.want {
			t.Fatalf("%s: ShouldClearFollowOnSuggest = %v, want %v", tc.name, got, tc.want)
		}
		r.step("EvalFollowClear", inboxTraceGroupState("follow", tc.name, "none",
			false, false, false, false, false, got, false, false))
	}

	suggestCases := []struct {
		name     string
		kind     string
		handback bool
		want     bool
	}{
		{"empty_kind_keeps", "", false, false},
		{"reply_non_handback_kept", "reply", false, false},
		{"reply_handback_kept", "reply", true, false},
		{"todo_cleared", "todo", false, true},
		{"todo_handback_kept", "todo", true, false},
		{"handoff_cleared", "handoff", false, true},
		{"agent_cleared", "agent", false, true},
		{"conclusion_fyi_cleared", "conclusion", false, true},
		{"conclusion_handback_kept", "conclusion", true, false},
	}
	for _, tc := range suggestCases {
		got := inboxreconcile.ShouldClearSuggestionOnFollow(tc.kind, tc.handback)
		if got != tc.want {
			t.Fatalf("%s: ShouldClearSuggestionOnFollow = %v, want %v", tc.name, got, tc.want)
		}
		r.step("EvalSuggestionClear", inboxTraceGroupState("suggest", tc.name, "none",
			false, false, false, false, false, false, got, false))
	}

	posAfter := func(a, b string) bool { return a > b }
	hasChain := func(s string) bool { return s == "m10" }
	selfCases := []struct {
		name                   string
		settled, replied, last string
		chain                  []string
		want                   bool
	}{
		{"settled_match", "m10", "", "m10", nil, true},
		{"replied_match", "", "m10", "m10", nil, true},
		{"chain_match", "", "", "m10", []string{"m10"}, true},
		{"unmatched", "", "m09", "m10", []string{"m09"}, false},
	}
	for _, tc := range selfCases {
		got := inboxreconcile.GroupStateHasSelfReply(tc.settled, tc.replied, tc.last, tc.chain, posAfter, hasChain)
		if got != tc.want {
			t.Fatalf("%s: GroupStateHasSelfReply = %v, want %v", tc.name, got, tc.want)
		}
		r.step("EvalSelfReply", inboxTraceGroupState("selfreply", tc.name, "none",
			false, false, false, false, false, false, false, got))
	}
	return r
}

// ---------------------------------------------------------------------------
// Guard scenarios (reconcile.go)
// ---------------------------------------------------------------------------

func inboxTraceDoneRequest(t *testing.T, version string, resolvedAt time.Time) inboxreconcile.ParsedRequest {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(assistantwire.InboxReconcileRequest{
		Action:      assistantwire.InboxReconcileDone,
		ItemID:      "item1",
		Version:     version,
		Reason:      "Resolved in tracker",
		EvidenceRef: "ticket#42",
		ResolvedAt:  resolvedAt.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("marshal done request: %v", err)
	}
	req, err := inboxreconcile.ParseAndValidateRequest(raw, now)
	if err != nil {
		t.Fatalf("ParseAndValidateRequest(done): %v", err)
	}
	return req
}

func inboxTraceUndoRequest(t *testing.T, reconcileID string) inboxreconcile.ParsedRequest {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(assistantwire.InboxReconcileRequest{
		Action:      assistantwire.InboxReconcileUndo,
		ItemID:      "item1",
		ReconcileID: assistantwire.InboxReconcileID(reconcileID),
	})
	if err != nil {
		t.Fatalf("marshal undo request: %v", err)
	}
	req, err := inboxreconcile.ParseAndValidateRequest(raw, now)
	if err != nil {
		t.Fatalf("ParseAndValidateRequest(undo): %v", err)
	}
	return req
}

func inboxTraceGuardBase() (version string, updated, resolved time.Time, baseSnap func() inboxreconcile.ItemSnapshot) {
	version = inboxreconcile.ItemVersion("item1", "msg1")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	updated = now.Add(-10 * time.Minute)
	resolved = now.Add(-5 * time.Minute)
	baseSnap = func() inboxreconcile.ItemSnapshot {
		return inboxreconcile.NewItemSnapshot(true, false, false, false, false, version, updated, "").
			WithReply(false, "bot", "github", "action", false, false, false, false, "")
	}
	return version, updated, resolved, baseSnap
}

func inboxTraceReconcileDoneUndo(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("reconcile_done_and_undo", "guard")
	version, updated, resolved, baseSnap := inboxTraceGuardBase()

	req := inboxTraceDoneRequest(t, version, resolved)
	if err := inboxreconcile.EvaluateDoneGuard(req, baseSnap()); err != nil {
		t.Fatalf("EvaluateDoneGuard eligible: %v", err)
	}
	inboxTraceGuardStep(r, "GuardDoneAllow", "done", "done_allow", "allow",
		false, "manager", "r1", 1)

	closedSnap := inboxreconcile.NewItemSnapshot(false, false, false, false, false, version, updated, "manager").
		WithReply(false, "bot", "github", "action", false, false, false, false, "")
	if err := inboxreconcile.EvaluateDoneGuard(req, closedSnap); !errors.Is(err, inboxreconcile.ErrAlreadyDone) {
		t.Fatalf("EvaluateDoneGuard closed = %v, want ErrAlreadyDone", err)
	}
	inboxTraceGuardStep(r, "GuardAlreadyDone", "done", "already_done", "already_done",
		false, "manager", "r1", 1)

	undoWithID := inboxTraceUndoRequest(t, "r1")
	undoSnap := inboxreconcile.NewItemSnapshot(false, false, false, false, false, version, updated, "manager").
		WithLatestDone("r1", "manager", true)
	if err := inboxreconcile.EvaluateUndoGuard(undoWithID, undoSnap); err != nil {
		t.Fatalf("EvaluateUndoGuard matching manager closure: %v", err)
	}
	inboxTraceGuardStep(r, "GuardUndoAllowWithID", "undo", "undo_allow_with_id", "allow",
		true, "none", "none", 1)

	openSnap := inboxreconcile.NewItemSnapshot(true, false, false, false, false, version, updated, "").
		WithReply(false, "bot", "github", "action", false, false, false, false, "")
	if err := inboxreconcile.EvaluateUndoGuard(undoWithID, openSnap); !errors.Is(err, inboxreconcile.ErrAlreadyOpen) {
		t.Fatalf("EvaluateUndoGuard open = %v, want ErrAlreadyOpen", err)
	}
	inboxTraceGuardStep(r, "GuardAlreadyOpen", "undo", "already_open", "already_open",
		true, "none", "none", 1)

	refusals := []struct {
		name   string
		snap   func() inboxreconcile.ItemSnapshot
		req    func() inboxreconcile.ParsedRequest
		substr string
	}{
		{
			"not_found",
			func() inboxreconcile.ItemSnapshot {
				return inboxreconcile.NewItemSnapshot(true, true, false, false, false, version, updated, "")
			},
			func() inboxreconcile.ParsedRequest { return req },
			"not found",
		},
		{
			"merged",
			func() inboxreconcile.ItemSnapshot {
				return inboxreconcile.NewItemSnapshot(true, false, true, false, false, version, updated, "")
			},
			func() inboxreconcile.ParsedRequest { return req },
			"merged",
		},
		{
			"external",
			func() inboxreconcile.ItemSnapshot {
				return inboxreconcile.NewItemSnapshot(true, false, false, true, false, version, updated, "")
			},
			func() inboxreconcile.ParsedRequest { return req },
			"externally routed",
		},
		{
			"pending_filing",
			func() inboxreconcile.ItemSnapshot {
				return inboxreconcile.NewItemSnapshot(true, false, false, false, true, version, updated, "")
			},
			func() inboxreconcile.ParsedRequest { return req },
			"pending filing",
		},
		{
			"version_mismatch",
			func() inboxreconcile.ItemSnapshot { return baseSnap() },
			func() inboxreconcile.ParsedRequest {
				return inboxTraceDoneRequest(t, "deadbeef00000000", resolved)
			},
			"version mismatch",
		},
		{
			"watermark",
			func() inboxreconcile.ItemSnapshot { return baseSnap() },
			func() inboxreconcile.ParsedRequest {
				return inboxTraceDoneRequest(t, version, updated.Add(-time.Second))
			},
			"watermark",
		},
		{
			"in_flight",
			func() inboxreconcile.ItemSnapshot { return baseSnap().WithWorkflow(true, false, false) },
			func() inboxreconcile.ParsedRequest { return req },
			"in flight",
		},
		{
			"suggestion",
			func() inboxreconcile.ItemSnapshot { return baseSnap().WithWorkflow(false, true, false) },
			func() inboxreconcile.ParsedRequest { return req },
			"pending suggestion",
		},
		{
			"owner_response",
			func() inboxreconcile.ItemSnapshot { return baseSnap().WithWorkflow(false, false, true) },
			func() inboxreconcile.ParsedRequest { return req },
			"owner response",
		},
		{
			"owed_reply",
			func() inboxreconcile.ItemSnapshot {
				return baseSnap().WithReply(true, "dm", "lark", "action", false, false, false, false, "")
			},
			func() inboxreconcile.ParsedRequest { return req },
			"owed-reply",
		},
	}
	for _, tc := range refusals {
		err := inboxreconcile.EvaluateDoneGuard(tc.req(), tc.snap())
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Fatalf("%s: EvaluateDoneGuard = %v, want error containing %q", tc.name, err, tc.substr)
		}
		inboxTraceGuardStep(r, "GuardDoneRefuse", "done", tc.name, tc.name,
			true, "none", "none", 1)
	}
	return r
}

func inboxTraceReconcileContention(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("reconcile_contention", "guard")
	v1 := inboxreconcile.ItemVersion("item1", "msg1")
	v2 := inboxreconcile.ItemVersion("item1", "msg2")
	if v1 == v2 {
		t.Fatal("ItemVersion did not change when a new message arrived")
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	updated := now.Add(-10 * time.Minute)
	snapV2 := func() inboxreconcile.ItemSnapshot {
		return inboxreconcile.NewItemSnapshot(true, false, false, false, false, v2, updated, "").
			WithReply(false, "bot", "github", "action", false, false, false, false, "")
	}

	inboxTraceGuardStep(r, "GuardNewMessage", "newmsg", "new_message", "none",
		true, "none", "none", 2)

	staleReq := inboxTraceDoneRequest(t, v1, now.Add(-5*time.Minute))
	if err := inboxreconcile.EvaluateDoneGuard(staleReq, snapV2()); err == nil ||
		!strings.Contains(err.Error(), "version mismatch") {
		t.Fatalf("stale version EvaluateDoneGuard = %v, want version mismatch", err)
	}
	inboxTraceGuardStep(r, "GuardDoneRefuse", "done", "version_mismatch", "version_mismatch",
		true, "none", "none", 2)

	staleWatermark := inboxTraceDoneRequest(t, v2, updated.Add(-time.Second))
	if err := inboxreconcile.EvaluateDoneGuard(staleWatermark, snapV2()); err == nil ||
		!strings.Contains(err.Error(), "watermark") {
		t.Fatalf("stale watermark EvaluateDoneGuard = %v, want watermark", err)
	}
	inboxTraceGuardStep(r, "GuardDoneRefuse", "done", "watermark", "watermark",
		true, "none", "none", 2)

	freshReq := inboxTraceDoneRequest(t, v2, now.Add(-time.Minute))
	if err := inboxreconcile.EvaluateDoneGuard(freshReq, snapV2()); err != nil {
		t.Fatalf("fresh v2 EvaluateDoneGuard: %v", err)
	}
	inboxTraceGuardStep(r, "GuardDoneAllow", "done", "done_allow", "allow",
		false, "manager", "r1", 2)

	closedSnap := inboxreconcile.NewItemSnapshot(false, false, false, false, false, v2, updated, "manager").
		WithLatestDone("r1", "manager", true)
	if err := inboxreconcile.EvaluateUndoGuard(inboxTraceUndoRequest(t, "r1"), closedSnap); err != nil {
		t.Fatalf("EvaluateUndoGuard v2 manager closure: %v", err)
	}
	inboxTraceGuardStep(r, "GuardUndoAllowWithID", "undo", "undo_allow_with_id", "allow",
		true, "none", "none", 2)

	if got := inboxreconcile.DoneByOf(false); got != "user" {
		t.Fatalf("DoneByOf(false) = %q, want user", got)
	}
	inboxTraceGuardStep(r, "GuardUserClose", "done", "user_close", "allow",
		false, "user", "none", 2)

	userClosed := inboxreconcile.NewItemSnapshot(false, false, false, false, false, v2, updated, "user").
		WithLatestDone("r1", "user", true)
	if err := inboxreconcile.EvaluateUndoGuard(inboxTraceUndoRequest(t, "r1"), userClosed); err == nil ||
		!strings.Contains(err.Error(), "reconcile_id") {
		t.Fatalf("user closure undo with reconcile_id = %v, want reconcile_id mismatch", err)
	}
	inboxTraceGuardStep(r, "GuardUndoRefuse", "undo", "reconcile_mismatch", "reconcile_mismatch",
		false, "user", "none", 2)

	if err := inboxreconcile.EvaluateUndoGuard(inboxTraceUndoRequest(t, ""), userClosed); err != nil {
		t.Fatalf("undo without reconcile_id on closed item: %v", err)
	}
	inboxTraceGuardStep(r, "GuardUndoAllowNoID", "undo", "undo_allow_no_id", "allow",
		true, "none", "none", 2)
	return r
}

// ---------------------------------------------------------------------------
// Filing scenarios (filing.go)
// ---------------------------------------------------------------------------

func inboxTraceFilingMatch(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("filing_match", "filing")
	cases := []struct {
		name                               string
		open, hasConn                      bool
		source, account, tier, kind        string
		fSources, fSource, fAccount, fTier string
		fKinds                             []string
		want                               bool
	}{
		{"open_all_match", true, false, "", "", "action", "dm", "all", "", "", "", nil, true},
		{"sources_all_connector", true, true, "larkcli", "", "", "dm", "all", "", "", "", nil, true},
		{"closed_all", false, false, "", "", "action", "dm", "all", "", "", "", nil, false},
		{"connector_not_all", true, true, "larkcli", "", "", "dm", "mail", "", "", "", nil, false},
		{"source_match", true, false, "lark", "", "", "dm", "", "lark", "", "", nil, true},
		{"source_mismatch", true, false, "lark", "", "", "dm", "", "mail", "", "", nil, false},
		{"account_match", true, false, "mail", "acc1", "", "mail", "", "", "acc1", "", nil, true},
		{"account_mismatch", true, false, "mail", "acc1", "", "mail", "", "", "acc2", "", nil, false},
		{"tier_empty_untriaged", true, false, "", "", "", "dm", "", "", "", "untriaged", nil, true},
		{"tier_mismatch", true, false, "", "", "fyi", "dm", "", "", "", "action", nil, false},
		{"kind_match", true, false, "", "", "", "dm", "", "", "", "", []string{"dm", "group"}, true},
		{"kind_mismatch", true, false, "", "", "", "dm", "", "", "", "", []string{"group"}, false},
		{"all_filters_match", true, false, "mail", "acc1", "fyi", "mail", "", "mail", "acc1", "fyi", []string{"mail"}, true},
		{"closed_all_filters", false, false, "mail", "acc1", "fyi", "mail", "", "mail", "acc1", "fyi", []string{"mail"}, false},
	}
	for _, tc := range cases {
		got := inboxreconcile.MatchBulkItem(
			tc.open, tc.hasConn, tc.source, tc.account, tc.tier, tc.kind,
			tc.fSources, tc.fSource, tc.fAccount, tc.fTier, tc.fKinds,
		)
		if got != tc.want {
			t.Fatalf("%s: MatchBulkItem = %v, want %v", tc.name, got, tc.want)
		}
		r.step("EvalFilingMatch", inboxTraceFilingState("match", tc.name, got,
			"none", "none", false, false, false, "none", false, false))
	}
	return r
}

func inboxTraceFilingResultsAndDecode(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("filing_results_and_decode", "filing")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	doneByCases := []struct {
		name, action, want string
	}{
		{"action_done", "done", "user"},
		{"action_dismiss", "dismiss", "dismissed"},
		{"action_reopen", "reopen", "user"},
		{"action_todo", "todo", "todo"},
		{"action_task", "task", "task"},
		{"action_other", "other", "user"},
	}
	for _, tc := range doneByCases {
		got := inboxreconcile.DoneByAction(tc.action)
		if got != tc.want {
			t.Fatalf("%s: DoneByAction = %q, want %q", tc.name, got, tc.want)
		}
		r.step("EvalFilingDoneBy", inboxTraceFilingState("doneby", tc.name, false,
			got, "none", false, false, false, "none", false, false))
	}

	parseReq := func(raw string) inboxreconcile.ParsedRequest {
		req, err := inboxreconcile.ParseAndValidateRequest(json.RawMessage(raw), now)
		if err != nil {
			t.Fatalf("ParseAndValidateRequest: %v", err)
		}
		return req
	}
	doneURL := parseReq(`{"action":"done","item_id":"item1","version":"v1","reason":"Resolved","evidence_url":"https://example.com/pr/1","resolved_at":"2026-12-20T11:55:00Z"}`)
	doneRef := parseReq(`{"action":"done","item_id":"item1","version":"v1","reason":"Resolved","evidence_ref":"ticket#42","resolved_at":"2026-12-20T11:55:00Z"}`)
	undoReq := parseReq(`{"action":"undo","item_id":"item1","reconcile_id":"r1"}`)

	doneChangedUndo := inboxreconcile.DoneResult(doneURL, true, "manager", "v1", "r1")
	if !doneChangedUndo.Changed || !doneChangedUndo.Done || doneChangedUndo.DoneBy != "manager" ||
		doneChangedUndo.Version != "v1" || doneChangedUndo.ReconcileID != "r1" ||
		doneChangedUndo.Reason == "" || doneChangedUndo.Evidence != "https://example.com/pr/1" ||
		doneChangedUndo.Undo == nil {
		t.Fatalf("DoneResult changed url = %+v", doneChangedUndo)
	}
	r.step("EvalFilingResult", inboxTraceFilingState("result", "done_changed_url_undo", false,
		"none", "done", doneChangedUndo.Changed, doneChangedUndo.Undo != nil,
		doneChangedUndo.Done, "url", false, false))

	doneChangedRef := inboxreconcile.DoneResult(doneRef, true, "manager", "v1", "")
	if !doneChangedRef.Changed || !doneChangedRef.Done || doneChangedRef.Undo != nil ||
		doneChangedRef.Evidence != "ticket#42" {
		t.Fatalf("DoneResult changed ref = %+v", doneChangedRef)
	}
	r.step("EvalFilingResult", inboxTraceFilingState("result", "done_changed_ref_no_undo", false,
		"none", "done", doneChangedRef.Changed, doneChangedRef.Undo != nil,
		doneChangedRef.Done, "ref", false, false))

	doneUnchanged := inboxreconcile.DoneResult(doneURL, false, "user", "v1", "")
	if doneUnchanged.Changed || !doneUnchanged.Done || doneUnchanged.Undo != nil ||
		doneUnchanged.Reason != "" || doneUnchanged.Evidence != "" {
		t.Fatalf("DoneResult unchanged = %+v", doneUnchanged)
	}
	r.step("EvalFilingResult", inboxTraceFilingState("result", "done_unchanged", false,
		"none", "done", doneUnchanged.Changed, doneUnchanged.Undo != nil,
		doneUnchanged.Done, "none", false, false))

	undoChanged := inboxreconcile.UndoResult(undoReq, true, "v1")
	if !undoChanged.Changed || undoChanged.Done || undoChanged.Version != "v1" || undoChanged.Undo != nil {
		t.Fatalf("UndoResult changed = %+v", undoChanged)
	}
	r.step("EvalFilingResult", inboxTraceFilingState("result", "undo_changed", false,
		"none", "undo", undoChanged.Changed, false, undoChanged.Done, "none", false, false))

	undoUnchanged := inboxreconcile.UndoResult(undoReq, false, "v1")
	if undoUnchanged.Changed || undoUnchanged.Done || undoUnchanged.Version != "v1" {
		t.Fatalf("UndoResult unchanged = %+v", undoUnchanged)
	}
	r.step("EvalFilingResult", inboxTraceFilingState("result", "undo_unchanged", false,
		"none", "undo", undoUnchanged.Changed, false, undoUnchanged.Done, "none", false, false))

	at := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	if _, _, got := inboxreconcile.MatchLatestDone(nil, "r1", "manager", at); got {
		t.Fatal("MatchLatestDone(nil) = true, want false")
	}
	r.step("EvalLatestDone", inboxTraceFilingState("latest", "latest_nil", false,
		"none", "none", false, false, false, "none", false, false))

	if id, by, got := inboxreconcile.MatchLatestDone(&at, "r1", "manager", at); !got || id != "r1" || by != "manager" {
		t.Fatalf("MatchLatestDone match = (%q, %q, %v)", id, by, got)
	}
	r.step("EvalLatestDone", inboxTraceFilingState("latest", "latest_match", false,
		"none", "none", false, false, false, "none", true, false))

	if _, _, got := inboxreconcile.MatchLatestDone(&at, "r1", "manager", at.Add(time.Second)); got {
		t.Fatal("MatchLatestDone mismatch = true, want false")
	}
	r.step("EvalLatestDone", inboxTraceFilingState("latest", "latest_mismatch", false,
		"none", "none", false, false, false, "none", false, false))

	decodeBulk := func(body string) (bool, int) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/bulk", strings.NewReader(body))
		_, _, _, _, ok := inboxreconcile.DecodeBulkRequest(rec, req)
		return ok, rec.Code
	}
	decodeDone := func(body string) (bool, int) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/done", strings.NewReader(body))
		_, _, ok := inboxreconcile.DecodeBulkDone(rec, req)
		return ok, rec.Code
	}
	decodeCases := []struct {
		name string
		run  func() (bool, int)
		want bool
	}{
		{"decode_done_items", func() (bool, int) {
			return decodeBulk(`{"action":"done","items":[{"id":"a","version":"v"}]}`)
		}, true},
		{"decode_bulk_items", func() (bool, int) {
			return decodeBulk(`{"action":"dismiss","items":[{"id":"a"}]}`)
		}, true},
		{"decode_reopen_ids", func() (bool, int) {
			return decodeBulk(`{"action":"reopen","ids":["a"]}`)
		}, true},
		{"decode_filter_done", func() (bool, int) {
			return decodeBulk(`{"action":"done","filter":{"tier":"fyi"},"as_of":"2026-12-20T00:00:00Z"}`)
		}, true},
		{"decode_invalid_action", func() (bool, int) {
			return decodeBulk(`{"action":"delete","items":[{"id":"a"}]}`)
		}, false},
		{"decode_items_and_filter", func() (bool, int) {
			return decodeBulk(`{"action":"done","items":[{"id":"a"}],"filter":{"tier":"fyi"},"as_of":"2026-12-20T00:00:00Z"}`)
		}, false},
		{"decode_no_targets", func() (bool, int) {
			return decodeBulk(`{"action":"done"}`)
		}, false},
		{"decode_filter_reopen", func() (bool, int) {
			return decodeBulk(`{"action":"reopen","filter":{"tier":"fyi"},"as_of":"2026-12-20T00:00:00Z"}`)
		}, false},
		{"decode_filter_no_asof", func() (bool, int) {
			return decodeBulk(`{"action":"done","filter":{"tier":"fyi"}}`)
		}, false},
		{"decode_invalid_tier", func() (bool, int) {
			return decodeBulk(`{"action":"done","filter":{"tier":"bogus"},"as_of":"2026-12-20T00:00:00Z"}`)
		}, false},
		{"decode_done_missing_bool", func() (bool, int) {
			return decodeDone(`{"items":[{"id":"a"}]}`)
		}, false},
	}
	for _, tc := range decodeCases {
		got, code := tc.run()
		if got != tc.want {
			t.Fatalf("%s: decode = %v (status %d), want %v", tc.name, got, code, tc.want)
		}
		if !tc.want && code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", tc.name, code)
		}
		r.step("EvalDecode", inboxTraceFilingState("decode", tc.name, false,
			"none", "none", false, false, false, "none", false, got))
	}
	return r
}

// ---------------------------------------------------------------------------
// Send settlement scenarios (send_settle.go)
// ---------------------------------------------------------------------------

type inboxTraceSendInput struct {
	delivered, verified           bool
	identity                      connectorwire.OutboundIdentity
	factKind, itemKind            connectorwire.TargetKind
	settledSeq                    int64
	at                            time.Time
	replyTo, inboxItemID          string
	factSuggestionVersion         int
	itemID                        string
	open, hasSuggestion           bool
	suggestionKind                string
	itemSuggestionVersion         int
	replaceable, userEdited       bool
	draftSeq                      int64
	draftSeqKnown                 bool
	draftAt                       time.Time
	handlingAgent, waitingOnOwner bool
	itemUpdatedAt, itemArrivedAt  time.Time
	itemLast                      string
	uniqueActiveDM                bool
	itemMessageIDs                []string
	fromPoll                      bool
}

func inboxTraceSendBase() inboxTraceSendInput {
	tSend := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	return inboxTraceSendInput{
		delivered: true, verified: true,
		identity:   connectorwire.OutboundIdentityUser,
		factKind:   connectorwire.TargetKindGroup,
		itemKind:   connectorwire.TargetKindGroup,
		settledSeq: 2, at: tSend,
		replyTo: "om_1", inboxItemID: "it_1", factSuggestionVersion: 1,
		itemID: "it_1", open: true, hasSuggestion: true,
		suggestionKind: "reply", itemSuggestionVersion: 1,
		replaceable: true, userEdited: false,
		draftSeq: 1, draftSeqKnown: true,
		draftAt:       tSend.Add(-time.Hour),
		handlingAgent: false, waitingOnOwner: true,
		itemUpdatedAt:  tSend.Add(-time.Hour),
		itemArrivedAt:  tSend.Add(-2 * time.Hour),
		itemLast:       "om_1",
		itemMessageIDs: []string{"om_1"},
	}
}

func inboxTraceSendDecision(in inboxTraceSendInput) supervisepure.SendSettlementDecision {
	fact := supervisepure.NewSendFactView(
		in.delivered, in.identity, in.verified, in.factKind,
		in.settledSeq, in.at, in.replyTo, in.inboxItemID,
		in.factSuggestionVersion, in.fromPoll,
	)
	return inboxreconcile.EvaluateSendFactSettlement(
		fact, in.itemID, in.open, in.itemKind,
		in.hasSuggestion, in.suggestionKind, in.itemSuggestionVersion,
		in.replaceable, in.userEdited, in.draftSeq, in.draftSeqKnown, in.draftAt,
		in.handlingAgent, in.waitingOnOwner,
		in.itemUpdatedAt, in.itemArrivedAt, in.itemLast,
		in.uniqueActiveDM, in.itemMessageIDs,
	)
}

func inboxTraceSendFact(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("send_settle_fact", "send")
	tSend := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name                                           string
		mutate                                         func(*inboxTraceSendInput)
		clear, advance, follow, keep, disarm, annotate bool
	}{
		{"fact_advance_ok", nil, true, true, true, false, false, true},
		{"fact_clear_newer_inbound", func(in *inboxTraceSendInput) {
			in.itemUpdatedAt = tSend.Add(time.Hour)
		}, true, false, false, false, false, true},
		{"fact_clear_agent", func(in *inboxTraceSendInput) {
			in.handlingAgent = true
		}, true, false, false, true, false, true},
		{"fact_clear_not_waiting", func(in *inboxTraceSendInput) {
			in.waitingOnOwner = false
		}, true, false, false, false, false, true},
		{"fact_annotate_non_replaceable", func(in *inboxTraceSendInput) {
			in.replaceable = false
		}, false, false, false, false, false, true},
		{"fact_annotate_user_edited", func(in *inboxTraceSendInput) {
			in.userEdited = true
		}, false, false, false, false, false, true},
		{"fact_annotate_no_suggestion", func(in *inboxTraceSendInput) {
			in.hasSuggestion = false
		}, false, false, false, false, false, true},
		{"fact_annotate_bot_identity", func(in *inboxTraceSendInput) {
			in.identity = connectorwire.OutboundIdentityBot
		}, false, false, false, false, false, true},
		{"fact_annotate_bot_target", func(in *inboxTraceSendInput) {
			in.factKind = connectorwire.TargetKindBotP2P
			in.itemKind = connectorwire.TargetKindBotP2P
		}, false, false, false, false, false, true},
		{"fact_annotate_unattributed", func(in *inboxTraceSendInput) {
			in.replyTo = ""
			in.inboxItemID = ""
			in.factSuggestionVersion = 0
		}, false, false, false, false, false, true},
		{"fact_not_newer", func(in *inboxTraceSendInput) {
			in.settledSeq = 1
		}, false, false, false, false, false, false},
		{"fact_seq_zero", func(in *inboxTraceSendInput) {
			in.settledSeq = 0
		}, false, false, false, false, false, false},
		{"fact_unverified", func(in *inboxTraceSendInput) {
			in.verified = false
		}, false, false, false, false, false, false},
		{"fact_closed", func(in *inboxTraceSendInput) {
			in.open = false
		}, false, false, false, false, false, false},
		{"fact_target_mismatch", func(in *inboxTraceSendInput) {
			in.itemKind = connectorwire.TargetKindUserP2P
		}, false, false, false, false, false, false},
		{"fact_legacy_time_ok", func(in *inboxTraceSendInput) {
			in.draftSeqKnown = false
			in.draftSeq = 0
		}, true, true, true, false, false, true},
		{"fact_legacy_time_stale", func(in *inboxTraceSendInput) {
			in.draftSeqKnown = false
			in.draftSeq = 0
			in.draftAt = tSend.Add(time.Hour)
		}, false, false, false, false, false, false},
	}
	for _, tc := range cases {
		in := inboxTraceSendBase()
		if tc.mutate != nil {
			tc.mutate(&in)
		}
		dec := inboxTraceSendDecision(in)
		if dec.ClearDraft() != tc.clear || dec.AdvanceState() != tc.advance ||
			dec.SynthesizeFollow() != tc.follow || dec.KeepAgent() != tc.keep ||
			dec.DisarmAutoStart() != tc.disarm || dec.Annotate() != tc.annotate {
			t.Fatalf("%s: decision = {clear:%v advance:%v follow:%v keep:%v disarm:%v annotate:%v}",
				tc.name, dec.ClearDraft(), dec.AdvanceState(), dec.SynthesizeFollow(),
				dec.KeepAgent(), dec.DisarmAutoStart(), dec.Annotate())
		}
		r.step("EvalSendFact", inboxTraceSendState("fact", tc.name,
			dec.ClearDraft(), dec.AdvanceState(), dec.SynthesizeFollow(),
			dec.KeepAgent(), dec.DisarmAutoStart(), dec.Annotate()))
	}
	return r
}

func inboxTraceSendPoll(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("send_settle_poll", "send")
	cases := []struct {
		name                                           string
		mutate                                         func(*inboxTraceSendInput)
		clear, advance, follow, keep, disarm, annotate bool
	}{
		{"poll_non_user", func(in *inboxTraceSendInput) {
			in.identity = connectorwire.OutboundIdentityBot
			in.handlingAgent = true
		}, false, false, false, true, false, true},
		{"poll_replaceable_advance", nil, true, true, true, false, false, true},
		{"poll_replaceable_agent", func(in *inboxTraceSendInput) {
			in.handlingAgent = true
		}, true, false, true, true, false, true},
		{"poll_no_suggestion_advance", func(in *inboxTraceSendInput) {
			in.hasSuggestion = false
		}, true, true, true, false, false, true},
		{"poll_fyi_conclusion_advance", func(in *inboxTraceSendInput) {
			in.replaceable = false
			in.itemSuggestionVersion = 1
			in.suggestionKind = "conclusion"
			// isFYIConclusion is passed through the settlement view below.
		}, true, true, true, false, false, true},
		{"poll_legacy_draft_advance", func(in *inboxTraceSendInput) {
			in.replaceable = false
			// isLegacyDraft is passed through the settlement view below.
		}, true, true, true, false, false, true},
		{"poll_non_replaceable", func(in *inboxTraceSendInput) {
			in.replaceable = false
			in.handlingAgent = true
		}, false, false, false, true, true, true},
	}
	for _, tc := range cases {
		in := inboxTraceSendBase()
		in.fromPoll = true
		if tc.mutate != nil {
			tc.mutate(&in)
		}
		fact := supervisepure.NewSendFactView(
			in.delivered, in.identity, in.verified, in.factKind,
			0, time.Time{}, "", "", 0, true,
		)
		isFYI := tc.name == "poll_fyi_conclusion_advance"
		isLegacy := tc.name == "poll_legacy_draft_advance"
		view := supervisepure.NewInboxSettlementView(
			in.itemID, in.open, in.itemKind,
			in.hasSuggestion, in.suggestionKind, in.itemSuggestionVersion,
			in.replaceable, in.userEdited, isFYI, isLegacy,
			in.draftSeq, in.draftSeqKnown, in.handlingAgent, in.waitingOnOwner,
			false, in.uniqueActiveDM, true, in.itemMessageIDs,
		)
		dec := supervisepure.SendSettlesItem(fact, view)
		if dec.ClearDraft() != tc.clear || dec.AdvanceState() != tc.advance ||
			dec.SynthesizeFollow() != tc.follow || dec.KeepAgent() != tc.keep ||
			dec.DisarmAutoStart() != tc.disarm || dec.Annotate() != tc.annotate {
			t.Fatalf("%s: poll decision = {clear:%v advance:%v follow:%v keep:%v disarm:%v annotate:%v}",
				tc.name, dec.ClearDraft(), dec.AdvanceState(), dec.SynthesizeFollow(),
				dec.KeepAgent(), dec.DisarmAutoStart(), dec.Annotate())
		}
		r.step("EvalSendPoll", inboxTraceSendState("poll", tc.name,
			dec.ClearDraft(), dec.AdvanceState(), dec.SynthesizeFollow(),
			dec.KeepAgent(), dec.DisarmAutoStart(), dec.Annotate()))
	}
	return r
}

// ---------------------------------------------------------------------------
// Ownership and handoff scenarios
// ---------------------------------------------------------------------------

func inboxTraceOwnership(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("ownership_classification", "ownership")
	same := func(m string) bool { return m == "" || m == "box" }
	handoff := func(pending bool) []assistantwire.InboxHandoff {
		return []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: pending}}
	}
	cases := []struct {
		name                                                 string
		id                                                   string
		open, hasAgent                                       bool
		agentSession, agentMachine, agentState               string
		agentWake, agentLost                                 bool
		hasHandling                                          bool
		handlingSession, handlingMachine, handlingState      string
		handoffs                                             []assistantwire.InboxHandoff
		sid, ref                                             string
		openWant, lookingWant, failedWant, pendWant, oldWant bool
	}{
		{"no_relation", "item-1", true, false, "", "", "", false, false, false, "", "", "", nil, "s-other", "item-2", false, false, false, false, false},
		{"open_agent_looking", "item-1", true, true, "s-1", "box", "running", false, false, true, "s-1", "box", "looking", nil, "s-1", "item-2", true, true, false, false, false},
		{"open_agent_failed", "item-1", true, true, "s-1", "box", "failed", false, false, true, "s-1", "box", "failed", nil, "s-1", "item-2", true, false, true, false, false},
		{"open_agent_running_no_handling", "item-1", true, true, "s-1", "box", "running", false, false, false, "", "", "", nil, "s-1", "item-2", true, true, false, false, false},
		{"open_agent_wake", "item-1", true, true, "s-1", "box", "waiting", true, false, true, "s-1", "box", "waiting", nil, "s-1", "item-2", true, true, false, false, false},
		{"open_handling_attached_waiting", "item-1", true, false, "", "", "", false, false, true, "s-1", "box", "waiting", nil, "s-1", "item-2", true, false, false, false, false},
		{"open_pending_handoff", "item-1", true, false, "", "", "", false, false, false, "", "", "", handoff(true), "s-draft", "item-2", false, false, false, true, false},
		{"resolved_handoff_detached", "item-1", true, false, "", "", "", false, false, false, "", "", "", handoff(false), "s-draft", "item-2", false, false, false, false, true},
		{"closed_pending_handoff_detached", "item-1", false, false, "", "", "", false, false, false, "", "", "", handoff(true), "s-draft", "item-2", false, false, false, false, true},
		{"id_ref_detached", "item-1", true, false, "", "", "", false, false, false, "", "", "", nil, "s-other", "item-1", false, false, false, false, true},
		{"agent_lost_detached", "item-1", true, true, "s-old", "box", "running", false, true, false, "", "", "", nil, "s-1", "item-2", false, false, false, false, true},
		{"handling_other_machine", "item-1", true, false, "", "", "", false, false, true, "s-1", "other", "looking", nil, "s-1", "item-2", false, false, false, false, false},
	}
	for _, tc := range cases {
		open, looking, failed, pending, old := inboxreconcile.ItemSessionOwnership(
			tc.id, tc.open,
			tc.hasAgent, tc.agentSession, tc.agentMachine, tc.agentState, tc.agentWake, tc.agentLost,
			tc.hasHandling, tc.handlingSession, tc.handlingMachine, tc.handlingState,
			tc.handoffs, tc.sid, tc.ref, same,
		)
		if open != tc.openWant || looking != tc.lookingWant || failed != tc.failedWant ||
			pending != tc.pendWant || old != tc.oldWant {
			t.Fatalf("%s: ownership = (%v,%v,%v,%v,%v), want (%v,%v,%v,%v,%v)",
				tc.name, open, looking, failed, pending, old,
				tc.openWant, tc.lookingWant, tc.failedWant, tc.pendWant, tc.oldWant)
		}
		r.step("EvalOwnership", inboxTraceOwnershipState(tc.name, open, looking, failed, pending, old))
	}
	return r
}

func inboxTraceHandoffOutcome(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return "send"
	}
	var msg *i18n.Message
	if !errors.As(err, &msg) {
		t.Fatalf("handoff error %T (%v) is not *i18n.Message", err, err)
	}
	switch msg.Key {
	case "assistant-inbox_handoff.archived":
		return "archived"
	case "assistant-inbox_handoff.stopped":
		return "stopped"
	case "assistant-inbox_handoff.read_only":
		return "read_only"
	case "http-status.not_found":
		return "missing"
	}
	t.Fatalf("unexpected handoff error key %q", msg.Key)
	return ""
}

func inboxTraceHandoff(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("handoff_destination", "handoff")
	cases := []struct {
		name string
		run  func(t *testing.T) string
		want string
	}{
		{
			"send_ok",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("ok", nil))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "ok"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"send",
		},
		{
			"archived",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				e.archived["arc"] = "1"
				row := e.addRow("m1", handoffAssistantRow("arc", nil))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "arc"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"archived",
		},
		{
			"stopped",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("stopped", func(r *proto.Session) {
					r.TurnErrorKind = proto.TurnErrorStopped
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "stopped"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"stopped",
		},
		{
			"read_only",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("ro", func(r *proto.Session) {
					r.ReadOnlyReason = "agent_read_only"
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "ro"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"read_only",
		},
		{
			"guest",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				e.guests["m1/guest"] = true
				row := e.addRow("m1", handoffAssistantRow("guest", nil))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "guest"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"not_assistant",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("plain", func(r *proto.Session) {
					r.Assistant = false
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "plain"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"unreadable",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("hidden", func(r *proto.Session) {
					r.LogicalPlaceholder = true
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "hidden"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"meeting_room",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("meet", func(r *proto.Session) {
					r.Cwd = "/tmp/guest-meeting/room"
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "meet"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"excluded_origin_aside",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("aside", func(r *proto.Session) {
					r.Origin = conversationhistory.OriginAside
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "aside"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"offline_resumable_ok",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("offline-ok", func(r *proto.Session) {
					r.Status = proto.StatusOffline
					r.Cwd = "/work"
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "offline-ok"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"send",
		},
		{
			"offline_pane_present",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("offline-pane", func(r *proto.Session) {
					r.Status = proto.StatusOffline
					r.Cwd = "/work"
					r.PaneID = "p1"
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "offline-pane"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"offline_wake_denied",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := e.addRow("m1", handoffAssistantRow("offline-start", func(r *proto.Session) {
					r.Status = proto.StatusOffline
					r.Cwd = "/work"
					r.Starting = true
				}))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "offline-start"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"archive_unknown",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				e.archiveKnown = false
				row := e.addRow("m1", handoffAssistantRow("unknown-archive", nil))
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "unknown-archive"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"node_offline",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: false, Reachable: true}}
				row := handoffAssistantRow("node-offline", nil)
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "node-offline"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"node_unreachable",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: false}}
				row := handoffAssistantRow("node-unreachable", nil)
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "node-unreachable"}, row,
					func(string, string) (proto.Session, bool) { return row, true },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
		{
			"decorated_missing",
			func(t *testing.T) string {
				e := newHandoffEnv()
				e.devs.summaries = []devices.Summary{{ID: "m1", Online: true, Reachable: true}}
				row := handoffAssistantRow("gone", nil)
				_, err := e.view().Destination(context.Background(),
					assistantwire.SessionRef{MachineID: "m1", SessionID: "gone"}, row,
					func(string, string) (proto.Session, bool) { return proto.Session{}, false },
					func(proto.Session) bool { return true })
				return inboxTraceHandoffOutcome(t, err)
			},
			"missing",
		},
	}
	for _, tc := range cases {
		got := tc.run(t)
		if got != tc.want {
			t.Fatalf("%s: handoff outcome = %q, want %q", tc.name, got, tc.want)
		}
		reason := got
		if got == "send" {
			reason = "none"
		}
		r.step("EvalHandoff", inboxTraceHandoffState(tc.name, got == "send", reason))
	}
	return r
}

// ---------------------------------------------------------------------------
// Cursor scenarios (cursor.go)
// ---------------------------------------------------------------------------

func inboxTraceCursorHolds(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("cursor_holds", "cursor")
	cases := []struct {
		name, last, alias, cursor string
		want                      bool
	}{
		{"equal", "legacy", "built-in", "legacy", true},
		{"alias_match", "legacy", "built-in", "built-in", true},
		{"mismatch", "legacy", "built-in", "new", false},
		{"empty_cursor", "legacy", "built-in", "", false},
		{"empty_both", "", "built-in", "", true},
		{"alias_empty_cursor", "legacy", "", "", false},
	}
	for _, tc := range cases {
		got := inboxreconcile.HoldsLast(tc.last, tc.alias, tc.cursor)
		if got != tc.want {
			t.Fatalf("%s: HoldsLast = %v, want %v", tc.name, got, tc.want)
		}
		r.step("EvalHolds", inboxTraceCursorState("holds", tc.name,
			tc.last, tc.alias, tc.cursor, "", "", 0, 1,
			false, false, false, false, got, false))
	}
	return r
}

type inboxTraceAliasInput struct {
	name                string
	legacy, thingLast   string
	alias               string
	done                string
	atTick, updatedTick int
	scoped, merged      bool
	want                bool
}

func inboxTraceAliasInputs() []inboxTraceAliasInput {
	return []inboxTraceAliasInput{
		{"valid_same_time", "legacy", "new", "built-in", "", 2, 2, false, false, true},
		{"valid_older", "legacy", "new", "built-in", "", 1, 2, false, false, true},
		{"valid_tick_one", "legacy", "new", "built-in", "", 1, 1, false, false, true},
		{"newer_at", "legacy", "new", "built-in", "", 2, 1, false, false, false},
		{"zero_at", "legacy", "new", "built-in", "", 0, 2, false, false, false},
		{"missing_legacy", "", "new", "built-in", "", 1, 2, false, false, false},
		{"other_legacy", "other", "new", "built-in", "", 1, 2, false, false, false},
		{"missing_last", "legacy", "", "built-in", "", 1, 2, false, false, false},
		{"same_last", "legacy", "legacy", "built-in", "", 1, 2, false, false, false},
		{"existing_alias", "legacy", "new", "new", "", 1, 2, false, false, false},
		{"done_set", "legacy", "new", "built-in", "done", 1, 2, false, false, false},
		{"scoped", "legacy", "new", "built-in", "", 1, 2, true, false, false},
		{"merged", "legacy", "new", "built-in", "", 1, 2, false, true, false},
	}
}

func inboxTraceAliasRun(t *testing.T, in inboxTraceAliasInput) bool {
	t.Helper()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	at := time.Time{}
	if in.atTick == 1 {
		at = base.Add(time.Hour)
	} else if in.atTick == 2 {
		at = base.Add(2 * time.Hour)
	}
	updated := base.Add(time.Duration(in.updatedTick) * time.Hour)
	thing := connectorwire.InboxThing{
		At: at, Last: in.thingLast, LegacyLast: in.legacy, Done: in.done,
	}
	got := inboxreconcile.CanAliasLast(thing, "legacy", in.alias, updated, in.scoped, in.merged)
	if got != in.want {
		t.Fatalf("%s: CanAliasLast = %v, want %v", in.name, got, in.want)
	}
	return got
}

func inboxTraceAliasState(in inboxTraceAliasInput, can bool) map[string]any {
	return inboxTraceCursorState("alias", in.name,
		"legacy", in.alias, "", in.legacy, in.thingLast,
		in.atTick, in.updatedTick, in.scoped, in.merged, in.done != "",
		false, false, can)
}

func inboxTraceCursorAliasApply(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("cursor_alias_apply", "cursor")
	inputs := inboxTraceAliasInputs()
	in := inputs[0]
	if in.name != "valid_same_time" {
		t.Fatalf("unexpected first alias case %q", in.name)
	}
	can := inboxTraceAliasRun(t, in)
	if !can {
		t.Fatal("valid_same_time CanAliasLast = false, want true")
	}
	r.step("EvalCanAlias", inboxTraceAliasState(in, can))
	r.step("ApplyCursorAlias", inboxTraceCursorState("apply", "applied",
		"new", "legacy", "", in.legacy, in.thingLast,
		in.atTick, in.updatedTick, in.scoped, in.merged, false,
		true, false, true))
	return r
}

func inboxTraceCursorAliasRefused(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("cursor_alias_refused", "cursor")
	inputs := inboxTraceAliasInputs()
	for _, in := range inputs[1:] {
		can := inboxTraceAliasRun(t, in)
		r.step("EvalCanAlias", inboxTraceAliasState(in, can))
	}
	return r
}

// ---------------------------------------------------------------------------
// Rollback scenarios (rows.go PutRows and review_writes.go PutReview)
// ---------------------------------------------------------------------------

type inboxTraceRowWriter interface {
	PutInboxItem(context.Context, string, []byte, time.Time, *time.Time) error
}

type inboxTraceRowStore struct {
	db             map[string]string
	prev           map[string]string
	wasNew         map[string]bool
	failID         string
	batchCalls     int
	postCalls      int
	singleCalls    []string
	restored       int
	failedSeen     bool
	wroteAfterFail bool
}

func newInboxTraceRowStore(prev map[string]string) *inboxTraceRowStore {
	db := make(map[string]string, len(prev))
	for id, data := range prev {
		db[id] = data
	}
	return &inboxTraceRowStore{
		db:     db,
		prev:   prev,
		wasNew: map[string]bool{},
	}
}

func (s *inboxTraceRowStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, _ *time.Time) error {
	s.singleCalls = append(s.singleCalls, id)
	val := string(data)
	if s.failedSeen && val != s.prev[id] {
		s.wroteAfterFail = true
	}
	if id == s.failID {
		s.failedSeen = true
		return errors.New("injected single row failure")
	}
	if val != s.prev[id] {
		s.wasNew[id] = true
	} else if s.wasNew[id] {
		s.restored++
		s.wasNew[id] = false
	}
	s.db[id] = val
	return nil
}

type inboxTraceBatchStore struct {
	*inboxTraceRowStore
	batchErr error
}

func (s *inboxTraceBatchStore) PutInboxItems(_ context.Context, rows []db.InboxRow) error {
	s.batchCalls++
	if s.batchErr != nil {
		s.failedSeen = true
		return s.batchErr
	}
	for _, r := range rows {
		val := string(r.Data)
		if val != s.prev[r.ID] {
			s.wasNew[r.ID] = true
		}
		s.db[r.ID] = val
	}
	return nil
}

type inboxTracePostStore struct {
	*inboxTraceRowStore
	postErr error
}

func (s *inboxTracePostStore) PutConversationInboxItems(_ context.Context, _, _ string, rows []db.InboxRow) error {
	s.postCalls++
	if s.postErr != nil {
		s.failedSeen = true
		return s.postErr
	}
	for _, r := range rows {
		s.db[r.ID] = string(r.Data)
	}
	return nil
}

func inboxTraceRowsResult(store *inboxTraceRowStore, rollback bool, rows []db.InboxRow, failed map[string]bool) map[string]any {
	newInDB := 0
	for _, r := range rows {
		if store.db[r.ID] == string(r.Data) {
			newInDB++
		}
	}
	downgraded := store.batchCalls > 0 && len(store.singleCalls) > 0
	outcome := "ok"
	if len(failed) > 0 {
		outcome = "failed"
	}
	return map[string]any{
		"newInDB": newInDB, "restored": store.restored, "failed": len(failed),
		"downgraded": downgraded, "outcome": outcome,
		"wroteAfterFail": store.wroteAfterFail, "rollback": rollback,
	}
}

func inboxTraceRollbackPutRows(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("rollback_putrows", "rows")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	makeRows := func(n int) (prev, rows []db.InboxRow, prevMap map[string]string) {
		prevMap = map[string]string{}
		for i := 0; i < n; i++ {
			id := "row-" + string(rune('0'+i))
			prev = append(prev, db.InboxRow{ID: id, Data: []byte("prev-" + id), UpdatedAt: now})
			rows = append(rows, db.InboxRow{ID: id, Data: []byte("new-" + id), UpdatedAt: now})
			prevMap[id] = "prev-" + id
		}
		return prev, rows, prevMap
	}
	step := func(name, storeKind string, rollback, post bool, n, failAt int,
		prev []db.InboxRow, rows []db.InboxRow, store *inboxTraceRowStore, failed map[string]bool,
	) {
		res := inboxTraceRowsResult(store, rollback, rows, failed)
		wantNew := map[string]int{
			"batch_ok": 2, "batch_fail": 0, "single_ok": 2,
			"single_fail_at_0": 0, "single_fail_at_1": 0, "single_fail_at_2": 0,
			"post_fail": 0, "no_rollback_partial": 2,
		}[name]
		if res["newInDB"].(int) != wantNew {
			t.Fatalf("%s: newInDB = %d, want %d", name, res["newInDB"], wantNew)
		}
		r.step("PutRowsRollback", inboxTraceRowsState(name, storeKind, rollback, n, failAt,
			res["newInDB"].(int), res["restored"].(int), res["failed"].(int),
			res["downgraded"].(bool), res["outcome"].(string), res["wroteAfterFail"].(bool)))
	}

	// batch_ok
	prev, rows, pm := makeRows(2)
	store := &inboxTraceBatchStore{inboxTraceRowStore: newInboxTraceRowStore(pm)}
	failed := inboxreconcile.PutRows(context.Background(), store, nil, [2]string{}, false,
		func(string, ...any) {}, prev, rows, nil, now)
	step("batch_ok", "batch", true, false, 2, 0, prev, rows, store.inboxTraceRowStore, failed)

	// batch_fail
	prev, rows, pm = makeRows(2)
	store = &inboxTraceBatchStore{inboxTraceRowStore: newInboxTraceRowStore(pm), batchErr: errors.New("injected batch rejection")}
	failed = inboxreconcile.PutRows(context.Background(), store, nil, [2]string{}, false,
		func(string, ...any) {}, prev, rows, nil, now)
	if len(store.singleCalls) != 0 {
		t.Fatalf("batch_fail downgraded to single writes: %v", store.singleCalls)
	}
	step("batch_fail", "batch", true, false, 2, 0, prev, rows, store.inboxTraceRowStore, failed)

	// single_ok
	prev, rows, pm = makeRows(2)
	single := newInboxTraceRowStore(pm)
	failed = inboxreconcile.PutRows(context.Background(), single, nil, [2]string{}, false,
		func(string, ...any) {}, prev, rows, nil, now)
	step("single_ok", "single", true, false, 2, 0, prev, rows, single, failed)

	// single_fail_at_0/1/2
	for i := 0; i < 3; i++ {
		prev, rows, pm = makeRows(3)
		single = newInboxTraceRowStore(pm)
		single.failID = rows[i].ID
		failed = inboxreconcile.PutRows(context.Background(), single, nil, [2]string{}, false,
			func(string, ...any) {}, prev, rows, nil, now)
		step("single_fail_at_"+string(rune('0'+i)), "single", true, false, 3, i, prev, rows, single, failed)
	}

	// post_fail
	prev, rows, pm = makeRows(1)
	postStore := &inboxTracePostStore{inboxTraceRowStore: newInboxTraceRowStore(pm), postErr: errors.New("injected post rejection")}
	failed = inboxreconcile.PutRows(context.Background(), postStore, nil, [2]string{"m", "s"}, true,
		func(string, ...any) {}, prev, rows, nil, now)
	step("post_fail", "post", true, true, 1, 0, prev, rows, postStore.inboxTraceRowStore, failed)

	// no_rollback_partial
	prev, rows, pm = makeRows(3)
	single = newInboxTraceRowStore(pm)
	single.failID = rows[2].ID
	failed = inboxreconcile.PutRows(context.Background(), single, nil, [2]string{}, false,
		func(string, ...any) {}, nil, rows, nil, now)
	step("no_rollback_partial", "single", false, false, 3, 2, prev, rows, single, failed)
	return r
}

type inboxTraceReviewValue struct {
	V string `json:"v"`
}

type inboxTraceReviewStore struct {
	current []byte
	mode    string
}

func (s *inboxTraceReviewStore) CompareAndSwapInboxReview(
	_ context.Context, _ db.InboxRow, compare func([]byte) bool,
) ([]byte, bool, error) {
	switch s.mode {
	case "error":
		return nil, false, errors.New("injected review store error")
	case "conflict":
		return append([]byte(nil), s.current...), false, nil
	default:
		if compare(s.current) {
			return nil, true, nil
		}
		return append([]byte(nil), s.current...), false, nil
	}
}

func inboxTraceReviewLabel(raw []byte) string {
	switch string(raw) {
	case `{"v":"b0"}`:
		return "b0"
	case `{"v":"b1"}`:
		return "b1"
	}
	return "invalid"
}

func inboxTraceRollbackPutReview(t *testing.T) *inboxTraceRecorder {
	t.Helper()
	r := newInboxTraceRecorder("rollback_putreview", "review")
	normalize := func(v *inboxTraceReviewValue) []byte {
		raw, _ := json.Marshal(v)
		return raw
	}
	cases := []struct {
		name, mode, current string
	}{
		{"save_ok", "save", `{"v":"b0"}`},
		{"conflict", "conflict", `{"v":"b1"}`},
		{"db_error", "error", `{"v":"b1"}`},
	}
	for _, tc := range cases {
		store := &inboxTraceReviewStore{current: []byte(tc.current), mode: tc.mode}
		before := []byte(`{"v":"b0"}`)
		next := db.InboxRow{ID: "item1", Data: []byte(`{"v":"next"}`)}
		failed, superseded := inboxreconcile.PutReview[inboxTraceReviewValue](
			context.Background(), store, next, &before, normalize, func(string, ...any) {},
		)
		beforeLabel := inboxTraceReviewLabel(before)
		storeLabel := inboxTraceReviewLabel(store.current)
		reviewFailed := len(failed) > 0
		if tc.name == "save_ok" {
			if reviewFailed || superseded || beforeLabel != "b0" {
				t.Fatalf("save_ok: failed=%v superseded=%v before=%q", failed, superseded, before)
			}
		} else if tc.name == "conflict" {
			if !reviewFailed || !superseded || beforeLabel != "b1" {
				t.Fatalf("conflict: failed=%v superseded=%v before=%q", failed, superseded, before)
			}
		} else if !reviewFailed || superseded || beforeLabel != "b0" {
			t.Fatalf("db_error: failed=%v superseded=%v before=%q", failed, superseded, before)
		}
		outcome := "failed"
		if !reviewFailed && !superseded {
			outcome = "saved"
		}
		r.step("PutReview", inboxTraceReviewState(tc.name, beforeLabel, storeLabel,
			reviewFailed, superseded, outcome))
	}
	return r
}

// ---------------------------------------------------------------------------
// Trace export entry point
// ---------------------------------------------------------------------------

var inboxTraceRequiredActions = []string{
	"EvalGroupRead", "EvalGroupReplied", "EvalFollowClear",
	"EvalSuggestionClear", "EvalSelfReply",
	"GuardDoneAllow", "GuardDoneRefuse", "GuardAlreadyDone",
	"GuardUndoAllowWithID", "GuardUndoAllowNoID", "GuardUndoRefuse",
	"GuardAlreadyOpen", "GuardNewMessage", "GuardUserClose",
	"EvalFilingMatch", "EvalFilingDoneBy", "EvalFilingResult",
	"EvalLatestDone", "EvalDecode",
	"EvalSendFact", "EvalSendPoll", "EvalOwnership", "EvalHandoff",
	"EvalHolds", "EvalCanAlias", "ApplyCursorAlias",
	"PutRowsRollback", "PutReview",
}

func TestInboxReconcileTraceExport(t *testing.T) {
	scenarios := []*inboxTraceRecorder{
		inboxTraceGroupRead(t),
		inboxTraceGroupRepliedFollowSelfReply(t),
		inboxTraceReconcileDoneUndo(t),
		inboxTraceReconcileContention(t),
		inboxTraceFilingMatch(t),
		inboxTraceFilingResultsAndDecode(t),
		inboxTraceSendFact(t),
		inboxTraceSendPoll(t),
		inboxTraceOwnership(t),
		inboxTraceHandoff(t),
		inboxTraceCursorHolds(t),
		inboxTraceCursorAliasApply(t),
		inboxTraceCursorAliasRefused(t),
		inboxTraceRollbackPutRows(t),
		inboxTraceRollbackPutReview(t),
	}
	if len(scenarios) != 15 {
		t.Fatalf("expected 15 trace scenarios, got %d", len(scenarios))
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
				t.Fatalf("%s row %d component = %v, want %s",
					r.scenario, i, row.State["component"], r.component)
			}
			for _, action := range row.Actions {
				seenActions[action] = true
			}
		}
	}
	for _, action := range inboxTraceRequiredActions {
		if !seenActions[action] {
			t.Fatalf("trace scenarios never exercised modeled action %s", action)
		}
	}

	outDir := os.Getenv(inboxTraceEnv)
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
