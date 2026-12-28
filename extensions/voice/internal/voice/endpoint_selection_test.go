package voice

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// A blank/broken row before the selected one must not shift the selected endpoint to another row.
func TestSelectedEndpointStaysOnItsRow(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"s1","name":"chat","kind":"pipeline","url":"https://chat.example.com/v1","default_model":"m","stt":"A","tts":"A"}],
		"stt_services":[
			{"_id":"x","name":"X","url":""},
			{"_id":"a","name":"A","url":"https://stt-a.example.com/v1"},
			{"_id":"b","name":"B","url":"https://stt-b.example.com/v1"}
		],
		"tts_services":[
			{"_id":"y","name":"Y","url":""},
			{"_id":"ta","name":"A","url":"https://tts-a.example.com"},
			{"_id":"tb","name":"B","url":"https://tts-b.example.com"}
		]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"s1": "K-chat", "a": "K-A", "ta": "K-TA", "b": "K-B", "tb": "K-TB"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("providers=%+v", cfg.Providers)
	}
	p := cfg.Providers[0]
	if p.STTURL != "https://stt-a.example.com/v1/audio/transcriptions" || p.STTKey != "K-A" {
		t.Fatalf("STT shifted: %q key=%q", p.STTURL, p.STTKey)
	}
	if p.TTSURL != "https://tts-a.example.com/v1/audio/speech" || p.ttsCredential != "K-TA" {
		t.Fatalf("TTS shifted: %q key=%q", p.TTSURL, p.ttsCredential)
	}
}

// With more than one user-filled row and no reference, a broken row must not make the parser pick another row.
func TestMultipleRowsDoNotAutoPickUsable(t *testing.T) {
	raw := json.RawMessage(`{
		"services":[{"_id":"s1","kind":"pipeline","url":"https://chat.example.com/v1","default_model":"m"}],
		"stt_services":[
			{"_id":"a","name":"A","url":""},
			{"_id":"b","name":"B","url":"https://stt-b.example.com/v1"}
		],
		"tts_services":[{"_id":"tb","name":"B","url":"https://tts-b.example.com"}]
	}`)
	cfg, err := parseSettings(raw, map[string]string{"s1": "k", "b": "K-B", "tb": "K-TB"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 0 || cfg.Setup != SetupPipelineSTT {
		t.Fatalf("must not fall back to B: providers=%d setup=%q", len(cfg.Providers), cfg.Setup)
	}
}

// An unusable service row reserves its model-id prefix: a later gateway must not be renumbered into it.
func TestUnusableServiceKeepsIDSlot(t *testing.T) {
	raw := json.RawMessage(`{"services":[
		{"_id":"g1","name":"one","kind":"gateway","url":"https://gw-one.example.com/v1"},
		{"_id":"g2","name":"two","kind":"gateway","url":"https://gw-two.example.com/v1"}
	]}`)
	cfg, err := parseSettings(raw, map[string]string{"g2": "K2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("only the second gateway is usable: %+v", cfg.Providers)
	}
	p := cfg.Providers[0]
	if p.ID != "gateway-2" || p.URL != "wss://gw-two.example.com/v1/live" {
		t.Fatalf("second gateway renumbered to %q (%s)", p.ID, p.URL)
	}
}

// Random endpoint rows: the address and key on an attached provider always come from the row the service selected;
// making any row unusable never changes another service's assigned id.
func TestRapidSelectionAndIDStability(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const rows = 3
		type ep struct {
			id, name, url, secret string
			valid                 bool
		}
		stt := make([]ep, rows)
		tts := make([]ep, rows)
		sec := map[string]string{}
		sttRows := []map[string]any{}
		ttsRows := []map[string]any{}
		for i := range rows {
			for _, list := range []struct {
				dst *[]ep
				rows *[]map[string]any
				host string
			}{{&stt, &sttRows, "stt"}, {&tts, &ttsRows, "tts"}} {
				id := rapid.StringMatching(`[a-z0-9]{4}`).Draw(t, "id") + string(rune('a'+i))
				name := "N" + string(rune('A'+i))
				kind := rapid.IntRange(0, 2).Draw(t, "row") // 0 empty, 1 bad, 2 good
				var url string
				valid := kind == 2
				if valid {
					url = "https://" + list.host + rapid.StringMatching(`[a-z0-9]{4}`).Draw(t, "h") + ".example.test/v1"
				} else if kind == 1 {
					url = "ftp://bad.example.test"
				}
				secret := ""
				if rapid.Bool().Draw(t, "key") {
					secret = "K-" + id
					sec[id] = secret
				}
				row := ep{id: id, name: name, url: url, secret: secret, valid: valid && secret != ""}
				*list.dst = append(*list.dst, row)
				*list.rows = append(*list.rows, map[string]any{"_id": id, "name": name, "url": url})
			}
		}
		selectIdx := rapid.IntRange(0, rows-1).Draw(t, "select")
		svc := map[string]any{
			"_id": "s1", "kind": "pipeline", "url": "https://chat.example.test/v1",
			"stt": stt[selectIdx].name, "tts": tts[selectIdx].name,
		}
		raw, _ := json.Marshal(map[string]any{
			"services": []map[string]any{svc},
			"stt_services": sttRows, "tts_services": ttsRows,
		})
		cfg, err := parseSettings(raw, sec)
		if err != nil {
			t.Fatal(err)
		}
		wantSTT, wantTTS := stt[selectIdx], tts[selectIdx]
		if wantSTT.valid && wantTTS.valid {
			if len(cfg.Providers) != 1 {
				t.Fatalf("selected rows valid but providers=%d setup=%q warnings=%v", len(cfg.Providers), cfg.Setup, cfg.Warnings)
			}
			p := cfg.Providers[0]
			if !strings.HasPrefix(p.STTURL, wantSTT.url) || p.STTKey != wantSTT.secret {
				t.Fatalf("STT came from another row: %q %q want %q %q", p.STTURL, p.STTKey, wantSTT.url, wantSTT.secret)
			}
			if !strings.HasPrefix(p.TTSURL, wantTTS.url+"/") || p.ttsCredential != wantTTS.secret {
				t.Fatalf("TTS came from another row: %q %q want %q %q", p.TTSURL, p.ttsCredential, wantTTS.url, wantTTS.secret)
			}
		} else if len(cfg.Providers) != 0 {
			t.Fatalf("selected row unusable but a provider was built: %+v", cfg.Providers)
		}

		// ID stability: assign gateway ids from every row up front; clearing one key must not renumber others.
		gateways := []map[string]any{}
		gwSec := map[string]string{}
		for i := range rows {
			id := "g" + string(rune('a'+i))
			gateways = append(gateways, map[string]any{"_id": id, "kind": "gateway", "url": "https://gw" + string(rune('a'+i)) + ".example.test/v1"})
			if i != selectIdx || rapid.Bool().Draw(t, "keep") {
				gwSec[id] = "K" + id
			}
		}
		graw, _ := json.Marshal(map[string]any{"services": gateways})
		gcfg, gerr := parseSettings(graw, gwSec)
		if gerr != nil {
			t.Fatal(gerr)
		}
		expectedID := func(i int) string {
			if i == 0 {
				return GatewayProvider
			}
			return GatewayProvider + "-" + string(rune('0'+i+1))
		}
		for _, p := range gcfg.Providers {
			idx := strings.TrimPrefix(p.ID, GatewayProvider)
			var i int
			if idx == "" {
				i = 0
			} else {
				n, _ := strconv.Atoi(strings.TrimPrefix(idx, "-"))
				i = n - 1
			}
			if p.ID != expectedID(i) || !strings.Contains(p.URL, "gw"+string(rune('a'+i))+".example.test") {
				t.Fatalf("provider %s (%s) not on its own assigned row %d", p.ID, p.URL, i)
			}
		}
	})
}
