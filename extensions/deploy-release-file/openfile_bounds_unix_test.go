//go:build unix && !aix && !illumos && !solaris

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func checkLedgerWithin(t *testing.T, v *Verifier, params wire.DeployCheckParams) (wire.DeployCheckResult, error) {
	t.Helper()
	type outcome struct {
		res wire.DeployCheckResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := v.Check(context.Background(), params)
		done <- outcome{res: res, err: err}
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case got := <-done:
		return got.res, got.err
	case <-timer.C:
		t.Fatal("Check blocked on a special file instead of failing closed immediately")
		return wire.DeployCheckResult{}, nil
	}
}

func TestLedgerFileSymlinkChainsAndSpecialFilesFailClosed(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const secret = "SECRET_LEDGER_PATH_9f3a"
	dir := filepath.Join(t.TempDir(), secret)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(dir, "real-releases.json")
	validLedger := `{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"1.0.0","included_commits":["` + shaA + `"]}]}`
	if err := os.WriteFile(realFile, []byte(validLedger), 0o600); err != nil {
		t.Fatal(err)
	}

	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}

	t.Run("regular file opens and verifies", func(t *testing.T) {
		f, err := openLedgerFile(realFile)
		if err != nil {
			t.Fatalf("openLedgerFile regular file: %v", err)
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			t.Fatalf("stat regular file: %v", err)
		}
		if !info.Mode().IsRegular() {
			_ = f.Close()
			t.Fatalf("regular file mode = %v", info.Mode())
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		res, err := NewVerifier(realFile).Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("regular file Check = (%+v, %v), want in", res, err)
		}
	})

	link2 := filepath.Join(dir, "link2.json")
	if err := os.Symlink(realFile, link2); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(dir, "link1.json")
	if err := os.Symlink(link2, link1); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(dir, "dir-link")
	if err := os.Symlink(dir, dirLink); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "releases.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	fifoLink := filepath.Join(dir, "fifo-link")
	if err := os.Symlink(fifo, fifoLink); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling.json")
	if err := os.Symlink(filepath.Join(dir, "missing.json"), dangling); err != nil {
		t.Fatal(err)
	}

	symlinkCases := []struct {
		name string
		path string
	}{
		{"symlink chain", link1},
		{"symlink to directory", dirLink},
		{"symlink to fifo", fifoLink},
		{"dangling symlink", dangling},
	}
	for _, tc := range symlinkCases {
		t.Run(tc.name, func(t *testing.T) {
			_, openErr := openLedgerFile(tc.path)
			if openErr == nil || !isSymlinkOpenError(openErr) {
				t.Fatalf("%s: openLedgerFile err=%v, want symlink error", tc.name, openErr)
			}
			if isNotRegularOpenError(openErr) {
				t.Fatalf("%s: symlink error must not classify as not-regular", tc.name)
			}
			_, err := checkLedgerWithin(t, NewVerifier(tc.path), params)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
				t.Fatalf("%s: got err=%v, want failed ext.Error", tc.name, err)
			}
			if extErr.Message != "release ledger must not be a symlink" {
				t.Fatalf("%s: message = %q", tc.name, extErr.Message)
			}
			if strings.Contains(extErr.Message, secret) || strings.Contains(extErr.Message, tc.path) {
				t.Fatalf("%s: error leaked host path: %q", tc.name, extErr.Message)
			}
		})
	}

	specialCases := []struct {
		name string
		path string
	}{
		{"directory", dir},
		{"fifo", fifo},
		{"char device null", "/dev/null"},
		{"char device zero", "/dev/zero"},
	}
	for _, tc := range specialCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.path != dir && tc.path != fifo {
				if _, err := os.Stat(tc.path); err != nil {
					t.Skipf("%s unavailable", tc.path)
				}
			}
			_, err := checkLedgerWithin(t, NewVerifier(tc.path), params)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
				t.Fatalf("%s: got err=%v, want failed ext.Error", tc.name, err)
			}
			if extErr.Message != "release ledger must be a regular file" {
				t.Fatalf("%s: message = %q", tc.name, extErr.Message)
			}
			if strings.Contains(extErr.Message, secret) || strings.Contains(extErr.Message, tc.path) {
				t.Fatalf("%s: error leaked host path: %q", tc.name, extErr.Message)
			}
		})
	}
}
