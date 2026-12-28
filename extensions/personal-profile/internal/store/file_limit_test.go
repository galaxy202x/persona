//go:build unix

package store

import (
	"bytes"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
)

func TestPartialWritePreservesSnapshot(t *testing.T) {
	if os.Getenv("VAULT_FILE_LIMIT_TEST") != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPartialWritePreservesSnapshot$")
		child.Env = append(os.Environ(), "VAULT_FILE_LIMIT_TEST=1")
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("file limit subprocess: %v\n%s", err, output)
		}
		return
	}
	fastKDF(t)
	dir := t.TempDir()
	keyHex := randomKey()
	store := openStore(t, dir, keyHex)
	save(t, store, 0, testPayload)
	original := readVault(t, dir)
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 32, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	_, err := store.Save(1, []byte(testPayload))
	_, rotationErr := store.EnablePassphrase(testPassphrase)
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	requireError(t, err, syscall.EFBIG, keyHex)
	requireError(t, rotationErr, syscall.EFBIG, keyHex, testPassphrase)
	if store.IsLocked() || store.KeyMode() != KeyModeVaultKey {
		t.Fatal("failed rotation changed the active key")
	}
	if !bytes.Equal(original, readVault(t, dir)) {
		t.Fatal("partial write replaced the previous snapshot")
	}
	if payload, version, exists, err := store.Load(); string(payload) != testPayload || version != 1 || !exists || err != nil {
		t.Fatal("previous snapshot is no longer readable")
	}
}
