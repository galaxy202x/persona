package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/dispatch-policy/policy"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestToolNameContract pins the batch-6 name and its hub prefix/family.
func TestToolNameContract(t *testing.T) {
	if ToolName != "dispatchpolicy_decide" {
		t.Fatalf("tool name = %q", ToolName)
	}
	if !strings.HasPrefix(ToolName, "dispatchpolicy_") {
		t.Fatalf("tool name lacks id-derived prefix: %s", ToolName)
	}
	if strings.HasPrefix(ToolName, "dispatch_") {
		t.Fatalf("tool name must not use the reserved dispatch_ family: %s", ToolName)
	}
}

func callDecide(t *testing.T, args any) wire.MCPToolCallResult {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	params := wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(rawArgs),
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatalf("call returned error: %v", err)
	}
	result, ok := out.(wire.MCPToolCallResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	return result
}

func TestCallReturnsSingleJSONText(t *testing.T) {
	args := map[string]any{
		"schema_version": 1,
		"action_key":     "k",
		"revision":       "r",
		"policy_version": "p",
		"phase":          "initial",
		"task_type":      "architecture",
		"signal":         "none",
		"locked":         false,
		"allowed_routes": []string{"neon_xhigh", "astra"},
	}
	result := callDecide(t, args)
	text := strings.TrimSpace(result.Text)
	if strings.ContainsAny(text, "\n") {
		t.Fatalf("decision text must be one JSON object without markdown/newlines: %q", text)
	}
	var resp policy.Response
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("text is not JSON: %v (%q)", err, text)
	}
	if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh {
		t.Fatalf("unexpected response %+v", resp)
	}
	if resp.ActionKey != "k" || resp.Revision != "r" || resp.PolicyVersion != "p" {
		t.Fatalf("correlation not echoed: %+v", resp)
	}
}

// TestMCPReviewRouteNeonMedium pins the corrected review route through the
// real MCP tool entry: neon_medium is a known alias and is proposed first.
func TestMCPReviewRouteNeonMedium(t *testing.T) {
	args := map[string]any{
		"schema_version": 1,
		"action_key":     "k-review",
		"revision":       "r-review",
		"policy_version": "p",
		"phase":          "initial",
		"task_type":      "review",
		"signal":         "none",
		"locked":         false,
		"allowed_routes": []string{"neon_medium", "sol_max"},
	}
	result := callDecide(t, args)
	resp := decodeText(t, result)
	if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonMedium {
		t.Fatalf("review MCP decision = %+v, want route neon_medium", resp)
	}
	if resp.Reason != policy.ReasonCodeReview {
		t.Fatalf("reason = %q, want %q", resp.Reason, policy.ReasonCodeReview)
	}
}

func TestCallMalformedArgsFallsBackToKeep(t *testing.T) {
	// A corrupt outer envelope must still become a keep proposal.
	out, err := decideTool{}.call(context.Background(), json.RawMessage(`{not json`))
	if err != nil {
		t.Fatalf("malformed envelope must be a keep proposal, not an error: %v", err)
	}
	resp := decodeText(t, out)
	if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request keep, got %+v", resp)
	}

	// A valid envelope whose args body cannot decode also keeps.
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(`{"schema_version":"not-an-int"}`),
	})
	out, err = decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatalf("malformed args must be a keep proposal, not an error: %v", err)
	}
	resp = decodeText(t, out)
	if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request keep, got %+v", resp)
	}
}

func TestCallWrongContributionIsNoContribution(t *testing.T) {
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "dispatch_decide_old"})
	_, err := decideTool{}.call(context.Background(), rawParams)
	var coded *ext.Error
	if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("want no_contribution coded error, got %v", err)
	}
}

func TestCallPreservesEchoOnPartialBadJSON(t *testing.T) {
	// Args that contain correlation fields but fail to fully decode because of
	// a wrong-typed field: echo what can be recovered and keep.
	args := `{"action_key":"ak-9","revision":"rev-9","policy_version":"pv-9","schema_version":"nope"}`
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(args),
	})
	out, err := decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatal(err)
	}
	resp := decodeText(t, out)
	if resp.ActionKey != "ak-9" || resp.Revision != "rev-9" || resp.PolicyVersion != "pv-9" {
		t.Fatalf("correlation should be echoed from partial args: %+v", resp)
	}
	if resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request fallback, got %+v", resp)
	}
}

// TestMCPConfirmedStallAlwaysKeeps is the direct MCP assertion for batch 8:
// even with complete trigger/failure identity, a whitelisted next tier and
// stall_confirmed=true, the tool must return a keep JSON text with no route.
func TestMCPConfirmedStallAlwaysKeeps(t *testing.T) {
	args := map[string]any{
		"schema_version":  1,
		"action_key":      "k-stall",
		"revision":        "r-stall",
		"policy_version":  "p",
		"phase":           "execution",
		"task_type":       "diagnose",
		"signal":          "stalled",
		"allowed_routes":  []string{"seed", "neon_high"},
		"current_route":   "seed",
		"locked":          false,
		"stall_confirmed": true,
		"trigger_id":      "event-9",
		"failure_id":      "defect-9",
	}
	result := callDecide(t, args)
	resp := decodeText(t, result)
	if resp.Action != policy.ActionKeep || resp.Route != "" {
		t.Fatalf("confirmed actionable stall must be keep with empty route, got %+v", resp)
	}
	if resp.Reason != policy.ReasonStalledObservationOnly {
		t.Fatalf("reason = %s, want %s", resp.Reason, policy.ReasonStalledObservationOnly)
	}
}

// TestMCPQualityRulesUnchangedByStallLockdown is the quality invariant through
// the actual MCP entry: 1 retry, 2 handoff to the next route, missing count
// keeps; stall lockdown must not alter these.
func TestMCPQualityRulesUnchangedByStallLockdown(t *testing.T) {
	allowed := []string{"seed", "astra"}

	one := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k1", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed", "quality_failures": 1,
		"trigger_id": "e1", "failure_id": "f1",
	})
	if r := decodeText(t, one); r.Action != policy.ActionRetry || r.Route != "" {
		t.Fatalf("quality 1 = %+v", r)
	}

	two := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k2", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed", "quality_failures": 2,
		"trigger_id": "e2", "failure_id": "f2",
	})
	if r := decodeText(t, two); r.Action != policy.ActionHandoff || r.Route != policy.RouteAstra {
		t.Fatalf("quality 2 = %+v", r)
	}

	missing := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k3", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed",
		"trigger_id":    "e3", "failure_id": "f3",
	})
	if r := decodeText(t, missing); r.Action != policy.ActionKeep || r.Reason != policy.ReasonQualityCountMissing {
		t.Fatalf("quality missing = %+v", r)
	}
}

// TestMCPQualityEmptyWhitelistFailsClosed is the direct MCP assertion for
// review P1: a second quality failure with an omitted allowed_routes must not
// emit a handoff to astra. The contract's first-failure retry changes no
// route and must still succeed with an empty/omitted whitelist.
func TestMCPQualityEmptyWhitelistFailsClosed(t *testing.T) {
	for _, allowed := range []any{nil, []string{}} {
		args := map[string]any{
			"schema_version": 1, "action_key": "k-empty-wl-two", "phase": "execution",
			"task_type": "development", "signal": "quality",
			"current_route": "seed", "quality_failures": 2,
			"trigger_id": "e1", "failure_id": "f1",
		}
		if allowed != nil {
			args["allowed_routes"] = allowed
		}
		resp := decodeText(t, callDecide(t, args))
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonNoAllowedRoutes {
			t.Fatalf("empty/omitted whitelist must fail closed at handoff, got %+v", resp)
		}

		one := map[string]any{
			"schema_version": 1, "action_key": "k-empty-wl-one", "phase": "execution",
			"task_type": "development", "signal": "quality",
			"current_route": "seed", "quality_failures": 1,
			"trigger_id": "e1", "failure_id": "f1",
		}
		if allowed != nil {
			one["allowed_routes"] = allowed
		}
		if r := decodeText(t, callDecide(t, one)); r.Action != policy.ActionRetry || r.Route != "" || r.Reason != policy.ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", r)
		}
	}
}

// TestMCPInvalidTaskTypeBlocksQualityActions is the direct MCP assertion for
// review P2: an unrecognized task_type must not become a retry on failure 1
// or a handoff on failure 2.
func TestMCPInvalidTaskTypeBlocksQualityActions(t *testing.T) {
	one := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k-bad-type-1", "phase": "execution",
		"task_type": "super-architecture-x", "signal": "quality",
		"allowed_routes": []string{"seed", "sol_max"}, "current_route": "seed",
		"quality_failures": 1, "trigger_id": "e1", "failure_id": "f1",
	})
	if r := decodeText(t, one); r.Action != policy.ActionKeep || r.Reason != policy.ReasonInvalidTaskType {
		t.Fatalf("invalid type failure 1 = %+v", r)
	}

	two := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k-bad-type-2", "phase": "execution",
		"task_type": "super-architecture-x", "signal": "quality",
		"allowed_routes": []string{"seed", "sol_max"}, "current_route": "seed",
		"quality_failures": 2, "trigger_id": "e2", "failure_id": "f2",
	})
	if r := decodeText(t, two); r.Action != policy.ActionKeep || r.Reason != policy.ReasonInvalidTaskType {
		t.Fatalf("invalid type failure 2 = %+v", r)
	}
}

// TestExttestMCPConformance runs the SDK's own protocol conformance against the
// packaged manifest: every declared read tool must answer mcp_tools.call.
func TestExttestMCPConformance(t *testing.T) {
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
}

func callRawArgs(t *testing.T, rawArgs string) policy.Response {
	t.Helper()
	rawParams, err := json.Marshal(wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatalf("call returned unexpected error: %v", err)
	}
	return decodeText(t, out)
}

func TestCallRejectsAmbiguousAndCaseFoldedJSON(t *testing.T) {
	badCases := []struct {
		name     string
		rawArgs  string
		wantEcho string
	}{
		{
			name:     "duplicate locked key cannot clear lock",
			rawArgs:  `{"schema_version":1,"action_key":"ak-dup-lock","revision":"r1","policy_version":"v1","phase":"initial","task_type":"architecture","signal":"none","locked":true,"locked":false,"allowed_routes":["neon_xhigh"]}`,
			wantEcho: "ak-dup-lock",
		},
		{
			name:     "unicode-escaped duplicate locked key cannot clear lock",
			rawArgs:  `{"schema_version":1,"action_key":"ak-esc-lock","phase":"initial","task_type":"architecture","signal":"none","locked":true,"\u006cocked":false,"allowed_routes":["neon_xhigh"]}`,
			wantEcho: "ak-esc-lock",
		},
		{
			name:     "case-folded LOCKED cannot clear lock",
			rawArgs:  `{"schema_version":1,"action_key":"ak-case-lock","revision":"r1","policy_version":"v1","phase":"initial","task_type":"architecture","signal":"none","locked":true,"LOCKED":false,"allowed_routes":["neon_xhigh"]}`,
			wantEcho: "ak-case-lock",
		},
		{
			name:     "case-folded SIGNAL cannot bypass stall lockdown",
			rawArgs:  `{"schema_version":1,"action_key":"ak-case-sig","phase":"execution","task_type":"development","signal":"stalled","SIGNAL":"quality","quality_failures":2,"current_route":"seed","allowed_routes":["seed","astra"],"trigger_id":"e1","failure_id":"f1"}`,
			wantEcho: "ak-case-sig",
		},
		{
			name:     "unicode-folded long-s signal cannot bypass stall lockdown",
			rawArgs:  "{\"schema_version\":1,\"action_key\":\"ak-uni-sig\",\"phase\":\"execution\",\"task_type\":\"development\",\"signal\":\"stalled\",\"\u017fignal\":\"quality\",\"quality_failures\":2,\"current_route\":\"seed\",\"allowed_routes\":[\"seed\",\"astra\"],\"trigger_id\":\"e1\",\"failure_id\":\"f1\"}",
			wantEcho: "ak-uni-sig",
		},
		{
			name:     "case-folded ALLOWED_ROUTES cannot expand whitelist",
			rawArgs:  `{"schema_version":1,"action_key":"ak-case-wl","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["seed"],"ALLOWED_ROUTES":["neon_xhigh"]}`,
			wantEcho: "ak-case-wl",
		},
		{
			name:     "non-canonical schema field casing fails closed",
			rawArgs:  `{"Schema_Version":1,"Phase":"initial","Task_Type":"architecture","Signal":"none","Allowed_Routes":["neon_xhigh"]}`,
			wantEcho: "",
		},
		{
			name:     "nested duplicate key inside unknown field fails closed",
			rawArgs:  `{"schema_version":1,"action_key":"ak-nested","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"future_meta":{"k":1,"k":2}}`,
			wantEcho: "ak-nested",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callRawArgs(t, tc.rawArgs)
			if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
				t.Fatalf("got %+v, want keep/%s", resp, policy.ReasonBadRequestFallback)
			}
			if resp.ActionKey != tc.wantEcho {
				t.Fatalf("action_key echo = %q, want %q", resp.ActionKey, tc.wantEcho)
			}
		})
	}

	t.Run("outer envelope duplicate and case-folded args fail closed", func(t *testing.T) {
		envelopes := []string{
			`{"contribution":"dispatchpolicy_decide","args":{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","locked":true,"allowed_routes":["neon_xhigh"]},"args":{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","locked":false,"allowed_routes":["neon_xhigh"]}}`,
			`{"contribution":"dispatchpolicy_decide","args":{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","locked":true,"allowed_routes":["neon_xhigh"]},"ARGS":{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","locked":false,"allowed_routes":["neon_xhigh"]}}`,
			`{"contribution":"other_tool","contribution":"dispatchpolicy_decide","args":{}}`,
			`{"contribution":"dispatchpolicy_decide","CONTRIBUTION":"other_tool","args":{}}`,
		}
		for _, env := range envelopes {
			out, err := decideTool{}.call(context.Background(), json.RawMessage(env))
			if err != nil {
				t.Fatalf("envelope %s returned err: %v", env, err)
			}
			resp := decodeText(t, out)
			if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
				t.Fatalf("envelope %s: got %+v, want keep/%s", env, resp, policy.ReasonBadRequestFallback)
			}
		}
	})

	t.Run("forward-compatible unknown future fields still route", func(t *testing.T) {
		resp := callRawArgs(t, `{"schema_version":1,"action_key":"ak-fwd","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"future_batch_10":{"locked":true,"nested":[1,"ok"]}}`)
		if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh || resp.ActionKey != "ak-fwd" {
			t.Fatalf("unknown future field broke routing: %+v", resp)
		}
	})

	t.Run("go nil slice allowed_routes null stays compatible", func(t *testing.T) {
		retryResp := callRawArgs(t, `{"schema_version":1,"action_key":"ak-nil-wl-1","phase":"execution","task_type":"development","signal":"quality","allowed_routes":null,"current_route":"seed","quality_failures":1,"trigger_id":"e1","failure_id":"f1"}`)
		if retryResp.Action != policy.ActionRetry || retryResp.Reason != policy.ReasonQualityRetryFirst {
			t.Fatalf("allowed_routes=null quality=1 = %+v, want retry", retryResp)
		}
		handoffResp := callRawArgs(t, `{"schema_version":1,"action_key":"ak-nil-wl-2","phase":"execution","task_type":"development","signal":"quality","allowed_routes":null,"current_route":"seed","quality_failures":2,"trigger_id":"e2","failure_id":"f2"}`)
		if handoffResp.Action != policy.ActionKeep || handoffResp.Reason != policy.ReasonNoAllowedRoutes {
			t.Fatalf("allowed_routes=null quality=2 = %+v, want no_allowed_routes_keep", handoffResp)
		}
		missingCountResp := callRawArgs(t, `{"schema_version":1,"action_key":"ak-null-qf","phase":"execution","task_type":"development","signal":"quality","allowed_routes":["seed","astra"],"current_route":"seed","quality_failures":null,"trigger_id":"e3","failure_id":"f3"}`)
		if missingCountResp.Action != policy.ActionKeep || missingCountResp.Reason != policy.ReasonQualityCountMissing {
			t.Fatalf("quality_failures=null = %+v, want quality_count_missing_keep", missingCountResp)
		}
	})
}

func TestCallRejectsExplicitNullScalarAndNonObjectArgs(t *testing.T) {
	cases := []struct {
		name    string
		rawArgs string
	}{
		{"locked null", `{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","locked":null,"allowed_routes":["neon_xhigh"]}`},
		{"signal null", `{"schema_version":1,"phase":"initial","task_type":"architecture","signal":null,"locked":false,"allowed_routes":["neon_xhigh"]}`},
		{"current_route null on handoff", `{"schema_version":1,"phase":"execution","task_type":"development","signal":"quality","current_route":null,"quality_failures":2,"allowed_routes":["seed","astra"],"trigger_id":"e1","failure_id":"f1"}`},
		{"allowed_routes contains null", `{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh",null]}`},
		{"explicit args null", `null`},
		{"deeply nested unknown field", `{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"deep":` + strings.Repeat("[", 70) + strings.Repeat("]", 70) + `}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callRawArgs(t, tc.rawArgs)
			if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
				t.Fatalf("%s: got %+v, want keep/%s", tc.name, resp, policy.ReasonBadRequestFallback)
			}
		})
	}

	t.Run("outer raw null fails closed as bad_request_keep", func(t *testing.T) {
		out, err := decideTool{}.call(context.Background(), json.RawMessage(`null`))
		if err != nil {
			t.Fatalf("outer raw null returned err: %v", err)
		}
		resp := decodeText(t, out)
		if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("outer raw null: got %+v, want bad_request_keep", resp)
		}
	})
}

func TestCallEchoDoesNotTrustAmbiguousCorrelationKeys(t *testing.T) {
	t.Run("duplicate action_key is cleared while unambiguous fields echo", func(t *testing.T) {
		resp := callRawArgs(t, `{"action_key":"ak-1","action_key":"ak-2","revision":"rev-1","policy_version":"pv-1","schema_version":"bad"}`)
		if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("got %+v", resp)
		}
		if resp.ActionKey != "" || resp.Revision != "rev-1" || resp.PolicyVersion != "pv-1" {
			t.Fatalf("unexpected echo: %+v", resp)
		}
	})

	t.Run("case-folded and unicode-folded correlation keys are not echoed", func(t *testing.T) {
		resp := callRawArgs(t, "{\"action_key\":\"ak-1\",\"ACTION_KEY\":\"ak-2\",\"REVISION\":\"rev-spoof\",\"policy_version\":\"pv-1\",\"action_\u212aey\":\"ak-3\",\"schema_version\":\"bad\"}")
		if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("got %+v", resp)
		}
		if resp.ActionKey != "" || resp.Revision != "" || resp.PolicyVersion != "pv-1" {
			t.Fatalf("unexpected echo: %+v", resp)
		}

		// Folded key appearing BEFORE exact canonical key must still taint it.
		respBefore := callRawArgs(t, `{"ACTION_KEY":"ak-spoof","action_key":"ak-real","revision":"rev-1","schema_version":"bad"}`)
		if respBefore.Action != policy.ActionKeep || respBefore.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("got %+v", respBefore)
		}
		if respBefore.ActionKey != "" || respBefore.Revision != "rev-1" {
			t.Fatalf("folded key before canonical key leaked echo: %+v", respBefore)
		}
	})
}

func TestCallRejectsOversizedOuterEnvelopeAndArgs(t *testing.T) {
	t.Run("oversized outer envelope with small valid args fails closed", func(t *testing.T) {
		pad := strings.Repeat("a", maxEnvelopeBytes+1)
		env := `{"contribution":"dispatchpolicy_decide","padding":"` + pad + `","args":{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]}}`
		out, err := decideTool{}.call(context.Background(), json.RawMessage(env))
		if err != nil {
			t.Fatalf("oversized outer envelope returned err: %v", err)
		}
		resp := decodeText(t, out)
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("oversized outer envelope: got %+v, want bad_request_keep", resp)
		}
	})

	t.Run("oversized args inside envelope bound fails closed", func(t *testing.T) {
		pad := strings.Repeat("a", maxRequestBytes)
		rawArgs := `{"schema_version":1,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"pad":"` + pad + `"}`
		resp := callRawArgs(t, rawArgs)
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("oversized args: got %+v, want bad_request_keep", resp)
		}
	})
}

func TestCallConcurrentDeterminism(t *testing.T) {
	inputs := []struct {
		rawArgs string
		want    policy.Response
	}{
		{
			rawArgs: `{"schema_version":1,"action_key":"c1","revision":"r1","policy_version":"v1","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh","astra"]}`,
			want:    policy.Response{SchemaVersion: 1, ActionKey: "c1", Revision: "r1", PolicyVersion: "v1", Action: policy.ActionRoute, Route: policy.RouteNeonXHigh, Reason: policy.ReasonComplexArchitecture},
		},
		{
			rawArgs: `{"schema_version":1,"action_key":"c2","revision":"r2","policy_version":"v1","phase":"execution","task_type":"development","signal":"quality","current_route":"seed","allowed_routes":["seed","astra"],"quality_failures":2,"trigger_id":"e1","failure_id":"f1"}`,
			want:    policy.Response{SchemaVersion: 1, ActionKey: "c2", Revision: "r2", PolicyVersion: "v1", Action: policy.ActionHandoff, Route: policy.RouteAstra, Reason: policy.ReasonQualityEscalateSecond},
		},
		{
			rawArgs: `{"schema_version":1,"action_key":"c3","revision":"r3","policy_version":"v1","phase":"initial","task_type":"architecture","signal":"external","allowed_routes":["neon_xhigh"]}`,
			want:    policy.Response{SchemaVersion: 1, ActionKey: "c3", Revision: "r3", PolicyVersion: "v1", Action: policy.ActionKeep, Route: "", Reason: policy.ReasonExecutionSignalOutOfPhase},
		},
		{
			rawArgs: `{"schema_version":1,"action_key":"c4","revision":"r4","policy_version":"v1","phase":"initial","task_type":"architecture","signal":"none","locked":true,"LOCKED":false,"allowed_routes":["neon_xhigh"]}`,
			want:    policy.Response{SchemaVersion: 1, ActionKey: "c4", Revision: "r4", PolicyVersion: "v1", Action: policy.ActionKeep, Route: "", Reason: policy.ReasonBadRequestFallback},
		},
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				tc := inputs[(id+i)%len(inputs)]
				got := callRawArgs(t, tc.rawArgs)
				if got != tc.want {
					t.Errorf("goroutine %d iter %d: got %+v, want %+v", id, i, got, tc.want)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestKnownFieldsMatchWireAndPolicyStructs(t *testing.T) {
	check := func(name string, typ reflect.Type, got map[string]struct{}) {
		t.Helper()
		want := make(map[string]struct{}, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if tag == "" || tag == "-" {
				continue
			}
			want[tag] = struct{}{}
			if _, ok := got[tag]; !ok {
				t.Errorf("%s missing json field %q in strict decoder table", name, tag)
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("%s has extra field %q not present on struct", name, k)
			}
		}
	}
	check("policy.Request", reflect.TypeOf(policy.Request{}), knownRequestFields)
	check("wire.MCPToolCallParams", reflect.TypeOf(wire.MCPToolCallParams{}), knownCallParamFields)
}

func decodeText(t *testing.T, out any) policy.Response {
	t.Helper()
	result, ok := out.(wire.MCPToolCallResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	var resp policy.Response
	if err := json.Unmarshal([]byte(result.Text), &resp); err != nil {
		t.Fatalf("decode %q: %v", result.Text, err)
	}
	return resp
}

func asExtError(err error, target **ext.Error) bool {
	for err != nil {
		if e, ok := err.(*ext.Error); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
