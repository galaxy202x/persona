package voice

// DeepSeek's pipeline preset (docs/extensions/deepseek-speech.md): fixed chat, STT and TTS endpoints, one model and
// two supported voices. The package configures the chat service as a `deepseek` entry and the recognition/synthesis
// endpoints as their own `stt_services` / `tts_services` entries, each with its own address-bound key.

const (
	DeepSeekProviderID   = "deepseek"
	deepSeekProviderName = "DeepSeek"
	deepSeekSTTURL       = "https://api.deepseek.com/v1/tools/asr"
	deepSeekTTSURL       = "https://api.deepseek.com/v1/tools/tts"
	deepSeekChatURL      = "https://api.deepseek.com"
	deepSeekChatModel    = "deepseek-flash"
	// defaultDeepSeekChatExtra turns thinking off for the chat step.
	defaultDeepSeekChatExtra = `{"thinking":{"type":"disabled"}}`
)
