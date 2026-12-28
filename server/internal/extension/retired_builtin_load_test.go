package extension

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

const retiredWireManifest = `{
	"manifest_version": 1,
	"id": "retired-wire",
	"name": "Retired wire",
	"version": "1.0.0",
	"engines": {"extension_protocol": 1},
	"runtime": {"command": "retired-wire", "rpc": "stdio", "http": true},
	"activation_events": ["on_startup"],
	"permissions": {},
	"contributes": {"api": [{"id": "retired-wire", "prefix": "retired-wire"}]}
}`

type retiredBackfillCall struct {
	id        string
	moduleOff bool
}

type retiredBackfillStore struct {
	*memStore
	calls    []retiredBackfillCall
	writeRow bool
}

func (s *retiredBackfillStore) BackfillRetiredBuiltin(_ context.Context, id string, manifest json.RawMessage, moduleOff bool) (bool, error) {
	s.calls = append(s.calls, retiredBackfillCall{id: id, moduleOff: moduleOff})
	if !s.writeRow {
		return false, nil
	}
	m, err := Parse(manifest)
	if err != nil {
		return false, err
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := Record{
		ID: id, Source: SourceBuiltin, Version: m.Version, Manifest: manifest,
		Granted: m.Permissions, GrantedDigest: Digest(m), Enabled: true, Config: json.RawMessage(`{}`),
		InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := s.PutExtension(context.Background(), row); err != nil {
		return false, err
	}
	return true, nil
}

func withRetiredRegistryEntries(t *testing.T, entries map[string]string) {
	t.Helper()
	old := retiredBuiltins
	manifests := make(map[string]json.RawMessage, len(entries))
	for id, manifest := range entries {
		manifests[id] = json.RawMessage(manifest)
	}
	SetRetiredBuiltinManifests(manifests)
	t.Cleanup(func() { setRetiredBuiltinsForTest(old) })
}

// TestLoadBackfillsBeforeRowsRead proves the step runs before Load reads the
// table and that the row it writes is then set aside as the orphan the existing
// takeover lists.
func TestLoadBackfillsBeforeRowsRead(t *testing.T) {
	withRetiredRegistryEntries(t, map[string]string{"retired-wire": retiredWireManifest})
	store := &retiredBackfillStore{memStore: newMemStore(), writeRow: true}
	reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)

	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 1 || store.calls[0].id != "retired-wire" || store.calls[0].moduleOff {
		t.Fatalf("backfill calls = %+v, want one on-module call", store.calls)
	}
	orphan := reg.Orphan("retired-wire")
	if orphan == nil {
		t.Fatal("backfilled row was not loaded as an orphan")
	}
	if !orphan.Record.Enabled || orphan.Record.Source != SourceBuiltin {
		t.Fatalf("orphan shape wrong: %+v", orphan.Record)
	}
}

// TestLoadBackfillPassesModuleHold proves the registry's effective module hold
// is handed to the store's guard.
func TestLoadBackfillPassesModuleHold(t *testing.T) {
	withRetiredRegistryEntries(t, map[string]string{"retired-wire": retiredWireManifest})
	store := &retiredBackfillStore{memStore: newMemStore()}
	reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)
	reg.HoldModule("retired-wire", true)

	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 1 || !store.calls[0].moduleOff {
		t.Fatalf("calls = %+v, want moduleOff=true", store.calls)
	}
}

// TestLoadBackfillSkipsCompiledBuiltin proves an entry whose built-in is still
// registered in this build is completely inert: the store is never called.
func TestLoadBackfillSkipsCompiledBuiltin(t *testing.T) {
	withRetiredRegistryEntries(t, map[string]string{"retired-wire": retiredWireManifest})
	store := &retiredBackfillStore{memStore: newMemStore()}
	reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)
	m, err := Parse([]byte(retiredWireManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}

	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("compiled built-in must be inert, got calls %+v", store.calls)
	}
	if reg.Orphan("retired-wire") != nil {
		t.Fatal("a compiled built-in must not be treated as an orphan")
	}
}

// TestLoadBackfillSkipsCompiledHeldBuiltin proves a compiled but switched-off
// built-in is still inert (the presence guard wins over the off guard).
func TestLoadBackfillSkipsCompiledHeldBuiltin(t *testing.T) {
	withRetiredRegistryEntries(t, map[string]string{"retired-wire": retiredWireManifest})
	store := &retiredBackfillStore{memStore: newMemStore()}
	reg := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)
	reg.HoldBuiltin("retired-wire")

	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("compiled held built-in must be inert, got calls %+v", store.calls)
	}
}
