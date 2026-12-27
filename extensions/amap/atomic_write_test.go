package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func newUsageClient(t *testing.T, dir string) *client {
	t.Helper()
	return &client{
		file: filepath.Join(dir, "usage.json"),
		logf: func(string, ...any) {},
		usage: usage{
			Month:  "2026-12",
			Key:    "fingerprint",
			Counts: map[group]int{"geocode": 3},
		},
	}
}

func TestUsageSaveAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := newUsageClient(t, dir)

	c.save()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	path := c.file
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got usage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("usage file is not valid JSON: %v: %s", err, raw)
	}
	if got.Month != "2026-12" || got.Counts["geocode"] != 3 {
		t.Fatalf("persisted usage mismatch: %+v", got)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestUsageSaveFailureKeepsPreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := newUsageClient(t, dir)
	c.save()

	original, err := os.ReadFile(c.file)
	if err != nil {
		t.Fatal(err)
	}

	// Make the directory unwritable so the temp file cannot be created.
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	c.usage.Month = "2099-01"
	c.save()

	got, err := os.ReadFile(c.file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("previous usage file was modified after a failed save")
	}
	if info, err := os.Stat(c.file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
