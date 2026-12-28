package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestWriteAtomicPersistsPrivateJSON pins the shared atomic write helper: the
// parent directory is 0700, usage.json is 0600, the JSON round-trips, and no
// temporary file remains.
func TestWriteAtomicPersistsPrivateJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	path := filepath.Join(dir, fileName)
	payload := []byte(`{"format":1}`)

	if err := writeAtomic(path, payload); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid JSON: %v: %s", err, data)
	}
	if got["format"] != float64(1) {
		t.Fatalf("JSON did not round-trip: %s", data)
	}

	assertNoAtomicTempFiles(t, dir)
}

// TestWriteAtomicReadOnlyDirPreservesFile pins the failure path: a read-only
// directory returns an error, keeps the previous file byte-for-byte, and leaves
// no temporary file behind.
func TestWriteAtomicReadOnlyDirPreservesFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	path := filepath.Join(dir, fileName)
	original := []byte(`{"format":1}`)
	if err := writeAtomic(path, original); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := writeAtomic(path, []byte(`{"format":2}`)); err == nil {
		t.Fatal("expected the write to fail in a read-only directory")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("write failure leaked host path: %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing file changed after a failed write")
	}
	assertNoAtomicTempFiles(t, dir)
}

// assertNoAtomicTempFiles fails when the directory holds a leftover temporary
// file from the shared writer or the legacy usage.json.*.tmp pattern.
func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.Contains(name, ".tmp") {
			t.Fatalf("temporary file left behind in %s: %s", dir, name)
		}
	}
}

func TestRememberAndRememberZoneAreAtomicAndDoNotFollowSymlink(t *testing.T) {
	base := t.TempDir()
	locDir := filepath.Join(base, "config")
	locPath := filepath.Join(locDir, locName)
	oldLocator := Locator
	Locator = func() string { return locPath }
	t.Cleanup(func() { Locator = oldLocator })

	dataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(locDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Place symlinks at both locator and zone paths pointing to sentinel files.
	// Atomic replacement must replace the symlink entry itself and leave sentinel targets intact.
	locTarget := filepath.Join(base, "loc-sentinel")
	zoneTarget := filepath.Join(base, "zone-sentinel")
	if err := os.WriteFile(locTarget, []byte("untouched-loc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zoneTarget, []byte("untouched-zone"), 0o600); err != nil {
		t.Fatal(err)
	}
	createTestSymlink(t, locTarget, locPath)
	zonePath := filepath.Join(dataDir, zoneFile)
	createTestSymlink(t, zoneTarget, zonePath)

	Remember(dataDir)
	RememberZone(dataDir, "Asia/Shanghai")

	if got, err := os.ReadFile(locTarget); err != nil || string(got) != "untouched-loc" {
		t.Fatalf("Remember followed symlink and modified target: %q (%v)", got, err)
	}
	if got, err := os.ReadFile(zoneTarget); err != nil || string(got) != "untouched-zone" {
		t.Fatalf("RememberZone followed symlink and modified target: %q (%v)", got, err)
	}
	if got, err := Resolve(""); err != nil || got != dataDir {
		t.Fatalf("Resolve = %q (%v), want %q", got, err, dataDir)
	}
	if got := Zone(dataDir).String(); got != "Asia/Shanghai" {
		t.Fatalf("Zone = %q, want Asia/Shanghai", got)
	}
	// Concurrent readers must never see a truncated zone file while RememberZone updates it.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 40; i++ {
			if i%2 == 0 {
				RememberZone(dataDir, "Asia/Shanghai")
			} else {
				RememberZone(dataDir, "America/New_York")
			}
		}
	}()
	for i := 0; i < 80; i++ {
		got := Zone(dataDir).String()
		if got != "Asia/Shanghai" && got != "America/New_York" {
			t.Fatalf("concurrent Zone read observed torn/fallback zone %q", got)
		}
	}
	<-done
	assertNoAtomicTempFiles(t, locDir)
	assertNoAtomicTempFiles(t, dataDir)
}
