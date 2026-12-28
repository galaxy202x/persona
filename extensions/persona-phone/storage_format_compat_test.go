package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A preferences file written by a newer schema version must still load its
// known fields, and the next write must return a version-1 file that an older
// build can read after a manual rollback.
func TestPrefsStoreForwardVersionLoadsAndRollsBackOnWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preferences.json")
	future := `{"version":7,"default_device_id":"dev_future_1","future_option":{"nested":[1,2,3]}}`
	if err := os.WriteFile(path, []byte(future), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPrefsStore(dir)
	if err != nil {
		t.Fatalf("openPrefsStore future version: %v", err)
	}
	if got := store.DefaultDeviceID(); got != "dev_future_1" {
		t.Fatalf("future prefs default = %q, want dev_future_1", got)
	}
	if err := store.SetDefaultDeviceID("dev_future_1"); err != nil {
		t.Fatalf("rewrite prefs: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("rewritten prefs invalid JSON: %v", err)
	}
	if raw["version"] != float64(prefsSchemaVersion) || raw["default_device_id"] != "dev_future_1" {
		t.Fatalf("rewritten prefs = %v, want version %d and preserved default", raw, prefsSchemaVersion)
	}
	if _, hasUnknown := raw["future_option"]; hasUnknown {
		t.Fatalf("rollback rewrite kept unknown future field: %v", raw)
	}
	reopened, err := openPrefsStore(dir)
	if err != nil || reopened.DefaultDeviceID() != "dev_future_1" {
		t.Fatalf("reopen rewritten prefs = (%v, %v)", reopened, err)
	}
}

// Duplicate JSON keys follow encoding/json semantics: the last value wins.
func TestPrefsAndReceiptJSONDuplicateKeysMatchEncodingJSON(t *testing.T) {
	prefsDir := t.TempDir()
	prefsPayload := `{"version":1,"default_device_id":"dev_first","default_device_id":"dev_last"}`
	if err := os.WriteFile(filepath.Join(prefsDir, "preferences.json"), []byte(prefsPayload), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPrefsStore(prefsDir)
	if err != nil {
		t.Fatalf("openPrefsStore duplicate keys: %v", err)
	}
	if got := store.DefaultDeviceID(); got != "dev_last" {
		t.Fatalf("duplicate default_device_id loaded %q, want last value dev_last", got)
	}

	receiptsDir := t.TempDir()
	receiptsPayload := `{"dev_1:req_1":{"key":"k","status":"pending"},"dev_1:req_1":{"key":"k","status":"done","text":"final"}}`
	if err := os.WriteFile(filepath.Join(receiptsDir, "write-receipts.json"), []byte(receiptsPayload), 0600); err != nil {
		t.Fatal(err)
	}
	receipts, err := openWriteStore(receiptsDir)
	if err != nil {
		t.Fatalf("openWriteStore duplicate keys: %v", err)
	}
	text, err := receipts.commit("dev_1:req_1", "k", func() (string, error) {
		t.Fatal("duplicate-key replay executed callback")
		return "", nil
	})
	if err != nil || text != "final" {
		t.Fatalf("duplicate-key receipt replay = (%q, %v), want final", text, err)
	}
}
