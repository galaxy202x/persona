package extension

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The withdrawn node.permissions.agent_runtimes is refused for a new manifest with a readable error: it must never be
// silently ignored or accepted as an empty field.
func TestNodeAgentRuntimesRejected(t *testing.T) {
	raw := withNode(t, func(node, _ map[string]any) {
		node["permissions"] = map[string]any{"agent_runtimes": true}
	})
	_, err := Parse(raw)
	if err == nil {
		t.Fatal("a manifest still declaring node.permissions.agent_runtimes must be rejected")
	}
	if !strings.Contains(err.Error(), "node.permissions.agent_runtimes") {
		t.Fatalf("error must name node.permissions.agent_runtimes, got %v", err)
	}
}

// A manifest stored by v0.26/v0.27 that still carries the field keeps loading from the database row: restore reads
// the old record without failing and without the field in the typed manifest.
func TestStoredNodeAgentRuntimesRecordRestored(t *testing.T) {
	raw := withNode(t, func(node, _ map[string]any) {
		node["permissions"] = map[string]any{"agent_runtimes": true, "files": true}
	})
	m, err := ParseStored(raw)
	if err != nil {
		t.Fatalf("a stored record carrying the withdrawn field must still read: %v", err)
	}
	if m.Node == nil || !m.Node.Permissions.Files {
		t.Fatalf("the rest of the node program must survive restore: %+v", m.Node)
	}
	if _, err := Parse(raw); err == nil {
		t.Fatal("the same manifest as a new install must still be refused")
	}

	// Through the registry restore path (the plugin row the manager loads at startup), with the package directory
	// present so the package-missing problem does not mask the manifest result.
	r, store, _ := newTestRegistry(t)
	dir := filepath.Join(r.dir, "installed", "example-notes", "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	store.rows["example-notes"] = Record{
		ID: "example-notes", Source: SourceInstalled, Version: "1.0.0",
		StorageID: "example-notes", Enabled: true, Manifest: raw,
	}
	p := r.fromRow(store.rows["example-notes"])
	if p.Problem != "" {
		t.Fatalf("restored record must not be marked unreadable: %s", p.Problem)
	}
	if p.Manifest.Node == nil {
		t.Fatal("restored manifest lost its node program")
	}
}
