//go:build unix && !aix && !illumos && !solaris

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLedgerFileRejectsSymlinksAndFIFOWithoutBlocking(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real-releases.json")
	validLedger := `{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"1.0.0","included_commits":["` + shaA + `"]}]}`
	if err := os.WriteFile(realFile, []byte(validLedger), 0o600); err != nil {
		t.Fatal(err)
	}

	symlinkFile := filepath.Join(dir, "link-releases.json")
	if err := os.Symlink(realFile, symlinkFile); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(dir, "dangling-releases.json")
	if err := os.Symlink(filepath.Join(dir, "missing-target.json"), danglingLink); err != nil {
		t.Fatal(err)
	}

	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}

	for _, tc := range []struct {
		name string
		path string
	}{
		{"symlink to regular file", symlinkFile},
		{"dangling symlink", danglingLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := NewVerifier(tc.path)
			_, err := v.Check(context.Background(), params)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
				t.Fatalf("%s: got err=%v, want failed ext.Error", tc.name, err)
			}
		})
	}

	t.Run("named pipe FIFO does not block", func(t *testing.T) {
		fifoPath := filepath.Join(dir, "releases.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(fifoPath)
		done := make(chan error, 1)
		go func() {
			_, err := v.Check(context.Background(), params)
			done <- err
		}()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case err := <-done:
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
				t.Fatalf("FIFO got err=%v, want failed ext.Error", err)
			}
		case <-timer.C:
			t.Fatal("Check blocked on FIFO instead of failing closed immediately")
		}
	})

	t.Run("character device rejected", func(t *testing.T) {
		if _, err := os.Stat("/dev/zero"); err != nil {
			t.Skip("/dev/zero unavailable")
		}
		v := NewVerifier("/dev/zero")
		_, err := v.Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
			t.Fatalf("/dev/zero got err=%v, want failed ext.Error", err)
		}
	})
}
