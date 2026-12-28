package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func newToolHostWithAuthority(t *testing.T, records modapi.RecordsPort, authority func(context.Context, modapi.ToolCall, modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error), governance modapi.WorkspaceGovernancePort) *customHost {
	t.Helper()
	if governance == nil {
		governance = &okrConfirmGovernance{}
	}
	h := &customHost{
		mux:     http.NewServeMux(),
		records: records,
		todos: &spyTodoPort{
			config:     okrTargetConfig{authority: authority},
			governance: governance,
		},
	}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	return h
}

func findOKRTool(t *testing.T, h *customHost, name string) *modapi.MCPTool {
	t.Helper()
	for i := range h.tools {
		if h.tools[i].Name == name {
			return &h.tools[i]
		}
	}
	t.Fatalf("MCP tool %s is not registered", name)
	return nil
}

func runOKRToolCall(t *testing.T, h *customHost, name string, call modapi.ToolCall, args any) (modapi.ToolResult, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	if len(call.Args) == 0 {
		call.Args = modapi.ToolArgs(raw)
	}
	return findOKRTool(t, h, name).Run(t.Context(), call)
}

// TestLeadAuthorityGateRejectsEveryUnauthorizedCall exercises every lead-class tool: an empty session, a former or
// other-direction session, an unknown/cross-manager direction lookup and a stale tenure are all rejected before any
// store write. The proposal decision tool is intentionally absent: it is the owner-approval class.
func TestLeadAuthorityGateRejectsEveryUnauthorizedCall(t *testing.T) {
	records := newMemoryRecords()
	h := newToolHostWithAuthority(t, records, nil, nil)

	tools := []struct {
		name string
		args any
	}{
		{"workspace_okr_cycle_save", okrCycleRequest("dir-1", "tenure-1", "cycle-1", "active")},
		{"workspace_okr_key_result_update", okrwire.KeyResultUpdateRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1",
			KeyResultID: "kr-1", ExpectedRevision: 1,
			Status: keyResultStatusPtr(okrwire.KeyResultMet),
		}},
		{"workspace_okr_observation_record", okrObservationRequest("dir-1", "tenure-1", "cycle-1", "idem", "head", 1, 100)},
		{"workspace_okr_artifact_ingest", okrwire.ArtifactIngestRequest{DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1"}},
		{"workspace_okr_controls_set", okrwire.ControlsPatch{DirectionID: "dir-1", TenureID: "tenure-1"}},
		{"workspace_okr_guidance_propose", guidanceProposal("dir-1", "tenure-1", "fp-gate")},
		{"workspace_okr_cycle_rollover", okrwire.RolloverRequest{DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1"}},
		{"workspace_okr_presentation_publish", okrPresentationWriteArgs{
			DirectionID: "dir-1", TenureID: "tenure-1",
			Spec: okrwire.PresentationSpec{SchemaVersion: "v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}},
		}},
		{"workspace_okr_presentation_update", okrPresentationWriteArgs{
			DirectionID: "dir-1", TenureID: "tenure-1", ExpectedRevision: 1,
			Spec: okrwire.PresentationSpec{SchemaVersion: "v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}},
		}},
		{"workspace_okr_presentation_clear", okrPresentationClearArgs{DirectionID: "dir-1", TenureID: "tenure-1"}},
	}

	for _, tc := range tools {
		t.Run(tc.name+"/empty-session", func(t *testing.T) {
			_, err := runOKRToolCall(t, h, tc.name, modapi.ToolCall{}, tc.args)
			if !errors.Is(err, modapi.ErrWorkspaceLeadUnauthorized) || !errors.Is(err, errOKRForbidden) {
				t.Fatalf("empty session err = %v, want lead unauthorized + forbidden", err)
			}
		})
		t.Run(tc.name+"/former-lead-session", func(t *testing.T) {
			_, err := runOKRToolCall(t, h, tc.name, modapi.ToolCall{Session: "former-lead-session"}, tc.args)
			if !errors.Is(err, modapi.ErrWorkspaceLeadUnauthorized) || !errors.Is(err, errOKRForbidden) {
				t.Fatalf("former session err = %v, want lead unauthorized + forbidden", err)
			}
		})
	}

	// A direction unknown to this manager (including a cross-manager call) fails at the manager lookup and is
	// normalized to the forbidden write class; no client-supplied tenure is trusted.
	unknown := newToolHostWithAuthority(t, records, func(context.Context, modapi.ToolCall, modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
		return "", errors.New("direction is not visible to this manager")
	}, nil)
	for _, tc := range tools {
		_, err := runOKRToolCall(t, unknown, tc.name, modapi.ToolCall{Session: "dir-1"}, tc.args)
		if !errors.Is(err, errOKRForbidden) || !strings.Contains(err.Error(), "not visible") {
			t.Fatalf("%s unknown direction err = %v, want forbidden lookup error", tc.name, err)
		}
	}

	// A valid seat whose current tenure differs from the request body is rejected rather than re-pinning the body.
	staleTenure := newToolHostWithAuthority(t, records, func(context.Context, modapi.ToolCall, modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
		return "tenure-current", nil
	}, nil)
	for _, tc := range tools {
		_, err := runOKRToolCall(t, staleTenure, tc.name, modapi.ToolCall{Session: "dir-1"}, tc.args)
		if !errors.Is(err, errOKRForbidden) || !strings.Contains(err.Error(), "is not the current lead tenure") {
			t.Fatalf("%s stale tenure err = %v, want forbidden tenure mismatch", tc.name, err)
		}
	}

	// A manager that does not expose the narrow authority capability fails closed instead of trusting callers.
	noAuthority := &customHost{
		mux:     http.NewServeMux(),
		records: records,
		todos:   &spyTodoPort{config: &spyWorkspaceConfig{}},
	}
	if err := (Module{}).Register(noAuthority); err != nil {
		t.Fatal(err)
	}
	for _, tc := range tools {
		_, err := runOKRToolCall(t, noAuthority, tc.name, modapi.ToolCall{Session: "dir-1"}, tc.args)
		if !errors.Is(err, errOKRForbidden) || !strings.Contains(err.Error(), "authoritative direction seat") {
			t.Fatalf("%s missing authority err = %v, want fail-closed forbidden", tc.name, err)
		}
	}
}

// TestProposalDecideUsesOwnerApprovalOnly proves the decision class is gated by the owner confirmation seam, not by
// the lead seat, and that a denied confirmation never applies the decision.
func TestProposalDecideUsesOwnerApprovalOnly(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	gov := &okrConfirmGovernance{}
	h := newToolHostWithAuthority(t, records, nil, gov)

	// Seed a current proposal through the same record store the module reads.
	seed := newOKRStore(records)
	seed.directions = okrTargetConfig{}
	proposed := mustProposeGuidance(t, seed, guidanceProposal("dir-1", "tenure-1", "fp-decide"))
	decision := okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: proposed.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	}

	gov.deny = true
	_, err := runOKRToolCall(t, h, "workspace_okr_proposal_decide", modapi.ToolCall{Session: "dir-1"}, decision)
	if err == nil || !strings.Contains(err.Error(), "owner did not confirm") {
		t.Fatalf("denied confirmation err = %v, want rejection", err)
	}
	if gov.confirmCalls() != 1 || gov.tools[0] != "workspace_okr_proposal_decide" {
		t.Fatalf("governance calls = %+v tools=%v", gov.calls, gov.tools)
	}
	stillOpen, err := seed.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil || stillOpen.Proposal == nil || stillOpen.Proposal.ID != proposed.Proposal.ID {
		t.Fatalf("denied decision mutated guidance: %+v err=%v", stillOpen.Proposal, err)
	}

	gov.deny = false
	result, err := runOKRToolCall(t, h, "workspace_okr_proposal_decide", modapi.ToolCall{Session: "dir-1"}, decision)
	if err != nil {
		t.Fatalf("confirmed decide: %v", err)
	}
	var decided okrwire.DecisionResult
	if err := json.Unmarshal([]byte(result.Text), &decided); err != nil || decided.Cycle == nil {
		t.Fatalf("decide result = %s, err %v", result.Text, err)
	}
	if gov.confirmCalls() != 2 {
		t.Fatalf("want two confirmations, got %d", gov.confirmCalls())
	}
	// The owner card receives the decoded request, not an empty/raw body.
	if len(gov.calls[1].Args) == 0 || !strings.Contains(string(gov.calls[1].Args), `"decision":"accept"`) {
		t.Fatalf("confirmation args = %q", gov.calls[1].Args)
	}
}

// protectedTestStore builds a tenure with an active cycle and explicit source protection.
func protectedTestStore(t *testing.T) (*okrStore, string, string, string) {
	t.Helper()
	ctx := t.Context()
	const direction, tenure, cycle = "dir-1", "tenure-1", "cycle-1"
	s := newOKRStore(newMemoryRecords())
	okrAuthorize(t, s, direction, tenure)
	if _, err := s.saveCycle(ctx, okrCycleRequest(direction, tenure, cycle, "active")); err != nil {
		t.Fatal(err)
	}
	op, enabled, err := s.protectionEnableOp(ctx, direction, tenure, cycle)
	if err != nil || !enabled {
		t.Fatalf("enable protection op=%+v enabled=%v err=%v", op, enabled, err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}
	return s, direction, tenure, cycle
}

func assertProtected(t *testing.T, s *okrStore, direction, tenure, cycle string) {
	t.Helper()
	_, err := s.recordObservation(t.Context(), okrObservationRequest(direction, tenure, cycle, "blocked-obs", "head", 9, 1))
	if !errors.Is(err, errOKRProtected) || !errors.Is(err, errOKRForbidden) {
		t.Fatalf("ordinary observation err = %v, want protected/forbidden", err)
	}
	_, err = s.ingestArtifact(t.Context(), okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), CycleID: okrwire.CycleID(cycle),
	})
	if !errors.Is(err, errOKRProtected) || !errors.Is(err, errOKRForbidden) {
		t.Fatalf("ordinary artifact err = %v, want protected/forbidden", err)
	}
}

// TestProtectionSurvivesCycleReplacementAndOldClientResave proves the separate protection record cannot be cleared
// by a whole-snapshot replacement or an old client resave that carries no protection field.
func TestProtectionSurvivesCycleReplacementAndOldClientResave(t *testing.T) {
	ctx := t.Context()
	s, direction, tenure, cycle := protectedTestStore(t)
	assertProtected(t, s, direction, tenure, cycle)

	// Whole-snapshot replacement (revisioned update) keeps protection.
	current, _, err := s.cycle(ctx, direction, tenure, cycle)
	if err != nil {
		t.Fatal(err)
	}
	replacement := okrCycleRequest(direction, tenure, cycle, "active")
	replacement.ExpectedRevision = current.Revision
	replacement.Cycle.Title = "Replaced definition"
	if _, err := s.saveCycle(ctx, replacement); err != nil {
		t.Fatalf("cycle replacement: %v", err)
	}
	state, _, err := s.protection(ctx, direction, tenure)
	if err != nil || state == nil || state.Cycle != cycle {
		t.Fatalf("protection after replacement = %+v err=%v", state, err)
	}
	assertProtected(t, s, direction, tenure, cycle)

	// An old client resave omits direction/tenure on the nested snapshot and carries no protection field at all;
	// resolveTenure falls back to the live pointer and the protection record survives.
	current, _, err = s.cycle(ctx, direction, tenure, cycle)
	if err != nil {
		t.Fatal(err)
	}
	oldClient := okrCycleRequest(direction, "", cycle, "active")
	oldClient.ExpectedRevision = current.Revision
	oldClient.Cycle.Title = "Old client resave"
	if _, err := s.saveCycle(ctx, oldClient); err != nil {
		t.Fatalf("old-client resave: %v", err)
	}
	state, _, err = s.protection(ctx, direction, tenure)
	if err != nil || state == nil {
		t.Fatalf("protection after old-client resave = %+v err=%v", state, err)
	}
	assertProtected(t, s, direction, tenure, cycle)
}

// TestProtectionSurvivesProposalAccept proves an owner-approved proposal that activates a cycle cannot clear the
// tenure protection boundary.
func TestProtectionSurvivesProposalAccept(t *testing.T) {
	ctx := t.Context()
	s := newOKRStore(newMemoryRecords())
	const direction, tenure = "dir-1", "tenure-1"
	okrAuthorize(t, s, direction, tenure)
	proposed := mustProposeGuidance(t, s, guidanceProposal(direction, tenure, "fp-protected"))

	op, enabled, err := s.protectionEnableOp(ctx, direction, tenure, "cycle-initial")
	if err != nil || !enabled {
		t.Fatalf("enable protection op=%+v err=%v", op, err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}

	accepted, err := s.decide(ctx, okrwire.DecisionRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		ProposalID: proposed.Proposal.ID, ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	})
	if err != nil || accepted.Cycle == nil {
		t.Fatalf("proposal accept: %+v err=%v", accepted, err)
	}
	if state, _, err := s.protection(ctx, direction, tenure); err != nil || state == nil {
		t.Fatalf("protection after decision = %+v err=%v", state, err)
	}
	assertProtected(t, s, direction, tenure, string(accepted.Cycle.Cycle.ID))
}

// TestProtectionSurvivesRollover proves archive_and_start_next keeps protection for the next active cycle.
func TestProtectionSurvivesRollover(t *testing.T) {
	ctx := t.Context()
	s, direction, tenure, cycle := protectedTestStore(t)

	next := okrCycleRequest("", tenure, "cycle-next", "draft")
	rolled, err := s.rollover(ctx, okrwire.RolloverRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), CycleID: okrwire.CycleID(cycle),
		ExpectedRevision: 1, Action: okrwire.RolloverArchiveAndStartNext,
		NextCycle: &okrwire.CycleInput{Cycle: next.Cycle, Metrics: next.Metrics, Series: next.Series},
	})
	if err != nil || rolled.Next == nil {
		t.Fatalf("rollover: %+v err=%v", rolled, err)
	}
	if state, _, err := s.protection(ctx, direction, tenure); err != nil || state == nil {
		t.Fatalf("protection after rollover = %+v err=%v", state, err)
	}
	assertProtected(t, s, direction, tenure, string(rolled.Next.Cycle.ID))
}

// TestProtectionIsEnabledOnlyByBoundAdmission verifies the scheduler-bound path is the sole writer that both passes
// and explicitly turns protection on; replays stay idempotent, and ordinary writes stay blocked afterwards.
func TestProtectionIsEnabledOnlyByBoundAdmission(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	ticket := bindForTest(t, s, f, b)

	if state, _, err := s.protection(ctx, b.Direction, testScopeTenure); err != nil || state != nil {
		t.Fatalf("protection before collection = %+v err=%v", state, err)
	}
	report := collectionBenchmark(s)
	if _, err := s.ingestBoundArtifact(ctx, ticket, "occ-1", report); err != nil {
		t.Fatalf("bound artifact: %v", err)
	}
	state, _, err := s.protection(ctx, b.Direction, testScopeTenure)
	if err != nil || state == nil || state.Cycle != "cycle" {
		t.Fatalf("protection after bound ingest = %+v err=%v", state, err)
	}

	// Repeated scheduled runs replay the same artifact idempotently without tripping the protection CAS.
	replay := collectionBenchmark(s)
	got, err := s.ingestBoundArtifact(ctx, ticket, "occ-1", replay)
	if err != nil || !got.Replayed {
		t.Fatalf("bound replay = %+v err=%v", got, err)
	}
	_, err = s.recordObservation(ctx, okrObservationRequest(b.Direction, testScopeTenure, "cycle", "manual", "head", 3, 1))
	if !errors.Is(err, errOKRProtected) {
		t.Fatalf("manual observation after collection err = %v, want protected", err)
	}

	// A different tenure of the same direction is legacy: no protection record is inferred from the sibling.
	otherTenure := "term-legacy"
	okrAuthorize(t, s, b.Direction, otherTenure)
	if _, err := s.saveCycle(ctx, okrCycleRequest(b.Direction, otherTenure, "cycle-legacy", "active")); err != nil {
		t.Fatal(err)
	}
	if state, _, err := s.protection(ctx, b.Direction, otherTenure); err != nil || state != nil {
		t.Fatalf("sibling tenure inherited protection: %+v err=%v", state, err)
	}
	if _, err := s.recordObservation(ctx, okrObservationRequest(b.Direction, otherTenure, "cycle-legacy", "legacy", "head", 1, 50)); err != nil {
		t.Fatalf("legacy tenure observation must remain allowed: %v", err)
	}
}

// TestProtectedCycleControlsStayIndependent proves the four controls remain separate, mutable state even while the
// measurement boundary is closed, over both the store and the owner HTTP route.
func TestProtectedCycleControlsStayIndependent(t *testing.T) {
	s, direction, tenure, _ := protectedTestStore(t)
	ctx := t.Context()

	patch := func(in okrwire.ControlsPatch) okrwire.ControlsState {
		t.Helper()
		in.DirectionID = okrwire.DirectionID(direction)
		in.TenureID = okrwire.TenureID(tenure)
		state, err := s.setControls(ctx, in)
		if err != nil {
			t.Fatalf("controls patch %+v: %v", in, err)
		}
		return state
	}
	// okrAuthorize starts with target_accepted and collection_authorized true; each patch must move only its own field.
	state := patch(okrwire.ControlsPatch{UIVisible: okrBool(true)})
	if !state.UIVisible || !state.TargetAccepted || !state.CollectionAuthorized || state.AlertsSubscribed {
		t.Fatalf("after ui patch = %+v", state)
	}
	state = patch(okrwire.ControlsPatch{CollectionAuthorized: okrBool(false)})
	if !state.UIVisible || !state.TargetAccepted || state.CollectionAuthorized || state.AlertsSubscribed {
		t.Fatalf("after collection patch = %+v", state)
	}
	state = patch(okrwire.ControlsPatch{TargetAccepted: okrBool(false)})
	if !state.UIVisible || state.TargetAccepted || state.CollectionAuthorized || state.AlertsSubscribed {
		t.Fatalf("after target patch = %+v", state)
	}
	state = patch(okrwire.ControlsPatch{AlertsSubscribed: okrBool(true)})
	if !state.UIVisible || !state.AlertsSubscribed || state.TargetAccepted || state.CollectionAuthorized {
		t.Fatalf("after alerts patch = %+v", state)
	}

	// Owner HTTP route (full role) still reaches controls under protection; measurement routes are closed.
	records := s.records
	h := newOKRAPIHost(t, records)
	body := `{"tenure_id":"` + tenure + `","ui_visible":false,"alerts_subscribed":false}`
	rec := okrHTTP(t, h, http.MethodPut, modapi.TaskWorkspacePath+"/okr/directions/"+direction+"/controls", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("controls HTTP under protection = %d %s", rec.Code, rec.Body.String())
	}
	obsBody := `{"tenure_id":"` + tenure + `","cycle_id":"cycle-1","observation":{"id":"http-blocked","series_id":"primary","value":1,"measured_at":"2026-12-21T00:00:00Z","mainline_order":1,"idempotency_key":"http-blocked","quality":"verified"}}`
	rec = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/"+direction+"/observations", obsBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("observation HTTP under protection = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

// TestProtectedCycleMCPLeadStillAuthenticates is the end-to-end tool boundary: a valid live lead passes the seat
// check but the protected store rejects the ordinary measurement write.
func TestProtectedCycleMCPLeadStillAuthenticates(t *testing.T) {
	records := newMemoryRecords()
	h := newOKRAPIHost(t, records)
	seed := newOKRStore(records)
	seed.directions = okrTargetConfig{}
	okrAuthorize(t, seed, "dir-1", "tenure-1")
	if _, err := seed.saveCycle(t.Context(), okrCycleRequest("dir-1", "tenure-1", "cycle-1", "active")); err != nil {
		t.Fatal(err)
	}
	op, enabled, err := seed.protectionEnableOp(t.Context(), "dir-1", "tenure-1", "cycle-1")
	if err != nil || !enabled {
		t.Fatal(err)
	}
	if err := seed.commit(t.Context(), []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}

	req := okrObservationRequest("dir-1", "tenure-1", "cycle-1", "mcp-blocked", "head", 7, 42)
	raw, _ := json.Marshal(req)
	_, err = runOKRToolCall(t, h, "workspace_okr_observation_record", okrLeadToolCall(raw), req)
	if !errors.Is(err, errOKRProtected) || !errors.Is(err, errOKRForbidden) {
		t.Fatalf("MCP observation err = %v, want protected", err)
	}

	// Lead orchestration (cycle replacement) remains available and keeps protection.
	cycle := okrCycleRequest("dir-1", "tenure-1", "cycle-1", "active")
	cycle.ExpectedRevision = 1
	cycle.Cycle.Title = "MCP lead update"
	if _, err := runOKRToolCall(t, h, "workspace_okr_cycle_save", okrLeadToolCall(mustMarshalJSON(t, cycle)), cycle); err != nil {
		t.Fatalf("lead cycle save under protection: %v", err)
	}
	if state, _, err := seed.protection(t.Context(), "dir-1", "tenure-1"); err != nil || state == nil {
		t.Fatalf("protection after MCP save = %+v err=%v", state, err)
	}
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
