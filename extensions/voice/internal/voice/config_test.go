package voice

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func entryJSON(id, kind, url string, extra ...string) string {
	fields := ""
	if len(extra) > 0 {
		fields = "," + strings.Join(extra, ",")
	}
	return fmt.Sprintf(`{"_id":%q,"kind":%q,"url":%q%s}`, id, kind, url, fields)
}

// The migrated fixed slot keeps the model prefix "custom" and its own key secret.
func TestSettingsLegacyEntry(t *testing.T) {
	raw := json.RawMessage(`{"services":[
		{"_id":"key","name":"GPT-Live","kind":"codex","url":"wss://live.example.com/v1/live","models":"gpt-live-1","input_rate":"24000","default_model":"gpt-live-1"}]}`)
	c, err := parseSettings(raw, map[string]string{"key": "sk-form"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 1 {
		t.Fatalf("providers %+v", c.Providers)
	}
	p := c.Providers[0]
	if p.ID != FormProvider || p.Dialect != DialectCodex || p.Key != "sk-form" || p.InputRate != 24000 ||
		!slices.Equal(p.Models, []string{"gpt-live-1"}) || p.DefaultModel != "gpt-live-1" {
		t.Fatalf("provider %+v", p)
	}
	cat := &catalog{cfg: &c}
	if p, model, err := cat.resolve(t.Context(), "custom/gpt-live-1"); err != nil || p.ID != FormProvider || model != "gpt-live-1" {
		t.Fatalf("custom/<model> resolves to the entry: provider=%+v model=%q err=%v", p, model, err)
	}
}

// An entry without a kind speaks the live dialect (the old form default); an unnamed entry gets a stable id from its
// host _id, and two entries never share a model prefix.
func TestSettingsKindAndIDDerivation(t *testing.T) {
	raw := json.RawMessage(`{"services":[
		{"_id":"entry_aaaaaaaaaaaa11111111111111","url":"wss://a.example.com/v1/live"},
		{"_id":"entry_bbbbbbbbbbbb22222222222222","name":"My Live","kind":"live","url":"wss://b.example.com/v1/live"},
		{"_id":"entry_cccccccccccc33333333333333","kind":"volc","url":"wss://openspeech.bytedance.com/api/v3/duplex/realtime/dialogue"}]}`)
	c, err := parseSettings(raw, map[string]string{"entry_aaaaaaaaaaaa11111111111111": "k1", "entry_bbbbbbbbbbbb22222222222222": "k2", "entry_cccccccccccc33333333333333": "k3"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, p := range c.Providers {
		if ids[p.ID] {
			t.Fatalf("duplicate provider id %q", p.ID)
		}
		ids[p.ID] = true
	}
	if c.Providers[0].Dialect != DialectLive || !strings.HasPrefix(c.Providers[0].ID, "svc-") {
		t.Fatalf("first entry %+v", c.Providers[0])
	}
	if c.Providers[1].ID != "my-live" {
		t.Fatalf("named entry id %q", c.Providers[1].ID)
	}
	if c.Providers[2].ID != VolcProviderID || c.Providers[2].Dialect != DialectVolc {
		t.Fatalf("volc entry %+v", c.Providers[2])
	}
}

// No usable entry is not an error: Setup says what is missing and the plugin still runs.
func TestSettingsSetupStates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		secrets map[string]string
		setup   string
	}{
		{"nothing", `{}`, nil, SetupURLAndKey},
		{"address without key", `{"services":[{"_id":"key","kind":"live","url":"wss://live.example.com/v1/live"}]}`, nil, SetupKey},
		{"key without address", `{"services":[{"_id":"key","kind":"live","url":""}]}`, map[string]string{"key": "k"}, SetupURL},
		{"both missing", `{"services":[{"_id":"key","kind":"live"}]}`, nil, SetupURLAndKey},
	} {
		c, err := parseSettings(json.RawMessage(tc.raw), tc.secrets)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if c.Setup != tc.setup || len(c.Providers) != 0 {
			t.Errorf("%s: setup=%q providers=%d, want %q", tc.name, c.Setup, len(c.Providers), tc.setup)
		}
	}
}

// Keyless local endpoints (loopback plain ws, or any pipeline base) start without a secret; a public wss live service
// still needs its key.
func TestSettingsKeylessEndpoints(t *testing.T) {
	c, err := parseSettings(json.RawMessage(`{"services":[
		{"_id":"local","kind":"live","url":"ws://127.0.0.1:9/v1/live"},
		{"_id":"pipe","kind":"pipeline","url":"http://127.0.0.1:11434/v1"}],
		"stt_services":[{"_id":"stt","url":"http://127.0.0.1:8000/v1"}],"tts_services":[{"_id":"tts","url":"http://127.0.0.1:8880"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 2 {
		t.Fatalf("keyless entries should be usable: %+v", c.Providers)
	}
	c, err = parseSettings(json.RawMessage(`{"services":[{"_id":"key","kind":"live","url":"wss://live.example.com/v1/live"}]}`), nil)
	if err != nil || c.Setup != SetupKey || len(c.Providers) != 0 {
		t.Fatalf("public wss without key: %+v %v", c, err)
	}
}

// The gateway preset converts a quota gateway base URL to its /v1/live socket and speaks the Codex wire.
func TestSettingsGatewayEntry(t *testing.T) {
	raw := json.RawMessage(`{"services":[{"_id":"gw","name":"Quota","kind":"gateway","url":"https://gw.example.com/openai/v1"}]}`)
	c, err := parseSettings(raw, map[string]string{"gw": "gk"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 1 {
		t.Fatalf("%+v", c.Providers)
	}
	p := c.Providers[0]
	if p.ID != GatewayProvider || p.Dialect != DialectCodex || p.URL != "wss://gw.example.com/v1/live" || p.Key != "gk" || p.InputRate != 24000 {
		t.Fatalf("gateway provider %+v", p)
	}
	// Plain http is allowed only on loopback, as before.
	if _, ok := GatewayLiveURL("http://gw.example.com/v1"); ok {
		t.Fatal("non-loopback http gateway accepted")
	}
}

// The Volc preset keeps its own voice: ExternalTTS is false so a global TTS address cannot replace its audio.
func TestSettingsVolcEntry(t *testing.T) {
	raw := json.RawMessage(`{"services":[{"_id":"volc","kind":"volc","url":"` + volcURL + `"}]}`)
	c, err := parseSettings(raw, map[string]string{"volc": "new-console-key"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 1 {
		t.Fatalf("%+v", c.Providers)
	}
	p := c.Providers[0]
	if p.ID != VolcProviderID || p.Dialect != DialectVolc || p.Key != "new-console-key" || p.ExternalTTS == nil || *p.ExternalTTS {
		t.Fatalf("volc provider %+v", p)
	}
}

// An old-console App ID names credentials the realtime dialogue cannot take: the entry is refused with a warning and
// never becomes a provider, so no connection can carry the old Access Token.
func TestSettingsVolcOldConsoleRejected(t *testing.T) {
	raw := json.RawMessage(`{"services":[{"_id":"volc","kind":"volc","url":"` + volcURL + `","app_id":"1234567"}]}`)
	c, err := parseSettings(raw, map[string]string{"volc": "old-access-token"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 0 {
		t.Fatalf("old-console entry must not be usable: %+v", c.Providers)
	}
	if !slices.Contains(c.Warnings, WarnVolcOldConsole) {
		t.Fatalf("warnings %v want %s", c.Warnings, WarnVolcOldConsole)
	}
}

// The package reads none of the host-injected upstream environments (the DeepSeek seam is removed in PR3).
func TestSettingsIgnoresHostUpstreamEnv(t *testing.T) {
	t.Setenv("PERSONA_VOICE_HUB_CONFIG", `{"providers":[{"id":"hubup","url":"wss://hub.example.com/v1/live","key":"hk"}]}`)
	t.Setenv("PERSONA_VOICE_GATEWAY_CONFIG", `{"id":"gateway","url":"wss://gw.example.com/v1/live","dialect":"codex","key":"gk"}`)
	t.Setenv("PERSONA_VOICE_VOLC_CONFIG", `{"id":"volc","url":"`+volcURL+`","dialect":"volc","key":"vk"}`)
	t.Setenv("PERSONA_VOICE_DEEPSEEK_CONFIG", `{"key":"dk","chat_url":"https://ds.example/v1"}`)
	c, err := parseSettings(nil, map[string]string{"key": "fk"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 0 || c.Setup != SetupURLAndKey {
		t.Fatalf("host env must not build providers: %+v", c)
	}
}

// Each entry's secret travels only with that entry: two services keep two distinct credentials, and after the host
// clears the secret on an address change the new settings carry no key for that entry.
func TestEntrySecretsAreBoundToTheirEntry(t *testing.T) {
	secrets := map[string]string{"a": "key-a", "b": "key-b"}
	raw := json.RawMessage(`{"services":[
		{"_id":"a","kind":"live","url":"wss://a.example.com/v1/live"},
		{"_id":"b","kind":"live","url":"wss://b.example.com/v1/live"}]}`)
	c, err := parseSettings(raw, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 2 || c.Providers[0].Key != "key-a" || c.Providers[1].Key != "key-b" {
		t.Fatalf("keys crossed entries: %+v", c.Providers)
	}
	// The address changed; the host deleted the entry secret in the same transaction.
	changed := json.RawMessage(`{"services":[
		{"_id":"a","kind":"live","url":"wss://a-new.example.com/v1/live"},
		{"_id":"b","kind":"live","url":"wss://b.example.com/v1/live"}]}`)
	c2, err := parseSettings(changed, map[string]string{"b": "key-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c2.Providers) != 1 || c2.Providers[0].Key != "key-b" {
		t.Fatalf("changed entry must be unusable without its secret: %+v", c2.Providers)
	}
}

// The app's model names an upstream that is gone: the call is refused before any upstream connection or audio is sent,
// instead of silently using the default provider (which may be another vendor).
func TestModelOfAGoneUpstreamStopsTheCall(t *testing.T) {
	hub := newFakeHub(t)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		}
	})
	pl := testPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: up.url(), Key: "k", Models: []string{"m1"}}}}, hub.server(t))
	a := dialApp(t, pl, map[string]any{"type": "start", "model": "custom/gpt-live-1", "voice": "v_custom"})
	f := a.until(ofType("error"))
	if f["code"] != codeModelUnavailable || f["fatal"] != true {
		t.Fatalf("frame %v", f)
	}
	if n := up.count(func(f map[string]any) bool { return f["type"] == "session.start" }); n != 0 {
		t.Fatalf("no upstream session may start for a gone model, got %d", n)
	}
}

// The plugin runs without an upstream: /health and /info answer and a call is refused with no_upstream.
func TestPluginWithoutAnUpstream(t *testing.T) {
	cfg, err := parseSettings(json.RawMessage(`{"services":[{"_id":"key","kind":"live","url":"wss://live.example.com/v1/live"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	pl := New(cfg, "http://127.0.0.1:1", "hubtoken", log.New(io.Discard, "", 0))
	srv := httptest.NewServer(pl.Handler())
	defer srv.Close()
	get := func(path string) (int, map[string]any) {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	if code, _ := get("/health"); code != http.StatusOK {
		t.Fatalf("health %d", code)
	}
	if code, info := get("/info"); code != http.StatusOK || info["setup"] != SetupKey {
		t.Fatalf("info %d %v", code, info)
	}
	if code, models := get("/models"); code != http.StatusOK || len(models["models"].([]any)) != 0 {
		t.Fatalf("models %d %v", code, models)
	}
	a := dialApp(t, pl, map[string]any{"type": "start"})
	f := a.until(ofType("error"))
	if f["code"] != codeNoUpstream || f["fatal"] != true {
		t.Fatalf("%v", f)
	}
	if _, ok := <-a.frames; ok {
		t.Fatal("the conversation stays open")
	}
}
