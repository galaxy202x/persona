//persona:layer application
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The built-in DeepSeek speech extension, `personad deepseek-speech`
// (docs/extensions/deepseek-speech.md): one DeepSeek API key for hub meeting
// transcription, dictation, reading meeting answers aloud, and the voice
// extension's DeepSeek pipeline call upstream. The audio and text pass through;
// the key comes from the hub, sealed there.

const (
	ExtensionID               = "deepseek-speech"
	TranscriptionContribution = "deepseek"
	SpeechContribution        = "deepseek"
	SecretKey                 = "key"
	SecretChatKey             = "chat_key"
)

const (
	voiceStella           = "stella"
	voiceTide             = "tide"
	defaultVADSilenceMS   = 700
	minVADSilenceMS       = 200
	maxVADSilenceMS       = 3000
	defaultLiveWindowS    = 15
	minLiveWindowS        = 3
	maxLiveWindowS        = 110
	ttsSampleRate         = 24000
	maxASRSeconds         = 120
	maxASRBytes           = 8 << 20
	maxTTSBillingChars    = 10000
	setupKey              = "key"
	speechHeaderAudioRate = "X-Persona-Audio-Rate"
)

// The service's fixed speech endpoints; tests point them at a fake.
var (
	deepSeekASRURL = "https://api.deepseek.com/v1/tools/asr"
	deepSeekTTSURL = "https://api.deepseek.com/v1/tools/tts"
)

type settingsForm struct {
	Voice    string           `json:"voice"`
	Advanced advancedSettings `json:"advanced"`
}

type advancedSettings struct {
	VADSilenceMS int `json:"vad_silence_ms"`
	LiveWindowS  int `json:"live_window_s"`
}

func parseForm(raw json.RawMessage) settingsForm {
	var f settingsForm
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &f)
	}
	return f
}

func (f settingsForm) voice() string {
	if strings.EqualFold(strings.TrimSpace(f.Voice), voiceTide) {
		return voiceTide
	}
	return voiceStella
}

func (f settingsForm) vadSilence() time.Duration {
	ms := f.Advanced.VADSilenceMS
	if ms < minVADSilenceMS || ms > maxVADSilenceMS {
		ms = defaultVADSilenceMS
	}
	return time.Duration(ms) * time.Millisecond
}

func (f settingsForm) liveWindow() time.Duration {
	s := f.Advanced.LiveWindowS
	if s < minLiveWindowS || s > maxLiveWindowS {
		s = defaultLiveWindowS
	}
	return time.Duration(s) * time.Second
}

// Plugin is one run of the extension with fixed settings and optional API key.
type Plugin struct {
	form   settingsForm
	key    string
	lang   string
	logger *log.Logger
	client *http.Client
	active map[string][]string
	board  board

	cfgMu  sync.RWMutex
	cfgGen uint64

	jobs   atomic.Int64
	speaks atomic.Int64
	tests  atomic.Int64
}

// rejectRedirects is the CheckRedirect policy for speech upstream calls: the
// 3xx response is returned to the caller instead of being followed. Every
// speech request carries the DeepSeek API key as a Bearer token, and Go's
// default redirect handling would replay that Authorization header onto the
// redirect target.
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// newAPIClient builds the default client for speech upstream calls.
func newAPIClient() *http.Client {
	return &http.Client{CheckRedirect: rejectRedirects}
}

// guardRedirects makes a caller-supplied client safe for key-bearing calls.
// A nil client gets the guarded default. A client without its own redirect
// policy is copied (the caller's client is never mutated) and guarded. A
// client that already defines CheckRedirect is left as the caller set it.
func guardRedirects(client *http.Client) *http.Client {
	if client == nil {
		return newAPIClient()
	}
	if client.CheckRedirect == nil {
		guarded := *client
		guarded.CheckRedirect = rejectRedirects
		return &guarded
	}
	return client
}

func newPlugin(form settingsForm, key string, lang string, logger *log.Logger) *Plugin {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	trimmed := strings.TrimSpace(key)
	return &Plugin{
		form:   form,
		key:    trimmed,
		lang:   language(lang, "en"),
		logger: logger,
		client: newAPIClient(),
		board:  board{print: fingerprint(trimmed, form)},
	}
}

func (pl *Plugin) logf(format string, args ...any) { pl.logger.Printf(format, args...) }

func (pl *Plugin) on(point, cid string) bool {
	snap := pl.snapshot()
	if snap.active == nil {
		return true
	}
	return slices.Contains(snap.active[point], cid)
}

func (pl *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /transcription/{cid}/info", pl.serveTranscriptionInfo)
	mux.HandleFunc("GET /transcription/{cid}/ws", pl.serveTranscriptionWS)
	mux.HandleFunc("GET /speech/{cid}/info", pl.serveSpeechInfo)
	mux.HandleFunc("POST /speech/{cid}/speak", pl.serveSpeak)
	return mux
}

func roleHeaderValues(h http.Header) []string {
	roles := h.Values(wire.HeaderRole)
	var merged []string
	for k, vals := range h {
		if k == wire.HeaderRole || !strings.EqualFold(k, wire.HeaderRole) {
			continue
		}
		if merged == nil {
			merged = append([]string(nil), roles...)
		}
		merged = append(merged, vals...)
	}
	if merged != nil {
		return merged
	}
	return roles
}

func fullCaller(w http.ResponseWriter, r *http.Request) bool {
	roles := roleHeaderValues(r.Header)
	if len(roles) == 0 {
		return true
	}
	if len(roles) != 1 || strings.TrimSpace(roles[0]) != "full" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only a full device or the manager", "code": "forbidden"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func Program() ext.Program {
	pl := newPlugin(settingsForm{}, "", "en", log.New(io.Discard, "", 0))
	return ext.Program{
		ID: ExtensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			form, err := decodeSettingsConfig(init.InitializeParams.Config)
			if err != nil {
				// Never keep a half-parsed form or the previous credential:
				// publish a safe empty configuration and close pooled conns.
				pl.configure(settingsForm{}, "", pl.snapshot().lang, init.InitializeParams.Active)
				pl.board.load("", "")
				return nil, &ext.Error{Code: "invalid_params", Message: "invalid extension configuration"}
			}
			key := normalizedSecret(init.InitializeParams.Secrets[SecretKey])
			lang := language(init.Hub.Locale, pl.snapshot().lang)
			pl.configure(form, key, lang, init.InitializeParams.Active)
			pl.board.load(ext.Env().Data, fingerprint(key, form))
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"settings": pl.settings},
		UI:         map[string]ext.Page{StatusPage: {Render: pl.renderStatus, Action: pl.statusAction}},
		HTTP:       pl.Handler(),
	}
}

func Run(_ context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(manifest)
		return err
	}
	if ext.Env().Socket == "" {
		return errors.New("missing extension HTTP socket")
	}
	ext.Main(Program())
	return nil
}

func (pl *Plugin) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	params, err := decodeSettingsParams(raw)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	form, err := decodeSettingsConfig(params.Config)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	rawKey := strings.TrimSpace(params.Secrets[SecretKey])
	key := normalizedSecret(rawKey)
	if rawKey != "" && key != rawKey {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid API key"}
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	snap := pl.snapshot()
	client := snap.client
	if params.Proxy != "" {
		// The check-only proxy client must not keep pooled connections or the
		// proxy credential alive after settings.check answers.
		proxyClient := ext.SettingsCheckClient(params)
		defer proxyClient.CloseIdleConnections()
		client = proxyClient
	}
	return pl.checkSettings(ctx, form, key, client), nil
}

func since(t time.Time) time.Duration { return time.Since(t).Round(10 * time.Millisecond) }
