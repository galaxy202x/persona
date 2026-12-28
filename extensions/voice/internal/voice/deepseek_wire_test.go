package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// A deepseek service entry plus separate STT/TTS entries resolves the fixed DeepSeek speech formats and keeps each
// credential on its own endpoint.
func TestDeepSeekEntryPreset(t *testing.T) {
	const chatKey = "sk-chat-key-0123456789"
	const sttKey = "sk-stt-key-0123456789"
	const ttsKey = "sk-tts-key-0123456789"
	raw := json.RawMessage(`{
		"services":[{"_id":"ds","kind":"deepseek","models":"deepseek-v4.1-flash","default_model":"deepseek-v4.1-flash"}],
		"stt_services":[{"_id":"stt","url":"` + deepSeekSTTURL + `","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"` + deepSeekTTSURL + `","format":"deepseek","voice":"tide"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"ds": chatKey, "stt": sttKey, "tts": ttsKey})
	if err != nil || len(cfg.Providers) != 1 || cfg.Setup != "" {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	p := cfg.Providers[0]
	if p.ID != DeepSeekProviderID || p.Name != deepSeekProviderName || p.Dialect != DialectPipeline {
		t.Fatalf("provider identity: %+v", p)
	}
	if p.URL != "https://api.deepseek.com/v1/chat/completions" || p.Key != chatKey {
		t.Fatalf("chat upstream: url=%q key=%q", p.URL, p.Key)
	}
	if !slices.Equal(p.Models, []string{"deepseek-v4.1-flash"}) || p.DefaultModel != "deepseek-v4.1-flash" {
		t.Fatalf("models: %+v %q", p.Models, p.DefaultModel)
	}
	if p.STTURL != deepSeekSTTURL || p.STTFormat != SpeechFormatDeepSeek || p.STTKey != sttKey {
		t.Fatalf("stt: url=%q format=%q key=%q", p.STTURL, p.STTFormat, p.STTKey)
	}
	if p.TTSURL != deepSeekTTSURL || p.TTSFormat != SpeechFormatDeepSeek ||
		p.TTSDefaultVoice != "tide" || p.ttsCredential != ttsKey {
		t.Fatalf("tts: url=%q format=%q voice=%q key=%q", p.TTSURL, p.TTSFormat, p.TTSDefaultVoice, p.ttsCredential)
	}
	if tts, err := cfg.TTSFor(context.Background(), &p); err != nil || !tts.Configured() || tts.Format() != SpeechFormatDeepSeek ||
		tts.SpeechURL() != p.TTSURL || tts.DefaultVoice() != "tide" || tts.Key() != ttsKey {
		t.Fatalf("resolved call tts: %+v (%v)", tts, err)
	}
}

// Chat and synthesis keys are independent: the chat request carries the service key and TTS carries its own entry key.
func TestDeepSeekChatAndTTSKeysStaySeparate(t *testing.T) {
	ttsAuth := make(chan string, 1)
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ttsAuth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(buildTestPCM(480, 250))
	}))
	t.Cleanup(ttsSrv.Close)
	chatAuth := make(chan string, 1)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chatAuth <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(chatSrv.Close)

	raw := json.RawMessage(`{
		"services":[{"_id":"ds","kind":"deepseek","url":"` + chatSrv.URL + `"}],
		"stt_services":[{"_id":"stt","url":"` + deepSeekSTTURL + `","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"` + ttsSrv.URL + `/v1/tools/tts","format":"deepseek","voice":"tide"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"ds": "chat-key", "stt": "stt-key", "tts": "tts-key"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("providers=%+v", cfg.Providers)
	}
	p := &cfg.Providers[0]

	ep, err := cfg.TTSFor(context.Background(), p)
	if err != nil || !ep.Configured() || ep.Key() != "tts-key" {
		t.Fatalf("TTSFor = %+v, %v, want the TTS entry key", ep, err)
	}
	client := newTTSClient(ttsClientConfig{
		speechURL: ep.SpeechURL(), apiKey: ep.Key(), model: ep.Model(), format: ep.Format(),
		voice: ep.DefaultVoice(), defaultRate: ep.SampleRate(), logf: t.Logf,
	})
	defer client.closeIdle()
	if err := client.streamPCM(context.Background(), "你好", ep.DefaultVoice(), func([]byte, int) error { return nil }); err != nil {
		t.Fatalf("streamPCM: %v", err)
	}
	if got := <-ttsAuth; got != "Bearer tts-key" {
		t.Fatalf("TTS Authorization = %q, want the TTS key", got)
	}

	up, err := newPipelineLink(context.Background(), p, deepSeekChatModel)
	if err != nil {
		t.Fatalf("newPipelineLink: %v", err)
	}
	defer up.CloseNow()
	res, err := up.(*pipelineLink).doChatRequest(context.Background(), deepSeekChatModel,
		[]pipelineChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("doChatRequest: %v", err)
	}
	_ = res.Body.Close()
	if got := <-chatAuth; got != "Bearer chat-key" {
		t.Fatalf("chat Authorization = %q, want the service key", got)
	}
}

func TestDeepSeekEntryDefaults(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"ds","kind":"deepseek"}],
		"stt_services":[{"_id":"stt","url":"` + deepSeekSTTURL + `","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"` + deepSeekTTSURL + `","format":"deepseek"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"ds": "sk-only-key", "stt": "stt", "tts": "tts"})
	if err != nil || len(cfg.Providers) != 1 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	p := cfg.Providers[0]
	if p.URL != "https://api.deepseek.com/v1/chat/completions" || p.Key != "sk-only-key" {
		t.Fatalf("default chat: url=%q key=%q", p.URL, p.Key)
	}
	if p.DefaultModel != deepSeekChatModel || !slices.Equal(p.Models, []string{deepSeekChatModel}) {
		t.Fatalf("default model: %q %v", p.DefaultModel, p.Models)
	}
	if p.TTSDefaultVoice != deepSeekDefaultVoice {
		t.Fatalf("default voice=%q", p.TTSDefaultVoice)
	}
	var extra map[string]map[string]string
	if err := json.Unmarshal(p.ChatExtra, &extra); err != nil || extra["thinking"]["type"] != "disabled" {
		t.Fatalf("default chat extra: %s (%v)", p.ChatExtra, err)
	}
}

func TestDeepSeekEntryAppearsInModelList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-flash"}]}`))
	}))
	defer srv.Close()

	raw := json.RawMessage(`{"services":[
		{"_id":"volc-entry","kind":"volc","url":"` + volcURL + `"},
		{"_id":"ds","kind":"deepseek","url":"` + srv.URL + `","default_model":"deepseek-flash"}],
		"stt_services":[{"_id":"stt","url":"` + deepSeekSTTURL + `","format":"deepseek"}],
		"tts_services":[{"_id":"tts","url":"` + deepSeekTTSURL + `","format":"deepseek"}]}`)
	cfg, err := parseSettings(raw, map[string]string{"volc-entry": "volc-key", "ds": "ds-key", "stt": "stt", "tts": "tts"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 2 || cfg.Providers[0].ID != VolcProviderID || cfg.Providers[1].ID != DeepSeekProviderID {
		t.Fatalf("providers=%+v", cfg.Providers)
	}
	cat := &catalog{cfg: &cfg, logf: func(string, ...any) {}}
	models, def, err := cat.models(context.Background(), cat.logf)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if !slices.Contains(ids, "volc/"+volcModelID()) || !slices.Contains(ids, "deepseek/deepseek-flash") {
		t.Fatalf("model list=%v, want Volcengine and DeepSeek models", ids)
	}
	if def != "volc/"+volcModelID() {
		t.Fatalf("default model=%q, want volc model first", def)
	}
}

func volcModelID() string {
	p := VolcProvider("", "k")
	return p.DefaultModel
}
