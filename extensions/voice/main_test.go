package main

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice"
	"github.com/nwverse/persona/sdk/go/exttest"
)

// schema is the part of a JSON Schema the settings form uses.
type schema struct {
	Type       string                `json:"type"`
	Format     string                `json:"format"`
	Default    any                   `json:"default"`
	Pattern    string                `json:"pattern"`
	Enum       []any                 `json:"enum"`
	Minimum    *float64              `json:"minimum"`
	Maximum    *float64              `json:"maximum"`
	MaxLength  *int                  `json:"maxLength"`
	Unique     bool                  `json:"uniqueItems"`
	Required   json.RawMessage       `json:"required"`
	OneOf      []struct{ Const any } `json:"oneOf"`
	Items      *schema               `json:"items"`
	Properties map[string]*schema    `json:"properties"`
}

func readSchema(t *testing.T, raw []byte) *schema {
	t.Helper()
	var s schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func consts(s *schema) []any {
	var out []any
	for _, o := range s.OneOf {
		out = append(out, o.Const)
	}
	return out
}

func authorManifestOf(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The package owns its service settings: one `services` entry list with one write-only secret per entry, a URL field
// the network permission names, and the global speech/avatar preferences. The old built-in form parity is gone with
// the host-injected upstream sources; this test pins the package's own contract instead.
func TestServiceEntrySchemaContract(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	var services struct {
		Type     string `json:"type"`
		MaxItems int    `json:"maxItems"`
		Secret   struct {
			Name string `json:"name"`
		} `json:"x-secret"`
		From  map[string]string `json:"x-from"`
		Items struct {
			Properties map[string]struct {
				Type   string `json:"type"`
				Format string `json:"format"`
				OneOf  []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"items"`
	}
	if err := json.Unmarshal(m.Configuration.Properties["services"], &services); err != nil {
		t.Fatal(err)
	}
	if services.Type != "array" || services.MaxItems < 1 || services.MaxItems > 32 {
		t.Fatalf("services list %+v", services)
	}
	if services.Secret.Name != "key" {
		t.Fatalf("x-secret name %q, want key", services.Secret.Name)
	}
	for entryField, oldField := range map[string]string{
		"name": "name", "kind": "dialect", "url": "url", "default_model": "default_model",
	} {
		if services.From[entryField] != oldField {
			t.Fatalf("x-from %s -> %q, want %q", entryField, services.From[entryField], oldField)
		}
	}
	wantFields := []string{"name", "kind", "url", "models", "default_model", "app_id", "stt", "tts"}
	if len(services.Items.Properties) != len(wantFields) {
		var got []string
		for k := range services.Items.Properties {
			got = append(got, k)
		}
		slices.Sort(got)
		t.Fatalf("entry fields %v, want %v", got, wantFields)
	}
	for _, name := range wantFields {
		f, ok := services.Items.Properties[name]
		if !ok || f.Type != "string" {
			t.Fatalf("entry field %q missing or not a string: %+v", name, f)
		}
	}
	if services.Items.Properties["url"].Format != "uri" {
		t.Fatal("the url entry field must be format uri for the config: network binding")
	}
	if len(services.Items.Required) != 0 {
		t.Fatalf("entry fields must stay optional for migrated rows: %v", services.Items.Required)
	}
	var kinds []string
	for _, c := range services.Items.Properties["kind"].OneOf {
		kinds = append(kinds, c.Const)
	}
	if want := []string{"live", "codex", "realtime", "gateway", "volc", "pipeline", "deepseek"}; !slices.Equal(kinds, want) {
		t.Fatalf("kind choices %v, want %v", kinds, want)
	}
}

// The manifest keeps the package's own contract: id, contribution ids, the three entry-list secrets and the avatar's kb.read, agents.read,
// agents.control, machines.read, assistant.ask, style.read (tone.go, GET /api/v1/style/resolve) and todos.read
// (openTodos in the snapshot), never hub_api; outbound access to the addresses the owner writes in url, stt_url,
// tts_url, avatar_url and avatar_room_url (http and ws allowed too); the hub event socket /api/v1/ws needs no events
// contribution. engines.persona is the first build with the extension event socket and live-call reports on
// agents.control (nwverse/persona#35810, #35874), after style.read (#28422): a hub refuses a manifest naming a scope
// it does not know. Build numbers are UTC YYYYMMDDHHMM build times.
func TestManifestIndependentServiceContract(t *testing.T) {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Engines struct {
			Protocol int    `json:"extension_protocol"`
			Persona  string `json:"persona"`
		} `json:"engines"`
		Runtime struct {
			HTTP    bool              `json:"http"`
			RPC     string            `json:"rpc"`
			Command map[string]string `json:"command"`
		} `json:"runtime"`
		Activation  []string `json:"activation_events"`
		Permissions struct {
			HubAPI  *bool    `json:"hub_api"`
			Hub     []string `json:"hub"`
			Network []string `json:"network"`
		} `json:"permissions"`
		Contributes map[string][]struct {
			ID        string   `json:"id"`
			Subscribe []string `json:"subscribe"`
		} `json:"contributes"`
		Secrets []struct {
			Name     string `json:"name"`
			Required bool   `json:"required"`
		} `json:"secrets"`
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != voice.ExtensionID || m.Version != "1.5.0" || m.Engines.Protocol != 1 {
		t.Fatalf("id %q version %q protocol %d", m.ID, m.Version, m.Engines.Protocol)
	}
	build, ok := strings.CutPrefix(m.Engines.Persona, ">=")
	if n, err := strconv.ParseInt(build, 10, 64); !ok || err != nil || n < 202612191956 {
		t.Errorf("engines.persona %q: the first build with the extension event socket and live-call reports is 202612191956", m.Engines.Persona)
	}
	if !m.Runtime.HTTP || m.Runtime.RPC == "none" || len(m.Runtime.Command) != 4 || !slices.Equal(m.Activation, []string{"on_startup"}) {
		t.Errorf("runtime %+v, activation %v: the protocol (events need it) and the API on the hub's socket", m.Runtime, m.Activation)
	}
	for _, p := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if m.Runtime.Command[p] != "bin/voice-"+p {
			t.Errorf("runtime.command[%s] = %q", p, m.Runtime.Command[p])
		}
	}
	if m.Permissions.HubAPI != nil {
		t.Error("permissions.hub_api: the package runs on named scopes only")
	}
	if want := []string{"kb.read", "agents.read", "agents.control", "machines.read", "assistant.ask", "style.read", "todos.read"}; !slices.Equal(m.Permissions.Hub, want) {
		t.Errorf("permissions.hub %v, want %v", m.Permissions.Hub, want)
	}
	wantNetwork := []string{
		"config:services[].url:http", "config:stt_services[].url:http", "config:tts_services[].url:http",
		"config:avatar_url:http", "config:avatar_room_url:http",
	}
	if !slices.Equal(m.Permissions.Network, wantNetwork) {
		t.Errorf("permissions.network %v, want %v", m.Permissions.Network, wantNetwork)
	}
	ids := func(point string) []string {
		var out []string
		for _, it := range m.Contributes[point] {
			out = append(out, it.ID)
		}
		return out
	}
	if !slices.Equal(ids("voice"), []string{"voice"}) || !slices.Equal(ids("transcription"), []string{voice.TranscriptionContribution}) {
		t.Errorf("contributions voice %v transcription %v: the built-in's ids", ids("voice"), ids("transcription"))
	}
	if len(m.Contributes) != 2 {
		t.Errorf("contributes %v: voice and transcription only (the event socket needs no events contribution)", m.Contributes)
	}
	var names []string
	for _, s := range m.Secrets {
		names = append(names, s.Name)
		if s.Required {
			t.Errorf("fixed secrets must stay optional: %+v", s)
		}
	}
	if want := []string{"avatar_key", "avatar_room_api_key", "avatar_room_api_secret"}; !slices.Equal(names, want) {
		t.Errorf("fixed secrets %v, want %v", names, want)
	}
	for list, wantSecret := range map[string]string{
		"services": "key", "stt_services": "stt_key", "tts_services": "tts_key",
	} {
		var row struct {
			Secret struct {
				Name string `json:"name"`
			} `json:"x-secret"`
		}
		if err := json.Unmarshal(m.Configuration.Properties[list], &row); err != nil {
			t.Fatal(err)
		}
		if row.Secret.Name != wantSecret {
			t.Errorf("%s owns secret %q, want %q", list, row.Secret.Name, wantSecret)
		}
	}
}

// The translations name only settings, choices and secrets the manifest has, and translate every one of them into
// English and Japanese (the manifest's own text is the Simplified Chinese, which the hub shows for zh-Hans): a title
// for each, a description where the manifest has one, every choice of a field with choices.
func TestTranslationsNameTheManifestsFields(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Description string `json:"description"`
				OneOf       []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
				Items *struct {
					Properties map[string]struct {
						Description string `json:"description"`
						OneOf       []struct {
							Const string `json:"const"`
						} `json:"oneOf"`
					} `json:"properties"`
				} `json:"items"`
				Secret *struct {
					Name string `json:"name"`
				} `json:"x-secret"`
			} `json:"properties"`
		} `json:"configuration"`
		Secrets []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	type text struct {
		Title, Description string
		Choices            map[string]string
		Properties         map[string]text `json:"properties"`
	}
	checkChoices := func(at string, p struct {
		OneOf []struct {
			Const string `json:"const"`
		} `json:"oneOf"`
	}, v text) {
		var want, got []string
		for _, c := range p.OneOf {
			want = append(want, c.Const)
		}
		for c, label := range v.Choices {
			if label != "" {
				got = append(got, c)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			t.Errorf("%s choices %v, the manifest's %v", at, got, want)
		}
	}
	for _, lang := range []string{"en", "ja"} {
		raw, err := os.ReadFile("l10n/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var tr struct {
			Name, Description string
			Configuration     map[string]text `json:"configuration"`
			Secrets           map[string]text `json:"secrets"`
		}
		if err := json.Unmarshal(raw, &tr); err != nil {
			t.Fatal(err)
		}
		if tr.Name == "" || tr.Description == "" {
			t.Errorf("%s: name %q description %q", lang, tr.Name, tr.Description)
		}
		for k := range tr.Configuration {
			if _, ok := m.Configuration.Properties[k]; !ok {
				t.Errorf("%s: configuration.%s is not a setting", lang, k)
			}
		}
		for k, p := range m.Configuration.Properties {
			v := tr.Configuration[k]
			if v.Title == "" || (p.Description != "") != (v.Description != "") {
				t.Errorf("%s: configuration.%s %+v", lang, k, v)
			}
			checkChoices(lang+" configuration."+k, struct {
				OneOf []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
			}{OneOf: p.OneOf}, v)
			if p.Items == nil {
				continue
			}
			// Entry-list fields are translated under configuration.<list>.properties.<field>.
			for fk, fp := range p.Items.Properties {
				fv := v.Properties[fk]
				if fv.Title == "" || (fp.Description != "") != (fv.Description != "") {
					t.Errorf("%s: configuration.%s.properties.%s %+v", lang, k, fk, fv)
				}
				checkChoices(lang+" configuration."+k+"."+fk, struct {
					OneOf []struct {
						Const string `json:"const"`
					} `json:"oneOf"`
				}{OneOf: fp.OneOf}, fv)
			}
			for fk := range v.Properties {
				if _, ok := p.Items.Properties[fk]; !ok {
					t.Errorf("%s: configuration.%s.properties.%s is not an entry field", lang, k, fk)
				}
			}
		}
		var names []string
		for _, s := range m.Secrets {
			names = append(names, s.Name)
			if v := tr.Secrets[s.Name]; v.Title == "" || (s.Description != "") != (v.Description != "") {
				t.Errorf("%s: secrets.%s %+v", lang, s.Name, v)
			}
		}
		for _, p := range m.Configuration.Properties {
			if p.Secret != nil {
				names = append(names, p.Secret.Name)
			}
		}
		for k := range tr.Secrets {
			if !slices.Contains(names, k) {
				t.Errorf("%s: secrets.%s is not a secret", lang, k)
			}
		}
	}
}

// The program speaks the process protocol as the SDK's checks hold it to.
func TestProtocol(t *testing.T) {
	exttest.Check(t, authorManifest, exttest.Serve(t, voice.Program(version, manifest, log.New(io.Discard, "", 0))))
}
