//go:build darwin

package ossandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func assertForeignPTYBlocked(t *testing.T, foreignPath string) {
	t.Helper()
	for _, mode := range []struct {
		name  string
		flags int
	}{
		{"O_WRONLY", unix.O_WRONLY | unix.O_NOCTTY},
		{"O_RDWR", unix.O_RDWR | unix.O_NOCTTY},
	} {
		fd, err := unix.Open(foreignPath, mode.flags, 0)
		if err == nil {
			_ = unix.Close(fd)
			t.Fatalf("sandbox opened foreign PTY %s with %s", foreignPath, mode.name)
		}
		if !errors.Is(err, unix.EPERM) {
			t.Fatalf("open foreign PTY %s with %s = %v, want EPERM", foreignPath, mode.name, err)
		}
	}
}

func TestSeatbeltAllowsOwnPTYAndBlocksForeignPTY(t *testing.T) {
	if os.Getenv("PERSONA_TEST_SEATBELT_PTY_HELPER") == "1" {
		foreignPath := os.Getenv("PERSONA_TEST_FOREIGN_TTY")
		allowedDir := os.Getenv("PERSONA_TEST_ALLOWED_DIR")
		outsideDir := os.Getenv("PERSONA_TEST_OUTSIDE_DIR")
		if foreignPath == "" || allowedDir == "" || outsideDir == "" {
			t.Fatal("missing helper environment variables")
		}

		// 1. Foreign PTY must be blocked before allocating any PTY inside the sandbox.
		assertForeignPTYBlocked(t, foreignPath)

		// 2. Spawning a child process attached to a newly allocated PTY must succeed.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'pty-ok\\n' && tty")
		ptmx, err := pty.Start(cmd)
		if err != nil {
			t.Fatalf("pty.Start: %v", err)
		}
		var buf bytes.Buffer
		doneRead := make(chan struct{})
		go func() {
			defer close(doneRead)
			_, _ = io.Copy(&buf, ptmx)
		}()
		waitErr := cmd.Wait()
		_ = ptmx.Close()
		<-doneRead
		if waitErr != nil {
			t.Fatalf("pty child Wait: %v (output=%q)", waitErr, buf.String())
		}
		out := buf.String()
		if !strings.Contains(out, "pty-ok") || !strings.Contains(out, "/dev/ttys") {
			t.Fatalf("unexpected PTY child output: %q", out)
		}

		// 3. Holding an own PTY must not grant chmod on it or access to foreign PTYs.
		ownMaster, ownSlave, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open (own): %v", err)
		}
		defer func() {
			_ = ownSlave.Close()
			_ = ownMaster.Close()
		}()
		if err := os.Chmod(ownSlave.Name(), 0o620); !errors.Is(err, unix.EPERM) {
			t.Fatalf("chmod own PTY slave %s = %v, want EPERM", ownSlave.Name(), err)
		}
		assertForeignPTYBlocked(t, foreignPath)

		// 4. Configured write boundary must still hold.
		if err := os.WriteFile(filepath.Join(allowedDir, "ok.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatalf("write inside allowed dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outsideDir, "denied.txt"), []byte("nope"), 0o600); !errors.Is(err, unix.EPERM) {
			t.Fatalf("write outside allowed dir = %v, want EPERM", err)
		}
		return
	}

	foreignMaster, foreignSlave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open (foreign): %v", err)
	}
	defer func() {
		_ = foreignSlave.Close()
		_ = foreignMaster.Close()
	}()
	foreignPath := foreignSlave.Name()

	allowed := t.TempDir()
	outside := t.TempDir()
	prefix, err := Prefix("", []string{allowed})
	if err != nil {
		t.Fatalf("Prefix: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	args := append(prefix[1:], self, "-test.v", "-test.run=^TestSeatbeltAllowsOwnPTYAndBlocksForeignPTY$")
	cmd := exec.Command(prefix[0], args...)
	cmd.Env = append(os.Environ(),
		"PERSONA_TEST_SEATBELT_PTY_HELPER=1",
		"PERSONA_TEST_FOREIGN_TTY="+foreignPath,
		"PERSONA_TEST_ALLOWED_DIR="+allowed,
		"PERSONA_TEST_OUTSIDE_DIR="+outside,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandboxed PTY test failed: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(filepath.Join(allowed, "ok.txt")); err != nil || string(got) != "ok" {
		t.Fatalf("allowed write = %q, %v; want %q", got, err, "ok")
	}
	if _, err := os.Stat(filepath.Join(outside, "denied.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside write unexpectedly exists: %v", err)
	}
}
