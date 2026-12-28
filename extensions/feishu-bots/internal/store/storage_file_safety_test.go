package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

func assertNoPathInError(t *testing.T, err error, dir, context string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error, got nil", context)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("%s: error leaked data directory path %q: %v", context, dir, err)
	}
}

func TestStateFileAtomicWriteRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	t.Run("symlinked state.json.tmp is never followed", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim.txt")
		const original = "ORIGINAL-VICTIM-CONTENT"
		if err := os.WriteFile(victim, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(dir, "state.json.tmp")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SaveSettings(PluginSettings{DefaultDomain: "lark"}); err != nil {
			t.Fatalf("SaveSettings failed: %v", err)
		}
		if got, err := os.ReadFile(victim); err != nil || string(got) != original {
			t.Fatalf("victim file was modified through temp symlink: err=%v content=%q", err, got)
		}
		fi, err := os.Lstat(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			t.Fatalf("state.json is not a regular file: %v", fi.Mode())
		}
		reopened, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := reopened.GetSettings().DefaultDomain; got != "lark" {
			t.Fatalf("saved settings not readable after reopen: %q", got)
		}
	})

	t.Run("symlinked state.json is rejected on open", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim.json")
		if err := os.WriteFile(victim, []byte(`{"bots":{},"sessions":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(dir, "state.json")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if _, err := Open(dir); err == nil {
			t.Fatal("Open accepted a symlinked state.json")
		}
	})

	t.Run("non-regular state.json is rejected without leaking the path", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Open(dir)
		assertNoPathInError(t, err, dir, "open non-regular state.json")
	})

	t.Run("corrupt state.json error hides the data directory path", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(dir)
		assertNoPathInError(t, err, dir, "decode corrupt state.json")
	})

	t.Run("atomic replace failure hides the data directory path", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err = st.SaveSettings(PluginSettings{DefaultDomain: "lark"})
		assertNoPathInError(t, err, dir, "replace state.json")
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			t.Fatal(rerr)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "state.json.tmp-") {
				t.Fatalf("leftover temp file after failed save: %s", e.Name())
			}
		}
	})
}

func TestTranscriptStorageRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	entry := TranscriptEntry{Speaker: "Alice", Text: "hello", At: time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)}

	t.Run("symlink at transcript path inside meetings dir is rejected", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		meetings := filepath.Join(dir, "meetings")
		if err := os.MkdirAll(meetings, 0o700); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(meetings, "victim.jsonl")
		const original = "ORIGINAL\n"
		if err := os.WriteFile(victim, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(meetings, "mt_link.jsonl")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		err = st.AppendMeetingTranscript("mt_link", entry)
		assertNoPathInError(t, err, dir, "append through symlink")
		if got, rerr := os.ReadFile(victim); rerr != nil || string(got) != original {
			t.Fatalf("symlink target was modified: err=%v content=%q", rerr, got)
		}
		if _, rerr := st.ReadMeetingTranscript("mt_link", TranscriptQuery{}); rerr == nil {
			t.Fatal("ReadMeetingTranscript accepted a symlinked transcript")
		}
	})

	t.Run("non-regular transcript path is rejected without leaking path", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		meetings := filepath.Join(dir, "meetings")
		if err := os.MkdirAll(filepath.Join(meetings, "mt_dir.jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		err = st.AppendMeetingTranscript("mt_dir", entry)
		assertNoPathInError(t, err, dir, "append to directory")
		_, err = st.ReadMeetingTranscript("mt_dir", TranscriptQuery{})
		assertNoPathInError(t, err, dir, "read directory")
	})

	t.Run("symlinked meetings directory is rejected", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(dir, "meetings")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		err = st.AppendMeetingTranscript("mt_escape", entry)
		if err == nil {
			t.Fatal("AppendMeetingTranscript followed a symlinked meetings directory")
		}
		if _, serr := os.Stat(filepath.Join(outside, "mt_escape.jsonl")); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("transcript escaped into symlinked meetings directory: err=%v", serr)
		}
	})

	t.Run("path confinement errors preserve ErrPathEscape and hide the root", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		meetings := filepath.Join(dir, "meetings")
		if err := os.MkdirAll(meetings, 0o700); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(dir, "outside.jsonl")
		if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(meetings, "mt_escape.jsonl")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		err = st.AppendMeetingTranscript("mt_escape", entry)
		if !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("error = %v, want pluginkit.ErrPathEscape", err)
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("path confinement error leaked root path: %v", err)
		}
	})
}
