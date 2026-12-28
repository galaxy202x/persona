package voice

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// A pipeline entry selects its STT and TTS endpoint entries by name (or _id); each endpoint uses only its own key.
func TestEndpointEntriesSelectedByName(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"pipe","kind":"pipeline","url":"http://chat.example.test/v1","stt":"Asr","tts":"Speak"}],
		"stt_services":[
			{"_id":"stt1","name":"Other","url":"http://other-stt.example.test/v1"},
			{"_id":"stt2","name":"Asr","url":"http://stt.example.test/v1"}
		],
		"tts_services":[
			{"_id":"tts1","name":"Other","url":"http://other-tts.example.test/v1"},
			{"_id":"tts2","name":"Speak","url":"http://tts.example.test"}
		]
	}`)
	cfg, err := parseSettings(raw, map[string]string{
		"pipe": "chat-key", "stt1": "other-stt-key", "stt2": "stt-key",
		"tts1": "other-tts-key", "tts2": "tts-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("providers=%+v", cfg.Providers)
	}
	p := cfg.Providers[0]
	if p.STTURL != "http://stt.example.test/v1/audio/transcriptions" || p.STTKey != "stt-key" {
		t.Fatalf("selected STT %+v", p)
	}
	if p.TTSURL != "http://tts.example.test/v1/audio/speech" || p.ttsCredential != "tts-key" {
		t.Fatalf("selected TTS %+v", p)
	}
	if p.Key != "chat-key" {
		t.Fatalf("chat key %q", p.Key)
	}
}

// With several endpoint entries and no reference, the call cannot guess which one: setup names the missing stage and
// no provider is built.
func TestMultipleEndpointsNeedAReference(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"pipe","kind":"pipeline","url":"http://chat.example.test/v1"}],
		"stt_services":[
			{"_id":"stt1","url":"http://stt1.example.test/v1"},
			{"_id":"stt2","url":"http://stt2.example.test/v1"}
		],
		"tts_services":[{"_id":"tts1","url":"http://tts.example.test"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"pipe": "k", "stt1": "a", "stt2": "b", "tts1": "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 0 || cfg.Setup != SetupPipelineSTT {
		t.Fatalf("providers=%d setup=%q warnings=%v", len(cfg.Providers), cfg.Setup, cfg.Warnings)
	}
}

// An STT/TTS entry's secret is delivered only under that entry id; changing its URL without the host secret leaves the
// endpoint unconfigured and its key absent from the provider.
func TestEndpointAddressChangeClearsItsKey(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"pipe","kind":"pipeline","url":"http://chat.example.test/v1"}],
		"stt_services":[{"_id":"stt","url":"http://stt-old.example.test/v1"}],
		"tts_services":[{"_id":"tts","url":"http://tts.example.test"}]
	}`)
	secrets := map[string]string{"pipe": "chat", "stt": "stt-secret", "tts": "tts-secret"}
	cfg, err := parseSettings(raw, secrets)
	if err != nil || len(cfg.Providers) != 1 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	if cfg.Providers[0].STTKey != "stt-secret" {
		t.Fatalf("stt key %q", cfg.Providers[0].STTKey)
	}

	changed := json.RawMessage(`{
		"services":[{"_id":"pipe","kind":"pipeline","url":"http://chat.example.test/v1"}],
		"stt_services":[{"_id":"stt","url":"http://stt-new.example.test/v1"}],
		"tts_services":[{"_id":"tts","url":"http://tts.example.test"}]
	}`)
	cfg2, err := parseSettings(changed, map[string]string{"pipe": "chat", "tts": "tts-secret"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cfg2.Providers {
		if p.STTKey == "stt-secret" {
			t.Fatalf("old STT key followed the address change: %+v", p)
		}
	}
}

// A gateway entry keeps the selected synthesis endpoint, as the old global tts_url did for it.
func TestGatewayEntryKeepsSelectedTTS(t *testing.T) {
	cfg := parseSpeechSettings(t, `{
		"services":[{"_id":"gw","kind":"gateway","url":"https://gw.example.com/openai/v1"}],
		"tts_services":[{"_id":"tts","url":"https://tts.example.com","voice":"af_heart"}]
	}`, map[string]string{"gw": "gk", "tts": "tk"})
	if len(cfg.Providers) != 1 || cfg.Providers[0].ID != GatewayProvider {
		t.Fatalf("gateway provider: %+v", cfg.Providers)
	}
	ep, err := cfg.TTSFor(context.Background(), &cfg.Providers[0])
	if err != nil || ep.SpeechURL() != "https://tts.example.com/v1/audio/speech" || ep.Key() != "tk" {
		t.Fatalf("gateway TTS: %+v err=%v", ep, err)
	}
}

// Host x-from migration moves string fields into entries; the non-string model list and sample rate remain at top
// level and decodeLegacyServiceFields / the global rate apply them to the migrated service and TTS entry.
func TestLegacyMigrationKeepsModelsRateAndKeyBoundary(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"key","kind":"pipeline","url":"http://chat.example.test/v1"}],
		"models":["m1","m2"],
		"tts_sample_rate":24000,
		"stt_services":[{"_id":"stt_key","url":"http://stt.example.test/v1","format":"openai"}],
		"tts_services":[{"_id":"tts_key","url":"http://tts.example.test","format":"openai"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"key": "chat-secret", "stt_key": "stt-secret", "tts_key": "tts-secret"})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Providers[0]
	if !slices.Equal(p.Models, []string{"m1", "m2"}) {
		t.Fatalf("legacy models lost: %v", p.Models)
	}
	ep, err := cfg.TTSFor(context.Background(), &p)
	if err != nil || ep.SampleRate() != 24000 {
		t.Fatalf("legacy sample rate lost: %+v err=%v", ep, err)
	}
	if p.Key != "chat-secret" || p.STTKey != "stt-secret" || ep.Key() != "tts-secret" {
		t.Fatalf("keys crossed: chat=%q stt=%q tts=%q", p.Key, p.STTKey, ep.Key())
	}
	if p.URL != "http://chat.example.test/v1/chat/completions" {
		t.Fatalf("chat url changed: %s", p.URL)
	}
}
