package agy_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func yamlEntriesToMap(entries []agy.YAMLEntry) map[string]any {
	out := make(map[string]any, len(entries))
	for _, e := range entries {
		out[e.Key()] = e.Value()
	}
	return out
}

func TestAgyLegacyPermissionModeWritesNativeAuto(t *testing.T) {
	initial := []byte(`{"agentMode":"bypassPermissions","toolPermission":"always-proceed","custom":{"keep":true}}`)
	data, err := agy.EditAgySettingJSON("settings.json", initial, "agentMode", "bypassPermissions", nil)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["agentMode"] != "auto" || got["toolPermission"] != "always-proceed" || got["custom"].(map[string]any)["keep"] != true {
		t.Fatalf("unexpected native settings: %s", data)
	}
	settings, err := agy.BuildAgySettings("settings.json", data, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range settings {
		if setting.Key() == "agentMode" && (slices.Contains(setting.Options(), "bypassPermissions") || setting.Value() != "auto") {
			t.Fatalf("unsupported native mode offered: key=%q options=%v value=%v", setting.Key(), setting.Options(), setting.Value())
		}
	}
}

func TestAgySettingsReadWrite(t *testing.T) {
	var data []byte
	list, err := agy.BuildAgySettings("settings.json", data, nil, false)
	if err != nil {
		t.Fatalf("BuildAgySettings empty: %v", err)
	}
	if len(list) == 0 {
		t.Fatal("expected agy settings list")
	}

	if data, err = agy.EditAgySettingJSON("settings.json", data, "agentMode", "auto", nil); err != nil {
		t.Fatalf("EditAgySettingJSON agentMode: %v", err)
	}
	if data, err = agy.EditAgySettingJSON("settings.json", data, "toolPermission", "always-proceed", nil); err != nil {
		t.Fatalf("EditAgySettingJSON toolPermission: %v", err)
	}
	if data, err = agy.EditAgySettingJSON("settings.json", data, "showFeedbackSurvey", false, nil); err != nil {
		t.Fatalf("EditAgySettingJSON showFeedbackSurvey: %v", err)
	}
	if _, err := agy.EditAgySettingJSON("settings.json", data, "agentMode", "invalid-mode", nil); err == nil {
		t.Fatal("expected invalid enum error for agentMode")
	}

	list, err = agy.BuildAgySettings("settings.json", data, nil, false)
	if err != nil {
		t.Fatalf("BuildAgySettings after set: %v", err)
	}
	got := map[string]any{}
	for _, s := range list {
		got[s.Key()] = s.Value()
	}
	if got["agentMode"] != "auto" || got["toolPermission"] != "always-proceed" || got["showFeedbackSurvey"] != false {
		t.Fatalf("unexpected agy settings values: %#v", got)
	}

	// Resetting a key to nil removes it while keeping others.
	if data, err = agy.EditAgySettingJSON("settings.json", data, "agentMode", nil, nil); err != nil {
		t.Fatalf("EditAgySettingJSON reset: %v", err)
	}
	list, err = agy.BuildAgySettings("settings.json", data, nil, false)
	if err != nil {
		t.Fatalf("BuildAgySettings after reset: %v", err)
	}
	for _, s := range list {
		if s.Key() == "agentMode" && s.Value() != nil {
			t.Fatalf("expected agentMode nil after reset, got %#v", s.Value())
		}
	}
}

func TestAgySettingsCatalogAndOrchestratorCleanup(t *testing.T) {
	catalog := []proto.AgentModel{
		{ID: "future-model", Name: "Future Model"},
		{ID: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)"},
	}
	data, err := agy.EditAgySettingJSON("settings.json", nil, "model", "existing-model", catalog)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := agy.BuildAgySettings("settings.json", data, catalog, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settings {
		if s.Key() == "model" {
			opts := s.Options()
			if s.Type() != "enum" || len(opts) != 3 || opts[0] != "Future Model" || opts[2] != "existing-model" || s.Default() != "" {
				t.Fatalf("native model options: type=%q opts=%v default=%v", s.Type(), opts, s.Default())
			}
		}
		if s.Key() == "orchestrator.planner" && slices.Contains(s.Options(), "Orchestrator (Neon)") {
			t.Fatalf("orchestrator role offered orchestrator model: %v", s.Options())
		}
	}
	if _, err := agy.EditAgySettingJSON("settings.json", data, "orchestrator.planner", "gemini-pro-orchestrator-neon", catalog); err == nil {
		t.Fatal("expected recursive orchestrator rejection")
	}
	data, err = agy.EditAgySettingJSON("settings.json", data, "orchestrator.planner", "future-model", catalog)
	if err != nil {
		t.Fatal(err)
	}
	data, err = agy.EditAgySettingJSON("settings.json", data, "orchestrator.planner", "", catalog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"orchestrator"`) {
		t.Fatalf("empty orchestrator object was not removed: %s", data)
	}
}

func TestOmpSettingsReadWritePreservesUnrelatedYAML(t *testing.T) {
	raw := []byte(`modelRoles:
  default: google-antigravity/gemini-4-argon:high
  fast: gemini-3.8-flash
symbolPreset: unicode
theme:
  dark: titanium
defaultThinkingLevel: auto
computer:
  enabled: true
`)
	list := agy.BuildOmpSettings(string(raw))
	got := map[string]any{}
	for _, s := range list {
		got[s.Key()] = s.Value()
	}
	if got["modelRoles.default"] != "google-antigravity/gemini-4-argon:high" {
		t.Fatalf("expected modelRoles.default, got %#v", got["modelRoles.default"])
	}
	if got["defaultThinkingLevel"] != "auto" {
		t.Fatalf("expected defaultThinkingLevel=auto, got %#v", got["defaultThinkingLevel"])
	}
	if got["computer.enabled"] != true {
		t.Fatalf("expected computer.enabled=true, got %#v", got["computer.enabled"])
	}

	var err error
	if raw, err = agy.EditOmpSettingYAML(raw, "defaultThinkingLevel", "high"); err != nil {
		t.Fatalf("EditOmpSettingYAML defaultThinkingLevel: %v", err)
	}
	if raw, err = agy.EditOmpSettingYAML(raw, "modelRoles.default", "claude-opus-5-5"); err != nil {
		t.Fatalf("EditOmpSettingYAML modelRoles.default: %v", err)
	}
	if raw, err = agy.EditOmpSettingYAML(raw, "computer.enabled", false); err != nil {
		t.Fatalf("EditOmpSettingYAML computer.enabled: %v", err)
	}
	if raw, err = agy.EditOmpSettingYAML(raw, "autolearn.enabled", true); err != nil {
		t.Fatalf("EditOmpSettingYAML autolearn.enabled: %v", err)
	}

	list = agy.BuildOmpSettings(string(raw))
	got = map[string]any{}
	for _, s := range list {
		got[s.Key()] = s.Value()
	}
	if got["defaultThinkingLevel"] != "high" || got["modelRoles.default"] != "claude-opus-5-5" || got["computer.enabled"] != false || got["autolearn.enabled"] != true {
		t.Fatalf("unexpected updated omp settings: %#v", got)
	}

	text := string(raw)
	for _, keep := range []string{"fast: gemini-3.8-flash", "symbolPreset: unicode", "dark: titanium"} {
		if !strings.Contains(text, keep) {
			t.Fatalf("expected %q preserved in config.yml:\n%s", keep, text)
		}
	}
}

func TestOmpYAMLCommentedHeaderAndWideIndent(t *testing.T) {
	in := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: titanium\n    light: paper\n"
	v := yamlEntriesToMap(agy.YAMLSimpleParse(in))
	if v["computer.enabled"] != true || v["theme.dark"] != "titanium" || v["theme.light"] != "paper" {
		t.Fatalf("%#v", v)
	}
	got := agy.YAMLSimpleSet(in, "computer.enabled", false)
	if want := "computer: # desktop control\n  enabled: false\ntheme:\n    dark: titanium\n    light: paper\n"; got != want {
		t.Fatalf("a commented header is the section, not a reason to add a second one:\ngot\n%s\nwant\n%s", got, want)
	}
	got = agy.YAMLSimpleSet(in, "theme.dark", "carbon")
	if want := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: carbon\n    light: paper\n"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	got = agy.YAMLSimpleSet(in, "theme.contrast", "high")
	if want := "computer: # desktop control\n  enabled: true # on\ntheme:\n    dark: titanium\n    light: paper\n    contrast: high\n"; got != want {
		t.Fatalf("a new key follows the section's indent:\ngot\n%s\nwant\n%s", got, want)
	}
	if n := strings.Count(agy.YAMLSimpleSet(in, "computer.enabled", true), "computer:"); n != 1 {
		t.Fatalf("duplicate computer: section (%d)", n)
	}
}

func TestOmpYAMLQuotedCommentsEscapesAndRoundTrip(t *testing.T) {
	in := strings.Join([]string{
		"modelRoles:",
		`  default: "google/gemini #1" # trailing note`,
		`  single: 'it''s #2' # single quoted`,
		`  escaped: "a\"b\\c\/d\te"`,
		"",
	}, "\n")
	parsed := yamlEntriesToMap(agy.YAMLSimpleParse(in))
	if parsed["modelRoles.default"] != "google/gemini #1" {
		t.Fatalf("quoted hash truncated: got %#v", parsed["modelRoles.default"])
	}
	if parsed["modelRoles.single"] != "it's #2" {
		t.Fatalf("single-quoted escape/hash failed: got %#v", parsed["modelRoles.single"])
	}
	if parsed["modelRoles.escaped"] != "a\"b\\c/d\te" {
		t.Fatalf("double-quoted escapes failed: got %#v", parsed["modelRoles.escaped"])
	}

	// Round-trip values that require quoting/escaping across multiple saves.
	for _, want := range []string{
		"provider/model #1",
		`model "quoted" \ path`,
		"true",
		"false",
		"null",
		"~",
	} {
		text := agy.YAMLSimpleSet("", "modelRoles.default", want)
		got := yamlEntriesToMap(agy.YAMLSimpleParse(text))["modelRoles.default"]
		if got != want {
			t.Fatalf("round-trip %q failed: serialized=%q parsed=%#v", want, text, got)
		}
		// A second save of the parsed value must stay identical (no double-escaping).
		text2 := agy.YAMLSimpleSet(text, "modelRoles.default", got)
		if text2 != text {
			t.Fatalf("second round-trip drifted for %q:\nfirst:\n%s\nsecond:\n%s", want, text, text2)
		}
	}
}

func TestOmpYAMLEmptyFlowMappingAndCRLF(t *testing.T) {
	in := "computer: {} # empty\r\ndefaultThinkingLevel: auto\r\n"
	got := agy.YAMLSimpleSet(in, "computer.enabled", true)
	if strings.Count(got, "computer:") != 1 {
		t.Fatalf("expected single computer section, got:\n%q", got)
	}
	if !strings.Contains(got, "\r\n") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\r") || strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatalf("expected consistent CRLF line endings, got:\n%q", got)
	}
	if v := yamlEntriesToMap(agy.YAMLSimpleParse(got)); v["computer.enabled"] != true || v["defaultThinkingLevel"] != "auto" {
		t.Fatalf("unexpected parse after expanding flow mapping: %#v", v)
	}
	// Removing from an empty flow mapping should not add a duplicate section.
	removed := agy.YAMLSimpleSet("computer: {}\n", "computer.enabled", nil)
	if strings.Count(removed, "computer:") != 1 {
		t.Fatalf("expected single computer line after remove, got:\n%q", removed)
	}

	// Tab-indented child lines must not be overwritten as top-level keys.
	tabbed := "outer:\n\tdefaultThinkingLevel: low\n"
	updated := agy.YAMLSimpleSet(tabbed, "defaultThinkingLevel", "high")
	if !strings.Contains(updated, "\tdefaultThinkingLevel: low\n") || !strings.Contains(updated, "\ndefaultThinkingLevel: high\n") {
		t.Fatalf("tab-indented line treated as top-level key:\n%q", updated)
	}
}

func TestAgySettingsUTF8BOM(t *testing.T) {
	bom := "\xef\xbb\xbf"

	// BOM-prefixed JSON object should parse and edit cleanly.
	raw := []byte(bom + `{"agentMode":"auto","custom":{"keep":true}}`)
	list, err := agy.BuildAgySettings("settings.json", raw, nil, false)
	if err != nil {
		t.Fatalf("BuildAgySettings with BOM: %v", err)
	}
	got := map[string]any{}
	for _, s := range list {
		got[s.Key()] = s.Value()
	}
	if got["agentMode"] != "auto" {
		t.Fatalf("expected agentMode=auto, got %#v", got["agentMode"])
	}

	edited, err := agy.EditAgySettingJSON("settings.json", raw, "toolPermission", "always-proceed", nil)
	if err != nil {
		t.Fatalf("EditAgySettingJSON with BOM: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(edited, &out); err != nil {
		t.Fatalf("unmarshal edited BOM settings: %v", err)
	}
	if out["agentMode"] != "auto" || out["toolPermission"] != "always-proceed" || out["custom"].(map[string]any)["keep"] != true {
		t.Fatalf("unexpected edited BOM settings: %s", edited)
	}

	// BOM-only, BOM+whitespace, and BOM+null documents should behave like empty settings.
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"bom-only", []byte(bom)},
		{"bom-whitespace", []byte(bom + " \t\r\n")},
		{"bom-null", []byte(bom + "null\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := agy.BuildAgySettings("settings.json", tc.data, nil, false); err != nil {
				t.Fatalf("BuildAgySettings(%s): %v", tc.name, err)
			}
			updated, err := agy.EditAgySettingJSON("settings.json", tc.data, "agentMode", "plan", nil)
			if err != nil {
				t.Fatalf("EditAgySettingJSON(%s): %v", tc.name, err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(updated, &decoded); err != nil {
				t.Fatalf("unmarshal(%s): %v", tc.name, err)
			}
			if decoded["agentMode"] != "plan" {
				t.Fatalf("got %#v, want plan", decoded["agentMode"])
			}
		})
	}
}

func TestOmpSettingsUTF8BOM(t *testing.T) {
	bom := "\xef\xbb\xbf"

	// Top-level key on line 0 behind a UTF-8 BOM.
	topYAML := bom + "defaultThinkingLevel: high\nhideThinkingBlock: true\n"
	parsed := yamlEntriesToMap(agy.YAMLSimpleParse(topYAML))
	if parsed["defaultThinkingLevel"] != "high" || parsed["hideThinkingBlock"] != true {
		t.Fatalf("YAMLSimpleParse missed BOM-prefixed top-level key: %#v", parsed)
	}
	list := agy.BuildOmpSettings(topYAML)
	got := map[string]any{}
	for _, s := range list {
		got[s.Key()] = s.Value()
	}
	if got["defaultThinkingLevel"] != "high" {
		t.Fatalf("BuildOmpSettings missed BOM-prefixed defaultThinkingLevel: %#v", got["defaultThinkingLevel"])
	}
	updated, err := agy.EditOmpSettingYAML([]byte(topYAML), "defaultThinkingLevel", "low")
	if err != nil {
		t.Fatalf("EditOmpSettingYAML top-level with BOM: %v", err)
	}
	if strings.Count(string(updated), "defaultThinkingLevel:") != 1 {
		t.Fatalf("duplicate defaultThinkingLevel key written:\n%q", string(updated))
	}
	if v := yamlEntriesToMap(agy.YAMLSimpleParse(string(updated))); v["defaultThinkingLevel"] != "low" || v["hideThinkingBlock"] != true {
		t.Fatalf("unexpected updated top-level OMP YAML: %#v\n%q", v, string(updated))
	}
	cleared, err := agy.EditOmpSettingYAML([]byte(topYAML), "defaultThinkingLevel", nil)
	if err != nil {
		t.Fatalf("EditOmpSettingYAML clear top-level with BOM: %v", err)
	}
	if strings.Contains(string(cleared), "defaultThinkingLevel") {
		t.Fatalf("BOM-prefixed top-level key was not removed:\n%q", string(cleared))
	}

	// Section header on line 0 behind a UTF-8 BOM.
	secYAML := bom + "computer:\n  enabled: false\ndefaultThinkingLevel: auto\n"
	if v := yamlEntriesToMap(agy.YAMLSimpleParse(secYAML)); v["computer.enabled"] != false {
		t.Fatalf("YAMLSimpleParse missed BOM-prefixed section: %#v", v)
	}
	secUpdated, err := agy.EditOmpSettingYAML([]byte(secYAML), "computer.enabled", true)
	if err != nil {
		t.Fatalf("EditOmpSettingYAML section with BOM: %v", err)
	}
	if strings.Count(string(secUpdated), "computer:") != 1 {
		t.Fatalf("duplicate computer section written:\n%q", string(secUpdated))
	}
	if v := yamlEntriesToMap(agy.YAMLSimpleParse(string(secUpdated))); v["computer.enabled"] != true || v["defaultThinkingLevel"] != "auto" {
		t.Fatalf("unexpected updated section OMP YAML: %#v\n%q", v, string(secUpdated))
	}

	// BOM-prefixed empty flow mapping with CRLF.
	flowYAML := bom + "computer: {}\r\ndefaultThinkingLevel: auto\r\n"
	flowUpdated := agy.YAMLSimpleSet(flowYAML, "computer.enabled", true)
	if strings.Count(flowUpdated, "computer:") != 1 {
		t.Fatalf("duplicate computer section for BOM flow mapping:\n%q", flowUpdated)
	}
	if v := yamlEntriesToMap(agy.YAMLSimpleParse(flowUpdated)); v["computer.enabled"] != true {
		t.Fatalf("unexpected BOM flow mapping parse: %#v\n%q", v, flowUpdated)
	}

	// BOM-only file should not leave a stray BOM line.
	bomOnlyUpdated := agy.YAMLSimpleSet(bom, "defaultThinkingLevel", "medium")
	if strings.HasPrefix(bomOnlyUpdated, bom) || yamlEntriesToMap(agy.YAMLSimpleParse(bomOnlyUpdated))["defaultThinkingLevel"] != "medium" {
		t.Fatalf("BOM-only YAMLSimpleSet left BOM or failed round-trip: %q", bomOnlyUpdated)
	}
}

func TestAgyAndOmpSettingsBOMRapid(t *testing.T) {
	modes := []string{"default", "accept-edits", "auto", "plan"}
	levels := []string{"auto", "off", "minimal", "low", "medium", "high", "xhigh", "max"}
	rapid.Check(t, func(t *rapid.T) {
		hasBOM := rapid.Bool().Draw(t, "hasBOM")
		prefix := ""
		if hasBOM {
			prefix = "\xef\xbb\xbf"
		}
		pad := rapid.StringMatching(`[ \t\r\n]{0,4}`).Draw(t, "pad")
		initMode := rapid.SampledFrom(modes).Draw(t, "initMode")
		nextMode := rapid.SampledFrom(modes).Draw(t, "nextMode")

		// AGY JSON round-trip with optional UTF-8 BOM and whitespace.
		doc := []byte(prefix + pad + `{"agentMode":"` + initMode + `"}` + pad)
		views, err := agy.BuildAgySettings("settings.json", doc, nil, false)
		if err != nil {
			t.Fatalf("BuildAgySettings failed: %v", err)
		}
		var seen any
		for _, v := range views {
			if v.Key() == "agentMode" {
				seen = v.Value()
			}
		}
		if seen != initMode {
			t.Fatalf("initial agentMode = %#v, want %q", seen, initMode)
		}
		edited, err := agy.EditAgySettingJSON("settings.json", doc, "agentMode", nextMode, nil)
		if err != nil {
			t.Fatalf("EditAgySettingJSON failed: %v", err)
		}
		views2, err := agy.BuildAgySettings("settings.json", edited, nil, false)
		if err != nil {
			t.Fatalf("BuildAgySettings after edit failed: %v", err)
		}
		for _, v := range views2 {
			if v.Key() == "agentMode" && v.Value() != nextMode {
				t.Fatalf("edited agentMode = %#v, want %q", v.Value(), nextMode)
			}
		}

		// OMP YAML round-trip with optional UTF-8 BOM and CRLF/LF.
		eol := "\n"
		if rapid.Bool().Draw(t, "crlf") {
			eol = "\r\n"
		}
		initLevel := rapid.SampledFrom(levels).Draw(t, "initLevel")
		nextLevel := rapid.SampledFrom(levels).Draw(t, "nextLevel")
		initComp := rapid.Bool().Draw(t, "initComp")
		nextComp := rapid.Bool().Draw(t, "nextComp")
		compStr := "false"
		if initComp {
			compStr = "true"
		}
		var yamlDoc string
		if rapid.Bool().Draw(t, "sectionFirst") {
			yamlDoc = prefix + "computer:" + eol + "  enabled: " + compStr + eol + "defaultThinkingLevel: " + initLevel + eol
		} else {
			yamlDoc = prefix + "defaultThinkingLevel: " + initLevel + eol + "computer:" + eol + "  enabled: " + compStr + eol
		}
		gotMap := yamlEntriesToMap(agy.YAMLSimpleParse(yamlDoc))
		if gotMap["defaultThinkingLevel"] != initLevel || gotMap["computer.enabled"] != initComp {
			t.Fatalf("YAMLSimpleParse mismatch: got %#v from %q", gotMap, yamlDoc)
		}
		out1, err := agy.EditOmpSettingYAML([]byte(yamlDoc), "defaultThinkingLevel", nextLevel)
		if err != nil {
			t.Fatalf("EditOmpSettingYAML level failed: %v", err)
		}
		out2, err := agy.EditOmpSettingYAML(out1, "computer.enabled", nextComp)
		if err != nil {
			t.Fatalf("EditOmpSettingYAML computer.enabled failed: %v", err)
		}
		if strings.Count(string(out2), "defaultThinkingLevel:") != 1 || strings.Count(string(out2), "computer:") != 1 {
			t.Fatalf("duplicate key or section in %q", string(out2))
		}
		gotMap2 := yamlEntriesToMap(agy.YAMLSimpleParse(string(out2)))
		if gotMap2["defaultThinkingLevel"] != nextLevel || gotMap2["computer.enabled"] != nextComp {
			t.Fatalf("post-edit YAMLSimpleParse mismatch: got %#v from %q", gotMap2, string(out2))
		}
	})
}
