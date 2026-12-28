// Package agytest exercises the local companion's process and recovery boundaries.
//
//persona:layer testkit
package agytest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Detached identifies the two processes left after a local slot release.
type Detached = detached
type detached struct {
	Dir, Conv, Record string
	PID               int
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Break removes one source of identity. The runner or child remains alive
// until the test explicitly ends it, even if the bridge starts too early.
func (d detached) Break(t *testing.T, missing bool) func() {
	t.Helper()
	path := filepath.Join(d.Dir, "run", "runners", d.Conv+".json")
	m, err := noderunner.ReadMetadata(path)
	check(t, err)
	runner, child := osproc.Identify(m.PID), osproc.Identify(d.PID)
	if m.PID <= 1 || m.PID == os.Getpid() || m.ChildPID != d.PID || m.Conv != d.Conv || runner.Start == "" || runner.Start != m.StartTime || child.Start == "" || child.Start != m.ChildStartTime {
		t.Fatal("fixture process identity mismatch")
	}
	t.Cleanup(func() { _ = child.KillIfStill(d.PID) })
	if missing {
		check(t, os.Remove(path))
		if _, err := noderunner.Reclaim(t.Context(), d.Dir, d.Conv); !errors.Is(err, noderunner.ErrEndpointInUse) {
			t.Fatalf("expected occupied endpoint, got %v", err)
		}
	} else {
		m.ChildStartTime = ""
		b, err := json.Marshal(m)
		check(t, err)
		check(t, os.WriteFile(path, b, 0600))
		check(t, runner.KillIfStill(m.PID))
		until(t, 5*time.Second, func() bool { return !runner.StillIs(m.PID) })
	}
	return func() {
		if !child.StillIs(d.PID) {
			t.Fatal("unverified child stopped")
		}
		if _, err := os.Stat(d.Record); err != nil {
			t.Fatal("lost receipt", err)
		}
		if !missing {
			_, err := os.Stat(path)
			check(t, err)
		}
		check(t, child.KillIfStill(d.PID))
		until(t, 5*time.Second, func() bool { return !child.StillIs(d.PID) && !runner.StillIs(m.PID) })
	}
}

func until(t *testing.T, within time.Duration, done func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(within)
	for !done() {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatal("process did not exit")
		}
	}
}

// Disable blocks the initial proxy read across cancellation. This forces
// shutdown to see both a disable and a subsequent slot release.
func Disable(t *testing.T, signature *func(context.Context) string) func(func(), func()) {
	old := *signature
	t.Cleanup(func() { *signature = old })
	disabled, proceed := make(chan struct{}), make(chan struct{})
	*signature = func(ctx context.Context) string { <-ctx.Done(); close(disabled); <-proceed; return "" }
	return func(stop, end func()) {
		done := make(chan struct{})
		go func() { stop(); close(done) }()
		<-disabled
		end()
		close(proceed)
		<-done
		*signature = old
	}
}

type OnTakeover func()

func (w OnTakeover) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "companion: took over") {
		w()
	}
	return len(b), nil
}

// Probe blocks the requested executable lookup so the runtime can
// disconnect between the inventory check and the restart decision.
func Probe(t *testing.T, find *func() string, at int) func(func()) {
	old := *find
	pause, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(func() { release(); *find = old })
	*find = func() string {
		at--
		if at == 0 {
			close(pause)
			<-resume
		}
		return old()
	}
	return func(disconnect func()) {
		defer release()
		select {
		case <-pause:
		case <-time.After(3 * time.Second):
			t.Fatal("no probe")
		}
		disconnect()
	}
}

// CheckDetachedTimeout leaves the launcher alive, as on rollback to a
// legacy slot that skips the record while its original PID is visible.
func CheckDetachedTimeout(t *testing.T, dir, conv string, pid int) {
	t.Helper()
	m, err := noderunner.ReadMetadata(filepath.Join(dir, "run", "runners", conv+".json"))
	check(t, err)
	child, runner := osproc.Identify(pid), osproc.Identify(m.PID)
	if pid != m.ChildPID || child.Start == "" || runner.Start == "" {
		t.Fatal("missing detached fixture")
	}
	began := time.Now()
	until(t, 70*time.Second, func() bool { return !child.StillIs(pid) && !runner.StillIs(m.PID) })
	t.Logf("unclaimed runner and child exited after %s", time.Since(began))
}
