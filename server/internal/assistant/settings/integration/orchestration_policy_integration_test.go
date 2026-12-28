package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func assistantHTTPRequest(t *testing.T, svc *assistant.Service, method, path, manager, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if manager != "" {
		req.Header.Set(assistantwire.ManagerHeader, manager)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func readPolicyHTTP(t *testing.T, svc *assistant.Service, manager string) string {
	t.Helper()
	rec := assistantHTTPRequest(t, svc, http.MethodGet, "/api/v1/assistant", manager, "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		OrchestrationPolicy string `json:"orchestration_policy"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.OrchestrationPolicy
}

// newTwoTierService is a manager over store as the hub hub sees it, as each test here needs it.
func newTwoTierService(t *testing.T, hub *batchTestHub, store assistant.Store) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
}

// putPolicyHTTP writes body to PUT /api/v1/assistant and returns the status, the policy and the notice it answered.
func putPolicyHTTP(t *testing.T, svc *assistant.Service, body string) (int, string, string) {
	t.Helper()
	rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
	var view struct {
		OrchestrationPolicy       string `json:"orchestration_policy"`
		OrchestrationPolicyNotice string `json:"orchestration_policy_notice"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, view.OrchestrationPolicy, view.OrchestrationPolicyNotice
}

func TestOrchestrationPolicyTwoTierHTTPGuardrailsAndDowngrade(t *testing.T) {
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newDurableBatchMemStore()
	svc := newTwoTierService(t, hub, store)

	// Default is conservative guided.
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("default policy = %q, want guided", got)
	}

	// Escalating to autonomous without confirm_autonomous or with confirm_autonomous=false must fail with 400 + stable code.
	for _, body := range []string{
		`{"orchestration_policy":"autonomous"}`,
		`{"orchestration_policy":"autonomous","confirm_autonomous":false}`,
		`{"orchestration_policy":"autonomous","confirm_autonomous":null}`,
	} {
		rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s: status=%d want 400 body=%s", body, rec.Code, rec.Body.String())
		}
		var errBody struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatal(err)
		}
		if errBody.Code != settings.CodeAutonomousConfirmRequired || strings.TrimSpace(errBody.Error) == "" {
			t.Fatalf("body=%s: unexpected error payload %+v", body, errBody)
		}
		if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
			t.Fatalf("policy mutated on rejected request: %q", got)
		}
	}

	// Non-boolean confirm_autonomous fails with 400.
	rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":"true"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-bool confirm_autonomous: status=%d want 400", rec.Code)
	}

	// Non-full roles and missing/wrong manager headers are blocked even with confirm_autonomous=true.
	for _, tc := range []struct {
		name, path, manager, role string
		wantStatus                int
	}{
		{"missing manager", "/api/v1/assistant", "", "full", http.StatusBadRequest},
		{"wrong manager", "/api/v1/assistant", "other", "full", http.StatusForbidden},
		{"answer role", "/api/v1/assistant", "assistant", "answer", http.StatusForbidden},
		{"extension role", "/api/v1/assistant", "assistant", "extension", http.StatusForbidden},
		{"read role", "/api/v1/assistant", "assistant", "read", http.StatusForbidden},
	} {
		rec := assistantHTTPRequest(t, svc, http.MethodPut, tc.path, tc.manager, tc.role,
			`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}

	// Explicit owner confirmation via PUT succeeds and persists across service restart.
	rec = assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirmed autonomous PUT: status=%d body=%s", rec.Code, rec.Body.String())
	}
	svc = newTwoTierService(t, hub, store)
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("reloaded policy = %q, want autonomous", got)
	}

	// Unrelated settings edits while in autonomous do not require confirm_autonomous and preserve autonomous.
	rec = assistantHTTPRequest(t, svc, http.MethodPatch, "/api/v1/assistant", "assistant", "full",
		`{"notes":"still autonomous"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unrelated PATCH while autonomous: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("policy drifted after unrelated PATCH: %q", got)
	}

	// One-click downgrade to guided succeeds WITHOUT confirm_autonomous. The retired model_led, in any case or spacing,
	// is accepted the same way: 200, saved as guided, with orchestration_policy_notice model_led_retired; guided carries
	// no notice.
	for _, target := range []string{settings.OrchestrationGuided, "model_led", "MODEL_LED", " Model_Led "} {
		if code, _, _ := putPolicyHTTP(t, svc, `{"orchestration_policy":"autonomous","confirm_autonomous":true}`); code != http.StatusOK {
			t.Fatalf("re-enable autonomous: status=%d", code)
		}
		code, policy, notice := putPolicyHTTP(t, svc, `{"orchestration_policy":"`+target+`"}`)
		wantNotice := ""
		if target != settings.OrchestrationGuided {
			wantNotice = settings.NoticeModelLedRetired
		}
		if code != http.StatusOK || policy != settings.OrchestrationGuided || notice != wantNotice {
			t.Fatalf("downgrade autonomous -> %q = %d %q notice %q", target, code, policy, notice)
		}
		if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
			t.Fatalf("after downgrade to %q: policy = %q, want guided", target, got)
		}
	}
	// From guided a model_led write is a 200 no-op with the notice, and an unrelated write carries none.
	if code, policy, notice := putPolicyHTTP(t, svc, `{"orchestration_policy":"model_led"}`); code != http.StatusOK || policy != settings.OrchestrationGuided || notice != settings.NoticeModelLedRetired {
		t.Fatalf("guided -> model_led = %d %q notice %q", code, policy, notice)
	}
	if code, _, notice := putPolicyHTTP(t, svc, `{"notes":"two tiers"}`); code != http.StatusOK || notice != "" {
		t.Fatalf("unrelated PUT = %d notice %q", code, notice)
	}
	var stored map[string]any
	if _, err := store.Setting(context.Background(), "assistant", &stored); err != nil || stored["orchestration_policy"] != settings.OrchestrationGuided {
		t.Fatalf("stored orchestration_policy = %v (%v), want guided", stored["orchestration_policy"], err)
	}
}

func TestOrchestrationPolicyMCPToolOwnerConfirmedSwitch(t *testing.T) {
	ctx := context.Background()
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newDurableBatchMemStore()
	svc := newTwoTierService(t, hub, store)

	callTool := func(args map[string]any) proto.ToolResult {
		raw, _ := json.Marshal(args)
		return svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-session",
			Arguments: raw,
		})
	}
	answerCard := func(t *testing.T, cardID string, res proto.Resolution) {
		t.Helper()
		ansRaw, _ := json.Marshal(res)
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: cardID, Answer: ansRaw}); err != nil {
			t.Fatal(err)
		}
	}
	yes, no := true, false

	// 1a. From guided: single set to autonomous emits 1 owner-only confirmation card; policy stays guided until owner allows,
	// and denying keeps guided.
	denyDone := make(chan proto.ToolResult, 1)
	go func() {
		denyDone <- callTool(map[string]any{
			"action": "set",
			"key":    settings.OrchestrationPolicyKey,
			"value":  settings.OrchestrationAutonomous,
		})
	}()
	var denyCard proto.Interaction
	select {
	case denyCard = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner confirmation card for guided -> autonomous")
	}
	if denyCard.DecisionClass != proto.DecisionInPerson ||
		!strings.Contains(denyCard.Summary, settings.OrchestrationGuided+" -> "+settings.OrchestrationAutonomous) {
		t.Fatalf("unexpected escalation card: class=%q summary=%q", denyCard.DecisionClass, denyCard.Summary)
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("policy mutated before owner approval: %q", got)
	}
	answerCard(t, denyCard.ID, proto.Resolution{Allow: &no})
	select {
	case r := <-denyDone:
		if r.IsError {
			t.Fatalf("denied escalation returned tool error: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not return after denial")
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("policy mutated after owner denial: %q", got)
	}

	// 1b. From guided: owner approving the confirmation card switches to autonomous.
	allowDone := make(chan proto.ToolResult, 1)
	go func() {
		allowDone <- callTool(map[string]any{
			"action": "set",
			"key":    settings.OrchestrationPolicyKey,
			"value":  settings.OrchestrationAutonomous,
		})
	}()
	var allowCard proto.Interaction
	select {
	case allowCard = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner confirmation card for guided -> autonomous allow")
	}
	if allowCard.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("escalation card class = %q, want %q", allowCard.DecisionClass, proto.DecisionInPerson)
	}
	answerCard(t, allowCard.ID, proto.Resolution{Allow: &yes})
	select {
	case r := <-allowDone:
		if r.IsError || !strings.Contains(r.Content[0].Text, settings.OrchestrationPolicyKey+" is "+settings.OrchestrationAutonomous) {
			t.Fatalf("approved escalation = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not return after allow")
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("policy after owner allow = %q, want autonomous", got)
	}

	// 2. While already autonomous: setting autonomous again is unchanged with 0 cards and no error.
	if got := callTool(map[string]any{"action": "get", "key": settings.OrchestrationPolicyKey}); got.IsError || got.Content[0].Text != settings.OrchestrationAutonomous {
		t.Fatalf("get while autonomous = %+v, want autonomous", got)
	}
	sameRes := callTool(map[string]any{
		"action": "set",
		"key":    settings.OrchestrationPolicyKey,
		"value":  settings.OrchestrationAutonomous,
	})
	if sameRes.IsError || hub.pendingCardCount() != 0 || !strings.Contains(sameRes.Content[0].Text, settings.OrchestrationPolicyKey+" is unchanged") {
		t.Fatalf("autonomous -> autonomous must be unchanged with 0 cards, got res=%+v cards=%d", sameRes, hub.pendingCardCount())
	}

	// 3. Downgrading autonomous -> model_led via persona_settings is not a hard error: model_led is retired and saved as
	// guided, through the owner's approval card as any downgrade, and the card and the result say so.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callTool(map[string]any{
			"action": "set",
			"key":    settings.OrchestrationPolicyKey,
			"value":  "model_led",
		})
	}()
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner approval card when downgrading via persona_settings")
	}
	if !strings.Contains(card.Summary, settings.OrchestrationAutonomous+" -> "+settings.OrchestrationGuided) ||
		!strings.Contains(card.Summary, i18n.T(i18n.En, "assistant-settings_tool.model_led_retired_note")) {
		t.Fatalf("unexpected downgrade card summary: %q", card.Summary)
	}
	answerCard(t, card.ID, proto.Resolution{Allow: &yes})
	select {
	case r := <-done:
		if r.IsError || !strings.Contains(r.Content[0].Text, "model_led was retired") {
			t.Fatalf("approved downgrade via persona_settings = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings downgrade did not return after approval")
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("after approved downgrade: policy = %q, want guided", got)
	}

	// 4. Batch containing autonomous + low-risk companion change issues 1 atomic owner-only card:
	// before approval neither writes; denying writes neither; allowing commits both atomically.
	batchDenyDone := make(chan proto.ToolResult, 1)
	go func() {
		batchDenyDone <- callTool(map[string]any{
			"action": "batch",
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.task_lessons", "value": true},
				{"action": "set", "key": settings.OrchestrationPolicyKey, "value": settings.OrchestrationAutonomous},
			},
		})
	}()
	var batchDenyCard proto.Interaction
	select {
	case batchDenyCard = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner confirmation card for batch escalation")
	}
	if batchDenyCard.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("batch escalation card class = %q, want %q", batchDenyCard.DecisionClass, proto.DecisionInPerson)
	}
	if tl := callTool(map[string]any{"action": "get", "key": "assistant.task_lessons"}); tl.Content[0].Text != "false" {
		t.Fatalf("unconfirmed batch leaked task_lessons=%q", tl.Content[0].Text)
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("unconfirmed batch leaked policy=%q", got)
	}
	answerCard(t, batchDenyCard.ID, proto.Resolution{Allow: &no})
	select {
	case r := <-batchDenyDone:
		if r.IsError {
			t.Fatalf("denied batch escalation returned tool error: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("batch did not return after denial")
	}
	if tl := callTool(map[string]any{"action": "get", "key": "assistant.task_lessons"}); tl.Content[0].Text != "false" {
		t.Fatalf("denied batch leaked task_lessons=%q", tl.Content[0].Text)
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("denied batch leaked policy=%q", got)
	}

	batchAllowDone := make(chan proto.ToolResult, 1)
	go func() {
		batchAllowDone <- callTool(map[string]any{
			"action": "batch",
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.task_lessons", "value": true},
				{"action": "set", "key": settings.OrchestrationPolicyKey, "value": settings.OrchestrationAutonomous},
			},
		})
	}()
	var batchAllowCard proto.Interaction
	select {
	case batchAllowCard = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner confirmation card for batch escalation allow")
	}
	answerCard(t, batchAllowCard.ID, proto.Resolution{Allow: &yes})
	select {
	case r := <-batchAllowDone:
		if r.IsError || !strings.Contains(r.Content[0].Text, settings.OrchestrationPolicyKey+" is "+settings.OrchestrationAutonomous) {
			t.Fatalf("approved batch escalation = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("batch did not return after allow")
	}
	if tl := callTool(map[string]any{"action": "get", "key": "assistant.task_lessons"}); tl.Content[0].Text != "true" {
		t.Fatalf("approved batch did not persist task_lessons=%q", tl.Content[0].Text)
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("approved batch did not persist policy=%q", got)
	}

	// Step back to guided via REST to verify model_led no-op under guided.
	if code, _, _ := putPolicyHTTP(t, svc, `{"orchestration_policy":"guided"}`); code != http.StatusOK {
		t.Fatalf("downgrade to guided: status=%d", code)
	}

	// 5. From guided a model_led write is a no-op that says why, with no card; so is a batch naming it.
	for _, args := range []map[string]any{
		{"action": "set", "key": settings.OrchestrationPolicyKey, "value": " MODEL_LED "},
		{"action": "batch", "changes": []map[string]any{{"action": "set", "key": settings.OrchestrationPolicyKey, "value": "model_led"}}},
	} {
		if r := callTool(args); r.IsError || hub.pendingCardCount() != 0 || !strings.Contains(r.Content[0].Text, "model_led was retired") {
			t.Fatalf("model_led write under guided %v = %+v cards=%d", args, r, hub.pendingCardCount())
		}
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("model_led no-op changed the policy: %q", got)
	}
}

// Two managers keep independent orchestration tiers: switching "assistant" to autonomous leaves "work" guided.
func TestOrchestrationPolicyManagersKeepIndependentSettings(t *testing.T) {
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	storeA := newDurableBatchMemStore()
	storeB := newDurableBatchMemStore()
	svcA := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Store: func() assistant.Store { return storeA }, Modules: []modapi.Module{}, Logf: t.Logf})
	svcB := assistant.New(assistant.Options{ID: "work", Hub: hub, Store: func() assistant.Store { return storeB }, Modules: []modapi.Module{}, Logf: t.Logf})

	rec := assistantHTTPRequest(t, svcA, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable autonomous on assistant: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readPolicyHTTP(t, svcA, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("assistant policy = %q, want %q", got, settings.OrchestrationAutonomous)
	}
	if got := readPolicyHTTP(t, svcB, "work"); got != settings.OrchestrationGuided {
		t.Fatalf("work policy = %q, want %q", got, settings.OrchestrationGuided)
	}
}
