package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Backslashes are separators to pluginkit.JoinUnder on every host, so study
// validation must normalize them before hidden-segment and escape checks.
func TestReadInsideRejectsBackslashHidden(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A real hidden file exists; the check must reject the backslash spelling
	// instead of normalizing only inside JoinUnder and reading it.
	if err := os.WriteFile(filepath.Join(root, "notes", ".hidden.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, _, err := readInside(root, `notes\.hidden.md`)
	if err == nil {
		t.Fatal("backslash hidden path was read")
	}
	if !strings.Contains(err.Error(), "笔记路径不对") {
		t.Fatalf("expected bad-path error, got %v", err)
	}
}

func TestInGraphNormalizesBackslashes(t *testing.T) {
	cases := []struct {
		rel  string
		want bool
	}{
		{"pages/notes.md", true},
		{`pages\notes.md`, true},
		{"journals/2026-01-01.md", true},
		{"pages/..\\logseq/config.md", false},
		{`pages\..\logseq\config.md`, false},
		{"pages/foo\\..\\..\\logseq/config.md", false},
		{"pages/../outside.md", false},
		{"logseq/config.md", false},
		{"assets/notes.md", false},
	}
	for _, tc := range cases {
		if got := inGraph(tc.rel); got != tc.want {
			t.Errorf("inGraph(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}
}

// The Logseq read entry point must enforce the pages/journals whitelist after
// backslash normalization, never reaching logseq/ via a mixed separator.
func TestLogseqReadRejectsBackslashEscape(t *testing.T) {
	graph := t.TempDir()
	if err := os.MkdirAll(filepath.Join(graph, "logseq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(graph, "logseq", "config.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &nodeWorker{cfg: nodeConfig{Logseq: graph}}

	for _, rel := range []string{
		`pages/..\logseq/config.md`,
		`pages\..\logseq\config.md`,
		`pages/foo\..\..\logseq/config.md`,
	} {
		if _, err := w.logseqRead(rel); err == nil {
			t.Fatalf("Logseq read accepted escaping path %q", rel)
		}
	}

	// A legitimate page still reads through.
	if err := os.MkdirAll(filepath.Join(graph, "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(graph, "pages", "ok.md"), []byte("# card\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.logseqRead("pages/ok.md"); err != nil {
		t.Fatalf("legitimate page rejected: %v", err)
	}
}
