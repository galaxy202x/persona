package settings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// In a turn with outside content the assistant changes by itself only what the risk tiers have as internal and reversible. Every
// other setting there is asks the owner, whichever way the change is asked: so a setting nobody put in a tier does as well.
func TestATurnWithOutsideContentAsksForAllButLowRiskSettings(t *testing.T) {
	who := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext(settings.OrchestrationAutonomous, "srv", "main").WithRoles(true, false, false, false).WithExternalDataTurn(true))
	no, low := func() bool { return false }, func(string) string { return "low" }
	keys := slices.Concat(settings.ManagerCatalogKeys(), settings.RedLineSettings(), []string{settings.DoneNeedsDeliveryKey, "assistant.recording_days",
		"urgent_call.rules", "voice.provider", "mail.accounts", "provider.api_key", "extension.example", "extension.example.enabled",
		"direction.conv_lead.prompt", "assistant.a_setting_of_next_year"})
	asked, went := map[string]bool{}, map[string]bool{}
	for _, key := range keys {
		for _, action := range []string{"set", "add", "remove", "reset"} {
			wantGo := settings.SettingRiskTier(key, action, false, true) == settings.Tier1InternalReversible
			item := fmt.Sprintf(`{"action":%q,"key":%q,"value":"x"}`, action, key)
			for _, class := range []proto.DecisionClass{"", proto.DecisionDirection, proto.DecisionOwnerKnows} {
				for _, input := range []string{item, `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},` + item + `]}`} {
					ix := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: class, ToolInput: json.RawMessage(input)}
					for gate, d := range map[string]autonomy.GateDecision{
						"prepared": autonomy.EvaluatePreparedCard(who, ix, no, low),
						"hub":      autonomy.EvaluateHubCard(who, ix, false, no),
						"agent":    autonomy.EvaluateAgentCard(who, ix, false, no),
					} {
						if d.Allowed() != wantGo {
							t.Errorf("%s, class %q, %s: goes by itself %v (%s), want %v", gate, class, input, d.Allowed(), d.Reason(), wantGo)
						}
					}
				}
			}
			// The same setting changed by a tool of its own, whose card does not name it.
			own := proto.Interaction{Kind: proto.IxPermission, ToolName: "workspace_example_write", DecisionClass: proto.DecisionDirection, ToolInput: json.RawMessage(`{"setting":"Its title","action":"set"}`)}
			if d := autonomy.EvaluatePreparedCard(who, own, no, low, approval.Operation{SettingKey: key}); action == "set" && d.Allowed() != wantGo {
				t.Errorf("a tool of its own for %s goes by itself %v (%s), want %v", key, d.Allowed(), d.Reason(), wantGo)
			}
			if wantGo {
				went[key] = true
			} else {
				asked[key] = true
			}
		}
	}
	for _, key := range append(settings.RedLineSettings(), "assistant.delivery.external_deploy_verifiers",
		"assistant.agent_card_supervision", "extension.example", "direction.conv_lead.prompt", "assistant.a_setting_of_next_year") {
		if went[key] || !asked[key] {
			t.Errorf("%s does not ask", key)
		}
	}
	for _, key := range []string{"assistant.task_lessons", "assistant.agent_tasks", "assistant.notes"} {
		if !went[key] {
			t.Errorf("%s asks", key)
		}
	}
	// Autonomous mode is never entered by itself. It may be left while the overall permission tier stays as it is, which only the
	// setter knows: the call as the model wrote it asks.
	for _, value := range []string{settings.OrchestrationAutonomous, settings.OrchestrationGuided} {
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"` + settings.OrchestrationPolicyKey + `","value":"` + value + `"}`)}
		if d := autonomy.EvaluateAgentCard(who, ix, false, no); d.Allowed() {
			t.Errorf("the mode set to %s goes by itself as the model wrote it", value)
		}
		for _, keeps := range []bool{true, false} {
			want := keeps && value == settings.OrchestrationGuided
			if d := autonomy.EvaluatePreparedCard(who, ix, no, low, approval.Operation{SettingKey: settings.OrchestrationPolicyKey, KeepsTier: keeps}); d.Allowed() != want {
				t.Errorf("the mode set to %s, tier kept %v: goes by itself %v (%s)", value, keeps, d.Allowed(), d.Reason())
			}
		}
	}
	// It passes no other setting, and nothing in a batch.
	other := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"set","key":"assistant.agent_card_supervision","value":"x"}`)}
	batch := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.orchestration_policy","value":"guided"}]}`)}
	if autonomy.EvaluatePreparedCard(who, other, no, low, approval.Operation{KeepsTier: true}).Allowed() || autonomy.EvaluatePreparedCard(who, batch, no, low).Allowed() {
		t.Error("a kept tier passed another setting, or a batch")
	}
}

// The tier a change of the mode leaves is the one its writer leaves, for every state that can be stored.
func TestKeepsPermissionTierAsTheWriterDoes(t *testing.T) {
	tiers := []string{"", "default", "acceptEdits", "auto", "bypassPermissions"}
	kept := 0
	for _, tier := range tiers {
		for _, mode := range append(tiers, "plan") {
			for _, policy := range []string{"", settings.OrchestrationGuided, settings.OrchestrationAutonomous} {
				for _, next := range []string{settings.OrchestrationGuided, settings.OrchestrationAutonomous} {
					before := dispatchcap.ResolveGlobalTier(tier, mode, policy)
					at, am, ap := tier, mode, policy
					var reversible, watch *bool
					settings.ReconcileOrchestrationPolicyWrite(next, &at, &am, &ap, &reversible, &watch)
					want := dispatchcap.ResolveGlobalTier(at, am, ap) == before
					if got := settings.KeepsPermissionTier(settings.OrchestrationPolicyKey, "set", json.RawMessage(`"`+next+`"`), tier, mode, policy); got != want {
						t.Errorf("tier %q, mode %q, policy %q set to %s: %v, want %v", tier, mode, policy, next, got, want)
					}
					if tier == "bypassPermissions" && next == settings.OrchestrationGuided && want {
						t.Errorf("full access outlives guided")
					}
					if want {
						kept++
					}
				}
			}
		}
	}
	if kept == 0 || settings.KeepsPermissionTier("assistant.agent_card_supervision", "set", json.RawMessage(`"guided"`), "", "", "") ||
		settings.KeepsPermissionTier(settings.OrchestrationPolicyKey, "reset", nil, "", "", "") || settings.KeepsPermissionTier(settings.OrchestrationPolicyKey, "set", json.RawMessage(`{`), "", "", "") {
		t.Error("another setting, another action or an unreadable value counts as one that keeps the tier")
	}
}

type runtimeChange struct{}

func (runtimeChange) Snapshot() (string, string, json.RawMessage, json.RawMessage) {
	return "example", "base", json.RawMessage(`{"limit":1}`), json.RawMessage(`{"limit":2}`)
}
func (runtimeChange) Commit(context.Context) (string, error) { return "", nil }

// An extension's settings are the owner's in such a turn, the simple ones that go through otherwise as well.
func TestATurnWithOutsideContentAsksForAnExtensionsSettings(t *testing.T) {
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.DecisionOwnerKnows, ToolInput: json.RawMessage(`{"action":"set","key":"extension.example","value":{"limit":2}}`)}
	for _, mode := range []string{settings.OrchestrationAutonomous, settings.OrchestrationGuided} {
		for _, outside := range []bool{true, false} {
			who := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext(mode, "srv", "main").WithRoles(true, false, false, false).WithExternalDataTurn(outside))
			d := autonomy.EvaluatePreparedCard(who, ix, func() bool { return false }, nil, approval.Operation{ExtensionConfig: runtimeChange{}})
			if d.Allowed() == outside {
				t.Errorf("%s, outside=%v: goes by itself %v (%s)", mode, outside, d.Allowed(), d.Reason())
			}
		}
	}
}

// The list of the hard tier is what the tier goes by.
func TestRedLineSettingsAreOfTheHardTier(t *testing.T) {
	for _, key := range settings.RedLineSettings() {
		for _, action := range []string{"set", "add", "remove", "reset", "get"} {
			if settings.SettingRiskTier(key, action, false, true) != settings.Tier3HardRedLine {
				t.Errorf("%s %s is not of the hard tier", action, key)
			}
		}
		if !slices.Contains(settings.RedLineSettings(), settings.BatchConflictGroup(key)) {
			t.Errorf("%s is listed under a name the tier does not look up", key)
		}
	}
}
