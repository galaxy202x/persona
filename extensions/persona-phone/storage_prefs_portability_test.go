package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPrefsStoreRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	store, err := openPrefsStore(dir)
	if err != nil {
		t.Fatalf("openPrefsStore: %v", err)
	}
	if got := store.DefaultDeviceID(); got != "" {
		t.Fatalf("fresh prefs default = %q, want empty", got)
	}
	if err := store.SetDefaultDeviceID("  dev_alpha  "); err != nil {
		t.Fatalf("SetDefaultDeviceID: %v", err)
	}
	if got := store.DefaultDeviceID(); got != "dev_alpha" {
		t.Fatalf("stored default = %q, want dev_alpha", got)
	}
	prefsPath := store.path
	if prefsPath != filepath.Join(dir, "preferences.json") {
		t.Fatalf("prefs store path = %q, want %q", prefsPath, filepath.Join(dir, "preferences.json"))
	}
	if filepath.Base(prefsPath) != "preferences.json" {
		t.Fatalf("unexpected prefs base name %q", filepath.Base(prefsPath))
	}
	if filepath.Separator != '\\' && !strings.Contains(prefsPath, string(filepath.Separator)) {
		t.Fatalf("prefs path %q is not joined with the platform separator", prefsPath)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(prefsPath)
		if err != nil {
			t.Fatalf("stat prefs file: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0600 {
			t.Fatalf("prefs file mode = %o, want 600", perm)
		}
	}
	// Invalid default is rejected and leaves the previous value intact.
	for _, bad := range []string{"bad id!", "dev\x00", strings.Repeat("d", 129)} {
		if err := store.SetDefaultDeviceID(bad); err == nil {
			t.Fatalf("SetDefaultDeviceID(%q) unexpectedly succeeded", bad)
		}
		if got := store.DefaultDeviceID(); got != "dev_alpha" {
			t.Fatalf("failed SetDefaultDeviceID changed value to %q", got)
		}
	}
	// Reopen persists the value.
	reopened, err := openPrefsStore(dir)
	if err != nil {
		t.Fatalf("reopen prefs: %v", err)
	}
	if got := reopened.DefaultDeviceID(); got != "dev_alpha" {
		t.Fatalf("reopened default = %q, want dev_alpha", got)
	}
	// Clearing removes the field and persists.
	if err := reopened.SetDefaultDeviceID("   "); err != nil {
		t.Fatalf("clear default: %v", err)
	}
	data, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatalf("read prefs: %v", err)
	}
	if strings.Contains(string(data), "default_device_id") {
		t.Fatalf("cleared default still serialized: %s", data)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("prefs file invalid JSON: %v", err)
	}
	if raw["version"] != float64(prefsSchemaVersion) {
		t.Fatalf("prefs version = %v, want %d", raw["version"], prefsSchemaVersion)
	}
	// Nil store reads empty and ignores writes.
	var nilStore *prefsStore
	if got := nilStore.DefaultDeviceID(); got != "" {
		t.Fatalf("nil store default = %q", got)
	}
	if err := nilStore.SetDefaultDeviceID("dev_alpha"); err != nil {
		t.Fatalf("nil store write = %v, want nil", err)
	}
}

func TestPrefsStoreInvalidFilesAndSanitization(t *testing.T) {
	t.Run("invalid JSON rejected", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "preferences.json"), []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openPrefsStore(dir); err == nil {
			t.Fatal("openPrefsStore accepted invalid JSON")
		}
	})
	t.Run("invalid default cleared and version reset", func(t *testing.T) {
		dir := t.TempDir()
		payload := `{"version":99,"default_device_id":"bad id!"}`
		if err := os.WriteFile(filepath.Join(dir, "preferences.json"), []byte(payload), 0600); err != nil {
			t.Fatal(err)
		}
		store, err := openPrefsStore(dir)
		if err != nil {
			t.Fatalf("openPrefsStore: %v", err)
		}
		if got := store.DefaultDeviceID(); got != "" {
			t.Fatalf("invalid default not cleared: %q", got)
		}
		store.mu.RLock()
		version := store.prefs.Version
		store.mu.RUnlock()
		if version != prefsSchemaVersion {
			t.Fatalf("loaded version = %d, want %d", version, prefsSchemaVersion)
		}
	})
	t.Run("empty file yields defaults", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "preferences.json"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		store, err := openPrefsStore(dir)
		if err != nil {
			t.Fatalf("openPrefsStore(empty): %v", err)
		}
		if got := store.DefaultDeviceID(); got != "" {
			t.Fatalf("empty prefs default = %q", got)
		}
	})
	t.Run("directory at prefs path rejected", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "preferences.json"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := openPrefsStore(dir); err == nil {
			t.Fatal("openPrefsStore accepted directory at prefs path")
		}
	})
}

func TestPrefsStoreConcurrentSetAndGet(t *testing.T) {
	dir := t.TempDir()
	store, err := openPrefsStore(dir)
	if err != nil {
		t.Fatalf("openPrefsStore: %v", err)
	}
	const workers = 8
	const iterations = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				switch (worker + i) % 3 {
				case 0:
					id := "dev_a"
					if (worker+i)%2 == 0 {
						id = "dev_b"
					}
					if err := store.SetDefaultDeviceID(id); err != nil {
						select {
						case errCh <- err:
						default:
						}
						return
					}
				default:
					_ = store.DefaultDeviceID()
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent prefs access failed: %v", err)
	}
	final := store.DefaultDeviceID()
	if final != "dev_a" && final != "dev_b" {
		t.Fatalf("final default = %q, want dev_a or dev_b", final)
	}
	reopened, err := openPrefsStore(dir)
	if err != nil {
		t.Fatalf("reopen after concurrent writes: %v", err)
	}
	if got := reopened.DefaultDeviceID(); got != final {
		t.Fatalf("reopened default = %q, want %q", got, final)
	}
}

func TestWriteStoreArgumentValidationAndCapacity(t *testing.T) {
	if _, err := (*writeStore)(nil).commit("id", "key", func() (string, error) { return "x", nil }); err == nil {
		t.Fatal("nil store commit succeeded")
	}
	store := newWriteStore("")
	okFn := func() (string, error) { return "ok", nil }
	for _, id := range []string{"", strings.Repeat("k", maxReceiptKeyLen+1)} {
		if _, err := store.commit(id, "key", okFn); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("commit id len=%d error = %v, want errInvalidArgument", len(id), err)
		}
	}
	if _, err := store.commit("id_1", "", okFn); !errors.Is(err, errInvalidArgument) {
		t.Fatalf("commit empty key error = %v, want errInvalidArgument", err)
	}
	if _, err := store.commit("id_1", "key", nil); err == nil {
		t.Fatal("commit nil callback succeeded")
	}
	// Max-length key is accepted.
	if text, err := store.commit(strings.Repeat("k", maxReceiptKeyLen), "key", okFn); err != nil || text != "ok" {
		t.Fatalf("max key commit = (%q, %v)", text, err)
	}

	// Fill the bounded receipt table and prove the next key is refused without running fn.
	full := newWriteStore("")
	for i := 0; i < maxReceiptEntries; i++ {
		id := "id_" + strings.Repeat("0", 8) + jsonNumber(i)
		if _, err := full.commit(id, "k", okFn); err != nil {
			t.Fatalf("fill commit %d: %v", i, err)
		}
	}
	var ran atomic.Bool
	if _, err := full.commit("overflow_id", "k", func() (string, error) {
		ran.Store(true)
		return "x", nil
	}); err == nil || !strings.Contains(err.Error(), "history is full") {
		t.Fatalf("overflow commit error = %v, want history is full", err)
	}
	if ran.Load() {
		t.Fatal("overflow commit ran the action callback")
	}
	// Existing done receipts still replay at capacity.
	firstID := "id_" + strings.Repeat("0", 8) + jsonNumber(0)
	if text, err := full.commit(firstID, "k", func() (string, error) {
		t.Fatal("replay executed callback")
		return "", nil
	}); err != nil || text != "ok" {
		t.Fatalf("replay at capacity = (%q, %v)", text, err)
	}
}

func TestWriteStoreInvalidPersistedReceiptsRejected(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"invalid json", "{bad"},
		{"null map", "null"},
		{"empty key", `{"id_1":{"key":"","status":"done"}}`},
		{"unknown status", `{"id_1":{"key":"k","status":"weird"}}`},
		{"key too long", `{"` + strings.Repeat("x", maxReceiptKeyLen+1) + `":{"key":"k","status":"done"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("openWriteStore accepted %s", tc.name)
			}
		})
	}
	t.Run("pending receipt blocks retry after restart", func(t *testing.T) {
		dir := t.TempDir()
		body := `{"dev_1:req_1":{"key":"k","status":"pending","started_at":"2026-01-01T00:00:00Z"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore pending: %v", err)
		}
		if _, err := store.commit("dev_1:req_1", "k", func() (string, error) {
			t.Fatal("pending receipt executed callback")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("pending replay error = %v, want unknown outcome", err)
		}
	})
}

func TestWriteStoreConcurrentSameKeyExecutesOnce(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var runs atomic.Int32
	type outcome struct {
		text string
		err  error
	}
	outcomes := make(chan outcome, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			text, err := store.commit("dev_1:req_same", "params_key", func() (string, error) {
				runs.Add(1)
				return "completed-text", nil
			})
			outcomes <- outcome{text: text, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)
	successes := 0
	for out := range outcomes {
		if out.err == nil {
			if out.text != "completed-text" {
				t.Fatalf("success text = %q, want completed-text", out.text)
			}
			successes++
			continue
		}
		if !strings.Contains(out.err.Error(), "unknown outcome") {
			t.Fatalf("concurrent loser error = %v, want unknown outcome", out.err)
		}
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("action executed %d times, want 1", got)
	}
	if successes == 0 {
		t.Fatal("no concurrent caller received the committed result")
	}
	// Later replay returns the persisted result without running the action again.
	text, err := store.commit("dev_1:req_same", "params_key", func() (string, error) {
		t.Fatal("replay executed callback")
		return "", nil
	})
	if err != nil || text != "completed-text" {
		t.Fatalf("replay = (%q, %v)", text, err)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("action executed %d times after replay, want 1", got)
	}
}

func TestReadBoundedRegularFileSizeAndTypeBoundaries(t *testing.T) {
	dir := t.TempDir()
	exact := filepath.Join(dir, "exact.bin")
	if err := os.WriteFile(exact, []byte("12345"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := readBoundedRegularFile(exact, 5); err != nil || string(data) != "12345" {
		t.Fatalf("exact size read = (%q, %v), want 12345", data, err)
	}
	if _, err := readBoundedRegularFile(exact, 4); !errors.Is(err, errFileTooLarge) {
		t.Fatalf("oversized read error = %v, want errFileTooLarge", err)
	}
	empty := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := readBoundedRegularFile(empty, 0); err != nil || len(data) != 0 {
		t.Fatalf("empty read = (%q, %v), want empty", data, err)
	}
	if _, err := readBoundedRegularFile(filepath.Join(dir, "missing.bin"), 10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file error = %v, want ErrNotExist", err)
	}
	subdir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedRegularFile(subdir, 10); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("directory read error = %v, want non-regular rejection", err)
	}
	link := filepath.Join(dir, "link.bin")
	if err := os.Symlink(exact, link); err == nil {
		if _, err := readBoundedRegularFile(link, 10); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink read error = %v, want symlink rejection", err)
		}
	}
}

func TestWritePrivateFileAtomicContentOverwriteAndCleanup(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "screen.jpg")
	if err := writePrivateFileAtomic(dir, dst, []byte("first")); err != nil {
		t.Fatalf("writePrivateFileAtomic: %v", err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "first" {
		t.Fatalf("written content = (%q, %v)", data, err)
	}
	if err := writePrivateFileAtomic(dir, dst, []byte("second-longer")); err != nil {
		t.Fatalf("overwrite writePrivateFileAtomic: %v", err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "second-longer" {
		t.Fatalf("overwritten content = (%q, %v)", data, err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(dst)
		if err != nil {
			t.Fatalf("stat dst: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0600 {
			t.Fatalf("screenshot file mode = %o, want 600", perm)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".shot-") {
			t.Fatalf("leftover temp file after atomic write: %s", e.Name())
		}
	}
	if len(entries) != 1 || entries[0].Name() != "screen.jpg" {
		t.Fatalf("unexpected directory entries after write: %v", entries)
	}
	missingDir := filepath.Join(dir, "missing-dir")
	if err := writePrivateFileAtomic(missingDir, filepath.Join(missingDir, "x.jpg"), []byte("x")); err == nil {
		t.Fatal("writePrivateFileAtomic succeeded with missing directory")
	}
}

func TestPruneOldScreenshotsKeepsNewestAndDirectories(t *testing.T) {
	dir := t.TempDir()
	const total = 25
	for i := 0; i < total; i++ {
		name := filepath.Join(dir, "shot-"+jsonNumber(100+i)+".jpg")
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "zz-keep-dir"), 0700); err != nil {
		t.Fatal(err)
	}
	pruneOldScreenshots(dir, 20)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	shots := 0
	sawDir := false
	for _, e := range entries {
		if e.IsDir() {
			if e.Name() == "zz-keep-dir" {
				sawDir = true
			}
			continue
		}
		shots++
	}
	if !sawDir {
		t.Fatal("prune removed a subdirectory")
	}
	// keep counts directory entries, so the preserved subdirectory takes one slot.
	if shots != 19 {
		t.Fatalf("remaining screenshots = %d, want 19 (entries=%d)", shots, len(entries))
	}
	// Oldest files are the ones removed.
	for _, old := range []string{"shot-100.jpg", "shot-104.jpg", "shot-105.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, old)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old screenshot %s still present (err=%v)", old, err)
		}
	}
	for _, newest := range []string{"shot-106.jpg", "shot-124.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, newest)); err != nil {
			t.Fatalf("new screenshot %s was removed: %v", newest, err)
		}
	}
	// keep >= entry count is a no-op.
	pruneOldScreenshots(dir, 100)
	after, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir after no-op prune: %v", err)
	}
	if len(after) != len(entries) {
		t.Fatalf("no-op prune changed entries %d -> %d", len(entries), len(after))
	}
	// Missing directory is ignored without panic.
	pruneOldScreenshots(filepath.Join(dir, "does-not-exist"), 2)
}
