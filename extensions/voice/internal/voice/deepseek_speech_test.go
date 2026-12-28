package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func parseSpeechSettings(t *testing.T, raw string, secrets map[string]string) Config {
	t.Helper()
	cfg, err := parseSettings(json.RawMessage(raw), secrets)
	if err != nil {
		t.Fatalf("parseSettings: %v", err)
	}
	return cfg
}

func TestPipelineEntryDeepSeekFormats(t *testing.T) {
	// A pipeline service selects the sole STT/TTS entries; DeepSeek URLs are used as configured and the default voice
	// falls back to stella with 24 kHz output.
	cfg := parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1","default_model":"qwen2.5:7b"}],
		"stt_services":[{"_id":"stt_key","url":"https://api.deepseek.example/v1/tools/asr","format":"deepseek"}],
		"tts_services":[{"_id":"tts_key","url":"https://api.deepseek.example/v1/tools/tts","format":"deepseek","voice":"alloy","sample_rate":"16000"}]
	}`, map[string]string{"key": "k", "stt_key": "sk-stt", "tts_key": "sk-tts"})
	if cfg.Setup != "" || len(cfg.Warnings) != 0 || len(cfg.Providers) != 1 {
		t.Fatalf("deepseek pipeline = %+v", cfg)
	}
	p := cfg.Providers[0]
	if p.STTURL != "https://api.deepseek.example/v1/tools/asr" || p.STTFormat != SpeechFormatDeepSeek || p.STTKey != "sk-stt" {
		t.Fatalf("provider STT = %+v", p)
	}
	if p.TTSURL != "https://api.deepseek.example/v1/tools/tts" || p.TTSFormat != SpeechFormatDeepSeek ||
		p.TTSDefaultVoice != deepSeekDefaultVoice || p.TTSSampleRate != 24000 || p.ttsCredential != "sk-tts" {
		t.Fatalf("provider TTS = %+v", p)
	}
	ep, err := cfg.TTSFor(context.Background(), &p)
	if err != nil || ep.Key() != "sk-tts" || ep.SpeechURL() != "https://api.deepseek.example/v1/tools/tts" {
		t.Fatalf("TTSFor %+v %v", ep, err)
	}

	// A named TTS entry is selected when several exist.
	cfg = parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1","tts":"Speak"}],
		"stt_services":[{"_id":"stt_key","url":"https://api.deepseek.example/v1/tools/asr","format":"deepseek"}],
		"tts_services":[
			{"_id":"tts1","name":"Other","url":"https://other.example/v1/tools/tts","format":"deepseek"},
			{"_id":"tts_key","name":"Speak","url":"https://hub-tts.example.com","format":"deepseek","voice":"tide"}
		]
	}`, map[string]string{"key": "k", "stt_key": "s", "tts1": "a", "tts_key": "t"})
	if len(cfg.Providers) != 1 || cfg.Providers[0].TTSURL != "https://hub-tts.example.com" ||
		cfg.Providers[0].TTSDefaultVoice != deepSeekTideVoice {
		t.Fatalf("named TTS selection: %+v", cfg.Providers)
	}
}

func TestSpeechFormatBadValuesWarnAndUseOpenAI(t *testing.T) {
	cfg := parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1"}],
		"stt_services":[{"_id":"stt","url":"http://127.0.0.1:8000","format":"bogus"}],
		"tts_services":[{"_id":"tts","url":"https://tts.example.com","format":"bogus"}]
	}`, nil)
	p := cfg.Providers[0]
	if p.STTURL != "http://127.0.0.1:8000/v1/audio/transcriptions" || p.STTFormat != SpeechFormatOpenAI {
		t.Fatalf("bad STT format: %+v", p)
	}
	if p.TTSURL != "https://tts.example.com/v1/audio/speech" || p.TTSFormat != SpeechFormatOpenAI ||
		!strings.Contains(p.TTSURL, "/v1/audio/speech") {
		t.Fatalf("bad TTS format: %+v", p)
	}
	for _, want := range []string{WarnSTTFormat, WarnTTSFormat} {
		if !slices.Contains(cfg.Warnings, want) {
			t.Errorf("missing warning %q in %v", want, cfg.Warnings)
		}
	}

	// A bad stt_url drops the STT entry and the pipeline is not usable.
	cfg = parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1"}],
		"stt_services":[{"_id":"stt","url":"ftp://127.0.0.1:8000","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"http://127.0.0.1:8880"}]
	}`, nil)
	if len(cfg.Providers) != 0 || cfg.Setup != SetupPipelineSTT || !slices.Contains(cfg.Warnings, WarnSTTURL) {
		t.Fatalf("bad stt_url: providers=%d setup=%q warnings=%v", len(cfg.Providers), cfg.Setup, cfg.Warnings)
	}
	if err := (&Provider{ID: "p", URL: "http://127.0.0.1:11434/v1", Dialect: DialectPipeline, STTURL: "ftp://127.0.0.1:8000", STTFormat: "deepseek"}).validate(); err == nil {
		t.Fatal("Provider.validate should refuse a non-http deepseek stt_url")
	}

	// A bad tts_url drops the TTS entry and the pipeline is not usable.
	cfg = parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1"}],
		"stt_services":[{"_id":"stt","url":"http://127.0.0.1:8000","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"ftp://127.0.0.1:8880","format":"deepseek"}]
	}`, nil)
	if len(cfg.Providers) != 0 || cfg.Setup != SetupPipelineTTS || !slices.Contains(cfg.Warnings, WarnTTSURL) {
		t.Fatalf("bad tts_url: providers=%d setup=%q warnings=%v", len(cfg.Providers), cfg.Setup, cfg.Warnings)
	}
}

func TestDeepSeekSTTTranscription(t *testing.T) {
	type sttReq struct {
		method string
		path   string
		auth   string
		model  string
		wav    []byte
	}
	reqCh := make(chan sttReq, 4)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/asr" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		wav, _ := io.ReadAll(f)
		_ = f.Close()
		reqCh <- sttReq{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), model: r.FormValue("model"), wav: wav}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"request_id":"r-1","text":"DeepSeek transcript","duration_ms":120}`)
	}))
	t.Cleanup(sttSrv.Close)

	cfg := parseSpeechSettings(t, `{
		"services":[{"_id":"key","kind":"pipeline","url":"http://127.0.0.1:11434/v1","default_model":"qwen2.5:7b"}],
		"stt_services":[{"_id":"stt_key","url":`+jsonQuote(sttSrv.URL+"/v1/tools/asr")+`,"format":"deepseek"}],
		"tts_services":[{"_id":"tts_key","url":"http://127.0.0.1:8880"}]
	}`, map[string]string{"key": "k", "stt_key": "sk-ds-stt", "tts_key": "tk"})
	pl, err := newPipelineLink(context.Background(), &cfg.Providers[0], "qwen2.5:7b")
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer pl.CloseNow()
	link := pl.(*pipelineLink)
	if link.sttURL != sttSrv.URL+"/v1/tools/asr" {
		t.Fatalf("sttURL = %q, want the configured URL as is", link.sttURL)
	}

	text, err := link.transcribePCM(context.Background(), 16000, buildTestPCM(320, 100))
	if err != nil {
		t.Fatalf("transcribePCM: %v", err)
	}
	if text != "DeepSeek transcript" {
		t.Fatalf("text = %q", text)
	}
	select {
	case got := <-reqCh:
		if got.method != http.MethodPost || got.path != "/v1/tools/asr" || got.auth != "Bearer sk-ds-stt" || got.model != DefaultSTTModel {
			t.Fatalf("STT request = %+v", got)
		}
		if len(got.wav) <= 44 || string(got.wav[0:4]) != "RIFF" || string(got.wav[8:12]) != "WAVE" {
			t.Fatalf("STT did not receive a WAV upload (len=%d)", len(got.wav))
		}
		if sr := binary.LittleEndian.Uint32(got.wav[24:28]); sr != 16000 {
			t.Fatalf("WAV sample rate = %d, want 16000", sr)
		}
	default:
		t.Fatal("no STT request received")
	}
}

func TestDeepSeekTTSRequestAndPCM(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []map[string]any
		auths  []string
		paths  []string
		auth   string
		path   string
	)
	wantPCM := buildTestPCM(480, 250)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("decode body %q: %v", raw, err)
		}
		mu.Lock()
		bodies = append(bodies, m)
		auths = append(auths, r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(wantPCM)
	}))
	t.Cleanup(srv.Close)

	cfg := Config{Providers: []Provider{{ID: "p", Dialect: DialectPipeline,
		TTSURL: srv.URL + "/v1/tools/tts", TTSFormat: "deepseek", ttsCredential: "sk-ds-tts"}}}
	ep, err := cfg.TTSFor(context.Background(), &cfg.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	if !ep.Configured() || ep.Format() != SpeechFormatDeepSeek || ep.SpeechURL() != srv.URL+"/v1/tools/tts" || ep.VoicesURL() != "" ||
		ep.DefaultVoice() != deepSeekDefaultVoice || ep.SampleRate() != 24000 {
		t.Fatalf("TTS endpoint = %+v", ep)
	}
	cli := newTTSClient(ttsClientConfig{
		speechURL:   ep.SpeechURL(),
		apiKey:      ep.Key(),
		model:       ep.Model(),
		format:      ep.Format(),
		voice:       ep.DefaultVoice(),
		defaultRate: ep.SampleRate(),
		httpClient:  srv.Client(),
	})

	for _, tc := range []struct {
		text, voice string
		wantVoice   string
	}{
		{"你好", "", deepSeekDefaultVoice},
		{"Hello", "tide", deepSeekTideVoice},
	} {
		var gotPCM []byte
		var gotRate int
		if err := cli.streamPCM(context.Background(), tc.text, tc.voice, func(pcm []byte, rate int) error {
			gotPCM = append(gotPCM, pcm...)
			gotRate = rate
			return nil
		}); err != nil {
			t.Fatalf("streamPCM(%q): %v", tc.text, err)
		}
		if !bytes.Equal(gotPCM, wantPCM) {
			t.Fatalf("PCM mismatch: got %d bytes, want %d bytes", len(gotPCM), len(wantPCM))
		}
		if gotRate != 24000 {
			t.Fatalf("rate = %d, want 24000", gotRate)
		}
		mu.Lock()
		body := bodies[len(bodies)-1]
		auth, path = auths[len(auths)-1], paths[len(paths)-1]
		mu.Unlock()
		if len(body) != 3 || body["text"] != tc.text || body["voice_id"] != tc.wantVoice || body["format"] != "pcm" {
			t.Fatalf("request body = %v, want text, voice_id and format only", body)
		}
		if auth != "Bearer sk-ds-tts" || path != "/v1/tools/tts" {
			t.Fatalf("auth=%q path=%q", auth, path)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (no refusal retries)", len(bodies))
	}
}

func TestDeepSeekTTSVoicesAndDefaultVoice(t *testing.T) {
	var asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		t.Errorf("unexpected network request to %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name        string
		configured  string
		wantDefault string
	}{
		{"unset", "", deepSeekDefaultVoice},
		{"unknown voice falls back to stella", "alloy", deepSeekDefaultVoice},
		{"tide kept", "tide", deepSeekTideVoice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Providers: []Provider{{ID: "p", Dialect: DialectPipeline,
				TTSURL: srv.URL + "/v1/tools/tts", TTSFormat: "deepseek", TTSDefaultVoice: tc.configured,
				ttsCredential: "k"}}}
			ep, err := cfg.TTSFor(context.Background(), &cfg.Providers[0])
			if err != nil {
				t.Fatal(err)
			}
			if ep.DefaultVoice() != tc.wantDefault {
				t.Fatalf("endpoint default voice = %q, want %q", ep.DefaultVoice(), tc.wantDefault)
			}
			cat := newTTSTestCatalog(cfg)
			v, err := cat.voices(context.Background(), "")
			if err != nil || v.Stale || v.Default != tc.wantDefault || ids(v) != "stella,tide" {
				t.Fatalf("voices = %+v err=%v", v, err)
			}
			if v.Voices[0].Gender != "female" || v.Voices[1].Gender != "male" {
				t.Fatalf("voice genders = %+v", v.Voices)
			}
		})
	}
	if asked != 0 {
		t.Fatalf("DeepSeek voices must not request the network: asked=%d", asked)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
