package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func securityTestRunTaskArgs(t *testing.T, raw string) (runTaskArgs, error) {
	t.Helper()
	var in runTaskArgs
	if err := decode(json.RawMessage(raw), &in); err != nil {
		return runTaskArgs{}, err
	}
	err := in.normalize()
	return in, err
}

func TestRunTaskArgumentsNormalizeBoundsAndControlCharacters(t *testing.T) {
	const validUUID = "123e4567-e89b-42d3-a456-426614174000"
	const validConv = "pp-123e4567-e89b-42d3-a456-426614174000"
	const validProof = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	if _, err := securityTestRunTaskArgs(t, `{"goal":"  open settings  "}`); err != nil {
		t.Fatalf("minimal goal rejected: %v", err)
	}
	in, err := securityTestRunTaskArgs(t, `{"goal":"  open settings  "}`)
	if err != nil {
		t.Fatalf("minimal goal rejected: %v", err)
	}
	if in.Goal != "open settings" {
		t.Fatalf("goal not trimmed: %q", in.Goal)
	}

	// Rune boundary: 4000 CJK runes fit, 4001 do not.
	goal4000 := strings.Repeat("中", maxGoalChars)
	if _, err := securityTestRunTaskArgs(t, `{"goal":"`+goal4000+`"}`); err != nil {
		t.Fatalf("4000-rune goal rejected: %v", err)
	}
	goal4001 := strings.Repeat("中", maxGoalChars+1)
	if _, err := securityTestRunTaskArgs(t, `{"goal":"`+goal4001+`"}`); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("4001-rune goal error = %v, want errInvalidArgument", err)
	}

	for _, badGoal := range []string{"", "   ", "line\x00null", "esc\x1b[31m", "del\x7f", "ne\u0085l"} {
		raw, _ := json.Marshal(map[string]any{"goal": badGoal})
		if _, err := securityTestRunTaskArgs(t, string(raw)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("goal %q error = %v, want errInvalidArgument", badGoal, err)
		}
	}
	// Newline, carriage return and tab are allowed inside goals.
	for _, okGoal := range []string{"line1\nline2", "a\tb", "a\rb"} {
		raw, _ := json.Marshal(map[string]any{"goal": okGoal})
		if _, err := securityTestRunTaskArgs(t, string(raw)); err != nil {
			t.Fatalf("goal %q unexpectedly rejected: %v", okGoal, err)
		}
	}

	if _, err := securityTestRunTaskArgs(t, `{"goal":"x","conversation_id":"`+validConv+`"}`); err != nil {
		t.Fatalf("valid conversation_id rejected: %v", err)
	}
	if _, err := securityTestRunTaskArgs(t, `{"goal":"x","conversation":"mcp-`+strings.TrimPrefix(validConv, "pp-")+`"}`); err != nil {
		t.Fatalf("valid conversation alias rejected: %v", err)
	}
	for _, badConv := range []string{
		"conv-" + strings.TrimPrefix(validConv, "pp-"),
		"PP-" + strings.TrimPrefix(validConv, "pp-"),
		"pp-" + strings.ToUpper(strings.TrimPrefix(validConv, "pp-")),
		"pp-not-a-uuid",
	} {
		raw, _ := json.Marshal(map[string]any{"goal": "x", "conversation_id": badConv})
		if _, err := securityTestRunTaskArgs(t, string(raw)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("conversation_id %q error = %v, want errInvalidArgument", badConv, err)
		}
	}
	if _, err := securityTestRunTaskArgs(t, `{"goal":"x","conversation_id":"pp-`+strings.TrimPrefix(validConv, "pp-")+`","conversation":"mcp-`+strings.TrimPrefix(validConv, "pp-")+`"}`); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("conflicting conversation aliases error = %v, want errInvalidArgument", err)
	}

	if _, err := securityTestRunTaskArgs(t, `{"goal":"x","request_id":"`+validUUID+`"}`); err != nil {
		t.Fatalf("valid request_id rejected: %v", err)
	}
	for _, badReq := range []string{strings.ToUpper(validUUID), validUUID[:35], validUUID + "0", "not-a-uuid"} {
		raw, _ := json.Marshal(map[string]any{"goal": "x", "request_id": badReq})
		if _, err := securityTestRunTaskArgs(t, string(raw)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("request_id %q error = %v, want errInvalidArgument", badReq, err)
		}
	}

	for _, tc := range []struct {
		steps int
		ok    bool
	}{{minTaskMaxSteps - 1, false}, {minTaskMaxSteps, true}, {maxTaskMaxSteps, true}, {maxTaskMaxSteps + 1, false}, {-5, false}} {
		raw, _ := json.Marshal(map[string]any{"goal": "x", "max_steps": tc.steps})
		_, err := securityTestRunTaskArgs(t, string(raw))
		if tc.ok && err != nil {
			t.Fatalf("max_steps=%d unexpectedly rejected: %v", tc.steps, err)
		}
		if !tc.ok && !errors.Is(err, errInvalidArgument) {
			t.Fatalf("max_steps=%d error = %v, want errInvalidArgument", tc.steps, err)
		}
	}

	// Device selector boundary is counted in runes, not bytes.
	sel64 := strings.Repeat("中", maxDeviceSel)
	raw64, _ := json.Marshal(map[string]any{"goal": "x", "device": " " + sel64 + " "})
	if _, err := securityTestRunTaskArgs(t, string(raw64)); err != nil {
		t.Fatalf("64-rune device selector rejected: %v", err)
	}
	sel65 := strings.Repeat("中", maxDeviceSel+1)
	raw65, _ := json.Marshal(map[string]any{"goal": "x", "device": sel65})
	if _, err := securityTestRunTaskArgs(t, string(raw65)); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("65-rune device selector error = %v, want errInvalidArgument", err)
	}
	for _, badSel := range []string{"phone\x00", "phone\x1b", "pho\u0085ne"} {
		rawSel, _ := json.Marshal(map[string]any{"goal": "x", "device": badSel})
		if _, err := securityTestRunTaskArgs(t, string(rawSel)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("control-char device selector error = %v, want errInvalidArgument", err)
		}
	}

	// Clipboard proof and nonce normalization.
	upperProof := strings.ToUpper(validProof)
	rawProof, _ := json.Marshal(map[string]any{"goal": "x", "clipboard_sha256": " " + upperProof + " "})
	in, err = securityTestRunTaskArgs(t, string(rawProof))
	if err != nil {
		t.Fatalf("uppercase clipboard proof rejected: %v", err)
	}
	if in.ClipboardSHA256 != validProof {
		t.Fatalf("clipboard proof not normalized to lowercase: %q", in.ClipboardSHA256)
	}
	for _, badProof := range []string{validProof[:63], validProof + "0", strings.Repeat("g", 64)} {
		rawBad, _ := json.Marshal(map[string]any{"goal": "x", "clipboard_sha256": badProof})
		if _, err := securityTestRunTaskArgs(t, string(rawBad)); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("clipboard proof %q error = %v, want errInvalidArgument", badProof, err)
		}
	}
	for _, tc := range []struct {
		nonce string
		ok    bool
	}{{"", true}, {"short", false}, {"1234567", false}, {"12345678", true}, {strings.Repeat("n", 128), true}, {strings.Repeat("n", 129), false}, {"bad nonce!", false}} {
		rawNonce, _ := json.Marshal(map[string]any{"goal": "x", "clipboard_nonce": tc.nonce})
		_, err := securityTestRunTaskArgs(t, string(rawNonce))
		if tc.ok && err != nil {
			t.Fatalf("clipboard_nonce len=%d unexpectedly rejected: %v", len(tc.nonce), err)
		}
		if !tc.ok && !errors.Is(err, errInvalidArgument) {
			t.Fatalf("clipboard_nonce %q error = %v, want errInvalidArgument", tc.nonce, err)
		}
	}
}

func TestIdentifierValidatorsRejectMalformedInputs(t *testing.T) {
	if err := validTaskID("Task_01-abc"); err != nil {
		t.Fatalf("valid task id rejected: %v", err)
	}
	if err := validTaskID(strings.Repeat("a", 128)); err != nil {
		t.Fatalf("128-char task id rejected: %v", err)
	}
	for _, bad := range []string{"", strings.Repeat("a", 129), "task id", "task/id", "task\x00", "t中"} {
		if err := validTaskID(bad); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("validTaskID(%q) = %v, want errInvalidArgument", bad, err)
		}
	}

	u := "123e4567-e89b-42d3-a456-426614174000"
	if err := validConversationID("pp-" + u); err != nil {
		t.Fatalf("pp conversation id rejected: %v", err)
	}
	if err := validConversationID("mcp-" + u); err != nil {
		t.Fatalf("mcp conversation id rejected: %v", err)
	}
	for _, bad := range []string{"", "pp-" + strings.ToUpper(u), "pp-123e4567-e89b-42d3-a456-42661417400", "xy-" + u, u} {
		if err := validConversationID(bad); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("validConversationID(%q) = %v, want errInvalidArgument", bad, err)
		}
	}

	if err := validRequestUUID(u); err != nil {
		t.Fatalf("valid request uuid rejected: %v", err)
	}
	for _, bad := range []string{"", strings.ToUpper(u), u[:35], u + "a", "123e4567e89b42d3a456426614174000"} {
		if err := validRequestUUID(bad); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("validRequestUUID(%q) = %v, want errInvalidArgument", bad, err)
		}
	}

	for _, good := range []string{"dev_1", "DEV.1-2", "  dev_1  "} {
		if _, err := validDeviceSelector(good); err != nil {
			t.Fatalf("validDeviceSelector(%q) rejected: %v", good, err)
		}
	}
	for _, bad := range []string{strings.Repeat("d", maxDeviceSel+1), "dev\x00", "dev\x7f", "de\u0085v"} {
		if _, err := validDeviceSelector(bad); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("validDeviceSelector(%q) = %v, want errInvalidArgument", bad, err)
		}
	}
	if sel, err := validDeviceSelector("  \tdev_1 \n "); err != nil || sel != "dev_1" {
		t.Fatalf("validDeviceSelector trim = (%q, %v), want (dev_1, nil)", sel, err)
	}

	answer2000 := strings.Repeat("a", maxAnswerChars)
	if _, err := validTextInput(answer2000, "text", maxAnswerChars); err != nil {
		t.Fatalf("max answer rejected: %v", err)
	}
	if _, err := validTextInput(answer2000+"a", "text", maxAnswerChars); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("overlong answer error = %v, want errInvalidArgument", err)
	}
	for _, bad := range []string{"", "   \n\t ", "a\x00b", "a\x07b", "a\x1bb", "a\x7fb"} {
		if _, err := validTextInput(bad, "text", 64); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("validTextInput(%q) = %v, want errInvalidArgument", bad, err)
		}
	}
}

func TestDecodeRejectsUnknownFieldsTrailingDataAndNeverEchoesValues(t *testing.T) {
	var empty struct {
		Device string `json:"device"`
	}
	for _, raw := range []string{"", "   ", "null"} {
		if err := decode(json.RawMessage(raw), &empty); err != nil {
			t.Fatalf("decode(%q) unexpectedly failed: %v", raw, err)
		}
	}
	const secret = "SUPER-SECRET-VALUE-987654"
	raw := json.RawMessage(`{"goal":"x","unexpected_field":"` + secret + `"}`)
	var in runTaskArgs
	err := decode(raw, &in)
	if !errors.Is(err, errInvalidArgument) {
		t.Fatalf("unknown field error = %v, want errInvalidArgument", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("decode error leaked field value: %v", err)
	}
	if err := decode(json.RawMessage(`{"goal":"x"} {"goal":"y"}`), &in); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("trailing JSON error = %v, want errInvalidArgument", err)
	}
	if err := decode(json.RawMessage(`{"goal":`), &in); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("truncated JSON error = %v, want errInvalidArgument", err)
	}
	if err := decode(json.RawMessage(`["goal"]`), &in); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("array JSON error = %v, want errInvalidArgument", err)
	}
}

func TestURISchemeBoundariesRejectDeepLinksWithoutEchoingPayload(t *testing.T) {
	for _, allowed := range []string{
		"open https://example.com/page?q=1",
		"see http://example.com",
		"HTTPS://EXAMPLE.COM",
		"open the Settings app and tap Wi-Fi",
		"com.example.settings",
	} {
		if err := rejectAppURIScheme(allowed, "goal"); err != nil {
			t.Fatalf("rejectAppURIScheme(%q) unexpectedly rejected: %v", allowed, err)
		}
	}
	const payload = "TOKEN=do-not-echo-987654"
	blocked := []string{
		"taobao://item?" + payload,
		"ALIPAYS://scan?" + payload,
		"weixin://dl/chat?" + payload,
		"meituan://open?" + payload,
		"intent://scan/#Intent;scheme=zxing;" + payload,
		"intent:#Intent;action=android.intent.action.VIEW;" + payload,
		"javascript:alert(1)?" + payload,
		"android-app://com.example?" + payload,
		"tel:+15551234567",
		"sms:12345",
		"snssdk1128://detail?" + payload,
		"customscheme://x?" + payload,
	}
	for _, text := range blocked {
		err := rejectAppURIScheme(text, "goal")
		if !errors.Is(err, errInvalidArgument) {
			t.Fatalf("rejectAppURIScheme(%q) = %v, want errInvalidArgument", text, err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatalf("rejectAppURIScheme error echoed payload: %v", err)
		}
	}
	// The opaque pattern is anchored to the first scheme match, so a payload in a
	// later blocked scheme still fails through the scheme scanner.
	rawGoal, _ := json.Marshal(map[string]any{"goal": "open weixin://pay?" + payload})
	if _, err := securityTestRunTaskArgs(t, string(rawGoal)); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("run_task goal with deep link error = %v, want errInvalidArgument", err)
	} else if strings.Contains(err.Error(), payload) {
		t.Fatalf("run_task deep-link error echoed payload: %v", err)
	}

	for _, forbidden := range []string{
		"https://example.com",
		"http://example.com",
		"file:///etc/passwd",
		"tel:+15551234567",
		"intent:#Intent;end",
		"foo:bar",
		"com.example.app://open",
	} {
		if err := rejectAnyURIScheme(forbidden); err == nil {
			t.Fatalf("rejectAnyURIScheme(%q) unexpectedly allowed", forbidden)
		}
	}
	for _, allowed := range []string{"com.example.settings", "Settings", ".Settings", "Wi-Fi"} {
		if err := rejectAnyURIScheme(allowed); err != nil {
			t.Fatalf("rejectAnyURIScheme(%q) unexpectedly rejected: %v", allowed, err)
		}
	}

	// Steer text uses the same deep-link boundary.
	a := newApp()
	rawSteer, _ := json.Marshal(map[string]any{"task_id": "task_1", "text": "now open taobao://item?" + payload})
	if _, err := a.prepareWrite(context.Background(), a.snapshot(), "personaphone_steer_task", rawSteer); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("steer with deep link error = %v, want errInvalidArgument", err)
	} else if strings.Contains(err.Error(), payload) {
		t.Fatalf("steer deep-link error echoed payload: %v", err)
	}
}

func TestToolRegistryNamesUniqueAndIllegalNamesRejected(t *testing.T) {
	collect := func(tools []tool) map[string]tool {
		out := make(map[string]tool, len(tools))
		for _, tl := range tools {
			if tl.Name == "" {
				t.Fatalf("tool with empty name: %+v", tl)
			}
			if !strings.HasPrefix(tl.Name, "personaphone_") {
				t.Fatalf("tool name %q lacks personaphone_ prefix", tl.Name)
			}
			if _, dup := out[tl.Name]; dup {
				t.Fatalf("duplicate tool name %q", tl.Name)
			}
			if typ, _ := tl.InputSchema["type"].(string); typ != "object" {
				t.Fatalf("tool %q input_schema type = %v, want object", tl.Name, tl.InputSchema["type"])
			}
			out[tl.Name] = tl
		}
		return out
	}
	read := collect(readTools)
	actions := collect(actionTools)
	direct := collect(directWriteTools)
	all := collect(allDirectTools())
	if len(read) == 0 || len(actions) == 0 || len(direct) != len(actions) {
		t.Fatalf("unexpected tool counts: read=%d action=%d direct=%d", len(read), len(actions), len(direct))
	}
	for name := range read {
		if isWriteTool(name) {
			t.Fatalf("read tool %q classified as write tool", name)
		}
		if _, dup := actions[name]; dup {
			t.Fatalf("read tool %q duplicated in action tools", name)
		}
	}
	for name, tl := range actions {
		if !isWriteTool(name) {
			t.Fatalf("action tool %q not classified as write tool", name)
		}
		if _, ok := direct[name]; !ok {
			t.Fatalf("action tool %q missing from direct write tools", name)
		}
		required, _ := tl.InputSchema["required"].([]string)
		props, _ := tl.InputSchema["properties"].(map[string]any)
		for _, field := range required {
			if _, ok := props[field]; !ok {
				t.Fatalf("action tool %q requires unknown property %q", name, field)
			}
		}
	}
	if len(all) != len(read)+len(actions) {
		t.Fatalf("allDirectTools count = %d, want %d", len(all), len(read)+len(actions))
	}
	if isWriteTool("personaphone_unknown") || isWriteTool("") || isWriteTool("run_task") {
		t.Fatal("isWriteTool accepted an illegal tool name")
	}

	a := newApp()
	ctx := context.Background()
	if _, err := a.callTool(ctx, "personaphone_run_task", json.RawMessage(`{"goal":"x"}`)); err == nil {
		t.Fatal("read callTool path must not execute a write tool name")
	}
	if _, err := a.callTool(ctx, "personaphone_not_a_tool", json.RawMessage(`{}`)); err == nil {
		t.Fatal("callTool accepted an unknown tool name")
	}
	if _, err := a.describeAction(ctx, "personaphone_not_a_tool", json.RawMessage(`{}`)); err == nil {
		t.Fatal("describeAction accepted an unknown action name")
	}
	if _, err := a.prepareWrite(ctx, a.snapshot(), "personaphone_not_a_tool", json.RawMessage(`{}`)); err == nil {
		t.Fatal("prepareWrite accepted an unknown action name")
	}

	if _, err := a.connector(ctx, "connector.unknown", json.RawMessage(`{}`)); err == nil {
		t.Fatal("connector accepted unknown method")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("unknown connector method error = %v, want unknown_method", err)
		}
	}
	if _, err := a.connector(ctx, "tools.call", json.RawMessage(`{"contribution":"other","name":"personaphone_list_devices","args":{}}`)); err == nil {
		t.Fatal("connector accepted a foreign contribution")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeNoContribution {
			t.Fatalf("foreign contribution error = %v, want no_contribution", err)
		}
	}
}

func TestWriteConfirmationGateAndActionsDoRequestIDBoundaries(t *testing.T) {
	dev := sampleDevice("dev_gate", "Gate Phone", "EX-GATE", true, true)
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	listOut, err := a.connector(ctx, "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	listMap, ok := listOut.(map[string]any)
	if !ok {
		t.Fatalf("tools.list result type = %T, want map[string]any", listOut)
	}
	toolsList, ok := listMap["tools"].([]tool)
	if !ok {
		t.Fatalf("tools.list tools field type = %T, want []tool", listMap["tools"])
	}
	if len(toolsList) != len(readTools) || len(toolsList) == 0 {
		t.Fatalf("tools.list count = %d, want %d", len(toolsList), len(readTools))
	}
	for _, tl := range toolsList {
		if isWriteTool(tl.Name) {
			t.Fatalf("tools.list exposed write tool %q while confirmation is required", tl.Name)
		}
	}
	actionsOut, err := a.connector(ctx, "actions.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("actions.list: %v", err)
	}
	actMap, ok := actionsOut.(map[string]any)
	if !ok {
		t.Fatalf("actions.list result type = %T, want map[string]any", actionsOut)
	}
	acts, ok := actMap["tools"].([]tool)
	if !ok || len(acts) != len(actionTools) {
		t.Fatalf("actions.list count = %d, want %d", len(acts), len(actionTools))
	}

	// Direct write tool call through tools.call is refused before touching the hub.
	rawCall := json.RawMessage(`{"contribution":"personaphone","name":"personaphone_run_task","args":{"goal":"open settings"}}`)
	if _, err := a.connector(ctx, "tools.call", rawCall); err == nil || !strings.Contains(err.Error(), "requires confirmation") {
		t.Fatalf("tools.call write tool error = %v, want confirmation requirement", err)
	}
	hub.mu.Lock()
	callsAfterGate := len(hub.calls)
	hub.mu.Unlock()
	if callsAfterGate != 0 {
		t.Fatalf("hub received %d calls despite confirmation gate", callsAfterGate)
	}

	// actions.do request_id validation happens before any action preparation or hub call.
	for _, badReq := range []string{"", "   ", strings.Repeat("r", 129), "req\x00id", "req\x1bid"} {
		rawDo, _ := json.Marshal(map[string]any{
			"contribution": "personaphone",
			"name":         "personaphone_run_task",
			"args":         map[string]any{"goal": "open settings"},
			"request_id":   badReq,
		})
		if _, err := a.connector(ctx, "actions.do", rawDo); err == nil {
			t.Fatalf("actions.do accepted invalid request_id %q", badReq)
		}
	}
	rawUnknownDo, _ := json.Marshal(map[string]any{
		"contribution": "personaphone",
		"name":         "personaphone_not_a_tool",
		"args":         map[string]any{},
		"request_id":   "req_unknown_action",
	})
	if _, err := a.connector(ctx, "actions.do", rawUnknownDo); err == nil {
		t.Fatal("actions.do accepted unknown action name")
	}
	hub.mu.Lock()
	callsAfterValidation := len(hub.calls)
	hub.mu.Unlock()
	if callsAfterValidation != 0 {
		t.Fatalf("hub received %d calls during invalid actions.do requests", callsAfterValidation)
	}
}

func TestWriteToolArgumentBoundsRejectBeforeDeviceResolution(t *testing.T) {
	dev := sampleDevice("dev_bounds", "Bounds Phone", "EX-BND", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		if payload.Op == phoneControlOpObserve {
			return testScreenObserveResult(p), nil
		}
		return okCallResult(p, map[string]any{}), nil
	}
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	// Read tools validate numeric and identifier arguments before any hub lookup.
	cases := []struct {
		name string
		args string
	}{
		{"personaphone_task_status", `{"task_id":""}`},
		{"personaphone_task_status", `{"task_id":"bad task"}`},
		{"personaphone_wait_task", `{"task_id":"task_1","timeout_s":0}`},
		{"personaphone_wait_task", `{"task_id":"task_1","timeout_s":51}`},
		{"personaphone_list_tasks", `{"limit":0}`},
		{"personaphone_list_tasks", `{"limit":51}`},
		{"personaphone_list_tasks", `{"before":"` + strings.Repeat("b", 257) + `"}`},
		{"personaphone_export_task", `{"task_id":"task_1","max_events":0}`},
		{"personaphone_export_task", `{"task_id":"task_1","max_events":201}`},
		{"personaphone_screenshot", `{"max_edge":319}`},
		{"personaphone_screenshot", `{"max_edge":1441}`},
		{"personaphone_screenshot", `{"quality":39}`},
		{"personaphone_screenshot", `{"quality":96}`},
		{"personaphone_list_devices", `{"unexpected":true}`},
		{"personaphone_doctor", `{"device":"` + strings.Repeat("d", maxDeviceSel+1) + `"}`},
	}
	for _, tc := range cases {
		_, err := a.callTool(ctx, tc.name, json.RawMessage(tc.args))
		if !errors.Is(err, errInvalidArgument) {
			t.Fatalf("%s invalid args %s error = %v, want errInvalidArgument", tc.name, tc.args, err)
		}
	}

	// Exact boundary values pass validation and get past argument checking.
	validReadCases := []struct {
		name string
		args string
	}{
		{"personaphone_wait_task", `{"task_id":"task_1","timeout_s":1}`},
		{"personaphone_wait_task", `{"task_id":"task_1","timeout_s":50}`},
		{"personaphone_list_tasks", `{"limit":1}`},
		{"personaphone_list_tasks", `{"limit":50}`},
		{"personaphone_list_tasks", `{"before":"` + strings.Repeat("b", 256) + `"}`},
		{"personaphone_export_task", `{"task_id":"task_1","max_events":1}`},
		{"personaphone_export_task", `{"task_id":"task_1","max_events":200}`},
		{"personaphone_screenshot", `{"max_edge":320}`},
		{"personaphone_screenshot", `{"max_edge":1440}`},
		{"personaphone_screenshot", `{"quality":40}`},
		{"personaphone_screenshot", `{"quality":95}`},
		{"personaphone_doctor", `{"device":"` + strings.Repeat("d", maxDeviceSel) + `"}`},
	}
	for _, tc := range validReadCases {
		_, err := a.callTool(ctx, tc.name, json.RawMessage(tc.args))
		if errors.Is(err, errInvalidArgument) {
			t.Fatalf("%s rejected valid boundary args %s: %v", tc.name, tc.args, err)
		}
	}

	// Write tools validate task_id/text/device before resolving a device.
	writeCases := []struct {
		name string
		args map[string]any
	}{
		{"personaphone_answer", map[string]any{"task_id": "bad task", "text": "ok"}},
		{"personaphone_answer", map[string]any{"task_id": "task_1", "text": ""}},
		{"personaphone_answer", map[string]any{"task_id": "task_1", "text": strings.Repeat("a", maxAnswerChars+1)}},
		{"personaphone_answer", map[string]any{"task_id": "task_1", "text": "bad\x00text"}},
		{"personaphone_steer_task", map[string]any{"task_id": "task_1", "text": ""}},
		{"personaphone_steer_task", map[string]any{"task_id": "task_1", "text": strings.Repeat("s", maxSteerChars+1)}},
		{"personaphone_cancel_task", map[string]any{"task_id": ""}},
		{"personaphone_cancel_task", map[string]any{"task_id": "task/1"}},
		{"personaphone_run_task", map[string]any{"goal": "x", "device": "dev\x1b"}},
		{"personaphone_run_task", map[string]any{"goal": "x", "max_steps": 4}},
		{"personaphone_run_task", map[string]any{"goal": "x", "max_steps": 61}},
	}
	for _, tc := range writeCases {
		raw, _ := json.Marshal(tc.args)
		_, err := a.prepareWrite(ctx, a.snapshot(), tc.name, raw)
		if !errors.Is(err, errInvalidArgument) {
			t.Fatalf("%s invalid args %s error = %v, want errInvalidArgument", tc.name, raw, err)
		}
	}

	validWriteCases := []struct {
		name string
		args map[string]any
	}{
		{"personaphone_answer", map[string]any{"task_id": "task_1", "text": strings.Repeat("a", maxAnswerChars)}},
		{"personaphone_steer_task", map[string]any{"task_id": "task_1", "text": strings.Repeat("s", maxSteerChars)}},
		{"personaphone_cancel_task", map[string]any{"task_id": "task_1"}},
		{"personaphone_run_task", map[string]any{"goal": "x", "device": "dev_bounds", "max_steps": 5}},
		{"personaphone_run_task", map[string]any{"goal": "x", "device": "dev_bounds", "max_steps": 60}},
	}
	for _, tc := range validWriteCases {
		raw, _ := json.Marshal(tc.args)
		if _, err := a.prepareWrite(ctx, a.snapshot(), tc.name, raw); err != nil {
			t.Fatalf("%s rejected valid boundary args: %v", tc.name, err)
		}
	}
}

func TestSensitiveErrorsAndConfirmationSummaryDoNotLeakSecrets(t *testing.T) {
	const secretValue = "SecretValue-987654321"
	const nonce = "nonce_ABCDEF123456"

	// Confirmation card masks the clipboard digest and never prints the nonce.
	dev := sampleDevice("dev_desc", "Desc Phone", "EX-DESC", true, true)
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}
	proof := clipboardSHA256Hex("non-secret clipboard text")
	rawRun, _ := json.Marshal(map[string]any{
		"goal":             "open settings",
		"clipboard_sha256": proof,
		"clipboard_nonce":  nonce,
	})
	desc, err := a.describeAction(ctx, "personaphone_run_task", rawRun)
	if err != nil {
		t.Fatalf("describeAction: %v", err)
	}
	summary, _ := desc["summary"].(string)
	if strings.Contains(summary, proof) {
		t.Fatalf("confirmation summary leaked full clipboard digest: %s", summary)
	}
	if strings.Contains(summary, nonce) {
		t.Fatalf("confirmation summary leaked clipboard nonce: %s", summary)
	}
	if !strings.Contains(summary, "sha256:"+proof[:15]) {
		t.Fatalf("confirmation summary missing masked digest prefix: %s", summary)
	}

	// Paste preflight refusal messages stay generic and never echo field names/values.
	obs := screenObserveResponse{
		Elements: []screenElement{{Ref: "@e1", Name: "Password " + secretValue, Secret: true, Focused: true}},
	}
	msg := pastePreflight(proof, deviceEntry{id: "dev_desc", capabilities: []string{capabilitySafePaste}}, obs, map[string]any{"ref": "@e1"})
	if msg == "" {
		t.Fatal("expected paste preflight refusal for secret field")
	}
	if strings.Contains(msg, secretValue) {
		t.Fatalf("paste preflight refusal echoed secret field text: %s", msg)
	}
	missingMsg := pastePreflight(proof, deviceEntry{id: "dev_desc", capabilities: []string{capabilitySafePaste}}, screenObserveResponse{}, map[string]any{"ref": "@e9"})
	const wantMissingMsg = "Action paste blocked: the named ref is absent from the current accessibility tree; re-observe and copy the exact ref, or omit ref to target the single focused field."
	if missingMsg != wantMissingMsg {
		t.Fatalf("missing-ref paste refusal = %q, want %q", missingMsg, wantMissingMsg)
	}
	if strings.Contains(missingMsg, "@e9") || strings.Contains(missingMsg, secretValue) {
		t.Fatalf("missing-ref paste refusal echoed ref or secret: %q", missingMsg)
	}

	// Vision attachment errors never echo the base64 payload.
	badB64 := base64.StdEncoding.EncodeToString([]byte("not-a-real-image-" + secretValue))
	_, err = prepareVisionAttachment(&screenScreenshot{MimeType: "image/png", DataBase64: badB64})
	if err == nil {
		t.Fatal("expected invalid screenshot magic to be rejected")
	}
	if strings.Contains(err.Error(), badB64) || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("vision attachment error leaked screenshot data: %v", err)
	}
	_, err = prepareVisionAttachment(&screenScreenshot{MimeType: "text/html", DataBase64: badB64})
	if err == nil || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("unsupported mime error leaked payload: %v", err)
	}

	// Validation errors do not echo the rejected secret value.
	_, err = validTextInput("line\n"+secretValue+"\x00", "text", 100)
	if !errors.Is(err, errInvalidArgument) || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("validTextInput error = %v, want generic errInvalidArgument", err)
	}

	// History redaction drops unmodeled keys and scrubs configured fields.
	scrub := func(s string) string { return strings.ReplaceAll(s, secretValue, "[redacted]") }
	hist := formatRedactedHistoryAction("launch_app", map[string]any{
		"app":       "com.example." + secretValue,
		"app_hint":  "hint " + secretValue,
		"otp_id":    "otp-" + secretValue,
		"password":  secretValue,
		"text":      secretValue,
		"narration": "ok",
	}, scrub("narration "+secretValue), obs, scrub)
	if strings.Contains(hist, secretValue) {
		t.Fatalf("redacted history leaked secret: %s", hist)
	}
	if !strings.Contains(hist, "[redacted]") {
		t.Fatalf("redacted history did not scrub secret: %s", hist)
	}
	for _, dropped := range []string{"password", `"text"`, "SecretValue"} {
		if strings.Contains(hist, dropped) {
			t.Fatalf("redacted history kept forbidden key or value %q: %s", dropped, hist)
		}
	}
	histInput := formatRedactedHistoryAction("input_text", map[string]any{
		"ref":         "@e2",
		"text":        secretValue,
		"clear_first": true,
		"app":         secretValue,
	}, "", obs, scrub)
	if strings.Contains(histInput, secretValue) || strings.Contains(histInput, `"app"`) {
		t.Fatalf("input_text history leaked non-allowlisted fields: %s", histInput)
	}

	// Bounded clipping keeps rune integrity for long failure text.
	long := strings.Repeat("中", 700)
	clipped := clipText(long, 480)
	if utf8.RuneCountInString(clipped) != 480 || !strings.HasSuffix(clipped, "…") {
		t.Fatalf("clipText rune bound wrong: len=%d suffix=%q", utf8.RuneCountInString(clipped), clipped[len(clipped)-3:])
	}
}

func TestInitConfigBoundariesRejectOutOfRangeValues(t *testing.T) {
	valid := []map[string]any{
		{"default_wait_seconds": 0, "default_max_steps": 0, "handover_timeout_s": 0},
		{"default_wait_seconds": minWaitSeconds, "default_max_steps": minConfigMaxSteps, "handover_timeout_s": 60},
		{"default_wait_seconds": maxWaitSeconds, "default_max_steps": maxConfigMaxSteps, "handover_timeout_s": 900},
		{"default_device": strings.Repeat("中", maxDeviceSel)},
	}
	for i, cfg := range valid {
		a := newApp()
		ctx, cancel := context.WithCancel(context.Background())
		if _, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), cfg), newFakeDeviceRelayHub()); err != nil {
			cancel()
			t.Fatalf("valid config #%d rejected: %v", i, err)
		}
		cancel()
	}

	invalid := []struct {
		cfg  map[string]any
		want string
	}{
		{map[string]any{"default_wait_seconds": -1}, "default_wait_seconds must be between 1 and 50"},
		{map[string]any{"default_wait_seconds": maxWaitSeconds + 1}, "default_wait_seconds must be between 1 and 50"},
		{map[string]any{"default_max_steps": minConfigMaxSteps - 1}, "default_max_steps must be between 10 and 60"},
		{map[string]any{"default_max_steps": maxConfigMaxSteps + 1}, "default_max_steps must be between 10 and 60"},
		{map[string]any{"handover_timeout_s": 59}, "handover_timeout_s must be between 60 and 900"},
		{map[string]any{"handover_timeout_s": 901}, "handover_timeout_s must be between 60 and 900"},
		{map[string]any{"default_device": strings.Repeat("d", maxDeviceSel+1)}, "default_device: Persona Phone rejected the request"},
		{map[string]any{"default_device": "dev\x00"}, "default_device: Persona Phone rejected the request"},
	}
	for i, tc := range invalid {
		a := newApp()
		ctx, cancel := context.WithCancel(context.Background())
		_, err := a.initWithHub(ctx, testInitPayload(t, t.TempDir(), tc.cfg), newFakeDeviceRelayHub())
		cancel()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("invalid config #%d error = %v, want %q", i, err, tc.want)
		}
	}
}
