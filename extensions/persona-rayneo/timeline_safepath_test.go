package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

func safepathLine(key string) line {
	now := time.Now().UnixMilli()
	return line{Key: key, At: now, End: now + 1000, Text: "hello", Session: "session"}
}

// TestSaveLineConfinesRecord pins the timeline journal write sink: a validated
// hex record key lands under <base>/<day>/, while traversal, absolute paths and
// separator injection are rejected before any file is created.
func TestSaveLineConfinesRecord(t *testing.T) {
	base := t.TempDir()
	key := hashID("clip-1")
	if err := saveLine(base, safepathLine(key)); err != nil {
		t.Fatalf("valid record rejected: %v", err)
	}
	day := localDay(time.Now().UnixMilli(), time.UTC)
	if _, err := os.Stat(filepath.Join(base, day, key+".json")); err != nil {
		t.Fatalf("record file missing: %v", err)
	}

	for _, bad := range []string{
		"../escape",
		"/etc/passwd",
		"a/b",
		`a\b`,
		"a//b",
	} {
		if err := saveLine(base, safepathLine(bad)); err == nil {
			t.Fatalf("saveLine(%q) expected rejection", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(base), "escape.json")); !os.IsNotExist(err) {
		t.Fatalf("traversal created a file outside the journal base: %v", err)
	}
}

// TestAnnotationPathConfinesKey checks the annotation path primitive rejects
// escaping fragments and symlinks even though the segment key is not re-parsed
// at this lower layer.
func TestAnnotationPathConfinesKey(t *testing.T) {
	base := t.TempDir()
	from := time.Now().UnixMilli()
	good := segment{From: from, Key: hashID("segment-1")}
	p, err := good.annotationPath(base)
	if err != nil {
		t.Fatalf("valid annotation path rejected: %v", err)
	}
	if want := filepath.Join(base, localDay(from, time.UTC), "note-"+good.Key+".json"); p != want {
		t.Fatalf("annotation path = %q, want %q", p, want)
	}

	for _, bad := range []string{
		// The "note-" prefix neutralizes a leading ".."; enough climbing
		// segments still have to leave the journal root.
		strings.Repeat("../", 10) + "escape",
	} {
		g := segment{From: from, Key: bad}
		if _, err := g.annotationPath(base); !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("annotationPath(%q) error = %v, want ErrPathEscape", bad, err)
		}
	}

	// A symlink planted at the annotation filename must not escape.
	day := filepath.Join(base, localDay(from, time.UTC))
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "note.json")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(day, "note-linked.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	escaping := segment{From: from, Key: "linked"}
	if _, err := escaping.annotationPath(base); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink annotation path error = %v, want ErrPathEscape", err)
	}
}
