package settings_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

const standingKey = "assistant.standing_authorizations"

// In autonomous mode the main conversation, with nothing from outside in its turn, still changes none of these settings by itself,
// whichever way the change is asked. Only standing authorizations taken away go by themselves, and only where somebody read the
// value: the tool that checked it, or the gate itself in a call still to be made.
func TestSettingsTheOwnerAlwaysConfirms(t *testing.T) {
	who := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext(settings.OrchestrationAutonomous, "srv", "main").WithRoles(true, false, false, false))
	no, low := func() bool { return false }, func(string) string { return "low" }
	card := func(input string) proto.Interaction {
		return proto.Interaction{Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.DecisionDirection, ToolInput: json.RawMessage(input)}
	}
	batch := func(items ...string) string {
		return `{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},` + strings.Join(items, ",") + `]}`
	}
	const (
		less   = `{"action":"set","key":"` + standingKey + `","value":{"revision":1,"authorizations":[{"id":"sa_1"}]}}`
		more   = `{"action":"set","key":"` + standingKey + `","value":{"revision":1,"authorizations":[{"id":"sa_1"},{"actions":["push"]}]}}`
		budget = `{"action":"set","key":"assistant.workflow_budget","value":{"max_cost_usd":5}}`
	)
	gates := func(input string, op ...approval.Operation) map[string]bool {
		return map[string]bool{
			"prepared": autonomy.EvaluatePreparedCard(who, card(input), no, low, op...).Allowed(),
			"hub":      autonomy.EvaluateHubCard(who, card(input), false, no).Allowed(),
			"agent":    autonomy.EvaluateAgentCard(who, card(input), false, no).Allowed(),
		}
	}
	for _, key := range settings.AlwaysOwnersSettings() {
		if !slices.Contains(settings.RedLineSettings(), key) {
			t.Errorf("%s is not a red-line setting", key)
		}
		for _, action := range []string{"set", "add", "remove", "reset", ""} {
			for _, name := range []string{key, strings.ToUpper(key), " " + key + " "} {
				item := fmt.Sprintf(`{"action":%q,"key":%q,"value":{"revision":1}}`, action, name)
				for _, input := range []string{item, batch(item)} {
					for gate, allowed := range gates(input) {
						if allowed {
							t.Errorf("%s: %s goes by itself", gate, input)
						}
					}
				}
			}
		}
		if got := gates(fmt.Sprintf(`{"action":"get","key":%q}`, key)); !got["prepared"] {
			t.Errorf("reading %s asks", key)
		}
		own := proto.Interaction{Kind: proto.IxPermission, ToolName: "workspace_example_write", DecisionClass: proto.DecisionDirection, ToolInput: json.RawMessage(`{"setting":"Its title","action":"set"}`)}
		if autonomy.EvaluatePreparedCard(who, own, no, low, approval.Operation{SettingKey: key}).Allowed() {
			t.Errorf("a tool of its own for %s goes by itself", key)
		}
	}
	narrows := approval.Operation{SettingKey: standingKey, NarrowsStanding: true}
	for _, c := range []struct {
		name, input            string
		op                     []approval.Operation
		prepared, agent, onHub bool
	}{
		{"taken away, as its setter checked it", less, []approval.Operation{narrows}, true, true, false},
		{"taken away, checked by nobody", less, nil, false, true, false},
		{"added", more, []approval.Operation{{SettingKey: standingKey}}, false, false, false},
		{"taken away among others", batch(less), []approval.Operation{narrows}, true, true, false},
		{"taken away with a budget", batch(less, budget), []approval.Operation{narrows}, false, false, false},
		{"a budget, said to narrow", budget, []approval.Operation{narrows}, false, false, false},
	} {
		got := gates(c.input, c.op...)
		if want := map[string]bool{"prepared": c.prepared, "agent": c.agent, "hub": c.onHub}; got["prepared"] != want["prepared"] || got["agent"] != want["agent"] || got["hub"] != want["hub"] {
			t.Errorf("%s: goes by itself %v, want %v", c.name, got, want)
		}
	}
}

// A value narrows the standing authorizations when each one in it is named by an id, and it brings back nothing withdrawn, however the
// names of its fields are written; one that does not say so in full does not.
func TestNarrowingIsOnlyTakingAway(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		want, fields := true, []string{`"revision":1`}
		named := func(name string) string { // encoding/json reads a field's name in any case
			return rapid.SampledFrom([]string{name, strings.ToUpper(name), strings.ToUpper(name[:1]) + name[1:]}).Draw(t, "written as")
		}
		if rapid.IntRange(0, 9).Draw(t, "authorizations left out") == 0 {
			want = false
		} else {
			grants := make([]string, rapid.IntRange(0, 4).Draw(t, "grants"))
			for i := range grants {
				id := rapid.SampledFrom([]string{`"sa_1"`, `"sa_2"`, `"sa_3"`, `""`, `" "`, `null`, "none"}).Draw(t, "id")
				grants[i] = `{"actions":["push"]}`
				if id != "none" {
					grants[i] = `{"` + named("id") + `":` + id + `,"actions":["push"]}`
				}
				want = want && strings.HasPrefix(id, `"sa_`)
			}
			fields = append(fields, `"`+named("authorizations")+`":[`+strings.Join(grants, ",")+`]`)
		}
		switch rapid.SampledFrom([]string{"", "", "false", "true"}).Draw(t, "clear") {
		case "true":
			fields, want = append(fields, `"`+named("clear_revoked_scopes")+`":true`), false
		case "false":
			fields = append(fields, `"clear_revoked_scopes":false`)
		}
		switch rapid.SampledFrom([]string{"", "", "[]", "[{}]"}).Draw(t, "withdrawn ones forgotten") {
		case "[{}]":
			fields, want = append(fields, `"`+named("remove_revoked_scopes")+`":[{"machine_id":"server"}]`), false
		case "[]":
			fields = append(fields, `"remove_revoked_scopes":[]`)
		}
		value := json.RawMessage(`{` + strings.Join(rapid.Permutation(fields).Draw(t, "order"), ",") + `}`)
		if got := settings.NarrowsStandingAuthorizations(standingKey, "set", value); got != want {
			t.Fatalf("%s narrows: %v, want %v", value, got, want)
		}
		for _, other := range []struct{ key, action string }{{standingKey, "add"}, {standingKey, ""}, {settings.SpendingCapSettingToolKey, "set"}, {settings.WorkflowBudgetSettingToolKey, "set"}} {
			if settings.NarrowsStandingAuthorizations(other.key, other.action, value) {
				t.Fatalf("%s %s narrows", other.action, other.key)
			}
		}
	})
	for _, value := range []string{``, `null`, `[]`, `{}`, `{"authorizations":null}`, `{"authorizations":[{"id":1}]}`, `{"authorizations":[`} {
		if settings.NarrowsStandingAuthorizations(standingKey, "set", json.RawMessage(value)) {
			t.Errorf("%q narrows", value)
		}
	}
}
