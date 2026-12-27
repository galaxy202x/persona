package codexmodel_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

const sampleCodexConfig = `# my codex
model = "gpt-old"   # the default one
model_reasoning_effort = 'high'
hide_agent_reasoning = false
notify = ["a", "b"]

[model_providers.example]
name = "example"
model = "not-top-level"

[projects."/home/me/code"]
trust_level = "trusted"
`

func tomlMap(entries []codexmodel.TomlEntry) map[string]any {
	out := make(map[string]any, len(entries))
	for _, e := range entries {
		out[e.Key()] = e.Value()
	}
	return out
}

// Only top-level strings and bools are read; a key of the same name inside a table is not the setting.
func TestCodexTopLevel(t *testing.T) {
	v := tomlMap(codexmodel.TomlTopLevel(sampleCodexConfig))
	if v["model"] != "gpt-old" || v["model_reasoning_effort"] != "high" || v["hide_agent_reasoning"] != false {
		t.Fatalf("%v", v)
	}
	if _, ok := v["notify"]; ok {
		t.Fatal("an array is not a setting we read")
	}
}

// Setting replaces the line in place, adding goes before the first table, removing drops the line; everything else
// in the file stays byte for byte.
func TestCodexSetKeepsTheRest(t *testing.T) {
	got := codexmodel.TomlSet(sampleCodexConfig, "model", "gpt-5.5")
	want := `# my codex
model = "gpt-5.5"
model_reasoning_effort = 'high'
hide_agent_reasoning = false
notify = ["a", "b"]

[model_providers.example]
name = "example"
model = "not-top-level"

[projects."/home/me/code"]
trust_level = "trusted"
`
	if got != want {
		t.Fatalf("replace:\n%s", got)
	}
	got = codexmodel.TomlSet(sampleCodexConfig, "sandbox_mode", "workspace-write")
	if want := `notify = ["a", "b"]
sandbox_mode = "workspace-write"

[model_providers.example]`; !strings.Contains(got, want) {
		t.Fatalf("add:\n%s", got)
	}
	got = codexmodel.TomlSet(sampleCodexConfig, "hide_agent_reasoning", nil)
	if strings.Contains(got, "hide_agent_reasoning") || !strings.Contains(got, "model_reasoning_effort = 'high'\nnotify") {
		t.Fatalf("remove:\n%s", got)
	}
	if got := codexmodel.TomlSet("", "model", `a "quoted" one`); got != "model = \"a \\\"quoted\\\" one\"\n" {
		t.Fatalf("empty file: %q", got)
	}
	if v := tomlMap(codexmodel.TomlTopLevel(codexmodel.TomlSet("", "model", `a "quoted" one`))); v["model"] != `a "quoted" one` {
		t.Fatalf("round trip: %v", v)
	}
}

func TestCodexTopLevelAndSetRespectMultilineValues(t *testing.T) {
	in := "instructions = \"\"\"\n[not_a_table]\nmodel = \"inside-string\"\n\"\"\"\nmodel = \"gpt-old\"\n\n[profiles.fast]\nmodel = \"table-model\"\n"
	vals := tomlMap(codexmodel.TomlTopLevel(in))
	if vals["model"] != "gpt-old" {
		t.Fatalf("tomlTopLevel misread model across multiline string: %v", vals)
	}
	if _, bogus := vals["instructions"]; bogus {
		t.Fatalf("tomlTopLevel misreported multiline string as scalar: %v", vals)
	}
	got := codexmodel.TomlSet(in, "model", "gpt-new")
	want := "instructions = \"\"\"\n[not_a_table]\nmodel = \"inside-string\"\n\"\"\"\nmodel = \"gpt-new\"\n\n[profiles.fast]\nmodel = \"table-model\"\n"
	if got != want {
		t.Fatalf("tomlSet corrupted multiline top-level config:\ngot:\n%s\nwant:\n%s", got, want)
	}

	mlKey := "model = \"\"\"\ngpt-old\n\"\"\"\nhide_agent_reasoning = false\n"
	if replaced := codexmodel.TomlSet(mlKey, "model", "gpt-new"); replaced != "model = \"gpt-new\"\nhide_agent_reasoning = false\n" {
		t.Fatalf("tomlSet replacing multiline value left dangling lines:\n%s", replaced)
	}
	if removed := codexmodel.TomlSet(mlKey, "model", nil); removed != "hide_agent_reasoning = false\n" {
		t.Fatalf("tomlSet removing multiline value left dangling lines:\n%s", removed)
	}

	// Empty single-line basic/literal strings remain valid scalars while triple-quoted strings do not.
	if v, ok := codexmodel.TomlScalar(`""`); !ok || v != "" {
		t.Fatalf("empty basic string scalar = (%v, %v)", v, ok)
	}
	if v, ok := codexmodel.TomlScalar(`''`); !ok || v != "" {
		t.Fatalf("empty literal string scalar = (%v, %v)", v, ok)
	}
	if v, ok := codexmodel.TomlScalar(`"""hello"""`); ok {
		t.Fatalf("triple basic string parsed as scalar %v", v)
	}
	if v, ok := codexmodel.TomlScalar(`'''hello'''`); ok {
		t.Fatalf("triple literal string parsed as scalar %v", v)
	}
}

// A top-level dotted key (a.b = ...) must arm the same multi-line skip as a bare
// key. Lines that look like a setting or a table header inside its value are
// content: they must not be read, rewritten, or stop the scan before the real
// top-level setting. This pins the pre-migration tomlDottedKV behavior.
func TestCodexTopLevelAndSetRespectDottedKeyMultilineValues(t *testing.T) {
	cases := []struct {
		name      string
		dottedKey string
		in        string
		want      string // exact result of setting the real bare model key
	}{
		{
			name:      "basic triple string",
			dottedKey: "dotted.basic",
			in: "dotted.basic = \"\"\"\n" +
				"model = \"inside-basic\"\n" +
				"[fake-basic]\n" +
				"\"\"\"\n" +
				"model = \"gpt-old\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
			want: "dotted.basic = \"\"\"\n" +
				"model = \"inside-basic\"\n" +
				"[fake-basic]\n" +
				"\"\"\"\n" +
				"model = \"gpt-new\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
		},
		{
			name:      "literal triple string",
			dottedKey: "dotted.literal",
			in: "dotted.literal = '''\n" +
				"model = \"inside-literal\"\n" +
				"[fake-literal]\n" +
				"'''\n" +
				"model = \"gpt-old\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
			want: "dotted.literal = '''\n" +
				"model = \"inside-literal\"\n" +
				"[fake-literal]\n" +
				"'''\n" +
				"model = \"gpt-new\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
		},
		{
			name:      "multiline array",
			dottedKey: "dotted.arr",
			in: "dotted.arr = [\n" +
				"  \"one\",\n" +
				"  model = \"inside-array\",\n" +
				"  [fake-array],\n" +
				"  \"two\",\n" +
				"]\n" +
				"model = \"gpt-old\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
			want: "dotted.arr = [\n" +
				"  \"one\",\n" +
				"  model = \"inside-array\",\n" +
				"  [fake-array],\n" +
				"  \"two\",\n" +
				"]\n" +
				"model = \"gpt-new\"\n" +
				"\n" +
				"[real_table]\n" +
				"model = \"table-model\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vals := tomlMap(codexmodel.TomlTopLevel(tc.in))
			if vals["model"] != "gpt-old" {
				t.Fatalf("real top-level model not read across dotted multiline value: %v", vals)
			}
			if _, ok := vals[tc.dottedKey]; ok {
				t.Fatalf("dotted key %q must not be reported as a setting: %v", tc.dottedKey, vals)
			}
			if got := codexmodel.TomlSet(tc.in, "model", "gpt-new"); got != tc.want {
				t.Fatalf("TomlSet corrupted dotted multiline config:\ngot:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}

	// A lookalike header inside the dotted value must not become the insertion
	// boundary for a new top-level key: the key goes before the real table only.
	in := cases[0].in
	got := codexmodel.TomlSet(in, "sandbox_mode", "workspace-write")
	want := "dotted.basic = \"\"\"\n" +
		"model = \"inside-basic\"\n" +
		"[fake-basic]\n" +
		"\"\"\"\n" +
		"model = \"gpt-old\"\n" +
		"sandbox_mode = \"workspace-write\"\n" +
		"\n" +
		"[real_table]\n" +
		"model = \"table-model\"\n"
	if got != want {
		t.Fatalf("new key inserted at the fake header inside the dotted value:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// Dotted keys are never settings, but TomlSet keeps the pre-migration exact
	// full-key match, including normDotted whitespace normalization.
	if vals := tomlMap(codexmodel.TomlTopLevel("a.b = \"x\"\nmodel = \"m\"\n")); vals["model"] != "m" {
		t.Fatalf("single-line dotted key changed top-level read: %v", vals)
	} else if _, ok := vals["a.b"]; ok {
		t.Fatalf("single-line dotted key reported as a setting: %v", vals)
	}
	if got := codexmodel.TomlSet("a . b = \"old\"\nmodel = \"m\"\n", "a.b", "new"); got != "a.b = \"new\"\nmodel = \"m\"\n" {
		t.Fatalf("TomlSet dotted key match/normalization:\n%s", got)
	}
}

func TestCodexTopLevelHandlesMultilineStringsInsideArrays(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
	}{
		{
			name: "plain multiline basic string closing on bracket line",
			cfg: "notes = [\n" +
				"  \"\"\"\n" +
				"  plain text\n" +
				"  \"\"\"]\n" +
				"model = \"gpt-5.5\"\n" +
				"model_reasoning_effort = \"high\"\n" +
				"model_catalog_json = \"catalog.json\"\n",
		},
		{
			name: "multiline basic string closing on bracket line",
			cfg: "notes = [\n" +
				"  \"\"\"\n" +
				"  contains [unbalanced and ]]] and # hash\n" +
				"  model = \"fake\"\n" +
				"  [fake_table]\n" +
				"  \"\"\"]\n" +
				"model = \"gpt-5.5\"\n" +
				"model_reasoning_effort = \"high\"\n" +
				"model_catalog_json = \"catalog.json\"\n",
		},
		{
			name: "multiline literal string closing on bracket line with trailing backslash",
			cfg: "notes = [\n" +
				"  '''\n" +
				"  literal [ and ] and C:\\dir\\''']\n" +
				"model = \"gpt-5.5\"\n" +
				"model_reasoning_effort = \"high\"\n" +
				"model_catalog_json = \"catalog.json\"\n",
		},
		{
			name: "array opens multiline basic string on key line with escaped triple quote and four-quote close",
			cfg: "notes = [\"\"\"\n" +
				"  escaped \\\"\"\" stays open [[\n" +
				"  ends with quote \"\"\"\"]\n" +
				"model = \"gpt-5.5\"\n" +
				"model_reasoning_effort = \"high\"\n" +
				"model_catalog_json = \"catalog.json\"\n",
		},
		{
			name: "two multiline strings in one array sharing a middle line",
			cfg: "notes = [\"\"\"\n" +
				"  first [\n" +
				"  \"\"\", '''\n" +
				"  second ]]\n" +
				"  ''']\n" +
				"model = \"gpt-5.5\"\n" +
				"model_reasoning_effort = \"high\"\n" +
				"model_catalog_json = \"catalog.json\"\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var parsed map[string]any
			if err := toml.Unmarshal([]byte(tc.cfg), &parsed); err != nil {
				t.Fatalf("fixture is not valid TOML: %v\n%s", err, tc.cfg)
			}

			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(tc.cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			model, rawModel, effort, catalog := codexmodel.ReadConfigTopLevelAll(home)
			if model != "gpt-5.5" || rawModel != "gpt-5.5" || effort != "high" || catalog != "catalog.json" {
				t.Fatalf("ReadConfigTopLevelAll = (%q, %q, %q, %q), want (\"gpt-5.5\", \"gpt-5.5\", \"high\", \"catalog.json\")",
					model, rawModel, effort, catalog)
			}

			updated := codexmodel.TomlSet(tc.cfg, "model", "gpt-5.6")
			var updatedDoc map[string]any
			if err := toml.Unmarshal([]byte(updated), &updatedDoc); err != nil {
				t.Fatalf("TomlSet produced invalid TOML: %v\n%s", err, updated)
			}
			if updatedDoc["model"] != "gpt-5.6" {
				t.Fatalf("TomlSet model = %v, want \"gpt-5.6\"\n%s", updatedDoc["model"], updated)
			}
		})
	}
}

func TestCodexTomlUTF8BOM(t *testing.T) {
	const bom = "\ufeff"

	t.Run("line 1 key read replace and remove", func(t *testing.T) {
		in := bom + "model = \"gpt-old\"\n\n[profiles.fast]\nmodel = \"table-model\"\n"
		vals := tomlMap(codexmodel.TomlTopLevel(in))
		if vals["model"] != "gpt-old" {
			t.Fatalf("TomlTopLevel with BOM = %v, want model=gpt-old", vals)
		}

		replaced := codexmodel.TomlSet(in, "model", "gpt-5.5")
		want := bom + "model = \"gpt-5.5\"\n\n[profiles.fast]\nmodel = \"table-model\"\n"
		if replaced != want {
			t.Fatalf("TomlSet replace with BOM:\ngot:  %q\nwant: %q", replaced, want)
		}
		var doc map[string]any
		if err := toml.Unmarshal([]byte(strings.TrimPrefix(replaced, bom)), &doc); err != nil {
			t.Fatalf("replaced TOML invalid: %v\n%s", err, replaced)
		}
		if doc["model"] != "gpt-5.5" {
			t.Fatalf("doc[model] = %v, want gpt-5.5", doc["model"])
		}

		removed := codexmodel.TomlSet(in, "model", nil)
		wantRemoved := bom + "\n[profiles.fast]\nmodel = \"table-model\"\n"
		if removed != wantRemoved {
			t.Fatalf("TomlSet remove with BOM:\ngot:  %q\nwant: %q", removed, wantRemoved)
		}
	})

	t.Run("line 1 table header", func(t *testing.T) {
		in := bom + "[profiles.fast]\nmodel = \"table-model\"\n"
		vals := tomlMap(codexmodel.TomlTopLevel(in))
		if len(vals) != 0 {
			t.Fatalf("TomlTopLevel leaked table key across BOM header: %v", vals)
		}

		inserted := codexmodel.TomlSet(in, "model", "gpt-5.5")
		want := bom + "model = \"gpt-5.5\"\n[profiles.fast]\nmodel = \"table-model\"\n"
		if inserted != want {
			t.Fatalf("TomlSet insert before BOM table header:\ngot:  %q\nwant: %q", inserted, want)
		}
		var doc map[string]any
		if err := toml.Unmarshal([]byte(strings.TrimPrefix(inserted, bom)), &doc); err != nil {
			t.Fatalf("inserted TOML invalid: %v\n%s", err, inserted)
		}
		if doc["model"] != "gpt-5.5" {
			t.Fatalf("doc[model] = %v, want gpt-5.5", doc["model"])
		}
	})

	t.Run("bom-only file insert", func(t *testing.T) {
		if got := codexmodel.TomlSet(bom, "model", "gpt-5.5"); got != bom+"model = \"gpt-5.5\"\n" {
			t.Fatalf("BOM-only insert = %q", got)
		}
	})
}

func TestCodexTomlScalarEscapesControlAndTrailing(t *testing.T) {
	validCases := []struct {
		raw  string
		want string
	}{
		{raw: `"\b\f\n\r\t\"\\"`, want: "\b\f\n\r\t\"\\"},
		{raw: `"gpt-\u0035.\u0035" # comment`, want: "gpt-5.5"},
		{raw: `"\u4E2D\U0001F600"`, want: "中😀"},
		{raw: "\"a\tb\" # raw tab is valid in TOML 1.0", want: "a\tb"},
		{raw: "'a\tb' # raw tab in literal string", want: "a\tb"},
	}
	for _, tc := range validCases {
		got, ok := codexmodel.TomlScalar(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("TomlScalar(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}

	invalidCases := []string{
		`"\z"`,
		`"\x41"`,
		`"\u123"`,
		`"\uZZZZ"`,
		`"\uD800"`,
		`"\U00110000"`,
		`"unterminated\`,
		`"gpt-5" junk`,
		`'high' junk`,
		`"gpt-5" "extra"`,
		"\"bad\x00nul\"",
		"\"bad\x1fus\"",
		"\"bad\x7fdel\"",
		"'bad\x00nul'",
		"'bad\x7fdel'",
	}
	for _, raw := range invalidCases {
		if got, ok := codexmodel.TomlScalar(raw); ok {
			t.Fatalf("TomlScalar(%q) = (%#v, true), want rejected", raw, got)
		}
	}

	ctrl := "a\x00b\bc\fd\x1fe\x7ff"
	rendered := codexmodel.TomlValue(ctrl)
	var doc map[string]any
	if err := toml.Unmarshal([]byte("k = "+rendered+"\n"), &doc); err != nil {
		t.Fatalf("TomlValue(%q) = %s is invalid TOML: %v", ctrl, rendered, err)
	}
	if doc["k"] != ctrl {
		t.Fatalf("toml.Unmarshal(TomlValue) = %q, want %q", doc["k"], ctrl)
	}
	if got, ok := codexmodel.TomlScalar(rendered); !ok || got != ctrl {
		t.Fatalf("TomlScalar(TomlValue(%q)) = (%q, %v), want (%q, true)", ctrl, got, ok, ctrl)
	}
}

func TestCodexTomlSetPreservesCRLF(t *testing.T) {
	in := "model = \"old\"\r\nmodel_reasoning_effort = 'high'\r\n\r\n[profiles.fast]\r\nmodel = \"inner\"\r\n"

	replaced := codexmodel.TomlSet(in, "model", "gpt-5.5")
	wantReplaced := "model = \"gpt-5.5\"\r\nmodel_reasoning_effort = 'high'\r\n\r\n[profiles.fast]\r\nmodel = \"inner\"\r\n"
	if replaced != wantReplaced {
		t.Fatalf("CRLF replace:\ngot:  %q\nwant: %q", replaced, wantReplaced)
	}

	inserted := codexmodel.TomlSet(in, "sandbox_mode", "workspace-write")
	wantInserted := "model = \"old\"\r\nmodel_reasoning_effort = 'high'\r\nsandbox_mode = \"workspace-write\"\r\n\r\n[profiles.fast]\r\nmodel = \"inner\"\r\n"
	if inserted != wantInserted {
		t.Fatalf("CRLF insert:\ngot:  %q\nwant: %q", inserted, wantInserted)
	}

	noTrail := "a = \"1\"\r\nb = \"2\""
	if got := codexmodel.TomlSet(noTrail, "model", "gpt-5.5"); got != "a = \"1\"\r\nb = \"2\"\r\nmodel = \"gpt-5.5\"" {
		t.Fatalf("CRLF insert without trailing newline: %q", got)
	}
	if got := codexmodel.TomlSet(noTrail, "b", nil); got != "a = \"1\"" {
		t.Fatalf("CRLF remove last line without trailing newline: %q", got)
	}
}
