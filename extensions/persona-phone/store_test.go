package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteStoreMaxReceiptKeyRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	devID := strings.Repeat("d", 128)
	reqID := strings.Repeat("r", 128)
	if !validDeviceID(devID) {
		t.Fatalf("expected 128-char device ID to be valid")
	}
	id := receiptKey(devID, reqID)
	if len(id) != 257 {
		t.Fatalf("expected 257-byte receiptKey, got %d", len(id))
	}
	out, err := store.commit(id, `{"action":"run"}`, func() (string, error) {
		return "ok", nil
	})
	if err != nil || out != "ok" {
		t.Fatalf("commit failed: out=%q err=%v", out, err)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore after max-length valid key failed: %v", err)
	}
	replay, err := reloaded.commit(id, `{"action":"run"}`, func() (string, error) {
		t.Fatal("replayed request must not re-execute fn")
		return "", nil
	})
	if err != nil || replay != "ok" {
		t.Fatalf("reloaded replay failed: out=%q err=%v", replay, err)
	}
}

func TestWriteStoreCommitDoesNotHoldGlobalLockDuringFn(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	inFn := make(chan struct{})
	releaseFn := make(chan struct{})
	firstDone := make(chan error, 1)

	go func() {
		_, err := store.commit("dev1:req1", "k1", func() (string, error) {
			close(inFn)
			<-releaseFn
			return "first", nil
		})
		firstDone <- err
	}()

	<-inFn

	// A second commit for a different device/request must NOT block on the first fn().
	secondDone := make(chan error, 1)
	go func() {
		out, err := store.commit("dev2:req2", "k2", func() (string, error) {
			return "second", nil
		})
		if err == nil && out != "second" {
			err = errors.New("unexpected output: " + out)
		}
		secondDone <- err
	}()

	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("concurrent commit on independent key failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseFn)
		t.Fatal("second writeStore.commit blocked while first commit executed fn() under global mutex")
	}

	// Same-ID re-entry while first is still in flight must fail fast with unknown outcome instead of blocking.
	reentryDone := make(chan error, 1)
	go func() {
		_, err := store.commit("dev1:req1", "k1", func() (string, error) {
			t.Error("in-flight duplicate commit must not execute fn")
			return "", nil
		})
		reentryDone <- err
	}()
	select {
	case err := <-reentryDone:
		if err == nil {
			t.Fatal("expected in-flight duplicate commit to return pending error")
		}
	case <-time.After(2 * time.Second):
		close(releaseFn)
		t.Fatal("same-ID re-entry blocked while first commit held global lock")
	}

	close(releaseFn)
	if err := <-firstDone; err != nil {
		t.Fatalf("first commit failed: %v", err)
	}
}

func TestWriteStorePersistFailureKeepsMemoryConsistent(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	receiptPath := filepath.Join(dir, "write-receipts.json")

	_, err = store.commit("dev1:req1", "k1", func() (string, error) {
		// Force os.Rename to fail by replacing write-receipts.json with a non-empty directory.
		if err := os.Remove(receiptPath); err != nil {
			return "", err
		}
		if err := os.Mkdir(receiptPath, 0700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(receiptPath, "blocker"), []byte("x"), 0600); err != nil {
			return "", err
		}
		return "completed", nil
	})
	if err == nil {
		t.Fatal("expected commit to fail when final persist fails")
	}

	// In-memory state must remain "pending" (matching what could be persisted), never silently promoted to "done".
	_, retryErr := store.commit("dev1:req1", "k1", func() (string, error) {
		t.Fatal("retry after unknown outcome must not re-run fn")
		return "", nil
	})
	if retryErr == nil {
		t.Fatal("retry returned success from torn in-memory 'done' state even though final persist failed")
	}
}

func TestStoresRejectSymlinkAndOversizedFiles(t *testing.T) {
	t.Run("writeStore rejects symlink", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore must reject symlink target")
		}
	})

	t.Run("prefsStore rejects symlink", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "secret-prefs.json")
		if err := os.WriteFile(outside, []byte(`{"version":1,"default_device_id":"dev_1"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "preferences.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openPrefsStore(dir); err == nil {
			t.Fatal("openPrefsStore must reject symlink target")
		}
	})

	t.Run("writeStore handles whitespace dir without creating directory", func(t *testing.T) {
		store, err := openWriteStore("   ")
		if err != nil {
			t.Fatalf("openWriteStore(whitespace): %v", err)
		}
		if store.path != "" {
			t.Fatalf("expected empty path for whitespace dir, got %q", store.path)
		}
	})

	t.Run("stores reject oversized files", func(t *testing.T) {
		wDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(wDir, "write-receipts.json"), make([]byte, maxWriteReceiptsBytes+1), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(wDir); err == nil {
			t.Fatal("openWriteStore must reject oversized file")
		}
		pDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(pDir, "preferences.json"), make([]byte, maxPrefsFileBytes+1), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openPrefsStore(pDir); err == nil {
			t.Fatal("openPrefsStore must reject oversized file")
		}
	})
}
