package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// settings is the manifest configuration initialize hands the program. The call services are entry-list rows
// (services); the owner, archive, speech and avatar preferences are global fields. Every credential arrives in the
// secrets map under the owning entry's stable _id (or its legacy fixed secret name, which the host migration keeps as
// the migrated entry's _id).
type settings struct {
	Services []serviceEntry `json:"services"`

	Owner string `json:"owner"`
	Notes string `json:"notes"`

	ArchiveMachine string `json:"archive_machine"`
	ArchiveDir     string `json:"archive_dir"`

	// InputRate is the global microphone rate when an entry does not override it.
	InputRate int `json:"input_rate"`

	// Recognition and synthesis endpoints are their own entry lists, each with its own key bound to its URL.
	STTServices []speechEndpointEntry `json:"stt_services"`
	TTSServices []speechEndpointEntry `json:"tts_services"`
	// Global fallbacks for the migrated single endpoint: sample rate and language hint are non-string legacy fields.
	TTSSampleRate   int   `json:"tts_sample_rate"`
	TTSSendLanguage *bool `json:"tts_send_language,omitempty"`

	// The avatar stage's settings (#29340, avatar_config.go).
	AvatarURL          string   `json:"avatar_url"`
	AvatarDialect      string   `json:"avatar_dialect"`
	AvatarID           string   `json:"avatar_id"`
	AvatarRoomURL      string   `json:"avatar_room_url"`
	AvatarVideo        string   `json:"avatar_video"`
	AvatarListen       bool     `json:"avatar_listen"`
	AvatarListenModels []string `json:"avatar_listen_models"`
}

// serviceEntry is one row of the `services` entry list. The host reserves _id; the other fields are the manifest's
// flat text properties (entry lists allow strings only).
type serviceEntry struct {
	ID           string `json:"_id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	URL          string `json:"url"`
	Models       string `json:"models"`
	DefaultModel string `json:"default_model"`
	InputRate    string `json:"input_rate"`
	// AppID is the optional old-console App ID for a Volcengine entry. A realtime dialogue cannot use old-console
	// credentials; a row that names it is refused (WarnVolcOldConsole) instead of being converted or sent.
	AppID string `json:"app_id"`
	// STT/TTS name the endpoint entries a pipeline call uses (entry name or _id); empty auto-selects only when the
	// user filled exactly one row. A selected but unusable row is never replaced by another row.
	STT string `json:"stt"`
	TTS string `json:"tts"`
}

// legacyServiceID is the _id the host gives the single entry migrated from the old fixed `url`/`key` slot; the
// sealed secret row keeps the name "key". Its model prefix stays "custom".
const legacyServiceID = "key"

// parseSettings builds the one runtime configuration from the settings and the secrets initialize hands over.
func parseSettings(raw json.RawMessage, secrets map[string]string) (Config, error) {
	var s settings
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
	}
	var c Config
	c.Owner, c.Notes = strings.TrimSpace(s.Owner), strings.TrimSpace(s.Notes)
	c.ArchiveMachine, c.ArchiveDir = strings.TrimSpace(s.ArchiveMachine), strings.TrimSpace(s.ArchiveDir)
	if err := c.validateArchive(); err != nil {
		return Config{}, err
	}

	// Recognition and synthesis endpoint lists, each with its own address-bound secret.
	sttEndpoints := parseSTTEndpoints(s.STTServices, secrets, &c.Warnings)
	ttsEndpoints := parseTTSEndpoints(s.TTSServices, secrets, s.TTSSampleRate, s.TTSSendLanguage, &c.Warnings)

	c.AvatarURL = s.AvatarURL
	c.AvatarDialect = s.AvatarDialect
	c.AvatarID = s.AvatarID
	c.AvatarRoomURL = s.AvatarRoomURL
	c.AvatarVideo = s.AvatarVideo
	c.AvatarKey = strings.TrimSpace(secrets["avatar_key"])
	c.AvatarRoomAPIKey = strings.TrimSpace(secrets["avatar_room_api_key"])
	c.AvatarRoomAPISecret = strings.TrimSpace(secrets["avatar_room_api_secret"])
	c.AvatarListen, c.AvatarListenModels = s.AvatarListen, s.AvatarListenModels
	c.validateAvatar()

	// Non-string fields of the old fixed form (the model list and the sample rate) cannot move into a string entry
	// through the host's x-from migration. The migration leaves them at top level; attach them to the legacy entry.
	legacy := decodeLegacyServiceFields(raw)

	// Assign every service row its provider id slot before any usability check, so an unusable row keeps its number
	// and later rows are never renumbered into it.
	usedIDs := map[string]bool{}
	assignedIDs := make([]string, len(s.Services))
	for i := range s.Services {
		kind := normalizeServiceKind(s.Services[i].Kind)
		assignedIDs[i] = uniqueProviderID(providerIDFor(s.Services[i], kind), usedIDs)
	}
	var pipelineMissingSTT, pipelineMissingTTS bool
	var missingURL, missingKey, keyPresent, hasPipeline bool
	for i := range s.Services {
		e := s.Services[i]
		if e.ID == legacyServiceID {
			if e.Models == "" && len(legacy.models) > 0 {
				e.Models = strings.Join(legacy.models, ",")
			}
			if e.InputRate == "" && legacy.inputRate != 0 {
				e.InputRate = strconv.Itoa(legacy.inputRate)
			}
		}
		if e.InputRate == "" && s.InputRate != 0 {
			e.InputRate = strconv.Itoa(s.InputRate)
		}
		kind := normalizeServiceKind(e.Kind)
		key := strings.TrimSpace(secrets[e.ID])
		if key != "" {
			keyPresent = true
		}
		sttEp := selectSpeechEndpoint(e.STT, sttEndpoints)
		ttsEp := selectSpeechEndpoint(e.TTS, ttsEndpoints)
		p, usable := buildServiceProvider(e, kind, key, sttEp, ttsEp, &c.Warnings)
		if !usable {
			if kind == KindPipeline {
				hasPipeline = true
				if !sttEp.usable {
					pipelineMissingSTT = true
				}
				if !ttsEp.usable {
					pipelineMissingTTS = true
				}
			}
			if strings.TrimSpace(e.URL) == "" {
				missingURL = true
			} else if key == "" && !allowsKeylessForm(kind, e.URL) {
				missingKey = true
			}
			continue
		}
		p.ID = assignedIDs[i]
		if err := p.validate(); err != nil {
			c.Warnings = appendOnce(c.Warnings, WarnServiceURL)
			continue
		}
		c.Providers = append(c.Providers, p)
	}

	// Incomplete pipeline endpoints are warnings only while another service is usable; with no provider they are the
	// setup state and add no warning (matching the form's behavior).
	if len(c.Providers) > 0 {
		if pipelineMissingSTT {
			c.Warnings = appendOnce(c.Warnings, WarnPipelineNoSTT)
		}
		if pipelineMissingTTS {
			c.Warnings = appendOnce(c.Warnings, WarnPipelineNoTTS)
		}
	}

	if len(c.Providers) == 0 {
		switch {
		case pipelineMissingSTT && pipelineMissingTTS:
			c.Setup = SetupPipelineSTTAndTTS
		case pipelineMissingSTT:
			c.Setup = SetupPipelineSTT
		case pipelineMissingTTS:
			c.Setup = SetupPipelineTTS
		case missingURL && (keyPresent || hasPipeline):
			c.Setup = SetupURL
		case missingURL:
			c.Setup = SetupURLAndKey
		case missingKey:
			c.Setup = SetupKey
		default:
			c.Setup = SetupURLAndKey
		}
	} else if missingKey {
		// Another service is usable, so an incomplete entry is a warning, not the whole setup state.
		c.Warnings = appendOnce(c.Warnings, WarnFormNoKey)
	}
	return c, nil
}

// normalizeServiceKind maps an empty or unknown kind to the live dialect (the form's old default).
func normalizeServiceKind(raw string) string {
	switch strings.TrimSpace(raw) {
	case KindCodex, KindRealtime, KindGateway, KindVolc, KindPipeline, KindDeepSeek, DialectLive:
		return strings.TrimSpace(raw)
	default:
		return DialectLive
	}
}

// buildServiceProvider turns one entry row into its runtime Provider. usable is false when the row cannot be used
// (bad address, rejected old-console credentials, missing required key or missing pipeline endpoints) and a warning
// was recorded where appropriate. The credential is the entry's own secret; it is never copied from another entry or
// a global slot.
func buildServiceProvider(e serviceEntry, kind, key string, stt, tts speechEndpoint, warnings *[]string) (Provider, bool) {
	name := strings.TrimSpace(e.Name)
	models := parseEntryModels(e.Models, warnings)
	defModel := strings.TrimSpace(e.DefaultModel)
	if defModel != "" && !modelPattern.MatchString(defModel) {
		*warnings = appendOnce(*warnings, WarnServiceModels)
		defModel = ""
	}
	inputRate := parseEntryInputRate(e.InputRate, warnings)
	keyless := key == "" && allowsKeylessForm(kind, e.URL)

	switch kind {
	case KindGateway:
		if strings.TrimSpace(e.URL) == "" {
			return Provider{}, false
		}
		liveURL, ok := GatewayLiveURL(strings.TrimSpace(e.URL))
		if !ok {
			*warnings = appendOnce(*warnings, WarnServiceURL)
			return Provider{}, false
		}
		if key == "" && !keyless {
			return Provider{}, false
		}
		p := Provider{
			Name: name, URL: liveURL, Dialect: DialectCodex, Key: key,
			Models: []string{"gpt-live-1-codex"}, DefaultModel: "gpt-live-1-codex", InputRate: 24000,
		}
		if defModel != "" {
			p.DefaultModel = defModel
		}
		attachSelectedTTS(&p, tts)
		return p, true
	case KindVolc:
		if strings.TrimSpace(e.AppID) != "" {
			*warnings = appendOnce(*warnings, WarnVolcOldConsole)
			return Provider{}, false
		}
		url := strings.TrimSpace(e.URL)
		if url == "" {
			url = volcURL
		}
		if !strings.HasPrefix(url, "wss://") && !strings.HasPrefix(url, "ws://") {
			*warnings = appendOnce(*warnings, WarnServiceURL)
			return Provider{}, false
		}
		if key == "" && !keyless {
			return Provider{}, false
		}
		p := VolcProvider(name, key)
		p.URL = url
		return p, true
	case KindDeepSeek, KindPipeline:
		if strings.TrimSpace(e.URL) == "" {
			if kind == KindDeepSeek {
				e.URL = deepSeekChatURL
			} else {
				return Provider{}, false
			}
		}
		chatURL, _, ok := DerivePipelineChatURL(strings.TrimSpace(e.URL))
		if !ok {
			*warnings = appendOnce(*warnings, WarnServiceURL)
			return Provider{}, false
		}
		chatModel := defModel
		if kind == KindDeepSeek && chatModel == "" {
			chatModel = deepSeekChatModel
		}
		p := Provider{
			Name: name, URL: chatURL, Dialect: DialectPipeline, Key: key,
			Models: models, DefaultModel: chatModel, InputRate: inputRate,
		}
		if kind == KindDeepSeek {
			p.ChatExtra = json.RawMessage(defaultDeepSeekChatExtra)
			if len(p.Models) == 0 && chatModel != "" {
				p.Models = []string{chatModel}
			}
			if name == "" {
				p.Name = deepSeekProviderName
			}
		}
		if stt.usable {
			p.STTURL, p.STTModel, p.STTFormat, p.STTKey = stt.stt.URL(), stt.stt.Model(), stt.stt.Format(), stt.stt.Key()
		}
		attachSelectedTTS(&p, tts)
		if !stt.usable || !tts.usable {
			return Provider{}, false
		}
		return p, true
	default: // live, codex, realtime
		url := strings.TrimSpace(e.URL)
		if url == "" {
			return Provider{}, false
		}
		if !strings.HasPrefix(url, "wss://") && !strings.HasPrefix(url, "ws://") {
			*warnings = appendOnce(*warnings, WarnServiceURL)
			return Provider{}, false
		}
		if key == "" && !keyless {
			return Provider{}, false
		}
		p := Provider{
			Name: name, URL: url, Dialect: kind, Key: key,
			Models: models, DefaultModel: defModel, InputRate: inputRate,
		}
		attachSelectedTTS(&p, tts)
		return p, true
	}
}

// providerIDFor chooses the model-id prefix ("<id>/<model>") of an entry. The migrated fixed slot keeps "custom";
// preset kinds keep their established ids so saved choices (gateway/…, volc/…) resolve; otherwise the entry name is
// used, falling back to a stable suffix of the host _id.
func providerIDFor(e serviceEntry, kind string) string {
	if e.ID == legacyServiceID {
		return FormProvider
	}
	// Preset ids are stable so saved gateway/… and volc/… model choices keep resolving.
	switch kind {
	case KindGateway:
		return GatewayProvider
	case KindVolc:
		return VolcProviderID
	}
	if slug := slugProviderID(e.Name); slug != "" {
		return slug
	}
	switch kind {
	case KindDeepSeek:
		return DeepSeekProviderID
	case KindPipeline:
		return "pipeline"
	case KindCodex:
		return "codex"
	case KindRealtime:
		return "realtime"
	default:
		return "svc-" + shortEntryID(e.ID)
	}
}

// slugProviderID turns a display name into a provider id, or "" when it has no usable ASCII slug.
func slugProviderID(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastDash := false
	for _, r := range name {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == ' ' || r == '.':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 32 {
			break
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" || !providerIDPattern.MatchString(id) {
		return ""
	}
	return id
}

// uniqueProviderID appends -2, -3… when two entries resolve to the same id.
func uniqueProviderID(id string, used map[string]bool) string {
	base := id
	for n := 2; used[id]; n++ {
		suffix := "-" + strconv.Itoa(n)
		keep := 32 - len(suffix)
		if keep < 1 {
			keep = 1
		}
		if len(base) > keep {
			base = base[:keep]
		}
		id = base + suffix
	}
	used[id] = true
	return id
}

func shortEntryID(id string) string {
	id = strings.TrimPrefix(strings.TrimSpace(id), "entry_")
	if len(id) > 12 {
		id = id[:12]
	}
	if id == "" {
		return "entry"
	}
	return id
}

// parseEntryModels reads the comma-separated model list; a JSON array string is accepted for the legacy bridge.
func parseEntryModels(raw string, warnings *[]string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var parts []string
	if strings.HasPrefix(raw, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(raw), &arr); err == nil {
			parts = arr
		}
	}
	if len(parts) == 0 {
		parts = strings.Split(raw, ",")
	}
	var out []string
	for _, m := range parts {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if !modelPattern.MatchString(m) {
			*warnings = appendOnce(*warnings, WarnServiceModels)
			continue
		}
		out = append(out, m)
	}
	return out
}

func parseEntryInputRate(raw string, warnings *[]string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || (n != 16000 && n != 24000) {
		*warnings = appendOnce(*warnings, WarnInputRate)
		return 0
	}
	return n
}

func appendOnce(list []string, code string) []string {
	for _, v := range list {
		if v == code {
			return list
		}
	}
	return append(list, code)
}

func ptr[T any](v T) *T { return &v }

// legacyServiceFields are the non-string fixed fields the host x-from migration cannot move into entry text fields.
type legacyServiceFields struct {
	models    []string
	inputRate int
}

func decodeLegacyServiceFields(raw json.RawMessage) legacyServiceFields {
	var m struct {
		Models    json.RawMessage `json:"models"`
		InputRate json.Number     `json:"input_rate"`
	}
	var out legacyServiceFields
	if err := json.Unmarshal(raw, &m); err != nil {
		return out
	}
	if len(bytes.TrimSpace(m.Models)) > 0 {
		_ = json.Unmarshal(m.Models, &out.models)
	}
	if m.InputRate != "" {
		if n, err := m.InputRate.Int64(); err == nil {
			out.inputRate = int(n)
		}
	}
	return out
}
