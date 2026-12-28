package voice

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// hostOf returns the lowercase host of a ws(s)/http(s) URL.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// Every provider credential belongs to an entry whose address is on the same host; no secret of another entry is
// attached to a provider.
func TestRapidCredentialsStayOnTheirAddress(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kinds := []string{KindLive, KindCodex, KindRealtime, KindGateway, KindVolc}
		n := rapid.IntRange(1, 4).Draw(t, "n")
		type entry struct {
			id, kind, rawURL, secret string
		}
		entries := make([]entry, n)
		secrets := map[string]string{}
		var rows []map[string]any
		for i := range n {
			kind := kinds[rapid.IntRange(0, len(kinds)-1).Draw(t, "kind")]
			host := "h" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "host") + ".example.test"
			var rawURL string
			switch kind {
			case KindGateway:
				rawURL = "https://" + host + "/openai/v1"
			case KindVolc:
				rawURL = volcURL
			default:
				rawURL = "wss://" + host + "/v1/live"
			}
			id := "entry_" + rapid.StringMatching(`[a-f0-9]{26}`).Draw(t, "id")
			secret := "sk-" + rapid.StringMatching(`[A-Za-z0-9]{12}`).Draw(t, "secret")
			entries[i] = entry{id: id, kind: kind, rawURL: rawURL, secret: secret}
			secrets[id] = secret
			rows = append(rows, map[string]any{"_id": id, "kind": kind, "url": rawURL})
		}
		raw, _ := json.Marshal(map[string]any{"services": rows})
		cfg, err := parseSettings(raw, secrets)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range cfg.Providers {
			if p.Key == "" {
				continue
			}
			owner := ""
			for _, e := range entries {
				if e.secret == p.Key {
					owner = e.rawURL
				}
			}
			if owner == "" {
				t.Fatalf("provider %s carries a key no entry owns: %q", p.ID, p.Key)
			}
			if hostOf(owner) != hostOf(p.URL) {
				t.Fatalf("key for %s sent to %s (provider %s)", hostOf(owner), hostOf(p.URL), p.ID)
			}
		}
	})
}

// Changing an entry's address and letting the host clear its secret leaves no provider carrying the old key.
func TestRapidAddressChangeDropsTheOldKey(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		oldHost := "old" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "old") + ".example.test"
		newHost := "new" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "new") + ".example.test"
		oldURL := "wss://" + oldHost + "/v1/live"
		newURL := "wss://" + newHost + "/v1/live"
		secret := "sk-old-" + rapid.StringMatching(`[A-Za-z0-9]{8}`).Draw(t, "key")

		oldRaw, _ := json.Marshal(map[string]any{"services": []map[string]any{{"_id": "entry_x", "kind": "live", "url": oldURL}}})
		before, err := parseSettings(oldRaw, map[string]string{"entry_x": secret})
		if err != nil || len(before.Providers) != 1 || before.Providers[0].Key != secret {
			t.Fatalf("before: %+v err=%v", before.Providers, err)
		}

		// The host deleted the entry secret in the same transaction as the address change.
		newRaw, _ := json.Marshal(map[string]any{"services": []map[string]any{{"_id": "entry_x", "kind": "live", "url": newURL}}})
		after, err := parseSettings(newRaw, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range after.Providers {
			if p.Key == secret {
				t.Fatalf("old key followed the address change to %s", p.URL)
			}
		}
		if len(after.Providers) != 0 {
			t.Fatalf("the changed entry must wait for a new secret: %+v", after.Providers)
		}
	})
}

// An unknown model prefix never resolves to another provider: the session layer stops the call instead.
func TestRapidUnknownModelDoesNotResolveElsewhere(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 3).Draw(t, "n")
		providers := make([]Provider, n)
		ids := map[string]bool{}
		for i := range n {
			id := "p" + rapid.StringMatching(`[a-z0-9]{4}`).Draw(t, "id")
			if ids[id] {
				i--
				continue
			}
			ids[id] = true
			providers[i] = Provider{ID: id, URL: "wss://x.example/v1/live", Dialect: DialectLive, Models: []string{"m"}}
		}
		cfg := Config{Providers: providers}
		cat := &catalog{cfg: &cfg}
		unknown := "missing/" + rapid.StringMatching(`[a-z0-9]{4}`).Draw(t, "model")
		if _, _, err := cat.resolve(context.Background(), unknown); err == nil {
			t.Fatalf("unknown model %s resolved to a provider", unknown)
		}
	})
}

// Pipeline secrets stay on their own endpoints: the chat key is not reused for STT/TTS and vice versa.
func TestRapidPipelineKeysStayOnTheirEndpoints(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sttHost := "stt" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "stt") + ".example.test"
		ttsHost := "tts" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "tts") + ".example.test"
		chatHost := "chat" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "chat") + ".example.test"
		form := map[string]any{
			"services":     []map[string]any{{"_id": "pipe", "kind": "pipeline", "url": "http://" + chatHost + "/v1"}},
			"stt_services": []map[string]any{{"_id": "stt", "url": "http://" + sttHost + "/v1"}},
			"tts_services": []map[string]any{{"_id": "tts", "url": "http://" + ttsHost + "/v1"}},
		}
		raw, _ := json.Marshal(form)
		secrets := map[string]string{"pipe": "chat-key", "stt": "stt-key", "tts": "tts-key"}
		cfg, err := parseSettings(raw, secrets)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Providers) != 1 {
			t.Fatalf("providers=%+v", cfg.Providers)
		}
		p := cfg.Providers[0]
		if p.Key != "chat-key" || p.STTKey != "stt-key" || p.ttsCredential != "tts-key" {
			t.Fatalf("keys crossed: chat=%q stt=%q tts=%q", p.Key, p.STTKey, p.ttsCredential)
		}
	})
}
