package store

import (
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnsafeRefConfinement(t *testing.T) {
	top := t.TempDir()
	sprites := filepath.Join(top, "sprites")
	if err := os.MkdirAll(sprites, 0o755); err != nil {
		t.Fatal(err)
	}
	dirs := []string{top, sprites}

	if unsafeRef("a.png", dirs, top) {
		t.Error("normal pack reference marked unsafe")
	}
	for _, value := range []string{
		"../x.png",
		"a/../../x.png",
		"/etc/x.png",
		`a\..\x.png`,
		`C:/x.png`,
		".",
	} {
		if !unsafeRef(value, dirs, top) {
			t.Errorf("%q should be unsafe", value)
		}
	}

	// A base directory that is a same-prefix sibling of top resolves outside
	// even without a ".." segment in the value.
	base := t.TempDir()
	app := filepath.Join(base, "app")
	appEvil := filepath.Join(base, "app-evil")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appEvil, 0o755); err != nil {
		t.Fatal(err)
	}
	if !unsafeRef("x.png", []string{appEvil}, app) {
		t.Error("same-prefix sibling base directory accepted")
	}

	// A symlinked directory resolving outside top is refused.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(top, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if !unsafeRef("link/x.png", dirs, top) {
		t.Error("external symlink reference accepted")
	}
}

func TestReferencedImagesSkipsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	png := color.NRGBA{R: 1, G: 2, B: 3, A: 255}
	writeGeoPNG(t, filepath.Join(root, "ok.png"), 2, 2, png)
	writeGeoPNG(t, filepath.Join(outside, "evil.png"), 2, 2, png)
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	got := referencedImages(root, [][2]string{
		{"good", "ok.png"},
		{"evil", "link/evil.png"},
	}, "")
	if len(got) != 1 || got[0].rel != "ok.png" {
		t.Fatalf("referenced images = %#v, want only ok.png", got)
	}
}

func TestRemoveTreeKeepsDistinctRejectionMessages(t *testing.T) {
	s, _, outside := newLinksFixture(t)

	err := s.removeTree(filepath.Join(outside, "1"))
	if err == nil || !strings.Contains(err.Error(), "outside the data directory") {
		t.Fatalf("outside removal error = %v, want outside-root message", err)
	}

	err = s.removeTree(s.data)
	if err == nil || !strings.Contains(err.Error(), "data directory itself") {
		t.Fatalf("root removal error = %v, want root-equality message", err)
	}
}

// TestRelativeDataDirConfinement covers a relative data directory. The candidate
// paths and the root stay relative, so unsafeRef must anchor them before
// confinement so the check matches the path the reader actually opens.
func TestRelativeDataDirConfinement(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)

	root := filepath.Join("data", "imports", "pack")
	spriteDir := filepath.Join(root, "sprites")
	if err := os.MkdirAll(spriteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(work, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	// A normal relative reference is accepted and the anchored candidate is the
	// same real file the reader opens.
	relFile := filepath.Join(root, "a.png")
	if err := os.WriteFile(relFile, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if unsafeRef("a.png", []string{root, spriteDir}, top) {
		t.Fatal("normal relative path wrongly flagged as unsafe")
	}
	if _, err := os.ReadFile(filepath.Join(work, relFile)); err != nil {
		t.Fatalf("anchored candidate does not point at the real file: %v", err)
	}

	// Parent traversal is rejected even with a relative root.
	if !unsafeRef("../evil.png", []string{root}, top) {
		t.Error("parent traversal accepted under relative dataDir")
	}

	// A symlink inside the relative tree resolving outside is rejected.
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if !unsafeRef("link/secret.png", []string{root, spriteDir}, top) {
		t.Error("external symlink escape accepted under relative dataDir")
	}
}
