//persona:layer application
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The built-in OpenAI-compatible speech extension, `personad openai-speech`
// (docs/extensions/openai-speech.md): supports any OpenAI-compatible or local
// speech server (such as Whisper, Speaches, Kokoro, or OpenAI) for hub meeting
// transcription, dictation, and reading meeting answers aloud. An API key is
// optional so keyless local servers work out of the box.

const (
	ExtensionID               = "openai-speech"
	TranscriptionContribution = "openai"
	SpeechContribution        = "openai"
	SecretKey                 = "key"
)

const (
	defaultSTTModel      = "whisper-1"
	defaultTTSModel      = "tts-1"
	defaultTTSVoice      = "alloy"
	defaultTTSSampleRate = 24000
	minTTSSampleRate     = 8000
	maxTTSSampleRate     = 48000
	defaultVADSilenceMS  = 700
	minVADSilenceMS      = 200
	maxVADSilenceMS      = 3000
	defaultLiveWindowS   = 15
	minLiveWindowS       = 3
	maxLiveWindowS       = 60
)

type settingsForm struct {
	STTURL        string           `json:"stt_url"`
	STTModel      string           `json:"stt_model"`
	TTSURL        string           `json:"tts_url"`
	TTSModel      string           `json:"tts_model"`
	TTSVoice      string           `json:"tts_voice"`
	TTSSampleRate int              `json:"tts_sample_rate"`
	ReadAnswers   *bool            `json:"read_answers"`
	Advanced      advancedSettings `json:"advanced"`
}

type advancedSettings struct {
	Language     string `json:"language"`
	VADSilenceMS int    `json:"vad_silence_ms"`
	LiveWindowS  int    `json:"live_window_s"`
}

// decodeForm strictly decodes the settings object. Empty input and an explicit
// null both mean the built-in defaults (the hub may send config: null);
// malformed/duplicate/trailing JSON and a known key with wrong case are rejected
// so a bad save cannot silently fall back to empty settings. Unknown additive
// keys are allowed for forward compatibility.
func decodeForm(raw json.RawMessage) (settingsForm, error) {
	var f settingsForm
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return f, nil
	}
	if err := checkStrictJSONObject(data, maxConfigBytes); err != nil {
		return f, err
	}
	if err := validateSchemaKeys(data, reflect.TypeOf(settingsForm{})); err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, errInvalidConfig
	}
	if err := f.validate(); err != nil {
		return f, err
	}
	return f, nil
}

func validSecret(key string) error {
	if key == "" {
		return nil
	}
	if !validBoundedText(key, maxSecretRunes, false) {
		return errInvalidConfig
	}
	return nil
}

// validate checks the free-form settings values the schema bounds but the hub
// does not enforce on every transport path.
func (f settingsForm) validate() error {
	if f.STTURL != "" {
		if _, err := resolveSTTURL(f.STTURL); err != nil {
			return err
		}
	}
	if f.TTSURL != "" {
		if _, _, err := resolveTTSURL(f.TTSURL, f.STTURL); err != nil {
			return err
		}
	}
	// The manifest bounds these free-form identifiers by rune count only and
	// the hub schema adds no pattern, so ordinary internal spaces are accepted
	// (for example a local model id such as "local whisper model"). Unlike the
	// spoken text they are single-line values sent upstream: tabs and line
	// breaks are rejected along with control/BiDi marks, which could otherwise
	// split a request field or spoof display and log output.
	if !validSingleLineSetting(strings.TrimSpace(f.STTModel), maxModelRunes) {
		return errInvalidConfig
	}
	if !validSingleLineSetting(strings.TrimSpace(f.TTSModel), maxModelRunes) {
		return errInvalidConfig
	}
	if v := strings.TrimSpace(f.TTSVoice); v != "" && !validSingleLineSetting(v, maxVoiceRunes) {
		return errInvalidConfig
	}
	if lang := strings.TrimSpace(f.Advanced.Language); lang != "" {
		if len([]rune(lang)) > maxLanguageRunes || !languagePattern.MatchString(lang) {
			return errInvalidConfig
		}
	}
	return nil
}

// validSingleLineSetting bounds a saved model/voice identifier. Ordinary
// spaces are allowed, while line breaks, tabs and other control/BiDi marks
// are rejected. validBoundedText's free-text mode deliberately exempts line
// breaks for spoken content, so that exemption must not apply here.
func validSingleLineSetting(s string, maxRunes int) bool {
	if !validBoundedText(s, maxRunes, true) {
		return false
	}
	if strings.ContainsAny(s, "\t\n\r") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Cf, r) })
}

func (f settingsForm) readAnswers() bool { return f.ReadAnswers == nil || *f.ReadAnswers }

func (f settingsForm) sttModel() string {
	if m := strings.TrimSpace(f.STTModel); m != "" {
		return m
	}
	return defaultSTTModel
}

func (f settingsForm) ttsModel() string {
	if m := strings.TrimSpace(f.TTSModel); m != "" {
		return m
	}
	return defaultTTSModel
}

func (f settingsForm) ttsVoice() string {
	if v := strings.TrimSpace(f.TTSVoice); v != "" {
		return v
	}
	return defaultTTSVoice
}

func (f settingsForm) ttsSampleRate() int {
	if f.TTSSampleRate >= minTTSSampleRate && f.TTSSampleRate <= maxTTSSampleRate {
		return f.TTSSampleRate
	}
	return defaultTTSSampleRate
}

func (f settingsForm) languageHint() string { return strings.TrimSpace(f.Advanced.Language) }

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

func (f settingsForm) sttEndpoint() (string, error) { return resolveSTTURL(f.STTURL) }

func (f settingsForm) ttsEndpoint() (endpoint string, explicit bool, err error) {
	return resolveTTSURL(f.TTSURL, f.STTURL)
}

func parseEndpointURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len([]rune(raw)) > maxURIRunes || hasUnsafeToken(raw) {
		return nil, errors.New("invalid URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return nil, errors.New("invalid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, errors.New("URL must use http or https")
	}
	return u, nil
}

// resolveSTTURL normalizes either a base URL (http://127.0.0.1:8000 or .../v1) or a
// full transcription endpoint URL (.../v1/audio/transcriptions).
func resolveSTTURL(raw string) (string, error) {
	u, err := parseEndpointURL(raw)
	if err != nil || u == nil {
		return "", err
	}
	p := strings.TrimRight(u.Path, "/")
	low := strings.ToLower(p)
	switch {
	case strings.HasSuffix(low, "/audio/transcriptions"):
		u.Path = p
	case strings.HasSuffix(low, "/audio"):
		u.Path = p + "/transcriptions"
	case p == "":
		u.Path = "/v1/audio/transcriptions"
	default:
		u.Path = p + "/audio/transcriptions"
	}
	return u.String(), nil
}

// resolveTTSURL normalizes tts_url when provided, or derives the sibling /audio/speech
// endpoint from stt_url when tts_url is blank.
func resolveTTSURL(ttsRaw, sttRaw string) (endpoint string, explicit bool, err error) {
	if strings.TrimSpace(ttsRaw) != "" {
		u, err := parseEndpointURL(ttsRaw)
		if err != nil {
			return "", true, err
		}
		p := strings.TrimRight(u.Path, "/")
		low := strings.ToLower(p)
		switch {
		case strings.HasSuffix(low, "/audio/speech"):
			u.Path = p
		case strings.HasSuffix(low, "/audio"):
			u.Path = p + "/speech"
		case p == "":
			u.Path = "/v1/audio/speech"
		default:
			u.Path = p + "/audio/speech"
		}
		return u.String(), true, nil
	}
	stt, err := resolveSTTURL(sttRaw)
	if err != nil || stt == "" {
		return "", false, err
	}
	u, err := url.Parse(stt)
	if err != nil {
		return "", false, err
	}
	const suffix = "/audio/transcriptions"
	if len(u.Path) >= len(suffix) && strings.EqualFold(u.Path[len(u.Path)-len(suffix):], suffix) {
		u.Path = u.Path[:len(u.Path)-len(suffix)] + "/audio/speech"
	}
	return u.String(), false, nil
}

// Plugin is one run of the extension with fixed settings and optional API key.
type Plugin struct {
	initMu sync.Mutex // serializes initialization generations and board commits
	cfgMu  sync.RWMutex
	form   settingsForm
	key    string
	lang   string
	gen    uint64
	logger *log.Logger
	client *http.Client
	active map[string][]string
	board  board
	jobs   atomic.Int64
	speaks atomic.Int64
	tests  atomic.Int64
}

// pluginConfig is the consistent view of one generation of runtime settings.
// Every request reads it once so a re-initialization cannot mix old and new
// fields or credentials within a single call.
type pluginConfig struct {
	form   settingsForm
	key    string
	lang   string
	gen    uint64
	active map[string][]string
	client *http.Client
}

func (pl *Plugin) snapshot() pluginConfig {
	pl.cfgMu.RLock()
	defer pl.cfgMu.RUnlock()
	return pluginConfig{
		form:   pl.form,
		key:    pl.key,
		lang:   pl.lang,
		gen:    pl.gen,
		active: pl.active,
		client: pl.client,
	}
}

// recordIfCurrent serializes an in-flight outcome with initialization
// generations: a result from an earlier generation is dropped once a newer
// initialization has installed its settings and status board.
func (pl *Plugin) recordIfCurrent(print, service string, err error, latency time.Duration, source string) {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	pl.board.recordIfCurrent(print, service, err, latency, source)
}

// snapshotBoard reads the active configuration and its status board as one
// generation, so a concurrent initialization cannot pair old settings with the
// new generation's state.
func (pl *Plugin) snapshotBoard() (pluginConfig, *serviceState, *serviceState) {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	cfg := pl.snapshot()
	asr, tts := pl.board.get()
	return cfg, asr, tts
}

// rejectRedirects is the CheckRedirect policy for speech upstream calls: the
// 3xx response is returned to the caller instead of being followed. Every
// speech request carries the API key as a Bearer token when one is configured,
// and Go's default redirect handling would replay that Authorization header
// onto the redirect target.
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
	key = strings.TrimSpace(key)
	return &Plugin{
		form:   form,
		key:    key,
		lang:   language(lang, "en"),
		logger: logger,
		client: newAPIClient(),
		board:  board{print: fingerprint(key, form)},
	}
}

func (pl *Plugin) logf(format string, args ...any) { pl.logger.Printf(format, args...) }

func (pl *Plugin) on(point, cid string) bool {
	cfg := pl.snapshot()
	if cfg.active == nil {
		return true
	}
	return slices.Contains(cfg.active[point], cid)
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
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if err := pl.initialize(init); err != nil {
				return nil, err
			}
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"settings": pl.settings},
		UI:         map[string]ext.Page{StatusPage: {Render: pl.renderStatus, Action: pl.statusAction}},
		HTTP:       pl.Handler(),
	}
}

// initialize applies one initialization generation. Invalid or half-written
// configuration clears the previous credentials, client and status instead of
// leaving the old generation reachable. The hub pointer is intentionally not
// dereferenced: the locale and parameters arrive on the value Init embeds, so a
// typed-nil *ext.Hub cannot panic here.
func (pl *Plugin) initialize(init *ext.Init) error {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	if init == nil {
		pl.clearRuntimeLocked()
		return &ext.Error{Code: "invalid_params", Message: "missing initialization parameters"}
	}
	form, err := decodeForm(init.InitializeParams.Config)
	if err != nil {
		pl.clearRuntimeLocked()
		return &ext.Error{Code: "invalid_params", Message: "invalid openai-speech settings"}
	}
	key := strings.TrimSpace(init.InitializeParams.Secrets[SecretKey])
	if err := validSecret(key); err != nil {
		pl.clearRuntimeLocked()
		return &ext.Error{Code: "invalid_params", Message: "invalid API key"}
	}

	pl.cfgMu.RLock()
	prevLang := pl.lang
	pl.cfgMu.RUnlock()
	lang := language(init.Hub.Locale, prevLang)
	dataDir := init.Info().DataDir
	if dataDir == "" {
		dataDir = ext.Env().Data
	}
	print := fingerprint(key, form)
	// Read the status file before taking the configuration lock; initMu keeps
	// the read and install order aligned with the initialization generation.
	path, asr, tts := pl.board.prepare(dataDir, print)

	pl.cfgMu.Lock()
	old := pl.client
	pl.form = form
	pl.key = key
	pl.lang = lang
	pl.active = init.InitializeParams.Active
	pl.client = newAPIClient()
	pl.gen++
	pl.board.install(print, path, asr, tts)
	pl.cfgMu.Unlock()
	if old != nil {
		old.CloseIdleConnections()
	}
	return nil
}

// clearRuntime removes credentials, settings, the HTTP client and cached status
// for a rejected initialization so a previous generation cannot linger.
func (pl *Plugin) clearRuntime() {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	pl.clearRuntimeLocked()
}

func (pl *Plugin) clearRuntimeLocked() {
	pl.cfgMu.Lock()
	old := pl.client
	pl.form = settingsForm{}
	pl.key = ""
	pl.active = nil
	pl.client = newAPIClient()
	pl.gen++
	pl.board.reset()
	pl.cfgMu.Unlock()
	if old != nil {
		old.CloseIdleConnections()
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
	var p wire.SettingsCheckParams
	if err := decodeStrictObject(raw, maxConfigBytes, &p); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid settings.check parameters"}
	}
	if err := validateSchemaKeys(bytes.TrimSpace(raw), reflect.TypeOf(wire.SettingsCheckParams{})); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid settings.check parameters"}
	}
	key := strings.TrimSpace(p.Secrets[SecretKey])
	if err := validSecret(key); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid API key"}
	}
	form, err := decodeForm(p.Config)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid openai-speech settings"}
	}
	client := pl.snapshot().client
	if p.Proxy != "" {
		proxyClient := ext.SettingsCheckClient(p)
		defer proxyClient.CloseIdleConnections()
		client = proxyClient
	}
	return pl.checkSettings(ctx, form, key, client), nil
}

func since(t time.Time) time.Duration { return time.Since(t).Round(10 * time.Millisecond) }
