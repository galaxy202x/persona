package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/dispatch-policy/policy"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func callEnvelopeRaw(raw string) (policy.Response, error) {
	out, err := decideTool{}.call(context.Background(), json.RawMessage(raw))
	if err != nil {
		return policy.Response{}, err
	}
	result, ok := out.(wire.MCPToolCallResult)
	if !ok {
		return policy.Response{}, fmt.Errorf("result type %T", out)
	}
	var resp policy.Response
	if err := json.Unmarshal([]byte(result.Text), &resp); err != nil {
		return policy.Response{}, fmt.Errorf("decode %q: %w", result.Text, err)
	}
	return resp, nil
}

func mustCallEnvelope(t *testing.T, raw string) policy.Response {
	t.Helper()
	resp, err := callEnvelopeRaw(raw)
	if err != nil {
		t.Fatalf("envelope call returned error: %v", err)
	}
	return resp
}

func nestedJSONArrays(depth int) string {
	return strings.Repeat("[", depth) + strings.Repeat("]", depth)
}

// TestProtocolByteSizeBoundaries pins the inclusive request and envelope size
// limits: a payload at the exact limit is processed, one byte over fails
// closed to a bad-request keep.
func TestProtocolByteSizeBoundaries(t *testing.T) {
	t.Run("args at exact limit routes", func(t *testing.T) {
		prefix := `{"schema_version":1,"action_key":"ak-args-limit","revision":"r-args","policy_version":"p-args","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"pad":"`
		suffix := `"}`
		padLen := maxRequestBytes - len(prefix) - len(suffix)
		if padLen <= 0 {
			t.Fatalf("args prefix too long: %d", len(prefix)+len(suffix))
		}
		args := prefix + strings.Repeat("a", padLen) + suffix
		if len(args) != maxRequestBytes {
			t.Fatalf("args length = %d, want %d", len(args), maxRequestBytes)
		}
		env := `{"contribution":"` + ToolName + `","args":` + args + `}`
		if len(env) > maxEnvelopeBytes {
			t.Fatalf("envelope length %d exceeds cap %d", len(env), maxEnvelopeBytes)
		}
		resp := mustCallEnvelope(t, env)
		if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh || resp.ActionKey != "ak-args-limit" {
			t.Fatalf("args at limit = %+v, want route neon_xhigh", resp)
		}

		over := prefix + strings.Repeat("a", padLen+1) + suffix
		if len(over) != maxRequestBytes+1 {
			t.Fatalf("over args length = %d, want %d", len(over), maxRequestBytes+1)
		}
		respOver := mustCallEnvelope(t, `{"contribution":"`+ToolName+`","args":`+over+`}`)
		if respOver.Action != policy.ActionKeep || respOver.Route != "" || respOver.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("args over limit = %+v, want bad_request keep", respOver)
		}
	})

	t.Run("outer envelope at exact limit routes", func(t *testing.T) {
		inner := `{"schema_version":1,"action_key":"ak-env-limit","revision":"r-env","policy_version":"p-env","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]}`
		prefix := `{"contribution":"` + ToolName + `","args":` + inner + `,"pad":"`
		suffix := `"}`
		padLen := maxEnvelopeBytes - len(prefix) - len(suffix)
		if padLen <= 0 {
			t.Fatalf("envelope prefix too long: %d", len(prefix)+len(suffix))
		}
		env := prefix + strings.Repeat("a", padLen) + suffix
		if len(env) != maxEnvelopeBytes {
			t.Fatalf("envelope length = %d, want %d", len(env), maxEnvelopeBytes)
		}
		resp := mustCallEnvelope(t, env)
		if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh || resp.ActionKey != "ak-env-limit" {
			t.Fatalf("envelope at limit = %+v, want route neon_xhigh", resp)
		}

		over := prefix + strings.Repeat("a", padLen+1) + suffix
		if len(over) != maxEnvelopeBytes+1 {
			t.Fatalf("over envelope length = %d, want %d", len(over), maxEnvelopeBytes+1)
		}
		respOver := mustCallEnvelope(t, over)
		if respOver.Action != policy.ActionKeep || respOver.Route != "" || respOver.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("envelope over limit = %+v, want bad_request keep", respOver)
		}
	})
}

// TestJSONNestingDepthBoundaries pins the inclusive nesting limit on unknown
// fields in both the decision arguments and the outer envelope.
func TestJSONNestingDepthBoundaries(t *testing.T) {
	fields := `"schema_version":1,"action_key":"ak-depth","revision":"r-depth","policy_version":"p-depth","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]`
	args64 := `{` + fields + `,"deep":` + nestedJSONArrays(maxJSONDepth) + `}`
	args65 := `{` + fields + `,"deep":` + nestedJSONArrays(maxJSONDepth+1) + `}`

	resp := mustCallEnvelope(t, `{"contribution":"`+ToolName+`","args":`+args64+`}`)
	if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh || resp.ActionKey != "ak-depth" {
		t.Fatalf("args depth %d = %+v, want route neon_xhigh", maxJSONDepth, resp)
	}
	respOver := mustCallEnvelope(t, `{"contribution":"`+ToolName+`","args":`+args65+`}`)
	if respOver.Action != policy.ActionKeep || respOver.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("args depth %d = %+v, want bad_request keep", maxJSONDepth+1, respOver)
	}

	outer64 := `{"contribution":"` + ToolName + `","args":{` + fields + `},"deep":` + nestedJSONArrays(maxJSONDepth) + `}`
	respOuter := mustCallEnvelope(t, outer64)
	if respOuter.Action != policy.ActionRoute || respOuter.Route != policy.RouteNeonXHigh || respOuter.ActionKey != "ak-depth" {
		t.Fatalf("outer depth %d = %+v, want route neon_xhigh", maxJSONDepth, respOuter)
	}
	outer65 := `{"contribution":"` + ToolName + `","args":{` + fields + `},"deep":` + nestedJSONArrays(maxJSONDepth+1) + `}`
	respOuterOver := mustCallEnvelope(t, outer65)
	if respOuterOver.Action != policy.ActionKeep || respOuterOver.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("outer depth %d = %+v, want bad_request keep", maxJSONDepth+1, respOuterOver)
	}
}

// TestEnvelopeShapeAndFieldTypeBoundaries covers malformed outer shapes,
// non-object args, envelope metadata typing, and the missing-args path.
func TestEnvelopeShapeAndFieldTypeBoundaries(t *testing.T) {
	malformedOuter := []string{
		`[]`,
		`"text"`,
		`1`,
		`true`,
		`null`,
		``,
		`   `,
		`{"contribution":"` + ToolName + `","args":{}} trailing`,
		`{"contribution":"` + ToolName + `","args":{`,
		`{"contribution":"` + ToolName + `","args":`,
	}
	for i, raw := range malformedOuter {
		t.Run(fmt.Sprintf("malformed_outer_%d", i), func(t *testing.T) {
			resp := mustCallEnvelope(t, raw)
			if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
				t.Fatalf("raw=%q: got %+v, want bad_request keep", raw, resp)
			}
		})
	}

	for _, argsValue := range []string{`[]`, `"text"`, `1`, `true`, `null`} {
		t.Run("non_object_args_"+argsValue, func(t *testing.T) {
			raw := `{"contribution":"` + ToolName + `","args":` + argsValue + `}`
			resp := mustCallEnvelope(t, raw)
			if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonBadRequestFallback {
				t.Fatalf("args=%s: got %+v, want bad_request keep", argsValue, resp)
			}
		})
	}

	validFields := `"schema_version":1,"action_key":"ak-env","revision":"r-env","policy_version":"p-env","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]`
	for _, tc := range []struct {
		name string
		meta string
		want policy.Response
	}{
		{
			name: "categories null",
			meta: `"categories":null,`,
			want: policy.Response{SchemaVersion: 1, ActionKey: "ak-env", Revision: "r-env", PolicyVersion: "p-env", Action: policy.ActionRoute, Route: policy.RouteNeonXHigh, Reason: policy.ReasonComplexArchitecture},
		},
		{
			name: "categories strings",
			meta: `"categories":["health"],`,
			want: policy.Response{SchemaVersion: 1, ActionKey: "ak-env", Revision: "r-env", PolicyVersion: "p-env", Action: policy.ActionRoute, Route: policy.RouteNeonXHigh, Reason: policy.ReasonComplexArchitecture},
		},
		{
			name: "review ticket string",
			meta: `"review_ticket":"ticket-1",`,
			want: policy.Response{SchemaVersion: 1, ActionKey: "ak-env", Revision: "r-env", PolicyVersion: "p-env", Action: policy.ActionRoute, Route: policy.RouteNeonXHigh, Reason: policy.ReasonComplexArchitecture},
		},
		{
			name: "categories wrong type",
			meta: `"categories":"health",`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "categories numeric item",
			meta: `"categories":[1],`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "categories null item",
			meta: `"categories":["health",null],`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "review ticket null",
			meta: `"review_ticket":null,`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "review ticket number",
			meta: `"review_ticket":7,`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "conversation id null",
			meta: `"conversation_id":null,`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
		{
			name: "origin device id null",
			meta: `"origin_device_id":null,`,
			want: policy.Response{SchemaVersion: 1, Action: policy.ActionKeep, Reason: policy.ReasonBadRequestFallback},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"contribution":"` + ToolName + `",` + tc.meta + `"args":{` + validFields + `}}`
			if got := mustCallEnvelope(t, raw); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("missing args keeps unsupported schema", func(t *testing.T) {
		resp := mustCallEnvelope(t, `{"contribution":"`+ToolName+`"}`)
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonUnsupportedSchema {
			t.Fatalf("missing args = %+v, want unsupported_schema keep", resp)
		}
	})
	t.Run("empty args object keeps unsupported schema", func(t *testing.T) {
		resp := mustCallEnvelope(t, `{"contribution":"`+ToolName+`","args":{}}`)
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonUnsupportedSchema {
			t.Fatalf("empty args = %+v, want unsupported_schema keep", resp)
		}
	})
	t.Run("missing or empty contribution is no_contribution", func(t *testing.T) {
		for _, raw := range []string{`{"args":{}}`, `{"contribution":"","args":{}}`} {
			_, err := callEnvelopeRaw(raw)
			var coded *ext.Error
			if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeNoContribution {
				t.Fatalf("raw=%s: want no_contribution coded error, got %v", raw, err)
			}
		}
	})
	t.Run("non-string contribution falls back to keep", func(t *testing.T) {
		resp := mustCallEnvelope(t, `{"contribution":123,"args":{}}`)
		if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
			t.Fatalf("numeric contribution = %+v, want bad_request keep", resp)
		}
	})
}

// TestEchoRecoveryBoundaries checks that ambiguous, null, non-string, nested,
// and unreachable correlation fields are never echoed while unambiguous
// top-level string fields still are.
func TestEchoRecoveryBoundaries(t *testing.T) {
	cases := []struct {
		name        string
		rawArgs     string
		wantAction  string
		wantReason  string
		wantKey     string
		wantRev     string
		wantPolicyV string
	}{
		{
			name:        "null action key cleared while others echo",
			rawArgs:     `{"action_key":null,"revision":"rev-null","policy_version":"pv-null","schema_version":"bad"}`,
			wantAction:  policy.ActionKeep,
			wantReason:  policy.ReasonBadRequestFallback,
			wantRev:     "rev-null",
			wantPolicyV: "pv-null",
		},
		{
			name:        "object action key cleared while others echo",
			rawArgs:     `{"action_key":{"spoof":"x"},"revision":"rev-obj","policy_version":"pv-obj","schema_version":"bad"}`,
			wantAction:  policy.ActionKeep,
			wantReason:  policy.ReasonBadRequestFallback,
			wantRev:     "rev-obj",
			wantPolicyV: "pv-obj",
		},
		{
			name:        "numeric revision cleared while others echo",
			rawArgs:     `{"action_key":"ak-num-rev","revision":7,"policy_version":"pv-num","schema_version":"bad"}`,
			wantAction:  policy.ActionKeep,
			wantReason:  policy.ReasonBadRequestFallback,
			wantKey:     "ak-num-rev",
			wantPolicyV: "pv-num",
		},
		{
			name:        "duplicate revision clears only revision",
			rawArgs:     `{"action_key":"ak-dup-rev","revision":"r1","revision":"r2","policy_version":"pv-dup","schema_version":"bad"}`,
			wantAction:  policy.ActionKeep,
			wantReason:  policy.ReasonBadRequestFallback,
			wantKey:     "ak-dup-rev",
			wantPolicyV: "pv-dup",
		},
		{
			name:       "nested echo keys ignored",
			rawArgs:    `{"action_key":"ak-top","meta":{"action_key":"spoof","revision":"spoof"},"revision":"rev-top","schema_version":"bad"}`,
			wantAction: policy.ActionKeep,
			wantReason: policy.ReasonBadRequestFallback,
			wantKey:    "ak-top",
			wantRev:    "rev-top",
		},
		{
			name:       "escaped duplicate action key cleared",
			rawArgs:    `{"action_key":"ak-esc","action_\u006bey":"ak-other","revision":"r-esc","schema_version":"bad"}`,
			wantAction: policy.ActionKeep,
			wantReason: policy.ReasonBadRequestFallback,
			wantRev:    "r-esc",
		},
		{
			name:       "null policy version cleared while others echo",
			rawArgs:    `{"action_key":"ak-pv-null","revision":"rev-pv-null","policy_version":null,"schema_version":"bad"}`,
			wantAction: policy.ActionKeep,
			wantReason: policy.ReasonBadRequestFallback,
			wantKey:    "ak-pv-null",
			wantRev:    "rev-pv-null",
		},
		{
			name:       "over-deep unknown field before echo clears all echo",
			rawArgs:    `{"action_key":"ak-deep","deep":` + nestedJSONArrays(maxJSONDepth+1) + `,"revision":"rev-deep","schema_version":"bad"}`,
			wantAction: policy.ActionKeep,
			wantReason: policy.ReasonBadRequestFallback,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := callRawArgs(t, tc.rawArgs)
			if resp.Action != tc.wantAction || resp.Reason != tc.wantReason || resp.Route != "" {
				t.Fatalf("got %+v, want action=%s reason=%s", resp, tc.wantAction, tc.wantReason)
			}
			if resp.ActionKey != tc.wantKey || resp.Revision != tc.wantRev || resp.PolicyVersion != tc.wantPolicyV {
				t.Fatalf("echo = key:%q rev:%q pv:%q, want key:%q rev:%q pv:%q",
					resp.ActionKey, resp.Revision, resp.PolicyVersion, tc.wantKey, tc.wantRev, tc.wantPolicyV)
			}
		})
	}

	t.Run("trailing data in raw args clears all echo", func(t *testing.T) {
		echo := extractEcho(wire.MCPToolArguments(`{"action_key":"ak-trail","revision":"rev-trail","policy_version":"pv-trail"} extra`))
		if echo.ActionKey != "" || echo.Revision != "" || echo.PolicyVersion != "" {
			t.Fatalf("trailing data echo = %+v, want all empty", echo)
		}
	})
}

// TestCallCancelledContextKeepsEcho verifies the tool layer maps a cancelled
// context to a keep fallback while preserving correlation fields.
func TestCallCancelledContextKeepsEcho(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw := `{"contribution":"` + ToolName + `","args":{"schema_version":1,"action_key":"ak-cancel","revision":"rev-cancel","policy_version":"pv-cancel","phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]}}`
	out, err := decideTool{}.call(ctx, json.RawMessage(raw))
	if err != nil {
		t.Fatalf("cancelled context returned error: %v", err)
	}
	resp := decodeText(t, out)
	if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonCancelledFallback {
		t.Fatalf("cancelled context = %+v, want cancelled fallback keep", resp)
	}
	if resp.ActionKey != "ak-cancel" || resp.Revision != "rev-cancel" || resp.PolicyVersion != "pv-cancel" {
		t.Fatalf("cancelled context lost echo: %+v", resp)
	}
}

// TestConcurrentEnvelopeDecisionDeterminism runs valid, malformed, ambiguous,
// and boundary envelopes from many goroutines and checks each result matches
// the sequential baseline under the race detector.
func TestConcurrentEnvelopeDecisionDeterminism(t *testing.T) {
	validFields := `"schema_version":1,"action_key":"ak-conc","revision":"r-conc","policy_version":"p-conc"`
	rawInputs := []string{
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"]}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"review","signal":"none","allowed_routes":["neon_medium","astra"]}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"execution","task_type":"development","signal":"quality","current_route":"seed","allowed_routes":["seed","astra"],"quality_failures":1,"trigger_id":"e","failure_id":"f"}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"execution","task_type":"development","signal":"quality","current_route":"seed","allowed_routes":["seed","astra"],"quality_failures":2,"trigger_id":"e","failure_id":"f"}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"execution","task_type":"review","signal":"quality","current_route":"neon_medium","allowed_routes":["neon_medium","sol_max"],"quality_failures":2,"trigger_id":"e","failure_id":"f"}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"execution","task_type":"diagnose","signal":"stalled","current_route":"seed","allowed_routes":["seed","neon_high"],"stall_confirmed":true,"trigger_id":"e","failure_id":"f"}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","locked":true,"allowed_routes":["neon_xhigh"]}}`,
		`{"contribution":"` + ToolName + `","args":{}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","locked":true,"locked":false,"allowed_routes":["neon_xhigh"]}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","LOCKED":false,"allowed_routes":["neon_xhigh"]}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"deep":` + nestedJSONArrays(maxJSONDepth) + `}}`,
		`{"contribution":"` + ToolName + `","args":{` + validFields + `,"phase":"initial","task_type":"architecture","signal":"none","allowed_routes":["neon_xhigh"],"deep":` + nestedJSONArrays(maxJSONDepth+1) + `}}`,
		`{"contribution":"` + ToolName + `","args":[]}`,
		`{"contribution":"` + ToolName + `","args":{"action_key":null,"revision":"rev-null","policy_version":"pv-null","schema_version":"bad"}}`,
		`{"contribution":"` + ToolName + `"}`,
		`{bad`,
	}

	expected := make([]policy.Response, len(rawInputs))
	coverage := map[string]int{}
	for i, raw := range rawInputs {
		resp := mustCallEnvelope(t, raw)
		expected[i] = resp
		coverage[resp.Action]++
		if resp.ActionKey != "" || resp.Revision != "" || resp.PolicyVersion != "" {
			coverage["echoed"]++
		}
	}
	for _, key := range []string{policy.ActionKeep, policy.ActionRoute, policy.ActionRetry, policy.ActionHandoff, "echoed"} {
		if coverage[key] == 0 {
			t.Fatalf("anti-vacuity failure: concurrent corpus never produced %q", key)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				idx := (id + i) % len(rawInputs)
				got, err := callEnvelopeRaw(rawInputs[idx])
				if err != nil {
					t.Errorf("goroutine %d input %d: unexpected error: %v", id, idx, err)
					return
				}
				if got != expected[idx] {
					t.Errorf("goroutine %d input %d: got %+v want %+v", id, idx, got, expected[idx])
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
