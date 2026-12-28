package adbnode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestInstallRejectsPathThatCleansToSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink setup requires POSIX privileges")
	}
	logPath := filepath.Join(t.TempDir(), "argv.log")
	adb := writeMockADB(t, `printf '%s\n' "$*" >> "`+logPath+`"
case "$1" in
  install) echo "Success"; exit 0 ;;
esac
exit 1
`)
	root := t.TempDir()
	dirA := filepath.Join(root, "a")
	dirB := filepath.Join(root, "b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirB, filepath.Join(dirA, "link")); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(root, "x.apk")
	if err := os.WriteFile(regular, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The raw path resolves through link -> dirB, then .. -> root, to the
	// regular x.apk, while filepath.Clean rewrites it to a/x.apk, a symlink.
	if err := os.Symlink(regular, filepath.Join(dirA, "x.apk")); err != nil {
		t.Fatal(err)
	}
	raw := root + "/a/link/../x.apk"
	r := New(adb)
	res := r.Install(context.Background(), "emulator-5554", raw, true, 5)
	if res.OK || res.Error != "bad_args" {
		t.Fatalf("Install(raw symlink-confused path) = %+v, want bad_args", res)
	}
	if data, err := os.ReadFile(logPath); err == nil && strings.TrimSpace(string(data)) != "" {
		t.Fatalf("adb was invoked for rejected path: %q", string(data))
	}
}

func TestInstallPassesCleanedAPKPathToADB(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "argv.log")
	adb := writeMockADB(t, `printf '%s\n' "$*" >> "`+logPath+`"
if [ "$1" = "-s" ]; then shift 2; fi
case "$1" in
  install)
    for last; do :; done
    case "$last" in
      *.apk|*.apex) ;;
      *) echo "adb: filename doesn't end .apk: $last" >&2; exit 1 ;;
    esac
    echo "Success"; exit 0 ;;
esac
exit 1
`)
	root := t.TempDir()
	apk := filepath.Join(root, "app.apk")
	if err := os.WriteFile(apk, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := root + string(filepath.Separator) + "." + string(filepath.Separator) + "app.apk"
	cleaned := filepath.Join(root, "app.apk")
	r := New(adb)
	res := r.Install(context.Background(), "emulator-5554", raw, true, 5)
	if !res.OK {
		t.Fatalf("Install(cleaned path) failed: %+v", res)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(logged))
	if !strings.HasSuffix(line, " install -r "+cleaned) {
		t.Fatalf("logged argv = %q, want cleaned .apk path %q", line, cleaned)
	}
	if !strings.HasSuffix(cleaned, ".apk") || strings.Contains(line, "/proc/self/fd") || strings.Contains(line, "/dev/fd") {
		t.Fatalf("install argv did not preserve the .apk path: %q", line)
	}
}

func TestInstallRejectsFIFOWithoutBlocking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("FIFO setup requires POSIX")
	}
	fifo := filepath.Join(t.TempDir(), "pipe.apk")
	if err := createTestFIFO(fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	r := New(filepath.Join(t.TempDir(), "missing-adb"))
	done := make(chan string, 1)
	go func() {
		res := r.Install(context.Background(), "emulator-5554", fifo, true, 5)
		done <- res.Error + ":" + res.Message
	}()
	select {
	case got := <-done:
		if !strings.HasPrefix(got, "bad_args:") || !strings.Contains(got, "regular file") {
			t.Fatalf("Install(FIFO) = %q, want bad_args regular file", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Install blocked on a FIFO")
	}
}

func TestOpenInstallFileNoFollowRejectsFIFOWithoutBlocking(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("non-blocking no-follow open is used on linux and darwin")
	}
	fifo := filepath.Join(t.TempDir(), "pipe.apk")
	if err := createTestFIFO(fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := openInstallFileNoFollow(fifo)
		if err == nil {
			fi, statErr := f.Stat()
			_ = f.Close()
			if statErr != nil {
				err = statErr
			} else if fi.Mode().IsRegular() {
				err = nil
			} else {
				err = os.ErrInvalid
			}
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("openInstallFileNoFollow returned a regular-file result for a FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("openInstallFileNoFollow blocked on a FIFO")
	}
}
