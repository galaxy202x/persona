package codexhome_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

func TestHomeBlocker(t *testing.T) {
	home := t.TempDir()
	child := filepath.Join(home, "blocked-home")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	realCalls := 0
	blocker := codexhome.NewHomeBlocker(home, func() string {
		realCalls++
		return home
	}, func(raw string) string { return raw })

	if blocker.Blocked("", "", "default", "", nil) {
		t.Fatal("no patterns must not block")
	}
	if realCalls != 0 {
		t.Fatalf("real-home resolution ran %d times before matching", realCalls)
	}
	if blocker.Blocked("", "", "default", "", []string{child}) {
		t.Fatal("empty raw and canon must not block")
	}
	if realCalls != 0 {
		t.Fatalf("real-home resolution ran %d times on an empty home", realCalls)
	}
	// The default home is never blocked even when a pattern names it.
	if blocker.Blocked(home, home, home, "", []string{home}) {
		t.Fatal("default home must never be blocked")
	}
	if realCalls != 0 {
		t.Fatalf("real-home resolution ran %d times for the default home", realCalls)
	}
	// An absolute pattern matching the child home blocks both raw and canon.
	if !blocker.Blocked(child, "", home, "", []string{child}) {
		t.Fatal("child home matched its absolute pattern but was not blocked")
	}
	if realCalls != 1 {
		t.Fatalf("real-home resolution ran %d times on the first match stage, want 1", realCalls)
	}
	if !blocker.Blocked(child, child, home, "", []string{child}) {
		t.Fatal("canonical child home must be blocked")
	}
	if realCalls != 2 {
		t.Fatalf("real-home resolution ran %d times in total, want 2", realCalls)
	}
}

func TestHomeBlockerNilCallbacksDoNotPanic(t *testing.T) {
	home := t.TempDir()
	child := filepath.Join(home, "blocked-home")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	blocker := codexhome.NewHomeBlocker(home, nil, nil)
	if !blocker.Blocked(child, "", home, "", []string{child}) {
		t.Fatal("nil callbacks must still evaluate matching pattern without panicking")
	}
	if blocker.Blocked(home, "", home, "", []string{home}) {
		t.Fatal("default home must still not be blocked when callbacks are nil")
	}
}
