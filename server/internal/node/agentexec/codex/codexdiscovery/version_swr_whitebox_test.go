package codexdiscovery

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitSWR polls cond with a ticker until it passes or the deadline elapses. It
// uses no time.Sleep (the sleep ratchet and the low-memory budget).
func waitSWR(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

// fakeCodexScript writes a codex shell script that echoes the given version and
// returns its path. The tests run the real runner against it.
func fakeCodexScript(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script as codex")
	}
	bin := t.TempDir()
	path := filepath.Join(bin, "codex")
	if version != "" {
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'codex-cli "+version+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	return path
}

// A codex whose --version fails is not run again on every start, and is again
// once VersionSWRRetry has passed.
func TestCodexVersionFailureKeptBriefly(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	runs := filepath.Join(t.TempDir(), "runs")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho run >> '"+runs+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	for range 3 {
		if _, v := probe.Lookup(context.Background()); v != "" {
			t.Fatalf("version %q", v)
		}
	}
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 1 {
		t.Fatalf("ran codex --version %d times", strings.Count(string(b), "run"))
	}
	probe.Versions().SetUntil(time.Now().Add(-time.Second))
	probe.Lookup(context.Background())
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 2 {
		t.Fatal("not asked again after VersionSWRRetry")
	}
}

// A codex behind a shim is the same file before and after an upgrade: its
// version is read again after VersionSWRTTL, in the background, the version
// read before given meanwhile, so a slow shim holds no start.
func TestCodexVersionReadAgainBehindAShim(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	dir := t.TempDir()
	said, slow := filepath.Join(dir, "version"), filepath.Join(dir, "slow")
	if err := os.WriteFile(said, []byte("codex-cli 0.160.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nif [ -e '"+slow+"' ]; then /bin/sleep 1; fi\n/bin/cat '"+said+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" {
		t.Fatalf("version %q", v)
	}
	if err := os.WriteFile(said, []byte("codex-cli 0.167.0\n"), 0o644); err != nil { // upgraded behind the shim; the shim is unchanged
		t.Fatal(err)
	}
	if err := os.WriteFile(slow, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" {
		t.Fatalf("read again at once: %q", v)
	}
	kept := time.Until(probe.Versions().Until())
	probe.Versions().SetUntil(time.Now().Add(-time.Second)) // as if VersionSWRTTL had passed
	if kept <= 0 || kept > VersionSWRTTL {
		t.Fatalf("the version is kept %s, want at most %s", kept, VersionSWRTTL)
	}
	start := time.Now()
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("past VersionSWRTTL: %q after %s, want the one read before at once", v, time.Since(start))
	}
	waitSWR(t, 10*time.Second, "the version read again", func() bool {
		_, v := probe.Lookup(context.Background())
		return v == "0.167.0"
	})
}

// A run its caller gave up on says nothing of codex: it is not kept as a failure.
func TestCodexVersionCallerGivingUpKeepsNothing(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := probe.VersionAt(ctx, exe); v != "" {
		t.Fatalf("version %q", v)
	}
	if v := probe.VersionAt(context.Background(), exe); v != "0.167.0" {
		t.Fatalf("after a caller gave up: %q", v)
	}
}

// A codex --version whose child keeps stdout open does not hold the answer past
// the timeout.
func TestCodexVersionDoesNotWaitOnAChildsOutput(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n/bin/sleep 8 &\n/bin/sleep 8\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	swr := NewVersionSWR(WithSWRWindows(VersionSWRTTL, VersionSWRRetry, 200*time.Millisecond))
	start := time.Now()
	if v := swr.Version(context.Background(), exe); v != "" {
		t.Fatalf("version %q", v)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("waited %s", took)
	}
}

// No codex found is kept for VersionSWRRetry: agentExecutable may run a login
// shell for it.
func TestCodexMissingKeptBriefly(t *testing.T) {
	bin := t.TempDir() // an empty PATH dir: no codex
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	var mu sync.Mutex
	path := ""
	probe := NewCodexProbe(func(string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if path == "" {
			return "", os.ErrNotExist
		}
		return path, nil
	})
	if exe, v := probe.Lookup(context.Background()); exe != "" || v != "" {
		t.Fatalf("no codex: %q %q", exe, v)
	}
	dir := t.TempDir()
	newExe := filepath.Join(dir, "codex")
	if err := os.WriteFile(newExe, []byte("#!/bin/sh\necho 'codex-cli 0.167.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(newExe, 0o755); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	path = newExe
	mu.Unlock()
	if _, v := probe.Lookup(context.Background()); v != "" {
		t.Fatalf("looked again at once: %q", v)
	}
	probe.Missing().Expire()
	if _, v := probe.Lookup(context.Background()); v != "0.167.0" {
		t.Fatalf("after VersionSWRRetry: %q", v)
	}
}

func TestVersionSWRBackwardClockStepExpiresCache(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	failNext := true
	runs := 0
	swr := NewVersionSWR(
		WithSWRClock(func() time.Time { return now }),
		WithSWRWindows(10*time.Minute, time.Minute, time.Second),
		WithSWRStat(func(string) (os.FileInfo, error) { return swrMemInfo{mod: now}, nil }),
		WithSWRRunner(func(context.Context, string) ([]byte, error) {
			runs++
			if failNext {
				failNext = false
				return nil, os.ErrPermission
			}
			return []byte("codex-cli 0.175.0\n"), nil
		}),
	)

	if v := swr.Version(context.Background(), "/usr/bin/codex"); v != "" {
		t.Fatalf("initial failed read = %q, want empty", v)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1", runs)
	}

	// Backward clock step must expire the failure backoff immediately instead of pinning it.
	now = now.Add(-time.Hour)
	if v := swr.Version(context.Background(), "/usr/bin/codex"); v != "0.175.0" {
		t.Fatalf("after backward clock step: version = %q (runs=%d), want 0.175.0", v, runs)
	}
	if runs != 2 {
		t.Fatalf("runs after backward step = %d, want 2", runs)
	}
}

func TestMissingGateBackwardClockStepExpiresVerdict(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	g := NewMissingGate(time.Minute, func() time.Time { return now })
	g.MarkMissing()
	if !g.Missing() {
		t.Fatal("expected Missing() == true right after MarkMissing")
	}
	now = now.Add(-time.Hour)
	if g.Missing() {
		t.Fatal("expected Missing() == false after backward clock step")
	}
}

func TestVersionSWRStaleReadDoesNotClobberNewerCommitOrReset(t *testing.T) {
	oldStarted := make(chan struct{})
	releaseOld := make(chan struct{})
	modNew := time.Date(2026, 12, 26, 10, 1, 0, 0, time.UTC)
	swr := NewVersionSWR(
		WithSWRStat(func(string) (os.FileInfo, error) { return swrMemInfo{mod: modNew}, nil }),
		WithSWRRunner(func(_ context.Context, exe string) ([]byte, error) {
			if exe == "/old/codex" {
				close(oldStarted)
				<-releaseOld
				return []byte("codex-cli 0.100.0\n"), nil
			}
			return []byte("codex-cli 0.200.0\n"), nil
		}),
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = swr.Read(context.Background(), "/old/codex", "old-stamp")
	}()
	<-oldStarted

	newStamp := VersionStamp("/new/codex", swrMemInfo{mod: modNew})
	if v := swr.Read(context.Background(), "/new/codex", newStamp); v != "0.200.0" {
		t.Fatalf("newer read = %q, want 0.200.0", v)
	}
	close(releaseOld)
	wg.Wait()

	if v := swr.Version(context.Background(), "/new/codex"); v != "0.200.0" {
		t.Fatalf("stale read clobbered newer commit: got %q, want 0.200.0", v)
	}
	swr.mu.Lock()
	gotStamp, gotVer := swr.stamp, swr.version
	swr.mu.Unlock()
	if gotStamp != newStamp || gotVer != "0.200.0" {
		t.Fatalf("slot = (%q, %q), want (%q, 0.200.0)", gotStamp, gotVer, newStamp)
	}

	// Reset during an in-flight read must not be repopulated when that older read finishes.
	started2 := make(chan struct{})
	release2 := make(chan struct{})
	swr2 := NewVersionSWR(
		WithSWRRunner(func(_ context.Context, _ string) ([]byte, error) {
			close(started2)
			<-release2
			return []byte("codex-cli 0.150.0\n"), nil
		}),
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = swr2.Read(context.Background(), "/old/codex", "pre-reset-stamp")
	}()
	<-started2
	swr2.Reset()
	close(release2)
	wg.Wait()

	swr2.mu.Lock()
	afterResetStamp, afterResetRead := swr2.stamp, swr2.read
	swr2.mu.Unlock()
	if afterResetStamp != "" || afterResetRead {
		t.Fatalf("in-flight read repopulated slot after Reset: stamp=%q read=%v", afterResetStamp, afterResetRead)
	}
}

func TestVersionSWRAndMissingGateZeroValueSafety(t *testing.T) {
	var swr VersionSWR
	if v := swr.Version(context.Background(), filepath.Join(t.TempDir(), "does-not-exist")); v != "" {
		t.Fatalf("zero-value Version = %q, want empty", v)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_ = swr.Read(ctx, filepath.Join(t.TempDir(), "does-not-exist"), "s")
		}()
	}
	wg.Wait()

	var gate MissingGate
	if gate.Missing() {
		t.Fatal("zero-value MissingGate.Missing() = true, want false")
	}
	gate.MarkMissing()
	if !gate.Missing() {
		t.Fatal("zero-value MissingGate after MarkMissing() = false, want true")
	}
	gate.Expire()
	if gate.Missing() {
		t.Fatal("zero-value MissingGate after Expire() = true, want false")
	}
}
