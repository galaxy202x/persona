package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
)

// TestColdPathConfined covers the per-machine cold index filename: normal
// machine IDs keep their stable name (including percent-encoded IPv6 hosts),
// while traversal, absolute paths, separators, NUL bytes and escaping symlinks
// cannot leave the cold directory.
func TestColdPathConfined(t *testing.T) {
	s := newStore(t.TempDir())
	root := filepath.Join(s.dir, coldDir)

	got, err := s.coldPath("local")
	if err != nil {
		t.Fatalf("valid id rejected: %v", err)
	}
	if want := filepath.Join(root, "local.json"); got != want {
		t.Fatalf("coldPath(local) = %q, want %q", got, want)
	}

	// IPv6 literals keep the pre-existing percent-encoded on-disk name.
	got, err = s.coldPath("[::1]")
	if err != nil {
		t.Fatalf("ipv6 id rejected: %v", err)
	}
	if want := filepath.Join(root, url.PathEscape("[::1]")+".json"); got != want {
		t.Fatalf("coldPath([::1]) = %q, want %q", got, want)
	}

	for _, id := range []string{
		"../escape",
		`..\escape`,
		"/etc/passwd",
		"a/b",
		`a\b`,
		"..",
		"a\x00b",
	} {
		p, err := s.coldPath(id)
		if err != nil {
			// JoinUnder may reject outright; that is also confinement.
			if !errors.Is(err, pluginkit.ErrPathEscape) {
				t.Fatalf("coldPath(%q) error = %v, want ErrPathEscape", id, err)
			}
			continue
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			t.Fatalf("coldPath(%q) escaped root: %q (rel=%q)", id, p, rel)
		}
		if filepath.Dir(p) != root {
			t.Fatalf("coldPath(%q) introduced a subdirectory: %q", id, p)
		}
		if base := filepath.Base(p); strings.ContainsAny(base, `/\`) {
			t.Fatalf("coldPath(%q) kept a separator in the basename: %q", id, base)
		}
		if want := url.PathEscape(id) + ".json"; filepath.Base(p) != want {
			t.Fatalf("coldPath(%q) basename = %q, want %q", id, filepath.Base(p), want)
		}
	}

	// A symlink at the cold filename pointing outside must be rejected.
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, url.PathEscape("linked")+".json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.coldPath("linked"); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink escape error = %v, want ErrPathEscape", err)
	}
}

// TestColdStoreRoundTripAndTamperedKey exercises the real write/read/delete
// sinks and proves a traversal-shaped key loaded from state JSON is encoded
// into the cold directory rather than written next to it.
func TestColdStoreRoundTripAndTamperedKey(t *testing.T) {
	s := newStore(t.TempDir())
	root := filepath.Join(s.dir, coldDir)

	st := &State{
		Cold:     map[string]*ColdCatalog{"local": {}},
		coldGone: map[string]bool{},
	}
	if err := s.saveCold(st); err != nil {
		t.Fatalf("saveCold: %v", err)
	}
	if c := s.loadCold("local"); c == nil {
		t.Fatal("loadCold returned nil after save")
	}
	if _, err := os.Stat(filepath.Join(root, "local.json")); err != nil {
		t.Fatalf("cold file missing: %v", err)
	}

	// A traversal-shaped key must stay inside the cold directory.
	tampered := &State{
		Cold:     map[string]*ColdCatalog{"../escape": {}},
		coldGone: map[string]bool{},
	}
	if err := s.saveCold(tampered); err != nil {
		t.Fatalf("saveCold tampered key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "escape.json")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside cold dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, url.PathEscape("../escape")+".json")); err != nil {
		t.Fatalf("escaped cold file missing: %v", err)
	}

	// Dropping a machine removes its confined file.
	drop := &State{coldGone: map[string]bool{"local": true}}
	if err := s.saveCold(drop); err != nil {
		t.Fatalf("saveCold drop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "local.json")); !os.IsNotExist(err) {
		t.Fatalf("dropped cold file still present: %v", err)
	}
}

// TestIsConcreteHostRejectsPathInjection pins the external tool-input
// boundary for machine IDs before they ever reach the filesystem.
func TestIsConcreteHostRejectsPathInjection(t *testing.T) {
	for _, bad := range []string{
		"",
		"../escape",
		`..\escape`,
		"/etc/passwd",
		"a/b",
		"a\\b",
		"-flag",
		"bad name",
	} {
		if IsConcreteHost(bad) {
			t.Fatalf("IsConcreteHost(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"local", "host.example", "host.example:22", "[::1]", "192.0.2.1"} {
		if !IsConcreteHost(good) {
			t.Fatalf("IsConcreteHost(%q) = false, want true", good)
		}
	}
}
