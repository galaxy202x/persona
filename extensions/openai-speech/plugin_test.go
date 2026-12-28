package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestResolveSTTURL(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"   ", "", false},
		{"http://127.0.0.1:8000", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"http://127.0.0.1:8000/", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"http://127.0.0.1:8000/v1", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"http://127.0.0.1:8000/v1/", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"http://127.0.0.1:8000/v1/audio", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"http://127.0.0.1:8000/v1/audio/transcriptions", "http://127.0.0.1:8000/v1/audio/transcriptions", false},
		{"https://api.openai.com/v1", "https://api.openai.com/v1/audio/transcriptions", false},
		{"https://speech.example.com/proxy/v1/", "https://speech.example.com/proxy/v1/audio/transcriptions", false},
		{"ftp://speech.example.com/v1", "", true},
		{"http://user:pass@127.0.0.1:8000/v1", "", true},
		{"not-a-url", "", true},
	}
	for _, tc := range cases {
		got, err := resolveSTTURL(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("resolveSTTURL(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("resolveSTTURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveTTSURL(t *testing.T) {
	cases := []struct {
		tts      string
		stt      string
		want     string
		explicit bool
		wantErr  bool
	}{
		{"", "", "", false, false},
		{"", "http://127.0.0.1:8000/v1", "http://127.0.0.1:8000/v1/audio/speech", false, false},
		{"", "http://127.0.0.1:8000/v1/audio/transcriptions", "http://127.0.0.1:8000/v1/audio/speech", false, false},
		{"", "http://127.0.0.1:8000", "http://127.0.0.1:8000/v1/audio/speech", false, false},
		{"http://127.0.0.1:8880/v1", "http://127.0.0.1:8000/v1", "http://127.0.0.1:8880/v1/audio/speech", true, false},
		{"http://127.0.0.1:8880", "", "http://127.0.0.1:8880/v1/audio/speech", true, false},
		{"http://127.0.0.1:8880/v1/audio/speech", "", "http://127.0.0.1:8880/v1/audio/speech", true, false},
		{"ws://127.0.0.1:8880/v1", "", "", true, true},
	}
	for _, tc := range cases {
		got, explicit, err := resolveTTSURL(tc.tts, tc.stt)
		if (err != nil) != tc.wantErr {
			t.Errorf("resolveTTSURL(%q, %q) err=%v, wantErr=%v", tc.tts, tc.stt, err, tc.wantErr)
			continue
		}
		if got != tc.want || explicit != tc.explicit {
			t.Errorf("resolveTTSURL(%q, %q) = (%q, %v), want (%q, %v)", tc.tts, tc.stt, got, explicit, tc.want, tc.explicit)
		}
	}
}

func TestFormDefaultsAndClamping(t *testing.T) {
	f, err := decodeForm(nil)
	if err != nil {
		t.Fatalf("empty config should decode: %v", err)
	}
	if f.sttModel() != "whisper-1" || f.ttsModel() != "tts-1" || f.ttsVoice() != "alloy" {
		t.Fatalf("unexpected defaults: %+v", f)
	}
	if f.ttsSampleRate() != 24000 || !f.readAnswers() || f.languageHint() != "" {
		t.Fatalf("unexpected defaults: rate=%d read=%v lang=%q", f.ttsSampleRate(), f.readAnswers(), f.languageHint())
	}
	if f.vadSilence() != 700*time.Millisecond || f.liveWindow() != 15*time.Second {
		t.Fatalf("unexpected vad defaults: %v %v", f.vadSilence(), f.liveWindow())
	}

	custom, err := decodeForm(json.RawMessage(`{
		"stt_model": "Systran/faster-whisper-large-v3",
		"tts_model": "kokoro",
		"tts_voice": "af_heart",
		"tts_sample_rate": 16000,
		"read_answers": false,
		"advanced": {"language": "zh", "vad_silence_ms": 500, "live_window_s": 10}
	}`))
	if err != nil {
		t.Fatalf("valid custom config rejected: %v", err)
	}
	if custom.sttModel() != "Systran/faster-whisper-large-v3" || custom.ttsModel() != "kokoro" || custom.ttsVoice() != "af_heart" {
		t.Fatalf("unexpected custom values: %+v", custom)
	}
	if custom.ttsSampleRate() != 16000 || custom.readAnswers() || custom.languageHint() != "zh" {
		t.Fatalf("unexpected custom values: rate=%d read=%v lang=%q", custom.ttsSampleRate(), custom.readAnswers(), custom.languageHint())
	}
	if custom.vadSilence() != 500*time.Millisecond || custom.liveWindow() != 10*time.Second {
		t.Fatalf("unexpected custom vad: %v %v", custom.vadSilence(), custom.liveWindow())
	}

	outOfRange, err := decodeForm(json.RawMessage(`{"tts_sample_rate": 100, "advanced": {"vad_silence_ms": 50, "live_window_s": 500}}`))
	if err != nil {
		t.Fatalf("out-of-range numbers should decode and clamp: %v", err)
	}
	if outOfRange.ttsSampleRate() != 24000 || outOfRange.vadSilence() != 700*time.Millisecond || outOfRange.liveWindow() != 15*time.Second {
		t.Fatalf("out-of-range values did not fall back to defaults: rate=%d vad=%v win=%v",
			outOfRange.ttsSampleRate(), outOfRange.vadSilence(), outOfRange.liveWindow())
	}
}

func TestMessageCatalogsParity(t *testing.T) {
	en := messages["en"]
	if len(en) == 0 {
		t.Fatal("en message catalog is empty")
	}
	for _, lang := range []string{"zh-Hans", "ja"} {
		cat := messages[lang]
		for k := range en {
			if cat[k] == "" {
				t.Errorf("messages[%s] missing key %q", lang, k)
			}
		}
		for k := range cat {
			if en[k] == "" {
				t.Errorf("messages[%s] has extra key %q", lang, k)
			}
		}
	}
}

func TestRoleHeaderGuard(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	h := pl.Handler()

	for _, tc := range []struct {
		name   string
		header map[string][]string
		want   int
	}{
		{"manager without role", nil, http.StatusOK},
		{"full device", map[string][]string{"X-Persona-Role": {"full"}}, http.StatusOK},
		{"answer-only device", map[string][]string{"X-Persona-Role": {"answer"}}, http.StatusForbidden},
		{"duplicate mixed role", map[string][]string{"X-Persona-Role": {"full", "answer"}}, http.StatusForbidden},
		{"non-canonical denied role", map[string][]string{"x-persona-role": {"answer"}}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/transcription/openai/info", nil)
			for k, vals := range tc.header {
				req.Header[k] = vals
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestSettingsVoiceAcceptsManifestVoiceIDs(t *testing.T) {
	// The manifest only bounds the model/voice strings by maxLength 128 and
	// the hub schema adds no pattern, so saved values must not be narrowed to
	// the request-override charset. Otherwise an existing schema-valid config
	// is rejected on initialization and its runtime settings are cleared.
	cases := []struct {
		key   string
		value string
		want  func(settingsForm) string
	}{
		{"tts_voice", "alloy", func(f settingsForm) string { return f.ttsVoice() }},
		{"tts_voice", "local/voice@1", func(f settingsForm) string { return f.ttsVoice() }},
		{"tts_voice", "custom:id.v2_x-1", func(f settingsForm) string { return f.ttsVoice() }},
		{"tts_voice", "  alloy ", func(f settingsForm) string { return f.ttsVoice() }},
		{"tts_model", "local tts model", func(f settingsForm) string { return f.ttsModel() }},
		{"stt_model", "local whisper model", func(f settingsForm) string { return f.sttModel() }},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(map[string]string{tc.key: tc.value})
		if err != nil {
			t.Fatal(err)
		}
		f, err := decodeForm(raw)
		if err != nil {
			t.Fatalf("decodeForm(%s=%q) rejected a manifest-valid value: %v", tc.key, tc.value, err)
		}
		if got := tc.want(f); got != strings.TrimSpace(tc.value) {
			t.Fatalf("%s = %q, want %q", tc.key, got, strings.TrimSpace(tc.value))
		}
	}

	bad := []string{
		strings.Repeat("a", maxVoiceRunes+1),
		"voice\x00id",
		"voice\u202eid",
		"voice\u200bid",
		"voice\nid",
		"voice\rid",
		"voice\tid",
	}
	for _, key := range []string{"tts_voice", "tts_model", "stt_model"} {
		for _, value := range bad {
			raw, _ := json.Marshal(map[string]string{key: value})
			if _, err := decodeForm(raw); err == nil {
				t.Fatalf("decodeForm(%s=%q) accepted an out-of-contract value", key, value)
			}
		}
	}
}
