package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

// autonomousTurn is a service in autonomous mode with a turn of its main conversation: one a person's app sent on another's behalf
// (outside), or none yet.
func autonomousTurn(t *testing.T, outside bool) (context.Context, *assistant.Service, *viaTestHub) {
	t.Helper()
	return turnWith(t, assistant.Settings{OrchestrationPolicy: settings.OrchestrationAutonomous}, outside)
}

// turnWith is autonomousTurn with the permission settings v.
func turnWith(t *testing.T, v assistant.Settings, outside bool) (context.Context, *assistant.Service, *viaTestHub) {
	t.Helper()
	v.MachineID, v.Main = "server", "main-1"
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	hub := &viaTestHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Name: "Server", Online: true})}
	store := newFleetTestStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, v); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, KB: &knowledge.Options{Dir: t.TempDir()}, Logf: t.Logf})
	if outside {
		if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "main-1", Human: true,
			Params: map[string]any{"client_msg_id": "outside-1", "text": "A caller asks for a change", "via": "voice"}}); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, svc, hub
}

// asksThenKeeps says whether do asked the owner first. The change is not there while the owner has not answered, nor after a no.
func asksThenKeeps(ctx context.Context, t *testing.T, svc *assistant.Service, hub *viaTestHub, what string, do func(), changed func() bool) bool {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
		return false
	case <-ctx.Done():
		t.Fatalf("%s: neither asked nor done", what)
	case card := <-hub.cards:
		if changed() {
			t.Errorf("%s: changed before the owner answered", what)
		}
		no := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("%s: a no: %v", what, err)
		}
		<-done
		if changed() {
			t.Errorf("%s: changed after a no", what)
		}
	}
	return true
}

func TestATurnWithOutsideContentChangesNoSettingOfTheOwners(t *testing.T) {
	for _, outside := range []bool{true, false} {
		// Through the tool, as the assistant does it.
		for _, c := range []struct {
			key, args string
			asks      bool // in a turn with outside content; without it autonomous mode asks only for those in AlwaysOwnersSettings
		}{
			{"assistant.outbound_privacy", `{"action":"set","key":"assistant.outbound_privacy","value":"off"}`, true},
			{"assistant.outbound_identity", `{"action":"set","key":"assistant.outbound_identity","value":"user"}`, true},
			{settings.ExternalDeployVerifiersKey, `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.delivery.external_deploy_verifiers","value":true}]}`, true},
			{"assistant.standing_authorizations", `{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[{"machine_id":"server","directory":"/home/me/project","actions":["push"],"conditions":["none"],"quote":"yes","source":"chat","granted_at":"2026-01-01T00:00:00Z","reversible":true}]}}`, true},
			{"assistant.task_lessons", `{"action":"set","key":"assistant.task_lessons","value":true}`, false},
		} {
			ctx, svc, hub := autonomousTurn(t, outside)
			kept := func() string {
				return toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": c.key}))
			}
			before := kept()
			var said proto.ToolResult
			asked := asksThenKeeps(ctx, t, svc, hub, c.args, func() {
				said = svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(c.args)})
			}, func() bool { return kept() != before })
			if want := c.asks && (outside || slices.Contains(settings.AlwaysOwnersSettings(), c.key)); asked != want {
				t.Errorf("%s, outside=%v: asked %v: %s", c.key, outside, asked, toolText(said))
			}
			if !asked && kept() == before {
				t.Errorf("%s, outside=%v: neither asked nor changed: %s", c.key, outside, toolText(said))
			}
		}
	}
	// Every red-line setting, and some of the tier below, by the entry other parts' cards come through. Each has a turn of its own:
	// past a few like cards in a row the hub refuses the next one without asking (assistant/cardburst).
	for _, key := range append(settings.RedLineSettings(), "urgent_call.rules", "extension.example", "assistant.a_setting_of_next_year") {
		ctx, svc, hub := autonomousTurn(t, true)
		ran := false
		ix := proto.Interaction{ID: "ix_" + key, MachineID: "server", SessionID: "main-1", Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.DecisionOwnerKnows,
			Summary: "Change it", ToolInput: json.RawMessage(`{"action":"set","key":"` + key + `","value":"x"}`), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute).UTC()}
		if !asksThenKeeps(ctx, t, svc, hub, key, func() {
			_, _ = svc.AskPreparedCard(ctx, ix, approval.Operation{Apply: func(context.Context, proto.Resolution) (string, error) { ran = true; return "", nil }})
		}, func() bool { return ran }) {
			t.Errorf("%s: not asked, changed %v", key, ran)
		}
	}
}

// In a turn with outside content the assistant leaves autonomous mode by itself only while that leaves the overall permission tier as
// it is. Under full access it takes the tier down, and with it what goes without a card: the owner is asked, and until they answer
// neither the tier nor the two automatic approvals change.
func TestATurnWithOutsideContentTakesNoPermissionTierDown(t *testing.T) {
	yes := true
	const leave = `{"action":"set","key":"assistant.orchestration_policy","value":"guided"}`
	for _, c := range []struct {
		what string
		v    assistant.Settings
		asks bool
	}{
		{"full access", assistant.Settings{PermissionTier: "bypassPermissions", DefaultPermissionMode: "bypassPermissions", OrchestrationPolicy: settings.OrchestrationAutonomous,
			AutoApproveReversibleSettings: &yes, ParkWatchAutoApprove: &yes}, true},
		{"no tier stored, the old mode is the lowest", assistant.Settings{DefaultPermissionMode: "default", OrchestrationPolicy: settings.OrchestrationAutonomous}, true},
		{"no tier stored, the old mode is full access (downgrades tier once autonomous ends)", assistant.Settings{DefaultPermissionMode: "bypassPermissions", OrchestrationPolicy: settings.OrchestrationAutonomous}, true},
	} {
		ctx, svc, hub := turnWith(t, c.v, true)
		kept := func() string {
			out := ""
			for _, key := range []string{settings.OrchestrationPolicyKey, settings.PermissionTierKey, "assistant.auto_approve_reversible_settings", settings.ParkWatchAutoApproveKey} {
				out += key + "=" + toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": key})) + "\n"
			}
			return out
		}
		before := kept()
		var said proto.ToolResult
		asked := asksThenKeeps(ctx, t, svc, hub, c.what, func() {
			said = svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(leave)})
		}, func() bool { return kept() != before })
		if asked != c.asks {
			t.Errorf("%s: asked %v, want %v: %s", c.what, asked, c.asks, toolText(said))
		}
		if !asked && kept() == before {
			t.Errorf("%s: neither asked nor changed: %s", c.what, toolText(said))
		}
	}
}

// The limits on spending are such settings: one raised, made only a warning or switched off, and the budget of a workflow. The owner is
// asked for these without outside content too (TestTheAssistantNeverWidensItsOwnLimitsByItself).
func TestATurnWithOutsideContentChangesNoSpendingLimit(t *testing.T) {
	limits := spendcap.Default() // the one of the process
	was, limit := limits.Snapshot().Policy, 5.0
	t.Cleanup(func() {
		if err := limits.SetPolicy(was); err != nil {
			t.Errorf("the limit before the test: %v", err)
		}
	})
	for _, outside := range []bool{true, false} {
		for _, c := range []struct{ what, key, value string }{
			{"the limit raised", settings.SpendingCapSettingToolKey, `{"enabled":true,"action":"stop","daily":{"max_cost_usd":500}}`},
			{"the limit made a warning", settings.SpendingCapSettingToolKey, `{"enabled":true,"action":"warn_only","daily":{"max_cost_usd":5}}`},
			{"the limit switched off", settings.SpendingCapSettingToolKey, `{"enabled":false,"daily":{"max_cost_usd":5}}`},
			{"a workflow's budget raised", settings.WorkflowBudgetSettingToolKey, `{"max_cost_usd":500}`},
		} {
			ctx, svc, hub := autonomousTurn(t, outside)
			budget := func() string {
				return toolText(callSettingsTool(ctx, svc, "main-1", map[string]string{"action": "get", "key": settings.WorkflowBudgetSettingToolKey}))
			}
			_ = budget() // what the service reads at its first use is read
			if err := limits.SetPolicy(assistantwire.SpendingCapPolicy{Enabled: true, Action: "stop", Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: &limit}}); err != nil {
				t.Fatal(err)
			}
			kept := func() string {
				policy, err := json.Marshal(limits.Snapshot().Policy)
				if err != nil {
					t.Error(err)
				}
				return string(policy) + budget()
			}
			before := kept()
			var said proto.ToolResult
			asked := asksThenKeeps(ctx, t, svc, hub, c.what, func() {
				said = svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
					Arguments: json.RawMessage(`{"action":"set","key":"` + c.key + `","value":` + c.value + `}`)})
			}, func() bool { return kept() != before })
			if !asked {
				t.Errorf("%s, outside=%v: not asked: %s", c.what, outside, toolText(said))
			}
		}
	}
}
