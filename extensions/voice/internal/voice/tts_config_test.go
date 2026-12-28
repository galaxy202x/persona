package voice

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDeriveTTSURLs(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantSpeech string
		wantVoices string
		wantOK     bool
	}{
		{
			name:       "https base",
			raw:        "https://tts.example.com",
			wantSpeech: "https://tts.example.com/v1/audio/speech",
			wantVoices: "https://tts.example.com/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "https base trailing slash",
			raw:        "https://tts.example.com/",
			wantSpeech: "https://tts.example.com/v1/audio/speech",
			wantVoices: "https://tts.example.com/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "https base with port",
			raw:        "https://tts.example.com:8880",
			wantSpeech: "https://tts.example.com:8880/v1/audio/speech",
			wantVoices: "https://tts.example.com:8880/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "http base with prefix",
			raw:        "http://127.0.0.1:8880/tts",
			wantSpeech: "http://127.0.0.1:8880/tts/v1/audio/speech",
			wantVoices: "http://127.0.0.1:8880/tts/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "http base with prefix trailing slash",
			raw:        "http://127.0.0.1:8880/tts/",
			wantSpeech: "http://127.0.0.1:8880/tts/v1/audio/speech",
			wantVoices: "http://127.0.0.1:8880/tts/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "ipv6 base",
			raw:        "http://[::1]:8880",
			wantSpeech: "http://[::1]:8880/v1/audio/speech",
			wantVoices: "http://[::1]:8880/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "uppercase scheme normalized",
			raw:        "HTTPS://tts.example.com/prefix",
			wantSpeech: "https://tts.example.com/prefix/v1/audio/speech",
			wantVoices: "https://tts.example.com/prefix/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "full speech url",
			raw:        "https://tts.example.com/v1/audio/speech",
			wantSpeech: "https://tts.example.com/v1/audio/speech",
			wantVoices: "https://tts.example.com/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "full speech url trailing slash",
			raw:        "https://tts.example.com/v1/audio/speech/",
			wantSpeech: "https://tts.example.com/v1/audio/speech",
			wantVoices: "https://tts.example.com/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "full speech url with prefix and port",
			raw:        "http://tts.example.com:9000/api/tts/v1/audio/speech",
			wantSpeech: "http://tts.example.com:9000/api/tts/v1/audio/speech",
			wantVoices: "http://tts.example.com:9000/api/tts/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "trimmed whitespace around valid url",
			raw:        "  https://tts.example.com  ",
			wantSpeech: "https://tts.example.com/v1/audio/speech",
			wantVoices: "https://tts.example.com/v1/audio/voices",
			wantOK:     true,
		},
		{
			name:       "suffix without leading slash treated as base",
			raw:        "https://tts.example.com/foov1/audio/speech",
			wantSpeech: "https://tts.example.com/foov1/audio/speech/v1/audio/speech",
			wantVoices: "https://tts.example.com/foov1/audio/speech/v1/audio/voices",
			wantOK:     true,
		},
		{name: "empty", raw: "", wantOK: false},
		{name: "spaces only", raw: "   ", wantOK: false},
		{name: "wss rejected", raw: "wss://tts.example.com/v1/audio/speech", wantOK: false},
		{name: "ws rejected", raw: "ws://tts.example.com", wantOK: false},
		{name: "ftp rejected", raw: "ftp://tts.example.com", wantOK: false},
		{name: "no scheme", raw: "tts.example.com", wantOK: false},
		{name: "no host", raw: "https://", wantOK: false},
		{name: "userinfo rejected", raw: "https://user:pass@tts.example.com", wantOK: false},
		{name: "query rejected", raw: "https://tts.example.com/v1/audio/speech?key=1", wantOK: false},
		{name: "fragment rejected", raw: "https://tts.example.com#frag", wantOK: false},
		{name: "embedded space rejected", raw: "https://tts.example.com/my path", wantOK: false},
		{name: "port zero rejected", raw: "https://tts.example.com:0", wantOK: false},
		{name: "port too high rejected", raw: "https://tts.example.com:70000", wantOK: false},
		{name: "opaque rejected", raw: "http:tts.example.com", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			speech, voices, ok := DeriveTTSURLs(tc.raw)
			if ok != tc.wantOK || speech != tc.wantSpeech || voices != tc.wantVoices {
				t.Fatalf("DeriveTTSURLs(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tc.raw, speech, voices, ok, tc.wantSpeech, tc.wantVoices, tc.wantOK)
			}
		})
	}
}

func firstTTS(t *testing.T, cfg Config) TTSEndpoint {
	t.Helper()
	if len(cfg.Providers) == 0 {
		t.Fatal("no provider")
	}
	ep, err := cfg.TTSFor(context.Background(), &cfg.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func parseTTSSettings(t *testing.T, ttsJSON string, secrets map[string]string) Config {
	t.Helper()
	raw := `{"services":[{"_id":"key","kind":"live","url":"wss://rt.example.com/v1/live","models":"m1"}]`
	if ttsJSON != "" {
		raw += `,"tts_services":[{"_id":"tts_key",` + ttsJSON + `}]`
	}
	raw += `}`
	cfg, err := parseSettings(json.RawMessage(raw), secrets)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestTTSServiceEntry(t *testing.T) {
	// No synthesis entry: the realtime provider speaks its own audio.
	c := parseTTSSettings(t, "", map[string]string{"key": "k"})
	if len(c.Providers) != 1 || c.Providers[0].TTSURL != "" {
		t.Fatalf("without TTS entry: %+v", c.Providers)
	}

	// Entry settings and its own secret; an empty model resolves to "default".
	c = parseTTSSettings(t, `"url":"https://tts.example.com/custom","voice":"af_heart","sample_rate":"24000"`,
		map[string]string{"key": "k", "tts_key": "sk-tts-form"})
	if len(c.Warnings) != 0 {
		t.Fatalf("warnings %v", c.Warnings)
	}
	ep := firstTTS(t, c)
	if ep.SpeechURL() != "https://tts.example.com/custom/v1/audio/speech" ||
		ep.VoicesURL() != "https://tts.example.com/custom/v1/audio/voices" ||
		ep.Model() != DefaultTTSModel || ep.DefaultVoice() != "af_heart" ||
		ep.SampleRate() != 24000 || ep.Key() != "sk-tts-form" {
		t.Fatalf("TTS endpoint %+v", ep)
	}

	// Address, model, voice and rate; an inline tts_key in JSON is not a credential (secret only).
	c = parseTTSSettings(t, `"url":"http://127.0.0.1:8880/v1/audio/speech","model":"org/model-v1","voice":"voice_1","sample_rate":"16000","key":"inline-ignored"`, map[string]string{"key": "k"})
	ep = firstTTS(t, c)
	if ep.SpeechURL() != "http://127.0.0.1:8880/v1/audio/speech" ||
		ep.Model() != "org/model-v1" || ep.DefaultVoice() != "voice_1" ||
		ep.SampleRate() != 16000 || ep.Key() != "" {
		t.Fatalf("entry without secret: %+v", ep)
	}

	// A secret without an entry is not attached to anything.
	c = parseTTSSettings(t, "", map[string]string{"key": "k", "tts_key": "stray"})
	if c.Providers[0].TTSURL != "" {
		t.Fatalf("stray tts secret attached: %+v", c.Providers[0])
	}

	// Boundary sample rates.
	for _, rate := range []int{8000, 48000} {
		c = parseTTSSettings(t, `"url":"https://tts.example.com","sample_rate":"`+jsonNumber(rate)+`"`, map[string]string{"key": "k"})
		if len(c.Warnings) != 0 || firstTTS(t, c).SampleRate() != rate {
			t.Fatalf("rate %d: warnings=%v ep=%+v", rate, c.Warnings, firstTTS(t, c))
		}
	}
}

func TestTTSServiceBadValuesWarnWithoutStopping(t *testing.T) {
	// A bad URL drops the entry with a warning; the realtime provider stays.
	c := parseTTSSettings(t, `"url":"wss://not-http.example.com"`, map[string]string{"key": "k", "tts_key": "sk-never-sent"})
	if len(c.Providers) != 1 || c.Providers[0].TTSURL != "" || !slices.Contains(c.Warnings, WarnTTSURL) {
		t.Fatalf("bad url: providers=%+v warnings=%v", c.Providers, c.Warnings)
	}

	// Bad model/voice/rate warn and fall back while the entry stays usable.
	c = parseTTSSettings(t, `"url":"https://tts.example.com","model":"bad model name","voice":"../invalid voice","sample_rate":"7999"`, map[string]string{"key": "k"})
	ep := firstTTS(t, c)
	if ep.Model() != DefaultTTSModel || ep.DefaultVoice() != "" || ep.SampleRate() != 0 {
		t.Fatalf("fallbacks: %+v", ep)
	}
	for _, want := range []string{WarnTTSModel, WarnTTSDefaultVoice, WarnTTSSampleRate} {
		if !slices.Contains(c.Warnings, want) {
			t.Errorf("missing warning %q in %v", want, c.Warnings)
		}
	}

	// Overlong model and over-high rate warn.
	c = parseTTSSettings(t, `"url":"https://tts.example.com","model":"`+strings.Repeat("a", 129)+`","sample_rate":"48001"`, map[string]string{"key": "k"})
	ep = firstTTS(t, c)
	if ep.Model() != DefaultTTSModel || ep.SampleRate() != 0 ||
		!slices.Contains(c.Warnings, WarnTTSModel) || !slices.Contains(c.Warnings, WarnTTSSampleRate) {
		t.Fatalf("upper bounds: ep=%+v warnings=%v", ep, c.Warnings)
	}
}

func TestFromSettingsTTSServiceSecret(t *testing.T) {
	c, err := FromSettings(json.RawMessage(`{"services":[{"_id":"key","kind":"live","url":"wss://live.example.com/v1/live"}],"tts_services":[{"_id":"tts_key","url":"https://tts.example.com","voice":"af_heart"}]}`),
		map[string]string{"key": "sk-live", "tts_key": "sk-tts"})
	if err != nil {
		t.Fatal(err)
	}
	ep := firstTTS(t, c)
	if ep.SpeechURL() != "https://tts.example.com/v1/audio/speech" || ep.Key() != "sk-tts" || ep.DefaultVoice() != "af_heart" {
		t.Fatalf("FromSettings TTS: %+v", ep)
	}
}

func TestResolveTTSDirectly(t *testing.T) {
	ep, _ := resolveTTS("https://tts.example.com/api", "v1", "v1", 24000, nil, "sk-direct", "")
	if ep.SpeechURL() != "https://tts.example.com/api/v1/audio/speech" ||
		ep.VoicesURL() != "https://tts.example.com/api/v1/audio/voices" ||
		ep.Model() != "v1" || ep.DefaultVoice() != "v1" || ep.SampleRate() != 24000 ||
		!ep.SendLanguage() || ep.Key() != "sk-direct" {
		t.Fatalf("resolveTTS: %+v", ep)
	}
}

func TestTTSSendLanguageSwitch(t *testing.T) {
	// Unset defaults to true.
	c := parseTTSSettings(t, `"url":"https://tts.example.com"`, map[string]string{"key": "k"})
	if !firstTTS(t, c).SendLanguage() {
		t.Fatal("expected default SendLanguage true")
	}
	// Global tts_send_language=false applies to the migrated entry.
	c, err := parseSettings(json.RawMessage(`{"services":[{"_id":"key","kind":"live","url":"wss://rt.example.com/v1/live"}],"tts_services":[{"_id":"tts_key","url":"https://tts.example.com"}],"tts_send_language":false}`), map[string]string{"key": "k"})
	if err != nil {
		t.Fatal(err)
	}
	if firstTTS(t, c).SendLanguage() {
		t.Fatal("global tts_send_language=false must disable the hint")
	}
	// Entry-level send_language overrides.
	c = parseTTSSettings(t, `"url":"https://tts.example.com","send_language":"true"`, map[string]string{"key": "k"})
	if !firstTTS(t, c).SendLanguage() {
		t.Fatal("entry send_language=true must keep the hint")
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
