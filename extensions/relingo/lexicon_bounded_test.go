package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
)

// TestReadLexiconRejectsOversizedArchive ensures the embedded-lexicon reader
// stays bounded: a gzip stream whose decompressed size exceeds
// lexiconMaxBytes fails with pluginkit.ErrDecompressedTooLarge instead of
// being read into memory.
func TestReadLexiconRejectsOversizedArchive(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	// One byte over the cap is enough; zeros compress to a tiny payload.
	if _, err := zw.Write(bytes.Repeat([]byte{'a'}, int(lexiconMaxBytes)+1)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	lx, err := readLexicon(buf.Bytes())
	if !errors.Is(err, pluginkit.ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
	if lx != nil {
		t.Fatalf("oversized lexicon returned data: %+v", lx)
	}
}

// TestReadLexiconLoadsEmbeddedArchive guards the normal path after the
// bounded-reader migration: the shipped dictionary must still decode within
// lexiconMaxBytes.
func TestReadLexiconLoadsEmbeddedArchive(t *testing.T) {
	lx, err := readLexicon(lexiconGZ)
	if err != nil {
		t.Fatalf("readLexicon(lexiconGZ): %v", err)
	}
	if len(lx.lemmas) == 0 {
		t.Fatal("embedded lexicon decoded to zero lemmas")
	}
}
