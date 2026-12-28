package voice

import (
	"strconv"
	"strings"
)

// speechEndpointEntry is one row of the stt_services or tts_services entry list. All manifest entry fields are
// strings; numeric/boolean values arrive as text.
type speechEndpointEntry struct {
	ID           string `json:"_id"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	Model        string `json:"model"`
	Format       string `json:"format"`
	Voice        string `json:"voice"`
	SampleRate   string `json:"sample_rate"`
	SendLanguage string `json:"send_language"`
}

// speechEndpoint keeps a parsed endpoint together with the row it came from. Every user-filled row occupies one slot,
// including unusable ones, so the lookup index can never shift onto another row after a blank or bad entry.
type speechEndpoint struct {
	id     string
	name   string
	usable bool
	stt    STTEndpoint
	tts    TTSEndpoint
}

func parseSTTEndpoints(rows []speechEndpointEntry, secrets map[string]string, warnings *[]string) []speechEndpoint {
	out := make([]speechEndpoint, 0, len(rows))
	for _, row := range rows {
		ep := speechEndpoint{id: row.ID, name: row.Name}
		key := strings.TrimSpace(secrets[row.ID])
		url := strings.TrimSpace(row.URL)
		if url != "" {
			parsed, sttWarns := resolveSTT(url, row.Model, key, row.Format)
			for _, w := range sttWarns {
				*warnings = appendOnce(*warnings, w)
			}
			if parsed.Configured() {
				ep.usable = true
				ep.stt = parsed
			} else {
				*warnings = appendOnce(*warnings, WarnSTTURL)
			}
		}
		out = append(out, ep)
	}
	return out
}

func parseTTSEndpoints(rows []speechEndpointEntry, secrets map[string]string, globalRate int, globalLang *bool, warnings *[]string) []speechEndpoint {
	out := make([]speechEndpoint, 0, len(rows))
	for _, row := range rows {
		ep := speechEndpoint{id: row.ID, name: row.Name}
		key := strings.TrimSpace(secrets[row.ID])
		url := strings.TrimSpace(row.URL)
		if url != "" {
			rate := globalRate
			if n, err := strconv.Atoi(strings.TrimSpace(row.SampleRate)); err == nil && n != 0 {
				rate = n
			}
			var lang *bool
			if strings.TrimSpace(row.SendLanguage) != "" {
				v := strings.TrimSpace(row.SendLanguage) != "false"
				lang = &v
			} else if globalLang != nil {
				v := *globalLang
				lang = &v
			}
			parsed, ws := resolveTTS(url, row.Model, row.Voice, rate, lang, key, row.Format)
			for _, w := range ws {
				*warnings = appendOnce(*warnings, w)
			}
			if parsed.Configured() {
				ep.usable = true
				ep.tts = parsed
			}
		}
		out = append(out, ep)
	}
	return out
}

// selectSpeechEndpoint resolves a service row's reference by entry _id or name. An empty reference auto-selects only
// when the user filled exactly one row (counting unusable rows). A referenced row that is unusable, or missing, comes
// back as unusable; the selector never substitutes another row.
func selectSpeechEndpoint(ref string, endpoints []speechEndpoint) speechEndpoint {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if len(endpoints) == 1 {
			return endpoints[0]
		}
		return speechEndpoint{}
	}
	for _, ep := range endpoints {
		if ep.id == ref || ep.name == ref {
			return ep
		}
	}
	return speechEndpoint{}
}

// attachSelectedTTS copies the selected synthesis endpoint onto a provider unless the provider speaks with its own
// audio (ExternalTTS false, as Volcengine).
func attachSelectedTTS(p *Provider, ep speechEndpoint) {
	if !ep.usable || p.ExternalTTS != nil && !*p.ExternalTTS {
		return
	}
	tts := ep.tts
	p.TTSURL = tts.SpeechURL()
	p.TTSModel = tts.Model()
	p.TTSFormat = tts.Format()
	p.TTSDefaultVoice = tts.DefaultVoice()
	p.TTSSampleRate = tts.SampleRate()
	p.ttsCredential = tts.Key()
	p.ttsEndpoint = tts
}
