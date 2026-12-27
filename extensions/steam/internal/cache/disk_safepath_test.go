package cache

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
)

func testDisk(t *testing.T) *Disk {
	t.Helper()
	root := t.TempDir()
	return NewDisk(root, 1<<20, map[string]Kind{
		"images": {Files: 8, Size: 1 << 20},
	})
}

func TestDiskResolveRejectsEscapingNames(t *testing.T) {
	d := testDisk(t)

	for _, bad := range []string{
		"../escape",
		"images/../../escape",
		`images\..\..\escape`,
		"/etc/passwd",
		`\etc\passwd`,
	} {
		if _, err := d.resolve(bad); !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("resolve(%q) error = %v, want ErrPathEscape", bad, err)
		}
	}

	name := KeyedName("images", "https://example.com/a.png")
	p, err := d.resolve(name)
	if err != nil {
		t.Fatalf("keyed name rejected: %v", err)
	}
	if want := filepath.Join(d.root, name); p != want {
		t.Fatalf("resolved = %q, want %q", p, want)
	}
}

func TestDiskWriteReadRemoveConfined(t *testing.T) {
	d := testDisk(t)
	name := KeyedName("images", "image-key")
	raw := []byte("payload")

	d.Write(name, 0, raw)
	if got := d.Read(name, 0); string(got) != "payload" {
		t.Fatalf("read = %q, want payload", got)
	}
	if _, err := os.Stat(filepath.Join(d.root, name)); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}

	d.Remove(name, 0)
	if _, err := os.Stat(filepath.Join(d.root, name)); !os.IsNotExist(err) {
		t.Fatalf("cache file still present after remove: %v", err)
	}
}

func TestDiskResolveRejectsEscapingSymlink(t *testing.T) {
	d := testDisk(t)
	dir := filepath.Join(d.root, "images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "cache.bin")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := "images/link.bin"
	if err := os.Symlink(target, filepath.Join(d.root, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.resolve(name); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink resolve error = %v, want ErrPathEscape", err)
	}
}
