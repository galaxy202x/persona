package wechat

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A quote-index replacement whose write fails must be logged and discarded: the previous index must stay in
// place and the temporary file must be removed.
func TestQuoteSaveWriteFailureKeepsExistingIndex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only file write failure semantics differ on Windows")
	}
	dir := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	policy := testQuotePolicy()
	store := openQuoteStoreWithPolicy(dir, func() time.Time { return now }, policy)
	store.put("keep", "original text", nil)
	path := filepath.Join(dir, quoteFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	store.createTemp = func(patternDir, pattern string) (*os.File, error) {
		f, err := os.CreateTemp(patternDir, pattern)
		if err != nil {
			return nil, err
		}
		name := f.Name()
		if err := f.Close(); err != nil {
			return nil, err
		}
		return os.Open(name) // read-only: Chmod succeeds, Write fails
	}
	logs := captureLog(t)

	now = now.Add(time.Second)
	store.put("new", "must not replace", nil)
	if !strings.Contains(logs.String(), "saving the quote cache") {
		t.Fatalf("failed quote save was not logged: %q", logs.String())
	}
	if strings.Contains(logs.String(), dir) {
		t.Fatalf("failed quote save logged the host data path: %q", logs.String())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("failed save replaced the quote index: %d bytes -> %d bytes", len(before), len(after))
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".quote-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary quote files left behind: %v, %v", matches, err)
	}
	reopened := openQuoteStoreWithPolicy(dir, func() time.Time { return now }, policy)
	if got := reopened.lookup("keep"); got != "original text" {
		t.Fatalf("existing quote after failed save = %q", got)
	}
}
