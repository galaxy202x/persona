package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestUploadFileRejectsExcessivePartCount(t *testing.T) {
	oldPartSize := nativePartSize
	nativePartSize = 8
	defer func() { nativePartSize = oldPartSize }()

	dir := t.TempDir()
	path := filepath.Join(dir, "big.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(int64(10000)*nativePartSize + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var creates atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		_, _ = io.WriteString(w, `{"file_id":"f1"}`)
	})
	c, _, _ := newUploadTestClient(t, mux)
	if _, err := c.uploadFile(context.Background(), "d", "p", path, "big.bin"); err == nil {
		t.Fatal("uploadFile accepted a file requiring more than the part limit")
	}
	if got := creates.Load(); got != 0 {
		t.Fatalf("create_with_proof called %d times for an oversized upload", got)
	}
}
