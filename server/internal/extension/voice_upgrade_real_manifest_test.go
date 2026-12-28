package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// voiceOldManifest is the published 1.3.1 manifest: the last version whose settings form had top-level models and
// the stt/tts address fields. The current manifest is read from the extension source tree so the test upgrades with
// the exact file that ships.
const voiceOldManifest = "testdata/voice-upgrade/old-persona-extension.json"

// TestVoiceMarketManifestUpgradeMigration runs the real Registry Preview/Upgrade/Rollback flow for the voice
// extension from the 1.3.1 manifest to the current marketplace manifest. The plugin module cannot import
// server/internal; this host-side test proves the saved configuration passes CheckSaved and migrates, while the
// plugin's own tests prove the resulting config parses into the same services, models, rates and keys.
func TestVoiceMarketManifestUpgradeMigration(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	r := NewRegistry(t.TempDir(), store, rot13{}, 202701010000)

	oldRaw, err := os.ReadFile(voiceOldManifest)
	if err != nil {
		t.Fatal(err)
	}
	oldPkg := voicePackageDir(t, oldRaw)
	pv, err := r.Preview(ctx, "dir:"+oldPkg, "")
	if err != nil {
		t.Fatalf("install old voice preview: %v", err)
	}
	if _, err := r.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatalf("install old voice: %v", err)
	}

	// Every field the 1.3.1 form declared, with values users could have saved.
	oldConfig := json.RawMessage(`{
		"url":"wss://live.example.com/v1/live",
		"name":"GPT-Live",
		"dialect":"codex",
		"models":["m1","m2"],
		"default_model":"m1",
		"input_rate":24000,
		"owner":"Owner",
		"notes":"Notes",
		"archive_machine":"mac-1",
		"archive_dir":"/calls",
		"stt_url":"https://stt.example.com/v1",
		"stt_model":"whisper",
		"stt_format":"openai",
		"tts_url":"https://tts.example.com/v1",
		"tts_model":"default",
		"tts_format":"openai",
		"tts_default_voice":"v1",
		"tts_sample_rate":24000,
		"tts_send_language":true,
		"avatar_url":"https://avatar.example.com",
		"avatar_dialect":"generic",
		"avatar_id":"anna",
		"avatar_room_url":"wss://rooms.example.com",
		"avatar_video":"512@25",
		"avatar_listen":true,
		"avatar_listen_models":["m1"]
	}`)
	if err := r.SetConfig(ctx, "voice", oldConfig, "test"); err != nil {
		t.Fatalf("set old config: %v", err)
	}
	secrets := map[string]string{
		"key": "chat-secret", "stt_key": "stt-secret", "tts_key": "tts-secret",
	}
	for name, value := range secrets {
		if err := r.SetSecret(ctx, "voice", name, value, "test"); err != nil {
			t.Fatalf("set secret %s: %v", name, err)
		}
	}
	sealedKeyBefore := store.secrets["voice"]["key"]

	newRaw, err := os.ReadFile("../../../extensions/voice/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	newPkg := voicePackageDir(t, newRaw)
	up, err := r.Preview(ctx, "dir:"+newPkg, "voice")
	if err != nil {
		t.Fatalf("upgrade preview must accept the fully populated 1.3.1 config: %v", err)
	}
	if !up.Upgrade {
		t.Fatal("expected an upgrade preview")
	}
	upgraded, err := r.Upgrade(ctx, "voice", up.ID, up.Digest, "test")
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}

	effective := r.Config(upgraded)
	var got map[string]any
	if err := json.Unmarshal(effective, &got); err != nil {
		t.Fatal(err)
	}
	// The non-string top-level models array survives CheckSaved and stays for the plugin to merge into the entry.
	models, ok := got["models"].([]any)
	if !ok || len(models) != 2 || models[0] != "m1" || models[1] != "m2" {
		t.Fatalf("legacy models not retained: %#v", got["models"])
	}
	if rate, _ := got["tts_sample_rate"].(float64); rate != 24000 {
		t.Fatalf("sample rate lost: %#v", got["tts_sample_rate"])
	}
	services := voiceEntries(t, got, "services")
	if len(services) != 1 || services[0]["_id"] != "key" || services[0]["url"] != "wss://live.example.com/v1/live" {
		t.Fatalf("migrated service entry: %#v", services)
	}
	stt := voiceEntries(t, got, "stt_services")
	if len(stt) != 1 || stt[0]["_id"] != "stt_key" || stt[0]["url"] != "https://stt.example.com/v1" {
		t.Fatalf("migrated stt entry: %#v", stt)
	}
	tts := voiceEntries(t, got, "tts_services")
	if len(tts) != 1 || tts[0]["_id"] != "tts_key" || tts[0]["url"] != "https://tts.example.com/v1" {
		t.Fatalf("migrated tts entry: %#v", tts)
	}

	liveSecrets, err := r.Secrets(ctx, "voice")
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range secrets {
		if liveSecrets[name] != value {
			t.Fatalf("secret %s = %q, want %q (live=%#v)", name, liveSecrets[name], value, liveSecrets)
		}
	}

	// Rollback restores the old saved configuration and keeps the sealed secrets.
	rolledBack, err := r.Rollback(ctx, "voice", "test")
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	var oldSaved map[string]any
	if err := json.Unmarshal(r.SavedConfig(rolledBack), &oldSaved); err != nil {
		t.Fatal(err)
	}
	if ms, _ := oldSaved["models"].([]any); len(ms) != 2 {
		t.Fatalf("rollback lost models: %#v", oldSaved["models"])
	}
	if oldSaved["stt_url"] != "https://stt.example.com/v1" || oldSaved["tts_url"] != "https://tts.example.com/v1" {
		t.Fatalf("rollback lost address fields: %#v", oldSaved)
	}
	if _, exists := oldSaved["services"]; exists {
		t.Fatalf("rollback kept the new entry list: %#v", oldSaved["services"])
	}
	if got := store.secrets["voice"]["key"]; got != sealedKeyBefore {
		t.Fatalf("rollback changed the sealed key secret: %q", got)
	}
}

func voiceEntries(t *testing.T, cfg map[string]any, name string) []map[string]any {
	t.Helper()
	raw, ok := cfg[name].([]any)
	if !ok {
		t.Fatalf("%s missing or not a list: %#v", name, cfg[name])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s entry not an object: %#v", name, item)
		}
		out = append(out, row)
	}
	return out
}

// voicePackageDir writes a manifest into a previewable package directory with executable command placeholders for
// every platform the manifest declares.
func voicePackageDir(t *testing.T, manifestRaw []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), manifestRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Runtime struct {
			Command map[string]string `json:"command"`
		} `json:"runtime"`
	}
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	platforms := make([]string, 0, len(m.Runtime.Command))
	for p := range m.Runtime.Command {
		platforms = append(platforms, p)
	}
	if len(platforms) == 0 {
		platforms = []string{runtime.GOOS + "-" + runtime.GOARCH}
	}
	for _, p := range platforms {
		if err := os.WriteFile(filepath.Join(bin, "voice-"+p), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
