package pluginkit

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type ownExtra struct {
	ThingExtra
	Avatar string `json:"avatar,omitempty"`
}

func TestInboxThingShape(t *testing.T) {
	th := InboxThing[ownExtra]{Thread: "repo#1", Kind: "review", Last: "3", Rules: "r",
		Extra: &ownExtra{ThingExtra: ThingExtra{RuleTier: TierFYI}, Avatar: "a.png"}}
	raw, _ := json.Marshal(th)
	for _, want := range []string{`"thread":"repo#1"`, `"rules":"r"`, `"extra":{"rule_tier":"fyi","avatar":"a.png"}`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("%s has no %s", raw, want)
		}
	}
	for _, tier := range []Tier{TierAction, TierFYI, TierNoise} {
		if !tier.Known() {
			t.Fatalf("%s unknown", tier)
		}
	}
	if Tier("").Known() || Tier("urgent").Known() {
		t.Fatal("only the hub's three tiers")
	}
}

func TestTriageRules(t *testing.T) {
	for config, want := range map[string]string{
		``:                        "",
		`null`:                    "",
		`{}`:                      "",
		`{"triage_rules": "   "}`: "",
		`{"triage_rules": " 机器人都是噪音 "}`:      "机器人都是噪音",
		`{"triage_rules": "一\\n二"}`:          "一\n二",
		`{"triage_rules": 3, "other": true}`: "",
	} {
		if got := TriageRules([]byte(config)); got != want {
			t.Errorf("%s: %q, want %q", config, got, want)
		}
	}
	long, _ := json.Marshal(map[string]string{"triage_rules": strings.Repeat("长", TriageRulesMost+10)})
	if got := TriageRules(long); len([]rune(got)) != TriageRulesMost {
		t.Fatalf("clipped to %d", len([]rune(got)))
	}
	things := []InboxThing[ThingExtra]{{Thread: "a"}, {Thread: "b"}}
	StampRules(things, "规则")
	if things[0].Rules != "规则" || things[1].Rules != "规则" {
		t.Fatalf("stamped %+v", things)
	}
}

func manifestWith(t *testing.T, caps []string, rules map[string]any) []byte {
	t.Helper()
	props := map[string]any{"other": map[string]any{"type": "boolean"}}
	if rules != nil {
		props[TriageRulesSetting] = rules
	}
	raw, _ := json.Marshal(map[string]any{
		"contributes":   map[string]any{"connectors": []any{map[string]any{"id": "src", "capabilities": caps}}},
		"configuration": map[string]any{"type": "object", "properties": props},
	})
	return raw
}

func TestCheckManifest(t *testing.T) {
	standard := TriageRulesProperty("示例来源", "机器人发的都算噪音")
	if d := standard["description"].(string); !strings.Contains(d, "示例来源的条目") || !strings.Contains(d, `\n 换行`) {
		t.Fatalf("description = %s", d)
	}
	m, err := CheckManifest(manifestWith(t, []string{"status", "inbox"}, standard))
	if err != nil || len(m.Connectors) != 1 || m.Fallback("src") {
		t.Fatalf("%+v %v", m, err)
	}
	if m, err := CheckManifest(manifestWith(t, []string{"inbox", "fallback"}, standard)); err != nil || !m.Fallback("src") {
		t.Fatalf("fallback: %+v %v", m, err)
	}
	if m, err := CheckManifest(manifestWith(t, []string{"status", "tools"}, nil)); err != nil || len(m.Connectors) != 0 {
		t.Fatalf("no inbox needs no rules: %+v %v", m, err)
	}
	for name, c := range map[string]struct {
		caps  []string
		rules map[string]any
		want  string
	}{
		"no rules":           {[]string{"inbox"}, nil, "need triage_rules, a string"},
		"not a string":       {[]string{"inbox"}, map[string]any{"type": "integer"}, "need triage_rules, a string"},
		"fallback, no inbox": {[]string{"tools", "fallback"}, nil, "without inbox"},
	} {
		if _, err := CheckManifest(manifestWith(t, c.caps, c.rules)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The hub takes any string; the standard look is CheckStandardSettings'.
	plain := map[string]any{"type": "string"}
	if _, err := CheckManifest(manifestWith(t, []string{"inbox"}, plain)); err != nil {
		t.Fatalf("a plain string: %v", err)
	}
	if err := CheckStandardSettings(manifestWith(t, []string{"inbox"}, standard)); err != nil {
		t.Fatalf("the standard setting: %v", err)
	}
	if err := CheckStandardSettings(manifestWith(t, []string{"tools"}, nil)); err != nil {
		t.Fatalf("no setting, nothing to look like: %v", err)
	}
	for name, c := range map[string]struct {
		rules map[string]any
		want  string
	}{
		"plain":         {plain, "title"},
		"another title": {map[string]any{"type": "string", "title": "规则", "maxLength": 10, "description": "d"}, "title"},
		"too long":      {map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": 9000, "description": "d"}, "maxLength"},
		"no maxLength":  {map[string]any{"type": "string", "title": TriageRulesTitle, "description": "d"}, "maxLength"},
		"no words":      {map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": 10}, "description"},
	} {
		if err := CheckStandardSettings(manifestWith(t, []string{"inbox"}, c.rules)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckThings(t *testing.T) {
	good := []InboxThing[ThingExtra]{
		{Thread: "a", Rules: "r", Extra: &ThingExtra{RuleTier: TierAction}},
		{Thread: "b", Rules: "r", Extra: &ThingExtra{RuleTier: TierNoise}},
	}
	if err := CheckThings(good, "r", true); err != nil {
		t.Fatal(err)
	}
	answer, _ := json.Marshal(map[string]any{"things": good})
	if err := CheckThings(json.RawMessage(answer), "r", true); err != nil {
		t.Fatalf("collect's answer as JSON: %v", err)
	}
	batch := json.RawMessage(`[{"thread":"c","rules":"r","group":{"batch":"c@1","new":["1"]}}]`)
	if err := CheckThings(batch, "r", true); err != nil {
		t.Fatalf("a batch needs no tier: %v", err)
	}
	for name, c := range map[string]struct {
		things   any
		rules    string
		fallback bool
		want     string
	}{
		"rules missing": {[]InboxThing[ThingExtra]{{Thread: "a"}}, "r", false, "no rules"},
		"other rules":   {[]InboxThing[ThingExtra]{{Thread: "a", Rules: "x"}}, "r", false, "not the ones set"},
		"rules unset":   {[]InboxThing[ThingExtra]{{Thread: "a", Rules: "x"}}, "", false, "none are set"},
		"no tier":       {[]InboxThing[ThingExtra]{{Thread: "a"}}, "", true, "extra.rule_tier"},
		"a wrong tier":  {[]InboxThing[ThingExtra]{{Thread: "a", Extra: &ThingExtra{RuleTier: "urgent"}}}, "", true, `"urgent"`},
	} {
		if err := CheckThings(c.things, c.rules, c.fallback); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "a"}}, "", false); err != nil {
		t.Fatalf("no rules, no fallback: %v", err)
	}
	// A tier its rules decided counts as the fallback too (the hub takes either); a wrong rule_tier beside it does not.
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "a", Tier: TierNoise}}, "", true); err != nil {
		t.Fatalf("a rules' tier: %v", err)
	}
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "a", Tier: TierNoise, Extra: &ThingExtra{RuleTier: "urgent"}}}, "", true); err == nil {
		t.Fatal("a wrong rule_tier beside a tier")
	}
}

func TestInboxChanged(t *testing.T) {
	var out bytes.Buffer
	h := &Hub{w: &out}
	if err := h.InboxChanged("src"); err != nil {
		t.Fatal(err)
	}
	if err := h.InboxChanged(""); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || lines[0] != `{"event":"connector.changed","params":{"contribution":"src","scope":"inbox"}}` ||
		lines[1] != `{"event":"connector.changed","params":{"scope":"inbox"}}` {
		t.Fatalf("events:\n%s", out.String())
	}
}

func TestCheckManifestEdgeCases(t *testing.T) {
	// Malformed JSON triggers readInboxManifest error.
	if _, err := CheckManifest([]byte(`{invalid`)); err == nil || !strings.Contains(err.Error(), "manifest:") {
		t.Fatalf("malformed manifest: %v", err)
	}

	// Non-object triage_rules property fails unmarshal check.
	nonObjectProp := []byte(`{
		"contributes": {"connectors": [{"id": "src", "capabilities": ["inbox"]}]},
		"configuration": {"properties": {"triage_rules": 123}}
	}`)
	if _, err := CheckManifest(nonObjectProp); err == nil || !strings.Contains(err.Error(), "need triage_rules, a string") {
		t.Fatalf("non-object triage_rules: %v", err)
	}

	// Multiple connectors: one valid inbox+fallback, one tools-only, one invalid fallback-without-inbox.
	multi := []byte(`{
		"contributes": {"connectors": [
			{"id": "tools-only", "capabilities": ["tools"]},
			{"id": "mail", "capabilities": ["inbox", "fallback"]},
			{"id": "broken", "capabilities": ["fallback"]}
		]},
		"configuration": {"properties": {"triage_rules": {"type": "string"}}}
	}`)
	m, err := CheckManifest(multi)
	if err == nil || !strings.Contains(err.Error(), "connector broken declares fallback without inbox") {
		t.Fatalf("multi connector error = %v", err)
	}
	if len(m.Connectors) != 1 || m.Connectors[0].ID != "mail" || !m.Fallback("mail") {
		t.Fatalf("unexpected parsed InboxManifest: %+v", m)
	}
	if m.Fallback("tools-only") || m.Fallback("nonexistent") {
		t.Errorf("Fallback should be false for connectors without fallback")
	}
}

func TestCheckStandardSettingsEdgeCases(t *testing.T) {
	if err := CheckStandardSettings([]byte(`{bad`)); err == nil || !strings.Contains(err.Error(), "manifest:") {
		t.Fatalf("malformed manifest: %v", err)
	}

	nonObjectProp := []byte(`{"configuration": {"properties": {"triage_rules": 42}}}`)
	if err := CheckStandardSettings(nonObjectProp); err == nil || !strings.Contains(err.Error(), "a string") {
		t.Fatalf("non-object property: %v", err)
	}

	for name, tc := range map[string]struct {
		rules map[string]any
		want  string // empty means valid
	}{
		"min valid maxLength": {
			rules: map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": 1, "description": "desc"},
			want:  "",
		},
		"max valid maxLength": {
			rules: map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": TriageRulesMost, "description": "desc"},
			want:  "",
		},
		"wrong type": {
			rules: map[string]any{"type": "integer", "title": TriageRulesTitle, "maxLength": 100, "description": "desc"},
			want:  "a string",
		},
		"zero maxLength": {
			rules: map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": 0, "description": "desc"},
			want:  "maxLength",
		},
		"negative maxLength": {
			rules: map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": -5, "description": "desc"},
			want:  "maxLength",
		},
		"whitespace description": {
			rules: map[string]any{"type": "string", "title": TriageRulesTitle, "maxLength": 100, "description": " \t\n "},
			want:  "description",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckStandardSettings(manifestWith(t, []string{"inbox"}, tc.rules))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}

	// Multiple simultaneous violations are all joined.
	allBad := map[string]any{"type": "boolean", "title": "wrong", "maxLength": 0, "description": " "}
	err := CheckStandardSettings(manifestWith(t, []string{"inbox"}, allBad))
	for _, want := range []string{"a string", "title", "maxLength", "description"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("joined error %v missing %q", err, want)
		}
	}
}

func TestCheckThingsEdgeCases(t *testing.T) {
	// []byte input (both bare array and {"things": ...} wrapper).
	if err := CheckThings([]byte(`[{"thread":"t1","rules":"r","extra":{"rule_tier":"fyi"}}]`), "r", true); err != nil {
		t.Fatalf("[]byte array: %v", err)
	}
	if err := CheckThings([]byte(`{"things":[{"thread":"t1","rules":"r","extra":{"rule_tier":"action"}}]}`), "r", true); err != nil {
		t.Fatalf("[]byte wrapped: %v", err)
	}

	// Unmarshalable Go value fails in json.Marshal.
	if err := CheckThings(make(chan int), "", false); err == nil {
		t.Fatal("expected marshal error for chan")
	}

	// Malformed JSON and non-array objects without things return a things: error.
	for name, raw := range map[string][]byte{
		"malformed json":     []byte(`{broken`),
		"object without key": []byte(`{"other":[]}`),
		"string literal":     []byte(`"not-a-list"`),
	} {
		if err := CheckThings(raw, "", false); err == nil || !strings.Contains(err.Error(), "things:") {
			t.Errorf("%s: err = %v, want things: error", name, err)
		}
	}

	// Exact TriageRulesMost multibyte runes pass; TriageRulesMost+1 fails.
	exactRules := strings.Repeat("规", TriageRulesMost)
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "t1", Rules: exactRules}}, exactRules, false); err != nil {
		t.Fatalf("exact max runes failed: %v", err)
	}
	tooLongRules := strings.Repeat("规", TriageRulesMost+1)
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "t1", Rules: tooLongRules}}, tooLongRules, false); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("overlong rules: %v", err)
	}

	// Explicit "group": null is NOT a batch and still requires a rule_tier under fallback=true.
	nullGroup := []byte(`[{"thread":"t1","group":null}]`)
	if err := CheckThings(nullGroup, "", true); err == nil || !strings.Contains(err.Error(), "extra.rule_tier") {
		t.Fatalf("null group should require rule_tier: %v", err)
	}

	// Extra present without rule_tier reports (none).
	emptyExtra := []byte(`[{"thread":"t1","extra":{}}]`)
	if err := CheckThings(emptyExtra, "", true); err == nil || !strings.Contains(err.Error(), "(none)") {
		t.Fatalf("empty extra should report (none): %v", err)
	}

	// Known tier alongside valid rule_tier passes; unknown tier without rule_tier fails.
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "t1", Tier: TierFYI, Extra: &ThingExtra{RuleTier: TierAction}}}, "", true); err != nil {
		t.Fatalf("known tier + valid rule_tier: %v", err)
	}
	if err := CheckThings([]InboxThing[ThingExtra]{{Thread: "t1", Tier: Tier("invalid")}}, "", true); err == nil || !strings.Contains(err.Error(), "(none)") {
		t.Fatalf("unknown tier without rule_tier: %v", err)
	}
}
