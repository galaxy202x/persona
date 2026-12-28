// Package voice is the voice extension's program: full-duplex voice conversations in the app over a realtime service
// that speaks the GPT-Live wire. It is the Persona hub's former built-in voice program (`personad voice`,
// server/internal/modules/voice), ported as the official marketplace package: the hub starts it as any extension and
// relays /api/v1/extensions/voice/… to the HTTP server it serves on PERSONA_EXTENSION_SOCKET.
//
// The package owns its service settings: the `services` entry list in the extension manifest, each entry one call
// upstream (live/codex/realtime/gateway/volc/pipeline) with its own write-only key bound to the entry's address.
// STT and TTS endpoints for pipeline calls are their own entry lists. It reads no other extension's configuration and
// no host-injected upstream environment.
package voice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// Dialects of the GPT-Live wire.
const (
	// DialectLive: the public GPT-Live API (session.start, session.input_audio.append, session.delegation.created +
	// response.event{function_call}, session.commentary.append), also served by deployments that speak it for their
	// own models. Function tools are declared in the session.
	DialectLive = "live"
	// DialectCodex: what Codex speaks to gpt-live-1-codex (codex-rs "frameless bidi", OpenAI-Alpha: quicksilver=v2):
	// session.update, input_audio.append, delegation.created{item} and delegation.context.append. No function tools:
	// the model hands work over as delegations.
	DialectCodex = "codex"
	// DialectRealtime: the OpenAI Realtime v2 WebSocket wire (/v1/realtime, gpt-realtime / gpt-realtime-mini):
	// session.update, input_audio_buffer.append, response.audio.delta / response.output_audio.delta,
	// conversation.item.create and response.create.
	DialectRealtime = "realtime"
	// DialectVolc: Volcengine's realtime dialogue, Seeduplex (volc_wire.go, #1229): session.create, the key as
	// X-Api-Key, input_audio_buffer.append, conversation.item.create, response.function_call_arguments.done. Its
	// upstream is configured in the package's own `services` entry of kind "volc".
	DialectVolc = "volc"
	// DialectPipeline: cascaded OpenAI-compatible STT (/v1/audio/transcriptions) + streaming Chat Completions
	// (/v1/chat/completions) + streaming TTS (tts_url) over HTTP/HTTPS (pipeline_wire.go, pipeline_link.go, #32085).
	DialectPipeline = "pipeline"
)

// Service kinds are the `services[].kind` values the settings form offers. A kind selects the wire dialect and the
// address/credential handling; `gateway` is the quota gateway preset (a base URL converted to /v1/live, Codex wire),
// `volc` the Seeduplex preset, and `pipeline` the STT + chat + TTS cascade.
const (
	KindLive     = DialectLive
	KindCodex    = DialectCodex
	KindRealtime = DialectRealtime
	KindGateway  = "gateway"
	KindVolc     = DialectVolc
	KindPipeline = DialectPipeline
	// KindDeepSeek is the DeepSeek preset: pipeline dialect with the fixed chat/STT/TTS endpoints and chat extra.
	KindDeepSeek = "deepseek"
)

// Config is the plugin's runtime configuration built from its own `services` entries and global settings
// (parseSettings). It holds the call upstreams the models and the dial path use.
type Config struct {
	Providers []Provider `json:"providers"`
	// Default is the model a conversation uses when the app names none ("<provider>/<model>"); empty: the first
	// provider's default.
	Default string `json:"default,omitempty"`
	// Owner is how the voice model calls the user; Notes is appended to its instructions.
	Owner string `json:"owner,omitempty"`
	Notes string `json:"notes,omitempty"`
	// ArchiveMachine is the computer (its machine id) each call's lines are written to as a Markdown file when the
	// call ends, into ArchiveDir there (default DefaultArchiveDir); empty: calls are not archived (archive.go, #13249).
	ArchiveMachine string `json:"archive_machine,omitempty"`
	ArchiveDir     string `json:"archive_dir,omitempty"`
	// The avatar stage's settings (#29340, avatar_config.go): empty AvatarURL leaves calls without an avatar. The
	// service's key and the room's API key and secret come only from extension secrets (never JSON).
	AvatarURL           string `json:"avatar_url,omitempty"`
	AvatarDialect       string `json:"avatar_dialect,omitempty"`
	AvatarID            string `json:"avatar_id,omitempty"`
	AvatarRoomURL       string `json:"avatar_room_url,omitempty"`
	AvatarVideo         string `json:"avatar_video,omitempty"`
	AvatarKey           string `json:"-"`
	AvatarRoomAPIKey    string `json:"-"`
	AvatarRoomAPISecret string `json:"-"`
	// Hybrid listening (#33626, avatar_listen.go): AvatarListen turns on a second, listen-only session on avatar calls
	// (off by default: it is billed by wall-clock time); it opens only for a model in AvatarListenModels, the models
	// verified to stay silent as listeners ("<model>" or "<provider>/<model>"; empty: none, so the switch alone opens
	// nothing). Both are the form's only, as the rest of the avatar's settings.
	AvatarListen       bool     `json:"avatar_listen,omitempty"`
	AvatarListenModels []string `json:"avatar_listen_models,omitempty"`

	// DataDir is the extension's own data directory (PERSONA_EXTENSION_DATA, which the host makes for it), where it
	// keeps what the avatar service last declared across restarts (avatar_controls_kept.go); "" keeps nothing.
	DataDir string `json:"-"`
	// Setup is what is missing before a conversation can start when no upstream is usable (SetupURLAndKey, SetupKey,
	// SetupURL, SetupPipelineSTT, SetupPipelineTTS, SetupPipelineSTTAndTTS); "" when one is. The plugin runs either way.
	Setup string `json:"-"`
	// Warnings are settings that were not taken (WarnServiceURL, WarnServiceModels, WarnFormNoKey, WarnDefaultUnknown,
	// WarnArchiveDir, WarnSTTURL, WarnSTTModel, WarnPipelineNoSTT, WarnPipelineNoTTS, WarnTTSURL, WarnTTSModel,
	// WarnTTSDefaultVoice, WarnTTSSampleRate, WarnChatHeaders, WarnChatExtra, WarnVolcOldConsole, and the avatar's
	// WarnAvatar…).
	Warnings []string `json:"-"`

	avatar AvatarEndpoint
}

// What a configuration without a usable upstream lacks (Config.Setup).
const (
	SetupURLAndKey         = "url_and_key"          // the form has neither the service's address nor its key
	SetupKey               = "key"                  // the form has the address, not its key
	SetupURL               = "url"                  // the form has a key (or pipeline dialect) but no address
	SetupPipelineSTT       = "pipeline_stt"         // pipeline dialect needs stt_url
	SetupPipelineTTS       = "pipeline_tts"         // pipeline dialect needs tts_url
	SetupPipelineSTTAndTTS = "pipeline_stt_and_tts" // pipeline dialect needs both stt_url and tts_url
)

// Settings that were not taken (Config.Warnings).
const (
	WarnServiceURL     = "service_url"      // a services entry has an unusable address: the entry is skipped
	WarnServiceModels  = "service_models"   // a services entry's model list has an invalid model: it is dropped
	WarnInputRate      = "input_rate"       // a services entry's input_rate is neither 16000 nor 24000: the dialect default is used
	WarnFormNoKey      = "form_no_key"      // one entry has an address without its key while another service is usable
	WarnVolcOldConsole = "volc_old_console" // a Volcengine entry names the old console App ID: realtime credentials refused
	WarnDefaultUnknown = "default_unknown"  // the saved default names no upstream: the first upstream's default instead
	WarnArchiveDir     = "archive_dir"      // archive_dir is neither ~/… nor absolute: calls are not archived
	WarnSTTURL         = "stt_url"          // stt_url is not a valid http(s) URL: pipeline STT is disabled
	WarnSTTModel       = "stt_model"        // stt_model is malformed: "whisper-1" is used instead
	WarnSTTFormat      = "stt_format"       // stt_format is not openai or deepseek: openai is used instead
	WarnPipelineNoSTT  = "pipeline_no_stt"  // pipeline dialect lacks a valid stt_url
	WarnPipelineNoTTS  = "pipeline_no_tts"  // pipeline dialect lacks a valid tts_url
	WarnChatHeaders    = "chat_headers"     // chat_headers has a reserved or invalid header: ignored
	WarnChatExtra      = "chat_extra"       // chat_extra is not a JSON object: ignored
)

// FormProvider is the id of the settings form's upstream: its models are "custom/<model>".
const FormProvider = "custom"

// GatewayProvider is the id of the upstream derived from a quota gateway extension's settings when configured with an API key.
const GatewayProvider = "gateway"

// Provider is one upstream realtime service.
type Provider struct {
	ID      string `json:"id"`             // a-z0-9_-, the prefix of its model ids
	Name    string `json:"name,omitempty"` // shown after the model's name when there are several providers
	URL     string `json:"url"`            // the session socket: wss://<host>/v1/live
	Dialect string `json:"dialect,omitempty"`
	// The credential is the entry's own write-only secret, sent as Authorization: Bearer (or X-Api-Key for volc).
	Key string `json:"key,omitempty"`
	// Models offered; empty lists the service's own (live: GET <url>/models) or the dialect's default.
	Models       []string `json:"models,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	// Tools (live/realtime dialect): declare Persona's function tools in session.start. Some services hand work over
	// only through a declared function (docs/lessons/voice.md "Other behavior"); the public GPT-Live API refuses
	// session.tools, and without them the model's client delegations go to the Persona main conversation, as with the
	// codex dialect. Unset is auto: declared, and a service that refuses them as it starts the session gets the
	// session again without them, which the plugin then remembers for that provider. true or false decides it, with
	// no fallback.
	Tools *bool `json:"tools,omitempty"`
	// InputRate is the microphone's sample rate (16000 or 24000); 0 is the dialect's (live 16000, codex 24000).
	InputRate int `json:"input_rate,omitempty"`
	// STTURL, STTModel, STTFormat and STTKey (secret only) configure the transcription endpoint for DialectPipeline.
	STTURL    string `json:"stt_url,omitempty"`
	STTModel  string `json:"stt_model,omitempty"`
	STTFormat string `json:"stt_format,omitempty"`
	STTKey    string `json:"-"`

	// TTSURL, TTSModel, TTSFormat, TTSDefaultVoice and TTSSampleRate configure this provider's own streaming TTS
	// endpoint (docs/assistant/voice.md "Streaming TTS"); its requests carry the provider's own TTS credential
	// (ttsCredential). An empty TTSURL falls back to the global TTS settings unless ExternalTTS is false: the upstream
	// then speaks with its own audio (Volcengine) and the global external TTS does not replace it.
	TTSURL          string `json:"tts_url,omitempty"`
	TTSModel        string `json:"tts_model,omitempty"`
	TTSFormat       string `json:"tts_format,omitempty"`
	TTSDefaultVoice string `json:"tts_default_voice,omitempty"`
	TTSSampleRate   int    `json:"tts_sample_rate,omitempty"`
	ExternalTTS     *bool  `json:"external_tts,omitempty"`

	// ChatHeaders are extra HTTP headers sent on DialectPipeline Chat Completions requests; Authorization, Content-Type
	// and Accept are never overridden. ChatExtra is a JSON object whose top-level fields are merged into each chat
	// request body; model, messages, stream and tools are never overridden.
	ChatHeaders map[string]string `json:"chat_headers,omitempty"`
	ChatExtra   json.RawMessage   `json:"chat_extra,omitempty"`

	// ttsCredential is the Bearer credential for this provider's own streaming TTS when it differs from the upstream's
	// credential: the pipeline STT/TTS endpoint list secret. Never read from or written to JSON.
	ttsCredential string
	// ttsEndpoint is the resolved TTS endpoint parseSettings selected for this provider (carries the language hint).
	ttsEndpoint TTSEndpoint

	// chatHeadersDropped records that decoded chat_headers held a non-string, null or empty entry, so validation
	// warns.
	chatHeadersDropped bool
}

// UnmarshalJSON decodes a provider, reading chat_headers leniently: an entry whose value is not a JSON string, is
// null, or is empty is dropped and validation records WarnChatHeaders, instead of a decode error stopping the
// extension.
func (p *Provider) UnmarshalJSON(data []byte) error {
	type plain Provider
	raw := struct {
		*plain
		ChatHeaders json.RawMessage `json:"chat_headers"`
	}{plain: (*plain)(p)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.ChatHeaders, p.chatHeadersDropped = nil, false
	if trimmed := bytes.TrimSpace(raw.ChatHeaders); len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw.ChatHeaders, &entries); err != nil || entries == nil {
		p.chatHeadersDropped = true
		return nil
	}
	p.ChatHeaders, p.chatHeadersDropped = lenientChatHeaders(entries)
	return nil
}

// lenientChatHeaders reads chat_headers entries one by one: an entry whose value is not a JSON string, is null or is
// empty is dropped and reported, while the other entries are kept.
func lenientChatHeaders(entries map[string]json.RawMessage) (map[string]string, bool) {
	headers := make(map[string]string, len(entries))
	dropped := false
	for k, v := range entries {
		var s string
		if string(bytes.TrimSpace(v)) == "null" || json.Unmarshal(v, &s) != nil || s == "" {
			dropped = true
			continue
		}
		headers[k] = s
	}
	if len(headers) == 0 {
		return nil, dropped
	}
	return headers, dropped
}

var (
	providerIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	modelPattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	voicePattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
)

// FromSettings is the configuration of the settings and secrets initialize hands over (Init.Config, Init.Secrets).
// The package reads only its own settings and secrets; it never reads host-injected upstream environment.
func FromSettings(form json.RawMessage, secrets map[string]string) (Config, error) {
	cfg, err := parseSettings(form, secrets)
	if err != nil {
		return cfg, err
	}
	cfg.DataDir = os.Getenv("PERSONA_EXTENSION_DATA")
	return cfg, nil
}

// isLoopbackHost reports whether h is a loopback host on this machine (127.0.0.1, localhost or ::1).
func isLoopbackHost(h string) bool {
	switch strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(h), "[]"), ".")) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// GatewayLiveURL converts a quota gateway_url (https:// or loopback http://127.0.0.1 / localhost / [::1])
// into its /v1/live WebSocket URL. Returns "", false for invalid or non-loopback http:// URLs.
func GatewayLiveURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	var scheme string
	switch strings.ToLower(u.Scheme) {
	case "https":
		scheme = "wss"
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", false
		}
		scheme = "ws"
	default:
		return "", false
	}
	basePath := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/openai/v1", "/backend-api/codex", "/v1"} {
		if strings.HasSuffix(basePath, suffix) {
			basePath = strings.TrimSuffix(basePath, suffix)
			break
		}
	}
	return scheme + "://" + u.Host + basePath + "/v1/live", true
}

// validate checks the runtime configuration's archive, avatar and providers.
func (c *Config) validate() error {
	if len(c.Providers) == 0 {
		return errors.New("config: no providers")
	}
	if err := c.validateArchive(); err != nil {
		return err
	}
	c.validateAvatar()
	return c.validateProviders()
}

// cleanArchiveDir normalizes a non-empty archive_dir (~, ~/…, or /…) for remote file writes.
// It returns "", false when d is relative or contains any ".." path segment.
func cleanArchiveDir(d string) (string, bool) {
	d = strings.TrimSpace(d)
	var root, rest string
	switch {
	case d == "~":
		return "~", true
	case strings.HasPrefix(d, "~/"):
		root, rest = "~", d[2:]
	case strings.HasPrefix(d, "/"):
		root, rest = "/", d[1:]
	default:
		return "", false
	}
	var parts []string
	for _, seg := range strings.Split(rest, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", false
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return root, true
	}
	if root == "/" {
		return "/" + strings.Join(parts, "/"), true
	}
	return "~/" + strings.Join(parts, "/"), true
}

// validateArchive: the archive's folder is in the home (~ or ~/…) or absolute, with no ".." segments, as the
// computer's file writes take it; any other turns the archive off (WarnArchiveDir) and leaves the rest of the
// configuration as it is.
func (c *Config) validateArchive() error {
	c.ArchiveMachine, c.ArchiveDir = strings.TrimSpace(c.ArchiveMachine), strings.TrimSpace(c.ArchiveDir)
	if c.ArchiveDir == "" {
		return nil
	}
	clean, ok := cleanArchiveDir(c.ArchiveDir)
	if !ok {
		c.ArchiveMachine, c.ArchiveDir = "", ""
		c.Warnings = append(c.Warnings, WarnArchiveDir)
		return nil
	}
	c.ArchiveDir = clean
	return nil
}

// validateProviders checks each upstream and that no two share an id.
func (c *Config) validateProviders() error {
	seen := map[string]bool{}
	for i := range c.Providers {
		p := &c.Providers[i]
		if _, ok := normalizeSpeechFormat(p.STTFormat); !ok {
			c.Warnings = append(c.Warnings, WarnSTTFormat)
		}
		if _, ok := normalizeSpeechFormat(p.TTSFormat); !ok {
			c.Warnings = append(c.Warnings, WarnTTSFormat)
		}
		c.validateProviderChat(p)
		if err := p.validate(); err != nil {
			return err
		}
		if seen[p.ID] {
			return fmt.Errorf("config: provider %s twice", p.ID)
		}
		seen[p.ID] = true
	}
	return nil
}

// validateProviderChat drops reserved or malformed chat_headers and a chat_extra that is not a JSON object, recording
// a warning when anything was left out.
func (c *Config) validateProviderChat(p *Provider) {
	if p.chatHeadersDropped || len(p.ChatHeaders) > 0 {
		clean := make(map[string]string, len(p.ChatHeaders))
		skipped := p.chatHeadersDropped
		for k, v := range p.ChatHeaders {
			if reservedChatHeader(k) || !validHeaderName(k) || !validHeaderValue(v) {
				skipped = true
				continue
			}
			clean[k] = v
		}
		if len(clean) == 0 {
			p.ChatHeaders = nil
		} else {
			p.ChatHeaders = clean
		}
		p.chatHeadersDropped = skipped
		if skipped && !slices.Contains(c.Warnings, WarnChatHeaders) {
			c.Warnings = append(c.Warnings, WarnChatHeaders)
		}
	}
	if raw := bytes.TrimSpace(p.ChatExtra); len(raw) > 0 {
		if string(raw) == "null" {
			p.ChatExtra = nil
			return
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			p.ChatExtra = nil
			if !slices.Contains(c.Warnings, WarnChatExtra) {
				c.Warnings = append(c.Warnings, WarnChatExtra)
			}
			return
		}
		p.ChatExtra = append(json.RawMessage(nil), raw...)
	}
}

// reservedChatHeader reports whether k is a header the pipeline sets itself and chat_headers may not override.
func reservedChatHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "authorization", "content-type", "accept":
		return true
	}
	return false
}

// validHeaderName reports whether s is a non-empty HTTP header field name (RFC 7230 token).
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}

// validHeaderValue reports whether s has no character an HTTP header value cannot carry.
func validHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x7f || (c < 0x20 && c != '\t') {
			return false
		}
	}
	return true
}

// validate checks one upstream and fills in its dialect.
func (p *Provider) validate() error {
	if !providerIDPattern.MatchString(p.ID) {
		return fmt.Errorf("config: provider id %q: a-z0-9_-, at most 32", p.ID)
	}
	if p.Dialect == "" {
		if u, err := url.Parse(p.URL); err == nil && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/realtime") {
			p.Dialect = DialectRealtime
		} else {
			p.Dialect = DialectLive
		}
	}
	if p.Dialect != DialectLive && p.Dialect != DialectCodex && p.Dialect != DialectRealtime && p.Dialect != DialectVolc && p.Dialect != DialectPipeline {
		return fmt.Errorf("config: provider %s: dialect %q (live, codex, realtime, volc or pipeline)", p.ID, p.Dialect)
	}
	switch p.Dialect {
	case DialectPipeline:
		chatURL, _, ok := DerivePipelineChatURL(p.URL)
		if !ok {
			return fmt.Errorf("config: provider %s: url must be http:// or https://", p.ID)
		}
		p.URL = chatURL
		p.STTFormat, _ = normalizeSpeechFormat(p.STTFormat)
		if p.STTURL != "" {
			sttURL, ok := deriveSTTURL(p.STTURL, p.STTFormat)
			if !ok {
				return fmt.Errorf("config: provider %s: stt_url must be http:// or https://", p.ID)
			}
			p.STTURL = sttURL
		}
		if p.STTModel != "" && !validTTSModel(p.STTModel) {
			return fmt.Errorf("config: provider %s: stt_model %q", p.ID, p.STTModel)
		}
	default:
		if !strings.HasPrefix(p.URL, "wss://") && !strings.HasPrefix(p.URL, "ws://") {
			return fmt.Errorf("config: provider %s: url must be ws:// or wss://", p.ID)
		}
	}
	if p.TTSFormat != "" {
		p.TTSFormat, _ = normalizeSpeechFormat(p.TTSFormat)
	}
	if p.TTSURL != "" {
		if _, _, ok := deriveTTSURLs(p.TTSURL, p.TTSFormat); !ok {
			return fmt.Errorf("config: provider %s: tts_url must be http:// or https://", p.ID)
		}
	}
	if p.TTSModel != "" && !validTTSModel(p.TTSModel) {
		return fmt.Errorf("config: provider %s: tts_model %q", p.ID, p.TTSModel)
	}
	if p.TTSDefaultVoice != "" && !voicePattern.MatchString(p.TTSDefaultVoice) {
		return fmt.Errorf("config: provider %s: tts_default_voice %q", p.ID, p.TTSDefaultVoice)
	}
	if p.TTSSampleRate != 0 && (p.TTSSampleRate < TTSSampleRateMin || p.TTSSampleRate > TTSSampleRateMax) {
		return fmt.Errorf("config: provider %s: tts_sample_rate %d", p.ID, p.TTSSampleRate)
	}
	if p.InputRate != 0 && p.InputRate != 16000 && p.InputRate != 24000 {
		return fmt.Errorf("config: provider %s: input_rate is 16000 or 24000", p.ID)
	}
	for _, m := range append(slices.Clone(p.Models), p.DefaultModel) {
		if m != "" && !modelPattern.MatchString(m) {
			return fmt.Errorf("config: provider %s: model %q", p.ID, m)
		}
	}
	return nil
}

func (p *Provider) name() string {
	if p.Name != "" {
		return p.Name
	}
	return p.ID
}

// toolsMode is whether the provider's sessions declare Persona's function tools, and whether that is auto (Tools
// unset): only then does a session the service refuses them on start again without them (connect).
func (p *Provider) toolsMode() (declare, auto bool) {
	switch {
	case p.Dialect != DialectLive && p.Dialect != DialectRealtime && p.Dialect != DialectVolc && p.Dialect != DialectPipeline:
		return false, false
	case p.Tools == nil:
		return true, true
	}
	return *p.Tools, false
}

func (p *Provider) inputRate() int {
	switch {
	case p.InputRate != 0:
		return p.InputRate
	case p.Dialect == DialectCodex || p.Dialect == DialectRealtime:
		return 24000
	default:
		return 16000
	}
}

// defaultModel is the provider's own default: configured, else the first configured, else the dialect's.
func (p *Provider) defaultModel() string {
	switch {
	case p.DefaultModel != "":
		return p.DefaultModel
	case len(p.Models) > 0:
		return p.Models[0]
	case p.Dialect == DialectCodex:
		return "gpt-live-1-codex"
	case p.Dialect == DialectRealtime:
		return "gpt-realtime"
	case p.Dialect == DialectVolc:
		return volcModel
	}
	return ""
}

// splitModel parses "<provider>/<model>".
func splitModel(id string) (provider, model string, ok bool) {
	provider, model, ok = strings.Cut(id, "/")
	return provider, model, ok && providerIDPattern.MatchString(provider) && modelPattern.MatchString(model)
}
