//go:build unix

package office

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestNonRegularFIFORejectedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	fifoIn := filepath.Join(dir, "input.md")
	if err := syscall.Mkfifo(fifoIn, 0o600); err != nil {
		t.Fatalf("mkfifo input: %v", err)
	}
	fifoImg := filepath.Join(dir, "pipe.png")
	if err := syscall.Mkfifo(fifoImg, 0o600); err != nil {
		t.Fatalf("mkfifo image: %v", err)
	}
	fifoZip := filepath.Join(dir, "pipe.docx")
	if err := syscall.Mkfifo(fifoZip, 0o600); err != nil {
		t.Fatalf("mkfifo zip: %v", err)
	}

	var errOut bytes.Buffer
	if code := Main([]string{"docx", fifoIn, "-o", filepath.Join(dir, "out.docx")}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "regular file") {
		t.Fatalf("FIFO input: exit %d stderr=%q", code, errOut.String())
	}

	if _, err := Check(fifoZip); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("FIFO check: err = %v, want regular file rejection", err)
	}

	md := []byte("# Title\n\n![pipe](pipe.png)\n")
	if _, err := Docx(md, dir, "FIFO"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("FIFO image in Docx: err = %v, want regular file rejection", err)
	}
	if _, err := Pptx(md, dir, "FIFO"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("FIFO image in Pptx: err = %v, want regular file rejection", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.docx")); !os.IsNotExist(err) {
		t.Fatalf("unexpected output created for FIFO input: %v", err)
	}
}
