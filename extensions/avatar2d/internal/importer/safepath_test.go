package importer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImpInsideConfinement(t *testing.T) {
	root := t.TempDir()
	if !impInside(root, filepath.Join(root, "pack", "sheet.png")) {
		t.Error("normal subpath should be inside")
	}
	if !impInside(root, root) {
		t.Error("root itself should count as inside")
	}

	outside := t.TempDir()
	if impInside(root, filepath.Join(outside, "x.png")) {
		t.Error("outside directory accepted")
	}

	// Same-prefix sibling directory.
	base := t.TempDir()
	app := filepath.Join(base, "pack")
	appEvil := filepath.Join(base, "pack-evil")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appEvil, 0o755); err != nil {
		t.Fatal(err)
	}
	if impInside(app, filepath.Join(appEvil, "x.png")) {
		t.Error("same-prefix sibling accepted")
	}

	// Backslash mixed traversal is treated as a separator and rejected.
	if impInside(root, `..\..\outside.png`) {
		t.Error("backslash traversal accepted")
	}
	if impInside(root, `pack\..\..\outside.png`) {
		t.Error("mixed backslash traversal accepted")
	}

	// External symlink escape.
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if impInside(root, filepath.Join(root, "link", "x.png")) {
		t.Error("external symlink escape accepted")
	}
}
