//go:build unix

package link

import (
	"os"
	"testing"
)

func TestRunLockWithoutProcLocks(t *testing.T) {
	path := newConfigPath(t)
	release, err := LockRun(path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	reader, err := os.Open(path + ".run")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if !runLockBusy(reader) {
		t.Fatal("missed exclusive run lock")
	}
	release()
	if runLockBusy(reader) {
		t.Fatal("stale run lock")
	}
	// Keeping the reader open cannot interfere with the next launch.
	again, err := LockRun(path)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
