package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const oversizedReceiptFileBytes = 16 << 20

func TestReceiptStoreRefusesSymlinkedReceiptFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{"version":1,"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, receiptFileName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := openReceiptStore(dir).lookup("r1"); err == nil {
		t.Fatal("a symlinked receipt file was read")
	}
}

func TestReceiptStoreRefusesOversizedReceiptFile(t *testing.T) {
	dir := t.TempDir()
	body := `{"version":1,"entries":[],"pad":"` + strings.Repeat("a", oversizedReceiptFileBytes) + `"}`
	if err := os.WriteFile(filepath.Join(dir, receiptFileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openReceiptStore(dir).lookup("r1"); err == nil {
		t.Fatal("an oversized receipt file was read")
	}
}

func TestReceiptStoreErrorsDoNotExposeHostPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, receiptFileName), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := openReceiptStore(dir).lookup("r1")
	if err == nil {
		t.Fatal("a broken receipt file was accepted")
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("receipt error exposed the host path: %v", err)
	}

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rs := openReceiptStore(blocker)
	if err := rs.record(toolReceipt{RequestID: "r2", Contribution: "household_restock", ArgsHash: "h", ResultText: "{}"}); err == nil {
		t.Fatal("wrote a receipt under a regular file")
	} else if strings.Contains(err.Error(), blocker) {
		t.Fatalf("receipt write error exposed the host path: %v", err)
	}
}

func TestReceiptStoreKeepsFileWithinItsReadLimit(t *testing.T) {
	dir := t.TempDir()
	rs := openReceiptStore(dir)
	big := strings.Repeat("x", 2<<20)
	for i := range 12 {
		if err := rs.record(toolReceipt{
			RequestID:    "big-" + string(rune('a'+i)),
			Contribution: "household_status",
			ArgsHash:     "h",
			ResultText:   big,
		}); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, receiptFileName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > oversizedReceiptFileBytes {
		t.Fatalf("receipt file = %d bytes, want at most %d", fi.Size(), oversizedReceiptFileBytes)
	}
	if _, _, err := openReceiptStore(dir).lookup("big-l"); err != nil {
		t.Fatalf("reload kept file unreadable: %v", err)
	}
}
